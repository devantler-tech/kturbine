// Package kagent runs a cascade step as a session of a kagent Agent, through
// kagent's public A2A 1.0 interface.
package kagent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
)

// Client starts one Agent for each step. Agents maps a lane to its Agent, as
// namespace/name.
type Client struct {
	URL    string
	Agents map[string]string
	// Alone names the lanes whose Agent may not start sub-agents. A lane on a Claude
	// model has to be one: Claude Code does not say which model answers a sub-agent.
	Alone map[string]bool
	HTTP  *http.Client
	// Notes is a directory that outlives the process. It holds the session each
	// lane has started, so a crash or a lost answer leaves none running unseen.
	Notes string
	Poll  time.Duration
	// Limit is how long a session may work, and Grace how long ending it may take.
	Limit, Grace time.Duration
	// Open reserves the lane for the run. Its release ends the run's model calls,
	// and returns an error when the Agent did not get what it asked for.
	Open func(lane, run string) (func() error, error)
	// Allowed is asked before every poll. An error cancels the session.
	Allowed func() error
	// Collect turns the Agent's answer into a workspace the checks can run on.
	Collect func(ctx context.Context, task cascade.Task, answer string) (string, error)
	// Free gives a task back after its session was left behind and has ended now.
	// It is the engine's Free, and may be asked twice.
	Free func(proof string) error
	// Headers identify the engine to kagent. They must stay the same: kagent knows
	// a message again only from the same sender.
	Headers map[string]string

	busy sync.Map
}

type a2aTask struct {
	ID     string `json:"id"`
	Status struct {
		State   string `json:"state"`
		Message struct {
			Parts []part `json:"parts"`
		} `json:"message"`
	} `json:"status"`
	History []struct {
		Role  string `json:"role"`
		Parts []part `json:"parts"`
	} `json:"history"`
	Artifacts []struct {
		Parts []part `json:"parts"`
	} `json:"artifacts"`
}

// ended is true only for the states kagent never leaves. An unknown state
// counts as still running.
func (t a2aTask) ended() bool {
	switch t.Status.State {
	case "TASK_STATE_COMPLETED", "TASK_STATE_FAILED", "TASK_STATE_CANCELED", "TASK_STATE_REJECTED":
		return true
	}
	return false
}

type part struct {
	Text string          `json:"text,omitempty"`
	Data json.RawMessage `json:"data,omitempty"` // a tool call or its result
}

func text(parts []part) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

const (
	// An answer holds every tool result of the session.
	maxAnswer = 256 << 20
	maxCall   = 2 * time.Minute
	lostCalls = 5
)

func (c *Client) call(ctx context.Context, agent, method string, params, result any) error {
	ctx, stop := context.WithTimeout(ctx, maxCall)
	defer stop()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": rand.Text(), "method": method, "params": params})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+"/agents/"+agent, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for name, value := range c.Headers {
		req.Header.Set(name, value)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("A2A-Version", "1.0")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s: HTTP %d from kagent. Check the service and its credentials", method, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return err
	}
	var reply struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return fmt.Errorf("%s: HTTP %d without a JSON-RPC answer", method, resp.StatusCode)
	}
	if reply.Error != nil {
		return fmt.Errorf("%s: %d %s", method, reply.Error.Code, reply.Error.Message)
	}
	return json.Unmarshal(reply.Result, result)
}

// Run implements cascade.Runner.
func (c *Client) Run(ctx context.Context, run string, step cascade.Step, task cascade.Task, evidence string) (string, *cascade.Tokens, error) {
	agent, exists := c.Agents[step.Lane]
	if !exists {
		return "", nil, fmt.Errorf("no Agent for lane %q", step.Lane)
	}
	if step.Model == "" || strings.Contains(strings.ToLower(step.Model), "fable") {
		return "", nil, fmt.Errorf("lane %s may not run with model %q", step.Lane, step.Model)
	}
	if step.Effort == "" || step.Effort == Unknown {
		return "", nil, fmt.Errorf("lane %s may not run without a reasoning level", step.Lane)
	}
	if Claude(step.Model) && !c.Alone[step.Lane] {
		return "", nil, fmt.Errorf("lane %s may not run a Claude model while its sub-agents are not off", step.Lane)
	}
	if c.Limit <= 0 || c.Grace <= 0 {
		return "", nil, errors.New("a session needs a time limit")
	}
	free, err := c.hold(step.Lane)
	if err != nil {
		return "", nil, err
	}
	defer free()
	if err := c.endLeftover(ctx, step.Lane); err != nil {
		return "", nil, err
	}
	done, err := c.session(ctx, agent, run, step, task, evidence)
	used := done.tokens()
	if err != nil {
		return "", used, err
	}
	var answer []string // a tool call ends one text and begins the next
	for _, artifact := range done.Artifacts {
		answer = append(answer, text(artifact.Parts))
	}
	workspace, err := c.Collect(ctx, task, strings.Join(answer, "\n"))
	return workspace, used, err
}

