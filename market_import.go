package main

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
)

type modelsDevProvider struct {
	ID     string                    `json:"id"`
	Models map[string]modelsDevModel `json:"models"`
}

type modelsDevModel struct {
	ID          string `json:"id"`
	ReleaseDate string `json:"release_date"`
	ToolCalling *bool  `json:"tool_call"`
	Reasoning   *bool  `json:"reasoning"`
	Limit       struct {
		Context *int `json:"context"`
	} `json:"limit"`
	Cost *struct {
		Input      *float64 `json:"input"`
		Output     *float64 `json:"output"`
		CacheRead  *float64 `json:"cache_read"`
		CacheWrite *float64 `json:"cache_write"`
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
		return err
	}
	defer func() { _ = file.Close() }()

	var catalog []marketModel
	if args[0] == "models.dev" {
		catalog, err = importModelsDev(file)
	} else {
		catalog, err = importOpenRouter(file)
	}
	if err != nil {
		return fmt.Errorf("%s snapshot: %w", args[0], err)
	}
	if len(catalog) == 0 {
		return fmt.Errorf("%s catalog has no models", args[0])
	}
	slices.SortFunc(catalog, func(a, b marketModel) int {
		return compareMarketModelIDs(a.marketModelID, b.marketModelID)
	})
	return json.MarshalWrite(out, catalog, json.Deterministic(true))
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
		marketModelID: id,
		ReleasedOn:    marketReleaseDate(source.ReleaseDate),
		ToolCalling:   source.ToolCalling,
		Reasoning:     source.Reasoning,
		ContextTokens: source.Limit.Context,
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
		model.Prices = map[string]*float64{"input": source.Cost.Input, "output": source.Cost.Output}
		if source.Cost.CacheRead != nil {
			model.Prices["cached"] = source.Cost.CacheRead
		}
		if source.Cost.CacheWrite != nil {
			model.Prices["written"] = source.Cost.CacheWrite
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
