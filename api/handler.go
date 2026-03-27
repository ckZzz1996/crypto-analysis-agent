package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"crypto-analysis-agent/agent"
	"crypto-analysis-agent/memory"
	"crypto-analysis-agent/model"
	"crypto-analysis-agent/observability"
	"crypto-analysis-agent/prompt"
	"crypto-analysis-agent/tools"
	"crypto-analysis-agent/workflow"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Handler holds API dependencies
type Handler struct {
	orchestrator *agent.Orchestrator
	mem          *memory.Manager
	resilient    *tools.ResilientDispatcher // optional: for /tools/status
	prompts      *prompt.Registry           // optional: for /prompts endpoints
}

// NewHandler creates a new API handler
func NewHandler(orchestrator *agent.Orchestrator, mem *memory.Manager) *Handler {
	return &Handler{orchestrator: orchestrator, mem: mem}
}

// WithResilientDispatcher attaches the resilient dispatcher for circuit status endpoint.
func (h *Handler) WithResilientDispatcher(d *tools.ResilientDispatcher) *Handler {
	h.resilient = d
	return h
}

// WithPromptRegistry attaches the prompt registry for hot-reload and listing endpoints.
func (h *Handler) WithPromptRegistry(reg *prompt.Registry) *Handler {
	h.prompts = reg
	return h
}

// RegisterRoutes registers all API routes on the given router
func (h *Handler) RegisterRoutes(r *gin.Engine) {
	// Prometheus metrics — exposed at /metrics (standard scrape path for Prometheus)
	r.GET("/metrics", gin.WrapH(promhttp.Handler()))

	v1 := r.Group("/api/v1")
	{
		v1.POST("/analyze", h.Analyze)
		v1.POST("/analyze/stream", h.AnalyzeStream)
		v1.GET("/health", h.Health)

		// Workflow introspection
		v1.GET("/workflow/describe", h.WorkflowDescribe)

		// Tool resilience status
		v1.GET("/tools/status", h.ToolStatus)

		// Distributed traces (ring buffer)
		v1.GET("/traces", h.Traces)

		// Memory endpoints
		v1.GET("/sessions/:session_id/history", h.GetSessionHistory)
		v1.DELETE("/sessions/:session_id", h.ClearSession)
		v1.GET("/symbols/:symbol/insight", h.GetSymbolInsight)
		v1.GET("/symbols/:symbol/history", h.GetSymbolHistory)
		v1.GET("/sessions", h.GetRecentSessions)

		// Prompt registry endpoints
		v1.GET("/prompts", h.ListPrompts)
		v1.POST("/prompts/reload", h.ReloadPrompts)
	}
}

// Analyze handles POST /api/v1/analyze
// @Summary      Analyze a cryptocurrency
// @Description  Run the full multi-agent research pipeline for a given question
// @Tags         analysis
// @Accept       json
// @Produce      json
// @Param        request body model.AnalysisRequest true "Analysis request"
// @Success      200  {object}  model.AnalysisResponse
// @Failure      400  {object}  ErrorResponse
// @Failure      500  {object}  ErrorResponse
// @Router       /api/v1/analyze [post]
func (h *Handler) Analyze(c *gin.Context) {
	observability.M.ActiveRequests.Inc()
	reqStart := time.Now()
	defer func() {
		observability.M.ActiveRequests.Dec()
		observability.M.RequestDuration.Observe(time.Since(reqStart).Seconds())
	}()

	var req model.AnalysisRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		observability.M.RequestsTotal.WithLabelValues("bad_request").Inc()
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Code:    "INVALID_REQUEST",
			Message: fmt.Sprintf("Invalid request body: %v", err),
		})
		return
	}

	// Auto-generate session_id if not provided
	sessionID := req.SessionID
	if sessionID == "" {
		sessionID = fmt.Sprintf("sess_%d", time.Now().UnixNano())
	}

	requestID := generateRequestID()
	ctx := c.Request.Context()

	// Check analysis cache (Redis) before running full pipeline
	cached := false
	var report *model.ResearchReport
	if h.mem != nil {
		if r := h.mem.GetCachedAnalysis(ctx, req.Symbol, req.Question); r != nil {
			report = r
			cached = true
		}
	}

	if report == nil {
		if h.orchestrator == nil {
			c.JSON(http.StatusServiceUnavailable, ErrorResponse{
				Code:    "SERVICE_UNAVAILABLE",
				Message: "Orchestrator not initialized",
			})
			return
		}

		// Attach TokenUsage accumulator — LLM client populates it on each call.
		ctx, usage := model.ContextWithTokenUsage(ctx)

		var trace []*workflow.StepResult
		var err error
		report, trace, err = h.orchestrator.Run(ctx, requestID, sessionID, req.Question)
		if err != nil {
			observability.M.RequestsTotal.WithLabelValues("error").Inc()
			c.JSON(http.StatusInternalServerError, ErrorResponse{
				Code:    "ANALYSIS_FAILED",
				Message: fmt.Sprintf("Analysis failed: %v", err),
			})
			return
		}
		observability.M.RequestsTotal.WithLabelValues("ok").Inc()
		c.JSON(http.StatusOK, model.AnalysisResponse{
			RequestID:     requestID,
			SessionID:     sessionID,
			Symbol:        report.Symbol,
			Question:      req.Question,
			Report:        report,
			Cached:        false,
			WorkflowTrace: trace,
			TokenUsage:    usage,
			CreatedAt:     time.Now(),
		})
		return
	}

	c.JSON(http.StatusOK, model.AnalysisResponse{
		RequestID: requestID,
		SessionID: sessionID,
		Symbol:    report.Symbol,
		Question:  req.Question,
		Report:    report,
		Cached:    cached,
		CreatedAt: time.Now(),
	})
}

