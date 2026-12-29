package notes

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testSnapshot(t *testing.T, store *Store) Snapshot {
	t.Helper()
	result, err := store.BeginSnapshot(t.Context(), t.TempDir(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func testNote(t *testing.T, turn Snapshot, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(turn.Workspace(), name), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func assertRestoredNotes(t *testing.T, store *Store, wanted map[string]string) {
	t.Helper()
	final := testSnapshot(t, store)
	for filename, want := range wanted {
		got, err := os.ReadFile(filepath.Join(final.Workspace(), filename))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v; want %q", filename, got, err, want)
		}
	}
}

func TestSnapshotsShareStoreWithOnlyShortLeases(t *testing.T) {
	shortLeaseWait(t, time.Second)
	fixture := newTestStore(t)
	first, err := New(fixture.url)
	if err != nil {
		t.Fatal(err)
	}
	second, err := New(fixture.url)
	if err != nil {
		t.Fatal(err)
	}
	a, b := testSnapshot(t, first), testSnapshot(t, second)
	fixture.mu.Lock()
	if fixture.locked || fixture.releases != 2 {
		fixture.mu.Unlock()
		t.Fatal("either turn held the archive after snapshot restore")
	}
	fixture.mu.Unlock()
	testNote(t, a, "engineer.md", "first turn")
	testNote(t, b, "review.md", "second turn")

	failures := make(chan error, 2)
	start := make(chan struct{})
	retain := func(string) error {
		return os.ErrInvalid
	}
	for _, turn := range []Snapshot{a, b} {
		go func() {
			<-start
			failures <- turn.Save(t.Context(), io.Discard, retain)
		}()
	}
	close(start)
	for range 2 {
		if err := <-failures; err != nil {
			t.Fatal(err)
		}
	}
	assertRestoredNotes(t, first, map[string]string{"engineer.md": "first turn", "review.md": "second turn"})
}

func TestSnapshotConflictPreservesCandidateAndCurrentArchive(t *testing.T) {
	fixture := newTestStore(t)
	store, err := New(fixture.url)
	if err != nil {
		t.Fatal(err)
	}
	a, b := testSnapshot(t, store), testSnapshot(t, store)
	testNote(t, a, "same.md", "first turn")
	testNote(t, b, "same.md", "second turn")
	if err := a.Save(t.Context(), io.Discard, func(string) error {
		return os.ErrInvalid
	}); err != nil {
		t.Fatal(err)
	}

	recovered := t.TempDir()
	err = b.Save(t.Context(), io.Discard, func(candidate string) error {
		raw, err := os.ReadFile(candidate)
		if err != nil {
			return err
		}
		return restoreArchive(recovered, bytes.NewReader(raw))
	})
	if err == nil || !strings.Contains(err.Error(), "both turns changed") {
		t.Fatalf("got %v, want the same-file conflict", err)
	}
	if got, err := os.ReadFile(filepath.Join(recovered, "same.md")); err != nil || string(got) != "second turn" {
		t.Fatalf("private recovery = %q, %v", got, err)
	}
	assertRestoredNotes(t, store, map[string]string{"same.md": "first turn"})
}

func TestSnapshotArchiveFailureKeepsWorkspace(t *testing.T) {
	fixture := newTestStore(t)
	store, err := New(fixture.url)
	if err != nil {
		t.Fatal(err)
	}
	turn := testSnapshot(t, store)
	testNote(t, turn, "private.md", "unsaved turn")
	candidate := filepath.Join(filepath.Dir(turn.Workspace()), "candidate.tar")
	if err := os.Mkdir(candidate, 0700); err != nil {
		t.Fatal(err)
	}

	err = turn.Save(t.Context(), io.Discard, func(string) error {
		t.Fatal("cannot retain an archive that was never created")
		return nil
	})
	var pathErr *os.PathError
	if !errors.Is(err, ErrPrivateRetention) || !errors.As(err, &pathErr) || pathErr.Path != candidate {
		t.Fatalf("got %v, want the archive error and a signal to keep the workspace", err)
	}
	if got, err := os.ReadFile(filepath.Join(turn.Workspace(), "private.md")); err != nil || string(got) != "unsaved turn" {
		t.Fatalf("workspace note = %q, %v", got, err)
	}
}

func TestSnapshotMissingWorkspaceReturnsArchiveError(t *testing.T) {
	fixture := newTestStore(t)
	store, err := New(fixture.url)
	if err != nil {
		t.Fatal(err)
	}
	turn := testSnapshot(t, store)
	if err := os.Remove(turn.Workspace()); err != nil {
		t.Fatal(err)
	}

	err = turn.Save(t.Context(), io.Discard, func(string) error {
		t.Fatal("cannot retain an archive from a missing workspace")
		return nil
	})
	if !errors.Is(err, ErrPrivateRetention) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("got %v, want the missing-workspace error and a retention signal", err)
	}
}

func TestSnapshotFailedUploadKeepsFence(t *testing.T) {
	fixture := newTestStore(t)
	store, err := New(fixture.url)
	if err != nil {
		t.Fatal(err)
	}
	turn := testSnapshot(t, store)
	testNote(t, turn, "private.md", "unsaved turn")
	fixture.mu.Lock()
	fixture.failWrite = true
	fixture.mu.Unlock()
	retained := false
	err = turn.Save(t.Context(), io.Discard, func(candidate string) error {
		retained = true
		if _, err := os.Stat(candidate); err != nil {
			return err
		}
		return os.ErrPermission
	})
	if !errors.Is(err, ErrPrivateRetention) || !errors.Is(err, os.ErrPermission) || !retained {
		t.Fatalf("upload error %v and recovery invoked %v", err, retained)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if !fixture.locked || !fixture.endless || fixture.writes != 0 || fixture.releases != 1 {
		t.Fatalf("failed save changed the archive or released the uncertain write fence")
	}
}

func TestSnapshotPartialUploadRetainsBothTurns(t *testing.T) {
	fixture := newTestStore(t)
	store, err := New(fixture.url)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	first, second := testSnapshot(t, store), testSnapshot(t, store)
	testNote(t, first, "first.md", "saved by the first turn")
	testNote(t, second, "second.md", "updated by the second turn")
	if err := first.Save(ctx, io.Discard, func(string) error {
		return os.ErrInvalid
	}); err != nil {
		t.Fatal(err)
	}

	const partialBytes = 32
	fixture.mu.Lock()
	fixture.failWrite = true
	fixture.partialWriteBytes = partialBytes
	fixture.mu.Unlock()

	recovered := t.TempDir()
	var retained []byte
	err = second.Save(ctx, io.Discard, func(archive string) error {
		raw, err := os.ReadFile(archive)
		if err != nil {
			return err
		}
		retained = raw
		return restoreArchive(recovered, bytes.NewReader(raw))
	})
	if err == nil || !strings.Contains(err.Error(), "save state") || errors.Is(err, ErrPrivateRetention) {
		t.Fatalf("want a failed canonical upload and successful recovery, got %v", err)
	}
	fixture.mu.Lock()
	partial, fenced := len(fixture.archive), fixture.locked && fixture.endless
	stageMatches := bytes.Equal(fixture.staged.data, retained)
	fixture.mu.Unlock()
	if partial != partialBytes || !fenced {
		t.Fatalf("canonical archive length = %d and fenced = %v after partial upload", partial, fenced)
	}
	if !stageMatches {
		t.Fatal("the complete reconciled archive was not staged before the partial upload")
	}
	for name, want := range map[string]string{
		"first.md":  "saved by the first turn",
		"second.md": "updated by the second turn",
	} {
		got, err := os.ReadFile(filepath.Join(recovered, name))
		if err != nil || string(got) != want {
			t.Errorf("recovered %s = %q, %v; want %q", name, got, err, want)
		}
	}
}

func TestSnapshotRefusesCanonicalWriteAfterIncorrectStageReadback(t *testing.T) {
	fixture := newTestStore(t)
	store, err := New(fixture.url)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	first := testSnapshot(t, store)
	testNote(t, first, "first.md", "committed")
	if err := first.Save(ctx, io.Discard, func(string) error {
		return os.ErrInvalid
	}); err != nil {
		t.Fatal(err)
	}

	second := testSnapshot(t, store)
	testNote(t, second, "second.md", "new note")
	fixture.mu.Lock()
	canonical := bytes.Clone(fixture.archive)
	fixture.corruptStaging = true
	fixture.mu.Unlock()

	retained := false
	err = second.Save(ctx, io.Discard, func(string) error {
		retained = true
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "staged archive readback") || !retained {
		t.Fatalf("expected the staging error and local recovery, got %v and retained=%v", err, retained)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if !bytes.Equal(fixture.archive, canonical) || fixture.writes != 1 || fixture.locked {
		t.Fatal("the incorrect staged bytes changed the canonical archive or left its lease held")
	}
}
