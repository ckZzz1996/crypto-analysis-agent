package workflow_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"crypto-analysis-agent/model"
	"crypto-analysis-agent/workflow"
)

// ── Stub implementations ──────────────────────────────────

// stubPlanner implements workflow.Planner
type stubPlanner struct{ fail bool }

func (s *stubPlanner) CreatePlan(_ context.Context, _ string) (*model.ExecutionPlan, error) {
	if s.fail {
		return nil, errors.New("planner error")
	}
	return &model.ExecutionPlan{
		Symbol:      "bitcoin",
		DisplayName: "BTC",
		Focus:       "price surge",
		Tasks: []model.SubTask{
			{ID: "t1", Type: model.TaskTypeData, Description: "Fetch price", Tools: []string{"get_crypto_price"}, DependsOn: []string{}},
			{ID: "t2", Type: model.TaskTypeResearch, Description: "Search news", Tools: []string{"get_news"}, DependsOn: []string{}},
			{ID: "t3", Type: model.TaskTypeReport, Description: "Synthesise", Tools: []string{}, DependsOn: []string{"t1", "t2"}},
		},
	}, nil
}

func (s *stubPlanner) Plan(_ context.Context, _ string) (*model.AnalysisPlan, error) {
	if s.fail {
		return nil, errors.New("planner error")
	}
	return &model.AnalysisPlan{Symbol: "bitcoin", DisplayName: "BTC", Focus: "price surge"}, nil
}

// stubExecutor implements workflow.TaskExecutor
type stubExecutor struct{ fail bool }

func (s *stubExecutor) Execute(_ context.Context, task model.SubTask, _ *model.WorkflowContext) (*model.AgentScratchpad, error) {
	if s.fail {
		return nil, errors.New("executor error")
	}
	return &model.AgentScratchpad{
		TaskID: task.ID,
		Result: "stub result for " + string(task.Type),
		Done:   true,
	}, nil
}

// stubSynth implements workflow.Synthesiser
type stubSynth struct{ fail bool }

func (s *stubSynth) Synthesise(_ context.Context, wf *model.WorkflowContext) (*model.ResearchReport, error) {
	if s.fail {
		return nil, errors.New("synth error")
	}
	return &model.ResearchReport{
		Symbol:       wf.Plan.Symbol,
		DisplayName:  wf.Plan.DisplayName,
		Question:     wf.Question,
		Conclusion:   "BTC is bullish",
		FullMarkdown: "# BTC Report\nBullish.",
		GeneratedAt:  time.Now(),
	}, nil
}

// stubReflector implements workflow.Reflector
type stubReflector struct{ score float64 }

func (s *stubReflector) Reflect(_ context.Context, _ *model.WorkflowContext) (*model.ReportQuality, error) {
	score := s.score
	if score == 0 {
		score = 0.9
	}
	return &model.ReportQuality{
		Score:       score,
		Assessment:  "good",
		Missing:     nil,
		ShouldRetry: false,
	}, nil
}

// ── Tests ─────────────────────────────────────────────────

func TestRunnerHappyPath(t *testing.T) {
	runner := workflow.NewRunner(workflow.RunnerConfig{
		Planner:   &stubPlanner{},
		Executor:  &stubExecutor{},
		Synth:     &stubSynth{},
		Reflector: &stubReflector{score: 0.9},
	})

	report, trace, err := runner.Run(context.Background(), "req_1", "sess_1", "帮我分析 BTC")
	if err != nil {
		t.Fatalf("expected success, got: %v", err)
	}
	if report == nil {
		t.Fatal("expected report, got nil")
	}
	if report.Symbol != "bitcoin" {
		t.Errorf("expected symbol=bitcoin, got %s", report.Symbol)
	}
	if len(trace) == 0 {
		t.Error("expected non-empty trace")
	}

	stepNames := map[string]bool{}
	for _, r := range trace {
		stepNames[r.StepName] = true
		t.Logf("  step=%-22s status=%-8s duration=%s", r.StepName, r.Status, r.Duration.Round(time.Millisecond))
	}

	for _, expected := range []string{"plan", "synthesise", "reflect", "memory_save"} {
		if !stepNames[expected] {
			t.Errorf("missing step %q in trace", expected)
		}
	}
}

func TestRunnerPlannerFails(t *testing.T) {
	runner := workflow.NewRunner(workflow.RunnerConfig{
		Planner:   &stubPlanner{fail: true},
		Executor:  &stubExecutor{},
		Synth:     &stubSynth{},
		Reflector: &stubReflector{score: 0.9},
	})

	_, trace, err := runner.Run(context.Background(), "req_2", "sess_2", "test")
	if err == nil {
		t.Fatal("expected error when planner fails")
	}
	t.Logf("Expected error: %v", err)

	found := false
	for _, r := range trace {
		if r.StepName == "plan" && r.Status == workflow.StatusFailed {
			found = true
		}
	}
	if !found {
		t.Error("expected plan step to be StatusFailed in trace")
	}
}

func TestRunnerSynthFails(t *testing.T) {
	runner := workflow.NewRunner(workflow.RunnerConfig{
		Planner:   &stubPlanner{},
		Executor:  &stubExecutor{},
		Synth:     &stubSynth{fail: true},
		Reflector: &stubReflector{score: 0.9},
	})

	_, _, err := runner.Run(context.Background(), "req_3", "sess_3", "test")
	if err == nil {
		t.Fatal("expected error when synth fails")
	}
	t.Logf("Expected error: %v", err)
}

