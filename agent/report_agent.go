package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"crypto-analysis-agent/llm"
	"crypto-analysis-agent/mcp"
	"crypto-analysis-agent/model"
	"crypto-analysis-agent/prompt"
	"crypto-analysis-agent/workflow"
)

// ReportAgent synthesizes all research into a final investment report
type ReportAgent struct {
	llm     *llm.Client
	skills  mcp.SkillProvider  // optional: domain skill injection
	prompts *prompt.Registry   // optional: versioned prompt overrides
}

func NewReportAgent(llmClient *llm.Client, reg *prompt.Registry) *ReportAgent {
	return &ReportAgent{llm: llmClient, prompts: reg}
}

// WithSkills attaches a SkillProvider to the ReportAgent.
func (a *ReportAgent) WithSkills(sp mcp.SkillProvider) *ReportAgent {
	a.skills = sp
	return a
}

func (a *ReportAgent) Name() string { return "ReportAgent" }

// reportSystemPrompt returns the active synthesis system prompt, preferring the registry.
// extraSkills is injected as {{.extra_skills}} template variable.
func (a *ReportAgent) reportSystemPrompt(extraSkills string) string {
	if a.prompts != nil {
		if s := a.prompts.GetRendered("report_synthesis", map[string]string{
			"extra_skills": extraSkills,
		}); s != "" {
			return s
		}
	}
	// Hardcoded fallback
	base := `You are a professional cryptocurrency investment analyst. Generate a comprehensive, well-structured investment research report in Markdown format.

The report must include these sections:
1. ## 价格走势 (Price Analysis)
2. ## 新闻事件 (Key News Events)  
3. ## 市场情绪 (Market Sentiment)
4. ## 技术分析 (Technical Analysis)
5. ## 结论与展望 (Conclusion & Outlook)
6. ## 风险提示 (Risk Warning)

Write in a professional analytical tone. Include specific data points. Use Chinese for section headers (as shown above) but you may mix Chinese and English for content. Be concise but thorough.

End every report with this risk warning:
"⚠️ 免责声明：本报告仅供参考，不构成投资建议。加密货币市场波动极大，投资有风险，请谨慎决策。"

## Follow-up Sub-Plans (optional, only when this report is part of a multi-asset analysis)
If your findings reveal a strong correlation or dependency with another asset / topic not yet analysed,
append a JSON block at the END of your report (after the risk warning) using this exact format:

` + "```json_next_sub_plans" + `
[
  {
    "id": "sub_new_1",
    "description": "Why this follow-up analysis is needed",
    "question": "Specific question for the follow-up sub-plan",
    "depends_on": ["sub_1"]
  }
]
` + "```" + `

Omit the block entirely if no follow-up sub-plan is needed (most of the time).`

	if extraSkills != "" {
		return base + "\n\n## Domain Expertise (Skills)\n\n" + extraSkills
	}
	return base
}

// Synthesise implements workflow.Synthesiser — used by the ReAct pipeline.
// It builds the full report context directly from scratchpad task results,
// eliminating the need for the legacy populateLegacyFields adapter.
func (a *ReportAgent) Synthesise(ctx context.Context, wfCtx *model.WorkflowContext) (*model.ResearchReport, error) {
	log.Printf("[ReportAgent] Synthesising from %d task results", len(wfCtx.TaskResults))

	// Build enriched RAG context from all scratchpad outputs
	if len(wfCtx.Scratchpads) > 0 {
		var sb strings.Builder
		sb.WriteString("\n## ReAct 执行结果\n")
		for id, pad := range wfCtx.Scratchpads {
			sb.WriteString(fmt.Sprintf("\n### Task %s [type=%s] (%d cycles)\n", id, pad.TaskID, len(pad.Cycles)))

			// Prefer the semantic Result summary over raw observation truncation
			if pad.Result != "" {
				sb.WriteString(fmt.Sprintf("**Result**: %s\n\n", truncate(pad.Result, 1200)))
				continue
			}

			// Fallback: include key observations (tool outputs), skip empty ones
			for i, tao := range pad.Cycles {
				if tao.Observation.Output == "" {
					continue
				}
				sb.WriteString(fmt.Sprintf("**Cycle %d — %s** (`%s`):\n", i+1, tao.Action, truncate(tao.ActionInput, 80)))
				// Use OutputSummarizer-style prefix if present, otherwise truncate
				out := tao.Observation.Output
				if idx := strings.Index(out, "[raw]"); idx > 0 {
					// Already has a summary prefix — keep the summary part only
					sb.WriteString(truncate(out[:idx], 400))
				} else {
					sb.WriteString(truncate(out, 400))
				}
				sb.WriteString("\n\n")
			}
		}
		wfCtx.RAGContext += sb.String()
	}

	return a.Generate(ctx, wfCtx)
}

