package notes

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// turn does with the store what a run does: it restores the notes, lets work change them, and saves
// them behind a lease that does not end by itself.
func turn(ctx context.Context, t *testing.T, address string, work func(notes string) error) error {
	t.Helper()
	store, err := New(address)
	if err != nil {
		return err
	}
	lease, err := store.Acquire(ctx, io.Discard)
	if err != nil {
		return err
	}
	folder, archive := t.TempDir(), filepath.Join(t.TempDir(), "state.tar")
	if err := errors.Join(store.Restore(ctx, folder), work(folder)); err != nil {
		return errors.Join(err, lease.Unlock(ctx))
	}
	if _, err := WriteArchive(folder, archive); err != nil {
		return errors.Join(err, lease.Unlock(ctx))
	}
	if _, err := lease.Refresh(ctx, "Infinite"); err != nil {
		return err
	}
	if err := lease.Save(ctx, archive); err != nil {
		return err
	}
	return lease.Unlock(ctx)
}

func TestNotesReachTheNextRun(t *testing.T) {
	store := newTestStore(t)
	for _, step := range []struct{ found, left string }{{"", "first"}, {"first", "second"}, {"second", "second"}} {
		if err := turn(t.Context(), t, store.url, func(notes string) error {
			cursor := filepath.Join(notes, "cursor")
			if found, err := os.ReadFile(cursor); string(found) != step.found || (err != nil && !os.IsNotExist(err)) {
				return fmt.Errorf("found %q (%w), want %q", found, err, step.found)
			}
			return os.WriteFile(cursor, []byte(step.left), 0600)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if store.writes != 3 || store.releases != 3 {
		t.Fatalf("got %d writes and %d releases, want 3 of each", store.writes, store.releases)
	}
}

func TestFailedSaveKeepsLease(t *testing.T) {
	store := newTestStore(t)
	store.failWrite = true
	err := turn(t.Context(), t, store.url, func(string) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("got %v, want the save failure", err)
	}
	if store.releases != 0 || !store.endless {
		t.Fatalf("releases=%d endless=%v, want a lease that nobody gives back", store.releases, store.endless)
	}
}

func acquire(ctx context.Context, t *testing.T, address string, notice io.Writer) (*Lease, error) {
	t.Helper()
	store, err := New(address)
	if err != nil {
		t.Fatal(err)
	}
	return store.Acquire(ctx, notice)
}

func TestBusyStoreIsRefused(t *testing.T) {
	shortLeaseWait(t, 50*time.Millisecond)
	store := newTestStore(t)
	store.locked = true
	if _, err := acquire(t.Context(), t, store.url, io.Discard); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("got %v, want a lease refusal once the wait ends", err)
	}
	if store.releases != 0 {
		t.Fatal("unlocked someone else's lease")
	}
}

// Every provider's Agent of a role shares the role's store, so a run that finds
// another run's lease waits a while for it rather than failing at once.
func TestBusyStoreIsTakenOnceReleased(t *testing.T) {
	shortLeaseWait(t, time.Minute)
	store := newTestStore(t)
	store.locked = true
	go func() {
		time.Sleep(100 * time.Millisecond)
		store.mu.Lock()
		store.locked = false
		store.mu.Unlock()
	}()
	var notice bytes.Buffer
	lease, err := acquire(t.Context(), t, store.url, &notice)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(notice.String(), "another run holds the role's memory") != 1 {
		t.Fatalf("notice=%q, want one line saying the run waits", notice.String())
	}
	if err := lease.Unlock(t.Context()); err != nil {
		t.Fatal(err)
	}
	if store.releases != 1 || store.locked {
		t.Fatalf("releases=%d locked=%v, want the waiting run's own lease released", store.releases, store.locked)
	}
}

// A waiting run holds a worker, so it waits minutes, not the length of the
// lease it waits for: a role's long run must not let its later firings take
// every worker (platform#6903). The wait still spans a few retries, so a run
// that is saving as this one starts is not refused.
func TestTheWaitAndTheLeaseAreShort(t *testing.T) {
	if leaseTime != "Second-1800" || leaseLength < 6*leaseRenewal {
		t.Fatalf("leaseTime=%s leaseRenewal=%s, want half an hour of several renewals", leaseTime, leaseRenewal)
	}
	if leaseWait != 10*time.Minute || leaseWait < 3*leaseRetry {
		t.Fatalf("leaseWait=%s leaseRetry=%s, want a ten-minute wait of several retries", leaseWait, leaseRetry)
	}
}

func TestCancellationEndsTheWaitForALease(t *testing.T) {
	shortLeaseWait(t, time.Hour)
	// A wait between attempts that ignored the cancellation would hold the run
	// for this long, past kagent's grace period for ending it.
	leaseRetry = time.Hour
	store := newTestStore(t)
	store.locked = true
	// Cancel the run once it says it waits, so the cancellation lands in the wait.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := acquire(ctx, t, store.url, cancelOnWrite(cancel))
		ended <- err
	}()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want the cancellation", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the wait did not end at the cancellation")
	}
}

