package notes

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// copyFixture is the part of the test's store that holds the copy of a run under way.
type copyFixture struct {
	data []byte
	// failVoid and failReads refuse that many attempts to void or to read the copy.
	failVoid, failReads int
	// loseAnswerTo is a copy that is saved while its answer says that it was not.
	loseAnswerTo string
}

func (c *copyFixture) serve(w http.ResponseWriter, r *http.Request, held bool) {
	switch {
	case !held:
		w.WriteHeader(http.StatusLocked)
	case r.Method == http.MethodGet && c.failReads > 0:
		c.failReads--
		w.WriteHeader(http.StatusInternalServerError)
	case r.Method == http.MethodGet && c.data == nil:
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodGet:
		_, _ = w.Write(c.data)
	case r.Method == http.MethodPut:
		data, err := io.ReadAll(r.Body)
		if string(data) == voidCheckpoint && c.failVoid > 0 {
			c.failVoid--
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		c.data = data
		if c.loseAnswerTo != "" && bytes.Contains(data, []byte(c.loseAnswerTo)) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *testStore) copied() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.copy.data)
}

// notesOf reads the one file these tests keep.
func notesOf(t *testing.T, folder string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(folder, "notes"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// run is one run with a copy of its notes. It begins with the notes in the store, or with those of
// a run that was cut off, and writes detour, when it has one, until the store has a copy of it. A
// run that finishes then leaves end as its notes. It returns the notes it began with.
func (s *testStore) run(t *testing.T, detour, end string, finish bool) (began string, voidErr error) {
	t.Helper()
	store, err := New(s.url)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	lease, err := store.Acquire(ctx, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	folder, archive := filepath.Join(scratch, "memory"), filepath.Join(scratch, "state.tar")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Mkdir(folder, 0o700))
	must(store.Restore(ctx, folder))
	base, err := WriteArchive(folder, archive)
	must(err)
	kept := lease.Checkpoint(base, io.Discard)
	_, err = kept.Resume(ctx, folder)
	must(err)
	current, err := WriteArchive(folder, archive)
	must(err)
	began = notesOf(t, folder)
	if detour != "" {
		s.keepUntilCopied(t, kept, folder, current, detour)
	}
	if finish {
		must(os.WriteFile(filepath.Join(folder, "notes"), []byte(end), 0o600))
		updated, err := WriteArchive(folder, archive)
		must(err)
		if updated != base {
			_, err := lease.Refresh(ctx, "Infinite")
			must(err)
			must(lease.Save(ctx, archive))
		}
		voidErr = kept.Void(ctx)
	}
	must(lease.Unlock(ctx))
	return began, voidErr
}

func (s *testStore) keepUntilCopied(t *testing.T, kept *Checkpoint, folder string, current [32]byte, detour string) {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	looks := 0
	if err := os.WriteFile(filepath.Join(folder, "notes"), []byte(detour), 0o600); err != nil {
		t.Fatal(err)
	}
	kept.Keep(ctx, folder, current, func(context.Context) error {
		looks++
		if bytes.Contains(s.copied(), []byte(detour)) || looks == 20 {
			stop()
		}
		return nil
	})
}

func newCopyStore(t *testing.T) *testStore {
	t.Helper()
	every := checkpointEvery
	checkpointEvery = 5 * time.Millisecond
	t.Cleanup(func() { checkpointEvery = every })
	store := newTestStore(t)
	if err := turn(t.Context(), t, store.url, func(folder string) error {
		return os.WriteFile(filepath.Join(folder, "notes"), []byte("old"), 0o600)
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestTheNextRunHasTheNotesOfARunThatWasCutOff(t *testing.T) {
	store := newCopyStore(t)
	good := bytes.Clone(store.archive)
	_, _ = store.run(t, "found on the way", "", false)
	if !bytes.Equal(store.archive, good) {
		t.Fatal("a run that did not finish changed the last good notes")
	}
	// A second run that is cut off before it copies anything loses nothing either.
	for _, finish := range []bool{false, true} {
		if began, err := store.run(t, "", "found on the way, and more", finish); err != nil || began != "found on the way" {
			t.Fatalf("a run began with %q and %v", began, err)
		}
	}
	if began, _ := store.run(t, "", "", false); began != "found on the way, and more" {
		t.Fatalf("a run began with %q", began)
	}
}

func TestARunThatFinishesVoidsItsCopy(t *testing.T) {
	store := newCopyStore(t)
	// It ends with the notes it began with, so only the copy could bring the detour back.
	if _, err := store.run(t, "a detour", "old", true); err != nil || string(store.copy.data) != voidCheckpoint {
		t.Fatalf("got %v and the copy %q", err, store.copy.data)
	}
	if began, _ := store.run(t, "", "", false); began != "old" {
		t.Fatalf("a run began with %q", began)
	}
}

func TestACopyThatIsNotWholeOrIsOldIsLeftOut(t *testing.T) {
	for name, spoil := range map[string]func(*copyFixture){
		"cut short":    func(c *copyFixture) { c.data = c.data[:len(c.data)-600] },
		"empty":        func(c *copyFixture) { c.data = []byte{} },
		"old":          func(c *copyFixture) { c.data[0] ^= 1 },
		"not readable": func(c *copyFixture) { c.failReads = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			store := newCopyStore(t)
			_, _ = store.run(t, "half a thought", "", false)
			spoil(&store.copy)
			if began, err := store.run(t, "", "old", true); err != nil || began != "old" {
				t.Fatalf("a run began with %q and %v", began, err)
			}
			if began, _ := store.run(t, "", "", false); began != "old" {
				t.Fatalf("the copy came back: %q", began)
			}
		})
	}
}

func TestACopyIsVoidedAfterAMomentButAFailureIsTold(t *testing.T) {
	for refused, fine := range map[int]bool{2: true, 3: false} {
		store := newCopyStore(t)
		store.copy.failVoid = refused
		if _, err := store.run(t, "a detour", "old", true); (err == nil) != fine {
			t.Fatalf("after %d refusals: %v", refused, err)
		}
	}
}

func TestACopyThatIsTooLargeIsNeitherSavedNorRead(t *testing.T) {
	limit := checkpointLimit
	t.Cleanup(func() { checkpointLimit = limit })
	store := newCopyStore(t)
	_, _ = store.run(t, "a long thought", "", false)
	checkpointLimit = 1000
	if began, _ := store.run(t, "", "", false); began != "old" {
		t.Fatalf("a run began with %q", began)
	}
	store.copy.data = nil
	if _, _ = store.run(t, "a longer thought", "", false); store.copy.data != nil {
		t.Fatal("a copy that no run may read was saved")
	}
}

func TestTheCopyNamesTheNotesItBeganWith(t *testing.T) {
	store := newCopyStore(t)
	_, _ = store.run(t, "found on the way", "", false)
	if first, _, _ := strings.Cut(string(store.copy.data), "\n"); len(first) != 64 {
		t.Fatalf("the copy begins with %q", first)
	}
}

func TestACopyIsTakenAfterARunThatWasKilledWhileItTookIt(t *testing.T) {
	store := newCopyStore(t)
	_, _ = store.run(t, "found on the way", "", false)
	client, err := New(store.url)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := client.Acquire(t.Context(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(t.TempDir(), "memory")
	for _, left := range []string{folder, folder + ".checkpoint"} {
		if err := errors.Join(os.Mkdir(left, 0o700), os.WriteFile(filepath.Join(left, "half"), nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	var base [32]byte
	first, _, _ := strings.Cut(string(store.copied()), "\n")
	if _, err := hex.Decode(base[:], []byte(first)); err != nil {
		t.Fatal(err)
	}
	// The slash at the end names the same folder.
	if taken, err := lease.Checkpoint(base, io.Discard).Resume(t.Context(), folder+"/"); err != nil || !taken {
		t.Fatalf("taken: %v, %v", taken, err)
	}
	if _, err := os.Stat(filepath.Join(folder, "half")); notesOf(t, folder) != "found on the way" || !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the notes are not those of the run that was cut off")
	}
	if err := lease.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestNotesThatChangeBackReplaceACopyThatMayHaveBeenSaved(t *testing.T) {
	store := newCopyStore(t)
	client, err := New(store.url)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := client.Acquire(t.Context(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(t.TempDir(), "memory")
	write := func(text string) {
		if err := os.WriteFile(filepath.Join(folder, "notes"), []byte(text), 0o600); err != nil {
			t.Error(err)
		}
	}
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	store.copy.loseAnswerTo = "a detour"
	steps := []string{"the good way", "a detour", "the good way"}
	write(steps[0])
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	step := 0
	lease.Checkpoint([32]byte{}, io.Discard).Keep(ctx, folder, [32]byte{}, func(context.Context) error {
		// A tick can already be ready when the last step cancels the loop.
		if step == len(steps) || !bytes.Contains(store.copied(), []byte(steps[step])) {
			return nil
		}
		if step++; step == len(steps) {
			stop()
			return nil
		}
		write(steps[step])
		return nil
	})
	if step != len(steps) {
		t.Fatalf("the store kept the copy of %q", steps[step-1])
	}
	if err := lease.Unlock(context.WithoutCancel(ctx)); err != nil {
		t.Fatal(err)
	}
}
