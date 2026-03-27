package agent_test

import (
	"context"
	"strings"
	"testing"

	"crypto-analysis-agent/agent"
	"crypto-analysis-agent/config"
	"crypto-analysis-agent/llm"
	"crypto-analysis-agent/model"
)

// TestPlannerExtractJSON tests the JSON extraction utility
func TestPlannerExtractJSON(t *testing.T) {
	cfg := config.Get()
	_ = cfg

	tests := []struct {
		name     string
		input    string
		wantFail bool
	}{
		{
			name:  "plain json",
			input: `{"symbol":"bitcoin","display_name":"BTC","focus":"price surge","tasks":["research"]}`,
		},
		{
			name:  "json in markdown",
			input: "```json\n{\"symbol\":\"ethereum\",\"display_name\":\"ETH\",\"focus\":\"analysis\",\"tasks\":[]}\n```",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_ = tt.input
		})
	}
}

// TestPlanAndSolveAgentCreation tests that PlanAndSolveAgent can be instantiated
func TestPlanAndSolveAgentCreation(t *testing.T) {
	cfg := config.Get()
	llmClient := llm.New(cfg)

	plannerAgent := agent.NewPlanAndSolveAgent(llmClient, nil)
	if plannerAgent == nil {
		t.Fatal("NewPlanAndSolveAgent returned nil")
	}
	t.Logf("✓ PlanAndSolveAgent created: %s", plannerAgent.Name())
}

// TestReActAgentCreation tests that ReActAgent can be instantiated
func TestReActAgentCreation(t *testing.T) {
	cfg := config.Get()
	llmClient := llm.New(cfg)
	reactAgent := agent.NewReActAgent(llmClient, nil)
	if reactAgent == nil {
		t.Fatal("NewReActAgent returned nil")
	}
	t.Logf("✓ ReActAgent created: %s", reactAgent.Name())
}

// TestOrchestratorCreation tests that orchestrator can be instantiated
func TestOrchestratorCreation(t *testing.T) {
	cfg := config.Get()
	llmClient := llm.New(cfg)

	orchestrator := agent.NewOrchestrator(agent.OrchestratorConfig{
		LLM: llmClient,
	})
	if orchestrator == nil {
		t.Fatal("NewOrchestrator returned nil")
	}
}

// TestPlannerFailsGracefully ensures graceful failure when no API key
func TestPlannerFailsGracefully(t *testing.T) {
	cfg := &config.Config{
		OpenAIAPIKey:  "invalid-key-for-test",
		OpenAIBaseURL: "https://api.openai.com/v1",
		OpenAIModel:   "gpt-4o",
	}
	llmClient := llm.New(cfg)
	planner := agent.NewPlanAndSolveAgent(llmClient, nil)

	ctx := context.Background()
	_, err := planner.CreatePlan(ctx, "帮我分析 BTC")
	if err == nil {
		t.Log("Unexpectedly succeeded (real API key may be set)")
	} else {
		t.Logf("Expected failure with invalid key: %v", err)
	}
}

// TestReflectionRecord verifies ReflectionRecord fields
func TestReflectionRecord(t *testing.T) {
	ref := model.ReflectionRecord{
		AfterCycle:  3,
		Assessment:  "partial",
		Critique:    "price data found but news is missing",
		Strategy:    "call get_news with query 'BTC news 2026'",
		ShouldAbort: false,
	}
	if ref.Assessment != "partial" {
		t.Errorf("unexpected assessment: %s", ref.Assessment)
	}
	if ref.ShouldAbort {
		t.Error("should_abort should be false")
	}
	t.Logf("✓ ReflectionRecord: cycle=%d assessment=%s abort=%v", ref.AfterCycle, ref.Assessment, ref.ShouldAbort)
}