func TestALeaseFreedBeforeTheDeadlineIsTaken(t *testing.T) {
	// Attempts fall near 0, 800 ms and 1.6 s, before the 2 s deadline. Release
	// between the last two attempts to leave room for runner scheduling delays.
	shortLeaseWait(t, 2*time.Second)
	leaseRetry = 800 * time.Millisecond
	store := newTestStore(t)
	store.locked = true
	go func() {
		time.Sleep(1200 * time.Millisecond)
		store.mu.Lock()
		store.locked = false
		store.mu.Unlock()
	}()
	if _, err := acquire(t.Context(), t, store.url, io.Discard); err != nil {
		t.Fatalf("got %v, want the lease taken before the deadline", err)
	}
}

func TestLeaseDeadlineBoundsARequestInFlight(t *testing.T) {
	for _, name := range []string{"slow locked response", "release after the deadline"} {
		t.Run(name, func(t *testing.T) {
			shortLeaseWait(t, 300*time.Millisecond)
			leaseRetry = 50 * time.Millisecond
			store := newTestStore(t)
			store.locked = true
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "LOCK" && attempts.Add(1) > 1 {
					delay := time.NewTimer(time.Second)
					defer delay.Stop()
					select {
					case <-r.Context().Done():
						return
					case <-delay.C:
					}
					if name == "release after the deadline" {
						store.mu.Lock()
						store.locked = false
						store.mu.Unlock()
					}
				}
				store.serve(w, r)
			}))
			defer server.Close()

			start := time.Now()
			_, err := acquire(t.Context(), t, server.URL, io.Discard)
			elapsed := time.Since(start)
			if attempts.Load() < 2 {
				t.Fatal("the test did not reach a retry")
			}
			if err == nil || !strings.Contains(err.Error(), "busy") || elapsed >= 800*time.Millisecond {
				t.Errorf("got %v after %v, want a busy refusal before the delayed response", err, elapsed)
			}
			store.mu.Lock()
			defer store.mu.Unlock()
			if store.releases != 0 {
				t.Error("unlocked a lease it never had")
			}
		})
	}
}

// Until its token is safe, a run holds the lease for only a few minutes and
// sends the store nothing with the token: after a restart the store can hand
// the same token to another run, and it matches a refresh or an UNLOCK by the
// token alone. A run that cannot use the lease leaves it to lapse; one that can
// takes it for its full length.
func TestALeaseIsShortUntilItsTokenIsSafe(t *testing.T) {
	if pendingTime != "Second-720" {
		t.Fatalf("pendingTime=%s, want twelve minutes", pendingTime)
	}
	for name, test := range map[string]struct {
		ahead  time.Duration
		cancel bool
	}{
		"safe token":                  {ahead: -2 * time.Minute},
		"token too far ahead":         {ahead: 20 * time.Minute},
		"cancelled while token waits": {ahead: 2 * time.Minute, cancel: true},
	} {
		t.Run(name, func(t *testing.T) {
			store := newTestStore(t)
			store.token = fmt.Sprintf("<%d>", time.Now().Add(test.ahead).Unix())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			// The run announces the token's wait just before it starts; cancel
			// it then, so the cancellation lands in that wait.
			notice := io.Discard
			if test.cancel {
				notice = cancelOnWrite(cancel)
			}

			start := time.Now()
			_, err := acquire(ctx, t, store.url, notice)
			store.mu.Lock()
			defer store.mu.Unlock()
			if test.ahead < 0 {
				if err != nil || !slices.Equal(store.timeouts, []string{pendingTime, leaseTime}) {
					t.Fatalf("err=%v timeouts=%q, want the lease taken short, then for its full length", err, store.timeouts)
				}
				return
			}
			if err == nil || time.Since(start) > 5*time.Second {
				t.Fatalf("got %v after %v, want a prompt refusal", err, time.Since(start))
			}
			if test.cancel != errors.Is(err, context.Canceled) {
				t.Fatalf("got %v, want the cancellation only where the run was cancelled in the token's wait", err)
			}
			if !store.locked || store.releases != 0 || !slices.Equal(store.timeouts, []string{pendingTime}) {
				t.Errorf("locked=%t releases=%d timeouts=%q, want the short lease left to lapse and nothing sent with its token (%v)",
					store.locked, store.releases, store.timeouts, err)
			}
		})
	}
}

