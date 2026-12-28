package main

import (
	"cmp"
	"slices"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

// pick says which option a task gets, as the design defines it: a proven one for its difficulty, by
// its situation. Without one, the options take turns.
func (c *config) pick(book *records.Book, task cascade.Task) cascade.Workflow {
	choice := c.Workflows[task.Type]
	own := slices.Index(cascade.Difficulties, task.Difficulty)
	// Each failed try moves the task one level up, as far as options are proven there.
	for level := min(own+book.Failed(task.ID), len(cascade.Difficulties)-1); level >= max(own, 0); level-- {
		difficulty := cascade.Difficulties[level]
		if proven := choice.Proven[difficulty]; len(proven) > 0 {
			if option, ok := best(proven, choice.Accepted, difficulty, task, book.Results(c.ListPrices, enough)); ok {
				return option
			}
		}
	}
	return book.Next(task.Type, task.Difficulty, choice.Options)
}

// best picks among proven options by their latest results. It reports false if today's choice, the
// first one, and all others have fallen below the share that has to be accepted.
func best(proven []cascade.Workflow, accepted float64, difficulty cascade.Difficulty, task cascade.Task, results []records.Result) (cascade.Workflow, bool) {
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
				return option, true // nothing to compare the others with
			}
			continue
		}
		if r := results[at]; r.Accepted > 0 && r.Share() >= accepted {
			good = append(good, able{option, r})
		}
	}
	if len(good) == 0 {
		return cascade.Workflow{}, false
	}
	share := func(a, b able) int { return cmp.Compare(b.Share(), a.Share()) }
	by := func(a, b able) int {
		return cmp.Compare(each(a.Paid+a.Worth, a.Result), each(b.Paid+b.Worth, b.Result))
	}
	switch money := good[0].Paid > 0; {
	case difficulty == cascade.Sensitive || task.Difficulty == cascade.Sensitive:
		by = share
	case task.Urgent && slices.ContainsFunc(good, func(a able) bool { return a.NineOfTen > 0 }):
		// An option with fewer than nine of ten done has no such time, so it is out.
		good = slices.DeleteFunc(good, func(a able) bool { return a.NineOfTen == 0 })
		by = func(a, b able) int { return cmp.Or(cmp.Compare(a.NineOfTen, b.NineOfTen), share(a, b)) }
	case slices.ContainsFunc(good, func(a able) bool {
		return a.NoPrice != "" || a.NoTokens != "" || (a.Paid > 0) != money || a.Paid > 0 && a.Runs > 0
	}):
		return good[0].Workflow, true // their costs can't be compared
	}
	return slices.MinFunc(good, by).Workflow, true // of two equal ones the first
}
