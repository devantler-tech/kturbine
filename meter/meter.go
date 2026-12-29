// Package meter stands between the paid agents and their model. It forwards the
// providers' own protocols, reserves the most a call can cost before it leaves,
// and settles what the provider reports afterwards. A lane without an open run
// gets nothing. It only limits agents that cannot reach the model another way:
// the network policy has to see to that.
package meter

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/devantler-tech/kturbine/budget"
)

// Price is in US dollars per million tokens. Above LongFrom input tokens every
// token of the call costs Long times as much. NoStep says there is no such step.
type Price struct {
	Input float64 `json:"input"`
	// CacheWrite is the dearest kind of cache write the provider has.
	CacheWrite float64 `json:"cacheWrite"`
	// CacheWriteShort is for writes reported as kept for five minutes only.
	// Without it they cost CacheWrite.
	CacheWriteShort float64 `json:"cacheWriteShort"`
	CacheRead       float64 `json:"cacheRead"`
	Output          float64 `json:"output"`
	LongFrom        int64   `json:"longFrom"`
	Long            float64 `json:"long"`
}

// NoStep is the LongFrom of a model that costs the same at any length.
const NoStep = -1

// Protocol is a provider's own wire format.
type Protocol string

// The two protocols the native harnesses speak.
const (
	Messages  Protocol = "messages"  // Anthropic, POST /v1/messages
	Responses Protocol = "responses" // OpenAI, POST /v1/responses
)

// Lane is one provider and one fixed model.
type Lane struct {
	Protocol  Protocol `json:"protocol"`
	Upstream  string   `json:"upstream"`
	Model     string   `json:"model"`
	MaxOutput int64    `json:"maxOutput"`
	Price     Price    `json:"price"`
}

const (
	maxBody = 32 << 20
	// More at once than either agent sends with all its helpers, and few enough to
	// hold in memory.
	maxCalls = 16
)

type usage struct {
	input, cacheWrite, cacheWriteShort, cacheRead, output int64
}

func (p Price) cost(u usage) budget.Micro {
	factor := 1.0
	if p.LongFrom > 0 && u.input+u.cacheWrite+u.cacheWriteShort+u.cacheRead > p.LongFrom {
		factor = max(p.Long, 1)
	}
	short := p.CacheWriteShort
	if short <= 0 {
		short = p.CacheWrite
	}
	// Dollars per million tokens is Micro per token.
	total := float64(u.input)*p.Input + float64(u.cacheWrite)*p.CacheWrite + float64(u.cacheWriteShort)*short +
		float64(u.cacheRead)*p.CacheRead + float64(u.output)*p.Output
	return budget.Micro(total*factor) + 1
}

// worst is the most a call can cost, with every input token at the dearest price.
func (p Price) worst(input, output int64) budget.Micro {
	total := float64(input)*max(p.Input, p.CacheWrite) + float64(output)*p.Output
	return budget.Micro(total*max(p.Long, 1)) + 1
}

type run struct {
	name  string
	ctx   context.Context
	stop  context.CancelFunc
	calls sync.WaitGroup
	slots chan struct{}

	mu      sync.Mutex
	refused error
	called  bool // a call was let through
	failed  map[[sha256.Size]byte]error
}

// refuse remembers for good that the agent did not get what it needs. It may have
// ended its work early for it.
func (r *run) refuse(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.refused == nil {
		r.refused = err
	}
}

// result remembers a failed call until its conversation gets an answer. One in
// another conversation says nothing about it: a second agent may have asked.
func (r *run) result(key [sha256.Size]byte, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil {
		delete(r.failed, key)
	} else {
		r.failed[key] = err
	}
}

func (r *run) letThrough() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.called = true
}

func (r *run) trouble() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	all := []error{r.refused}
	for _, err := range r.failed {
		all = append(all, err)
	}
	if err := errors.Join(all...); err != nil || r.called {
		return err
	}
	// An answer without a call means that the agent has another way to a model.
	return errors.New("the agent made no model call through the meter")
}

// Meter is an http.Handler for /lanes/<lane>/v1/...
type Meter struct {
	ledger *budget.Ledger
	lanes  map[string]Lane
	client http.RoundTripper

	mu   sync.Mutex
	runs map[string]*run
}

