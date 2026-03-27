package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"regexp"
	"strconv"
	"strings"

	"crypto-analysis-agent/mcp"
	"crypto-analysis-agent/model"
	"crypto-analysis-agent/observability"
)

// ──────────────────────────────────────────────────────────────────────────────
// ReflectStep  (Node between synthesise and memory_save)
//
// Responsibilities:
//  1. Ask the LLM to self-evaluate the generated report.
//  2. Populate state.WF.ReportQuality with the score + gaps.
//  3. If quality is below threshold AND we haven't looped too many times,
//     build a SupplementPlan with targeted tasks so the GraphEngine can
//     route back to react_execute for a second pass.
//
// Routing outcome is encoded in state.WF.ReportQuality.ShouldRetry.
// The conditional edge in GraphEngine reads this flag.
// ──────────────────────────────────────────────────────────────────────────────

const (
	reflectQualityThreshold = 0.75 // below this → retry
	maxReflectLoops         = 2    // prevent infinite loops
	defaultMaxLLMCalls      = 60   // global budget per request (0 = unlimited)
)

// Reflector is the interface the ReflectStep needs.
// The ReportAgent already has an LLM client; we accept a simple func to avoid
// creating a new dependency cycle.
type Reflector interface {
	Reflect(ctx context.Context, wf *model.WorkflowContext) (*model.ReportQuality, error)
}

// ReflectStep wraps a Reflector and decides whether to loop.
type ReflectStep struct {
	reflector Reflector
}

func NewReflectStep(r Reflector) *ReflectStep { return &ReflectStep{reflector: r} }
func (s *ReflectStep) Name() string           { return "reflect" }

