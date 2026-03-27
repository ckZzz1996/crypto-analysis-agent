package workflow

import (
	"context"
	"crypto/md5"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"crypto-analysis-agent/memory"
	"crypto-analysis-agent/model"
	"crypto-analysis-agent/observability"
	"crypto-analysis-agent/rag"
)

// ──────────────────────────────────────────────────────────────────────────────
// ReAct-compatible Step interfaces
// ──────────────────────────────────────────────────────────────────────────────

// SubPlanSpec carries the metadata for one sub-plan produced by MetaDecomposer.
type SubPlanSpec struct {
	ID          string
	Description string
	Question    string
	DependsOn   []string // IDs of SubPlanSpecs that must complete first
}

// cacheKey returns a stable key for sub-plan result caching.
// Uses a short hash of the question so similar questions hit the same cache.
func (s SubPlanSpec) cacheKey() string {
	h := fmt.Sprintf("%x", md5Hash(strings.ToLower(strings.TrimSpace(s.Question))))
	return h[:12]
}

// MetaDecomposer decides whether a question needs multi-plan decomposition.
// Returns (specs, isComplex, error).
// If isComplex is false the caller falls through to the normal PlanStep.
type MetaDecomposer interface {
	Decompose(ctx context.Context, question string) ([]SubPlanSpec, bool, error)
}

// SubPlanRunner executes one sub-plan question end-to-end (plan → react →
// synthesise → reflect) and returns the resulting report.
// priorResults carries the completed reports from upstream sub-plans so that
// dependent sub-plans can reference their conclusions in the prompt.
type SubPlanRunner interface {
	RunSubPlan(ctx context.Context, requestID, sessionID, question string, priorResults []*model.SubPlanResult) (*model.ResearchReport, error)
}

// Planner produces a structured ExecutionPlan from a user question.
type Planner interface {
	CreatePlan(ctx context.Context, question string) (*model.ExecutionPlan, error)
	Plan(ctx context.Context, question string) (*model.AnalysisPlan, error)
}

// TaskExecutor runs one SubTask via the ReAct loop and returns a scratchpad.
type TaskExecutor interface {
	Execute(ctx context.Context, task model.SubTask, wf *model.WorkflowContext) (*model.AgentScratchpad, error)
}

// Synthesiser turns completed scratchpads into a final ResearchReport.
type Synthesiser interface {
	Synthesise(ctx context.Context, wf *model.WorkflowContext) (*model.ResearchReport, error)
}

// ResearchRunner, DataRunner, SentimentRunner, Reporter kept for compatibility
type ResearchRunner interface {
	Research(ctx context.Context, plan *model.AnalysisPlan) (*model.NewsResult, error)
}
type DataRunner interface {
	Fetch(ctx context.Context, plan *model.AnalysisPlan) (*model.MarketData, error)
}
type SentimentRunner interface {
	Analyze(ctx context.Context, plan *model.AnalysisPlan) (*model.SentimentResult, error)
}
type Reporter interface {
	Generate(ctx context.Context, wfCtx *model.WorkflowContext) (*model.ResearchReport, error)
}

// ──────────────────────────────────────────────────────────────────────────────
// Default per-task timeout
// ──────────────────────────────────────────────────────────────────────────────

const defaultTaskTimeout = 2 * time.Minute

func taskTimeout(t model.SubTask) time.Duration {
	if t.Timeout > 0 {
		return time.Duration(t.Timeout) * time.Second
	}
	return defaultTaskTimeout
}

// ──────────────────────────────────────────────────────────────────────────────
// Node -1 — RouteStep  (semantic intent classifier, optional)
//
// Classifies the incoming question into an Intent and writes:
//   - state.WF.IntentHint = "price_query" | "simple_analysis" | ...
//   - state.WF.PlanHint   = natural-language hint injected into plan prompt
//
// Runs BEFORE MetaPlanStep and PlanStep so both can benefit from the hint.
// RouteOutput and IntentRouter are defined in workflow/types.go.
// ──────────────────────────────────────────────────────────────────────────────

