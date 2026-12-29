package checks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/work"
)

var (
	commit  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	folder  = regexp.MustCompile(`^\.(/[A-Za-z0-9._/-]*)?$`)
	oneTest = regexp.MustCompile(`^(Test|Example|Fuzz)[A-Za-z0-9_]*$`)
)

// Complete says what is wrong with a repeated task before anything is spent on it.
func Complete(r cascade.Repeat) error {
	if !commit.MatchString(r.Base) || !commit.MatchString(r.Held.Commit) || r.Base == r.Held.Commit {
		return errors.New("base and held.commit need the full IDs of two commits")
	}
	if len(r.Held.Files) == 0 || len(r.Check) == 0 {
		return errors.New("it needs held.files and check")
	}
	for i, file := range r.Held.Files {
		if !strings.HasSuffix(file, "_test.go") || path.Clean("/"+file) != "/"+file || slices.Contains(r.Held.Files[:i], file) {
			return fmt.Errorf("held.files: %q is no path of a Go test, or is there twice", file)
		}
	}
	if r.Dir != "" && r.Dir != "." && (!folder.MatchString("./"+r.Dir) || path.Clean("/"+r.Dir) != "/"+r.Dir) {
		return fmt.Errorf("dir: %q is no folder of the repository", r.Dir)
	}
	for _, at := range r.Check {
		if !folder.MatchString(at) || slices.Contains(strings.Split(at, "/"), "..") {
			return fmt.Errorf("check: %q is no package of the module, such as ./pkg", at)
		}
	}
	for _, name := range r.Skip {
		if !oneTest.MatchString(name) {
			return fmt.Errorf("skip: %q is no name of a whole test", name)
		}
	}
	return nil
}

// repeat lets the held-back tests judge a new try. When they fail, the merged change has to
// pass the same check: if it doesn't, the check is to blame and nobody has judged the try.
func (g *Gate) repeat(ctx context.Context, r cascade.Repeat, w *work.Work) (bool, string, error) {
	passed, said, err := g.judge(ctx, r, w, w.Tree)
	if err != nil || passed {
		return passed, "", err
	}
	merged, saidMerged, err := g.judge(ctx, r, w, r.Held.Commit+"^{tree}")
	if err != nil {
		return false, "", err
	}
	if !merged {
		return false, "", fmt.Errorf("the check also fails with the merged change: %s", saidMerged)
	}
	return false, said, nil
}

func (g *Gate) judge(ctx context.Context, r cascade.Repeat, w *work.Work, tree string) (bool, string, error) {
	tree, err := w.Judged(ctx, tree, r.Held)
	if err != nil {
		return false, "", err
	}
	plan, err := repeatPlan(ctx, r, w, tree)
	if err != nil {
		return false, "", err
	}
	return g.run(ctx, plan, w, tree, r.Modules)
}

// Download writes the Go modules that a repeated task needs to a tar file. The agent and
// every check get the same ones.
func (g *Gate) Download(ctx context.Context, r cascade.Repeat, merged *work.Work, to string) (err error) {
	tree, err := merged.Judged(ctx, merged.Tree, r.Held)
	if err != nil {
		return err
	}
	plan, err := repeatPlan(ctx, r, merged, tree)
	if err != nil {
		return err
	}
	files, err := source(ctx, plan, merged, tree)
	if err != nil {
		return err
	}
	// The agent receiving a repeat can use BusyBox even when fetch uses GNU tar.
	plan.Fetch += "\n" + writableDirs
	if g.Cluster != nil {
		dir, done, err := g.Cluster.place(ctx, files)
		if err != nil {
			return err
		}
		return errors.Join(g.Cluster.fetch(ctx, plan, filepath.Join(dir, "source"), to), done())
	}
	id, end, err := g.container(ctx, plan, files, "")
	defer func() { err = errors.Join(err, end()) }()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	said, _, err := g.dockerTo(ctx, nil, out, "exec", id, "sh", "-ec", "cd /home/check && tar -cf - *")
	if err = errors.Join(err, out.Close()); err != nil {
		return fmt.Errorf("copy the modules: %w: %s", err, said)
	}
	return nil
}

// repeatPlan tests only the packages the task names. Any public Go repository will do, because
// nothing but these packages has to work without network.
func repeatPlan(ctx context.Context, r cascade.Repeat, w *work.Work, tree string) (Plan, error) {
	changed, err := w.Differ(ctx, tree)
	if err != nil {
		return Plan{}, err
	}
	var format []string
	for _, file := range changed {
		if strings.HasSuffix(file, ".go") {
			format = append(format, quote("./"+file))
		}
	}
	skip := ""
	if len(r.Skip) > 0 {
		skip = "-skip " + quote("^("+strings.Join(r.Skip, "|")+")$") + " "
	}
	plan := GoPlan(20 * time.Minute)
	// Fetch deletes the unpacked copies, and can't do that in read-only directories.
	plan.Env["GOFLAGS"] += " -modcacherw"
	plan.Check = "export GOPROXY=off\n"
	if len(format) > 0 {
		names := strings.Join(format, " ")
		plan.Check += `test -z "$(gofmt -l ` + names + `)" || { gofmt -d ` + names + "; exit 1; }\n"
	}
	var names []string
	for _, at := range r.Check {
		names = append(names, quote(at))
	}
	enter, packages := "cd "+quote("./"+r.Dir)+"\n", strings.Join(names, " ")
	// It runs nothing of the repository, and gets only what these packages import. The unpacked
	// copies are several times the size, and Go makes them again without network.
	plan.Fetch = enter + "go list -deps -test " + packages + ` >/dev/null
mkdir -p "$GOPATH/pkg/mod"
find "$GOPATH/pkg/mod" -mindepth 1 -maxdepth 1 ! -name cache -exec rm -rf {} +`
	plan.Check += enter + "go vet " + packages + "\ngo test -count=1 " + skip + packages
	return plan, nil
}

// quote makes one word of a text for the shell.
func quote(text string) string { return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'" }
