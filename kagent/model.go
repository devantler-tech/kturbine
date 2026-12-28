package kagent

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
)

// alone goes with every prompt of a lane without sub-agents.
const alone = "\n\nWork alone: do not use the tools Agent, Task, Skill or Workflow. The session ends at the first use."

// helpers are the tools of Claude Code that can bring in another model unseen. A
// skill can start a sub-agent too.
var helpers = []string{"Agent", "Task", "Skill", "Workflow"}

// web are the tools that open or search the web at the provider, where no network rule sees it.
var web = []string{"WebFetch", "WebSearch", "web_search"}

var errOff = errors.New("which is off here")

// Unknown is what the harness writes when it can't tell the reasoning level. No step may ask for it.
const Unknown = "unknown"

// The harness writes these lines itself, from what the provider answered. An agent
// can add one, but not take the harness's away, and every one of them has to fit.
var (
	served = regexp.MustCompile(`(?m)^\[lane\] (?:this turn was served by|this reply is served by|the run starts on) (.+)$`)
	why    = regexp.MustCompile(` \(.*\)$`)
	level  = regexp.MustCompile(`(?m)^\[lane\] this turn ran at (.+) effort$`)
	count  = regexp.MustCompile(`(?m)^\[lane\] this turn used (\d+) input, (\d+) cached, (\d+) written, (\d+) output tokens$`)
	week   = regexp.MustCompile(`(?m)^\[lane\] the plan's week is (\d+(?:\.\d+)?)% used and ends (\S+)$`)
	// A provider may answer with the dated name of the same model.
	dated = regexp.MustCompile(`^-(\d{8}|\d{4}-\d{2}-\d{2})$`)
)

var claude = regexp.MustCompile(`(?i)claude|opus|sonnet|haiku`)

// Claude says if this is a Claude model, by its full or its short name.
func Claude(model string) bool { return claude.MatchString(model) }

// fits returns an error if the session is not what the settings say, or used a tool that is off.
func fits(t a2aTask, step cascade.Step, off []string) error {
	if err := t.only(step.Model); err != nil {
		return err
	}
	for _, got := range t.efforts() {
		if got != step.Effort {
			return fmt.Errorf("the settings say %s effort, but it ran at %s", step.Effort, got)
		}
	}
	if len(off) == 0 {
		return nil
	}
	parts := slices.Clone(t.Status.Message.Parts)
	for _, m := range t.History {
		if m.Role == "ROLE_AGENT" {
			parts = append(parts, m.Parts...)
		}
	}
	for _, a := range t.Artifacts {
		parts = append(parts, a.Parts...)
	}
	for _, p := range parts {
		var tool struct {
			Name string `json:"name"`
		}
		if len(p.Data) != 0 && json.Unmarshal(p.Data, &tool) == nil && slices.Contains(off, tool.Name) {
			return fmt.Errorf("the Agent used the tool %s, %w", tool.Name, errOff)
		}
	}
	return nil
}

// said returns the lines the harness marked as its own. An agent can write one too. What
// the engine sent and what tools returned does not count. A session can be very long, so
// this is a plain search, and only what it finds is looked at more closely.
func (t a2aTask) said() string {
	texts := []string{text(t.Status.Message.Parts)}
	for _, m := range t.History {
		if m.Role == "ROLE_AGENT" {
			texts = append(texts, text(m.Parts))
		}
	}
	for _, a := range t.Artifacts {
		texts = append(texts, text(a.Parts))
	}
	const mark = "[lane] "
	var lines strings.Builder
	for _, text := range texts {
		for {
			at := strings.Index(text, mark)
			if at < 0 {
				break
			}
			line, rest, _ := strings.Cut(text[at:], "\n")
			if at == 0 || text[at-1] == '\n' {
				lines.WriteString(line + "\n")
			}
			text = rest
		}
	}
	return lines.String()
}

// efforts lists the reasoning levels the harness says it has run at so far.
func (t a2aTask) efforts() []string {
	var levels []string
	for _, line := range level.FindAllStringSubmatch(t.said(), -1) {
		levels = append(levels, line[1])
	}
	return levels
}

// tokens returns what the session used, or nothing unless exactly one line says it. A
// session is one turn, so with a second line one of them is not the harness's.
func (t a2aTask) tokens() *cascade.Tokens {
	lines := count.FindAllStringSubmatch(t.said(), -1)
	if len(lines) != 1 {
		return nil
	}
	var n [4]int64
	for i := range n {
		var err error
		if n[i], err = strconv.ParseInt(lines[0][i+1], 10, 64); err != nil {
			return nil
		}
	}
	return &cascade.Tokens{Input: n[0], Cached: n[1], Written: n[2], Output: n[3], Week: t.week()}
}

// week returns what the harness says is used of the plan's week, or nothing if it does not say it
// exactly once. An agent that adds such a line only hides the figure.
func (t a2aTask) week() *cascade.Week {
	lines := week.FindAllStringSubmatch(t.said(), -1)
	if len(lines) != 1 {
		return nil
	}
	used, err := strconv.ParseFloat(lines[0][1], 64)
	resets, late := time.Parse(time.RFC3339, lines[0][2])
	if err != nil || late != nil || used > 100 {
		return nil
	}
	return &cascade.Week{Used: used, Resets: resets}
}

// models lists what the harness says has answered so far.
func (t a2aTask) models() []string {
	var models []string
	for _, line := range served.FindAllStringSubmatch(t.said(), -1) {
		models = append(models, strings.Split(why.ReplaceAllString(strings.TrimSpace(line[1]), ""), ", ")...)
	}
	return models
}

// only returns an error if any other model than the wanted one has answered.
func (t a2aTask) only(want string) error {
	for _, got := range t.models() {
		if rest, same := strings.CutPrefix(got, want); !same || rest != "" && !dated.MatchString(rest) {
			return fmt.Errorf("the settings say model %s, but %s answered", want, got)
		}
	}
	return nil
}
