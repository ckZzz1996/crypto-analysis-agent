package workflow

import (
	"context"
	"sync"
	"time"

	"crypto-analysis-agent/model"
)

// ──────────────────────────────────────────────
// Step Status
// ──────────────────────────────────────────────

// StepStatus represents the execution state of a single workflow step
type StepStatus string

const (
	StatusPending StepStatus = "pending" // initial state before RecordStart is called
	StatusRunning StepStatus = "running"
	StatusDone    StepStatus = "done"
	StatusFailed  StepStatus = "failed"
	StatusSkipped StepStatus = "skipped"
)

// pending is used as the zero-value initialiser in NewState
var _ StepStatus = StatusPending

// StepResult records the outcome of one step execution
type StepResult struct {
	StepName  string        `json:"step_name"`
	Status    StepStatus    `json:"status"`
	StartedAt time.Time     `json:"started_at"`
	EndedAt   time.Time     `json:"ended_at"`
	Duration  time.Duration `json:"duration_ms"`
	Error     string        `json:"error,omitempty"`
	Retries   int           `json:"retries,omitempty"`
}

// ──────────────────────────────────────────────
// State — the graph state passed through langgraphgo nodes
// ──────────────────────────────────────────────

// StepCallback is called immediately after each node completes (done, failed, or skipped).
// Used by the SSE handler to push real-time step events without waiting for the full pipeline.
type StepCallback func(result *StepResult)

// ── Token Streaming ──────────────────────────────────────────────────────────

// tokenStreamKey is an unexported context key for the report token stream callback.
type tokenStreamKey struct{}

// ContextWithTokenStream wraps ctx with a per-token streaming callback.
// The callback is called by ReportAgent.Generate for each LLM output chunk.
func ContextWithTokenStream(ctx context.Context, cb func(chunk string)) context.Context {
	return context.WithValue(ctx, tokenStreamKey{}, cb)
}

// TokenStreamFromContext retrieves the token streaming callback, or nil.
func TokenStreamFromContext(ctx context.Context) func(string) {
	cb, _ := ctx.Value(tokenStreamKey{}).(func(string))
	return cb
}

// State is the shared mutable context passed through every node.
// mu protects Steps and stepSeq: runWave goroutines record results
// concurrently, so all Record* methods must hold the lock.
type State struct {
	WF *model.WorkflowContext

	// StepCallback, if set, is invoked immediately after each node completes.
	StepCallback StepCallback

	// TokenStreamCallback, if set, receives individual text chunks emitted
	// during the synthesise step. Used by the SSE handler for typewriter-style
	// report streaming (event: report_chunk).
	TokenStreamCallback func(chunk string)

	// MetaSpecs holds sub-plan specs written by MetaPlanStep and consumed by
	// MetaExecuteStep. Kept in State (not WorkflowContext) to avoid an
	// import cycle between the workflow and model packages.
	MetaSpecs []SubPlanSpec

	// mu protects Steps and stepSeq
	mu      sync.Mutex
	Steps   map[string]*StepResult `json:"steps"`
	stepSeq []string

	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at,omitempty"`
}

// NewState creates a new workflow State
func NewState(requestID, sessionID, question string) *State {
	return &State{
		WF: &model.WorkflowContext{
			RequestID:    requestID,
			SessionID:    sessionID,
			Question:     question,
			MaxLLMCalls:  defaultMaxLLMCalls,
			SubPlanCache: make(map[string]*model.ResearchReport),
		},
		Steps:     make(map[string]*StepResult),
		StartedAt: time.Now(),
	}
}

// RecordStart marks a step as running
func (s *State) RecordStart(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.Steps[name]; !exists {
		s.stepSeq = append(s.stepSeq, name)
	}
	s.Steps[name] = &StepResult{
		StepName:  name,
		Status:    StatusRunning,
		StartedAt: time.Now(),
	}
}

// RecordDone marks a step as successfully completed
func (s *State) RecordDone(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.Steps[name]; ok {
		r.Status = StatusDone
		r.EndedAt = time.Now()
		r.Duration = r.EndedAt.Sub(r.StartedAt)
	}
}

// RecordFailed marks a step as failed with an error message
func (s *State) RecordFailed(name string, err error, retries int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.Steps[name]; ok {
		r.Status = StatusFailed
		r.EndedAt = time.Now()
		r.Duration = r.EndedAt.Sub(r.StartedAt)
		r.Error = err.Error()
		r.Retries = retries
	}
}

// RecordSkipped marks a step as skipped
func (s *State) RecordSkipped(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.Steps[name]; !exists {
		s.stepSeq = append(s.stepSeq, name)
	}
	s.Steps[name] = &StepResult{
		StepName: name,
		Status:   StatusSkipped,
		EndedAt:  time.Now(),
	}
}

// Summary returns ordered step results for observability
func (s *State) Summary() []*StepResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*StepResult, 0, len(s.stepSeq))
	for _, name := range s.stepSeq {
		if r, ok := s.Steps[name]; ok {
			out = append(out, r)
		}
	}
	return out
}

// ── Semantic Router ──────────────────────────────────────────────────────────

// RouteOutput is the minimal routing metadata that RouteStep writes into WorkflowContext.
// routing.RouteResult satisfies this via its getter methods and a RouteQuestion adapter.
type RouteOutput struct {
	Intent        string // "price_query" | "simple_analysis" | "comparison" | "macro_analysis" | "onchain"
	PrimarySymbol string // normalized CoinGecko symbol id
	PlanHintText  string // injected verbatim into PlanStep question prefix
}

// IntentRouter classifies a question and returns routing metadata.
// *routing.Router satisfies this via the agent.routerAdapter.
type IntentRouter interface {
	RouteQuestion(ctx context.Context, question string) RouteOutput
}

// ── Step interface (legacy compatibility) ─────────────────────────────────────

// Step is the unit of work in a workflow
type Step interface {
	Name() string
	Run(ctx context.Context, state *State) error
}
