package main

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
)

type modelsDevProvider struct {
	ID     string                    `json:"id"`
	Models map[string]modelsDevModel `json:"models"`
}

type modelsDevPrices struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
}

// over returns these prices, and the given ones for what they leave out.
func (p modelsDevPrices) over(base map[string]*float64) map[string]*float64 {
	prices := make(map[string]*float64, 4)
	maps.Copy(prices, base)
	for kind, price := range map[string]*float64{"input": p.Input, "output": p.Output, "cached": p.CacheRead, "written": p.CacheWrite} {
		if price != nil {
			prices[kind] = price
		}
	}
	return prices
}

type modelsDevModel struct {
	ID               string `json:"id"`
	CanonicalModelID string `json:"canonical_model_id"`
	ReleaseDate      string `json:"release_date"`
	ToolCalling      *bool  `json:"tool_call"`
	Reasoning        *bool  `json:"reasoning"`
	Limit            struct {
		Context *int `json:"context"`
	} `json:"limit"`
	Cost *struct {
		modelsDevPrices
		Tiers []struct {
			modelsDevPrices
			Tier struct {
				Type string `json:"type"`
				Size int    `json:"size"`
			} `json:"tier"`
		} `json:"tiers"`
	} `json:"cost"`
	ReasoningOptions []struct {
		Type   string    `json:"type"`
		Values []*string `json:"values"`
	} `json:"reasoning_options"`
}

func importMarketCatalog(args []string, out io.Writer) error {
	if len(args) != 2 || (args[0] != "models.dev" && args[0] != "openrouter") {
		return errors.New("usage: kturbine market-import {models.dev|openrouter} snapshot.json")
	}
	file, err := os.Open(args[1])
	if err != nil {
		return fmt.Errorf("%w. Check the snapshot path and read permissions", err)
	}
	defer func() { _ = file.Close() }()

	var catalog []marketModel
	if args[0] == "models.dev" {
		catalog, err = importModelsDev(file)
	} else {
		catalog, err = importOpenRouter(file)
	}
	if err != nil {
		return fmt.Errorf("check the complete %s snapshot %q: %w", args[0], args[1], err)
	}
	if len(catalog) == 0 {
		return fmt.Errorf("%s catalog has no models in %q. Supply a complete snapshot", args[0], args[1])
	}
	slices.SortFunc(catalog, func(a, b marketModel) int {
		return compareMarketModelIDs(a.marketModelID, b.marketModelID)
	})
	if err := json.MarshalWrite(out, catalog, json.Deterministic(true)); err != nil {
		return err
	}
	_, err = io.WriteString(out, "\n")
	return err
}

func importModelsDev(file io.Reader) ([]marketModel, error) {
	var providers map[string]modelsDevProvider
	if err := json.UnmarshalRead(file, &providers); err != nil {
		return nil, err
	}
	var catalog []marketModel
	for providerID, provider := range providers {
		if !marketName(providerID) || provider.ID != providerID || provider.Models == nil {
			return nil, fmt.Errorf("invalid provider entry %q", providerID)
		}
		for modelID, source := range provider.Models {
			model, err := source.marketModel(marketModelID{Provider: providerID, Model: modelID})
			if err != nil {
				return nil, fmt.Errorf("model %q from provider %q: %w", modelID, providerID, err)
			}
			catalog = append(catalog, model)
		}
	}
	return catalog, nil
}

func (source modelsDevModel) marketModel(id marketModelID) (marketModel, error) {
	model := marketModel{
		marketModelID:    id,
		CanonicalModelID: source.CanonicalModelID,
		ReleasedOn:       marketReleaseDate(source.ReleaseDate),
		ToolCalling:      source.ToolCalling,
		Reasoning:        source.Reasoning,
		ContextTokens:    source.Limit.Context,
	}
	// The list says 0 for some models that make pictures. That is no size, so it stays unknown.
	if model.ContextTokens != nil && *model.ContextTokens == 0 {
		model.ContextTokens = nil
	}
	if !marketName(id.Model) || id.Model != source.ID {
		return model, errors.New("model ID does not match the catalog key")
	}
	if source.Cost != nil {
		if source.Cost.Input == nil || source.Cost.Output == nil {
			return model, errors.New("a published cost needs both input and output prices")
		}
		model.Prices = source.Cost.over(nil)
		model.LongPrices = []marketLongPrice{}
		for _, tier := range source.Cost.Tiers {
			if tier.Tier.Type == "context" {
				model.LongPrices = append(model.LongPrices, marketLongPrice{tier.Tier.Size, tier.over(model.Prices)})
			}
		}
	}
	for _, option := range source.ReasoningOptions {
		if option.Type != "effort" {
			continue
		}
		if option.Values == nil {
			return model, errors.New("an effort option needs an array of values")
		}
		for _, level := range option.Values {
			if level != nil {
				model.ReasoningLevels = append(model.ReasoningLevels, *level)
			}
		}
	}
	if err := checkMarketModel(model); err != nil {
		return model, err
	}
	slices.Sort(model.ReasoningLevels)
	model.ReasoningLevels = slices.Compact(model.ReasoningLevels)
	return model, nil
}
