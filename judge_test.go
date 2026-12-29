package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/records"
	"github.com/devantler-tech/kturbine/work"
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

func TestJudgeWaitsForCompleteHistory(t *testing.T) {
	b := newBench(t)
	const page = `{"pageInfo":{"hasPreviousPage":false},"nodes":[]}`
	const repair = `{"pageInfo":{"hasPreviousPage":false},"nodes":[{"source":{"title":"fix: x","mergedAt":"2026-01-02T00:00:00Z","repository":{"nameWithOwner":"o/r"}}}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		history, event := page, repair
		switch r.Header.Get("Authorization") {
		case "Bearer expired":
			w.WriteHeader(http.StatusUnauthorized)
			return
		case "Bearer partial":
			history, event = "null", page
		case "Bearer missing":
			history, event = repair, `{"nodes":[]}`
		}
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"nameWithOwner":"o/r","pullRequest":{"state":"MERGED","mergedAt":"2026-01-01T00:00:00Z","timelineItems":%s},"issue":{"timelineItems":%s}}}}`, history, event)
	}))
	defer server.Close()
	b.config["github"].(map[string]any)["api"] = server.URL
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	const before = `{"run":{"task":"o/r#7","outcome":"accepted","pull":"o/r#9"}}`
	b.file(t, "state/records", before+"\n")
	for _, token := range []string{"partial", "missing", "expired"} {
		b.file(t, "token", token)
		for _, cmd := range []string{"-judge-preview", "-judge"} {
			out, err := b.start(t, cmd)
			if out != "" || err == nil || b.read("state/records") != before || token == "expired" && !strings.Contains(err.Error(), "token") {
				t.Fatalf("%s on %s: output %q, err %v, records %q", cmd, token, out, err, b.read("state/records"))
			}
		}
	}
	b.file(t, "token", "renewed")
	for _, want := range []string{"o/r#9 repaired\n", ""} {
		if out, err := b.start(t, "-judge"); out != want || err != nil {
			t.Fatalf("got %q with error %v", out, err)
		}
	}
}

// Both the look after a timed-out mutation and the first recovery pass
// can see the branch before the pull request becomes visible.
func TestDraftAppearsOnALaterRecoveryPass(t *testing.T) {
	b := newBench(t)
	old := again
	again = time.Millisecond
	defer func() { again = old }()
	var writes []string
	var reads int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		q := string(raw)
		answer := ""
		switch {
		case strings.Contains(q, "timelineItems"):
			answer = `{"repository":{"id":"R","nameWithOwner":"o/r","defaultBranchRef":{"name":"main"},"isPrivate":false,"isArchived":false,
                "issue":{"state":"OPEN","timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}},"refs":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}`
		case strings.Contains(q, "pullRequests(headRefName"):
			reads++
			node := ""
			if reads >= 3 {
				node = `{"number":9,"state":"OPEN","isDraft":true,"isCrossRepository":false,"headRefOid":"c1"}`
			}
			answer = `{"repository":{"ref":{"id":"R","target":{"oid":"c1"}},"pullRequests":{"pageInfo":{"hasPreviousPage":false},"nodes":[` + node + `]}}}`
		case strings.Contains(q, "createRef("):
			writes = append(writes, "branch")
			answer = `{"createRef":{"ref":{"id":"R"}}}`
		case strings.Contains(q, "createCommitOnBranch("):
			writes = append(writes, "commit")
			dirs, _ := filepath.Glob(b.path("state/work/work-*"))
			if len(dirs) != 1 {
				t.Errorf("workspaces %v", dirs)
				return
			}
			change, err := work.Load(dirs[0])
			if err != nil {
				t.Error(err)
				return
			}
			answer = fmt.Sprintf(`{"createCommitOnBranch":{"commit":{"oid":"c1","tree":{"oid":%q},"signature":{"isValid":true}}}}`, change.Tree)
		case strings.Contains(q, "createPullRequest("):
			writes = append(writes, "draft")
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		case strings.Contains(q, "deleteRef("):
			writes = append(writes, "delete")
			answer = `{"deleteRef":{}}`
		default:
			t.Errorf("unexpected query %s", q)
			return
		}
		_, _ = fmt.Fprintf(w, `{"data":%s}`, answer)
	}))
	defer server.Close()
	b.config["github"].(map[string]any)["api"] = server.URL
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	task := b.file(t, "task", strings.Replace(good, `"prompt":`, `"urgent":true,"prompt":`, 1))
	err := command(ctx, []string{"-config", b.path("config"), "-task", task, "-draft"}, io.Discard, plans)
	if ctx.Err() != nil {
		t.Fatalf("cleanup did not finish: %v", err)
	}
	if _, err := b.start(t); err != nil {
		t.Fatal(err)
	}
	server.Close()
	book, readErr := records.Read(b.path("state/records"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	drafts := book.Waiting()
	if len(drafts) != 1 || drafts[0].Pull != "o/r#9" || len(book.Unfinished()) != 0 || b.asked != 1 || strings.Join(writes, " ") != "branch commit draft" || reads != 3 {
		t.Fatalf("got %+v after %v, %d reads, %d agent calls, err %v", drafts, writes, reads, b.asked, err)
	}
	if got := b.read("claimed"); got != "acquire renew retire" {
		t.Fatalf("claim actions %s", got)
	}
	if left, _ := filepath.Glob(b.path("state/work/*")); len(left) > 0 {
		t.Fatal(left)
	}
}
