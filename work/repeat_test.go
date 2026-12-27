package work

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devantler-tech/kturbine/cascade"
)

// merged makes a repository with a change that is merged, and one that came after it.
func merged(t *testing.T) (origin string, repeat *cascade.Repeat) {
	t.Helper()
	origin = t.TempDir()
	git(t, origin, "init", "-q", "-b", "main")
	put(t, origin, "a.go", "package a // broken\n", 0o644)
	put(t, origin, "a_test.go", "package a // old test\n", 0o644)
	put(t, origin, "b_test.go", "package a // another test\n", 0o644)
	git(t, origin, "add", ".")
	git(t, origin, "commit", "-qm", "before")
	base := strings.TrimSpace(git(t, origin, "rev-parse", "HEAD"))
	put(t, origin, "a.go", "package a // fixed\n", 0o644)
	put(t, origin, "a_test.go", "package a // held back\n", 0o644)
	put(t, origin, "sub/new_test.go", "package sub // held back too\n", 0o644)
	git(t, origin, "add", ".")
	git(t, origin, "commit", "-qm", "merged")
	commit := strings.TrimSpace(git(t, origin, "rev-parse", "HEAD"))
	put(t, origin, "later", "later\n", 0o644)
	git(t, origin, "add", ".")
	git(t, origin, "commit", "-qm", "later")
	return origin, &cascade.Repeat{Base: base, Held: cascade.HeldBack{Commit: commit, Files: []string{"a_test.go", "sub/new_test.go"}}}
}

// files reads a whole tree as "name=text" lines.
func files(t *testing.T, w *Work, tree string) string {
	t.Helper()
	names, err := w.Git(t.Context(), "ls-tree", "-r", "--name-only", tree)
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, name := range strings.Fields(string(names)) {
		raw, err := w.Git(t.Context(), "cat-file", "blob", tree+":"+name)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, name+"="+strings.TrimSpace(strings.TrimPrefix(string(raw), "package ")))
	}
	return strings.Join(all, "\n")
}

func TestARepeatIsJudgedByTheHeldBackTests(t *testing.T) {
	origin, repeat := merged(t)
	store := &Store{Dir: t.TempDir(), URL: func(string) string { return "file://" + origin }, MaxLines: 50, MaxFiles: 9}
	task := cascade.Task{ID: "o/r#1", Repeat: repeat}

	// The agent changes both tests and adds one, at a held-back path and beside it, and a helper.
	dir := filepath.Join(t.TempDir(), "copy")
	git(t, origin, "clone", "-q", origin, dir)
	git(t, dir, "checkout", "-q", repeat.Base)
	put(t, dir, "a.go", "package a // by the agent\n", 0o644)
	put(t, dir, "a_test.go", "package a // weakened\n", 0o644)
	put(t, dir, "b_test.go", "package a // weakened\n", 0o644)
	put(t, dir, "z_test.go", "package a // ends every run\n", 0o644)
	put(t, dir, "sub/new_test.go/x.go", "package x\n", 0o644)
	put(t, dir, "helper.go", "package a // helper\n", 0o644)
	git(t, dir, "add", ".")
	at, err := store.Collect(t.Context(), task, answer(git(t, dir, "diff", "--cached")))
	if err != nil {
		t.Fatal(err)
	}
	w, err := Load(at)
	if err != nil || w.Problem != "" || w.Base != repeat.Base {
		t.Fatalf("%+v %v", w, err)
	}
	tree, err := w.Judged(t.Context(), w.Tree, repeat.Held)
	if err != nil {
		t.Fatal(err)
	}
	want := "a.go=a // by the agent\na_test.go=a // held back\nb_test.go=a // another test\nhelper.go=a // helper\nsub/new_test.go=sub // held back too"
	if got := files(t, w, tree); got != want {
		t.Fatalf("judged\n%s\nwanted\n%s", got, want)
	}
	if finished, err := store.Left(); err != nil || len(finished) != 0 {
		t.Fatalf("a repeat could lead to a draft: %v %v", finished, err)
	}

	change, err := store.Merged(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	if got := files(t, change, change.Tree); !strings.Contains(got, "a.go=a // fixed") || strings.Contains(got, "later") {
		t.Fatalf("the merged change is\n%s", got)
	}
	if got := files(t, change, change.Base); got != "a.go=a // broken\na_test.go=a // old test\nb_test.go=a // another test" {
		t.Fatalf("the agent would start from\n%s", got)
	}
	missing := repeat.Held
	missing.Files = []string{"a_test.go", "none_test.go"}
	if _, err := w.Judged(t.Context(), w.Tree, missing); err == nil {
		t.Fatal("it judged without one of the held-back tests")
	}
}

func TestNobodyCouldRepeatAModuleChange(t *testing.T) {
	origin, repeat := merged(t)
	put(t, origin, "go.sum", "x\n", 0o644)
	git(t, origin, "add", ".")
	git(t, origin, "commit", "-qm", "module")
	repeat.Held.Commit = strings.TrimSpace(git(t, origin, "rev-parse", "HEAD"))
	store := &Store{Dir: t.TempDir(), URL: func(string) string { return "file://" + origin }}
	if _, err := store.Merged(t.Context(), cascade.Task{ID: "o/r#1", Repeat: repeat}); err == nil || !strings.Contains(err.Error(), "go.sum") {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(store.Dir); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}