type RouteStep struct{ router IntentRouter }

func NewRouteStep(r IntentRouter) *RouteStep { return &RouteStep{router: r} }
func (s *RouteStep) Name() string            { return "route" }

func (s *RouteStep) Run(ctx context.Context, state *State) error {
	if s.router == nil {
		return nil
	}
	out := s.router.RouteQuestion(ctx, state.WF.Question)
	state.WF.IntentHint = out.Intent
	state.WF.PlanHint = out.PlanHintText
	log.Printf("[route] intent=%-18s symbol=%-12s plan_hint_len=%d",
		out.Intent, out.PrimarySymbol, len(out.PlanHintText))
	return nil
}

// ──────────────────────────────────────────────────────────────────────────────
// Node 1 — PlanStep  (Plan-and-Solve)
// ──────────────────────────────────────────────────────────────────────────────

// ContextualPlanner extends Planner with prior sub-plan context support.
// PlanAndSolveAgent implements this; legacy planners only implement Planner.
type ContextualPlanner interface {
	Planner
	CreatePlanWithContext(ctx context.Context, question string, priorResults []*model.SubPlanResult) (*model.ExecutionPlan, error)
}

type PlanStep struct{ planner Planner }

func NewPlanStep(p Planner) *PlanStep { return &PlanStep{planner: p} }
func (s *PlanStep) Name() string      { return "plan" }

func (s *PlanStep) Run(ctx context.Context, state *State) error {
	var ep *model.ExecutionPlan
	var err error

	// Prepend router's plan hint so the planner targets the right task mix.
	question := state.WF.Question
	if state.WF.PlanHint != "" {
		question = state.WF.PlanHint + "\n\nUser question: " + question
	}

	// If there are prior sub-plan results and the planner supports context,
	// pass them in so the plan is more targeted (e.g. "compare" sub-plan).
	if len(state.WF.SubPlanResults) > 0 {
		if cp, ok := s.planner.(ContextualPlanner); ok {
			ep, err = cp.CreatePlanWithContext(ctx, question, state.WF.SubPlanResults)
		} else {
			ep, err = s.planner.CreatePlan(ctx, question)
		}
	} else {
		ep, err = s.planner.CreatePlan(ctx, question)
	}
	if err != nil {
		return fmt.Errorf("planner: %w", err)
	}
	state.WF.ExecPlan = ep

	// Mark data + research tasks as required by default; others optional
	for i := range ep.Tasks {
		t := &ep.Tasks[i]
		if t.Type == model.TaskTypeData || t.Type == model.TaskTypeResearch {
			t.Required = true
		}
	}

	tasks := make([]string, 0, len(ep.Tasks))
	for _, t := range ep.Tasks {
		tasks = append(tasks, string(t.Type))
	}
	state.WF.Plan = &model.AnalysisPlan{
		Symbol: ep.Symbol, DisplayName: ep.DisplayName,
		Focus: ep.Focus, Tasks: tasks,
	}
	state.WF.Scratchpads = make(map[string]*model.AgentScratchpad)
	state.WF.TaskResults = make(map[string]string)

	log.Printf("[plan] symbol=%s focus=%s tasks=%d", ep.Symbol, ep.Focus, len(ep.Tasks))
	return nil
}

// ──────────────────────────────────────────────────────────────────────────────
// Node 2 — MemoryLoadStep
// ──────────────────────────────────────────────────────────────────────────────

type MemoryLoadStep struct{ mem *memory.Manager }

func NewMemoryLoadStep(m *memory.Manager) *MemoryLoadStep { return &MemoryLoadStep{mem: m} }
func (s *MemoryLoadStep) Name() string                    { return "memory_load" }

