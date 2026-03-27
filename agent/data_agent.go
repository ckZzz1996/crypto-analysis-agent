package agent

import (
	"context"
	"log"

	"crypto-analysis-agent/model"
	"crypto-analysis-agent/tools"
)

// DataAgent fetches market data and computes technical indicators
type DataAgent struct {
	priceTool     *tools.PriceTool
	technicalTool *tools.TechnicalTool
}

func NewDataAgent(priceTool *tools.PriceTool, technicalTool *tools.TechnicalTool) *DataAgent {
	return &DataAgent{
		priceTool:     priceTool,
		technicalTool: technicalTool,
	}
}

func (a *DataAgent) Name() string { return "DataAgent" }

// Fetch retrieves price data and technical indicators for the given plan
func (a *DataAgent) Fetch(ctx context.Context, plan *model.AnalysisPlan) (*model.MarketData, error) {
	log.Printf("[DataAgent] Fetching market data for: %s", plan.Symbol)

	// Fetch price data
	price, err := a.priceTool.GetPrice(ctx, plan.Symbol)
	if err != nil {
		log.Printf("[DataAgent] Warning: price fetch failed: %v", err)
		// Return minimal data on failure
		return &model.MarketData{
			Price:      nil,
			Indicators: nil,
		}, nil
	}
	log.Printf("[DataAgent] Price: $%.2f (24h: %.2f%%)", price.CurrentPrice, price.PriceChangePct24h)

	// Compute technical indicators
	indicators, err := a.technicalTool.Analyze(ctx, plan.Symbol, 30)
	if err != nil {
		log.Printf("[DataAgent] Warning: technical analysis failed: %v", err)
		indicators = nil
	} else {
		log.Printf("[DataAgent] Technical: MA7=%.2f MA30=%.2f RSI=%.2f Trend=%s",
			indicators.MA7, indicators.MA30, indicators.RSI14, indicators.Trend)
	}

	return &model.MarketData{
		Price:      price,
		Indicators: indicators,
	}, nil
}
