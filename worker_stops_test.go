package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// The daemon keeps a worker until rm, even across a hard stop of its client.
// At the requested cut, wait for the test to kill the engine before replying.
const workerScript = `#!/bin/sh
set -eu
cd "$(dirname "$0")"
case "$1" in
ps) if test -f live; then cat live; fi; exit 0 ;;
create|start|network|rm) stage=$1 ;;
exec)
  if test "$2" = --interactive; then stage=copy
  elif test -f offline; then stage=check
  else stage=fetch
  fi ;;
*) exit 2 ;;
esac
pause() {
  if test -n "${KTURBINE_TEST_ENGINE:-}" && test "$1 $stage" = "$KTURBINE_TEST_CUT"; then
    curl -fsS "$KTURBINE_TEST_SEEN"
    exit 1
  fi
}
pause before
case $stage in
create) echo "$3" > live ;;
copy) cat >/dev/null ;;
network) touch offline ;;
rm) test "$3" = "$(cat live)"; rm live; echo removed >> claimed ;;
esac
echo "$stage" >> stages
pause after
`

func TestWorkerStops(t *testing.T) {
	steps := []string{"create", "start", "copy", "fetch", "network", "check", "rm"}
	for i, step := range steps {
		for _, when := range []string{"before", "after"} {
			t.Run(when+" "+step, func(t *testing.T) {
				b := newBench(t)
				seen, release := make(chan struct{}, 1), make(chan struct{})
				notify := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
					seen <- struct{}{}
					<-release
				}))
				defer notify.Close()
				t.Setenv("KTURBINE_TEST_CUT", when+" "+step)
				t.Setenv("KTURBINE_TEST_SEEN", notify.URL)
				b.file(t, "docker", workerScript)
				b.file(t, "task", good)
				if _, err := b.start(t, "-create"); err != nil {
					t.Fatal(err)
				}
				func() {
					defer close(release)
					b.kill(t, seen)
				}()

				// No retry can recreate a worker or ask the agent to repeat work.
				done := i
				if when == "after" {
					done++
				}
				if got := b.read("stages"); got != strings.Join(steps[:done], " ") {
					t.Fatalf("unexpected steps before stop: %s", got)
				}
				want := append([]string(nil), steps[:done]...)
				if done > 0 && done < len(steps) {
					want = append(want, "rm")
				}
				for range 2 {
					if _, err := b.start(t); err != nil {
						t.Fatal(err)
					}
					if got := b.read("stages"); got != strings.Join(want, " ") || b.read("live") != "" {
						t.Fatalf("steps after restart: %s, live: %s", got, b.read("live"))
					}
					claims := b.read("claimed")
					removed := strings.Index(claims, "removed")
					if strings.Count(claims, "retire") != 1 || done > 0 && (removed < 0 || removed > strings.Index(claims, "retire")) {
						t.Fatalf("worker must end before claim release: %s", claims)
					}
					checkWorkerRecovery(t, b)
				}
			})
		}
	}
}

func checkWorkerRecovery(t *testing.T, b *bench) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.asked != 1 || len(b.writes) != 0 {
		t.Fatalf("agent requests %d, GitHub writes %d", b.asked, len(b.writes))
	}
	if strings.Count(b.read("state/runs-plan"), `"kind":"reserve"`) != 1 || b.read("state/money") != "" {
		t.Fatal("expected exactly one subscription run and no paid calls")
	}
	if got := b.read("state/records"); strings.Count(got, `"outcome":"lost"`) != 1 || strings.Contains(got, `"outcome":"accepted"`) {
		t.Fatalf("records after the stop: %s", got)
	}
	for _, dir := range []string{"claims", "notes", "work"} {
		if entries, err := os.ReadDir(b.path("state/" + dir)); err != nil || len(entries) != 0 {
			t.Fatalf("cleanup of %s: %v %v", dir, entries, err)
		}
	}
}
