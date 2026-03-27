package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"crypto-analysis-agent/model"
)

// ──────────────────────────────────────────────────────────────────────────────
// Test Case & Suite
// ──────────────────────────────────────────────────────────────────────────────

// TestCase defines a single evaluation scenario.
type TestCase struct {
	ID       string `json:"id"`
	Question string `json:"question"` // user question to analyse
	Category string `json:"category"` // simple / complex / multi_asset / exploratory
	Language string `json:"language"` // zh / en / mixed

	// Expected outcomes
	ExpectSymbol     string   `json:"expect_symbol,omitempty"`       // expected primary symbol
	RequiredSections []string `json:"required_sections,omitempty"`   // e.g. ["价格走势","技术分析","结论"]
	MustMentionTerms []string `json:"must_mention_terms,omitempty"`  // terms that must appear in report
	MinReportLength  int      `json:"min_report_length,omitempty"`   // minimum chars in FullMarkdown
	MaxPriceErrorPct float64  `json:"max_price_error_pct,omitempty"` // max % deviation for price accuracy
}

// TestResult records the outcome of one evaluation.
type TestResult struct {
	TestID        string        `json:"test_id"`
	Passed        bool          `json:"passed"`
	Score         float64       `json:"score"` // 0.0–1.0 composite
	Duration      time.Duration `json:"duration_ms"`
	Checks        []CheckResult `json:"checks"`
	Error         string        `json:"error,omitempty"`
	ReportLength  int           `json:"report_length"`
	ReportExcerpt string        `json:"report_excerpt,omitempty"` // first 300 chars
}

// CheckResult records one individual assertion.
type CheckResult struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

// ──────────────────────────────────────────────────────────────────────────────
// Evaluator
// ──────────────────────────────────────────────────────────────────────────────

// AnalysisFn is the function under test — it takes a question and returns a report.
type AnalysisFn func(ctx context.Context, requestID, sessionID, question string) (*model.ResearchReport, error)

// Evaluator runs a suite of test cases against the analysis pipeline.
type Evaluator struct {
	analyzeFn AnalysisFn
	cases     []TestCase
}

// NewEvaluator creates an evaluator.
func NewEvaluator(fn AnalysisFn, cases []TestCase) *Evaluator {
	return &Evaluator{analyzeFn: fn, cases: cases}
}

// RunAll executes all test cases and returns results.
func (e *Evaluator) RunAll(ctx context.Context) []TestResult {
	results := make([]TestResult, 0, len(e.cases))
	for _, tc := range e.cases {
		result := e.runOne(ctx, tc)
		results = append(results, result)
		icon := "✓"
		if !result.Passed {
			icon = "✗"
		}
		log.Printf("[eval] %s %s (score=%.2f, %s)", icon, tc.ID, result.Score, result.Duration.Round(time.Millisecond))
	}
	return results
}

func (e *Evaluator) runOne(ctx context.Context, tc TestCase) TestResult {
	start := time.Now()
	result := TestResult{TestID: tc.ID}

	report, err := e.analyzeFn(ctx, "eval_"+tc.ID, "eval_session", tc.Question)
	result.Duration = time.Since(start)

	if err != nil {
		result.Error = err.Error()
		result.Passed = false
		return result
	}
	if report == nil {
		result.Error = "nil report"
		result.Passed = false
		return result
	}

	result.ReportLength = len(report.FullMarkdown)
	if len([]rune(report.FullMarkdown)) > 300 {
		result.ReportExcerpt = string([]rune(report.FullMarkdown)[:300])
	} else {
		result.ReportExcerpt = report.FullMarkdown
	}

	// Run checks
	result.Checks = runChecks(tc, report)

	// Compute score
	passed := 0
	for _, c := range result.Checks {
		if c.Passed {
			passed++
		}
	}
	if len(result.Checks) > 0 {
		result.Score = float64(passed) / float64(len(result.Checks))
	}
	result.Passed = result.Score >= 0.75 // pass threshold

	return result
}

// ──────────────────────────────────────────────────────────────────────────────
// Checks
// ──────────────────────────────────────────────────────────────────────────────

func runChecks(tc TestCase, report *model.ResearchReport) []CheckResult {
	var checks []CheckResult

	// 1. Report not empty
	checks = append(checks, CheckResult{
		Name:   "report_not_empty",
		Passed: report.FullMarkdown != "",
		Detail: fmt.Sprintf("length=%d", len(report.FullMarkdown)),
	})

	// 2. Symbol matches
	if tc.ExpectSymbol != "" {
		match := strings.EqualFold(report.Symbol, tc.ExpectSymbol)
		checks = append(checks, CheckResult{
			Name:   "symbol_match",
			Passed: match,
			Detail: fmt.Sprintf("expected=%s got=%s", tc.ExpectSymbol, report.Symbol),
		})
	}

	// 3. Required sections present
	for _, section := range tc.RequiredSections {
		found := strings.Contains(report.FullMarkdown, section)
		checks = append(checks, CheckResult{
			Name:   "section_" + section,
			Passed: found,
			Detail: fmt.Sprintf("section '%s' found=%v", section, found),
		})
	}

	// 4. Must-mention terms
	for _, term := range tc.MustMentionTerms {
		found := strings.Contains(strings.ToLower(report.FullMarkdown), strings.ToLower(term))
		checks = append(checks, CheckResult{
			Name:   "mentions_" + term,
			Passed: found,
			Detail: fmt.Sprintf("term '%s' found=%v", term, found),
		})
	}

	// 5. Minimum report length
	if tc.MinReportLength > 0 {
		enough := len(report.FullMarkdown) >= tc.MinReportLength
		checks = append(checks, CheckResult{
			Name:   "min_length",
			Passed: enough,
			Detail: fmt.Sprintf("required=%d actual=%d", tc.MinReportLength, len(report.FullMarkdown)),
		})
	}

	// 6. Price accuracy (if we have market data)
	if tc.MaxPriceErrorPct > 0 && report.MarketData != nil && report.MarketData.Price != nil {
		checks = append(checks, CheckResult{
			Name:   "has_price_data",
			Passed: report.MarketData.Price.CurrentPrice > 0,
			Detail: fmt.Sprintf("price=$%.2f", report.MarketData.Price.CurrentPrice),
		})
	}

	// 7. Has conclusion
	checks = append(checks, CheckResult{
		Name:   "has_conclusion",
		Passed: report.Conclusion != "",
		Detail: fmt.Sprintf("conclusion_len=%d", len(report.Conclusion)),
	})

	// 8. Has risk warning
	checks = append(checks, CheckResult{
		Name:   "has_risk_warning",
		Passed: report.RiskWarning != "" || strings.Contains(report.FullMarkdown, "风险"),
		Detail: fmt.Sprintf("risk_warning_len=%d", len(report.RiskWarning)),
	})

	return checks
}

