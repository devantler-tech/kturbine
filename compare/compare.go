// Package compare says which option is next to try a merged change again, and what the tries
// show. The rule was written before the first result: see "Comparing options" in the design.
package compare

import (
	"slices"

	"github.com/devantler-tech/kturbine/cascade"
)

const (
	enough = 30 // finished tasks for an answer
	needed = 24 // of them accepted
	// Tries is how often one task may run with one option when nobody could judge the runs before.
	Tries = 3
)

// Set is one comparison: the same tasks for every option.
type Set struct {
	// Tasks holds the digests of the tasks in the order of the list. Beyond the first 30, a
	// task only takes the place of one that was removed.
	Tasks []string
	// Options are single steps. The first is today's choice.
	Options []cascade.Workflow
	// Runs are the repeats that have ended.
	Runs []cascade.Record
}

// tried returns the run that finished a task with an option, and how many before it nobody
// could judge. A run that our own limit or the stop switch ended does not count.
func (s Set) tried(task string, option cascade.Workflow) (finished *cascade.Record, unjudged int) {
	for i, r := range s.Runs {
		if r.Repeat != task || !slices.Equal(r.Steps, option.Steps) {
			continue
		}
		if r.Outcome == cascade.Accepted || r.Outcome == cascade.Rejected {
			return &s.Runs[i], unjudged
		}
		if !slices.ContainsFunc(r.Attempts, func(a cascade.Attempt) bool { return a.Stopped }) {
			unjudged++
		}
	}
	return nil, unjudged
}

// removed says if a task is out for all options, because one of them could not be judged.
func (s Set) removed(task string) bool {
	return slices.ContainsFunc(s.Options, func(o cascade.Workflow) bool {
		finished, unjudged := s.tried(task, o)
		return finished == nil && unjudged >= Tries
	})
}

// tasks are the ones that count, with their place in the list.
func (s Set) tasks() (places []int) {
	for i, task := range s.Tasks {
		if len(places) < enough && !s.removed(task) {
			places = append(places, i)
		}
	}
	return places
}

// stopped says if an option can no longer reach the needed number.
func (s Set) stopped(places []int, option cascade.Workflow) bool {
	failed := 0
	for _, i := range places {
		if r, _ := s.tried(s.Tasks[i], option); r != nil && r.Outcome == cascade.Rejected {
			failed++
		}
	}
	return failed > enough-needed
}

// Next returns the task, by its place in the list, and the option whose turn it is. The options
// take turns in going first. Nothing is left when every option is through or has stopped, or
// when today's choice has stopped, because then nothing is chosen.
func (s Set) Next() (place int, option cascade.Workflow, left bool) {
	places := s.tasks()
	if s.stopped(places, s.Options[0]) {
		return 0, option, false
	}
	for _, i := range places {
		for k := range s.Options {
			o := s.Options[(i+k)%len(s.Options)]
			if r, _ := s.tried(s.Tasks[i], o); r == nil && !s.stopped(places, o) {
				return i, o, true
			}
		}
	}
	return 0, option, false
}
