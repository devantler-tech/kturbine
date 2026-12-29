package budget

import (
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestLedgerClockAtMidnight(t *testing.T) {
	midnight := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, fault := range []string{"back during settlement", "back during admission", "restart with an open call"} {
		t.Run(fault, func(t *testing.T) {
			dir, c := t.TempDir(), &clock{midnight}
			limits := Limits{1, 1, 1}
			l := open(t, dir, limits, c)
			if fault == "restart with an open call" {
				c.t = midnight.Add(-time.Second)
			}
			id, err := l.Reserve("a", "sample", 1)
			if err != nil {
				t.Fatal(err)
			}
			if fault == "back during settlement" {
				c.t = midnight.Add(-time.Second)
			}
			if fault != "restart with an open call" {
				if err := l.Settle(id, 1); err != nil {
					t.Fatal(err)
				}
			}
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			if fault == "restart with an open call" {
				c.t = midnight
			}
			l = open(t, dir, limits, c)
			if c.t.Before(midnight) && !errors.Is(l.Check(), ErrDenied) {
				t.Error("allowed work after a rollback across midnight")
			}
			c.t = midnight
			if got := l.Totals("a"); got != (Totals{1, 1, 1}) {
				t.Error("charge escaped today's limit")
			}
			if fault == "back during admission" {
				l.now = func() time.Time {
					now := c.t
					c.t = midnight.Add(-time.Hour)
					return now
				}
			}
			if _, err := l.Reserve("b", "sample", 1); !errors.Is(err, ErrDenied) {
				t.Errorf("reused the allowance: %v", err)
			}
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			c.t = midnight.Add(24 * time.Hour)
			if got := open(t, dir, limits, c).Totals("a"); got != (Totals{1, 0, 1}) {
				t.Error("the next restart moved the charge again")
			}
		})
	}
}

func TestRunUsesStartDayEvenIfRecordingEndsLater(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runs")
	if err := Create(path); err != nil {
		t.Fatal(err)
	}
	midnight := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	now := func() time.Time {
		// Once the first entry exists, pretend writing it took us across midnight.
		if info, err := os.Stat(path); err != nil || info.Size() == 0 {
			return midnight.Add(-time.Second)
		}
		return midnight
	}
	r, err := OpenRuns(path, filepath.Join(dir, "stop"), 1, 1, now)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	if _, err := r.OpenRun("sample", "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.OpenRun("sample", "b"); err != nil {
		t.Error("a run from the previous day used today’s turn")
	}
}

func TestRestartAfterBlockedLedger(t *testing.T) {
	for _, fault := range []string{"short reserve", "short settlement", "read only"} {
		t.Run(fault, func(t *testing.T) {
			dir, c := t.TempDir(), newClock()
			limits := Limits{4, 4, 4}
			l := open(t, dir, limits, c)
			id, err := l.Reserve("old", "sample", 2)
			if err != nil {
				t.Fatal(err)
			}
			if fault == "read only" {
				path := l.file.Name()
				if err := l.Close(); err != nil {
					t.Fatal(err)
				}
				// Read-only even under a privileged test runner.
				l.file, err = os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				err = l.Settle(id, 1)
			} else {
				before, errStat := l.file.Stat()
				if errStat != nil {
					t.Fatal(errStat)
				}
				// Force a real short write on this append.
				signal.Ignore(syscall.SIGXFSZ)
				defer signal.Reset(syscall.SIGXFSZ)
				var limit syscall.Rlimit
				if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
					t.Fatal(err)
				}
				if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: uint64(before.Size()) + 7, Max: limit.Max}); err != nil {
					t.Fatal(err)
				}
				if fault == "short reserve" {
					_, err = l.Reserve("new", "sample", 2)
				} else {
					err = l.Settle(id, 1)
				}
				if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
					t.Fatal(err)
				}
			}
			if err == nil || !errors.Is(l.Check(), ErrDenied) {
				t.Fatal("ledger remained open for calls")
			}
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			l = open(t, dir, limits, c)
			if l.Totals("old").Run != 2 || l.Totals("new").Run != 0 {
				t.Fatal("lost the reserve or charged another call")
			}
			if _, err := l.Reserve("new", "sample", 2); err != nil {
				t.Fatal(err)
			}
		})
	}
}
