package meter

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/devantler-tech/kturbine/budget"
)

// An agent that was refused may end its work early and look finished.
func TestClosingARunTellsWhetherTheAgentWasServed(t *testing.T) {
	const (
		first  = `{"model":"strong","messages":[{"role":"user","content":"first"}]}`
		again  = `{"model":"strong","stream":true,"system":"","messages":[{"role":"user","content":[{"type":"text","text":"first","cache_control":{"type":"ephemeral"}}]},{"role":"assistant","content":"half an answer"},{"role":"user","content":"go on"}]}`
		side   = `{"model":"strong","system":"name this chat","messages":[{"role":"user","content":"first"}]}`
		thread = `{"model":"cheap","input":[{"role":"user","content":"x"}],"client_metadata":{"thread_id":"1"}}`
		later  = `{"model":"cheap","input":[{"role":"user","content":"a summary"}],"client_metadata":{"thread_id":"1"}}`
		helper = `{"model":"cheap","input":[{"role":"user","content":"x"}],"client_metadata":{"thread_id":"2"}}`
		second = `{"model":"strong","messages":[{"role":"user","content":"second"}]}`
		short  = `{"model":"strong","max_tokens":10,"messages":[]}`
		dearer = `{"model":"dearer","messages":[]}`
		input  = `{"model":"cheap","input":"x"}`
		whole  = `{"type":"message","usage":{"input_tokens":1,"output_tokens":1}}`
		full   = `{"type":"message","stop_reason":"max_tokens","usage":{"input_tokens":1,"output_tokens":1}}`
		done   = `"usage":{"input_tokens":1,"output_tokens":1}`
	)
	type step struct {
		body, answer string
		status       int // 0 for no answer at all
	}
	messages, responses := "/lanes/a/v1/messages", "/lanes/o/v1/responses"
	for name, tc := range map[string]struct {
		path  string
		limit budget.Micro
		steps []step
		want  string
	}{
		"served":                              {messages, budget.USD(1), []step{{first, whole, 200}}, ""},
		"no call at all":                      {messages, budget.USD(1), nil, "no model call"},
		"no budget":                           {messages, 1, []step{{first, whole, 200}}, "limit"},
		"refused, then served":                {messages, budget.USD(1), []step{{dearer, whole, 200}, {first, whole, 200}}, "only runs"},
		"too large":                           {messages, budget.USD(1), []step{{first + strings.Repeat(" ", maxBody), whole, 200}}, "too large"},
		"provider not there":                  {messages, budget.USD(1), []step{{first, "", 0}}, "not be reached"},
		"provider down":                       {messages, budget.USD(1), []step{{first, whole, 200}, {second, "", 529}}, "529"},
		"provider down, then back":            {messages, budget.USD(1), []step{{first, "", 529}, {again, whole, 200}}, ""},
		"another agent's success":             {messages, budget.USD(1), []step{{first, "", 529}, {second, whole, 200}}, "529"},
		"not signed in, then other":           {messages, budget.USD(1), []step{{first, "", 401}, {first, whole, 200}}, "401"},
		"answer broke off":                    {messages, budget.USD(1), []step{{first, strings.SplitAfter(messagesStream, "\n\n")[0], 200}}, "not complete"},
		"error inside the answer":             {messages, budget.USD(1), []step{{first, messagesStream + "event: error\ndata: {\"type\":\"error\"}\n\n", 200}}, "not complete"},
		"cut at the lane's limit":             {messages, budget.USD(1), []step{{first, full, 200}}, "limit of 1000"},
		"cut below what it asked for":         {messages, budget.USD(1), []step{{`{"model":"strong","max_tokens":128000,"messages":[]}`, full, 200}}, "limit of 1000"},
		"cut at its own limit":                {messages, budget.USD(1), []step{{short, full, 200}}, ""},
		"only its cost is unclear":            {messages, budget.USD(1), []step{{first, `{"type":"message","usage":{"input_tokens":1,"output_tokens":1,"new":3}}`, 200}}, ""},
		"dearer than it could be":             {messages, budget.USD(1), []step{{first, `{"type":"message","usage":{"input_tokens":900000,"output_tokens":1}}`, 200}}, "more than"},
		"another endpoint":                    {messages + "/batches", budget.USD(1), []step{{first, whole, 200}}, "batches"},
		"counting tokens":                     {messages + "/count_tokens", budget.USD(1), []step{{first, whole, 200}, {first, whole, 200}}, "no model call"},
		"response served":                     {responses, budget.USD(1), []step{{input, `{"object":"response","status":"completed",` + done + `}`, 200}}, ""},
		"response cut":                        {responses, budget.USD(1), []step{{input, `data: {"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"},` + done + `}}`, 200}}, "limit of 1000"},
		"response cut, not a stream":          {responses, budget.USD(1), []step{{input, `{"object":"response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},` + done + `}`, 200}}, "limit of 1000"},
		"response stopped for another reason": {responses, budget.USD(1), []step{{input, `data: {"type":"response.incomplete","response":{"incomplete_details":{"reason":"content_filter"},` + done + `}}`, 200}}, "not complete"},
		"a side question works":               {messages, budget.USD(1), []step{{first, "", 529}, {side, whole, 200}}, "529"},
		"codex after a summary":               {responses, budget.USD(1), []step{{thread, "", 400}, {later, `{"object":"response",` + done + `}`, 200}}, ""},
		"codex helper works":                  {responses, budget.USD(1), []step{{thread, "", 503}, {helper, `{"object":"response",` + done + `}`, 200}}, "503"},
		"response failed":                     {responses, budget.USD(1), []step{{input, `data: {"type":"response.failed","response":{` + done + `}}`, 200}}, "not complete"},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, tc.limit, http.StatusOK, "")
			var now step
			f.meter.client = trip(func(*http.Request) (*http.Response, error) {
				if now.status == 0 {
					return nil, errors.New("no route")
				}
				kind := "application/json"
				if strings.HasPrefix(now.answer, "event:") || strings.HasPrefix(now.answer, "data:") {
					kind = "text/event-stream"
				}
				return &http.Response{StatusCode: now.status, Header: http.Header{"Content-Type": {kind}}, Body: io.NopCloser(strings.NewReader(now.answer))}, nil
			})
			closeRun, _ := f.meter.OpenRun(strings.Split(tc.path, "/")[2], "r")
			for _, now = range tc.steps {
				if resp, err := http.Post(f.url+tc.path, "application/json", strings.NewReader(now.body)); err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
			}
			if err := closeRun(); (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// Codex leaves when it has read the last event, before the provider hangs up.
func TestAnAnswerIsWholeWhenItsLastEventCame(t *testing.T) {
	for name, tc := range map[string]struct{ lane, path, body, answer string }{
		"responses": {"o", "/lanes/o/v1/responses", `{"model":"cheap","input":"x"}`, responsesStream},
		"messages":  {"a", "/lanes/a/v1/messages", `{"model":"strong","messages":[]}`, messagesStream + "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, budget.USD(1), http.StatusOK, "")
			status := 503
			f.meter.client = trip(func(r *http.Request) (*http.Response, error) {
				body := io.MultiReader(strings.NewReader(tc.answer), hanging{r.Context()})
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(body)}, nil
			})
			closeRun, _ := f.meter.OpenRun(tc.lane, "r")
			for _, status = range []int{503, 200} {
				resp, err := http.Post(f.url+tc.path, "application/json", strings.NewReader(tc.body))
				if err != nil {
					t.Fatal(err)
				}
				_, _ = io.ReadFull(resp.Body, make([]byte, len(tc.answer)))
				before := f.ledger.Totals("r").Run
				_ = resp.Body.Close()
				if status == 503 {
					continue
				}
				if err := closeRun(); err != nil {
					t.Fatalf("a complete answer counted as a failure: %v", err)
				}
				// The failed call keeps its reservation. This one costs what it says.
				if spent := f.ledger.Totals("r").Run; spent > before/2+3000 {
					t.Fatalf("charged %s, reserved %s", spent, before)
				}
			}
		})
	}
}

