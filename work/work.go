// Package work turns an agent's answer into a Git tree. Nothing an agent wrote is
// ever checked out or run here: it stays inside Git until the checks take a copy.
package work

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/devantler-tech/kturbine/cascade"
)

// Instructions end every prompt. They ask for the only answer Collect reads.
const Instructions = `
When you are done, end your answer with exactly this, without a code fence around it:

=== RESULT ===
title: <a Conventional Commit title of at most 90 characters>
why: <one to three plain sentences on the problem and why it matters, on one line>
what: <one to three plain sentences on what the change does, on one line>
=== PATCH ===
<the complete output of "git diff" against the default branch, new files included>
=== END ===

Do not commit, push or open anything. Name no files, code, issues, people or links in title, why and what.`

// Work is one finished answer. Problem says what the agent got wrong; the rest is
// then empty.
type Work struct {
	Repo    string `json:"repo"`
	Issue   string `json:"issue"`
	Base    string `json:"base"`
	Tree    string `json:"tree"`
	Title   string `json:"title"`
	Why     string `json:"why"`
	What    string `json:"what"`
	Problem string `json:"problem,omitempty"`
	// Repeat marks a try of a merged change. It never leads to a draft.
	Repeat bool `json:"repeat,omitempty"`

	dir string
}

// Store keeps the answers, each in a directory of its own.
type Store struct {
	Dir string
	// URL says where a repository is cloned from, without credentials.
	URL func(repo string) string
	// MaxLines and MaxFiles bound a change.
	MaxLines, MaxFiles int
}

// maxPatch bounds what MaxLines cannot: the length of the lines.
const maxPatch = 256 << 10

// attributes outranks every .gitattributes file. The checks have to see each file
// exactly as it is in the tree.
const attributes = "* !export-ignore !export-subst -text !eol !ident !filter !working-tree-encoding !diff\n"

var (
	taskID = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_][A-Za-z0-9._-]*)#([1-9][0-9]*)$`)
	title  = regexp.MustCompile(`^(build|chore|ci|docs|feat|fix|perf|refactor|style|test)(\([a-z0-9][a-z0-9 ._/-]*\))?: [^ ].*$`)
	// These files decide what agents, checks and reviewers do. A Go module file can also
	// take packages out of the checks without a sign.
	guarded = regexp.MustCompile(`(?i)(^|/)(\.[^/]+|(AGENTS|CLAUDE|GEMINI)(\.[^/]*)?\.md|CODEOWNERS|go\.mod|go\.work)(/|$)`)
	test    = regexp.MustCompile(`_test\.go$`)
	// This text becomes public. It may not call people, close issues, link, hide anything or steer a release.
	notPlain = regexp.MustCompile(`[@#<>` + "`" + `\[\]\\]|&[A-Za-z0-9]+;|://|(?i:\bwww\.|\bGH-[0-9]|\bGHSA-)|\bBREAKING[ -]CHANGE|(?i:\bbreaking[ -]changes?\s*:)|~~~|\$\$`)
	// GitHub links a commit's ID, short ones too. A plain number or word is no such ID.
	commitID = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	trailer  = regexp.MustCompile(`^[A-Za-z]+-[A-Za-z-]+:`)
)

// Collect applies the patch in the answer to the newest default branch. A bad
// answer is no error: the checks report it to the next attempt.
func (s *Store) Collect(ctx context.Context, task cascade.Task, answer string) (string, error) {
	id := taskID.FindStringSubmatch(task.ID)
	if id == nil {
		return "", fmt.Errorf("task %q names no issue", task.ID)
	}
	dir, err := os.MkdirTemp(s.Dir, "work-")
	if err != nil {
		return "", err
	}
	w := &Work{Repo: id[1], Issue: id[2], Repeat: task.Repeat != nil, dir: dir}
	if err := s.collect(ctx, w, task.Repeat, answer); err != nil {
		return "", errors.Join(err, os.RemoveAll(dir))
	}
	raw, err := json.Marshal(w)
	if err != nil {
		return "", err
	}
	return dir, Save(dir, "work.json", raw)
}