func (s *MemoryLoadStep) Run(ctx context.Context, state *State) error {
	if s.mem == nil || state.WF.Plan == nil {
		return nil
	}
	mc := s.mem.LoadContext(ctx, state.WF.SessionID, state.WF.Plan.Symbol)
	state.WF.MemoryContext = mc.ToPromptString()
	log.Printf("[memory_load] context_len=%d", len(state.WF.MemoryContext))
	return nil
}

// ──────────────────────────────────────────────────────────────────────────────
// Node 3 — RAGStep  (optional)
// ──────────────────────────────────────────────────────────────────────────────

type RAGStep struct{ kb *rag.KnowledgeBase }

func NewRAGStep(kb *rag.KnowledgeBase) *RAGStep { return &RAGStep{kb: kb} }
func (s *RAGStep) Name() string                 { return "rag_retrieve" }

func (s *RAGStep) Run(ctx context.Context, state *State) error {
	if s.kb == nil {
		return nil
	}
	ragCtx, err := s.kb.Query(ctx, state.WF.Question, 3)
	if err != nil {
		log.Printf("[rag] failed: %v", err)
		return nil
	}
	state.WF.RAGContext = ragCtx
	log.Printf("[rag] retrieved %d chars", len(ragCtx))
	return nil
}

// ──────────────────────────────────────────────────────────────────────────────
// Node 4 — ReActExecuteStep  (fans-out SubTasks to ReActAgent)
//
// Improvements over the original:
//  • Per-task context.WithTimeout (uses SubTask.Timeout or defaultTaskTimeout)
//  • SubTask.Required: if a required task fails, the whole wave is aborted
//  • Result deduplication cache: same (symbol, taskType) in the same session
//    won't be re-executed; cached result is reused
// ──────────────────────────────────────────────────────────────────────────────

type ReActExecuteStep struct {
	executor TaskExecutor
}

func NewReActExecuteStep(e TaskExecutor) *ReActExecuteStep {
	return &ReActExecuteStep{executor: e}
}

func (s *ReActExecuteStep) Name() string { return "react_execute" }

func (s *ReActExecuteStep) Run(ctx context.Context, state *State) error {
	ep := state.WF.ExecPlan
	if ep == nil {
		return fmt.Errorf("react_execute: ExecutionPlan is nil")
	}
	return s.executeTasks(ctx, state, ep.Tasks)
}

