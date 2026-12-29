package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// Exercise the actual example data without executing arbitrary Markdown as shell code.
func TestFirstReadmeExample(t *testing.T) {
	raw, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(raw), "```bash\n")
	script, _, closed := strings.Cut(rest, "\n```")
	if !found || !closed || !strings.Contains(script, "go build") || strings.Contains(script, "-config") {
		t.Fatal("the first example should build and work without engine settings")
	}
	_, example, found := strings.Cut(script, "./kturbine ")
	if !found {
		t.Fatal("the example needs to run the local binary")
	}
	args := strings.Fields(example)
	if len(args) != 3 || args[0] != "market-changes" {
		t.Fatal("expected an offline comparison of two saved catalogs")
	}
	var out bytes.Buffer
	if err := command(t.Context(), args, &out, nil); err != nil {
		t.Fatal(err)
	}
	var changes []marketChange
	if err := json.Unmarshal(out.Bytes(), &changes); err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || len(changes[0].Changes) != 1 || changes[0].Changes[0] != "toolCalling" ||
		changes[0].Before == nil || changes[0].After == nil || changes[0].Before.ToolCalling == nil || !*changes[0].Before.ToolCalling ||
		changes[0].After.ToolCalling == nil || *changes[0].After.ToolCalling {
		t.Fatalf("the example should show support for tools disappearing: %s", &out)
	}
}
