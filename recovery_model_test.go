package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/budget"
	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

// Each pair of edges surrounds one observable effect. The deterministic
// sweep covers every pair. The long test also interrupts the retries.
type scenario struct {
	disposition string
	retry       bool
	cuts        []int
	outages     int
	verdict     records.Fate
}

var failures = []string{"success", "busy", "existing", "lost claim", "different model", "dead worker", "no answer", "denied", "lost reply", "rejected", "offline", "save failed"}

type powerLoss struct{}

// The model only sees completed effects. It knows nothing of the engine's
// record, its calculations, or what recovery is about to do.
type expectation struct {
	started     bool
	charges     [2]budget.Micro
	draft       bool
	terminal    cascade.Outcome
	retirements int
	verdicts    []records.Fate
}

func (m *expectation) observe(op string, attempt int, c scenario) {
	switch op {
	case "start":
		m.started = true
	case "reserve":
		m.charges[attempt] = 3
	case "receipt":
		m.charges[attempt] = 1
	case "draft":
		m.draft = true
	case "finish":
		switch c.disposition {
		case "success":
			m.terminal = cascade.Accepted
		case "rejected", "no answer":
			m.terminal = cascade.Rejected
		default:
			m.terminal = cascade.Held
		}
	case "release":
		m.retirements++
	case "first verdict":
		m.verdicts = append(m.verdicts, c.verdict)
	case "second verdict":
		m.verdicts = append(m.verdicts, records.Repaired)
	}
}

func (m expectation) outcome() cascade.Outcome {
	switch {
	case !m.started:
		return ""
	case m.draft:
		return cascade.Accepted
	case m.terminal != "":
		return m.terminal
	default:
		return cascade.Lost
	}
}

type simulation struct {
	scenario
	t                                     *testing.T
	root                                  string
	ledger                                *budget.Ledger
	book                                  *records.Book
	want                                  expectation
	cut                                   int
	dead, recovering                      bool
	trace                                 []string
	task                                  cascade.Task
	starts                                [2]int
	attempt                               int
	sessions, workers, claimed, workspace bool
	drafts                                int
}

func (s *simulation) edge(op string) {
	s.trace = append(s.trace, op)
	if s.cut == 0 {
		s.dead = true
		panic(powerLoss{})
	}
	s.cut--
}

func (s *simulation) effect(op string, do func()) {
	if s.dead {
		return
	} // a hard stop must not execute a deferred cleanup
	s.edge("before " + op)
	if do != nil {
		do()
	}
	s.want.observe(op, s.attempt, s.scenario)
	s.edge("after " + op)
}

func (s *simulation) require(ok bool, detail any) {
	if !ok {
		panic(fmt.Sprintf("%v at %v", detail, s.trace))
	}
}

func (s *simulation) open() {
	var err error
	s.book, err = records.Open(filepath.Join(s.root, "records"))
	s.require(err == nil, err)
	s.ledger, err = budget.Open(filepath.Join(s.root, "money"), filepath.Join(s.root, "stop"), budget.Limits{Run: 9, Day: 9, Month: 9}, time.Now)
	s.require(err == nil, err)
}

func (s *simulation) close() {
	err := errors.Join(s.book.Close(), s.ledger.Close())
	s.require(err == nil, err)
}

func (s *simulation) Run(_ context.Context, run string, step cascade.Step, _ cascade.Task, _ string) (string, *cascade.Tokens, error) {
	if step.Lane == "second" {
		s.attempt = 1
	}
	s.require(!s.sessions && s.claimed && s.starts[s.attempt] == 0, "unowned or duplicate session")
	s.require(s.attempt == 0 || s.retry && s.starts[0] == 1, "unexpected escalation")
	s.effect("session", func() { s.sessions = true; s.starts[s.attempt]++ })
	var id int64
	s.effect("reserve", func() {
		var err error
		id, err = s.ledger.Reserve(run, step.Lane, 3)
		s.require(err == nil, err)
	})
	s.effect("receipt", func() { err := s.ledger.Settle(id, 1); s.require(err == nil, err) })
	s.effect("end session", func() { s.sessions = false })
	if !s.retry || s.attempt == 1 {
		switch s.disposition {
		case "different model":
			return "", nil, errors.New("model changed, check the lane")
		case "no answer":
			return "", nil, cascade.ErrStuck
		}
	}
	s.effect("collect", func() { s.workspace = true })
	return "tree", &cascade.Tokens{Input: 1}, nil
}

