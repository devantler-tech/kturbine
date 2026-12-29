package sendback

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var countPattern = regexp.MustCompile(`^list: [^\n]*open=([0-9]+) `)

const sevenReady = `echo 'list: ready=9 open=7 blocked=2'`

// rules let a run go on while the shell command says that something is ready.
func rules(times int, list string) Rules {
	return Rules{
		Times: times,
		Until: time.Now().Add(time.Hour),
		Ready: Count("", countPattern, "sh", "-c", list),
		Tell:  func(ready int) string { return fmt.Sprintf("%d can start", ready) },
	}
}

func TestARunIsSentBackOnlyWhenItCanGoOn(t *testing.T) {
	previous := readyTime
	readyTime = time.Second
	t.Cleanup(func() { readyTime = previous })
	for name, tc := range map[string]struct {
		list string
		late bool
		hold string
		want string
	}{
		"work is ready":       {list: sevenReady},
		"nothing ready":       {list: `echo 'list: ready=3 open=0 blocked=3'`, want: "nothing that is ready can start"},
		"plan nearly used up": {list: sevenReady, hold: "its plan is nearly used up", want: "its plan is nearly used up"},
		"too little time":     {list: sevenReady, late: true, want: "too little of its time"},
		"list fails":          {list: sevenReady + "; exit 2", want: "could not be read"},
		"list is no list":     {list: "echo hello", want: "could not be read"},
		"list never answers":  {list: "sleep 30", want: "could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			r := &Run{rules: rules(3, tc.list)}
			r.rules.Hold = func(time.Time) string { return tc.hold }
			if tc.late {
				r.rules.Until = time.Now().Add(-time.Minute)
			}
			begun := time.Now()
			told := r.decide(t.Context(), question{Session: "s"}, begun)
			if want := map[bool]string{true: "7 can start"}[tc.want == ""]; told != want || !strings.Contains(r.why, tc.want) {
				t.Fatalf("told %q, because %q", told, r.why)
			}
			if time.Since(begun) > 5*time.Second {
				t.Fatal("the list held up the run")
			}
		})
	}
}

func TestARunIsNotSentBackForever(t *testing.T) {
	r := &Run{rules: rules(3, sevenReady)}
	ask := func() bool { return r.decide(t.Context(), question{Session: "s"}, time.Now()) != "" }
	for i := range 3 {
		if !ask() {
			t.Fatalf("time %d: not sent back: %s", i+1, r.why)
		}
		r.SawCommand("cd x && git push origin HEAD")
	}
	if ask() || !strings.Contains(r.why, "the most") {
		t.Fatalf("sent back more often than the rules allow: %s", r.why)
	}

	r = &Run{rules: r.rules}
	if !ask() {
		t.Fatal(r.why)
	}
	r.SawCommand("gh pr comment 1 --body x; git status")
	if ask() || !strings.Contains(r.why, "changed nothing") {
		t.Fatalf("sent back again after it changed nothing: %s", r.why)
	}
}

func TestOnlyTheRunsOwnEndIsJudged(t *testing.T) {
	r := &Run{rules: rules(3, sevenReady)}
	r.Session("s")
	for name, asked := range map[string]question{
		"another session": {Session: "other"},
		"no session":      {},
		"helpers running": {Session: "s", Background: []struct{ Status string }{{"running"}}},
	} {
		if r.decide(t.Context(), asked, time.Now()) != "" || r.times != 0 {
			t.Errorf("%s: sent back", name)
		}
	}
}

func TestWhatCountsAsAChange(t *testing.T) {
	for command, want := range map[string]int{
		"git -C work push -u origin HEAD":                          1,
		"gh pr create --draft --title x":                           1,
		"gh pr merge 7 --squash":                                   1,
		"gh issue close 3":                                         1,
		"gh api --method PATCH repos/o/r/issues/1 -f state=closed": 1,
		"gh pr view 7 --json title":                                0,
		"gh api repos/o/r/issues/1":                                0,
		"git status; echo push":                                    0,
		"gh issue comment 3 --body done":                           0,
	} {
		r := &Run{}
		r.SawClaude([]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","input":{"command":"` + command + `"}}]}}`))
		if r.shipped != want {
			t.Errorf("%q counts %d times", command, r.shipped)
		}
	}
}

func TestTheHookAsksTheRunItBelongsTo(t *testing.T) {
	r, end, err := Open(t.Context(), rules(2, sevenReady))
	if err != nil {
		t.Fatal(err)
	}
	r.Session("s")
	ask := func(asked string) string {
		var answer strings.Builder
		if err := Ask(r.Socket(), strings.NewReader(asked), &answer); err != nil {
			t.Fatal(err)
		}
		return answer.String()
	}
	// A long question arrives in pieces, and what follows the object is read too.
	long := `{"session_id":"s","background_tasks":[],"last_assistant_message":"` + strings.Repeat("x", 300<<10) + `"}` + strings.Repeat("\n", 5000)
	if got, want := ask(long), `{"decision":"block","reason":"7 can start"}`+"\n"; got != want {
		t.Fatalf("got %q", got)
	}
	for _, asked := range []string{`{"session_id":"s"}`, `not JSON`} {
		if got := ask(asked); got != "" {
			t.Fatalf("%s: got %q", asked, got)
		}
	}
	if got, want := end(), "Sent back to work: 1 of at most 2 times; the run ended because it changed nothing since it was last sent back"; got != want {
		t.Fatalf("the report says %q", got)
	}
	if _, err := os.Stat(filepath.Dir(r.Socket())); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the socket is left behind")
	}
	if err := Ask(r.Socket(), strings.NewReader("{}"), io.Discard); err == nil {
		t.Fatal("a hook without its run is no error")
	}
}

