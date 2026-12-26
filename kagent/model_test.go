package kagent

import (
	"context"
	"slices"
	"strings"
	"testing"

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
				f := &fake{states: states, history: tc.said}
				c := start(t, f)
				got, err := c.Run(context.Background(), "r", cascade.Step{Lane: "a", Model: model}, cascade.Task{Prompt: "p", Claim: "c"}, "")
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
	if _, err := c.Run(context.Background(), "r", cascade.Step{Lane: "a", Model: model}, cascade.Task{}, ""); err == nil || !strings.Contains(err.Error(), "sub-agents are not off") || len(f.seen()) != 0 {
		t.Fatalf("a Claude lane with sub-agents: %v, %v", err, f.seen())
	}
	for _, model := range []string{"", "claude-Fable-5-2"} {
		f := &fake{states: []string{"COMPLETED"}}
		if _, err := start(t, f).Run(context.Background(), "r", cascade.Step{Lane: "a", Model: model}, cascade.Task{}, ""); err == nil || len(f.seen()) != 0 {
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
				got, err := c.Run(context.Background(), "r", cascade.Step{Lane: "a", Model: "m"}, cascade.Task{Prompt: "p", Claim: "c"}, "")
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
