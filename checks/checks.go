// Package checks runs a repository's own checks on finished work. The work was
// written by a model, so it runs in a container without network or credentials.
package checks

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/work"
)

// Plan is the reviewed way to check one repository.
type Plan struct {
	Image string // with its digest
	// Fetch downloads what the checks need. It has network, so it must not run
	// anything the repository contains.
	Fetch string
	// Check decides. It has no network.
	Check string
	// Env is set for both. HOME is /home/check, which Fetch may fill.
	Env   map[string]string
	Limit time.Duration
}

// Gate implements cascade.Gate.
type Gate struct {
	Plans map[string]Plan // by repository
	// Cluster runs the checks as Pods. Without it, Docker does.
	Cluster *Cluster
	// Docker is the command that runs containers.
	Docker string
	Memory string
	// CPUs bounds one container. Each check needs its share, however many run at once.
	CPUs string
	// Label marks the containers, so a leftover can be found.
	Label string
}

const (
	maxEvidence = 12 << 10
	// prepare bounds everything before the checks begin.
	prepare = 20 * time.Minute
)

// Check runs the plan on the work. When it fails, it runs once more without the
// change: if that fails too, the change is not to blame and nobody has judged it.
func (g *Gate) Check(ctx context.Context, task cascade.Task, workspace string) (bool, string, error) {
	w, err := work.Load(workspace)
	if err != nil {
		return false, "", err
	}
	if w.Problem != "" {
		return false, w.Problem, nil
	}
	plan, exists := g.Plans[w.Repo]
	if !exists || w.Repo+"#"+w.Issue != task.ID {
		return false, "", fmt.Errorf("there are no checks for %s", task.ID)
	}
	passed, said, err := g.run(ctx, plan, w, w.Tree)
	if err != nil || passed {
		return passed, "", err
	}
	before, saidBefore, err := g.run(ctx, plan, w, w.Base+"^{tree}")
	if err != nil {
		return false, "", err
	}
	if !before {
		return false, "", fmt.Errorf("the checks also fail without the change: %s", saidBefore)
	}
	return false, said, nil
}

// Clean removes the containers an earlier process left. Call it before the first check.
func (g *Gate) Clean(ctx context.Context) error {
	if g.Cluster != nil {
		return g.Cluster.clean(ctx)
	}
	left, _, err := g.docker(ctx, nil, "ps", "--all", "--quiet", "--filter", "label="+g.Label)
	if err != nil || strings.TrimSpace(left) == "" {
		return err
	}
	out, _, err := g.docker(ctx, nil, append([]string{"rm", "--force"}, strings.Fields(left)...)...)
	if err != nil {
		return fmt.Errorf("remove old containers: %w: %s", err, out)
	}
	return nil
}

func (g *Gate) run(ctx context.Context, plan Plan, w *work.Work, tree string) (passed bool, said string, err error) {
	if plan.Limit <= 0 || !strings.Contains(plan.Image, "@sha256:") {
		return false, "", errors.New("a plan needs a time limit and an image with its digest")
	}
	files, err := w.Git(ctx, "archive", "--format=tar", tree)
	if err != nil {
		return false, "", err
	}
	if g.Cluster != nil {
		return g.Cluster.run(ctx, plan, files)
	}
	id := "kturbine-check-" + strings.ToLower(rand.Text())
	args := []string{
		"create", "--name", id, "--rm", "--network", "bridge", "--user", "65532:65532", "--cap-drop", "ALL", "--read-only", "--security-opt", "no-new-privileges",
		"--pids-limit", "2048", "--memory", g.Memory, "--memory-swap", g.Memory, "--cpus", g.CPUs, "--label", g.Label,
		"--tmpfs", "/tmp:exec,mode=1777", "--tmpfs", "/home/check:exec,mode=1777", "--tmpfs", "/work:exec,mode=1777",
		"--workdir", "/work", "--env", "HOME=/home/check",
	}
	for name, value := range plan.Env {
		args = append(args, "--env", name+"="+value)
	}
	// The container only waits. Everything else runs in it with exec. It ends and goes
	// away by itself, also when the engine has died.
	life := prepare + plan.Limit + 10*time.Minute
	args = append(args, "--entrypoint", "sleep", plan.Image, fmt.Sprint(int(life.Seconds())))
	defer func() {
		late, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer stop()
		if out, _, gone := g.docker(late, nil, "rm", "--force", id); gone != nil && !strings.Contains(out, "No such container") {
			err = errors.Join(err, fmt.Errorf("remove the container: %w: %s", gone, out))
		}
	}()
	ready, stop := context.WithTimeout(ctx, prepare)
	defer stop()
	for _, step := range []struct {
		what string
		in   io.Reader
		args []string
	}{
		{"create", nil, args},
		{"start", nil, []string{"start", id}},
		{"copy", bytes.NewReader(files), []string{"exec", "--interactive", id, "tar", "-xf", "-", "-C", "/work"}},
		{"fetch", nil, []string{"exec", id, "sh", "-ec", plan.Fetch}},
		{"cut the network", nil, []string{"network", "disconnect", "--force", "bridge", id}},
	} {
		if out, _, err := g.docker(ready, step.in, step.args...); err != nil {
			return false, "", fmt.Errorf("%s: %w: %s", step.what, err, out)
		}
	}
	limited, stop := context.WithTimeout(ctx, plan.Limit)
	defer stop()
	out, code, err := g.docker(limited, nil, "exec", id, "sh", "-ec", plan.Check)
	switch {
	case err == nil:
		return true, "", nil
	case ctx.Err() != nil:
		return false, "", ctx.Err()
	case limited.Err() != nil:
		return false, fmt.Sprintf("the checks did not end within %s\n%s", plan.Limit, out), nil
	case code < 1 || code == 125 || code == 126 || code == 127 || code == 137: // 137: killed, mostly for memory
		return false, "", fmt.Errorf("the checks did not run to their end: %w: %s", err, out)
	}
	// Docker also answers 1 when the container is gone. Only a living one has judged.
	alive, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	if gone, _, err := g.docker(alive, nil, "exec", id, "true"); err != nil {
		return false, "", fmt.Errorf("the container went away during the checks: %w: %s", err, gone)
	}
	return false, out, nil
}

// docker returns the end of what the command said.
func (g *Gate) docker(ctx context.Context, in io.Reader, args ...string) (string, int, error) {
	cmd := exec.CommandContext(ctx, g.Docker, args...)
	var out tail
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = in, &out, &out, time.Second
	err := cmd.Run()
	return strings.ToValidUTF8(string(out), "?"), cmd.ProcessState.ExitCode(), err
}

// tail keeps only the end, however much a check prints.
type tail []byte

func (t *tail) Write(p []byte) (int, error) {
	*t = append(*t, p...)
	if over := len(*t) - maxEvidence; over > 0 {
		*t = append((*t)[:0], (*t)[over:]...)
	}
	return len(p), nil
}
