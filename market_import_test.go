package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestMarketImportFeedsMarketChanges(t *testing.T) {
	dir := t.TempDir()
	const source = `{
		"second": {"id":"second","models":{"other":{"id":"other","reasoning":true}}},
		"first": {"id":"first","api":"https://example.invalid","models":{
			"vendor/example": {"id":"vendor/example","cost":{"input":0,"output":2,"cache_read":0.25,"cache_write":0.5},
				"reasoning_options":[{"type":"toggle"},{"type":"effort","values":["low",null,"high","low"]}]}
		}}
	}`
	importCatalog := func(name, contents string) string {
		t.Helper()
		path := writeMarketFixture(t, dir, name+".source.json", contents)
		var out bytes.Buffer
		if err := command(t.Context(), []string{"market-import", "models.dev", path}, &out, nil); err != nil {
			t.Fatal(err)
		}
		return writeMarketFixture(t, dir, name+".json", out.String())
	}
	before := importCatalog("before", source)
	after := importCatalog("after", strings.Replace(source, `"output":2`, `"output":3`, 1))
	catalog, err := readMarketCatalog(before)
	if err != nil {
		t.Fatal(err)
	}
	first := catalog[marketModelID{Provider: "first", Model: "vendor/example"}]
	for name, want := range map[string]float64{"input": 0, "output": 2, "cached": 0.25, "written": 0.5} {
		if got := first.Prices[name]; got == nil || *got != want {
			t.Errorf("price %s was not imported as %g", name, want)
		}
	}
	if !slices.Equal(first.ReasoningLevels, []string{"high", "low"}) || first.RetireOn != "" {
		t.Errorf("unexpected reasoning or retirement data: %+v", first)
	}
	second, ok := catalog[marketModelID{Provider: "second", Model: "other"}]
	if !ok || len(second.Prices) != 0 || len(second.ReasoningLevels) != 0 {
		t.Errorf("a model without published prices or levels should still be present: %+v", second)
	}
	var out bytes.Buffer
	if err := command(t.Context(), []string{"market-changes", before, after}, &out, nil); err != nil {
		t.Fatal(err)
	}
	var changes []marketChange
	if err := json.Unmarshal(out.Bytes(), &changes); err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].marketModelID != first.marketModelID ||
		!slices.Equal(changes[0].Changes, []string{"prices"}) || *changes[0].After.Prices["output"] != 3 {
		t.Errorf("want one output price change, got %s", &out)
	}
}

func TestMarketImportRefusesInvalidSource(t *testing.T) {
	dir := t.TempDir()
	for _, trial := range []struct{ name, body string }{
		{"empty", `{}`},
		{"truncated", `{"a":`},
		{"trailing value", `{} {}`},
		{"missing models", `{"a":{"id":"a"}}`},
		{"duplicate provider", `{"a":{"id":"a","models":{}},"a":{"id":"a","models":{"m":{"id":"m"}}}}`},
		{"mismatched provider", `{"a":{"id":"b","models":{"m":{"id":"m"}}}}`},
		{"mismatched model", `{"a":{"id":"a","models":{"m":{"id":"other"}}}}`},
		{"incomplete cost", `{"a":{"id":"a","models":{"m":{"id":"m","cost":{"output":1}}}}}`},
		{"negative price", `{"a":{"id":"a","models":{"m":{"id":"m","cost":{"input":0,"output":-1}}}}}`},
		{"invalid reasoning level", `{"a":{"id":"a","models":{"m":{"id":"m","reasoning_options":[{"type":"effort","values":[" "]}]}}}}`},
	} {
		t.Run(trial.name, func(t *testing.T) {
			path := writeMarketFixture(t, dir, "source.json", trial.body)
			var out bytes.Buffer
			if err := command(t.Context(), []string{"market-import", "models.dev", path}, &out, nil); err == nil {
				t.Fatal("import accepted invalid input")
			}
			if out.Len() != 0 {
				t.Errorf("import emitted a partial catalog: %s", &out)
			}
		})
	}
}