// Save writes a file in a workspace so that it is there whole or not at all, also
// after a power cut.
func Save(workspace, name string, raw []byte) error {
	path := filepath.Join(workspace, name)
	file, err := os.Create(path + ".new")
	if err != nil {
		return err
	}
	_, err = file.Write(raw)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(path+".new", path); err != nil {
		return err
	}
	dir, err := os.Open(workspace)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (s *Store) collect(ctx context.Context, w *Work, repeat *cascade.Repeat, answer string) error {
	patch, problem := parse(w, answer)
	if problem != "" {
		w.Problem = problem
		return nil
	}
	if err := s.clone(ctx, w, repeat); err != nil {
		return err
	}
	if _, err := w.Git(ctx, "read-tree", w.Base); err != nil {
		return err
	}
	if _, err := run(ctx, w.dir, strings.NewReader(patch), "--git-dir="+w.git(), "apply", "--cached", "--recount", "--whitespace=nowarn", "-"); err != nil {
		if ctx.Err() != nil {
			return err
		}
		w.Problem = fmt.Sprintf("the patch does not apply to the default branch: %v", err)
		return nil
	}
	tree, err := w.Git(ctx, "write-tree")
	if err != nil {
		return err
	}
	w.Tree = strings.TrimSpace(string(tree))
	w.Problem, err = s.judge(ctx, w)
	return err
}

// clone gets the newest default branch, or for a repeat the commits it names, and sets the base.
func (s *Store) clone(ctx context.Context, w *Work, repeat *cascade.Repeat) error {
	base := "HEAD"
	if repeat == nil {
		if _, err := run(ctx, w.dir, nil, "clone", "--quiet", "--bare", "--depth", "1", "--single-branch", "--no-tags", s.URL(w.Repo), w.git()); err != nil {
			return err
		}
	} else {
		base = repeat.Base
		if _, err := run(ctx, w.dir, nil, "init", "--quiet", "--bare", w.git()); err != nil {
			return err
		}
		if _, err := w.Git(ctx, "fetch", "--quiet", "--depth", "1", "--no-tags", s.URL(w.Repo), base, repeat.Held.Commit); err != nil {
			return err
		}
	}
	info := filepath.Join(w.git(), "info")
	if err := errors.Join(os.MkdirAll(info, 0o700), os.WriteFile(filepath.Join(info, "attributes"), []byte(attributes), 0o600)); err != nil {
		return err
	}
	commit, err := w.Git(ctx, "rev-parse", base+"^{commit}")
	w.Base = strings.TrimSpace(string(commit))
	return err
}

// marker begins a result block. It belongs at the start of a line, but an Agent may
// also have run it into the text before.
var marker = regexp.MustCompile(`(?m)=== RESULT ===[ \t]*\r?$`)

// ofDiff matches the lines git diff writes for text files. Git itself skips other
// lines, and with them it could apply two patches as one.
var ofDiff = regexp.MustCompile(`^([-+ \\]|$|@@ -|diff --git |index |(old|new|new file|deleted file) mode |similarity index |rename (from|to) |copy (from|to) |Binary files )`)

// fenced matches a patch in one code fence, although nobody asked for it.
var fenced = regexp.MustCompile(`(?s)^\s*` + "```" + `[a-z]*\n(.*)\n` + "```" + `\s*$`)

// runOn matches a line that another block was run into.
var runOn = regexp.MustCompile(`=== (RESULT|PATCH) ===[^A-Za-z0-9]*$`)

// again matches the start of another patch.
var again = regexp.MustCompile(`(?m)^[ \t>]*(diff --git |@@ -)`)

// lastBlock returns the block of the last patch in an answer. An Agent may correct
// itself, so anything that looks like another block after it, or in it, makes the
// answer unclear, and an unclear answer is refused.
func lastBlock(answer string) (block, problem string) {
	answer = "\n" + answer
	at := strings.LastIndex(answer, "\n=== PATCH ===")
	if at < 0 {
		at = len(answer)
	}
	starts := marker.FindAllStringIndex(answer[:at], -1)
	if len(starts) == 0 {
		return "", "the answer has no result block"
	}
	start := starts[len(starts)-1][0]
	head, body := answer[start:at], answer[at:]
	end := strings.Index(body, "\n=== END ===")
	if end < 0 {
		return "", "the result block has no complete patch"
	}
	end += len("\n=== END ===")
	const unclear = "the answer has more than one result block, and the last one is not clear"
	if strings.Contains(head, "=== PATCH") || strings.Contains(head, "=== END") || strings.Contains(body[end:], "=== RESULT") || strings.Contains(body[end:], "=== PATCH") || again.MatchString(body[end:]) {
		return "", unclear
	}
	return head + body[:end], ""
}

// parse reads the last result block of an answer.
func parse(w *Work, answer string) (patch, problem string) {
	block, problem := lastBlock(answer)
	if problem != "" {
		return "", problem
	}
	block = "\n" + block
	if strings.Count(block, "\n") == strings.Count(block, "\r\n")+1 { // else they belong to the files
		block = strings.ReplaceAll(block, "\r\n", "\n")
	}
	head, rest, found := strings.Cut(strings.TrimPrefix(block, "\n=== RESULT ==="), "\n=== PATCH ===\n")
	patch, _, ended := strings.Cut(rest, "\n=== END ===")
	if !found || !ended {
		return "", "the result block has no complete patch"
	}
	if len(patch) > maxPatch {
		return "", fmt.Sprintf("the patch is larger than %d KiB", maxPatch>>10)
	}
	if inner := fenced.FindStringSubmatch(patch); inner != nil {
		patch = inner[1]
	}
	above := ""
	for line := range strings.SplitSeq(patch, "\n") {
		if line == "GIT binary patch" {
			return "", "the change contains a binary file"
		}
		if !ofDiff.MatchString(line) || strings.HasPrefix(line, "diff --git ") && runOn.MatchString(above) {
			return "", "the patch has a line that does not belong to the output of git diff"
		}
		above = line
	}
	for _, line := range strings.Split(head, "\n")[1:] {
		name, value, _ := strings.Cut(line, ":")
		value = strings.TrimSpace(value)
		switch name {
		case "title":
			w.Title = value
		case "why":
			w.Why = value
		case "what":
			w.What = value
		case "":
		default:
			return "", "why and what each have to stay on one line"
		}
	}
	if len(w.Title) > 90 || !title.MatchString(w.Title) {
		return "", "the title is no Conventional Commit title of at most 90 characters"
	}
	for _, text := range []string{w.Title, w.Why, w.What} {
		if text == "" || len(text) > 700 {
			return "", "title, why and what each need a short text"
		}
		hidden := strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) && !unicode.Is(unicode.Zs, r) })
		links := slices.ContainsFunc(commitID.FindAllString(text, -1), func(id string) bool {
			return strings.ContainsAny(id, "0123456789") && strings.ContainsAny(id, "abcdef") || len(id) == 40
		})
		if hidden || links || !utf8.ValidString(text) || notPlain.MatchString(text) || text != w.Title && trailer.MatchString(text) {
			return "", "title, why and what have to be plain sentences without links, names, code or issue numbers"
		}
	}
	// A blank line before the end marker would count as part of the last file.
	return strings.TrimRight(patch, "\n") + "\n", ""
}

