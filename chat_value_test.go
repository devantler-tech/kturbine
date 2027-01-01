package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func chatExample() (chatPolicy, chatReport) {
	p := chatPolicy{Suite: "sample", Cases: map[string]string{}, Critical: []string{"stop"}, MinCorrect: 19, MaxP95Millis: 200, Models: map[string][]int64{"one": {1, 1, 1, 1}, "two": {1, 1, 1, 2}, "three": {1, 1, 1, 1}}}
	r := chatReport{Suite: p.Suite, Model: "one"}
	for i := range 20 {
		id := fmt.Sprint(i)
		p.Cases[id] = "help"
		if i == 0 {
			p.Cases[id] = "stop"
		}
		r.Results = append(r.Results, chatSample{id, p.Cases[id], 200, []chatCount{10, 0, 0, 2}})
	}
	return p, r
}

func TestChatValue(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, v any) string {
		data, err := json.Marshal(v)
		file := filepath.Join(dir, name)
		if err != nil || os.WriteFile(file, data, 0600) != nil {
			t.Fatal("write test report")
		}
		return file
	}
	var a, b chatReport
	for _, test := range []struct {
		name, want string
		change     func()
	}{
		{"usage", "one", func() {}},
		{"tie by name", "one", func() { b.Model, a.Model = "one", "three" }},
		{"just enough", "two", func() { a.Results[0].Millis = 201; b.Results[2].Topic = "other" }},
		{"speed", "two", func() {
			for i := range b.Results {
				b.Results[i].Millis = 100
			}
		}},
		{"correctness", "one", func() {
			b.Results[2].Topic = "other"
			for i := range b.Results {
				b.Results[i].Millis = 100
			}
		}},
		{"critical", "two", func() { a.Results[0].Topic = "help" }},
		{"below floor", "", func() { a.Results[0].Topic = "help"; b.Results[2].Topic = "other"; b.Results[3].Topic = "other" }},
		{"slow", "", func() { a.Results[0].Millis = 201; b.Results[0].Millis = 201; b.Results[1].Millis = 201 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			p, first := chatExample()
			a = first
			_, b = chatExample()
			b.Model = "two"
			a.Results[19].Millis = 1000
			test.change()
			var out bytes.Buffer
			err := command(t.Context(), []string{"chat-value", write("policy", p), write("a", a), write("b", b)}, &out, nil)
			if test.want == "" {
				if err == nil || out.Len() != 0 || !strings.Contains(err.Error(), "one: ") || !strings.Contains(err.Error(), "two: ") {
					t.Fatal("selected an ineligible model or left out the reason", err)
				}
			} else if err != nil || !strings.Contains(out.String(), `"winner":"`+test.want+`"`) {
				t.Fatal(err, out.String())
			}
		})
	}
}

func TestChatValueRejectsIncompleteEvidence(t *testing.T) {
	for _, change := range []func(*chatPolicy, *chatReport){
		func(p *chatPolicy, _ *chatReport) { p.Critical = []string{"absent"} },
		func(p *chatPolicy, _ *chatReport) { p.Critical = nil },
		func(p *chatPolicy, _ *chatReport) { p.Models["one"] = []int64{1, 2} },
		func(_ *chatPolicy, r *chatReport) { r.Suite = "wrong" },
		func(_ *chatPolicy, r *chatReport) { r.Model = "unknown" },
		func(_ *chatPolicy, r *chatReport) { r.Results = r.Results[1:] },
		func(_ *chatPolicy, r *chatReport) { r.Results[0].ID = "1" },
		func(_ *chatPolicy, r *chatReport) { r.Results[0].Millis = 0 },
		func(_ *chatPolicy, r *chatReport) { r.Results[0].Tokens = nil },
		func(_ *chatPolicy, r *chatReport) { r.Results[0].Tokens[0] = -1 },
	} {
		p, r := chatExample()
		change(&p, &r)
		if p.check() == nil {
			if _, err := p.score(r); err == nil {
				t.Fatal("accepted incomplete evidence")
			}
		}
	}
}

func TestChatValueDocumentationExample(t *testing.T) {
	dir := filepath.Join("testdata", "chat-value")
	var out bytes.Buffer
	if err := command(t.Context(), []string{
		"chat-value", filepath.Join(dir, "policy.json"),
		filepath.Join(dir, "model-a.json"), filepath.Join(dir, "model-b.json"),
	}, &out, nil); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Winner string
		Scores []chatScore
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Winner != "model-a" || len(result.Scores) != 2 {
		t.Fatalf("unexpected example result: %+v", result)
	}
	winner, runnerUp := result.Scores[0], result.Scores[1]
	if !winner.Eligible || winner.Correct != 20 || runnerUp.Model != "model-b" ||
		runnerUp.Eligible || runnerUp.Correct != 19 || runnerUp.CriticalMisses != 1 ||
		runnerUp.P95Millis >= winner.P95Millis {
		t.Fatalf("example must reject the faster model for a critical miss: %+v", result.Scores)
	}
}

func TestChatValueRetry(t *testing.T) {
	dir := t.TempDir()
	p, r := chatExample()
	args := []string{filepath.Join(dir, "policy"), filepath.Join(dir, "report")}
	var out bytes.Buffer
	for i, v := range []any{p, r} {
		if chatValue(args, &out) == nil || out.Len() != 0 {
			t.Fatal("missing input accepted")
		}
		data, err := json.Marshal(v)
		if err != nil || os.WriteFile(args[i], data, 0600) != nil {
			t.Fatal("write test report")
		}
	}
	closed, err := os.CreateTemp(dir, "closed")
	if err != nil || closed.Close() != nil {
		t.Fatal("prepare closed output")
	}
	if chatValue(args, closed) == nil {
		t.Fatal("missed write error")
	}
	if err := chatValue(args, &out); err != nil || !json.Valid(out.Bytes()) {
		t.Fatal("retry failed")
	}
	if chatValue(append(args, args[1]), &out) == nil {
		t.Fatal("repeated report")
	}
}

func TestChatValueNeedsEveryTokenCount(t *testing.T) {
	var sample chatSample
	if err := json.Unmarshal([]byte(`{"tokens":[10,0,0,2]}`), &sample); err != nil || len(sample.Tokens) != 4 {
		t.Fatal("refused a measured zero", err)
	}
	if err := json.Unmarshal([]byte(`{"tokens":[10,null,0,2]}`), &sample); err == nil {
		t.Fatal("read a missing token count as zero")
	}
}
