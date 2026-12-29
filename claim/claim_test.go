package claim

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
)

var (
	one, two, three = strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)
	task            = cascade.Task{ID: "o/r#7"}
	errScript       = errors.New("the script said no")
)

type answer struct {
	out  string
	code int
}

// script plays agent-claim: the answers for each command, the last one repeated.
type script struct {
	mu      sync.Mutex
	answers map[string][]answer
	calls   []string
}

func (s *script) run(repo string, args ...string) (string, int, error) {
	if s.answers[args[0]][0].out == "hang" {
		time.Sleep(time.Second)
		return "", 2, errScript
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, strings.Join(append(args, repo), " "))
	list := s.answers[args[0]]
	if len(list) > 1 {
		s.answers[args[0]] = list[1:]
	}
	if list[0].code == 0 {
		return list[0].out, 0, nil
	}
	return list[0].out, list[0].code, errScript
}

func (s *script) seen(call string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if strings.HasPrefix(c, call) {
			n++
		}
	}
	return n
}

func wait(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("waited too long: " + what)
		}
	}
}

func files(t *testing.T, dir string) int {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(found)
}

func TestAClaimIsRenewedAndGivenBackByItsLastCommit(t *testing.T) {
	s := &script{answers: map[string][]answer{"acquire": {{one, 0}}, "renew": {{two, 0}, {three, 0}}, "retire": {{"", 0}}}}
	dir := t.TempDir()
	c, err := open(dir, s.run, time.Millisecond, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	held, proof, err := c.Claim(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, "two renewals", func() bool { return s.seen("renew 7 "+three) > 0 })
	if held.Err() != nil || proof != one {
		t.Fatalf("proof %s, context %v", proof, held.Err())
	}
	cancel() // the agent may still run, so the claim stays
	count := s.seen("renew")
	wait(t, "a renewal after the engine was told to stop", func() bool { return s.seen("renew") > count+1 })
	if err := c.Free(proof); err != nil {
		t.Fatal(err)
	}
	if s.seen("renew 7 "+one) != 1 || s.seen("retire 7 "+three+" o/r") != 1 || s.seen("retire") != 1 || files(t, dir) != 0 {
		t.Fatalf("calls %v, files %d", s.calls, files(t, dir))
	}
	count = s.seen("renew")
	time.Sleep(20 * time.Millisecond)
	if err := c.Free(proof); err != nil || s.seen("renew") != count || s.seen("retire") != 1 {
		t.Fatalf("a second time did something: %v %v", err, s.calls)
	}
}

func TestALostClaimEndsTheWork(t *testing.T) {
	for name, tc := range map[string]struct {
		renew []answer
		lease time.Duration
	}{
		"taken over":               {[]answer{{"", 1}}, time.Hour},
		"unclear for too long":     {[]answer{{"", 2}}, 30 * time.Millisecond},
		"hangs for too long":       {[]answer{{"hang", 0}}, 200 * time.Millisecond},
		"unclear, then taken over": {[]answer{{two, 2}, {"", 1}}, time.Hour},
		"success without a commit": {[]answer{{"", 0}, {"", 1}}, time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			s := &script{answers: map[string][]answer{"acquire": {{one, 0}}, "renew": tc.renew, "retire": {{"", 1}}}}
			dir := t.TempDir()
			c, _ := open(dir, s.run, time.Millisecond, tc.lease)
			held, proof, err := c.Claim(context.Background(), task)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-held.Done():
			case <-time.After(20 * time.Second):
				t.Fatal("the work went on")
			}
			if !errors.Is(context.Cause(held), ErrLost) {
				t.Fatalf("got %v", context.Cause(held))
			}
			if err := c.Free(proof); err != nil || files(t, dir) != 0 {
				t.Fatalf("nothing was left to give back, but: %v", err)
			}
		})
	}
}

func TestAnUnclearRenewalKeepsBothCommits(t *testing.T) {
	s := &script{answers: map[string][]answer{"acquire": {{one, 0}}, "renew": {{two, 2}, {"", 1}, {three, 0}}, "retire": {{"", 0}}}}
	c, _ := open(t.TempDir(), s.run, time.Millisecond, time.Hour)
	held, proof, err := c.Claim(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, "the new commit", func() bool { return s.seen("renew 7 "+three) > 0 })
	if held.Err() != nil || s.seen("renew 7 "+one) != 2 || s.seen("renew 7 "+two) != 1 {
		t.Fatalf("calls %v", s.calls)
	}
	if err := c.Free(proof); err != nil {
		t.Fatal(err)
	}
}

