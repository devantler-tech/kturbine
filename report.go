package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"math/big"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/devantler-tech/kturbine/budget"
	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/records"
)

// enough is how many finished tasks an option needs before it is compared.
const enough = 30

// report prints what each option did, and what follows from it. It changes nothing: a new
// choice is a reviewed change of the settings.
func (c *config) report(out io.Writer) error {
	book, err := records.Read(c.path("records"))
	if err != nil {
		return err
	}
	results, latest := book.Results(c.ListPrices, 0), book.Results(c.ListPrices, enough)
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "TYPE\tDIFFICULTY\tOPTION\tFINISHED\tACCEPTED\tRUNS\tPER ACCEPTED: RUNS\tLIST PRICE\tPAID\t9 OF 10 DONE IN\tUNMEASURED\tWAITING\tHELD\tLOST\tSTEPS")
	for _, r := range results {
		runs, worth, paid := "-", "-", "-"
		if r.Accepted > 0 {
			if r.Runs > 0 {
				runs, worth = fmt.Sprintf("%.1f", float64(r.Runs)/float64(r.Accepted)), each(r.Worth, r).String()
			}
			if r.NoPrice != "" || r.NoTokens != "" {
				worth = "?"
			}
			if r.Paid > 0 {
				paid = each(r.Paid, r).String()
			}
		}
		share := "-"
		if r.Finished > 0 {
			share = fmt.Sprintf("%d (%.0f%%)", r.Accepted, 100*r.Share())
		}
		done := "-"
		if r.NineOfTen > 0 {
			done = r.NineOfTen.Round(time.Second).String()
		}
		name := r.Name
		if !slices.ContainsFunc(slices.Concat(c.Workflows[r.Type].Options, c.Workflows[r.Type].Proven[r.Difficulty]), func(o cascade.Workflow) bool { return slices.Equal(o.Steps, r.Steps) }) {
			name += " (not in the settings)"
		}
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%d\t%s\t%d\t%s\t%s\t%s\t%s\t%d\t%d\t%d\t%d\t%s\n",
			r.Type, cmp.Or(r.Difficulty, "-"), name, r.Finished, share, r.Runs, runs, worth, paid, done, r.Unmeasured, r.Waiting, r.Held, r.Lost, steps(r.Steps))
	}
	if err := table.Flush(); err != nil {
		return err
	}
	kinds := make([]string, 0, len(c.Workflows))
	for kind := range c.Workflows {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	for _, kind := range kinds {
		for _, difficulty := range difficulties(kind, results) {
			name := strings.TrimSpace(kind + " " + string(difficulty))
			basis := results
			if len(c.Workflows[kind].Proven[difficulty]) > 0 {
				basis = latest // the engine picks among proven options by these
			}
			best, why := suggest(kind, difficulty, c.Workflows[kind], basis)
			which := "cheapest option"
			if difficulty == cascade.Sensitive {
				which = "option with the most accepted results"
			}
			line := fmt.Sprintf("%s: suggests %q, the %s that reaches %.0f%%.", name, best, which, 100*c.Workflows[kind].Accepted)
			if why != nil {
				line = fmt.Sprintf("%s: no suggestion, %v.", name, why)
			}
			if _, err := fmt.Fprintf(out, "\n%s\n", line); err != nil {
				return err
			}
		}
	}
	return nil
}

func steps(all []cascade.Step) string {
	var names []string
	for _, s := range all {
		names = append(names, fmt.Sprintf("%s: %s at %s", s.Lane, s.Model, s.Effort))
	}
	return strings.Join(names, ", then ")
}

// each is the cost of one accepted result for display.
func each(cost budget.Micro, r records.Result) budget.Micro {
	return cost / budget.Micro(r.Accepted)
}

// compareCost ranks comparable options with accepted results. Keep the ratio
// exact so rounding for display never makes different costs tie.
func compareCost(a, b records.Result) int {
	ratio := func(r records.Result) *big.Rat {
		return big.NewRat(int64(cmp.Or(r.Paid, r.Worth)), int64(r.Accepted))
	}
	return ratio(a).Cmp(ratio(b))
}

// suggest names the cheapest option that reaches the required share, or says why none. For
// sensitive tasks it names the one with the highest share. Where options are proven, only they get
// tasks, so only they are compared.
func suggest(kind string, difficulty cascade.Difficulty, choice cascade.Choice, results []records.Result) (string, error) {
	options := choice.Options
	if proven := choice.Proven[difficulty]; len(proven) > 0 {
		options = proven
	}
	if len(options) < 2 {
		return "", errors.New("there is only one option")
	}
	var able []records.Result
	money, tokens := false, false
	sensitive := difficulty == cascade.Sensitive // here only counts what was accepted, whatever it cost
	for _, option := range options {
		i := slices.IndexFunc(results, func(r records.Result) bool {
			return r.Type == kind && r.Difficulty == difficulty && slices.Equal(r.Steps, option.Steps)
		})
		if i < 0 || results[i].Finished < enough {
			done := 0
			if i >= 0 {
				done = results[i].Finished
			}
			return "", fmt.Errorf("%q has %d finished tasks, and fewer than %d are too few", option.Name, done, enough)
		}
		r := results[i]
		if r.NoPrice != "" && !sensitive {
			return "", fmt.Errorf("listPrices has no %q", r.NoPrice)
		}
		if r.NoTokens != "" && !sensitive {
			return "", fmt.Errorf("nobody said how many tokens %q used with %q", r.NoTokens, option.Name)
		}
		r.Name = option.Name
		money, tokens = money || r.Paid > 0, tokens || r.Runs > 0
		if r.Accepted > 0 && r.Share() >= choice.Accepted {
			able = append(able, r)
		}
	}
	if money && tokens && !sensitive {
		return "", errors.New("money and subscription runs can't be compared")
	}
	if len(able) == 0 {
		return "", errors.New("no option reaches the required share")
	}
	return slices.MinFunc(able, func(a, b records.Result) int {
		if sensitive {
			return cmp.Compare(b.Share(), a.Share())
		}
		return compareCost(a, b)
	}).Name, nil
}

// difficulties lists those with a result for this type of task, or a single empty one.
func difficulties(kind string, results []records.Result) []cascade.Difficulty {
	var all []cascade.Difficulty
	for _, r := range results {
		if r.Type == kind && !slices.Contains(all, r.Difficulty) {
			all = append(all, r.Difficulty)
		}
	}
	if len(all) == 0 {
		return []cascade.Difficulty{""}
	}
	return all
}