func (s *ReflectStep) Run(ctx context.Context, state *State) error {
	wf := state.WF

	// Guard: no report yet (synthesise was skipped / failed)
	if wf.Report == nil {
		log.Printf("[reflect] no report available, skipping")
		return nil
	}

	// Guard: already reflected enough times
	if wf.ReflectCount >= maxReflectLoops {
		log.Printf("[reflect] max loops (%d) reached, accepting report as-is", maxReflectLoops)
		wf.ReportQuality = &model.ReportQuality{
			Score:       1.0,
			Assessment:  "accepted",
			ShouldRetry: false,
		}
		return nil
	}

	// Guard: global LLM budget exhausted
	if wf.MaxLLMCalls > 0 && wf.LLMCallCount >= wf.MaxLLMCalls {
		log.Printf("[reflect] LLM budget exhausted (%d/%d calls), accepting report as-is",
			wf.LLMCallCount, wf.MaxLLMCalls)
		wf.ReportQuality = &model.ReportQuality{
			Score:       0.8,
			Assessment:  "budget-limited",
			ShouldRetry: false,
		}
		return nil
	}

	// No reflector configured — accept report as-is
	if s.reflector == nil {
		log.Printf("[reflect] no reflector configured, accepting report as-is")
		wf.ReportQuality = &model.ReportQuality{Score: 1.0, Assessment: "accepted", ShouldRetry: false}
		return nil
	}

	// ── Fact Verification (programmatic) ──────────────────────────────
	// Cross-check numerical claims in the report against raw tool data.
	// This catches hallucinated numbers before the LLM even evaluates quality.
	factIssues := factCheck(wf)
	if len(factIssues) > 0 {
		log.Printf("[reflect] fact-check found %d issue(s):", len(factIssues))
		for _, issue := range factIssues {
			log.Printf("[reflect]   ⚠ %s", issue)
		}
	}

	quality, err := s.reflector.Reflect(ctx, wf)
	if err != nil {
		log.Printf("[reflect] reflector error: %v — accepting report", err)
		wf.ReportQuality = &model.ReportQuality{Score: 1.0, Assessment: "accepted"}
		return nil
	}

	wf.ReportQuality = quality
	wf.ReflectCount++
	wf.LLMCallCount++

	// ── Prometheus: record score ──────────────────────────────────────
	observability.M.ReflectScore.Observe(quality.Score)

	// ── Apply fact-check penalty ─────────────────────────────────────
	if len(factIssues) > 0 {
		penalty := float64(len(factIssues)) * 0.1 // -0.1 per factual error
		quality.Score = math.Max(0, quality.Score-penalty)
		quality.Missing = append(quality.Missing, factIssues...)
		if quality.Score < reflectQualityThreshold {
			quality.ShouldRetry = true
			quality.Assessment = "partial"
		}
		quality.Critique += fmt.Sprintf(" [fact-check: %d numerical discrepancies found]", len(factIssues))
		log.Printf("[reflect] fact-check penalty applied: -%.1f → score=%.2f", penalty, quality.Score)
	}

	// ── Apply sub-plan failure penalty ───────────────────────────────
	// Each failed sub-plan means the report is missing a whole analysis branch.
	if len(wf.FailedSubPlanIDs) > 0 {
		penalty := float64(len(wf.FailedSubPlanIDs)) * 0.15 // -0.15 per failed sub-plan
		quality.Score = math.Max(0, quality.Score-penalty)
		for _, id := range wf.FailedSubPlanIDs {
			quality.Missing = append(quality.Missing, fmt.Sprintf("sub-plan %s failed", id))
		}
		if quality.Score < reflectQualityThreshold {
			quality.ShouldRetry = true
			quality.Assessment = "partial"
		}
		quality.Critique += fmt.Sprintf(" [meta-execute: %d sub-plan(s) failed: %v]",
			len(wf.FailedSubPlanIDs), wf.FailedSubPlanIDs)
		log.Printf("[reflect] sub-plan failure penalty applied: -%d×0.15 → score=%.2f",
			len(wf.FailedSubPlanIDs), quality.Score)
	}

	log.Printf("[reflect] score=%.2f assessment=%s missing=%v retry=%v",
		quality.Score, quality.Assessment, quality.Missing, quality.ShouldRetry)

	// Build supplement plan when retry is warranted
	if quality.ShouldRetry && (len(quality.Missing) > 0 || hasDimensionGaps(quality)) {
		wf.SupplementPlan = buildSupplementPlan(quality, wf)
		log.Printf("[reflect] supplement plan: %d additional tasks", len(wf.SupplementPlan.Tasks))
		reason := "low_score"
		if len(wf.FailedSubPlanIDs) > 0 {
			reason = "failed_subplan"
		}
		observability.M.ReflectRetries.WithLabelValues(reason).Inc()
	}

	// Store counter-evidence for use in Synthesise retry
	if len(quality.CounterEvidence) > 0 {
		wf.CounterEvidence = append(wf.CounterEvidence, quality.CounterEvidence...)
		log.Printf("[reflect] counter-evidence collected: %v", quality.CounterEvidence)
	}

	return nil
}

// hasDimensionGaps returns true if any scored dimension is below threshold.
func hasDimensionGaps(q *model.ReportQuality) bool {
	return q.DataCompleteness > 0 && q.DataCompleteness < 0.7 ||
		q.ReasoningDepth > 0 && q.ReasoningDepth < 0.7 ||
		q.Balance > 0 && q.Balance < 0.7
}

