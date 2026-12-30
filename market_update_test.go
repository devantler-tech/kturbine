package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// marketSource serves a list that a test can change between two days. Without an answer it sends the reader elsewhere.
type marketSource struct {
	t       *testing.T
	address string
	rules   string
	list    string
	answer  string
}

func newMarketSource(t *testing.T) *marketSource {
	t.Helper()
	source := &marketSource{t: t, answer: modelsDevList(10)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/elsewhere":
			_, _ = fmt.Fprint(w, modelsDevList(9))
		case source.answer == "":
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		default:
			_, _ = fmt.Fprint(w, source.answer)
		}
	}))
	t.Cleanup(server.Close)
	source.address = server.URL
	source.rules = writeMarketFixture(t, t.TempDir(), "rules.json", marketRulesFixture)
	source.list = filepath.Join(t.TempDir(), "last.json")
	return source
}

// modelsDevList has the model in use, at the given price, and others that are dearer.
func modelsDevList(price int, more ...string) string {
	const abilities = `"tool_call":true,"reasoning":true,"limit":{"context":200000}`
	models := []string{fmt.Sprintf(`"today":{"id":"today","cost":{"input":%d,"output":50},%s}`, price, abilities)}
	for _, name := range append([]string{"b", "c", "d", "e"}, more...) {
		models = append(models, fmt.Sprintf(`%q:{"id":%q,"cost":{"input":100,"output":500},%s}`, name, name, abilities))
	}
	return `{"home":{"id":"home","models":{` + strings.Join(models, ",") + `}}}`
}

func (s *marketSource) run() (marketReport, error) {
	s.t.Helper()
	var out bytes.Buffer
	runError := updateMarket(s.t.Context(), s.address, []string{s.rules, s.list}, &out)
	var report marketReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		s.t.Fatalf("no report: %v, after %v", err, runError)
	}
	return report, runError
}

func TestMarketUpdateReportsWhatChanged(t *testing.T) {
	source := newMarketSource(t)
	first, err := source.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Changes) != 0 || first.Models != 5 || first.ReadOn == "" || first.Problem != "" || len(first.Rejected) != 4 {
		t.Errorf("the first day has nothing to compare with: %+v", first)
	}
	source.answer = modelsDevList(9, "f")
	second, err := source.run()
	if err != nil {
		t.Fatal(err)
	}
	if changes := second.Changes; len(changes) != 2 || changes[0].Model != "f" || changes[0].Changes[0] != "new" ||
		changes[1].Model != "today" || changes[1].Changes[0] != "prices" {
		t.Errorf("want a new model and a new price, got %+v", changes)
	}
}

func TestMarketUpdateLearnsLongPricesFromLegacyCatalog(t *testing.T) {
	source := newMarketSource(t)
	legacy := []string{
		marketEntry("home", "today", 10, 50, ""),
		marketEntry("home", "b", 100, 500, ""),
		marketEntry("home", "c", 120, 500, ""),
	}
	writeMarketFixture(t, filepath.Dir(source.list), filepath.Base(source.list), "["+strings.Join(legacy, ",")+"]")

	const baseCost = `"input":120,"output":500`
	source.answer = `{"home":{"id":"home","models":{
		"today":{"id":"today","cost":{"input":10,"output":50,"tiers":[{"input":20,"tier":{"type":"context","size":128000}}]},
			"tool_call":true,"reasoning":true,"limit":{"context":200000}},
		"b":{"id":"b","cost":{"input":100,"output":500,"tiers":[{"input":200,"tier":{"type":"context","size":128000}}]},
			"tool_call":true,"reasoning":true,"limit":{"context":200000}},
		"c":{"id":"c","cost":{` + baseCost + `},"tool_call":true,"reasoning":true,"limit":{"context":200000}}
	}}}`
	first, err := source.run()
	if err != nil {
		t.Fatalf("updating the legacy catalog: %v", err)
	}
	if len(first.Changes) != 0 || first.Models != len(legacy) || first.Problem != "" {
		t.Errorf("want the complete catalog with no price changes, got %+v", first)
	}

	saved, err := readMarketCatalog(source.list)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]float64{"today": 20, "b": 200} {
		tiers := saved[marketModelID{Provider: "home", Model: name}].LongPrices
		if len(tiers) != 1 || tiers[0].AboveTokens != 128000 {
			t.Errorf("want a saved tier above 128000 tokens for %s, got %+v", name, tiers)
			continue
		}
		if price := tiers[0].Prices["input"]; price == nil || *price != want {
			t.Errorf("want long input price %g for %s, got %+v", want, name, tiers[0])
		}
	}
	withoutTier := marketModelID{Provider: "home", Model: "c"}
	if tiers := saved[withoutTier].LongPrices; tiers == nil || len(tiers) != 0 {
		t.Errorf("want a saved empty tier list for %v, got %#v", withoutTier, tiers)
	}

	source.answer = strings.Replace(source.answer, baseCost,
		baseCost+`,"tiers":[{"input":240,"tier":{"type":"context","size":128000}}]`, 1)
	second, err := source.run()
	if err != nil {
		t.Fatal(err)
	}
	if changes := second.Changes; len(changes) != 1 || changes[0].marketModelID != withoutTier ||
		!slices.Equal(changes[0].Changes, []string{"prices"}) {
		t.Errorf("want one long-tier price change for %v, got %+v", withoutTier, changes)
	}
}

