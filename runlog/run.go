package runlog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	// The report keeps at most this much of the run's final message.
	maxFinalMessage = 64 << 10
	// A run of a Codex root thread spawns its subagents as threads of their own.
	maxChildThreads = 64
)

// The coding programs whose transcripts this package finds.
const (
	Claude = "claude-code"
	Codex  = "codex"
)

// Run is what a run tells about itself for its record.
type Run struct {
	// Title is the report's heading, before the time.
	Title string
	// Agent is the name of the agent that ran.
	Agent string
	// Harness is the program that ran. For Claude and Codex the transcripts are looked up in Home.
	Harness string
	// Home is the folder where that program keeps its files.
	Home string
	// Session is the Claude Code session or the Codex root thread.
	Session string
	// Final is the run's last message: the report its role asks it to end with.
	Final string
	// Facts are further report lines, each "Name: value".
	Facts []string
	// Models and Efforts are every model and reasoning level the run and its subagents used.
	Models, Efforts []string
	// Tokens are nil when they are not known.
	Tokens *Tokens

	Started, Ended time.Time
	// Failed is a turn that ended without success, which its result says.
	Failed bool
	// LeaseLost is a run that lost its hold on the store with its notes.
	LeaseLost bool
	// Paced is a run that ended before any work, to spare the week's allowance.
	Paced bool
	// NoTranscript says why the run has no transcript to look for.
	NoTranscript string

	// Secrets are the credentials the run was given, and Private the lines of its private notes
	// (PrivateLines). The record carries neither.
	Secrets, Private []string

	outcome string
	// children are the Codex threads other than the root the run's stream named.
	children []string
	// droppedChildren counts the Codex threads past maxChildThreads.
	droppedChildren int
}

var uuidShape = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// subagentName is the reader's name for a subagent transcript.
var subagentName = regexp.MustCompile(`^agent-[0-9a-f]+\.jsonl$`)

// AddChild adds a Codex thread that the run's stream named.
func (r *Run) AddChild(thread string) {
	if thread == "" || thread == r.Session || slices.Contains(r.children, thread) {
		return
	}
	if len(r.children) >= maxChildThreads {
		r.droppedChildren++
		return
	}
	r.children = append(r.children, thread)
}

// transcriptFile is one transcript to upload: where the run left it, and the
// name it gets in the store.
type transcriptFile struct{ path, name string }

// locate finds the run's transcript and its subagents' transcripts. What it
// cannot find goes into the report instead.
func (r *Run) locate() (main string, subagents []transcriptFile, problems []string) {
	if r.NoTranscript != "" {
		return "", nil, []string{r.NoTranscript}
	}
	if !uuidShape.MatchString(r.Session) {
		return "", nil, []string{"The run's stream named no session, so its transcript was not found."}
	}
	switch r.Harness {
	case Claude:
		return r.locateClaude()
	case Codex:
		return r.locateCodex()
	}
	return "", nil, []string{"Where this program keeps its transcripts is not known, so none was saved."}
}

func (r *Run) locateClaude() (main string, subagents []transcriptFile, problems []string) {
	matches, _ := filepath.Glob(filepath.Join(r.Home, "projects", "*", r.Session+".jsonl"))
	found := regularFiles(matches)
	if len(matches) != 1 {
		return "", nil, []string{fmt.Sprintf("Claude Code's transcript of session %s was found %d times, not once.", r.Session, len(matches))}
	}
	if len(found) != 1 {
		return "", nil, []string{fmt.Sprintf("Claude Code's transcript of session %s is not a plain file.", r.Session)}
	}
	main = found[0]
	// Claude Code keeps a session's subagents beside it, one file each, already
	// named as the reader expects.
	listed, _ := filepath.Glob(filepath.Join(filepath.Dir(main), r.Session, "subagents", "*.jsonl"))
	files := regularFiles(listed)
	for _, file := range files {
		if name := filepath.Base(file); subagentName.MatchString(name) {
			subagents = append(subagents, transcriptFile{file, name})
		} else {
			problems = append(problems, "A subagent transcript with an unexpected name was left out.")
		}
	}
	if left := len(listed) - len(files); left != 0 {
		problems = append(problems, fmt.Sprintf("%d subagent transcripts that are not plain files were left out.", left))
	}
	return main, subagents, problems
}