// New checks the lanes. A lane without a complete price could not be limited.
func New(ledger *budget.Ledger, lanes map[string]Lane, client http.RoundTripper) (*Meter, error) {
	for name, lane := range lanes {
		if _, err := url.ParseRequestURI(lane.Upstream); err != nil {
			return nil, fmt.Errorf("lane %s: %w", name, err)
		}
		p := lane.Price
		if lane.Model == "" || lane.MaxOutput <= 0 || p.Input <= 0 || p.CacheRead <= 0 || p.Output <= 0 {
			return nil, fmt.Errorf("lane %s needs a model, an output limit and every price", name)
		}
		if p.LongFrom == 0 || p.LongFrom > 0 && p.Long <= 1 {
			return nil, fmt.Errorf("lane %s must say from which length the model costs more, or that it never does", name)
		}
		// An agent chooses how long a cache write is kept. Anthropic's longest
		// costs twice the input. OpenAI's longer one is refused in a request.
		dearest := map[Protocol]float64{Messages: 2, Responses: 1.25}[lane.Protocol]
		if dearest == 0 {
			return nil, fmt.Errorf("lane %s: unknown protocol %q", name, lane.Protocol)
		}
		if p.CacheWrite < dearest*p.Input*0.999 {
			return nil, fmt.Errorf("lane %s: a cache write can cost %g times the input", name, dearest)
		}
	}
	return &Meter{ledger: ledger, lanes: lanes, client: client, runs: map[string]*run{}}, nil
}

// OpenRun lets one run use a lane until the returned function is called. That
// function ends the run's calls and waits for them, so its cost is final. Its
// error says that the agent did not get what it asked for, so its work says
// nothing about the model.
func (m *Meter) OpenRun(lane, name string) (func() error, error) {
	if err := m.ledger.Check(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.lanes[lane]; !exists {
		return nil, fmt.Errorf("unknown lane %q", lane)
	}
	if other, busy := m.runs[lane]; busy {
		return nil, fmt.Errorf("lane %s is used by run %s", lane, other.name)
	}
	ctx, stop := context.WithCancel(context.Background())
	opened := &run{name: name, ctx: ctx, stop: stop, slots: make(chan struct{}, maxCalls), failed: map[[sha256.Size]byte]error{}}
	m.runs[lane] = opened
	return func() error {
		m.mu.Lock()
		if m.runs[lane] == opened {
			delete(m.runs, lane)
		}
		m.mu.Unlock()
		opened.stop()
		opened.calls.Wait()
		return opened.trouble()
	}, nil
}

// join adds a call to the lane's open run. A closed run has none.
func (m *Meter) join(lane string) *run {
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.runs[lane]
	if current == nil {
		return nil
	}
	current.calls.Add(1)
	return current
}

func refuse(w http.ResponseWriter, status int, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":  "error",
		"error": map[string]string{"type": "kturbine_refused", "message": reason},
	})
}

