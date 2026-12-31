package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

type chatPolicy struct {
	Suite        string            `json:"suite"`
	Cases        map[string]string `json:"cases"`
	Critical     []string          `json:"critical"`
	MinCorrect   int               `json:"minCorrect"`
	MaxP95Millis int64             `json:"maxP95Millis"`
	// Input, cached input, cache writes and output. Use the same unit across models.
	Models map[string][]int64 `json:"models"`
}

// chatCount is one measured token count. A missing measurement must not read as zero.
type chatCount int64

func (c *chatCount) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return errors.New("a token count is missing")
	}
	var n int64
	err := json.Unmarshal(data, &n)
	*c = chatCount(n)
	return err
}

type chatSample struct {
	ID     string      `json:"id"`
	Topic  string      `json:"topic"`
	Millis int64       `json:"millis"`
	Tokens []chatCount `json:"tokens"`
}

type chatReport struct {
	Suite   string       `json:"suite"`
	Model   string       `json:"model"`
	Results []chatSample `json:"results"`
}

type chatScore struct {
	Model          string `json:"model"`
	Correct        int    `json:"correct"`
	CriticalMisses int    `json:"criticalMisses"`
	P95Millis      int64  `json:"p95Millis"`
	Units          int64  `json:"units"`
	Eligible       bool   `json:"eligible"`
}

func (p chatPolicy) check() error {
	if p.Suite == "" || len(p.Cases) < 20 || len(p.Cases) > 10000 || p.MinCorrect < 1 || p.MinCorrect > len(p.Cases) || p.MaxP95Millis < 1 || len(p.Models) == 0 {
		return errors.New("supply a named chat suite with 20 to 10000 cases, models and reachable thresholds")
	}
	topics := make(map[string]bool)
	for id, label := range p.Cases {
		if id == "" || label == "" {
			return errors.New("each chat case needs an ID and expected topic")
		}
		topics[label] = true
	}
	// A policy that forgot the list must not pass as one without critical topics.
	if p.Critical == nil {
		return errors.New("list the critical topics, or use [] when there are none")
	}
	for _, label := range p.Critical {
		if !topics[label] {
			return errors.New("each critical topic must have a test case")
		}
	}
	for model, weights := range p.Models {
		if model == "" || len(weights) != 4 || slices.Min(weights) < 1 || slices.Max(weights) > 1000000 {
			return errors.New("each model needs four positive weights up to 1000000")
		}
	}
	return nil
}

// Cases and critical topics come from the reviewed policy, never the candidate.
// Require a result and measured usage for every case, including mistakes.
func (p chatPolicy) score(r chatReport) (chatScore, error) {
	weights, ok := p.Models[r.Model]
	if !ok || r.Suite != p.Suite || len(r.Results) != len(p.Cases) {
		return chatScore{}, errors.New("check the report model, suite and case count")
	}
	s := chatScore{Model: r.Model}
	seen := make(map[string]bool)
	var times []int64
	for _, sample := range r.Results {
		want, ok := p.Cases[sample.ID]
		if !ok || seen[sample.ID] || sample.Topic == "" || sample.Millis < 1 {
			return chatScore{}, errors.New("supply each case once with a topic and a positive elapsed time")
		}
		seen[sample.ID] = true
		// These bounds also keep the weighted sum within int64 for the largest suite.
		if len(sample.Tokens) != 4 || slices.Min(sample.Tokens) < 0 || slices.Max(sample.Tokens) > 10000000 || sample.Tokens[0]+sample.Tokens[1] == 0 || sample.Tokens[3] == 0 {
			return chatScore{}, errors.New("each case needs valid input and output token counts")
		}
		for i, n := range sample.Tokens {
			s.Units += int64(n) * weights[i]
		}
		if sample.Topic == want {
			s.Correct++
		} else if slices.Contains(p.Critical, want) {
			s.CriticalMisses++
		}
		times = append(times, sample.Millis)
	}
	slices.Sort(times)
	s.P95Millis = times[(95*len(times)-1)/100]
	s.Eligible = s.CriticalMisses == 0 && s.Correct >= p.MinCorrect && s.P95Millis <= p.MaxP95Millis
	return s, nil
}

func chatValue(args []string, out io.Writer) error {
	if len(args) < 2 {
		return errors.New("chat-value needs a policy and at least one report")
	}
	var p chatPolicy
	if err := read(args[0], &p); err != nil {
		return err
	}
	if err := p.check(); err != nil {
		return err
	}
	var scores []chatScore
	seen := map[string]bool{}
	for _, path := range args[1:] {
		var r chatReport
		if err := read(path, &r); err != nil {
			return err
		}
		if seen[r.Model] {
			return errors.New("supply only one report per model")
		}
		seen[r.Model] = true
		score, err := p.score(r)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		scores = append(scores, score)
	}
	slices.SortFunc(scores, func(a, b chatScore) int {
		if a.Eligible != b.Eligible {
			if a.Eligible {
				return -1
			}
			return 1
		}
		// Equal correct counts make the lower total also the lower cost per correct answer.
		return cmp.Or(cmp.Compare(b.Correct, a.Correct), cmp.Compare(a.P95Millis, b.P95Millis), cmp.Compare(a.Units, b.Units), cmp.Compare(a.Model, b.Model))
	})
	if !scores[0].Eligible {
		var why strings.Builder
		for _, s := range scores {
			fmt.Fprintf(&why, "\n  %s: %d of %d correct, %d critical wrong, 95%% within %d ms", s.Model, s.Correct, len(p.Cases), s.CriticalMisses, s.P95Millis)
		}
		return fmt.Errorf("no model met the chat requirements: at least %d correct, no critical topic wrong, 95%% within %d ms%s", p.MinCorrect, p.MaxP95Millis, why.String())
	}
	return json.NewEncoder(out).Encode(struct {
		Suite  string      `json:"suite"`
		Winner string      `json:"winner"`
		Scores []chatScore `json:"scores"`
	}{p.Suite, scores[0].Model, scores})
}
