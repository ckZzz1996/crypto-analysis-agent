package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"crypto-analysis-agent/llm"
	"crypto-analysis-agent/model"
	"crypto-analysis-agent/workflow"
)

// ──────────────────────────────────────────────────────────────────────────────
// MetaPlanner — Hierarchical Planning for complex multi-step queries
//
// When a user question involves multiple assets, conditional logic, or
// multi-phase analysis, the MetaPlanner decomposes it into sub-plans:
//
//   "对比 BTC 和 ETH 走势" →
//     SubPlan A: Analyze BTC (full ExecutionPlan)
//     SubPlan B: Analyze ETH (full ExecutionPlan)
//     SubPlan C: Compare A + B results (synthesis)
//
// The MetaPlanner wraps a PlanAndSolveAgent and invokes it per sub-plan.
// ──────────────────────────────────────────────────────────────────────────────

// MetaPlan is the output of the MetaPlanner — a list of sub-plans
// to execute sequentially or in parallel.
type MetaPlan struct {
	IsComplex bool      `json:"is_complex"` // true if decomposition was needed
	SubPlans  []SubPlan `json:"sub_plans"`
}

// SubPlan is one stage of a MetaPlan.
type SubPlan struct {
	ID          string   `json:"id"`          // e.g. "sub_1"
	Description string   `json:"description"` // what this stage does
	Question    string   `json:"question"`    // rewritten question for the inner planner
	Symbols     []string `json:"symbols"`     // symbols involved
	DependsOn   []string `json:"depends_on"`  // IDs of prerequisite sub-plans
}

// MetaPlanner decomposes complex queries into multiple sub-plans.
type MetaPlanner struct {
	llm     *llm.Client
	planner *PlanAndSolveAgent
}

// NewMetaPlanner creates a hierarchical planner.
func NewMetaPlanner(llmClient *llm.Client, planner *PlanAndSolveAgent) *MetaPlanner {
	return &MetaPlanner{llm: llmClient, planner: planner}
}

const metaPlannerPrompt = `You are a query decomposition engine for a crypto research system.

Given a user question, decide if it needs to be broken into multiple independent sub-analyses.

Decomposition is needed when:
- The question mentions multiple assets to compare (e.g. "对比 BTC 和 ETH")
- The question has conditional logic (e.g. "如果 BTC 跌破 6 万...")
- The question requires multi-phase analysis (e.g. "先分析 BTC 基本面，再做技术分析对比 ETH")

Decomposition is NOT needed for:
- Single asset analysis (e.g. "分析 BTC")
- Simple questions about one topic

Respond ONLY with valid JSON:
{
  "is_complex": true,
  "sub_plans": [
    {"id":"sub_1","description":"Analyze BTC price and technicals","question":"分析 BTC 最近走势","symbols":["bitcoin"],"depends_on":[]},
    {"id":"sub_2","description":"Analyze ETH price and technicals","question":"分析 ETH 最近走势","symbols":["ethereum"],"depends_on":[]},
    {"id":"sub_3","description":"Compare BTC and ETH","question":"对比 BTC 和 ETH 的价格、技术指标和情绪","symbols":["bitcoin","ethereum"],"depends_on":["sub_1","sub_2"]}
  ]
}

For simple queries:
{"is_complex":false,"sub_plans":[{"id":"sub_1","description":"Direct analysis","question":"<original question>","symbols":["<symbol>"],"depends_on":[]}]}`

// decompose analyses a question and returns a MetaPlan.
// For simple queries, returns a single-item plan. For complex ones,
// returns multiple sub-plans with dependencies.
func (m *MetaPlanner) decompose(ctx context.Context, question string) (*MetaPlan, error) {
	resp, err := m.llm.ChatWithPurpose(ctx, llm.PurposePlan, metaPlannerPrompt, question)
	if err != nil {
		// Fallback: treat as simple
		log.Printf("[MetaPlanner] LLM error, falling back to simple plan: %v", err)
		return &MetaPlan{
			IsComplex: false,
			SubPlans: []SubPlan{{
				ID: "sub_1", Description: "Direct analysis",
				Question: question, DependsOn: []string{},
			}},
		}, nil
	}

	plan, err := parseMetaPlan(resp)
	if err != nil {
		log.Printf("[MetaPlanner] parse error, falling back to simple: %v", err)
		return &MetaPlan{
			IsComplex: false,
			SubPlans: []SubPlan{{
				ID: "sub_1", Description: "Direct analysis",
				Question: question, DependsOn: []string{},
			}},
		}, nil
	}

	log.Printf("[MetaPlanner] complex=%v sub_plans=%d", plan.IsComplex, len(plan.SubPlans))
	return plan, nil
}

