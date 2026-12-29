package budget

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func open(t *testing.T, dir string, limits Limits, c *clock) *Ledger {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "ledger.jsonl")); err != nil {
		if err := Create(filepath.Join(dir, "ledger.jsonl")); err != nil {
			t.Fatal(err)
		}
	}
	l, err := Open(filepath.Join(dir, "ledger.jsonl"), filepath.Join(dir, "stop"), limits, c.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func newClock() *clock { return &clock{time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)} }

func TestEachLimitStopsTheCallThatWouldCrossIt(t *testing.T) {
	for name, limits := range map[string]Limits{
		"run":   {Month: 100, Day: 100, Run: 10},
		"day":   {Month: 100, Day: 10, Run: 100},
		"month": {Month: 10, Day: 100, Run: 100},
		"zero":  {},
	} {
		t.Run(name, func(t *testing.T) {
			l := open(t, t.TempDir(), limits, newClock())
			if name != "zero" {
				if _, err := l.Reserve("r", "lane", 10); err != nil {
					t.Fatalf("exactly the limit must be allowed: %v", err)
				}
			}
			if _, err := l.Reserve("r", "lane", 1); !errors.Is(err, ErrDenied) {
				t.Fatalf("want denial, got %v", err)
			}
		})
	}
}

func TestSettlingReturnsWhatWasNotSpentAndSurvivesRestart(t *testing.T) {
	dir, c := t.TempDir(), newClock()
	l := open(t, dir, Limits{100, 100, 100}, c)
	a, _ := l.Reserve("r", "lane", 60)
	if err := l.Settle(a, 5); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Reserve("r", "lane", 30); err != nil { // never settled: a crash
		t.Fatal(err)
	}
	_ = l.Close()
	if got := open(t, dir, Limits{100, 100, 100}, c).Totals("r"); got != (Totals{35, 35, 35}) {
		t.Fatalf("got %+v", got)
	}
}

func TestDayAndMonthRollOver(t *testing.T) {
	c := newClock()
	l := open(t, t.TempDir(), Limits{Month: 15, Day: 10, Run: 100}, c)
	spend := func(run string, amount Micro) {
		id, err := l.Reserve(run, "lane", amount)
		if err == nil {
			err = l.Settle(id, amount)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	spend("a", 10)
	c.t = c.t.AddDate(0, 0, 1)
	if _, err := l.Reserve("b", "lane", 6); !errors.Is(err, ErrDenied) {
		t.Fatal("the month still counts yesterday")
	}
	spend("b", 5)
	c.t = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := l.Reserve("c", "lane", 10); err != nil {
		t.Fatal(err)
	}
}

func TestStopSwitchAndDoubtDeny(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir, Limits{100, 100, 100}, newClock())
	stop := filepath.Join(dir, "stop")
	if err := os.WriteFile(stop, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Reserve("r", "lane", 1); !errors.Is(err, ErrDenied) {
		t.Fatal("the stop switch must deny")
	}
	_ = os.Remove(stop)
	l.stopFile = filepath.Join(dir, "ledger.jsonl", "unreadable")
	if _, err := l.Reserve("r", "lane", 1); !errors.Is(err, ErrDenied) {
		t.Fatal("a switch that cannot be read must deny")
	}
	for _, missing := range []string{"", filepath.Join(dir, "gone", "stop")} {
		l.stopFile = missing
		if err := l.Check(); !errors.Is(err, ErrDenied) {
			t.Fatalf("a switch without a place must deny: %q", missing)
		}
	}
	l.stopFile = stop
	_ = l.file.Close()
	if _, err := l.Reserve("r", "lane", 1); !errors.Is(err, ErrDenied) {
		t.Fatal("a ledger that cannot be written must deny")
	}
	if err := l.Check(); !errors.Is(err, ErrDenied) {
		t.Fatal("a broken ledger must stay closed")
	}
}

func TestADamagedLedgerDoesNotOpen(t *testing.T) {
	good := `{"time":"2026-12-25T12:00:00Z","kind":"reserve","id":0,"run":"r","amount":5}` + "\n"
	for name, body := range map[string]string{
		"no time":                strings.Replace(good, `"time":"2026-12-25T12:00:00Z",`, "", 1),
		"costlier than reserved": good + strings.Replace(strings.Replace(good, "reserve", "settle", 1), `"amount":5`, `"amount":6`, 1),
		"cut off":                good + `{"time":"2026`,
		"not json":               "x\n",
		"repeated":               good + good,
		"settles nothing":        strings.Replace(good, "reserve", "settle", 1),
		"negative":               strings.Replace(good, `"amount":5`, `"amount":-5`, 1),
		"unknown operation":      strings.Replace(good, "reserve", "refund", 1),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "l")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(path, path+".stop", Limits{100, 100, 100}, time.Now); err == nil {
				t.Fatal("want an error")
			} else if name == "cut off" && !strings.Contains(err.Error(), "restore") {
				t.Errorf("no recovery advice: %v", err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != body {
				t.Fatal("damaged ledger was changed")
			}
		})
	}
}

func TestParallelCallsCannotOvershoot(t *testing.T) {
	l := open(t, t.TempDir(), Limits{Month: 50, Day: 50, Run: 50}, newClock())
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() { _, _ = l.Reserve("r", "lane", 7) })
	}
	wg.Wait()
	if got := l.Totals("r").Run; got != 49 {
		t.Fatalf("got %d, want 49", got)
	}
}

