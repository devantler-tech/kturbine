package meter

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/budget"
)

func checkRestart(t *testing.T, f fixture, calls int64, want budget.Micro) {
	t.Helper()
	if err := f.meter.ledger.Close(); err != nil {
		t.Fatal(err)
	}
	ledger, err := budget.Open(f.path, f.path+".stop", budget.Limits{}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ledger.Close() }()
	if got := ledger.Totals("task").Run; got != want || f.calls.Load() != calls {
		t.Errorf("after restart got %d calls, charge %d. Want %d calls, charge %d", f.calls.Load(), got, calls, want)
	}
}

func TestInterruptedReceipt(t *testing.T) {
	const (
		response = `{"model":"cheap","input":"a"}`
		message  = `{"model":"strong","messages":[]}`
		counts   = `"usage":{"input_tokens":1,"output_tokens":1}`
	)
	for name, tc := range map[string]struct {
		lane, body, answer, hold string
		priced                   bool
	}{
		"missing input":         {"a", message, `{"type":"message","usage":{"output_tokens":1}}`, "", false},
		"null input":            {"a", message, `{"type":"message","usage":{"input_tokens":null,"output_tokens":1}}`, "", false},
		"missing start":         {"a", message, `data: {"type":"message_delta","usage":{"output_tokens":1}}`, "", false},
		"failed event":          {"o", response, `data: {"type":"response.failed","response":{` + counts + `}}`, "not complete", false},
		"error after delta":     {"a", message, messagesStream + `data: {"type":"error"}`, "not complete", false},
		"cancelled":             {"o", response, `{"object":"response","status":"cancelled",` + counts + `}`, "not complete", false},
		"changed in a message":  {"a", message, `{"type":"message","model":"different",` + counts + `}`, "different model", false},
		"changed at start":      {"a", message, `data: {"type":"message_start","message":{"model":"different"}}` + "\n\n" + messagesStream, "different model", false},
		"changed during stream": {"o", response, `data: {"type":"response.created","response":{"model":"cheap"}}` + "\n\n" + `data: {"type":"response.completed","response":{"model":"different",` + counts + `}}`, "different model", false},
		"dated message":         {"a", message, `{"type":"message","model":"strong-20260101",` + counts + `}`, "", true},
		"dated response":        {"o", response, `{"object":"response","model":"cheap-2026-01-01",` + counts + `}`, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			lane := lanes[tc.lane]
			call, err := lane.admit([]byte(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			full := lane.Price.worst(call.input, call.output)
			f := setup(t, full, http.StatusOK, tc.answer)
			done, err := f.meter.OpenRun(tc.lane, "task")
			if err != nil {
				t.Fatal(err)
			}
			post(t, f.url+"/lanes/"+tc.lane+"/v1/"+string(lane.Protocol), tc.body)
			if err := done(); (err == nil) != (tc.hold == "") || err != nil && !strings.Contains(err.Error(), tc.hold) {
				t.Errorf("got %v, want %q", err, tc.hold)
			}
			want := full
			if tc.priced {
				want = lane.Price.cost(usage{input: 1, output: 1})
			}
			checkRestart(t, f, 1, want)
		})
	}
}

func TestDisconnectAtDispatch(t *testing.T) {
	const body = `{"model":"strong","messages":[]}`
	call, err := lanes["a"].admit([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	full := price.worst(call.input, call.output)
	for name, tc := range map[string]struct {
		status int // zero means the run ended during the reservation
		calls  int64
		cost   budget.Micro
		hold   string
	}{
		"before dispatch": {0, 0, 0, "no model call"},
		"refused":         {401, 1, 0, "401"},
		"unavailable":     {503, 1, full, "503"},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, full, http.StatusOK, "")
			ctx, disconnect := context.WithCancel(t.Context())
			defer disconnect()
			var endRun context.CancelFunc
			if tc.status == 0 {
				if err := f.ledger.Close(); err != nil {
					t.Fatal(err)
				}
				now := func() time.Time {
					if endRun != nil {
						endRun()
					}
					return time.Now()
				}
				ledger, err := budget.Open(f.path, f.path+".stop", budget.Limits{Month: full, Day: full, Run: full}, now)
				if err != nil {
					t.Fatal(err)
				}
				f.meter.ledger = ledger
			}
			f.meter.client = trip(func(*http.Request) (*http.Response, error) {
				f.calls.Add(1)
				if tc.status == 0 {
					return nil, context.Canceled
				}
				disconnect() // status known, agent gone before forwarding
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(""))}, nil
			})
			done, err := f.meter.OpenRun("a", "task")
			if err != nil {
				t.Fatal(err)
			}
			endRun = f.meter.runs["a"].stop
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/lanes/a/v1/messages", strings.NewReader(body))
			f.meter.ServeHTTP(httptest.NewRecorder(), req)
			if err := done(); err == nil || !strings.Contains(err.Error(), tc.hold) {
				t.Errorf("got %v, want %q", err, tc.hold)
			}
			checkRestart(t, f, tc.calls, tc.cost)
		})
	}
}
