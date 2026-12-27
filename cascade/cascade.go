// Package cascade runs one task: a cheaper model first, a stronger one once if
// the task's own checks fail. The checks decide, never a model's opinion.
package cascade

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/devantler-tech/kturbine/budget"
)

// Task is one piece of work with checks a machine can run.
type Task struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Prompt string `json:"prompt"`
	// Claim is the proof that this engine holds the task. The engine sets it.
	Claim string `json:"-"`
}

// Step is one lane in a workflow. Only this Model may answer, and only at this
// Effort, its reasoning level: the runner holds the task when the harness names
// another or none.
type Step struct {
	Lane   string `json:"lane"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

// Workflow is one reviewed option for a task type: one step is a single run,
// two are a cascade.
type Workflow struct {
	Name  string `json:"name"`
	Steps []Step `json:"steps"`
}

// Choice holds the reviewed options for a task type. They take turns.
type Choice struct {
	// Accepted is the share of finished tasks whose result has to be accepted, up to 1.
	// Only a comparison needs it.
	Accepted float64    `json:"accepted,omitempty"`
	Options  []Workflow `json:"options"`
}

// Tokens is what an attempt used, as the harness counted it. Input leaves out what was
// read from or written to the provider's cache, and Output includes the reasoning.
type Tokens struct {
	Input   int64 `json:"input"`
	Cached  int64 `json:"cached"`
	Written int64 `json:"written"`
	Output  int64 `json:"output"`
}

// Outcome says how a task or attempt ended.
type Outcome string

// Held means nobody judged the work: the budget, the provider or the checks
// were not available. It never leads to a dearer model.
const (
	Started  Outcome = "started" // written before the first attempt
	Accepted Outcome = "accepted"
	Rejected Outcome = "rejected"
	Held     Outcome = "held"
	Lost     Outcome = "lost" // the engine died; written at the next start
)

// ErrStillRunning means that an agent may still work on the task, so nobody else
// may start it. Whoever sees the agent end gives the task back.
var ErrStillRunning = errors.New("an agent may still be running")

// ErrStuck means that an agent began, ran out of time without an answer, and is over
// now. That is a failure of the work, like an answer the checks refuse.
var ErrStuck = errors.New("the agent began, but did not finish in time")

// ErrUnsettled means that a draft may exist although publishing failed. The run then
// stays without an end until the next start finds out.
var ErrUnsettled = errors.New("a draft may be open")

// Attempt is what one model did.
type Attempt struct {
	Step    Step         `json:"step"`
	Outcome Outcome      `json:"outcome"`
	Cost    budget.Micro `json:"costMicroUSD"`
	Tokens  *Tokens      `json:"tokens,omitempty"` // nothing if the harness did not say
	Seconds float64      `json:"seconds"`
	Detail  string       `json:"detail,omitempty"`
}

// Record is the evidence a later routing proposal is made from.
type Record struct {
	Time     time.Time    `json:"time"`
	Task     string       `json:"task"`
	Type     string       `json:"type"`
	Workflow string       `json:"workflow"`
	Steps    []Step       `json:"steps"` // the whole workflow, also what was not needed
	Outcome  Outcome      `json:"outcome"`
	Cost     budget.Micro `json:"costMicroUSD"`
	// Before is what the task had cost before this run.
	Before   budget.Micro `json:"beforeMicroUSD,omitempty"`
	Attempts []Attempt    `json:"attempts"`
	// Pull is the draft of accepted work, as owner/repository#number.
	Pull string `json:"pull,omitempty"`
}

// Runner lets a lane's agent work on the task in its own fresh workspace and
// returns that workspace, and the tokens it used if they are known. Evidence holds
// the failed checks of the attempt before.
type Runner interface {
	Run(ctx context.Context, run string, step Step, task Task, evidence string) (workspace string, used *Tokens, err error)
}

// Gate runs the task's checks on a workspace. An error means the checks could
// not run, which is neither a pass nor a failure of the work.
type Gate interface {
	Check(ctx context.Context, task Task, workspace string) (passed bool, evidence string, err error)
}

// Engine runs tasks.
type Engine struct {
	Runner Runner
	Gate   Gate
	Ledger *budget.Ledger
	// Claim takes the task the way every lane does, so nobody else works on it.
	// It returns a context that ends when the claim is lost, and the proof, which
	// stays the same when the claim is renewed. Free
	// gives back exactly that claim, never a later one on the same task, and
	// returns nil when there is nothing left to give back.
	Claim func(ctx context.Context, task Task) (held context.Context, proof string, err error)
	Free  func(proof string) error
	// Untouched returns an error if the task already has a pull request.
	Untouched func(ctx context.Context, task Task) error
	// Renew returns an error unless the claim is this engine's right now.
	Renew func(proof string) error
	// Publish opens the draft pull request for work that passed, and names it. The
	// task is given back after that, so it always has a claim or a pull request.
	Publish func(ctx context.Context, task Task, workspace string) (pull string, err error)
	// Settle finds out what became of work whose engine died, and names its draft.
	Settle func(ctx context.Context, task Task, workspace string) (pull string, err error)
	// Discard removes a workspace that is no longer needed. What stays, because the
	// engine died or could not publish, is settled at the next start.
	Discard func(workspace string) error
	// Save keeps a record for good. A run is saved when it starts and when it ends.
	Save func(Record) error
	Now  func() time.Time

	unsettled *Record // the run whose end Recover still has to write
}

const maxSteps = 2

// Recover ends what an earlier process left: the runs without an end, and the
// finished work by task. Call it before the first run, and again if it fails.
func (e *Engine) Recover(ctx context.Context, lost []Record, left map[string][]string) error {
	var failed error
	pulls := map[string]string{}
	for id, workspaces := range left {
		for _, workspace := range workspaces {
			pull, err := e.Settle(ctx, Task{ID: id}, workspace)
			if err != nil {
				failed = errors.Join(failed, fmt.Errorf("%s: %w", id, err))
			}
			if pull != "" {
				pulls[id] = pull
			}
		}
	}
	if failed != nil {
		return failed // nothing is written or removed before everything is known
	}
	for _, record := range lost {
		record.Outcome, record.Cost = Lost, e.Ledger.Totals(record.Task).Run-record.Before
		if u := e.unsettled; u != nil && u.Task == record.Task && u.Time.Equal(record.Time) {
			record = *u // this process did not die, it knows what happened
		}
		if pull := pulls[record.Task]; pull != "" {
			record.Outcome, record.Pull = Accepted, pull
			delete(pulls, record.Task) // one draft belongs to one run
		}
		if err := e.Save(record); err != nil {
			return err
		}
	}
	e.unsettled = nil
	for _, workspaces := range left {
		for _, workspace := range workspaces {
			failed = errors.Join(failed, e.Discard(workspace))
		}
	}
	return failed
}

// Run works through the workflow and records every attempt.
func (e *Engine) Run(ctx context.Context, task Task, flow Workflow) (Record, error) {
	if len(flow.Steps) == 0 || len(flow.Steps) > maxSteps {
		return Record{}, fmt.Errorf("workflow %s needs one or two steps", flow.Name)
	}
	if task.ID == "" {
		return Record{}, errors.New("a task needs an ID")
	}
	held, proof, err := e.Claim(ctx, task)
	if err != nil {
		return Record{}, fmt.Errorf("claim the task: %w", err)
	}
	task.Claim = proof
	if err := e.Untouched(held, task); err != nil {
		return Record{}, errors.Join(fmt.Errorf("the task is not free: %w", err), e.Free(proof))
	}
	record, err := e.work(held, task, flow)
	if errors.Is(err, ErrStillRunning) || errors.Is(err, ErrUnsettled) {
		return record, err // the claim stays until somebody knows
	}
	return record, errors.Join(err, e.Free(proof))
}

func (e *Engine) work(ctx context.Context, task Task, flow Workflow) (Record, error) {
	started := e.Now()
	record := Record{Time: started.UTC(), Task: task.ID, Type: task.Type, Workflow: flow.Name, Steps: flow.Steps, Outcome: Held, Before: e.Ledger.Totals(task.ID).Run}
	// The budget knows the task by its ID, so its limit covers every attempt and
	// every later try.
	run := task.ID
	evidence, published := "", ""
	var running, unsettled error
	start := record
	start.Outcome = Started
	if err := e.Save(start); err != nil {
		return record, fmt.Errorf("record the start: %w", err)
	}
	for _, step := range flow.Steps {
		attempt, err := e.attempt(ctx, run, step, task, &evidence, &record.Pull, &published)
		if errors.Is(err, ErrStillRunning) {
			running = err
		}
		if errors.Is(err, ErrUnsettled) {
			unsettled = err
		}
		record.Attempts = append(record.Attempts, attempt)
		record.Cost += attempt.Cost
		record.Outcome = attempt.Outcome
		if attempt.Outcome != Rejected {
			break
		}
	}
	if unsettled != nil {
		e.unsettled = &record
		return record, unsettled
	}
	err := e.Save(record)
	if err != nil {
		err = fmt.Errorf("record the run: %w", err)
	} else if published != "" { // until the record names the draft, the workspace is the only trace
		err = e.Discard(published)
	}
	return record, errors.Join(err, running)
}

func (e *Engine) attempt(ctx context.Context, run string, step Step, task Task, evidence, pull, published *string) (a Attempt, err error) {
	started, before := e.Now(), e.Ledger.Totals(run).Run
	a = Attempt{Step: step, Outcome: Held}
	defer func() {
		a.Cost = e.Ledger.Totals(run).Run - before
		a.Seconds = e.Now().Sub(started).Seconds()
	}()
	if err := errors.Join(context.Cause(ctx), e.Ledger.Check()); err != nil {
		a.Detail = err.Error()
		return a, nil
	}
	workspace, used, err := e.Runner.Run(ctx, run, step, task, *evidence)
	a.Tokens = used
	if errors.Is(err, ErrStuck) && !errors.Is(err, ErrStillRunning) && context.Cause(ctx) == nil {
		a.Outcome, a.Detail, *evidence = Rejected, err.Error(), ErrStuck.Error()
		return a, nil
	}
	if err != nil {
		a.Detail = errors.Join(err, context.Cause(ctx)).Error()
		return a, err
	}
	passed, found, err := e.Gate.Check(ctx, task, workspace)
	keep := false // work that may be on GitHub
	defer func() {
		if !keep {
			_ = e.Discard(workspace) // what stays is removed at the next start
		}
	}()
	// Work that ends after the claim is lost may be somebody else's by now.
	err = errors.Join(err, context.Cause(ctx))
	switch {
	case err != nil:
		a.Detail = errors.Join(errors.New("the checks could not run"), err).Error()
	case passed:
		if err := e.Renew(task.Claim); err != nil {
			a.Detail = fmt.Sprintf("passed, but not published without the claim: %v", err)
			break
		}
		if err := errors.Join(context.Cause(ctx), e.Ledger.Check()); err != nil { // the checks and renewing take minutes
			a.Detail = fmt.Sprintf("passed, but not published: %v", err)
			break
		}
		keep = true
		if *pull, err = e.Publish(ctx, task, workspace); err != nil {
			keep = errors.Is(err, ErrUnsettled)
			a.Detail = fmt.Sprintf("passed, but not published: %v", err)
			if keep {
				return a, err
			}
			break
		}
		a.Outcome, *published = Accepted, workspace
	default:
		a.Outcome, *evidence = Rejected, found
	}
	return a, nil
}
