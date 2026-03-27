package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"crypto-analysis-agent/llm"
	"crypto-analysis-agent/model"
)

// PlannerAgent analyzes the user question and creates an analysis plan
type PlannerAgent struct {
	llm *llm.Client
}

func NewPlannerAgent(llmClient *llm.Client) *PlannerAgent {
	return &PlannerAgent{llm: llmClient}
}

func (a *PlannerAgent) Name() string { return "PlannerAgent" }

var systemPrompt = `You are a financial research planner. Your job is to analyze user questions about cryptocurrencies or stocks and extract structured analysis plans.

Given a user question, you must:
1. Identify the target asset (e.g., bitcoin, ethereum, solana, BNB)
2. Normalize the coin name to CoinGecko ID format (lowercase, e.g., "bitcoin" not "BTC")
3. Identify a short display name (e.g., "BTC")
4. Determine the analysis focus (e.g., "price surge analysis", "why is it falling", "long-term outlook")
5. List the research tasks needed

Always respond with valid JSON only. Example:
{
  "symbol": "bitcoin",
  "display_name": "BTC",
  "focus": "recent price surge reasons",
  "tasks": ["research", "data", "sentiment", "report"]
}

Common CoinGecko IDs:
- BTC/Bitcoin → "bitcoin"
- ETH/Ethereum → "ethereum"  
- SOL/Solana → "solana"
- BNB → "binancecoin"
- XRP → "ripple"
- ADA/Cardano → "cardano"
- DOGE → "dogecoin"
- AVAX/Avalanche → "avalanche-2"
- DOT/Polkadot → "polkadot"
- MATIC/Polygon → "matic-network"`

// Plan analyzes the user question and returns a structured plan
func (a *PlannerAgent) Plan(ctx context.Context, question string) (*model.AnalysisPlan, error) {
	log.Printf("[PlannerAgent] Planning analysis for: %s", question)

	response, err := a.llm.Chat(ctx, systemPrompt, question)
	if err != nil {
		return nil, fmt.Errorf("PlannerAgent LLM error: %w", err)
	}

	// Extract JSON from response
	jsonStr := extractJSON(response)
	if jsonStr == "" {
		return nil, fmt.Errorf("PlannerAgent: no JSON found in response: %s", response)
	}

	var plan model.AnalysisPlan
	if err := json.Unmarshal([]byte(jsonStr), &plan); err != nil {
		return nil, fmt.Errorf("PlannerAgent: failed to parse plan JSON: %w\nResponse: %s", err, response)
	}

	// Validate
	if plan.Symbol == "" {
		return nil, fmt.Errorf("PlannerAgent: could not identify asset symbol from question")
	}
	if len(plan.Tasks) == 0 {
		plan.Tasks = []string{"research", "data", "sentiment", "report"}
	}

	log.Printf("[PlannerAgent] Plan created: symbol=%s, displayName=%s, focus=%s",
		plan.Symbol, plan.DisplayName, plan.Focus)
	return &plan, nil
}

// extractJSON pulls JSON object from a string (handles markdown code blocks)
func extractJSON(s string) string {
	s = strings.TrimSpace(s)

	// Remove markdown code block if present
	if idx := strings.Index(s, "```json"); idx != -1 {
		s = s[idx+7:]
		if end := strings.Index(s, "```"); end != -1 {
			s = s[:end]
		}
	} else if idx := strings.Index(s, "```"); idx != -1 {
		s = s[idx+3:]
		if end := strings.Index(s, "```"); end != -1 {
			s = s[:end]
		}
	}

	s = strings.TrimSpace(s)

	// Find outermost JSON object
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start == -1 || end == -1 || end < start {
		return ""
	}
	return s[start : end+1]
}
