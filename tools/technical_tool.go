package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"time"

	"crypto-analysis-agent/config"
	"crypto-analysis-agent/model"
)

// TechnicalTool computes technical indicators (MA, RSI, MACD) from price data
type TechnicalTool struct {
	cfg       *config.Config
	priceTool *PriceTool
	client    *http.Client
}

func NewTechnicalTool(cfg *config.Config, priceTool *PriceTool) *TechnicalTool {
	return &TechnicalTool{
		cfg:       cfg,
		priceTool: priceTool,
		client:    &http.Client{Timeout: 20 * time.Second},
	}
}

func (t *TechnicalTool) Name() string { return "get_technical_analysis" }
func (t *TechnicalTool) Description() string {
	return "Calculate technical indicators (MA7, MA30, RSI14, MACD) for a cryptocurrency using historical price data."
}
func (t *TechnicalTool) Parameters() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"symbol": map[string]interface{}{
				"type":        "string",
				"description": "CoinGecko coin ID, e.g. 'bitcoin'",
			},
			"days": map[string]interface{}{
				"type":        "integer",
				"description": "Number of days of historical data to use (default: 30)",
				"default":     30,
			},
		},
		"required": []string{"symbol"},
	}
}

// Call implements langchaingo tools.Tool interface — parses JSON input string
func (t *TechnicalTool) Call(ctx context.Context, input string) (string, error) {
	var args map[string]interface{}
	if err := json.Unmarshal([]byte(input), &args); err != nil {
		args = map[string]interface{}{"symbol": input}
	}
	return t.Execute(ctx, args)
}

func (t *TechnicalTool) Execute(ctx context.Context, args map[string]interface{}) (string, error) {
	symbol, _ := args["symbol"].(string)
	if symbol == "" {
		return "", fmt.Errorf("symbol is required")
	}
	days := 30
	if d, ok := args["days"].(float64); ok {
		days = int(d)
	}

	indicators, err := t.Analyze(ctx, symbol, days)
	if err != nil {
		return "", err
	}

	b, _ := json.MarshalIndent(indicators, "", "  ")
	return string(b), nil
}

// Analyze fetches OHLCV data and computes indicators
func (t *TechnicalTool) Analyze(ctx context.Context, coinID string, days int) (*model.TechnicalIndicators, error) {
	// Fetch more data to have enough for MA30 + MACD
	fetchDays := days
	if fetchDays < 35 {
		fetchDays = 35
	}

	ohlcv, err := t.priceTool.GetOHLCV(ctx, coinID, fetchDays)
	if err != nil {
		return nil, fmt.Errorf("failed to get OHLCV: %w", err)
	}
	if len(ohlcv) < 10 {
		return nil, fmt.Errorf("insufficient OHLCV data: got %d points", len(ohlcv))
	}

	closes := make([]float64, len(ohlcv))
	for i, c := range ohlcv {
		closes[i] = c.Close
	}

	ma7 := calcSMA(closes, 7)
	ma30 := calcSMA(closes, 30)
	rsi := calcRSI(closes, 14)
	macd, signal, hist := calcMACD(closes, 12, 26, 9)

	trend := "neutral"
	if ma7 > ma30 && rsi > 55 {
		trend = "bullish"
	} else if ma7 < ma30 && rsi < 45 {
		trend = "bearish"
	}

	return &model.TechnicalIndicators{
		MA7:        roundFloat(ma7, 2),
		MA30:       roundFloat(ma30, 2),
		RSI14:      roundFloat(rsi, 2),
		MACD:       roundFloat(macd, 4),
		MACDSignal: roundFloat(signal, 4),
		MACDHist:   roundFloat(hist, 4),
		Trend:      trend,
		UpdatedAt:  time.Now(),
	}, nil
}

// GetSimpleMA fetches closing prices from CoinGecko market chart endpoint
func (t *TechnicalTool) getClosingPrices(ctx context.Context, coinID string, days int) ([]float64, error) {
	baseURL := t.cfg.CoinGeckoBaseURL
	endpoint := fmt.Sprintf("%s/coins/%s/market_chart", baseURL, coinID)

	params := url.Values{}
	params.Set("vs_currency", "usd")
	params.Set("days", fmt.Sprintf("%d", days))
	params.Set("interval", "daily")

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
		return nil, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("market chart error %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		Prices [][]float64 `json:"prices"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}

	prices := make([]float64, 0, len(result.Prices))
	for _, p := range result.Prices {
		if len(p) >= 2 {
			prices = append(prices, p[1])
		}
	}
	return prices, nil
}

// ──── Technical Indicator Calculations ────

func calcSMA(data []float64, period int) float64 {
	if len(data) < period {
		period = len(data)
	}
	recent := data[len(data)-period:]
	sum := 0.0
	for _, v := range recent {
		sum += v
	}
	return sum / float64(period)
}

func calcEMA(data []float64, period int) []float64 {
	if len(data) == 0 {
		return nil
	}
	ema := make([]float64, len(data))
	k := 2.0 / float64(period+1)
	ema[0] = data[0]
	for i := 1; i < len(data); i++ {
		ema[i] = data[i]*k + ema[i-1]*(1-k)
	}
	return ema
}

func calcRSI(data []float64, period int) float64 {
	if len(data) < period+1 {
		return 50.0
	}
	gains, losses := 0.0, 0.0
	for i := len(data) - period; i < len(data); i++ {
		diff := data[i] - data[i-1]
		if diff > 0 {
			gains += diff
		} else {
			losses -= diff
		}
	}
	if losses == 0 {
		return 100.0
	}
	rs := (gains / float64(period)) / (losses / float64(period))
	return 100.0 - (100.0 / (1.0 + rs))
}

func calcMACD(data []float64, fastPeriod, slowPeriod, signalPeriod int) (macd, signal, hist float64) {
	if len(data) < slowPeriod {
		return 0, 0, 0
	}
	fast := calcEMA(data, fastPeriod)
	slow := calcEMA(data, slowPeriod)

	macdLine := make([]float64, len(data))
	for i := range data {
		macdLine[i] = fast[i] - slow[i]
	}

	signalLine := calcEMA(macdLine, signalPeriod)

	lastMACD := macdLine[len(macdLine)-1]
	lastSignal := signalLine[len(signalLine)-1]
	return lastMACD, lastSignal, lastMACD - lastSignal
}

func roundFloat(val float64, precision int) float64 {
	p := math.Pow(10, float64(precision))
	return math.Round(val*p) / p
}
