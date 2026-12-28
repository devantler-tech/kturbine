package main

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"time"
)

type openRouterModel struct {
	ID                  string   `json:"id"`
	Created             int64    `json:"created"`
	Expiration          string   `json:"expiration_date"`
	ContextLength       *int     `json:"context_length"`
	SupportedParameters []string `json:"supported_parameters"`
	Pricing             struct {
		Prompt          *string `json:"prompt"`
		Completion      *string `json:"completion"`
		InputCacheRead  *string `json:"input_cache_read"`
		InputCacheWrite *string `json:"input_cache_write"`
	} `json:"pricing"`
}

func importOpenRouter(file io.Reader) ([]marketModel, error) {
	var snapshot struct {
		Data  []openRouterModel `json:"data"`
		Links struct {
			Next *string `json:"next"`
			Prev *string `json:"prev"`
		} `json:"links"`
	}
	if err := json.UnmarshalRead(file, &snapshot); err != nil {
		return nil, err
	}
	if snapshot.Links.Next != nil || snapshot.Links.Prev != nil {
		return nil, errors.New("paginated model list needs a complete snapshot")
	}
	seen := make(map[string]bool, len(snapshot.Data))
	catalog := make([]marketModel, 0, len(snapshot.Data))
	for _, source := range snapshot.Data {
		if !marketName(source.ID) {
			return nil, errors.New("each OpenRouter entry needs a model ID")
		}
		if seen[source.ID] {
			return nil, fmt.Errorf("duplicate model %q", source.ID)
		}
		seen[source.ID] = true
		model, err := source.marketModel()
		if err != nil {
			return nil, fmt.Errorf("model %q: %w", source.ID, err)
		}
		catalog = append(catalog, model)
	}
	return catalog, nil
}

func (source openRouterModel) marketModel() (marketModel, error) {
	model := marketModel{
		marketModelID: marketModelID{Provider: "openrouter", Model: source.ID},
		RetireOn:      source.Expiration,
		ContextTokens: source.ContextLength,
	}
	if source.Created > 0 {
		model.ReleasedOn = time.Unix(source.Created, 0).UTC().Format(time.DateOnly)
	}
	if source.SupportedParameters != nil {
		for _, parameter := range source.SupportedParameters {
			if !marketName(parameter) {
				return model, errors.New("supported parameters must be nonempty names")
			}
		}
		tools := slices.Contains(source.SupportedParameters, "tools")
		reasoning := slices.Contains(source.SupportedParameters, "reasoning") ||
			slices.Contains(source.SupportedParameters, "include_reasoning")
		model.ToolCalling = &tools
		model.Reasoning = &reasoning
	}
	if expiration, err := time.Parse(time.RFC3339, source.Expiration); err == nil {
		model.RetireOn = expiration.Format(time.DateOnly)
	}
	prices, err := source.marketPrices()
	if err != nil {
		return model, err
	}
	model.Prices = prices
	return model, checkMarketModel(model)
}

func (source openRouterModel) marketPrices() (map[string]*float64, error) {
	pricing := source.Pricing
	if pricing.Prompt == nil || pricing.Completion == nil {
		return nil, errors.New("pricing needs both prompt and completion")
	}
	// OpenRouter uses this pair for endpoints whose prices depend on the routed model.
	if *pricing.Prompt == "-1" && *pricing.Completion == "-1" {
		return nil, nil
	}
	prices := make(map[string]*float64, 4)
	for _, entry := range []struct {
		kind  string
		value *string
	}{
		{"input", pricing.Prompt},
		{"output", pricing.Completion},
		{"cached", pricing.InputCacheRead},
		{"written", pricing.InputCacheWrite},
	} {
		if entry.value == nil {
			continue
		}
		var perToken *float64
		if err := json.Unmarshal([]byte(*entry.value), &perToken); err != nil || perToken == nil {
			return nil, fmt.Errorf("invalid public price for %q", entry.kind)
		}
		perMillion := *perToken * 1_000_000
		if perMillion < 0 || math.IsInf(perMillion, 0) {
			return nil, fmt.Errorf("invalid public price for %q", entry.kind)
		}
		prices[entry.kind] = &perMillion
	}
	return prices, nil
}
