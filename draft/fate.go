package draft

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/devantler-tech/kturbine/records"
)

// FateRuleVersion identifies how Fate interprets the available evidence.
const FateRuleVersion = 1

// PreviewFateRuleVersion is evaluated side by side before it can record verdicts.
const PreviewFateRuleVersion = 2

// FateComparison compares two rules on the same GitHub history and at the same time.
type FateComparison struct {
	Current records.Fate
	Preview records.Fate
}

func sameFates(fate records.Fate) FateComparison {
	return FateComparison{Current: fate, Preview: fate}
}

// A draft is looked at so long after it was merged or closed.
const (
	firstLook  = 7 * 24 * time.Hour
	secondLook = 30 * 24 * time.Hour
)

const (
	repairPR  = `... on PullRequest{title mergedAt repository{nameWithOwner}}`
	fateQuery = `query($owner:String!,$name:String!,$pull:Int!,$issue:Int!,$preview:Boolean!){repository(owner:$owner,name:$name){nameWithOwner
pullRequest(number:$pull){state mergedAt closedAt timelineItems(last:100,itemTypes:[CROSS_REFERENCED_EVENT]){pageInfo{hasPreviousPage} nodes{
... on CrossReferencedEvent{referencedAt:createdAt @include(if:$preview) source{` + repairPR + `
... on Issue @include(if:$preview){body createdAt lastEditedAt issueType{name} repository{nameWithOwner}}}}}}}
issue(number:$issue){timelineItems(last:100,itemTypes:[CROSS_REFERENCED_EVENT,REOPENED_EVENT]){pageInfo{hasPreviousPage} nodes{
... on CrossReferencedEvent{source{` + repairPR + `}} ... on ReopenedEvent{createdAt}}}}}}`
)

// repairs is how the title of a repair begins, here and when GitHub makes a revert.
var repairs = regexp.MustCompile(`(?i)^(fix|revert)\b`)

type timeline struct {
	PageInfo struct {
		HasPreviousPage *bool `json:"hasPreviousPage"`
	} `json:"pageInfo"`
	Nodes []*struct {
		Source struct {
			Title     string    `json:"title"`
			MergedAt  time.Time `json:"mergedAt"`
			Body      string    `json:"body"`
			CreatedAt time.Time `json:"createdAt"`
			EditedAt  time.Time `json:"lastEditedAt"`
			IssueType struct {
				Name string `json:"name"`
			} `json:"issueType"`
			Repository struct {
				NameWithOwner string `json:"nameWithOwner"`
			} `json:"repository"`
		} `json:"source"`
		CreatedAt    time.Time `json:"createdAt"` // of the issue being opened again
		ReferencedAt time.Time `json:"referencedAt"`
	} `json:"nodes"`
}

func (t timeline) checkComplete() error {
	if t.PageInfo.HasPreviousPage == nil {
		return errors.New("GitHub did not report whether an earlier page exists")
	}
	if *t.PageInfo.HasPreviousPage {
		return errors.New("it has too much history to see all of it")
	}
	if t.Nodes == nil || slices.Contains(t.Nodes, nil) {
		return errors.New("GitHub returned an incomplete list of events")
	}
	return nil
}

// Fate says what became of a draft, or nothing while it is too early. The first look is 7
// days after it was merged or closed, the second 30 days after it was merged. It was
// repaired if by then its issue was opened again, or a merged fix or revert in the same
// repository names the draft or its issue.
func (g *GitHub) Fate(ctx context.Context, d records.Draft, now time.Time) (records.Fate, error) {
	fates, err := g.readFates(ctx, d, now, false)
	return fates.Current, err
}

// CompareFate previews the effect of explicit Bug reports without recording a verdict.
func (g *GitHub) CompareFate(ctx context.Context, d records.Draft, now time.Time) (FateComparison, error) {
	return g.readFates(ctx, d, now, true)
}

func (g *GitHub) readFates(ctx context.Context, d records.Draft, now time.Time, preview bool) (FateComparison, error) {
	at, of := taskID.FindStringSubmatch(d.Pull), taskID.FindStringSubmatch(d.Task)
	if at == nil || of == nil || at[1] != of[1] || at[2] != of[2] {
		return FateComparison{}, fmt.Errorf("%q and %q do not name a draft and its issue", d.Pull, d.Task)
	}
	number, err := strconv.Atoi(at[3])
	issue, err2 := strconv.Atoi(of[3])
	if err := errors.Join(err, err2); err != nil {
		return FateComparison{}, err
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
	if err := g.call(ctx, fateQuery, map[string]any{"owner": at[1], "name": at[2], "pull": number, "issue": issue, "preview": preview}, &found); err != nil {
		return FateComparison{}, err
	}
	r := found.Repository
	if r == nil || r.PullRequest == nil || r.Issue == nil {
		return FateComparison{}, errors.New("GitHub does not know the draft or its issue")
	}
	p := r.PullRequest
	switch {
	case p.State == "OPEN":
		return FateComparison{}, nil
	case p.State == "CLOSED" && !p.ClosedAt.IsZero():
		// Until then somebody may open it again.
		if now.Before(p.ClosedAt.Add(firstLook)) {
			return FateComparison{}, nil
		}
		if d.Kept {
			return FateComparison{}, errors.New("GitHub says it was never merged, and the records say it was")
		}
		return sameFates(records.Closed), nil
	case p.State != "MERGED" || p.MergedAt.IsZero():
		return FateComparison{}, fmt.Errorf("GitHub says it is %q, without a time", p.State)
	}
	end := p.MergedAt.Add(firstLook)
	if d.Kept {
		end = p.MergedAt.Add(secondLook)
	}
	if now.Before(end) {
		return FateComparison{}, nil
	}
	if err := p.TimelineItems.checkComplete(); err != nil {
		return FateComparison{}, fmt.Errorf("draft history: %w", err)
	}
	if err := r.Issue.TimelineItems.checkComplete(); err != nil {
		return FateComparison{}, fmt.Errorf("issue history: %w", err)
	}
	within := func(t time.Time) bool { return t.After(p.MergedAt) && !t.After(end) }
	for _, events := range []timeline{p.TimelineItems, r.Issue.TimelineItems} {
		for _, e := range events.Nodes {
			if within(e.CreatedAt) || within(e.Source.MergedAt) && e.Source.Repository.NameWithOwner == r.NameWithOwner && repairs.MatchString(e.Source.Title) {
				return sameFates(records.Repaired), nil
			}
		}
	}
	if preview {
		repo := regexp.QuoteMeta(r.NameWithOwner)
		reference := regexp.MustCompile(`(?i)(^|[^a-z0-9_./-])((` + repo + `)?#|https://github\.com/` + repo +
			`/pull/)` + strconv.Itoa(number) + `([^a-z0-9_]|$)`)
		for _, event := range p.TimelineItems.Nodes {
			source := event.Source
			// GitHub returns the current body. A later edit cannot prove what it said at the cutoff.
			if source.IssueType.Name == "Bug" && source.Repository.NameWithOwner == r.NameWithOwner &&
				within(source.CreatedAt) && within(event.ReferencedAt) && !source.EditedAt.After(end) && reference.MatchString(source.Body) {
				return FateComparison{Current: records.Kept, Preview: records.Repaired}, nil
			}
		}
	}
	return sameFates(records.Kept), nil
}