func (s *simulation) Check(context.Context, cascade.Task, string) (bool, string, error) {
	s.require(!s.workers && s.workspace && !s.sessions, "bad worker start")
	s.effect("worker", func() { s.workers = true })
	s.effect("remove worker", func() { s.workers = false })
	if s.retry && s.attempt == 0 || s.disposition == "rejected" {
		return false, "wrong answer", nil
	}
	if s.disposition == "dead worker" {
		return false, "", errors.New("worker died, check capacity")
	}
	return true, "", nil
}

func (s *simulation) release() error {
	if s.claimed {
		s.require(!s.sessions && !s.workers, "released before cleanup")
		s.effect("release", func() { s.claimed = false })
	}
	return nil
}

func (s *simulation) engine() *cascade.Engine {
	return &cascade.Engine{
		Ledger: s.ledger, Runner: s, Gate: s, Now: time.Now,
		Claim: func(ctx context.Context, _ cascade.Task) (context.Context, string, error) {
			if s.disposition == "busy" {
				return nil, "", errors.New("already claimed")
			}
			s.effect("claim", func() { s.claimed = true })
			return ctx, "mine", nil
		},
		Untouched: func(context.Context, cascade.Task) error {
			s.effect("inspect", nil)
			if s.disposition == "existing" {
				return errors.New("already submitted")
			}
			return nil
		},
		Free: func(string) error { return s.release() },
		Renew: func(string) error {
			s.effect("renew", nil)
			if s.disposition == "lost claim" {
				s.claimed = false
				return errors.New("another owner")
			}
			return nil
		},
		Save: func(r cascade.Record) error {
			event := "finish"
			if r.Outcome == cascade.Started {
				event = "start"
			} else if s.recovering {
				event = "recover record"
			}
			if s.disposition == "save failed" && s.drafts > 0 && !s.recovering {
				return errors.New("full disk")
			}
			s.effect(event, func() { err := s.book.Add(r); s.require(err == nil, err) })
			return nil
		},
		Checkpoint: func(r cascade.Record) error {
			s.effect("checkpoint", func() { err := s.book.Checkpoint(r); s.require(err == nil, err) })
			return nil
		},
		Publish: func(context.Context, cascade.Task, string) (string, error) {
			s.require(s.claimed && s.workspace && !s.workers && s.drafts == 0, "bad publication")
			s.require(!s.retry || s.attempt == 1, "published the failed first answer")
			if s.disposition == "denied" {
				return "", errors.New("refused, check authorization")
			}
			if s.disposition == "offline" {
				return "", cascade.ErrUnsettled
			}
			s.effect("draft", func() { s.drafts++ })
			if s.disposition == "lost reply" {
				return "", cascade.ErrUnsettled
			}
			return "o/r#9", nil
		},
		Settle: func(context.Context, cascade.Task, string) (string, error) {
			if s.outages > 0 {
				s.outages--
				return "", errors.New("retry GitHub")
			}
			s.effect("settle", nil)
			if s.drafts == 1 {
				return "o/r#9", nil
			}
			return "", nil
		},
		Discard: func(string) error { s.effect("discard", func() { s.workspace = false }); return nil },
	}
}