func TestMarketUpdateKeepsTheLastGoodList(t *testing.T) {
	source := newMarketSource(t)
	if _, err := source.run(); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(source.list)
	if err != nil {
		t.Fatal(err)
	}
	yesterday := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	for name, answer := range map[string]string{
		"no models":      "{}",
		"a page":         "<html></html>",
		"most are gone":  `{"home":{"id":"home","models":{"today":{"id":"today"}}}}`,
		"other prices":   strings.NewReplacer(`"input":1`, `"input":2`, `"output":5`, `"output":6`).Replace(modelsDevList(10)),
		"sent elsewhere": "",
	} {
		source.answer = answer
		if err := os.Chtimes(source.list, yesterday, yesterday); err != nil {
			t.Fatal(err)
		}
		report, err := source.run()
		if err == nil {
			t.Errorf("%s: the command should end with an error", name)
		}
		if report.Problem == "" || len(report.Changes) != 0 || report.ReadOn != yesterday.UTC().Format(time.RFC3339) || len(report.Rejected) != 4 {
			t.Errorf("%s: the report should name the problem and go on with the last good list: %+v", name, report)
		}
		if text, err := os.ReadFile(source.list); err != nil || !bytes.Equal(text, good) {
			t.Errorf("%s: the last good list was changed", name)
		}
	}
	if files, err := os.ReadDir(filepath.Dir(source.list)); err != nil || len(files) != 1 {
		t.Errorf("only the list should be left: %v, %v", files, err)
	}
}

func TestMarketUpdateStopsWithoutAListToUse(t *testing.T) {
	for name, saved := range map[string]string{"never read": "", "damaged": "["} {
		source := newMarketSource(t)
		if saved != "" {
			// A damaged list hides what changed, so it needs a person, although the source answers.
			writeMarketFixture(t, filepath.Dir(source.list), "last.json", saved)
		} else {
			source.answer = "{}"
		}
		var out bytes.Buffer
		if err := updateMarket(t.Context(), source.address, []string{source.rules, source.list}, &out); err == nil || out.Len() != 0 {
			t.Errorf("%s: want an error and no report, got %v and %s", name, err, &out)
		}
		if text, _ := os.ReadFile(source.list); string(text) != saved {
			t.Errorf("%s: the list was changed to %q", name, text)
		}
	}
}

func TestMarketUpdateReportsNoChangesItCouldNotSave(t *testing.T) {
	source := newMarketSource(t)
	first, err := source.run()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(source.list)
	if err != nil {
		t.Fatal(err)
	}
	wantReadOn := info.ModTime().UTC().Format(time.RFC3339)
	if first.ReadOn != wantReadOn {
		t.Fatalf("the successful report read time is %q, want the saved file time %q", first.ReadOn, wantReadOn)
	}
	// A folder with something in it, where the new list is written first, makes saving fail for every user.
	if err := os.MkdirAll(filepath.Join(source.list+".new", "in-the-way"), 0o700); err != nil {
		t.Fatal(err)
	}
	source.answer = modelsDevList(9)
	second, err := source.run()
	if err == nil || second.Problem == "" {
		t.Errorf("a list that was not saved must be an error: %v, %+v", err, second)
	}
	if len(second.Changes) != 0 || second.ReadOn != wantReadOn {
		t.Errorf("the report must be about the last good list: %+v", second)
	}
}

