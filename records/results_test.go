package records

import (
	"errors"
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
	if got := b.Results(prices); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	for missing, prices := range map[string]map[string]Prices{
		"large": {"small": prices["small"]},
		"small": {"large": prices["large"], "small": {Input: 1, Cached: 1, Output: 1}}, // what was written has no price
	} {
		if got := b.Results(prices)[0].NoPrice; got != missing {
			t.Errorf("the price of %q is missing, not of %s", got, missing)
		}
	}

	// Nobody ever said what the large one used here, so the small one's figures say too little.
	run("9", cascade.Rejected, "", []cascade.Attempt{{Step: small, Tokens: tokens}, {Step: large}}, large, small)
	want = append(want, Result{Type: "fix", Name: "w", Steps: []cascade.Step{large, small}, Finished: 1, Runs: 2, Unmeasured: 1, Worth: 2 * 2300, NoTokens: "large"})
	if got := b.Results(prices); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if got := b.Results(map[string]Prices{"small": prices["small"]})[2].NoPrice; got != "large" {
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
	if err != nil || !reflect.DeepEqual(seen.Results(prices), want) {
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
