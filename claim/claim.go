// Package claim takes tasks with agent-claim, the lock every lane shares, and
// keeps them while the engine needs them.
package claim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
)

// ErrLost ends the work on a task that another lane may have taken.
var ErrLost = errors.New("the claim on the task is lost")

// callLimit ends a script that hangs.
var callLimit = 5 * time.Minute

// lease is how long agent-claim protects a claim that nobody renews.
const lease = 2 * time.Hour

var (
	taskID = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_][A-Za-z0-9._-]*)#([1-9][0-9]*)$`)
	commit = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Claims are the tasks this engine holds. One directory belongs to one engine.
type Claims struct {
	dir   string
	run   func(repo string, args ...string) (commit string, code int, err error)
	every time.Duration
	lease time.Duration
	wall  func() int64 // the clock on the wall, in nanoseconds
	lock  *os.File

	// Close waits for every call that holds this for reading.
	use    sync.RWMutex
	closed bool

	mu   sync.Mutex
	held map[string]*held
}

// held is one claim. Its proof never changes, while every renewal makes a new
// commit. After an unclear answer more than one commit may be the live one.
type held struct {
	Repo    string   `json:"repo"`
	Issue   string   `json:"issue"`
	Commits []string `json:"commits"`

	mu   sync.Mutex
	safe atomic.Int64 // when the lease last began, on the clock on the wall
	lose context.CancelCauseFunc
	stop chan struct{} // closed when the claim is no longer renewed
	once sync.Once
}

func (c *Claims) newHeld() *held {
	h := &held{stop: make(chan struct{}), lose: func(error) {}}
	h.safe.Store(c.wall())
	return h
}

// Script runs agent-claim.sh with GitHub's API. A GitHub App's token lasts an
// hour, so token is asked before every call.
func Script(path string, token func(context.Context) (string, error)) func(repo string, args ...string) (string, int, error) {
	return Command(token, func(repo string) []string { return []string{"--transport", "api", "--repo", repo} }, "bash", path)
}

// Command runs agent-claim with the arguments that lead to a repository.
func Command(token func(context.Context) (string, error), where func(repo string) []string, command ...string) func(repo string, args ...string) (string, int, error) {
	return func(repo string, args ...string) (string, int, error) {
		// Not the task's own context: stopping halfway would leave a claim nobody knows.
		ctx, cancel := context.WithTimeout(context.Background(), callLimit)
		defer cancel()
		secret, err := token(ctx)
		if err == nil && secret == "" { // gh would look for another login
			err = errors.New("it is empty")
		}
		if err != nil {
			return "", 2, fmt.Errorf("agent-claim %s: no token: %w", args[0], err)
		}
		var out, said bytes.Buffer
		cmd := exec.CommandContext(ctx, command[0], slices.Concat(command[1:], args, where(repo))...)
		cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &out, &said, time.Second
		cmd.Env = append(os.Environ(), "GH_TOKEN="+secret)
		// A program the script started may not go on alone and move the claim.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		clean := func(b bytes.Buffer) string {
			return strings.TrimSpace(strings.ReplaceAll(b.String(), secret, "***"))
		}
		err = cmd.Run()
		if err == nil {
			return clean(out), 0, nil
		}
		code := 2
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 && ctx.Err() == nil {
			code = 1
		}
		return clean(out), code, fmt.Errorf("agent-claim %s: %w: %s", args[0], err, clean(said))
	}
}

// Open finds the claims an earlier process held and goes on renewing them. After
// the lanes have looked for their last sessions, FreeAll gives them back.
func Open(dir string, run func(repo string, args ...string) (string, int, error)) (*Claims, error) {
	return open(dir, run, 20*time.Minute, lease)
}

