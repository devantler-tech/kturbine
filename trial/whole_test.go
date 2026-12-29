package trial

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/budget"
	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/checks"
	"github.com/devantler-tech/kturbine/claim"
	"github.com/devantler-tech/kturbine/draft"
	"github.com/devantler-tech/kturbine/kagent"
	"github.com/devantler-tech/kturbine/records"
	"github.com/devantler-tech/kturbine/work"
)

// TestTheWholeChain runs a task from the claim to the saved draft with every real
// package. Only kagent, GitHub, agent-claim and the container program are scripted;
// GitHub makes its commit with real Git, so the tree it reports is a real one.
func TestTheWholeChain(t *testing.T) {
	base := t.TempDir()
	path := func(name string) string { return filepath.Join(base, name) }
	for _, dir := range []string{"claims", "notes", "work", "origin"} {
		if err := os.Mkdir(path(dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	git := func(in string, env []string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", path("origin"), "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Stdin, cmd.Env = strings.NewReader(in), append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("", nil, "init", "-q", "-b", "main")
	if err := write(path("origin"), map[string]string{"count": "one\n", "other": "left alone\n"}); err != nil {
		t.Fatal(err)
	}
	git("", nil, "add", ".")
	git("", nil, "commit", "-qm", "start")
	head := git("", nil, "rev-parse", "HEAD")

	// The first agent forgets the patch, the second one is told and does it right.
	var asked []string
	agents := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call struct {
			Method string
			Params struct {
				Message struct{ Parts []struct{ Text string } }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil || call.Method != "SendMessage" {
			t.Errorf("unexpected call %q %v", call.Method, err)
			return
		}
		asked = append(asked, call.Params.Message.Parts[0].Text)
		answer := "I think it is done."
		if strings.HasSuffix(r.URL.Path, "/strong") {
			answer = "=== RESULT ===\ntitle: fix: count to two\nwhy: It stopped at one.\nwhat: It goes on.\n=== PATCH ===\ndiff --git a/count b/count\n--- a/count\n+++ b/count\n@@ -1 +1 @@\n-one\n+two\n=== END ==="
		}
		text, _ := json.Marshal("[lane] the run starts on m\n[lane] this turn ran at high effort\n" + answer)
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","result":{"task":{"id":"s%d","status":{"state":"TASK_STATE_COMPLETED"},"artifacts":[{"parts":[{"text":%s}]}]}}}`, len(asked), text)
	}))
	defer agents.Close()

	var steps []string // what happens to the task, in order
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var q struct {
			Query     string
			Variables struct {
				Input struct {
					Title, Body string
					FileChanges struct {
						Additions []struct {
							Path     string
							Contents []byte
						}
					}
				}
			}
		}
		if err := json.Unmarshal(raw, &q); err != nil {
			t.Error(err)
		}
		in, answer := q.Variables.Input, `{}`
		switch {
		case strings.Contains(q.Query, "timelineItems"):
			answer = `{"repository":{"id":"R","nameWithOwner":"o/r","isPrivate":false,"isArchived":false,"defaultBranchRef":{"name":"main"},"issue":{"state":"OPEN","timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}},"refs":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}`
		case strings.Contains(q.Query, "createRef"):
			answer = `{"createRef":{"ref":{"id":"R"}}}`
		case strings.Contains(q.Query, "createCommitOnBranch"):
			index := []string{"GIT_INDEX_FILE=" + path("index")}
			git("", index, "read-tree", head)
			for _, f := range in.FileChanges.Additions {
				blob := git(string(f.Contents), nil, "hash-object", "-w", "--stdin")
				git("", index, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+f.Path)
			}
			answer = fmt.Sprintf(`{"createCommitOnBranch":{"commit":{"oid":"c1","tree":{"oid":%q},"signature":{"isValid":true}}}}`, git("", index, "write-tree"))
		case strings.Contains(q.Query, "createPullRequest"):
			steps = append(steps, "draft")
			pull, _ := json.Marshal(map[string]any{"number": 5, "state": "OPEN", "isDraft": true, "headRefOid": "c1", "title": in.Title, "body": in.Body})
			answer = `{"createPullRequest":{"pullRequest":` + string(pull) + `}}`
		}
		_, _ = io.WriteString(w, `{"data":`+answer+`}`)
	}))
	defer hub.Close()

	claims, err := claim.Open(path("claims"), func(_ string, args ...string) (string, int, error) {
		steps = append(steps, args[0])
		return strings.Repeat("a", 40), 0, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	book, err := records.Open(path("records"))
	if err != nil {
		t.Fatal(err)
	}
	if err := budget.Create(path("ledger")); err != nil {
		t.Fatal(err)
	}
	ledger, err := budget.Open(path("ledger"), path("stop"), budget.Limits{Month: 9, Day: 9, Run: 9}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	// The container program only says that everything went well.
	docker := path("docker")
	if err := os.WriteFile(docker, []byte("#!/bin/sh\ncat >/dev/null </dev/null\necho id\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	store := &work.Store{Dir: path("work"), URL: func(string) string { return "file://" + path("origin") }, MaxLines: 200, MaxFiles: 10}
	github := &draft.GitHub{URL: hub.URL, HTTP: hub.Client(),
		Token: func(context.Context) (string, error) { return "t", nil },
		Text:  func(context.Context, string, string) error { return nil }}
	engine := cascade.Engine{
		Runner: &kagent.Client{
			URL: agents.URL, HTTP: agents.Client(), Agents: map[string]string{"cheap": "ns/cheap", "strong": "ns/strong"},
			Notes: path("notes"), Poll: time.Millisecond, Limit: time.Minute, Grace: time.Minute,
			Open:    func(string, string) (func() error, error) { return func() error { return nil }, nil },
			Allowed: ledger.Check, Collect: store.Collect, Free: claims.Free,
		},
		Gate:   &checks.Gate{Plans: map[string]checks.Plan{"o/r": {Image: "x@sha256:1", Fetch: "true", Check: "true", Limit: time.Minute}}, Docker: docker},
		Ledger: ledger, Claim: claims.Claim, Free: claims.Free, Renew: claims.Renew,
		Untouched: github.Untouched, Publish: github.Publish, Settle: github.Settle, Discard: os.RemoveAll, Save: book.Add, Now: time.Now,
	}
	record, err := engine.Run(context.Background(), cascade.Task{ID: "o/r#7", Type: "fix", Prompt: "Count to two." + work.Instructions},
		cascade.Workflow{Name: "cascade", Steps: []cascade.Step{{Lane: "cheap", Model: "m", Effort: "high"}, {Lane: "strong", Model: "m", Effort: "high"}}})
	if err != nil || record.Outcome != cascade.Accepted || record.Pull != "o/r#5" || len(record.Attempts) != 2 {
		t.Fatalf("%+v %v", record, err)
	}
	for _, prompt := range asked {
		if !strings.HasPrefix(prompt, "This task is the GitHub issue o/r#7.\n\nCount to two.") {
			t.Fatalf("an agent was not told its repository and issue: %q", prompt)
		}
	}
	if len(asked) != 2 || !strings.Contains(asked[1], "no result block") {
		t.Fatalf("the second agent was not told what went wrong: %q", asked)
	}
	if got := strings.Join(steps, " "); got != "acquire renew draft retire" {
		t.Fatalf("steps: %s", got)
	}
	if err := errors.Join(claims.Close(), book.Close(), ledger.Close()); err != nil {
		t.Fatal(err)
	}
	if book, err = records.Open(path("records")); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = book.Close() }()
	if got := book.Results(nil, 0); len(got) != 1 || got[0].Waiting != 1 || got[0].Lost != 0 || len(book.Waiting()) != 1 || book.Waiting()[0].Pull != "o/r#5" {
		t.Fatalf("%+v %v", got, book.Waiting())
	}
	if left, err := store.Left(); err != nil || len(left) != 0 {
		t.Fatalf("left behind: %v %v", left, err)
	}
	raw, err := os.ReadFile(path("records"))
	if err != nil || bytes.Contains(raw, []byte("Count to two")) {
		t.Fatalf("the records hold the prompt: %v", err)
	}
}
