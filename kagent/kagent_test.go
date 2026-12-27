package kagent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
)

// fake is a kagent that keeps one task per message ID, like the real one.
type fake struct {
	mu       sync.Mutex
	order    []string // what happened, across kagent and the lane
	tasks    map[string]string
	states   []string // of GetTask, the last one repeats
	cancel   []string // of CancelTask, the last one repeats
	polls    int
	cancels  int
	history  []string // what the harness said on the way
	tools    []string // the data of its tool calls
	prompt   string
	silent   bool // it has not begun
	loseSend int  // answers to lose after the task was made
}

func (f *fake) log(what string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, what)
}

// seen is what happened so far.
func (f *fake) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.order)
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body struct {
		Method string `json:"method"`
		Params struct {
			ID            string  `json:"id"`
			Message       message `json:"message"`
			Configuration struct {
				ReturnImmediately bool `json:"returnImmediately"`
			} `json:"configuration"`
		} `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if r.URL.Path != "/agents/ns/agent" || r.Header.Get("A2A-Version") != "1.0" || body.Method == "SendMessage" && !body.Params.Configuration.ReturnImmediately {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	f.order = append(f.order, body.Method)
	pick := func(states []string, n *int) string {
		state := states[min(*n, len(states)-1)]
		*n++
		return state
	}
	id, state := body.Params.ID, "WORKING"
	switch body.Method {
	case "SendMessage":
		if f.tasks[body.Params.Message.ID] == "" {
			f.tasks[body.Params.Message.ID] = "task-of-" + body.Params.Message.ID
		}
		id = f.tasks[body.Params.Message.ID]
		if parts := body.Params.Message.Parts; len(parts) > 0 {
			f.prompt = parts[0].Text
		}
		if f.loseSend > 0 {
			f.loseSend--
			state = "LOST"
		}
	case "GetTask":
		state = pick(f.states, &f.polls)
	case "CancelTask":
		state = pick(f.cancel, &f.cancels)
	}
	switch state {
	case "LOST":
		w.WriteHeader(http.StatusBadGateway)
		return
	case "ERROR":
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","error":{"code":-32001,"message":"task not found"}}`))
		return
	case "BIG":
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","result":{"id":"` + id + `","history":[{"role":"ROLE_AGENT","parts":[{"text":"[lane] this turn was served by m\n[lane] this turn ran at high effort"},{"text":"` + strings.Repeat("\\n", 20<<20) + `"}]}],"status":{"state":"TASK_STATE_COMPLETED"},"artifacts":[{"parts":[{"text":"fix"}]},{"parts":[{"text":"!"}]}]}}`))
		return
	case "NULL":
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","result":null}`))
		return
	}
	said := []any{map[string]any{"role": "ROLE_USER", "parts": []part{{Text: "[lane] this turn was served by the text we sent"}}}}
	for _, line := range f.history {
		said = append(said, map[string]any{"role": "ROLE_AGENT", "parts": []part{{Text: line}}})
	}
	artifacts := []any{map[string]any{"parts": []part{{Text: "f"}, {Text: "ix"}}}, map[string]any{"parts": []part{{Text: "!"}}}}
	for _, data := range f.tools {
		artifacts = append([]any{map[string]any{"parts": []part{{Data: json.RawMessage(data)}}}}, artifacts...)
	}
	var result any = map[string]any{"id": id, "history": said, "status": map[string]any{"state": "TASK_STATE_" + state},
		"artifacts": artifacts}
	if body.Method == "SendMessage" || f.silent {
		delete(result.(map[string]any), "history") // it has only just begun
		delete(result.(map[string]any), "artifacts")
	}
	if body.Method == "SendMessage" {
		result = map[string]any{"task": result}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "result": result})
}

func start(t *testing.T, f *fake) *Client {
	t.Helper()
	f.tasks = map[string]string{}
	if f.history == nil {
		f.history = []string{"[lane] this turn was served by m\n[lane] this turn ran at high effort"}
	}
	if f.cancel == nil {
		f.cancel = []string{"CANCELED"}
	}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	return &Client{
		URL: server.URL, Agents: map[string]string{"a": "ns/agent"}, Alone: map[string]bool{"a": true}, HTTP: server.Client(), Notes: t.TempDir(),
		Poll: time.Millisecond, Limit: 20 * time.Second, Grace: 20 * time.Second,
		Open: func(string, string) (func() error, error) {
			f.log("open")
			return func() error { f.log("close"); return nil }, nil
		},
		Allowed: func() error { return nil },
		Free:    func(proof string) error { f.log("free " + proof); return nil },
		Collect: func(_ context.Context, _ cascade.Task, answer string) (string, error) { return answer, nil },
	}
}

