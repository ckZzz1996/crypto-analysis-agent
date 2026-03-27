package workflow

import (
	"context"
	"fmt"
	"log"
	"time"

	"crypto-analysis-agent/model"
	"crypto-analysis-agent/observability"
)

// ──────────────────────────────────────────────
// Node name constants
// ──────────────────────────────────────────────

const (
	nodeRoute       = "route"         // optional: semantic intent classifier
	nodeMetaPlan    = "meta_plan"
	nodeMetaExecute = "meta_execute"
	nodePlan        = "plan"
	nodeMemoryLoad  = "memory_load"
	nodeRAG         = "rag_retrieve"
	nodeReAct       = "react_execute"
	nodeSupplement  = "supplement_execute"
	nodeSynthesise  = "synthesise"
	nodeReflect     = "reflect"
	nodeMemorySave  = "memory_save"
)

// ──────────────────────────────────────────────
// ConditionalGraph — the sole graph executor
//
// Topology:
//
//	meta_plan  (optional: LLM judges simple vs complex)
//	  │
//	  ├─(simple / no MetaDecomposer)
//	  │    └─ plan → memory_load → rag_retrieve → react_execute
//	  │                                                 ↓
//	  │                                            synthesise
//	  │
//	  └─(complex: MetaSpecs written)
//	       └─ meta_execute
//	              Each SubPlan runs its own full pipeline concurrently
//	              (plan → memory_load → rag → react → synthesise → reflect)
//	              respecting DependsOn ordering between sub-plans.
//	              Sub-plan reports collected into state.WF.SubPlanResults.
//	                   ↓
//	              synthesise  (merges SubPlanResults into final report)
//
//	synthesise → reflect
//	                ├─(score ≥ 0.75)── memory_save → END
//	                └─(score < 0.75)── supplement_execute → synthesise (loop)
// ──────────────────────────────────────────────

// GraphNode holds a step and its configuration.
type GraphNode struct {
	name     string
	step     Step
	optional bool
}

// CheckpointStore persists workflow state snapshots for crash recovery.
// If nil, checkpointing is disabled (default for development).
type CheckpointStore interface {
	// Save persists the current state snapshot keyed by requestID + node name.
	Save(ctx context.Context, requestID string, afterNode string, state *State) error
	// Load retrieves the last checkpoint for a requestID.
	// Returns ("", nil) if no checkpoint exists.
	Load(ctx context.Context, requestID string) (afterNode string, state *State, err error)
}

// GraphEngine is the unified graph executor with conditional routing.
// It replaces the old dual-system of langgraphgo linear + hand-rolled conditional.
type GraphEngine struct {
	nodes      map[string]GraphNode
	state      *State
	checkpoint CheckpointStore // optional: persist state between nodes
}

// NewGraphEngine creates a new engine.
func NewGraphEngine(state *State) *GraphEngine {
	return &GraphEngine{
		nodes: make(map[string]GraphNode),
		state: state,
	}
}

// WithCheckpoint enables state persistence between nodes.
func (g *GraphEngine) WithCheckpoint(cs CheckpointStore) *GraphEngine {
	g.checkpoint = cs
	return g
}

// Register adds a node to the graph.
func (g *GraphEngine) Register(name string, step Step, optional bool) *GraphEngine {
	g.nodes[name] = GraphNode{name: name, step: step, optional: optional}
	return g
}

// RegisteredNodes returns the names of all registered nodes in execution order.
// Optional nodes are marked with a "?" suffix. Used by diagnostic endpoints.
func (g *GraphEngine) RegisteredNodes() []string {
	order := nodeOrder()
	result := make([]string, 0, len(order))
	for _, name := range order {
		if n, ok := g.nodes[name]; ok {
			label := name
			if n.optional {
				label = name + "?"
			}
			result = append(result, label)
		}
	}
	return result
}