// executeTasks is the shared logic used by both the primary and supplement steps.
func (s *ReActExecuteStep) executeTasks(ctx context.Context, state *State, allTasks []model.SubTask) error {
	var execTasks []model.SubTask
	var reportTask *model.SubTask

	for i := range allTasks {
		t := &allTasks[i]
		if t.Type == model.TaskTypeReport {
			reportTask = t
		} else {
			// Skip if already completed (dedup cache)
			if _, done := state.WF.TaskResults[t.ID]; done {
				log.Printf("[react_execute] task %s already cached, skipping", t.ID)
				continue
			}
			execTasks = append(execTasks, *t)
		}
	}

	waves := buildWaves(execTasks)
	for waveIdx := 0; waveIdx < len(waves); waveIdx++ {
		wave := waves[waveIdx]
		log.Printf("[react_execute] wave %d/%d: %d tasks", waveIdx+1, len(waves), len(wave))

		if err := s.runWave(ctx, state, wave); err != nil {
			return err
		}

		// ── Adaptive Re-Planning ─────────────────────────────────────
		// Collect NextTasks declared by the ReAct agent in each finished
		// scratchpad. No extra LLM call: the agent embeds follow-up task
		// specs directly in AgentScratchpad.NextTasks during its finish step.
		//
		// Correctness guarantee: new tasks may have DependsOn edges pointing
		// at still-pending tasks (or vice-versa). Instead of naively appending
		// to the next wave, we re-sort the entire pending+new set.
		var newTasks []model.SubTask
		for _, t := range wave {
			if pad, ok := state.WF.Scratchpads[t.ID]; ok {
				for _, nt := range pad.NextTasks {
					if _, done := state.WF.TaskResults[nt.ID]; !done {
						newTasks = append(newTasks, nt)
					}
				}
			}
		}

		if len(newTasks) > 0 {
			log.Printf("[react_execute] adaptive re-plan: +%d task(s) from scratchpad.NextTasks", len(newTasks))

			if state.WF.ExecPlan != nil {
				state.WF.ExecPlan.Tasks = append(state.WF.ExecPlan.Tasks, newTasks...)
			}
			execTasks = append(execTasks, newTasks...)

			// Collect all still-pending tasks (remaining waves + new tasks),
			// re-sort respecting all DependsOn edges, replace waves tail.
			var pending []model.SubTask
			for _, futureWave := range waves[waveIdx+1:] {
				for _, t := range futureWave {
					if _, done := state.WF.TaskResults[t.ID]; !done {
						pending = append(pending, t)
					}
				}
			}
			for _, t := range newTasks {
				if _, done := state.WF.TaskResults[t.ID]; !done {
					pending = append(pending, t)
				}
			}
			freshWaves := buildWaves(pending)
			waves = append(waves[:waveIdx+1], freshWaves...)
			log.Printf("[react_execute] re-planned: %d remaining wave(s) after wave %d",
				len(waves)-waveIdx-1, waveIdx+1)
		}
	}

	if reportTask != nil {
		state.WF.ExecPlan.Tasks = append(topoSort(execTasks), *reportTask)
	}
	log.Printf("[react_execute] completed %d sub-tasks", len(execTasks))
	return nil
}

// runWave executes all tasks in a single wave concurrently with per-task timeouts.
// If any Required task fails, it returns an error and all goroutines are cancelled.
func (s *ReActExecuteStep) runWave(ctx context.Context, state *State, wave []model.SubTask) error {
	// waveCtx allows us to cancel the whole wave if a required task fails
	waveCtx, cancelWave := context.WithCancel(ctx)
	defer cancelWave()

	type result struct {
		task model.SubTask
		pad  *model.AgentScratchpad
		err  error
	}

	results := make(chan result, len(wave))
	var wg sync.WaitGroup

	for _, task := range wave {
		task := task
		wg.Add(1)
		go func() {
			defer wg.Done()

			// Per-task timeout
			taskCtx, cancel := context.WithTimeout(waveCtx, taskTimeout(task))
			defer cancel()

			pad, err := s.executor.Execute(taskCtx, task, state.WF)
			results <- result{task: task, pad: pad, err: err}
		}()
	}

	// Close results channel when all goroutines finish
	go func() {
		wg.Wait()
		close(results)
	}()

	// Collect results; check required task failures.
	// sync.Once ensures waveErr is set exactly once even if multiple required tasks fail.
	var (
		mu      sync.Mutex
		once    sync.Once
		waveErr error
	)

	for r := range results {
		if r.err != nil {
			log.Printf("[react_execute] task %s failed: %v (required=%v)", r.task.ID, r.err, r.task.Required)
			// Record a failed scratchpad so the task appears in traces
			mu.Lock()
			state.WF.Scratchpads[r.task.ID] = &model.AgentScratchpad{
				TaskID: r.task.ID,
				Result: fmt.Sprintf("[failed: %v]", r.err),
				Done:   false,
			}
			mu.Unlock()
			if r.task.Required {
				once.Do(func() {
					waveErr = fmt.Errorf("required task %s [%s] failed: %w", r.task.ID, r.task.Type, r.err)
					cancelWave()
				})
			}
			continue
		}
		mu.Lock()
		state.WF.Scratchpads[r.task.ID] = r.pad
		state.WF.TaskResults[r.task.ID] = r.pad.Result
		mu.Unlock()
		log.Printf("[react_execute] task %s done (%d cycles)", r.task.ID, len(r.pad.Cycles))
	}

	return waveErr
}