func (s *simulation) restart() error {
	r := recovery{
		engine: s.engine(), lanes: map[string]lane{"a": {}}, unfinished: s.book.Unfinished,
		endSession:   func(context.Context, string) error { s.effect("sessions", func() { s.sessions = false }); return nil },
		cleanWorkers: func(context.Context) error { s.effect("clean", func() { s.workers = false }); return nil },
		left: func() (map[string][]string, error) {
			s.effect("scan", nil)
			if s.workspace {
				return map[string][]string{s.task.ID: {"tree"}}, nil
			}
			return nil, nil
		},
		release: s.release,
	}
	if err := r.finish(s.t.Context()); err != nil {
		return err
	}
	for _, d := range s.book.Waiting() {
		event, fate := "first verdict", s.verdict
		if d.Kept {
			event, fate = "second verdict", records.Repaired
		}
		s.effect(event, func() {
			when := time.Unix(1, 0)
			if d.Kept {
				when = when.Add(30 * 24 * time.Hour)
			}
			err := s.book.Judge(records.Verdict{Pull: d.Pull, Fate: fate, Time: when})
			s.require(err == nil, err)
		})
	}
	return nil
}

func (s *simulation) process(initial bool, cut int) {
	s.dead, s.cut, s.recovering = false, cut, !initial
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(powerLoss); !ok {
				panic(r)
			}
		}
	}()
	if initial {
		steps := []cascade.Step{{Lane: "first"}}
		if s.retry {
			steps = append(steps, cascade.Step{Lane: "second"})
		}
		_, err := s.engine().Run(s.t.Context(), s.task, cascade.Workflow{Steps: steps})
		if err != nil && !slices.Contains([]string{"busy", "existing", "offline", "lost reply", "save failed"}, s.disposition) {
			s.require(false, err)
		}
		return
	}
	if err := s.restart(); err != nil {
		s.require(strings.Contains(err.Error(), "retry GitHub") && s.workspace, err)
	}
}

func (s *simulation) verify() {
	s.require(!s.claimed && !s.sessions && !s.workers && !s.workspace, "leaked resources")
	s.require(s.want.retirements <= 1 && s.drafts <= 1, "duplicate release or draft")
	for i, starts := range s.starts {
		s.require(starts <= 1 && (s.want.charges[i] == 0 || starts == 1), "unmatched charge or session")
	}
	s.require(s.want.terminal != cascade.Accepted || s.want.draft, "accepted without a draft")
	s.require(!s.want.started || (s.disposition != "busy" && s.disposition != "existing"), "started work on a taken task")
	if s.want.draft {
		s.require(s.disposition == "success" || s.disposition == "lost reply" || s.disposition == "save failed", "draft despite refusal")
	}
	entries, err := os.ReadDir(s.root)
	s.require(err == nil && len(entries) == 2, "stray state file")
	s.require(len(s.book.Unfinished()) == 0 && len(s.book.Waiting()) == 0, "unfinished records")
	cost := s.want.charges[0] + s.want.charges[1]
	s.require(s.ledger.Totals(s.task.ID).Run == cost, "wrong ledger charge")
	raw, err := os.ReadFile(filepath.Join(s.root, "records"))
	s.require(err == nil, err)
	starts, ends := 0, 0
	var verdicts []records.Fate
	for _, text := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		if len(text) == 0 {
			continue
		}
		var l struct {
			Run     *cascade.Record
			Verdict *records.Verdict
		}
		err := json.Unmarshal(text, &l)
		s.require(err == nil, err)
		if l.Verdict != nil {
			verdicts = append(verdicts, l.Verdict.Fate)
		}
		if r := l.Run; r != nil {
			if r.Outcome == cascade.Started {
				starts++
				continue
			}
			ends++
			s.require(r.Outcome == s.want.outcome() && r.Cost == cost && r.Task == s.task.ID, "wrong terminal record")
			if r.Outcome == cascade.Held {
				a := r.Attempts[len(r.Attempts)-1]
				s.require(strings.TrimSpace(a.Detail) != "", "held without explanation")
			}
			if s.drafts > 0 {
				s.require(r.Pull == "o/r#9" && len(r.Attempts) == s.starts[0]+s.starts[1] && r.Attempts[len(r.Attempts)-1].Outcome == cascade.Accepted, "lost a draft or attempt")
			} else {
				s.require(r.Pull == "", "phantom draft")
			}
		}
	}
	s.require(starts == ends && starts <= 1 && (starts == 1) == s.want.started, "duplicate or missing record")
	s.require(slices.Equal(verdicts, s.want.verdicts), "verdict mismatch")
	if s.want.draft {
		pull := s.book.Delivered(s.task.ID)
		s.require(pull == "", "closed or repaired verdict should allow new work")
		want := []records.Fate{s.verdict}
		if s.verdict == records.Kept {
			want = append(want, records.Repaired)
		}
		s.require(slices.Equal(verdicts, want), "duplicate or missing verdict")
	}
}

