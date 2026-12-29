// Package sendback sends an agent back to work when it ends its turn while there is still
// something it can start. Claude Code and Codex both ask a stop hook before they end a turn,
// and a hook that answers with a reason keeps the same conversation going. The hook (Ask)
// passes the question to the program that runs the agent, which knows the run's time and
// limits and decides here. Whatever goes wrong on the way, the run ends as it would without
// the hook.
package sendback

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const (
	maxQuestion = 4 << 20
	// mostTimes is the largest setting that is not taken for a mistake.
	mostTimes = 10
	// folderPrefix begins the name of the folder that holds a run's socket.
	folderPrefix = "sendback."
)

// readyTime bounds the question what can start. A hook's own time limit has to be longer.
var readyTime = 90 * time.Second

// shipping matches a command that opens, changes or finishes something on
// GitHub. A comment or a claim is none of these.
var shipping = regexp.MustCompile(`\bgit\b[^\n|;&]*\spush\b|\bgh\s+(pr|issue)\s+(create|edit|merge|ready|close|reopen)\b|\bgh\s+(workflow\s+run|run\s+rerun)\b|\bgh\s+api\b[^\n|;&]*(-X|--method)[ =]?(POST|PUT|PATCH|DELETE)\b|\bcreateCommitOnBranch\b`)

// Rules say when a run may be sent back, and what it is told then.
type Rules struct {
	// Times is how often one run may be sent back, from 1 to 10.
	Times int
	// Until is when a run is too old to start something else.
	Until time.Time
	// Ready counts what can start now (Count).
	Ready func(context.Context) (int, error)
	// Tell is what the agent is told, with the number that Ready found.
	Tell func(ready int) string
	// Hold says why the run must end whatever is ready, for example because its plan is
	// nearly used up, or nothing. It may be nil. It runs under the lock of Guard.
	Hold func(now time.Time) string
}

// Run is one run that may be sent back. The goroutine that reads the turn's stream tells it
// what it saw while the hook asks, so every use holds the lock. A nil Run is never sent back,
// and all its methods may be called.
type Run struct {
	rules   Rules
	socket  string
	mu      sync.Mutex
	session string
	times   int
	shipped int // the commands so far that change something on GitHub
	before  int // shipped when the run was last sent back
	why     string
}

// question is what both programs tell a stop hook, as far as it counts here.
type question struct {
	Session string `json:"session_id"`
	// Background are Claude Code's helpers and commands that still run. The turn
	// goes on when they end.
	Background []struct{ Status string } `json:"background_tasks"`
}

// Open listens for the hook of a run. The function it returns ends that, and says for the
// run's report how often the run was sent back and why it ended. After an error the run goes
// on without a hook.
func Open(ctx context.Context, rules Rules) (*Run, func() string, error) {
	if rules.Times < 1 || rules.Times > mostTimes {
		return nil, nil, fmt.Errorf("a run can be sent back 1 to %d times", mostTimes)
	}
	if rules.Ready == nil || rules.Tell == nil {
		return nil, nil, errors.New("the rules don't say what is ready or what to tell the agent")
	}
	clearKilled()
	folder, err := os.MkdirTemp("", folderPrefix)
	if err != nil {
		return nil, nil, err
	}
	r := &Run{rules: rules, socket: filepath.Join(folder, "s"), why: "its turn ended without the question"}
	listener, err := net.Listen("unix", r.socket)
	if err != nil {
		return nil, nil, errors.Join(err, os.RemoveAll(folder))
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			r.serve(ctx, connection)
		}
	}()
	return r, func() string {
		cancel()
		_ = listener.Close()
		<-done
		_ = os.RemoveAll(folder)
		r.mu.Lock()
		defer r.mu.Unlock()
		return fmt.Sprintf("Sent back to work: %d of at most %d times; the run ended because %s", r.times, r.rules.Times, r.why)
	}, nil
}

// clearKilled removes the sockets of runs that were killed. Nobody listens on them any more,
// while the socket of a run that is still going accepts the connection.
func clearKilled() {
	sockets, err := filepath.Glob(filepath.Join(os.TempDir(), folderPrefix+"*", "s"))
	if err != nil {
		return
	}
	for _, socket := range sockets {
		connection, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socket, Net: "unix"})
		if err == nil {
			_ = connection.Close()
		} else if errors.Is(err, syscall.ECONNREFUSED) {
			_ = os.RemoveAll(filepath.Dir(socket))
		}
	}
}

func (r *Run) serve(ctx context.Context, connection net.Conn) {
	defer func() { _ = connection.Close() }()
	// A hook that never finishes its question must not hold up the end of the run.
	defer context.AfterFunc(ctx, func() { _ = connection.Close() })()
	_ = connection.SetDeadline(time.Now().Add(readyTime + 10*time.Second))
	// Linux takes the answer back when a connection is closed with a part of the
	// question unread, so all of it is read first.
	input, err := io.ReadAll(io.LimitReader(connection, maxQuestion+1))
	var asked question
	if err != nil || json.Unmarshal(input, &asked) != nil {
		return
	}
	if reason := r.decide(ctx, asked, time.Now()); reason != "" {
		_ = json.NewEncoder(connection).Encode(map[string]string{"decision": "block", "reason": reason})
	}
}

