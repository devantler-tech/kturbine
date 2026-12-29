package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/budget"
	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

// Run this against the executable from just before the checkpoint change.
// The old writer must reject an unknown *complete* line before tail repair.
func TestCheckpointDowngrade(t *testing.T) {
	old := os.Getenv("KTURBINE_PREVIOUS")
	if old == "" {
		t.Skip("set KTURBINE_PREVIOUS to the previous executable")
	}
	b := newBench(t)
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	start := cascade.Record{Task: "o/r#7", Outcome: cascade.Started, Time: time.Unix(1, 0).UTC()}
	ledger, err := budget.Open(b.path("state/money"), b.path("stop"), budget.Limits{Run: 2, Day: 2, Month: 2}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	id, err := ledger.Reserve(start.Task, "plan", 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(ledger.Settle(id, 1), ledger.Close()); err != nil {
		t.Fatal(err)
	}
	runs, err := budget.OpenRuns(b.path("state/runs-plan"), b.path("stop"), 5, 2, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	end, err := runs.OpenRun("plan", start.Task)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(end(), runs.Close()); err != nil {
		t.Fatal(err)
	}
	file := b.path("state/records")
	book, err := records.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := book.Add(start); err != nil {
		t.Fatal(err)
	}
	start.Attempts = []cascade.Attempt{{Cost: 1, Outcome: cascade.Held}}
	if err := errors.Join(book.Checkpoint(start), book.Close()); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		raw, err := os.ReadFile(b.path("state/" + name))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	original := read("records")
	for _, tail := range []string{"", `{"run":`} {
		b.file(t, "state/records", string(original)+tail)
		files := map[string][]byte{"records": read("records"), "money": read("money"), "runs-plan": read("runs-plan")}
		for _, extra := range [][]string{{"-report"}, nil} {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			out, err := exec.CommandContext(ctx, old, append([]string{"-config", b.path("config")}, extra...)...).CombinedOutput()
			cancel()
			if err == nil || !strings.Contains(string(out), "record 2 cannot be read") {
				t.Fatalf("expected refusal, got %v %s", err, out)
			}
			for name, raw := range files {
				if !bytes.Equal(raw, read(name)) {
					t.Fatalf("downgrade changed %s", name)
				}
			}
			t.Logf("torn tail %t, %v: %s all three files unchanged", tail != "", extra, out)
		}
		book, err := records.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		unfinished := book.Unfinished()
		if err := book.Close(); err != nil || len(unfinished) != 1 || len(unfinished[0].Attempts) != 1 || !bytes.Equal(original, read("records")) {
			t.Fatalf("could not resume: %v, %v", unfinished, err)
		}
	}
}
