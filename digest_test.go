package main

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/devantler-tech/kturbine/cascade"
)

// The runs of the first comparison belong to its tasks by these digests. A new field that
// changes them would throw the runs away.
func TestTheFirstListKeepsItsDigests(t *testing.T) {
	c := config{}
	c.Repeat = &struct {
		Listen  string                        `json:"listen"`
		URL     string                        `json:"url"`
		Options map[string][]cascade.Workflow `json:"options"`
	}{Options: map[string][]cascade.Workflow{"fix": {{Name: "today"}}}}
	tasks, err := c.repeats("tasks/fix.json")
	if err != nil {
		t.Fatal(err)
	}
	all := sha256.New()
	for _, task := range tasks {
		_, _ = all.Write([]byte(task.Repeat.Digest))
	}
	if got := hex.EncodeToString(all.Sum(nil)); got != "2fc7da99be8f94235d14475c20b1b0878ec17b3a46483424636b845c4752544e" {
		t.Fatalf("the digests of the list are now %s", got)
	}
}
