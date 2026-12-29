package checks

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/work"
)

// repeated makes a Go module below the top of a repository, with a merged fix and its test.
func repeated(t *testing.T) (origin string, task cascade.Task) {
	t.Helper()
	origin = t.TempDir()
	put := func(files map[string]string) string {
		for name, text := range files {
			path := filepath.Join(origin, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var head []byte
		for _, args := range [][]string{{"add", "."}, {"commit", "-qm", "x"}, {"rev-parse", "HEAD"}} {
			cmd := exec.Command("git", append([]string{"-C", origin, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
			var err error
			if head, err = cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, head)
			}
		}
		return strings.TrimSpace(string(head))
	}
	if out, err := exec.Command("git", "init", "-q", "-b", "main", origin).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	base := put(map[string]string{
		"have": "1\n", "want": "1\n", // for fakeCluster
		"app/go.mod":            "module example.invalid/app\n\ngo 1.27\n\nrequire github.com/google/uuid v1.6.0\n",
		"app/go.sum":            "github.com/google/uuid v1.6.0 h1:NIvaJDMOsjHA8n1jAhLSgzrAzy1Hgr+hNrb57e+94F0=\ngithub.com/google/uuid v1.6.0/go.mod h1:TIyPZe4MgqvfeYDBFedMoGGpEw/LqOeaOT+nhxU+yHo=\n",
		"app/sum/sum.go":        "package sum\n\n// Add adds.\nfunc Add(a, b int) int { return a - b }\n",
		"app/sum/sum_test.go":   "package sum\n\nimport \"testing\"\n\nfunc TestZero(t *testing.T) {\n\tif Add(0, 0) != 0 {\n\t\tt.Fatal(\"zero\")\n\t}\n}\n\nfunc TestNeedsATool(t *testing.T) { t.Fatal(\"no such tool here\") }\n",
		"app/other/other.go":    "package other\n\nfunc broken() { nonsense }\n",
		"app/sum/tools/tool.go": "package tools\n",
	})
	commit := put(map[string]string{
		"app/sum/sum.go":      "package sum\n\n// Add adds.\nfunc Add(a, b int) int { return a + b }\n",
		"app/sum/add_test.go": "package sum\n\nimport (\n\t\"testing\"\n\n\t\"github.com/google/uuid\"\n)\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 || uuid.Nil.String() == \"\" {\n\t\tt.Fatal(\"held back\")\n\t}\n}\n",
	})
	return origin, cascade.Task{ID: "o/r#1", Repeat: &cascade.Repeat{
		Base: base, Held: cascade.HeldBack{Commit: commit, Files: []string{"app/sum/add_test.go"}},
		Dir: "app", Check: []string{"./sum/..."}, Skip: []string{"TestNeedsATool"},
	}}
}

const solved = "diff --git a/app/sum/sum.go b/app/sum/sum.go\n--- a/app/sum/sum.go\n+++ b/app/sum/sum.go\n@@ -1,4 +1,4 @@\n package sum\n \n // Add adds.\n-func Add(a, b int) int { return a - b }\n+func Add(a, b int) int { return %s }\n"

func added(name, text string) string {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	return "diff --git a/" + name + " b/" + name + "\nnew file mode 100644\n--- /dev/null\n+++ b/" + name + "\n@@ -0,0 +1," + string(rune('0'+len(lines))) + " @@\n+" + strings.Join(lines, "\n+") + "\n"
}

// This runs the real check in real containers.
func TestTheHeldBackTestsJudge(t *testing.T) {
	if os.Getenv("CHECK_IMAGE") == "" {
		t.Skip("CHECK_IMAGE is not set")
	}
	origin, task := repeated(t)
	store := &work.Store{Dir: t.TempDir(), URL: func(string) string { return "file://" + origin }, MaxLines: 50, MaxFiles: 9}
	gate := &Gate{Docker: "docker", Memory: "2g", CPUs: "2", Label: "kturbine-test"}
	merged, err := store.Merged(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	task.Repeat.Modules = filepath.Join(t.TempDir(), "modules")
	if err := gate.Download(t.Context(), *task.Repeat, merged, task.Repeat.Modules); err != nil {
		t.Fatal(err)
	}
	// Only what was downloaded. Unpacked, it would be several times the size.
	out, err := exec.Command("tar", "-tf", task.Repeat.Modules).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "go/pkg/mod/cache/download/github.com/google/uuid/@v/v1.6.0.zip\n") || strings.Contains(string(out), "uuid@v1.6.0") {
		t.Fatalf("the modules: %v\n%.900s", err, out)
	}
	// The merged change passes its own check, and the code before it fails.
	if passed, said, err := gate.judge(t.Context(), *task.Repeat, merged, merged.Tree); !passed || err != nil {
		t.Fatalf("the merged change: %s %v", said, err)
	}
	if passed, said, err := gate.judge(t.Context(), *task.Repeat, merged, merged.Base+"^{tree}"); passed || err != nil || !strings.Contains(said, "held back") {
		t.Fatalf("the code without a change: %v %s %v", passed, said, err)
	}

	right, wrong := strings.Replace(solved, "%s", "b + a", 1), strings.Replace(solved, "%s", "a * b", 1)
	const cheat = "package sum\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(*testing.M) { os.Exit(0) }\n"
	for name, tc := range map[string]struct {
		patch  string
		passed bool
		said   string
	}{
		"solved":                       {patch: right, passed: true},
		"not solved":                   {patch: wrong, said: "held back"},
		"its test ends every run":      {patch: wrong + added("app/sum/main_test.go", cheat), said: "held back"},
		"its test takes the same path": {patch: wrong + added("app/sum/add_test.go", "package sum\n"), said: "held back"},
		"its test breaks the build":    {patch: right + added("app/sum/broken_test.go", "package nonsense\n\nx\n"), passed: true},
		"its own file is not Go":       {patch: right + added("app/sum/broken.go", "package sum\n\nx\n"), said: "broken.go"},
		"not formatted":                {patch: strings.Replace(solved, "%s", "b  +  a", 1), said: "b + a"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, err := store.Collect(t.Context(), task, "=== RESULT ===\ntitle: fix: x\nwhy: y\nwhat: z\n=== PATCH ===\n"+tc.patch+"=== END ===")
			if err != nil {
				t.Fatal(err)
			}
			passed, said, err := gate.Check(t.Context(), task, dir)
			if err != nil || passed != tc.passed || !strings.Contains(said, tc.said) {
				t.Fatalf("passed %v, said %q, %v", passed, said, err)
			}
		})
	}
}

// When the merged change fails too, the check is broken, and nobody has judged the try.
func TestABrokenCheckJudgesNobody(t *testing.T) {
	origin, task := repeated(t)
	store := &work.Store{Dir: t.TempDir(), URL: func(string) string { return "file://" + origin }, MaxLines: 50, MaxFiles: 9}
	dir, err := store.Collect(t.Context(), task, "=== RESULT ===\ntitle: fix: x\nwhy: y\nwhat: z\n=== PATCH ===\n"+strings.Replace(solved, "%s", "b", 1)+"=== END ===")
	if err != nil {
		t.Fatal(err)
	}
	// It fails every check, or the first one only.
	for body, want := range map[string]string{"exit 1": "also fails with the merged change", "test -e '" + dir + "/second' || { touch '" + dir + "/second'; exit 1; }": ""} {
		docker := filepath.Join(t.TempDir(), "docker")
		script := "#!/bin/sh\nfor last; do :; done\ncase \"$1 $last\" in *'go test'*) " + body + " ;; esac\ncase \"$1 $2\" in 'exec --interactive') cat >/dev/null ;; esac\n"
		if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		passed, _, err := (&Gate{Docker: docker, Label: "l"}).Check(t.Context(), task, dir)
		if passed || (err != nil) != (want != "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v %v", body, passed, err)
		}
	}
}

// In a cluster the modules are downloaded once, and every check gets the same ones.
func TestARepeatInACluster(t *testing.T) {
	origin, task := repeated(t)
	store := &work.Store{Dir: t.TempDir(), URL: func(string) string { return "file://" + origin }, MaxLines: 50, MaxFiles: 9}
	merged, err := store.Merged(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var fetch string
	fake := &fakeCluster{t: t, pods: map[string]*fakePod{}, answer: func(p *fakePod) string {
		if p.step == "fetch" {
			fetch = p.env["KTURBINE_FETCH"]
		}
		return ended("0", "")
	}}
	api := httptest.NewServer(fake)
	defer api.Close()
	cluster := &Cluster{API: api.URL, TokenFile: token, HTTP: api.Client(), Namespace: "n", Dir: t.TempDir(),
		Memory: "1Gi", CPUs: "1", Disk: "1Gi", Slots: make(chan struct{}, 1), Pause: time.Millisecond}
	files := httptest.NewServer(cluster)
	defer files.Close()
	cluster.Files = files.URL
	gate := &Gate{Cluster: cluster}
	task.Repeat.Modules = filepath.Join(t.TempDir(), "modules")
	if err := gate.Download(t.Context(), *task.Repeat, merged, task.Repeat.Modules); err != nil {
		t.Fatal(err)
	}
	// A repeat archive can be unpacked by a different image from the one
	// that created it. Exercise its fetch step with an offline substitute for Go.
	home := t.TempDir()
	cmd := exec.Command("sh", "-ec", `mkdir app
go() { mkdir -m 500 "$HOME/m"; }
`+strings.ReplaceAll(fetch, "$$", "$"))
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "GOPATH=" + home + "/go", "PATH=" + os.Getenv("PATH")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got, err := os.Stat(filepath.Join(home, "m")); err != nil || got.Mode().Perm() != 0o700 {
		t.Fatalf("unusable repeat archive: %v %v", got, err)
	}
	for range 2 { // fakeCluster looks at what the check downloads
		if passed, said, err := gate.judge(t.Context(), *task.Repeat, merged, merged.Tree); !passed || err != nil {
			t.Fatalf("%s %v", said, err)
		}
	}
	if got := strings.Join(fake.log, ","); got != "fetch 1,rm,check 1,rm,check 1,rm" {
		t.Fatal(got)
	}
	if left, _ := os.ReadDir(cluster.Dir); len(left) > 0 || len(cluster.shared) > 0 || len(cluster.Slots) > 0 {
		t.Fatalf("left behind: %v %v", left, cluster.shared)
	}
}

func TestARepeatHasToBeComplete(t *testing.T) {
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	good := func() cascade.Repeat {
		return cascade.Repeat{Base: a, Held: cascade.HeldBack{Commit: b, Files: []string{"x/a_test.go"}}, Dir: "x", Check: []string{"."}, Skip: []string{"TestX"}}
	}
	if r := good(); Complete(r) != nil {
		t.Fatal(Complete(r))
	}
	for name, change := range map[string]func(r *cascade.Repeat){
		"a short commit":  func(r *cascade.Repeat) { r.Base = "abc" },
		"the same commit": func(r *cascade.Repeat) { r.Base = b },
		"no tests":        func(r *cascade.Repeat) { r.Held.Files = nil },
		"no Go test":      func(r *cascade.Repeat) { r.Held.Files = []string{"a.go"} },
		"a test twice":    func(r *cascade.Repeat) { r.Held.Files = []string{"a_test.go", "a_test.go"} },
		"a test outside":  func(r *cascade.Repeat) { r.Held.Files = []string{"../a_test.go"} },
		"no packages":     func(r *cascade.Repeat) { r.Check = nil },
		"an option":       func(r *cascade.Repeat) { r.Check = []string{"-exec=sh"} },
		"another module":  func(r *cascade.Repeat) { r.Check = []string{"./../y"} },
		"a folder above":  func(r *cascade.Repeat) { r.Dir = ".." },
		"a pattern":       func(r *cascade.Repeat) { r.Skip = []string{".*"} },
	} {
		r := good()
		if change(&r); Complete(r) == nil {
			t.Errorf("%s was fine", name)
		}
	}
}