// session runs one session to its end and returns it as kagent showed it last. Without
// an error it is complete, and the harness said that it was the wanted model and level.
func (c *Client) session(ctx context.Context, agent, run string, step cascade.Step, task cascade.Task, evidence string) (a2aTask, error) {
	// The patch is applied to the issue's repository, so the agent has to know it.
	prompt := "This task is the GitHub issue " + task.ID + ".\n\n" + task.Prompt
	var off []string
	if task.Repeat != nil { // its number would lead to the answer
		repo, _, _ := strings.Cut(task.ID, "#")
		prompt, off = "This task is about the GitHub repository "+repo+".\n\n"+task.Prompt, web
	}
	if evidence != "" {
		prompt += "\n\nAn earlier attempt failed these checks:\n" + evidence
	}
	if c.Alone[step.Lane] {
		prompt += alone
		off = slices.Concat(off, helpers)
	}
	release, err := c.Open(step.Lane, run)
	if err != nil {
		return a2aTask{}, err
	}
	n := &note{Agent: agent, Run: run, Claim: task.Claim, Message: message{ID: rand.Text(), Role: "ROLE_USER", Parts: []part{{Text: prompt}}}}
	if err := c.save(step.Lane, n); err != nil {
		return a2aTask{}, errors.Join(err, release(), c.forget(step.Lane))
	}
	done, err := c.work(ctx, step, n, off)
	// The lane closes first, so a session that will not end cannot spend.
	trouble := release()
	named := len(done.models()) > 0 && len(done.efforts()) > 0
	if task.Repeat != nil && errors.Is(err, errOff) && named && trouble == nil {
		err = fmt.Errorf("%w: %w", cascade.ErrOffLimits, err)
	}
	if err != nil && done.ended() { // nothing is left to cancel
		return done, errors.Join(err, trouble, c.forget(step.Lane))
	}
	if err != nil {
		if left := c.end(ctx, step.Lane, n); left != nil {
			return done, errors.Join(err, trouble, left)
		}
		if left := c.forget(step.Lane); trouble != nil || left != nil {
			return done, errors.Join(err, trouble, left)
		}
		// Without both lines nobody knows which model got stuck, or if the agent only waited for its place.
		if errors.Is(err, errLimit) && ctx.Err() == nil && done.Status.State == "TASK_STATE_WORKING" && named {
			err = fmt.Errorf("%w: %w", cascade.ErrStuck, err)
		}
		return done, err
	}
	if err := c.forget(step.Lane); err != nil {
		return done, err
	}
	switch {
	case done.Status.State != "TASK_STATE_COMPLETED":
		return done, errors.Join(fmt.Errorf("the session ended as %s: %s", done.Status.State, text(done.Status.Message.Parts)), trouble)
	case trouble != nil:
		return done, fmt.Errorf("the Agent worked without all its model calls: %w", trouble)
	case len(done.models()) == 0:
		return done, errors.New("the harness does not say which model answered")
	case len(done.efforts()) == 0:
		return done, errors.New("the harness does not say at which effort it ran")
	}
	return done, nil
}

// errLimit means that the session's own time is up, not that of a single call.
var errLimit = errors.New("the time for the session is up")

// work starts the session and waits for its end, or for the first wrong model.
func (c *Client) work(ctx context.Context, step cascade.Step, n *note, off []string) (a2aTask, error) {
	ctx, stop := context.WithTimeout(ctx, c.Limit)
	defer stop()
	task, err := c.send(ctx, step.Lane, n)
	for failures := 0; err == nil && !task.ended(); {
		if err := fits(task, step, off); err != nil {
			return task, err
		}
		if state := task.Status.State; state == "TASK_STATE_INPUT_REQUIRED" || state == "TASK_STATE_AUTH_REQUIRED" {
			return task, errors.New("the Agent asked for input, which an unattended run cannot give")
		}
		if err := c.Allowed(); err != nil {
			return task, err
		}
		if err := c.pause(ctx); err != nil {
			return task, fmt.Errorf("%w: %w", errLimit, err)
		}
		next, lost := c.ask(ctx, n, "GetTask")
		if lost == nil {
			failures, task = 0, next
		} else if failures++; failures >= lostCalls {
			return task, fmt.Errorf("lost the session: %w", lost)
		}
	}
	if err == nil {
		err = fits(task, step, off)
	}
	return task, err
}

