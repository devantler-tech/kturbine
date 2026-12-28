package cascade

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/budget"
)

type fakeRunner struct {
	week     *Week
	ledger   *budget.Ledger
	cost     map[string]budget.Micro
	fail     map[string]error
	evidence []string
	claim    string
}

func (f *fakeRunner) Run(_ context.Context, run string, step Step, task Task, evidence string) (string, *Tokens, error) {
	f.claim = task.Claim
	f.evidence = append(f.evidence, evidence)
	if err := f.fail[step.Lane]; err != nil {
		return "", nil, err
	}
	_, err := f.ledger.Reserve(run, step.Lane, f.cost[step.Lane])
	return step.Lane, &Tokens{Output: int64(len(step.Lane)), Week: f.week}, err
}

type fakeGate struct {
	passes map[string]bool
	err    error
}

func (f fakeGate) Check(_ context.Context, _ Task, workspace string) (bool, string, error) {
	return f.passes[workspace], "failed: " + workspace, f.err
}

func TestCascade(t *testing.T) {
	flow := Workflow{Name: "cascade", Steps: []Step{{Lane: "cheap"}, {Lane: "strong"}}}
	for name, tc := range map[string]struct {
		passes   map[string]bool
		fail     map[string]error
		gateErr  error
		stop     bool
		runLimit budget.Micro
		want     Outcome
		attempts int
		cost     budget.Micro
	}{
		"cheap draft passes":        {passes: map[string]bool{"cheap": true}, runLimit: 100, want: Accepted, attempts: 1, cost: 1},
		"failed checks escalate":    {passes: map[string]bool{"strong": true}, runLimit: 100, want: Accepted, attempts: 2, cost: 11},
		"escalates only once":       {runLimit: 100, want: Rejected, attempts: 2, cost: 11},
		"provider down is held":     {passes: map[string]bool{"strong": true}, fail: map[string]error{"cheap": errors.New("down")}, runLimit: 100, want: Held, attempts: 1},
		"broken checks are held":    {passes: map[string]bool{"cheap": true}, gateErr: errors.New("no disk"), runLimit: 100, want: Held, attempts: 1, cost: 1},
		"limit covers both steps":   {passes: map[string]bool{"strong": true}, runLimit: 10, want: Held, attempts: 2, cost: 1},
		"stop switch starts nobody": {passes: map[string]bool{"cheap": true}, stop: true, runLimit: 100, want: Held, attempts: 1},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := budget.Create(filepath.Join(dir, "l")); err != nil {
				t.Fatal(err)
			}
			ledger, err := budget.Open(filepath.Join(dir, "l"), filepath.Join(dir, "stop"), budget.Limits{Month: 1000, Day: 1000, Run: tc.runLimit}, time.Now)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ledger.Close() }()
			if tc.stop {
				if err := os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			runner := &fakeRunner{ledger: ledger, cost: map[string]budget.Micro{"cheap": 1, "strong": 10}, fail: tc.fail}
			var log saved
			engine := Engine{Runner: runner, Gate: fakeGate{tc.passes, tc.gateErr}, Claim: claim, Free: free, Ledger: ledger, Save: log.save, Now: time.Now, Discard: free, Untouched: untouched, Renew: free, Publish: publish}
			got, err := engine.Run(context.Background(), Task{ID: "t"}, flow)
			if err != nil {
				t.Fatal(err)
			}
			if got.Outcome != tc.want || len(got.Attempts) != tc.attempts || got.Cost != tc.cost {
				t.Fatalf("got %+v", got)
			}
			if tc.stop && len(runner.evidence) != 0 {
				t.Fatal("an agent started although the switch was on")
			}
			if len(runner.evidence) == 2 && runner.evidence[1] != "failed: cheap" {
				t.Fatalf("the second model was not told what failed: %q", runner.evidence)
			}
			if len(log[0].Steps) != 2 || len(log[1].Steps) != 2 || (got.Cost > 0) != (got.Attempts[0].Tokens != nil) {
				t.Fatalf("a record without its steps or tokens: %+v", log)
			}
			if len(log) != 2 || log[0].Outcome != Started || log[1].Outcome != tc.want || (log[1].Pull == "o/r#1") != (tc.want == Accepted) {
				t.Fatalf("records %+v", log)
			}
		})
	}
}

func TestAWorkflowHasOneOrTwoSteps(t *testing.T) {
	for _, steps := range [][]Step{nil, make([]Step, 3)} {
		if _, err := (&Engine{}).Run(context.Background(), Task{}, Workflow{Steps: steps}); err == nil {
			t.Fatal("want an error")
		}
	}
}

