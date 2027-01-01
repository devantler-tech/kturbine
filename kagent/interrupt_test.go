package kagent

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
)

// A fresh client has only the durable notes and the service, never a live
// lane. Like the engine it leaves claim release to FreeAll after cleanup.
func restartClient(c *Client) *Client {
	return &Client{
		Notes: c.Notes, URL: c.URL, HTTP: c.HTTP, Poll: c.Poll, Grace: c.Grace,
		Free: func(string) error { return nil },
	}
}

func recoverTwice(t *testing.T, c *Client, f *fake) {
	t.Helper()
	var first string
	for i := range 2 {
		if err := restartClient(c).Recover(t.Context(), "a"); err != nil {
			t.Fatal(err)
		}
		if files, err := os.ReadDir(c.Notes); err != nil || len(files) != 0 {
			t.Fatalf("session notes after restart: %v %v", files, err)
		}
		got := strings.Join(f.seen(), " ")
		if i == 1 && got != first {
			t.Fatalf("second recovery did more work: %s then %s", first, got)
		}
		first = got
	}
}

// direct answers from the fake without a connection. Every call is on the record
// before the client goes on, even one the client gave up on: over a connection,
// such a call can reach the record after the test has read it.
func direct(f *fake) http.RoundTripper {
	return roundTrip(func(req *http.Request) (*http.Response, error) {
		defer func() { _ = req.Body.Close() }()
		reply := httptest.NewRecorder()
		f.ServeHTTP(reply, req)
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		return reply.Result(), nil
	})
}

// Stop in the transport without returning control to the session's normal
// error path. The fake still knows any request it finished before the cut.
func TestSessionStops(t *testing.T) {
	for cut, want := range map[string]string{
		"before SendMessage": "open SendMessage CancelTask",
		"after SendMessage":  "open SendMessage SendMessage CancelTask",
		"before GetTask":     "open SendMessage CancelTask",
		"after GetTask":      "open SendMessage GetTask CancelTask",
		"before CancelTask":  "open SendMessage GetTask close CancelTask",
		"after CancelTask":   "open SendMessage GetTask close CancelTask CancelTask GetTask",
	} {
		t.Run(cut, func(t *testing.T) {
			f := &fake{states: []string{"INPUT_REQUIRED", "CANCELED"}, cancel: []string{"CANCELED", "ERROR"}}
			c := start(t, f)
			stopped := errors.New("stop the engine")
			interrupt := func(where string) {
				if cut == where {
					panic(stopped)
				}
			}
			service := c.HTTP
			c.HTTP = &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
				defer func() { _ = req.Body.Close() }()
				body, err := req.GetBody()
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = body.Close() }()
				var call struct{ Method string }
				if err := json.NewDecoder(body).Decode(&call); err != nil {
					t.Fatal(err)
				}
				interrupt("before " + call.Method)
				reply := httptest.NewRecorder()
				f.ServeHTTP(reply, req)
				interrupt("after " + call.Method)
				return reply.Result(), nil
			})}
			func() {
				defer func() {
					if got := recover(); got != stopped {
						t.Fatalf("expected to stop at %s, got %v", cut, got)
					}
				}()
				_, _ = run(c)
			}()
			c.HTTP = service
			n, err := c.load("a")
			if err != nil || n == nil || n.Message.ID == "" || n.Claim != "new proof" {
				t.Fatalf("missing recovery note: %v %v", n, err)
			}
			if (n.Task == "") != strings.HasSuffix(cut, "SendMessage") {
				t.Fatalf("unexpected task in recovery note: %q", n.Task)
			}
			recoverTwice(t, c, f)
			if got := strings.Join(f.seen(), " "); got != want || len(f.tasks) != 1 || f.tasks[n.Message.ID] == "" {
				t.Fatalf("one session expected for the saved message, got %d: %s", len(f.tasks), got)
			}
		})
	}
}

