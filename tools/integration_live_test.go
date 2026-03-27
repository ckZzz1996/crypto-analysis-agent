package tools_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"crypto-analysis-agent/config"
	"crypto-analysis-agent/tools"
)

// Set RUN_LIVE_TOOLS=1 to enable these integration tests.
// They hit real external APIs (CoinGecko, NewsAPI/CryptoPanic, Twitter/Reddit).
func requireLive(t *testing.T) {
	t.Helper()
	if os.Getenv("RUN_LIVE_TOOLS") != "1" {
		t.Skip("set RUN_LIVE_TOOLS=1 to run live tool integration tests")
	}
}

func TestLivePriceTool(t *testing.T) {
	requireLive(t)
	cfg := config.Load()
	tool := tools.NewPriceTool(cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	data, err := tool.GetPrice(ctx, "bitcoin")
	if err != nil {
		t.Fatalf("price tool failed: %v", err)
	}
	if data == nil || data.CurrentPrice <= 0 {
		t.Fatalf("unexpected price data: %+v", data)
	}
}

func TestLiveTechnicalTool(t *testing.T) {
	requireLive(t)
	cfg := config.Load()
	priceTool := tools.NewPriceTool(cfg)
	techTool := tools.NewTechnicalTool(cfg, priceTool)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	ind, err := techTool.Analyze(ctx, "bitcoin", 30)
	if err != nil {
		t.Fatalf("technical tool failed: %v", err)
	}
	if ind == nil || ind.RSI14 <= 0 {
		t.Fatalf("unexpected indicators: %+v", ind)
	}
}

func TestLiveNewsTool(t *testing.T) {
	requireLive(t)
	cfg := config.Load()
	news := tools.NewNewsTool(cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	result, err := news.SearchNews(ctx, "bitcoin", 5)
	if err != nil {
		t.Fatalf("news tool failed: %v", err)
	}
	if result == nil || len(result.Items) == 0 {
		t.Fatalf("no news returned: %+v", result)
	}
}

func TestLiveSocialTool(t *testing.T) {
	requireLive(t)
	cfg := config.Load()
	social := tools.NewTwitterTool(cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	posts, err := social.SearchPosts(ctx, "bitcoin", 10)
	if err != nil {
		t.Fatalf("social tool failed: %v", err)
	}
	if len(posts) == 0 {
		t.Fatalf("no social posts returned")
	}
}

func TestLiveOnchainTool(t *testing.T) {
	requireLive(t)

	tool := tools.NewOnchainTool()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	result, err := tool.Execute(ctx, map[string]interface{}{"symbol": "bitcoin"})
	if err != nil {
		t.Fatalf("onchain tool failed: %v", err)
	}
	if result == "" {
		t.Fatal("onchain tool returned empty result")
	}
	t.Logf("Onchain result (first 500 chars): %s", truncateForLog(result, 500))

	// Verify it returns valid JSON
	var data map[string]interface{}
	if err := json.Unmarshal([]byte(result), &data); err != nil {
		t.Fatalf("onchain tool returned invalid JSON: %v", err)
	}
	// Should have some on-chain fields
	if _, ok := data["symbol"]; !ok {
		t.Error("expected 'symbol' field in result")
	}
}

func TestLiveMacroTool(t *testing.T) {
	requireLive(t)

	tool := tools.NewMacroTool()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	result, err := tool.Execute(ctx, map[string]interface{}{"days": float64(3)})
	if err != nil {
		t.Fatalf("macro tool failed: %v", err)
	}
	if result == "" {
		t.Fatal("macro tool returned empty result")
	}
	t.Logf("Macro result (first 500 chars): %s", truncateForLog(result, 500))

	// Verify it returns valid JSON
	var data map[string]interface{}
	if err := json.Unmarshal([]byte(result), &data); err != nil {
		t.Fatalf("macro tool returned invalid JSON: %v", err)
	}
}

func truncateForLog(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