// Generate creates the final research report from all collected data
func (a *ReportAgent) Generate(ctx context.Context, wfCtx *model.WorkflowContext) (*model.ResearchReport, error) {
	log.Printf("[ReportAgent] Generating report for %s", wfCtx.Plan.DisplayName)

	userPrompt := buildReportPrompt(wfCtx)

	// Collect skill content for injection
	extraSkills := ""
	if a.skills != nil {
		vars := map[string]string{"extra_context": ""}
		if wfCtx.Plan != nil {
			vars["symbol"] = wfCtx.Plan.Symbol
			vars["display_name"] = wfCtx.Plan.DisplayName
		}
		extraSkills = a.skills.Resolve("report", vars)
	}

	systemP := a.reportSystemPrompt(extraSkills)

	// Choose streaming vs buffered call based on whether the SSE handler
	// has attached a token stream callback to the context.
	var fullReport string
	var err error
	if tokenCB := workflow.TokenStreamFromContext(ctx); tokenCB != nil {
		log.Printf("[ReportAgent] streaming mode active — pushing report_chunk events")
		fullReport, err = a.llm.ChatStreamWithPurpose(ctx, llm.PurposeSynthesis, systemP, userPrompt, tokenCB)
	} else {
		fullReport, err = a.llm.ChatWithPurpose(ctx, llm.PurposeSynthesis, systemP, userPrompt)
	}
	if err != nil {
		return nil, fmt.Errorf("ReportAgent LLM failed: %w", err)
	}

	// Parse and strip optional next_sub_plans block from the markdown
	cleanMarkdown, nextSubPlans := extractNextSubPlans(fullReport)

	// Extract structured fields from the markdown report
	report := &model.ResearchReport{
		Symbol:       wfCtx.Plan.Symbol,
		DisplayName:  wfCtx.Plan.DisplayName,
		Question:     wfCtx.Question,
		FullMarkdown: cleanMarkdown,
		GeneratedAt:  time.Now(),
		NextSubPlans: nextSubPlans,
	}

	if wfCtx.Market != nil {
		report.MarketData = wfCtx.Market
	}
	if wfCtx.Sentiment != nil {
		report.Sentiment = wfCtx.Sentiment
		report.SentimentSummary = wfCtx.Sentiment.Summary
	}
	if wfCtx.News != nil && len(wfCtx.News.Items) > 0 {
		limit := 5
		if len(wfCtx.News.Items) < limit {
			limit = len(wfCtx.News.Items)
		}
		report.NewsHighlights = wfCtx.News.Items[:limit]
	}

	// Extract summary sections from markdown
	report.PriceSummary = extractSection(cleanMarkdown, "价格走势")
	report.TechnicalSummary = extractSection(cleanMarkdown, "技术分析")
	report.Conclusion = extractSection(cleanMarkdown, "结论")
	report.RiskWarning = extractSection(cleanMarkdown, "风险提示")

	if len(nextSubPlans) > 0 {
		log.Printf("[ReportAgent] Report generated (%d chars), %d next_sub_plan(s) queued", len(cleanMarkdown), len(nextSubPlans))
	} else {
		log.Printf("[ReportAgent] Report generated (%d chars)", len(cleanMarkdown))
	}
	return report, nil
}

