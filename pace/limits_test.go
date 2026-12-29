package pace

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestUsageLimitsAreReadFromWhatTheProviderSaid(t *testing.T) {
	const words = "Usage limit, in the provider's words: "
	week := `{"status":"allowed","rateLimitType":"seven_day","utilization":0.415,"resetsAt":1798700400}`
	both := `{"status":"allowed","resetsAt":1798300800,"rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":0.02,"resetsAt":1798300800},"seven_day":{"utilization":0.415,"resetsAt":1798700400}}}`
	bare := `{"status":"allowed","resetsAt":1798300800,"rateLimitType":"five_hour"}`
	odd := `{"unifiedWindows":[1]}`
	for name, tc := range map[string]struct {
		claude, codex []string
		want          []string
	}{
		"nothing said": {},
		"Claude's week": {claude: []string{week}, want: []string{
			"Usage limit seven_day: 41.5% used, resets 2026-12-31T07:00:00Z", words + week}},
		"both of Claude's windows": {claude: []string{both}, want: []string{
			"Usage limit five_hour: 2.0% used, resets 2026-12-26T16:00:00Z",
			"Usage limit seven_day: 41.5% used, resets 2026-12-31T07:00:00Z", words + both}},
		"no share is not a share of zero": {claude: []string{bare}, want: []string{words + bare}},
		"a later event without the week keeps it": {claude: []string{week, bare}, want: []string{
			"Usage limit seven_day: 41.5% used, resets 2026-12-31T07:00:00Z", words + bare}},
		"an unknown form is shown": {claude: []string{odd}, want: []string{words + odd}},
		"Codex, the last word counts": {codex: []string{
			`{"rateLimits":{"limitId":"codex","primary":{"usedPercent":8,"windowDurationMins":10080,"resetsAt":1798700400}}}`,
			`{"rateLimits":{"limitId":"codex","primary":{"usedPercent":10,"windowDurationMins":10080,"resetsAt":1798700400},"secondary":null}}`,
			`{"rateLimits":{"limitId":"codex","primary":null}}`,
		}, want: []string{"Usage limit primary of 10080 minutes: 10.0% used, resets 2026-12-31T07:00:00Z"}},
		"Codex in milliseconds": {codex: []string{`{"rateLimits":{"primary":{"usedPercent":0,"resetsAt":1798700400000}}}`},
			want: []string{"Usage limit primary: 0.0% used, resets 2026-12-31T07:00:00Z"}},
		"another model's own limit": {codex: []string{`{"rateLimits":{"limitId":"other","primary":{"usedPercent":99,"resetsAt":1798700400}}}`}},
	} {
		t.Run(name, func(t *testing.T) {
			var limits Limits
			for _, info := range tc.claude {
				limits.ReadClaude(json.RawMessage(info))
			}
			for _, params := range tc.codex {
				limits.ReadCodex(json.RawMessage(params))
			}
			if got := limits.Facts(); !slices.Equal(got, tc.want) {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestAProvidersWordsStayOneShortLine(t *testing.T) {
	var limits Limits
	limits.ReadClaude(json.RawMessage(`{"note":"a\n\n## Final message ` + strings.Repeat("x", 2*maxLimitText) + `"}`))
	lines := limits.Facts()
	if len(lines) != 1 || strings.Contains(lines[0], "\n") || len(lines[0]) > maxLimitText+60 {
		t.Fatalf("got %d lines, the first %d bytes long", len(lines), len(lines[0]))
	}
}

func TestALimitThatStartedAgainIsNotUsed(t *testing.T) {
	now := time.Now()
	limits := &Limits{windows: map[string]Window{
		"five_hour": {Used: 99, Resets: now.Add(-time.Minute)},
		"seven_day": {Used: 95, Resets: now.Add(time.Hour)},
	}}
	if !limits.Used(95, now) || limits.Used(96, now) || new(Limits).Used(0, now) {
		t.Fatal("the share that is used is not right")
	}
}
