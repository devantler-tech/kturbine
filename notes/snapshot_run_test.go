package notes

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newSnapshotRunStore(t *testing.T) (*Store, *testStore) {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	fixture := newTestStore(t)
	store, err := New(fixture.url)
	if err != nil {
		t.Fatal(err)
	}
	return store, fixture
}

func assertSnapshotScratchRemoved(t *testing.T, scratch string) {
	t.Helper()
	if scratch == "" {
		t.Fatal("the run did not receive a snapshot workspace")
	}
	if _, err := os.Stat(scratch); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("scratch directory after run: %v, want it removed", err)
	}
}

func TestRunSnapshotRestoresAndSavesWithShortLeases(t *testing.T) {
	store, fixture := newSnapshotRunStore(t)
	if err := turn(t.Context(), t, fixture.url, func(folder string) error {
		return os.WriteFile(filepath.Join(folder, "notes"), []byte("old notes"), 0600)
	}); err != nil {
		t.Fatal(err)
	}

	var scratch string
	if err := store.RunSnapshot(t.Context(), io.Discard, func(string) error {
		t.Error("a successful save should not ask for recovery")
		return os.ErrInvalid
	}, func(ctx context.Context, workspace string) (bool, error) {
		scratch = filepath.Dir(workspace)
		info, err := os.Stat(scratch)
		if err != nil {
			return false, err
		}
		if info.Mode().Perm()&0077 != 0 {
			t.Fatalf("scratch directory permissions = %o, want private", info.Mode().Perm())
		}
		if got := notesOf(t, workspace); got != "old notes" {
			t.Fatalf("restored notes = %q, want old notes", got)
		}
		fixture.mu.Lock()
		locked := fixture.locked
		fixture.mu.Unlock()
		if locked {
			t.Fatal("the snapshot still holds the store lease during the run")
		}
		if err := turn(ctx, t, fixture.url, func(folder string) error {
			return os.WriteFile(filepath.Join(folder, "intervening.md"), []byte("other turn"), 0600)
		}); err != nil {
			return false, err
		}
		return true, os.WriteFile(filepath.Join(workspace, "notes"), []byte("new notes"), 0600)
	}); err != nil {
		t.Fatal(err)
	}
	assertSnapshotScratchRemoved(t, scratch)
	assertRestoredNotes(t, store, map[string]string{"notes": "new notes", "intervening.md": "other turn"})
}

func TestRunSnapshotDiscardsFailedTurns(t *testing.T) {
	runErr := errors.New("turn ended with an error")
	for _, test := range []struct {
		name    string
		success bool
		err     error
	}{
		{name: "failed"},
		{name: "errored", err: runErr},
		{name: "success with error", success: true, err: runErr},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, fixture := newSnapshotRunStore(t)
			var scratch string
			err := store.RunSnapshot(t.Context(), io.Discard, func(string) error {
				t.Error("a failed turn should not ask for recovery")
				return os.ErrInvalid
			}, func(_ context.Context, workspace string) (bool, error) {
				scratch = filepath.Dir(workspace)
				if err := os.WriteFile(filepath.Join(workspace, "notes"), []byte("unfinished change"), 0600); err != nil {
					return false, err
				}
				return test.success, test.err
			})
			if !errors.Is(err, test.err) {
				t.Fatalf("run returned %v, want %v", err, test.err)
			}
			assertSnapshotScratchRemoved(t, scratch)
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if fixture.writes != 0 || fixture.staged.data != nil || fixture.locked {
				t.Fatal("a failed turn staged or published notes, or left the store lease held")
			}
		})
	}
}

func TestRunSnapshotKeepsScratchUntilRecoveryIsConfirmed(t *testing.T) {
	for _, test := range []struct {
		name      string
		retainErr error
	}{
		{name: "confirmed"},
		{name: "unconfirmed", retainErr: os.ErrPermission},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, fixture := newSnapshotRunStore(t)
			fixture.mu.Lock()
			fixture.failWrite = true
			fixture.mu.Unlock()
			recovered := t.TempDir()
			var workspace, recoveryArchive string
			err := store.RunSnapshot(t.Context(), io.Discard, func(archive string) error {
				recoveryArchive = archive
				file, err := os.Open(archive)
				if err != nil {
					return err
				}
				return errors.Join(restoreArchive(recovered, file), file.Close(), test.retainErr)
			}, func(_ context.Context, folder string) (bool, error) {
				workspace = folder
				return true, os.WriteFile(filepath.Join(folder, "notes"), []byte("unsaved notes"), 0600)
			})
			if err == nil || !strings.Contains(err.Error(), "save state") || recoveryArchive == "" {
				t.Fatalf("got %v with recovery archive %q, want a save error and recovery attempt", err, recoveryArchive)
			}
			if got := notesOf(t, recovered); got != "unsaved notes" {
				t.Fatalf("recovered notes = %q, want unsaved notes", got)
			}
			if test.retainErr == nil {
				if errors.Is(err, ErrPrivateRetention) {
					t.Fatalf("confirmed recovery returned a retention error: %v", err)
				}
				assertSnapshotScratchRemoved(t, filepath.Dir(workspace))
				return
			}
			if !errors.Is(err, ErrPrivateRetention) || !errors.Is(err, test.retainErr) {
				t.Fatalf("got %v, want the recovery error and a signal to keep the workspace", err)
			}
			if _, err := os.Stat(recoveryArchive); err != nil {
				t.Fatalf("unconfirmed recovery archive is unavailable: %v", err)
			}
			if got := notesOf(t, workspace); got != "unsaved notes" {
				t.Fatalf("retained workspace notes = %q, want unsaved notes", got)
			}
		})
	}
}
