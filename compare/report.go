package compare

import (
	"cmp"
	"fmt"
	"math/big"
	"slices"

	"github.com/devantler-tech/kturbine/budget"
	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

const (
	alike  = 29 // with so many accepted by both, 30 tasks can't tell them apart
	behind = 2  // more tasks lost than won against today's choice
)

// Side is what one option did, next to today's choice.
type Side struct {
	Option             cascade.Workflow
	Finished, Accepted int
	// Won and Lost are the places in the list of the tasks that only this option solved, and
	// that only today's choice solved. Cheaper counts the tasks in which this option used less.
	Won, Lost []int
	Cheaper   int
	// Worth weighs the tokens of all finished tries with public prices. An unmeasured try counts
	// as much as the option's dearest one that is known. Unknown says why Worth can't be told.
	Worth      budget.Micro
	Unmeasured int
	Unknown    string
	// Again counts the runs nobody could judge, also those of removed tasks.
	Again int
	// Answer is what the rule says. Passed means that the option goes on to real work.
	Answer string
	Passed bool

	costs map[int]budget.Micro // by place, of the finished tries
}

// Each is the cost of one accepted result for display, with the failed tries.
func (s Side) Each() budget.Micro { return s.Worth / budget.Micro(max(s.Accepted, 1)) }

// Rank the original totals without rounding or overflowing cross products.
func (s Side) exactCost() *big.Rat {
	return big.NewRat(int64(s.Worth), int64(max(s.Accepted, 1)))
}

func (s Side) twentyPercentLess() *big.Rat {
	return new(big.Rat).Mul(s.exactCost(), big.NewRat(8, 10))
}

// Sides compares every option with the first. Removed lists the places of the tasks that are
// out, and best is the option that wins among those that passed.
func (s Set) Sides(prices map[string]records.Prices) (sides []Side, removed []int, best string) {
	places := s.tasks()
	for i, task := range s.Tasks {
		if s.removed(task) {
			removed = append(removed, i)
		}
	}
	for _, o := range s.Options {
		sides = append(sides, s.side(o, places, prices))
	}
	today := sides[0]
	sides[0].Answer = "today's choice"
	if s.stopped(places, today.Option) {
		sides[0].Answer = "today's choice stopped, so nothing is chosen: look at the tasks and the checks"
	}
	for i := range sides[1:] {
		side := &sides[i+1]
		for _, at := range places {
			mine, _ := s.tried(s.Tasks[at], side.Option)
			theirs, _ := s.tried(s.Tasks[at], today.Option)
			if mine == nil || theirs == nil {
				continue
			}
			switch solved := mine.Outcome == cascade.Accepted; {
			case solved && theirs.Outcome != cascade.Accepted:
				side.Won = append(side.Won, at)
			case !solved && theirs.Outcome == cascade.Accepted:
				side.Lost = append(side.Lost, at)
			}
			if side.costs[at] < today.costs[at] {
				side.Cheaper++
			}
		}
		side.Answer, side.Passed = s.answer(places, *side, today)
	}
	return sides, removed, choose(sides)
}

func (s Set) side(option cascade.Workflow, places []int, prices map[string]records.Prices) Side {
	side := Side{Option: option, costs: map[int]budget.Micro{}}
	for _, task := range s.Tasks {
		_, unjudged := s.tried(task, option)
		side.Again += unjudged
	}
	price, known := prices[option.Steps[0].Model]
	if !known {
		side.Unknown = fmt.Sprintf("listPrices has no %q", option.Steps[0].Model)
	}
	var silent []int
	var dearest budget.Micro
	for _, at := range places {
		run, _ := s.tried(s.Tasks[at], option)
		if run == nil {
			continue
		}
		side.Finished++
		if run.Outcome == cascade.Accepted {
			side.Accepted++
		}
		if len(run.Attempts) == 0 || run.Attempts[0].Tokens == nil {
			silent = append(silent, at)
			continue
		}
		used := *run.Attempts[0].Tokens
		if known && used.Written > 0 && price.Written == 0 {
			side.Unknown = fmt.Sprintf("listPrices %q has no written", option.Steps[0].Model)
		}
		side.costs[at] = price.Worth(used)
		dearest = max(dearest, side.costs[at])
	}
	side.Unmeasured = len(silent)
	if side.Unknown == "" && len(silent) > 0 && len(silent) == side.Finished {
		side.Unknown = "nobody said how many tokens it used"
	}
	for _, at := range silent {
		side.costs[at] = dearest
	}
	for _, cost := range side.costs {
		side.Worth += cost
	}
	return side
}

// answer is the rule.
func (s Set) answer(places []int, side, today Side) (string, bool) {
	switch {
	case s.stopped(places, today.Option):
		return "nothing is chosen, because today's choice stopped", false
	case s.stopped(places, side.Option):
		return fmt.Sprintf("stopped: it can no longer reach %d of %d", needed, enough), false
	case side.Finished < enough || today.Finished < enough:
		return fmt.Sprintf("not enough yet: %d of %d tasks, and %d with today's choice", side.Finished, enough, today.Finished), false
	case len(side.Lost)-len(side.Won) > behind:
		return fmt.Sprintf("not as good: more than %d more tasks lost than won", behind), false
	}
	quality := "it is good enough"
	if side.Accepted >= alike && today.Accepted >= alike {
		quality = "no difference seen in what the two solve"
	}
	switch {
	case side.Unknown != "" || today.Unknown != "":
		return fmt.Sprintf("%s, but the cost is not known: %s", quality, cmp.Or(side.Unknown, today.Unknown)), false
	// 20 % less per accepted result, without the rounding of a division.
	case side.exactCost().Cmp(today.twentyPercentLess()) > 0:
		return quality + ", but not at least 20 % cheaper", false
	case 2*side.Cheaper <= enough:
		return quality + ", but not cheaper in more than half of the tasks", false
	}
	return quality + ", and it is cheaper: it goes on to real work", true
}

// choose returns the cheapest that passed, or among those within 20 % of it the one that solved most.
func choose(sides []Side) string {
	passed := slices.DeleteFunc(slices.Clone(sides), func(s Side) bool { return !s.Passed })
	if len(passed) == 0 {
		return ""
	}
	slices.SortStableFunc(passed, func(a, b Side) int { return a.exactCost().Cmp(b.exactCost()) })
	best := passed[0]
	for _, side := range passed[1:] {
		if side.twentyPercentLess().Cmp(passed[0].exactCost()) <= 0 && side.Accepted > best.Accepted {
			best = side
		}
	}
	return best.Option.Name
}