// ──────────────────────────────────────────────────────────────────────────────
// Node 4b — SupplementExecuteStep
//
// Runs the supplemental tasks produced by ReflectStep.
// Reuses ReActExecuteStep.executeTasks logic but reads from SupplementPlan.
// ──────────────────────────────────────────────────────────────────────────────

type SupplementExecuteStep struct{ executor TaskExecutor }

func NewSupplementExecuteStep(e TaskExecutor) *SupplementExecuteStep {
	return &SupplementExecuteStep{executor: e}
}
func (s *SupplementExecuteStep) Name() string { return "supplement_execute" }

func (s *SupplementExecuteStep) Run(ctx context.Context, state *State) error {
	sp := state.WF.SupplementPlan
	if sp == nil || len(sp.Tasks) == 0 {
		log.Printf("[supplement_execute] no supplement tasks, skipping")
		return nil
	}

	log.Printf("[supplement_execute] running %d supplement tasks", len(sp.Tasks))

	// Append supplement tasks to ExecPlan so the dedup cache works correctly
	if state.WF.ExecPlan != nil {
		state.WF.ExecPlan.Tasks = append(state.WF.ExecPlan.Tasks, sp.Tasks...)
	}

	inner := &ReActExecuteStep{executor: s.executor}
	return inner.executeTasks(ctx, state, sp.Tasks)
}

// ──────────────────────────────────────────────────────────────────────────────
// Node 5 — SynthesiseStep
// ──────────────────────────────────────────────────────────────────────────────

type SynthesiseStep struct{ synth Synthesiser }

func NewSynthesiseStep(s Synthesiser) *SynthesiseStep { return &SynthesiseStep{synth: s} }
func (s *SynthesiseStep) Name() string                { return "synthesise" }

func (s *SynthesiseStep) Run(ctx context.Context, state *State) error {
	// Inject token-stream callback so ReportAgent can push chunks to SSE.
	if state.TokenStreamCallback != nil {
		ctx = ContextWithTokenStream(ctx, state.TokenStreamCallback)
	}
	report, err := s.synth.Synthesise(ctx, state.WF)
	if err != nil {
		return fmt.Errorf("synthesise: %w", err)
	}
	state.WF.Report = report
	// Clear stale quality from a previous loop so reflect re-evaluates
	state.WF.ReportQuality = nil
	state.WF.SupplementPlan = nil
	log.Printf("[synthesise] generated: symbol=%s len=%d", report.Symbol, len(report.FullMarkdown))
	return nil
}

// ──────────────────────────────────────────────────────────────────────────────
// Node 6 — MemorySaveStep
// ──────────────────────────────────────────────────────────────────────────────

type MemorySaveStep struct {
	mem *memory.Manager
	kb  *rag.KnowledgeBase
}

func NewMemorySaveStep(m *memory.Manager, kb *rag.KnowledgeBase) *MemorySaveStep {
	return &MemorySaveStep{mem: m, kb: kb}
}
func (s *MemorySaveStep) Name() string { return "memory_save" }

func (s *MemorySaveStep) Run(ctx context.Context, state *State) error {
	if s.mem == nil || state.WF.Report == nil {
		return nil
	}
	s.mem.SaveResult(ctx, state.WF.SessionID, state.WF.Report)
	s.mem.CacheAnalysis(ctx, state.WF.Plan.Symbol, state.WF.Question, state.WF.Report)

	// Ingest the report into RAG knowledge base for future retrieval
	if s.kb != nil {
		if err := s.kb.IngestAnalysisReport(ctx, state.WF.Report); err != nil {
			log.Printf("[memory_save] Warning: RAG ingest failed: %v", err)
		}
	}

	log.Printf("[memory_save] persisted: session=%s symbol=%s", state.WF.SessionID, state.WF.Plan.Symbol)
	return nil
}