func buildReportPrompt(wfCtx *model.WorkflowContext) string {
	var sb strings.Builder

	sb.WriteString(fmt.Sprintf("# 投研分析请求\n\n"))
	sb.WriteString(fmt.Sprintf("**用户问题**: %s\n", wfCtx.Question))
	sb.WriteString(fmt.Sprintf("**分析对象**: %s (%s)\n", wfCtx.Plan.DisplayName, wfCtx.Plan.Symbol))
	sb.WriteString(fmt.Sprintf("**分析焦点**: %s\n\n", wfCtx.Plan.Focus))

	// Price data
	if wfCtx.Market != nil && wfCtx.Market.Price != nil {
		p := wfCtx.Market.Price
		sb.WriteString("## 市场数据\n")
		sb.WriteString(fmt.Sprintf("- 当前价格: $%.2f\n", p.CurrentPrice))
		sb.WriteString(fmt.Sprintf("- 24h涨跌: %.2f%% ($%.2f)\n", p.PriceChangePct24h, p.PriceChange24h))
		sb.WriteString(fmt.Sprintf("- 7日涨跌: %.2f%%\n", p.PriceChange7d))
		sb.WriteString(fmt.Sprintf("- 市值: $%.2fB\n", p.MarketCap/1e9))
		sb.WriteString(fmt.Sprintf("- 24h成交量: $%.2fB\n", p.Volume24h/1e9))
		sb.WriteString(fmt.Sprintf("- 24h最高: $%.2f | 最低: $%.2f\n\n", p.High24h, p.Low24h))
	}

	// Technical indicators
	if wfCtx.Market != nil && wfCtx.Market.Indicators != nil {
		ind := wfCtx.Market.Indicators
		sb.WriteString("## 技术指标\n")
		sb.WriteString(fmt.Sprintf("- MA7: $%.2f\n", ind.MA7))
		sb.WriteString(fmt.Sprintf("- MA30: $%.2f\n", ind.MA30))
		sb.WriteString(fmt.Sprintf("- RSI(14): %.2f\n", ind.RSI14))
		sb.WriteString(fmt.Sprintf("- MACD: %.4f | Signal: %.4f | Hist: %.4f\n", ind.MACD, ind.MACDSignal, ind.MACDHist))
		sb.WriteString(fmt.Sprintf("- 趋势判断: %s\n\n", ind.Trend))
	}

	// News
	if wfCtx.News != nil && len(wfCtx.News.Items) > 0 {
		sb.WriteString("## 近期新闻\n")
		limit := 10
		if len(wfCtx.News.Items) < limit {
			limit = len(wfCtx.News.Items)
		}
		for i, item := range wfCtx.News.Items[:limit] {
			sb.WriteString(fmt.Sprintf("%d. [%s] %s - %s\n",
				i+1, item.Source, item.Title, item.PublishedAt.Format("2006-01-02")))
			if item.Description != "" {
				sb.WriteString(fmt.Sprintf("   %s\n", truncate(item.Description, 150)))
			}
		}
		sb.WriteString("\n")
	}

	// Sentiment
	if wfCtx.Sentiment != nil {
		s := wfCtx.Sentiment
		sb.WriteString("## 市场情绪\n")
		sb.WriteString(fmt.Sprintf("- 整体情绪: %s\n", s.OverallSentiment))
		sb.WriteString(fmt.Sprintf("- 看涨比例: %.0f%%\n", s.BullishScore))
		sb.WriteString(fmt.Sprintf("- 看跌比例: %.0f%%\n", s.BearishScore))
		sb.WriteString(fmt.Sprintf("- 中性比例: %.0f%%\n", s.NeutralScore))
		sb.WriteString(fmt.Sprintf("- 情绪摘要: %s\n\n", s.Summary))
	}

	// RAG context
	if wfCtx.RAGContext != "" {
		sb.WriteString("## 背景知识\n")
		sb.WriteString(wfCtx.RAGContext)
		sb.WriteString("\n")
	}

	// Memory context (conversation history + historical analyses)
	if wfCtx.MemoryContext != "" {
		sb.WriteString("## 历史记忆与对话上下文\n")
		sb.WriteString(wfCtx.MemoryContext)
		sb.WriteString("\n")
	}

	// Devil's Advocate: counter-evidence from Reflection
	if len(wfCtx.CounterEvidence) > 0 {
		sb.WriteString("## ⚠️ 反面论据（必须在报告中回应）\n")
		sb.WriteString("以下是自评环节识别的反面论据，报告必须在「风险提示」或「结论」中明确回应：\n")
		for i, ce := range wfCtx.CounterEvidence {
			sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, ce))
		}
		sb.WriteString("\n")
	}

	// Prior sub-plan results (MetaPlanner complex query path)
	// Injected when this pipeline is a downstream sub-plan that depends on
	// upstream sub-plan conclusions (e.g. sub_3 "compare" depends on sub_1 BTC + sub_2 ETH).
	if len(wfCtx.SubPlanResults) > 0 {
		sb.WriteString("## 上游子分析结论（必须在报告中综合引用）\n")
		sb.WriteString("以下是本次分析所依赖的前序子分析报告，请在报告中综合引用其关键结论：\n\n")
		for _, r := range wfCtx.SubPlanResults {
			if r.Report == nil {
				continue
			}
			sb.WriteString(fmt.Sprintf("### [%s] %s\n", r.SubPlanID, r.Description))
			// Use Conclusion section if available, otherwise first 800 chars of FullMarkdown
			conclusion := r.Report.Conclusion
			if conclusion == "" {
				conclusion = truncate(r.Report.FullMarkdown, 800)
			}
			sb.WriteString(conclusion)
			sb.WriteString("\n\n")
		}
	}

	sb.WriteString("\n请基于以上数据，撰写一份专业、全面的投研报告，用中文写作。")
	return sb.String()
}

