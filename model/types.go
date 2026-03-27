package model

import (
	"context"
	"time"
)

// ────────────────────────────────────────────────
// LLM Token Usage & Cost Tracking
// ────────────────────────────────────────────────

// TokenUsage accumulates LLM token consumption across all calls in one request.
// Attached to context via ContextWithTokenUsage; read back after the pipeline.
type TokenUsage struct {
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	EstimatedCostUSD float64 `json:"estimated_cost_usd"`
	// PrimaryModel is the last model name seen (used for pricing lookup).
	PrimaryModel string `json:"primary_model,omitempty"`
}

type tokenUsageKey struct{}

// ContextWithTokenUsage attaches a new TokenUsage accumulator to ctx.
// Returns the enriched context and a pointer to the accumulator (for reading after).
func ContextWithTokenUsage(ctx context.Context) (context.Context, *TokenUsage) {
	u := &TokenUsage{}
	return context.WithValue(ctx, tokenUsageKey{}, u), u
}

// TokenUsageFromContext retrieves the TokenUsage accumulator from ctx, or nil.
func TokenUsageFromContext(ctx context.Context) *TokenUsage {
	u, _ := ctx.Value(tokenUsageKey{}).(*TokenUsage)
	return u
}

// ────────────────────────────────────────────────
// Request / Response
// ────────────────────────────────────────────────

// AnalysisRequest is the incoming API payload
type AnalysisRequest struct {
	Question  string `json:"question" binding:"required"` // e.g. "帮我分析 BTC 最近为什么涨"
	Symbol    string `json:"symbol,omitempty"`            // e.g. "bitcoin" (optional, parsed by planner)
	SessionID string `json:"session_id,omitempty"`        // optional; auto-generated if empty
}

// AnalysisResponse is the final API response
type AnalysisResponse struct {
	RequestID     string          `json:"request_id"`
	SessionID     string          `json:"session_id"`
	Symbol        string          `json:"symbol"`
	Question      string          `json:"question"`
	Report        *ResearchReport `json:"report"`
	Cached        bool            `json:"cached"`
	WorkflowTrace interface{}     `json:"workflow_trace,omitempty"` // []workflow.StepResult
	TokenUsage    *TokenUsage     `json:"token_usage,omitempty"`    // populated when not cached
	CreatedAt     time.Time       `json:"created_at"`
}

// ────────────────────────────────────────────────
// Planner
// ────────────────────────────────────────────────

// AnalysisPlan is produced by the Planner Agent
type AnalysisPlan struct {
	Symbol      string   `json:"symbol"`       // normalized coin ID, e.g. "bitcoin"
	DisplayName string   `json:"display_name"` // e.g. "BTC"
	Focus       string   `json:"focus"`        // e.g. "price surge reason"
	Tasks       []string `json:"tasks"`        // ["research", "data", "sentiment", "report"]
}

// ────────────────────────────────────────────────
// Data Agent
// ────────────────────────────────────────────────