func TestMarketUpdateClearsWhatAKilledRunLeft(t *testing.T) {
	source := newMarketSource(t)
	unsaved := source.list + ".new"
	for _, answer := range []string{modelsDevList(10), ""} {
		if err := os.WriteFile(unsaved, []byte(`[{"provider":"half`), 0o600); err != nil {
			t.Fatal(err)
		}
		source.answer = answer
		if _, err := source.run(); (err != nil) != (answer == "") {
			t.Fatal(err)
		}
		if _, err := os.Stat(unsaved); !os.IsNotExist(err) {
			t.Errorf("the file of the killed run is still there: %v", err)
		}
	}
}

func TestMarketUpdateLeavesAnotherRunAlone(t *testing.T) {
	source := newMarketSource(t)
	other, err := lockMarketFolder(filepath.Dir(source.list))
	if err != nil {
		t.Fatal(err)
	}
	unsaved := source.list + ".new"
	if err := os.WriteFile(unsaved, []byte("the other run writes here"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := updateMarket(t.Context(), source.address, []string{source.rules, source.list}, io.Discard); err == nil {
		t.Error("two runs may not change the same list")
	}
	if _, err := os.Stat(unsaved); err != nil {
		t.Errorf("the file of the other run is gone: %v", err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := source.run(); err != nil {
		t.Errorf("the folder is free again: %v", err)
	}
}

func TestMarketUpdateNeedsAComparableListBeforeSaving(t *testing.T) {
	source := newMarketSource(t)
	first, err := source.run()
	if err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(source.list)
	if err != nil {
		t.Fatal(err)
	}
	// The catalog still passes the change limits, but the only reference model is missing.
	source.answer = strings.ReplaceAll(source.answer, `"today"`, `"unknown"`)
	report, err := source.run()
	if err == nil || !strings.Contains(report.Problem, "home/today") || report.ReadOn != first.ReadOn ||
		len(report.Changes) != 0 || len(report.Rejected) != len(first.Rejected) {
		t.Error("expected a warning about the missing model and a report from the last good list")
	}
	if saved, err := os.ReadFile(source.list); err != nil || !bytes.Equal(saved, good) {
		t.Error("a failed comparison replaced the last good list")
	}
}

func TestMarketUpdateProtectsRulesDuringCleanup(t *testing.T) {
	source := newMarketSource(t)
	source.rules = writeMarketFixture(t, filepath.Dir(source.list), "last.json.new", marketRulesFixture)
	var out bytes.Buffer
	err := updateMarket(t.Context(), source.address, []string{source.rules, source.list}, &out)
	if err == nil || !strings.Contains(err.Error(), source.rules) || out.Len() != 0 {
		t.Error("expected the command to reject a rules file in the catalog's scratch location")
	}
	if saved, err := os.ReadFile(source.rules); err != nil || string(saved) != marketRulesFixture {
		t.Error("the rules file was removed as an unfinished write")
	}
}

func TestMarketUpdateCancelledReadKeepsTheLastGoodList(t *testing.T) {
	source := newMarketSource(t)
	if _, err := source.run(); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(source.list)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"home":`)
		w.(http.Flusher).Flush()
		cancel()
	}))
	defer server.Close()
	var out bytes.Buffer
	err = updateMarket(ctx, server.URL, []string{source.rules, source.list}, &out)
	var report marketReport
	if err == nil || json.Unmarshal(out.Bytes(), &report) != nil || report.Problem == "" || len(report.Changes) != 0 {
		t.Errorf("expected a report of interrupted reading, got %v", err)
	}
	if saved, err := os.ReadFile(source.list); err != nil || !bytes.Equal(saved, good) {
		t.Error("an interrupted read replaced the last good list")
	}
}

func TestMarketUpdateOfflineNamesNextStep(t *testing.T) {
	source := newMarketSource(t)
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	var out bytes.Buffer
	err := updateMarket(t.Context(), server.URL, []string{source.rules, source.list}, &out)
	if err == nil || !strings.Contains(err.Error(), "retry") || out.Len() > 0 {
		t.Errorf("offline first run needs a retry instruction and no catalog: %v", err)
	}
	if files, err := os.ReadDir(filepath.Dir(source.list)); err != nil || len(files) != 0 {
		t.Errorf("offline first run left files: %v, %v", files, err)
	}
}

func TestMarketUpdateNeedsAnExistingDirectory(t *testing.T) {
	source := newMarketSource(t)
	dir := filepath.Join(t.TempDir(), "missing")
	err := updateMarket(t.Context(), source.address, []string{source.rules, filepath.Join(dir, "last.json")}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "writable") {
		t.Errorf("the error should explain how to supply a writable catalog directory: %v", err)
	}
}
