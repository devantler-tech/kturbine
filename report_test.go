package main

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

// did is what an option did: finished tasks with their outcome, and what one session used.
type did struct {
	kept, rejected int
	output         int // tokens of a session, or no line at all below zero
	paid           int
}

func (d did) records(level string) string {
	var lines strings.Builder
	for i := range d.kept + d.rejected {
		task := fmt.Sprintf("o/r#%s%d", level, i)
		outcome, pull := "rejected", ""
		if i < d.kept {
			outcome, pull = "accepted", task+"0"
		}
		used := fmt.Sprintf(`"tokens":{"output":%d},`, d.output)
		if d.output < 0 {
			used = ""
		}
		step := `{"lane":"plan","model":"m","effort":"` + level + `"}`
		fmt.Fprintf(&lines, `{"run":{"task":%q,"type":"fix","workflow":"old name","steps":[%s],"outcome":%q,"pull":%q,"attempts":[{"step":%s,%s"costMicroUSD":%d,"seconds":60}]}}`+"\n", task, step, outcome, pull, step, used, d.paid)
		if pull != "" {
			fmt.Fprintf(&lines, `{"verdict":{"time":"2026-01-01T00:00:00Z","pull":%q,"fate":"kept"}}`+"\n", pull)
		}
	}
	return lines.String()
}

func TestTheReport(t *testing.T) {
	good := did{kept: 24, rejected: 6, output: 1000}
	for name, tc := range map[string]struct {
		low, high did
		price     string
		want      []string
	}{
		"the cheapest that reaches it": {good, did{kept: 30, output: 1300}, "m", []string{`suggests "low"`, "24 (80%)", "$0.0125", "$0.0130", "9 OF 10 DONE IN", "1m0s"}},
		// Its sessions are cheaper, but too many of them fail.
		"with its failed attempts": {good, did{kept: 30, output: 1200}, "m", []string{`suggests "high"`, "$0.0125", "$0.0120"}},
		"not good enough":          {did{kept: 23, rejected: 7, output: 1}, did{kept: 30, output: 9000}, "m", []string{`suggests "high"`}},
		"neither is good enough":   {did{kept: 1, rejected: 29}, did{rejected: 30}, "m", []string{"no suggestion, no option reaches"}},
		"too few":                  {good, did{kept: 29, output: 1}, "m", []string{`no suggestion, "high" has 29 finished tasks, and fewer than 30 are too few`}},
		"nothing yet":              {good, did{}, "m", []string{`no suggestion, "high" has 0 finished tasks`}},
		"tokens nobody said":       {good, did{kept: 30, output: -1}, "m", []string{`no suggestion, nobody said how many tokens "m" used with "high"`, "?"}},
		"no price":                 {good, good, "other", []string{`no suggestion, listPrices has no "m"`, "?"}},
		"money":                    {did{kept: 30, paid: 5000}, did{kept: 30, paid: 4000}, "other", []string{`suggests "high"`, "$0.0040"}},
		"money and a subscription": {did{kept: 30, paid: 5000}, good, "m", []string{"no suggestion, money and subscription runs"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			option := func(name string) any {
				return map[string]any{"name": name, "steps": []any{map[string]any{"lane": "plan", "model": "m", "effort": name}}}
			}
			b.config["workflows"] = map[string]any{"fix": map[string]any{"accepted": 0.8, "options": []any{option("low"), option("high")}}}
			b.config["listPrices"] = map[string]any{tc.price: map[string]any{"input": 1, "cached": 1, "output": 10}}
			if _, err := b.start(t, "-create"); err != nil {
				t.Fatal(err)
			}
			lines := tc.low.records("low") + tc.high.records("high") + did{rejected: 1}.records("max")
			b.file(t, "state/records", lines)
			out, err := b.start(t, "-report")
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range append(tc.want, "old name (not in the settings)", "plan: m at max") {
				if !strings.Contains(out, want) {
					t.Errorf("%q is missing in\n%s", want, out)
				}
			}
			if raw, _ := os.ReadFile(b.path("state/records")); string(raw) != lines || b.asked != 0 {
				t.Fatal("it did more than print")
			}
		})
	}
}