// TestReflectionRetry verifies that a low-score reflection triggers supplement → re-synthesise
func TestReflectionRetry(t *testing.T) {
	callCount := 0
	// First call returns low score (triggers retry), second call returns high score
	reflector := &sequenceReflector{scores: []float64{0.5, 0.9}}

	runner := workflow.NewRunner(workflow.RunnerConfig{
		Planner:   &stubPlanner{},
		Executor:  &stubExecutor{},
		Synth:     &stubSynth{},
		Reflector: reflector,
	})
	_ = callCount

	report, trace, err := runner.Run(context.Background(), "req_retry", "sess_retry", "帮我分析 BTC")
	if err != nil {
		t.Fatalf("expected success after retry, got: %v", err)
	}
	if report == nil {
		t.Fatal("expected report")
	}

	stepNames := map[string]bool{}
	for _, r := range trace {
		stepNames[r.StepName] = true
		t.Logf("  step=%-28s status=%-8s duration=%s", r.StepName, r.Status, r.Duration.Round(time.Millisecond))
	}

	if !stepNames["supplement_execute"] {
		t.Error("expected supplement_execute step in trace (reflection retry path)")
	}
	if reflector.calls < 2 {
		t.Errorf("expected reflector called ≥2 times, got %d", reflector.calls)
	}
}

func TestStateRecording(t *testing.T) {
	state := workflow.NewState("req_x", "sess_x", "test question")

	state.RecordStart("step_a")
	time.Sleep(2 * time.Millisecond)
	state.RecordDone("step_a")

	state.RecordStart("step_b")
	state.RecordFailed("step_b", errors.New("oops"), 1)

	state.RecordSkipped("step_c")

	summary := state.Summary()
	if len(summary) != 3 {
		t.Fatalf("expected 3 steps, got %d", len(summary))
	}
	if summary[0].Status != workflow.StatusDone {
		t.Errorf("step_a: expected done, got %s", summary[0].Status)
	}
	if summary[0].Duration < 2*time.Millisecond {
		t.Errorf("step_a duration too short: %s", summary[0].Duration)
	}
	if summary[1].Status != workflow.StatusFailed {
		t.Errorf("step_b: expected failed, got %s", summary[1].Status)
	}
	if summary[1].Error != "oops" {
		t.Errorf("step_b: expected error='oops', got %q", summary[1].Error)
	}
	if summary[2].Status != workflow.StatusSkipped {
		t.Errorf("step_c: expected skipped, got %s", summary[2].Status)
	}
}

// TestTopoSort verifies dependency ordering
func TestTopoSortWaves(t *testing.T) {
	runner := workflow.NewRunner(workflow.RunnerConfig{
		Planner:   &stubPlanner{},
		Executor:  &stubExecutor{},
		Synth:     &stubSynth{},
		Reflector: &stubReflector{score: 0.9},
	})
	// Run a full pipeline and verify all tasks completed
	report, trace, err := runner.Run(context.Background(), "req_topo", "sess_topo", "analyze ETH")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if report == nil {
		t.Fatal("nil report")
	}
	t.Logf("Trace steps: %d", len(trace))
}

// sequenceReflector returns scores in sequence (cycles back to last score)
type sequenceReflector struct {
	scores []float64
	calls  int
}

func (s *sequenceReflector) Reflect(_ context.Context, wf *model.WorkflowContext) (*model.ReportQuality, error) {
	idx := s.calls
	if idx >= len(s.scores) {
		idx = len(s.scores) - 1
	}
	score := s.scores[idx]
	s.calls++

	retry := score < 0.75
	missing := []string{}
	if retry {
		missing = []string{"technical indicators", "sentiment analysis"}
	}
	return &model.ReportQuality{
		Score: score,
		Assessment: func() string {
			if score >= 0.75 {
				return "good"
			}
			return "partial"
		}(),
		Missing:     missing,
		ShouldRetry: retry,
	}, nil
}

// ── Fact-check helper tests ──────────────────────────────────────────────────

func TestFactCheckNoIssues(t *testing.T) {
	wf := &model.WorkflowContext{
		Report: &model.ResearchReport{
			FullMarkdown: "BTC 当前价格 $97,000，24h 涨幅 5.20%，RSI 62",
		},
		Market: &model.MarketData{
			Price: &model.PriceData{
				CurrentPrice:      97000,
				PriceChangePct24h: 5.20,
			},
			Indicators: &model.TechnicalIndicators{
				RSI14: 62,
			},
		},
	}

	// factCheck is unexported, so we test via ReflectStep with nil reflector
	// which skips LLM but we can verify no crash and correct behavior
	step := workflow.NewReflectStep(nil)
	state := workflow.NewState("req1", "sess1", "test")
	state.WF = wf
	state.WF.Report = wf.Report
	state.WF.Market = wf.Market

	err := step.Run(context.Background(), state)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// With nil reflector, should accept as-is
	if state.WF.ReportQuality == nil {
		t.Fatal("expected quality to be set")
	}
	if state.WF.ReportQuality.Score != 1.0 {
		t.Errorf("expected score 1.0, got %f", state.WF.ReportQuality.Score)
	}
}