// hanging is a provider that keeps the line open after its answer.
type hanging struct{ ctx context.Context }

func (h hanging) Read([]byte) (int, error) { <-h.ctx.Done(); return 0, h.ctx.Err() }

func TestAFailureCountsEvenIfTheAgentLeavesAtOnce(t *testing.T) {
	const input, message = `{"model":"cheap","input":"x"}`, `{"model":"strong","messages":[]}`
	for name, tc := range map[string]struct{ lane, path, body, answer string }{
		"failed":  {"o", "/lanes/o/v1/responses", input, `data: {"type":"response.failed","response":{}}` + "\n\n"},
		"stopped": {"o", "/lanes/o/v1/responses", input, `data: {"type":"response.incomplete","response":{"incomplete_details":{"reason":"content_filter"}}}` + "\n\n"},
		"error":   {"a", "/lanes/a/v1/messages", message, "event: error\ndata: {\"type\":\"error\"}\n\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, budget.USD(1), http.StatusOK, "")
			ended := make(chan struct{})
			f.meter.client = trip(func(r *http.Request) (*http.Response, error) {
				context.AfterFunc(r.Context(), func() { close(ended) })
				body := io.MultiReader(strings.NewReader(tc.answer), hanging{r.Context()})
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(body)}, nil
			})
			closeRun, _ := f.meter.OpenRun(tc.lane, "r")
			resp, err := http.Post(f.url+tc.path, "application/json", strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.ReadFull(resp.Body, make([]byte, len(tc.answer)))
			_ = resp.Body.Close()
			<-ended // the meter has seen the agent leave
			if err := closeRun(); err == nil {
				t.Fatal("the failure was forgotten")
			}
		})
	}
}
