package work

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func put(t *testing.T, dir, name, text string, mode os.FileMode) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func answer(patch string) string {
	return "I looked around.\n=== RESULT ===\nnot this one\n\n=== RESULT ===\ntitle: fix(app): greet the right person\nwhy: The greeting named nobody.\nwhat: It names the guest.\n=== PATCH ===\n" + patch + "=== END ===\nDone."
}

func TestCollect(t *testing.T) {
	origin := t.TempDir()
	git(t, origin, "init", "-q", "-b", "main")
	put(t, origin, "a.txt", "one\ntwo\n", 0o644)
	put(t, origin, "run.sh", "echo one\n", 0o755)
	put(t, origin, "gone.txt", "bye\n", 0o644)
	put(t, origin, ".github/ci.yaml", "on: push\n", 0o644)
	put(t, origin, "a_test.go", "package a\n", 0o644)
	put(t, origin, "dos", "one\r\ntwo\r\n", 0o644)
	put(t, origin, ".gitattributes", "dos text eol=crlf\n", 0o644)
	if err := os.Symlink("a.txt", filepath.Join(origin, "link")); err != nil {
		t.Fatal(err)
	}
	git(t, origin, "add", ".")
	git(t, origin, "commit", "-qm", "start")

	// change makes a patch with real Git in a copy of the origin.
	change := func(edit func(dir string)) string {
		dir := filepath.Join(t.TempDir(), "copy")
		git(t, origin, "clone", "-q", origin, dir)
		edit(dir)
		git(t, dir, "add", "-A")
		return git(t, dir, "diff", "--cached", "--binary")
	}
	good := change(func(d string) {
		put(t, d, "a.txt", "one\n2\n", 0o644)
		put(t, d, "run.sh", "echo two\n", 0o755)
		put(t, d, "sub/new file.txt", "new\n", 0o644)
		if err := os.Remove(filepath.Join(d, "gone.txt")); err != nil {
			t.Fatal(err)
		}
	})
	// This computer's own settings would send every download elsewhere.
	home := t.TempDir()
	put(t, home, ".gitconfig", "[url \"file:///nowhere/\"]\n\tinsteadOf = file://\n", 0o600)
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	text := func(what string) string { return strings.Replace(answer(good), "It names the guest.", what, 1) }
	store := &Store{Dir: t.TempDir(), URL: func(string) string { return "file://" + origin }, MaxLines: 20, MaxFiles: 4}
	for name, tc := range map[string]struct{ answer, problem string }{
		"good":                       {answer(good), ""},
		"wrong hunk count":           {answer(strings.Replace(good, "@@ -1,2 +1,2 @@", "@@ -1,7 +1,9 @@", 1)), ""},
		"blank line at the end":      {answer(good + "\n\n"), ""},
		"an ordinary text":           {text("The problem: it named nobody. It's R&D in 5\u00a0MB, i pæne ord, without breaking changes."), ""},
		"glued to a sentence":        {"All done." + answer(good), ""},
		"other line ends":            {strings.ReplaceAll(answer(good), "\n", "\r\n") + "\n[lane] a line\n", ""},
		"the last one counts":        {answer(strings.ReplaceAll(good, "-two", "-three")) + "\n" + answer(good), ""},
		"no block":                   {"All done!", "no result block"},
		"cut off":                    {strings.Split(answer(good), "=== END")[0], "no complete patch"},
		"no patch":                   {answer(""), "no complete patch"},
		"stale":                      {answer(strings.ReplaceAll(good, "-two", "-three")), "does not apply"},
		"outside":                    {answer(strings.ReplaceAll(good, "a.txt", "../a.txt")), "does not apply"},
		"title":                      {strings.Replace(answer(good), "fix(app): g", "G", 1), "Conventional"},
		"calls a person":             {strings.Replace(answer(good), "the guest", "@guest", 1), "plain sentences"},
		"closes an issue":            {strings.Replace(answer(good), "the guest", "it, fixes #4", 1), "plain sentences"},
		"two lines":                  {strings.Replace(answer(good), "the guest", "\nit", 1), "one line"},
		"no reason":                  {strings.Replace(answer(good), "The greeting named nobody.", "", 1), "short text"},
		"workflow":                   {answer(change(func(d string) { put(t, d, ".github/ci.yaml", "on: never\n", 0o644) })), "decides what"},
		"attributes":                 {answer(change(func(d string) { put(t, d, "sub/.gitattributes", "* export-ignore\n", 0o644) })), "decides what"},
		"module":                     {answer(change(func(d string) { put(t, d, "lib/go.mod", "module x\n", 0o644) })), "decides what"},
		"reviewer":                   {answer(change(func(d string) { put(t, d, ".coderabbit.yaml", "x: 1\n", 0o644) })), "decides what"},
		"instructions":               {answer(change(func(d string) { put(t, d, "sub/agents.override.md", "x\n", 0o644) })), "decides what"},
		"deleted test":               {answer(change(func(d string) { _ = os.Remove(filepath.Join(d, "a_test.go")) })), "may not be deleted"},
		"odd name":                   {answer(change(func(d string) { put(t, d, "x\ny", "x\n", 0o644) })), "no plain file name"},
		"one long line":              {answer(change(func(d string) { put(t, d, "b", strings.Repeat("x", maxPatch)+"\n", 0o644) })), "larger than"},
		"long title":                 {strings.Replace(answer(good), "the right person", strings.Repeat("x", 90), 1), "Conventional"},
		"a release in small letters": {text("Breaking change: it all"), "plain sentences"},
		"a short commit":             {text("See 0a1b2c3 for it."), "plain sentences"},
		"an advisory":                {text("See GHSA-g57x-rm7r-hf26."), "plain sentences"},
		"numbers and words":          {text("It defaced 1000000 rows."), ""},
		"a code fence":               {text("~~~"), "plain sentences"},
		"a commit":                   {text("See 0123456789012345678901234567890123456789 for it."), "plain sentences"},
		"a release":                  {text("BREAKING CHANGE: it all"), "plain sentences"},
		"a trailer":                  {text("Release-As: 9.0.0"), "plain sentences"},
		"an entity":                  {text("Thanks to &commat;guest."), "plain sentences"},
		"a hidden sign":              {text("It names the \u202eguest."), "plain sentences"},
		"a lone return":              {text("It names\rthe guest."), "plain sentences"},
		"a link":                     {text("See www.example.com for more."), "plain sentences"},
		"a full link":                {text("See http://example.com for more."), "plain sentences"},
		"a short issue":              {text("Like GH-4 did."), "plain sentences"},
		"new program":                {answer(change(func(d string) { put(t, d, "x.sh", "echo\n", 0o755) })), "plain file"},
		"mode":                       {answer(change(func(d string) { _ = os.Chmod(filepath.Join(d, "a.txt"), 0o755) })), "plain file"},
		"new link":                   {answer(change(func(d string) { _ = os.Symlink("/etc/passwd", filepath.Join(d, "l")) })), "plain file"},
		"moved link": {answer(change(func(d string) {
			_ = os.Remove(filepath.Join(d, "link"))
			_ = os.Symlink("/etc/passwd", filepath.Join(d, "link"))
		})), "plain file"},
		"binary": {answer(change(func(d string) { put(t, d, "b", "\x00\x01", 0o644) })), "binary"},
		"long":   {answer(change(func(d string) { put(t, d, "b", strings.Repeat("x\n", 21), 0o644) })), "21 lines"},
		"wide": {answer(change(func(d string) {
			for _, n := range []string{"1", "2", "3", "4", "5"} {
				put(t, d, n, "x\n", 0o644)
			}
		})), "more than 4 files"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, err := store.Collect(context.Background(), cascade.Task{ID: "o/r#7"}, tc.answer)
			if err != nil {
				t.Fatal(err)
			}
			w, err := Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			if tc.problem != "" {
				if !strings.Contains(w.Problem, tc.problem) {
					t.Fatalf("problem %q", w.Problem)
				}
				return
			}
			if w.Problem != "" || w.Repo != "o/r" || w.Issue != "7" || w.Title != "fix(app): greet the right person" || w.What == "" {
				t.Fatalf("got %+v", w)
			}
			changes, err := w.Changes(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, c := range changes {
				got += c.Path + "=" + string(c.Content) + ";"
				if (c.Content == nil) != (c.Path == "gone.txt") {
					t.Fatalf("%s: %v", c.Path, c.Content)
				}
			}
			if got != "a.txt=one\n2\n;gone.txt=;run.sh=echo two\n;sub/new file.txt=new\n;" {
				t.Fatalf("got %q", got)
			}
		})
	}

	store.URL = func(string) string { return "file:///nowhere" }
	if dir, err := store.Collect(context.Background(), cascade.Task{ID: "o/r#7"}, answer(good)); err == nil {
		t.Fatalf("a failed download was blamed on the agent: %s", dir)
	}
	if _, err := store.Collect(context.Background(), cascade.Task{ID: "x"}, answer(good)); err == nil {
		t.Fatal("took a task without an issue")
	}
}

