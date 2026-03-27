package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"crypto-analysis-agent/llm"
	"crypto-analysis-agent/model"
	"crypto-analysis-agent/prompt"
)

// PlanAndSolveAgent implements the Plan-and-Solve paradigm:
// given a user question it produces a structured ExecutionPlan that
// the ReActAgent will then execute task-by-task.
//
// Differences vs the simple PlannerAgent:
//   - Outputs typed SubTasks (not just a flat task list)
//   - Each SubTask includes the tools it may invoke
//   - Dependency edges allow the executor to honour ordering
type PlanAndSolveAgent struct {
	llm     *llm.Client
	prompts *prompt.Registry // optional: versioned prompt overrides
}

func NewPlanAndSolveAgent(llmClient *llm.Client, reg *prompt.Registry) *PlanAndSolveAgent {
	return &PlanAndSolveAgent{llm: llmClient, prompts: reg}
}

func (a *PlanAndSolveAgent) Name() string { return "PlanAndSolveAgent" }

// planSystemPrompt returns the active system prompt, preferring the registry.
func (a *PlanAndSolveAgent) planSystemPrompt(planHint string) string {
	if a.prompts != nil {
		s := a.prompts.GetRendered("plan_and_solve", map[string]string{"plan_hint": planHint})
		if s != "" {
			return s
		}
	}
	// Fallback: hardcoded with hint prepended
	if planHint != "" {
		return planHint + "\n\n" + planAndSolveSystemPrompt
	}
	return planAndSolveSystemPrompt
}

const planAndSolveSystemPrompt = `You are a financial research planner for a crypto investment analysis system.

Given a user question you must produce a structured execution plan in JSON.

Available task types:
- "research"   → search news articles  (tools: search_crypto_news)
- "data"       → fetch price + indicators (tools: get_crypto_price, get_technical_analysis)
- "sentiment"  → analyse social sentiment (tools: search_social_media)
- "rag"        → retrieve background knowledge (tools: rag_search)
- "reason"     → pure LLM reasoning, no tool needed (tools: [])
- "report"     → synthesise all results into a final report (tools: [])

Additional data tools (use when relevant):
- get_onchain_data → Bitcoin on-chain metrics: hash rate, difficulty, mempool, fees
- get_macro_indicators → macroeconomic indicators: Fear & Greed Index, USD strength

Rules:
1. Always start with a "data" task for the primary symbol.
2. Always include a "report" task as the last task; it must depend on ALL other tasks.
3. Use dependency IDs so tasks run in the right order.
4. Normalise coin names to CoinGecko format (e.g. "bitcoin", "ethereum", "solana").
5. For comparison queries (e.g. "对比 BTC 和 ETH"), add a "symbols" array listing all assets,
   and create separate data/research/sentiment tasks for each symbol with different IDs.
   Tasks for different symbols with no dependency can run in parallel.

Respond ONLY with valid JSON matching this schema:
{
  "symbol": "bitcoin",
  "display_name": "BTC",
  "focus": "short summary of what to analyse",
  "symbols": [
    {"symbol": "bitcoin", "display_name": "BTC"},
    {"symbol": "ethereum", "display_name": "ETH"}
  ],
  "tasks": [
    {"id":"t1","type":"data","description":"Fetch BTC price and technical indicators","tools":["get_crypto_price","get_technical_analysis"],"depends_on":[]},
    {"id":"t2","type":"data","description":"Fetch ETH price and technical indicators","tools":["get_crypto_price","get_technical_analysis"],"depends_on":[]},
    {"id":"t3","type":"research","description":"Search recent BTC vs ETH news","tools":["search_crypto_news"],"depends_on":[]},
    {"id":"t4","type":"reason","description":"Compare BTC and ETH trends","tools":[],"depends_on":["t1","t2","t3"]},
    {"id":"t5","type":"report","description":"Synthesise comparison report","tools":[],"depends_on":["t1","t2","t3","t4"]}
  ]
}

For single-asset queries, omit or leave "symbols" empty. Example:
{
  "symbol": "bitcoin",
  "display_name": "BTC",
  "focus": "price surge analysis",
  "tasks": [
    {"id":"t1","type":"data","description":"Fetch BTC price and technical indicators","tools":["get_crypto_price","get_technical_analysis"],"depends_on":[]},
    {"id":"t2","type":"research","description":"Search recent BTC news","tools":["search_crypto_news"],"depends_on":[]},
    {"id":"t3","type":"sentiment","description":"Analyse BTC social sentiment","tools":["search_social_media"],"depends_on":[]},
    {"id":"t4","type":"report","description":"Synthesise findings","tools":[],"depends_on":["t1","t2","t3"]}
  ]
}`