func claim(ctx context.Context, task Task) (context.Context, string, error) { return ctx, task.ID, nil }

func free(string) error { return nil }

func untouched(context.Context, Task) error { return nil }

func publish(context.Context, Task, string) (string, error) { return "o/r#1", nil }

type saved []Record

func (s *saved) save(r Record) error { *s = append(*s, r); return nil }

func TestNoRecordNoRun(t *testing.T) {
	full := errors.New("disk full")
	runner, given := &fakeRunner{ledger: testLedger(t)}, false
	engine := Engine{Runner: runner, Ledger: runner.ledger, Now: time.Now, Discard: free, Claim: claim, Untouched: untouched,
		Save: func(Record) error { return full }, Free: func(string) error { given = true; return nil }}
	if _, err := engine.Run(context.Background(), Task{ID: "t"}, Workflow{Steps: []Step{{Lane: "a"}}}); !errors.Is(err, full) || len(runner.evidence) != 0 || !given {
		t.Fatalf("%v, runs %d, given back %v", err, len(runner.evidence), given)
	}
}

func TestATaskIsClaimedAndItsLimitCoversEveryTry(t *testing.T) {
	dir := t.TempDir()
	if err := budget.Create(filepath.Join(dir, "l")); err != nil {
		t.Fatal(err)
	}
	ledger, err := budget.Open(filepath.Join(dir, "l"), filepath.Join(dir, "stop"), budget.Limits{Month: 1000, Day: 1000, Run: 15}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	runner := &fakeRunner{ledger: ledger, cost: map[string]budget.Micro{"strong": 10}}
	taken := false
	engine := Engine{Runner: runner, Gate: fakeGate{}, Ledger: ledger, Save: new(saved).save, Now: time.Now, Discard: free, Untouched: untouched, Renew: free, Publish: publish}
	engine.Claim = func(ctx context.Context, _ Task) (context.Context, string, error) {
		if taken {
			return nil, "", errors.New("another lane has it")
		}
		taken = true
		return ctx, "proof", nil
	}
	engine.Free = func(proof string) error {
		if proof != "proof" || runner.claim != proof {
			t.Errorf("gave back %q, the agent knew %q", proof, runner.claim)
		}
		taken = false
		return nil
	}
	flow := Workflow{Name: "single", Steps: []Step{{Lane: "strong"}}}
	// Each try costs 10, and the task may cost 15.
	for _, want := range []Outcome{Rejected, Held} {
		if got, err := engine.Run(context.Background(), Task{ID: "t"}, flow); err != nil || got.Outcome != want || taken {
			t.Fatalf("got %+v, %v, still claimed %v", got, err, taken)
		}
	}
	taken = true
	if _, err := engine.Run(context.Background(), Task{ID: "u"}, flow); err == nil || len(runner.evidence) != 2 {
		t.Fatal("worked on a task another lane has")
	}
	taken = false
	if _, err := engine.Run(context.Background(), Task{}, flow); err == nil {
		t.Fatal("a task without an ID has no limit of its own")
	}
}

func TestATaskIsNotGivenBackWhileItsAgentMayRun(t *testing.T) {
	dir := t.TempDir()
	if err := budget.Create(filepath.Join(dir, "l")); err != nil {
		t.Fatal(err)
	}
	ledger, err := budget.Open(filepath.Join(dir, "l"), filepath.Join(dir, "stop"), budget.Limits{Month: 9, Day: 9, Run: 9}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	for cause, want := range map[error]bool{fmt.Errorf("lost: %w", ErrStillRunning): false, errors.New("down"): true} {
		given := false
		var log saved
		engine := Engine{
			Runner: &fakeRunner{ledger: ledger, fail: map[string]error{"a": cause}}, Gate: fakeGate{}, Ledger: ledger, Save: log.save, Now: time.Now, Discard: free, Untouched: untouched, Renew: free, Publish: publish,
			Claim: claim, Free: func(string) error { given = true; return nil },
		}
		got, err := engine.Run(context.Background(), Task{ID: "t"}, Workflow{Steps: []Step{{Lane: "a"}}})
		if given != want || errors.Is(err, ErrStillRunning) == want || got.Outcome != Held || len(log) != 2 {
			t.Fatalf("%v: given back %v, %v, %+v", cause, given, err, got)
		}
	}
}

func TestWorkStopsCountingWhenTheClaimIsLost(t *testing.T) {
	lost := errors.New("another lane has it")
	for name, before := range map[string]bool{"before the first step": true, "during the checks": false} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := budget.Create(filepath.Join(dir, "l")); err != nil {
				t.Fatal(err)
			}
			ledger, err := budget.Open(filepath.Join(dir, "l"), filepath.Join(dir, "stop"), budget.Limits{Month: 9, Day: 9, Run: 9}, time.Now)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ledger.Close() }()
			runner := &fakeRunner{ledger: ledger, cost: map[string]budget.Micro{"a": 1}}
			var lose context.CancelCauseFunc
			engine := Engine{Runner: runner, Ledger: ledger, Save: new(saved).save, Now: time.Now, Discard: free, Untouched: untouched, Renew: free, Publish: publish, Free: free,
				Gate: gateFunc(func() (bool, string, error) { lose(lost); return true, "", nil }),
				Claim: func(ctx context.Context, _ Task) (held context.Context, _ string, _ error) {
					held, lose = context.WithCancelCause(ctx)
					if before {
						lose(lost)
					}
					return held, "p", nil
				}}
			record, _ := engine.Run(context.Background(), Task{ID: "t"}, Workflow{Steps: []Step{{Lane: "a"}, {Lane: "b"}}})
			if record.Outcome != Held || len(record.Attempts) != 1 || !strings.Contains(record.Attempts[0].Detail, lost.Error()) || before && runner.claim != "" {
				t.Fatalf("got %+v", record)
			}
		})
	}
}