// A store that is away for some renewals costs a run nothing. One that stays away
// ends the run before its lease can lapse.
func TestRenewalsOutlastAShortOutage(t *testing.T) {
	for _, test := range []struct {
		name     string
		failures int
		lost     bool
	}{{"back in time", 3, false}, {"away too long", 1 << 20, true}} {
		t.Run(test.name, func(t *testing.T) {
			renewal, lasts := leaseRenewal, leaseLasts
			leaseRenewal, leaseLasts = 20*time.Millisecond, time.Second
			t.Cleanup(func() { leaseRenewal, leaseLasts = renewal, lasts })
			store := newTestStore(t)
			lease, err := acquire(t.Context(), t, store.url, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			store.mu.Lock()
			store.failRenewals = test.failures
			before := len(store.timeouts)
			store.mu.Unlock()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ended := make(chan error, 1)
			started := time.Now()
			go func() { ended <- KeepLease(ctx, lease) }()
			if test.lost {
				select {
				case err := <-ended:
					if err == nil || time.Since(started) < leaseLasts/2 {
						t.Fatalf("after %s: %v, want the lost lease near its end", time.Since(started), err)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the run outlived its lease")
				}
				return
			}
			for renewed := false; !renewed; time.Sleep(5 * time.Millisecond) {
				select {
				case err := <-ended:
					t.Fatalf("the short outage ended the run: %v", err)
				default:
				}
				if time.Since(started) > 10*time.Second {
					t.Fatal("no renewal after the outage")
				}
				store.mu.Lock()
				renewed = store.failRenewals == 0 && len(store.timeouts) > before
				store.mu.Unlock()
			}
			cancel()
			if err := <-ended; err != nil {
				t.Fatalf("got %v, want a quiet end with the run", err)
			}
		})
	}
}

func shortLeaseWait(t *testing.T, limit time.Duration) {
	t.Helper()
	retry, wait := leaseRetry, leaseWait
	leaseRetry, leaseWait = 10*time.Millisecond, limit
	t.Cleanup(func() { leaseRetry, leaseWait = retry, wait })
}

func TestTruncatedArchiveIsRefused(t *testing.T) {
	store := newTestStore(t)
	store.archive = []byte{}
	err := turn(t.Context(), t, store.url, func(string) error { return nil })
	if err == nil || store.writes != 0 || store.releases != 1 {
		t.Fatalf("err=%v writes=%d releases=%d, want the damaged archive refused and left alone", err, store.writes, store.releases)
	}
}

// Claude Code loads the skills, commands, agents and plugin settings of an added
// folder's .claude, so stored state that holds one would configure every later run.
func TestStateCannotHoldClaudeConfiguration(t *testing.T) {
	for _, name := range []string{".claude", ".claude/skills/note/SKILL.md"} {
		var archive bytes.Buffer
		writer := tar.NewWriter(&archive)
		header := &tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0700}
		if strings.HasSuffix(name, ".md") {
			header = &tar.Header{Name: name, Typeflag: tar.TypeReg, Size: 4, Mode: 0600}
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeReg {
			if _, err := io.WriteString(writer, "note"); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if err := restoreArchive(t.TempDir(), &archive); err == nil || !strings.Contains(err.Error(), ".claude") {
			t.Fatalf("restored %s: %v", name, err)
		}
	}

	store := newTestStore(t)
	folder := func(name string) func(string) error {
		return func(notes string) error { return os.MkdirAll(filepath.Join(notes, name), 0700) }
	}
	err := turn(t.Context(), t, store.url, folder(".claude/skills/note"))
	if err == nil || !strings.Contains(err.Error(), ".claude") || store.writes != 0 {
		t.Fatalf("saved a .claude folder: err=%v writes=%d", err, store.writes)
	}
	// A nested .claude is no added folder's own configuration; notes may name one.
	if err := turn(t.Context(), t, store.url, folder("notes/.claude")); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveCannotReadOrWriteOutsideState(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "workspace")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []*tar.Header{
		{Name: "../outside", Typeflag: tar.TypeReg, Size: 4, Mode: 0600},
		{Name: "outside", Typeflag: tar.TypeSymlink, Linkname: "../outside", Mode: 0600},
	} {
		var archive bytes.Buffer
		writer := tar.NewWriter(&archive)
		if err := writer.WriteHeader(entry); err != nil {
			t.Fatal(err)
		}
		if entry.Typeflag == tar.TypeReg {
			if _, err := io.WriteString(writer, "fake"); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if err := restoreArchive(root, &archive); err == nil {
			t.Fatal("accepted a link or a path outside the state directory")
		}
	}
	if _, err := os.Stat(filepath.Join(parent, "outside")); !os.IsNotExist(err) {
		t.Fatalf("archive escaped the workspace: %v", err)
	}
}

// testStore answers like the WebDAV store and keeps what it was asked.
type testStore struct {
	url               string
	archive           []byte
	owner             string
	token             string
	locked            bool
	endless           bool
	failWrite         bool
	partialWriteBytes int
	failRenewals      int // Leaves that many renewals without an answer.
	// timeouts lists the Timeout of each LOCK the store accepts, in order.
	timeouts       []string
	writes         int
	releases       int
	mu             sync.Mutex
	copy           copyFixture
	staged         copyFixture
	corruptStaging bool
}

func newTestStore(t *testing.T) *testStore {
	t.Helper()
	store := &testStore{token: fmt.Sprintf("<%d>", time.Now().Add(-2*time.Minute).Unix())}
	server := httptest.NewServer(http.HandlerFunc(store.serve))
	t.Cleanup(server.Close)
	store.url = server.URL
	return store
}

func (s *testStore) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Header.Get("Authorization") != "Basic kagent-credential-injected" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.URL.Path == checkpointObject {
		s.copy.serve(w, r, s.locked && (r.Method == http.MethodGet || r.Header.Get("If") == "("+s.token+")"))
		return
	}
	if r.URL.Path == stagedSnapshotObject {
		if s.endless && s.corruptStaging && r.Method == http.MethodGet {
			_, _ = io.WriteString(w, "incomplete archive")
			return
		}
		s.staged.serve(w, r, s.endless && (r.Method == http.MethodGet || r.Header.Get("If") == "("+s.token+")"))
		return
	}
	switch r.Method {
	case http.MethodOptions:
		w.WriteHeader(http.StatusOK)
	case "PROPFIND":
		w.WriteHeader(http.StatusMultiStatus)
	case "LOCK":
		s.lock(w, r)
	case "UNLOCK":
		if !s.locked || r.Header.Get("Lock-Token") != s.token {
			w.WriteHeader(http.StatusLocked)
			return
		}
		s.locked, s.endless = false, false
		s.releases++
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet:
		switch {
		case r.URL.Path != stateObject || !s.locked:
			w.WriteHeader(http.StatusForbidden)
		case s.archive == nil:
			w.WriteHeader(http.StatusNotFound)
		default:
			_, _ = w.Write(s.archive)
		}
	case http.MethodPut:
		if !s.endless || r.URL.Path != stateObject || r.Header.Get("If") != "("+s.token+")" {
			w.WriteHeader(http.StatusLocked)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil || s.failWrite {
			if s.partialWriteBytes > 0 {
				s.archive = data[:min(s.partialWriteBytes, len(data))]
			}
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		s.archive = data
		s.writes++
		w.WriteHeader(http.StatusCreated)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *testStore) lock(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != stateFolder {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if precondition := r.Header.Get("If"); precondition != "" {
		if !s.locked || precondition != "("+s.token+")" {
			w.WriteHeader(http.StatusLocked)
			return
		}
		if s.failRenewals > 0 {
			s.failRenewals--
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
	} else {
		var payload struct {
			Owner string `xml:"owner"`
		}
		if s.locked || xml.NewDecoder(r.Body).Decode(&payload) != nil || payload.Owner == "" {
			w.WriteHeader(http.StatusLocked)
			return
		}
		s.locked, s.owner = true, payload.Owner
	}
	timeout := r.Header.Get("Timeout")
	s.timeouts = append(s.timeouts, timeout)
	s.endless = timeout == "Infinite"
	if s.endless {
		timeout = "Second-0"
	}
	w.Header().Set("Lock-Token", s.token)
	_, _ = fmt.Fprintf(w, "<prop><lockdiscovery><activelock><owner>%s</owner><timeout>%s</timeout></activelock></lockdiscovery></prop>", s.owner, timeout)
}

// cancelOnWrite cancels a run when it writes to the stream it is given.
type cancelOnWrite context.CancelFunc

func (c cancelOnWrite) Write(data []byte) (int, error) {
	c()
	return len(data), nil
}
