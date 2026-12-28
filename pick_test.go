package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

func TestTheSituationDecides(t *testing.T) {
	option := func(name string) cascade.Workflow {
		return cascade.Workflow{Name: name, Steps: []cascade.Step{{Lane: "plan", Model: "m", Effort: name}}}
	}
	today, cheap, quick, best := option("today"), option("cheap"), option("quick"), option("best")
	// What each did with 30 tasks: how many were accepted, the tokens and the seconds of one.
	type deeds struct{ kept, output, seconds int }
	usual := map[string]deeds{"today": {27, 1000, 500}, "cheap": {25, 100, 900}, "quick": {27, 2000, 60}, "best": {30, 5000, 700}}
	with := func(name string, d deeds) map[string]deeds {
		all := map[string]deeds{name: d}
		for other, did := range usual {
			if other != name {
				all[other] = did
			}
		}
		return all
	}
	for name, tc := range map[string]struct {
		did    map[string]deeds
		in     cascade.Difficulty // what they did it with
		task   cascade.Task
		failed int
		price  string
		want   string
	}{
		"normal, the lowest cost":              {usual, "small", cascade.Task{Difficulty: "small"}, 0, "m", "cheap"},
		"urgent, the shortest time":            {usual, "small", cascade.Task{Difficulty: "small", Urgent: true}, 0, "m", "quick"},
		"sensitive, the most accepted":         {usual, "sensitive", cascade.Task{Difficulty: "sensitive"}, 0, "m", "best"},
		"sensitive and urgent":                 {usual, "sensitive", cascade.Task{Difficulty: "sensitive", Urgent: true}, 0, "m", "best"},
		"cheap, but not good enough":           {with("cheap", deeds{23, 1, 1}), "small", cascade.Task{Difficulty: "small"}, 0, "m", "today"},
		"quick, but fewer than nine of ten":    {with("quick", deeds{26, 1, 1}), "small", cascade.Task{Difficulty: "small", Urgent: true}, 0, "m", "today"},
		"urgent, but none has a time":          {map[string]deeds{"today": {25, 1000, 500}, "cheap": {25, 100, 900}, "quick": {26, 2000, 60}, "best": {26, 5000, 700}}, "small", cascade.Task{Difficulty: "small", Urgent: true}, 0, "m", "cheap"},
		"without a price, the task waits":      {usual, "small", cascade.Task{Difficulty: "small"}, 0, "other", ""},
		"no evidence for this difficulty":      {usual, "large", cascade.Task{Difficulty: "small"}, 0, "m", "today"},
		"nothing proven for this difficulty":   {usual, "large", cascade.Task{Difficulty: "large"}, 0, "m", "turn"},
		"all have become worse":                {map[string]deeds{"today": {1, 1, 1}, "cheap": {1, 1, 1}, "quick": {1, 1, 1}, "best": {1, 1, 1}}, "small", cascade.Task{Difficulty: "small"}, 0, "m", "turn"},
		"after a failed try, nothing at large": {usual, "small", cascade.Task{Difficulty: "small"}, 1, "m", "cheap"},
		"after two failed tries":               {usual, "sensitive", cascade.Task{Difficulty: "small"}, 2, "m", "best"},
		"after many failed tries":              {usual, "sensitive", cascade.Task{Difficulty: "small"}, 9, "m", "best"},
	} {
		t.Run(name, func(t *testing.T) {
			book, err := records.Open(filepath.Join(t.TempDir(), "records"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = book.Close() }()
			add := func(flow cascade.Workflow, id string, kept bool, d deeds) {
				run := cascade.Record{Task: "o/r#" + id, Type: "fix", Difficulty: tc.in, Workflow: flow.Name, Steps: flow.Steps, Outcome: cascade.Rejected,
					Attempts: []cascade.Attempt{{Step: flow.Steps[0], Tokens: &cascade.Tokens{Output: int64(d.output)}, Seconds: float64(d.seconds)}}}
				if kept {
					run.Outcome, run.Pull = cascade.Accepted, "o/r#9"+id
				}
				err := book.Add(run)
				if kept {
					err = errors.Join(err, book.Judge(records.Verdict{Time: time.Unix(1, 0), Pull: run.Pull, Fate: records.Kept}))
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			for i, flow := range []cascade.Workflow{today, cheap, quick, best} {
				d := tc.did[flow.Name]
				for n := range 30 {
					add(flow, fmt.Sprintf("%d%02d", i+1, n), n < d.kept, d)
				}
			}
			tc.task.ID, tc.task.Type = "o/r#7", "fix"
			for range tc.failed {
				add(option("gone"), "7", false, deeds{})
			}
			proven := []cascade.Workflow{today, cheap, quick, best}
			c := config{ListPrices: map[string]records.Prices{tc.price: {Input: 1, Cached: 1, Output: 1}}, Workflows: map[string]cascade.Choice{"fix": {
				Accepted: 0.8, Options: []cascade.Workflow{option("turn")}, Proven: map[cascade.Difficulty][]cascade.Workflow{"small": proven, "sensitive": proven},
			}}}
			if got, err := c.pick(book, tc.task); got.Name != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("it picked %q, not %q: %v", got.Name, tc.want, err)
			}
		})
	}
}
