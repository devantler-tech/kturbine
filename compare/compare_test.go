package compare

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

func option(name string) cascade.Workflow {
	return cascade.Workflow{Name: name, Steps: []cascade.Step{{Lane: name, Model: "m", Effort: name}}}
}

func set(tasks int, options ...string) Set {
	s := Set{}
	for i := range tasks {
		s.Tasks = append(s.Tasks, fmt.Sprintf("t%d", i))
	}
	for _, name := range options {
		s.Options = append(s.Options, option(name))
	}
	return s
}

func (s *Set) ran(place int, name string, outcome cascade.Outcome, output int64) {
	a := cascade.Attempt{Outcome: outcome}
	if output > 0 {
		a.Tokens = &cascade.Tokens{Output: output}
	}
	s.Runs = append(s.Runs, cascade.Record{Repeat: s.Tasks[place], Workflow: name, Steps: option(name).Steps, Outcome: outcome, Attempts: []cascade.Attempt{a}})
}

func TestTheOptionsTakeTurns(t *testing.T) {
	s := set(3, "today", "low")
	var order []string
	for {
		place, o, left := s.Next()
		if !left {
			break
		}
		order = append(order, fmt.Sprint(place, o.Name))
		s.ran(place, o.Name, cascade.Accepted, 1)
	}
	if want := []string{"0today", "0low", "1low", "1today", "2today", "2low"}; !slices.Equal(order, want) {
		t.Fatalf("%v", order)
	}
}

func TestWhatNobodyJudgedIsRepeatedTwice(t *testing.T) {
	s := set(32, "today", "low")
	s.ran(0, "today", cascade.Accepted, 1)
	stopped := cascade.Record{Repeat: "t0", Steps: option("low").Steps, Outcome: cascade.Held, Attempts: []cascade.Attempt{{Stopped: true}}}
	for _, outcome := range []cascade.Outcome{cascade.Held, cascade.Lost, cascade.Held} {
		// Our own limits and the stop switch say nothing about the task.
		s.Runs = append(s.Runs, stopped, stopped)
		if place, o, _ := s.Next(); place != 0 || o.Name != "low" {
			t.Fatalf("next is %d with %s", place, o.Name)
		}
		s.ran(0, "low", outcome, 0)
	}
	if place, _, _ := s.Next(); place != 1 {
		t.Fatalf("next is %d", place)
	}
	// The task is out for both, and the 31st takes its place. The 32nd is not needed.
	for {
		place, o, left := s.Next()
		if !left {
			break
		}
		s.ran(place, o.Name, cascade.Accepted, 1)
	}
	sides, removed, _ := s.Sides(nil)
	if !slices.Equal(removed, []int{0}) || sides[0].Finished != 30 || sides[1].Finished != 30 || sides[1].Again != 3 || sides[0].Again != 0 {
		t.Fatalf("%v %+v", removed, sides)
	}
	if slices.ContainsFunc(s.Runs, func(r cascade.Record) bool { return r.Repeat == "t31" }) {
		t.Fatal("it ran a task too many")
	}
}

func TestAnOptionStopsAtTheSeventhFailure(t *testing.T) {
	for who, want := range map[string]string{"low": "stopped: it can no longer reach 24 of 30", "today": "today's choice stopped"} {
		s := set(30, "today", "low")
		for {
			place, o, left := s.Next()
			if !left {
				break
			}
			outcome := cascade.Accepted
			if o.Name == who {
				outcome = cascade.Rejected
			}
			s.ran(place, o.Name, outcome, 1)
		}
		sides, _, best := s.Sides(nil)
		loser, other := sides[0], sides[1]
		if who == "low" {
			loser, other = other, loser
		}
		if loser.Finished != 7 || best != "" || !strings.Contains(sides[1].Answer, want) {
			t.Fatalf("%s: %+v", who, sides)
		}
		if who == "low" && other.Finished != 30 || who == "today" && other.Finished > 7 {
			t.Fatalf("%s: the other finished %d", who, other.Finished)
		}
	}
}

