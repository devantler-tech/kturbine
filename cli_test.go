package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func TestDiscoverCommands(t *testing.T) {
	for _, name := range []string{"", "chat-value", "judge-sample", "market-import", "market-changes", "market-candidates", "market-update"} {
		t.Run("help "+name, func(t *testing.T) {
			var out bytes.Buffer
			args := strings.Fields(name + " -h")
			if err := command(t.Context(), args, &out, nil); err != nil {
				t.Fatal(err)
			}
			want := "kturbine " + name
			if name == "" {
				want = "market-changes"
			}
			if !strings.Contains(out.String(), want) {
				t.Errorf("missing %q in help", want)
			}
		})
	}
	for _, args := range [][]string{nil, {"-unknown"}, {"unknown"}, {"-config"}, {"-config", ""}} {
		if err := command(t.Context(), args, io.Discard, nil); err == nil || !strings.Contains(err.Error(), "kturbine -h") {
			t.Errorf("%q needs the help command, got %v", args, err)
		}
	}
}

func TestRejectConflictingActionsBeforeCreatingState(t *testing.T) {
	for _, args := range [][]string{
		{"-create", "-task", "issue.json"}, {"-create", "-report"}, {"-create", "-judge"},
		{"-create", "-add-lane", "plan"}, {"-create", "-repeat", "list.json"}, {"-draft"},
		{"-add-lane", "plan", "-task", "issue.json"}, {"-task", ""}, {"-add-lane", ""}, {"-repeat", ""},
	} {
		b := newBench(t)
		if _, err := b.start(t, args...); err == nil || !strings.Contains(err.Error(), args[0]) {
			t.Errorf("expected a message about %s for %q, got %v", args[0], args, err)
		}
		if _, err := os.Stat(b.path("state")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("invalid flags %q created state", args)
		}
	}
}
