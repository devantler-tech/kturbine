package main

import (
	"math"
	"testing"

	"github.com/devantler-tech/kturbine/budget"
	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

func TestRankByCostBeforeRounding(t *testing.T) {
	options := []cascade.Workflow{
		{Name: "first", Steps: []cascade.Step{{Lane: "first"}}},
		{Name: "second", Steps: []cascade.Step{{Lane: "second"}}},
	}
	task := cascade.Task{Type: "fix", Difficulty: cascade.Small}
	choice := cascade.Choice{Accepted: 0.8, Options: options}
	for _, tc := range []struct {
		name          string
		first, second budget.Micro
		accepted      int
		paid          bool
		want          string
	}{
		{"one extra token", enough + 1, enough, enough, false, "second"},
		{"different shares", enough, enough, enough - 1, true, "second"},
		{"large totals", math.MaxInt64, math.MaxInt64 - 1, enough, true, "second"},
		{"same ratio", enough - 1, enough, enough - 1, false, "first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := func(i, accepted int, total budget.Micro) records.Result {
				r := records.Result{Type: task.Type, Difficulty: task.Difficulty, Steps: options[i].Steps, Finished: enough, Accepted: accepted}
				if tc.paid {
					r.Paid = total
				} else {
					r.Runs, r.Worth = enough, total
				}
				return r
			}
			results := []records.Result{result(0, tc.accepted, tc.first), result(1, enough, tc.second)}
			if got, err := suggest(task.Type, task.Difficulty, choice, results); err != nil || got != tc.want {
				t.Errorf("report suggested %q, want %q (%v)", got, tc.want, err)
			}
			got, _, ok, err := best(options, choice.Accepted, task.Difficulty, task, results, func(cascade.Workflow) bool { return false })
			if !ok || err != nil || got.Name != tc.want {
				t.Errorf("picker chose %q, want %q (%v)", got.Name, tc.want, err)
			}
		})
	}
}
