package compare

import (
	"math"
	"testing"
)

func TestRankPassingOptionsByExactCost(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cheap Side
		other Side
		want  string
	}{
		{"same whole part", Side{Accepted: enough, Worth: enough}, Side{Accepted: enough, Worth: enough + 1}, "cheap"},
		{"just beyond the tie", Side{Accepted: needed, Worth: needed}, Side{Accepted: enough, Worth: 38}, "cheap"},
		{"just inside the tie", Side{Accepted: needed, Worth: needed}, Side{Accepted: enough, Worth: 37}, "other"},
		{"exact tie boundary", Side{Accepted: needed, Worth: needed * 4}, Side{Accepted: enough, Worth: enough * 5}, "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.cheap.Option, tc.cheap.Passed = option("cheap"), true
			tc.other.Option, tc.other.Passed = option("other"), true
			if got := choose([]Side{tc.other, tc.cheap}); got != tc.want {
				t.Errorf("chose %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSavingsComparisonDoesNotOverflow(t *testing.T) {
	s := set(enough, "today", "other")
	today := Side{Option: s.Options[0], Accepted: enough, Finished: enough, Worth: math.MaxInt64 / enough}
	other := Side{Option: s.Options[1], Accepted: enough, Finished: enough, Worth: today.Worth / 2, Cheaper: enough}
	if why, passed := s.answer(s.tasks(), other, today); !passed {
		t.Fatal(why)
	}
}