func exercise(t *testing.T, root string, c scenario) []string {
	t.Helper()
	dir, err := os.MkdirTemp(root, "s")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}()
	if err := budget.Create(filepath.Join(dir, "money")); err != nil {
		t.Fatal(err)
	}
	s := simulation{scenario: c, t: t, root: dir, task: cascade.Task{ID: "o/r#7"}}
	s.open()
	defer s.close()
	// Reopen both files after each simulated crash, releasing their locks.
	// Retry a transient outage within the new process as the real CLI does.
	for n, cut := range c.cuts {
		s.process(n == 0, cut)
		s.close()
		s.open()
	}
	for range s.outages + 2 {
		s.process(false, -1)
	}
	// A cold start after a completed cleanup must be a no-op.
	s.close()
	s.open()
	s.process(false, -1)
	s.verify()
	return s.trace
}

func TestRecoverySequences(t *testing.T) {
	seed := uint64(940082)
	sequences := 128
	if raw := os.Getenv("KTURBINE_SEED"); raw != "" {
		sequences = 10_000
		var err error
		seed, err = strconv.ParseUint(raw, 0, 64)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("KTURBINE_SEED=%d sequences=%d", seed, sequences)
	// Every case has an independent seed, so parallel scheduling cannot
	// change the sequence. The failure identifies the input by seed and index.
	const workers = 4
	for worker := range workers {
		t.Run(fmt.Sprintf("worker-%d", worker), func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			var c scenario
			var n int
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("KTURBINE_SEED=%d sequence %d %+v: %v", seed, n, c, r)
				}
			}()
			for n = worker; n < sequences; n += workers {
				random := rand.New(rand.NewPCG(seed, uint64(n)))
				c = scenario{disposition: failures[random.IntN(len(failures))], retry: random.IntN(2) == 0, outages: random.IntN(3), verdict: []records.Fate{records.Closed, records.Kept, records.Repaired}[random.IntN(3)]}
				c.cuts = []int{random.IntN(48)}
				for count := random.IntN(4); count > 0; count-- {
					c.cuts = append(c.cuts, random.IntN(18))
				}
				exercise(t, root, c)
			}
		})
	}
}

// Exercise the two sides of every effect, including the first and later
// verdict. Recovery runs again after each cut, even after a successful pass.
func TestRecoveryCuts(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"success", "lost reply", "offline", "save failed"} {
		c := scenario{disposition: path, retry: true, verdict: records.Kept, cuts: []int{-1}}
		full := exercise(t, root, c)
		start := slices.Index(full, "before sessions")
		if start < 0 {
			t.Fatal("cleanup did not run")
		}
		ordinal := 0
		var cuts []int
		for i, name := range full {
			if name == "before sessions" {
				cuts = append(cuts, -1)
				ordinal = 0
			}
			plan := append(slices.Clone(cuts), ordinal)
			ordinal++
			t.Run(fmt.Sprintf("%s/%02d-%s", path, i, name), func(t *testing.T) {
				c.cuts = plan
				trace := exercise(t, root, c)
				if i >= len(trace) || trace[i] != name {
					t.Fatalf("cut missed %s: %v", name, trace)
				}
			})
		}
	}
}
