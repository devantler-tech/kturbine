package draft

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/work"
)

const issue = "o/r#12"

// hub plays GitHub: it keeps one branch and one pull request.
type hub struct {
	t                      *testing.T
	tree                   string // of the commit it makes
	branch, head, headTree string
	pull                   map[string]any
	calls                  []string
	lose                   string // this call works, but its answer is lost
	refuse                 string // this call does nothing and fails
	unsigned, notDraft     bool
	look                   string // replaces the answer to the first question
	files                  map[string]string
	down                   bool // nothing works after a failure
	foreign                bool
	partial                string // omit the receipt of this mutation
	page                   string // substitute this branch lookup
}

func (h *hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var q struct {
		Query     string
		Variables struct {
			Input map[string]any
			Ref   string
		}
	}
	if err := json.Unmarshal(raw, &q); err != nil || r.Header.Get("Authorization") != fmt.Sprintf("Bearer t%d", len(h.calls)+1) {
		h.t.Errorf("bad call, or an old token: %v %s", err, r.Header.Get("Authorization"))
	}
	in, name, answer := q.Variables.Input, "", ""
	commit := func() string {
		return fmt.Sprintf(`{"oid":%q,"tree":{"oid":%q},"signature":{"isValid":%v}}`, h.head, h.headTree, !h.unsigned)
	}
	pull := func() string {
		raw, _ := json.Marshal(h.pull)
		return string(raw)
	}
	for _, known := range []string{"createRef", "createCommitOnBranch", "createPullRequest", "deleteRef", "pullRequests(headRefName", "timelineItems"} {
		if strings.Contains(q.Query, known) {
			name = known
			break
		}
	}
	h.calls = append(h.calls, name)
	if name == h.refuse || h.down && len(h.calls) > 3 {
		_, _ = io.WriteString(w, `{"data":null,"errors":[{"message":"refused","type":"FORBIDDEN"}]}`)
		return
	}
	switch name {
	case "timelineItems":
		answer = h.look
	case "createRef":
		h.branch, h.head, h.headTree = strings.TrimPrefix(in["name"].(string), "refs/heads/"), in["oid"].(string), "old tree"
		answer = `{"createRef":{"ref":{"id":"R"}}}`
	case "createCommitOnBranch":
		if in["expectedHeadOid"] != h.head {
			h.t.Errorf("wrong head %v", in["expectedHeadOid"])
		}
		h.head, h.headTree = "c1", h.tree
		h.files = map[string]string{}
		changes := in["fileChanges"].(map[string]any)
		for _, f := range changes["additions"].([]any) {
			text, _ := base64.StdEncoding.DecodeString(f.(map[string]any)["contents"].(string))
			h.files[f.(map[string]any)["path"].(string)] = string(text)
		}
		for _, f := range changes["deletions"].([]any) {
			h.files[f.(map[string]any)["path"].(string)] = "deleted"
		}
		answer = `{"createCommitOnBranch":{"commit":` + commit() + `}}`
		if h.foreign { // somebody pushes right after it
			h.head, h.headTree = "c2", "someone else's"
		}
	case "createPullRequest":
		if in["draft"] != true || in["headRefName"] != h.branch || in["baseRefName"] != "main" {
			h.t.Errorf("not a draft from the branch: %v", in)
		}
		h.pull = map[string]any{"number": 34, "state": "OPEN", "isCrossRepository": false, "isDraft": !h.notDraft, "headRefOid": h.head, "title": in["title"], "body": in["body"]}
		answer = `{"createPullRequest":{"pullRequest":` + pull() + `}}`
	case "pullRequests(headRefName":
		if !ourBranch.MatchString(q.Variables.Ref) || h.branch != "" && q.Variables.Ref != "refs/heads/"+h.branch {
			h.t.Errorf("looked at %s", q.Variables.Ref)
		}
		ref, pulls := "null", ""
		if h.branch != "" {
			ref = `{"id":"R","target":` + commit() + `}`
		}
		if h.pull != nil {
			pulls = pull()
		}
		answer = `{"repository":{"ref":` + ref + `,"pullRequests":{"pageInfo":{"hasPreviousPage":false},"nodes":[` + pulls + `]}}}`
		if h.page != "" {
			answer = h.page
		}
	case "deleteRef":
		h.branch = ""
		answer = `{"deleteRef":{}}`
	}
	if name == h.partial {
		if name == "createCommitOnBranch" {
			answer = strings.Replace(answer, `"oid":"c1",`, "", 1)
		} else {
			answer = "{}"
		}
	}
	if name == h.lose {
		if h.page != "" && name == "createPullRequest" {
			_, _ = io.WriteString(w, `{"data":null,"errors":[{"message":"internal error"}]}`)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	_, _ = io.WriteString(w, `{"data":`+answer+`}`)
}

var ourBranch = regexp.MustCompile(`^refs/heads/kagent/fix-[a-z]{8}-12$`)

func looks(change ...string) string {
	return strings.NewReplacer(change...).Replace(`{"repository":{"id":"ID","nameWithOwner":"o/r","isPrivate":false,"isArchived":false,"defaultBranchRef":{"name":"main"},
"issue":{"state":"OPEN","timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[{"source":{}},{"source":{"number":3,"state":"MERGED","repository":{"nameWithOwner":"o/r"}}},{"source":{"number":4,"state":"OPEN","repository":{"nameWithOwner":"o/other"}}}]}},
"refs":{"pageInfo":{"hasNextPage":false},"nodes":[{"name":"agent-claim/12"},{"name":"kagent/fix-1123"}]}}}`)
}

func (h *hub) client(t *testing.T) *GitHub {
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	n := 0
	return &GitHub{
		URL: server.URL, HTTP: server.Client(), Text: func(context.Context, string, string) error { return nil },
		Token: func(context.Context) (string, error) { n++; return fmt.Sprintf("t%d", n), nil },
	}
}

func finished(t *testing.T) (string, *work.Work) {
	t.Helper()
	origin := t.TempDir()
	if err := os.WriteFile(filepath.Join(origin, "a"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null", "commit", "-qm", "x"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = origin
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	store := &work.Store{Dir: t.TempDir(), URL: func(string) string { return "file://" + origin }, MaxLines: 9, MaxFiles: 9}
	dir, err := store.Collect(context.Background(), cascade.Task{ID: issue}, "=== RESULT ===\ntitle: fix: count to two\nwhy: It stopped at one.\nwhat: It goes on.\n=== PATCH ===\ndiff --git a/a b/a\ndeleted file mode 100644\n--- a/a\n+++ /dev/null\n@@ -1 +0,0 @@\n-one\ndiff --git a/b b/b\nnew file mode 100644\n--- /dev/null\n+++ b/b\n@@ -0,0 +1 @@\n+two\n=== END ===")
	if err != nil {
		t.Fatal(err)
	}
	w, err := work.Load(dir)
	if err != nil || w.Problem != "" {
		t.Fatalf("%+v %v", w, err)
	}
	return dir, w
}

func TestPublish(t *testing.T) {
	dir, w := finished(t)
	for name, tc := range map[string]struct {
		hub  hub
		ok   bool
		left bool // the branch stays, and the error says so
	}{
		"opened":                              {ok: true},
		"its answer was lost":                 {hub: hub{lose: "createPullRequest"}, ok: true},
		"branch answer lost":                  {hub: hub{lose: "createRef"}},
		"commit answer lost":                  {hub: hub{lose: "createCommitOnBranch"}},
		"branch unconfirmed":                  {hub: hub{partial: "createRef"}},
		"commit unconfirmed":                  {hub: hub{partial: "createCommitOnBranch"}},
		"no branch":                           {hub: hub{refuse: "createRef"}},
		"no commit":                           {hub: hub{refuse: "createCommitOnBranch"}},
		"no draft":                            {hub: hub{refuse: "createPullRequest"}},
		"other files than checked":            {hub: hub{tree: "other"}},
		"unsigned":                            {hub: hub{unsigned: true}},
		"not a draft":                         {hub: hub{notDraft: true}, left: true},
		"GitHub is gone":                      {hub: hub{down: true, lose: "createCommitOnBranch"}, left: true},
		"somebody else's commit":              {hub: hub{foreign: true, refuse: "createPullRequest"}, left: true},
		"a draft with somebody else's commit": {hub: hub{foreign: true}, left: true},
		"the same, and its answer was lost":   {hub: hub{foreign: true, lose: "createPullRequest"}, left: true},
		"taken in the meantime":               {hub: hub{look: looks("kagent/fix-1123", "codex/x-12")}},
	} {
		t.Run(name, func(t *testing.T) {
			h := &tc.hub
			h.t = t
			if h.tree == "" {
				h.tree = w.Tree
			}
			if h.look == "" {
				h.look = looks()
			}
			got, err := h.client(t).Publish(context.Background(), cascade.Task{ID: issue}, dir)
			if h.partial != "" && (h.pull != nil || h.partial == "createRef" && h.files != nil) {
				t.Fatalf("advanced after a missing %s receipt: %v", h.partial, h.calls)
			}
			if (err == nil) != tc.ok || tc.ok != (got == "o/r#34") {
				t.Fatalf("got %q %v after %v", got, err, h.calls)
			}
			if (h.branch != "") != (tc.ok || tc.left) || tc.left != (err != nil && strings.Contains(err.Error(), "left behind")) {
				t.Fatalf("branch %q, %v after %v", h.branch, err, h.calls)
			}
			if errors.Is(err, cascade.ErrUnsettled) != (name == "not a draft" || name == "GitHub is gone") {
				t.Fatalf("unsettled? %v", err)
			}
			if tc.ok && (h.files["a"] != "deleted" || h.files["b"] != "two\n" || len(h.files) != 2 || h.pull["body"] != Body(w)) {
				t.Fatalf("published %v %v", h.files, h.pull)
			}
			if tc.ok {
				// A restart can beat the next read replica, even after a confirmed write.
				h.calls, h.pull = nil, nil
				if found, err := h.client(t).Settle(t.Context(), cascade.Task{ID: issue}, dir); err != nil || found != got || h.branch == "" {
					t.Fatalf("lost confirmed draft on restart: %q, %v, %v", found, err, h.calls)
				}
			}
		})
	}
}

func TestACancelledRunStillCleansUp(t *testing.T) {
	dir, w := finished(t)
	h := &hub{t: t, tree: w.Tree, look: looks()}
	g := h.client(t)
	ctx, cancel := context.WithCancel(context.Background())
	token := g.Token
	g.Token = func(ctx context.Context) (string, error) {
		if len(h.calls) == 2 { // the branch exists
			cancel()
		}
		return token(ctx)
	}
	g.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Context().Err() != nil {
			h.calls = append(h.calls, "cancelled")
			return nil, r.Context().Err()
		}
		return http.DefaultTransport.RoundTrip(r)
	})
	if got, err := g.Publish(ctx, cascade.Task{ID: issue}, dir); err == nil || h.branch != "" {
		t.Fatalf("got %q %v, branch %q after %v", got, err, h.branch, h.calls)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNothingIsWrittenWithoutGoodTextAndWork(t *testing.T) {
	dir, w := finished(t)
	h := &hub{t: t, tree: w.Tree, look: looks()}
	g := h.client(t)
	if _, err := g.Publish(context.Background(), cascade.Task{ID: "o/r#13"}, dir); err == nil {
		t.Fatal("published another task's work")
	}
	g.Text = func(context.Context, string, string) error { return errors.New("no") }
	if _, err := g.Publish(context.Background(), cascade.Task{ID: issue}, dir); err == nil || len(h.calls) > 0 {
		t.Fatalf("%v after %v", err, h.calls)
	}
}

func TestUntouched(t *testing.T) {
	for name, tc := range map[string]struct {
		look string
		want string
	}{
		"free":               {looks(), ""},
		"open pull request":  {looks("MERGED", "OPEN"), "pull request 3"},
		"linked by hand":     {looks(`{"source":{}},`, `{"subject":{"number":9,"state":"OPEN","repository":{"nameWithOwner":"o/r"}}},`), "pull request 9"},
		"a lane's branch":    {looks("kagent/fix-1123", "claude/area-12"), "claude/area-12"},
		"closed":             {looks(`"state":"OPEN","timeline`, `"state":"CLOSED","timeline`), "CLOSED"},
		"private":            {looks(`"isPrivate":false`, `"isPrivate":true`), "public"},
		"archived":           {looks(`"isArchived":false`, `"isArchived":true`), "public"},
		"renamed":            {looks(`"nameWithOwner":"o/r","isP`, `"nameWithOwner":"o/new","isP`), "o/new"},
		"too much history":   {looks(`"hasPreviousPage":false`, `"hasPreviousPage":true`), "too much"},
		"too many branches":  {looks(`"hasNextPage":false`, `"hasNextPage":true`), "too much"},
		"no history":         {looks(`"timelineItems":`, `"missing":`), "incomplete"},
		"unknown pagination": {looks(`"hasNextPage":false`, `"hasNextPage":null`), "incomplete"},
		"missing reference":  {looks(`"o/other"`, `""`), "incomplete"},
		"no issue":           {`{"repository":{"nameWithOwner":"o/r","issue":null}}`, "does not know"},
	} {
		t.Run(name, func(t *testing.T) {
			err := (&hub{t: t, look: tc.look}).client(t).Untouched(context.Background(), cascade.Task{ID: issue})
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// The portfolio's own script has to accept the text. Set PR_BODY_CONTRACT to its path.
func TestTheBodyKeepsThePortfoliosRules(t *testing.T) {
	script := os.Getenv("PR_BODY_CONTRACT")
	if script == "" {
		t.Skip("PR_BODY_CONTRACT is not set")
	}
	check := Contract(script)
	good := Body(&work.Work{Issue: "12", Why: "It stopped at one.", What: "It goes on."})
	if err := check(context.Background(), "devantler-tech/platform", good); err != nil {
		t.Fatal(err)
	}
	if check(context.Background(), "devantler-tech/platform", strings.Replace(good, "🤖", "", 1)) == nil {
		t.Fatal("the script accepts everything")
	}
}

// Every run has its own branch, and all of them say which issue they are for.
func TestBranchNames(t *testing.T) {
	w := &work.Work{Issue: "12"}
	one, two := branchFor(w), branchFor(w)
	if one == two || !ourBranch.MatchString("refs/heads/"+one) {
		t.Fatalf("%s, %s", one, two)
	}
}

func TestSettleAfterACrash(t *testing.T) {
	const ours = "kagent/fix-abcdefgh-12"
	dir, w := finished(t)

	pr := func(state string, fork bool) map[string]any {
		return map[string]any{"number": 34, "state": state, "headRefOid": "c5", "title": "edited since", "isCrossRepository": fork}
	}
	for name, tc := range map[string]struct {
		hub  hub
		lost bool // the commit receipt was lost
		want string
		left bool
		err  bool
	}{
		"missing delete receipt":       {hub: hub{branch: ours, head: w.Base, partial: "deleteRef"}, err: true},
		"missing branch page":          {hub: hub{page: `{"repository":null}`}, err: true},
		"unknown ref":                  {hub: hub{page: `{"repository":{"pullRequests":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}}}`}, err: true},
		"unknown pull list":            {hub: hub{branch: ours, head: w.Base, page: `{"repository":{"ref":{"id":"R","target":{"oid":"c3"}},"pullRequests":null}}`}, left: true, err: true},
		"missing page":                 {hub: hub{page: `{"repository":{"ref":null,"pullRequests":{"pageInfo":{"hasPreviousPage":true},"nodes":[]}}}`}, err: true},
		"unknown fork":                 {hub: hub{pull: map[string]any{"number": 34, "state": "OPEN", "headRefOid": "c3"}}, err: true},
		"draft before commit":          {hub: hub{branch: ours, head: "c2", headTree: w.Tree, pull: pr("OPEN", false)}, lost: true, left: true},
		"same tree different commit":   {hub: hub{branch: ours, head: "c2", headTree: w.Tree}, left: true},
		"nothing yet":                  {},
		"an empty branch":              {hub: hub{branch: ours, head: w.Base, headTree: "old"}},
		"a commit that came out wrong": {hub: hub{branch: ours, head: "c3", headTree: "other"}},
		"no commit receipt":            {hub: hub{branch: ours, head: "c1", headTree: w.Tree}, lost: true},
		"a commit":                     {hub: hub{branch: ours, head: "c3", headTree: w.Tree}},
		"the draft":                    {hub: hub{branch: ours, head: "c1", headTree: w.Tree, pull: pr("OPEN", false)}, want: "o/r#34", left: true},
		"changed since":                {hub: hub{branch: ours, head: "c9", headTree: "more", pull: pr("OPEN", false)}, want: "o/r#34", left: true},
		"merged":                       {hub: hub{pull: pr("MERGED", false)}, want: "o/r#34"},
		"closed":                       {hub: hub{branch: ours, head: "c1", headTree: w.Tree, pull: pr("CLOSED", false)}, want: "o/r#34", left: true},
		"a stranger's copy":            {hub: hub{branch: ours, head: "c3", headTree: w.Tree, pull: pr("OPEN", true)}},
		"somebody pushed":              {hub: hub{branch: ours, head: "c9", headTree: "theirs"}, left: true},
		"GitHub is no help":            {hub: hub{branch: ours, head: "c1", headTree: w.Tree, refuse: "pullRequests(headRefName"}, left: true, err: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := &tc.hub
			h.t = t
			note := mark{Branch: ours, Commit: "c3"}
			if tc.lost {
				note.Commit = ""
			}
			if err := note.save(dir); err != nil {
				t.Fatal(err)
			}
			got, err := h.client(t).Settle(context.Background(), cascade.Task{ID: issue}, dir)
			if got != tc.want || (err != nil) != tc.err || (h.branch != "") != tc.left {
				t.Fatalf("got %q %v, branch %q", got, err, h.branch)
			}
		})
	}
	// Work that never got as far as GitHub leaves everybody's branches alone.
	if err := os.Remove(filepath.Join(dir, markFile)); err != nil {
		t.Fatal(err)
	}
	h := &hub{t: t, branch: ours, head: w.Base, headTree: "old"}
	if got, err := h.client(t).Settle(context.Background(), cascade.Task{ID: issue}, dir); got != "" || err != nil || h.branch == "" {
		t.Fatalf("got %q %v, branch %q", got, err, h.branch)
	}
	if _, err := (&GitHub{}).Settle(context.Background(), cascade.Task{ID: "o/r#13"}, dir); err == nil {
		t.Fatal("settled another task's work")
	}
}

func TestOnlyTheVeryDraftCounts(t *testing.T) {
	w := &work.Work{Title: "t"}
	good := pull{Number: 1, State: "OPEN", IsDraft: true, HeadRefOid: "c", Title: "t", Body: "b"}
	if err := good.is(w, "c", "b\n"); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*pull){
		"number": func(p *pull) { p.Number = 0 }, "state": func(p *pull) { p.State = "CLOSED" }, "draft": func(p *pull) { p.IsDraft = false }, "head": func(p *pull) { p.HeadRefOid = "d" },
		"title": func(p *pull) { p.Title = "u" }, "body": func(p *pull) { p.Body = "x" },
	} {
		p := good
		change(&p)
		if p.is(w, "c", "b") == nil {
			t.Errorf("another %s passed", name)
		}
	}
}

// A failed write of the local note and a lost reply from GitHub can both
// separate a completed operation from the engine's knowledge of it.
func TestDraftWriteRecovery(t *testing.T) {
	task := cascade.Task{ID: issue}
	for _, tc := range []struct {
		at   string
		note bool
		want string
	}{
		{"timelineItems", true, ""},
		{"createCommitOnBranch", true, ""},
		{"createPullRequest", true, "o/r#34"},
		{"createRef", false, ""},
		{"createPullRequest", false, "o/r#34"},
		{"deleteRef", false, ""},
	} {
		t.Run(tc.at, func(t *testing.T) {
			dir, w := finished(t)
			h := &hub{t: t, tree: w.Tree, look: looks()}
			if tc.at == "deleteRef" {
				h.refuse = "createCommitOnBranch"
			}
			if !tc.note {
				h.lose = tc.at
			}
			g := h.client(t)
			staged := filepath.Join(dir, markFile+".new")
			transport := g.HTTP.Transport
			g.HTTP.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
				resp, err := transport.RoundTrip(req)
				if tc.note && h.calls[len(h.calls)-1] == tc.at {
					if e := os.Mkdir(staged, 0o700); e != nil {
						t.Fatal(e)
					}
				}
				return resp, err
			})
			if tc.at == "createPullRequest" {
				// A server error after creating the draft, followed by a stale read.
				h.page = `{"repository":{"ref":{"id":"R","target":{"oid":"c1"}},"pullRequests":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}}}`
			}
			if tc.at == "createRef" {
				h.page = `{"repository":{"ref":null,"pullRequests":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}}}`
			}
			got, err := g.Publish(t.Context(), task, dir)
			if err == nil || got != "" || (!tc.note || tc.want != "") && !errors.Is(err, cascade.ErrUnsettled) {
				t.Fatalf("got %q, err %v, calls %v", got, err, h.calls)
			}
			if tc.note {
				if err := os.Remove(staged); err != nil {
					t.Fatal(err)
				}
			}
			h.calls, h.page = nil, ""
			g = h.client(t)
			for pass := range 2 {
				got, err = g.Settle(t.Context(), task, dir)
				if pass == 0 && err != nil && strings.Contains(err.Error(), "in progress") {
					continue
				}
				if got != tc.want || err != nil || (h.branch != "") != (tc.want != "") || strings.Contains(strings.Join(h.calls, ","), "create") {
					t.Fatalf("on restart %q, err %v, branch %q after %v", got, err, h.branch, h.calls)
				}
				break
			}
		})
	}
}
