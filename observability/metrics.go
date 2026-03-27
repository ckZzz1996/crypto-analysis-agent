// Package observability — Prometheus metrics for the crypto-analysis-agent.
//
// Metrics exposed on GET /metrics (promhttp.Handler):
//
//	crypto_agent_requests_total{status}          — total analyze requests
//	crypto_agent_request_duration_seconds        — histogram of end-to-end latency
//	crypto_agent_workflow_node_duration_seconds  — per-node latency histogram
//	crypto_agent_workflow_node_errors_total      — per-node error counter
//	crypto_agent_workflow_node_skips_total       — per-node skip counter
//	crypto_agent_tool_calls_total{tool,status}   — tool call counter
//	crypto_agent_tool_duration_seconds{tool}     — tool call latency histogram
//	crypto_agent_circuit_state{tool}             — gauge: 0=closed 1=half-open 2=open
//	crypto_agent_llm_calls_total{purpose,model}  — LLM call counter
//	crypto_agent_llm_tokens_total{purpose,model,dir} — token counter (prompt/completion)
//	crypto_agent_reflect_retries_total           — reflection loop retry counter
//	crypto_agent_subplan_total{status}           — meta-plan sub-plan outcomes
//	crypto_agent_active_requests                 — gauge of in-flight requests
package observability

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Metrics holds all registered Prometheus collectors.
// Accessed via the package-level M variable.
type Metrics struct {
	// HTTP layer
	RequestsTotal   *prometheus.CounterVec
	RequestDuration prometheus.Histogram
	ActiveRequests  prometheus.Gauge

	// Workflow nodes
	NodeDuration *prometheus.HistogramVec
	NodeErrors   *prometheus.CounterVec
	NodeSkips    *prometheus.CounterVec

	// Tool calls
	ToolCallsTotal   *prometheus.CounterVec
	ToolCallDuration *prometheus.HistogramVec
	CircuitState     *prometheus.GaugeVec // 0=closed 1=half-open 2=open
	RateLimitHits    *prometheus.CounterVec

	// LLM
	LLMCallsTotal  *prometheus.CounterVec
	LLMTokensTotal *prometheus.CounterVec
	LLMCostUSD     *prometheus.CounterVec // estimated USD cost per purpose+model

	// Agent quality
	ReflectRetries *prometheus.CounterVec
	ReflectScore   prometheus.Histogram
	SubPlanTotal   *prometheus.CounterVec
}

// M is the global metrics registry.
var M = newMetrics()

func newMetrics() *Metrics {
	return &Metrics{
		// ── HTTP ──────────────────────────────────────────────────────────
		RequestsTotal: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "crypto_agent_requests_total",
			Help: "Total number of /analyze requests.",
		}, []string{"status"}),

		RequestDuration: promauto.NewHistogram(prometheus.HistogramOpts{
			Name:    "crypto_agent_request_duration_seconds",
			Help:    "End-to-end latency of /analyze requests.",
			Buckets: []float64{1, 5, 10, 30, 60, 120, 300},
		}),

		ActiveRequests: promauto.NewGauge(prometheus.GaugeOpts{
			Name: "crypto_agent_active_requests",
			Help: "Number of in-flight analyze requests.",
		}),

		// ── Workflow ──────────────────────────────────────────────────────
		NodeDuration: promauto.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "crypto_agent_workflow_node_duration_seconds",
			Help:    "Latency of each workflow node.",
			Buckets: []float64{0.1, 0.5, 1, 5, 15, 30, 60, 120},
		}, []string{"node"}),

		NodeErrors: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "crypto_agent_workflow_node_errors_total",
			Help: "Number of workflow node failures.",
		}, []string{"node", "optional"}),

		NodeSkips: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "crypto_agent_workflow_node_skips_total",
			Help: "Number of times a workflow node was skipped.",
		}, []string{"node"}),

		// ── Tools ─────────────────────────────────────────────────────────
		ToolCallsTotal: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "crypto_agent_tool_calls_total",
			Help: "Total tool calls dispatched.",
		}, []string{"tool", "status"}), // status: ok | error | fallback | circuit_open

		ToolCallDuration: promauto.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "crypto_agent_tool_duration_seconds",
			Help:    "Tool call latency.",
			Buckets: []float64{0.05, 0.1, 0.5, 1, 3, 10, 30},
		}, []string{"tool"}),

		CircuitState: promauto.NewGaugeVec(prometheus.GaugeOpts{
			Name: "crypto_agent_circuit_state",
			Help: "Circuit breaker state per tool (0=closed, 1=half-open, 2=open).",
		}, []string{"tool"}),

		RateLimitHits: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "crypto_agent_rate_limit_hits_total",
			Help: "Number of times a tool call was rate-limited.",
		}, []string{"tool"}),

		// ── LLM ──────────────────────────────────────────────────────────
		LLMCallsTotal: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "crypto_agent_llm_calls_total",
			Help: "Total LLM API calls.",
		}, []string{"purpose", "model"}),

		LLMTokensTotal: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "crypto_agent_llm_tokens_total",
			Help: "Total LLM tokens consumed.",
		}, []string{"purpose", "model", "direction"}), // direction: prompt | completion

		LLMCostUSD: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "crypto_agent_llm_cost_usd_total",
			Help: "Estimated LLM cost in USD (based on token count and model pricing).",
		}, []string{"purpose", "model"}),

		// ── Quality ───────────────────────────────────────────────────────
		ReflectRetries: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "crypto_agent_reflect_retries_total",
			Help: "Number of reflection-triggered retry loops.",
		}, []string{"reason"}), // reason: low_score | failed_subplan | budget

		ReflectScore: promauto.NewHistogram(prometheus.HistogramOpts{
			Name:    "crypto_agent_reflect_score",
			Help:    "Distribution of report quality scores from the reflector (0-1).",
			Buckets: []float64{0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.75, 0.8, 0.9, 1.0},
		}),

		SubPlanTotal: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "crypto_agent_subplan_total",
			Help: "Meta-planner sub-plan outcomes.",
		}, []string{"status"}), // status: success | failed | skipped
	}
}