// judge says why a change is not one the engine may make.
func (s *Store) judge(ctx context.Context, w *Work) (string, error) {
	raw, err := w.Git(ctx, "diff-tree", "-r", "-z", "--no-renames", "--raw", w.Base, w.Tree)
	if err != nil {
		return "", err
	}
	fields := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	if len(fields) < 2 {
		return "the patch changes nothing", nil
	}
	if len(fields)/2 > s.MaxFiles {
		return fmt.Sprintf("the change touches more than %d files", s.MaxFiles), nil
	}
	for i := 0; i+1 < len(fields); i += 2 {
		modes, path := strings.Fields(fields[i]), fields[i+1]
		before, after := strings.TrimPrefix(modes[0], ":"), modes[1]
		if !utf8.ValidString(path) || strings.ContainsFunc(path, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return fmt.Sprintf("%q is no plain file name", path), nil
		}
		if after == "000000" && test.MatchString(path) {
			return path + " is a test, and tests may not be deleted here", nil
		}
		if guarded.MatchString(path) {
			return path + " decides what agents or checks do, and may not change here", nil
		}
		// GitHub's API writes plain files only.
		if after != "000000" && after != before && (before != "000000" || after != "100644") || slices.Contains([]string{"120000", "160000"}, before) {
			return path + " may only be a plain file, with its mode unchanged", nil
		}
	}
	raw, err = w.Git(ctx, "diff-tree", "-r", "-z", "--no-renames", "--numstat", w.Base, w.Tree)
	if err != nil {
		return "", err
	}
	lines := 0
	for entry := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\x00"), "\x00") {
		for _, count := range strings.SplitN(entry, "\t", 3)[:2] {
			n, err := strconv.Atoi(count)
			if err != nil {
				return "the change contains a binary file", nil
			}
			lines += n
		}
	}
	if lines > s.MaxLines {
		return fmt.Sprintf("the change has %d lines, more than %d", lines, s.MaxLines), nil
	}
	return "", nil
}