type gateFunc func() (bool, string, error)

func (f gateFunc) Check(context.Context, Task, string) (bool, string, error) { return f() }

func TestATaskAlwaysHasAClaimOrAPullRequest(t *testing.T) {
	no := errors.New("no")
	for name, tc := range map[string]struct {
		untouched, renew, publish error
		want                      Outcome
		steps                     string
	}{
		"published":             {want: Accepted, steps: "claim look renew publish free"},
		"already in progress":   {untouched: no, steps: "claim look free"},
		"claim lost at the end": {renew: no, want: Held, steps: "claim look renew free"},
		"cannot be published":   {publish: no, want: Held, steps: "claim look renew publish free"},
	} {
		t.Run(name, func(t *testing.T) {
			ledger := testLedger(t)
			var steps []string
			step := func(name string, err error) error { steps = append(steps, name); return err }
			engine := Engine{
				Runner: &fakeRunner{ledger: ledger, cost: map[string]budget.Micro{"a": 1}}, Gate: fakeGate{passes: map[string]bool{"a": true}},
				Ledger: ledger, Save: new(saved).save, Now: time.Now, Discard: free,
				Claim: func(ctx context.Context, _ Task) (context.Context, string, error) {
					return ctx, "p", step("claim", nil)
				},
				Untouched: func(context.Context, Task) error { return step("look", tc.untouched) },
				Renew:     func(string) error { return step("renew", tc.renew) },
				Publish:   func(context.Context, Task, string) (string, error) { return "", step("publish", tc.publish) },
				Free:      func(string) error { return step("free", nil) },
			}
			record, err := engine.Run(context.Background(), Task{ID: "t"}, Workflow{Steps: []Step{{Lane: "a"}, {Lane: "b"}}})
			if record.Outcome != tc.want || (err != nil) != (tc.untouched != nil) || strings.Join(steps, " ") != tc.steps {
				t.Fatalf("got %q %v, steps %v", record.Outcome, err, steps)
			}
		})
	}
}

func testLedger(t *testing.T) *budget.Ledger {
	t.Helper()
	dir := t.TempDir()
	if err := budget.Create(filepath.Join(dir, "l")); err != nil {
		t.Fatal(err)
	}
	ledger, err := budget.Open(filepath.Join(dir, "l"), filepath.Join(dir, "stop"), budget.Limits{Month: 9, Day: 9, Run: 9}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ledger.Close() })
	return ledger
}

