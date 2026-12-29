package draft

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/records"
)

// Replay the verified repair pairs from devantler-tech/monorepo#4838. Keep
// only public identifiers and timestamps, so the same data can be replayed
// by another judge without depending on the GitHub response shape here.
func TestAuditedRepairs(t *testing.T) {
	raw, err := os.ReadFile("testdata/repair-audit.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Repository string
		Pull       int
		Merged     time.Time `json:"merged_at"`
		Repair     int
		Repaired   time.Time `json:"repair_merged_at"`
		Outcome    records.Fate
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 2 {
		t.Fatal("the two confirmed repair pairs must be present")
	}
	seen := make(map[string]bool)
	for _, audited := range cases {
		pull := fmt.Sprintf("%s#%d", audited.Repository, audited.Pull)
		if seen[pull] || audited.Pull <= 0 || audited.Repair <= 0 || audited.Repair == audited.Pull ||
			audited.Merged.IsZero() || !audited.Repaired.After(audited.Merged) || audited.Outcome != records.Repaired {
			t.Fatalf("invalid repair pair %+v", audited)
		}
		seen[pull] = true
		for _, check := range []struct {
			name     string
			repaired time.Time
			want     records.Fate
		}{
			{"audited", audited.Repaired, audited.Outcome},
			{"repair outside the window", audited.Merged.AddDate(0, 0, 8), records.Kept},
		} {
			t.Run(pull+"/"+check.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = fmt.Fprintf(w, `{"data":{"repository":{
					  "nameWithOwner":%q,"issue":{"timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}},"pullRequest":{
					    "state":"MERGED","mergedAt":%q,"timelineItems":{"pageInfo":{"hasPreviousPage":false},
					    "nodes":[{"source":{"title":"fix: repair","mergedAt":%q,"repository":{"nameWithOwner":%q}}}]}
					  }}}}`,
						audited.Repository, audited.Merged.Format(time.RFC3339), check.repaired.Format(time.RFC3339),
						audited.Repository)
				}))
				defer server.Close()
				g := &GitHub{URL: server.URL, HTTP: server.Client(), Token: func(context.Context) (string, error) { return "t", nil }}
				d := records.Draft{Pull: pull, Task: audited.Repository + "#1"}
				got, err := g.Fate(t.Context(), d, audited.Merged.AddDate(0, 0, 7))
				if err != nil || got != check.want {
					t.Fatalf("got %q and error %v, want %q", got, err, check.want)
				}
				compared, err := g.CompareFate(t.Context(), d, audited.Merged.AddDate(0, 0, 7))
				if err != nil || compared != sameFates(check.want) {
					t.Fatalf("compared %+v and error %v, want two %q verdicts", compared, err, check.want)
				}
			})
		}
	}
}

func TestAuditedKeptChanges(t *testing.T) {
	raw, err := os.ReadFile("testdata/kept-audit.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Repository string
		Pull       int
		Issue      int
		MergedAt   time.Time `json:"merged_at"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 2 {
		t.Fatal("the two verified kept changes must be present")
	}
	seen := make(map[string]bool)
	for _, audited := range cases {
		pull := fmt.Sprintf("%s#%d", audited.Repository, audited.Pull)
		if audited.Repository == "" || audited.Pull <= 0 || audited.Issue <= 0 ||
			audited.Pull == audited.Issue || audited.MergedAt.IsZero() || seen[pull] {
			t.Fatalf("invalid kept case %+v", audited)
		}
		seen[pull] = true
		t.Run(pull, func(t *testing.T) {
			stamp := audited.MergedAt.Format(time.RFC3339)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				// The issue references the original merged fix.
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"nameWithOwner":%q,
				  "pullRequest":{"state":"MERGED","mergedAt":%q,"timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}},
				  "issue":{"timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[{"source":{"title":"fix: original change",
				    "mergedAt":%q,"repository":{"nameWithOwner":%q}}}]}}
				}}}`, audited.Repository, stamp, stamp, audited.Repository)
			}))
			defer server.Close()
			g := &GitHub{URL: server.URL, HTTP: server.Client(), Token: func(context.Context) (string, error) { return "t", nil }}
			d := records.Draft{Pull: pull, Task: fmt.Sprintf("%s#%d", audited.Repository, audited.Issue)}
			got, err := g.CompareFate(t.Context(), d, audited.MergedAt.AddDate(0, 0, 7))
			if err != nil || got != sameFates(records.Kept) {
				t.Fatalf("at seven days got %q and error %v, want kept", got, err)
			}
			d.Kept = true
			got, err = g.CompareFate(t.Context(), d, audited.MergedAt.AddDate(0, 0, 30))
			if err != nil || got != sameFates(records.Kept) {
				t.Fatalf("at thirty days got %q and error %v, want kept", got, err)
			}
		})
	}
}

