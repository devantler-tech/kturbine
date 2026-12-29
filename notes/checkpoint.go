package notes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A run can die without a signal: its sandbox is killed at its memory limit, or its
// server is lost (devantler-tech/platform#8900). So while it works, it keeps a copy of
// its notes in the store.
//
// The copy is an object of its own, so a run under way never touches the last good
// notes. It names the notes it began with, and the next run takes it only while the
// store still holds those. A run that ends well saves newer notes, which makes the
// copy void.
const checkpointObject = stateFolder + "checkpoint.tar"

// A copy is taken only when the notes did not change since the last look, so it is
// not taken in the middle of an edit. That makes it at most two looks old, unless the
// run keeps writing.
var checkpointEvery = 10 * time.Minute

// A larger copy is neither saved nor read.
var checkpointLimit int64 = 256 << 20

const (
	checkpointTime = time.Minute
	// voidCheckpoint replaces a copy that no later run may take.
	voidCheckpoint = "void\n"
)

// Checkpoint is the copy of its notes that a run keeps in the store while it works.
type Checkpoint struct {
	lease  *Lease
	base   [sha256.Size]byte // the notes the store holds
	notice io.Writer
	saved  bool // the store may hold a copy that is not void
}

// Checkpoint gives the copy of a run that began with the notes of this digest (WriteArchive).
func (l *Lease) Checkpoint(base [sha256.Size]byte, notice io.Writer) *Checkpoint {
	return &Checkpoint{lease: l, base: base, notice: notice}
}

// Resume replaces the restored notes in workspace with the copy of a run that did not
// finish, if the store has one for these notes, and says whether it did. The copy is an
// extra: one that cannot be read is left out, and the run starts with the last good notes.
func (c *Checkpoint) Resume(ctx context.Context, workspace string) (bool, error) {
	source := *c.lease.store
	source.object = checkpointObject
	data, err := source.read(ctx, checkpointLimit)
	if err != nil {
		_, _ = fmt.Fprintf(c.notice, "lane-state: a copy of an unfinished run's notes could not be read, so it is left out: %v\n", err)
		c.saved = true // It may be there, and a later run could read it.
		return false, ctx.Err()
	}
	// A copy that is left out here could fit again if the notes ever have the same bytes as
	// before, so the end of this run makes that one void too.
	c.saved = len(data) > 0 && string(data) != voidCheckpoint
	archive, ours := bytes.CutPrefix(data, fmt.Appendf(nil, "%x\n", c.base))
	if !ours {
		return false, nil
	}
	workspace = filepath.Clean(workspace) // The copy is made beside it, not in it.
	copied := workspace + ".checkpoint"
	// An earlier run that was killed here left its half of the work behind.
	if err := errors.Join(os.RemoveAll(copied), os.Mkdir(copied, 0700)); err != nil {
		return false, err
	}
	if err := restoreArchive(copied, bytes.NewReader(archive)); err != nil {
		// The run died while it saved the copy. The last good notes are still there.
		_, _ = fmt.Fprintf(c.notice, "lane-state: the unfinished run's notes are not whole, so they are left out: %v\n", err)
		return false, os.RemoveAll(copied)
	}
	if err := errors.Join(os.RemoveAll(workspace), os.Rename(copied, workspace)); err != nil {
		return false, err
	}
	return true, nil
}

// Keep saves the copy until ctx ends, and never fails the run. The run began with the notes
// of the digest current. At every look it also calls look, for example to save a report that
// says how far the run came.
func (c *Checkpoint) Keep(ctx context.Context, workspace string, current [sha256.Size]byte, look func(context.Context) error) {
	archive := filepath.Join(filepath.Dir(filepath.Clean(workspace)), "checkpoint.tar")
	header := fmt.Appendf(nil, "%x\n", c.base)
	seen, kept := current, current
	every := time.NewTicker(checkpointEvery)
	defer every.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-every.C:
		}
		digest, err := writeArchiveWithPrefix(workspace, archive, header)
		if err == nil && digest == seen && digest != kept {
			// After a failure the store may hold either copy, so even notes that were kept
			// before are saved again.
			kept = [sha256.Size]byte{}
			if err = c.save(ctx, archive); err == nil {
				kept = digest
			}
		}
		seen = digest
		err = errors.Join(err, os.RemoveAll(archive), look(ctx))
		if err != nil && ctx.Err() == nil {
			_, _ = fmt.Fprintf(c.notice, "lane-state: the run goes on, but its state so far was not saved: %v\n", err)
		}
	}
}

func (c *Checkpoint) save(ctx context.Context, archive string) (err error) {
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() > checkpointLimit {
		return fmt.Errorf("the notes are larger than the %d bytes a copy may have", checkpointLimit)
	}
	// The store may hold the copy even when the answer is lost.
	c.saved = true
	return c.put(ctx, io.NewSectionReader(file, 0, info.Size()))
}

// Void makes sure no later run takes the copy of a run that ended well.
func (c *Checkpoint) Void(ctx context.Context) error {
	if !c.saved {
		return nil
	}
	var err error
	for range 3 {
		void := strings.NewReader(voidCheckpoint)
		if err = c.put(ctx, io.NewSectionReader(void, 0, void.Size())); err == nil || ctx.Err() != nil {
			break
		}
	}
	return err
}

func (c *Checkpoint) put(ctx context.Context, body *io.SectionReader) error {
	ctx, cancel := context.WithTimeout(ctx, checkpointTime)
	defer cancel()
	target := *c.lease.store
	target.object = checkpointObject
	lease := *c.lease
	lease.store = &target
	return lease.put(ctx, body, "application/octet-stream")
}
