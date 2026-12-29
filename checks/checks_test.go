package checks

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/work"
)

const script = `test "$(cat want)" = "$(cat have)" || { echo "have $(cat have)"; exit 1; }`

// collect finishes one answer that changes the file "have" from 1 to the given text.
func collect(t *testing.T, want, have string) string {
	t.Helper()
	origin := t.TempDir()
	for name, text := range map[string]string{"want": want, "have": "1", ".gitattributes": "want export-ignore"} {
		if err := os.WriteFile(filepath.Join(origin, name), []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null", "commit", "-qm", "x"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = origin
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	store := &work.Store{Dir: t.TempDir(), URL: func(string) string { return "file://" + origin }, MaxLines: 9, MaxFiles: 9}
	dir, err := store.Collect(context.Background(), cascade.Task{ID: "o/r#1"}, "=== RESULT ===\ntitle: fix: x\nwhy: y\nwhat: z\n=== PATCH ===\ndiff --git a/have b/have\n--- a/have\n+++ b/have\n@@ -1 +1 @@\n-1\n+"+have+"\n=== END ===")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// This runs real containers. CHECK_IMAGE names one with a shell, tar and wget, by its digest.
func TestChecksInARealContainer(t *testing.T) {
	image := os.Getenv("CHECK_IMAGE")
	if image == "" {
		t.Skip("CHECK_IMAGE is not set")
	}
	const online = `wget -q -T 20 -O /dev/null https://proxy.golang.org/golang.org/x/net/@v/list`
	for name, tc := range map[string]struct {
		want, have string
		plan       Plan
		passed     bool
		said, err  string
	}{
		"passes":              {want: "1", have: "2", plan: Plan{Check: "true"}, passed: true},
		"the change broke it": {want: "1", have: "2", plan: Plan{Check: script}, said: "have 2"},
		"it was broken":       {want: "3", have: "2", plan: Plan{Check: script}, err: "also fail without"},
		"not a patch":         {want: "1", have: "2\n+3", plan: Plan{Check: script}, said: "have 2\n3"},
		"fetch has network, the check has none": {want: "1", have: "2", passed: true, plan: Plan{
			Fetch: online + "; echo kept > $HOME/f", Check: "cat $HOME/f; ! " + online}},
		"no rights and no secrets": {want: "1", have: "2", passed: true, plan: Plan{
			Env:   map[string]string{"A": "b c"},
			Check: `test "$(id -u)" != 0 && test "$A" = "b c" && ! touch /etc/x && ! touch /var/tmp/x && touch /tmp/x $HOME/x x && ! env | grep -i "token\|secret\|GH_\|AUTH" && test ! -e /var/run/docker.sock && grep -q "CapEff:.0*$" /proc/self/status`}},
		"download failed": {want: "1", have: "2", plan: Plan{Fetch: "exit 1", Check: "true"}, err: "fetch"},
		"no such program": {want: "1", have: "2", plan: Plan{Check: "nonsense-program"}, err: "to their end"},
		"hangs":           {want: "1", have: "2", plan: Plan{Limit: 3 * time.Second, Check: `test "$(cat have)" = 1 || sleep 60`}, said: "did not end"},
		"says a lot":      {want: "1", have: "2", plan: Plan{Check: `test "$(cat have)" = 1 || { yes | head -c 100000; echo the end; exit 1; }`}, said: "the end"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.plan.Image = image
			if tc.plan.Limit == 0 {
				tc.plan.Limit = time.Minute
			}
			if tc.plan.Fetch == "" {
				tc.plan.Fetch = "true"
			}
			gate := &Gate{Plans: map[string]Plan{"o/r": tc.plan}, Docker: "docker", Memory: "256m", CPUs: "1", Label: "kturbine-test"}
			passed, said, err := gate.Check(context.Background(), cascade.Task{ID: "o/r#1"}, collect(t, tc.want, tc.have))
			if passed != tc.passed || (err != nil) != (tc.err != "") || err != nil && !strings.Contains(err.Error(), tc.err) || !strings.Contains(said, tc.said) || len(said) > maxEvidence+100 {
				t.Fatalf("passed %v, said %q, %v", passed, said, err)
			}
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	gate := &Gate{Plans: map[string]Plan{"o/r": {Image: image, Limit: time.Minute, Fetch: "true", Check: "sleep 50"}}, Docker: "docker", Memory: "64m", CPUs: "1", Label: "kturbine-test"}
	if passed, _, err := gate.Check(ctx, cascade.Task{ID: "o/r#1"}, collect(t, "1", "2")); passed || err == nil {
		t.Fatalf("a run that was stopped counted: %v %v", passed, err)
	}
	if left, err := exec.Command("docker", "ps", "-aq", "--filter", "label=kturbine-test").Output(); err != nil || len(left) > 0 {
		t.Fatalf("left behind: %s %v", left, err)
	}
}

func TestAPlanHasToBeComplete(t *testing.T) {
	dir := collect(t, "1", "2")
	for name, plans := range map[string]map[string]Plan{
		"none": {}, "no limit": {"o/r": {Image: "x@sha256:1"}}, "movable image": {"o/r": {Image: "x:latest", Limit: time.Second}},
	} {
		if passed, _, err := (&Gate{Plans: plans, Docker: "false"}).Check(context.Background(), cascade.Task{ID: "o/r#1"}, dir); passed || err == nil {
			t.Fatalf("%s: %v %v", name, passed, err)
		}
	}
}

func TestABadAnswerIsRejectedWithItsReason(t *testing.T) {
	passed, said, err := (&Gate{}).Check(context.Background(), cascade.Task{ID: "o/r#1"}, collect(t, "1", "1\n-7"))
	if passed || err != nil || !strings.Contains(said, "does not apply") {
		t.Fatalf("%v %q %v", passed, said, err)
	}
}

// Real public repositories, downloaded and checked without a change and with a
// broken one. LIVE_CHECKS=1 turns it on.
func TestReviewedPlans(t *testing.T) {
	if os.Getenv("LIVE_CHECKS") == "" {
		t.Skip("LIVE_CHECKS is not set")
	}
	store := &work.Store{Dir: t.TempDir(), URL: func(repo string) string { return "https://github.com/" + repo }, MaxLines: 200, MaxFiles: 10}
	gate := &Gate{Plans: Reviewed(), Docker: "docker", Memory: "6g", CPUs: "2", Label: "kturbine-test"}
	for repo := range Reviewed() {
		for body, want := range map[string]bool{"": true, "t.Fatal(\\\"broken on purpose\\\")": false} {
			body = strings.ReplaceAll(body, `\"`, `"`)
			patch := "diff --git a/zz/zz_test.go b/zz/zz_test.go\nnew file mode 100644\n--- /dev/null\n+++ b/zz/zz_test.go\n@@ -0,0 +1,7 @@\n+package zz\n+\n+import \"testing\"\n+\n+func TestZ(t *testing.T) {\n+\tt.Log()\n"
			if body != "" {
				patch += "+\t" + body + "\n"
			}
			patch += "+}\n"
			dir, err := store.Collect(t.Context(), cascade.Task{ID: repo + "#1"}, "=== RESULT ===\ntitle: test: x\nwhy: y\nwhat: z\n=== PATCH ===\n"+patch+"=== END ===")
			if err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			passed, said, err := gate.Check(t.Context(), cascade.Task{ID: repo + "#1"}, dir)
			t.Logf("%s: passed %v in %s, %v", repo, passed, time.Since(started).Round(time.Second), err)
			if err != nil || passed != want || !want && !strings.Contains(said, "broken on purpose") {
				t.Errorf("%s: wanted %v, said %s", repo, want, said)
			}
		}
	}
}

// A scripted container program. It keeps every tree it is given, and answers the
// check with the number in the file exit-<content of "have">.
const fakeDocker = `#!/bin/sh
cd DIR || exit 9
for last; do :; done
case "$1 $2" in
"exec --interactive") rm -rf tree; mkdir tree; tar -xf - -C tree; what="copy $(cat tree/have) $(cat tree/want)" ;;
"exec "*) what="exec $last" ;;
*) what="$1" ;;
esac
echo "$what" >> log
case "$what" in
"exec CHECK") cat said 2>/dev/null; exit "$(cat "exit-$(cat tree/have)" 2>/dev/null || echo 0)" ;;
"exec true") test ! -e gone || { echo "No such container"; exit 1; } ;;
create) echo "Unable to find image locally" >&2; test ! -e nospace || exit 1 ;;
ps) cat old 2>/dev/null ;;
rm) echo "$*" >> removed; echo "No such container"; exit 1 ;;
esac
exit 0
`

func TestTheGateDecides(t *testing.T) {
	const once = "create,start,copy %s 1,exec FETCH,network,exec CHECK,"
	first, second := strings.ReplaceAll(once, "%s", "2"), strings.ReplaceAll(once, "%s", "1")
	for name, tc := range map[string]struct {
		files  map[string]string
		passed bool
		err    string
		log    string
	}{
		"passes":                  {passed: true, log: first + "rm"},
		"the change broke it":     {files: map[string]string{"exit-2": "1"}, log: first + "exec true,rm," + second + "rm"},
		"it was broken":           {files: map[string]string{"exit-2": "1", "exit-1": "1"}, err: "also fail without", log: first + "exec true,rm," + second + "exec true,rm"},
		"out of memory":           {files: map[string]string{"exit-2": "137"}, err: "to their end", log: first + "rm"},
		"worker terminated":       {files: map[string]string{"exit-2": "143"}, err: "to their end", log: first + "rm"},
		"exit status lost":        {files: map[string]string{"exit-2": "255"}, err: "to their end", log: first + "rm"},
		"a compiler was killed":   {files: map[string]string{"exit-2": "1", "said": "x: /go/compile: signal: killed\nFAIL x\n"}, err: "memory or disk", log: first + "rm"},
		"the disk is full":        {files: map[string]string{"exit-2": "1", "said": "write /tmp/x: no space left on device\n"}, err: "memory or disk", log: first + "rm"},
		"read-only disk":          {files: map[string]string{"exit-2": "1", "said": "write /tmp/x: read-only file system\n"}, err: "memory or disk", log: first + "rm"},
		"disk quota":              {files: map[string]string{"exit-2": "1", "said": "write /tmp/x: disk quota exceeded\n"}, err: "memory or disk", log: first + "rm"},
		"the container went away": {files: map[string]string{"exit-2": "1", "gone": ""}, err: "went away", log: first + "exec true,rm"},
		"no container":            {files: map[string]string{"nospace": ""}, err: "create", log: "create,rm"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for file, text := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			docker := filepath.Join(dir, "docker")
			if err := os.WriteFile(docker, []byte(strings.Replace(fakeDocker, "DIR", "'"+dir+"'", 1)), 0o700); err != nil {
				t.Fatal(err)
			}
			gate := &Gate{Plans: map[string]Plan{"o/r": {Image: "x@sha256:1", Fetch: "FETCH", Check: "CHECK", Limit: time.Minute}}, Docker: docker, Label: "l"}
			passed, _, err := gate.Check(context.Background(), cascade.Task{ID: "o/r#1"}, collect(t, "1", "2"))
			if passed != tc.passed || (err != nil) != (tc.err != "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("passed %v, %v", passed, err)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "log"))
			if got := strings.ReplaceAll(strings.TrimSpace(string(raw)), "\n", ","); err != nil || got != tc.log {
				t.Fatalf("got  %s\nwant %s\n%v", got, tc.log, err)
			}
			// Every container that was made is removed by its own name.
			raw, _ = os.ReadFile(filepath.Join(dir, "removed"))
			if strings.Count(string(raw), "rm --force kturbine-check-") != strings.Count(tc.log, "rm") {
				t.Fatalf("removed %s", raw)
			}
		})
	}
}

func TestCleanRemovesOldContainers(t *testing.T) {
	dir := t.TempDir()
	docker := filepath.Join(dir, "docker")
	const script = `#!/bin/sh
cd "$(dirname "$0")" || exit 1
case "$1" in
ps) echo "daemon warning" >&2; cat old ;;
rm) test "$2" = --force || exit 2; shift 2; printf '%s\n' "$@" >> removed ;;
*) exit 2 ;;
esac
`
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{"", "a1\nb2\n", strings.Repeat("123456789abc\n", maxEvidence/12)} {
		if err := os.WriteFile(filepath.Join(dir, "old"), []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := (&Gate{Docker: docker, Label: "l"}).Clean(t.Context()); err != nil {
			t.Fatal(err)
		}
		if raw, _ := os.ReadFile(filepath.Join(dir, "removed")); string(raw) != old {
			t.Fatalf("removed %.60q, want %.60q", raw, old)
		}
		_ = os.Remove(filepath.Join(dir, "removed"))
	}
}

// Docker can finish creating a container after the client waiting for it is killed.
func TestCancelDuringContainerCreation(t *testing.T) {
	dir := t.TempDir()
	docker := filepath.Join(dir, "docker")
	const delayed = `#!/bin/sh
cd "$(dirname "$0")" || exit 1
case "$1" in
create) echo "$3" > requested; while [ ! -e created ]; do sleep 0.01; done ;;
rm) test -e created || { echo "No such container"; exit 1; }
    echo "$3" > removed ;;
*) echo "$1" > unexpected; exit 1 ;;
esac
`
	if err := os.WriteFile(docker, []byte(delayed), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		gate := &Gate{Docker: docker}
		_, end, err := gate.container(ctx, Plan{}, nil, "")
		finished <- errors.Join(err, end())
	}()
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		return string(b)
	}
	started := time.Now()
	for read("requested") == "" {
		if time.Since(started) > 5*time.Second {
			t.Fatal("Docker did not receive the create request")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	// The daemon makes the name visible only after cancellation.
	time.Sleep(100 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(dir, "created"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := <-finished
	if read("removed") != read("requested") || read("unexpected") != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled create left %q, removed %q, unexpected %q, error %v",
			read("requested"), read("removed"), read("unexpected"), err)
	}
}
