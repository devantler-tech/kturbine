package main

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

// pick says which option a task gets, as the design defines it: a proven one for its difficulty, by
// its situation. Without one, the options take turns.
func (c *config) pick(book *records.Book, task cascade.Task, now time.Time) (option cascade.Workflow, spared bool) {
	spare := func(option cascade.Workflow) bool {
		return !slices.ContainsFunc(option.Steps, func(s cascade.Step) bool { return !book.Behind(s.Lane, now) })
	}
	choice := c.Workflows[task.Type]
	own := slices.Index(cascade.Difficulties, task.Difficulty)
	// Each failed try moves the task one level up, as far as options are proven there.
	for level := min(own+book.Failed(task.ID), len(cascade.Difficulties)-1); level >= max(own, 0); level-- {
		difficulty := cascade.Difficulties[level]
		if proven := choice.Proven[difficulty]; len(proven) > 0 {
			if option, spared, ok := best(proven, choice.Accepted, difficulty, task, book.Results(c.ListPrices, enough), spare); ok {
				return option, spared
			}
		}
	}
	return book.Next(task.Type, task.Difficulty, choice.Options), false
}

// best picks among proven options by their latest results. It isn't ok if today's choice, the
// first one, and all others have fallen below the share that has to be accepted. spare says whether an
// option's plans have more left than an even pace would leave.
func best(proven []cascade.Workflow, accepted float64, difficulty cascade.Difficulty, task cascade.Task, results []records.Result, spare func(cascade.Workflow) bool) (option cascade.Workflow, spared, ok bool) {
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
				return option, false, true // nothing to compare the others with
			}
			continue
		}
		if r := results[at]; r.Accepted > 0 && r.Share() >= accepted {
			good = append(good, able{option, r})
		}
	}
	if len(good) == 0 {
		return cascade.Workflow{}, false, false
	}
	share := func(a, b able) int { return cmp.Compare(b.Share(), a.Share()) }
	by := func(a, b able) int {
		return cmp.Compare(each(a.Paid+a.Worth, a.Result), each(b.Paid+b.Worth, b.Result))
	}
	switch money := good[0].Paid > 0; {
	case difficulty == cascade.Sensitive || task.Difficulty == cascade.Sensitive:
		by = share
	case task.Urgent:
		// An option with fewer than nine of ten done has no such time, so it comes last.
		done := func(a able) time.Duration { return cmp.Or(a.NineOfTen, math.MaxInt64) }
		by = func(a, b able) int { return cmp.Or(cmp.Compare(done(a), done(b)), share(a, b)) }
	case slices.ContainsFunc(good, func(a able) bool { return spare(a.Workflow) }):
		// What a plan has left at its reset is lost, so of those with some left the best one goes.
		good = slices.DeleteFunc(good, func(a able) bool { return !spare(a.Workflow) })
		by, spared = share, true
	case slices.ContainsFunc(good, func(a able) bool {
		return a.NoPrice != "" || a.NoTokens != "" || (a.Paid > 0) != money || a.Paid > 0 && a.Runs > 0
	}):
		return good[0].Workflow, false, true // their costs can't be compared
	}
	return slices.MinFunc(good, by).Workflow, spared, true // of two equal ones the first
}
