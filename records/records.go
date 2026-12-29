// Package records keeps what every run did and what became of its draft. Later
// proposals for models and workflows are made from it.
package records

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
)

// Fate is what became of a draft. The baseline counts the same way.
type Fate string

// What can become of a draft.
const (
	Kept     Fate = "kept"     // merged, and not repaired so far; judged after 7 days
	Repaired Fate = "repaired" // merged, and repaired or reverted later
	Closed   Fate = "closed"   // never merged
)

// Verdict says what became of a draft. A draft that was kept after 7 days gets a second
// and last verdict after 30: kept or repaired. Nothing else changes.
type Verdict struct {
	Time        time.Time `json:"time"`
	Pull        string    `json:"pull"`
	Fate        Fate      `json:"fate"`
	RuleVersion int       `json:"ruleVersion,omitempty"`
}

// Progress is a separate line on purpose. Earlier readers reject it
// before truncating a torn tail. A second start would replay the task.
type line struct {
	Progress *cascade.Record `json:"progress,omitempty"`
	Run      *cascade.Record `json:"run,omitempty"`
	Verdict  *Verdict        `json:"verdict,omitempty"`
}

// Book is a file that is only ever added to. One engine writes it.
type Book struct {
	mu     sync.Mutex
	file   *os.File
	lines  []line
	broken error
}

// Open reads the book, or starts one. A line that a crash cut off is dropped: the
// run it belongs to still has its start.
func Open(path string) (*Book, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	b := &Book{file: file}
	if err := b.load(); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return b, nil
}

func (b *Book) load() error {
	if err := syscall.Flock(int(b.file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("another engine writes these records: %w", err)
	}
	raw, err := io.ReadAll(b.file)
	if err != nil {
		return err
	}
	whole, err := b.parse(raw)
	if err != nil {
		return err
	}
	return b.file.Truncate(int64(whole))
}

// Read returns the book as it is on disk, also while an engine writes it. It takes no
// new lines.
func Read(path string) (*Book, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b := &Book{broken: errors.New("the records were only read")}
	_, err = b.parse(raw)
	return b, err
}

// parse adds the whole lines and returns their length.
func (b *Book) parse(raw []byte) (int, error) {
	whole := bytes.LastIndexByte(raw, '\n') + 1
	for n, text := range bytes.Split(bytes.TrimSuffix(raw[:whole], []byte("\n")), []byte("\n")) {
		if whole == 0 {
			break
		}
		var l line
		err := json.Unmarshal(text, &l)
		valid := (l.Run == nil) != (l.Verdict == nil)
		if p := l.Progress; p != nil {
			valid = l.Run == nil && l.Verdict == nil && p.Outcome == cascade.Started && len(p.Attempts) > 0
		}
		if err != nil || !valid {
			return 0, fmt.Errorf("record %d cannot be read: %w", n+1, errors.Join(err, errors.New("it needs a run, a checkpoint or a verdict")))
		}
		b.lines = append(b.lines, l)
	}
	return whole, nil
}

// Close ends the writing.
func (b *Book) Close() error { return b.file.Close() }

// Add saves a run. It returns only when the record is on disk.
func (b *Book) Add(run cascade.Record) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.write(line{Run: &run})
}

// Checkpoint saves evidence for an unfinished run. It is neither another
// attempt nor a terminal record and never contributes to a report on its own.
func (b *Book) Checkpoint(run cascade.Record) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.write(line{Progress: &run})
}