// runNode executes a single named node with timeout, recording, and optional-failure handling.
func (g *GraphEngine) runNode(ctx context.Context, name string) error {
	n, ok := g.nodes[name]
	if !ok {
		return fmt.Errorf("graph: node '%s' not registered", name)
	}

	spanCtx, span := observability.Start(ctx, "workflow.node",
		"node", name,
		"request_id", g.state.WF.RequestID,
	)
	defer span.End()

	g.state.RecordStart(name)
	stepCtx, cancel := context.WithTimeout(spanCtx, 5*time.Minute)
	defer cancel()

	start := time.Now()
	if err := n.step.Run(stepCtx, g.state); err != nil {
		elapsed := time.Since(start).Seconds()
		observability.M.NodeDuration.WithLabelValues(name).Observe(elapsed)
		span.RecordError(err)
		optional := "false"
		if n.optional {
			optional = "true"
		}
		observability.M.NodeErrors.WithLabelValues(name, optional).Inc()
		if n.optional {
			log.Printf("[Graph] Optional node '%s' failed (continuing): %v", name, err)
			g.state.RecordFailed(name, err, 0)
			g.fireCallback(name)
			return nil
		}
		g.state.RecordFailed(name, err, 0)
		g.fireCallback(name)
		return fmt.Errorf("node '%s' failed: %w", name, err)
	}

	elapsed := time.Since(start)
	observability.M.NodeDuration.WithLabelValues(name).Observe(elapsed.Seconds())
	g.state.RecordDone(name)
	g.fireCallback(name)
	span.SetAttr("duration_ms", elapsed.Round(time.Millisecond).String())
	log.Printf("[Graph] + Node '%s' done (%s)", name, elapsed.Round(time.Millisecond))

	if g.checkpoint != nil {
		if err := g.checkpoint.Save(ctx, g.state.WF.RequestID, name, g.state); err != nil {
			log.Printf("[Graph] Warning: checkpoint save failed after '%s': %v", name, err)
		}
	}
	return nil
}

// skipNode records a node as skipped and fires the step callback.
func (g *GraphEngine) skipNode(name string) {
	observability.M.NodeSkips.WithLabelValues(name).Inc()
	g.state.RecordSkipped(name)
	g.fireCallback(name)
}

// fireCallback invokes state.StepCallback if set. Safe to call from any goroutine.
func (g *GraphEngine) fireCallback(name string) {
	if g.state.StepCallback == nil {
		return
	}
	g.state.mu.Lock()
	result := g.state.Steps[name]
	g.state.mu.Unlock()
	if result != nil {
		g.state.StepCallback(result)
	}
}

// Run executes the full conditional graph.
func (g *GraphEngine) Run(ctx context.Context) error {
	// ── -1. Route (optional: semantic intent classification) ──────────────
	// Must run before MetaPlan so PlanStep receives the intent hint.
	if _, ok := g.nodes[nodeRoute]; ok {
		if err := g.runNode(ctx, nodeRoute); err != nil {
			// Routing failure is non-fatal — continue with default pipeline.
			log.Printf("[Graph] Warning: route node failed (continuing): %v", err)
		}
	}

	// ── 0. MetaPlan (optional) ────────────────────────────────────────────
	// Runs only when a MetaPlanStep is registered. Writes MetaSpecs to State
	// if the question is complex; otherwise leaves MetaSpecs empty.
	if _, ok := g.nodes[nodeMetaPlan]; ok {
		if err := g.runNode(ctx, nodeMetaPlan); err != nil {
			return err
		}
	}

	// ── Branch: complex (meta_execute) vs simple (plan → react) ──────────
	if len(g.state.MetaSpecs) > 0 {
		// Complex path: each sub-plan runs its own full pipeline inside
		// meta_execute. Skip plan / memory_load / rag / react_execute entirely.
		log.Printf("[Graph] Complex query — running meta_execute (%d sub-plans)", len(g.state.MetaSpecs))
		g.skipNode(nodePlan)
		g.skipNode(nodeMemoryLoad)
		g.skipNode(nodeRAG)
		g.skipNode(nodeReAct)
		if err := g.runNode(ctx, nodeMetaExecute); err != nil {
			return err
		}
	} else {
		// Simple path: normal plan → (optional memory/rag) → react
		g.skipNode(nodeMetaExecute)
		if err := g.runNode(ctx, nodePlan); err != nil {
			return err
		}
		if isSimplePlan(g.state) {
			log.Printf("[Graph] Simple plan — skipping memory/RAG/ReAct")
			g.skipNode(nodeMemoryLoad)
			g.skipNode(nodeRAG)
			g.skipNode(nodeReAct)
		} else {
			for _, name := range []string{nodeMemoryLoad, nodeRAG, nodeReAct} {
				if err := g.runNode(ctx, name); err != nil {
					return err
				}
			}
		}
	}

	// ── Synthesise → Reflect loop ─────────────────────────────────────────
	// Both paths converge here. For the complex path, Synthesise receives
	// state.WF.SubPlanResults and merges them into the final report.
	for {
		if err := g.runNode(ctx, nodeSynthesise); err != nil {
			return err
		}
		if err := g.runNode(ctx, nodeReflect); err != nil {
			return err
		}
		if needsRetry(g.state) {
			log.Printf("[Graph] Reflection retry — running supplement_execute")
			if err := g.runNode(ctx, nodeSupplement); err != nil {
				return err
			}
			continue
		}
		break
	}

	// ── Memory save ───────────────────────────────────────────────────────
	return g.runNode(ctx, nodeMemorySave)
}

