package budget

import (
	"fmt"
	"time"
)

// Runs limits a subscription lane, whose calls have no price of their own: so
// many runs a day, and so many for one task. It is a ledger that counts runs in
// place of money, with the same stop switch and the same rule that doubt counts.
type Runs struct {
	ledger       *Ledger
	day, forTask int64
}

// OpenRuns opens the lane's own ledger, made with Create.
func OpenRuns(path, stopFile string, day, forTask int64, now func() time.Time) (*Runs, error) {
	// Unlike a paid call, a run counts on its start day even after a crash.
	ledger, err := openLedger(path, stopFile, Limits{Month: Micro(day * 31), Day: Micro(day), Run: Micro(forTask)}, now)
	if err != nil {
		return nil, err
	}
	return &Runs{ledger, day, forTask}, nil
}

// OpenRun counts a run on the day it starts, whatever becomes of it. What it
// returns only has the shape a lane's agent is opened with.
func (r *Runs) OpenRun(lane, task string) (func() error, error) {
	if err := r.ledger.Check(); err != nil {
		return nil, err
	}
	id, err := r.ledger.Reserve(task, lane, 1)
	if err != nil {
		used := r.ledger.Totals(task)
		if int64(used.Day) < r.day && int64(used.Run) < r.forTask {
			return nil, err // it could not be written down
		}
		return nil, fmt.Errorf("%w: lane %s has done %d of %d runs today, %d of %d for this task",
			ErrDenied, lane, used.Day, r.day, used.Run, r.forTask)
	}
	// Settled at once, because an open entry counts for every day.
	if err := r.ledger.settle(id, 1, true); err != nil {
		return nil, err
	}
	return func() error { return nil }, nil
}

// Close closes the ledger file.
func (r *Runs) Close() error { return r.ledger.Close() }
