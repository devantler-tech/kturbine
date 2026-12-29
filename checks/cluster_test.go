package checks

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
)

type fakePod struct {
	step, have string
	env        map[string]string
	spec       string
	leaving    int // how often it is still there after its removal
}

// fakeCluster plays the Kubernetes API, and does with the files what the Pods would.
type fakeCluster struct {
	t       *testing.T
	mu      sync.Mutex
	pods    map[string]*fakePod
	log     []string
	answer  func(p *fakePod) string // the Pod's status
	said    string                  // the end of its log
	refuse  bool
	missing bool
	noLog   bool
	slow    bool
	busy    int // how many removals the API answers with an error
}

func request(t *testing.T, method, address, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, address, strings.NewReader(body))
	if err != nil {
		t.Error(err)
		return 0, ""
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Error(err)
		return 0, ""
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func content(t *testing.T, archive, name string) string {
	t.Helper()
	for r := tar.NewReader(strings.NewReader(archive)); ; {
		h, err := r.Next()
		if err != nil {
			t.Errorf("no %s in the files: %v", name, err)
			return ""
		}
		if h.Name == name {
			raw, _ := io.ReadAll(r)
			return strings.TrimSpace(string(raw))
		}
	}
}

func (f *fakeCluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer secret" {
		f.t.Errorf("no token in %s", r.URL)
	}
	name := strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/n/pods/")
	switch {
	case r.Method == http.MethodPost:
		if f.refuse {
			http.Error(w, "quota", http.StatusForbidden)
			return
		}
		raw, _ := io.ReadAll(r.Body)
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
		if err := json.Unmarshal(raw, &pod); err != nil {
			f.t.Error(err)
		}
		p := &fakePod{step: pod.Metadata.Labels[stepLabel], env: map[string]string{}, spec: string(raw)}
		for _, c := range append(pod.Spec.InitContainers, pod.Spec.Containers...) {
			for _, e := range c.Env {
				p.env[e.Name] = e.Value
			}
		}
		code, source := request(f.t, http.MethodGet, p.env["KTURBINE_SOURCE"], "")
		if code != http.StatusOK {
			f.t.Errorf("the files: %d", code)
		}
		p.have = content(f.t, source, "have")
		if content(f.t, source, "want") != "1" {
			f.t.Error("a file is missing")
		}
		if p.step == "fetch" {
			if code, _ := request(f.t, http.MethodPut, p.env["KTURBINE_HOME"], "downloaded"); code != http.StatusOK {
				f.t.Errorf("hand over: %d", code)
			}
			// Nobody can replace what was handed over, or read it at this address.
			for _, method := range []string{http.MethodPut, http.MethodGet} {
				if code, _ := request(f.t, method, p.env["KTURBINE_HOME"], "other"); code != http.StatusNotFound {
					f.t.Errorf("a second %s: %d", method, code)
				}
			}
		} else if _, home := request(f.t, http.MethodGet, p.env["KTURBINE_HOME"], ""); home != "downloaded" {
			f.t.Errorf("the check got %q", home)
		}
		if code, _ := request(f.t, http.MethodGet, p.env["KTURBINE_SOURCE"], ""); code != http.StatusNotFound {
			f.t.Errorf("an address worked twice: %d", code)
		}
		f.pods[pod.Metadata.Name] = p
		f.log = append(f.log, p.step+" "+p.have)
	case r.Method == http.MethodDelete:
		f.log = append(f.log, "rm")
		if r.URL.RawQuery != "gracePeriodSeconds=1" {
			f.t.Errorf("removed with %s", r.URL.RawQuery)
		}
		switch {
		case f.busy > 0:
			f.busy--
			http.Error(w, "etcdserver: request timed out", http.StatusInternalServerError)
		case f.pods[name] == nil:
			http.NotFound(w, r)
		case f.slow:
			f.pods[name].leaving = 3
		default:
			delete(f.pods, name)
		}
	case f.pods[name] != nil && f.pods[name].leaving > 0:
		if f.pods[name].leaving--; f.pods[name].leaving == 0 {
			delete(f.pods, name)
		}
		_, _ = io.WriteString(w, `{"metadata":{"deletionTimestamp":"2026-01-01T00:00:00Z"}}`)
	case f.noLog && strings.HasSuffix(name, "/log"):
		http.Error(w, "log unavailable", http.StatusServiceUnavailable)
	case strings.HasSuffix(name, "/log"):
		_, _ = io.WriteString(w, strings.Repeat("y\n", maxEvidence)+f.said+"the end")
	case f.pods[name] == nil || f.missing:
		http.NotFound(w, r)
	default:
		_, _ = io.WriteString(w, f.answer(f.pods[name]))
	}
}

