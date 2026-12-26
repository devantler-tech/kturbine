package meter

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/budget"
)

var (
	price = Price{Input: 4, CacheWrite: 8, CacheWriteShort: 5, CacheRead: 0.2, Output: 20, LongFrom: NoStep}
	lanes = map[string]Lane{
		"a": {Protocol: Messages, Model: "strong", MaxOutput: 1000, Price: price},
		"o": {Protocol: Responses, Model: "cheap", MaxOutput: 1000, Price: Price{Input: 1, CacheWrite: 1.25, CacheRead: 0.1, Output: 5, LongFrom: 500, Long: 2}},
	}
)

type fixture struct {
	path   string
	url    string
	meter  *Meter
	ledger *budget.Ledger
	calls  *atomic.Int64
	last   *atomic.Value
	head   *atomic.Value
}

func setup(t *testing.T, limit budget.Micro, status int, answer string) fixture {
	t.Helper()
	calls, last, head := &atomic.Int64{}, &atomic.Value{}, &atomic.Value{}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		last.Store(r.URL.Path + " " + string(body))
		head.Store(r.Header)
		if strings.HasPrefix(answer, "event:") || strings.HasPrefix(answer, "data:") {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(provider.Close)
	dir := t.TempDir()
	if err := budget.Create(filepath.Join(dir, "l")); err != nil {
		t.Fatal(err)
	}
	ledger, err := budget.Open(filepath.Join(dir, "l"), filepath.Join(dir, "stop"), budget.Limits{Month: limit, Day: limit, Run: limit}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ledger.Close() })
	configured := map[string]Lane{}
	for name, lane := range lanes {
		lane.Upstream = provider.URL
		configured[name] = lane
	}
	m, err := New(ledger, configured, http.DefaultTransport)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(m)
	t.Cleanup(server.Close)
	return fixture{filepath.Join(dir, "l"), server.URL, m, ledger, calls, last, head}
}

func post(t *testing.T, url, body string) (int, string) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

const (
	messagesStream = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10,\"cache_creation_input_tokens\":100,\"cache_read_input_tokens\":1000,\"output_tokens\":1}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":50}}\n\n"
	responsesStream = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"x\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":100,\"output_tokens\":10,\"input_tokens_details\":{\"cached_tokens\":60}}}}\n\n"
)

func TestUsageIsSettledAtTheProvidersPrices(t *testing.T) {
	for name, tc := range map[string]struct {
		lane, path, body, answer string
		want                     budget.Micro
	}{
		// 10*4 + 100*8 + 1000*0.2 + 50*20, rounded up
		"messages stream": {"a", "messages", `{"model":"strong","max_tokens":100,"messages":[]}`, messagesStream, 2041},
		// 100 of them short at 5, 900 long at 8, 1 output
		"messages long cache":    {"a", "messages", `{"model":"strong","max_tokens":100,"messages":[]}`, `{"type":"message","usage":{"input_tokens":0,"cache_creation_input_tokens":1000,"cache_creation":{"ephemeral_5m_input_tokens":100},"output_tokens":1}}`, 7721},
		"messages on many lines": {"a", "messages", `{"model":"strong","max_tokens":100,"messages":[]}`, "{\n\"type\":\"message\",\n\"usage\":{\"input_tokens\":10,\n\"output_tokens\":5}}", 141},
		"responses cache write":  {"o", "responses", `{"model":"cheap","input":"x"}`, `{"object":"response","usage":{"input_tokens":100,"output_tokens":0,"input_tokens_details":{"cache_write_tokens":100}}}`, 126},
		"messages whole":         {"a", "messages", `{"model":"strong","max_tokens":100,"messages":[]}`, `{"type":"message","usage":{"input_tokens":10,"output_tokens":5}}`, 141},
		"responses stream":       {"o", "responses", `{"model":"cheap","input":"x"}`, responsesStream, 97},
		"responses whole":        {"o", "responses", `{"model":"cheap","input":"x"}`, `{"object":"response","usage":{"input_tokens":10,"output_tokens":2}}`, 21},
		"long input doubles": {"o", "responses", `{"model":"cheap","input":"x"}`,
			`{"object":"response","usage":{"input_tokens":501,"output_tokens":1}}`, 1013},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, budget.USD(1), http.StatusOK, tc.answer)
			done, err := f.meter.OpenRun(tc.lane, "r")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = done() }()
			status, body := post(t, f.url+"/lanes/"+tc.lane+"/v1/"+tc.path, tc.body)
			if status != http.StatusOK || body != tc.answer {
				t.Fatalf("the answer changed: %d %q", status, body)
			}
			if got := f.ledger.Totals("r").Run; got != tc.want {
				t.Fatalf("charged %d, want %d", got, tc.want)
			}
		})
	}
}