// Replay the two confirmed regressions reported as Bugs in monorepo#4838.
func TestAuditedBugReports(t *testing.T) {
	const repo = "devantler-tech/ksail"
	for _, audited := range []struct {
		pull, bug       int
		merged, created string
	}{
		{9098, 9136, "2026-12-25T03:47:21Z", "2026-12-25T04:15:11Z"},
		{9099, 9140, "2026-12-25T04:24:37Z", "2026-12-25T04:56:01Z"},
	} {
		merged, err := time.Parse(time.RFC3339, audited.merged)
		if err != nil {
			t.Fatal(err)
		}
		shortReference := fmt.Sprintf("#%d", audited.pull)
		for _, tc := range []struct {
			name, body, repository, issueType, created, referenced, edited string
			want                                                           records.Fate
		}{
			{name: "audited", body: shortReference + " introduced this behavior", want: records.Repaired},
			{name: "full link", body: fmt.Sprintf("https://github.com/%s/pull/%d", repo, audited.pull), want: records.Repaired},
			{name: "comment only", body: "No reference here", want: records.Kept},
			{name: "other issue type", body: shortReference, issueType: "Task", want: records.Kept},
			{name: "foreign bug", body: shortReference, repository: "devantler-tech/kturbine", want: records.Kept},
			{name: "foreign reference", body: "devantler-tech/kturbine" + shortReference, want: records.Kept},
			{name: "different number", body: shortReference + "0", want: records.Kept},
			{name: "before merge", body: shortReference, created: "2026-12-24T05:00:00Z", want: records.Kept},
			{name: "outside window", body: shortReference, created: "2027-01-03T05:00:00Z", want: records.Kept},
			{name: "late reference", body: shortReference, referenced: "2027-01-03T05:00:00Z", want: records.Kept},
			{name: "late body edit", body: shortReference, edited: "2027-01-03T05:00:00Z", want: records.Kept},
		} {
			t.Run(fmt.Sprintf("%d/%s", audited.bug, tc.name), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					created := cmp.Or(tc.created, audited.created)
					_, _ = fmt.Fprintf(w, `{"data":{"repository":{"nameWithOwner":%q,
					"issue":{"timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}},"pullRequest":{
					"state":"MERGED","mergedAt":%q,"timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[{"referencedAt":%q,"source":{
					"body":%q,"createdAt":%q,"lastEditedAt":%q,"issueType":{"name":%q},"repository":{"nameWithOwner":%q}}}]}}}}}`,
						repo, audited.merged, cmp.Or(tc.referenced, created), tc.body, created, cmp.Or(tc.edited, created),
						cmp.Or(tc.issueType, "Bug"), cmp.Or(tc.repository, repo))
				}))
				defer server.Close()
				g := &GitHub{URL: server.URL, HTTP: server.Client(), Token: func(context.Context) (string, error) { return "t", nil }}
				d := records.Draft{Pull: fmt.Sprintf("%s#%d", repo, audited.pull), Task: repo + "#1"}
				got, err := g.CompareFate(t.Context(), d, merged.Add(firstLook))
				if err != nil || got.Current != records.Kept || got.Preview != tc.want {
					t.Fatalf("got %+v and error %v, want kept then %s", got, err, tc.want)
				}
			})
		}
	}
}

