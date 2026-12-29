package records

import (
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
)

// A full disk may pass. The half line goes, and the next record is written.
func TestAFullDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "book")
	b, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	signal.Ignore(syscall.SIGXFSZ)
	defer signal.Reset(syscall.SIGXFSZ)
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	run := cascade.Record{Task: "o/r#1", Type: "fix", Workflow: "single", Outcome: cascade.Started}
	if err := b.Add(run); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(path)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: uint64(before.Size()) + 9, Max: limit.Max}); err != nil {
		t.Fatal(err)
	}
	run.Outcome = cascade.Held
	full := b.Add(run)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(path); full == nil || after.Size() != before.Size() || len(b.Unfinished()) != 1 {
		t.Fatalf("%v, %d bytes became %d", full, before.Size(), after.Size())
	}
	if err := errors.Join(b.Add(run), b.Close()); err != nil {
		t.Fatal(err)
	}
	if b, err = Open(path); err != nil || len(b.Unfinished()) != 0 {
		t.Fatalf("%v", err)
	}
}

func TestResultsSurviveARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "book")
	b, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("a second engine opened the same book")
	}
	run := func(outcome cascade.Outcome, pull string) {
		t.Helper()
		for _, o := range []cascade.Outcome{cascade.Started, outcome} {
			r := cascade.Record{Type: "fix", Workflow: "single", Outcome: o}
			if o != cascade.Started {
				r.Task, r.Cost, r.Pull = pull+string(outcome), 5, pull
				r.Attempts = []cascade.Attempt{{Cost: 5}}
			} else if outcome == cascade.Started && pull != "" {
				return
			}
			if err := b.Add(r); err != nil {
				t.Fatal(err)
			}
			if outcome == cascade.Started {
				return // the engine died
			}
		}
	}
	run(cascade.Accepted, "o/r#1")
	run(cascade.Accepted, "o/r#2")
	run(cascade.Accepted, "o/r#3")
	run(cascade.Accepted, "o/r#4")
	run(cascade.Rejected, "")
	run(cascade.Held, "")
	run(cascade.Started, "")
	for pull, fate := range map[string]Fate{"o/r#1": Kept, "o/r#2": Repaired, "o/r#3": Closed} {
		if err := b.Judge(Verdict{Time: time.Unix(1, 0), Pull: pull, Fate: fate}); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []Verdict{
		{Time: time.Unix(2, 0), Pull: "o/r#1", Fate: Closed},
		{Time: time.Unix(1, 0), Pull: "o/r#1", Fate: Repaired},
		{Time: time.Unix(2, 0), Pull: "o/r#3", Fate: Repaired},
		{Time: time.Unix(1, 0), Fate: Kept},
		{Time: time.Unix(1, 0), Pull: "o/r#9", Fate: Kept},
		{Time: time.Unix(1, 0), Pull: "o/r#4", Fate: "fine"},
		{Pull: "o/r#4", Fate: Kept},
	} {
		if b.Judge(v) == nil {
			t.Fatalf("took %+v", v)
		}
	}
	want := []Result{{Type: "fix", Name: "single", Finished: 4, Accepted: 1, Paid: 20, Waiting: 1, Held: 1}}
	for _, cut := range []string{"", `{"run":{"ty`} { // the second time, a crash cut the last line off
		if got := b.Results(nil, 0); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(b.Waiting(), []Draft{{Pull: "o/r#1", Task: "o/r#1accepted", Kept: true}, {Pull: "o/r#4", Task: "o/r#4accepted"}}) {
			t.Fatalf("got %+v, waiting %v", got, b.Waiting())
		}
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(raw, cut...), 0o600); err != nil {
			t.Fatal(err)
		}
		if b, err = Open(path); err != nil {
			t.Fatal(err)
		}
	}
	run(cascade.Held, "") // the next line starts cleanly after the cut
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if b, err = Open(path); err != nil || b.Results(nil, 0)[0].Held != 2 {
		t.Fatalf("%v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if b.Add(cascade.Record{}) == nil {
			t.Fatal("wrote to a closed file")
		}
	}
	for _, bad := range []string{"{}\n", "nonsense\n", "\n"} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(path); err == nil {
			t.Fatalf("read %q", bad)
		}
	}
}

