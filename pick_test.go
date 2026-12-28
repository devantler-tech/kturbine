package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

func TestTheSituationDecides(t *testing.T) {
	option := func(name string) cascade.Workflow {
		lane := "plan"
		if name == "best" {
			lane = "other"
		}
		return cascade.Workflow{Name: name, Steps: []cascade.Step{{Lane: lane, Model: "m", Effort: name}}}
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
		used   map[string]float64 // of each lane's week, half of which is over
		want   string
	}{
		"normal, the lowest cost":                     {usual, "small", cascade.Task{Difficulty: "small"}, 0, "m", nil, "cheap"},
		"urgent, the shortest time":                   {usual, "small", cascade.Task{Difficulty: "small", Urgent: true}, 0, "m", nil, "quick"},
		"sensitive, the most accepted":                {usual, "sensitive", cascade.Task{Difficulty: "sensitive"}, 0, "m", nil, "best"},
		"sensitive and urgent":                        {usual, "sensitive", cascade.Task{Difficulty: "sensitive", Urgent: true}, 0, "m", nil, "best"},
		"cheap, but not good enough":                  {with("cheap", deeds{23, 1, 1}), "small", cascade.Task{Difficulty: "small"}, 0, "m", nil, "today"},
		"quick, but fewer than nine of ten":           {with("quick", deeds{26, 1, 1}), "small", cascade.Task{Difficulty: "small", Urgent: true}, 0, "m", nil, "today"},
		"urgent, but none has a time":                 {map[string]deeds{"today": {25, 1000, 500}, "cheap": {25, 100, 900}, "quick": {26, 2000, 60}, "best": {26, 5000, 700}}, "small", cascade.Task{Difficulty: "small", Urgent: true}, 0, "m", nil, "cheap"},
		"without a price, the task waits":             {usual, "small", cascade.Task{Difficulty: "small"}, 0, "other", nil, ""},
		"no evidence for this difficulty":             {usual, "large", cascade.Task{Difficulty: "small"}, 0, "m", nil, "today"},
		"nothing proven for this difficulty":          {usual, "large", cascade.Task{Difficulty: "large"}, 0, "m", nil, "turn"},
		"all have become worse":                       {map[string]deeds{"today": {1, 1, 1}, "cheap": {1, 1, 1}, "quick": {1, 1, 1}, "best": {1, 1, 1}}, "small", cascade.Task{Difficulty: "small"}, 0, "m", nil, "turn"},
		"after a failed try, nothing at large":        {usual, "small", cascade.Task{Difficulty: "small"}, 1, "m", nil, "cheap"},
		"after two failed tries":                      {usual, "sensitive", cascade.Task{Difficulty: "small"}, 2, "m", nil, "best"},
		"after many failed tries":                     {usual, "sensitive", cascade.Task{Difficulty: "small"}, 9, "m", nil, "best"},
		"both plans have some left":                   {usual, "small", cascade.Task{Difficulty: "small"}, 0, "m", map[string]float64{"plan": 20, "other": 30}, "quick"},
		"only one plan has some left":                 {usual, "small", cascade.Task{Difficulty: "small"}, 0, "m", map[string]float64{"plan": 60, "other": 20}, "best"},
		"sensitive, though plans have some left over": {usual, "sensitive", cascade.Task{Difficulty: "sensitive"}, 0, "m", map[string]float64{"plan": 20, "other": 60}, "best"},
		"nobody measured the time":                    {map[string]deeds{"today": {27, 1000, 0}, "cheap": {25, 100, 0}, "quick": {27, 2000, 0}, "best": {30, 5000, 0}}, "small", cascade.Task{Difficulty: "small"}, 0, "m", map[string]float64{"plan": 20, "other": 20}, "cheap"},
		"no plan has any left":                        {usual, "small", cascade.Task{Difficulty: "small"}, 0, "m", map[string]float64{"plan": 51, "other": 90}, "cheap"},
		"some left, but urgent":                       {usual, "small", cascade.Task{Difficulty: "small", Urgent: true}, 0, "m", map[string]float64{"plan": 20, "other": 20}, "quick"},
		"some left, but without a price":              {usual, "small", cascade.Task{Difficulty: "small"}, 0, "nothing", map[string]float64{"plan": 20, "other": 20}, ""},
		"some left, but without evidence":             {usual, "large", cascade.Task{Difficulty: "small"}, 0, "m", map[string]float64{"plan": 20, "other": 20}, "today"},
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
			now := time.Now()
			for lane, used := range tc.used {
				step := cascade.Step{Lane: lane, Model: "m", Effort: "any"}
				if err := book.Add(cascade.Record{Time: now, Task: "o/r#8", Type: "feat", Steps: []cascade.Step{step}, Outcome: cascade.Held, Attempts: []cascade.Attempt{
					{Step: step, Tokens: &cascade.Tokens{Week: &cascade.Week{Used: used, Resets: now.Add(84 * time.Hour), Seen: now}}},
				}}); err != nil {
					t.Fatal(err)
				}
			}
			proven := []cascade.Workflow{today, cheap, quick, best}
			c := config{ListPrices: map[string]records.Prices{tc.price: {Input: 1, Cached: 1, Output: 1}}, Workflows: map[string]cascade.Choice{"fix": {
				Accepted: 0.8, Options: []cascade.Workflow{option("turn")}, Proven: map[cascade.Difficulty][]cascade.Workflow{"small": proven, "sensitive": proven},
			}}}
			got, spared, err := c.pick(book, tc.task, now)
			if got.Name != tc.want || spared != strings.HasSuffix(name, "some left") || (err != nil) != (tc.want == "") {
				t.Fatalf("it picked %q, not %q, spared: %v, %v", got.Name, tc.want, spared, err)
			}
		})
	}
}
