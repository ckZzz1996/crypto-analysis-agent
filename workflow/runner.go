package workflow

import (
	"context"
	"fmt"
	"log"
	"time"

	"crypto-analysis-agent/memory"
	"crypto-analysis-agent/model"
	"crypto-analysis-agent/observability"
	"crypto-analysis-agent/rag"
)

// RunnerConfig holds all dependencies for the workflow.
type RunnerConfig struct {
	Planner        Planner
	Executor       TaskExecutor
	Synth          Synthesiser
	Reflector      Reflector
	KB             *rag.KnowledgeBase
	Memory         *memory.Manager
	MetaDecomposer MetaDecomposer // optional: hierarchical query decomposition
	Router         IntentRouter   // optional: semantic intent classifier
}

// Runner builds and executes the full conditional workflow graph.
type Runner struct {
	cfg RunnerConfig
}

func NewRunner(cfg RunnerConfig) *Runner { return &Runner{cfg: cfg} }

// RegisterNodes populates a GraphEngine with the same nodes as Run/RunWithCallback.
// Used by diagnostic callers (e.g. Orchestrator.DescribeWorkflow) to inspect
// the registered pipeline without actually running it.
func (r *Runner) RegisterNodes(engine *GraphEngine) {
	if r.cfg.Router != nil {
		engine.Register(nodeRoute, NewRouteStep(r.cfg.Router), true)
	}
	if r.cfg.MetaDecomposer != nil {
		engine.Register(nodeMetaPlan, NewMetaPlanStep(r.cfg.MetaDecomposer), true)
		engine.Register(nodeMetaExecute, NewMetaExecuteStep(r), true)
	}
	engine.Register(nodePlan, NewPlanStep(r.cfg.Planner), false)
	engine.Register(nodeMemoryLoad, NewMemoryLoadStep(r.cfg.Memory), true)
	engine.Register(nodeRAG, NewRAGStep(r.cfg.KB), true)
	engine.Register(nodeReAct, NewReActExecuteStep(r.cfg.Executor), false)
	engine.Register(nodeSupplement, NewSupplementExecuteStep(r.cfg.Executor), true)
	engine.Register(nodeSynthesise, NewSynthesiseStep(r.cfg.Synth), false)
	engine.Register(nodeReflect, NewReflectStep(r.cfg.Reflector), true)
	engine.Register(nodeMemorySave, NewMemorySaveStep(r.cfg.Memory, r.cfg.KB), true)
}

// RunSubPlan implements SubPlanRunner. Executes a flat sub-plan pipeline
// (no MetaDecomposer) and returns the resulting report.
// priorResults from upstream sub-plans are injected into WorkflowContext.
func (r *Runner) RunSubPlan(ctx context.Context, requestID, sessionID, question string, priorResults []*model.SubPlanResult) (*model.ResearchReport, error) {
	start := time.Now()
	log.Printf("[Workflow/sub] ─── SubPlan pipeline | req=%s ───", requestID)

	state := NewState(requestID, sessionID, question)
	if len(priorResults) > 0 {
		state.WF.SubPlanResults = priorResults
		log.Printf("[Workflow/sub] injecting %d prior sub-plan result(s) into context", len(priorResults))
	}

	// Sub-plan pipeline: no MetaDecomposer — flat plan → react → synthesise → reflect only
	engine := NewGraphEngine(state)
	engine.Register(nodePlan, NewPlanStep(r.cfg.Planner), false)
	engine.Register(nodeMemoryLoad, NewMemoryLoadStep(r.cfg.Memory), true)
	engine.Register(nodeRAG, NewRAGStep(r.cfg.KB), true)
	engine.Register(nodeReAct, NewReActExecuteStep(r.cfg.Executor), false)
	engine.Register(nodeSupplement, NewSupplementExecuteStep(r.cfg.Executor), true)
	engine.Register(nodeSynthesise, NewSynthesiseStep(r.cfg.Synth), false)
	engine.Register(nodeReflect, NewReflectStep(r.cfg.Reflector), true)
	engine.Register(nodeMemorySave, NewMemorySaveStep(r.cfg.Memory, r.cfg.KB), true)

	if err := engine.Run(ctx); err != nil {
		return nil, fmt.Errorf("sub-plan workflow failed: %w", err)
	}
	if state.WF.Report == nil {
		return nil, fmt.Errorf("sub-plan completed but report is nil")
	}

	log.Printf("[Workflow/sub] ─── SubPlan completed in %s | req=%s ───",
		time.Since(start).Round(time.Millisecond), requestID)
	return state.WF.Report, nil
}

// Run executes the full conditional pipeline (including MetaDecomposer if configured).
func (r *Runner) Run(ctx context.Context, requestID, sessionID, question string) (*model.ResearchReport, []*StepResult, error) {
	return r.RunWithStream(ctx, requestID, sessionID, question, nil, nil)
}

// RunWithCallback is like Run but invokes cb immediately after each node completes.
// Used by the SSE handler for real-time step-level streaming.
func (r *Runner) RunWithCallback(ctx context.Context, requestID, sessionID, question string, cb StepCallback) (*model.ResearchReport, []*StepResult, error) {
	return r.RunWithStream(ctx, requestID, sessionID, question, cb, nil)
}

// RunWithStream is the full-featured execution entry-point.
// stepCB fires immediately after each workflow node completes (for SSE step events).
// tokenCB fires for every text chunk during report synthesis (for SSE report_chunk events).
// Both callbacks are optional (nil = disabled).
// The returned report is enriched with token usage if a TokenUsage accumulator
// was already attached to ctx via model.ContextWithTokenUsage.
func (r *Runner) RunWithStream(
	ctx context.Context,
	requestID, sessionID, question string,
	stepCB StepCallback,
	tokenCB func(string),
) (*model.ResearchReport, []*StepResult, error) {
	start := time.Now()
	observability.Info(ctx, "workflow start",
		"request_id", requestID,
		"session_id", sessionID,
		"question_len", len(question),
	)

	state := NewState(requestID, sessionID, question)
	state.StepCallback = stepCB
	state.TokenStreamCallback = tokenCB

	engine := NewGraphEngine(state)
	r.RegisterNodes(engine)

	if err := engine.Run(ctx); err != nil {
		return nil, state.Summary(), fmt.Errorf("workflow failed: %w", err)
	}
	if state.WF.Report == nil {
		return nil, state.Summary(), fmt.Errorf("workflow completed but report is nil")
	}

	elapsed := time.Since(start)
	observability.Info(ctx, "workflow done",
		"request_id", requestID,
		"duration_ms", elapsed.Milliseconds(),
		"steps", len(state.Summary()),
		"symbol", state.WF.Report.Symbol,
	)
	logTrace(state)
	return state.WF.Report, state.Summary(), nil
}

func logTrace(state *State) {
	log.Printf("[Workflow] Execution trace:")
	for _, r := range state.Summary() {
		icon := "+"
		switch r.Status {
		case StatusFailed:
			icon = "✗"
		case StatusSkipped:
			icon = "–"
		case StatusRunning:
			icon = "~"
		}
		msg := fmt.Sprintf("  %s %-28s %s", icon, r.StepName, r.Duration.Round(time.Millisecond))
		if r.Error != "" {
			msg += fmt.Sprintf(" [err: %s]", r.Error)
		}
		if r.Retries > 0 {
			msg += fmt.Sprintf(" (retried %dx)", r.Retries)
		}
		log.Print(msg)
	}
}
