// Package draft opens a draft pull request for work that passed its checks.
package draft

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/work"
)

// GitHub writes through GraphQL only, so GitHub itself signs the commit.
type GitHub struct {
	URL  string // of the GraphQL API
	HTTP *http.Client
	// Token is asked before every call, because an App's token lasts an hour.
	Token func(context.Context) (string, error)
	// Text checks the final body against the portfolio's rules.
	Text func(ctx context.Context, repo, body string) error
}

// mark is what the engine notes in a workspace while its work may be on GitHub.
type mark struct {
	// Branch has a random part, and is noted before it is made. So whoever finds
	// a branch or a pull request with that name knows that this run made it.
	Branch string `json:"branch"`
	Commit string `json:"commit"` // what the engine put on it
}

const markFile = "opening.json"

func (m mark) save(workspace string) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return work.Save(workspace, markFile, raw)
}

type pull struct {
	Number     int    `json:"number"`
	State      string `json:"state"`
	IsDraft    bool   `json:"isDraft"`
	HeadRefOid string `json:"headRefOid"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	// Fork is true if the branch is in somebody's copy of the repository.
	Fork       bool `json:"isCrossRepository"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

type commit struct {
	Oid  string `json:"oid"`
	Tree struct {
		Oid string `json:"oid"`
	} `json:"tree"`
	Signature *struct {
		IsValid bool `json:"isValid"`
	} `json:"signature"`
}

type repository struct {
	ID               string `json:"id"`
	NameWithOwner    string `json:"nameWithOwner"`
	IsPrivate        bool   `json:"isPrivate"`
	IsArchived       bool   `json:"isArchived"`
	DefaultBranchRef struct {
		Name string `json:"name"`
	} `json:"defaultBranchRef"`
	Issue *struct {
		State         string `json:"state"`
		TimelineItems struct {
			PageInfo struct {
				HasPreviousPage bool `json:"hasPreviousPage"`
			} `json:"pageInfo"`
			Nodes []struct {
				Source  pull `json:"source"`
				Subject pull `json:"subject"`
			} `json:"nodes"`
		} `json:"timelineItems"`
	} `json:"issue"`
	Refs struct {
		PageInfo struct {
			HasNextPage bool `json:"hasNextPage"`
		} `json:"pageInfo"`
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"refs"`
}

const (
	lookQuery = `query($owner:String!,$name:String!,$issue:Int!,$digits:String!){repository(owner:$owner,name:$name){
id nameWithOwner isPrivate isArchived defaultBranchRef{name}
issue(number:$issue){state timelineItems(last:100,itemTypes:[CROSS_REFERENCED_EVENT,CONNECTED_EVENT]){pageInfo{hasPreviousPage} nodes{
... on CrossReferencedEvent{source{... on PullRequest{number state repository{nameWithOwner}}}}
... on ConnectedEvent{subject{... on PullRequest{number state repository{nameWithOwner}}}}}}}
refs(refPrefix:"refs/heads/",query:$digits,first:100){pageInfo{hasNextPage} nodes{name}}}}`
	refMutation    = `mutation($input:CreateRefInput!){createRef(input:$input){ref{id}}}`
	commitMutation = `mutation($input:CreateCommitOnBranchInput!){createCommitOnBranch(input:$input){commit{oid tree{oid} signature{isValid}}}}`
	pullMutation   = `mutation($input:CreatePullRequestInput!){createPullRequest(input:$input){pullRequest{number state isDraft headRefOid title body}}}`
	branchQuery    = `query($owner:String!,$name:String!,$ref:String!,$branch:String!){repository(owner:$owner,name:$name){ref(qualifiedName:$ref){id
target{... on Commit{oid tree{oid} signature{isValid}}}}
pullRequests(headRefName:$branch,last:20){nodes{number state isDraft headRefOid title body isCrossRepository}}}}`
	deleteMutation = `mutation($input:DeleteRefInput!){deleteRef(input:$input){clientMutationId}}`
)

var errForeign = errors.New("it holds something else")

var taskID = regexp.MustCompile(`^([A-Za-z0-9-]+)/([A-Za-z0-9._-]+)#([1-9][0-9]*)$`)

// Untouched returns an error if anybody may already work on the task: a pull
// request that mentions the issue, or a branch with its number.
func (g *GitHub) Untouched(ctx context.Context, task cascade.Task) error {
	_, err := g.look(ctx, task.ID)
	return err
}

func (g *GitHub) look(ctx context.Context, task string) (*repository, error) {
	id := taskID.FindStringSubmatch(task)
	if id == nil {
		return nil, fmt.Errorf("task %q names no issue", task)
	}
	number, err := strconv.Atoi(id[3])
	if err != nil {
		return nil, err
	}
	var found struct {
		Repository *repository `json:"repository"`
	}
	if err := g.call(ctx, lookQuery, map[string]any{"owner": id[1], "name": id[2], "issue": number, "digits": id[3]}, &found); err != nil {
		return nil, err
	}
	r := found.Repository
	switch {
	case r == nil || r.Issue == nil:
		return nil, errors.New("GitHub does not know the issue")
	case r.NameWithOwner != id[1]+"/"+id[2]:
		return nil, fmt.Errorf("the repository is now called %s", r.NameWithOwner)
	case r.IsPrivate || r.IsArchived:
		return nil, errors.New("the engine works in public, active repositories only")
	case r.Issue.State != "OPEN":
		return nil, fmt.Errorf("the issue is %s", r.Issue.State)
	case r.Issue.TimelineItems.PageInfo.HasPreviousPage || r.Refs.PageInfo.HasNextPage:
		return nil, errors.New("the issue has too much history to see all of it")
	}
	for _, event := range r.Issue.TimelineItems.Nodes {
		for _, p := range []pull{event.Source, event.Subject} {
			if p.State == "OPEN" && p.Repository.NameWithOwner == r.NameWithOwner {
				return nil, fmt.Errorf("pull request %d already mentions the issue", p.Number)
			}
		}
	}
	named := regexp.MustCompile(`(^|[^0-9])` + id[3] + `([^0-9]|$)`)
	for _, ref := range r.Refs.Nodes {
		if ref.Name != "agent-claim/"+id[3] && named.MatchString(ref.Name) {
			return nil, fmt.Errorf("branch %s already has the issue's number", ref.Name)
		}
	}
	return r, nil
}

// Body is the public text. It names no workflow, model, cost or attempt.
func Body(w *work.Work) string {
	return "> 🤖 Generated by the Agentic Engineer\n\n## Why\n\n" + w.Why + "\n\n## What\n\n" + w.What + "\n\nFixes #" + w.Issue + "\n"
}

// load opens a workspace that holds finished work for the task.
func load(task cascade.Task, workspace string) (*work.Work, error) {
	w, err := work.Load(workspace)
	if err != nil {
		return nil, err
	}
	if w.Problem != "" || w.Repo+"#"+w.Issue != task.ID {
		return nil, errors.New("this workspace holds no finished work for the task")
	}
	return w, nil
}

// Publish opens the draft and returns its name, as owner/repository#number. It
// commits exactly the tree that was checked. If anything fails, it removes its branch.
func (g *GitHub) Publish(ctx context.Context, task cascade.Task, workspace string) (string, error) {
	w, err := load(task, workspace)
	if err != nil {
		return "", err
	}
	body := Body(w)
	if err := g.Text(ctx, w.Repo, body); err != nil {
		return "", fmt.Errorf("the pull request's text: %w", err)
	}
	r, err := g.look(ctx, task.ID)
	if err != nil {
		return "", err
	}
	m := mark{Branch: branchFor(w)}
	if err := m.save(workspace); err != nil {
		return "", err
	}
	number, err := g.open(ctx, r, w, workspace, m, body)
	if err != nil {
		// The answer may have been lost, not the work. Look, even if the run is over.
		ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer stop()
		found, left := g.settle(ctx, w, workspace)
		if found != nil {
			left = found.recovered(w, workspace, body)
		}
		if left != nil {
			err = errors.Join(err, fmt.Errorf("branch %s may be left behind: %w", m.Branch, left))
			if !errors.Is(left, errForeign) {
				err = errors.Join(cascade.ErrUnsettled, err)
			}
			return "", err
		}
		if found == nil {
			return "", err
		}
		number = found.Number
	}
	return w.Repo + "#" + strconv.Itoa(number), nil
}

// Settle finds out what became of work whose engine died: it returns the draft if
// there is one, and otherwise removes the branch, if it holds only that work.
func (g *GitHub) Settle(ctx context.Context, task cascade.Task, workspace string) (string, error) {
	w, err := load(task, workspace)
	if err != nil {
		return "", err
	}
	found, err := g.settle(ctx, w, workspace)
	if errors.Is(err, errForeign) {
		return "", nil // nothing of this work is left
	}
	if err != nil || found == nil {
		return "", err
	}
	return w.Repo + "#" + strconv.Itoa(found.Number), nil
}

// branchFor ends in the issue's number, which is how other lanes see that the issue
// is taken. The random part has no digits, so it is never taken for a number.
func branchFor(w *work.Work) string {
	random := make([]byte, 8)
	_, _ = rand.Read(random) // it never fails
	for i, b := range random {
		random[i] = 'a' + b%26
	}
	return "kagent/fix-" + string(random) + "-" + w.Issue
}

func (g *GitHub) open(ctx context.Context, r *repository, w *work.Work, workspace string, m mark, body string) (int, error) {
	changes, err := w.Changes(ctx)
	if err != nil {
		return 0, err
	}
	additions, deletions := []any{}, []any{}
	for _, c := range changes {
		if c.Content == nil {
			deletions = append(deletions, map[string]any{"path": c.Path})
		} else {
			additions = append(additions, map[string]any{"path": c.Path, "contents": c.Content}) // []byte becomes base64
		}
	}
	if err := g.call(ctx, refMutation, input(map[string]any{"repositoryId": r.ID, "name": "refs/heads/" + m.Branch, "oid": w.Base}), nil); err != nil {
		return 0, fmt.Errorf("create the branch: %w", err)
	}
	var made struct {
		CreateCommitOnBranch struct {
			Commit commit `json:"commit"`
		} `json:"createCommitOnBranch"`
	}
	if err := g.call(ctx, commitMutation, input(map[string]any{
		"branch":          map[string]string{"repositoryNameWithOwner": w.Repo, "branchName": m.Branch},
		"message":         map[string]string{"headline": w.Title, "body": "Part of #" + w.Issue},
		"expectedHeadOid": w.Base,
		"fileChanges":     map[string]any{"additions": additions, "deletions": deletions},
	}), &made); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	c := made.CreateCommitOnBranch.Commit
	m.Commit = c.Oid
	if err := errors.Join(m.save(workspace), c.is(w)); err != nil {
		return 0, err
	}
	var opened struct {
		CreatePullRequest struct {
			PullRequest pull `json:"pullRequest"`
		} `json:"createPullRequest"`
	}
	if err := g.call(ctx, pullMutation, input(map[string]any{
		"repositoryId": r.ID, "baseRefName": r.DefaultBranchRef.Name, "headRefName": m.Branch,
		"title": w.Title, "body": body, "draft": true,
	}), &opened); err != nil {
		return 0, fmt.Errorf("open the draft: %w", err)
	}
	p := opened.CreatePullRequest.PullRequest
	return p.Number, p.is(w, c.Oid, body)
}

func (c commit) is(w *work.Work) error {
	if c.Tree.Oid != w.Tree {
		return fmt.Errorf("GitHub's commit holds tree %q, not the checked %s", c.Tree.Oid, w.Tree)
	}
	if c.Signature == nil || !c.Signature.IsValid {
		return errors.New("GitHub did not sign the commit")
	}
	return nil
}

func (p pull) is(w *work.Work, head, body string) error {
	if p.Number == 0 || p.State != "OPEN" || !p.IsDraft || p.HeadRefOid != head || p.Title != w.Title || strings.TrimSpace(p.Body) != strings.TrimSpace(body) {
		return fmt.Errorf("pull request %d is not the draft the engine asked for", p.Number)
	}
	return nil
}

// recovered checks a draft that was found again against the commit the engine
// noted before it asked for the draft. With another commit on it, it is no
// longer only the work that was checked, and looking again will not change that.
func (p pull) recovered(w *work.Work, workspace, body string) error {
	m, err := noted(workspace)
	if err != nil {
		return err
	}
	if p.HeadRefOid != m.Commit {
		return fmt.Errorf("pull request %d: %w", p.Number, errForeign)
	}
	return p.is(w, m.Commit, body)
}

func noted(workspace string) (mark, error) {
	var m mark
	raw, err := os.ReadFile(filepath.Join(workspace, markFile))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, err
	}
	if m.Branch == "" {
		return m, errors.New("the note about the branch does not name it")
	}
	return m, nil
}

// settle finds out what is left on GitHub of work that was perhaps published. It
// returns the pull request made for it, whatever became of that one.
// Without one it removes the branch, but only if nobody else's work is on it.
func (g *GitHub) settle(ctx context.Context, w *work.Work, workspace string) (*pull, error) {
	m, err := noted(workspace)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // it never got as far as GitHub
	}
	if err != nil {
		return nil, err
	}
	owner, name, _ := strings.Cut(w.Repo, "/")
	var found struct {
		Repository struct {
			Ref *struct {
				ID     string `json:"id"`
				Target commit `json:"target"`
			} `json:"ref"`
			PullRequests struct {
				Nodes []pull `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	}
	if err := g.call(ctx, branchQuery, map[string]any{"owner": owner, "name": name, "ref": "refs/heads/" + m.Branch, "branch": m.Branch}, &found); err != nil {
		return nil, err
	}
	for _, p := range slices.Backward(found.Repository.PullRequests.Nodes) {
		if !p.Fork {
			return &p, nil
		}
	}
	ref := found.Repository.Ref
	if ref == nil {
		return nil, nil
	}
	if at := ref.Target; at.Oid != w.Base && at.Tree.Oid != w.Tree && (m.Commit == "" || at.Oid != m.Commit) {
		return nil, errForeign
	}
	return nil, g.call(ctx, deleteMutation, input(map[string]any{"refId": ref.ID}), nil)
}

func input(fields map[string]any) map[string]any { return map[string]any{"input": fields} }

func (g *GitHub) call(ctx context.Context, query string, variables map[string]any, into any) error {
	raw, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	ctx, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	token, err := g.Token(ctx)
	if err != nil {
		return fmt.Errorf("no token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.URL, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err = io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	var answer struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil || resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub answered HTTP %d", resp.StatusCode)
	}
	if len(answer.Errors) > 0 {
		return fmt.Errorf("GitHub: %s", answer.Errors[0].Message)
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(answer.Data, into)
}
