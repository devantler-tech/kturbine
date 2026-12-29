package notes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const stagedSnapshotObject = stateFolder + "next-state.tar"

// ErrPrivateRetention means the caller must keep the scratch directory for recovery.
var ErrPrivateRetention = errors.New("private archive retention is unconfirmed")

var errRecoveryRequired = errors.New("private archive recovery is required")

// Snapshot holds one turn's private working notes and the baseline to reconcile against.
type Snapshot struct {
	store    *Store
	baseline string
	working  string
	digest   [sha256.Size]byte
}

// Workspace is the directory the agent can change during its turn.
func (turn Snapshot) Workspace() string {
	return turn.working
}

// RunSnapshot restores private notes for a turn and saves them only when run
// reports success without an error. The store has no lease during the turn.
// If recovery is unconfirmed, it returns ErrPrivateRetention and leaves the
// private scratch directory in place.
func (s *Store) RunSnapshot(
	ctx context.Context,
	notice io.Writer,
	retain func(string) error,
	run func(context.Context, string) (bool, error),
) (err error) {
	if run == nil {
		return errors.New("snapshot turn is required")
	}
	if retain == nil {
		return errRecoveryRequired
	}
	scratch, err := os.MkdirTemp("", "lane-memory.")
	if err != nil {
		return err
	}
	defer func() {
		if !errors.Is(err, ErrPrivateRetention) {
			err = errors.Join(err, os.RemoveAll(scratch))
		}
	}()

	turn, err := s.BeginSnapshot(ctx, scratch, notice)
	if err != nil {
		return fmt.Errorf("restore private snapshot: %w", err)
	}
	success, err := run(ctx, turn.Workspace())
	if !success || err != nil {
		return err
	}
	if err := turn.Save(ctx, notice, retain); err != nil {
		return err
	}
	return ctx.Err()
}

// BeginSnapshot restores the notes under a short lease and returns a working copy.
// The caller supplies and cleans up the private scratch directory.
func (s *Store) BeginSnapshot(ctx context.Context, scratch string, notice io.Writer) (Snapshot, error) {
	turn := Snapshot{
		store:    s,
		baseline: filepath.Join(scratch, "baseline"),
		working:  filepath.Join(scratch, "memory"),
	}
	for _, directory := range []string{turn.baseline, turn.working} {
		if err := os.Mkdir(directory, 0700); err != nil {
			return Snapshot{}, err
		}
	}
	if err := s.restoreSnapshot(ctx, turn.baseline, notice); err != nil {
		return Snapshot{}, err
	}
	archive := filepath.Join(scratch, "baseline.tar")
	digest, err := WriteArchive(turn.baseline, archive)
	if err != nil {
		return Snapshot{}, err
	}
	turn.digest = digest
	file, err := os.Open(archive)
	if err != nil {
		return Snapshot{}, err
	}
	if err := errors.Join(restoreArchive(turn.working, file), file.Close()); err != nil {
		return Snapshot{}, err
	}
	return turn, nil
}

func (s *Store) restoreSnapshot(ctx context.Context, target string, notice io.Writer) (err error) {
	lease, err := s.Acquire(ctx, notice)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, releaseArchiveLease(ctx, lease)) }()
	return s.Restore(ctx, target)
}

// Save reconciles a successful turn with the current notes. On failure retain
// receives a complete recovery archive when one exists. ErrPrivateRetention
// tells the caller to keep the scratch directory if recovery is unconfirmed.
func (turn Snapshot) Save(ctx context.Context, notice io.Writer, retain func(string) error) error {
	if turn.store == nil {
		return errors.New("private snapshot is not initialized")
	}
	if retain == nil {
		return errRecoveryRequired
	}
	scratch := filepath.Dir(turn.working)
	candidate := filepath.Join(scratch, "candidate.tar")
	updated, err := WriteArchive(turn.working, candidate)
	if err != nil {
		return errors.Join(ErrPrivateRetention, err)
	}
	if updated == turn.digest {
		return nil
	}
	recoveryArchive, err := turn.commit(ctx, scratch, notice)
	if err == nil {
		return nil
	}
	if recoveryArchive == "" {
		recoveryArchive = candidate
	}
	if retainErr := retain(recoveryArchive); retainErr != nil {
		return errors.Join(err, ErrPrivateRetention, retainErr)
	}
	return err
}

func (turn Snapshot) commit(ctx context.Context, scratch string, notice io.Writer) (_ string, err error) {
	latest := filepath.Join(scratch, "latest")
	if err := os.Mkdir(latest, 0700); err != nil {
		return "", err
	}
	lease, err := turn.store.Acquire(ctx, notice)
	if err != nil {
		return "", err
	}
	release := true
	defer func() {
		if release {
			err = errors.Join(err, releaseArchiveLease(ctx, lease))
		}
	}()
	if err := turn.store.Restore(ctx, latest); err != nil {
		return "", err
	}
	archive := filepath.Join(scratch, "commit.tar")
	digest := sha256.New()
	if err := writeReconciledArchive(turn.baseline, turn.working, latest, archive, digest); err != nil {
		return "", fmt.Errorf("reconcile private archive: %w", err)
	}
	// Withhold UNLOCK if either the fence or the canonical save has an uncertain outcome.
	release = false
	if _, err := lease.Refresh(ctx, "Infinite"); err != nil {
		return archive, fmt.Errorf("fence state save: %w", err)
	}
	release = true
	if err := lease.stageSnapshot(ctx, archive, hex.EncodeToString(digest.Sum(nil))); err != nil {
		return archive, fmt.Errorf("stage reconciled archive: %w", err)
	}
	release = false
	if err := lease.Save(ctx, archive); err != nil {
		return archive, fmt.Errorf("save state: %w", err)
	}
	release = true
	return archive, nil
}

// Keep a verified complete copy on the role store before replacing the canonical archive.
func (l *Lease) stageSnapshot(ctx context.Context, archive, want string) error {
	staging := *l.store
	staging.object = stagedSnapshotObject
	stageLease := *l
	stageLease.store = &staging
	if err := stageLease.Save(ctx, archive); err != nil {
		return err
	}
	digest, err := staging.candidateDigest(ctx)
	if err != nil {
		return fmt.Errorf("read staged archive: %w", err)
	}
	if digest != want {
		return errors.New("staged archive readback did not match the reconciled archive")
	}
	return nil
}
