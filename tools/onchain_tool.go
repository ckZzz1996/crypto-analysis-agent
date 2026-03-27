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

// OnchainTool fetches on-chain data from public APIs (Blockchain.com + Mempool.space).
// Provides: hash rate, difficulty, mempool size, avg block time, and fee estimates.
// No API key required — uses free public endpoints.
type OnchainTool struct {
	client *http.Client
}

func NewOnchainTool() *OnchainTool {
	return &OnchainTool{
		client: &http.Client{Timeout: 15 * time.Second},
	}
}

func (t *OnchainTool) Name() string { return "get_onchain_data" }
func (t *OnchainTool) Description() string {
	return "Fetch Bitcoin on-chain metrics: hash rate, difficulty, mempool, fees, block stats. Only supports Bitcoin."
}

func (t *OnchainTool) Parameters() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"symbol": map[string]interface{}{
				"type":        "string",
				"description": "Asset symbol (currently only 'bitcoin' is supported)",
			},
		},
		"required": []string{"symbol"},
	}
}

func (t *OnchainTool) Call(ctx context.Context, input string) (string, error) {
	return t.Execute(ctx, map[string]interface{}{"symbol": "bitcoin"})
}

func (t *OnchainTool) Execute(ctx context.Context, args map[string]interface{}) (string, error) {
	symbol, _ := args["symbol"].(string)
	if symbol != "bitcoin" && symbol != "btc" {
		return "", fmt.Errorf("on-chain data currently only supports bitcoin, got: %s", symbol)
	}

	result := map[string]interface{}{
		"symbol": "bitcoin",
	}

	// 1. Blockchain.com stats (hash rate, difficulty, etc.)
	if stats, err := t.fetchBlockchainStats(ctx); err != nil {
		log.Printf("[onchain] Blockchain.com stats error: %v", err)
		result["blockchain_stats_error"] = err.Error()
	} else {
		for k, v := range stats {
			result[k] = v
		}
	}

	// 2. Mempool.space fee estimates
	if fees, err := t.fetchMempoolFees(ctx); err != nil {
		log.Printf("[onchain] Mempool fees error: %v", err)
	} else {
		result["fee_estimates"] = fees
	}

	data, _ := json.Marshal(result)
	return string(data), nil
}

func (t *OnchainTool) fetchBlockchainStats(ctx context.Context) (map[string]interface{}, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "https://api.blockchain.info/stats", nil)
	if err != nil {
		return nil, err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("blockchain.info request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("blockchain.info status %d", resp.StatusCode)
	}

	body, _ := io.ReadAll(resp.Body)
	var raw map[string]interface{}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}

	// Extract key metrics
	stats := map[string]interface{}{}
	if v, ok := raw["hash_rate"]; ok {
		stats["hash_rate_gh"] = v // GH/s
	}
	if v, ok := raw["difficulty"]; ok {
		stats["difficulty"] = v
	}
	if v, ok := raw["n_tx"]; ok {
		stats["transactions_24h"] = v
	}
	if v, ok := raw["n_blocks_mined"]; ok {
		stats["blocks_mined_24h"] = v
	}
	if v, ok := raw["minutes_between_blocks"]; ok {
		stats["avg_block_time_min"] = v
	}
	if v, ok := raw["totalbc"]; ok {
		// totalbc is in satoshi
		if f, ok := v.(float64); ok {
			stats["total_btc_mined"] = f / 1e8
		}
	}
	return stats, nil
}

func (t *OnchainTool) fetchMempoolFees(ctx context.Context) (map[string]interface{}, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "https://mempool.space/api/v1/fees/recommended", nil)
	if err != nil {
		return nil, err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mempool.space request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("mempool.space status %d", resp.StatusCode)
	}

	body, _ := io.ReadAll(resp.Body)
	var fees map[string]interface{}
	if err := json.Unmarshal(body, &fees); err != nil {
		return nil, err
	}
	return fees, nil
}
