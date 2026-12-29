package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/checks"
)

// TestEngineProcess is no test of its own: it is the engine that TestAfterAHardStop kills.
func TestEngineProcess(t *testing.T) {
	dir := os.Getenv("KTURBINE_TEST_ENGINE")
	if dir == "" {
		t.Skip("only runs as the engine of another test")
	}
	account = filepath.Join(dir, "account")
	err := command(context.Background(), []string{"-config", filepath.Join(dir, "config"), "-task", filepath.Join(dir, "task")}, io.Discard, plans)
	t.Fatalf("the engine ended by itself: %v", err)
}

// podAPI is a Kubernetes API whose downloads end at once and whose checks never do.
type podAPI struct {
	b       *bench
	mu      sync.Mutex
	pods    map[string]string // the step of each Pod
	leaving bool
	onFetch bool
	checks  chan struct{} // the engine can be stopped when the requested worker has started
}

func (a *podAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/n/pods"), "/")
	switch {
	case r.Method == http.MethodPost:
		var pod struct {
			Metadata struct {
				Name   string
				Labels map[string]string
			}
			Spec struct {
				InitContainers, Containers []struct {
					Env []struct{ Name, Value string }
				}
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&pod); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		step := pod.Metadata.Labels["kturbine/step"]
		if step == "fetch" { // hands its download over
			for _, c := range append(pod.Spec.InitContainers, pod.Spec.Containers...) {
				for _, e := range c.Env {
					if e.Name == "KTURBINE_HOME" {
						put, _ := http.NewRequest(http.MethodPut, e.Value, strings.NewReader("downloaded"))
						if answer, err := http.DefaultClient.Do(put); err == nil {
							_ = answer.Body.Close()
						}
					}
				}
			}
		}
		a.pods[pod.Metadata.Name] = step
		if a.onFetch && step == "fetch" {
			a.checks <- struct{}{}
		}
	case r.Method == http.MethodDelete && name == "": // the Pods take a moment to end
		if r.URL.Query().Get("labelSelector") != "kturbine/step" {
			http.Error(w, "that would remove other Pods too", http.StatusBadRequest)
			return
		}
		a.leaving = true
	case r.Method == http.MethodDelete:
		if _, exists := a.pods[name]; !exists {
			http.NotFound(w, r)
			return
		}
		delete(a.pods, name)
	case name == "":
		items := make([]struct{}, len(a.pods))
		if a.leaving {
			a.leaving = false
			if len(a.pods) > 0 {
				a.b.note("pods-gone")
			}
			clear(a.pods)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		return
	case strings.HasSuffix(name, "/log"):
		return
	default:
		switch a.pods[name] {
		case "":
			http.NotFound(w, r)
			return
		case "fetch":
			_, _ = io.WriteString(w, `{"status":{"phase":"Succeeded","containerStatuses":[{"state":{"terminated":{"exitCode":0,"reason":"Completed"}}}]}}`)
			return
		}
		_, _ = io.WriteString(w, `{"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"state":{"running":{}}}]}}`)
		select {
		case a.checks <- struct{}{}:
		default:
		}
		return
	}
	_, _ = io.WriteString(w, "{}")
}

func (a *podAPI) left() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.pods)
}

func freePort(t *testing.T) int {
	t.Helper()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = free.Close() }()
	return free.Addr().(*net.TCPAddr).Port
}

// kill starts the engine as a process of its own and kills it as soon as something was
// seen. The settings and the task are the files the bench wrote last.
func (b *bench) kill(t *testing.T, seen <-chan struct{}) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	engine := exec.Command(self, "-test.run=^TestEngineProcess$")
	engine.Env = append(os.Environ(), "KTURBINE_TEST_ENGINE="+b.dir)
	var said strings.Builder
	engine.Stdout, engine.Stderr = &said, &said
	if err := engine.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- engine.Wait() }()
	select {
	case <-seen:
	case err := <-ended:
		t.Fatalf("%v\n%s", err, said.String())
	case <-time.After(time.Minute):
		_ = engine.Process.Kill()
		err := <-ended
		t.Fatalf("it did not get that far: %v\n%s", err, said.String())
	}
	if err := engine.Process.Kill(); err != nil { // SIGKILL: nothing in it can answer
		t.Fatal(err)
	}
	if err := <-ended; err == nil || engine.ProcessState.ExitCode() != -1 {
		t.Fatalf("the engine did not die from the signal: %v\n%s", err, said.String())
	}
}

