package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/devantler-tech/kturbine/budget"
)

// Build the empty state beside its destination. Only the rename makes it
// available to a running engine. The parent lock ends even on a hard stop.
func (c config) create(ctx context.Context) (err error) {
	state := filepath.Clean(c.State)
	parent := filepath.Dir(state)
	dir, err := os.Open(parent)
	if err != nil {
		return fmt.Errorf("check the parent directory for state %q: %w", state, err)
	}
	defer func() { _ = dir.Close() }()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("cannot lock %q for setup. Retry when other writers finish: %w", parent, err)
	}
	if _, err := os.Lstat(state); err == nil {
		return fmt.Errorf("state %q already exists. Check the directory before running without -create", state)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	c.State = filepath.Join(parent, "."+filepath.Base(state)+".kturbine-setup")
	if err := clearSetup(c.State); err != nil {
		return fmt.Errorf("check the interrupted setup at %q: %w", c.State, err)
	}
	if err := os.Mkdir(c.State, 0o700); err != nil {
		return fmt.Errorf("check write permission in %q: %w", parent, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, clearSetup(c.State))
		}
	}()
	for _, name := range []string{"claims", "notes", "work"} {
		if err := os.Mkdir(c.path(name), 0o700); err != nil {
			return err
		}
	}
	if err := budget.Create(c.path("money")); err != nil {
		return err
	}
	for name := range c.Lanes {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("setup interrupted. Retry -create: %w", err)
		}
		if err := budget.Create(c.path("runs-" + name)); err != nil {
			return fmt.Errorf("check the lane name and available space: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("setup interrupted. Retry -create: %w", err)
	}
	return os.Rename(c.State, state)
}

// Setup never writes content. Leave anything other than empty setup entries
// untouched, including symlinks, and never clean the actual state path.
func clearSetup(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return errors.New("expected a private setup directory")
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		switch name {
		case "claims", "notes", "work":
			if entry.IsDir() {
				children, err := os.ReadDir(filepath.Join(path, name))
				if err == nil && len(children) == 0 {
					continue
				}
			}
		default:
			if name == "money" || strings.HasPrefix(name, "runs-") {
				if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && info.Size() == 0 {
					continue
				}
			}
		}
		return fmt.Errorf("unexpected data at %q", name)
	}
	for _, entry := range entries {
		if err := os.Remove(filepath.Join(path, entry.Name())); err != nil {
			return err
		}
	}
	return os.Remove(path)
}
