package llm

// ── LLM Model Pricing Table ──────────────────────────────────────────────────
// Prices are in USD per 1 million tokens (input, output).
// Updated: 2026-Q1. Adjust as providers update pricing.

// modelPricing maps model name → [inputPricePerM, outputPricePerM] in USD.
var modelPricing = map[string][2]float64{
	// OpenAI
	"gpt-4.1":             {2.00, 8.00},
	"gpt-4.1-mini":        {0.40, 1.60},
	"gpt-4.1-nano":        {0.10, 0.40},
	"gpt-4o":              {2.50, 10.00},
	"gpt-4o-mini":         {0.15, 0.60},
	"o3":                  {10.00, 40.00},
	"o3-mini":             {1.10, 4.40},
	"o4-mini":             {1.10, 4.40},
	"gpt-4-turbo":         {10.00, 30.00},

	// Anthropic Claude
	"claude-opus-4-5":         {15.00, 75.00},
	"claude-sonnet-4-5":       {3.00, 15.00},
	"claude-haiku-3-5":        {0.80, 4.00},
	"claude-3-opus-20240229":  {15.00, 75.00},
	"claude-3-5-sonnet-20241022": {3.00, 15.00},

	// Google Gemini
	"gemini-2.5-pro":       {1.25, 10.00},
	"gemini-2.5-flash":     {0.075, 0.30},
	"gemini-2.0-flash":     {0.075, 0.30},
	"gemini-2.0-flash-exp": {0.075, 0.30},
	"gemini-1.5-pro":       {1.25, 5.00},
	"gemini-1.5-flash":     {0.075, 0.30},
}

// fallbackPricing is used when model name is not in the table.
// Uses gpt-4o-mini pricing as a conservative estimate.
var fallbackPricing = [2]float64{0.15, 0.60}

// EstimateCost calculates the estimated USD cost for a given number of tokens.
// Returns 0 for unknown models (uses fallback pricing as a low estimate).
func EstimateCost(modelName string, inputTokens, outputTokens int64) float64 {
	pricing, ok := modelPricing[modelName]
	if !ok {
		pricing = fallbackPricing
	}
	inputCost := float64(inputTokens) / 1_000_000 * pricing[0]
	outputCost := float64(outputTokens) / 1_000_000 * pricing[1]
	return inputCost + outputCost
}

// KnownModel returns true if the model name is in the pricing table.
func KnownModel(modelName string) bool {
	_, ok := modelPricing[modelName]
	return ok
}

