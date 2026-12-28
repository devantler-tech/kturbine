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
	ID   string `json:"id"`
	Cost *struct {
		Input      *float64 `json:"input"`
		Output     *float64 `json:"output"`
		CacheRead  *float64 `json:"cache_read"`
		CacheWrite *float64 `json:"cache_write"`
	} `json:"cost"`
	Reasoning []struct {
		Type   string    `json:"type"`
		Values []*string `json:"values"`
	} `json:"reasoning_options"`
}

func importMarketCatalog(args []string, out io.Writer) error {
	if len(args) != 2 || args[0] != "models.dev" {
		return errors.New("usage: kturbine market-import models.dev snapshot.json")
	}
	file, err := os.Open(args[1])
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()

	var providers map[string]modelsDevProvider
	if err := json.UnmarshalRead(file, &providers); err != nil {
		return fmt.Errorf("models.dev snapshot: %w", err)
	}
	var catalog []marketModel
	for providerID, provider := range providers {
		if !marketName(providerID) || provider.ID != providerID || provider.Models == nil {
			return fmt.Errorf("invalid provider entry %q", providerID)
		}
		for modelID, source := range provider.Models {
			model, err := source.marketModel(marketModelID{Provider: providerID, Model: modelID})
			if err != nil {
				return fmt.Errorf("model %q from provider %q: %w", modelID, providerID, err)
			}
			catalog = append(catalog, model)
		}
	}
	if len(catalog) == 0 {
		return errors.New("models.dev catalog has no models")
	}
	slices.SortFunc(catalog, func(a, b marketModel) int {
		return compareMarketModelIDs(a.marketModelID, b.marketModelID)
	})
	return json.MarshalWrite(out, catalog, json.Deterministic(true))
}

func (source modelsDevModel) marketModel(id marketModelID) (marketModel, error) {
	model := marketModel{marketModelID: id}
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
	for _, option := range source.Reasoning {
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