// PriceData holds current market data for a coin
type PriceData struct {
	Symbol            string    `json:"symbol"`
	Name              string    `json:"name"`
	CurrentPrice      float64   `json:"current_price"`
	PriceChange24h    float64   `json:"price_change_24h"`
	PriceChangePct24h float64   `json:"price_change_pct_24h"`
	PriceChange7d     float64   `json:"price_change_7d,omitempty"`
	MarketCap         float64   `json:"market_cap"`
	Volume24h         float64   `json:"volume_24h"`
	High24h           float64   `json:"high_24h"`
	Low24h            float64   `json:"low_24h"`
	CirculatingSupply float64   `json:"circulating_supply"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// OHLCV is one candlestick data point
type OHLCV struct {
	Timestamp time.Time `json:"timestamp"`
	Open      float64   `json:"open"`
	High      float64   `json:"high"`
	Low       float64   `json:"low"`
	Close     float64   `json:"close"`
	Volume    float64   `json:"volume"`
}

// TechnicalIndicators holds computed TA values
type TechnicalIndicators struct {
	MA7        float64   `json:"ma7"`
	MA30       float64   `json:"ma30"`
	RSI14      float64   `json:"rsi14"`
	MACD       float64   `json:"macd"`
	MACDSignal float64   `json:"macd_signal"`
	MACDHist   float64   `json:"macd_hist"`
	Trend      string    `json:"trend"` // "bullish" / "bearish" / "neutral"
	UpdatedAt  time.Time `json:"updated_at"`
}

// MarketData is the full output of the Data Agent
type MarketData struct {
	Price      *PriceData           `json:"price"`
	OHLCV      []OHLCV              `json:"ohlcv,omitempty"`
	Indicators *TechnicalIndicators `json:"indicators"`
}

// ────────────────────────────────────────────────
// Research Agent
// ────────────────────────────────────────────────

// NewsItem is a single news article
type NewsItem struct {
	Title       string    `json:"title"`
	Description string    `json:"description"`
	URL         string    `json:"url"`
	Source      string    `json:"source"`
	PublishedAt time.Time `json:"published_at"`
}

// NewsResult is the output of the Research Agent
type NewsResult struct {
	Query string     `json:"query"`
	Items []NewsItem `json:"items"`
	Total int        `json:"total"`
}

// ────────────────────────────────────────────────
// Sentiment Agent
// ────────────────────────────────────────────────

// SocialPost is a single social media post
type SocialPost struct {
	ID        string    `json:"id"`
	Text      string    `json:"text"`
	Author    string    `json:"author"`
	Source    string    `json:"source"` // "twitter" | "reddit" | "cryptopanic"
	Likes     int       `json:"likes"`
	Retweets  int       `json:"retweets,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// SentimentResult is the output of the Sentiment Agent
type SentimentResult struct {
	Symbol           string       `json:"symbol"`
	OverallSentiment string       `json:"overall_sentiment"` // "bullish" | "bearish" | "neutral"
	BullishScore     float64      `json:"bullish_score"`     // 0-100
	BearishScore     float64      `json:"bearish_score"`
	NeutralScore     float64      `json:"neutral_score"`
	Posts            []SocialPost `json:"posts,omitempty"`
	Summary          string       `json:"summary"`
	SampleCount      int          `json:"sample_count"`
}

// ────────────────────────────────────────────────
// RAG
// ────────────────────────────────────────────────

// KnowledgeDoc is a document stored in the vector DB
type KnowledgeDoc struct {
	ID        string    `json:"id"`
	Content   string    `json:"content"`
	Source    string    `json:"source"`
	Topic     string    `json:"topic"`      // e.g. "btc_history", "eth_mechanism"
	Score     float32   `json:"score,omitempty"`     // cosine similarity returned by Search
	CreatedAt time.Time `json:"created_at,omitempty"` // ingestion time, for time-decay weighting
}

// ────────────────────────────────────────────────
// Final Report
// ────────────────────────────────────────────────

// ResearchReport is the final structured output
type ResearchReport struct {
	Symbol           string           `json:"symbol"`
	DisplayName      string           `json:"display_name"`
	Question         string           `json:"question"`
	PriceSummary     string           `json:"price_summary"`
	NewsHighlights   []NewsItem       `json:"news_highlights"`
	SentimentSummary string           `json:"sentiment_summary"`
	TechnicalSummary string           `json:"technical_summary"`
	Conclusion       string           `json:"conclusion"`
	RiskWarning      string           `json:"risk_warning"`
	FullMarkdown     string           `json:"full_markdown"`
	MarketData       *MarketData      `json:"market_data,omitempty"`
	Sentiment        *SentimentResult `json:"sentiment,omitempty"`
	GeneratedAt      time.Time        `json:"generated_at"`
	// NextSubPlans carries follow-up sub-plan suggestions identified during
	// this report's synthesis (e.g. "BTC miner analysis revealed strong ETH
	// correlation → add ETH miner sub-plan"). Populated by the Synthesiser
	// when running inside MetaExecuteStep; read by MetaExecuteStep to
	// trigger adaptive re-planning without an extra LLM call.
	NextSubPlans []NextSubPlanSpec `json:"next_sub_plans,omitempty"`
}

// ────────────────────────────────────────────────
// Agent internal
// ────────────────────────────────────────────────

// AgentResult is a generic result wrapper passed between agents
type AgentResult struct {
	AgentName string      `json:"agent_name"`
	Success   bool        `json:"success"`
	Data      interface{} `json:"data,omitempty"`
	Error     string      `json:"error,omitempty"`
}

// ReportQuality is produced by the Reflection step after synthesis.
// The LLM self-evaluates the generated report and decides whether to loop.
type ReportQuality struct {
	Score       float64  `json:"score"`      // 0.0–1.0 overall (computed from dimensions)
	Assessment  string   `json:"assessment"` // "good" | "partial" | "poor"
	Missing     []string `json:"missing"`    // topics / data gaps
	Critique    string   `json:"critique"`
	ShouldRetry bool     `json:"should_retry"` // true → re-run supplemental tasks

	// ── Multi-dimensional scores (P1 enhancement) ─────────────────────
	// Each dimension is 0.0–1.0. If all are zero (old-style reflector),
	// the top-level Score is used directly.
	DataCompleteness float64 `json:"data_completeness,omitempty"` // are all requested data types present?
	ReasoningDepth   float64 `json:"reasoning_depth,omitempty"`   // is the analysis deep and insightful?
	FactualAccuracy  float64 `json:"factual_accuracy,omitempty"`  // are numbers/facts correct?
	Actionability    float64 `json:"actionability,omitempty"`     // does the report give actionable advice?
	Balance          float64 `json:"balance,omitempty"`           // are both bull and bear cases considered?

	// ── Devil's Advocate (P2 enhancement) ─────────────────────────────
	// Counter-evidence that opposes the report's conclusion.
	// Used to enrich the report's risk section on retry.
	CounterEvidence []string `json:"counter_evidence,omitempty"`
}

// SupplementPlan is produced by the Reflection step when ShouldRetry==true.
// It carries additional sub-tasks that fill the identified gaps.
type SupplementPlan struct {
	Tasks []SubTask `json:"tasks"`
}

// WorkflowContext carries shared state across the pipeline
type WorkflowContext struct {
	RequestID     string
	SessionID     string
	Question      string
	Plan          *AnalysisPlan
	News          *NewsResult
	Market        *MarketData
	Sentiment     *SentimentResult
	RAGContext    string
	MemoryContext string // injected from Redis + MySQL
	Report        *ResearchReport

	// ── Semantic Router ───────────────────────────────────────────────
	// Set by RouteStep (before plan) so downstream steps can adapt.
	// IntentHint: "price_query" | "simple_analysis" | "comparison" | ...
	// PlanHint:   natural-language instruction injected into the plan prompt.
	IntentHint string
	PlanHint   string

	// ReAct + Plan-and-Solve additions
	ExecPlan    *ExecutionPlan              // structured plan from PlanAndSolve planner
	Scratchpads map[string]*AgentScratchpad // taskID → scratchpad
	TaskResults map[string]string           // taskID → final result text

	// Reflection additions
	ReportQuality  *ReportQuality  // set by ReflectStep after synthesise
	SupplementPlan *SupplementPlan // set by ReflectStep when retry needed
	ReflectCount   int             // how many reflection loops have run

	// Devil's Advocate: counter-evidence collected during reflection.
	// Injected into the Synthesise prompt on retry loops so the report
	// explicitly addresses opposing viewpoints.
	CounterEvidence []string

	// MetaPlanner: sub-plan results — dual purpose:
	//   1. Injected into a dependent sub-plan's pipeline as "prior context" so
	//      the Planner and Synthesiser can reference upstream conclusions.
	//   2. Collected by MetaExecuteStep after all sub-plans finish; consumed by
	//      the final Synthesise step to produce a unified comparison report.
	SubPlanResults []*SubPlanResult

	// FailedSubPlanIDs records sub-plans that failed during meta_execute.
	// Consumed by ReflectStep to apply a quality penalty.
	FailedSubPlanIDs []string

	// SubPlanCache caches completed sub-plan reports keyed by question hash.
	// Prevents redundant re-execution of identical sub-plan questions within
	// the same session (e.g. user asks a slightly rephrased complex question).
	SubPlanCache map[string]*ResearchReport

	// LLMCallCount tracks the total number of LLM calls made during this request.
	// MaxLLMCalls is the hard cap; when reached, all optional LLM steps
	// (inner-loop reflect, supplement) are skipped to prevent runaway cost.
	// 0 means unlimited.
	LLMCallCount int
	MaxLLMCalls  int
}

// SubPlanResult holds the outcome of one independently executed sub-plan pipeline.
type SubPlanResult struct {
	SubPlanID   string          `json:"sub_plan_id"` // e.g. "sub_1"
	Description string          `json:"description"` // what this sub-plan analysed
	Question    string          `json:"question"`    // rewritten question
	Report      *ResearchReport `json:"report"`      // synthesised report for this sub-plan
	// NextSubPlans carries follow-up sub-plans identified during this sub-plan's
	// execution (e.g. "BTC on-chain analysis surfaced a correlation with ETH miners").
	// Populated by the synthesiser; consumed by MetaExecuteStep for adaptive
	// re-planning without an extra LLM call.
	NextSubPlans []NextSubPlanSpec `json:"next_sub_plans,omitempty"`
}

// NextSubPlanSpec is a lightweight follow-up sub-plan declaration embedded
// inside a SubPlanResult or ResearchReport. It carries just enough information
// for MetaExecuteStep to construct a full SubPlanSpec and re-sort waves.
type NextSubPlanSpec struct {
	ID          string   `json:"id"`
	Description string   `json:"description"`
	Question    string   `json:"question"`
	DependsOn   []string `json:"depends_on"` // may reference any existing sub-plan ID
}

// ────────────────────────────────────────────────
// ReAct + Plan-and-Solve additions
// ────────────────────────────────────────────────

// TaskType categorises the kind of work a sub-task requires.
type TaskType string

const (
	TaskTypeResearch  TaskType = "research"  // news / web search
	TaskTypeData      TaskType = "data"      // price + technical indicators
	TaskTypeSentiment TaskType = "sentiment" // social media sentiment
	TaskTypeRAG       TaskType = "rag"       // vector-DB knowledge retrieval
	TaskTypeReason    TaskType = "reason"    // pure LLM reasoning, no tool
	TaskTypeReport    TaskType = "report"    // final synthesis
)

// SubTask is one unit of work inside an ExecutionPlan.
type SubTask struct {
	ID          string   `json:"id"` // e.g. "t1"
	Type        TaskType `json:"type"`
	Description string   `json:"description"` // what to find / do
	Tools       []string `json:"tools"`       // tool names this task may call
	DependsOn   []string `json:"depends_on"`  // IDs of prerequisite sub-tasks
	Required    bool     `json:"required"`    // if true, failure aborts the wave
	Timeout     int      `json:"timeout_sec"` // per-task timeout in seconds (0 = default 120s)
}

// ExecutionPlan is produced by the Plan-and-Solve planner.
// It replaces the old AnalysisPlan when running in ReAct mode.
type ExecutionPlan struct {
	Symbol      string    `json:"symbol"` // primary symbol
	DisplayName string    `json:"display_name"`
	Focus       string    `json:"focus"`
	Tasks       []SubTask `json:"tasks"`

	// ── Multi-asset support (P1 enhancement) ──────────────────────────
	// For comparison queries like "对比 BTC 和 ETH", the planner populates
	// Symbols with all assets. Each symbol gets its own SubTask group.
	// If Symbols is empty, single-asset mode (Symbol) is used.
	Symbols []AssetRef `json:"symbols,omitempty"`
}

// AssetRef identifies one asset in a multi-asset plan.
type AssetRef struct {
	Symbol      string `json:"symbol"`       // CoinGecko ID, e.g. "bitcoin"
	DisplayName string `json:"display_name"` // human name, e.g. "BTC"
}

// Observation holds the result of one tool call inside a ReAct step.
type Observation struct {
	TaskID    string    `json:"task_id"`
	ToolName  string    `json:"tool_name"`
	Input     string    `json:"input"`
	Output    string    `json:"output"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ThoughtActionObservation is one full ReAct cycle.
type ThoughtActionObservation struct {
	Thought     string      `json:"thought"`
	Action      string      `json:"action"` // tool name or "finish"
	ActionInput string      `json:"action_input"`
	Observation Observation `json:"observation"`
}

// ReflectionRecord is produced by the Reflection step.
// It captures the LLM's self-evaluation and revised strategy.
type ReflectionRecord struct {
	AfterCycle  int    `json:"after_cycle"`  // which TAO cycle triggered this
	Assessment  string `json:"assessment"`   // quality score: "good"|"partial"|"poor"
	Critique    string `json:"critique"`     // what's missing / wrong
	Strategy    string `json:"strategy"`     // revised plan going forward
	ShouldAbort bool   `json:"should_abort"` // true → stop looping, use best-effort result
}

// AgentScratchpad accumulates TAO cycles for a sub-task.
type AgentScratchpad struct {
	TaskID      string                     `json:"task_id"`
	Cycles      []ThoughtActionObservation `json:"cycles"`
	Reflections []ReflectionRecord         `json:"reflections,omitempty"`
	Result      string                     `json:"result"` // final answer for this task
	Done        bool                       `json:"done"`
	// NextTasks carries any follow-up sub-tasks that the ReAct agent
	// identified during execution (e.g. "price anomaly found → fetch on-chain data").
	// Populated by the agent's finish step; consumed by ReActExecuteStep
	// for adaptive re-planning without an extra LLM call.
	NextTasks []SubTask `json:"next_tasks,omitempty"`
}