func TestWhatBecameOfADraft(t *testing.T) {
	merged := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	day := func(n float64) time.Time { return merged.Add(time.Duration(n * 24 * float64(time.Hour))) }
	stamp := func(n float64) string { return day(n).Format(time.RFC3339) }
	mention := func(title, repo string, n float64) string {
		return fmt.Sprintf(`{"source":{"title":%q,"mergedAt":%q,"repository":{"nameWithOwner":%q}}}`, title, stamp(n), repo)
	}
	const itself = `{"source":{"title":"fix: count","mergedAt":"2026-01-01T00:00:00Z","repository":{"nameWithOwner":"o/r"}}}`
	for name, tc := range map[string]struct {
		state       string
		pull, issue string // what their timelines hold
		kept        bool
		now         float64 // days after it was merged or closed
		want        records.Fate
		err         string
	}{
		"open":                       {state: "OPEN", now: 99},
		"merged a moment ago":        {state: "MERGED", now: 6.9},
		"kept":                       {state: "MERGED", issue: itself, now: 7, want: records.Kept},
		"kept, too early again":      {state: "MERGED", kept: true, now: 29.9},
		"kept for good":              {state: "MERGED", issue: itself, kept: true, now: 30, want: records.Kept},
		"reverted":                   {state: "MERGED", pull: mention(`Revert "fix: count"`, "o/r", 1), now: 7, want: records.Repaired},
		"repaired through the issue": {state: "MERGED", issue: itself + "," + mention("fix(x)!: count again", "o/r", 6), now: 8, want: records.Repaired},
		"opened again":               {state: "MERGED", issue: `{"createdAt":"` + stamp(2) + `"}`, now: 8, want: records.Repaired},
		"opened again before":        {state: "MERGED", issue: `{"createdAt":"` + stamp(-2) + `"}`, now: 8, want: records.Kept},
		"repaired after the look":    {state: "MERGED", pull: mention("fix: count", "o/r", 8), now: 9, want: records.Kept},
		"repaired before the second": {state: "MERGED", pull: mention("fix: count", "o/r", 8), kept: true, now: 40, want: records.Repaired},
		"repaired after both":        {state: "MERGED", pull: mention("fix: count", "o/r", 31), kept: true, now: 40, want: records.Kept},
		"a feature that names it":    {state: "MERGED", pull: mention("feat: fix more", "o/r", 1) + `,{"source":{}},{}`, now: 7, want: records.Kept},
		"a word like fix":            {state: "MERGED", pull: mention("fixtures: more", "o/r", 1), now: 7, want: records.Kept},
		"somebody else's fix":        {state: "MERGED", pull: mention("fix: count", "a/b", 1), now: 7, want: records.Kept},
		"a fix that is not merged":   {state: "MERGED", pull: `{"source":{"title":"fix: x","mergedAt":null,"repository":{"nameWithOwner":"o/r"}}}`, now: 7, want: records.Kept},
		"closed a moment ago":        {state: "CLOSED", now: 6.9},
		"closed":                     {state: "CLOSED", now: 7, want: records.Closed},
		"kept, but never merged":     {state: "CLOSED", kept: true, now: 40, err: "never merged"},
		"an unknown state":           {state: "NEW", now: 40, err: "NEW"},
		"GitHub is down":             {now: 40, err: "HTTP 502"},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(raw), `"variables":{"issue":7,"name":"r","owner":"o","preview":false,"pull":9}`) {
					t.Errorf("asked %s", raw)
				}
				at := `"` + stamp(0) + `"`
				mergedAt := "null"
				switch tc.state {
				case "":
					w.WriteHeader(http.StatusBadGateway)
					return
				case "OPEN":
					at = "null"
				case "MERGED":
					mergedAt = at
				}
				line := `"timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[%s]}`
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"nameWithOwner":"o/r","pullRequest":{"state":%q,"mergedAt":%s,"closedAt":%s,`+line+`},"issue":{`+line+`}}}}`,
					tc.state, mergedAt, at, tc.pull, tc.issue)
			}))
			defer server.Close()
			g := &GitHub{URL: server.URL, HTTP: server.Client(), Token: func(context.Context) (string, error) { return "t", nil }}
			got, err := g.Fate(context.Background(), records.Draft{Pull: "o/r#9", Task: "o/r#7", Kept: tc.kept}, day(tc.now))
			if got != tc.want || (err != nil) != (tc.err != "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func TestADraftWithTooMuchHistory(t *testing.T) {
	answer := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) }))
	defer server.Close()
	g := &GitHub{URL: server.URL, HTTP: server.Client(), Token: func(context.Context) (string, error) { return "t", nil }}
	for text, want := range map[string]string{
		`{"data":{"repository":null}}`:                                            "does not know",
		`{"data":{"repository":{"pullRequest":{"state":"MERGED"},"issue":null}}}`: "does not know",
		`{"data":{"repository":{"pullRequest":{"state":"MERGED"},"issue":{}}}}`:   "without a time",
		`{"data":{"repository":{"pullRequest":{"state":"MERGED","mergedAt":"2026-01-01T00:00:00Z","timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}},"issue":{"timelineItems":{"pageInfo":{"hasPreviousPage":true}}}}}}`: "too much history",
	} {
		answer = text
		if got, err := g.Fate(context.Background(), records.Draft{Pull: "o/r#9", Task: "o/r#7"}, time.Now()); got != "" || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %q, %v", text, got, err)
		}
	}
	for _, d := range []records.Draft{{Pull: "x", Task: "o/r#7"}, {Pull: "o/r#9"}, {Pull: "o/r#9", Task: "o/other#7"}} {
		if _, err := g.Fate(context.Background(), d, time.Now()); err == nil {
			t.Errorf("took %+v", d)
		}
	}
}

func TestIncompleteDraftHistoryCannotProduceAVerdict(t *testing.T) {
	const complete = `"timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[]}`
	const repaired = `"timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[{"source":{"title":"fix: repair","mergedAt":"2026-01-02T00:00:00Z","repository":{"nameWithOwner":"o/r"}}}]}`
	for name, tc := range map[string]struct{ pull, issue string }{
		"missing timeline":                 {`"timelineItems":null`, complete},
		"missing page info":                {`"timelineItems":{"nodes":[]}`, complete},
		"missing page indicator":           {`"timelineItems":{"pageInfo":{},"nodes":[]}`, complete},
		"missing nodes":                    {complete, `"timelineItems":{"pageInfo":{"hasPreviousPage":false}}`},
		"null node":                        {`"timelineItems":{"pageInfo":{"hasPreviousPage":false},"nodes":[null]}`, complete},
		"repair with unread page on issue": {repaired, `"timelineItems":{"pageInfo":{"hasPreviousPage":true},"nodes":[]}`},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"nameWithOwner":"o/r","pullRequest":{
					"state":"MERGED","mergedAt":"2026-01-01T00:00:00Z",%s},"issue":{%s}}}}`, tc.pull, tc.issue)
			}))
			defer server.Close()
			g := &GitHub{URL: server.URL, HTTP: server.Client(), Token: func(context.Context) (string, error) { return "t", nil }}
			now := time.Date(2026, 1, 8, 0, 0, 0, 0, time.UTC)
			d := records.Draft{Pull: "o/r#9", Task: "o/r#7"}
			if got, err := g.Fate(t.Context(), d, now); err == nil || got != "" {
				t.Errorf("recorded verdict %q with error %v", got, err)
			}
			if got, err := g.CompareFate(t.Context(), d, now); err == nil || got != (FateComparison{}) {
				t.Errorf("previewed verdicts %+v with error %v", got, err)
			}
		})
	}
}
