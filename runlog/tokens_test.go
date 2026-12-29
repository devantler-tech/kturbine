package runlog

import (
	"fmt"
	"reflect"
	"testing"
)

func TestCodexCountsTheTokensOfThisTurnOnly(t *testing.T) {
	update := func(thread, turn string, total int, last [4]int) string {
		return fmt.Sprintf(`{"threadId":%q,"turnId":%q,"tokenUsage":{"total":{"inputTokens":%d},"last":{"inputTokens":%d,"cachedInputTokens":%d,"cacheWriteInputTokens":%d,"outputTokens":%d,"reasoningOutputTokens":1}}}`,
			thread, turn, total, last[0], last[1], last[2], last[3])
	}
	first := update("root", "main", 100, [4]int{100, 80, 5, 7})
	second := update("root", "main", 250, [4]int{150, 100, 0, 3})
	for name, tc := range map[string]struct {
		updates  []string
		children []string
		want     string
	}{
		"two calls":                  {[]string{first, second}, nil, "[lane] this turn used 65 input, 180 cached, 5 written, 10 output tokens"},
		"a repeated report":          {[]string{first, first, second, second}, nil, "[lane] this turn used 65 input, 180 cached, 5 written, 10 output tokens"},
		"an earlier turn":            {[]string{update("root", "before", 50, [4]int{50, 0, 0, 9}), first}, nil, "[lane] this turn used 15 input, 80 cached, 5 written, 7 output tokens"},
		"a subagent":                 {[]string{first, update("child", "fork", 10, [4]int{10, 4, 0, 2})}, []string{"child"}, "[lane] this turn used 21 input, 84 cached, 5 written, 9 output tokens"},
		"a subagent without figures": {[]string{first}, []string{"child"}, ""},
		"only a subagent's":          {[]string{update("child", "fork", 10, [4]int{10, 4, 0, 2})}, []string{"child"}, ""},
		"another run's":              {[]string{first, update("other", "fork", 10, [4]int{10, 4, 0, 2})}, nil, "[lane] this turn used 15 input, 80 cached, 5 written, 7 output tokens"},
		"a call without figures":     {[]string{first, `{"threadId":"root","turnId":"main","tokenUsage":{"total":{"inputTokens":250}}}`}, nil, ""},
		"another run's without them": {[]string{first, `{"threadId":"other","turnId":"main","tokenUsage":{"total":{"inputTokens":250},"last":null}}`}, nil, "[lane] this turn used 15 input, 80 cached, 5 written, 7 output tokens"},
		"nothing reported":           {nil, nil, ""},
		"an empty report":            {[]string{update("root", "main", 0, [4]int{})}, nil, ""},
		"more cached than sent":      {[]string{update("root", "main", 5, [4]int{5, 9, 0, 1})}, nil, ""},
		"not a report":               {[]string{`[]`, `{"tokenUsage":{}}`}, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var tokens CodexTokens
			for _, params := range tc.updates {
				tokens.Read([]byte(params))
			}
			if got := tokens.Sum("root", "main", tc.children).Line(); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClaudeCountsTheTokensOfTheWholeRunOrNone(t *testing.T) {
	used := `{"modelUsage":{"model-b":{"inputTokens":1,"cacheReadInputTokens":2,"cacheCreationInputTokens":3,"outputTokens":4},` +
		`"model-a[1m]":{"inputTokens":10,"cacheReadInputTokens":20,"cacheCreationInputTokens":30,"outputTokens":40}}}`
	both := []string{"model-a[1m]", "model-b"}
	for name, tc := range map[string]struct {
		terminal string
		resumed  bool
		models   []string
		tokens   *Tokens
	}{
		"whole":           {used + "\n", false, both, &Tokens{Input: 11, Cached: 22, Written: 33, Output: 44}},
		"resumed":         {used, true, both, nil},
		"a part":          {`{"modelUsage":{"model-a":{"inputTokens":10}}}`, false, []string{"model-a"}, nil},
		"less than none":  {`{"modelUsage":{"model-a":{"inputTokens":-1,"cacheReadInputTokens":2,"cacheCreationInputTokens":3,"outputTokens":4}}}`, false, []string{"model-a"}, nil},
		"an odd model":    {`{"modelUsage":{"what a run wrote":{}}}`, false, []string{"unknown"}, nil},
		"no figures":      {`{"modelUsage":null}`, false, nil, nil},
		"not a result":    {"words", false, nil, nil},
		"an empty result": {"", false, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			models, tokens := ClaudeUsage([]byte(tc.terminal), tc.resumed)
			if !reflect.DeepEqual(models, tc.models) || !reflect.DeepEqual(tokens, tc.tokens) {
				t.Fatalf("got %v and %+v, want %v and %+v", models, tokens, tc.models, tc.tokens)
			}
		})
	}
}
