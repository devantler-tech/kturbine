package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/budget"
	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

func TestCrashBeforeDraftRecord(t *testing.T) {
	b := newBench(t)
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	old := again
	again = time.Millisecond
	defer func() { again = old }()
	b.deaf = 3
	_, _ = b.start(t, "-task", b.file(t, "task", good), "-draft")
	if len(b.writes) == 0 {
		t.Fatal("did not reach publication")
	}
	// Cut after the last complete line before the final record. The remote
	// service will report a published draft during recovery.
	path := b.path("state/records")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cut := bytes.LastIndexByte(bytes.TrimSuffix(raw, []byte("\n")), '\n') + 1
	if cut == 0 {
		t.Fatal("missing start")
	}
	if err := os.Truncate(path, int64(cut)); err != nil {
		t.Fatal(err)
	}
	ledger, err := budget.Open(b.path("state/money"), b.path("stop"), budget.Limits{}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	for range 2 {
		book, err := records.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		engine := cascade.Engine{Ledger: ledger, Save: book.Add, Settle: func(context.Context, cascade.Task, string) (string, error) { return "o/r#9", nil }, Discard: func(string) error { return nil }}
		if err := engine.Recover(t.Context(), book.Unfinished(), map[string][]string{"o/r#7": {"w"}}); err != nil {
			t.Fatal(err)
		}
		if len(book.Waiting()) != 1 || len(book.Unfinished()) != 0 {
			t.Fatal("the draft must be recorded once")
		}
		if err := book.Close(); err != nil {
			t.Fatal(err)
		}
	}
	lines := strings.Split(b.read("state/records"), " {")
	last := lines[len(lines)-1]
	if !strings.Contains(last, `"tokens":{"input":1`) || !strings.Contains(last, `"pull":"o/r#9"`) || strings.Count(last, `"outcome":"accepted"`) != 2 {
		t.Fatalf("missing attempt in recovered run: %s", last)
	}
}
