package pace

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestThePaceIsALineToTheReset(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	const lead = 6 * time.Hour // so the line rises for 162 hours
	for name, tc := range map[string]struct {
		used  float64
		left  time.Duration
		name  string
		mins  int64
		ahead bool
		want  string
	}{
		"behind the line":            {used: 40, left: 87 * time.Hour, name: "seven_day", want: "40.0% of the week's limit used, 50.0% planned by now and 0.0 points of slack, so the run works"},
		"ahead of the line":          {used: 51, left: 87 * time.Hour, name: "seven_day", ahead: true, want: "51.0% of the week's limit used, 50.0% planned by now and 0.0 points of slack, so the run ends before any work"},
		"on the line":                {used: 50, left: 87 * time.Hour, name: "seven_day", want: "so the run works"},
		"a new week":                 {used: 0, left: week, name: "seven_day", want: "0.0% planned by now and 0.0 points of slack, so the run works"},
		"the last hours take it all": {used: 99, left: 3 * time.Hour, name: "seven_day", want: "100.0% planned by now and 0.0 points of slack, so the run works"},
		"nothing left":               {used: 100, left: 3 * time.Hour, name: "seven_day", ahead: true, want: "ends before any work"},
		"Codex names the length":     {used: 51, left: 87 * time.Hour, name: "primary", mins: 10080, ahead: true, want: "ends before any work"},
		"only a shorter limit":       {used: 99, left: time.Hour, name: "five_hour", mins: 300, want: "could not be read, so the run works"},
		"a reset in the past":        {used: 100, left: -time.Hour, name: "seven_day", want: "could not be read, so the run works"},
		"more than there is":         {used: 125, left: 87 * time.Hour, name: "seven_day", want: "could not be read, so the run works"},
		"a reset too far away":       {used: 100, left: week + time.Hour, name: "seven_day", want: "could not be read, so the run works"},
	} {
		t.Run(name, func(t *testing.T) {
			var limits Limits
			limits.add(tc.name, &tc.used, now.Add(tc.left).Unix(), tc.mins)
			ahead, _, fact := Of(&limits, now, Week{Lead: lead})
			if ahead != tc.ahead || !strings.Contains(fact, tc.want) {
				t.Fatalf("ahead=%v %q, want ahead=%v %q", ahead, fact, tc.ahead, tc.want)
			}
		})
	}
	if ahead, _, _ := Of(&Limits{}, now, Week{Lead: lead}); ahead {
		t.Fatal("an unknown limit held a run back")
	}
}

// Codex reviews pull requests on the same plan, so the Engineer leaves it a share.
func TestAReserveKeepsAShareForOtherWork(t *testing.T) {
	now := time.Now()
	const lead = 6 * time.Hour
	for name, tc := range map[string]struct {
		used  float64
		left  time.Duration
		ahead bool
	}{
		"halfway, behind the lower line": {used: 44, left: 87 * time.Hour},
		"halfway, ahead of it":           {used: 46, left: 87 * time.Hour, ahead: true},
		"right before the last hours":    {used: 91, left: 6*time.Hour + time.Minute, ahead: true},
		"right before them, below it":    {used: 89, left: 6*time.Hour + time.Minute},
		"the last hours begin":           {used: 91, left: 6*time.Hour - time.Minute},
		"the last hours, nothing left":   {used: 100, left: 3 * time.Hour, ahead: true},
		"a new week":                     {used: 0, left: week},
	} {
		var limits Limits
		limits.add("primary", &tc.used, now.Add(tc.left).Unix(), 10080)
		if ahead, _, fact := Of(&limits, now, Week{Lead: lead, Reserve: 10}); ahead != tc.ahead {
			t.Errorf("%s: ahead=%v %q", name, ahead, fact)
		}
	}
}

