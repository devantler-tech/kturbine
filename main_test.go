package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

// bench is one engine with scripted agents, GitHub, claims and containers.
type bench struct {
	priority string // what GitHub answers about it
	dir      string
	config   map[string]any

	mu     sync.Mutex
	asked  int
	model  string // what the harness says has answered
	effort string
	asks   []string // what the agents were sent
	hub    int      // how often GitHub was asked anything
	writes []string // what GitHub was asked to change
	deaf   int      // how often it will not say what became of a branch
	// With this, a session works until it is cancelled, and says here that it began.
	working chan struct{}
	// What a paid agent does with its model. A session that works on calls once.
	call func()
}

func (b *bench) path(name string) string { return filepath.Join(b.dir, name) }

func (b *bench) file(t *testing.T, name, text string) string {
	t.Helper()
	if err := os.WriteFile(b.path(name), []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
	return b.path(name)
}

func newBench(t *testing.T) *bench {
	b := &bench{priority: `{"errors":[{"message":"no fields"}]}`, dir: t.TempDir(), model: "m", effort: "high"}
	if err := os.MkdirAll(b.path("origin/o/r"), 0o700); err != nil {
		t.Fatal(err)
	}
	b.file(t, "origin/o/r/count", "one\n")
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "count"}, {"commit", "-qm", "start"}} {
		cmd := exec.Command("git", append([]string{"-C", b.path("origin/o/r"), "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	agents := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		working, call := b.working, b.call
		if working != nil && call != nil && strings.Contains(string(raw), "GetTask") {
			b.call = nil
			go call()
		}
		if strings.Contains(string(raw), "CancelTask") {
			b.working = nil
		} else {
			b.asked++
			b.asks = append(b.asks, string(raw))
		}
		b.mu.Unlock()
		if working != nil && strings.Contains(string(raw), "CancelTask") {
			b.note("session-over")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","result":{"id":"s","status":{"state":"TASK_STATE_CANCELED"}}}`)
			return
		}
		if working != nil {
			task := `{"id":"s","status":{"state":"TASK_STATE_WORKING"}}`
			if strings.Contains(string(raw), "SendMessage") {
				task = `{"task":` + task + `}`
			} else { // asked again, so the engine has noted the session
				select {
				case working <- struct{}{}:
				default:
				}
			}
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","result":`+task+`}`)
			return
		}
		if call != nil {
			call()
		}
		text, _ := json.Marshal("=== RESULT ===\ntitle: fix: count to two\nwhy: It stopped at one.\nwhat: It goes on.\n=== PATCH ===\ndiff --git a/count b/count\n--- a/count\n+++ b/count\n@@ -1 +1 @@\n-one\n+two\n=== END ===")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","result":{"task":{"id":"s","status":{"state":"TASK_STATE_COMPLETED"},"artifacts":[{"parts":[{"text":"[lane] the run starts on `+b.model+`\n`+b.level()+`\n[lane] this turn used 1 input, 2 cached, 3 written, 4 output tokens\nI will look at the file."}]},{"parts":[{"text":%s}]}]}}}`, text)
	}))
	t.Cleanup(agents.Close)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.hub++
		b.mu.Unlock()
		answer := `{"data":{"repository":{"id":"R","nameWithOwner":"o/r","isPrivate":false,"isArchived":false,"defaultBranchRef":{"name":"main"},"issue":{"state":"OPEN","timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}},"refs":{"pageInfo":{"hasNextPage":false},"nodes":[]},"ref":null,"pullRequests":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}}}}`
		if strings.Contains(string(raw), "pullRequests(headRefName") {
			b.mu.Lock()
			if b.deaf > 0 {
				b.deaf--
				answer = `{"errors":[{"message":"no"}]}`
			}
			b.mu.Unlock()
		}
		if strings.Contains(string(raw), "issueFieldValues") {
			b.mu.Lock()
			answer = b.priority
			b.mu.Unlock()
		}
		if strings.Contains(string(raw), "mutation") {
			b.mu.Lock()
			b.writes = append(b.writes, string(raw))
			b.mu.Unlock()
			answer = `{"errors":[{"message":"not today"}]}`
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(hub.Close)
	b.config = map[string]any{
		"state": b.path("state"), "stop": b.path("stop"), "sessionMinutes": 1, "maxLines": 20, "maxFiles": 2,
		"workflows": map[string]any{"fix": choice(map[string]any{"lane": "plan", "model": "m", "effort": "high"})},
		"lanes":     map[string]any{"plan": map[string]any{"agent": "ns/a", "runsPerDay": 5, "runsPerTask": 2}},
		"kagent":    map[string]any{"url": agents.URL},
		"github":    map[string]any{"api": hub.URL, "clone": "file://" + b.path("origin") + "/", "tokenFile": b.file(t, "token", "t\n")},
		"scripts": map[string]any{
			"claim": b.file(t, "claim", "echo \"$1\" >>'"+b.path("claimed")+"'\nprintf 'a%.0s' $(seq 40)\n"),
			"text":  b.file(t, "text", "cat >/dev/null\n"),
		},
		"checks": map[string]any{"docker": b.file(t, "docker", "#!/bin/sh\necho \"$1\" >>'"+b.path("docked")+"'\ncase $1 in ps) ;; *) cat >/dev/null </dev/null; echo id ;; esac\n"), "memory": "1g", "cpus": "1"},
	}
	return b
}

func (b *bench) start(t *testing.T, args ...string) (string, error) {
	t.Helper()
	raw, err := json.Marshal(b.config)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = command(context.Background(), append([]string{"-config", b.file(t, "config", string(raw))}, args...), &out, plans)
	return out.String(), err
}

// note adds a line to what the claim script writes, so their order can be read.
func (b *bench) note(what string) {
	file, err := os.OpenFile(b.path("claimed"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, _ = file.WriteString(what + "\n")
		_ = file.Close()
	}
}

func (b *bench) read(name string) string {
	raw, _ := os.ReadFile(b.path(name))
	return strings.Join(strings.Fields(string(raw)), " ")
}

const good = `{"id":"o/r#7","type":"fix","prompt":"Count to two."}`

func TestJudgeRecordsRuleVersion(t *testing.T) {
	c := config{State: t.TempDir()}
	c.GitHub.TokenFile = c.path("token")
	if err := os.WriteFile(c.GitHub.TokenFile, []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		const empty = `"timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}`
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"nameWithOwner":"o/r","issue":{%s},
			"pullRequest":{"state":"MERGED","mergedAt":"2026-01-01T00:00:00Z",%s}}}}`, empty, empty)
	}))
	defer server.Close()
	c.GitHub.API = server.URL
	book, err := records.Open(c.path("records"))
	if err != nil {
		t.Fatal(err)
	}
	for _, pull := range []string{"o/r#9", "o/r#10"} {
		if err := book.Add(cascade.Record{Task: "o/r#7", Pull: pull, Outcome: cascade.Accepted}); err != nil {
			t.Fatal(err)
		}
	}
	if err := book.Judge(records.Verdict{Time: time.Date(2026, 1, 8, 0, 0, 0, 0, time.UTC), Pull: "o/r#9", Fate: records.Kept}); err != nil {
		t.Fatal(err)
	}
	if err := book.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(c.path("records"))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	now := func() time.Time { return time.Date(2026, 1, 9, 0, 0, 0, 0, time.UTC) }
	if err := c.judge(t.Context(), &out, now); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(c.path("records"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(after, before) || bytes.Contains(before, []byte(`"ruleVersion"`)) {
		t.Fatal("existing unversioned verdict was altered")
	}
	var saved struct {
		Verdict struct {
			Fate        string `json:"fate"`
			Pull        string `json:"pull"`
			RuleVersion int    `json:"ruleVersion"`
		} `json:"verdict"`
	}
	if err := json.Unmarshal(after[len(before):], &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Verdict.Fate != "kept" || saved.Verdict.Pull != "o/r#10" || saved.Verdict.RuleVersion < 1 {
		t.Fatalf("expected a versioned verdict, got %+v", saved.Verdict)
	}
}

func TestTheProgram(t *testing.T) {
	b := newBench(t)
	task := b.file(t, "task", good)
	if _, err := b.start(t, "-task", task); err == nil {
		t.Fatal("it started without a state directory")
	}
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.start(t, "-create"); err == nil {
		t.Fatal("it made the state directory twice")
	}

	// Without -draft everything happens but the draft.
	out, err := b.start(t, "-task", task)
	if err != nil || !strings.Contains(out, "fix: count to two") || !strings.Contains(out, "+two") ||
		!strings.Contains(out, `"outcome": "held"`) || !strings.Contains(out, "shown only") {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(b.writes) != 0 || b.asked != 1 {
		t.Fatalf("GitHub was asked to change %q, the agent was asked %d times", b.writes, b.asked)
	}
	if got := b.read("claimed"); got != "acquire renew retire" {
		t.Fatalf("claims: %s", got)
	}
	if !strings.HasPrefix(b.read("docked"), "ps ") {
		t.Fatalf("old containers were not looked for first: %s", b.read("docked"))
	}
	if left, _ := filepath.Glob(b.path("state/work/*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}

	// With it GitHub is asked, and asked again until it is clear that there is no draft.
	old := again
	again = time.Millisecond
	defer func() { again = old }()
	b.deaf = 3
	if out, err = b.start(t, "-task", task, "-draft"); len(b.writes) == 0 || b.deaf != 0 {
		t.Fatalf("GitHub was not asked: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(b.read("state/records")), " {")
	if end := lines[len(lines)-1]; !strings.Contains(end, `"outcome":"held"`) || !strings.Contains(end, "not published") {
		t.Fatalf("the run has no end, or lost its attempt: %s", end)
	}
	if claimed := strings.Fields(b.read("claimed")); claimed[len(claimed)-1] != "retire" {
		t.Fatalf("the claim was not given back: %v", claimed)
	}

	// The third try is over the limit for one task, so no agent starts.
	if out, _ = b.start(t, "-task", task); b.asked != 2 || !strings.Contains(out, "2 of 2 for this task") {
		t.Fatalf("asked %d times\n%s", b.asked, out)
	}
}

func TestTheStopSwitch(t *testing.T) {
	b := newBench(t)
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	b.file(t, "stop", "")
	if _, err := b.start(t); err != nil {
		t.Fatalf("finishing the last start needs no permission: %v", err)
	}
	_, err := b.start(t, "-task", b.file(t, "task", good))
	if err == nil || !strings.Contains(err.Error(), "the stop switch is on") || b.asked != 0 || b.read("claimed") != "" {
		t.Fatalf("%v, asked %d times, claims: %s", err, b.asked, b.read("claimed"))
	}
}

// The next start ends what a dead one left: its run, its session and its claims.
func TestAfterACrash(t *testing.T) {
	b := newBench(t)
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.start(t, "-task", b.file(t, "task", good)); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(b.path("state/records"))
	if err != nil {
		t.Fatal(err)
	}
	begun, _, _ := strings.Cut(string(raw), "\n") // the start of the run, without its end
	b.file(t, "state/records", begun+"\n")
	if err := os.Mkdir(b.path("state/work/work-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	one, two := strings.Repeat("1", 40), strings.Repeat("2", 40)
	for issue, proof := range map[string]string{"1": one, "2": two} {
		b.file(t, "state/claims/"+proof+".json", `{"repo":"o/r","issue":"`+issue+`","commits":["`+proof+`"]}`)
	}
	b.file(t, "state/notes/plan.json", `{"agent":"ns/a","run":"o/r#1","claim":"`+one+`","message":{"messageId":"m"}}`)
	if _, err := b.start(t); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"claims", "notes"} {
		if left, _ := filepath.Glob(b.path("state/" + dir + "/*")); len(left) != 0 {
			t.Fatalf("left behind: %v", left)
		}
	}
	if b.asked != 2 || strings.Count(b.read("claimed"), "retire") != 3 {
		t.Fatalf("the agent was asked %d times, claims: %s", b.asked, b.read("claimed"))
	}
	if got := b.read("state/records"); !strings.Contains(got, `"outcome":"lost"`) {
		t.Fatalf("records: %s", got)
	}
	if left, _ := filepath.Glob(b.path("state/work/*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// What is not over is tried again, and nothing new starts before.
func TestItTriesAgain(t *testing.T) {
	old := again
	again = time.Millisecond
	defer func() { again = old }()
	b := newBench(t)
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	b.file(t, "docker", "#!/bin/sh\necho x >>'"+b.path("docked")+"'\ntest $(wc -l <'"+b.path("docked")+"') -ge 3 || exit 1\ncase $1 in ps) ;; *) cat >/dev/null </dev/null; echo id ;; esac\n")
	if _, err := b.start(t, "-task", b.file(t, "task", good)); err != nil || b.asked != 1 {
		t.Fatalf("asked %d times: %v", b.asked, err)
	}
	if got := b.read("docked"); !strings.HasPrefix(got, "x x x x") {
		t.Fatalf("containers: %s", got)
	}
}

func TestLanesComeAndGo(t *testing.T) {
	b := newBench(t)
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	lanes := b.config["lanes"].(map[string]any)
	lanes["new"] = lanes["plan"]
	if _, err := b.start(t); err == nil {
		t.Fatal("it started without counting the new lane's runs")
	}
	if _, err := b.start(t, "-add-lane", "other"); err == nil {
		t.Fatal("it added a lane that has no settings")
	}
	if _, err := b.start(t, "-add-lane", "new"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.start(t, "-add-lane", "new"); err == nil {
		t.Fatal("it began to count a lane's runs again")
	}
	if _, err := b.start(t); err != nil {
		t.Fatal(err)
	}
	note := b.file(t, "state/notes/new.json", "{}")
	delete(lanes, "new")
	if _, err := b.start(t); err == nil || !strings.Contains(err.Error(), "still has a session") {
		t.Fatalf("a session of a lane without settings: %v", err)
	}
	if _, err := os.Stat(note); err != nil {
		t.Fatal(err)
	}
}

func TestBadSettings(t *testing.T) {
	b := newBench(t)
	set := func(keys string, value any) func() {
		path := strings.Split(keys, ".")
		at := b.config
		for _, key := range path[:len(path)-1] {
			at = at[key].(map[string]any)
		}
		key := path[len(path)-1]
		old, had := at[key]
		at[key] = value
		return func() {
			if at[key] = old; !had {
				delete(at, key)
			}
		}
	}
	for keys, tc := range map[string]struct {
		value any
		want  string
	}{
		"state":                 {"", "state is missing"},
		"stop":                  {"stop", "absolute path"},
		"checks.cpus":           {"0", "above zero"},
		"checks.memory":         {"0", "such as 6g"},
		"checks.docker":         {"", "either docker or cluster"},
		"checks.cluster":        {map[string]any{"namespace": "n"}, "either docker or cluster"},
		"kagent.url":            {"", "kagent.url is missing"},
		"sessionMinutes":        {0, "above zero"},
		"lanes.plan.runsPerDay": {0, "both limits"},
		"lanes.plan.runsPerDai": {1, "unknown field"},
		"lanes.a/b":             {map[string]any{"agent": "x", "runsPerDay": 1, "runsPerTask": 1}, "plain name"},
		"workflows.fix":         {choice(map[string]any{"lane": "other"}), "no lane"},
		"lanes.plan.paid":       {map[string]any{"model": "m"}, "needs the meter"},
		"meter":                 {map[string]any{"listen": "127.0.0.1:0"}, "needs the meter"},
		"lanes.plan.subAgents":  {"on", "can only be off"},
	} {
		undo := set(keys, tc.value)
		if _, err := b.start(t, "-create"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", keys, err)
		}
		undo()
	}
	for _, cpus := range []string{"NaN", "Inf", "0x1p2", "-1"} {
		undo := set("checks.cpus", cpus)
		if _, err := b.start(t, "-create"); err == nil || !strings.Contains(err.Error(), "above zero") {
			t.Errorf("cpus %s: %v", cpus, err)
		}
		undo()
	}
	undo := set("workflows.fix", choice(map[string]any{"lane": "plan"}))
	if _, err := b.start(t, "-create"); err == nil || !strings.Contains(err.Error(), "needs its model") {
		t.Errorf("no model: %v", err)
	}
	undo()
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	for task, want := range map[string]string{
		`{"id":"o/other#7","type":"fix","prompt":"x"}`:                 "no checks",
		`{"id":"o/r#7","type":"feat","prompt":"x"}`:                    "no workflow",
		`{"id":"o/r#7","type":"fix","prompt":" /x"}`:                   "start with a slash",
		`{"id":"o/r#7","type":"fix","prompt":" "}`:                     "prompt is empty",
		`{"id":"o/r#7","type":"fix","prompt":"x","difficulty":"easy"}`: "no difficulty \"easy\"",
		`{"id":"o/r#7","type":"fix","prompt":"x"} {"id":"o/r#8"}`:      "more than one",
	} {
		if _, err := b.start(t, "-task", b.file(t, "task", task)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", task, err)
		}
	}
	if b.asked != 0 || b.read("claimed") != "" {
		t.Error("a bad task got as far as a claim")
	}
}

func TestAClaudeLaneNeedsItsSubAgentsOff(t *testing.T) {
	b := newBench(t)
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	b.model = "claude-opus-5-6"
	b.config["workflows"] = map[string]any{"fix": choice(map[string]any{"lane": "plan", "model": b.model, "effort": "high"})}
	task := b.file(t, "task", good)
	step := b.config["workflows"].(map[string]any)["fix"].(map[string]any)["options"].([]any)[0].(map[string]any)["steps"].([]any)[0].(map[string]any)
	for _, model := range []string{"opus", "Sonnet", "haiku", b.model} {
		step["model"] = model
		if _, err := b.start(t, "-task", task); err == nil || !strings.Contains(err.Error(), "subAgents: off") {
			t.Fatalf("%s without the setting: %v", model, err)
		}
	}
	if b.asked != 0 || b.read("claimed") != "" {
		t.Fatal("it was refused too late")
	}
	b.config["lanes"].(map[string]any)["plan"].(map[string]any)["subAgents"] = "off"
	if out, err := b.start(t, "-task", task); err != nil || b.asked != 1 || !strings.Contains(out, "passed, but not published") {
		t.Fatalf("with it: %v, %d\n%s", err, b.asked, out)
	}
}

func TestAnotherModelHoldsTheTask(t *testing.T) {
	b := newBench(t)
	b.model = "claude-fable-5-2"
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	out, _ := b.start(t, "-task", b.file(t, "task", good), "-draft")
	if !strings.Contains(out, `"outcome": "held"`) || !strings.Contains(out, "claude-fable-5-2 answered") || len(b.writes) != 0 {
		t.Fatalf("GitHub was asked to change %q\n%s", b.writes, out)
	}
	if got := b.read("claimed"); got != "acquire retire" {
		t.Fatalf("claims: %s", got)
	}
}

// choice is a type of task with one option of these steps.
func choice(steps ...any) map[string]any {
	return map[string]any{"options": []any{map[string]any{"name": "single", "steps": steps}}}
}

func TestBadChoices(t *testing.T) {
	b := newBench(t)
	b.config["lanes"].(map[string]any)["other"] = b.config["lanes"].(map[string]any)["plan"]
	option := func(name, lane, model, effort string) any {
		return map[string]any{"name": name, "steps": []any{map[string]any{"lane": lane, "model": model, "effort": effort}}}
	}
	options := func(accepted float64, all ...any) any { return map[string]any{"accepted": accepted, "options": all} }
	a, c := option("a", "plan", "m", "high"), option("c", "other", "m", "low")
	proven := func(difficulty string, accepted float64, all ...any) any {
		return map[string]any{"accepted": accepted, "options": []any{a}, "proven": map[string]any{difficulty: all}}
	}
	for want, value := range map[string]any{
		"needs an option":          options(0.5),
		"needs a name":             options(0, option("", "plan", "m", "high")),
		"and its steps":            options(0, map[string]any{"name": "a"}),
		"needs its effort":         choice(map[string]any{"lane": "plan", "model": "m"}),
		"such as high":             options(0, option("a", "plan", "m", "very high")),
		`"plan" needs its effort`:  options(0, option("a", "plan", "m", "unknown")),
		"above 0 and up to 1":      options(0, a, c),
		"several options need":     options(1.1, a, c),
		`"a" and "b" are the same`: options(1, a, option("b", "plan", "m", "high")),
		`"a" and "a" are the same`: options(1, a, option("a", "other", "m", "high")),
		`proven "easy" needs`:      proven("easy", 0.5, a),
		`proven "large" needs a known difficulty, an option`:               proven("large", 0.5),
		`proven "small" needs a known difficulty, an option, and accepted`: proven("small", 0, a),
		`there is no lane "gone"`:                                          proven("small", 0.5, option("a", "gone", "m", "high")),
	} {
		b.config["workflows"] = map[string]any{"fix": value}
		if _, err := b.start(t, "-create"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	b.config["workflows"] = map[string]any{"fix": options(0.7, a, c)}
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
}

// No model is ruled out by its name. The evidence decides.
func TestAnyModelMayBeAnOption(t *testing.T) {
	b := newBench(t)
	b.config["lanes"].(map[string]any)["plan"].(map[string]any)["subAgents"] = "off"
	b.config["workflows"] = map[string]any{"fix": choice(map[string]any{"lane": "plan", "model": "claude-fable-5-2", "effort": "high"})}
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
}

func TestAnotherEffortHoldsTheTask(t *testing.T) {
	for said, want := range map[string]string{"low": "high effort, but it ran at low", "": "at which effort"} {
		b := newBench(t)
		b.effort = said
		if _, err := b.start(t, "-create"); err != nil {
			t.Fatal(err)
		}
		out, _ := b.start(t, "-task", b.file(t, "task", good), "-draft")
		if !strings.Contains(out, `"outcome": "held"`) || !strings.Contains(out, want) || len(b.writes) != 0 {
			t.Fatalf("GitHub was asked to change %q\n%s", b.writes, out)
		}
	}
}

// Every start is a new process, so the turns come from the records.
func TestOptionsTakeTurns(t *testing.T) {
	b := newBench(t)
	b.config["workflows"] = map[string]any{"fix": map[string]any{"accepted": 0.7, "options": []any{
		map[string]any{"name": "a", "steps": []any{map[string]any{"lane": "plan", "model": "m", "effort": "high"}}},
		map[string]any{"name": "b", "steps": []any{map[string]any{"lane": "plan", "model": "m", "effort": "low"}}},
	}}}
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	task := b.file(t, "task", good)
	out, err := b.start(t, "-task", task)
	if err != nil || !strings.Contains(out, `"workflow": "a"`) || !strings.Contains(out, `"effort": "high"`) || !strings.Contains(out, `"output": 4`) {
		t.Fatalf("%v\n%s", err, out)
	}
	// The held run was no turn. One that finished is.
	raw, _ := os.ReadFile(b.path("state/records"))
	b.file(t, "state/records", string(raw)+`{"run":{"task":"o/r#1","type":"fix","difficulty":"sensitive","steps":[{"lane":"plan","model":"m","effort":"high"}],"outcome":"rejected"}}`+"\n")
	b.effort = "low"
	if out, err = b.start(t, "-task", task); err != nil || !strings.Contains(out, `"workflow": "b"`) || !strings.Contains(out, "shown only") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// level is the harness's line about its effort, if it writes one.
func (b *bench) level() string {
	if b.effort == "" {
		return ""
	}
	return "[lane] this turn ran at " + b.effort + " effort"
}