// A killed engine cannot tidy up, so the next start has to: first the session or the
// Pods, then the task. What the killed run used stays counted.
func TestAfterAHardStop(t *testing.T) {
	for _, during := range []string{"session", "fetch", "check"} {
		t.Run(during, func(t *testing.T) {
			b := newBench(t)
			docker := b.config["checks"]
			api := &podAPI{b: b, onFetch: during == "fetch", pods: map[string]string{}, checks: make(chan struct{}, 1)}
			server := httptest.NewTLSServer(api)
			t.Cleanup(server.Close)
			at, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(b.path("account"), 0o700); err != nil {
				t.Fatal(err)
			}
			b.file(t, "account/token", "secret")
			b.file(t, "account/ca.crt", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})))
			old := account
			account = b.path("account")
			t.Cleanup(func() { account = old })
			t.Setenv("KUBERNETES_SERVICE_HOST", at.Hostname())
			t.Setenv("KUBERNETES_SERVICE_PORT", at.Port())
			t.Setenv("POD_IP", "127.0.0.1")
			if err := os.Mkdir(b.path("files"), 0o700); err != nil {
				t.Fatal(err)
			}
			b.config["checks"] = map[string]any{"memory": "1g", "cpus": "1", "cluster": map[string]any{
				"namespace": "n", "port": freePort(t), "disk": "1g", "dir": b.path("files"), "atOnce": 1,
			}}
			seen := api.checks
			if during == "session" {
				b.working = make(chan struct{}, 1)
				seen = b.working
			}
			if _, err := b.start(t, "-create"); err != nil {
				t.Fatal(err)
			}
			task := b.file(t, "task", good)

			b.kill(t, seen)
			if left := api.left(); (during != "session") != (left == 1) {
				t.Fatalf("the kill left %d Pods", left)
			}
			if got := b.read("claimed"); strings.Contains(got, "retire") {
				t.Fatalf("the killed engine gave its task back: %s", got)
			}

			if _, err := b.start(t); err != nil {
				t.Fatal(err)
			}
			first := map[string]string{"session": "session-over", "fetch": "pods-gone", "check": "pods-gone"}[during]
			if got := b.read("claimed"); api.left() != 0 || !strings.Contains(got, first) || strings.Index(got, first) > strings.Index(got, "retire") {
				t.Fatalf("%d Pods left, and in this order: %s", api.left(), got)
			}
			if got := b.read("state/records"); strings.Count(got, `"outcome":"lost"`) != 1 {
				t.Fatalf("records: %s", got)
			}
			for _, dir := range []string{"claims", "notes", "work"} {
				if left, _ := filepath.Glob(b.path("state/" + dir + "/*")); len(left) != 0 {
					t.Fatalf("left behind: %v", left)
				}
			}

			if during != "session" {
				if _, err := b.start(t); err != nil {
					t.Fatal(err)
				}
				checkWorkerRecovery(t, b)
				if files, err := os.ReadDir(b.path("files/kturbine-checks")); err != nil || len(files) != 0 {
					t.Fatalf("check files: %v %v", files, err)
				}
			}

			// The task is free for one more try, not for two: the killed one still counts.
			b.config["checks"] = docker
			if out, err := b.start(t, "-task", task); err != nil || !strings.Contains(out, "shown only") {
				t.Fatalf("the task is not free: %v\n%s", err, out)
			}
			if out, _ := b.start(t, "-task", task); !strings.Contains(out, "2 of 2 for this task") {
				t.Fatalf("the killed run is not counted\n%s", out)
			}
		})
	}
}

var plans = map[string]checks.Plan{"o/r": {Image: "x@sha256:1", Fetch: "true", Check: "true", Limit: time.Minute}}