// send starts the session, or finds the one this message already started: for
// a message ID it has seen, kagent returns the saved task and runs nothing.
func (c *Client) send(ctx context.Context, lane string, n *note) (a2aTask, error) {
	params := map[string]any{"message": n.Message, "configuration": map[string]any{"returnImmediately": true}}
	for failures := 0; ; {
		var sent struct {
			Task a2aTask `json:"task"`
		}
		err := c.call(ctx, n.Agent, "SendMessage", params, &sent)
		if err == nil && sent.Task.ID != "" {
			n.Task = sent.Task.ID
			return sent.Task, c.save(lane, n)
		}
		if err == nil {
			err = errors.New("kagent named no task")
		}
		if failures++; failures >= lostCalls {
			return a2aTask{}, fmt.Errorf("could not start the session: %w", err)
		}
		if late := c.pause(ctx); late != nil {
			return a2aTask{}, errors.Join(err, late)
		}
	}
}

// ask reads or cancels the session. An answer about anything else is an error.
func (c *Client) ask(ctx context.Context, n *note, method string) (a2aTask, error) {
	var task a2aTask
	if err := c.call(ctx, n.Agent, method, map[string]string{"id": n.Task}, &task); err != nil {
		return a2aTask{}, err
	}
	if task.ID != n.Task {
		return a2aTask{}, fmt.Errorf("%s: the answer is about another task", method)
	}
	return task, nil
}

func (c *Client) pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(c.Poll):
		return nil
	}
}

// end cancels the session and waits until kagent says it is over, even when the
// run's own context is. Until then the note stays, and with it the lane is closed.
func (c *Client) end(ctx context.Context, lane string, n *note) error {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), c.Grace)
	defer stop()
	for {
		var task a2aTask
		var err error
		if n.Task == "" {
			task, err = c.send(ctx, lane, n)
		}
		if err == nil && !task.ended() {
			if task, err = c.ask(ctx, n, "CancelTask"); err != nil {
				// What is already over cannot be cancelled.
				if now, lost := c.ask(ctx, n, "GetTask"); lost == nil && now.ended() {
					task, err = now, nil
				}
			}
		}
		if err == nil && !task.ended() {
			err = fmt.Errorf("it is %q", task.Status.State)
		}
		if err == nil {
			return nil
		}
		if c.pause(ctx) != nil {
			return fmt.Errorf("lane %s stays closed: %w: %w", lane, cascade.ErrStillRunning, err)
		}
	}
}

// Recover ends the session a lane has left behind, if there is one, and gives its
// task back. The engine calls it for every lane when it starts, and again while a
// lane is closed.
func (c *Client) Recover(ctx context.Context, lane string) error {
	free, err := c.hold(lane)
	if err != nil {
		return err
	}
	defer free()
	return c.endLeftover(ctx, lane)
}

func (c *Client) hold(lane string) (func(), error) {
	if c.Free == nil {
		return nil, errors.New("a task that was left behind could not be given back")
	}
	if lane != filepath.Base(lane) {
		return nil, fmt.Errorf("lane %q cannot name a file", lane)
	}
	if _, taken := c.busy.LoadOrStore(lane, true); taken {
		return nil, fmt.Errorf("lane %s is in use", lane)
	}
	return func() { c.busy.Delete(lane) }, nil
}

func (c *Client) endLeftover(ctx context.Context, lane string) error {
	n, err := c.load(lane)
	if err != nil || n == nil {
		return err
	}
	if err := c.end(ctx, lane, n); err != nil {
		// It is another task's session, so this one may be given back.
		return errors.New("the lane's last session: " + err.Error())
	}
	if err := c.Free(n.Claim); err != nil {
		return fmt.Errorf("lane %s stays closed, its last task was not given back: %w", lane, err)
	}
	if err := c.forget(lane); err != nil {
		return errors.New(err.Error()) // as above
	}
	return nil
}
