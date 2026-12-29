package cascade

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/budget"
)

func TestDraftConfirmationResolvesAttempt(t *testing.T) {
	ledger := testLedger(t)
	runner := &fakeRunner{ledger: ledger, cost: map[string]budget.Micro{"a": 1}}
	var saved []Record
	e := Engine{Ledger: ledger, Claim: claim, Free: free, Renew: free, Discard: free, Untouched: untouched, Runner: runner, Gate: fakeGate{passes: map[string]bool{"a": true}}, Now: time.Now,
		Save:    func(r Record) error { saved = append(saved, r); return nil },
		Publish: func(context.Context, Task, string) (string, error) { return "", ErrUnsettled },
		Settle:  func(context.Context, Task, string) (string, error) { return "o/r#9", nil }}
	if _, err := e.Run(t.Context(), Task{ID: "o/r#7"}, Workflow{Steps: []Step{{Lane: "a"}}}); !errors.Is(err, ErrUnsettled) {
		t.Fatal(err)
	}
	if err := e.Recover(t.Context(), saved[:1], map[string][]string{"o/r#7": {"a"}}); err != nil {
		t.Fatal(err)
	}
	end := saved[1]
	a := end.Attempts[0]
	if end.Outcome != Accepted || a.Outcome != Accepted || a.Detail != "" || a.Cost != 1 || a.Stopped {
		t.Fatalf("the draft was confirmed but the attempt says %+v", a)
	}
}

func TestAttemptCheckpointFailureStopsPublish(t *testing.T) {
	ledger := testLedger(t)
	runner := &fakeRunner{ledger: ledger, cost: map[string]budget.Micro{"a": 1, "b": 2}}
	e := Engine{Ledger: ledger, Claim: claim, Free: free, Renew: free, Discard: free, Untouched: untouched, Runner: runner, Gate: fakeGate{passes: map[string]bool{"b": true}}, Now: time.Now,
		Save: new(saved).save,
		Checkpoint: func(r Record) error {
			if len(r.Attempts) != 2 || r.Attempts[0].Outcome != Rejected || r.Attempts[1].Cost != 2 {
				t.Fatalf("incomplete evidence: %+v", r)
			}
			return errors.New("disk full")
		},
		Publish: func(context.Context, Task, string) (string, error) {
			t.Fatal("published without durable evidence")
			return "", nil
		}}
	r, err := e.Run(t.Context(), Task{ID: "o/r#7"}, Workflow{Steps: []Step{{Lane: "a"}, {Lane: "b"}}})
	if err != nil || r.Outcome != Held || r.Cost != 3 || r.Attempts[1].Detail == "" {
		t.Fatalf("%+v %v", r, err)
	}
}
