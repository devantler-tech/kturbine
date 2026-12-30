package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
)

type marketModelID struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// marketLongPrice is what every token of a request costs once the request is larger than AboveTokens.
type marketLongPrice struct {
	AboveTokens int                 `json:"aboveTokens"`
	Prices      map[string]*float64 `json:"prices"`
}

// marketModel records public observations. A nil LongPrices means tier prices were not observed.
type marketModel struct {
	marketModelID
	CanonicalModelID string              `json:"canonicalModelId,omitempty"`
	Prices           map[string]*float64 `json:"prices,omitempty"`
	LongPrices       []marketLongPrice   `json:"longPrices,omitzero"`
	ReasoningLevels  []string            `json:"reasoningLevels,omitempty"`
	ReleasedOn       string              `json:"releasedOn,omitempty"`
	RetireOn         string              `json:"retireOn,omitempty"`
	ToolCalling      *bool               `json:"toolCalling,omitempty"`
	Reasoning        *bool               `json:"reasoning,omitempty"`
	ContextTokens    *int                `json:"contextTokens,omitempty"`
}

type marketChange struct {
	marketModelID
	Changes []string     `json:"changes"`
	Before  *marketModel `json:"before,omitempty"`
	After   *marketModel `json:"after,omitempty"`
}

func reportMarketChanges(args []string, out io.Writer) error {
	if len(args) != 2 {
		return errors.New("usage: kturbine market-changes before.json after.json")
	}
	before, err := readMarketCatalog(args[0])
	if err != nil {
		return fmt.Errorf("before catalog: %w", err)
	}
	after, err := readMarketCatalog(args[1])
	if err != nil {
		return fmt.Errorf("after catalog: %w", err)
	}
	return json.NewEncoder(out).Encode(compareMarketCatalogs(before, after))
}

func readMarketCatalog(path string) (map[marketModelID]marketModel, error) {
	var models []marketModel
	if err := read(path, &models); err != nil {
		return nil, err
	}
	catalog, err := indexMarketModels(models)
	if err != nil {
		return nil, fmt.Errorf("check the entries in %q: %w", path, err)
	}
	return catalog, nil
}

func indexMarketModels(models []marketModel) (map[marketModelID]marketModel, error) {
	if len(models) == 0 {
		return nil, errors.New("catalog is empty")
	}
	byID := make(map[marketModelID]marketModel, len(models))
	for _, model := range models {
		if !marketName(model.Provider) || !marketName(model.Model) {
			return nil, errors.New("every entry needs a provider and model")
		}
		if _, exists := byID[model.marketModelID]; exists {
			return nil, fmt.Errorf("duplicate model %q from provider %q", model.Model, model.Provider)
		}
		if err := checkMarketModel(model); err != nil {
			return nil, fmt.Errorf("model %q from provider %q: %w", model.Model, model.Provider, err)
		}
		slices.Sort(model.ReasoningLevels)
		model.ReasoningLevels = slices.Compact(model.ReasoningLevels)
		byID[model.marketModelID] = model
	}
	return byID, nil
}

func marketName(name string) bool {
	return name != "" && strings.TrimSpace(name) == name
}

func checkMarketModel(model marketModel) error {
	if model.ContextTokens != nil && *model.ContextTokens <= 0 {
		return errors.New("contextTokens must be positive when supplied")
	}
	if err := checkMarketPrices(model.Prices); err != nil {
		return err
	}
	// A threshold identifies a tier. Its position in the source list has no meaning.
	slices.SortFunc(model.LongPrices, func(a, b marketLongPrice) int { return cmp.Compare(a.AboveTokens, b.AboveTokens) })
	for i, long := range model.LongPrices {
		if long.AboveTokens <= 0 {
			return errors.New("longPrices need a positive aboveTokens")
		}
		if i > 0 && model.LongPrices[i-1].AboveTokens == long.AboveTokens {
			return fmt.Errorf("longPrices must list aboveTokens %d only once", long.AboveTokens)
		}
		if err := checkMarketPrices(long.Prices); err != nil {
			return err
		}
	}
	for _, level := range model.ReasoningLevels {
		if !marketName(level) {
			return errors.New("reasoning levels must be nonempty names")
		}
	}
	if model.ReleasedOn != marketReleaseDate(model.ReleasedOn) {
		return errors.New("releasedOn must be a day or a month, as in YYYY-MM-DD or YYYY-MM")
	}
	if model.RetireOn != "" {
		if _, err := time.Parse(time.DateOnly, model.RetireOn); err != nil {
			return errors.New("retireOn must be a date in YYYY-MM-DD format")
		}
	}
	return nil
}

func checkMarketPrices(prices map[string]*float64) error {
	for kind, price := range prices {
		switch kind {
		case "input", "cached", "written", "output":
			if price != nil && *price >= 0 {
				continue
			}
		}
		return fmt.Errorf("invalid public price for %q", kind)
	}
	return nil
}

func equalMarketPrices(before, after map[string]*float64) bool {
	return maps.EqualFunc(before, after, func(before, after *float64) bool { return *before == *after })
}

func compareMarketCatalogs(before, after map[marketModelID]marketModel) []marketChange {
	changes := []marketChange{}
	for id, current := range after {
		previous, known := before[id]
		if !known {
			changes = append(changes, marketChange{id, []string{"new"}, nil, &current})
			continue
		}
		var changed []string
		if previous.CanonicalModelID != current.CanonicalModelID {
			changed = append(changed, "canonicalModelId")
		}
		longPricesChanged := previous.LongPrices != nil && current.LongPrices != nil &&
			!slices.EqualFunc(previous.LongPrices, current.LongPrices, func(before, after marketLongPrice) bool {
				return before.AboveTokens == after.AboveTokens && equalMarketPrices(before.Prices, after.Prices)
			})
		if !equalMarketPrices(previous.Prices, current.Prices) || longPricesChanged {
			changed = append(changed, "prices")
		}
		if !slices.Equal(previous.ReasoningLevels, current.ReasoningLevels) {
			changed = append(changed, "reasoningLevels")
		}
		if previous.ReleasedOn != current.ReleasedOn {
			changed = append(changed, "releasedOn")
		}
		if previous.RetireOn != current.RetireOn {
			changed = append(changed, "retireOn")
		}
		if !equalObservation(previous.ToolCalling, current.ToolCalling) {
			changed = append(changed, "toolCalling")
		}
		if !equalObservation(previous.Reasoning, current.Reasoning) {
			changed = append(changed, "reasoning")
		}
		if !equalObservation(previous.ContextTokens, current.ContextTokens) {
			changed = append(changed, "contextTokens")
		}
		if len(changed) != 0 {
			changes = append(changes, marketChange{id, changed, &previous, &current})
		}
	}
	for id, previous := range before {
		if _, known := after[id]; !known {
			changes = append(changes, marketChange{id, []string{"missing"}, &previous, nil})
		}
	}
	slices.SortFunc(changes, func(a, b marketChange) int {
		return compareMarketModelIDs(a.marketModelID, b.marketModelID)
	})
	return changes
}

func equalObservation[T comparable](left, right *T) bool {
	return left == right || left != nil && right != nil && *left == *right
}

func compareMarketModelIDs(a, b marketModelID) int {
	return cmp.Or(cmp.Compare(a.Provider, b.Provider), cmp.Compare(a.Model, b.Model))
}
