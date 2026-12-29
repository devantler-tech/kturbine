package main

import (
	"io"
	"strings"
	"testing"
)

func TestBadSettingsIdentifyTheFileAndNextStep(t *testing.T) {
	b := newBench(t)
	for _, tc := range []struct{ file, body, problem string }{
		{"empty.json", "", "empty"}, {"wrong.yml", "state: here", "JSON"},
		{"broken.json", "{", "JSON"}, {"unknown.json", `{"states":"value"}`, "unknown field"},
		{"wrong.json", "[]", "object"}, {"null.json", "null", "object"},
		{"many.json", "{} {}", "more than one"}, {"incomplete.json", "{}", "state"},
	} {
		path := b.file(t, tc.file, tc.body)
		err := command(t.Context(), []string{"-config", path, "-create"}, io.Discard, nil)
		if err == nil || !strings.Contains(err.Error(), tc.file) || !strings.Contains(err.Error(), tc.problem) {
			t.Errorf("%s needs path and %q, got %v", tc.file, tc.problem, err)
		}
	}
}

func TestRejectRepeatedJSONFields(t *testing.T) {
	b := newBench(t)
	for _, body := range []string{
		`{"state":"/first","state":"/next"}`,
		`{"lanes":{"test":{"agent":"a","agent":"b"}}}`,
		`{"state":"/first","st\u0061te":"/next"}`,
	} {
		var c config
		if err := read(b.file(t, "duplicate.json", body), &c); err == nil || !strings.Contains(err.Error(), "duplicate") {
			t.Errorf("expected a duplicate field error, got %v", err)
		}
	}
	var models []marketModel
	body := `[{"provider":"x","model":"a","model":"b"}]`
	if err := read(b.file(t, "catalog.json", body), &models); err == nil {
		t.Error("catalog silently replaced a model name")
	}
}

func TestRejectUnusableWorkflowBeforeSetup(t *testing.T) {
	b := newBench(t)
	step := map[string]any{"lane": "plan", "model": "m", "effort": "high"}
	b.config["workflows"] = map[string]any{"fix": choice(step, step, step)}
	if _, err := b.start(t, "-create"); err == nil || !strings.Contains(err.Error(), "one or two") {
		t.Errorf("setup accepted a workflow the engine cannot run: %v", err)
	}
}
