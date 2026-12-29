package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"
)

// marketRules are the reviewed settings that pick what to test. Nothing read from a catalog changes them.
type marketRules struct {
	// InUse names the models that do real work today, a fallback too.
	InUse []marketUse `json:"inUse"`
	// Avoid names what isn't used. An entry without a model stands for the whole provider.
	Avoid []marketModelID `json:"avoid"`
	// Plans names providers that a plan we have covers. Their terms and data handling are reviewed.
	Plans []string `json:"plans"`
	// PlanModelLines names reviewed groups of versions of the same model line within one provider.
	PlanModelLines []marketPlanModelLine `json:"planModelLines,omitempty"`
	// Reviewed names other providers whose terms and data handling are reviewed and accepted.
	Reviewed []string `json:"reviewed"`
	// ContextTokens is the smallest context our tasks fit in. A price for long requests counts when it starts below that.
	ContextTokens int `json:"contextTokens"`
	// Tokens is a typical task's use of each kind: input, cached, written and output.
	Tokens map[string]*float64 `json:"tokens"`
	// PaidAsInput names, for a provider, the kinds that it bills as input and gives no price for: cached or written.
	PaidAsInput map[string][]string `json:"paidAsInput"`
	// Saving is the smallest share an option has to be cheaper by, such as 0.2.
	Saving float64 `json:"saving"`
}

type marketPlanModelLine struct {
	Provider string   `json:"provider"`
	Models   []string `json:"models"`
}

// marketUse is a model that does real work today, and the reasoning levels it works at.
type marketUse struct {
	marketModelID
	Levels []string `json:"levels,omitempty"`
}

type marketCandidate struct {
	marketModelID
	Reasons []string `json:"reasons"`
	Needs   []string `json:"needs,omitempty"`

	successor bool
	cost      float64
}

type marketChoice struct {
	Warnings  []string          `json:"warnings"`
	Test      []marketCandidate `json:"test"`
	Recommend []marketCandidate `json:"recommend"`
	Rejected  []marketCandidate `json:"rejected"`
}

// marketOption is a model with what a typical task costs at its public prices.
type marketOption struct {
	marketModel
	cost float64
}

func reportMarketCandidates(args []string, out io.Writer) error {
	if len(args) != 2 {
		return errors.New("usage: kturbine market-candidates rules.json catalog.json")
	}
	rules, err := readMarketRules(args[0])
	if err != nil {
		return err
	}
	catalog, err := readMarketCatalog(args[1])
	if err != nil {
		return fmt.Errorf("catalog: %w", err)
	}
	choice, err := rules.choose(catalog)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(choice)
}

func readMarketRules(path string) (marketRules, error) {
	var rules marketRules
	if err := read(path, &rules); err != nil {
		return marketRules{}, fmt.Errorf("rules: %w", err)
	}
	if err := rules.check(); err != nil {
		return marketRules{}, fmt.Errorf("check the rules in %q: %w", path, err)
	}
	return rules, nil
}

func (r marketRules) check() error {
	if len(r.InUse) == 0 || r.ContextTokens <= 0 || r.Saving <= 0 || r.Saving >= 1 {
		return errors.New("inUse, a positive contextTokens and a saving between 0 and 1 are needed")
	}
	for _, use := range r.InUse {
		if !marketName(use.Provider) || !marketName(use.Model) {
			return errors.New("every model in use needs a provider and a model")
		}
		for _, level := range use.Levels {
			if !marketName(level) {
				return fmt.Errorf("give each level in use for %q a nonempty name without surrounding spaces", use.name())
			}
		}
	}
	for _, names := range [][]string{r.Plans, r.Reviewed} {
		for _, provider := range names {
			if !marketName(provider) {
				return errors.New("use nonempty provider names without surrounding spaces in plans and reviewed")
			}
		}
	}
	for _, id := range r.Avoid {
		if !marketName(id.Provider) || id.Model != "" && !marketName(id.Model) {
			return errors.New("every entry to avoid needs a provider")
		}
	}
	lineModels := make(map[marketModelID]bool)
	for _, line := range r.PlanModelLines {
		if !marketName(line.Provider) || len(line.Models) < 2 {
			return errors.New("each planModelLines entry needs a provider and at least two models")
		}
		for _, model := range line.Models {
			if !marketName(model) {
				return errors.New("each model in planModelLines needs a name")
			}
			id := marketModelID{Provider: line.Provider, Model: model}
			if lineModels[id] {
				return fmt.Errorf("planModelLines lists %q more than once", id.name())
			}
			lineModels[id] = true
		}
	}
	for _, kind := range []string{"input", "cached", "written", "output"} {
		if tokens := r.Tokens[kind]; tokens == nil || *tokens < 0 {
			return fmt.Errorf("tokens needs a number for %q", kind)
		}
	}
	if len(r.Tokens) != 4 || *r.Tokens["input"] == 0 || *r.Tokens["output"] == 0 {
		return errors.New("tokens needs input and output above 0, and no other kinds than cached and written")
	}
	for provider, kinds := range r.PaidAsInput {
		for _, kind := range kinds {
			if !marketName(provider) || kind != "cached" && kind != "written" {
				return errors.New("paidAsInput needs a provider with cached or written")
			}
		}
	}
	return nil
}