func extractSection(markdown, section string) string {
	lines := strings.Split(markdown, "\n")
	var result []string
	inSection := false

	for _, line := range lines {
		if strings.Contains(line, "##") && strings.Contains(line, section) {
			inSection = true
			continue
		}
		if inSection {
			if strings.HasPrefix(line, "## ") {
				break
			}
			result = append(result, line)
		}
	}
	return strings.TrimSpace(strings.Join(result, "\n"))
}

// ScratchpadToJSON serialises a scratchpad to an indented JSON string.
func ScratchpadToJSON(pad *model.AgentScratchpad) string {
	b, _ := json.MarshalIndent(pad, "", "  ")
	return string(b)
}

// extractNextSubPlans parses an optional ```json_next_sub_plans ... ``` block
// from the LLM-generated markdown report. Returns the cleaned markdown (block
// removed) and the parsed specs. If no block is present or parsing fails,
// returns the original markdown unchanged and nil specs.
func extractNextSubPlans(markdown string) (string, []model.NextSubPlanSpec) {
	const open = "```json_next_sub_plans"
	const close = "```"

	start := strings.Index(markdown, open)
	if start == -1 {
		return markdown, nil
	}
	afterOpen := start + len(open)
	end := strings.Index(markdown[afterOpen:], close)
	if end == -1 {
		return markdown, nil
	}
	jsonStr := strings.TrimSpace(markdown[afterOpen : afterOpen+end])

	var specs []model.NextSubPlanSpec
	if err := json.Unmarshal([]byte(jsonStr), &specs); err != nil {
		log.Printf("[ReportAgent] extractNextSubPlans: parse error (ignoring): %v", err)
		return markdown, nil
	}

	// Remove the block from the displayed markdown
	clean := strings.TrimSpace(markdown[:start] + markdown[afterOpen+end+len(close):])
	return clean, specs
}