func run(c *Client) (string, error) {
	got, _, err := c.Run(context.Background(), "r", cascade.Step{Lane: "a", Model: "m", Effort: "high"}, cascade.Task{Prompt: "p", Claim: "new proof"}, "want 3")
	return got, err
}

func noted(c *Client) bool { _, err := os.Stat(c.path("a")); return err == nil }

func TestRun(t *testing.T) {
	stopped := errors.New("switch is on")
	for name, tc := range map[string]struct {
		states, cancel []string
		loseSend       int
		stopAfter      int
		want, err      string
		cancelled      bool
		closed         bool // the lane has to stay closed
	}{
		"completes":               {states: []string{"WORKING", "COMPLETED"}, want: "fix\n!"},
		"fails":                   {states: []string{"FAILED"}, err: "TASK_STATE_FAILED"},
		"asks a question":         {states: []string{"INPUT_REQUIRED"}, err: "asked for input", cancelled: true},
		"stopped on the way":      {states: []string{"WORKING"}, stopAfter: 3, err: "switch is on", cancelled: true},
		"kagent is gone":          {states: []string{"WORKING", "LOST"}, cancel: []string{"LOST"}, err: "may still be running", cancelled: true, closed: true},
		"runs past its limit":     {states: []string{"WORKING"}, err: "deadline", cancelled: true},
		"a state nobody knows":    {states: []string{"UNSPECIFIED"}, err: "deadline", cancelled: true},
		"an empty answer":         {states: []string{"NULL", "COMPLETED"}, want: "fix\n!"},
		"only empty answers":      {states: []string{"NULL"}, err: "lost the session", cancelled: true},
		"kagent answers an error": {states: []string{"ERROR"}, err: "task not found", cancelled: true},
		"a very long session":     {states: []string{"BIG"}, want: "fix\n!"},
		"cancel takes a while":    {states: []string{"INPUT_REQUIRED"}, cancel: []string{"LOST", "WORKING", "CANCELED"}, err: "asked for input", cancelled: true},
		"cancel does not work":    {states: []string{"INPUT_REQUIRED"}, cancel: []string{"WORKING"}, err: "stays closed", cancelled: true, closed: true},
		"the first answer lost":   {loseSend: 2, states: []string{"COMPLETED"}, want: "fix\n!"},
		"every send answer lost":  {loseSend: 7, states: []string{"WORKING"}, err: "could not start", cancelled: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &fake{states: tc.states, cancel: tc.cancel, loseSend: tc.loseSend}
			c := start(t, f)
			// Only what has to run out of time gets little of it: this computer is busy.
			if tc.err == "deadline" {
				c.Limit = 300 * time.Millisecond
			}
			if tc.closed {
				c.Grace = 300 * time.Millisecond
			}
			asked := 0
			c.Allowed = func() error {
				if asked++; tc.stopAfter > 0 && asked > tc.stopAfter {
					return stopped
				}
				return nil
			}
			got, err := run(c)
			if errors.Is(err, cascade.ErrStuck) != (name == "runs past its limit") {
				t.Fatalf("whether the agent got stuck is wrong: %v", err)
			}
			if errors.Is(err, cascade.ErrStillRunning) != tc.closed {
				t.Fatalf("whether it may still run is wrong: %v", err)
			}
			if got != tc.want || (err == nil) != (tc.err == "") || (err != nil && !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("got %q, %v", got, err)
			}
			if slices.Contains(f.seen(), "CancelTask") != tc.cancelled || noted(c) != tc.closed || len(f.tasks) != 1 {
				t.Fatalf("lane closed %v, %d tasks, %v", noted(c), len(f.tasks), f.seen())
			}
			if tc.cancelled && slices.Index(f.seen(), "close") > slices.Index(f.seen(), "CancelTask") {
				t.Fatalf("the lane was open while the session was cancelled: %v", f.seen())
			}
			if tc.stopAfter > 0 && f.polls != tc.stopAfter {
				t.Fatalf("stopped after %d polls", f.polls)
			}
		})
	}
}