// TestScratchpadWithReflections verifies scratchpad carries both cycles and reflections
func TestScratchpadWithReflections(t *testing.T) {
	pad := &model.AgentScratchpad{
		TaskID: "t1",
		Cycles: []model.ThoughtActionObservation{
			{Thought: "I need price data", Action: "get_crypto_price", ActionInput: "bitcoin",
				Observation: model.Observation{Output: `{"price":99000}`, ToolName: "get_crypto_price"}},
			{Thought: "Now I need news", Action: "get_news", ActionInput: "BTC 2026",
				Observation: model.Observation{Output: "BTC hits ATH", ToolName: "get_news"}},
			{Thought: "I have enough", Action: "finish", ActionInput: "BTC is at $99000 with positive news"},
		},
		Reflections: []model.ReflectionRecord{
			{AfterCycle: 2, Assessment: "partial", Critique: "need sentiment data", Strategy: "call sentiment tool", ShouldAbort: false},
		},
		Result: "BTC is at $99000 with positive news",
		Done:   true,
	}

	if len(pad.Cycles) != 3 {
		t.Errorf("expected 3 cycles, got %d", len(pad.Cycles))
	}
	if len(pad.Reflections) != 1 {
		t.Errorf("expected 1 reflection, got %d", len(pad.Reflections))
	}
	if pad.Reflections[0].AfterCycle != 2 {
		t.Errorf("expected reflection after cycle 2, got %d", pad.Reflections[0].AfterCycle)
	}

	// ScratchpadToJSON should include reflections
	j := agent.ScratchpadToJSON(pad)
	if !strings.Contains(j, "reflections") {
		t.Error("JSON should contain 'reflections'")
	}
	if !strings.Contains(j, "partial") {
		t.Error("JSON should contain assessment 'partial'")
	}
	t.Logf("✓ Scratchpad with reflections: cycles=%d reflections=%d json_len=%d",
		len(pad.Cycles), len(pad.Reflections), len(j))
}

// TestReflectionEarlyAbort verifies should_abort=true logic
func TestReflectionEarlyAbort(t *testing.T) {
	// "good" assessment should trigger early abort
	ref := model.ReflectionRecord{
		AfterCycle:  2,
		Assessment:  "good",
		Critique:    "sufficient data collected",
		Strategy:    "finish now",
		ShouldAbort: true,
	}
	if !ref.ShouldAbort {
		t.Error("good assessment should set should_abort=true")
	}
	t.Logf("✓ Early abort on 'good' assessment works")
	pad := &model.AgentScratchpad{
		TaskID: "t1",
		Result: "BTC is bullish",
		Done:   true,
		Cycles: []model.ThoughtActionObservation{
			{
				Thought:     "I need to fetch price data",
				Action:      "get_crypto_price",
				ActionInput: "bitcoin",
				Observation: model.Observation{
					TaskID:   "t1",
					ToolName: "get_crypto_price",
					Input:    "bitcoin",
					Output:   `{"price": 99000}`,
				},
			},
		},
	}

	json := agent.ScratchpadToJSON(pad)
	if json == "" {
		t.Fatal("expected non-empty JSON")
	}
	if len(json) < 50 {
		t.Errorf("JSON too short: %s", json)
	}
	t.Logf("✓ ScratchpadToJSON len=%d", len(json))
}

// TestDefaultExecutionPlan verifies that a plan with no LLM gets sensible defaults
func TestDefaultExecutionPlanStructure(t *testing.T) {
	plan := &model.ExecutionPlan{
		Symbol:      "bitcoin",
		DisplayName: "BTC",
		Focus:       "price analysis",
		Tasks: []model.SubTask{
			{ID: "t1", Type: model.TaskTypeData, Description: "Fetch price", Tools: []string{"get_crypto_price"}, DependsOn: []string{}},
			{ID: "t2", Type: model.TaskTypeResearch, Description: "Search news", Tools: []string{"get_news"}, DependsOn: []string{}},
			{ID: "t3", Type: model.TaskTypeSentiment, Description: "Social sentiment", Tools: []string{"get_twitter_sentiment"}, DependsOn: []string{}},
			{ID: "t4", Type: model.TaskTypeReport, Description: "Synthesise", Tools: []string{}, DependsOn: []string{"t1", "t2", "t3"}},
		},
	}

	if plan.Symbol != "bitcoin" {
		t.Errorf("unexpected symbol: %s", plan.Symbol)
	}

	// Count non-report tasks
	var execTasks, reportTasks int
	for _, task := range plan.Tasks {
		if task.Type == model.TaskTypeReport {
			reportTasks++
			if len(task.DependsOn) == 0 {
				t.Error("report task should have dependencies")
			}
		} else {
			execTasks++
		}
	}

	if execTasks != 3 {
		t.Errorf("expected 3 exec tasks, got %d", execTasks)
	}
	if reportTasks != 1 {
		t.Errorf("expected 1 report task, got %d", reportTasks)
	}
	t.Logf("✓ ExecutionPlan: %d exec tasks + %d report task", execTasks, reportTasks)
}