func TestSessionHolds(t *testing.T) {
	for _, fault := range []string{"model changed", "poll lost", "cancel reply lost", "service down"} {
		t.Run(fault, func(t *testing.T) {
			f := &fake{states: []string{"INPUT_REQUIRED", "CANCELED"}}
			c := start(t, f)
			c.HTTP = &http.Client{Transport: direct(f)}
			reason := "asked for input"
			switch fault {
			case "model changed":
				f.states = []string{"WORKING", "WORKING", "COMPLETED"}
				c.Allowed = func() error {
					f.mu.Lock()
					defer f.mu.Unlock()
					if f.polls == 1 {
						f.history = append(f.history, "[lane] this turn was served by changed")
					}
					return nil
				}
				reason = "model m, but changed answered"
			case "poll lost":
				f.states = []string{"LOST"}
				reason = "lost the session"
			case "cancel reply lost":
				f.cancel = []string{"LOST"}
			case "service down":
				f.states = []string{"INPUT_REQUIRED", "LOST"}
				f.cancel = []string{"LOST"}
				c.Grace = 50 * time.Millisecond
				reason = "lane a stays closed"
			}
			if work, err := run(c); work != "" || err == nil || !strings.Contains(err.Error(), reason) ||
				errors.Is(err, cascade.ErrStillRunning) != (fault == "service down") {
				t.Fatalf("work %q, error %v, want %q", work, err, reason)
			}
			if fault == "service down" {
				if err := restartClient(c).Recover(t.Context(), "a"); err == nil || !noted(c) {
					t.Fatalf("lost an unconfirmed session: %v", err)
				}
				f.mu.Lock()
				f.cancel = []string{"CANCELED"}
				f.mu.Unlock()
			} else if noted(c) {
				t.Fatal("terminal session remained active")
			}
			recoverTwice(t, c, f)
			got := strings.Join(f.seen(), " ")
			if len(f.tasks) != 1 || strings.Count(got, "SendMessage") != 1 || !strings.Contains(got, "close CancelTask") {
				t.Fatalf("expected one session with a closed lane before cleanup: %s", got)
			}
			if fault == "cancel reply lost" && !strings.HasSuffix(got, "CancelTask GetTask") {
				t.Fatalf("cancellation was never confirmed: %s", got)
			}
		})
	}
}

func TestSessionNoteWriteFailures(t *testing.T) {
	for _, when := range []string{"before send", "after send", "after send while unavailable"} {
		t.Run(when, func(t *testing.T) {
			f := &fake{}
			c := start(t, f)
			// Block only the staging path, leaving any saved message intact.
			deny := func() {
				if err := os.Mkdir(c.path("a")+".new", 0o700); err != nil {
					t.Fatal(err)
				}
			}
			want := "open close"
			if when == "before send" {
				open := c.Open
				c.Open = func(lane, run string) (func() error, error) {
					deny()
					return open(lane, run)
				}
			} else {
				c.HTTP = &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
					reply, err := direct(f).RoundTrip(req)
					if strings.Join(f.seen(), " ") == "open SendMessage" {
						deny()
					}
					return reply, err
				})}
				want = "open SendMessage close CancelTask"
				if when == "after send while unavailable" {
					f.cancel, f.states = []string{"LOST"}, []string{"LOST"}
					c.Grace = 50 * time.Millisecond
				}
			}
			work, err := run(c)
			if work != "" || err == nil || !strings.Contains(err.Error(), "note the session") {
				t.Fatalf("work %q, error %v", work, err)
			}
			if err := os.Remove(c.path("a") + ".new"); err != nil {
				t.Fatal(err)
			}
			if when == "after send while unavailable" {
				n, readErr := c.load("a")
				if !errors.Is(err, cascade.ErrStillRunning) || readErr != nil || n == nil || n.Task != "" || n.Message.ID == "" {
					t.Fatalf("the original message did not survive the failed update: %v %v %v", n, err, readErr)
				}
				f.mu.Lock()
				f.cancel = []string{"CANCELED"}
				f.mu.Unlock()
				c.Grace = 20 * time.Second
				want = strings.Join(f.seen(), " ") + " SendMessage CancelTask"
			}
			recoverTwice(t, c, f)
			if got := strings.Join(f.seen(), " "); got != want || len(f.tasks) > 1 {
				t.Fatalf("got %s, want %s", got, want)
			}
		})
	}
}
