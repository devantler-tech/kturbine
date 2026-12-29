package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The verdicts go into the records once, and one draft that cannot be read stops no other.
func TestWhatBecameOfTheDrafts(t *testing.T) {
	b := newBench(t)
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	const event = `"timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}`
	asked := 0
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		asked++
		if strings.Contains(string(raw), "mutation") {
			t.Errorf("it wrote: %s", raw)
		}
		pull := `{"state":"OPEN","mergedAt":null,"closedAt":null,` + event + `}`
		switch {
		case strings.Contains(string(raw), `"pull":10`):
			_, _ = io.WriteString(w, `{"errors":[{"message":"not now"}]}`)
			return
		case strings.Contains(string(raw), `"pull":12`):
			pull = `{"state":"MERGED","mergedAt":"2026-01-01T00:00:00Z","closedAt":"2026-01-01T00:00:00Z",` + event + `}`
		}
		_, _ = io.WriteString(w, `{"data":{"repository":{"nameWithOwner":"o/r","pullRequest":`+pull+`,"issue":{`+event+`}}}}`)
	}))
	defer hub.Close()
	b.config["github"].(map[string]any)["api"] = hub.URL
	lines := ""
	for _, n := range []string{"0", "1", "2"} {
		lines += `{"run":{"task":"o/r#` + n + `7","outcome":"accepted","pull":"o/r#1` + n + `"}}` + "\n"
	}
	lines = strings.ReplaceAll(lines, "#07", "#7")
	recordsPath := b.file(t, "state/records", lines)

	preview, err := b.start(t, "-judge-preview")
	const expectedError = "o/r#10: GitHub: not now"
	if preview != "o/r#12 rule 1 kept, rule 2 kept\n" || err == nil || !strings.Contains(err.Error(), expectedError) {
		t.Fatalf("preview: %q, %v", preview, err)
	}
	if got, err := os.ReadFile(recordsPath); err != nil || string(got) != lines || asked != 3 {
		t.Fatalf("preview must only read: asked %d times, records %q", asked, got)
	}
	asked = 0

	for round, want := range []string{"o/r#12 kept\n", "o/r#12 kept\n", ""} { // after 7 days, after 30, and no more
		out, err := b.start(t, "-judge")
		if out != want || err == nil || !strings.Contains(err.Error(), "o/r#10: GitHub: not now") || strings.Contains(err.Error(), "#11") {
			t.Fatalf("round %d: %q, %v", round, out, err)
		}
	}
	if got := b.read("state/records"); strings.Count(got, "verdict") != 2 || asked != 3+3+2 {
		t.Fatalf("asked %d times: %s", asked, got)
	}
	if _, err := b.start(t, "-judge", "-task", b.file(t, "task", good)); err == nil || b.asked != 0 {
		t.Fatalf("it took a task: %v", err)
	}
}

func TestJudgeSampleReadsOnly(t *testing.T) {
	t.Parallel()

	var ledger strings.Builder
	for number := 1; number <= 30; number++ {
		fate := "kept"
		if number > 15 {
			fate = "closed"
		}
		fmt.Fprintf(&ledger, "{\"run\":{\"task\":\"o/r#%d\",\"outcome\":\"accepted\",\"pull\":\"o/r#%d\"}}\n", number+100, number)
		fmt.Fprintf(&ledger, "{\"verdict\":{\"time\":\"2026-01-08T00:00:00Z\",\"pull\":\"o/r#%d\",\"fate\":%q}}\n", number, fate)
	}
	path := filepath.Join(t.TempDir(), "records")
	if err := os.WriteFile(path, []byte(ledger.String()), 0o400); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := command(t.Context(), []string{"judge-sample", "-records", path, "-batch", "1"}, &out, nil); err != nil {
		t.Fatal(err)
	}
	var pulls []string
	if err := json.Unmarshal(out.Bytes(), &pulls); err != nil || len(pulls) != 20 {
		t.Fatalf("want 20 pull references, got %q (%v)", out.Bytes(), err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != ledger.String() {
		t.Fatalf("the records changed: %v", err)
	}
	out.Reset()
	if err := command(t.Context(), []string{"judge-sample", "-records", path, "-batch", "2"}, &out, nil); err == nil || out.Len() != 0 {
		t.Fatalf("an incomplete batch printed %q with error %v", out.Bytes(), err)
	}
}