func ended(code, reason string) string {
	if reason == "" {
		reason = map[bool]string{true: "Completed", false: "Error"}[code == "0"]
	}
	return `{"status":{"phase":"Failed","containerStatuses":[{"state":{"terminated":{"exitCode":` + code + `,"reason":"` + reason + `"}}}]}}`
}

func TestTheGateDecidesInACluster(t *testing.T) {
	const running = `{"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"state":{"running":{"startedAt":"2026-01-01T00:00:00Z"}}}]}}`
	const first, second = "fetch 2,rm,check 2,rm", ",fetch 1,rm,check 1,rm"
	for name, tc := range map[string]struct {
		changed, base   string // what a check Pod says with and without the change
		fetch           string
		refuse, missing bool
		noLog           bool
		slow            bool
		busy            int
		logged          string
		passed          bool
		said, err, log  string
	}{
		"passes":              {changed: ended("0", ""), passed: true, log: first},
		"the change broke it": {changed: ended("1", ""), base: ended("0", ""), said: "the end", log: first + second},
		"the API is busy":     {changed: ended("0", ""), busy: 2, passed: true, log: strings.Replace(first, "rm", "rm,rm,rm", 1)},
		"it leaves slowly":    {changed: ended("0", ""), slow: true, passed: true, log: first},
		"drained":             {changed: strings.Replace(ended("2", ""), `{`, `{"metadata":{"deletionTimestamp":"2026-01-01T00:00:00Z"},`, 1), err: "somebody else", log: first},
		"disrupted":           {changed: strings.Replace(ended("2", ""), `"phase"`, `"conditions":[{"type":"DisruptionTarget","status":"True"}],"phase"`, 1), err: "somebody else", log: first},
		"it was broken":       {changed: ended("1", ""), base: ended("1", ""), err: "also fail without", log: first + second},
		"out of memory":       {changed: ended("1", "OOMKilled"), err: "to their end", log: first},
		"read-only disk":      {changed: ended("1", ""), base: ended("0", ""), logged: "write /tmp/x: read-only file system\n", err: "to their end", log: first},
		"disk quota":          {changed: ended("1", ""), base: ended("0", ""), logged: "write /tmp/x: disk quota exceeded\n", err: "to their end", log: first},
		"compiler killed":     {changed: ended("1", ""), logged: "x: /go/compile: signal: killed\n", err: "to their end", log: first},
		"no such program":     {changed: ended("127", ""), err: "to their end", log: first},
		"hangs":               {changed: running, base: ended("0", ""), said: "did not end", log: first + second},
		"never started":       {changed: ended("128", "StartError"), err: "to their end", log: first},
		"result lost":         {changed: ended("255", "Error"), err: "to their end", log: first},
		"missing exit code":   {changed: strings.Replace(ended("0", ""), `"exitCode":0,`, "", 1), err: "exit code", log: first},
		"missing failure log": {changed: ended("1", ""), base: ended("0", ""), noLog: true, err: "log unavailable", log: first},
		"lost, but zero":      {changed: ended("0", "Unknown"), err: "to their end", log: first},
		"the node died":       {changed: strings.Replace(running, "True", "False", 1), err: "does not answer", log: first},
		"evicted":             {changed: `{"status":{"phase":"Failed","reason":"Evicted","message":"disk"}}`, err: "Evicted disk", log: first},
		"evicted with a code": {changed: `{"status":{"phase":"Failed","reason":"Evicted","containerStatuses":[{"state":{"terminated":{"exitCode":1}}}]}}`, err: "without a result", log: first},
		"the network is open": {changed: `{"status":{"phase":"Failed","initContainerStatuses":[{"state":{"terminated":{"exitCode":1}}}]}}`, err: "unpack ended with 1", log: first},
		"download failed":     {fetch: ended("1", ""), err: "fetch: ended with 1", log: "fetch 2,rm"},
		"not allowed":         {refuse: true, err: "answered 403", log: "rm"},
		"the Pod went away":   {missing: true, err: "went away", log: "fetch 2,rm"},
	} {
		t.Run(name, func(t *testing.T) {
			token := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(token, []byte("secret\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			fake := &fakeCluster{t: t, pods: map[string]*fakePod{}, refuse: tc.refuse, missing: tc.missing, slow: tc.slow, busy: tc.busy, noLog: tc.noLog, said: tc.logged}
			fake.answer = func(p *fakePod) string {
				switch {
				case p.step == "fetch" && tc.fetch != "":
					return tc.fetch
				case p.step == "fetch":
					return ended("0", "")
				case strings.Contains(p.spec, `"automountServiceAccountToken":true`) || strings.Contains(p.spec, "secret"):
					t.Error("a check got a credential")
				}
				if p.have == "1" {
					return tc.base
				}
				return tc.changed
			}
			api := httptest.NewServer(fake)
			defer api.Close()
			cluster := &Cluster{API: api.URL, TokenFile: token, HTTP: api.Client(), Namespace: "n", Dir: t.TempDir(),
				Memory: "1Gi", CPUs: "1", Disk: "1Gi", Slots: make(chan struct{}, 1), Pause: time.Millisecond}
			files := httptest.NewServer(cluster)
			defer files.Close()
			cluster.Files = files.URL
			gate := &Gate{Cluster: cluster, Plans: map[string]Plan{"o/r": {Image: "x@sha256:1", Fetch: "FETCH", Check: "CHECK $(x)", Limit: 50 * time.Millisecond}}}
			passed, said, err := gate.Check(t.Context(), cascade.Task{ID: "o/r#1"}, collect(t, "1", "2"))
			if passed != tc.passed || (err != nil) != (tc.err != "") || err != nil && !strings.Contains(err.Error(), tc.err) || !strings.Contains(said, tc.said) || len(said) > maxEvidence+100 {
				t.Fatalf("passed %v, said %.200q, %v", passed, said, err)
			}
			if got := strings.Join(fake.log, ","); got != tc.log {
				t.Fatalf("got  %s\nwant %s", got, tc.log)
			}
			if left, _ := os.ReadDir(cluster.Dir); len(left) > 0 || len(fake.pods) > 0 || len(cluster.shared) > 0 || len(cluster.Slots) > 0 {
				t.Fatalf("left behind: %v %v", left, cluster.shared)
			}
		})
	}
}

func TestCleanRemovesOnlyCheckPods(t *testing.T) {
	const where = "/api/v1/namespaces/n/pods"
	var asked bytes.Buffer
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.WriteString(r.Method + " " + r.URL.String() + "\n")
		if r.Method == http.MethodGet {
			pages := []string{`{}`, `{"items":null}`, `{"items":[],"metadata":{"continue":"next"}}`, `{"items":[{}]}`}
			if n := strings.Count(asked.String(), "GET"); n <= len(pages) {
				_, _ = io.WriteString(w, pages[n-1])
				return
			}
		}
		_, _ = io.WriteString(w, `{"items":[]}`)
	}))
	defer api.Close()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	gate := &Gate{Cluster: &Cluster{API: api.URL, TokenFile: token, HTTP: api.Client(), Namespace: "n"}}
	if err := gate.Clean(t.Context()); err != nil || asked.String() != "DELETE "+where+"?gracePeriodSeconds=1&labelSelector=kturbine%2Fstep\n"+strings.Repeat("GET "+where+"?labelSelector=kturbine%2Fstep\n", 5) {
		t.Fatalf("%s %v", &asked, err)
	}
}

