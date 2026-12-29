package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func TestCreateLeavesNoPartialState(t *testing.T) {
	b := newBench(t)
	lanes := b.config["lanes"].(map[string]any)
	long := strings.Repeat("x", 255)
	lanes[long] = lanes["plan"] // the ledger file name would exceed the filesystem limit
	if _, err := b.start(t, "-create"); err == nil {
		t.Fatal("expected a failed lane setup")
	}
	if _, err := os.Stat(b.path("state")); !errors.Is(err, os.ErrNotExist) {
		t.Error("incomplete state became visible")
	}
	delete(lanes, long)
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal("cannot retry with the corrected settings:", err)
	}
}

func TestNewStateExplainsTheMissingFirstRun(t *testing.T) {
	b := newBench(t)
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.start(t, "-report"); err == nil || !strings.Contains(err.Error(), "Check the state directory") {
		t.Errorf("expected a next step when there are no records: %v", err)
	}
	if _, err := b.start(t, "-create"); err == nil || !strings.Contains(err.Error(), "without -create") {
		t.Errorf("missing next step for existing state: %v", err)
	}
}

func TestCancelledSetupIsRetryable(t *testing.T) {
	b := newBench(t)
	data, err := json.Marshal(b.config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	args := []string{"-config", b.file(t, "settings.json", string(data)), "-create"}
	if err := command(ctx, args, io.Discard, nil); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "Retry -create") {
		t.Fatalf("cancelled setup returned %v", err)
	}
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
}

func TestCreatePreservesExistingDirectory(t *testing.T) {
	b := newBench(t)
	if err := os.Mkdir(b.path("state"), 0o700); err != nil {
		t.Fatal(err)
	}
	b.file(t, "state/money", "keep")
	if _, err := b.start(t, "-create"); err == nil || b.read("state/money") != "keep" {
		t.Errorf("setup replaced existing state: %v", err)
	}
}

func TestCreateAfterStoppedSetup(t *testing.T) {
	b := newBench(t)
	const stage = ".state.kturbine-setup"
	if err := os.MkdirAll(b.path(stage+"/claims"), 0o700); err != nil {
		t.Fatal(err)
	}
	b.file(t, stage+"/money", "")
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b.path(stage)); !errors.Is(err, os.ErrNotExist) {
		t.Error("setup left the abandoned files behind")
	}
}

func TestCreateWillNotDiscardDataInTheWay(t *testing.T) {
	b := newBench(t)
	const stage = ".state.kturbine-setup"
	if err := os.Mkdir(b.path(stage), 0o700); err != nil {
		t.Fatal(err)
	}
	b.file(t, stage+"/money", "keep")
	if _, err := b.start(t, "-create"); err == nil || b.read(stage+"/money") != "keep" {
		t.Error("setup should stop and preserve unexpected data")
	}
}

func TestAddingExistingLanePreservesItsCounts(t *testing.T) {
	b := newBench(t)
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	b.file(t, "state/runs-plan", "keep")
	if _, err := b.start(t, "-add-lane", "plan"); err == nil || !strings.Contains(err.Error(), "without -add-lane") {
		t.Errorf("expected a next step for a lane already being counted: %v", err)
	}
	if b.read("state/runs-plan") != "keep" {
		t.Error("lost the lane's history")
	}
}
