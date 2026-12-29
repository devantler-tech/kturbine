package runlog

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/notes"
)

var _ Store = (*notes.Store)(nil)

// Made-up values in the shape of what a run holds.
const (
	claudeSession = "0b6f5c1e-2d4a-4c8e-9f3b-7a1d2e3f4a5b"
	codexRoot     = "019aa1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	codexChild    = "019aa1b2-c3d4-7e5f-8a9b-ffeeddccbbaa"
	signInToken   = "a-sign-in-token-of-the-run"
	privateNote   = `Weak spot: the "door" & <gate> is open`
)

var started = time.Date(2026, 12, 28, 3, 4, 5, 600, time.UTC)

const day = "/runs/2026-12-28/"

// memoryStore is a store in memory. It refuses a file in a folder nobody made.
type memoryStore struct {
	files   map[string]string
	folders map[string]bool
	// written lists the files in the order they were written.
	written []string
	refuse  func(path string) bool
	listErr error
}

func newMemoryStore() *memoryStore {
	return &memoryStore{files: map[string]string{}, folders: map[string]bool{"/": true}, refuse: func(string) bool { return false }}
}

func parent(name string) string {
	return strings.TrimSuffix(path.Dir(strings.TrimSuffix(name, "/")), "/") + "/"
}

func (s *memoryStore) MakeFolder(ctx context.Context, folder string) error {
	if ctx.Err() != nil || !strings.HasSuffix(folder, "/") || !s.folders[parent(folder)] {
		return errors.New("no folder made")
	}
	s.folders[folder] = true
	return nil
}

func (s *memoryStore) Write(ctx context.Context, name string, body io.Reader, _ string) error {
	data, err := io.ReadAll(body)
	if err != nil || ctx.Err() != nil || !s.folders[parent(name)] || s.refuse(name) {
		return errors.New("no file written")
	}
	if strings.HasSuffix(name, ".gz") {
		reader, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return err
		}
		if data, err = io.ReadAll(reader); err != nil {
			return err
		}
	}
	s.files[name] = string(data)
	s.written = append(s.written, name)
	return nil
}

func (s *memoryStore) RemoveFolder(_ context.Context, folder string) error {
	for name := range s.files {
		if strings.HasPrefix(name, folder) {
			delete(s.files, name)
		}
	}
	return nil
}

func (s *memoryStore) Sizes(_ context.Context, folder string) (map[string]int64, error) {
	sizes := map[string]int64{}
	for name, content := range s.files {
		if strings.HasPrefix(name, folder) {
			sizes[name] = int64(len(content))
		}
	}
	return sizes, s.listErr
}

func (s *memoryStore) names() []string {
	var names []string
	for name := range s.files {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// claudeRun is a run of Claude Code with two subagents, one with a name the reader would not take.
func claudeRun(t *testing.T) *Run {
	t.Helper()
	home := t.TempDir()
	project := filepath.Join(home, "projects", "-data-workspace")
	writeTestFile(t, filepath.Join(project, claudeSession+".jsonl"),
		`{"message":"env shows `+signInToken+`, read `+jsonText(privateNote)+`"}`+"\n"+`{"message":"a key `+keyShapedValue+` and the end"}`+"\n")
	writeTestFile(t, filepath.Join(project, claudeSession, "subagents", "agent-a62b6e7432d38316a.jsonl"), "a subagent\n")
	writeTestFile(t, filepath.Join(project, claudeSession, "subagents", "notes.jsonl"), "notes\n")
	notes := filepath.Join(home, "private.md")
	writeTestFile(t, notes, "- "+privateNote+"\n")
	run := &Run{
		Title: "test run", Agent: "a/b", Harness: Claude, Home: home, Session: claudeSession,
		Facts: []string{"Sent back to work: never"}, Efforts: []string{"high"},
		Started: started.In(time.FixedZone("elsewhere", -5*3600)), Ended: started.Add(61 * time.Second),
		Secrets: []string{signInToken}, Private: PrivateLines(notes),
	}
	run.ReadClaude([]byte(`{"subtype":"success","result":"Merged one. ` + jsonText(privateNote) + `","total_cost_usd":1.25,"num_turns":7,"duration_ms":61000}` + "\n"))
	return run
}

func save(t *testing.T, store Store, run *Run) string {
	t.Helper()
	var notice strings.Builder
	if err := Save(t.Context(), store, run, nil, &notice); err != nil {
		t.Fatal(err)
	}
	return notice.String()
}

func has(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Fatalf("%q is missing from:\n%s", part, text)
		}
	}
}