// ──────────────────────────────────────────────
// Routing helpers
// ──────────────────────────────────────────────

// isSimplePlan returns true only when every non-report task is of type "reason"
// (pure LLM reasoning, no tools needed).
func isSimplePlan(state *State) bool {
	if state.WF.ExecPlan == nil {
		return false
	}
	for _, t := range state.WF.ExecPlan.Tasks {
		if t.Type == model.TaskTypeReport || t.Type == model.TaskTypeReason {
			continue
		}
		return false
	}
	return true
}

// needsRetry returns true when the reflection step flagged the report for retry.
func needsRetry(state *State) bool {
	q := state.WF.ReportQuality
	if q == nil || !q.ShouldRetry {
		return false
	}
	return state.WF.SupplementPlan != nil && len(state.WF.SupplementPlan.Tasks) > 0
}

// nodeOrder returns the linear execution sequence for the graph.
// Used by Resume to determine which nodes to skip.
func nodeOrder() []string {
	return []string{
		nodeRoute,
		nodeMetaPlan, nodeMetaExecute, nodePlan, nodeMemoryLoad, nodeRAG, nodeReAct,
		nodeSynthesise, nodeReflect, nodeSupplement, nodeMemorySave,
	}
}

// Resume restores state from the last checkpoint and continues execution
// from the node after the checkpoint. Returns an error if no checkpoint exists.
func (g *GraphEngine) Resume(ctx context.Context, requestID string) error {
	if g.checkpoint == nil {
		return fmt.Errorf("checkpoint store not configured")
	}

	afterNode, savedState, err := g.checkpoint.Load(ctx, requestID)
	if err != nil {
		return fmt.Errorf("checkpoint load failed: %w", err)
	}
	if savedState == nil {
		return fmt.Errorf("no checkpoint found for request %s", requestID)
	}

	// Restore state
	g.state = savedState
	log.Printf("[Graph] Resuming from checkpoint after '%s' for request %s", afterNode, requestID)

	// Find the position in the node order
	order := nodeOrder()
	startIdx := -1
	for i, name := range order {
		if name == afterNode {
			startIdx = i + 1
			break
		}
	}
	if startIdx < 0 {
		return fmt.Errorf("cannot resume: checkpoint node '%s' not found in order", afterNode)
	}
	if startIdx >= len(order) {
		log.Printf("[Graph] Resume: already at last node '%s', nothing to do", afterNode)
		return nil
	}

	// Execute only the remaining nodes in order.
	// Nodes that were already completed (present in state.Steps with StatusDone)
	// are skipped so we don't re-run work that already succeeded.
	for _, name := range order[startIdx:] {
		if _, ok := g.nodes[name]; !ok {
			// Node not registered in this engine (e.g. meta_execute on simple path)
			continue
		}
		g.state.mu.Lock()
		result, seen := g.state.Steps[name]
		g.state.mu.Unlock()
		if seen && result.Status == StatusDone {
			log.Printf("[Graph] Resume: skipping already-done node '%s'", name)
			continue
		}
		if err := g.runNode(ctx, name); err != nil {
			return err
		}
	}
	return nil
}
