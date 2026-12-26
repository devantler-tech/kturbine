package budget

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestASubscriptionLaneHasSoManyRunsADay(t *testing.T) {
	dir := t.TempDir()
	path, stop := filepath.Join(dir, "l"), filepath.Join(dir, "stop")
	if err := Create(path); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 1, 4, 23, 0, 0, 0, time.UTC)
	open := func() *Runs {
		runs, err := OpenRuns(path, stop, 3, 2, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		return runs
	}
	runs := open()
	start := func(task, want string) {
		t.Helper()
		done, err := runs.OpenRun("a", task)
		if (err == nil) != (want == "") || err != nil && (!errors.Is(err, ErrDenied) || !strings.Contains(err.Error(), want)) {
			t.Fatalf("got %v, want %q", err, want)
		}
		if err == nil && done() != nil {
			t.Fatal("a lane without a meter has nothing to report")
		}
	}
	start("x", "")
	start("x", "")
	start("x", "2 of 2 for this task")
	if err := runs.Close(); err != nil { // a restart forgets nothing
		t.Fatal(err)
	}
	runs = open()
	defer func() { _ = runs.Close() }()
	start("y", "")
	start("z", "3 of 3 runs today")
	now = now.Add(2 * time.Hour) // the next day
	start("z", "")
	start("x", "2 of 2 for this task")
	start("z", "")
	start("v", "")
	start("u", "3 of 3 runs today")
	now = now.Add(24 * time.Hour) // one process works for many days
	start("u", "")
	if err := os.WriteFile(stop, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	start("w", "stop switch is on")
}