func TestAClaudeRunLeavesItsRecord(t *testing.T) {
	store, run := newMemoryStore(), claudeRun(t)
	run.Models, run.Tokens = []string{"model-a"}, &Tokens{Input: 1, Cached: 2, Written: 3, Output: 4}
	save(t, store, run)
	want := []string{
		day + "report-030405.md", day + "transcript-030405.jsonl.gz",
		day + "transcript-030405/agent-a62b6e7432d38316a.jsonl.gz", "/runs/rows/2026-12-28-030405.json",
	}
	if !slices.Equal(store.names(), want) {
		t.Fatalf("got %q, want %q", store.names(), want)
	}
	if got := store.files[want[1]]; got != `{"message":"env shows [redacted], read [redacted]"}`+"\n"+`{"message":"a key [redacted] and the end"}`+"\n" {
		t.Fatalf("got the transcript %q", got)
	}
	if got := store.files[want[0]]; got != `# test run 2026-12-28 03:04:05Z

- Agent: a/b
- Harness: claude-code
- Started: 2026-12-28T03:04:05Z
- Ended: 2026-12-28T03:05:06Z
- Outcome: completed
- Session: `+claudeSession+`
- Transcript: transcript-030405.jsonl.gz
- Subagent transcripts: 1
- Sent back to work: never
- Claude Code result: success
- Cost Claude Code reported (USD): 1.2500
- Model turns: 7
- Duration Claude Code reported: 1m1s

## Not recorded

- A subagent transcript with an unexpected name was left out.

## Final message

Merged one. [redacted]
` {
		t.Fatalf("got the report:\n%s", got)
	}
	if got := store.files[want[3]]; got != `{"schema":"lane-run/v1","agent":"a/b","harness":"claude-code","models":["model-a"],"efforts":["high"],`+
		`"started":"2026-12-28T03:04:05Z","seconds":61,"outcome":"completed","tokens":{"input":1,"cached":2,"written":3,"output":4}}`+"\n" {
		t.Fatalf("got the row %s", got)
	}
	if last := store.written[len(store.written)-2]; last != want[0] {
		t.Fatalf("the report is not the last of the record: %q", store.written)
	}
}

func TestACodexRunLeavesItsRecord(t *testing.T) {
	home := t.TempDir()
	for _, thread := range []string{codexRoot, codexChild} {
		writeTestFile(t, filepath.Join(home, "sessions", "2026", "12", "28", "rollout-2026-12-28T03-04-05-"+thread+".jsonl"), thread+"\n")
	}
	store, run := newMemoryStore(), &Run{Harness: Codex, Home: home, Started: started, Ended: started}
	for _, thread := range []string{codexRoot, codexChild, codexChild, "", "../odd", strings.Replace(codexChild, "f", "0", 1)} {
		run.AddChild(thread) // The stream can name a subagent before the root.
	}
	run.Session = codexRoot
	save(t, store, run)
	if got := store.files[day+"transcript-030405.jsonl.gz"]; got != codexRoot+"\n" {
		t.Fatalf("got the transcript %q", got)
	}
	if got := store.files[day+"transcript-030405/agent-"+strings.ReplaceAll(codexChild, "-", "")+".jsonl.gz"]; got != codexChild+"\n" {
		t.Fatalf("got the subagent's %q in %q", got, store.names())
	}
	has(t, store.files[day+"report-030405.md"], "- Subagent transcripts: 1\n", "(none)",
		"- A subagent thread with an unexpected id was left out.\n", "was found 0 times, not once.\n")
}

func TestOnlySoManySubagentsAreKept(t *testing.T) {
	run := &Run{}
	for i := range maxChildThreads + 2 {
		run.AddChild(string(rune('a' + i)))
	}
	if len(run.children) != maxChildThreads || run.droppedChildren != 2 {
		t.Fatalf("kept %d and left out %d", len(run.children), run.droppedChildren)
	}
	run.Harness, run.Session = Codex, codexRoot
	if _, _, problems := run.locate(); !slices.Contains(problems, "2 subagent threads past the first 64 were left out.") {
		t.Fatalf("got %q", problems)
	}
}