// buildSupplementPlan generates targeted tasks based on dimension scores and missing labels.
// Priority: dimension-based routing first, then keyword fallback for missing labels.
func buildSupplementPlan(q *model.ReportQuality, wf *model.WorkflowContext) *model.SupplementPlan {
	var tasks []model.SubTask
	seq := 0
	if wf.ExecPlan != nil {
		seq = len(wf.ExecPlan.Tasks)
	}
	symbol := ""
	if wf.Plan != nil {
		symbol = wf.Plan.Symbol
	}

	// ── Dimension-based routing ──────────────────────────────
	if q.DataCompleteness > 0 && q.DataCompleteness < 0.7 {
		tasks = append(tasks, model.SubTask{
			ID:          fmt.Sprintf("sup_%d", seq+len(tasks)+1),
			Type:        model.TaskTypeData,
			Description: fmt.Sprintf("Supplement: fetch additional data for %s (data_completeness=%.2f)", symbol, q.DataCompleteness),
			Tools:       []string{"get_crypto_price", "get_technical_analysis"},
			Required:    false,
		})
	}
	if q.ReasoningDepth > 0 && q.ReasoningDepth < 0.7 {
		tasks = append(tasks, model.SubTask{
			ID:          fmt.Sprintf("sup_%d", seq+len(tasks)+1),
			Type:        model.TaskTypeReason,
			Description: fmt.Sprintf("Supplement: deeper analysis of %s price drivers and trends (reasoning_depth=%.2f)", symbol, q.ReasoningDepth),
			Tools:       []string{},
			Required:    false,
		})
	}
	if q.Balance > 0 && q.Balance < 0.7 {
		tasks = append(tasks, model.SubTask{
			ID:          fmt.Sprintf("sup_%d", seq+len(tasks)+1),
			Type:        model.TaskTypeResearch,
			Description: fmt.Sprintf("Supplement: search for counter-arguments and bearish signals for %s (balance=%.2f)", symbol, q.Balance),
			Tools:       []string{"search_crypto_news"},
			Required:    false,
		})
	}

	// ── Missing-label fallback (covers labels not caught by dimensions) ──
	for _, gap := range q.Missing {
		gap = strings.ToLower(gap)
		id := fmt.Sprintf("sup_%d", seq+len(tasks)+1)

		switch {
		case strings.Contains(gap, "news") || strings.Contains(gap, "新闻"):
			tasks = append(tasks, model.SubTask{
				ID: id, Type: model.TaskTypeResearch,
				Description: fmt.Sprintf("Supplement: search more news about %s — gap: %s", symbol, gap),
				Tools:       []string{"search_crypto_news"}, Required: false,
			})
		case strings.Contains(gap, "technical") || strings.Contains(gap, "技术") || strings.Contains(gap, "indicator"):
			tasks = append(tasks, model.SubTask{
				ID: id, Type: model.TaskTypeData,
				Description: fmt.Sprintf("Supplement: fetch technical analysis for %s — gap: %s", symbol, gap),
				Tools:       []string{"get_technical_analysis"}, Required: false,
			})
		case strings.Contains(gap, "sentiment") || strings.Contains(gap, "情绪"):
			tasks = append(tasks, model.SubTask{
				ID: id, Type: model.TaskTypeSentiment,
				Description: fmt.Sprintf("Supplement: deeper sentiment for %s — gap: %s", symbol, gap),
				Tools:       []string{"search_social_media"}, Required: false,
			})
		case strings.Contains(gap, "on-chain") || strings.Contains(gap, "链上"):
			tasks = append(tasks, model.SubTask{
				ID: id, Type: model.TaskTypeData,
				Description: fmt.Sprintf("Supplement: on-chain data for %s — gap: %s", symbol, gap),
				Tools:       []string{"get_onchain_data"}, Required: false,
			})
		case strings.Contains(gap, "counter") || strings.Contains(gap, "反面") || strings.Contains(gap, "bearish"):
			tasks = append(tasks, model.SubTask{
				ID: id, Type: model.TaskTypeReason,
				Description: fmt.Sprintf("Supplement: counter-arguments for %s — gap: %s", symbol, gap),
				Tools:       []string{}, Required: false,
			})
		default:
			tasks = append(tasks, model.SubTask{
				ID: id, Type: model.TaskTypeResearch,
				Description: fmt.Sprintf("Supplement: investigate %s — gap: %s", symbol, gap),
				Tools:       []string{"search_crypto_news"}, Required: false,
			})
		}
	}

	return &model.SupplementPlan{Tasks: tasks}
}

// ──────────────────────────────────────────────────────────────────────────────
// LLMReflector — uses an LLM to score the report
// ──────────────────────────────────────────────────────────────────────────────