// Decompose implements workflow.MetaDecomposer.
// Returns the list of SubPlanSpecs when the question is complex, or
// (nil, false, nil) for simple queries so the caller falls through to PlanStep.
func (m *MetaPlanner) Decompose(ctx context.Context, question string) ([]workflow.SubPlanSpec, bool, error) {
	meta, err := m.decompose(ctx, question)
	if err != nil {
		return nil, false, err
	}
	if !meta.IsComplex || len(meta.SubPlans) <= 1 {
		return nil, false, nil
	}
	specs := make([]workflow.SubPlanSpec, 0, len(meta.SubPlans))
	for _, sp := range meta.SubPlans {
		specs = append(specs, workflow.SubPlanSpec{
			ID:          sp.ID,
			Description: sp.Description,
			Question:    sp.Question,
			DependsOn:   sp.DependsOn,
		})
	}
	return specs, true, nil
}

// CreatePlans and MergeExecutionPlans are no longer used after the
// MetaExecuteStep refactor (each SubPlan now runs its own independent
// pipeline instead of being merged into a single flat ExecutionPlan).
// Removed to avoid confusion.

func parseMetaPlan(raw string) (*MetaPlan, error) {
	start := findChar(raw, '{')
	end := findLastChar(raw, '}')
	if start == -1 || end == -1 || end <= start {
		return nil, fmt.Errorf("no JSON object found in response")
	}
	jsonStr := raw[start : end+1]

	var plan MetaPlan
	if err := json.Unmarshal([]byte(jsonStr), &plan); err != nil {
		return nil, fmt.Errorf("JSON parse error: %w", err)
	}
	if len(plan.SubPlans) == 0 {
		return nil, fmt.Errorf("empty sub_plans")
	}
	return &plan, nil
}

func findChar(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

func findLastChar(s string, c byte) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == c {
			return i
		}
	}
	return -1
}

// ──────────────────────────────────────────────────────────────────────────────
// MergeExecutionPlans merges multiple ExecutionPlans into one combined plan.
//
// Rules:
//   - nil / empty input  → nil
//   - single plan        → returned as-is
//   - multiple plans     → all non-report tasks merged; a single "merged_report"
//     task is appended that depends on all leaf (non-report) tasks.
//
// This is used by MetaPlanner when sub-plans need to be joined for a unified
// synthesis step (e.g. BTC vs ETH comparison).
// ──────────────────────────────────────────────────────────────────────────────
func MergeExecutionPlans(plans []*model.ExecutionPlan) *model.ExecutionPlan {
	if len(plans) == 0 {
		return nil
	}
	if len(plans) == 1 {
		return plans[0]
	}

	merged := &model.ExecutionPlan{
		Symbol:      "multi",
		DisplayName: "Multi-Asset",
		Focus:       "comparison",
	}

	var leafIDs []string // IDs of last non-report task per plan

	for _, p := range plans {
		if p == nil {
			continue
		}
		merged.Symbols = append(merged.Symbols, model.AssetRef{
			Symbol:      p.Symbol,
			DisplayName: p.DisplayName,
		})

		// Collect non-report tasks for this plan
		var nonReportTasks []model.SubTask
		for _, task := range p.Tasks {
			if task.Type == model.TaskTypeReport {
				continue
			}
			merged.Tasks = append(merged.Tasks, task)
			nonReportTasks = append(nonReportTasks, task)
		}

		// Find leaf tasks: non-report tasks that are NOT depended on by any
		// other non-report task in this plan.
		dependedOn := map[string]bool{}
		for _, t := range nonReportTasks {
			for _, dep := range t.DependsOn {
				dependedOn[dep] = true
			}
		}
		for _, t := range nonReportTasks {
			if !dependedOn[t.ID] {
				leafIDs = append(leafIDs, t.ID)
			}
		}
	}

	// Add single merged report task depending on all leaf tasks
	merged.Tasks = append(merged.Tasks, model.SubTask{
		ID:          "merged_report",
		Type:        model.TaskTypeReport,
		Description: "Synthesise findings from all assets into a unified comparison report",
		DependsOn:   leafIDs,
	})

	return merged
}

