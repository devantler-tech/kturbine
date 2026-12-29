package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMarketChangesCommand(t *testing.T) {
	dir := t.TempDir()
	before := writeMarketFixture(t, dir, "before.json", `[
		{"provider":"b","model":"old"},
		{"provider":"a","model":"same","reasoningLevels":["high","low"]},
		{"provider":"a","model":"changed","prices":{"input":2},"reasoningLevels":["low"],"toolCalling":true,"contextTokens":16000}
	]`)
	after := writeMarketFixture(t, dir, "after.json", `[
		{"provider":"a","model":"same","reasoningLevels":["low","high"]},
		{"provider":"a","model":"new"},
		{"provider":"a","model":"changed","prices":{"input":0},"reasoningLevels":["low","high"],"releasedOn":"2026-12","retireOn":"2027-01-31",
		 "toolCalling":false,"reasoning":true,"contextTokens":32000}
	]`)

	var out bytes.Buffer
	if err := command(t.Context(), []string{"market-changes", before, after}, &out, nil); err != nil {
		t.Fatal(err)
	}
	var changes []marketChange
	if err := json.Unmarshal(out.Bytes(), &changes); err != nil {
		t.Fatal(err)
	}
	if len(changes) != 3 {
		t.Fatalf("want three changes, got %s", &out)
	}
	if change := changes[0]; change.Model != "changed" ||
		!slices.Equal(change.Changes, []string{"prices", "reasoningLevels", "releasedOn", "retireOn", "toolCalling", "reasoning", "contextTokens"}) ||
		change.Before == nil || change.Before.Prices["input"] == nil || *change.Before.Prices["input"] != 2 ||
		change.After == nil || change.After.Prices["input"] == nil || *change.After.Prices["input"] != 0 ||
		change.After.RetireOn != "2027-01-31" || change.After.ToolCalling == nil || *change.After.ToolCalling ||
		change.Before.Reasoning != nil || change.After.Reasoning == nil || !*change.After.Reasoning ||
		change.After.ContextTokens == nil || *change.After.ContextTokens != 32000 {
		t.Errorf("wrong field changes: %s", &out)
	}
	if change := changes[1]; change.Model != "new" || !slices.Equal(change.Changes, []string{"new"}) ||
		change.Before != nil || change.After == nil {
		t.Errorf("wrong new entry: %s", &out)
	}
	if change := changes[2]; change.Provider != "b" || change.Model != "old" ||
		!slices.Equal(change.Changes, []string{"missing"}) || change.Before == nil || change.After != nil {
		t.Errorf("wrong missing entry: %s", &out)
	}
}

func TestMarketChangesRefusesInvalidCatalog(t *testing.T) {
	dir := t.TempDir()
	const valid = `[{"provider":"a","model":"m"}]`
	before := writeMarketFixture(t, dir, "before.json", valid)
	for _, trial := range []struct {
		name string
		body string
	}{
		{"empty", `[]`},
		{"broken", `[{"provider":"a"`},
		{"trailing data", valid + valid},
		{"duplicate model", `[{"provider":"a","model":"m"},{"provider":"a","model":"m"}]`},
		{"invalid price", `[{"provider":"a","model":"m","prices":{"input":-1}}]`},
		{"null price", `[{"provider":"a","model":"m","prices":{"input":null}}]`},
		{"invalid retirement", `[{"provider":"a","model":"m","retireOn":"2027-02-30"}]`},
		{"invalid context", `[{"provider":"a","model":"m","contextTokens":0}]`},
	} {
		t.Run(trial.name, func(t *testing.T) {
			after := writeMarketFixture(t, dir, "after.json", trial.body)
			var out bytes.Buffer
			if err := command(t.Context(), []string{"market-changes", before, after}, &out, nil); err == nil {
				t.Fatal("invalid catalog was accepted")
			}
			if out.Len() != 0 {
				t.Fatalf("reported from an invalid catalog: %s", &out)
			}
			kept, err := os.ReadFile(before)
			if err != nil || string(kept) != valid {
				t.Fatalf("baseline changed: %q, %v", kept, err)
			}
		})
	}
}

func writeMarketFixture(t *testing.T, dir, name, contents string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMarketChangesTrackIdentityAndIgnoreTierOrder(t *testing.T) {
	dir := t.TempDir()
	const lower = `{"aboveTokens":100,"prices":{"input":1}}`
	const higher = `{"aboveTokens":200,"prices":{"input":2}}`
	catalog := func(name, canonical, first, second string) string {
		return writeMarketFixture(t, dir, name, `[{"provider":"a","model":"m","canonicalModelId":"`+
			canonical+`","longPrices":[`+first+","+second+`]}]`)
	}
	before := catalog("before", "maker/one", lower, higher)
	after := catalog("after", "maker/two", higher, lower)
	var out bytes.Buffer
	if err := reportMarketChanges([]string{before, after}, &out); err != nil {
		t.Fatal(err)
	}
	var changes []marketChange
	if err := json.Unmarshal(out.Bytes(), &changes); err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || !slices.Equal(changes[0].Changes, []string{"canonicalModelId"}) {
		t.Error("only the underlying model changed")
	}
}

func TestMarketChangesRejectDuplicateThreshold(t *testing.T) {
	dir := t.TempDir()
	path := writeMarketFixture(t, dir, "catalog.json", `[{"provider":"a","model":"m","longPrices":[
		{"aboveTokens":100,"prices":{"input":1}},{"aboveTokens":100,"prices":{"input":2}}]}]`)
	if _, err := readMarketCatalog(path); err == nil {
		t.Error("the selected price would depend on the order of the two tiers")
	}
}

func TestMarketChangesNameTheInvalidCatalog(t *testing.T) {
	dir := t.TempDir()
	before := writeMarketFixture(t, dir, "before.json", `[{"provider":"a","model":"m"}]`)
	after := writeMarketFixture(t, dir, "empty.json", `[]`)
	var out bytes.Buffer
	err := reportMarketChanges([]string{before, after}, &out)
	if err == nil || !strings.Contains(err.Error(), after) || out.Len() != 0 {
		t.Errorf("expected a message identifying the empty catalog: %v", err)
	}
}
