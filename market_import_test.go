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
		"second": {"id":"second","models":{"other":{"id":"other","release_date":"soon","reasoning":false,"limit":{"context":0}}}},
		"first": {"id":"first","api":"https://example.invalid","models":{
			"vendor/example": {"id":"vendor/example","canonical_model_id":"maker/example","release_date":"2026-11","cost":{"input":0,"output":2,"cache_read":0.25,"cache_write":0.5,
				"tiers":[{"input":1,"output":4,"tier":{"type":"context","size":32000}},{"input":9,"output":9,"tier":{"type":"region","size":1}}]},
				"tool_call":true,"reasoning":true,"limit":{"context":64000},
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
	if first.CanonicalModelID != "maker/example" {
		t.Errorf("wrong canonical model ID: %q", first.CanonicalModelID)
	}
	for name, want := range map[string]float64{"input": 0, "output": 2, "cached": 0.25, "written": 0.5} {
		if got := first.Prices[name]; got == nil || *got != want {
			t.Errorf("price %s was not imported as %g", name, want)
		}
	}
	if len(first.LongPrices) != 1 || first.LongPrices[0].AboveTokens != 32000 {
		t.Fatalf("want the one price for long requests: %+v", first.LongPrices)
	}
	for name, want := range map[string]float64{"input": 1, "output": 4, "cached": 0.25, "written": 0.5} {
		if got := first.LongPrices[0].Prices[name]; got == nil || *got != want {
			t.Errorf("price %s of a long request was not imported as %g", name, want)
		}
	}
	if !slices.Equal(first.ReasoningLevels, []string{"high", "low"}) || first.RetireOn != "" {
		t.Errorf("unexpected reasoning or retirement data: %+v", first)
	}
	if first.ToolCalling == nil || !*first.ToolCalling || first.Reasoning == nil || !*first.Reasoning ||
		first.ContextTokens == nil || *first.ContextTokens != 64000 {
		t.Errorf("did not preserve the published capability fields: %+v", first)
	}
	second, ok := catalog[marketModelID{Provider: "second", Model: "other"}]
	if !ok || len(second.Prices) != 0 || len(second.ReasoningLevels) != 0 {
		t.Errorf("a model without published prices or levels should still be present: %+v", second)
	}
	if first.ReleasedOn != "2026-11" || second.ReleasedOn != "" {
		t.Errorf("wrong release dates: %q and %q", first.ReleasedOn, second.ReleasedOn)
	}
	if second.ToolCalling != nil || second.Reasoning == nil || *second.Reasoning || second.ContextTokens != nil {
		t.Errorf("missing fields did not stay unknown: %+v", second)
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
		{"invalid context", `{"a":{"id":"a","models":{"m":{"id":"m","limit":{"context":-1}}}}}`},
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

func TestOpenRouterImportFeedsMarketChanges(t *testing.T) {
	dir := t.TempDir()
	const source = `{"data":[
		{"id":"vendor/model:free","pricing":{"prompt":"0","completion":"0"},"supported_parameters":[]},
		{"id":"vendor/model","pricing":{"prompt":"0.0000025","completion":"0.00001",
			"input_cache_read":"0.0000005","input_cache_write":"0.00000125","request":"0.01"},
			"supported_parameters":["tools","include_reasoning"],"context_length":128000,"expiration_date":"2027-01-31T12:00:00Z","created":1796083200},
		{"id":"openrouter/auto","pricing":{"prompt":"-1","completion":"-1"}}
	],"links":{"next":null}}`
	importCatalog := func(name, contents string) string {
		t.Helper()
		path := writeMarketFixture(t, dir, name+".source.json", contents)
		var out bytes.Buffer
		if err := command(t.Context(), []string{"market-import", "openrouter", path}, &out, nil); err != nil {
			t.Fatal(err)
		}
		return writeMarketFixture(t, dir, name+".json", out.String())
	}
	before := importCatalog("before", source)
	after := importCatalog("after", strings.Replace(source, `"completion":"0.00001"`, `"completion":"0.00002"`, 1))
	catalog, err := readMarketCatalog(before)
	if err != nil {
		t.Fatal(err)
	}
	model := catalog[marketModelID{Provider: "openrouter", Model: "vendor/model"}]
	for kind, want := range map[string]float64{"input": 2.5, "output": 10, "cached": 0.5, "written": 1.25} {
		if price := model.Prices[kind]; price == nil || *price != want {
			t.Errorf("want %s to be %g per million tokens", kind, want)
		}
	}
	if len(model.Prices) != 4 || len(model.ReasoningLevels) != 0 || model.RetireOn != "2027-01-31" || model.ReleasedOn != "2026-12-01" {
		t.Errorf("unexpected observations: %+v", model)
	}
	if model.ToolCalling == nil || !*model.ToolCalling || model.Reasoning == nil || !*model.Reasoning ||
		model.ContextTokens == nil || *model.ContextTokens != 128000 {
		t.Errorf("did not preserve the advertised capabilities: %+v", model)
	}
	free := catalog[marketModelID{Provider: "openrouter", Model: "vendor/model:free"}]
	if price := free.Prices["input"]; price == nil || *price != 0 || len(free.Prices) != 2 {
		t.Errorf("free variant should keep explicit zero prices: %+v", free)
	}
	if free.ToolCalling == nil || *free.ToolCalling || free.Reasoning == nil || *free.Reasoning || free.ContextTokens != nil {
		t.Errorf("a published empty parameter list advertises neither capability: %+v", free)
	}
	dynamic, ok := catalog[marketModelID{Provider: "openrouter", Model: "openrouter/auto"}]
	if !ok || len(dynamic.Prices) != 0 {
		t.Errorf("dynamic router should have no fixed prices: %+v", dynamic)
	}
	if dynamic.ToolCalling != nil || dynamic.Reasoning != nil || dynamic.ContextTokens != nil {
		t.Errorf("a missing parameter list supplies no capability observations: %+v", dynamic)
	}
	var out bytes.Buffer
	if err := command(t.Context(), []string{"market-changes", before, after}, &out, nil); err != nil {
		t.Fatal(err)
	}
	var changes []marketChange
	if err := json.Unmarshal(out.Bytes(), &changes); err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].marketModelID != model.marketModelID ||
		!slices.Equal(changes[0].Changes, []string{"prices"}) || changes[0].After.Prices["output"] == nil ||
		*changes[0].After.Prices["output"] != 20 {
		t.Errorf("want one output price change, got %s", &out)
	}
}

func TestOpenRouterImportRefusesInvalidSnapshot(t *testing.T) {
	dir := t.TempDir()
	const model = `{"id":"vendor/model","pricing":{"prompt":"0","completion":"0"}}`
	for _, trial := range []struct{ name, body, problem string }{
		{"empty", `{"data":[]}`, "catalog has no models"},
		{"partial page", `{"data":[` + model + `],"links":{"next":"https://example.invalid"}}`, "paginated"},
		{"duplicate ID", `{"data":[` + model + `,` + model + `]}`, "duplicate model"},
		{"missing model ID", `{"data":[{"pricing":{"prompt":"0","completion":"0"}}]}`, "model ID"},
		{"missing price", `{"data":[{"id":"vendor/model","pricing":{"prompt":"0"}}]}`, "prompt and completion"},
		{"mixed dynamic price", `{"data":[{"id":"vendor/model","pricing":{"prompt":"-1","completion":"0"}}]}`, "invalid public price"},
		{"invalid price", `{"data":[{"id":"vendor/model","pricing":{"prompt":"NaN","completion":"0"}}]}`, "invalid public price"},
		{"invalid context", `{"data":[{"id":"vendor/model","pricing":{"prompt":"0","completion":"0"},"context_length":-1}]}`, "contextTokens"},
		{"invalid parameter", `{"data":[{"id":"vendor/model","pricing":{"prompt":"0","completion":"0"},"supported_parameters":[null]}]}`, "supported parameters"},
		{"invalid retirement", `{"data":[{"id":"vendor/model","pricing":{"prompt":"0","completion":"0"},"expiration_date":"2027-02-31"}]}`, "retireOn"},
	} {
		t.Run(trial.name, func(t *testing.T) {
			path := writeMarketFixture(t, dir, "source.json", trial.body)
			var out bytes.Buffer
			err := command(t.Context(), []string{"market-import", "openrouter", path}, &out, nil)
			if err == nil || !strings.Contains(err.Error(), trial.problem) {
				t.Fatalf("want %q, got %v", trial.problem, err)
			}
			if out.Len() != 0 {
				t.Errorf("import emitted a partial catalog: %s", &out)
			}
		})
	}
}

func TestMarketImportNamesBrokenSnapshot(t *testing.T) {
	for _, source := range []string{"models.dev", "openrouter"} {
		path := writeMarketFixture(t, t.TempDir(), "incomplete.json", "{")
		var out bytes.Buffer
		err := importMarketCatalog([]string{source, path}, &out)
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), source) || out.Len() != 0 {
			t.Errorf("the error should identify the incomplete %s file: %v", source, err)
		}
	}
}

func TestMarketImportEndsAtTheNextPrompt(t *testing.T) {
	path := writeMarketFixture(t, t.TempDir(), "list.json", `{"a":{"id":"a","models":{"m":{"id":"m"}}}}`)
	var out bytes.Buffer
	if err := importMarketCatalog([]string{"models.dev", path}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out.String(), "\n") || !json.Valid(out.Bytes()) {
		t.Fatal("the next shell prompt would share the JSON output line")
	}
	if err := importMarketCatalog([]string{"openrouter", path + ".missing"}, &out); err == nil ||
		!strings.Contains(err.Error(), "Check") || !strings.Contains(err.Error(), path+".missing") {
		t.Errorf("missing file needs an action and a path, got %v", err)
	}
}