// AnalyzeStream handles POST /api/v1/analyze/stream — real-time SSE streaming.
//
// SSE event types emitted:
//
//	event: start         → {"request_id","session_id"}
//	event: step          → StepResult JSON (fires after each workflow node)
//	event: report_chunk  → {"chunk":"..."} (fires per LLM output token during synthesis)
//	event: report        → full AnalysisResponse JSON (fires once when done)
//	event: done          → {} (signals stream end)
//	event: error         → {"code","message"}
func (h *Handler) AnalyzeStream(c *gin.Context) {
	var req model.AnalysisRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Code:    "INVALID_REQUEST",
			Message: fmt.Sprintf("Invalid request body: %v", err),
		})
		return
	}

	sessionID := req.SessionID
	if sessionID == "" {
		sessionID = fmt.Sprintf("sess_%d", time.Now().UnixNano())
	}
	requestID := generateRequestID()

	// ── SSE headers ──────────────────────────────────────────────────
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.Flush()

	sendSSE := func(event, data string) {
		fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, data)
		c.Writer.Flush()
	}

	sendSSE("start", fmt.Sprintf(`{"request_id":%q,"session_id":%q}`, requestID, sessionID))

	if h.orchestrator == nil {
		sendSSE("error", `{"code":"SERVICE_UNAVAILABLE","message":"Orchestrator not initialized"}`)
		return
	}

	// Attach TokenUsage accumulator to ctx.
	ctx, usage := model.ContextWithTokenUsage(c.Request.Context())

	// ── Step callback: fires after each workflow node ─────────────────
	stepCB := func(step *workflow.StepResult) {
		stepJSON, _ := json.Marshal(step)
		sendSSE("step", string(stepJSON))
	}

	// ── Token callback: fires per LLM chunk during synthesis ──────────
	// Each chunk is sent as: event: report_chunk\ndata: {"chunk":"..."}\n\n
	// Clients can assemble chunks in order to show a typewriter effect.
	tokenCB := func(chunk string) {
		// JSON-encode the chunk so special chars are safe in the SSE data field.
		chunkJSON, _ := json.Marshal(map[string]string{"chunk": chunk})
		sendSSE("report_chunk", string(chunkJSON))
	}

	report, trace, err := h.orchestrator.RunWithStream(ctx, requestID, sessionID, req.Question, stepCB, tokenCB)
	if err != nil {
		errMsg, _ := json.Marshal(map[string]string{"code": "ANALYSIS_FAILED", "message": err.Error()})
		sendSSE("error", string(errMsg))
		return
	}

	// ── Final report event (full structured payload) ──────────────────
	reportJSON, _ := json.Marshal(model.AnalysisResponse{
		RequestID:     requestID,
		SessionID:     sessionID,
		Symbol:        report.Symbol,
		Question:      req.Question,
		Report:        report,
		Cached:        false,
		WorkflowTrace: trace,
		TokenUsage:    usage,
		CreatedAt:     time.Now(),
	})
	sendSSE("report", string(reportJSON))
	sendSSE("done", fmt.Sprintf(`{"total_tokens":%d,"cost_usd":"$%.4f"}`,
		usage.TotalTokens, usage.EstimatedCostUSD))
}

