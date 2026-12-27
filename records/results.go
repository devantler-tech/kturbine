package records

import (
	"cmp"
	"slices"

	"github.com/devantler-tech/kturbine/budget"
	"github.com/devantler-tech/kturbine/cascade"
)

// Prices are what a provider asks publicly for a million tokens, in dollars. On a
// subscription nobody pays them. They only weigh the tokens of one run against another's.
type Prices struct {
	Input   float64 `json:"input"`
	Cached  float64 `json:"cached"`
	Written float64 `json:"written"`
	Output  float64 `json:"output"`
}

func (p Prices) worth(t cascade.Tokens) budget.Micro {
	// Dollars per million tokens is Micro per token.
	return budget.Micro(float64(t.Input)*p.Input + float64(t.Cached)*p.Cached + float64(t.Written)*p.Written + float64(t.Output)*p.Output)
}

// Result is what one option, a workflow with these steps, did for one type of task.
type Result struct {
	Type  string
	Name  string // the last one it had
	Steps []cascade.Step
	// Finished counts the tasks whose result is known, and Accepted those with a draft
	// that was kept. All failed tries of a finished task count in what follows.
	Finished, Accepted int
	// Runs are the sessions on a subscription, and Worth their tokens at public prices.
	// Paid is money. The two are never added up. For Unmeasured runs nobody said what they
	// used, such as when an agent got stuck. Each counts as much as the dearest that is known.
	Runs, Unmeasured int
	Worth, Paid      budget.Micro
	NoPrice          string // a model that has no public price in the settings, so Worth is too low
	// Waiting tasks have a draft without a verdict.
	Waiting int
	// Held and Lost are runs, and say nothing about a model.
	Held, Lost int

	dearest budget.Micro
}

// Share is the part of the finished tasks that was accepted.
func (r Result) Share() float64 { return float64(r.Accepted) / float64(max(r.Finished, 1)) }

// Results sums the book up by type and option.
func (b *Book) Results(prices map[string]Prices) []Result {
	b.mu.Lock()
	defer b.mu.Unlock()
	fates := map[string]Fate{}
	for _, l := range b.lines {
		if l.Verdict != nil {
			fates[l.Verdict.Pull] = l.Verdict.Fate
		}
	}
	var all []*Result
	tasks := map[*Result]map[string][]cascade.Record{} // the finished runs
	for _, l := range b.lines {
		run := l.Run
		if run == nil || run.Outcome == cascade.Started {
			continue
		}
		i := slices.IndexFunc(all, func(r *Result) bool { return r.Type == run.Type && slices.Equal(r.Steps, run.Steps) })
		if i < 0 {
			i = len(all)
			all = append(all, &Result{Type: run.Type, Steps: run.Steps})
			tasks[all[i]] = map[string][]cascade.Record{}
		}
		r := all[i]
		r.Name = run.Workflow
		switch run.Outcome {
		case cascade.Accepted, cascade.Rejected:
			tasks[r][run.Task] = append(tasks[r][run.Task], *run)
		case cascade.Lost:
			r.Lost++
		default:
			r.Held++
		}
	}
	sums := make([]Result, 0, len(all))
	for _, r := range all {
		for _, runs := range tasks[r] {
			r.add(runs, fates, prices)
		}
		r.Worth += r.dearest * budget.Micro(r.Unmeasured)
		r.dearest = 0
		sums = append(sums, *r)
	}
	slices.SortStableFunc(sums, func(a, b Result) int { return cmp.Compare(a.Type, b.Type) })
	return sums
}

// add counts one task with all its finished runs.
func (r *Result) add(runs []cascade.Record, fates map[string]Fate, prices map[string]Prices) {
	accepted, waiting := false, false
	sum := *r
	for _, run := range runs {
		if run.Outcome == cascade.Accepted {
			fate := fates[run.Pull]
			accepted, waiting = accepted || fate == Kept, waiting || fate == ""
		}
		attempts := run.Attempts
		if len(attempts) == 0 { // its engine died after the draft was opened
			attempts = []cascade.Attempt{{Cost: run.Cost}}
		}
		for _, a := range attempts {
			price, known := prices[a.Step.Model]
			switch {
			case a.Cost > 0:
				sum.Paid += a.Cost
			case a.Tokens == nil:
				sum.Runs++
				sum.Unmeasured++
			default:
				sum.Runs++
				worth := price.worth(*a.Tokens)
				sum.Worth += worth
				sum.dearest = max(sum.dearest, worth)
				if !known || a.Tokens.Written > 0 && price.Written == 0 {
					sum.NoPrice = a.Step.Model
				}
			}
		}
	}
	if waiting && !accepted {
		r.Waiting++
		return
	}
	*r = sum
	r.Finished++
	if accepted {
		r.Accepted++
	}
}
