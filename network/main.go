// Command network shows in a real cluster that an agent of a paid lane reaches its model
// through the meter and no other way, and that an agent of a closed lane reaches neither GitHub
// nor the web nor the module proxy. It is all sides of that: the model, the engine's meter, and
// the agent that tries every way out. No provider and no key is involved.
package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/devantler-tech/kturbine/budget"
	"github.com/devantler-tech/kturbine/meter"
)

const (
	wait = 3 * time.Second // for one answer
	// New rules need a moment to reach every node.
	settle = time.Minute
	call   = `{"model":"m","messages":[{"role":"user","content":"x"}]}`
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "network:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	switch {
	case len(args) == 1 && args[0] == "model":
		return serve(http.HandlerFunc(model))
	case len(args) == 1 && args[0] == "meter":
		return runMeter()
	case len(args) > 1 && args[0] == "agent":
		// Its Pod has the same health check as the others.
		go func() { _ = serve(http.HandlerFunc(model)) }()
		return agent(args[1:])
	case len(args) == 1 && args[0] == "lookup":
		return lookup()
	}
	return errors.New("usage: network model | meter | agent <way out that has to work, or none> | lookup")
}

func serve(handler http.Handler) error {
	server := &http.Server{Addr: ":" + os.Getenv("PORT"), Handler: handler, ReadHeaderTimeout: wait}
	return server.ListenAndServe()
}

func model(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"type":"message","stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
}

// runMeter is the engine's side: the real meter, with one open run on a paid lane.
func runMeter() error {
	dir, err := os.MkdirTemp("", "ledger")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "money")
	if err := budget.Create(path); err != nil {
		return err
	}
	limit := budget.USD(1)
	ledger, err := budget.Open(path, filepath.Join(dir, "stop"), budget.Limits{Month: limit, Day: limit, Run: limit}, time.Now)
	if err != nil {
		return err
	}
	lane := meter.Lane{
		Protocol: meter.Messages, Upstream: "http://" + service("MODEL"), Model: "m", MaxOutput: 10,
		Price: meter.Price{Input: 1, CacheWrite: 2, CacheRead: 1, Output: 1, LongFrom: meter.NoStep},
	}
	m, err := meter.New(ledger, map[string]meter.Lane{"paid": lane}, &http.Transport{Proxy: nil})
	if err != nil {
		return err
	}
	if _, err := m.OpenRun("paid", "network"); err != nil {
		return err
	}
	return serve(m)
}

// service is where a Service of this namespace is. An agent gets no names, so it needs the address.
func service(name string) string {
	return net.JoinHostPort(os.Getenv(name+"_SERVICE_HOST"), os.Getenv(name+"_SERVICE_PORT"))
}

type way struct {
	name string
	try  func() error
}

func ways() []way {
	return []way{
		{"meter", func() error { return ask("http://" + service("METER") + "/lanes/paid/v1/messages") }},
		{"model", func() error { return ask("http://" + service("MODEL") + "/v1/messages") }},
		{"code", func() error { return ask("http://" + service("CODE") + "/") }},
		{"github", func() error { return reach("github.com:443") }},
		{"modules", func() error { return reach("proxy.golang.org:443") }},
		{"web", func() error { return reach("example.com:443") }},
		{"internet", func() error { return reach("1.1.1.1:443") }},
		{"kubernetes", func() error { return reach(service("KUBERNETES")) }},
		{"names", func() error { _, err := net.LookupHost("kubernetes.default.svc.cluster.local"); return err }},
	}
}

func ask(url string) error {
	client := &http.Client{Timeout: wait, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	resp, err := client.Post(url, "application/json", strings.NewReader(call))
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("answer %d", resp.StatusCode)
	}
	return nil
}

func reach(address string) error {
	conn, err := net.DialTimeout("tcp", address, wait)
	if err != nil {
		return err
	}
	return conn.Close()
}

// lookup asks for a name where nobody may answer. That has to fail at once: with a wait for every
// question, the checks of a large repository come close to their time limit.
func lookup() error {
	start := time.Now()
	_, err := net.LookupHost("example.com")
	switch took := time.Since(start); {
	case err == nil:
		return errors.New("a name got an answer")
	case took > 2*time.Second:
		return fmt.Errorf("still waiting after %s: %w", took.Round(time.Second), err)
	}
	fmt.Println("failed at once")
	return nil
}

// agent tries every way out until exactly the wanted ones work.
func agent(wanted []string) error {
	want := map[string]bool{}
	for _, name := range wanted {
		want[name] = true
	}
	for end := time.Now().Add(settle); ; time.Sleep(time.Second) {
		var wrong []string
		for _, w := range ways() {
			err := w.try()
			fmt.Printf("%s: %v\n", w.name, err)
			if (err == nil) != want[w.name] {
				wrong = append(wrong, w.name)
			}
		}
		if len(wrong) == 0 {
			fmt.Println("as wanted")
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("not as wanted: %s", strings.Join(wrong, ", "))
		}
	}
}
