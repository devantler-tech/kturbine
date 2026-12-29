package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

func TestNoCheaperCountWithoutBaselinePrices(t *testing.T) {
	c := config{State: t.TempDir()}
	if err := json.Unmarshal([]byte(`{"repeat":{"options":{"fix":[
		{"name":"today","steps":[{"model":"a"}]},
		{"name":"other","steps":[{"model":"b"}]}
	]}}}`), &c); err != nil {
		t.Fatal(err)
	}
	book, err := records.Open(c.path("records"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = book.Close() }()
	task := cascade.Task{Type: "fix", Repeat: &cascade.Repeat{Digest: "task"}}
	for _, option := range c.Repeat.Options[task.Type] {
		run := cascade.Record{
			Repeat: task.Repeat.Digest, Steps: option.Steps, Outcome: cascade.Accepted,
			Attempts: []cascade.Attempt{{Step: option.Steps[0], Tokens: &cascade.Tokens{Output: 1}}},
		}
		if err := book.Add(run); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	c.ListPrices = map[string]records.Prices{"b": {Input: 1, Cached: 1, Output: 1}}
	if err := c.compare(&out, []cascade.Task{task}); err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(out.String()) {
		fields := strings.Fields(line)
		if len(fields) > 6 && fields[0] == "other" {
			if fields[5] == "?" || fields[6] != "?" {
				t.Fatal("the option has a price but the comparison needs both prices")
			}
			return
		}
	}
	t.Fatal("missing option")
}
