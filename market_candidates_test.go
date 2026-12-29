package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const marketRulesFixture = `{
	"inUse": [{"provider":"home","model":"today"}],
	"avoid": [{"provider":"never"},{"provider":"home","model":"refused"}],
	"plans": ["home"],
	"reviewed": ["known"],
	"contextTokens": 100000,
	"paidAsInput": {"home":["cached","written"],"known":["cached","written"],"strange":["cached","written"],"never":["cached","written"]},
	"tokens": {"input":100,"cached":1000,"written":100,"output":100},
	"saving": 0.2
}`

// marketEntry is a model that can do the work. A task costs input*1200 + output*100 with these rules.
func marketEntry(provider, model string, input, output float64, more string) string {
	return fmt.Sprintf(`{"provider":%q,"model":%q,"prices":{"input":%g,"output":%g},"toolCalling":true,"reasoning":true,"contextTokens":200000%s}`,
		provider, model, input, output, more)
}

func chooseFrom(t *testing.T, rules string, entries ...string) (marketChoice, error) {
	t.Helper()
	dir := t.TempDir()
	rulesPath := writeMarketFixture(t, dir, "rules.json", rules)
	catalog := writeMarketFixture(t, dir, "catalog.json", "["+strings.Join(entries, ",")+"]")
	var out bytes.Buffer
	if err := command(t.Context(), []string{"market-candidates", rulesPath, catalog}, &out, nil); err != nil {
		return marketChoice{}, err
	}
	var choice marketChoice
	return choice, json.Unmarshal(out.Bytes(), &choice)
}

func candidateNames(candidates []marketCandidate) []string {
	names := []string{}
	for _, candidate := range candidates {
		names = append(names, candidate.name())
	}
	return names
}