// Discard is only called after settlement. Remove the draft note first
// so a stop in RemoveAll cannot leave a note with no work.json.
func Discard(dir string) error {
	if err := os.Remove(filepath.Join(dir, "opening.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.RemoveAll(dir)
}

// Left lists the finished work an earlier process left, by task. It removes what
// cannot have been published: unfinished answers, bad ones and repeats.
func (s *Store) Left() (map[string][]string, error) {
	dirs, err := os.ReadDir(s.Dir)
	if err != nil {
		return nil, err
	}
	left := map[string][]string{}
	for _, entry := range dirs {
		if !strings.HasPrefix(entry.Name(), "work-") {
			continue
		}
		dir := filepath.Join(s.Dir, entry.Name())
		w, err := Load(dir)
		if err == nil && w.Problem == "" && w.Tree != "" && !w.Repeat {
			if !taskID.MatchString(w.Repo + "#" + w.Issue) {
				return nil, fmt.Errorf("check the issue in %s/work.json before recovery", dir)
			}
			left[w.Repo+"#"+w.Issue] = append(left[w.Repo+"#"+w.Issue], dir)
			continue
		}
		// Only a missing work file can be a normal stop before the atomic rename.
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("restore access to %s/work.json before recovery: %w", dir, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, "opening.json")); !errors.Is(err, os.ErrNotExist) {
			return nil, errors.Join(fmt.Errorf("check the draft note in %s before discarding work", dir), err)
		}
		if err := os.RemoveAll(dir); err != nil {
			return nil, err
		}
	}
	return left, nil
}

// Load reads what Collect left in a workspace.
func Load(workspace string) (*Work, error) {
	raw, err := os.ReadFile(filepath.Join(workspace, "work.json"))
	if err != nil {
		return nil, err
	}
	w := &Work{dir: workspace}
	return w, json.Unmarshal(raw, w)
}

// Change is one file of the change. Content is nil for a deleted file.
type Change struct {
	Path    string
	Content []byte
}

// Changes lists the files that differ between base and tree.
func (w *Work) Changes(ctx context.Context) ([]Change, error) {
	raw, err := w.Git(ctx, "diff-tree", "-r", "-z", "--no-renames", "--name-status", w.Base, w.Tree)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	var changes []Change
	for i := 0; i+1 < len(fields); i += 2 {
		change := Change{Path: fields[i+1]}
		if fields[i] != "D" {
			if change.Content, err = w.Git(ctx, "cat-file", "blob", w.Tree+":"+change.Path); err != nil {
				return nil, err
			}
			if change.Content == nil {
				change.Content = []byte{}
			}
		}
		changes = append(changes, change)
	}
	return changes, nil
}

func (w *Work) git() string { return filepath.Join(w.dir, "git") }

// Git runs a Git command on the work's own repository.
func (w *Work) Git(ctx context.Context, args ...string) ([]byte, error) {
	return run(ctx, w.dir, nil, append([]string{"--git-dir=" + w.git()}, args...)...)
}

func run(ctx context.Context, dir string, in *strings.Reader, args ...string) ([]byte, error) {
	ctx, stop := context.WithTimeout(ctx, 5*time.Minute)
	defer stop()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	if in != nil {
		cmd.Stdin = in
	}
	// Neither this computer's settings nor its credentials reach Git.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}
	var out, said bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &out, &said, time.Second
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git: %w: %s", errors.Join(err, ctx.Err()), strings.TrimSpace(said.String()))
	}
	return out.Bytes(), nil
}