// A crash leaves the note. The next run ends that session before its own starts.
func TestASessionLeftBehindIsEndedFirst(t *testing.T) {
	for name, tc := range map[string]struct {
		task   string
		cancel string
		want   bool
	}{
		"known task":          {"task-of-old", "CANCELED", true},
		"answer never came":   {"", "CANCELED", true},
		"it had ended itself": {"task-of-old", "COMPLETED", true},
		"it is over already":  {"task-of-old", "ERROR", true},
		"it does not end":     {"task-of-old", "WORKING", false},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fake{states: []string{"COMPLETED"}, cancel: []string{tc.cancel}}
			c := start(t, f)
			f.tasks["old"] = "task-of-old"
			if !tc.want {
				c.Grace = 300 * time.Millisecond
			}
			if err := c.save("a", &note{Agent: "ns/agent", Run: "same task", Claim: "old proof", Task: tc.task, Message: message{ID: "old"}}); err != nil {
				t.Fatal(err)
			}
			_, err := run(c)
			if (err == nil) != tc.want || noted(c) == tc.want {
				t.Fatalf("err %v, note left %v", err, noted(c))
			}
			if slices.Contains(f.seen(), "free old proof") != tc.want {
				t.Fatalf("the old task was given back wrongly: %v", f.seen())
			}
			if errors.Is(err, cascade.ErrStillRunning) {
				t.Fatal("the new task never started, and would stay claimed")
			}
			opened := slices.Index(f.seen(), "open")
			if tc.want != (opened >= 0) || tc.want && slices.Index(f.seen(), "CancelTask") > opened {
				t.Fatalf("wrong order: %v", f.seen())
			}
		})
	}
	for _, broken := range []string{"{", "{}", `{"agent":"ns/agent"}`, `{"agent":"ns/agent","run":"r","message":{"messageId":"m"}}`} {
		f := &fake{states: []string{"COMPLETED"}}
		c := start(t, f)
		if err := os.WriteFile(filepath.Join(c.Notes, "a.json"), []byte(broken), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := run(c); err == nil || len(f.seen()) != 0 {
			t.Fatalf("started anyway: %v %v", err, f.seen())
		}
	}
}