// ──────────────────────────────────────────────────────────────────────────────
// Default Test Suite
// ──────────────────────────────────────────────────────────────────────────────

// DefaultTestCases returns the standard evaluation suite.
func DefaultTestCases() []TestCase {
	return []TestCase{
		{
			ID: "simple_btc", Question: "分析下 BTC", Category: "simple", Language: "zh",
			ExpectSymbol:     "bitcoin",
			RequiredSections: []string{"价格走势", "技术分析", "结论"},
			MinReportLength:  500,
		},
		{
			ID: "simple_eth", Question: "分析下 ETH 最近的走势", Category: "simple", Language: "zh",
			ExpectSymbol:     "ethereum",
			RequiredSections: []string{"价格走势", "技术分析"},
			MinReportLength:  500,
		},
		{
			ID: "english_btc", Question: "Analyze Bitcoin price trend", Category: "simple", Language: "en",
			ExpectSymbol:     "bitcoin",
			RequiredSections: []string{"价格走势"},
			MinReportLength:  300,
		},
		{
			ID: "multi_dimension", Question: "从技术面、消息面和情绪面综合分析 BTC", Category: "complex", Language: "zh",
			ExpectSymbol:     "bitcoin",
			RequiredSections: []string{"价格走势", "新闻事件", "市场情绪", "技术分析", "结论"},
			MustMentionTerms: []string{"RSI", "MACD"},
			MinReportLength:  800,
		},
		{
			ID: "sol_analysis", Question: "分析 Solana 最近的表现", Category: "simple", Language: "zh",
			ExpectSymbol:     "solana",
			RequiredSections: []string{"价格走势", "结论"},
			MinReportLength:  500,
		},
		{
			ID: "compare_btc_eth", Question: "对比 BTC 和 ETH 最近的走势", Category: "multi_asset", Language: "zh",
			ExpectSymbol:     "bitcoin",
			MustMentionTerms: []string{"BTC", "ETH"},
			MinReportLength:  600,
		},
		{
			ID: "macro_impact", Question: "美联储加息对 BTC 有什么影响", Category: "complex", Language: "zh",
			ExpectSymbol:     "bitcoin",
			MustMentionTerms: []string{"利率"},
			MinReportLength:  500,
		},
		{
			ID: "risk_focus", Question: "BTC 目前有哪些风险", Category: "complex", Language: "zh",
			ExpectSymbol:     "bitcoin",
			RequiredSections: []string{"风险提示"},
			MinReportLength:  400,
		},
	}
}

// ──────────────────────────────────────────────────────────────────────────────
// Report helpers
// ──────────────────────────────────────────────────────────────────────────────

// SummaryReport generates a human-readable summary of evaluation results.
func SummaryReport(results []TestResult) string {
	var sb strings.Builder
	passed, failed := 0, 0
	totalScore := 0.0

	sb.WriteString("═══════════════════════════════════════════\n")
	sb.WriteString("  Evaluation Summary\n")
	sb.WriteString("═══════════════════════════════════════════\n\n")

	for _, r := range results {
		icon := "✅"
		if !r.Passed {
			icon = "❌"
			failed++
		} else {
			passed++
		}
		totalScore += r.Score
		sb.WriteString(fmt.Sprintf("%s %-20s score=%.2f (%s)\n", icon, r.TestID, r.Score, r.Duration.Round(time.Millisecond)))
		for _, c := range r.Checks {
			ci := "  ✓"
			if !c.Passed {
				ci = "  ✗"
			}
			sb.WriteString(fmt.Sprintf("   %s %s: %s\n", ci, c.Name, c.Detail))
		}
		if r.Error != "" {
			sb.WriteString(fmt.Sprintf("   ERROR: %s\n", r.Error))
		}
		sb.WriteString("\n")
	}

	avgScore := 0.0
	if len(results) > 0 {
		avgScore = totalScore / float64(len(results))
	}

	sb.WriteString("───────────────────────────────────────────\n")
	sb.WriteString(fmt.Sprintf("Total: %d | Passed: %d | Failed: %d | Avg Score: %.2f\n",
		len(results), passed, failed, avgScore))

	return sb.String()
}

// ToJSON serialises results to JSON.
func ToJSON(results []TestResult) string {
	b, _ := json.MarshalIndent(results, "", "  ")
	return string(b)
}
