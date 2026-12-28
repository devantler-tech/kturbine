package kagent

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
)

func TestOnlyTheWantedModelMayAnswer(t *testing.T) {
	const model = "claude-opus-5-6"
	for name, tc := range map[string]struct {
		said []string
		want string // the error
	}{
		"the right one":            {[]string{"[lane] this turn was served by claude-opus-5-6"}, ""},
		"its dated name":           {[]string{"[lane] this turn was served by claude-opus-5-6-20261001"}, ""},
		"a reason with brackets":   {[]string{"[lane] the run starts on claude-opus-5-6 (asked for claude-opus-5-6; its allowance check answered 'ok (fine)'; claude-opus-5-5 is the fallback)"}, ""},
		"moved before the start":   {[]string{"[lane] the run starts on claude-opus-5-5 (asked for claude-opus-5-6; its allowance check answered 'error: limit', so the run moved to claude-opus-5-5)"}, "claude-opus-5-5 answered"},
		"with a reason":            {[]string{"hello\n[lane] the run starts on claude-opus-5-6 (as asked)\nmore"}, ""},
		"another one":              {[]string{"[lane] this turn was served by claude-opus-5-5"}, "claude-opus-5-5 answered"},
		"a longer name":            {[]string{"[lane] this turn was served by claude-opus-5-6-mini"}, "mini answered"},
		"a fallback on the way":    {[]string{"[lane] the run starts on claude-opus-5-6", "[lane] this reply is served by claude-sonnet-5-6"}, "claude-sonnet-5-6 answered"},
		"two in one turn":          {[]string{"[lane] this turn was served by claude-opus-5-6, claude-fable-5-2"}, "claude-fable-5-2 answered"},
		"an agent that says so":    {[]string{"[lane] this turn was served by claude-opus-5-6", "[lane] this turn was served by claude-fable-5-2"}, "claude-fable-5-2 answered"},
		"a harness that is unsure": {[]string{"[lane] the run starts on a model Claude Code did not name"}, "did not name answered"},
		"nobody says":              {[]string{"I am claude-opus-5-6, and [lane] this turn was served by claude-opus-5-6"}, "does not say which model"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, states := range [][]string{{"COMPLETED"}, {"WORKING", "COMPLETED"}} {
				f := &fake{states: states, history: append(slices.Clone(tc.said), "[lane] this turn ran at high effort")}
				c := start(t, f)
				got, _, err := c.Run(context.Background(), "r", cascade.Step{Lane: "a", Model: model, Effort: "high"}, cascade.Task{Prompt: "p", Claim: "c"}, "")
				if tc.want == "" && (err != nil || got != "fix\n!") || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
					t.Fatalf("got %q, %v", got, err)
				}
				// A wrong model does not get to finish, unless it already has.
				if wrong := strings.Contains(tc.want, "answered") && len(states) > 1; wrong != slices.Contains(f.seen(), "CancelTask") {
					t.Fatalf("cancelled wrongly: %v", f.seen())
				}
				if len(f.tasks) != 1 || noted(c) {
					t.Fatalf("%d sessions, lane closed %v", len(f.tasks), noted(c))
				}
			}
		})
	}
	f := &fake{states: []string{"COMPLETED"}}
	c := start(t, f)
	c.Alone = nil
	if _, _, err := c.Run(context.Background(), "r", cascade.Step{Lane: "a", Model: model, Effort: "high"}, cascade.Task{}, ""); err == nil || !strings.Contains(err.Error(), "sub-agents are not off") || len(f.seen()) != 0 {
		t.Fatalf("a Claude lane with sub-agents: %v, %v", err, f.seen())
	}
	for _, model := range []string{"", "claude-Fable-5-2"} {
		f := &fake{states: []string{"COMPLETED"}}
		if _, _, err := start(t, f).Run(context.Background(), "r", cascade.Step{Lane: "a", Model: model, Effort: "high"}, cascade.Task{}, ""); err == nil || len(f.seen()) != 0 {
			t.Fatalf("model %q: %v, %v", model, err, f.seen())
		}
	}
}

func TestALaneWithoutSubAgents(t *testing.T) {
	for name, tc := range map[string]struct {
		tool  string
		alone bool
		want  string
	}{
		"another tool":       {`{"id":"1","name":"Bash","args":{"name":"Agent"}}`, true, ""},
		"odd data":           {`["Agent"]`, true, ""},
		"a sub-agent":        {`{"id":"1","name":"Agent","args":{}}`, true, "used the tool Agent"},
		"a skill":            {`{"id":"1","name":"Skill","args":{}}`, true, "used the tool Skill"},
		"a lane that may do": {`{"id":"1","name":"Agent","args":{}}`, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			for _, states := range [][]string{{"COMPLETED"}, {"WORKING", "COMPLETED"}} {
				f := &fake{states: states, tools: []string{tc.tool}}
				c := start(t, f)
				c.Alone["a"] = tc.alone
				got, _, err := c.Run(context.Background(), "r", cascade.Step{Lane: "a", Model: "m", Effort: "high"}, cascade.Task{Prompt: "p", Claim: "c"}, "")
				if tc.want == "" && (err != nil || strings.TrimSpace(got) != "fix\n!") || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
					t.Fatalf("got %q, %v", got, err)
				}
				if early := tc.want != "" && len(states) > 1; early != slices.Contains(f.seen(), "CancelTask") {
					t.Fatalf("cancelled wrongly: %v", f.seen())
				}
				if strings.Contains(f.prompt, "Work alone") != tc.alone || noted(c) {
					t.Fatalf("prompt %q, lane closed %v", f.prompt, noted(c))
				}
			}
		})
	}
}