func TestTheClaimsContextReachesEveryStep(t *testing.T) {
	type key struct{}
	for name, lost := range map[string]bool{"kept": false, "lost while renewing": true} {
		t.Run(name, func(t *testing.T) {
			ledger := testLedger(t)
			var lose context.CancelCauseFunc
			published := false
			check := func(ctx context.Context) {
				if ctx.Value(key{}) != "held" {
					t.Error("a step got another context")
				}
			}
			engine := Engine{
				Runner: &fakeRunner{ledger: ledger, cost: map[string]budget.Micro{"a": 1}}, Gate: fakeGate{passes: map[string]bool{"a": true}},
				Ledger: ledger, Save: new(saved).save, Now: time.Now, Discard: free, Free: free,
				Claim: func(ctx context.Context, _ Task) (held context.Context, _ string, _ error) {
					held, lose = context.WithCancelCause(context.WithValue(ctx, key{}, "held"))
					return held, "p", nil
				},
				Untouched: func(ctx context.Context, _ Task) error { check(ctx); return nil },
				Renew: func(string) error {
					if lost {
						lose(errors.New("gone"))
					}
					return nil
				},
				Publish: func(ctx context.Context, _ Task, _ string) (string, error) {
					check(ctx)
					published = true
					return "o/r#1", nil
				},
			}
			record, err := engine.Run(context.Background(), Task{ID: "t"}, Workflow{Steps: []Step{{Lane: "a"}}})
			if err != nil || published == lost || (record.Outcome == Accepted) == lost {
				t.Fatalf("%+v %v, published %v", record, err, published)
			}
		})
	}
}

func TestRecover(t *testing.T) {
	ledger := testLedger(t)
	if _, err := ledger.Reserve("a", "l", 5); err != nil {
		t.Fatal(err)
	}
	var log saved
	var gone []string
	var down error
	engine := Engine{Ledger: ledger, Save: log.save,
		Settle: func(_ context.Context, _ Task, workspace string) (string, error) {
			return map[string]string{"w1": "o/r#1", "w3": "o/r#3"}[workspace], down
		},
		Discard: func(w string) error { gone = append(gone, w); return nil }}
	lost := []Record{{Task: "a", Outcome: Started, Before: 2}, {Task: "b", Outcome: Started}}
	left := map[string][]string{"a": {"w0", "w1"}, "b": {"w2"}}
	down = errors.New("down")
	if err := engine.Recover(context.Background(), lost, left); !errors.Is(err, down) || len(log) != 0 || len(gone) != 0 {
		t.Fatalf("%v, saved %v, removed %v", err, log, gone)
	}
	down = nil
	if err := engine.Recover(context.Background(), lost, left); err != nil || len(gone) != 3 {
		t.Fatalf("%v, removed %v", err, gone)
	}
	if len(log) != 2 || log[0].Outcome != Accepted || log[0].Pull != "o/r#1" || log[0].Cost != 3 || log[1].Outcome != Lost || log[1].Pull != "" {
		t.Fatalf("%+v", log)
	}
}

// A workspace goes when its result is safe, and stays while it is the only trace.
func TestWorkspaces(t *testing.T) {
	no := errors.New("no")
	for name, tc := range map[string]struct {
		passes        bool
		publish, save error
		gone          bool
	}{
		"rejected": {gone: true}, "published": {passes: true, gone: true},
		"not published":     {passes: true, publish: no, gone: true},
		"perhaps published": {passes: true, publish: fmt.Errorf("x: %w", ErrUnsettled)}, "not recorded": {passes: true, save: no},
	} {
		t.Run(name, func(t *testing.T) {
			ledger, gone, saves, freed := testLedger(t), false, 0, false
			engine := Engine{
				Runner: &fakeRunner{ledger: ledger, cost: map[string]budget.Micro{"a": 1}}, Gate: fakeGate{passes: map[string]bool{"a": tc.passes}},
				Ledger: ledger, Now: time.Now, Claim: claim, Free: func(string) error { freed = true; return nil }, Renew: free, Untouched: untouched,
				Publish: func(context.Context, Task, string) (string, error) { return "o/r#1", tc.publish },
				Discard: func(string) error { gone = true; return nil },
				Save: func(Record) error {
					if saves++; saves == 1 {
						return nil
					}
					return tc.save
				},
			}
			_, err := engine.Run(context.Background(), Task{ID: "t"}, Workflow{Steps: []Step{{Lane: "a"}}})
			if gone != tc.gone || (err != nil) != (tc.save != nil || errors.Is(tc.publish, ErrUnsettled)) || errors.Is(tc.publish, ErrUnsettled) != (saves == 1) {
				t.Fatalf("removed %v, %v", gone, err)
			}
			if freed == errors.Is(tc.publish, ErrUnsettled) {
				t.Fatalf("claim given back: %v", freed)
			}
		})
	}
}