// GetSessionHistory returns the Redis conversation history for a session
func (h *Handler) GetSessionHistory(c *gin.Context) {
	sessionID := c.Param("session_id")
	if h.mem == nil || h.mem.Short == nil {
		c.JSON(http.StatusServiceUnavailable, ErrorResponse{Code: "MEMORY_UNAVAILABLE", Message: "Short-term memory (Redis) not available"})
		return
	}
	msgs, err := h.mem.Short.GetHistory(c.Request.Context(), sessionID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Code: "FETCH_ERROR", Message: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"session_id": sessionID, "messages": msgs, "count": len(msgs)})
}

// ClearSession deletes the Redis conversation history for a session
func (h *Handler) ClearSession(c *gin.Context) {
	sessionID := c.Param("session_id")
	if h.mem == nil || h.mem.Short == nil {
		c.JSON(http.StatusServiceUnavailable, ErrorResponse{Code: "MEMORY_UNAVAILABLE", Message: "Short-term memory (Redis) not available"})
		return
	}
	if err := h.mem.Short.ClearSession(c.Request.Context(), sessionID); err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Code: "CLEAR_ERROR", Message: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"session_id": sessionID, "cleared": true})
}

// GetSymbolInsight returns MySQL long-term insight for a symbol
func (h *Handler) GetSymbolInsight(c *gin.Context) {
	symbol := c.Param("symbol")
	if h.mem == nil || h.mem.Long == nil {
		c.JSON(http.StatusServiceUnavailable, ErrorResponse{Code: "MEMORY_UNAVAILABLE", Message: "Long-term memory (MySQL) not available"})
		return
	}
	insight, err := h.mem.Long.GetSymbolInsight(c.Request.Context(), symbol)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Code: "FETCH_ERROR", Message: err.Error()})
		return
	}
	if insight == nil {
		c.JSON(http.StatusNotFound, ErrorResponse{Code: "NOT_FOUND", Message: fmt.Sprintf("No insight found for symbol: %s", symbol)})
		return
	}
	c.JSON(http.StatusOK, insight)
}

// GetSymbolHistory returns past analysis records for a symbol from MySQL
func (h *Handler) GetSymbolHistory(c *gin.Context) {
	symbol := c.Param("symbol")
	if h.mem == nil || h.mem.Long == nil {
		c.JSON(http.StatusServiceUnavailable, ErrorResponse{Code: "MEMORY_UNAVAILABLE", Message: "Long-term memory (MySQL) not available"})
		return
	}
	records, err := h.mem.Long.GetAnalysisHistory(c.Request.Context(), symbol, 20)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Code: "FETCH_ERROR", Message: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"symbol": symbol, "records": records, "count": len(records)})
}

// GetRecentSessions returns recently active sessions from MySQL
func (h *Handler) GetRecentSessions(c *gin.Context) {
	if h.mem == nil || h.mem.Long == nil {
		c.JSON(http.StatusServiceUnavailable, ErrorResponse{Code: "MEMORY_UNAVAILABLE", Message: "Long-term memory (MySQL) not available"})
		return
	}
	sessions, err := h.mem.Long.GetRecentSessions(c.Request.Context(), 20)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Code: "FETCH_ERROR", Message: err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"sessions": sessions, "count": len(sessions)})
}

// Health handles GET /api/v1/health — returns service + dependency status
func (h *Handler) Health(c *gin.Context) {
	deps := gin.H{
		"redis": depStatus(h.mem != nil && h.mem.Short != nil),
		"mysql": depStatus(h.mem != nil && h.mem.Long != nil),
	}

	// Determine overall status
	status := "ok"
	code := http.StatusOK
	for _, v := range deps {
		if v == "unavailable" {
			status = "degraded"
			break
		}
	}

	c.JSON(code, gin.H{
		"status":       status,
		"service":      "crypto-analysis-agent",
		"timestamp":    time.Now().Format(time.RFC3339),
		"dependencies": deps,
	})
}

func depStatus(ok bool) string {
	if ok {
		return "ok"
	}
	return "unavailable"
}