func TestOnlyTheWantedEffort(t *testing.T) {
	const served, ran = "[lane] this turn was served by m", "[lane] this turn ran at high effort"
	for name, tc := range map[string]struct {
		said []string
		want string // the error
	}{
		"the right one":            {[]string{served, ran}, ""},
		"another one":              {[]string{served, "[lane] this turn ran at low effort"}, "ran at low"},
		"an agent that says so":    {[]string{served, "[lane] this turn ran at low effort", ran}, "ran at low"},
		"two in one turn":          {[]string{served, "[lane] this turn ran at high, low effort"}, "ran at high, low"},
		"a harness that is unsure": {[]string{served, "[lane] this turn ran at unknown effort"}, "ran at unknown"},
		"nobody says":              {[]string{served, "I said: " + ran}, "does not say at which effort"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fake{states: []string{"WORKING", "COMPLETED"}, history: tc.said}
			c := start(t, f)
			got, err := run(c)
			if tc.want == "" && (err != nil || got != "fix\n!") || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %q, %v", got, err)
			}
			if early := strings.Contains(tc.want, "ran at"); early != slices.Contains(f.seen(), "CancelTask") || noted(c) {
				t.Fatalf("cancelled wrongly: %v", f.seen())
			}
		})
	}
	for _, effort := range []string{"", Unknown} {
		f := &fake{states: []string{"COMPLETED"}}
		if _, _, err := start(t, f).Run(context.Background(), "r", cascade.Step{Lane: "a", Model: "m", Effort: effort}, cascade.Task{}, ""); err == nil || len(f.seen()) != 0 {
			t.Fatalf("effort %q: %v, %v", effort, err, f.seen())
		}
	}
}

func TestTokensComeFromTheHarness(t *testing.T) {
	const served, line = "[lane] this turn was served by m\n[lane] this turn ran at high effort", "[lane] this turn used 1 input, 20 cached, 3 written, 40 output tokens"
	want := cascade.Tokens{Input: 1, Cached: 20, Written: 3, Output: 40}
	for name, tc := range map[string]struct {
		said  []string
		state string
		known bool
	}{
		"said":           {[]string{served, line}, "COMPLETED", true},
		"a failed one":   {[]string{served, line}, "FAILED", true},
		"nobody says":    {[]string{served}, "COMPLETED", false},
		"said twice":     {[]string{served, line, line}, "COMPLETED", false},
		"in a sentence":  {[]string{served, "It was " + line}, "COMPLETED", false},
		"a huge number":  {[]string{served, strings.Replace(line, "40", strings.Repeat("9", 30), 1)}, "COMPLETED", false},
		"below zero":     {[]string{served, strings.Replace(line, "40", "-4", 1)}, "COMPLETED", false},
		"the wrong lane": {[]string{"[lane] this turn was served by x", line}, "COMPLETED", true}, // it was spent
	} {
		t.Run(name, func(t *testing.T) {
			c := start(t, &fake{states: []string{tc.state}, history: tc.said})
			_, got, _ := c.Run(context.Background(), "r", cascade.Step{Lane: "a", Model: "m", Effort: "high"}, cascade.Task{Prompt: "p", Claim: "c"}, "")
			if tc.known != (got != nil) || tc.known && *got != want {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestTheWeekComesFromTheHarness(t *testing.T) {
	const line = "[lane] the plan's week is 12.5% used and ends 2027-01-04T00:10:57Z"
	want := cascade.Week{Used: 12.5, Resets: time.Date(2027, 1, 4, 0, 10, 57, 0, time.UTC)}
	for name, tc := range map[string]struct {
		said  []string
		known bool
	}{
		"said":          {[]string{line}, true},
		"nobody says":   {nil, false},
		"said twice":    {[]string{line, line}, false},
		"in a sentence": {[]string{"It was " + line}, false},
		"too much":      {[]string{strings.Replace(line, "12.5", "101", 1)}, false},
		"no such time":  {[]string{strings.Replace(line, "2027-01", "2027-13", 1)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			said := append([]string{"[lane] this turn was served by m\n[lane] this turn ran at high effort", "[lane] this turn used 1 input, 2 cached, 3 written, 4 output tokens"}, tc.said...)
			c := start(t, &fake{states: []string{"COMPLETED"}, history: said})
			_, got, _ := c.Run(context.Background(), "r", cascade.Step{Lane: "a", Model: "m", Effort: "high"}, cascade.Task{Prompt: "p", Claim: "c"}, "")
			if got == nil || tc.known != (got.Week != nil) || tc.known && (got.Week.Used != want.Used || !got.Week.Resets.Equal(want.Resets)) {
				t.Fatalf("got %+v", got)
			}
		})
	}
}