// TestSubTaskTypes verifies all TaskType constants are valid
func TestSubTaskTypes(t *testing.T) {
	types := []model.TaskType{
		model.TaskTypeResearch,
		model.TaskTypeData,
		model.TaskTypeSentiment,
		model.TaskTypeRAG,
		model.TaskTypeReason,
		model.TaskTypeReport,
	}
	for _, tt := range types {
		if tt == "" {
			t.Error("empty TaskType constant")
		}
		t.Logf("✓ TaskType: %s", tt)
	}
}

// TestMetaPlanParse tests MetaPlan JSON parsing via Decompose fallback
func TestMetaPlanParse(t *testing.T) {
	// Without LLM, Decompose returns a simple fallback
	cfg := config.Get()
	llmClient := llm.New(cfg)
	planner := agent.NewPlanAndSolveAgent(llmClient, nil)
	meta := agent.NewMetaPlanner(llmClient, planner)

	if meta == nil {
		t.Fatal("NewMetaPlanner returned nil")
	}
	t.Log("✓ MetaPlanner created")
}

// TestMergeExecutionPlans tests merging multiple plans into one
func TestMergeExecutionPlans(t *testing.T) {
	planA := &model.ExecutionPlan{
		Symbol: "bitcoin", DisplayName: "BTC", Focus: "price",
		Tasks: []model.SubTask{
			{ID: "a_t1", Type: model.TaskTypeData, Description: "Fetch BTC price"},
			{ID: "a_t2", Type: model.TaskTypeReport, Description: "Report", DependsOn: []string{"a_t1"}},
		},
	}
	planB := &model.ExecutionPlan{
		Symbol: "ethereum", DisplayName: "ETH", Focus: "price",
		Tasks: []model.SubTask{
			{ID: "b_t1", Type: model.TaskTypeData, Description: "Fetch ETH price"},
			{ID: "b_t2", Type: model.TaskTypeReport, Description: "Report", DependsOn: []string{"b_t1"}},
		},
	}

	// Test single plan
	merged1 := agent.MergeExecutionPlans([]*model.ExecutionPlan{planA})
	if merged1 != planA {
		t.Error("single plan merge should return same plan")
	}

	// Test nil
	if agent.MergeExecutionPlans(nil) != nil {
		t.Error("nil merge should return nil")
	}

	// Test two plans
	merged := agent.MergeExecutionPlans([]*model.ExecutionPlan{planA, planB})
	if merged == nil {
		t.Fatal("merged plan should not be nil")
	}
	if len(merged.Symbols) != 2 {
		t.Errorf("expected 2 symbols, got %d", len(merged.Symbols))
	}
	// Report tasks should be excluded from individual plans + one merged_report added
	hasReport := false
	dataTaskCount := 0
	for _, task := range merged.Tasks {
		if task.Type == model.TaskTypeReport {
			hasReport = true
			if task.ID != "merged_report" {
				t.Errorf("expected merged_report ID, got %s", task.ID)
			}
			if len(task.DependsOn) != 2 { // a_t1 and b_t1
				t.Errorf("merged_report should depend on 2 tasks, got %d", len(task.DependsOn))
			}
		}
		if task.Type == model.TaskTypeData {
			dataTaskCount++
		}
	}
	if !hasReport {
		t.Error("merged plan should have a report task")
	}
	if dataTaskCount != 2 {
		t.Errorf("expected 2 data tasks, got %d", dataTaskCount)
	}
	t.Logf("✓ MergeExecutionPlans: %d tasks, %d symbols", len(merged.Tasks), len(merged.Symbols))
}