func TestAHookThatIsStillAskingEndsWithTheRun(t *testing.T) {
	asking := make(chan struct{})
	slow := rules(2, "")
	slow.Ready = func(ctx context.Context) (int, error) {
		close(asking)
		return Count("", countPattern, "sleep", "30")(ctx)
	}
	r, end, err := Open(t.Context(), slow)
	if err != nil {
		t.Fatal(err)
	}
	asked := make(chan error, 1)
	go func() { asked <- Ask(r.Socket(), strings.NewReader(`{"session_id":"s"}`), io.Discard) }()
	<-asking
	begun := time.Now()
	end()
	if err := <-asked; err != nil {
		t.Logf("hook stopped with the run: %v", err)
	}
	if time.Since(begun) > 8*time.Second {
		t.Fatal("the hook held up the end of the run")
	}
}

func TestARunWithoutRulesIsNeverSentBack(t *testing.T) {
	complete := rules(1, sevenReady)
	for name, wrong := range map[string]Rules{
		"never":            {Ready: complete.Ready, Tell: complete.Tell},
		"too often":        {Times: 11, Ready: complete.Ready, Tell: complete.Tell},
		"nothing to count": {Times: 1, Tell: complete.Tell},
		"nothing to say":   {Times: 1, Ready: complete.Ready},
	} {
		if r, _, err := Open(t.Context(), wrong); err == nil || r != nil {
			t.Errorf("%s: a run may be sent back", name)
		}
	}
	var none *Run
	changed := false
	none.Session("s")
	none.SawCommand("git push")
	none.SawClaude([]byte("{}"))
	none.Guard(func() { changed = true })
	if !changed {
		t.Error("a change was left out because the run is never sent back")
	}
	var answer strings.Builder
	if err := Ask(none.Socket(), strings.NewReader("{}"), &answer); err != nil || answer.Len() != 0 {
		t.Fatalf("the hook of such a run said %q, %v", answer.String(), err)
	}
}

func TestTheSocketOfAKilledRunIsRemovedAndNoOther(t *testing.T) {
	// Not t.TempDir: with the test's name in it, the path can be too long for a socket.
	folder, err := os.MkdirTemp("/tmp", "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(folder) }()
	t.Setenv("TMPDIR", folder)
	going, end, err := Open(t.Context(), rules(1, sevenReady))
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	killed := filepath.Join(os.TempDir(), folderPrefix+"killed", "s")
	if err := os.Mkdir(filepath.Dir(killed), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: killed, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	_, endNext, err := Open(t.Context(), rules(1, sevenReady))
	if err != nil {
		t.Fatal(err)
	}
	defer endNext()
	if _, err := os.Stat(filepath.Dir(killed)); !errors.Is(err, os.ErrNotExist) {
		t.Error("the killed run's socket stays behind")
	}
	var answer strings.Builder
	if err := Ask(going.Socket(), strings.NewReader(`{"session_id":"s"}`), &answer); err != nil || answer.Len() == 0 {
		t.Errorf("a run that is still going lost its socket: %q, %v", answer.String(), err)
	}
}

func TestAHookThatNeverFinishesItsQuestionEndsWithTheRun(t *testing.T) {
	r, end, err := Open(t.Context(), rules(2, sevenReady))
	if err != nil {
		t.Fatal(err)
	}
	connection, err := net.Dial("unix", r.Socket())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	if _, err := io.WriteString(connection, `{"session_id":`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // Until the run reads it.
	begun := time.Now()
	end()
	if time.Since(begun) > 5*time.Second {
		t.Fatal("the hook held up the end of the run")
	}
}

func TestARunThatMustEndMeanwhileIsNotSentBack(t *testing.T) {
	for want, change := range map[string]func(*Run){
		"too little of its time":     func(r *Run) { r.rules.Until = time.Now().Add(-time.Second) },
		"its plan is nearly used up": func(r *Run) { r.rules.Hold = func(time.Time) string { return "its plan is nearly used up" } },
	} {
		r := &Run{rules: rules(3, "")}
		r.rules.Ready = func(context.Context) (int, error) {
			r.Guard(func() { change(r) })
			return 7, nil
		}
		if told := r.decide(t.Context(), question{Session: "s"}, time.Now()); told != "" || !strings.Contains(r.why, want) {
			t.Errorf("told %q, because %q", told, r.why)
		}
	}
}