func TestTheReportSaysWhyATranscriptIsMissing(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(t *testing.T, run *Run, transcript string)
		want   string
	}{
		"none to look for": {func(_ *testing.T, run *Run, _ string) { run.NoTranscript = "Kept elsewhere." }, "- Kept elsewhere.\n"},
		"no session":       {func(_ *testing.T, run *Run, _ string) { run.Session = "*" }, "named no session"},
		"another program":  {func(_ *testing.T, run *Run, _ string) { run.Harness = "other" }, "is not known, so none was saved."},
		"gone": {func(t *testing.T, _ *Run, transcript string) {
			if err := os.Remove(transcript); err != nil {
				t.Fatal(err)
			}
		}, "was found 0 times, not once."},
		"a link": {func(t *testing.T, _ *Run, transcript string) {
			if err := errors.Join(os.Remove(transcript), os.Symlink("/etc/hostname", transcript)); err != nil {
				t.Fatal(err)
			}
		}, "is not a plain file."},
	} {
		t.Run(name, func(t *testing.T) {
			store, run := newMemoryStore(), claudeRun(t)
			tc.change(t, run, filepath.Join(run.Home, "projects", "-data-workspace", claudeSession+".jsonl"))
			save(t, store, run)
			if len(store.files) != 2 {
				t.Fatalf("want the report and the row, got %q", store.names())
			}
			has(t, store.files[day+"report-030405.md"], "- Transcript: none\n", tc.want)
		})
	}
}

// A failed turn may be killed at any moment, so its report goes first and is replaced later.
func TestAFailedTurnLeavesAReportBeforeItsTranscript(t *testing.T) {
	store, run := newMemoryStore(), claudeRun(t)
	run.Failed = true
	save(t, store, run)
	report := day + "report-030405.md"
	if store.written[0] != report || store.written[len(store.written)-2] != report {
		t.Fatalf("written in the order %q", store.written)
	}
	has(t, store.files[report], "- Outcome: failed\n", "- Transcript: transcript-030405.jsonl.gz\n")
	if strings.Contains(store.files[report], unsavedTranscript) {
		t.Fatal("the first report was not replaced")
	}
}

