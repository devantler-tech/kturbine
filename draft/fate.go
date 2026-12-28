package draft

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/devantler-tech/kturbine/records"
)

// FateRuleVersion identifies how Fate interprets the available evidence.
const FateRuleVersion = 1

// A draft is looked at so long after it was merged or closed.
const (
	firstLook  = 7 * 24 * time.Hour
	secondLook = 30 * 24 * time.Hour
)

const (
	mentions  = `pageInfo{hasPreviousPage} nodes{... on CrossReferencedEvent{source{... on PullRequest{title mergedAt repository{nameWithOwner}}}}`
	fateQuery = `query($owner:String!,$name:String!,$pull:Int!,$issue:Int!){repository(owner:$owner,name:$name){nameWithOwner
pullRequest(number:$pull){state mergedAt closedAt timelineItems(last:100,itemTypes:[CROSS_REFERENCED_EVENT]){` + mentions + `}}}
issue(number:$issue){timelineItems(last:100,itemTypes:[CROSS_REFERENCED_EVENT,REOPENED_EVENT]){` + mentions + ` ... on ReopenedEvent{createdAt}}}}}}`
)

// repairs is how the title of a repair begins, here and when GitHub makes a revert.
var repairs = regexp.MustCompile(`(?i)^(fix|revert)\b`)

type timeline struct {
	PageInfo struct {
		HasPreviousPage bool `json:"hasPreviousPage"`
	} `json:"pageInfo"`
	Nodes []struct {
		Source struct {
			Title      string    `json:"title"`
			MergedAt   time.Time `json:"mergedAt"`
			Repository struct {
				NameWithOwner string `json:"nameWithOwner"`
			} `json:"repository"`
		} `json:"source"`
		CreatedAt time.Time `json:"createdAt"` // of the issue being opened again
	} `json:"nodes"`
}

// Fate says what became of a draft, or nothing while it is too early. The first look is 7
// days after it was merged or closed, the second 30 days after it was merged. It was
// repaired if by then its issue was opened again, or a merged fix or revert in the same
// repository names the draft or its issue.
func (g *GitHub) Fate(ctx context.Context, d records.Draft, now time.Time) (records.Fate, error) {
	at, of := taskID.FindStringSubmatch(d.Pull), taskID.FindStringSubmatch(d.Task)
	if at == nil || of == nil || at[1] != of[1] || at[2] != of[2] {
		return "", fmt.Errorf("%q and %q do not name a draft and its issue", d.Pull, d.Task)
	}
	number, err := strconv.Atoi(at[3])
	issue, err2 := strconv.Atoi(of[3])
	if err := errors.Join(err, err2); err != nil {
		return "", err
	}
	var found struct {
		Repository *struct {
			NameWithOwner string `json:"nameWithOwner"`
			PullRequest   *struct {
				State         string    `json:"state"`
				MergedAt      time.Time `json:"mergedAt"`
				ClosedAt      time.Time `json:"closedAt"`
				TimelineItems timeline  `json:"timelineItems"`
			} `json:"pullRequest"`
			Issue *struct {
				TimelineItems timeline `json:"timelineItems"`
			} `json:"issue"`
		} `json:"repository"`
	}
	if err := g.call(ctx, fateQuery, map[string]any{"owner": at[1], "name": at[2], "pull": number, "issue": issue}, &found); err != nil {
		return "", err
	}
	r := found.Repository
	if r == nil || r.PullRequest == nil || r.Issue == nil {
		return "", errors.New("GitHub does not know the draft or its issue")
	}
	p := r.PullRequest
	switch {
	case p.State == "OPEN":
		return "", nil
	case p.State == "CLOSED" && !p.ClosedAt.IsZero():
		// Until then somebody may open it again.
		if now.Before(p.ClosedAt.Add(firstLook)) {
			return "", nil
		}
		if d.Kept {
			return "", errors.New("GitHub says it was never merged, and the records say it was")
		}
		return records.Closed, nil
	case p.State != "MERGED" || p.MergedAt.IsZero():
		return "", fmt.Errorf("GitHub says it is %q, without a time", p.State)
	}
	end := p.MergedAt.Add(firstLook)
	if d.Kept {
		end = p.MergedAt.Add(secondLook)
	}
	if now.Before(end) {
		return "", nil
	}
	within := func(t time.Time) bool { return t.After(p.MergedAt) && !t.After(end) }
	for _, events := range []timeline{p.TimelineItems, r.Issue.TimelineItems} {
		if events.PageInfo.HasPreviousPage {
			return "", errors.New("it has too much history to see all of it")
		}
		for _, e := range events.Nodes {
			if within(e.CreatedAt) || within(e.Source.MergedAt) && e.Source.Repository.NameWithOwner == r.NameWithOwner && repairs.MatchString(e.Source.Title) {
				return records.Repaired, nil
			}
		}
	}
	return records.Kept, nil
}