func open(dir string, run func(string, ...string) (string, int, error), every, lease time.Duration) (*Claims, error) {
	c := &Claims{dir: dir, run: run, every: every, lease: lease, held: map[string]*held{},
		wall: func() int64 { return time.Now().UnixNano() }}
	lock, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	c.lock = lock
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(fmt.Errorf("another engine uses the claims in %s: %w", dir, err), lock.Close())
	}
	if err := c.load(); err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	for proof, h := range c.held {
		c.keep(context.Background(), proof, h, true)
	}
	return c, nil
}

// Close ends all work and all renewing. It waits for a script that still runs, so
// the next process, which takes over the claims, finds the notes complete.
func (c *Claims) Close() error {
	c.use.Lock()
	defer c.use.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	for _, h := range c.held {
		h.end()
	}
	for _, h := range c.held {
		h.mu.Lock()
		defer h.mu.Unlock()
	}
	return c.lock.Close()
}

var errClosed = errors.New("the claims are closed")

func (c *Claims) load() error {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		// ReadDir sorts the staged note after the previous proof. A full
		// renewal can be the only way to retire the current claim.
		name, staged := strings.CutSuffix(entry.Name(), ".new")
		proof, ok := strings.CutSuffix(name, ".json")
		if !ok || staged && !commit.MatchString(proof) {
			continue
		}
		h := c.newHeld()
		path := filepath.Join(c.dir, entry.Name())
		raw, err := os.ReadFile(path)
		if err == nil && staged && !json.Valid(raw) {
			if err := os.Remove(path); err != nil {
				return err
			}
			continue
		}
		if err == nil {
			err = json.Unmarshal(raw, h)
		}
		if err == nil && (!taskID.MatchString(h.Repo+"#"+h.Issue) || len(h.Commits) == 0 ||
			slices.ContainsFunc(h.Commits, func(s string) bool { return !commit.MatchString(s) })) {
			err = errors.New("it is incomplete")
		}
		if err != nil {
			return fmt.Errorf("the note of claim %s cannot be read: %w", proof, err)
		}
		if staged {
			if err := errors.Join(os.Rename(path, c.path(proof)), c.lock.Sync()); err != nil {
				return fmt.Errorf("restore the interrupted claim note: %w", err)
			}
		}
		c.held[proof] = h
	}
	return nil
}

