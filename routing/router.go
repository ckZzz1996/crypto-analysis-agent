// Package routing provides a lightweight semantic intent classifier that runs
// BEFORE the main pipeline, classifying user questions into named intents.
//
// Benefits:
//   - Reduces token cost: "BTC现在多少钱" skips full research, uses minimal plan
//   - Better plans: PlanAndSolveAgent receives a targeted hint per intent
//   - Faster routing: one lightweight LLM call (~150ms) guides the heavy pipeline
//
// Intent hierarchy:
//
//	price_query      → minimal pipeline: data task only, no news/sentiment
//	simple_analysis  → standard single-asset pipeline (default)
//	comparison       → meta_plan path forced if ≥ 2 symbols
//	macro_analysis   → macro-heavy: get_macro_indicators prioritised
//	onchain          → on-chain focused: get_onchain_data prioritised
//	unknown          → safe fallback → simple_analysis behaviour
package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"crypto-analysis-agent/llm"
	"crypto-analysis-agent/observability"
)

// ──────────────────────────────────────────────
// Intent types
// ──────────────────────────────────────────────

// Intent identifies the semantic category of a user question.
type Intent string

const (
	IntentPriceQuery    Intent = "price_query"    // "BTC现在多少钱" → minimal pipeline
	IntentSimpleAnalysis Intent = "simple_analysis" // "分析BTC"      → standard pipeline
	IntentComparison    Intent = "comparison"       // "对比BTC和ETH" → meta_plan path
	IntentMacroAnalysis Intent = "macro_analysis"   // "加息对BTC影响" → macro-heavy
	IntentOnchain       Intent = "onchain"          // "BTC链上数据"   → onchain-focused
	IntentUnknown       Intent = "unknown"          // safe fallback
)

// RouteResult is the output of the classifier.
type RouteResult struct {
	Intent        Intent   `json:"intent"`
	PrimarySymbol string   `json:"primary_symbol"` // normalized CoinGecko ID
	Symbols       []string `json:"symbols"`         // all detected symbols
	Confidence    float64  `json:"confidence"`      // 0.0–1.0
	Reason        string   `json:"reason"`          // human-readable explanation
}

// GetIntent implements workflow.IntentRouteResult.
func (r *RouteResult) GetIntent() string { return string(r.Intent) }

// GetPrimarySymbol implements workflow.IntentRouteResult.
func (r *RouteResult) GetPrimarySymbol() string { return r.PrimarySymbol }

// PlanHint returns a concise instruction string to inject into the PlanAndSolveAgent
// prompt, steering it towards intent-appropriate task selection.
func (r *RouteResult) PlanHint() string {
	switch r.Intent {
	case IntentPriceQuery:
		return fmt.Sprintf(
			"[Router: price_query] User wants a quick price/market overview for %s. "+
				"Generate ONLY: one data task (get_crypto_price + get_technical_analysis) "+
				"and one brief report task. Skip news and sentiment tasks.",
			r.PrimarySymbol)
	case IntentComparison:
		syms := strings.Join(r.Symbols, ", ")
		return fmt.Sprintf(
			"[Router: comparison] Multi-asset comparison requested: %s. "+
				"Create independent parallel data/research tasks for each symbol. "+
				"Add a final reasoning task to compare them side-by-side.",
			syms)
	case IntentMacroAnalysis:
		return fmt.Sprintf(
			"[Router: macro_analysis] Macro/regulatory impact analysis for %s. "+
				"Include get_macro_indicators tool. "+
				"Add a heavy reasoning task to analyse macro-to-price causality.",
			r.PrimarySymbol)
	case IntentOnchain:
		return fmt.Sprintf(
			"[Router: onchain] On-chain focused analysis for %s. "+
				"Prioritise get_onchain_data tool (hash rate, whale activity, fees). "+
				"Include a reason task interpreting on-chain signals.",
			r.PrimarySymbol)
	default:
		return "" // no hint needed for standard pipeline
	}
}

// ──────────────────────────────────────────────
// Router
// ──────────────────────────────────────────────