func TestTheRule(t *testing.T) {
	prices := map[string]records.Prices{"m": {Input: 1, Cached: 1, Output: 10}}
	type result struct {
		failed []int // the places it failed
		output int64 // of every try
		dear   int   // the first so many tries cost 100 times as much
		silent int   // the last so many tries nobody measured
	}
	first := func(n int) (places []int) {
		for i := range n {
			places = append(places, i)
		}
		return places
	}
	for name, tc := range map[string]struct {
		tasks      int
		today, low result
		answer     string
		passed     bool
	}{
		"cheaper and as good":      {30, result{failed: first(3), output: 1000}, result{failed: first(5), output: 700}, "it is good enough, and it is cheaper", true},
		"both solve nearly all":    {30, result{failed: first(1), output: 1000}, result{output: 700}, "no difference seen in what the two solve, and it is cheaper", true},
		"both, but not cheaper":    {30, result{output: 1000}, result{output: 900}, "no difference seen in what the two solve, but not at least 20 % cheaper", false},
		"exactly 20 % cheaper":     {30, result{output: 1000}, result{output: 800}, "it is cheaper", true},
		"three more lost":          {30, result{output: 1000}, result{failed: first(3), output: 1}, "not as good", false},
		"three lost and one won":   {30, result{failed: []int{9}, output: 1000}, result{failed: first(3), output: 1}, "it is cheaper", true},
		"cheaper in too few":       {30, result{output: 100, dear: 15}, result{output: 100}, "not cheaper in more than half", false},
		"one is missing":           {29, result{output: 1000}, result{output: 1}, "not enough yet: 29 of 30", false},
		"some tries unmeasured":    {30, result{output: 1000}, result{output: 700, silent: 5}, "it is cheaper", true},
		"nobody measured anything": {30, result{output: 1000}, result{output: 1, silent: 30}, "the cost is not known", false},
	} {
		t.Run(name, func(t *testing.T) {
			s := set(tc.tasks, "today", "low")
			for i := range tc.tasks {
				for who, r := range map[string]result{"today": tc.today, "low": tc.low} {
					outcome, output := cascade.Accepted, r.output
					if slices.Contains(r.failed, i) {
						outcome = cascade.Rejected
					}
					if i < r.dear {
						output *= 100
					}
					if i >= tc.tasks-r.silent {
						output = 0
					}
					s.ran(i, who, outcome, output)
				}
			}
			sides, _, best := s.Sides(prices)
			if low := sides[1]; !strings.Contains(low.Answer, tc.answer) || low.Passed != tc.passed || (best == "low") != tc.passed {
				t.Fatalf("%q, passed %v, best %q\n%+v", low.Answer, low.Passed, best, low)
			}
		})
	}
	s := set(30, "today", "low")
	for i := range 30 {
		s.ran(i, "today", cascade.Accepted, 9)
		s.ran(i, "low", cascade.Accepted, 1)
	}
	if sides, _, best := s.Sides(nil); best != "" || !strings.Contains(sides[1].Answer, `listPrices has no "m"`) {
		t.Fatalf("without prices: %+v", sides)
	}
}

func TestAmongSeveralThatPass(t *testing.T) {
	prices := map[string]records.Prices{"m": {Input: 1, Cached: 1, Output: 10}}
	for output, want := range map[int64]string{550: "medium", 700: "low"} {
		s := set(30, "today", "low", "medium")
		for i := range 30 {
			s.ran(i, "today", cascade.Accepted, 1000)
			s.ran(i, "medium", cascade.Accepted, output)
			outcome := cascade.Accepted
			if i == 0 {
				outcome = cascade.Rejected
			}
			s.ran(i, "low", outcome, 500)
		}
		if _, _, best := s.Sides(prices); best != want {
			t.Fatalf("with %d the best is %q", output, best)
		}
	}
}