// decide returns what the agent is told when it must go on, or nothing.
func (r *Run) decide(ctx context.Context, asked question, now time.Time) string {
	if !r.concerns(asked) {
		return ""
	}
	begun := time.Now()
	why := r.mustEnd(now)
	ready := 0
	if why == "" {
		ready, why = r.count(ctx)
	}
	if why == "" {
		// Counting takes a while, and the run's time or its plan can end meanwhile.
		why = r.mustEnd(now.Add(time.Since(begun)))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if why != "" {
		r.why = why
		return ""
	}
	r.times++
	r.before = r.shipped
	r.why = "it did not ask again"
	return r.rules.Tell(ready)
}

// concerns says whether the question is about the run's own turn, and about its end.
func (r *Run) concerns(asked question) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if asked.Session == "" || (r.session != "" && asked.Session != r.session) {
		return false
	}
	return len(asked.Background) == 0
}

// mustEnd says why the run ends whatever is ready.
func (r *Run) mustEnd(now time.Time) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.times >= r.rules.Times:
		return "that is the most a run is sent back"
	case r.times > 0 && r.shipped == r.before:
		return "it changed nothing since it was last sent back"
	case now.After(r.rules.Until):
		return "too little of its time was left"
	case r.rules.Hold != nil:
		return r.rules.Hold(now)
	}
	return ""
}

func (r *Run) count(ctx context.Context) (ready int, why string) {
	ctx, cancel := context.WithTimeout(ctx, readyTime)
	defer cancel()
	ready, err := r.rules.Ready(ctx)
	switch {
	case err != nil:
		return 0, "what is ready could not be read"
	case ready < 1:
		return 0, "nothing that is ready can start"
	}
	return ready, ""
}

// Count gives a question for Rules.Ready: it runs a command in a folder and reads the number
// that the pattern's first group finds in what it prints.
func Count(folder string, pattern *regexp.Regexp, command string, args ...string) func(context.Context) (int, error) {
	return func(ctx context.Context) (int, error) {
		list := exec.CommandContext(ctx, command, args...)
		list.Dir = folder
		// A command that takes too long ends with everything it started.
		list.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		list.Cancel = func() error { return syscall.Kill(-list.Process.Pid, syscall.SIGKILL) }
		list.WaitDelay = 5 * time.Second
		printed, err := list.Output()
		if err != nil {
			return 0, err
		}
		found := pattern.FindSubmatch(printed)
		if len(found) < 2 {
			return 0, errors.New("the command did not print how much is ready")
		}
		return strconv.Atoi(string(found[1]))
	}
}

// Session names the run's session, so that the end of another one, such as a helper's, is
// not judged. Until it is called every session counts.
func (r *Run) Session(id string) {
	if r != nil {
		r.Guard(func() { r.session = id })
	}
}

// SawCommand counts a command of the run that changes something on GitHub.
func (r *Run) SawCommand(command string) {
	if r != nil && shipping.MatchString(command) {
		r.Guard(func() { r.shipped++ })
	}
}

// SawClaude counts the commands in one of Claude Code's messages.
func (r *Run) SawClaude(line []byte) {
	if r == nil {
		return
	}
	var frame struct {
		Type    string
		Message struct {
			Content []struct {
				Type  string
				Input struct{ Command string }
			}
		}
	}
	if json.Unmarshal(line, &frame) != nil || frame.Type != "assistant" {
		return
	}
	for _, block := range frame.Message.Content {
		if block.Type == "tool_use" {
			r.SawCommand(block.Input.Command)
		}
	}
}

// Guard makes a change of something that Rules.Hold reads.
func (r *Run) Guard(change func()) {
	if r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
	}
	change()
}

// Socket is where the run's hook has to ask, or nothing for a run without one.
func (r *Run) Socket() string {
	if r == nil {
		return ""
	}
	return r.socket
}

// Ask is the stop hook. It writes the answer of the run that listens on this socket, or
// nothing, and the turn ends. Without a socket nothing is asked.
func Ask(socket string, asked io.Reader, answer io.Writer) error {
	if socket == "" {
		return nil
	}
	input, err := io.ReadAll(io.LimitReader(asked, maxQuestion+1))
	if err != nil {
		return err
	}
	if len(input) > maxQuestion {
		return errors.New("the question is too long")
	}
	connection, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return err
	}
	defer func() { _ = connection.Close() }()
	_ = connection.SetDeadline(time.Now().Add(readyTime + 15*time.Second))
	if _, err := connection.Write(input); err != nil {
		return err
	}
	if err := connection.CloseWrite(); err != nil {
		return err
	}
	// Read all of it first, so a broken answer is none.
	output, err := io.ReadAll(io.LimitReader(connection, maxQuestion))
	if err != nil {
		return err
	}
	_, err = answer.Write(output)
	return err
}
