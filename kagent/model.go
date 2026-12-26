package kagent

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/devantler-tech/kturbine/cascade"
)

// alone goes with every prompt of a lane without sub-agents.
const alone = "\n\nWork alone: do not use the tools Agent, Task, Skill or Workflow. The session ends at the first use."

// helpers are the tools of Claude Code that can bring in another model unseen. A
// skill can start a sub-agent too.
var helpers = []string{"Agent", "Task", "Skill", "Workflow"}

// The harness writes these lines itself, from what the provider answered. An agent
// can add one, but not take the harness's away, and every one of them has to fit.
var (
	served = regexp.MustCompile(`(?m)^\[lane\] (?:this turn was served by|this reply is served by|the run starts on) (.+)$`)
	why    = regexp.MustCompile(` \(.*\)$`)
	// A provider may answer with the dated name of the same model.
	dated = regexp.MustCompile(`^-(\d{8}|\d{4}-\d{2}-\d{2})$`)
)

var claude = regexp.MustCompile(`(?i)claude|opus|sonnet|haiku`)

// Claude says if this is a Claude model, by its full or its short name.
func Claude(model string) bool { return claude.MatchString(model) }

// fits returns an error if the session is not what the settings say.
func (c *Client) fits(t a2aTask, step cascade.Step) error {
	if err := t.only(step.Model); err != nil {
		return err
	}
	if !c.Alone[step.Lane] {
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
		if len(p.Data) != 0 && json.Unmarshal(p.Data, &tool) == nil && slices.Contains(helpers, tool.Name) {
			return fmt.Errorf("the Agent used the tool %s, and sub-agents are off", tool.Name)
		}
	}
	return nil
}

// models lists what the harness says has answered so far. What the engine sent and
// what tools returned does not count.
func (t a2aTask) models() []string {
	texts := []string{text(t.Status.Message.Parts)}
	for _, m := range t.History {
		if m.Role == "ROLE_AGENT" {
			texts = append(texts, text(m.Parts))
		}
	}
	for _, a := range t.Artifacts {
		texts = append(texts, text(a.Parts))
	}
	var models []string
	for _, line := range served.FindAllStringSubmatch(strings.Join(texts, "\n"), -1) {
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
