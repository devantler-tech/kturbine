package draft

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/devantler-tech/kturbine/cascade"
)

const priority = `query($owner:String!,$name:String!,$issue:Int!){repository(owner:$owner,name:$name){issue(number:$issue){issueFieldValues(first:50){nodes{
... on IssueFieldSingleSelectValue{name field{... on IssueFieldSingleSelect{name}}}}}}}}`

// Urgent says whether the Priority of a task's issue is Urgent.
func (g *GitHub) Urgent(ctx context.Context, task cascade.Task) (bool, error) {
	repo, number, _ := strings.Cut(task.ID, "#")
	owner, name, _ := strings.Cut(repo, "/")
	issue, err := strconv.Atoi(number)
	if err != nil {
		return false, fmt.Errorf("%q is not an issue", task.ID)
	}
	var answer struct {
		Repository *struct {
			Issue *struct {
				IssueFieldValues struct {
					Nodes []struct {
						Name  string
						Field struct{ Name string }
					}
				}
			}
		}
	}
	if err := g.call(ctx, priority, map[string]any{"owner": owner, "name": name, "issue": issue}, &answer); err != nil {
		return false, fmt.Errorf("look up the priority: %w", err)
	}
	if answer.Repository == nil || answer.Repository.Issue == nil {
		return false, errors.New("look up the priority: GitHub has no such issue")
	}
	for _, value := range answer.Repository.Issue.IssueFieldValues.Nodes {
		if value.Field.Name == "Priority" {
			return value.Name == "Urgent", nil
		}
	}
	return false, nil
}
