package main

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// The engine has to accept every list in this repository, whichever options it compares.
func TestTheListsOfThisRepository(t *testing.T) {
	lists := must(filepath.Glob("tasks/*.json"))
	if len(lists) == 0 {
		t.Fatal("there is no list")
	}
	var c config
	if err := json.Unmarshal([]byte(`{"repeat": {"options": {"fix": [{}]}}}`), &c); err != nil {
		t.Fatal(err)
	}
	for _, list := range lists {
		if _, err := c.repeats(list); err != nil {
			t.Errorf("%s: %v", list, err)
		}
	}
}