func TestTheReportOfOneOption(t *testing.T) {
	b := newBench(t)
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.start(t, "-report"); err == nil {
		t.Fatal("there are no records yet")
	}
	b.file(t, "state/records", did{kept: 40}.records("high")+
		`{"run":{"task":"o/r#1","type":"fix","workflow":"single","steps":[{"lane":"plan","model":"m","effort":"high"}],"outcome":"held"}}`+"\n")
	out, err := b.start(t, "-report")
	if err != nil || !strings.Contains(out, "fix: no suggestion, there is only one option") || strings.Contains(out, "not in the settings") {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := b.start(t, "-report", "-judge"); err == nil {
		t.Fatal("it took two commands")
	}
	b.config["listPrices"] = map[string]any{"m": map[string]any{"input": 1, "cached": 1}}
	if _, err := b.start(t, "-report"); err == nil || !strings.Contains(err.Error(), `listPrices "m"`) {
		t.Fatalf("a price that was left out: %v", err)
	}
}

func TestTheReportKeepsDifficultiesApart(t *testing.T) {
	b := newBench(t)
	option := func(name string) any {
		return map[string]any{"name": name, "steps": []any{map[string]any{"lane": "plan", "model": "m", "effort": name}}}
	}
	b.config["workflows"] = map[string]any{"fix": map[string]any{"accepted": 0.8, "options": []any{option("low"), option("high")}}}
	b.config["listPrices"] = map[string]any{"m": map[string]any{"input": 1, "cached": 1, "output": 10}}
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	// Low is cheap and good enough, high is dearer and better.
	as := func(difficulty, lines string) string {
		return strings.ReplaceAll(lines, `"type":"fix"`, `"type":"fix","difficulty":"`+difficulty+`"`)
	}
	both := did{kept: 24, rejected: 6, output: 100}.records("low") + did{kept: 30, output: 9000}.records("high")
	b.file(t, "state/records", as("small", both)+strings.ReplaceAll(as("sensitive", both), "o/r#", "o/r#9")+
		strings.ReplaceAll(as("large", did{kept: 30, output: 1}.records("low")), "o/r#", "o/r#8"))
	out, err := b.start(t, "-report")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`fix small: suggests "low", the cheapest option that reaches 80%.`,
		`fix sensitive: suggests "high", the option with the most accepted results that reaches 80%.`,
		`fix large: no suggestion, "high" has 0 finished tasks`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is missing in\n%s", want, out)
		}
	}
	// Options that are only proven are in the settings too, and they are what is compared.
	b.config["workflows"] = map[string]any{"fix": map[string]any{"accepted": 0.8, "options": []any{option("max")}, "proven": map[string]any{"small": []any{option("low"), option("high")}}}}
	if out, err = b.start(t, "-report"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `fix small: suggests "low"`) || strings.Count(out, "not in the settings") != 3 { // large low, sensitive low and high
		t.Errorf("the proven options are missing in\n%s", out)
	}
	// Low was good for a long time, and its latest tasks all failed. No more task goes there.
	b.file(t, "state/records", as("small", did{kept: 300, output: 100}.records("low")+
		strings.ReplaceAll(did{rejected: 30, output: 100}.records("low"), "o/r#", "o/r#7")+did{kept: 30, output: 9000}.records("high")))
	if out, err = b.start(t, "-report"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `fix small: suggests "high"`) || !strings.Contains(out, "300 (91%)") {
		t.Errorf("it doesn't go by the latest tasks, or hides the old ones:\n%s", out)
	}
}

func TestARecordSaysHowHardAndHowUrgent(t *testing.T) {
	for file, want := range map[string]string{
		good: `"difficulty":"sensitive"`, // nobody said it, so the hardest counts
		strings.Replace(good, `"prompt"`, `"difficulty":"small","urgent":true,"prompt"`, 1): `"difficulty":"small","urgent":true`,
	} {
		b := newBench(t)
		if _, err := b.start(t, "-create"); err != nil {
			t.Fatal(err)
		}
		if _, err := b.start(t, "-task", b.file(t, "task", file)); err != nil {
			t.Logf("the run ended with: %v", err)
		}
		if got := b.read("state/records"); strings.Count(got, want) != 2 { // its start and its end
			t.Errorf("%s is not in both records:\n%s", want, got)
		}
	}
}

func TestThePriorityIsLookedUp(t *testing.T) {
	b := newBench(t)
	b.priority = `{"data":{"repository":{"issue":{"issueFieldValues":{"nodes":[{"name":"Urgent","field":{"name":"Priority"}}]}}}}}`
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.start(t, "-task", b.file(t, "task", good)); err != nil {
		t.Logf("the run ended with: %v", err)
	}
	if got := b.read("state/records"); strings.Count(got, `"urgent":true`) != 2 {
		t.Errorf("the records don't say that it is urgent:\n%s", got)
	}
}

func TestSensitiveTasksAreComparedWithoutTheirCost(t *testing.T) {
	step := func(lane string) []cascade.Step { return []cascade.Step{{Lane: lane, Model: lane}} }
	choice := cascade.Choice{Accepted: 0.8, Options: []cascade.Workflow{{Name: "plan", Steps: step("plan")}, {Name: "paid", Steps: step("paid")}}}
	for difficulty, want := range map[cascade.Difficulty]string{"sensitive": "paid", "small": ""} {
		results := []records.Result{
			{Type: "fix", Difficulty: difficulty, Steps: step("plan"), Finished: 30, Accepted: 27, Runs: 30, Worth: 1, NoPrice: "plan"},
			{Type: "fix", Difficulty: difficulty, Steps: step("paid"), Finished: 30, Accepted: 29, Paid: 1000},
		}
		if got, err := suggest("fix", difficulty, choice, results); got != want || (err == nil) != (want != "") {
			t.Errorf("%s: suggests %q, %v", difficulty, got, err)
		}
	}
}
