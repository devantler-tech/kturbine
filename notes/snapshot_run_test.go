package notes

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newSnapshotRunStore(t *testing.T) (*Store, *testStore) {
	t.Helper()
	fixture := newTestStore(t)
	store, err := New(fixture.url)
	if err != nil {
		t.Fatal(err)
	}
	return store, fixture
}

func TestRunSnapshotRestoresAndSavesWithShortLeases(t *testing.T) {
	store, fixture := newSnapshotRunStore(t)
	scratch := t.TempDir()
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	if err := turn(t.Context(), t, fixture.url, func(folder string) error {
		return os.WriteFile(filepath.Join(folder, "notes"), []byte("old notes"), 0600)
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.RunSnapshot(t.Context(), scratch, io.Discard, func(string) error {
		t.Error("a successful save should not ask for recovery")
		return os.ErrInvalid
	}, func(ctx context.Context, workspace string) (bool, error) {
		if want := filepath.Join(scratch, "memory"); workspace != want {
			t.Fatalf("workspace = %q, want %q", workspace, want)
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
	if got := notesOf(t, filepath.Join(scratch, "memory")); got != "new notes" {
		t.Fatalf("caller-owned workspace contains %q, want new notes", got)
	}
	entries, err := os.ReadDir(temp)
	if err != nil || len(entries) != 0 {
		t.Fatalf("process temporary directory should stay empty: %v, %v", entries, err)
	}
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
			scratch := t.TempDir()
			err := store.RunSnapshot(t.Context(), scratch, io.Discard, func(string) error {
				t.Error("a failed turn should not ask for recovery")
				return os.ErrInvalid
			}, func(_ context.Context, workspace string) (bool, error) {
				if err := os.WriteFile(filepath.Join(workspace, "notes"), []byte("unfinished change"), 0600); err != nil {
					return false, err
				}
				return test.success, test.err
			})
			if !errors.Is(err, test.err) {
				t.Fatalf("run returned %v, want %v", err, test.err)
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if fixture.writes != 0 || fixture.staged.data != nil || fixture.locked {
				t.Fatal("a failed turn staged or published notes, or left the store lease held")
			}
		})
	}
}

func TestRunSnapshotReportsUnconfirmedRecovery(t *testing.T) {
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
			scratch := t.TempDir()
			var workspace, recoveryArchive string
			err := store.RunSnapshot(t.Context(), scratch, io.Discard, func(archive string) error {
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

func TestInterruptedSnapshotLeavesOnlyCallerOwnedScratch(t *testing.T) {
	const worker = "snapshot-test-worker"
	args := os.Args
	if len(args) >= 4 && args[len(args)-3] == worker {
		runInterruptedSnapshotWorker(t, args[len(args)-2], args[len(args)-1])
		return
	}

	_, fixture := newSnapshotRunStore(t)
	scratch := t.TempDir()
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(
		ctx, executable, "-test.run=^TestInterruptedSnapshotLeavesOnlyCallerOwnedScratch$",
		"--", worker, fixture.url, scratch,
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready, readErr := bufio.NewReader(stdout).ReadString('\n')
	killErr := cmd.Process.Kill()
	_ = cmd.Wait()
	if readErr != nil || ready != "ready\n" || killErr != nil {
		t.Fatalf("snapshot worker did not reach the interruption point: %q, read %v, kill %v", ready, readErr, killErr)
	}

	if got := notesOf(t, filepath.Join(scratch, "memory")); got != "interrupted notes" {
		t.Fatalf("caller-owned workspace contains %q, want interrupted notes", got)
	}
	entries, err := os.ReadDir(temp)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the interrupted turn left unexpected temporary files: %v, %v", entries, err)
	}
}

func runInterruptedSnapshotWorker(t *testing.T, url, scratch string) {
	t.Helper()
	store, err := New(url)
	if err != nil {
		t.Fatal(err)
	}
	err = store.RunSnapshot(t.Context(), scratch, io.Discard, func(string) error {
		return os.ErrInvalid
	}, func(ctx context.Context, workspace string) (bool, error) {
		if err := os.WriteFile(filepath.Join(workspace, "notes"), []byte("interrupted notes"), 0600); err != nil {
			return false, err
		}
		if _, err := io.WriteString(os.Stdout, "ready\n"); err != nil {
			return false, err
		}
		<-ctx.Done()
		return false, ctx.Err()
	})
	t.Fatalf("the worker exited before it was killed: %v", err)
}