// Claim takes a task whose ID is owner/repository#number. The context it returns
// ends when the claim is lost, and with it all work on the task.
func (c *Claims) Claim(ctx context.Context, task cascade.Task) (context.Context, string, error) {
	id := taskID.FindStringSubmatch(task.ID)
	if id == nil {
		return nil, "", fmt.Errorf("task %q is not owner/repository#number", task.ID)
	}
	c.use.RLock()
	defer c.use.RUnlock()
	if c.closed {
		return nil, "", errClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	h := c.newHeld()
	h.Repo, h.Issue = id[1], id[2]
	sha, code, err := c.run(h.Repo, "acquire", h.Issue)
	if !commit.MatchString(sha) || code == 1 {
		return nil, "", errors.Join(errors.New("the task was not claimed. Check who holds it or wait for the lease to expire before retrying"), err)
	}
	h.Commits = []string{sha}
	c.mu.Lock()
	c.held[sha] = h
	c.mu.Unlock()
	if err := errors.Join(err, c.save(sha, h)); err != nil {
		// It may be ours or not. Either way it is given back, not worked on.
		return nil, "", errors.Join(err, c.free(sha))
	}
	return c.keep(ctx, sha, h, false), sha, nil
}

// Free gives a claim back. It returns nil when nothing is left to give back.
func (c *Claims) Free(proof string) error {
	c.use.RLock()
	defer c.use.RUnlock()
	if c.closed {
		return errClosed
	}
	return c.free(proof)
}

func (c *Claims) free(proof string) error {
	c.mu.Lock()
	h := c.held[proof]
	c.mu.Unlock()
	if h == nil {
		return nil
	}
	h.end()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, sha := range h.Commits {
		_, code, err := c.run(h.Repo, "retire", h.Issue, sha)
		if code == 0 {
			break
		}
		if code != 1 { // 1: this commit does not hold the task
			return err
		}
	}
	if err := os.Remove(c.path(proof)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	c.mu.Lock()
	delete(c.held, proof)
	c.mu.Unlock()
	return nil
}

// Renew makes sure right now that the claim is still this engine's. The engine
// asks before it publishes work.
func (c *Claims) Renew(proof string) error {
	c.use.RLock()
	defer c.use.RUnlock()
	c.mu.Lock()
	h := c.held[proof]
	c.mu.Unlock()
	if h == nil {
		return ErrLost
	}
	_, err := c.renew(proof, h)
	return err
}

// FreeAll gives back every claim, an earlier process's too. Only call it when no
// session runs and no work is waiting to be settled.
func (c *Claims) FreeAll() error {
	c.mu.Lock()
	proofs := slices.Sorted(maps.Keys(c.held))
	c.mu.Unlock()
	var errs []error
	for _, proof := range proofs {
		errs = append(errs, c.Free(proof))
	}
	return errors.Join(errs...)
}

func (c *Claims) path(proof string) string { return filepath.Join(c.dir, proof+".json") }

func (h *held) end() {
	h.once.Do(func() { close(h.stop); h.lose(nil) })
}

func (c *Claims) keep(ctx context.Context, proof string, h *held, now bool) context.Context {
	working, lose := context.WithCancelCause(ctx)
	h.lose = lose
	go func() {
		wait := c.every
		if now {
			wait = 0
		}
		for h.pause(wait) {
			gone, err := c.renew(proof, h)
			if gone {
				lose(err)
				return
			}
			wait = c.every
			if err != nil { // the lease may not have long to go, or the note is old
				wait = c.every / 20
			}
		}
	}()
	// The work ends one renewal before the lease does, also while a renewal hangs
	// or after the computer slept. Renewing goes on, for a session may still run.
	go func() {
		for h.pause(c.every / 40) {
			last := h.safe.Load()
			if age := c.wall() - last; age < 0 || age >= int64(c.lease-c.every) {
				lose(fmt.Errorf("%w: check the clock and the claim before retrying", ErrLost))
				return
			}
		}
	}()
	return working
}

// pause returns false once the claim is no longer kept.
func (h *held) pause(d time.Duration) bool {
	select {
	case <-h.stop:
		return false
	case <-time.After(d):
		return true
	}
}

// renew says whether the claim is gone for certain. An error alone leaves it open.
func (c *Claims) renew(proof string, h *held) (gone bool, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	select {
	case <-h.stop: // Free came first
		return false, ErrLost
	default:
	}
	started := c.wall()
	var why error
	unclear := false
	for _, sha := range slices.Clone(h.Commits) {
		next, code, err := c.run(h.Repo, "renew", h.Issue, sha)
		if code == 0 && commit.MatchString(next) {
			h.Commits = []string{next}
			h.safe.Store(started)
			return false, c.save(proof, h)
		}
		why = errors.Join(why, err)
		if code == 1 {
			continue
		}
		unclear = true
		if commit.MatchString(next) && !slices.Contains(h.Commits, next) {
			h.Commits = append(h.Commits, next)
			why = errors.Join(why, c.save(proof, h))
		}
	}
	if unclear {
		return false, errors.Join(errors.New("it is unclear whether the claim was renewed"), why)
	}
	return true, errors.Join(ErrLost, why)
}

func (c *Claims) save(proof string, h *held) error {
	raw, err := json.Marshal(h)
	if err != nil {
		return err
	}
	draft := c.path(proof) + ".new"
	file, err := os.OpenFile(draft, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("note the claim: %w", err)
	}
	_, err = file.Write(raw)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return fmt.Errorf("note the claim: %w", err)
	}
	if err := errors.Join(os.Rename(draft, c.path(proof)), c.lock.Sync()); err != nil {
		return fmt.Errorf("note the claim: %w", err)
	}
	return nil
}
