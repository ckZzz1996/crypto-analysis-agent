package agent

import (
	"context"
	"fmt"

	"crypto-analysis-agent/llm"
	"crypto-analysis-agent/mcp"
	"crypto-analysis-agent/memory"
	"crypto-analysis-agent/model"
	"crypto-analysis-agent/prompt"
	"crypto-analysis-agent/rag"
	"crypto-analysis-agent/routing"
	"crypto-analysis-agent/tools"
	"crypto-analysis-agent/workflow"
)

// OrchestratorConfig holds all dependencies for the Orchestrator.
type OrchestratorConfig struct {
	LLM    *llm.Client
	Tools  tools.Dispatcher // accepts ToolDispatcher or ResilientDispatcher
	KB     *rag.KnowledgeBase
	Memory *memory.Manager
	Skills mcp.SkillProvider

	// Optional: semantic intent router (adds one lightweight LLM call before planning)
	Router *routing.Router

	// Optional: versioned prompt registry (agents fall back to hardcoded strings if nil)
	PromptRegistry *prompt.Registry
}

// Orchestrator wires PlanAndSolveAgent + ReActAgent + ReportAgent into the
// workflow.Runner and exposes a single Run() entrypoint.
// For complex multi-asset queries, the MetaPlanner decomposes them first.
type Orchestrator struct {
	runner      *workflow.Runner
	metaPlanner *MetaPlanner
	prompts     *prompt.Registry
}

// NewOrchestrator creates a new ReAct + Plan-and-Solve + Reflection orchestrator.
func NewOrchestrator(cfg OrchestratorConfig) *Orchestrator {
	planner := NewPlanAndSolveAgent(cfg.LLM, cfg.PromptRegistry)
	executor := NewReActAgent(cfg.LLM, cfg.Tools)
	synth := NewReportAgent(cfg.LLM, cfg.PromptRegistry)
	reflector := workflow.NewLLMReflector(cfg.LLM, cfg.PromptRegistry)
	metaPlanner := NewMetaPlanner(cfg.LLM, planner)

	// Wire domain skills into agents (if available)
	if cfg.Skills != nil {
		executor.WithSkills(cfg.Skills)
		synth.WithSkills(cfg.Skills)
		reflector.WithSkills(cfg.Skills)
	}

	// Wire prompt registry into ReActAgent (inner-loop reflection prompt)
	if cfg.PromptRegistry != nil {
		executor.WithPrompts(cfg.PromptRegistry)
	}

	// Wrap Router in adapter so it satisfies workflow.IntentRouter
	var intentRouter workflow.IntentRouter
	if cfg.Router != nil {
		intentRouter = NewRouterAdapter(cfg.Router)
	}

	runner := workflow.NewRunner(workflow.RunnerConfig{
		Planner:        planner,
		Executor:       executor,
		Synth:          synth,
		Reflector:      reflector,
		KB:             cfg.KB,
		Memory:         cfg.Memory,
		MetaDecomposer: metaPlanner,
		Router:         intentRouter,
	})
	return &Orchestrator{runner: runner, metaPlanner: metaPlanner, prompts: cfg.PromptRegistry}
}

// Run executes the full pipeline.
func (o *Orchestrator) Run(ctx context.Context, requestID, sessionID, question string) (*model.ResearchReport, []*workflow.StepResult, error) {
	report, trace, err := o.runner.Run(ctx, requestID, sessionID, question)
	if err != nil {
		return nil, trace, err
	}
	return report, trace, nil
}

// RunWithCallback is like Run but fires cb after each node.
// Delegates to RunWithStream (token streaming disabled).
func (o *Orchestrator) RunWithCallback(ctx context.Context, requestID, sessionID, question string, cb workflow.StepCallback) (*model.ResearchReport, []*workflow.StepResult, error) {
	return o.RunWithStream(ctx, requestID, sessionID, question, cb, nil)
}

// RunWithStream is the full-featured entry-point used by the SSE handler.
// stepCB: fires after each workflow node (step progress events).
// tokenCB: fires for every LLM output chunk during report synthesis (typewriter streaming).
// Both are optional.
func (o *Orchestrator) RunWithStream(ctx context.Context, requestID, sessionID, question string, stepCB workflow.StepCallback, tokenCB func(string)) (*model.ResearchReport, []*workflow.StepResult, error) {
	report, trace, err := o.runner.RunWithStream(ctx, requestID, sessionID, question, stepCB, tokenCB)
	if err != nil {
		return nil, trace, err
	}
	return report, trace, nil
}

// DescribeWorkflow returns a dynamic description of the registered workflow nodes.
// Used by the /api/v1/workflow/describe endpoint so the response always matches
// the real registered pipeline rather than a hardcoded string.
func (o *Orchestrator) DescribeWorkflow() []map[string]string {
	// Build a temporary engine to read registered nodes — same config as Run.
	state := workflow.NewState("_describe", "_describe", "_describe")
	engine := workflow.NewGraphEngine(state)
	o.runner.RegisterNodes(engine)

	descs := map[string]string{
		"route":              "SemanticRouter: 轻量 LLM 分类问题意图 (price_query/simple/comparison/macro/onchain)，为 Plan 注入策略提示",
		"meta_plan":          "MetaPlanner: LLM 判断是否拆分为多个 SubPlan (复杂问题走此路径)",
		"meta_execute":       "MetaExecuteStep: 并发执行多个 SubPlan (每个独立 plan→react→synthesise)",
		"plan":               "PlanAndSolveAgent: LLM 分解问题为带依赖的 SubTask 列表（受 Router PlanHint 引导）",
		"memory_load":        "Redis 加载对话历史 + MySQL 加载历史分析，注入 MemoryContext",
		"rag_retrieve":       "Milvus 向量检索背景知识，注入 RAGContext",
		"react_execute":      "ReActAgent: native function-calling 驱动，按波次并发执行 SubTasks",
		"synthesise":         "ReportAgent: 汇总 Scratchpad 结果，LLM 生成 Markdown 报告（支持 token 流式输出）",
		"reflect":            "LLMReflector: 自评报告质量，低于阈值触发补充任务 + 重新合成",
		"supplement_execute": "仅在 Reflection 评分不足时执行，运行补充数据采集任务",
		"memory_save":        "写入 Redis(对话缓存) + MySQL(analysis_records + symbol_insights)",
	}

	nodes := engine.RegisteredNodes()
	result := make([]map[string]string, 0, len(nodes))
	for i, name := range nodes {
		// strip optional "?" suffix for lookup
		key := name
		optional := ""
		if len(name) > 0 && name[len(name)-1] == '?' {
			key = name[:len(name)-1]
			optional = "optional"
		} else {
			optional = "required"
		}
		desc := descs[key]
		if desc == "" {
			desc = key
		}
		result = append(result, map[string]string{
			"step":        fmt.Sprintf("%d", i+1),
			"name":        key,
			"type":        optional,
			"description": desc,
		})
	}
	return result
}

// MetaPlanner returns the hierarchical planner for external use
// (e.g. by API endpoints that need to inspect the decomposition).
func (o *Orchestrator) MetaPlanner() *MetaPlanner {
	return o.metaPlanner
}
