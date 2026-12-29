package work

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLeftProtectsUnsettledDraft(t *testing.T) {
	for _, name := range []string{"read error", "partial metadata", "only branch note", "missing root", "brackets"} {
		t.Run(name, func(t *testing.T) {
			base := filepath.Join(t.TempDir(), "state[1]")
			s := Store{Dir: base}
			if name != "brackets" {
				s.Dir = filepath.Join(t.TempDir(), "state")
			}
			if name == "missing root" {
				if _, err := s.Left(); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing workspace root went unnoticed: %v", err)
				}
				return
			}
			path := filepath.Join(s.Dir, "work-1")
			if err := os.MkdirAll(path, 0700); err != nil {
				t.Fatal(err)
			}
			note := filepath.Join(path, "opening.json")
			if err := os.WriteFile(note, []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			meta := filepath.Join(path, "work.json")
			switch name {
			case "read error":
				if err := os.Mkdir(meta, 0700); err != nil {
					t.Fatal(err)
				}
			case "partial metadata":
				if err := os.WriteFile(meta, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if name != "brackets" {
				if _, err := s.Left(); err == nil {
					t.Error("could not rule out a draft but recovery continued")
				}
				if _, err := os.Stat(note); err != nil {
					t.Fatal("discarded the only branch note", err)
				}
				if err := os.Remove(meta); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
			}
			if err := Save(path, "work.json", []byte(`{"repo":"o/r","issue":"1","tree":"t"}`)); err != nil {
				t.Fatal(err)
			}
			if left, err := s.Left(); err != nil || len(left["o/r#1"]) != 1 {
				t.Fatalf("cannot retry: %v %v", left, err)
			}
		})
	}
}

// A failed unlink in a nested directory leaves some of the workspace.
// The opening note must already be gone, whatever order RemoveAll uses.
func TestStopRemovingRecordedDraft(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	dir := filepath.Join(s.Dir, "work-1")
	child := filepath.Join(dir, "git")
	if err := os.MkdirAll(child, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"work.json", "opening.json", "git/value"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(child, 0500); err != nil {
		t.Fatal(err)
	}
	err := Discard(dir)
	if err != nil {
		if err := os.Chmod(child, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "opening.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("draft evidence outlived its workspace")
	}
	for range 2 {
		if left, err := s.Left(); err != nil || len(left) != 0 {
			t.Fatalf("discard was mistaken for unsettled work: %v %v", left, err)
		}
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("settled workspace remains")
	}
}
