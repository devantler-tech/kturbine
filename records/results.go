package records

import (
	"cmp"
	"slices"
	"time"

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

// Worth weighs what a session used.
func (p Prices) Worth(t cascade.Tokens) budget.Micro {
	// Dollars per million tokens is Micro per token.
	return budget.Micro(float64(t.Input)*p.Input + float64(t.Cached)*p.Cached + float64(t.Written)*p.Written + float64(t.Output)*p.Output)
}

// Result is what one option, a workflow with these steps, did for one type of task and one difficulty.
// What it did with small tasks says nothing about large ones.
type Result struct {
	Type       string
	Difficulty cascade.Difficulty
	Name       string // the last one it had
	Steps      []cascade.Step
	// Finished counts the tasks whose result is known, and Accepted those with a draft
	// that was kept. All failed tries of a finished task count in what follows.
	Finished, Accepted int
	// Runs are the sessions on a subscription, and Worth their tokens at public prices.
	// Paid is money. The two are never added up. For Unmeasured runs nobody said what they
	// used, such as when an agent got stuck. Each counts as much as the dearest that is known.
	Runs, Unmeasured int
	Worth, Paid      budget.Micro
	// NineOfTen is the time in which nine of ten finished tasks had their accepted draft, with
	// their failed tries and the checks. It is zero if fewer were accepted, or nobody measured it.
	NineOfTen time.Duration
	// Worked is the time of all finished tasks, also of those without an accepted draft. It is zero if
	// one of them was not measured.
	Worked time.Duration
	// With one of these Worth is too low: a model without a public price in the settings, and
	// one of whose runs nobody ever said what they used.
	NoPrice, NoTokens string
	// Waiting tasks have a draft without a verdict.
	Waiting int
	// Held and Lost are runs, and say nothing about a model.
	Held, Lost int

	dearest map[cascade.Step]budget.Micro // the measured runs, by step
	silent  map[cascade.Step]int          // the unmeasured ones
	times   []time.Duration               // what each accepted task took
	untimed bool
}

// Share is the part of the finished tasks that was accepted.
func (r Result) Share() float64 { return float64(r.Accepted) / float64(max(r.Finished, 1)) }

// Results sums the real work up by type, difficulty and option. With last above zero, only that many
// of an option's latest finished tasks count.
func (b *Book) Results(prices map[string]Prices, last int) []Result {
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
	order := map[*Result][]string{}                    // the task of each of them
	for _, l := range b.lines {
		run := l.Run
		if run == nil || run.Repeat != "" || run.Outcome == cascade.Started {
			continue
		}
		i := slices.IndexFunc(all, func(r *Result) bool {
			return r.Type == run.Type && r.Difficulty == run.Difficulty && slices.Equal(r.Steps, run.Steps)
		})
		if i < 0 {
			i = len(all)
			all = append(all, &Result{Type: run.Type, Difficulty: run.Difficulty, Steps: run.Steps, dearest: map[cascade.Step]budget.Micro{}, silent: map[cascade.Step]int{}})
			tasks[all[i]] = map[string][]cascade.Record{}
		}
		r := all[i]
		r.Name = run.Workflow
		switch run.Outcome {
		case cascade.Accepted, cascade.Rejected:
			tasks[r][run.Task] = append(tasks[r][run.Task], *run)
			order[r] = append(order[r], run.Task)
		case cascade.Lost:
			r.Lost++
		default:
			r.Held++
		}
	}
	sums := make([]Result, 0, len(all))
	for _, r := range all {
		counted := map[string]bool{}
		for _, id := range slices.Backward(order[r]) { // from the latest run of each task
			if last > 0 && r.Finished == last {
				break
			}
			if counted[id] {
				continue
			}
			counted[id] = true
			r.add(tasks[r][id], fates, prices)
		}
		var dearest budget.Micro
		for _, worth := range r.dearest {
			dearest = max(dearest, worth)
		}
		for step, runs := range r.silent {
			r.Unmeasured += runs
			r.Worth += dearest * budget.Micro(runs)
			if _, known := r.dearest[step]; !known {
				r.NoTokens = step.Model
			}
		}
		slices.Sort(r.times)
		if last := (9*r.Finished+9)/10 - 1; last >= 0 && last < len(r.times) {
			r.NineOfTen = r.times[last]
		}
		if r.untimed {
			r.Worked, r.untimed = 0, false
		}
		r.dearest, r.silent, r.times = nil, nil, nil
		sums = append(sums, *r)
	}
	slices.SortStableFunc(sums, func(a, b Result) int {
		return cmp.Or(cmp.Compare(a.Type, b.Type), cmp.Compare(a.Difficulty, b.Difficulty))
	})
	return sums
}

// PerHour is how many accepted results an hour of work gave, or zero if nobody measured it.
func (r Result) PerHour() float64 {
	if r.Worked == 0 {
		return 0
	}
	return float64(r.Accepted) / r.Worked.Hours()
}

// add counts one task with all its finished runs.
func (r *Result) add(runs []cascade.Record, fates map[string]Fate, prices map[string]Prices) {
	accepted, waiting := false, false
	for _, run := range runs {
		if run.Outcome == cascade.Accepted {
			fate := fates[run.Pull]
			accepted, waiting = accepted || fate == Kept, waiting || fate == ""
		}
	}
	if waiting && !accepted {
		r.Waiting++
		return
	}
	r.Finished++
	took := took(runs)
	r.Worked, r.untimed = r.Worked+took, r.untimed || took == 0
	if accepted {
		r.Accepted++
		if took > 0 {
			r.times = append(r.times, took)
		}
	}
	for _, run := range runs {
		attempts := run.Attempts
		if len(attempts) == 0 && len(run.Steps) > 0 { // its engine died after the draft was opened, perhaps at the last step
			attempts = []cascade.Attempt{{Step: run.Steps[len(run.Steps)-1], Cost: run.Cost}}
		}
		for _, a := range attempts {
			if a.Cost > 0 {
				r.Paid += a.Cost
				continue
			}
			r.Runs++
			price, known := prices[a.Step.Model]
			if !known || a.Tokens != nil && a.Tokens.Written > 0 && price.Written == 0 {
				r.NoPrice = a.Step.Model
			}
			if a.Tokens == nil {
				r.silent[a.Step]++
				continue
			}
			worth := price.Worth(*a.Tokens)
			r.Worth += worth
			r.dearest[a.Step] = max(r.dearest[a.Step], worth)
		}
	}
}

// took is how long the finished runs of a task worked, or zero if one of them does not say.
// Then the task counts as not done in time, so an option never looks faster than it was.
func took(runs []cascade.Record) time.Duration {
	var all float64
	for _, run := range runs {
		if len(run.Attempts) == 0 {
			return 0
		}
		for _, a := range run.Attempts {
			if a.Seconds <= 0 {
				return 0
			}
			all += a.Seconds
		}
	}
	return time.Duration(all * float64(time.Second))
}