// The answer to account/rateLimits/read names the plan's limit twice. The one
// under its own id counts.
func TestThePlansOwnLimitCounts(t *testing.T) {
	now := time.Now()
	resets := now.Add(87 * time.Hour).Unix()
	limit := func(id string, used int) string {
		return fmt.Sprintf(`{"limitId":%q,"primary":{"usedPercent":%d,"windowDurationMins":10080,"resetsAt":%d}}`, id, used, resets)
	}
	for name, tc := range map[string]struct {
		answer string
		want   string
	}{
		"both agree":           {`{"rateLimits":` + limit("codex", 90) + `,"rateLimitsByLimitId":{"codex":` + limit("codex", 90) + `}}`, "90.0% of"},
		"they disagree":        {`{"rateLimits":` + limit("codex", 90) + `,"rateLimitsByLimitId":{"codex":` + limit("codex", 10) + `}}`, "10.0% of"},
		"another limit first":  {`{"rateLimits":` + limit("premium", 90) + `,"rateLimitsByLimitId":{"codex":` + limit("codex", 10) + `,"premium":` + limit("premium", 90) + `}}`, "10.0% of"},
		"only under its id":    {`{"rateLimitsByLimitId":{"codex":` + limit("", 10) + `}}`, "10.0% of"},
		"its own one is empty": {`{"rateLimits":` + limit("codex", 90) + `,"rateLimitsByLimitId":{"codex":{"primary":null}}}`, "90.0% of"},
		"another limit alone":  {`{"rateLimits":` + limit("premium", 90) + `}`, "could not be read"},
	} {
		var limits Limits
		limits.ReadCodex(json.RawMessage(tc.answer))
		if _, _, fact := Of(&limits, now, Week{Lead: 6 * time.Hour}); !strings.Contains(fact, tc.want) {
			t.Errorf("%s: %q, want %q", name, fact, tc.want)
		}
	}
}

// The provider reset the week early: the same use is far behind the new line's
// end and ahead of its start, and only what the provider names now counts.
func TestAnEarlyResetMovesTheLine(t *testing.T) {
	now := time.Now()
	var limits Limits
	used := 80.0
	limits.add("seven_day", &used, now.Add(80*time.Hour).Unix(), 0)
	if ahead, _, _ := Of(&limits, now, Week{}); !ahead {
		t.Fatal("80% after half the week is ahead")
	}
	used = 1
	limits.add("seven_day", &used, now.Add(160*time.Hour).Unix(), 0)
	if ahead, _, _ := Of(&limits, now, Week{}); ahead {
		t.Fatal("the new week still used the old one's share")
	}
}

// A plan is shared with other work, so a run may be ahead of its line for a while,
// by less and less until the line's end.
func TestTheSlackShrinksToTheEndOfTheLine(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		used, slack float64
		left        time.Duration
		ahead       bool
		says        string
	}{
		"the week's start":              {used: 14, slack: 15, left: week, says: "15.0 points of slack"},
		"the week's start, too much":    {used: 16, slack: 15, left: week, ahead: true},
		"halfway, within half of it":    {used: 57, slack: 15, left: 87 * time.Hour, says: "7.5 points of slack"},
		"halfway, beyond it":            {used: 58, slack: 15, left: 87 * time.Hour, ahead: true},
		"halfway without any":           {used: 51, left: 87 * time.Hour, ahead: true, says: "0.0 points of slack"},
		"the line's end":                {used: 99.9, slack: 15, left: 6 * time.Hour, says: "0.0 points of slack"},
		"after it, but nothing is left": {used: 100, slack: 15, left: time.Hour, ahead: true},
	} {
		var limits Limits
		limits.add("seven_day", &tc.used, now.Add(tc.left).Unix(), 0)
		if ahead, _, fact := Of(&limits, now, Week{Lead: 6 * time.Hour, Slack: tc.slack}); ahead != tc.ahead || !strings.Contains(fact, tc.says) {
			t.Errorf("%s: ahead=%t %q", name, ahead, fact)
		}
	}
	var limits Limits
	used := 92.0
	limits.add("primary", &used, now.Add(7*time.Hour).Unix(), 10080)
	if ahead, _, _ := Of(&limits, now, Week{Lead: 6 * time.Hour, Reserve: 10, Slack: 15}); !ahead {
		t.Error("the slack used the reserve before the last hours")
	}
}

// A week that is to be used up days before its reset still leaves the reserve free until
// the last hours.
func TestALongLeadKeepsTheReserve(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		left  time.Duration
		used  float64
		ahead bool
	}{
		{71 * time.Hour, 94, false},
		{71 * time.Hour, 96, true},
		{7 * time.Hour, 96, true},
		{5 * time.Hour, 96, false},
		{5 * time.Hour, 100, true},
	} {
		limits := Limits{windows: map[string]Window{"seven_day": {Name: "seven_day", Used: tc.used, Resets: now.Add(tc.left)}}}
		if ahead, _, fact := Of(&limits, now, Week{Lead: 72 * time.Hour, Reserve: 5, Slack: 15}); ahead != tc.ahead {
			t.Errorf("%s before the reset with %.0f%% used: ahead=%t, want %t: %s", tc.left, tc.used, ahead, tc.ahead, fact)
		}
	}
}

