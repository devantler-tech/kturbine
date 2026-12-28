package main

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

// pick says which option a task gets, as the design defines it: a proven one for its difficulty, by
// its situation. Without one, the options take turns.
func (c *config) pick(book *records.Book, task cascade.Task, now time.Time) (option cascade.Workflow, spared bool, err error) {
	spare := func(option cascade.Workflow) bool {
		return !slices.ContainsFunc(option.Steps, func(s cascade.Step) bool { return !book.Behind(s.Lane, now) })
	}
	choice := c.Workflows[task.Type]
	own := slices.Index(cascade.Difficulties, task.Difficulty)
	// Each failed try moves the task one level up, as far as options are proven there.
	for level := min(own+book.Failed(task.ID), len(cascade.Difficulties)-1); level >= max(own, 0); level-- {
		difficulty := cascade.Difficulties[level]
		if proven := choice.Proven[difficulty]; len(proven) > 0 {
			if option, spared, ok, err := best(proven, choice.Accepted, difficulty, task, book.Results(c.ListPrices, enough), spare); ok || err != nil {
				return option, spared, err
			}
		}
	}
	return book.Next(task.Type, task.Difficulty, choice.Options), false, nil
}

// best picks among proven options by their latest results. It isn't ok if today's choice, the
// first one, and all others have fallen below the share that has to be accepted. spare says whether an
// option's plans have more left than an even pace would leave. A missing price holds the task.
func best(proven []cascade.Workflow, accepted float64, difficulty cascade.Difficulty, task cascade.Task, results []records.Result, spare func(cascade.Workflow) bool) (option cascade.Workflow, spared, ok bool, err error) {
	type able struct {
		cascade.Workflow
		records.Result
	}
	var good []able
	for i, option := range proven {
		at := slices.IndexFunc(results, func(r records.Result) bool {
			return r.Type == task.Type && r.Difficulty == difficulty && slices.Equal(r.Steps, option.Steps)
		})
		if at < 0 || results[at].Finished < enough {
			if i == 0 {
				return option, false, true, nil // nothing to compare the others with
			}
			continue
		}
		if r := results[at]; r.Accepted > 0 && r.Share() >= accepted {
			good = append(good, able{option, r})
		}
	}
	if len(good) == 0 {
		return cascade.Workflow{}, false, false, nil
	}
	share := func(a, b able) int { return cmp.Compare(b.Share(), a.Share()) }
	by := func(a, b able) int {
		return cmp.Compare(each(a.Paid+a.Worth, a.Result), each(b.Paid+b.Worth, b.Result))
	}
	rich := func(a able) bool { return a.PerHour() > 0 && spare(a.Workflow) }
	unpriced := func(a able) bool { return a.NoPrice != "" }
	switch money := good[0].Paid > 0; {
	case difficulty == cascade.Sensitive || task.Difficulty == cascade.Sensitive:
		by = share
	case task.Urgent && slices.ContainsFunc(good, func(a able) bool { return a.NineOfTen > 0 }):
		// An option with fewer than nine of ten done has no such time, so it is out.
		good = slices.DeleteFunc(good, func(a able) bool { return a.NineOfTen == 0 })
		by = func(a, b able) int { return cmp.Or(cmp.Compare(a.NineOfTen, b.NineOfTen), share(a, b)) }
	case slices.ContainsFunc(good, rich):
		// What a plan has left at its reset is lost, so time is what is scarce, and not tokens.
		good, spared = slices.DeleteFunc(good, func(a able) bool { return !rich(a) }), true
		by = func(a, b able) int { return cmp.Or(cmp.Compare(b.PerHour(), a.PerHour()), share(a, b)) }
	case len(good) > 1 && slices.ContainsFunc(good, unpriced):
		at := slices.IndexFunc(good, unpriced)
		return cascade.Workflow{}, false, false, fmt.Errorf("the task waits: listPrices has no %q, so the options can't be compared", good[at].NoPrice)
	case slices.ContainsFunc(good, func(a able) bool {
		return a.NoTokens != "" || (a.Paid > 0) != money || a.Paid > 0 && a.Runs > 0
	}):
		return good[0].Workflow, false, true, nil // their costs can't be compared
	}
	return slices.MinFunc(good, by).Workflow, spared, true, nil // of two equal ones the first
}
