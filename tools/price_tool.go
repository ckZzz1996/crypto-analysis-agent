package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"crypto-analysis-agent/config"
	"crypto-analysis-agent/model"
)

// PriceTool fetches real-time crypto price data from CoinGecko
type PriceTool struct {
	cfg    *config.Config
	client *http.Client
}

func NewPriceTool(cfg *config.Config) *PriceTool {
	return &PriceTool{
		cfg:    cfg,
		client: &http.Client{Timeout: 15 * time.Second},
	}
}

func (t *PriceTool) Name() string { return "get_crypto_price" }
func (t *PriceTool) Description() string {
	return "Get real-time price, market cap, 24h volume and price change for a cryptocurrency."
}
func (t *PriceTool) Parameters() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"symbol": map[string]interface{}{
				"type":        "string",
				"description": "CoinGecko coin ID, e.g. 'bitcoin', 'ethereum', 'solana'",
			},
		},
		"required": []string{"symbol"},
	}
}

// Call implements langchaingo tools.Tool interface — parses JSON input string
func (t *PriceTool) Call(ctx context.Context, input string) (string, error) {
	var args map[string]interface{}
	if err := json.Unmarshal([]byte(input), &args); err != nil {
		args = map[string]interface{}{"symbol": input}
	}
	return t.Execute(ctx, args)
}

func (t *PriceTool) Execute(ctx context.Context, args map[string]interface{}) (string, error) {
	symbol, _ := args["symbol"].(string)
	if symbol == "" {
		return "", fmt.Errorf("symbol is required")
	}

	data, err := t.GetPrice(ctx, symbol)
	if err != nil {
		return "", err
	}

	b, _ := json.MarshalIndent(data, "", "  ")
	return string(b), nil
}

// GetPrice fetches price data for a coin
func (t *PriceTool) GetPrice(ctx context.Context, coinID string) (*model.PriceData, error) {
	baseURL := t.cfg.CoinGeckoBaseURL
	endpoint := fmt.Sprintf("%s/coins/markets", baseURL)

	params := url.Values{}
	params.Set("vs_currency", "usd")
	params.Set("ids", coinID)
	params.Set("order", "market_cap_desc")
	params.Set("per_page", "1")
	params.Set("page", "1")
	params.Set("sparkline", "false")
	params.Set("price_change_percentage", "24h,7d")

	reqURL := endpoint + "?" + params.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if t.cfg.CoinGeckoAPIKey != "" {
		req.Header.Set("x-cg-demo-api-key", t.cfg.CoinGeckoAPIKey)
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("CoinGecko request failed: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("CoinGecko API error %d: %s", resp.StatusCode, string(body))
	}

	var coins []coinGeckoMarket
	if err := json.Unmarshal(body, &coins); err != nil {
		return nil, fmt.Errorf("failed to parse CoinGecko response: %w", err)
	}
	if len(coins) == 0 {
		return nil, fmt.Errorf("coin '%s' not found", coinID)
	}

	c := coins[0]
	return &model.PriceData{
		Symbol:            c.Symbol,
		Name:              c.Name,
		CurrentPrice:      c.CurrentPrice,
		PriceChange24h:    c.PriceChange24h,
		PriceChangePct24h: c.PriceChangePercentage24h,
		PriceChange7d:     c.PriceChangePercentage7d,
		MarketCap:         c.MarketCap,
		Volume24h:         c.TotalVolume,
		High24h:           c.High24h,
		Low24h:            c.Low24h,
		CirculatingSupply: c.CirculatingSupply,
		UpdatedAt:         time.Now(),
	}, nil
}

// GetOHLCV fetches historical OHLCV data for technical analysis
func (t *PriceTool) GetOHLCV(ctx context.Context, coinID string, days int) ([]model.OHLCV, error) {
	baseURL := t.cfg.CoinGeckoBaseURL
	endpoint := fmt.Sprintf("%s/coins/%s/ohlc", baseURL, coinID)

	params := url.Values{}
	params.Set("vs_currency", "usd")
	params.Set("days", fmt.Sprintf("%d", days))

	reqURL := endpoint + "?" + params.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if t.cfg.CoinGeckoAPIKey != "" {
		req.Header.Set("x-cg-demo-api-key", t.cfg.CoinGeckoAPIKey)
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("CoinGecko OHLCV request failed: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("CoinGecko OHLCV error %d: %s", resp.StatusCode, string(body))
	}

	// CoinGecko returns [[timestamp, open, high, low, close], ...]
	var raw [][]float64
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("failed to parse OHLCV: %w", err)
	}

	ohlcv := make([]model.OHLCV, 0, len(raw))
	for _, point := range raw {
		if len(point) < 5 {
			continue
		}
		ohlcv = append(ohlcv, model.OHLCV{
			Timestamp: time.UnixMilli(int64(point[0])),
			Open:      point[1],
			High:      point[2],
			Low:       point[3],
			Close:     point[4],
		})
	}
	return ohlcv, nil
}

// coinGeckoMarket represents CoinGecko /coins/markets response item
type coinGeckoMarket struct {
	ID                       string  `json:"id"`
	Symbol                   string  `json:"symbol"`
	Name                     string  `json:"name"`
	CurrentPrice             float64 `json:"current_price"`
	MarketCap                float64 `json:"market_cap"`
	TotalVolume              float64 `json:"total_volume"`
	High24h                  float64 `json:"high_24h"`
	Low24h                   float64 `json:"low_24h"`
	PriceChange24h           float64 `json:"price_change_24h"`
	PriceChangePercentage24h float64 `json:"price_change_percentage_24h"`
	PriceChangePercentage7d  float64 `json:"price_change_percentage_7d_in_currency"`
	CirculatingSupply        float64 `json:"circulating_supply"`
}
