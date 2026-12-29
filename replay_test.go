package main

import (
	"os"
	"strings"
	"testing"
)

func TestRedeliveredTaskUsesRecordedDraft(t *testing.T) {
	for _, verdict := range []string{"", "kept", "closed", "repaired"} {
		t.Run("after-"+verdict, func(t *testing.T) {
			b := newBench(t)
			if _, err := b.start(t, "-create"); err != nil {
				t.Fatal(err)
			}
			task := b.file(t, "task", good)
			prior := `{"run":{"task":"o/r#7","type":"fix","outcome":"accepted","pull":"o/r#9"}}` + "\n"
			if verdict != "" {
				prior += `{"verdict":{"pull":"o/r#9","fate":"` + verdict + `"}}` + "\n"
			}
			b.file(t, "state/records", prior)
			if verdict == "closed" || verdict == "repaired" {
				if _, err := b.start(t, "-task", task); err != nil || b.asked != 1 {
					t.Fatalf("explicit new work after review: %v, %d starts", err, b.asked)
				}
				return
			}
			for range 2 {
				out, err := b.start(t, "-task", task, "-draft")
				if err == nil || !strings.Contains(err.Error(), "o/r#9") || b.asked != 0 || b.read("claimed") != "" || len(b.writes) != 0 {
					t.Fatalf("retried a recorded task: %d sessions, %d writes, %v %s", b.asked, len(b.writes), err, out)
				}
			}
			if raw, err := os.ReadFile(b.path("state/records")); err != nil || string(raw) != prior {
				t.Fatalf("records changed: %v", err)
			}
		})
	}
}