func TestAnUnclearAnswerCostsTheWholeReservation(t *testing.T) {
	body := `{"max_tokens":100,"messages":[],"model":"strong"}`
	got, err := Lane{Protocol: Messages, Model: "strong", MaxOutput: 1000}.admit([]byte(body))
	if err != nil || len(got.body) == 0 {
		t.Fatal(err)
	}
	full := price.worst(got.input, got.output)
	for name, answer := range map[string]string{
		"no usage":                       `{"type":"message"}`,
		"cut stream":                     strings.SplitAfter(messagesStream, "\n\n")[0],
		"not json":                       "hello",
		"a summary the counts leave out": `{"type":"message","usage":{"input_tokens":0,"output_tokens":0,"iterations":[{"type":"compaction"}]}}`,
		"another tier":                   `{"type":"message","usage":{"input_tokens":1,"output_tokens":1,"service_tier":"priority"}}`,
		"another speed":                  `{"type":"message","usage":{"input_tokens":1,"output_tokens":1,"speed":"fast"}}`,
		"a field nobody knows":           `{"type":"message","usage":{"input_tokens":1,"output_tokens":1,"new_tokens":5}}`,
		"a dearer place":                 `{"type":"message","usage":{"input_tokens":1,"output_tokens":1,"inference_geo":"us"}}`,
		"an unknown cache":               `{"type":"message","usage":{"input_tokens":1,"output_tokens":1,"cache_creation_input_tokens":9,"cache_creation":{"ephemeral_1d_input_tokens":9}}}`,
		"a search":                       `{"type":"message","usage":{"input_tokens":1,"output_tokens":1,"server_tool_use":{"web_search_requests":1}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, budget.USD(1), http.StatusOK, answer)
			done, _ := f.meter.OpenRun("a", "r")
			defer func() { _ = done() }()
			post(t, f.url+"/lanes/a/v1/messages", body)
			if got := f.ledger.Totals("r").Run; got != full {
				t.Fatalf("charged %d, want %d", got, full)
			}
		})
	}
	t.Run("server error", func(t *testing.T) {
		f := setup(t, budget.USD(1), http.StatusInternalServerError, "")
		done, _ := f.meter.OpenRun("a", "r")
		defer func() { _ = done() }()
		post(t, f.url+"/lanes/a/v1/messages", body)
		if got := f.ledger.Totals("r").Run; got != full {
			t.Fatalf("charged %d, want %d", got, full)
		}
	})
	t.Run("refused by the provider", func(t *testing.T) {
		f := setup(t, budget.USD(1), http.StatusTooManyRequests, "")
		done, _ := f.meter.OpenRun("a", "r")
		defer func() { _ = done() }()
		post(t, f.url+"/lanes/a/v1/messages", body)
		if got := f.ledger.Totals("r").Run; got != 0 {
			t.Fatalf("charged %d for nothing", got)
		}
	})
}

func TestNothingReachesTheProviderWithoutRunBudgetOrPermission(t *testing.T) {
	ok := `{"model":"strong","max_tokens":10,"messages":[]}`
	for name, tc := range map[string]struct {
		limit      budget.Micro
		open       bool
		path, body string
		status     int
	}{
		"no open run":       {budget.USD(1), false, "/lanes/a/v1/messages", ok, 403},
		"no budget":         {1, true, "/lanes/a/v1/messages", ok, 402},
		"another model":     {budget.USD(1), true, "/lanes/a/v1/messages", `{"model":"dearer","max_tokens":10,"messages":[]}`, 400},
		"another endpoint":  {budget.USD(1), true, "/lanes/a/v1/files", ok, 403},
		"path trick":        {budget.USD(1), true, "/lanes/a/v1/messages/batches", ok, 403},
		"unknown lane":      {budget.USD(1), true, "/lanes/x/v1/messages", ok, 403},
		"other lane":        {budget.USD(1), true, "/lanes/o/v1/responses", `{"model":"cheap","input":"x"}`, 403},
		"provider-run tool": {budget.USD(1), true, "/lanes/a/v1/messages", `{"model":"strong","max_tokens":10,"messages":[],"tools":[{"type":"web_search_20260209"}]}`, 400},
		"fast mode":         {budget.USD(1), true, "/lanes/a/v1/messages", `{"model":"strong","max_tokens":10,"messages":[],"speed":"fast"}`, 400},
		"unknown field":     {budget.USD(1), true, "/lanes/a/v1/messages", `{"model":"strong","max_tokens":10,"messages":[],"unknown_priced_thing":true}`, 400},
		"hidden key":        {budget.USD(1), true, "/lanes/a/v1/messages", `{"model":"strong","Model":"dearer","max_tokens":10,"messages":[]}`, 400},
		"not json":          {budget.USD(1), true, "/lanes/a/v1/messages", `[]`, 400},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, tc.limit, http.StatusOK, messagesStream)
			if tc.open {
				done, err := f.meter.OpenRun("a", "r")
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = done() }()
			}
			status, body := post(t, f.url+tc.path, tc.body)
			if status != tc.status || f.calls.Load() != 0 {
				t.Fatalf("status %d (want %d), provider calls %d: %s", status, tc.status, f.calls.Load(), body)
			}
		})
	}
}

func TestOutputIsAlwaysLimited(t *testing.T) {
	f := setup(t, budget.USD(1), http.StatusOK, responsesStream)
	done, _ := f.meter.OpenRun("o", "r")
	defer func() { _ = done() }()
	for _, body := range []string{`{"model":"cheap","input":"x"}`, `{"model":"cheap","input":"x","max_output_tokens":999999}`} {
		post(t, f.url+"/lanes/o/v1/responses", body)
		if got := f.last.Load().(string); got != `/v1/responses {"input":"x","max_output_tokens":1000,"model":"cheap","service_tier":"default","store":false}` {
			t.Fatalf("sent %q", got)
		}
	}
}

func TestALaneServesOneRunAndClosesWithIt(t *testing.T) {
	f := setup(t, budget.USD(1), http.StatusOK, messagesStream)
	done, _ := f.meter.OpenRun("a", "one")
	if _, err := f.meter.OpenRun("a", "two"); err == nil {
		t.Fatal("a second run must wait")
	}
	_ = done()
	if status, _ := post(t, f.url+"/lanes/a/v1/messages", `{"model":"strong","max_tokens":10,"messages":[]}`); status != 403 {
		t.Fatalf("a finished run could still spend: %d", status)
	}
}

func TestALaneWithoutItsDearestPriceIsRefused(t *testing.T) {
	good := Lane{Protocol: Messages, Upstream: "http://x", Model: "m", MaxOutput: 1, Price: price}
	for name, change := range map[string]func(*Lane){
		"no output price":        func(l *Lane) { l.Price.Output = 0 },
		"no cache read price":    func(l *Lane) { l.Price.CacheRead = 0 },
		"no output limit":        func(l *Lane) { l.MaxOutput = 0 },
		"only the short write":   func(l *Lane) { l.Price.CacheWrite = 5 },
		"no OpenAI write price":  func(l *Lane) { l.Protocol = Responses; l.Price.CacheWrite = l.Price.Input },
		"no word on long inputs": func(l *Lane) { l.Price.LongFrom = 0 },
		"a step without a price": func(l *Lane) { l.Price.LongFrom = 9; l.Price.Long = 0 },
		"unknown protocol":       func(l *Lane) { l.Protocol = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			lane := good
			change(&lane)
			if _, err := New(nil, map[string]Lane{"a": lane}, nil); err == nil {
				t.Fatal("want an error")
			}
		})
	}
	if _, err := New(nil, map[string]Lane{"a": good}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestTheProvidersPriceStepIsReservedToo(t *testing.T) {
	p := Price{Input: 1, CacheWrite: 2, Output: 5, LongFrom: 10, Long: 2}
	if got := p.worst(100, 10); got != 501 { // (100*2 + 10*5) * 2, rounded up
		t.Fatalf("got %d", got)
	}
}

func TestOnlyKnownHeadersReachTheProvider(t *testing.T) {
	f := setup(t, budget.USD(1), http.StatusOK, messagesStream)
	done, _ := f.meter.OpenRun("a", "r")
	defer func() { _ = done() }()
	request, _ := http.NewRequest(http.MethodPost, f.url+"/lanes/a/v1/messages?beta=true&x=1", strings.NewReader(`{"model":"strong","messages":[]}`))
	for key, value := range map[string]string{
		"Authorization": "Bearer mine", "X-Api-Key": "mine", "Connection": "Upgrade", "Upgrade": "websocket",
		"Anthropic-Version": "1999-01-01", "Anthropic-Beta": "effort-2025-11-24,fast-mode-2026-02-01",
		"Accept-Encoding": "gzip", "X-Session": "me",
	} {
		request.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	got := f.head.Load().(http.Header)
	got.Del("User-Agent")
	got.Del("Content-Length")
	want := http.Header{
		"Content-Type": {"application/json"}, "Accept-Encoding": {"identity"},
		"Anthropic-Version": {"2023-06-01"}, "Anthropic-Beta": {"effort-2025-11-24"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sent %v", got)
	}
}

func TestATunnelOrRedirectIsNotFollowed(t *testing.T) {
	var elsewhere atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	for name, answer := range map[string]http.HandlerFunc{
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		},
		"tunnel": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Upgrade", "websocket")
			w.Header().Set("Connection", "Upgrade")
			w.WriteHeader(http.StatusSwitchingProtocols)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, budget.USD(1), http.StatusOK, "")
			provider := httptest.NewServer(answer)
			defer provider.Close()
			lane := f.meter.lanes["a"]
			lane.Upstream = provider.URL
			f.meter.lanes["a"] = lane
			done, _ := f.meter.OpenRun("a", "r")
			client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			resp, err := client.Post(f.url+"/lanes/a/v1/messages", "application/json", strings.NewReader(`{"model":"strong","messages":[]}`))
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			_ = done()
			if resp.StatusCode == http.StatusSwitchingProtocols || elsewhere.Load() != 0 || f.ledger.Totals("r").Run < 1000 {
				t.Fatalf("status %d, calls elsewhere %d, charged %s", resp.StatusCode, elsewhere.Load(), f.ledger.Totals("r").Run)
			}
		})
	}
}

// A request whose body arrives after the run closed must not be sent.
func TestACallCannotStartAfterItsRunEnded(t *testing.T) {
	f := setup(t, budget.USD(1), http.StatusOK, messagesStream)
	done, _ := f.meter.OpenRun("a", "r")
	reader, writer := io.Pipe()
	result := make(chan int)
	go func() {
		resp, err := http.Post(f.url+"/lanes/a/v1/messages", "application/json", reader)
		if err != nil {
			result <- 0
			return
		}
		_ = resp.Body.Close()
		result <- resp.StatusCode
	}()
	_, _ = io.WriteString(writer, `{"model":"strong",`)
	_ = done()
	_, _ = io.WriteString(writer, `"messages":[]}`)
	_ = writer.Close()
	if status := <-result; status == http.StatusOK || f.calls.Load() != 0 {
		t.Fatalf("status %d, provider calls %d", status, f.calls.Load())
	}
}

// Closing a run ends the call in flight, and its whole reservation is final then.
func TestClosingARunEndsItsCalls(t *testing.T) {
	f := setup(t, budget.USD(1), http.StatusOK, "")
	reached, gone := make(chan struct{}), make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		_ = http.NewResponseController(w).Flush()
		close(reached)
		<-r.Context().Done()
		close(gone)
	}))
	defer provider.Close()
	lane := f.meter.lanes["a"]
	lane.Upstream = provider.URL
	f.meter.lanes["a"] = lane
	done, _ := f.meter.OpenRun("a", "r")
	go func() {
		if resp, err := http.Post(f.url+"/lanes/a/v1/messages", "application/json", strings.NewReader(`{"model":"strong","messages":[]}`)); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	<-reached
	_ = done()
	before := f.ledger.Totals("r").Run
	if written, _ := os.ReadFile(f.path); !strings.Contains(string(written), `"kind":"settle"`) {
		t.Fatal("the run closed before its cost was final")
	}
	<-gone
	if before < 1000 || f.ledger.Totals("r").Run != before {
		t.Fatalf("charged %s, then %s", before, f.ledger.Totals("r").Run)
	}
}

func TestAFailedAnswerIsNotTrustedForItsCost(t *testing.T) {
	const whole = `{"type":"message","usage":{"input_tokens":1,"output_tokens":1}}`
	charged := func(f fixture) budget.Micro {
		done, _ := f.meter.OpenRun("a", "r")
		if resp, err := http.Post(f.url+"/lanes/a/v1/messages", "application/json", strings.NewReader(`{"model":"strong","messages":[]}`)); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		_ = done()
		return f.ledger.Totals("r").Run
	}
	if got := charged(setup(t, budget.USD(1), http.StatusInternalServerError, whole)); got < 1000 {
		t.Errorf("an error answer was charged %s", got)
	}
	f := setup(t, budget.USD(1), http.StatusOK, "")
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, messagesStream)
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer provider.Close()
	lane := f.meter.lanes["a"]
	lane.Upstream = provider.URL
	f.meter.lanes["a"] = lane
	if got := charged(f); got < 10000 {
		t.Errorf("a broken answer was charged %s", got)
	}
}

func TestOnlyASizedPostIsForwarded(t *testing.T) {
	f := setup(t, budget.USD(1000), http.StatusOK, messagesStream)
	done, _ := f.meter.OpenRun("a", "r")
	defer func() { _ = done() }()
	request, _ := http.NewRequest(http.MethodPut, f.url+"/lanes/a/v1/messages", strings.NewReader(`{"model":"strong","messages":[]}`))
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("PUT gave %d", resp.StatusCode)
	}
	big := `{"model":"strong","messages":[]` + strings.Repeat(" ", maxBody) + `}`
	if resp, err = http.Post(f.url+"/lanes/a/v1/messages", "application/json", strings.NewReader(big)); err == nil {
		_ = resp.Body.Close()
	}
	if f.calls.Load() != 0 {
		t.Fatalf("%d calls reached the provider", f.calls.Load())
	}
}

func TestAnOpenAIAnswerAtAnotherPriceCostsTheWholeReservation(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		whole  bool
	}{
		"another tier":              {`{"object":"response","service_tier":"priority","usage":{"input_tokens":1,"output_tokens":1}}`, true},
		"more parts than the whole": {`{"object":"response","usage":{"input_tokens":9,"output_tokens":1,"input_tokens_details":{"cached_tokens":10}}}`, true},
		"a 12-hour write":           {`{"object":"response","usage":{"input_tokens":9,"output_tokens":1,"input_tokens_details":{"cache_write_tokens":9,"cache_write_tokens_details":{"ttl_30m_tokens":0,"ttl_12h_tokens":9}}}}`, true},
		"a field nobody knows":      {`{"object":"response","usage":{"input_tokens":1,"output_tokens":1,"input_tokens_details":{"video_tokens":1}}}`, true},
		"all known": {`{"object":"response","service_tier":"default","usage":{"input_tokens":9,"output_tokens":1,"total_tokens":10,"output_tokens_details":{"reasoning_tokens":1},` +
			`"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":9,"cache_write_tokens_details":{"ttl_30m_tokens":9,"ttl_12h_tokens":0}}}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, budget.USD(1), http.StatusOK, tc.answer)
			done, _ := f.meter.OpenRun("o", "r")
			defer func() { _ = done() }()
			post(t, f.url+"/lanes/o/v1/responses", `{"model":"cheap","input":"x"}`)
			if got := f.ledger.Totals("r").Run; got >= 1000 != tc.whole {
				t.Fatalf("charged %s", got)
			}
		})
	}
}