func TestTheLaterLookReplacesTheFirst(t *testing.T) {
	b, err := Open(filepath.Join(t.TempDir(), "book"))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []cascade.Record{{Task: "a", Outcome: cascade.Started}, {Task: "a", Outcome: cascade.Accepted, Pull: "p", Attempts: []cascade.Attempt{{Cost: 1}}},
		{Task: "b", Outcome: cascade.Started}, {Task: "a", Outcome: cascade.Started}, {Task: "b", Outcome: cascade.Lost, Cost: 3}} {
		if err := b.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	// Of many at once, one counts.
	took := make(chan bool)
	for i := range 20 {
		go func() {
			took <- b.Judge(Verdict{Time: time.Unix(1, 0), Pull: "p", Fate: []Fate{Kept, Closed}[i%2]}) == nil
		}()
	}
	n := 0
	for range 20 {
		if <-took {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d verdicts were taken", n)
	}
	if b.Results(nil, 0)[0].Accepted == 1 {
		if err := b.Judge(Verdict{Time: time.Unix(2, 0), Pull: "p", Fate: Repaired}); err != nil {
			t.Fatal(err)
		}
	}
	if r := b.Results(nil, 0)[0]; r.Accepted != 0 || r.Finished != 1 || r.Lost != 1 {
		t.Fatalf("%+v", r)
	}
	if open := b.Unfinished(); len(open) != 1 || open[0].Task != "a" {
		t.Fatalf("%+v", open)
	}
}

// Held and lost runs, other types and a second try of the same task are no turn.
func TestTheOptionWithTheFewestFinishedTasksIsNext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "book")
	b, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	option := func(name, effort string) cascade.Workflow {
		return cascade.Workflow{Name: name, Steps: []cascade.Step{{Lane: "l", Model: "m", Effort: effort}}}
	}
	options := []cascade.Workflow{option("a", "low"), option("b", "high")}
	for i, tc := range []struct {
		task, kind string
		option     cascade.Workflow
		outcome    cascade.Outcome
		next       string
	}{
		{"1", "fix", options[0], cascade.Held, "a"},
		{"1", "fix", options[0], cascade.Lost, "a"},
		{"1", "feat", options[0], cascade.Accepted, "a"},
		{"1", "fix", options[0], cascade.Rejected, "b"},
		{"1", "fix", options[0], cascade.Accepted, "b"},
		{"2", "fix", option("b", "max"), cascade.Accepted, "b"}, // what b was before
		{"2", "fix", option("old name", "high"), cascade.Accepted, "a"},
		{"3", "fix", options[1], cascade.Accepted, "a"},
		{"4", "fix", options[0], cascade.Accepted, "a"},
	} {
		if err := errors.Join(b.Add(cascade.Record{Task: tc.task, Type: tc.kind, Difficulty: cascade.Small, Workflow: tc.option.Name, Steps: tc.option.Steps, Outcome: tc.outcome}), b.Close()); err != nil {
			t.Fatal(err)
		}
		if b, err = Open(path); err != nil {
			t.Fatal(err)
		}
		if got := b.Next("fix", cascade.Small, options).Name; got != tc.next {
			t.Fatalf("after %d: %s is next, not %s", i, got, tc.next)
		}
	}
	// What was done with small tasks is no turn for large ones.
	if got := b.Next("fix", cascade.Large, options).Name; got != "a" {
		t.Fatalf("%s is next for a large task", got)
	}
}

func TestAPlanIsBehindOnlyByAFreshFigure(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	half := now.Add(84 * time.Hour) // half of the week is over
	for name, tc := range map[string]struct {
		ago   time.Duration
		weeks []*cascade.Week // of attempts, the latest last
		want  bool
	}{
		"behind":            {time.Hour, []*cascade.Week{{Used: 49, Resets: half}}, true},
		"ahead":             {time.Hour, []*cascade.Week{{Used: 50, Resets: half}}, false},
		"the latest counts": {time.Hour, []*cascade.Week{{Used: 10, Resets: half}, {Used: 60, Resets: half}, nil}, false},
		"too old":           {4 * time.Hour, []*cascade.Week{{Used: 10, Resets: half}}, false},
		"clock moved back":  {-time.Minute, []*cascade.Week{{Used: 10, Resets: half}}, false},
		"a new week began":  {time.Hour, []*cascade.Week{{Used: 10, Resets: now.Add(-time.Minute)}}, false},
		"no such week":      {time.Hour, []*cascade.Week{{Used: 10, Resets: now.Add(200 * time.Hour)}}, false},
		"nobody said it":    {time.Hour, []*cascade.Week{nil}, false},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := Open(filepath.Join(t.TempDir(), "book"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = b.Close() }()
			// The run began long before its figure was seen.
			run := cascade.Record{Time: now.Add(-100 * time.Hour), Task: "1", Type: "fix", Outcome: cascade.Held}
			for _, week := range tc.weeks {
				if week != nil {
					week.Seen = now.Add(-tc.ago)
				}
				run.Attempts = append(run.Attempts, cascade.Attempt{Step: cascade.Step{Lane: "l"}, Tokens: &cascade.Tokens{Week: week}})
			}
			if err := b.Add(run); err != nil {
				t.Fatal(err)
			}
			if b.Behind("l", now) != tc.want || b.Behind("another", now) {
				t.Fatal("wrong")
			}
		})
	}
}