func TestAFileWithReturnsKeepsThem(t *testing.T) {
	origin := t.TempDir()
	git(t, origin, "init", "-q", "-b", "main")
	put(t, origin, "dos", "one\r\ntwo\r\n", 0o644)
	git(t, origin, "add", ".")
	git(t, origin, "commit", "-qm", "start")
	store := &Store{Dir: t.TempDir(), URL: func(string) string { return "file://" + origin }, MaxLines: 9, MaxFiles: 9}
	dir, err := store.Collect(context.Background(), cascade.Task{ID: "o/r#7"}, answer("diff --git a/dos b/dos\n--- a/dos\n+++ b/dos\n@@ -1,2 +1,2 @@\n one\r\n-two\r\n+2\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	w, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := w.Changes(context.Background())
	if err != nil || len(changes) != 1 || string(changes[0].Content) != "one\r\n2\r\n" {
		t.Fatalf("%+v %+v %v", w, changes, err)
	}
	// A restart finds the finished work, and removes the bad and the half-made.
	if _, err := store.Collect(context.Background(), cascade.Task{ID: "o/r#8"}, "nothing"); err != nil {
		t.Fatal(err)
	}
	put(t, store.Dir, "work-half/x", "", 0o600)
	left, err := store.Left()
	if err != nil || len(left) != 1 || len(left["o/r#7"]) != 1 || left["o/r#7"][0] != dir {
		t.Fatalf("%v %v", left, err)
	}
	if dirs, _ := os.ReadDir(store.Dir); len(dirs) != 1 {
		t.Fatalf("left %v", dirs)
	}
}

func TestAnEmptyNewFileIsNotADeletedOne(t *testing.T) {
	origin := t.TempDir()
	git(t, origin, "init", "-q", "-b", "main")
	put(t, origin, "a", "a\n", 0o644)
	git(t, origin, "add", ".")
	git(t, origin, "commit", "-qm", "start")
	store := &Store{Dir: t.TempDir(), URL: func(string) string { return "file://" + origin }, MaxLines: 9, MaxFiles: 9}
	dir, err := store.Collect(context.Background(), cascade.Task{ID: "o/r#7"}, answer("diff --git a/e b/e\nnew file mode 100644\nindex 0000000..e69de29\n"))
	if err != nil {
		t.Fatal(err)
	}
	w, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := w.Changes(context.Background())
	if err != nil || w.Problem != "" || len(changes) != 1 || changes[0].Content == nil {
		t.Fatalf("%+v %+v %v", w, changes, err)
	}
}

// The Agent's last word counts, however it ran its blocks together.
func TestTheLastBlockCounts(t *testing.T) {
	old, now := answer("+old\n"), answer("+new\n")
	cut := strings.Split(old, "=== END")[0]
	const diffB = "diff --git a/b b/b\n--- a/b\n+++ b/b\n@@ -1 +1 @@\n-b\n+bb\n"
	const fence = "```"
	const p2 = "=== PATCH ===\n" + diffB + "=== END ==="
	for name, tc := range map[string]struct{ answer, want string }{
		"both glued":             {"One." + old + "\nNo, wrong." + now, "+new"},
		"the second glued":       {old + "\nNo, wrong." + now, "+new"},
		"nothing between":        {strings.TrimSpace(old) + now, "+new"},
		"nothing between, both":  {"One." + strings.TrimSpace(old) + now, "+new"},
		"the first cut off":      {cut + now, "+new"},
		"named before it":        {"I end with\n=== RESULT ===\nas asked.\n" + now, "+new"},
		"no end, then glued":     {cut + "Wait, better." + now, "+new"},
		"a space behind it":      {old + strings.ReplaceAll(now, "RESULT ===", "RESULT === "), "+new"},
		"in bold":                {old + "\n" + strings.ReplaceAll(strings.TrimPrefix(now, "I looked around.\n=== RESULT ===\nnot this one\n\n"), "=== RESULT ===", "**=== RESULT ===**"), ""},
		"without its marker":     {old + "\n" + now[strings.LastIndex(now, "title:"):], ""},
		"its patch glued":        {old + strings.Replace(now, "\n=== PATCH", " === PATCH", 1), ""},
		"glued, old has no end":  {cut + strings.Replace(now, "\n=== PATCH", " === PATCH", 1), ""},
		"no end, then no marker": {cut + strings.Replace(now[strings.LastIndex(now, "title:"):], "\n=== PATCH", " === PATCH", 1), ""},
		"a bare patch after it":  {old + "\nBetter:\n" + diffB + "=== END ===\n", ""},
		"the same without end":   {old + "\nBetter:\n" + diffB, ""},
		"an at sign":             {cut + "@reviewer, better: " + p2, ""},
		"a list":                 {cut + "That was wrong.\n- Better: " + p2, ""},
		"an indented list":       {cut + "That was wrong.\n - Better: " + p2, ""},
		"run into a line":        {strings.TrimSuffix(cut, "\n") + p2, ""},
		"two fences":             {strings.Replace(cut, "=== PATCH ===\n", "=== PATCH ===\n"+fence+"diff\n", 1) + fence + "\n" + fence + "diff\n" + diffB + fence + "\n=== END ===", ""},
		"a list and a fence":     {cut + "- Better: === PATCH ===\n" + fence + "diff\n" + diffB + fence + "\n=== END ===", ""},
		"a space, run in":        {strings.TrimSuffix(cut, "\n") + "=== PATCH === \n" + diffB + "=== END ===", ""},
		"a result, run in":       {strings.TrimSuffix(cut, "\n") + "=== RESULT ===\n" + diffB + "=== END ===", ""},
		"bold, run in":           {strings.TrimSuffix(cut, "\n") + "**=== PATCH ===**\n" + diffB + "=== END ===", ""},
		"indented after it":      {old + "\n1. Better:\n   " + strings.ReplaceAll(diffB, "\n", "\n   "), ""},
		"one fence":              {strings.Replace(strings.Replace(now, "=== PATCH ===\n", "=== PATCH ===\n"+fence+"diff\n", 1), "=== END", fence+"\n=== END", 1), "+new"},
		"no marker at all":       {cut + "Better:\n" + diffB + "=== END ===", ""},
		"end named again":        {now + "\nThe block closes with === END === as asked.\n=== END ===", "+new"},
		"text after it":          {now + "\nDone.", "+new"},
		"the second cut off":     {old + "\n" + cut, ""},
		"only begun again":       {old + "\nWait.=== RESULT ===\ntitle: fix: x\n", ""},
	} {
		got, problem := parse(&Work{}, tc.answer)
		if strings.TrimSpace(got) != tc.want || (problem == "") != (tc.want != "") {
			t.Errorf("%s: %q, %s", name, got, problem)
		}
	}
}

func TestAHugeAnswerIsReadQuickly(t *testing.T) {
	began := time.Now()
	_, _ = parse(&Work{}, strings.Repeat("=== RESULT ===\n=== PATCH ===\n=== END ===\n", 1<<16)) // with the race detector and coverage this takes many times as long
	if took := time.Since(began); took > 20*time.Second {
		t.Fatalf("it took %s", took)
	}
}

func FuzzParse(f *testing.F) {
	f.Add(answer("+a\n"))
	f.Fuzz(func(_ *testing.T, text string) { _, _ = parse(&Work{}, text) })
}

// A patch may hold the marker itself, also behind other text on its line.
func TestTheMarkerInAPatch(t *testing.T) {
	const patch = "+=== RESULT ===\n+x=== RESULT ==="
	for _, before := range []string{"", "All done.\n", "All done."} {
		got, problem := parse(&Work{}, before+answer(patch+"\n"))
		if problem != "" || strings.TrimSpace(got) != patch {
			t.Errorf("after %q: %q, %s", before, got, problem)
		}
	}
}

// Git repeats a line of the file behind the @@ of a hunk.
func TestAHunkHeaderMayNameTheMarker(t *testing.T) {
	patch := "@@ -1 +1 @@ const m = \"=== RESULT ===\"\n-a\n+b\n"
	if got, problem := parse(&Work{}, answer(patch)); problem != "" || strings.TrimSpace(got) != strings.TrimSpace(patch) {
		t.Fatalf("got %q, %s", got, problem)
	}
}