// ──────────────────────────────────────────────────────────────────────────────
// Topology helpers
// ──────────────────────────────────────────────────────────────────────────────

func topoSort(tasks []model.SubTask) []model.SubTask {
	byID := make(map[string]model.SubTask, len(tasks))
	for _, t := range tasks {
		byID[t.ID] = t
	}
	visited := make(map[string]bool)
	result := make([]model.SubTask, 0, len(tasks))
	var visit func(id string)
	visit = func(id string) {
		if visited[id] {
			return
		}
		visited[id] = true
		t, ok := byID[id]
		if !ok {
			return
		}
		for _, dep := range t.DependsOn {
			visit(dep)
		}
		result = append(result, t)
	}
	for _, t := range tasks {
		visit(t.ID)
	}
	return result
}

// ──────────────────────────────────────────────────────────────────────────────
// Node 0a — MetaPlanStep  (query decomposition decision)
//
// Asks MetaDecomposer whether the question needs multiple independent
// sub-plan pipelines. If yes, writes SubPlanSpecs to state so that the
// following MetaExecuteStep knows what to run. The normal PlanStep is
// then skipped by the engine.
// If the question is simple, nothing is written and PlanStep runs normally.
// ──────────────────────────────────────────────────────────────────────────────

type MetaPlanStep struct{ decomposer MetaDecomposer }

func NewMetaPlanStep(d MetaDecomposer) *MetaPlanStep { return &MetaPlanStep{decomposer: d} }
func (s *MetaPlanStep) Name() string                 { return "meta_plan" }

func (s *MetaPlanStep) Run(ctx context.Context, state *State) error {
	if s.decomposer == nil {
		return nil
	}
	specs, isComplex, err := s.decomposer.Decompose(ctx, state.WF.Question)
	if err != nil {
		log.Printf("[meta_plan] decompose error (falling through to plan): %v", err)
		return nil
	}
	if !isComplex || len(specs) <= 1 {
		log.Printf("[meta_plan] simple query — falling through to plan node")
		return nil
	}
	// Store specs so MetaExecuteStep can pick them up
	state.MetaSpecs = specs
	log.Printf("[meta_plan] complex query — %d sub-plans queued", len(specs))
	return nil
}

// ──────────────────────────────────────────────────────────────────────────────
// Node 0b — MetaExecuteStep  (independent per-sub-plan pipeline execution)
//
// Runs only when MetaPlanStep has written SubPlanSpecs.
// Each SubPlan is executed as a full independent pipeline
// (plan → memory_load → rag → react → synthesise → reflect) via SubPlanRunner.
// SubPlans respect DependsOn ordering: independent ones run concurrently,
// dependent ones wait for their prerequisites.
// Results are collected into state.WF.SubPlanResults for the final Synthesise.
// ──────────────────────────────────────────────────────────────────────────────

type MetaExecuteStep struct {
	runner SubPlanRunner
}

func NewMetaExecuteStep(r SubPlanRunner) *MetaExecuteStep { return &MetaExecuteStep{runner: r} }

func (s *MetaExecuteStep) Name() string { return "meta_execute" }