// LLMCaller is the minimal interface we need from the LLM client.
// Chat() on the llm.Client always uses the heavy model, which is what we want
// for reflection (quality evaluation needs strong reasoning).
type LLMCaller interface {
	Chat(ctx context.Context, system, user string) (string, error)
}

// LLMReflector implements Reflector using an LLM.
type LLMReflector struct {
	llm     LLMCaller
	skills  mcp.SkillProvider // optional: inject devils_advocate skill
	prompts PromptRegistry    // optional: versioned prompt overrides
}

// PromptRegistry is the minimal interface LLMReflector needs from prompt.Registry.
type PromptRegistry interface {
	GetWithFallback(id string, vars map[string]string, fallback string) string
}

func NewLLMReflector(llm LLMCaller, reg PromptRegistry) *LLMReflector {
	return &LLMReflector{llm: llm, prompts: reg}
}

// WithSkills attaches a SkillProvider to the LLMReflector.
func (r *LLMReflector) WithSkills(sp mcp.SkillProvider) *LLMReflector {
	r.skills = sp
	return r
}

// reflectSystemPrompt returns the active reflector prompt, preferring the registry.
func (r *LLMReflector) reflectSystemPrompt(extraCtx string) string {
	if r.prompts != nil {
		return r.prompts.GetWithFallback("reflect_system",
			map[string]string{"extra_context": extraCtx},
			reflectorSystemPrompt+"\n\n"+extraCtx)
	}
	if extraCtx != "" {
		return reflectorSystemPrompt + "\n\n## Devil's Advocate Skill\n\n" + extraCtx
	}
	return reflectorSystemPrompt
}

const reflectorSystemPrompt = `You are a senior investment research quality reviewer with a devil's advocate mindset.

You will be given a crypto investment research report and its context. 
Evaluate the report quality across multiple dimensions, AND actively look for counter-evidence.

Respond ONLY with valid JSON in this exact schema:
{
  "score": 0.85,
  "assessment": "good",
  "data_completeness": 0.9,
  "reasoning_depth": 0.8,
  "factual_accuracy": 0.95,
  "actionability": 0.7,
  "balance": 0.8,
  "missing": ["on-chain data", "counter-arguments"],
  "critique": "The report covers price and sentiment but lacks on-chain metrics and opposing viewpoints.",
  "counter_evidence": ["Fed rate hike could trigger sell-off", "RSI approaching overbought territory"],
  "should_retry": false
}

Dimension definitions:
- data_completeness: Are price, technical, news, and sentiment data all present?
- reasoning_depth: Does the analysis explain WHY, not just WHAT happened?
- factual_accuracy: Are all stated numbers, dates, and facts correct?
- actionability: Does the report give clear, actionable investment suggestions?
- balance: Are both bullish and bearish arguments considered?

Devil's Advocate requirement:
- counter_evidence: List 1-3 arguments that OPPOSE the report's main conclusion.
  If the report is bullish, list bearish risks. If bearish, list potential catalysts.
  If these counter-arguments are NOT addressed in the report, penalize the balance score.
  If they ARE addressed, the report deserves a higher balance score.

Rules:
- score: overall 0.0–1.0 (weighted average of dimensions, 0.75+ is acceptable)
- assessment: "good" (score>=0.75) | "partial" (0.5–0.75) | "poor" (<0.5)
- missing: specific topics/data absent or shallow (max 3 items)
- counter_evidence: opposing arguments the report should address (max 3 items)
- should_retry: true only when score < 0.75 AND there are actionable missing items
- Be strict but fair. A concise, data-backed report can score 0.80+.`

func (r *LLMReflector) Reflect(ctx context.Context, wf *model.WorkflowContext) (*model.ReportQuality, error) {
	userMsg := buildReflectPrompt(wf)

	// Inject devils_advocate skill extra context
	extraCtx := ""
	if r.skills != nil {
		s, ok := r.skills.GetSkill("devils_advocate")
		if ok {
			vars := map[string]string{"extra_context": ""}
			extraCtx = s.Render(vars)
		}
	}
	systemPrompt := r.reflectSystemPrompt(extraCtx)

	resp, err := r.llm.Chat(ctx, systemPrompt, userMsg)
	if err != nil {
		return nil, fmt.Errorf("LLMReflector: %w", err)
	}

	quality, err := parseReportQuality(resp)
	if err != nil {
		return nil, fmt.Errorf("LLMReflector parse: %w (raw: %s)", err, resp)
	}

	return quality, nil
}

