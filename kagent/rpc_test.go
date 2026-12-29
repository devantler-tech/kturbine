package kagent

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestCancellationNeedsAValidReply(t *testing.T) {
	c := start(t, &fake{})
	n := &note{Agent: "ns/agent", Task: "old", Claim: "mine", Message: message{ID: "first"}}
	if err := c.save("a", n); err != nil {
		t.Fatal(err)
	}
	calls := 0
	c.HTTP = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		calls++
		status := http.StatusOK
		if calls == 1 {
			status = http.StatusServiceUnavailable
		}
		raw := `{"jsonrpc":"2.0","result":{"id":"old","status":{"state":"TASK_STATE_CANCELED"}}}`
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(raw))}, nil
	})}
	for range 2 {
		if err := c.Recover(context.Background(), "a"); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 || noted(c) {
		t.Fatalf("discarded the session without confirming cancellation (%d calls)", calls)
	}
}