func (s *MetaExecuteStep) Run(ctx context.Context, state *State) error {
	specs := state.MetaSpecs
	if len(specs) == 0 {
		return nil
	}

	// allSpecs tracks the full set (original + dynamically discovered).
	// Used for specByID lookup and final result ordering.
	allSpecs := make([]SubPlanSpec, len(specs))
	copy(allSpecs, specs)

	// specByID is kept in sync with allSpecs for O(1) lookup.
	specByID := make(map[string]SubPlanSpec, len(specs))
	for _, sp := range specs {
		specByID[sp.ID] = sp
	}

	// results keyed by SubPlan ID; filled wave by wave.
	results := make(map[string]*model.SubPlanResult, len(specs))
	// cacheMu protects concurrent reads/writes to state.WF.SubPlanCache
	// across goroutines within a wave.
	var cacheMu sync.Mutex

	type outcome struct {
		id  string
		res *model.SubPlanResult
		err error
	}

	// Use index-based loop so dynamically appended waves are also executed.
	waves := buildSubPlanWaves(allSpecs)
	for wi := 0; wi < len(waves); wi++ {
		wave := waves[wi]
		log.Printf("[meta_execute] wave %d/%d: %d sub-plans", wi+1, len(waves), len(wave))
		ch := make(chan outcome, len(wave))

		for _, sp := range wave {
			sp := sp
			// Only pass results that this sub-plan directly depends on.
			// Avoids injecting unrelated upstream context into the prompt,
			// reducing token usage and keeping the LLM focused.
			prior := make([]*model.SubPlanResult, 0, len(sp.DependsOn))
			for _, depID := range sp.DependsOn {
				if r, ok := results[depID]; ok {
					prior = append(prior, r)
				}
			}
			go func() {
				log.Printf("[meta_execute] starting sub-plan %s (deps=%v): %q", sp.ID, sp.DependsOn, sp.Question)

				// Check sub-plan cache before running the full pipeline
				cacheMu.Lock()
				cached := state.WF.SubPlanCache[sp.cacheKey()]
				cacheMu.Unlock()
				if cached != nil {
					log.Printf("[meta_execute] sub-plan %s cache hit", sp.ID)
					ch <- outcome{
						id: sp.ID,
						res: &model.SubPlanResult{
							SubPlanID:    sp.ID,
							Description:  sp.Description,
							Question:     sp.Question,
							Report:       cached,
							NextSubPlans: cached.NextSubPlans,
						},
					}
					return
				}

				report, err := s.runner.RunSubPlan(
					ctx,
					state.WF.RequestID+"/"+sp.ID,
					state.WF.SessionID,
					sp.Question,
					prior,
				)
				if err != nil {
					log.Printf("[meta_execute] sub-plan %s failed: %v", sp.ID, err)
					ch <- outcome{id: sp.ID, err: err}
					return
				}

				cacheMu.Lock()
				if state.WF.SubPlanCache == nil {
					state.WF.SubPlanCache = make(map[string]*model.ResearchReport)
				}
				state.WF.SubPlanCache[sp.cacheKey()] = report
				cacheMu.Unlock()

				ch <- outcome{
					id: sp.ID,
					res: &model.SubPlanResult{
						SubPlanID:    sp.ID,
						Description:  sp.Description,
						Question:     sp.Question,
						Report:       report,
						NextSubPlans: report.NextSubPlans, // populated by Synthesiser inline
					},
				}
			}()
		}

		// Collect this wave's outcomes.
		waveResults := make([]*model.SubPlanResult, 0, len(wave))
		for range wave {
			o := <-ch
			if o.err != nil {
				r := &model.SubPlanResult{SubPlanID: o.id, Description: specByID[o.id].Description}
				results[o.id] = r
				state.WF.FailedSubPlanIDs = append(state.WF.FailedSubPlanIDs, o.id)
				observability.M.SubPlanTotal.WithLabelValues("failed").Inc()
				// Still include failed results so discovery can reason about gaps
				waveResults = append(waveResults, r)
			} else {
				results[o.id] = o.res
				observability.M.SubPlanTotal.WithLabelValues("success").Inc()
				waveResults = append(waveResults, o.res)
			}
		}

		// ── Adaptive SubPlan re-planning ─────────────────────────────
		// Collect NextSubPlans embedded in each wave result. No extra LLM
		// call: the synthesiser embeds follow-up sub-plan specs directly in
		// SubPlanResult.NextSubPlans during the sub-plan's synthesise step.
		//
		// Correctness: new specs may depend on still-pending specs or vice-versa.
		// Re-sort the entire pending+new set rather than naively appending.
		var newSpecs []SubPlanSpec
		for _, r := range waveResults {
			for _, ns := range r.NextSubPlans {
				if _, exists := specByID[ns.ID]; !exists {
					newSpecs = append(newSpecs, SubPlanSpec{
						ID:          ns.ID,
						Description: ns.Description,
						Question:    ns.Question,
						DependsOn:   ns.DependsOn,
					})
				}
			}
		}

		if len(newSpecs) > 0 {
			log.Printf("[meta_execute] wave %d: +%d new sub-plan(s) from NextSubPlans, re-planning",
				wi+1, len(newSpecs))

			for _, ns := range newSpecs {
				specByID[ns.ID] = ns
				allSpecs = append(allSpecs, ns)
			}

			var pending []SubPlanSpec
			for _, futureWave := range waves[wi+1:] {
				for _, sp := range futureWave {
					if _, done := results[sp.ID]; !done {
						pending = append(pending, sp)
					}
				}
			}
			for _, ns := range newSpecs {
				if _, done := results[ns.ID]; !done {
					pending = append(pending, ns)
				}
			}
			if len(pending) > 0 {
				freshWaves := buildSubPlanWaves(pending)
				waves = append(waves[:wi+1], freshWaves...)
				log.Printf("[meta_execute] re-planned: %d remaining wave(s) after wave %d",
					len(waves)-wi-1, wi+1)
			}
		}
	}

	// Preserve insertion order (original specs first, then discovered ones).
	out := make([]*model.SubPlanResult, 0, len(allSpecs))
	for _, sp := range allSpecs {
		if r, ok := results[sp.ID]; ok {
			out = append(out, r)
		}
	}
	state.WF.SubPlanResults = out
	log.Printf("[meta_execute] completed %d sub-plans (%d originally planned)",
		len(out), len(specs))
	return nil
}