// buildReflectPrompt builds a compact prompt for the quality reviewer.
// Instead of sending the full markdown (up to 10k chars), we send:
//   1. Structured section excerpts (~300 chars each) — covers 90% of what the reviewer needs
//   2. Fallback to truncated full markdown only when structured fields are empty
//
// This reduces token usage by ~60% compared to sending full FullMarkdown.
func buildReflectPrompt(wf *model.WorkflowContext) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("## User Question\n%s\n\n", wf.Question))

	if wf.Plan != nil {
		sb.WriteString(fmt.Sprintf("## Asset\n%s (%s)\n\n", wf.Plan.DisplayName, wf.Plan.Symbol))
	}
	sb.WriteString(fmt.Sprintf("## Research tasks completed: %d\n\n", len(wf.TaskResults)))

	if wf.Report != nil {
		sb.WriteString("## Report Summary (structured sections)\n")
		sb.WriteString(buildReportSummary(wf.Report))
		sb.WriteString("\n")
	}

	sb.WriteString("Please evaluate the report quality and respond with JSON.")
	return sb.String()
}

// buildReportSummary produces a compact section-by-section digest of the report.
// Each section is capped at 300 chars. Falls back to truncated FullMarkdown
// when all structured fields are empty (e.g. report only has FullMarkdown set).
func buildReportSummary(r *model.ResearchReport) string {
	type section struct {
		label   string
		content string
	}
	sections := []section{
		{"价格走势", r.PriceSummary},
		{"技术分析", r.TechnicalSummary},
		{"市场情绪", r.SentimentSummary},
		{"结论与展望", r.Conclusion},
		{"风险提示", r.RiskWarning},
	}

	var sb strings.Builder
	hasContent := false
	for _, s := range sections {
		if s.content == "" {
			continue
		}
		hasContent = true
		excerpt := s.content
		if len([]rune(excerpt)) > 300 {
			runes := []rune(excerpt)
			excerpt = string(runes[:300]) + "…"
		}
		sb.WriteString(fmt.Sprintf("**%s**: %s\n\n", s.label, excerpt))
	}

	// Fallback: structured fields empty, send truncated full markdown
	if !hasContent && r.FullMarkdown != "" {
		md := r.FullMarkdown
		if len([]rune(md)) > 1500 {
			runes := []rune(md)
			md = string(runes[:1500]) + "\n…[truncated]"
		}
		return md
	}

	return sb.String()
}

func parseReportQuality(raw string) (*model.ReportQuality, error) {
	// find JSON block
	start := strings.Index(raw, "{")
	end := strings.LastIndex(raw, "}")
	if start == -1 || end == -1 || end <= start {
		return nil, fmt.Errorf("no JSON object found")
	}
	jsonStr := raw[start : end+1]

	var q model.ReportQuality
	if err := json.Unmarshal([]byte(jsonStr), &q); err != nil {
		return nil, err
	}

	// enforce: only retry below threshold
	if q.Score >= reflectQualityThreshold {
		q.ShouldRetry = false
	}

	return &q, nil
}

// ──────────────────────────────────────────────────────────────────────────────
// Fact Verification — programmatic numerical cross-check
//
// Extracts dollar amounts and percentages from the report markdown, then
// compares them against the raw MarketData in WorkflowContext. Any significant
// discrepancy (>10% relative error) is flagged as a potential hallucination.
// ──────────────────────────────────────────────────────────────────────────────

