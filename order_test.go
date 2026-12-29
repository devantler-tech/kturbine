package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecoveryKeepsClaimThroughCleanup(t *testing.T) {
	b := newBench(t)
	b.working = make(chan struct{}, 1)
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	proof := strings.Repeat("a", 40)
	b.file(t, "state/claims/"+proof+".json", `{"repo":"o/r","issue":"7","commits":["`+proof+`"]}`)
	b.file(t, "state/notes/plan.json", `{"agent":"ns/a","run":"o/r#7","task":"s","claim":"`+proof+`","message":{"messageId":"m"}}`)
	// Both a removed lane and the active lane can leave unfinished writes.
	b.file(t, "state/notes/past.json.new", "{")
	b.file(t, "state/notes/plan.json.new", "{")
	b.file(t, "state/records", `{"run":{"task":"o/r#7","type":"fix","outcome":"started"}}`+"\n")
	b.file(t, "docker", "#!/bin/sh\necho cleaned >>'"+b.path("claimed")+"'\n")
	b.file(t, "claim", `if [ "$1" = retire ]; then
 if grep -q '"outcome":"lost"' '`+b.path("state/records")+`'; then echo recorded; fi >>'`+b.path("claimed")+`'
 echo retire >>'`+b.path("claimed")+`'
fi
printf '%040d' 1
`)
	old := again
	again = time.Millisecond
	defer func() { again = old }()
	for range 2 {
		if _, err := b.start(t); err != nil {
			t.Fatal(err)
		}
	}
	if got := b.read("claimed"); got != "session-over cleaned recorded retire cleaned" {
		t.Errorf("recovery order: %s", got)
	}
	for _, name := range []string{"claims", "work", "notes"} {
		if items, err := os.ReadDir(filepath.Join(b.path("state"), name)); err != nil || len(items) != 0 {
			t.Errorf("%s: %v %v", name, items, err)
		}
	}
}