// buildSubPlanWaves topologically sorts SubPlanSpecs into dependency waves.
func buildSubPlanWaves(specs []SubPlanSpec) [][]SubPlanSpec {
	wave := make(map[string]int, len(specs))
	var waveOf func(id string) int
	waveOf = func(id string) int {
		if w, ok := wave[id]; ok {
			return w
		}
		// find the spec
		best := 0
		for _, sp := range specs {
			if sp.ID != id {
				continue
			}
			for _, dep := range sp.DependsOn {
				if w := waveOf(dep) + 1; w > best {
					best = w
				}
			}
		}
		wave[id] = best
		return best
	}
	for _, sp := range specs {
		waveOf(sp.ID)
	}
	maxWave := 0
	for _, w := range wave {
		if w > maxWave {
			maxWave = w
		}
	}
	waves := make([][]SubPlanSpec, maxWave+1)
	for _, sp := range specs {
		w := wave[sp.ID]
		waves[w] = append(waves[w], sp)
	}
	return waves
}

func buildWaves(tasks []model.SubTask) [][]model.SubTask {
	byID := make(map[string]model.SubTask, len(tasks))
	for _, t := range tasks {
		byID[t.ID] = t
	}
	wave := make(map[string]int, len(tasks))
	var waveOf func(id string) int
	waveOf = func(id string) int {
		if w, ok := wave[id]; ok {
			return w
		}
		t, ok := byID[id]
		if !ok {
			return 0
		}
		best := 0
		for _, dep := range t.DependsOn {
			if w := waveOf(dep) + 1; w > best {
				best = w
			}
		}
		wave[id] = best
		return best
	}
	for _, t := range tasks {
		waveOf(t.ID)
	}
	maxWave := 0
	for _, w := range wave {
		if w > maxWave {
			maxWave = w
		}
	}
	waves := make([][]model.SubTask, maxWave+1)
	for _, t := range tasks {
		waves[wave[t.ID]] = append(waves[wave[t.ID]], t)
	}
	return waves
}

// md5Hash returns the MD5 checksum of a string.
func md5Hash(s string) [16]byte {
	return md5.Sum([]byte(s))
}
