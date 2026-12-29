package runlog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
)

// Tokens are the tokens of a run and its subagents. The input read from and
// written to the provider's cache is counted apart from the rest of the input.
type Tokens struct {
	Input   int64 `json:"input"`
	Cached  int64 `json:"cached"`
	Written int64 `json:"written"`
	Output  int64 `json:"output"`
}

var claudeModelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@\[\]-]{0,127}$`)

// ClaudeUsage reads the models and tokens of the whole run, subagents included,
// from Claude Code's terminal result. Claude Code counts a session from its
// start, so a resumed one would claim its earlier turns' tokens: it names its
// models alone. A part of the figures would mislead, so it is all of them or none.
func ClaudeUsage(terminal []byte, resumed bool) (models []string, tokens *Tokens) {
	var result struct {
		Models map[string]struct {
			Input   *int64 `json:"inputTokens"`
			Cached  *int64 `json:"cacheReadInputTokens"`
			Written *int64 `json:"cacheCreationInputTokens"`
			Output  *int64 `json:"outputTokens"`
		} `json:"modelUsage"`
	}
	if json.Unmarshal(bytes.TrimSpace(terminal), &result) != nil || len(result.Models) == 0 {
		return nil, nil
	}
	var sum Tokens
	whole := !resumed
	for _, name := range slices.Sorted(maps.Keys(result.Models)) {
		if !claudeModelName.MatchString(name) {
			name = "unknown"
		}
		models = append(models, name)
	}
	for _, used := range result.Models {
		if used.Input == nil || used.Cached == nil || used.Written == nil || used.Output == nil ||
			min(*used.Input, *used.Cached, *used.Written, *used.Output) < 0 {
			whole = false
			break
		}
		sum.Input += *used.Input
		sum.Cached += *used.Cached
		sum.Written += *used.Written
		sum.Output += *used.Output
	}
	if !whole {
		return models, nil
	}
	return models, &sum
}

// codexCounts are the tokens of one model call, or of several. Codex counts the
// input read from and written to the provider's cache as part of the input.
type codexCounts struct {
	InputTokens, CachedInputTokens, CacheWriteInputTokens, OutputTokens int64
}

type codexTurnKey struct{ thread, turn string }

// CodexTokens adds up the calls of the threads of one app-server process. Codex
// reports a thread's total, which spans its earlier turns, and its last call: the
// calls are what belongs to this turn, as kagent counts them too.
type CodexTokens struct {
	used map[codexTurnKey]codexCounts
	seen map[string]codexCounts
	// partial are the turns with a report that left out its last call.
	partial map[codexTurnKey]bool
}

// Read adds one thread/tokenUsage/updated notification.
func (t *CodexTokens) Read(params json.RawMessage) {
	var update struct {
		ThreadID, TurnID string
		TokenUsage       struct {
			Total codexCounts
			Last  *codexCounts
		}
	}
	if json.Unmarshal(params, &update) != nil || update.ThreadID == "" {
		return
	}
	// Codex repeats a report when something else about the thread changed.
	total, last := update.TokenUsage.Total, update.TokenUsage.Last
	if total == (codexCounts{}) || t.seen[update.ThreadID] == total {
		return
	}
	if t.used == nil {
		t.used, t.seen, t.partial = map[codexTurnKey]codexCounts{}, map[string]codexCounts{}, map[codexTurnKey]bool{}
	}
	t.seen[update.ThreadID] = total
	key := codexTurnKey{update.ThreadID, update.TurnID}
	if last == nil {
		t.partial[key] = true
		return
	}
	sum := t.used[key]
	sum.InputTokens += last.InputTokens
	sum.CachedInputTokens += last.CachedInputTokens
	sum.CacheWriteInputTokens += last.CacheWriteInputTokens
	sum.OutputTokens += last.OutputTokens
	t.used[key] = sum
}

// Sum is the tokens of a turn and its subagents, or nil when the root or a
// subagent reported none: a sum with a part missing would make a turn look
// cheaper than it was. A resumed root thread reports its earlier turn first, which
// is left out.
func (t *CodexTokens) Sum(root, turn string, children []string) *Tokens {
	ours := func(key codexTurnKey) bool {
		if key.thread == root {
			return key.turn == turn
		}
		return slices.Contains(children, key.thread)
	}
	for key := range t.partial {
		if ours(key) {
			return nil
		}
	}
	var sum codexCounts
	counted := map[string]bool{}
	for key, used := range t.used {
		if !ours(key) {
			continue
		}
		counted[key.thread] = true
		sum.InputTokens += used.InputTokens
		sum.CachedInputTokens += used.CachedInputTokens
		sum.CacheWriteInputTokens += used.CacheWriteInputTokens
		sum.OutputTokens += used.OutputTokens
	}
	if !counted[root] || slices.ContainsFunc(children, func(child string) bool { return !counted[child] }) {
		return nil
	}
	input := sum.InputTokens - sum.CachedInputTokens - sum.CacheWriteInputTokens
	if min(input, sum.CachedInputTokens, sum.CacheWriteInputTokens, sum.OutputTokens) < 0 {
		return nil
	}
	return &Tokens{Input: input, Cached: sum.CachedInputTokens, Written: sum.CacheWriteInputTokens, Output: sum.OutputTokens}
}

// Line is the transcript's line on the tokens of a turn, or "" when they are not
// known.
func (t *Tokens) Line() string {
	if t == nil {
		return ""
	}
	return fmt.Sprintf("[lane] this turn used %d input, %d cached, %d written, %d output tokens",
		t.Input, t.Cached, t.Written, t.Output)
}