// WorkflowDescribe handles GET /api/v1/workflow/describe
func (h *Handler) WorkflowDescribe(c *gin.Context) {
	pipeline := []gin.H{}
	if h.orchestrator != nil {
		for _, node := range h.orchestrator.DescribeWorkflow() {
			pipeline = append(pipeline, gin.H{
				"name":        node["name"],
				"type":        node["type"],
				"description": node["description"],
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"architecture": "MetaPlan → (SubPlan DAG | Plan) → ReAct waves → Synthesise → Reflect loop",
		"pipeline":     pipeline,
		"conditional_routing": gin.H{
			"meta_plan_complex": "MetaPlanner 判断复杂 → meta_execute 并发运行 N 个 SubPlan 各自独立 pipeline",
			"meta_plan_simple":  "MetaPlanner 判断简单 / 未配置 → 直接走 plan → react",
			"simple_plan":       "纯 reason/report 任务 → 跳过 memory/RAG/ReAct，直接 synthesise",
			"reflection_retry":  "score < 0.75 → supplement_execute → synthesise → reflect（最多 2 轮，受全局 LLM budget 限制）",
		},
		"react_loop": gin.H{
			"max_cycles":   8,
			"tool_calling": "langchaingo native function-calling (llms.WithTools)",
			"reflection":   "每 3 轮 + 连续 2 次工具错误时触发自评；assessment=good 时 early-stop",
			"early_stop":   "所有 task.Tools 均有成功 observation 后立即结束，不等 max_cycles",
		},
		"meta_plan": gin.H{
			"dag":         "SubPlan 间 DependsOn 编排 DAG，独立 SubPlan 并发，依赖 SubPlan 串行",
			"cache":       "SubPlan 结果按 question hash 缓存，相同子问题不重复执行",
			"prior_ctx":   "下游 SubPlan 收到上游 SubPlanResults 作为 prior context 注入 Planner + Synthesiser",
			"fail_report": "SubPlan 失败记录到 FailedSubPlanIDs，Reflect 评分时扣分",
		},
		"token_budget": gin.H{
			"default_max_llm_calls": 60,
			"enforcement":           "ReflectStep 检查 LLMCallCount >= MaxLLMCalls 时直接 accept，不再重试",
		},
	})
}

// Traces handles GET /api/v1/traces?n=50 — returns recent spans from ring buffer
func (h *Handler) Traces(c *gin.Context) {
	n := 50
	if ns := c.Query("n"); ns != "" {
		if v, err := fmt.Sscanf(ns, "%d", &n); v == 0 || err != nil {
			n = 50
		}
	}
	spans := observability.RecentSpans(n)
	c.JSON(http.StatusOK, gin.H{
		"count": len(spans),
		"spans": spans,
	})
}

// ToolStatus handles GET /api/v1/tools/status — returns circuit breaker state for each tool
func (h *Handler) ToolStatus(c *gin.Context) {
	if h.resilient == nil {
		c.JSON(http.StatusOK, gin.H{"message": "resilience layer not configured"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"timestamp": time.Now().Format(time.RFC3339),
		"circuits":  h.resilient.CircuitStatus(),
	})
}

// ListPrompts handles GET /api/v1/prompts — returns all registered prompts with metadata.
func (h *Handler) ListPrompts(c *gin.Context) {
	if h.prompts == nil {
		c.JSON(http.StatusOK, gin.H{"message": "prompt registry not configured", "prompts": []interface{}{}})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"prompts": h.prompts.List(),
		"count":   len(h.prompts.List()),
	})
}

// ReloadPrompts handles POST /api/v1/prompts/reload — hot-reloads all YAML prompt files.
// Useful in production to update prompts without restarting the service.
func (h *Handler) ReloadPrompts(c *gin.Context) {
	if h.prompts == nil {
		c.JSON(http.StatusServiceUnavailable, ErrorResponse{
			Code: "REGISTRY_UNAVAILABLE", Message: "prompt registry not configured",
		})
		return
	}
	if err := h.prompts.Reload(); err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Code: "RELOAD_FAILED", Message: err.Error(),
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"reloaded": true,
		"prompts":  h.prompts.List(),
		"count":    len(h.prompts.List()),
	})
}

// ErrorResponse is the standard error response format
type ErrorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func generateRequestID() string {
	return fmt.Sprintf("req_%d", time.Now().UnixNano())
}
