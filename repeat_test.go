package main

import (
	"archive/tar"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/devantler-tech/kturbine/cascade"
)

// commit adds a file to the repository of the bench and returns the new commit.
func (b *bench) commit(t *testing.T, name, text string) string {
	t.Helper()
	b.file(t, "origin/o/r/"+name, text)
	var out []byte
	for _, args := range [][]string{{"add", name}, {"commit", "-qm", "x"}, {"rev-parse", "HEAD"}} {
		cmd := exec.Command("git", append([]string{"-C", b.path("origin/o/r"), "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		var err error
		if out, err = cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	return strings.TrimSpace(string(out))
}

// newRepeats is a bench with two closed options and a list of merged changes.
func newRepeats(t *testing.T, tasks int) (b *bench, list string) {
	b = newBench(t)
	base := b.commit(t, "go.mod", "module m\n")
	merged := b.commit(t, "count_test.go", "package m // the answer\n")
	b.commit(t, "later", "later\n")
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := free.Addr().String()
	_ = free.Close()
	lanes := b.config["lanes"].(map[string]any)
	var options []any
	for _, name := range []string{"today", "other"} {
		lanes[name] = map[string]any{"agent": "ns/" + name, "runsPerDay": 90, "runsPerTask": 3, "closed": true}
		options = append(options, map[string]any{"name": name, "steps": []any{map[string]any{"lane": name, "model": "m", "effort": "high"}}})
	}
	b.config["repeat"] = map[string]any{"listen": address, "url": "http://" + address, "options": map[string]any{"fix": options}}
	b.config["listPrices"] = map[string]any{"m": map[string]any{"input": 1, "cached": 1, "written": 1, "output": 10}}
	var entries []any
	for i := range tasks {
		entries = append(entries, map[string]any{
			"id": fmt.Sprintf("o/r#%d", i+70), "type": "fix", "base": base, "dir": ".", "check": []string{"."}, "prompt": fmt.Sprintf("Count to two, %d.", i),
			"held": map[string]any{"commit": merged, "files": []string{"count_test.go"}},
		})
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	return b, b.file(t, "list", string(raw))
}

func (b *bench) runs(t *testing.T) (ended []cascade.Record) {
	t.Helper()
	for line := range strings.Lines(string(must(os.ReadFile(b.path("state/records"))))) {
		var l struct{ Run cascade.Record }
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatal(err)
		}
		if l.Run.Outcome != cascade.Started {
			ended = append(ended, l.Run)
		}
	}
	return ended
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

var address = regexp.MustCompile(`http://127\.0\.0\.1:\d+`)

func TestRepeats(t *testing.T) {
	b, list := newRepeats(t, 2)
	var code []string
	b.call = func() { // what an agent finds at the engine
		b.mu.Lock()
		at := address.FindString(b.asks[len(b.asks)-1])
		b.mu.Unlock()
		got := ""
		for _, name := range []string{"source", "modules", "work.json", "../list"} {
			resp, err := http.Get(at + "/" + name)
			if err != nil {
				t.Error(err)
				return
			}
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			got += fmt.Sprintf("%s %d;", name, resp.StatusCode)
			if name != "source" {
				continue
			}
			for r := tar.NewReader(strings.NewReader(string(raw))); ; {
				h, err := r.Next()
				if err != nil {
					break
				}
				got += h.Name + ","
			}
		}
		code = append(code, got)
	}
	out, err := b.start(t, "-repeat", list)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	runs := b.runs(t)
	var order []string
	for _, r := range runs {
		order = append(order, r.Task+" "+r.Workflow+" "+string(r.Outcome))
		if len(r.Repeat) != 64 || r.Pull != "" {
			t.Fatalf("the record doesn't say that it was a repeat: %+v", r)
		}
	}
	if want := []string{"o/r#70 today accepted", "o/r#70 other accepted", "o/r#71 other accepted", "o/r#71 today accepted"}; !slices.Equal(order, want) {
		t.Fatalf("%q", order)
	}

	// Both options get the same code and the same text, and neither says where the answer is.
	if len(code) != 4 || !slices.Equal(code, slices.Repeat(code[:1], 4)) || code[0] != "source 200;count,go.mod,"+"modules 200;work.json 404;../list 404;" {
		t.Fatalf("%q", code)
	}
	var texts []string
	for _, ask := range b.asks {
		var body struct {
			Params struct {
				Message struct{ Parts []struct{ Text string } }
			}
		}
		if err := json.Unmarshal([]byte(ask), &body); err != nil {
			t.Fatal(err)
		}
		texts = append(texts, body.Params.Message.Parts[0].Text)
	}
	if len(texts) != 4 || texts[0] != texts[1] || texts[2] != texts[3] || texts[0] == texts[2] {
		t.Fatalf("%q", texts)
	}
	for _, r := range runs {
		for _, text := range texts {
			if strings.Contains(text, r.Task) || strings.Contains(text, r.Repeat) || !strings.Contains(text, "=== RESULT ===") {
				t.Fatalf("the agent was told %s", text)
			}
		}
	}

	// Nothing happened outside: no claim, no branch, no draft.
	if b.read("claimed") != "" || b.hub != 0 || len(b.writes) != 0 {
		t.Fatalf("claims %q, GitHub was asked %d times", b.read("claimed"), b.hub)
	}
	if left := must(filepath.Glob(b.path("state/work/*"))); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}

	// Everything is done, so another start does nothing.
	if out, err := b.start(t, "-repeat", list); err != nil || out != "" || len(b.asks) != 4 {
		t.Fatalf("%v\n%s", err, out)
	}
	// The report compares them only when it is asked to, and real work never shows them.
	out, err = b.start(t, "-report")
	if err != nil || strings.Contains(out, "today") {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err = b.start(t, "-report", "-repeat", list)
	if err != nil || !strings.Contains(out, "fix, repeated tasks") || !strings.Contains(out, `"other": not enough yet: 2 of 30 tasks`) || strings.Contains(out, "single") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestARepeatNobodyCouldJudge(t *testing.T) {
	b, list := newRepeats(t, 1)
	b.model = "another"
	for range 3 {
		if _, err := b.start(t, "-repeat", list); err == nil || !strings.Contains(err.Error(), "was not judged") {
			t.Fatalf("it went on: %v", err)
		}
	}
	if _, err := b.start(t, "-repeat", list); err != nil || b.asked != 3 {
		t.Fatalf("the task is not out: %v, asked %d times", err, b.asked)
	}
	out, err := b.start(t, "-report", "-repeat", list)
	if err != nil || !strings.Contains(out, "Removed for all options: o/r#70\n") {
		t.Fatalf("%v\n%s", err, out)
	}
	// With another text it is another task, and the limit for one task counts from zero.
	b.model = "m"
	changed := strings.Replace(string(must(os.ReadFile(list))), "Count to two", "Please count to two", 1)
	if _, err := b.start(t, "-repeat", b.file(t, "changed", changed)); err != nil || b.asked != 5 {
		t.Fatalf("%v, asked %d times", err, b.asked)
	}
}

func TestOurOwnLimitCountsForNobody(t *testing.T) {
	b, list := newRepeats(t, 1)
	b.config["lanes"].(map[string]any)["today"].(map[string]any)["runsPerDay"] = 1
	b.model = "another"
	for range 5 { // the first is a try, the others are over the limit
		if _, err := b.start(t, "-repeat", list); err == nil {
			t.Fatal("it went on")
		}
	}
	out, err := b.start(t, "-report", "-repeat", list)
	if err != nil || !strings.Contains(out, "Removed for all options: none\n") || b.asked != 1 {
		t.Fatalf("%v, asked %d times\n%s", err, b.asked, out)
	}
	b.file(t, "stop", "")
	if _, err := b.start(t, "-repeat", list); err == nil || !strings.Contains(err.Error(), "stop switch") {
		t.Fatal(err)
	}
}

// A repeat that was cut off is lost. Nobody is asked about it on GitHub.
func TestARepeatThatWasCutOff(t *testing.T) {
	b, list := newRepeats(t, 1)
	if _, err := b.start(t, "-repeat", list); err != nil {
		t.Fatal(err)
	}
	begun, _, _ := strings.Cut(string(must(os.ReadFile(b.path("state/records")))), "\n")
	b.file(t, "state/records", begun+"\n")
	if _, err := b.start(t); err != nil {
		t.Fatal(err)
	}
	if runs := b.runs(t); len(runs) != 1 || runs[0].Outcome != cascade.Lost || runs[0].Repeat == "" || len(b.writes) != 0 {
		t.Fatalf("%+v, writes %q", runs, b.writes)
	}
}

func TestBadRepeats(t *testing.T) {
	b, list := newRepeats(t, 1)
	good := string(must(os.ReadFile(list)))
	for change, want := range map[[2]string]string{
		{`[{`, `[{"x":1,`}:                          "unknown field",
		{good, `[]`}:                                "is empty",
		{`"fix"`, `"feat"`}:                         "no options for type",
		{`Count to two`, `Do o/r#70`}:               "names neither",
		{`"count_test.go"`, `"count.go"`}:           "no path of a Go test",
		{`Count to two`, `/x`}:                      "start with a slash",
		{good, good[:len(good)-1] + "," + good[1:]}: "is there twice",
		{`"check":["."]`, `"check":["-exec=x"]`}:    "no package",
	} {
		changed := strings.Replace(good, change[0], change[1], 1)
		if _, err := b.start(t, "-repeat", b.file(t, "bad", changed)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", change[1], err)
		}
	}
	for _, args := range [][]string{{"-draft"}, {"-task", list}, {"-judge"}} {
		if _, err := b.start(t, append(args, "-repeat", list)...); err == nil {
			t.Errorf("it took %v too", args)
		}
	}
	lane := b.config["lanes"].(map[string]any)["other"].(map[string]any)
	for key, value := range map[string]any{"closed": false, "runsPerTask": 2} {
		old := lane[key]
		lane[key] = value
		if _, err := b.start(t, "-repeat", list); err == nil || !strings.Contains(err.Error(), "on a closed lane") {
			t.Errorf("%s: %v", key, err)
		}
		lane[key] = old
	}
	b.config["workflows"] = map[string]any{"fix": choice(map[string]any{"lane": "other", "model": "m", "effort": "high"})}
	if _, err := b.start(t); err == nil || !strings.Contains(err.Error(), "is closed") {
		t.Errorf("real work on a closed lane: %v", err)
	}
	if b.asked != 0 {
		t.Error("an agent was started")
	}
}