func TestALedgerIsCreatedOnceAndUsedByOneEngine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l")
	if _, err := Open(path, path+".stop", Limits{}, time.Now); err == nil {
		t.Fatal("a missing ledger must not look like an empty one")
	}
	if err := Create(path); err != nil {
		t.Fatal(err)
	}
	if err := Create(path); err == nil {
		t.Fatal("a second creation would hide the first")
	}
	first, err := Open(path, path+".stop", Limits{}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, path+".stop", Limits{}, time.Now); err == nil {
		t.Fatal("two engines would each allow the whole limit")
	}
	_ = first.Close()
	again, err := Open(path, path+".stop", Limits{}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	_ = again.Close()
}

func TestACallOverMidnightCountsInTheNewDay(t *testing.T) {
	c := newClock()
	l := open(t, t.TempDir(), Limits{Month: 100, Day: 10, Run: 100}, c)
	id, err := l.Reserve("a", "lane", 10)
	if err != nil {
		t.Fatal(err)
	}
	c.t = c.t.AddDate(0, 0, 1)
	if _, err := l.Reserve("b", "lane", 1); !errors.Is(err, ErrDenied) {
		t.Fatal("a call that still runs must count today")
	}
	if err := l.Settle(id, 10); err != nil {
		t.Fatal(err)
	}
	if got := l.Totals("a").Day; got != 10 {
		t.Fatalf("got %d", got)
	}
}

func TestAClockSetBackDenies(t *testing.T) {
	c := newClock()
	l := open(t, t.TempDir(), Limits{100, 100, 100}, c)
	if _, err := l.Reserve("a", "lane", 1); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.AddDate(0, -1, 0)
	if _, err := l.Reserve("b", "lane", 1); !errors.Is(err, ErrDenied) {
		t.Fatal("last month's limit is not this month's")
	}
}

func TestACallDearerThanItsReservationStopsTheEngine(t *testing.T) {
	l := open(t, t.TempDir(), Limits{100, 100, 100}, newClock())
	id, _ := l.Reserve("a", "lane", 5)
	if err := l.Settle(id, 6); err == nil {
		t.Fatal("want an error")
	}
	if got := l.Totals("a").Run; got != 6 {
		t.Fatalf("the real cost must count, got %d", got)
	}
	if err := l.Check(); !errors.Is(err, ErrDenied) {
		t.Fatal("the estimate is wrong, so nothing more may start")
	}
}

func TestAReservationNeedsARunAndAnAmount(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "l")
	if err := Create(path); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	l, err := Open(path, filepath.Join(dir, "stop"), Limits{Month: 10, Day: 10, Run: 10}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	for run, amount := range map[string]Micro{"": 1, "zero": 0, "negative": -1} {
		if _, err := l.Reserve(run, "a", amount); err == nil {
			t.Errorf("reserved %d for %q", amount, run)
		}
	}
	if _, err := l.Reserve("r", "a", 1); err != nil {
		t.Fatal(err)
	}
	now = now.Add(-50 * time.Second)
	if err := l.Check(); err != nil {
		t.Errorf("a small correction of the clock stops the work: %v", err)
	}
	now = now.Add(-20 * time.Second)
	if err := l.Check(); err == nil {
		t.Error("the clock may not go back by more than a minute")
	}
}