// The stop switch also counts for work that has just passed.
func TestStoppedDuringTheChecks(t *testing.T) {
	dir := t.TempDir()
	if err := budget.Create(filepath.Join(dir, "l")); err != nil {
		t.Fatal(err)
	}
	ledger, err := budget.Open(filepath.Join(dir, "l"), filepath.Join(dir, "stop"), budget.Limits{Month: 9, Day: 9, Run: 9}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	engine := Engine{
		Runner: &fakeRunner{ledger: ledger, cost: map[string]budget.Micro{"a": 1}}, Gate: fakeGate{passes: map[string]bool{"a": true}},
		Ledger: ledger, Now: time.Now, Claim: claim, Free: free, Untouched: untouched,
		Renew: func(string) error { return os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600) },
		Publish: func(context.Context, Task, string) (string, error) {
			t.Error("published")
			return "", nil
		},
		Discard: func(string) error { return nil }, Save: func(Record) error { return nil },
	}
	if got, err := engine.Run(context.Background(), Task{ID: "t"}, Workflow{Steps: []Step{{Lane: "a"}}}); err != nil || got.Outcome != Held {
		t.Fatalf("%+v %v", got, err)
	}
}

// A stuck agent failed, so the next model gets its turn, but only if the agent is over
// and the task is still ours.
func TestAStuckAgentFailed(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		lost bool
		want Outcome
		left bool
	}{
		"over":                    {err: fmt.Errorf("lane: %w", ErrStuck), want: Accepted},
		"used a tool that is off": {err: ErrOffLimits, want: Accepted},
		"may still be running":    {err: errors.Join(ErrStuck, ErrStillRunning), want: Held, left: true},
		"the claim is lost":       {err: ErrStuck, lost: true, want: Held},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := budget.Create(filepath.Join(dir, "l")); err != nil {
				t.Fatal(err)
			}
			ledger, err := budget.Open(filepath.Join(dir, "l"), filepath.Join(dir, "stop"), budget.Limits{Month: 9, Day: 9, Run: 9}, time.Now)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ledger.Close() }()
			ctx, lose := context.WithCancel(context.Background())
			defer lose()
			runner := &fakeRunner{ledger: ledger, cost: map[string]budget.Micro{"strong": 1}, fail: map[string]error{"cheap": tc.err}}
			engine := Engine{Runner: losing{runner, func() {
				if tc.lost {
					lose()
				}
			}}, Gate: fakeGate{passes: map[string]bool{"strong": true}}, Free: free, Ledger: ledger, Now: time.Now, Discard: free, Untouched: untouched, Renew: free, Publish: publish,
				Save:  func(Record) error { return nil },
				Claim: func(context.Context, Task) (context.Context, string, error) { return ctx, "proof", nil }}
			got, err := engine.Run(context.Background(), Task{ID: "t"}, Workflow{Steps: []Step{{Lane: "cheap"}, {Lane: "strong"}}})
			if got.Outcome != tc.want || errors.Is(err, ErrStillRunning) != tc.left {
				t.Fatalf("got %+v, %v", got, err)
			}
			if tc.want == Accepted && (got.Attempts[0].Outcome != Rejected || !strings.Contains(runner.evidence[1], "did not finish in time")) {
				t.Fatalf("got %+v, told %q", got, runner.evidence)
			}
		})
	}
}

// losing does something while the agent works.
type losing struct {
	Runner
	then func()
}

func (l losing) Run(ctx context.Context, run string, step Step, task Task, evidence string) (string, *Tokens, error) {
	defer l.then()
	return l.Runner.Run(ctx, run, step, task, evidence)
}

func TestAFigureOfTheWeekHasTheTimeItWasSeen(t *testing.T) {
	ledger, log, now := testLedger(t), saved{}, time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	engine := Engine{Runner: &fakeRunner{ledger: ledger, week: &Week{Used: 1}}, Gate: fakeGate{passes: map[string]bool{"a": true}}, Claim: claim, Free: free, Ledger: ledger, Save: log.save,
		Now: func() time.Time { now = now.Add(time.Hour); return now }, Discard: free, Untouched: untouched, Renew: free, Publish: publish}
	record, err := engine.Run(t.Context(), Task{ID: "o/r#1"}, Workflow{Name: "w", Steps: []Step{{Lane: "a"}}})
	if err != nil || len(record.Attempts) != 1 {
		t.Fatal(record, err)
	}
	if seen := record.Attempts[0].Tokens.Week.Seen; !seen.After(record.Time.Add(time.Hour)) {
		t.Fatalf("seen at %s, but the run began at %s", seen, record.Time)
	}
}