func (r marketRules) choose(catalog map[marketModelID]marketModel) (marketChoice, error) {
	choice := marketChoice{Warnings: []string{}, Test: []marketCandidate{}, Recommend: []marketCandidate{}, Rejected: []marketCandidate{}}
	var today []marketOption
	for _, use := range r.InUse {
		id := use.marketModelID
		model, listed := catalog[id]
		if !listed {
			choice.Warnings = append(choice.Warnings, id.name()+" is in use and not in the catalog")
			continue
		}
		if model.RetireOn != "" {
			choice.Warnings = append(choice.Warnings, id.name()+" is in use and ends on "+model.RetireOn)
		}
		for _, level := range use.Levels {
			if !slices.Contains(model.ReasoningLevels, level) {
				choice.Warnings = append(choice.Warnings, id.name()+" is in use at level "+level+", which the catalog doesn't name")
			}
		}
		cost, priced := r.cost(model)
		if !priced {
			choice.Warnings = append(choice.Warnings, id.name()+" is in use and has no public price to compare")
			continue
		}
		today = append(today, marketOption{model, cost})
	}
	if len(today) == 0 {
		return choice, fmt.Errorf("%s. Check inUse and public prices before comparing models", strings.Join(choice.Warnings, ". "))
	}
	for id, model := range catalog {
		if slices.ContainsFunc(r.InUse, func(use marketUse) bool { return use.marketModelID == id }) {
			continue
		}
		if faults := r.faults(model); len(faults) != 0 {
			choice.Rejected = append(choice.Rejected, marketCandidate{marketModelID: id, Reasons: faults})
			continue
		}
		candidate := r.compare(model, today)
		switch {
		case len(candidate.Reasons) == 0:
			candidate.Reasons = []string{"neither cheaper nor newer than what is in use"}
			choice.Rejected = append(choice.Rejected, candidate)
		case slices.Contains(r.Plans, id.Provider):
			choice.Test = append(choice.Test, candidate)
		default:
			candidate.Needs = []string{"a key or a purchase"}
			if !slices.Contains(r.Reviewed, id.Provider) {
				candidate.Needs = append(candidate.Needs, "a review of the provider's terms and data handling")
			}
			choice.Recommend = append(choice.Recommend, candidate)
		}
	}
	choice.Test = r.preferNewerPlanModels(choice.Test, catalog)
	choice.Recommend = r.oneRecommendationPerModel(choice.Recommend, catalog)
	for _, group := range [][]marketCandidate{choice.Test, choice.Recommend, choice.Rejected} {
		slices.SortFunc(group, compareMarketCandidates)
	}
	return choice, nil
}

// Narrow the list of tests only when another eligible version of the same reviewed line
// is certainly newer and costs no more for the typical task.
func (r marketRules) preferNewerPlanModels(candidates []marketCandidate, catalog map[marketModelID]marketModel) []marketCandidate {
	if len(r.PlanModelLines) == 0 {
		return candidates
	}
	eligible := make(map[marketModelID]bool, len(candidates))
	for _, candidate := range candidates {
		eligible[candidate.marketModelID] = true
	}
	superseded := make(map[marketModelID]bool)
	for _, line := range r.PlanModelLines {
		var versions []marketOption
		for _, name := range line.Models {
			id := marketModelID{Provider: line.Provider, Model: name}
			if !eligible[id] {
				continue
			}
			model := catalog[id]
			cost, priced := r.cost(model)
			if priced && model.ReleasedOn != "" {
				versions = append(versions, marketOption{model, cost})
			}
		}
		for _, older := range versions {
			for _, newer := range versions {
				if releasedLater(newer.ReleasedOn, older.ReleasedOn) && newer.cost <= older.cost {
					superseded[older.marketModelID] = true
					break
				}
			}
		}
	}
	return slices.DeleteFunc(candidates, func(candidate marketCandidate) bool { return superseded[candidate.marketModelID] })
}

// Group recommendations only when the catalog explicitly identifies their shared underlying model.
// Each candidate keeps its seller's price, review requirements and provider-specific identifier.
func (r marketRules) oneRecommendationPerModel(candidates []marketCandidate, catalog map[marketModelID]marketModel) []marketCandidate {
	best := make(map[string]marketCandidate)
	distinct := candidates[:0]
	for _, candidate := range candidates {
		canonical := catalog[candidate.marketModelID].CanonicalModelID
		maker, model, split := strings.Cut(canonical, "/")
		if !split || !marketName(maker) || !marketName(model) || strings.Contains(model, "/") {
			distinct = append(distinct, candidate)
			continue
		}
		current, found := best[canonical]
		if !found || r.preferMarketSeller(candidate, current, maker) {
			best[canonical] = candidate
		}
	}
	for _, candidate := range best {
		distinct = append(distinct, candidate)
	}
	return distinct
}