func TestATaskIsNotWorkedOnWithoutAClearClaim(t *testing.T) {
	for name, tc := range map[string]struct {
		id      string
		acquire answer
		retires int
	}{
		"taken":          {"o/r#7", answer{"", 1}, 0},
		"taken, printed": {"o/r#7", answer{one, 1}, 0},
		"no commit":      {"o/r#7", answer{"done", 0}, 0},
		"unclear":        {"o/r#7", answer{one, 2}, 1},
		"no number":      {"o/r", answer{one, 0}, 0},
		"an option":      {"--remote/r#7", answer{one, 0}, 0},
		"a path":         {"o/..#7", answer{one, 0}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s := &script{answers: map[string][]answer{"acquire": {tc.acquire}, "retire": {{"", 0}}}}
			dir := t.TempDir()
			c, _ := open(dir, s.run, time.Millisecond, time.Hour)
			if _, _, err := c.Claim(context.Background(), cascade.Task{ID: tc.id}); err == nil {
				t.Fatal("it was claimed")
			}
			if s.seen("retire") != tc.retires || files(t, dir) != 0 {
				t.Fatalf("calls %v, files %d", s.calls, files(t, dir))
			}
		})
	}
}

func TestARestartKeepsTheClaimsUntilAllAreFreed(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]answer{"acquire": {{one, 0}, {two, 0}}, "renew": {{three, 0}}, "retire": {{"", 2}, {"", 0}}}}
	c, _ := open(dir, s.run, time.Hour, 3*time.Hour)
	for range 2 {
		if _, _, err := c.Claim(context.Background(), task); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "x.json.new"), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := open(dir, s.run, time.Hour, 3*time.Hour); err == nil {
		t.Fatal("a second engine used the same claims")
	}
	if err := c.Close(); err != nil { // the process is gone and comes back
		t.Fatal(err)
	}
	c, err := open(dir, s.run, time.Hour, 3*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, "a renewal of both at once", func() bool { return s.seen("renew 7 "+one) == 1 && s.seen("renew 7 "+two) == 1 })
	s.answers["acquire"] = []answer{{strings.Repeat("4", 40), 0}}
	_, mine, err := c.Claim(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Renew(mine); err != nil {
		t.Fatal(err)
	}
	if err := c.FreeAll(); !errors.Is(err, errScript) {
		t.Fatalf("an unclear answer counted as given back: %v", err)
	}
	if err := c.FreeAll(); err != nil {
		t.Fatal(err)
	}
	if files(t, dir) != 1 { // the half note
		t.Fatalf("files %d", files(t, dir))
	}
	if err := c.Renew(mine); !errors.Is(err, ErrLost) {
		t.Fatalf("a claim that was given back was renewed: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"{", "{}", `{"repo":"o/r","issue":"7"}`, `{"repo":"o/r","issue":"7","commits":["--takeover"]}`} {
		if err := os.WriteFile(c.path(one), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := open(dir, s.run, time.Hour, 3*time.Hour); err == nil {
			t.Fatalf("%s was accepted", text)
		}
	}
}

// The real script, on a repository in a temporary directory. AGENT_CLAIM names it.
func TestWithTheRealScript(t *testing.T) {
	path := os.Getenv("AGENT_CLAIM")
	if path == "" {
		t.Skip("AGENT_CLAIM is not set")
	}
	base := t.TempDir()
	remote, work := filepath.Join(base, "remote"), filepath.Join(base, "work")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return string(out)
	}
	git("init", "-q", "--bare", "-b", "main", remote)
	git("clone", "-q", remote, work)
	git("-C", work, "commit", "-q", "--allow-empty", "-m", "x")
	git("-C", work, "push", "-q", "origin", "HEAD:main")
	run := Command(func(context.Context) (string, error) { return "unused", nil }, func(string) []string { return []string{"--repo-dir", work} }, "bash", path)
	tip := func() string { return git("ls-remote", remote, "refs/heads/agent-claim/7") }
	dir := filepath.Join(base, "claims")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c, err := open(dir, run, 300*time.Millisecond, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	held, proof, err := c.Claim(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Claim(context.Background(), task); err == nil {
		t.Fatal("claimed twice")
	}
	wait(t, "a real renewal", func() bool { return !strings.HasPrefix(tip(), proof) })
	if held.Err() != nil {
		t.Fatal(context.Cause(held))
	}
	if err := c.Free(proof); err != nil || tip() != "" {
		t.Fatalf("not given back: %v %q", err, tip())
	}
	// Another lane takes the task over.
	held, proof, err = c.Claim(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	git("-C", remote, "update-ref", "refs/heads/agent-claim/7", "main")
	<-held.Done()
	if err := c.Free(proof); err != nil || tip() == "" || !errors.Is(context.Cause(held), ErrLost) {
		t.Fatalf("the other lane's claim: %v %q %v", err, tip(), context.Cause(held))
	}
	if entries, _ := os.ReadDir(dir); slices.ContainsFunc(entries, func(os.DirEntry) bool { return true }) {
		t.Fatal("a note was left behind")
	}
}

func TestEveryCallGetsAFreshToken(t *testing.T) {
	n, why := 0, error(nil)
	run := Command(func(context.Context) (string, error) { n++; return strings.Repeat("x", n), why },
		func(repo string) []string { return []string{repo} }, "sh", "-c", "echo \"${#GH_TOKEN} $0 $1\"")
	for _, want := range []string{"1 verify o/r", "2 verify o/r"} {
		if out, code, err := run("o/r", "verify"); out != want || code != 0 || err != nil {
			t.Fatalf("got %q %d %v", out, code, err)
		}
	}
	why = errScript
	if out, code, err := run("o/r", "verify"); out != "" || code != 2 || !errors.Is(err, errScript) {
		t.Fatalf("ran without a token: %q %d %v", out, code, err)
	}
}

func TestAHealthyClaimOutlivesOneLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // with its own clock, so a busy computer changes nothing
		c, err := open(t.TempDir(), func(string, ...string) (string, int, error) {
			return strings.Repeat("5", 40), 0, nil
		}, 20*time.Minute, lease)
		if err != nil {
			t.Fatal(err)
		}
		held, proof, err := c.Claim(context.Background(), task)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-held.Done():
			t.Fatalf("a renewed claim ended the work: %v", context.Cause(held))
		case <-time.After(3 * lease):
		}
		if err := errors.Join(c.Free(proof), c.Close()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestNoTokenReachesAnAnswer(t *testing.T) {
	where := func(string) []string { return nil }
	run := Command(func(context.Context) (string, error) { return "sesame", nil }, where, "sh", "-c", "echo $GH_TOKEN; echo $GH_TOKEN >&2; exit 2")
	if out, _, err := run("o/r", "x"); strings.Contains(out+err.Error(), "sesame") || !strings.Contains(err.Error(), "***") {
		t.Fatalf("%q %v", out, err)
	}
	run = Command(func(context.Context) (string, error) { return "", nil }, where, "sh", "-c", "echo ran")
	if out, code, err := run("o/r", "x"); out != "" || code != 2 || err == nil {
		t.Fatalf("ran with an empty token: %q %d %v", out, code, err)
	}
}

func TestAHangingScriptOrTokenIsEnded(t *testing.T) {
	limit := callLimit
	defer func() { callLimit = limit }()
	callLimit = 300 * time.Millisecond
	where := func(string) []string { return nil }
	late := filepath.Join(t.TempDir(), "late")
	run := Command(func(context.Context) (string, error) { return "x", nil }, where, "sh", "-c", "(sleep 3; touch '"+late+"') & sleep 60; exit 1")
	if _, code, err := run("o/r", "renew"); code != 2 || err == nil {
		t.Fatalf("got %d %v", code, err)
	}
	time.Sleep(4 * time.Second)
	if _, err := os.Stat(late); err == nil {
		t.Fatal("a program of the script went on")
	}
	run = Command(func(ctx context.Context) (string, error) { <-ctx.Done(); return "", ctx.Err() }, where, "true")
	if _, code, err := run("o/r", "renew"); code != 2 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %d %v", code, err)
	}
}

// The lease counts from before the script was asked, on the clock on the wall, and
// the work ends one renewal before it, even while the script hangs.
func TestWorkEndsBeforeTheLease(t *testing.T) {
	const every, lease = 40 * time.Millisecond, 1000 * time.Hour
	var clock atomic.Int64
	hang, renewed := make(chan struct{}), make(chan struct{}, 1)
	calls := 0
	c, err := open(t.TempDir(), func(_ string, args ...string) (string, int, error) {
		switch {
		case args[0] == "acquire":
			clock.Add(int64(time.Hour)) // it takes an hour
			return one, 0, nil
		case args[0] == "renew" && calls == 0:
			calls++
			clock.Add(int64(time.Hour))
			renewed <- struct{}{}
			return two, 0, nil
		case args[0] == "renew":
			<-hang
		}
		return "", 2, errScript
	}, every, lease)
	if err != nil {
		t.Fatal(err)
	}
	c.wall = clock.Load
	held, _, err := c.Claim(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	h := c.held[one]
	if h.safe.Load() != 0 {
		t.Fatalf("the first lease counts from %d", h.safe.Load())
	}
	<-renewed
	wait(t, "the renewal to count from its start", func() bool { return h.safe.Load() == int64(time.Hour) })
	clock.Store(int64(time.Hour + lease - every - 1))
	time.Sleep(200 * time.Millisecond)
	if held.Err() != nil {
		t.Fatal("the work ended too early")
	}
	clock.Add(1) // the computer slept, or the script hangs
	wait(t, "the work to end", func() bool { return errors.Is(context.Cause(held), ErrLost) })
	close(hang)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCloseWaitsAndLeavesTheNewestCommit(t *testing.T) {
	dir := t.TempDir()
	asked, answerNow := make(chan struct{}), make(chan struct{})
	c, err := open(dir, func(_ string, args ...string) (string, int, error) {
		if args[0] == "acquire" {
			return one, 0, nil
		}
		close(asked)
		<-answerNow
		return two, 0, nil
	}, 50*time.Millisecond, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	held, proof, err := c.Claim(context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	<-asked
	closed := make(chan error)
	go func() { closed <- c.Close() }()
	wait(t, "the work to end", func() bool { return held.Err() != nil })
	select {
	case err := <-closed:
		t.Fatalf("Close did not wait for the renewal: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(answerNow)
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Claim(context.Background(), task); !errors.Is(err, errClosed) || !errors.Is(c.Free(proof), errClosed) || c.Renew(proof) == nil || c.Close() != nil {
		t.Fatalf("used after Close: %v", err)
	}
	s := &script{answers: map[string][]answer{"renew": {{three, 0}}}}
	c, err = open(dir, s.run, time.Hour, 3*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, "a renewal of the newest commit", func() bool { return s.seen("renew 7 "+two) == 1 && s.seen("renew") == 1 })
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCloseWaitsForAClaim(t *testing.T) {
	asked, answerNow := make(chan struct{}), make(chan struct{})
	c, err := open(t.TempDir(), func(string, ...string) (string, int, error) {
		close(asked)
		<-answerNow
		return one, 0, nil
	}, time.Hour, 3*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan context.Context)
	go func() { held, _, _ := c.Claim(context.Background(), task); got <- held }()
	<-asked
	closed := make(chan error)
	go func() { closed <- c.Close() }()
	time.Sleep(50 * time.Millisecond)
	close(answerNow)
	held := <-got
	if err := <-closed; err != nil || held == nil || held.Err() == nil {
		t.Fatalf("work goes on after Close: %v", err)
	}
}

func TestAnUnclearRenewalIsTriedAgainSoonAndNoted(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]answer{"acquire": {{one, 0}}, "renew": {{two, 2}}}}
	c, err := open(dir, s.run, 4*time.Second, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Claim(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	wait(t, "the first try", func() bool { return s.seen("renew") > 0 })
	first := time.Now()
	wait(t, "the next try", func() bool { return s.seen("renew 7 "+two) > 0 })
	if time.Since(first) > 3*time.Second {
		t.Fatalf("it waited %s", time.Since(first))
	}
	raw, err := os.ReadFile(c.path(one))
	if err != nil || !strings.Contains(string(raw), one) || !strings.Contains(string(raw), two) {
		t.Fatalf("noted %s %v", raw, err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	s.mu.Lock()
	s.answers["renew"] = []answer{{three, 0}}
	s.mu.Unlock()
	if err := c.Renew(one); err == nil {
		t.Fatal("a renewal without a note counted")
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverStagedClaim(t *testing.T) {
	dir := t.TempDir()
	raw := `{"repo":"o/r","issue":"7","commits":["` + two + `"]}`
	if err := os.WriteFile(filepath.Join(dir, one+".json.new"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	s := &script{answers: map[string][]answer{"renew": {{two, 0}}, "retire": {{"", 0}}}}
	c, err := Open(dir, s.run)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.FreeAll(); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if s.seen("retire 7 "+two) != 1 || files(t, dir) != 0 {
		t.Error("could not retire the claim written before rename")
	}
}
