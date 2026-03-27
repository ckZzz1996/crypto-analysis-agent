package eval_test

import (
	"context"
	"testing"
	"time"

	"crypto-analysis-agent/eval"
	"crypto-analysis-agent/model"
)

// mockAnalyze returns a mock report for testing the evaluator itself.
func mockAnalyze(_ context.Context, _, _, question string) (*model.ResearchReport, error) {
	return &model.ResearchReport{
		Symbol:      "bitcoin",
		DisplayName: "BTC",
		Question:    question,
		FullMarkdown: `# BTC 投研报告

## 价格走势 (Price Analysis)
BTC 当前价格 $97,000，24h 上涨 5.2%。RSI 指标为 62，处于中性区域。

## 新闻事件 (Key News Events)
近期 BTC ETF 资金持续流入。

## 市场情绪 (Market Sentiment)
整体情绪偏看涨。

## 技术分析 (Technical Analysis)
RSI=62，MACD 正值，MA7 > MA30，整体趋势看涨。

## 结论与展望 (Conclusion & Outlook)
综合来看，BTC 短期看涨，但需关注利率政策风险。

## 风险提示 (Risk Warning)
⚠️ 免责声明：本报告仅供参考，不构成投资建议。`,
		PriceSummary:     "BTC 当前价格 $97,000",
		TechnicalSummary: "RSI=62",
		Conclusion:       "综合来看，BTC 短期看涨",
		RiskWarning:      "投资有风险",
		MarketData: &model.MarketData{
			Price: &model.PriceData{CurrentPrice: 97000},
		},
		GeneratedAt: time.Now(),
	}, nil
}

func TestEvaluatorWithMock(t *testing.T) {
	cases := eval.DefaultTestCases()

	// Only run the simple BTC test case with our mock
	var btcCase []eval.TestCase
	for _, c := range cases {
		if c.ID == "simple_btc" || c.ID == "multi_dimension" {
			btcCase = append(btcCase, c)
		}
	}

	evaluator := eval.NewEvaluator(mockAnalyze, btcCase)
	results := evaluator.RunAll(context.Background())

	if len(results) != len(btcCase) {
		t.Fatalf("expected %d results, got %d", len(btcCase), len(results))
	}

	for _, r := range results {
		if !r.Passed {
			t.Errorf("test %s failed (score=%.2f): %v", r.TestID, r.Score, r.Error)
			for _, c := range r.Checks {
				if !c.Passed {
					t.Logf("  FAIL: %s — %s", c.Name, c.Detail)
				}
			}
		}
	}

	// Print summary
	t.Log("\n" + eval.SummaryReport(results))
}

func TestDefaultTestCasesValid(t *testing.T) {
	cases := eval.DefaultTestCases()
	if len(cases) < 5 {
		t.Fatalf("expected at least 5 test cases, got %d", len(cases))
	}
	for _, c := range cases {
		if c.ID == "" || c.Question == "" {
			t.Errorf("test case has empty ID or Question: %+v", c)
		}
	}
}

func TestSummaryReport(t *testing.T) {
	results := []eval.TestResult{
		{TestID: "test_1", Passed: true, Score: 0.9, Duration: 1 * time.Second,
			Checks: []eval.CheckResult{
				{Name: "check_a", Passed: true, Detail: "ok"},
			}},
		{TestID: "test_2", Passed: false, Score: 0.5, Duration: 2 * time.Second,
			Checks: []eval.CheckResult{
				{Name: "check_a", Passed: false, Detail: "failed"},
			}},
	}

	report := eval.SummaryReport(results)
	if report == "" {
		t.Fatal("summary report should not be empty")
	}
	if len(report) < 100 {
		t.Errorf("summary report too short: %d chars", len(report))
	}
}