func TestMarketCandidatesAreSortedIntoGroups(t *testing.T) {
	choice, err := chooseFrom(t, marketRulesFixture,
		marketEntry("home", "today", 10, 50, `,"releasedOn":"2026-06"`), // 17,000 for a task
		marketEntry("home", "cheaper", 8, 40, ""),                       // 13,600: exactly 20 % less
		marketEntry("home", "nearly", 8, 41, ""),                        // 13,700
		marketEntry("home", "newer", 10, 50, `,"releasedOn":"2026-12-01"`),
		marketEntry("home", "newer-dearer", 10, 51, `,"releasedOn":"2026-12-01"`),
		marketEntry("home", "refused", 1, 1, ""),
		marketEntry("known", "cheap", 1, 5, ""),
		marketEntry("known", "newer", 10, 50, `,"releasedOn":"2026-12-01"`),
		marketEntry("strange", "cheapest", 1, 4, ""),
		marketEntry("never", "cheap", 1, 1, ""),
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateNames(choice.Test); !slices.Equal(got, []string{"home/cheaper", "home/newer"}) {
		t.Errorf("wrong tests: %v", got)
	}
	if got := candidateNames(choice.Recommend); !slices.Equal(got, []string{"strange/cheapest", "known/cheap"}) {
		t.Fatalf("wrong recommendations: %v", got)
	}
	if got := choice.Recommend[0].Needs; len(got) != 2 {
		t.Errorf("a provider nobody has read the terms of needs a review and a key: %v", got)
	}
	if got := choice.Recommend[1].Needs; len(got) != 1 {
		t.Errorf("a reviewed provider only needs a key: %v", got)
	}
	want := []string{"home/refused", "never/cheap", "home/nearly", "known/newer", "home/newer-dearer"}
	if got := candidateNames(choice.Rejected); !slices.Equal(got, want) {
		t.Errorf("wrong rejections: %v", got)
	}
	if len(choice.Warnings) != 0 {
		t.Errorf("unexpected warnings: %v", choice.Warnings)
	}
}

func TestMarketCandidatesRecommendOneSellerPerCanonicalModel(t *testing.T) {
	rules := strings.Replace(marketRulesFixture, `"reviewed": ["known"]`, `"reviewed": ["known","seller"]`, 1)
	rules = strings.Replace(rules, `"known":["cached","written"]`, `"known":["cached","written"],"seller":["cached","written"],"maker":["cached","written"]`, 1)
	const shared = `,"canonicalModelId":"maker/shared"`
	const withoutReview = `,"canonicalModelId":"maker/second"`
	choice, err := chooseFrom(t, rules,
		marketEntry("home", "today", 10, 50, ""),
		marketEntry("home", "test-shared", 4, 5, shared),
		marketEntry("home", "test-shared-alias", 5, 5, shared),
		marketEntry("known", "regional", 4, 5, shared),
		marketEntry("seller", "included", 2, 5, shared),
		marketEntry("strange", "cheapest", 1, 5, shared),
		marketEntry("maker", "direct", 3, 5, withoutReview),
		marketEntry("strange", "resale", 1, 5, withoutReview),
		marketEntry("strange", "regional", 1, 5, ""),
		marketEntry("known", "different", 1, 5, `,"canonicalModelId":"other/shared"`),
		marketEntry("known", "bare", 1, 5, `,"canonicalModelId":"bare"`),
		marketEntry("strange", "bare", 1, 5, `,"canonicalModelId":"bare"`),
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateNames(choice.Test); !slices.Equal(got, []string{"home/test-shared", "home/test-shared-alias"}) {
		t.Errorf("catalog attribution changed the test group: %v", got)
	}
	want := []string{"known/bare", "known/different", "strange/bare", "strange/regional", "seller/included", "maker/direct"}
	if got := candidateNames(choice.Recommend); !slices.Equal(got, want) {
		t.Fatalf("wrong recommendations: got %v, want %v", got, want)
	}
	if got := choice.Recommend[4].Needs; len(got) != 1 {
		t.Errorf("the chosen reviewed seller should only need access: %v", got)
	}
	if got := choice.Recommend[5].Needs; len(got) != 2 {
		t.Errorf("the maker still needs access and a review: %v", got)
	}
}

func marketRulesWithPlanLines(lines string) string {
	return strings.Replace(marketRulesFixture, `"plans":`, `"planModelLines":`+lines+`,"plans":`, 1)
}

func TestMarketCandidatesPreferNewerVersionsOfReviewedPlanLines(t *testing.T) {
	rules := marketRulesWithPlanLines(`[{"provider":"home","models":["work-4","work-3","work-1","work-2"]}]`)
	rules = strings.Replace(rules, `"plans": ["home"]`, `"plans": ["home","strange"]`, 1)
	choice, err := chooseFrom(t, rules,
		marketEntry("home", "today", 10, 50, ""),
		marketEntry("home", "work-1", 1, 5, `,"releasedOn":"2026-01"`),
		marketEntry("home", "work-2", 4, 5, `,"releasedOn":"2026-02"`),
		marketEntry("home", "work-3", 3, 5, `,"releasedOn":"2026-03"`),
		marketEntry("home", "work-4", 3, 5, `,"releasedOn":"2026-04-01"`),
		marketEntry("home", "work-3-medical", 4, 5, `,"releasedOn":"2026-03"`),
		marketEntry("known", "work-2", 4, 5, `,"releasedOn":"2026-02"`),
		marketEntry("known", "work-4", 3, 5, `,"releasedOn":"2026-04-01"`),
		marketEntry("strange", "work-2", 4, 5, `,"releasedOn":"2026-02"`),
		marketEntry("strange", "work-4", 3, 5, `,"releasedOn":"2026-04-01"`),
	)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"home/work-1", "home/work-4", "strange/work-4", "home/work-3-medical", "strange/work-2"}
	if got := candidateNames(choice.Test); !slices.Equal(got, want) {
		t.Errorf("wrong tests: got %v, want %v", got, want)
	}
	want = []string{"known/work-4", "known/work-2"}
	if got := candidateNames(choice.Recommend); !slices.Equal(got, want) {
		t.Errorf("wrong recommendations: got %v, want %v", got, want)
	}
	if len(choice.Rejected) != 0 {
		t.Errorf("narrowing should only change the shortlist, rejected: %+v", choice.Rejected)
	}
}

func TestMarketCandidatesKeepPlanVersionsWithoutClearEvidence(t *testing.T) {
	const olderDate = `,"releasedOn":"2026-02"`
	const newerDate = `,"releasedOn":"2026-03-01"`
	rules := marketRulesWithPlanLines(`[{"provider":"home","models":["work-1","work-2"]}]`)
	longPrice := `,"longPrices":[{"aboveTokens":99999,"prices":{"input":5,"output":5}}]`
	both := []string{"home/work-1", "home/work-2"}
	onlyOlder := []string{"home/work-1"}
	for _, trial := range []struct {
		name, rules, older, newer string
		want                      []string
	}{
		{name: "line is unspecified", rules: marketRulesFixture, older: olderDate, newer: newerDate, want: both},
		{
			name:  "configured names are exact",
			rules: marketRulesWithPlanLines(`[{"provider":"home","models":["work-1","work-2-other"]}]`),
			older: olderDate, newer: newerDate, want: both,
		},
		{name: "older date unknown", rules: rules, newer: newerDate, want: both},
		{name: "newer date unknown", rules: rules, older: olderDate, want: both},
		{name: "date precision overlaps", rules: rules, older: olderDate, newer: `,"releasedOn":"2026-02-20"`, want: both},
		{name: "same release date", rules: rules, older: olderDate, newer: olderDate, want: both},
		{
			name: "long requests make the newer version dearer", rules: rules,
			older: olderDate, newer: newerDate + longPrice, want: both,
		},
		{
			name: "newer has an unknown price for long requests", rules: rules, older: olderDate,
			newer: newerDate + `,"longPrices":[{"aboveTokens":99999,"prices":{"output":5}}]`, want: onlyOlder,
		},
		{
			name: "newer is retiring", rules: rules, older: olderDate,
			newer: newerDate + `,"retireOn":"2027-01-31"`, want: onlyOlder,
		},
		{
			name: "newer is on the avoid list", rules: strings.Replace(rules, `"refused"`, `"work-2"`, 1),
			older: olderDate, newer: newerDate, want: onlyOlder,
		},
	} {
		t.Run(trial.name, func(t *testing.T) {
			choice, err := chooseFrom(t, trial.rules,
				marketEntry("home", "today", 10, 50, ""),
				marketEntry("home", "work-1", 3, 5, trial.older),
				marketEntry("home", "work-2", 3, 5, trial.newer),
			)
			if err != nil {
				t.Fatal(err)
			}
			if got := candidateNames(choice.Test); !slices.Equal(got, trial.want) {
				t.Errorf("wrong tests: got %v, want %v", got, trial.want)
			}
		})
	}
}

func TestMarketCandidatesRefuseInvalidPlanModelLines(t *testing.T) {
	for _, lines := range []string{
		`[{"provider":"","models":["one","two"]}]`,
		`[{"provider":"home","models":["one"]}]`,
		`[{"provider":"home","models":["one"," two"]}]`,
		`[{"provider":"home","models":["one","one"]}]`,
		`[{"provider":"home","models":["one","two"]},{"provider":"home","models":["two","three"]}]`,
	} {
		rules := marketRulesWithPlanLines(lines)
		_, err := chooseFrom(t, rules, marketEntry("home", "today", 10, 50, ""))
		if err == nil || !strings.Contains(err.Error(), "planModelLines") {
			t.Errorf("want an error about planModelLines for %s, got %v", lines, err)
		}
	}
}

// The rules ask for a context of 100,000 tokens, so a price that starts below that is what a task pays.
func TestMarketCandidatesPayThePriceOfALongRequest(t *testing.T) {
	long := func(above int, input float64) string {
		return fmt.Sprintf(`{"aboveTokens":%d,"prices":{"input":%g,"output":50}}`, above, input)
	}
	choice, err := chooseFrom(t, marketRulesFixture,
		marketEntry("home", "today", 10, 50, ""),
		marketEntry("home", "dear-when-long", 1, 5, `,"longPrices":[`+long(99999, 10)+","+long(1000, 1)+"]"),
		marketEntry("home", "dear-beyond-our-size", 1, 5, `,"longPrices":[`+long(100000, 10)+"]"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateNames(choice.Test); !slices.Equal(got, []string{"home/dear-beyond-our-size"}) {
		t.Errorf("wrong tests: %v", got)
	}
}

func TestMarketCandidatesCountUnknownAsNo(t *testing.T) {
	const today = `{"provider":"home","model":"today","prices":{"input":10,"output":50}}`
	valid := marketEntry("home", "good", 1, 1, "")
	for name, entry := range map[string]string{
		"no tools":           strings.Replace(valid, `"toolCalling":true`, `"toolCalling":false`, 1),
		"tools unknown":      strings.Replace(valid, `"toolCalling":true,`, "", 1),
		"no reasoning":       strings.Replace(valid, `"reasoning":true`, `"reasoning":false`, 1),
		"reasoning unknown":  strings.Replace(valid, `"reasoning":true,`, "", 1),
		"small context":      strings.Replace(valid, "200000", "99999", 1),
		"context unknown":    strings.Replace(valid, `,"contextTokens":200000`, "", 1),
		"no price":           strings.Replace(valid, `"input":1,"output":1`, "", 1),
		"half a price":       strings.Replace(valid, `,"output":1`, "", 1),
		"free":               strings.Replace(valid, `"input":1,"output":1`, `"input":0,"output":0`, 1),
		"ends":               marketEntry("home", "good", 1, 1, `,"retireOn":"2027-01-31"`),
		"dear cache":         strings.Replace(valid, `"input":1,`, `"input":1,"cached":100,`, 1),
		"dear cache writing": strings.Replace(valid, `"input":1,`, `"input":1,"written":1000,`, 1),
	} {
		choice, err := chooseFrom(t, marketRulesFixture, today, entry)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(choice.Test) != 0 || len(choice.Recommend) != 0 || len(choice.Rejected) != 1 || len(choice.Rejected[0].Reasons) != 1 {
			t.Errorf("%s: want one rejection with one reason, got %+v", name, choice)
		}
	}
	if choice, err := chooseFrom(t, marketRulesFixture, today, valid); err != nil || len(choice.Test) != 1 {
		t.Errorf("the entry without a fault should be tested: %+v, %v", choice, err)
	}
}

func TestMarketCandidatesNeedEveryPrice(t *testing.T) {
	today := marketEntry("home", "today", 10, 50, "")
	entry := func(prices string) string {
		return strings.Replace(marketEntry("other", "cheap", 1, 1, ""), `"output":1`, `"output":1`+prices, 1)
	}
	for prices, known := range map[string]bool{"": false, `,"cached":1`: false, `,"written":1`: false, `,"cached":1,"written":1`: true} {
		choice, err := chooseFrom(t, marketRulesFixture, today, entry(prices))
		if err != nil {
			t.Fatal(err)
		}
		if got := len(choice.Recommend) == 1; got != known {
			t.Errorf("with the prices %q: want a candidate: %t, got %+v", prices, known, choice)
		}
	}
	unused := strings.Replace(marketRulesFixture, `"cached":1000,"written":100`, `"cached":0,"written":0`, 1)
	if choice, err := chooseFrom(t, unused, today, entry("")); err != nil || len(choice.Recommend) != 1 {
		t.Errorf("a kind that no task uses needs no price: %+v, %v", choice, err)
	}
}

func TestReleasedLater(t *testing.T) {
	for _, trial := range []struct {
		date, other string
		want        bool
	}{
		{"2026-07", "2026-06", true},
		{"2026-07", "2026-06-30", true},
		{"2026-07-01", "2026-06", true},
		{"2026-06-30", "2026-06", false},
		{"2026-06", "2026-06-01", false},
		{"2026-06-01", "2026-06-01", false},
		{"2026-06-01", "", false},
		{"", "2026-06-01", false},
	} {
		if got := releasedLater(trial.date, trial.other); got != trial.want {
			t.Errorf("%q after %q: got %t", trial.date, trial.other, got)
		}
	}
}

func TestMarketCandidatesPutASuccessorFirst(t *testing.T) {
	rules := strings.Replace(marketRulesFixture, `"model":"today"}]`, `"model":"today"},{"provider":"home","model":"gone"}]`, 1)
	choice, err := chooseFrom(t, rules,
		marketEntry("home", "today", 10, 50, `,"releasedOn":"2026-06-01","retireOn":"2027-01-31"`),
		marketEntry("home", "cheap", 1, 1, ""),
		marketEntry("home", "next", 20, 90, `,"releasedOn":"2026-12-01"`),
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateNames(choice.Test); !slices.Equal(got, []string{"home/next", "home/cheap"}) {
		t.Errorf("the successor should come first, although it is dearer: %v", got)
	}
	if got := choice.Warnings; len(got) != 2 || !strings.Contains(got[0], "home/today is in use and ends on 2027-01-31") ||
		!strings.Contains(got[1], "home/gone is in use and not in the catalog") {
		t.Errorf("wrong warnings: %v", got)
	}
}

func TestMarketCandidatesRefuseWhatTheyCannotCompare(t *testing.T) {
	today := marketEntry("home", "today", 10, 50, "")
	for name, trial := range map[string]struct{ rules, entry string }{
		"nothing in use is listed": {marketRulesFixture, marketEntry("home", "other", 1, 1, "")},
		"nothing in use":           {strings.Replace(marketRulesFixture, `{"provider":"home","model":"today"}`, "", 1), today},
		"no context":               {strings.Replace(marketRulesFixture, "100000", "0", 1), today},
		"no saving":                {strings.Replace(marketRulesFixture, "0.2", "0", 1), today},
		"no provider to avoid":     {strings.Replace(marketRulesFixture, `{"provider":"never"}`, `{"model":"x"}`, 1), today},
		"a kind left out":          {strings.Replace(marketRulesFixture, `"cached":1000,`, "", 1), today},
		"an unknown kind":          {strings.Replace(marketRulesFixture, `"cached":1000`, `"cached":1000,"audio":1`, 1), today},
		"output paid as input":     {strings.Replace(marketRulesFixture, `{"home":["cached",`, `{"home":["output",`, 1), today},
		"tokens below zero":        {strings.Replace(marketRulesFixture, `"cached":1000`, `"cached":-1`, 1), today},
		"a bad release date":       {marketRulesFixture, marketEntry("home", "today", 10, 50, `,"releasedOn":"soon"`)},
	} {
		if choice, err := chooseFrom(t, trial.rules, trial.entry); err == nil {
			t.Errorf("%s: want an error, got %+v", name, choice)
		}
	}
}

func TestMarketCandidatesWarnAboutALevelInUse(t *testing.T) {
	rules := strings.Replace(marketRulesFixture, `"model":"today"}`, `"model":"today","levels":["medium","low"]}`, 1)
	for name, trial := range map[string]struct {
		levels string
		want   []string
	}{
		"both are there": {`,"reasoningLevels":["high","low","medium"]`, []string{}},
		"one is gone":    {`,"reasoningLevels":["high","low"]`, []string{"home/today is in use at level medium, which the catalog doesn't name"}},
		"none are listed": {"", []string{
			"home/today is in use at level medium, which the catalog doesn't name",
			"home/today is in use at level low, which the catalog doesn't name",
		}},
	} {
		choice, err := chooseFrom(t, rules, marketEntry("home", "today", 10, 50, trial.levels))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(choice.Warnings, trial.want) {
			t.Errorf("%s: got %q, want %q", name, choice.Warnings, trial.want)
		}
	}
}

func TestMarketCandidatesRejectIncompleteRules(t *testing.T) {
	for name, rules := range map[string]string{
		"null usage":     strings.Replace(marketRulesFixture, `"cached":1000`, `"cached":null`, 1),
		"empty plan":     strings.Replace(marketRulesFixture, `["home"]`, `[""]`, 1),
		"blank reviewed": strings.Replace(marketRulesFixture, `["known"]`, `[" known"]`, 1),
		"empty level":    strings.Replace(marketRulesFixture, `"model":"today"`, `"model":"today","levels":[""]`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := chooseFrom(t, rules, marketEntry("home", "today", 1, 1, "")); err == nil {
				t.Error("accepted incomplete comparison rules")
			}
		})
	}
}

func TestMarketCandidatesCannotUseOverflowingReference(t *testing.T) {
	_, err := chooseFrom(t, marketRulesFixture,
		marketEntry("home", "today", 1e308, 1, ""),
		marketEntry("home", "other", 1, 1, ""))
	if err == nil {
		t.Error("a cost outside the numeric range made every alternative look cheaper")
	}
}

func TestMarketCandidatesRankByCostWhenRatiosRoundToZero(t *testing.T) {
	choice, err := chooseFrom(t, marketRulesFixture,
		marketEntry("home", "today", 1e300, 1, ""),
		marketEntry("home", "a", 1e-100, 1e-100, ""),
		marketEntry("home", "b", 1e-101, 1e-101, ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateNames(choice.Test); !slices.Equal(got, []string{"home/b", "home/a"}) {
		t.Errorf("expected the cheaper model first, got %v", got)
	}
}

func TestMarketCandidatesNameIncompleteRules(t *testing.T) {
	path := writeMarketFixture(t, t.TempDir(), "empty-rules.json", "{}")
	if _, err := readMarketRules(path); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("expected a message identifying the incomplete rules file: %v", err)
	}
}
