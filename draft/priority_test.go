package draft

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/devantler-tech/kturbine/cascade"
)

func TestUrgentIsThePriorityOfTheIssue(t *testing.T) {
	issue := func(values string) string {
		return `{"data":{"repository":{"issue":{"issueFieldValues":{"nodes":[` + values + `]}}}}}`
	}
	for name, tc := range map[string]struct {
		task, answer string
		want, fails  bool
	}{
		"urgent":         {"o/r#7", issue(`{},{"name":"High","field":{"name":"Effort"}},{"name":"Urgent","field":{"name":"Priority"}}`), true, false},
		"high":           {"o/r#7", issue(`{"name":"High","field":{"name":"Priority"}}`), false, false},
		"another field":  {"o/r#7", issue(`{"name":"Urgent","field":{"name":"Effort"}}`), false, false},
		"none":           {"o/r#7", issue(""), false, false},
		"no such issue":  {"o/r#7", `{"data":{"repository":{"issue":null}}}`, false, true},
		"an error":       {"o/r#7", `{"errors":[{"message":"no"}]}`, false, true},
		"no issue named": {"o/r", issue(""), false, true},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if raw, _ := io.ReadAll(r.Body); !strings.Contains(string(raw), `"variables":{"issue":7,"name":"r","owner":"o"}`) {
					t.Errorf("asked %s", raw)
				}
				_, _ = io.WriteString(w, tc.answer)
			}))
			defer server.Close()
			g := &GitHub{URL: server.URL, HTTP: server.Client(), Token: func(context.Context) (string, error) { return "t", nil }}
			if got, err := g.Urgent(context.Background(), cascade.Task{ID: tc.task}); got != tc.want || (err != nil) != tc.fails {
				t.Fatalf("%v, %v", got, err)
			}
		})
	}
}