func (r *Run) locateCodex() (main string, subagents []transcriptFile, problems []string) {
	sessions := filepath.Join(r.Home, "sessions")
	main, problems = codexRollout(sessions, r.Session)
	for _, child := range r.children {
		// The stream can name a subagent before the root.
		if child == r.Session {
			continue
		}
		if !uuidShape.MatchString(child) {
			problems = append(problems, "A subagent thread with an unexpected id was left out.")
			continue
		}
		file, missing := codexRollout(sessions, child)
		problems = append(problems, missing...)
		if file != "" {
			name := "agent-" + strings.ToLower(strings.ReplaceAll(child, "-", "")) + ".jsonl"
			subagents = append(subagents, transcriptFile{file, name})
		}
	}
	if r.droppedChildren != 0 {
		problems = append(problems, fmt.Sprintf("%d subagent threads past the first %d were left out.", r.droppedChildren, maxChildThreads))
	}
	return main, subagents, problems
}

// regularFiles keeps the paths that are plain files, not links or anything else.
func regularFiles(paths []string) []string {
	var files []string
	for _, file := range paths {
		if info, err := os.Lstat(file); err == nil && info.Mode().IsRegular() {
			files = append(files, file)
		}
	}
	return files
}

// codexRollout finds the rollout file Codex keeps for a thread, named
// rollout-<time>-<thread>.jsonl under sessions/<year>/<month>/<day>/.
func codexRollout(sessions, thread string) (string, []string) {
	var found []string
	suffix := "-" + thread + ".jsonl"
	_ = filepath.WalkDir(sessions, func(file string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), suffix) {
			found = append(found, file)
		}
		return nil
	})
	if len(found) != 1 {
		return "", []string{fmt.Sprintf("Codex's rollout of thread %s was found %d times, not once.", thread, len(found))}
	}
	return found[0], nil
}

// report is the run's report: what the harness knows of the run, then the
// run's last message.
func (r *Run) report(transcript string, subagents int, problems []string, secrets Redactor) string {
	var text strings.Builder
	line := func(format string, values ...any) { _, _ = fmt.Fprintf(&text, "- "+format+"\n", values...) }
	_, _ = fmt.Fprintf(&text, "# %s %s\n\n", r.Title, r.Started.Format("2006-01-02 15:04:05Z"))
	line("Agent: %s", r.Agent)
	line("Harness: %s", r.Harness)
	line("Started: %s", r.Started.Format(time.RFC3339))
	line("Ended: %s", r.Ended.Format(time.RFC3339))
	line("Outcome: %s", r.outcome)
	if uuidShape.MatchString(r.Session) {
		line("Session: %s", r.Session)
	}
	if transcript == "" {
		transcript = "none"
	}
	line("Transcript: %s", transcript)
	line("Subagent transcripts: %d", subagents)
	for _, fact := range r.Facts {
		line("%s", fact)
	}
	if len(problems) != 0 {
		text.WriteString("\n## Not recorded\n\n")
		for _, problem := range problems {
			line("%s", problem)
		}
	}
	text.WriteString("\n## Final message\n\n")
	// Before the cut, or it could leave the first part of a secret that nothing recognizes.
	final := secrets.Text(strings.TrimSpace(r.Final))
	if final == "" {
		final = "(none)"
	}
	if len(final) > maxFinalMessage {
		final = strings.ToValidUTF8(final[:maxFinalMessage], "") + "\n\n(cut at " + fmt.Sprint(maxFinalMessage) + " bytes)"
	}
	text.WriteString(final + "\n")
	return text.String()
}

// ReadClaude reads what Claude Code's terminal result says about the run.
func (r *Run) ReadClaude(terminal []byte) {
	var result struct {
		Subtype    string   `json:"subtype"`
		Result     string   `json:"result"`
		Cost       *float64 `json:"total_cost_usd"`
		Turns      *int     `json:"num_turns"`
		DurationMS *int64   `json:"duration_ms"`
	}
	if json.Unmarshal(bytes.TrimSpace(terminal), &result) != nil {
		return
	}
	r.Final = result.Result
	fact := func(format string, value any) { r.Facts = append(r.Facts, fmt.Sprintf(format, value)) }
	if result.Subtype != "" {
		fact("Claude Code result: %s", result.Subtype)
	}
	if result.Cost != nil {
		fact("Cost Claude Code reported (USD): %.4f", *result.Cost)
	}
	if result.Turns != nil {
		fact("Model turns: %d", *result.Turns)
	}
	if result.DurationMS != nil {
		fact("Duration Claude Code reported: %s", (time.Duration(*result.DurationMS) * time.Millisecond).Round(time.Second))
	}
}