// CreatePlan analyses the user question and returns a structured ExecutionPlan.
func (a *PlanAndSolveAgent) CreatePlan(ctx context.Context, question string) (*model.ExecutionPlan, error) {
	return a.CreatePlanWithContext(ctx, question, nil)
}

// CreatePlanWithContext is like CreatePlan but also accepts prior sub-plan results
// so that the Planner can generate more targeted tasks for dependent sub-plans.
func (a *PlanAndSolveAgent) CreatePlanWithContext(ctx context.Context, question string, priorResults []*model.SubPlanResult) (*model.ExecutionPlan, error) {
	effectiveQuestion := question
	if len(priorResults) > 0 {
		var sb strings.Builder
		sb.WriteString("以下是本次分析所依赖的前序子分析结论，请据此制定更有针对性的执行计划：\n\n")
		for _, r := range priorResults {
			if r.Report == nil {
				continue
			}
			sb.WriteString(fmt.Sprintf("[%s] %s\n", r.SubPlanID, r.Description))
			conclusion := r.Report.Conclusion
			if conclusion == "" {
				conclusion = truncate(r.Report.FullMarkdown, 400)
			}
			sb.WriteString(conclusion)
			sb.WriteString("\n\n")
		}
		sb.WriteString("---\n用户原始问题：")
		sb.WriteString(question)
		effectiveQuestion = sb.String()
	}

	log.Printf("[PlanAndSolve] Creating execution plan for: %q", question)

	resp, err := a.llm.ChatWithPurpose(ctx, llm.PurposePlan, a.planSystemPrompt(""), effectiveQuestion)
	if err != nil {
		return nil, fmt.Errorf("PlanAndSolveAgent LLM error: %w", err)
	}

	jsonStr := extractJSON(resp)
	if jsonStr == "" {
		return nil, fmt.Errorf("PlanAndSolveAgent: no JSON found in: %s", resp)
	}

	var plan model.ExecutionPlan
	if err := json.Unmarshal([]byte(jsonStr), &plan); err != nil {
		return nil, fmt.Errorf("PlanAndSolveAgent: JSON parse error: %w\nraw: %s", err, resp)
	}

	if plan.Symbol == "" {
		return nil, fmt.Errorf("PlanAndSolveAgent: could not identify asset symbol")
	}
	if len(plan.Tasks) == 0 {
		plan.Tasks = defaultTasks()
	}

	log.Printf("[PlanAndSolve] Plan: symbol=%s tasks=%d", plan.Symbol, len(plan.Tasks))
	for _, t := range plan.Tasks {
		log.Printf("[PlanAndSolve]   task %s [%s]: %s", t.ID, t.Type, t.Description)
	}
	return &plan, nil
}

// Also satisfies the workflow.Planner interface so it can be dropped into the
// existing pipeline as a drop-in replacement for PlannerAgent.
func (a *PlanAndSolveAgent) Plan(ctx context.Context, question string) (*model.AnalysisPlan, error) {
	ep, err := a.CreatePlan(ctx, question)
	if err != nil {
		return nil, err
	}
	// Convert ExecutionPlan → legacy AnalysisPlan
	tasks := make([]string, 0, len(ep.Tasks))
	for _, t := range ep.Tasks {
		tasks = append(tasks, string(t.Type))
	}
	return &model.AnalysisPlan{
		Symbol:      ep.Symbol,
		DisplayName: ep.DisplayName,
		Focus:       ep.Focus,
		Tasks:       tasks,
	}, nil
}

func defaultTasks() []model.SubTask {
	return []model.SubTask{
		{ID: "t1", Type: model.TaskTypeData, Description: "Fetch price and technical indicators",
			Tools: []string{"get_crypto_price", "get_technical_analysis"}, DependsOn: []string{}},
		{ID: "t2", Type: model.TaskTypeResearch, Description: "Search recent news",
			Tools: []string{"get_news"}, DependsOn: []string{}},
		{ID: "t3", Type: model.TaskTypeSentiment, Description: "Analyse social sentiment",
			Tools: []string{"get_twitter_sentiment"}, DependsOn: []string{}},
		{ID: "t4", Type: model.TaskTypeReport, Description: "Synthesise findings",
			Tools: []string{}, DependsOn: []string{"t1", "t2", "t3"}},
	}
}