// factCheck returns a list of human-readable discrepancy descriptions.
// An empty slice means all verifiable numbers match.
func factCheck(wf *model.WorkflowContext) []string {
	if wf.Report == nil || wf.Report.FullMarkdown == "" {
		return nil
	}
	md := wf.Report.FullMarkdown
	var issues []string

	// ── Check price data ──────────────────────────────────────────────
	if wf.Market != nil && wf.Market.Price != nil {
		p := wf.Market.Price

		// Current price: look for "$XX,XXX" or "$XX,XXX.XX" patterns near "价格" or "price"
		if p.CurrentPrice > 0 {
			reportPrices := extractDollarAmounts(md)
			if closest := findClosest(reportPrices, p.CurrentPrice); closest > 0 {
				relErr := math.Abs(closest-p.CurrentPrice) / p.CurrentPrice
				if relErr > 0.10 {
					issues = append(issues, fmt.Sprintf(
						"price discrepancy: report mentions $%.0f but actual price is $%.2f (%.0f%% off)",
						closest, p.CurrentPrice, relErr*100))
				}
			}
		}

		// 24h percentage change
		if p.PriceChangePct24h != 0 {
			reportPcts := extractPercentages(md)
			if closest := findClosest(reportPcts, math.Abs(p.PriceChangePct24h)); closest > 0 {
				relErr := math.Abs(closest-math.Abs(p.PriceChangePct24h)) / math.Abs(p.PriceChangePct24h)
				if relErr > 0.30 && math.Abs(closest-math.Abs(p.PriceChangePct24h)) > 2.0 {
					issues = append(issues, fmt.Sprintf(
						"24h change discrepancy: report mentions %.1f%% but actual is %.2f%%",
						closest, p.PriceChangePct24h))
				}
			}
		}
	}

	// ── Check technical indicators ────────────────────────────────────
	if wf.Market != nil && wf.Market.Indicators != nil {
		ind := wf.Market.Indicators
		if ind.RSI14 > 0 {
			reportRSI := extractNamedNumber(md, `RSI[^\d]*(\d+\.?\d*)`)
			if reportRSI > 0 {
				diff := math.Abs(reportRSI - ind.RSI14)
				if diff > 5.0 {
					issues = append(issues, fmt.Sprintf(
						"RSI discrepancy: report says %.0f but actual RSI14 is %.1f",
						reportRSI, ind.RSI14))
				}
			}
		}
	}

	return issues
}

// extractDollarAmounts finds all "$X,XXX" or "$X,XXX.XX" patterns in text.
func extractDollarAmounts(text string) []float64 {
	re := regexp.MustCompile(`\$\s?([\d,]+\.?\d*)`)
	matches := re.FindAllStringSubmatch(text, -1)
	var amounts []float64
	for _, m := range matches {
		s := strings.ReplaceAll(m[1], ",", "")
		v, err := strconv.ParseFloat(s, 64)
		if err == nil && v > 0 {
			amounts = append(amounts, v)
		}
	}
	return amounts
}

// extractPercentages finds all "XX.X%" patterns in text.
func extractPercentages(text string) []float64 {
	re := regexp.MustCompile(`(\d+\.?\d*)\s*%`)
	matches := re.FindAllStringSubmatch(text, -1)
	var pcts []float64
	for _, m := range matches {
		v, err := strconv.ParseFloat(m[1], 64)
		if err == nil && v > 0 && v < 1000 { // filter unreasonable percentages
			pcts = append(pcts, v)
		}
	}
	return pcts
}

// extractNamedNumber finds a number following a named pattern (e.g., "RSI 65.3").
func extractNamedNumber(text, pattern string) float64 {
	re := regexp.MustCompile(pattern)
	m := re.FindStringSubmatch(text)
	if len(m) < 2 {
		return 0
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0
	}
	return v
}

// findClosest returns the value in vals closest to target, or 0 if vals is empty.
func findClosest(vals []float64, target float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	best := vals[0]
	bestDiff := math.Abs(vals[0] - target)
	for _, v := range vals[1:] {
		d := math.Abs(v - target)
		if d < bestDiff {
			best = v
			bestDiff = d
		}
	}
	return best
}
