package work

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/devantler-tech/kturbine/cascade"
)

// Merged gets a merged change that is to be tried again: its Tree is the finished change.
// The caller removes the directory Dir names.
func (s *Store) Merged(ctx context.Context, task cascade.Task) (_ *Work, err error) {
	id := taskID.FindStringSubmatch(task.ID)
	if id == nil || task.Repeat == nil {
		return nil, fmt.Errorf("task %q names no merged change", task.ID)
	}
	dir, err := os.MkdirTemp(s.Dir, "work-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(dir))
		}
	}()
	w := &Work{Repo: id[1], Issue: id[2], Repeat: true, dir: dir}
	if err := s.clone(ctx, w, task.Repeat); err != nil {
		return nil, err
	}
	tree, err := w.Git(ctx, "rev-parse", task.Repeat.Held.Commit+"^{tree}")
	if err != nil {
		return nil, err
	}
	w.Tree = strings.TrimSpace(string(tree))
	files, err := w.Differ(ctx, w.Tree)
	if err != nil {
		return nil, err
	}
	// Nobody could solve it: a module file may not change here.
	for _, file := range files {
		if guarded.MatchString(file) || strings.HasSuffix(file, "go.sum") {
			return nil, fmt.Errorf("the merged change touches %s, which an agent may not", file)
		}
	}
	return w, nil
}

// Dir is the work's own directory.
func (w *Work) Dir() string { return w.dir }

// Differ lists the files in which a tree differs from the base, without the deleted ones.
func (w *Work) Differ(ctx context.Context, tree string) ([]string, error) {
	raw, err := w.Git(ctx, "diff-tree", "-r", "-z", "--no-renames", "--diff-filter=d", "--name-only", w.Base, tree)
	return split(raw), err
}

func split(raw []byte) []string {
	return slices.DeleteFunc(strings.Split(string(raw), "\x00"), func(s string) bool { return s == "" })
}

// Judged returns a tree as the held-back tests judge it. Every _test.go file is as it was at
// the base, whatever the agent did to it, and then the held-back ones go in. All other
// files stay as they are in the tree.
func (w *Work) Judged(ctx context.Context, tree string, held cascade.HeldBack) (string, error) {
	raw, err := w.Git(ctx, "diff-tree", "-r", "-z", "--no-renames", "--raw", "--no-abbrev", tree, w.Base)
	if err != nil {
		return "", err
	}
	var index strings.Builder
	for fields := split(raw); len(fields) > 1; fields = fields[2:] {
		if test.MatchString(fields[1]) {
			was := strings.Fields(fields[0]) // the modes and IDs of both sides; mode 0 removes the file
			index.WriteString(was[1] + " " + was[3] + "\t" + fields[1] + "\x00")
		}
	}
	raw, err = w.Git(ctx, append([]string{"ls-tree", "-z", held.Commit, "--"}, held.Files...)...)
	if err != nil {
		return "", err
	}
	if found := split(raw); len(found) != len(held.Files) || len(found) == 0 {
		return "", fmt.Errorf("the merged change has %d of the %d files with its tests", len(found), len(held.Files))
	}
	index.Write(raw)
	if _, err := w.Git(ctx, "read-tree", tree); err != nil {
		return "", err
	}
	// With --replace a directory with the name of a test makes room for the test.
	if _, err := run(ctx, w.dir, strings.NewReader(index.String()), "--git-dir="+w.git(), "update-index", "--replace", "-z", "--index-info"); err != nil {
		return "", err
	}
	raw, err = w.Git(ctx, "write-tree")
	return strings.TrimSpace(string(raw)), err
}
