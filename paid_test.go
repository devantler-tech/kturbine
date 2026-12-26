package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// pay turns the bench's lane into a paid one. A call reserves 0.037 dollars and costs
// 0.0001, and the agent makes one. It returns how many calls the provider got.
func (b *bench) pay(t *testing.T, limit float64, answer http.HandlerFunc) *atomic.Int64 {
	t.Helper()
	calls := &atomic.Int64{}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		answer(w, r)
	}))
	t.Cleanup(provider.Close)
	address := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	b.config["meter"] = map[string]any{"listen": address, "month": limit, "day": limit, "task": limit}
	b.config["lanes"].(map[string]any)["plan"].(map[string]any)["paid"] = map[string]any{
		"protocol": "messages", "upstream": provider.URL, "model": "m", "maxOutput": 1000,
		"price": map[string]any{"input": 4, "cacheWrite": 8, "cacheRead": 0.4, "output": 20, "longFrom": -1},
	}
	b.call = func() {
		resp, err := http.Post("http://"+address+"/lanes/plan/v1/messages", "application/json", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"x"}]}`))
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}
	return calls
}

func whole(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"type":"message","stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":3}}`)
}

func TestAPaidLane(t *testing.T) {
	for name, tc := range map[string]struct {
		limit float64
		quiet bool // the agent answers without asking its model
		want  string
		calls int64
	}{
		"within the budget": {1, false, "shown only", 1},
		"over the budget":   {0.01, false, "limit $0.0100", 0},
		"past the meter":    {1, true, "no model call through the meter", 0},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			calls := b.pay(t, tc.limit, whole)
			if tc.quiet {
				b.call = nil
			}
			if _, err := b.start(t, "-create"); err != nil {
				t.Fatal(err)
			}
			out, err := b.start(t, "-task", b.file(t, "task", good))
			if err != nil || !strings.Contains(out, `"outcome": "held"`) || !strings.Contains(out, tc.want) || calls.Load() != tc.calls {
				t.Fatalf("%v, %d calls\n%s", err, calls.Load(), out)
			}
			if spent := !strings.Contains(out, `"costMicroUSD": 0,`); spent != (tc.calls > 0) {
				t.Fatalf("the cost in the record:\n%s", out)
			}
		})
	}
}

// Nobody knows what a call cost whose engine died, so it counts in full, also in the
// next start. Then the next call does not fit any more, and never leaves.
func TestAKilledPaidCallStaysCounted(t *testing.T) {
	b := newBench(t)
	seen := make(chan struct{}, 1)
	calls := b.pay(t, 0.05, func(_ http.ResponseWriter, r *http.Request) {
		seen <- struct{}{}
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	})
	again := b.call
	b.working = make(chan struct{}, 1)
	if _, err := b.start(t, "-create"); err != nil {
		t.Fatal(err)
	}
	task := b.file(t, "task", good)
	b.kill(t, seen)
	if _, err := b.start(t); err != nil {
		t.Fatal(err)
	}
	if got := b.read("state/records"); !strings.Contains(got, `"outcome":"lost"`) || strings.Count(got, `"costMicroUSD":0,`) != 1 {
		t.Fatalf("the lost run has no cost: %s", got)
	}
	b.call = again
	if out, err := b.start(t, "-task", task); err != nil || !strings.Contains(out, "limit $0.0500, used $0.0370") || calls.Load() != 1 {
		t.Fatalf("%v, %d calls\n%s", err, calls.Load(), out)
	}
}