func (m *Meter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/lanes/"), "/")
	current := m.join(name)
	if current == nil {
		refuse(w, http.StatusForbidden, "this lane has no open run")
		return
	}
	defer current.calls.Done()
	lane := m.lanes[name]
	if r.Method != http.MethodPost || path != "v1/"+string(lane.Protocol) {
		// Claude Code counts tokens by itself when it is not told.
		if r.Method == http.MethodPost && path != "v1/messages/count_tokens" {
			current.refuse(fmt.Errorf("the agent asked for %q", path))
		}
		refuse(w, http.StatusForbidden, "only the lane's own model call is allowed")
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(current.ctx, func() {
		cancel()
		// An agent that stops sending or reading must not keep the run open.
		control := http.NewResponseController(w)
		_ = control.SetReadDeadline(time.Now())
		_ = control.SetWriteDeadline(time.Now())
	})()
	// An agent that gave up itself, or whose run is over, was not refused anything.
	refused := func(err error) {
		if ctx.Err() == nil {
			current.refuse(err)
		}
	}
	select {
	case current.slots <- struct{}{}:
		defer func() { <-current.slots }()
	default:
		refused(errors.New("too many calls at once"))
		refuse(w, http.StatusTooManyRequests, "too many calls at once")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
			refused(errors.New("a request was too large"))
		}
		refuse(w, http.StatusRequestEntityTooLarge, "the request is too large")
		return
	}
	call, err := lane.admit(body)
	if err != nil {
		refused(err)
		refuse(w, http.StatusBadRequest, err.Error())
		return
	}
	worst := lane.Price.worst(call.input, call.output)
	if current.ctx.Err() != nil {
		refuse(w, http.StatusForbidden, "this run has ended")
		return
	}
	id, err := m.ledger.Reserve(current.name, name, worst)
	if err != nil {
		refused(err)
		// 402 is not retried by the harnesses, unlike 429.
		refuse(w, http.StatusPaymentRequired, err.Error())
		return
	}
	// Unless the provider clearly says less, the call cost all of it.
	cost := worst
	defer func() {
		if err := m.ledger.Settle(id, cost); err != nil {
			current.refuse(err)
		}
	}()
	result := func(err error) {
		if ctx.Err() == nil {
			current.result(call.key, err)
		}
	}

	request, err := lane.request(ctx, path, call.body, r.Header)
	if err != nil {
		cost = 0
		refuse(w, http.StatusInternalServerError, "the lane's address is not valid")
		return
	}
	// A slow ledger sync may have outlasted the run. Until dispatch
	// we know the provider has received nothing, so release in full.
	if current.ctx.Err() != nil || ctx.Err() != nil {
		cost = 0
		refuse(w, http.StatusForbidden, "the run or request ended before dispatch")
		return
	}
	current.letThrough()
	// RoundTrip follows no redirect.
	answer, err := m.client.RoundTrip(request)
	if err != nil {
		result(errors.New("the provider could not be reached"))
		refuse(w, http.StatusBadGateway, "the provider could not be reached")
		return
	}
	defer func() { _ = answer.Body.Close() }()
	switch failure := fmt.Errorf("the provider answered %d", answer.StatusCode); answer.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		// Once we know the provider refused, an agent disconnecting
		// before we forward the status cannot erase that evidence.
		current.refuse(fmt.Errorf("%w. Check the provider sign-in and lane permissions", failure))
	default:
		current.result(call.key, fmt.Errorf("%w. Check the request and provider status before retrying", failure))
	}
	if answer.StatusCode < 200 {
		refuse(w, http.StatusBadGateway, "the provider gave an unexpected answer")
		return
	}
	if slices.Contains(notBilled, answer.StatusCode) {
		cost = 0
	}
	seen := &observer{
		protocol: lane.Protocol,
		model:    lane.Model,
		stream:   strings.HasPrefix(answer.Header.Get("Content-Type"), "text/event-stream"),
	}
	for _, key := range []string{"Content-Type", "Request-Id", "X-Request-Id", "Retry-After"} {
		if value := answer.Header.Get(key); value != "" {
			w.Header().Set(key, value)
		}
	}
	w.WriteHeader(answer.StatusCode)
	_, err = io.Copy(flusher{w}, io.TeeReader(answer.Body, seen))
	if answer.StatusCode != http.StatusOK {
		return
	}
	used, known := seen.usage(err)
	if known {
		cost = lane.Price.cost(used)
	}
	incomplete := errors.New("the provider's answer was not complete. Check the provider status before retrying")
	switch {
	case seen.changed:
		current.refuse(errors.New("a different model answered. Check the lane and provider settings"))
	case seen.failed: // said by the provider, so it counts even if the agent left at once
		current.result(call.key, incomplete)
	case !seen.ended:
		result(incomplete)
	case seen.cut && call.lowered:
		current.refuse(fmt.Errorf("an answer ended at the lane's limit of %d tokens", call.output))
	default:
		current.result(call.key, nil)
	}
}

// notBilled are the answers for a request the provider did not run.
var notBilled = []int{
	http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
	http.StatusRequestEntityTooLarge, http.StatusTooManyRequests,
}

// betas are Claude Code's, without those that change a price.
var betas = []string{
	"claude-code-20250219", "interleaved-thinking-2025-05-14", "context-management-2025-06-27",
	"per-turn-control-2026-07-01", "thinking-token-count-2026-05-13", "advanced-tool-use-2025-11-20",
	"effort-2025-11-24",
}

// request carries only headers that are known. The credential is added behind
// the meter, so an agent's own is never passed on.
func (l Lane) request(ctx context.Context, path string, body []byte, from http.Header) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(l.Upstream, "/")+"/"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.GetBody = nil // a call is never sent twice for one reservation
	request.Header.Set("Content-Type", "application/json")
	// The answer has to be readable for its usage.
	request.Header.Set("Accept-Encoding", "identity")
	if l.Protocol == Messages {
		request.Header.Set("Anthropic-Version", "2023-06-01")
		var kept []string
		for beta := range strings.SplitSeq(strings.Join(from.Values("Anthropic-Beta"), ","), ",") {
			if beta = strings.TrimSpace(beta); slices.Contains(betas, beta) {
				kept = append(kept, beta)
			}
		}
		if len(kept) > 0 {
			request.Header.Set("Anthropic-Beta", strings.Join(kept, ","))
		}
	} else if from.Get("X-Openai-Internal-Codex-Responses-Lite") == "true" {
		// Codex sends its tools in the input with this.
		request.Header.Set("X-Openai-Internal-Codex-Responses-Lite", "true")
	}
	return request, nil
}

type flusher struct{ w http.ResponseWriter }

func (f flusher) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err != nil {
		return n, err
	}
	if err := http.NewResponseController(f.w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return n, err
	}
	return n, nil
}
