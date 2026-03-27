package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"
)

// MacroTool fetches macroeconomic indicators relevant to crypto markets.
// Uses free public APIs:
//   - Fear & Greed Index (alternative.me)
//   - USD Index / DXY approximation (exchangerate.host)
//
// No API key required.
type MacroTool struct {
	client *http.Client
}

func NewMacroTool() *MacroTool {
	return &MacroTool{
		client: &http.Client{Timeout: 15 * time.Second},
	}
}

func (t *MacroTool) Name() string { return "get_macro_indicators" }
func (t *MacroTool) Description() string {
	return "Fetch macroeconomic indicators: Crypto Fear & Greed Index, and USD strength. Useful for understanding macro environment impact on crypto."
}

func (t *MacroTool) Parameters() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"days": map[string]interface{}{
				"type":        "integer",
				"description": "Number of days of Fear & Greed history (1-30, default 7)",
			},
		},
		"required": []string{},
	}
}

func (t *MacroTool) Call(ctx context.Context, input string) (string, error) {
	return t.Execute(ctx, map[string]interface{}{"days": 7})
}

func (t *MacroTool) Execute(ctx context.Context, args map[string]interface{}) (string, error) {
	days := 7
	if d, ok := args["days"].(float64); ok && d > 0 && d <= 30 {
		days = int(d)
	}

	result := map[string]interface{}{}

	// 1. Crypto Fear & Greed Index
	if fng, err := t.fetchFearAndGreed(ctx, days); err != nil {
		log.Printf("[macro] Fear & Greed error: %v", err)
		result["fear_greed_error"] = err.Error()
	} else {
		result["fear_greed"] = fng
	}

	// 2. USD strength (EUR/USD as proxy for DXY direction)
	if usd, err := t.fetchUSDStrength(ctx); err != nil {
		log.Printf("[macro] USD strength error: %v", err)
		result["usd_error"] = err.Error()
	} else {
		result["usd_strength"] = usd
	}

	data, _ := json.Marshal(result)
	return string(data), nil
}

func (t *MacroTool) fetchFearAndGreed(ctx context.Context, days int) (interface{}, error) {
	url := fmt.Sprintf("https://api.alternative.me/fng/?limit=%d&format=json", days)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("alternative.me request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("alternative.me status %d", resp.StatusCode)
	}

	body, _ := io.ReadAll(resp.Body)
	var raw map[string]interface{}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}

	dataArr, ok := raw["data"].([]interface{})
	if !ok || len(dataArr) == 0 {
		return nil, fmt.Errorf("no Fear & Greed data")
	}

	var entries []map[string]interface{}
	for _, item := range dataArr {
		if m, ok := item.(map[string]interface{}); ok {
			entry := map[string]interface{}{
				"value": m["value"],
				"label": m["value_classification"],
			}
			if ts, ok := m["timestamp"].(string); ok {
				if t, err := time.Parse("1136239445", ts); err == nil {
					entry["date"] = t.Format("2006-01-02")
				}
			}
			entries = append(entries, entry)
		}
	}

	return map[string]interface{}{
		"current": entries[0],
		"history": entries,
	}, nil
}

func (t *MacroTool) fetchUSDStrength(ctx context.Context) (interface{}, error) {
	// Use exchangerate.host for EUR/USD as a DXY proxy
	url := "https://open.er-api.com/v6/latest/USD"
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("exchange rate API failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("exchange rate API status %d", resp.StatusCode)
	}

	body, _ := io.ReadAll(resp.Body)
	var raw map[string]interface{}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}

	rates, ok := raw["rates"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("no rates data")
	}

	// Extract key currency pairs vs USD
	result := map[string]interface{}{}
	for _, curr := range []string{"EUR", "GBP", "JPY", "CNY"} {
		if v, ok := rates[curr]; ok {
			result["USD_"+curr] = v
		}
	}

	// Simple USD strength assessment
	eurRate, _ := rates["EUR"].(float64)
	if eurRate > 0 {
		if eurRate < 0.88 {
			result["assessment"] = "USD strong (EUR/USD low)"
		} else if eurRate > 0.95 {
			result["assessment"] = "USD weak (EUR/USD high)"
		} else {
			result["assessment"] = "USD neutral"
		}
	}

	return result, nil
}