const routerSystemPrompt = `You are a concise intent classifier for a crypto financial analysis system.

Classify the question into EXACTLY ONE intent:
- price_query:     Pure price / market-cap check.  e.g. "BTC多少钱", "ETH price now", "比特币价格"
- simple_analysis: Standard single-asset analysis. e.g. "分析BTC", "Analyze Ethereum trend"
- comparison:      Multi-asset comparison.          e.g. "对比BTC和ETH", "BTC vs SOL vs BNB"
- macro_analysis:  Macro / regulatory impact.       e.g. "加息对BTC影响", "SEC crypto regulation"
- onchain:         On-chain metrics focused.        e.g. "BTC链上数据", "ETH gas fees", "鲸鱼动向"
- unknown:         Cannot classify (safe fallback → simple_analysis behaviour)

Symbol normalization to CoinGecko IDs:
  btc/bitcoin→bitcoin, eth/ethereum→ethereum, sol/solana→solana,
  bnb→binancecoin, xrp→ripple, ada→cardano, doge→dogecoin,
  avax→avalanche-2, dot→polkadot, matic/pol→matic-network

Respond ONLY with valid JSON:
{
  "intent": "simple_analysis",
  "primary_symbol": "bitcoin",
  "symbols": ["bitcoin"],
  "confidence": 0.92,
  "reason": "User requests a standard single-asset analysis of BTC"
}`

// LLMCaller is the minimal interface the Router needs from the LLM client.
type LLMCaller interface {
	ChatWithPurpose(ctx context.Context, purpose llm.Purpose, system, user string) (string, error)
}

// Router classifies incoming questions into intents using a single lightweight LLM call.
// On any error it returns a safe fallback (IntentSimpleAnalysis) so the pipeline
// is never blocked by a routing failure.
type Router struct {
	llm LLMCaller
}

// NewRouter creates a new Router backed by the given LLM client.
func NewRouter(llmCaller LLMCaller) *Router {
	return &Router{llm: llmCaller}
}

// Route classifies the question. Always returns a non-nil *RouteResult.
// On LLM error or parse failure, returns IntentSimpleAnalysis with confidence=0.
func (r *Router) Route(ctx context.Context, question string) *RouteResult {
	start := time.Now()
	ctx, span := observability.Start(ctx, "router.classify",
		"question_len", fmt.Sprintf("%d", len(question)))
	defer span.End()

	resp, err := r.llm.ChatWithPurpose(ctx, llm.PurposeToolCall,
		routerSystemPrompt, "Question: "+question)
	if err != nil {
		log.Printf("[router] LLM error (fallback to simple_analysis): %v", err)
		return &RouteResult{Intent: IntentSimpleAnalysis, Confidence: 0, Reason: "router error"}
	}

	s := strings.Index(resp, "{")
	e := strings.LastIndex(resp, "}")
	if s == -1 || e <= s {
		log.Printf("[router] no JSON in response (fallback): %q", resp)
		return &RouteResult{Intent: IntentSimpleAnalysis, Confidence: 0, Reason: "parse error"}
	}

	var result RouteResult
	if err := json.Unmarshal([]byte(resp[s:e+1]), &result); err != nil {
		log.Printf("[router] JSON parse error (fallback): %v", err)
		return &RouteResult{Intent: IntentSimpleAnalysis, Confidence: 0, Reason: "parse error"}
	}

	// Normalise: unknown falls through to simple_analysis
	if result.Intent == IntentUnknown || result.Intent == "" {
		result.Intent = IntentSimpleAnalysis
	}
	// Ensure primary symbol populated
	if result.PrimarySymbol == "" && len(result.Symbols) > 0 {
		result.PrimarySymbol = result.Symbols[0]
	}

	log.Printf("[router] intent=%-18s symbol=%-12s confidence=%.2f (%s)",
		result.Intent, result.PrimarySymbol, result.Confidence,
		time.Since(start).Round(time.Millisecond))
	span.SetAttr("intent", string(result.Intent))
	span.SetAttr("symbol", result.PrimarySymbol)
	span.SetAttr("confidence", fmt.Sprintf("%.2f", result.Confidence))

	return &result
}




