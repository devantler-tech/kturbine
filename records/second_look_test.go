package records

import (
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
)

func TestSecondLookUsesCompleteCohortsInFirstVerdictOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "book")
	b, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})
	add := func(run cascade.Record) {
		t.Helper()
		if err := b.Add(run); err != nil {
			t.Fatal(err)
		}
	}
	judge := func(v Verdict) {
		t.Helper()
		if err := b.Judge(v); err != nil {
			t.Fatal(err)
		}
	}
	unavailable := func(batch int) {
		t.Helper()
		if got, err := b.SecondLook(batch); err == nil || len(got) != 0 {
			t.Fatalf("batch %d returned %v, %v", batch, got, err)
		}
	}
	sample := func(batch int, fates map[string]Fate, wantKept, wantFailed int) []string {
		t.Helper()
		got, err := b.SecondLook(batch)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		kept, failed := 0, 0
		for _, pull := range got {
			fate, inCohort := fates[pull]
			if !inCohort || seen[pull] {
				t.Fatalf("batch %d has a repeated or out-of-cohort pull %s in %v", batch, pull, got)
			}
			seen[pull] = true
			if fate == Kept {
				kept++
			} else {
				failed++
			}
		}
		if kept != wantKept || failed != wantFailed {
			t.Fatalf("batch %d sampled %d kept and %d failed, want %d kept and %d failed", batch, kept, failed, wantKept, wantFailed)
		}
		return got
	}
	pull := func(number int) string { return fmt.Sprintf("o/r#%d", number) }
	// The draft runs and verdict timestamps go in the opposite order from the verdict lines.
	for n := 60; n >= 1; n-- {
		add(cascade.Record{Task: "o/r#100", Pull: pull(n), Outcome: cascade.Accepted})
	}
	for _, run := range []cascade.Record{
		{Pull: pull(71), Outcome: cascade.Accepted, Repeat: "repeat"},
		{Pull: pull(72), Outcome: cascade.Started},
		{Pull: pull(73), Outcome: cascade.Rejected},
		{Outcome: cascade.Accepted},
	} {
		add(run)
		if run.Pull != "" {
			judge(Verdict{Pull: run.Pull, Fate: Closed, Time: time.Unix(100, 0)})
		}
	}

	first := map[string]Fate{}
	for n := 1; n <= 30; n++ {
		if n == 30 {
			judge(Verdict{Pull: pull(1), Fate: Repaired, RuleVersion: 1, Time: time.Unix(200, 0)})
			unavailable(1)
		}
		fate := Kept
		if n > 15 {
			fate = []Fate{Repaired, Closed}[n%2]
		}
		first[pull(n)] = fate
		judge(Verdict{Pull: pull(n), Fate: fate, RuleVersion: n % 2, Time: time.Unix(int64(100-n), 0)})
	}
	original := sample(1, first, 10, 10)
	changes := 0
	for i := 1; i < len(original); i++ {
		if (first[original[i]] == Kept) != (first[original[i-1]] == Kept) {
			changes++
		}
	}
	if changes < 2 {
		t.Fatalf("batch 1 exposes verdict groups: %v", original)
	}
	unavailable(2)

	for n := 2; n <= 15; n++ {
		add(cascade.Record{Task: "o/r#100", Pull: pull(n), Outcome: cascade.Accepted})
		judge(Verdict{Pull: pull(n), Fate: Repaired, RuleVersion: 1, Time: time.Unix(200, 0)})
	}
	add(cascade.Record{Task: "o/r#100", Pull: pull(61), Outcome: cascade.Accepted})
	second := map[string]Fate{}
	for n := 31; n <= 61; n++ {
		fate := Kept
		if n <= 33 {
			fate = []Fate{Repaired, Closed}[n%2]
		}
		if n <= 60 {
			second[pull(n)] = fate
		}
		judge(Verdict{Pull: pull(n), Fate: fate, RuleVersion: 1, Time: time.Unix(int64(100-n), 0)})
	}
	sample(2, second, 10, 3)
	for _, batch := range []int{3, 0, -1, math.MaxInt} {
		unavailable(batch)
	}

	saved, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := saved.SecondLook(1)
	if err != nil || !slices.Equal(got, original) {
		t.Fatalf("batch 1 changed from %v to %v, %v", original, got, err)
	}
}

func TestSecondLookSamplesDraftsWhenAGroupIsEmpty(t *testing.T) {
	for _, fate := range []Fate{Kept, Closed} {
		t.Run(string(fate), func(t *testing.T) {
			b := &Book{}
			for n := 1; n <= 30; n++ {
				pull := fmt.Sprintf("o/r#%d", n)
				b.lines = append(b.lines,
					line{Run: &cascade.Record{Outcome: cascade.Accepted, Pull: pull}},
					line{Verdict: &Verdict{Pull: pull, Fate: fate, Time: time.Unix(100, 0)}},
				)
			}
			if got, err := b.SecondLook(1); err != nil || len(got) != 10 {
				t.Fatalf("sampled %v from a batch of %s drafts, %v", got, fate, err)
			}
		})
	}
}