// ──────────────────────────────────────────────────────────────────────────────
// Adaptive re-planning: no extra LLM calls
//
// New SubTasks are discovered inline during ReAct execution:
//   The ReActAgent populates AgentScratchpad.NextTasks when its finish step
//   identifies follow-up work (e.g. "price anomaly → fetch on-chain data").
//   ReActExecuteStep reads NextTasks after each wave and re-sorts pending tasks.
//
// New SubPlanSpecs are discovered inline during SubPlan synthesis:
//   The Synthesiser populates SubPlanResult.NextSubPlans when the sub-plan's
//   report surfaces a follow-up analysis (e.g. "BTC miner correlation → add ETH
//   miner sub-plan"). MetaExecuteStep reads NextSubPlans after each wave and
//   re-sorts pending sub-plans.
//
// Both mechanisms avoid extra LLM round-trips: the information is produced as
// a side-effect of work already being done.
// ──────────────────────────────────────────────────────────────────────────────

const subPlanDiscoveryPrompt = `You are a dynamic research planner for a crypto analysis system.

You are given a list of NEWLY completed sub-plan results from the current execution wave.
Decide whether any NEW sub-plan analyses are warranted based on what was just discovered.

Return new sub-plans ONLY when:
- A completed analysis explicitly surfaces a strong correlation or dependency with another asset not yet analysed
- A key risk factor was discovered that requires a dedicated follow-up analysis
- A comparison or scenario question cannot be answered without additional targeted data

Do NOT return new sub-plans if the existing results already cover the question sufficiently,
or the new sub-plan would be redundant with an already-planned one.

Each new spec's "depends_on" may reference ANY existing sub-plan ID (including ones still pending).
The system will re-sort all pending + new specs by dependency before executing.

Respond ONLY with valid JSON array (empty array if no new plans needed):
[
  {
    "id": "sub_N",
    "description": "Why this new analysis is needed",
    "question": "Specific focused question to answer",
    "depends_on": ["sub_1"]
  }
]

If no new sub-plans are needed, respond with: []`

// LLMSubPlanDiscovery uses the LLM to decide if new sub-plans should be
// injected after each meta_execute wave based on freshly completed results.
type LLMSubPlanDiscovery struct {
	llm *llm.Client
}

// NewLLMSubPlanDiscovery creates a SubPlanDiscovery backed by the LLM.
func NewLLMSubPlanDiscovery(llmClient *llm.Client) *LLMSubPlanDiscovery {
	return &LLMSubPlanDiscovery{llm: llmClient}
}

// DiscoverSubPlans implements workflow.SubPlanDiscovery.
// waveResults contains only the sub-plans that completed in the current wave.
func (d *LLMSubPlanDiscovery) DiscoverSubPlans(ctx context.Context, waveResults []*model.SubPlanResult) ([]workflow.SubPlanSpec, error) {
	if len(waveResults) == 0 {
		return nil, nil
	}

	var sb strings.Builder
	sb.WriteString("Newly completed sub-plan results (this wave only):\n")
	for _, r := range waveResults {
		sb.WriteString(fmt.Sprintf("\n[%s] %s\n", r.SubPlanID, r.Description))
		if r.Report != nil {
			conclusion := r.Report.Conclusion
			if len(conclusion) > 400 {
				conclusion = conclusion[:400] + "..."
			}
			if conclusion != "" {
				sb.WriteString(fmt.Sprintf("Conclusion: %s\n", conclusion))
			}
			if r.Report.FullMarkdown != "" {
				excerpt := r.Report.FullMarkdown
				if len(excerpt) > 600 {
					excerpt = excerpt[:600] + "..."
				}
				sb.WriteString(fmt.Sprintf("Report excerpt: %s\n", excerpt))
			}
		} else {
			sb.WriteString("Result: [failed — no report generated]\n")
		}
	}

	resp, err := d.llm.ChatWithPurpose(ctx, llm.PurposePlan, subPlanDiscoveryPrompt, sb.String())
	if err != nil {
		return nil, fmt.Errorf("LLMSubPlanDiscovery LLM error: %w", err)
	}

	start := strings.Index(resp, "[")
	end := strings.LastIndex(resp, "]")
	if start == -1 || end == -1 || end <= start {
		return nil, nil
	}

	type rawSpec struct {
		ID          string   `json:"id"`
		Description string   `json:"description"`
		Question    string   `json:"question"`
		DependsOn   []string `json:"depends_on"`
	}
	var raw []rawSpec
	if err := json.Unmarshal([]byte(resp[start:end+1]), &raw); err != nil {
		log.Printf("[LLMSubPlanDiscovery] parse error (treating as no new sub-plans): %v", err)
		return nil, nil
	}

	specs := make([]workflow.SubPlanSpec, 0, len(raw))
	for _, r := range raw {
		if r.ID == "" || r.Question == "" {
			continue
		}
		specs = append(specs, workflow.SubPlanSpec{
			ID:          r.ID,
			Description: r.Description,
			Question:    r.Question,
			DependsOn:   r.DependsOn,
		})
	}
	if len(specs) > 0 {
		log.Printf("[LLMSubPlanDiscovery] discovered %d new sub-plan(s)", len(specs))
	}
	return specs, nil
}

