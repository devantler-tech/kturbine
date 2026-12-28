package records

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
)

func TestWhatAnAcceptedResultCosts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "book")
	b, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	small, large := cascade.Step{Lane: "s", Model: "small", Effort: "low"}, cascade.Step{Lane: "l", Model: "large", Effort: "high"}
	tokens := &cascade.Tokens{Input: 1000, Cached: 2000, Written: 100, Output: 10}
	worked := func(steps ...cascade.Step) (all []cascade.Attempt) {
		for _, s := range steps {
			all = append(all, cascade.Attempt{Step: s, Tokens: tokens})
		}
		return all
	}
	run := func(task string, outcome cascade.Outcome, pull string, attempts []cascade.Attempt, steps ...cascade.Step) {
		t.Helper()
		if err := b.Add(cascade.Record{Task: task, Type: "fix", Workflow: "w", Steps: steps, Outcome: outcome, Pull: pull, Attempts: attempts}); err != nil {
			t.Fatal(err)
		}
	}
	both := []cascade.Step{small, large}
	run("1", cascade.Started, "", nil, both...)
	run("1", cascade.Rejected, "", worked(both...), both...) // a failed try before the one that was accepted
	run("1", cascade.Accepted, "p1", worked(small), both...)
	run("2", cascade.Accepted, "p2", worked(small), both...) // closed
	run("3", cascade.Accepted, "p3", worked(small), both...) // no verdict yet
	run("4", cascade.Rejected, "", []cascade.Attempt{{Step: small}, {Step: large, Tokens: tokens}}, both...)
	run("5", cascade.Accepted, "p5", nil, both...) // the engine died after the draft was opened
	run("6", cascade.Held, "", worked(small), both...)
	run("7", cascade.Lost, "", nil, both...)
	run("8", cascade.Rejected, "", []cascade.Attempt{{Step: large, Cost: 7, Tokens: tokens}}, large)
	for pull, fate := range map[string]Fate{"p1": Kept, "p2": Closed, "p5": Kept} {
		if err := b.Judge(Verdict{Time: time.Unix(1, 0), Pull: pull, Fate: fate}); err != nil {
			t.Fatal(err)
		}
	}
	prices := map[string]Prices{"small": {Input: 1, Cached: 0.5, Written: 2, Output: 10}, "large": {Input: 10, Cached: 5, Written: 20, Output: 100}}
	want := []Result{
		// Three small sessions, two large ones, and two that count as much as a large one.
		{Type: "fix", Name: "w", Steps: both, Finished: 4, Accepted: 2, Runs: 7, Unmeasured: 2, Worth: 3*2300 + 4*23000, Waiting: 1, Held: 1, Lost: 1},
		{Type: "fix", Name: "w", Steps: []cascade.Step{large}, Finished: 1, Paid: 7},
	}
	if got := b.Results(prices, 0); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	for missing, prices := range map[string]map[string]Prices{
		"large": {"small": prices["small"]},
		"small": {"large": prices["large"], "small": {Input: 1, Cached: 1, Output: 1}}, // what was written has no price
	} {
		if got := b.Results(prices, 0)[0].NoPrice; got != missing {
			t.Errorf("the price of %q is missing, not of %s", got, missing)
		}
	}

	// Nobody ever said what the large one used here, so the small one's figures say too little.
	run("9", cascade.Rejected, "", []cascade.Attempt{{Step: small, Tokens: tokens}, {Step: large}}, large, small)
	want = append(want, Result{Type: "fix", Name: "w", Steps: []cascade.Step{large, small}, Finished: 1, Runs: 2, Unmeasured: 1, Worth: 2 * 2300, NoTokens: "large"})
	if got := b.Results(prices, 0); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if got := b.Results(map[string]Prices{"small": prices["small"]}, 0)[2].NoPrice; got != "large" {
		t.Errorf("the price of %q is missing, not of the unmeasured one", got)
	}

	// It can be read while an engine writes it, up to the last whole line, and not written.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, `{"run":`...), 0o600); err != nil {
		t.Fatal(err)
	}
	seen, err := Read(path)
	if err != nil || !reflect.DeepEqual(seen.Results(prices, 0), want) {
		t.Fatalf("read %v", err)
	}
	if seen.Add(cascade.Record{}) == nil {
		t.Fatal("it wrote to a book that was only read")
	}
	if after, _ := os.ReadFile(path); len(after) != len(raw)+len(`{"run":`) {
		t.Fatal("reading changed the file")
	}
	if _, err := Read(path + "x"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a missing file: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestNineOfTenAreDoneIn(t *testing.T) {
	// Each task is one try, or a failed one before it, in seconds. Below zero it was never accepted.
	for name, tc := range map[string]struct {
		tasks [][]float64
		want  time.Duration
	}{
		"the ninth of ten":        {[][]float64{{9}, {1}, {2}, {3}, {4}, {5}, {6}, {7}, {8}, {100}}, 9 * time.Second},
		"with its failed try":     {[][]float64{{1}, {2}, {3}, {4}, {5}, {6}, {7}, {8}, {50, 9}, {100}}, 59 * time.Second},
		"one of ten never":        {[][]float64{{1}, {2}, {3}, {4}, {5}, {6}, {7}, {8}, {9}, {-1}}, 9 * time.Second},
		"two of ten never":        {[][]float64{{1}, {2}, {3}, {4}, {5}, {6}, {7}, {8}, {-1}, {-1}}, 0},
		"rounded up, not down":    {[][]float64{{1}, {2}, {3}}, 3 * time.Second},
		"a try without its time":  {[][]float64{{1}, {0}}, 0},
		"no finished task at all": {nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := Open(filepath.Join(t.TempDir(), "records"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = b.Close() }()
			// A held run says nothing about the option, and neither does its time.
			runs := []cascade.Record{{Task: "o/r#held", Type: "fix", Outcome: cascade.Held, Attempts: []cascade.Attempt{{Seconds: 1000}}}}
			for i, tries := range tc.tasks {
				for j, seconds := range tries {
					run := cascade.Record{Task: fmt.Sprintf("o/r#%d", i), Type: "fix", Outcome: cascade.Rejected, Attempts: []cascade.Attempt{{Seconds: max(seconds, -seconds)}}}
					if j == len(tries)-1 && seconds >= 0 {
						run.Outcome, run.Pull = cascade.Accepted, fmt.Sprintf("o/r#1%d", i)
					}
					runs = append(runs, run)
				}
			}
			for _, run := range runs {
				if err := b.Add(run); err != nil {
					t.Fatal(err)
				}
				if run.Pull != "" {
					if err := b.Judge(Verdict{Time: time.Unix(1, 0), Pull: run.Pull, Fate: Kept}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if got := b.Results(nil, 0)[0].NineOfTen; got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOnlyTheLatestTasksCount(t *testing.T) {
	b, err := Open(filepath.Join(t.TempDir(), "records"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	// Task 1 failed first and was solved last. Task 9 has a draft without a verdict, so it is not finished.
	for i, task := range []string{"1", "2", "3", "1", "9"} {
		run := cascade.Record{Task: task, Type: "fix", Outcome: cascade.Rejected}
		if i >= 3 {
			run.Outcome, run.Pull = cascade.Accepted, "o/r#9"+task
		}
		if err := b.Add(run); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Judge(Verdict{Time: time.Unix(1, 0), Pull: "o/r#91", Fate: Kept}); err != nil {
		t.Fatal(err)
	}
	for last, want := range map[int][2]int{0: {3, 1}, 1: {1, 1}, 2: {2, 1}, 5: {3, 1}} {
		if r := b.Results(nil, last)[0]; [2]int{r.Finished, r.Accepted} != want {
			t.Errorf("the last %d: %d finished and %d accepted, not %v", last, r.Finished, r.Accepted, want)
		}
	}
	if b.Failed("1") != 1 || b.Failed("9") != 0 {
		t.Error("the failed tries are wrong")
	}
}

func TestResultsPerHourCountAllWork(t *testing.T) {
	run := func(task string, outcome cascade.Outcome, seconds float64) cascade.Record {
		return cascade.Record{Task: task, Type: "fix", Outcome: outcome, Pull: "o/r#9" + task, Attempts: []cascade.Attempt{{Seconds: seconds}}}
	}
	for name, tc := range map[string]struct {
		last float64
		want float64
	}{"measured": {1800, 0.5}, "one is not": {0, 0}} {
		t.Run(name, func(t *testing.T) {
			b, err := Open(filepath.Join(t.TempDir(), "records"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = b.Close() }()
			// Two hours of work for one accepted draft: a failed try, the good one, and a task nobody solved.
			err = errors.Join(b.Add(run("1", cascade.Rejected, 1800)), b.Add(run("1", cascade.Accepted, 3600)), b.Add(run("2", cascade.Rejected, tc.last)),
				b.Judge(Verdict{Time: time.Unix(1, 0), Pull: "o/r#91", Fate: Kept}))
			if err != nil {
				t.Fatal(err)
			}
			if got := b.Results(nil, 0)[0].PerHour(); got != tc.want {
				t.Fatalf("%v an hour, not %v", got, tc.want)
			}
		})
	}
}