type trip func(*http.Request) (*http.Response, error)

func (f trip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A run that is closed while its agent waits was not refused anything, and an
// agent that stops reading cannot keep it open.
func TestAStuckAgentCannotKeepItsRunOpen(t *testing.T) {
	f := setup(t, budget.USD(1), http.StatusOK, "")
	started := make(chan struct{})
	f.meter.client = trip(func(*http.Request) (*http.Response, error) {
		close(started)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(endless{})}, nil
	})
	done, _ := f.meter.OpenRun("a", "r")
	conn, err := net.Dial("tcp", strings.TrimPrefix(f.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	const body = `{"model":"strong","messages":[]}`
	_, _ = fmt.Fprintf(conn, "POST /lanes/a/v1/messages HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	<-started
	time.Sleep(200 * time.Millisecond) // until its buffers are full
	closed := make(chan error)
	go func() { closed <- done() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("closing counted as a refusal: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run stays open")
	}
}

// endless never ends and does not notice when the call is cancelled.
type endless struct{}

func (endless) Read(p []byte) (int, error) { return len(p), nil }

func TestCallsAtOnceAreLimitedAndNeedARunFirst(t *testing.T) {
	f := setup(t, budget.USD(100), http.StatusOK, "")
	arrived, answer := make(chan struct{}, 100), make(chan struct{})
	f.meter.client = trip(func(*http.Request) (*http.Response, error) {
		arrived <- struct{}{}
		<-answer
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	// Without a run the body is not even read.
	unread := &counted{}
	f.meter.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/lanes/a/v1/messages", unread))
	if unread.reads != 0 {
		t.Fatal("a request without a run was read")
	}
	done, _ := f.meter.OpenRun("a", "r")
	var all sync.WaitGroup
	for range 16 {
		all.Go(func() {
			if resp, err := http.Post(f.url+"/lanes/a/v1/messages", "application/json", strings.NewReader(`{"model":"strong","messages":[]}`)); err == nil {
				_ = resp.Body.Close()
			}
		})
	}
	for range 16 {
		<-arrived
	}
	if status, _ := post(t, f.url+"/lanes/a/v1/messages", `{"model":"strong","messages":[]}`); status != http.StatusTooManyRequests {
		t.Errorf("one more call got %d", status)
	}
	close(answer)
	all.Wait()
	if err := done(); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Errorf("the refusal was forgotten: %v", err)
	}
}

type counted struct{ reads int }

func (c *counted) Read([]byte) (int, error) { c.reads++; return 0, io.EOF }

func TestWhatTheHarnessNeedsToKnowIsPassedOn(t *testing.T) {
	f := setup(t, budget.USD(1), http.StatusOK, "")
	var sent *http.Request
	f.meter.client = trip(func(r *http.Request) (*http.Response, error) {
		sent = r
		return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"7"}, "Set-Cookie": {"a=b"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	done, _ := f.meter.OpenRun("o", "r")
	defer func() { _ = done() }()
	request, _ := http.NewRequest(http.MethodPost, f.url+"/lanes/o/v1/responses", strings.NewReader(`{"model":"cheap","input":"x"}`))
	request.Header.Set("X-Openai-Internal-Codex-Responses-Lite", "true")
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.Header.Get("Retry-After") != "7" || resp.Header.Get("Set-Cookie") != "" {
		t.Errorf("answered with %v", resp.Header)
	}
	if sent.Header.Get("X-Openai-Internal-Codex-Responses-Lite") != "true" {
		t.Error("Codex's tools would not be understood")
	}
	if sent.GetBody != nil {
		t.Error("the call could be sent twice for one reservation")
	}
}

func TestALaneDoesNotOpenWhileTheSwitchIsOn(t *testing.T) {
	f := setup(t, budget.USD(1), http.StatusOK, "")
	if err := os.WriteFile(filepath.Join(filepath.Dir(f.path), "stop"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.meter.OpenRun("a", "r"); err == nil {
		t.Fatal("opened")
	}
}