// Judge saves what became of a draft that a run opened.
func (b *Book) Judge(v Verdict) error {
	if !slices.Contains([]Fate{Kept, Repaired, Closed}, v.Fate) || v.Time.IsZero() {
		return errors.New("a verdict needs a time and a known fate")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	known, looks := false, 0
	var last *Verdict
	for _, l := range b.lines {
		known = known || l.Run != nil && v.Pull != "" && l.Run.Pull == v.Pull
		if l.Verdict != nil && l.Verdict.Pull == v.Pull {
			last = l.Verdict
			looks++
		}
	}
	if !known || looks > 1 || last != nil && (last.Fate != Kept || v.Fate == Closed || !v.Time.After(last.Time)) {
		return fmt.Errorf("%q is no draft that waits for this verdict", v.Pull)
	}
	return b.write(line{Verdict: &v})
}

// Next returns the option whose turn it is for a type of task and a difficulty: the one with the
// fewest finished tasks of both, and of those the first. A held or lost run finished nothing.
// An option is its steps, so a new model or level starts from nothing under any name.
func (b *Book) Next(kind string, difficulty cascade.Difficulty, options []cascade.Workflow) cascade.Workflow {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.MinFunc(options, func(x, y cascade.Workflow) int {
		return cmp.Compare(b.finished(kind, difficulty, x.Steps), b.finished(kind, difficulty, y.Steps))
	})
}

// finished needs the lock. Trying a task again does not make it two.
func (b *Book) finished(kind string, difficulty cascade.Difficulty, steps []cascade.Step) int {
	tasks := map[string]bool{}
	for _, l := range b.lines {
		if r := l.Run; r != nil && r.Repeat == "" && r.Type == kind && r.Difficulty == difficulty && slices.Equal(r.Steps, steps) && (r.Outcome == cascade.Accepted || r.Outcome == cascade.Rejected) {
			tasks[r.Task] = true
		}
	}
	return len(tasks)
}

// Repeats lists the runs of repeated tasks that have ended.
func (b *Book) Repeats() []cascade.Record {
	b.mu.Lock()
	defer b.mu.Unlock()
	var runs []cascade.Record
	for _, l := range b.lines {
		if l.Run != nil && l.Run.Repeat != "" && l.Run.Outcome != cascade.Started {
			runs = append(runs, *l.Run)
		}
	}
	return runs
}

// Unfinished lists the runs that have a start and no end. Before the first run,
// these are the ones an earlier process lost.
func (b *Book) Unfinished() []cascade.Record {
	b.mu.Lock()
	defer b.mu.Unlock()
	var runs []cascade.Record
	for _, l := range b.lines {
		if p := l.Progress; p != nil {
			for i, r := range runs {
				if r.Task == p.Task && r.Time.Equal(p.Time) && r.Repeat == p.Repeat {
					runs[i].Attempts = p.Attempts
					break
				}
			}
		}
		if l.Run == nil {
			continue
		}
		if l.Run.Outcome == cascade.Started {
			runs = append(runs, *l.Run)
		} else if i := slices.IndexFunc(runs, func(r cascade.Record) bool { return r.Task == l.Run.Task }); i >= 0 {
			runs = slices.Delete(runs, i, i+1)
		}
	}
	return runs
}

// write needs the lock.
func (b *Book) write(l line) error {
	if b.broken != nil {
		return b.broken
	}
	raw, err := json.Marshal(l)
	if err != nil {
		return err
	}
	before, err := b.file.Stat()
	if err != nil {
		return err
	}
	if _, err = b.file.Write(append(raw, '\n')); err == nil {
		err = b.file.Sync()
	}
	if err != nil {
		// Half a line may be in the file. Nothing may follow it until it is gone.
		if errors.Join(b.file.Truncate(before.Size()), b.file.Sync()) == nil {
			return fmt.Errorf("the record could not be written: %w", err)
		}
		b.broken = fmt.Errorf("the records cannot be written: %w", err)
		return b.broken
	}
	b.lines = append(b.lines, l)
	return nil
}

// Draft is a draft that still waits for a verdict.
type Draft struct {
	Pull, Task string
	Kept       bool // it was kept at the first look, and waits for the second
}

// Waiting lists the drafts whose last look is still to come, oldest first.
func (b *Book) Waiting() []Draft {
	b.mu.Lock()
	defer b.mu.Unlock()
	var waiting []Draft
	for _, l := range b.lines {
		if l.Run != nil && l.Run.Pull != "" {
			waiting = append(waiting, Draft{Pull: l.Run.Pull, Task: l.Run.Task})
		}
		if v := l.Verdict; v != nil {
			i := slices.IndexFunc(waiting, func(d Draft) bool { return d.Pull == v.Pull })
			if i < 0 {
				continue
			}
			if v.Fate == Kept && !waiting[i].Kept {
				waiting[i].Kept = true
			} else {
				waiting = slices.Delete(waiting, i, i+1)
			}
		}
	}
	return waiting
}

// Failed counts the finished runs of a task that no option solved.
func (b *Book) Failed(task string) (times int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, l := range b.lines {
		if r := l.Run; r != nil && r.Repeat == "" && r.Task == task && r.Outcome == cascade.Rejected {
			times++
		}
	}
	return times
}

// fresh is how long a figure of a plan's week is used. Other work on the plan goes on meanwhile.
const fresh = 3 * time.Hour

// Behind says whether the latest figure of a lane's plan is fresh and behind an even pace.
func (b *Book) Behind(lane string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, l := range slices.Backward(b.lines) {
		if l.Run == nil {
			continue
		}
		for _, a := range slices.Backward(l.Run.Attempts) {
			if a.Step.Lane == lane && a.Tokens != nil && a.Tokens.Week != nil {
				w := a.Tokens.Week
				age := now.Sub(w.Seen)
				return age >= 0 && age <= fresh && w.Resets.After(now) && w.Behind()
			}
		}
	}
	return false
}