func TestTheWeekIsASettingOfTheSchedule(t *testing.T) {
	for _, tc := range []struct {
		lead, reserve, slack string
		want                 Week
		valid                bool
	}{
		{lead: "6h", want: Week{Lead: 6 * time.Hour}, valid: true},
		{lead: "0s", want: Week{}, valid: true},
		{lead: "72h", reserve: "5", slack: "12.5", want: Week{Lead: 72 * time.Hour, Reserve: 5, Slack: 12.5}, valid: true},
		{lead: ""}, {lead: "soon"}, {lead: "-1s"}, {lead: "168h"},
		{lead: "6h", reserve: "100"}, {lead: "6h", reserve: "-1"}, {lead: "6h", reserve: "NaN"}, {lead: "6h", reserve: "much"},
		{lead: "6h", slack: "100"}, {lead: "6h", slack: "-1"}, {lead: "6h", slack: "NaN"}, {lead: "6h", slack: "much"},
	} {
		got, err := ParseWeek(tc.lead, tc.reserve, tc.slack)
		if got != tc.want || (err == nil) != tc.valid {
			t.Errorf("lead %q, reserve %q, slack %q: got %+v, %v", tc.lead, tc.reserve, tc.slack, got, err)
		}
	}
}

// A run far enough behind its line is quicker for more of the plan.
func TestOnlyARunFarBehindItsPaceIsFast(t *testing.T) {
	for _, tc := range []struct {
		setting string
		room    float64
		fast    bool
		says    string
	}{
		{"10", 25, true, "Speed: the fast tier, "},
		{"10", 10, true, "Speed: the fast tier, "},
		{"10", 5, false, "Speed: the ordinary tier"},
		{"10", 0, false, "Speed: the ordinary tier"}, // also when the week could not be read
		{"", 25, false, ""},
		{"soon", 25, false, "the setting is not valid"},
		{"NaN", 25, false, "the setting is not valid"},
		{"0", 25, false, "the setting is not valid"},
		{"100", 100, false, "the setting is not valid"},
	} {
		if fast, fact := Fast(tc.setting, tc.room); fast != tc.fast || !strings.Contains(fact, tc.says) || (tc.says == "" && fact != "") {
			t.Errorf("setting %q, room %v: fast=%t %q", tc.setting, tc.room, fast, fact)
		}
	}
}

func TestCodexIsAskedForItsLimits(t *testing.T) {
	const server = `while IFS= read -r request; do case "$request" in
		*rateLimits/read*) printf '%s\n' '{"id":1,"result":{}}' '{"id":2,"method":"a request of its own"}' '{"id":2,"result":{"rateLimits":{"limitId":"codex","primary":{"usedPercent":40,"windowDurationMins":10080,"resetsAt":1798700400}}}}' ;;
	esac; done`
	var limits Limits
	AskCodex(t.Context(), []string{"sh", "-ec", server}, &limits)
	if got, want := limits.Line(), "[lane] the plan's week is 40.0% used and ends 2026-12-31T07:00:00Z"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// Codex that cannot answer, answers with an error or never answers leaves the limits unknown.
func TestCodexWithoutAnAnswerStaysUnknown(t *testing.T) {
	previous := limitsTime
	limitsTime = 300 * time.Millisecond
	t.Cleanup(func() { limitsTime = previous })
	for name, args := range map[string][]string{
		"is missing": {"/nowhere/codex"},
		"ends":       {"sh", "-c", `exit 1`},
		"refuses":    {"sh", "-c", `printf '%s\n' '{"id":1,"result":{}}' '{"id":2,"error":{"code":-32600,"message":"chatgpt authentication required"}}'; cat >/dev/null`},
		"silent":     {"sh", "-c", `exec sleep 20`},
		"no JSON":    {"sh", "-c", `echo hello; cat >/dev/null`},
	} {
		t.Run(name, func(t *testing.T) {
			var limits Limits
			begun := time.Now()
			AskCodex(t.Context(), args, &limits)
			if ahead, room, fact := Of(&limits, time.Now(), Week{}); ahead || room != 0 || !strings.Contains(fact, "could not be read") || limits.Line() != "" {
				t.Fatalf("ahead=%t room=%v %q", ahead, room, fact)
			}
			if time.Since(begun) > 5*time.Second {
				t.Fatal("the question held up the run")
			}
		})
	}
}