func (r marketRules) preferMarketSeller(a, b marketCandidate, maker string) bool {
	reviewedA, reviewedB := slices.Contains(r.Reviewed, a.Provider), slices.Contains(r.Reviewed, b.Provider)
	if reviewedA != reviewedB {
		return reviewedA
	}
	if !reviewedA && (a.Provider == maker) != (b.Provider == maker) {
		return a.Provider == maker
	}
	return cmp.Or(cmp.Compare(a.cost, b.cost), compareMarketModelIDs(a.marketModelID, b.marketModelID)) < 0
}

// faults says why a model can't be a candidate at any price. What a catalog leaves out counts as a fault.
func (r marketRules) faults(model marketModel) []string {
	var faults []string
	if slices.Contains(r.Avoid, model.marketModelID) || slices.Contains(r.Avoid, marketModelID{Provider: model.Provider}) {
		faults = append(faults, "on the list of what isn't used")
	}
	if model.RetireOn != "" {
		faults = append(faults, "ends on "+model.RetireOn)
	}
	if model.ToolCalling == nil || !*model.ToolCalling {
		faults = append(faults, "not known to use tools")
	}
	if model.Reasoning == nil || !*model.Reasoning {
		faults = append(faults, "not known to reason")
	}
	if model.ContextTokens == nil || *model.ContextTokens < r.ContextTokens {
		faults = append(faults, "not known to have a large enough context")
	}
	if _, priced := r.cost(model); !priced {
		faults = append(faults, "no public price to compare")
	}
	return faults
}

// compare gives the reasons why a model could beat one that is in use. A newer model from the same provider may be better
// at the same price. When the one in use is about to end, its successor is worth a test at any price.
func (r marketRules) compare(model marketModel, today []marketOption) marketCandidate {
	cost, _ := r.cost(model)
	candidate := marketCandidate{marketModelID: model.marketModelID, cost: cost}
	for _, used := range today {
		newer := model.Provider == used.Provider && releasedLater(model.ReleasedOn, used.ReleasedOn)
		switch {
		case newer && used.RetireOn != "":
			candidate.successor = true
			candidate.Reasons = append(candidate.Reasons, "newer than "+used.name()+", which ends on "+used.RetireOn)
		case cost <= used.cost*(1-r.Saving):
			candidate.Reasons = append(candidate.Reasons, "cheaper than "+used.name())
		case newer && cost <= used.cost:
			candidate.Reasons = append(candidate.Reasons, "newer than "+used.name()+" and not dearer")
		}
	}
	return candidate
}

// releasedLater is true when one date is certainly after the other. A day in a month isn't later than that month.
func releasedLater(date, other string) bool {
	return other != "" && date > other && !strings.HasPrefix(date, other)
}

// pricesFor returns the prices of a request of that size. Some models cost more for every token of a long request.
func (m marketModel) pricesFor(tokens int) map[string]*float64 {
	prices, above := m.Prices, 0
	for _, long := range m.LongPrices {
		if long.AboveTokens < tokens && long.AboveTokens > above {
			prices, above = long.Prices, long.AboveTokens
		}
	}
	return prices
}

// cost is what a typical task costs at public prices. It only serves to compare. Without a price for every kind of token a
// task uses, the cost isn't known. A model that is listed as free has no price to compare either.
func (r marketRules) cost(model marketModel) (float64, bool) {
	prices := model.pricesFor(r.ContextTokens)
	sum := 0.0
	for _, kind := range []string{"input", "cached", "written", "output"} {
		count := *r.Tokens[kind]
		if count == 0 {
			continue
		}
		price := prices[kind]
		if price == nil && slices.Contains(r.PaidAsInput[model.Provider], kind) {
			price = prices["input"]
		}
		if price == nil {
			return 0, false
		}
		sum += *price * count
	}
	return sum, sum > 0 && !math.IsInf(sum, 0)
}

// compareMarketCandidates puts the successor of a model that ends first, and then the cheapest.
func compareMarketCandidates(a, b marketCandidate) int {
	if a.successor != b.successor {
		if a.successor {
			return -1
		}
		return 1
	}
	return cmp.Or(cmp.Compare(a.cost, b.cost), compareMarketModelIDs(a.marketModelID, b.marketModelID))
}

func (id marketModelID) name() string { return id.Provider + "/" + id.Model }

// marketReleaseDate keeps a release date that is written as a day or a month, and drops anything else.
func marketReleaseDate(text string) string {
	for _, layout := range []string{time.DateOnly, "2006-01"} {
		if _, err := time.Parse(layout, text); err == nil {
			return text
		}
	}
	return ""
}