// ──────────────────────────────────────────────────────────────────────────────
// LLMTaskDiscovery — workflow.DiscoveryAnalyzer implementation
//
// Called by ReActExecuteStep after each SubTask wave to decide whether
// completed observations warrant additional SubTasks (e.g. a news task
// reveals a regulatory event that needs a dedicated on-chain follow-up).
// ──────────────────────────────────────────────────────────────────────────────

const taskDiscoveryPrompt = `You are an adaptive research planner for a crypto analysis system.

You are given summaries of completed sub-task results from the current execution wave.
Decide whether any NEW sub-tasks should be added to improve the analysis.

Add new tasks ONLY when a completed task reveals a specific, important lead that:
- Requires a tool call not yet made (e.g. on-chain data after a price anomaly was found)
- Would materially improve the final report quality

Do NOT add new tasks if the analysis already has sufficient data or the new task would duplicate an existing one.

Available task types: research, data, sentiment, rag, reason
Available tools: get_crypto_price, get_technical_analysis, search_crypto_news,
                 search_social_media, get_onchain_data, get_macro_indicators, rag_search

Each new task's "depends_on" may reference any existing task ID (including pending ones).
The system will re-sort all pending + new tasks by dependency before executing.

Respond ONLY with valid JSON array (empty array if no new tasks needed):
[
  {
    "id": "t_new_1",
    "type": "data",
    "description": "What to fetch and why",
    "tools": ["get_onchain_data"],
    "depends_on": ["t1"],
    "required": false,
    "timeout_sec": 120
  }
]

If no new tasks are needed, respond with: []`

// LLMTaskDiscovery uses the LLM to detect new SubTasks worth adding after each wave.
type LLMTaskDiscovery struct {
	llm *llm.Client
}

// NewLLMTaskDiscovery creates a DiscoveryAnalyzer backed by the LLM.
func NewLLMTaskDiscovery(llmClient *llm.Client) *LLMTaskDiscovery {
	return &LLMTaskDiscovery{llm: llmClient}
}

// AnalyzeDiscoveries implements workflow.DiscoveryAnalyzer.
func (d *LLMTaskDiscovery) AnalyzeDiscoveries(ctx context.Context, wf *model.WorkflowContext) ([]model.SubTask, error) {
	if len(wf.Scratchpads) == 0 {
		return nil, nil
	}

	var sb strings.Builder
	sb.WriteString("Completed task results:\n")
	hasContent := false
	for taskID, pad := range wf.Scratchpads {
		if !pad.Done || pad.Result == "" {
			continue
		}
		result := pad.Result
		if len(result) > 300 {
			result = result[:300] + "..."
		}
		sb.WriteString(fmt.Sprintf("\n[%s] %s\n", taskID, result))
		hasContent = true
	}
	if !hasContent {
		return nil, nil
	}

	resp, err := d.llm.ChatWithPurpose(ctx, llm.PurposeToolCall, taskDiscoveryPrompt, sb.String())
	if err != nil {
		return nil, fmt.Errorf("LLMTaskDiscovery LLM error: %w", err)
	}

	start := strings.Index(resp, "[")
	end := strings.LastIndex(resp, "]")
	if start == -1 || end == -1 || end <= start {
		return nil, nil
	}

	var tasks []model.SubTask
	if err := json.Unmarshal([]byte(resp[start:end+1]), &tasks); err != nil {
		log.Printf("[LLMTaskDiscovery] parse error (treating as no new tasks): %v", err)
		return nil, nil
	}

	// Deduplicate: skip tasks whose IDs already exist in TaskResults
	var newTasks []model.SubTask
	for _, t := range tasks {
		if t.ID == "" || t.Type == "" {
			continue
		}
		if _, exists := wf.TaskResults[t.ID]; exists {
			log.Printf("[LLMTaskDiscovery] task %s already completed, skipping", t.ID)
			continue
		}
		newTasks = append(newTasks, t)
	}
	if len(newTasks) > 0 {
		log.Printf("[LLMTaskDiscovery] discovered %d new task(s)", len(newTasks))
	}
	return newTasks, nil
}