func TestAStoppedRunLeavesOnlyItsReport(t *testing.T) {
	store, run := newMemoryStore(), claudeRun(t)
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if err := Save(ctx, store, run, errors.New("stopped"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(store.files) != 2 {
		t.Fatalf("want the report and the row, got %q", store.names())
	}
	has(t, store.files[day+"report-030405.md"], "- Outcome: cancelled\n", "told to stop, so it saved this report and no transcript.")
}

func TestARecordThatWasNotSavedIsAnError(t *testing.T) {
	store, run := newMemoryStore(), claudeRun(t)
	store.refuse = func(name string) bool { return strings.Contains(name, "report-") }
	err := Save(t.Context(), store, run, nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "record the run: save the report") {
		t.Fatalf("got %v", err)
	}
	var saved row
	if err := json.Unmarshal([]byte(store.files["/runs/rows/2026-12-28-030405.json"]), &saved); err != nil || saved.Outcome != "completed" {
		t.Fatalf("the row went with it: %+v, %v", saved, err)
	}
	store.refuse = func(string) bool { return true }
	if err := Save(t.Context(), store, run, nil, io.Discard); err == nil || !strings.Contains(err.Error(), "record the run's row") ||
		!strings.Contains(err.Error(), "save transcript-030405.jsonl.gz") {
		t.Fatalf("got %v", err)
	}
}

func TestRecordsMakeRoomForNewOnes(t *testing.T) {
	previous := recordBudget
	recordBudget = 1000
	t.Cleanup(func() { recordBudget = previous })
	fill := func(size int) string { return strings.Repeat("x", size) }
	for name, tc := range map[string]struct {
		before, kept map[string]string
		transcript   bool
	}{
		"past their time": {
			map[string]string{"/runs/2026-10-28/r.md": "old", "/runs/2026-10-29/r.md": "kept", "/runs/notes/n.md": "n", "/runs/n.md": "n"},
			map[string]string{"/runs/2026-10-29/r.md": "kept", "/runs/notes/n.md": "n", "/runs/n.md": "n"}, true,
		},
		"the oldest day first": {
			map[string]string{"/runs/2026-12-26/r.md": fill(700), "/runs/2026-12-27/r.md": fill(200), "/runs/rows/2020-01-02-030405.json": "row"},
			map[string]string{"/runs/2026-12-27/r.md": fill(200), "/runs/rows/2020-01-02-030405.json": "row"}, true,
		},
		"never the run's own day": {
			map[string]string{"/runs/2026-12-27/r.md": "older", day + "r.md": fill(1000)},
			map[string]string{day + "r.md": fill(1000)}, false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			store, run := newMemoryStore(), claudeRun(t)
			for name, content := range tc.before {
				store.files[name] = content
			}
			save(t, store, run)
			report := store.files[day+"report-030405.md"]
			if _, saved := store.files[day+"transcript-030405.jsonl.gz"]; saved != tc.transcript ||
				saved == strings.Contains(report, "space for records is full, so no transcript was saved.") {
				t.Fatalf("transcript saved: %v, with the report:\n%s", saved, report)
			}
			for _, name := range store.written {
				delete(store.files, name)
			}
			if !reflect.DeepEqual(store.files, tc.kept) {
				t.Fatalf("kept %q", store.names())
			}
		})
	}
}

// A store that does not say how full it is may be full.
func TestWithoutAListingOnlyTheReportIsLeft(t *testing.T) {
	store, run := newMemoryStore(), claudeRun(t)
	store.listErr = errors.New("no listing")
	if notice := save(t, store, run); !strings.Contains(notice, "no listing") {
		t.Fatalf("got the notice %q", notice)
	}
	has(t, store.files[day+"report-030405.md"], "could not be checked for space, so no transcript was saved.", "- Transcript: none\n")
}

func TestHowARunEnded(t *testing.T) {
	stopped, stop := context.WithCancel(t.Context())
	stop()
	failure := errors.New("failure")
	for want, got := range map[string]string{
		"completed":                              outcomeOf(stopped, nil, false, false), // The stop came after its end.
		"cancelled":                              outcomeOf(stopped, failure, false, false),
		"failed":                                 outcomeOf(t.Context(), nil, false, true),
		"failed: the run lost its role's memory": outcomeOf(stopped, failure, true, true),
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestALongLastMessageIsCut(t *testing.T) {
	run := &Run{Final: strings.Repeat("æ", maxFinalMessage)}
	if report := run.report("", 0, nil, NewRedactor()); len(report) > maxFinalMessage+400 || !strings.HasSuffix(report, "æ\n\n(cut at 65536 bytes)\n") {
		t.Fatalf("got %d bytes", len(report))
	}
}

func TestASecretAtTheCutIsNotLeftInPart(t *testing.T) {
	run := &Run{Final: strings.Repeat("a", maxFinalMessage-10) + signInToken}
	if report := run.report("", 0, nil, NewRedactor(signInToken)); strings.Contains(report, signInToken[:5]) {
		t.Fatalf("the report ends with %q", report[len(report)-60:])
	}
}

func TestCopiesOfAKilledRunAreRemoved(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	left := time.Now().Add(-2 * abandonedAfter)
	for name, changed := range map[string]time.Time{
		scratchName + "killed": left, scratchName + "at-work": time.Now(), "other": left,
	} {
		folder := filepath.Join(os.TempDir(), name)
		if err := errors.Join(os.Mkdir(folder, 0o700),
			os.WriteFile(filepath.Join(folder, "record.1"), nil, 0o600),
			os.Chtimes(folder, changed, changed)); err != nil {
			t.Fatal(err)
		}
	}
	save(t, newMemoryStore(), claudeRun(t))
	entries, err := os.ReadDir(os.TempDir())
	if err != nil || len(entries) != 2 || entries[0].Name() != "other" || entries[1].Name() != scratchName+"at-work" {
		t.Fatalf("left %v and %v", entries, err)
	}
}

func TestACopyThatTakesTooLongIsNamedInTheReport(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var notice bytes.Buffer
	files, transcript, problems := prepareRecord(ctx, claudeRun(t), day, "030405", t.TempDir(), NewRedactor(), &notice)
	if len(files) != 0 || transcript != "" || !slices.Contains(problems, "The run's transcript could not be read.") ||
		!strings.Contains(notice.String(), context.Canceled.Error()) {
		t.Fatalf("got %v, %q, %q and the notice %q", files, transcript, problems, notice.String())
	}
}