// The scripts of both Pods with the real file server, in directories instead of containers.
func TestTheScriptsMoveTheFiles(t *testing.T) {
	testScripts(t, 0)
}

func TestCacheTransfer(t *testing.T) {
	for _, tool := range []string{"tar", "busybox"} {
		t.Run(tool, func(t *testing.T) {
			path, err := exec.LookPath(tool)
			if err != nil {
				t.Skipf("%s not installed", tool)
			}
			mode := os.FileMode(0o500)
			if tool == "tar" {
				if version, _ := exec.Command(path, "--version").Output(); !bytes.Contains(version, []byte("GNU tar")) {
					t.Skip("GNU tar not on PATH")
				}
			} else {
				mode = 0o700
				bin := t.TempDir()
				for _, app := range []string{"tar", "find", "chmod"} {
					if err := os.Symlink(path, filepath.Join(bin, app)); err != nil {
						t.Fatal(err)
					}
				}
				t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			}
			t.Logf("%s as uid %d", path, os.Geteuid())
			testScripts(t, mode)
		})
	}
}

func testScripts(t *testing.T, wantDir os.FileMode) {
	checkNetwork := wantDir == 0
	origin := t.TempDir()
	cluster := &Cluster{}
	server := httptest.NewServer(cluster)
	defer server.Close()
	cluster.Files = server.URL
	var source bytes.Buffer
	w := tar.NewWriter(&source)
	_ = w.WriteHeader(&tar.Header{Name: "have", Mode: 0o600, Size: 1})
	_, _ = w.Write([]byte("2"))
	_ = w.Close()
	if err := os.WriteFile(filepath.Join(origin, "source"), source.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(script string, env ...string) (string, string, error) {
		root := t.TempDir()
		for _, name := range []string{"work", "tmp"} {
			if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		script = strings.NewReplacer("/tmp/", root+"/tmp/", "/work", root+"/work").Replace(script)
		if !checkNetwork {
			// The separate isolation test exercises the network probes.
			// Here only contact the local file server.
			script = `curl() {
  if test "$1" = -sk; then printf '0.000000'; return 28; fi
  command curl "$@"
}
` + script
		}
		cmd := exec.Command("sh", "-ec", script)
		cmd.Dir = filepath.Join(root, "work")
		cmd.Env = append(slices.Clone(env), "PATH="+os.Getenv("PATH"), "HOME="+root+"/home")
		out, err := cmd.CombinedOutput()
		// The read-only directory would keep the test from cleaning up.
		t.Cleanup(func() {
			if out, err := exec.Command("chmod", "-R", "u+w", root).CombinedOutput(); err != nil {
				t.Errorf("%v: %s", err, out)
			}
		})
		return root, string(out), err
	}
	give := func(name string, write bool) string { return cluster.share(filepath.Join(origin, name), write) }

	if _, out, err := run(fetchScript, "KTURBINE_SOURCE="+give("source", false), "KTURBINE_HOME="+give("none", true), "KTURBINE_FETCH=false; true"); err == nil {
		t.Fatalf("a failed download counted: %s", out)
	}
	if _, out, err := run(fetchScript, "KTURBINE_SOURCE="+give("source", false), "KTURBINE_HOME="+give("home", true),
		`KTURBINE_FETCH=mkdir -p "$HOME/m/sub dir"
cat have > "$HOME/m/f"
cat have > "$HOME/m/sub dir/tool"
chmod 400 "$HOME/m/f"
chmod 500 "$HOME/m/sub dir/tool" "$HOME/m/sub dir" "$HOME/m"`); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	open, closed := strings.TrimPrefix(server.URL, "http://127.0.0.1:"), "1"
	quiet, err := net.Listen("tcp", "127.0.0.1:0") // accepts, and never says a word
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = quiet.Close() }()
	_, silent, _ := net.SplitHostPort(quiet.Addr().String())
	for _, tc := range []struct {
		port, public, name string
		works              bool
	}{{closed, closed, "nope.invalid", true}, {open, closed, "nope.invalid", false}, {closed, open, "nope.invalid", false}, {"", closed, "nope.invalid", false}, {closed, closed, "localhost", false}, {closed, silent, "nope.invalid", false}} {
		port, works := tc.port, tc.works
		if !checkNetwork && !works {
			continue
		}
		root, out, err := run(unpackScript, "KTURBINE_SOURCE="+give("source", false), "KTURBINE_HOME="+give("home", false),
			"KUBERNETES_SERVICE_HOST=127.0.0.1", "KUBERNETES_SERVICE_PORT="+port, "KTURBINE_PUBLIC=127.0.0.1:"+tc.public, "KTURBINE_NAME="+tc.name)
		if (err == nil) != works || port != "" && !works && !strings.Contains(out, "the network is open") {
			t.Fatalf("port %q: %v %s", port, err, out)
		}
		if works {
			for _, name := range []string{"m", "m/sub dir"} {
				dir, err := os.Stat(filepath.Join(root, "home", name))
				if err != nil || wantDir != 0 && dir.Mode().Perm() != wantDir {
					t.Fatalf("cache directory %s: expected %o, got %v %v", name, wantDir, dir, err)
				}
			}
			for file, mode := range map[string]os.FileMode{"f": 0o400, "sub dir/tool": 0o500} {
				path := filepath.Join(root, "home/m", file)
				if raw, err := os.ReadFile(path); err != nil || string(raw) != "2" {
					t.Fatalf("download %s: %q %v", file, raw, err)
				}
				if got, err := os.Stat(path); err != nil || got.Mode().Perm() != mode {
					t.Fatalf("download %s: want mode %o, got %v %v", file, mode, got, err)
				}
			}
		}
	}
}

// The whole Pod of each step, so that nothing of its isolation gets lost unnoticed.
// UPDATE=1 writes the file again; read the difference.
func TestThePodsAreLockedUp(t *testing.T) {
	var pods []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			raw, _ := io.ReadAll(r.Body)
			pods = append(pods, string(raw))
		case http.MethodGet:
			_, _ = io.WriteString(w, ended("0", ""))
		case http.MethodDelete:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	gate := &Gate{Cluster: &Cluster{API: api.URL, TokenFile: token, HTTP: api.Client(), Namespace: "n", Files: "http://files", Dir: t.TempDir(),
		Memory: "4Gi", CPUs: "2", Disk: "8Gi", Slots: make(chan struct{}, 1), Pause: time.Millisecond},
		Plans: map[string]Plan{"o/r": {Image: "x@sha256:1", Fetch: "FETCH $(x)", Check: "CHECK $(x) $$", Env: map[string]string{"B": "$(A)", "A": "1"}, Limit: time.Minute}}}
	if passed, _, err := gate.Check(t.Context(), cascade.Task{ID: "o/r#1"}, collect(t, "1", "2")); !passed || err != nil {
		t.Fatal(passed, err)
	}
	var got bytes.Buffer
	secret := regexp.MustCompile(`(http://files/|"kturbine-[a-z]+-)[A-Za-z0-9]+`)
	for _, pod := range pods {
		if err := json.Indent(&got, []byte(secret.ReplaceAllString(pod, "${1}RANDOM")), "", "  "); err != nil {
			t.Fatal(err)
		}
		got.WriteString("\n")
	}
	const golden = "testdata/pods.txt"
	if os.Getenv("UPDATE") != "" {
		if err := errors.Join(os.MkdirAll("testdata", 0o750), os.WriteFile(golden, got.Bytes(), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	if want, err := os.ReadFile(golden); err != nil || got.String() != string(want) {
		t.Fatalf("the Pods differ from %s: %v\n%s", golden, err, got.String())
	}
}