func TestTheSessionIsNotedBeforeItStarts(t *testing.T) {
	f := &fake{states: []string{"COMPLETED"}}
	c := start(t, f)
	c.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if !noted(c) {
			t.Error("a request left without a note")
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	if _, err := run(c); err != nil || noted(c) {
		t.Fatalf("err %v, note left %v", err, noted(c))
	}
	c.Notes = filepath.Join(c.Notes, "missing")
	f.order = nil
	if _, err := run(c); err == nil || slices.Contains(f.seen(), "SendMessage") {
		t.Fatalf("started without a note: %v", err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWorkWithoutAllItsModelCallsIsNotJudged(t *testing.T) {
	c := start(t, &fake{states: []string{"COMPLETED"}})
	c.Open = func(string, string) (func() error, error) {
		return func() error { return errors.New("run limit") }, nil
	}
	if got, err := run(c); err == nil || got != "" || !strings.Contains(err.Error(), "run limit") {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestWhatARunNeeds(t *testing.T) {
	lane := "a"
	for name, change := range map[string]func(*Client){
		"an Agent":                         func(c *Client) { c.Agents = nil },
		"a way to give back":               func(c *Client) { c.Free = nil },
		"a time limit":                     func(c *Client) { c.Limit = 0 },
		"a free lane":                      func(c *Client) { c.busy.Store("a", true) },
		"a lane name that can name a file": func(c *Client) { c.Agents = map[string]string{"a": "ns/agent", "x/a": "ns/agent"}; lane = "x/a" },
	} {
		t.Run(name, func(t *testing.T) {
			f := &fake{states: []string{"COMPLETED"}}
			c := start(t, f)
			lane = "a"
			change(c)
			if _, _, err := c.Run(context.Background(), "r", cascade.Step{Lane: lane, Model: "m", Effort: "high"}, cascade.Task{}, ""); err == nil || len(f.seen()) != 0 {
				t.Fatalf("started: %v %v", err, f.seen())
			}
		})
	}
}

func TestASessionEndsEvenWhenTheEngineIsToldToStop(t *testing.T) {
	f := &fake{states: []string{"WORKING"}}
	c := start(t, f)
	ctx, stop := context.WithCancel(context.Background())
	c.Allowed = func() error { stop(); return nil }
	_, _, err := c.Run(ctx, "r", cascade.Step{Lane: "a", Model: "m", Effort: "high"}, cascade.Task{Prompt: "p", Claim: "new proof"}, "")
	if !errors.Is(err, context.Canceled) || f.cancels != 1 || noted(c) {
		t.Fatalf("err %v, cancelled %d times, note left %v", err, f.cancels, noted(c))
	}
}

// Held, not failed: such a session says nothing about its model.
func TestWhatIsNotStuck(t *testing.T) {
	for name, spoil := range map[string]func(*fake, *Client){
		"it never got its place": func(f *fake, _ *Client) { f.silent = true },
		"no model is named":      func(f *fake, _ *Client) { f.history = []string{"I look.", "[lane] this turn ran at high effort"} },
		"no level is named":      func(f *fake, _ *Client) { f.history = []string{"I look.", "[lane] this turn was served by m"} },
		"its calls were refused": func(_ *fake, c *Client) {
			c.Open = func(string, string) (func() error, error) { return func() error { return errors.New("refused") }, nil }
		},
	} {
		f := &fake{states: []string{"WORKING"}}
		c := start(t, f)
		c.Limit = 300 * time.Millisecond
		spoil(f, c)
		if _, err := run(c); err == nil || errors.Is(err, cascade.ErrStuck) || noted(c) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestALaneIsFreeAgainAfterItsRun(t *testing.T) {
	c := start(t, &fake{states: []string{"COMPLETED"}})
	for range 2 {
		if _, err := run(c); err != nil {
			t.Fatal(err)
		}
	}
}

func TestATaskStaysClaimedWhileItsNoteDoes(t *testing.T) {
	f := &fake{states: []string{"COMPLETED"}}
	c := start(t, f)
	c.Allowed = func() error { return os.Chmod(c.Notes, 0o500) } // the note cannot be removed
	t.Cleanup(func() { _ = os.Chmod(c.Notes, 0o700) })
	if _, err := run(c); !errors.Is(err, cascade.ErrStillRunning) || !noted(c) {
		t.Fatalf("got %v, note left %v", err, noted(c))
	}
	_ = os.Chmod(c.Notes, 0o700)
	c.Free = func(string) error { return errors.New("GitHub is down") }
	if err := c.Recover(context.Background(), "a"); err == nil || !noted(c) {
		t.Fatalf("forgot a task that is still claimed: %v", err)
	}
	c.Free = func(string) error { return nil }
	for range 2 { // the second time there is nothing to do
		if err := c.Recover(context.Background(), "a"); err != nil || noted(c) {
			t.Fatalf("got %v, note left %v", err, noted(c))
		}
	}
}

func TestAnUnreadableNoteKeepsTheLaneClosed(t *testing.T) {
	c := &Client{Notes: t.TempDir(), Free: func(string) error { return nil }}
	if err := os.WriteFile(c.path("b"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c.Recover(context.Background(), "b") == nil {
		t.Fatal("it counted as no session")
	}
}

// In a repeat the agent is not told the number that leads to the answer, and an answer
// that was looked up can't be used. That is a failure, not a held run.
func TestARepeatMayNotLookTheAnswerUp(t *testing.T) {
	task := cascade.Task{ID: "o/r#7", Prompt: "p", Claim: "c", Repeat: &cascade.Repeat{}}
	step := cascade.Step{Lane: "a", Model: "m", Effort: "high"}
	for name, tc := range map[string]struct {
		tool    string
		history []string
		real    bool
		off     bool
		held    bool
	}{
		"alone":                {tool: `{"name":"Bash"}`},
		"searches":             {tool: `{"name":"WebSearch"}`, off: true},
		"opens a page":         {tool: `{"name":"WebFetch"}`, off: true},
		"starts a sub-agent":   {tool: `{"name":"Task"}`, off: true},
		"nobody says who":      {tool: `{"name":"WebSearch"}`, history: []string{"hello"}, held: true},
		"real work may search": {tool: `{"name":"WebSearch"}`, real: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fake{states: []string{"WORKING", "COMPLETED"}, tools: []string{tc.tool}, history: tc.history}
			c := start(t, f)
			task := task
			if tc.real {
				task.Repeat = nil
			}
			_, _, err := c.Run(t.Context(), "r", step, task, "")
			if errors.Is(err, cascade.ErrOffLimits) != tc.off || (err != nil) != (tc.off || tc.held) || noted(c) {
				t.Fatal(err)
			}
			if strings.Contains(f.prompt, "#7") != tc.real || !strings.Contains(f.prompt, "o/r") {
				t.Fatalf("it was told %q", f.prompt)
			}
		})
	}
}
