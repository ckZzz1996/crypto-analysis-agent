package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/tmc/langchaingo/llms"

	llmclient "crypto-analysis-agent/llm"
	"crypto-analysis-agent/mcp"
	"crypto-analysis-agent/model"
	"crypto-analysis-agent/observability"
	"crypto-analysis-agent/prompt"
	"crypto-analysis-agent/tools"
)

// ReActAgent implements the ReAct (Reason + Act) loop with Reflection for a single SubTask.
//
// Uses langchaingo native function-calling instead of text-based parsing.
// Execution flow per cycle:
//  1. LLM picks a tool via function-calling (or returns text to finish)
//  2. Tool is executed; result appended as ToolMessage
//  3. Reflect  – triggered periodically or on consecutive errors
const (
	maxReActCycles  = 8 // max tool-call rounds per task
	reflectEveryN   = 3 // reflect after every N cycles
	reflectOnErrors = 2 // reflect after this many consecutive tool errors
)

type ReActAgent struct {
	llm        *llmclient.Client
	dispatcher tools.Dispatcher
	skills     mcp.SkillProvider
	prompts    *prompt.Registry // optional: versioned prompt overrides
}

func NewReActAgent(llmClient *llmclient.Client, dispatcher tools.Dispatcher) *ReActAgent {
	return &ReActAgent{llm: llmClient, dispatcher: dispatcher}
}

// WithSkills attaches a SkillProvider to the ReActAgent.
// When set, the agent injects task-type-appropriate domain skills into system prompts.
func (a *ReActAgent) WithSkills(sp mcp.SkillProvider) *ReActAgent {
	a.skills = sp
	return a
}

// WithPrompts attaches a PromptRegistry to the ReActAgent for versioned prompts.
func (a *ReActAgent) WithPrompts(reg *prompt.Registry) *ReActAgent {
	a.prompts = reg
	return a
}

// reactReflectionPrompt returns the inner-loop reflection system prompt.
func (a *ReActAgent) reactReflectionPrompt() string {
	if a.prompts != nil {
		if s := a.prompts.Get("react_reflection"); s != "" {
			return s
		}
	}
	return reflectionSystemPrompt
}

func (a *ReActAgent) Name() string { return "ReActAgent" }

// ──────────────────────────────────────────────
// Execute — main ReAct + Reflection loop (native function calling)
// ──────────────────────────────────────────────

func (a *ReActAgent) Execute(ctx context.Context, task model.SubTask, wf *model.WorkflowContext) (*model.AgentScratchpad, error) {
	ctx, span := observability.Start(ctx, "react.execute",
		"task_id", task.ID,
		"task_type", string(task.Type),
	)
	defer span.End()
	log.Printf("[ReAct] ── task=%s [%s] ─── %s", task.ID, task.Type, task.Description)

	pad := &model.AgentScratchpad{
		TaskID:      task.ID,
		Cycles:      make([]model.ThoughtActionObservation, 0, maxReActCycles),
		Reflections: make([]model.ReflectionRecord, 0),
	}

	// Build langchaingo tool definitions for the task's available tools
	lcTools := a.buildLCTools(task)

	// Build initial messages
	messages := []llms.MessageContent{
		llms.TextParts(llms.ChatMessageTypeSystem, a.buildSystemPrompt(task, wf)),
		llms.TextParts(llms.ChatMessageTypeHuman, a.buildInitialUserMessage(task, wf)),
	}

	strategyHint := ""
	consecutiveErrors := 0

	for cycle := 0; cycle < maxReActCycles; cycle++ {
		// Inject reflection strategy hint
		if strategyHint != "" && cycle > 0 {
			messages = append(messages, llms.TextParts(llms.ChatMessageTypeHuman,
				fmt.Sprintf("⚡ Revised strategy from self-reflection: %s\nContinue.", strategyHint)))
			strategyHint = ""
		}

		// Call LLM with tools
		callOpts := []llms.CallOption{llms.WithTemperature(0.3)}
		if len(lcTools) > 0 {
			callOpts = append(callOpts, llms.WithTools(lcTools))
		}

		// Use lightweight model for tool-calling loops (cheaper & faster)
		resp, err := a.llm.LightModel().GenerateContent(ctx, messages, callOpts...)
		if err != nil {
			return pad, fmt.Errorf("ReAct LLM error (cycle %d): %w", cycle+1, err)
		}
		if len(resp.Choices) == 0 {
			return pad, fmt.Errorf("ReAct LLM empty response (cycle %d)", cycle+1)
		}

		choice := resp.Choices[0]

		// ── No tool calls → LLM returned a final text answer ─────────
		if len(choice.ToolCalls) == 0 {
			finalAnswer := choice.Content

			// Extract optional next_tasks JSON block embedded in the answer.
			// Format: ```json_next_tasks\n[...]\n```
			cleanAnswer, nextTasks := extractNextTasks(finalAnswer)

			obs := model.Observation{
				TaskID:    task.ID,
				ToolName:  "finish",
				Output:    cleanAnswer,
				CreatedAt: time.Now(),
			}
			pad.Cycles = append(pad.Cycles, model.ThoughtActionObservation{
				Thought:     "LLM returned final answer (no tool call)",
				Action:      "finish",
				ActionInput: cleanAnswer,
				Observation: obs,
			})
			pad.Result = cleanAnswer
			pad.NextTasks = nextTasks
			pad.Done = true
			span.SetAttr("cycles", fmt.Sprintf("%d", cycle+1))
			span.SetAttr("reflections", fmt.Sprintf("%d", len(pad.Reflections)))
			if len(nextTasks) > 0 {
				log.Printf("[ReAct] task=%s DONE after %d cycle(s), %d next_task(s) queued",
					task.ID, cycle+1, len(nextTasks))
			} else {
				log.Printf("[ReAct] task=%s DONE after %d cycle(s), %d reflection(s)",
					task.ID, cycle+1, len(pad.Reflections))
			}
			return pad, nil
		}

		// ── Process each tool call ───────────────────────────────────
		// Append the assistant message with tool calls
		assistantParts := make([]llms.ContentPart, 0)
		if choice.Content != "" {
			assistantParts = append(assistantParts, llms.TextContent{Text: choice.Content})
		}
		for _, tc := range choice.ToolCalls {
			assistantParts = append(assistantParts, tc)
		}
		messages = append(messages, llms.MessageContent{
			Role:  llms.ChatMessageTypeAI,
			Parts: assistantParts,
		})

		for _, tc := range choice.ToolCalls {
			toolName, toolArgs := extractToolCall(tc)
			log.Printf("[ReAct] task=%s cycle=%d tool=%q", task.ID, cycle+1, toolName)

			// Inject symbol into args if not present
			if wf.Plan != nil {
				if _, ok := toolArgs["symbol"]; !ok {
					toolArgs["symbol"] = wf.Plan.Symbol
				}
			}

			obs := model.Observation{
				TaskID:    task.ID,
				ToolName:  toolName,
				Input:     fmt.Sprintf("%v", toolArgs),
				CreatedAt: time.Now(),
			}

			toolOutput, toolErr := a.dispatcher.Execute(ctx, toolName, toolArgs)
			if toolErr != nil {
				obs.Error = toolErr.Error()
				obs.Output = fmt.Sprintf("[tool error: %v]", toolErr)
				consecutiveErrors++
				log.Printf("[ReAct] task=%s tool=%s ERROR(%d): %v", task.ID, toolName, consecutiveErrors, toolErr)
			} else {
				obs.Output = truncate(toolOutput, 1200)
				consecutiveErrors = 0
				log.Printf("[ReAct] task=%s tool=%s OK len=%d", task.ID, toolName, len(toolOutput))
			}

			tao := model.ThoughtActionObservation{
				Thought:     choice.Content,
				Action:      toolName,
				ActionInput: fmt.Sprintf("%v", toolArgs),
				Observation: obs,
			}
			pad.Cycles = append(pad.Cycles, tao)

			// Append tool result message for multi-turn
			messages = append(messages, llms.MessageContent{
				Role: llms.ChatMessageTypeTool,
				Parts: []llms.ContentPart{
					llms.ToolCallResponse{
						ToolCallID: tc.ID,
						Name:       toolName,
						Content:    obs.Output,
					},
				},
			})
		}

		// ── Reflection trigger ───────────────────────────────────────
		shouldReflect := consecutiveErrors >= reflectOnErrors ||
			((cycle+1)%reflectEveryN == 0 && cycle+1 < maxReActCycles)

		if shouldReflect {
			ref, err := a.reflect(ctx, task, wf, pad)
			if err != nil {
				log.Printf("[ReAct] task=%s reflection error: %v (continuing)", task.ID, err)
			} else {
				pad.Reflections = append(pad.Reflections, *ref)
				strategyHint = ref.Strategy
				consecutiveErrors = 0
				log.Printf("[ReAct] task=%s REFLECT cycle=%d assessment=%s abort=%v",
					task.ID, cycle+1, ref.Assessment, ref.ShouldAbort)
				if ref.ShouldAbort {
					pad.Result = a.bestEffortResult(ctx, task, wf, pad)
					pad.Done = true
					log.Printf("[ReAct] task=%s early-stop by reflection (assessment=good)", task.ID)
					return pad, nil
				}
			}
		}

		// Early-stop: sufficient data collected (observation count ≥ tool count and no errors)
		if isSufficientData(task, pad) {
			log.Printf("[ReAct] task=%s early-stop: sufficient data after %d cycles", task.ID, cycle+1)
			pad.Result = a.bestEffortResult(ctx, task, wf, pad)
			pad.Done = true
			return pad, nil
		}
	}

	// Max cycles reached — final summary
	pad.Result = a.bestEffortResult(ctx, task, wf, pad)
	pad.Done = true
	log.Printf("[ReAct] task=%s max cycles reached (%d reflections)", task.ID, len(pad.Reflections))
	return pad, nil
}

// isSufficientData returns true when every tool listed in the task has at least
// one successful observation and there are no consecutive errors.
// This enables early-stop without waiting for max cycles.
func isSufficientData(task model.SubTask, pad *model.AgentScratchpad) bool {
	if len(task.Tools) == 0 || len(pad.Cycles) == 0 {
		return false
	}
	satisfied := make(map[string]bool, len(task.Tools))
	for _, tao := range pad.Cycles {
		if tao.Observation.Error == "" && tao.Action != "finish" {
			satisfied[tao.Action] = true
		}
	}
	for _, tool := range task.Tools {
		if !satisfied[tool] {
			return false
		}
	}
	return true
}

// ──────────────────────────────────────────────
// Tool definition builder
// ──────────────────────────────────────────────

// buildLCTools converts the task's tool names into langchaingo llms.Tool definitions.
func (a *ReActAgent) buildLCTools(task model.SubTask) []llms.Tool {
	if a.dispatcher == nil || len(task.Tools) == 0 {
		return nil
	}
	var result []llms.Tool
	for _, name := range task.Tools {
		t, ok := a.dispatcher.Get(name)
		if !ok {
			continue
		}
		result = append(result, tools.ToLLMTool(t))
	}
	return result
}

// ──────────────────────────────────────────────
// Reflection
// ──────────────────────────────────────────────

const reflectionSystemPrompt = `You are a self-critical research quality assessor.

Given a research scratchpad, evaluate the current progress and respond ONLY with valid JSON:
{
  "assessment": "good|partial|poor",
  "critique": "what is missing or wrong (1-2 sentences)",
  "strategy": "concrete revised plan for next steps (1-2 sentences)",
  "should_abort": false
}

Rules:
- "good"    → sufficient information found, set should_abort=true to finish early
- "partial" → some info found but gaps remain, provide revised strategy
- "poor"    → major issues (repeated errors, wrong tool, irrelevant results), change strategy
- should_abort=true only when: assessment="good" OR no tools available OR all tools exhausted`

func (a *ReActAgent) reflect(ctx context.Context, task model.SubTask, wf *model.WorkflowContext, pad *model.AgentScratchpad) (*model.ReflectionRecord, error) {
	log.Printf("[Reflection] task=%s cycles=%d errors_in_pad=%d", task.ID, len(pad.Cycles), countErrors(pad))

	scratchpadSummary := formatScratchpadForReflection(pad)

	planDisplay, planSymbol := "", ""
	if wf.Plan != nil {
		planDisplay = wf.Plan.DisplayName
		planSymbol = wf.Plan.Symbol
	}

	userMsg := fmt.Sprintf(
		"Task: %s\nAsset: %s (%s)\nCycles completed: %d\n\nScratchpad:\n%s",
		task.Description, planDisplay, planSymbol,
		len(pad.Cycles), scratchpadSummary,
	)

	resp, err := a.llm.Chat(ctx, a.reactReflectionPrompt(), userMsg)
	if err != nil {
		return nil, fmt.Errorf("reflection LLM error: %w", err)
	}

	jsonStr := extractJSON(resp)
	if jsonStr == "" {
		return nil, fmt.Errorf("reflection: no JSON in response: %s", truncate(resp, 100))
	}

	var ref model.ReflectionRecord
	if err := json.Unmarshal([]byte(jsonStr), &ref); err != nil {
		return nil, fmt.Errorf("reflection: parse error: %w", err)
	}
	ref.AfterCycle = len(pad.Cycles)
	return &ref, nil
}

// bestEffortResult asks the LLM to summarise whatever has been found so far.
func (a *ReActAgent) bestEffortResult(ctx context.Context, task model.SubTask, wf *model.WorkflowContext, pad *model.AgentScratchpad) string {
	scratchpad := formatScratchpadForReflection(pad)
	systemPrompt := a.buildSystemPrompt(task, wf)
	summary, err := a.llm.Chat(ctx, systemPrompt,
		fmt.Sprintf("Based on your research so far:\n%s\n\nProvide your complete final answer.", scratchpad))
	if err != nil {
		return fmt.Sprintf("[summary unavailable: %v]", err)
	}
	return summary
}

// ──────────────────────────────────────────────
// Prompt builders
// ──────────────────────────────────────────────

func (a *ReActAgent) buildSystemPrompt(task model.SubTask, wf *model.WorkflowContext) string {
	var sb strings.Builder
	sb.WriteString("You are a crypto investment research agent.\n\n")
	sb.WriteString("You have access to tools for gathering data. Use them to research the given task.\n")
	sb.WriteString("When you have sufficient information, return your complete final answer as plain text (no tool call).\n\n")

	// Inject domain skills based on task type
	if a.skills != nil {
		vars := map[string]string{"extra_context": ""}
		if wf.Plan != nil {
			vars["symbol"] = wf.Plan.Symbol
			vars["display_name"] = wf.Plan.DisplayName
			vars["symbol_a"] = wf.Plan.DisplayName
		}
		skillContent := a.skills.Resolve(string(task.Type), vars)
		if skillContent != "" {
			sb.WriteString("## Domain Expertise (Skills)\n\n")
			sb.WriteString(skillContent)
			sb.WriteString("\n\n")
		}
	}

	if wf.Plan != nil {
		sb.WriteString(fmt.Sprintf("Asset: %s (%s)\nFocus: %s\n", wf.Plan.DisplayName, wf.Plan.Symbol, wf.Plan.Focus))
	}
	sb.WriteString(fmt.Sprintf("Task: %s\n", task.Description))

	if wf.MemoryContext != "" {
		sb.WriteString("\nPrevious conversation context:\n")
		sb.WriteString(wf.MemoryContext)
	}
	if wf.RAGContext != "" {
		sb.WriteString("\nBackground knowledge:\n")
		sb.WriteString(truncate(wf.RAGContext, 2000))
	}

	// Instruct the agent to embed follow-up tasks inline — no extra LLM call needed.
	sb.WriteString(`

## Follow-up Tasks (optional)
If your findings reveal important leads that require additional data collection
(e.g. a price anomaly warrants on-chain analysis, or a news event warrants sentiment analysis),
append a JSON block at the END of your final answer using this exact format:

` + "```json_next_tasks" + `
[
  {
    "id": "t_new_1",
    "type": "data",
    "description": "Why this follow-up is needed",
    "tools": ["get_onchain_data"],
    "depends_on": [],
    "required": false,
    "timeout_sec": 120
  }
]
` + "```" + `

Available types: research, data, sentiment, rag, reason
Available tools: get_crypto_price, get_technical_analysis, search_crypto_news,
                 search_social_media, get_onchain_data, get_macro_indicators, rag_search

Omit the block entirely if no follow-up is needed.`)

	return sb.String()
}

func (a *ReActAgent) buildInitialUserMessage(task model.SubTask, wf *model.WorkflowContext) string {
	if wf.Plan != nil {
		return fmt.Sprintf("Begin researching: %s\nAsset: %s (%s)\nQuestion: %s",
			task.Description, wf.Plan.DisplayName, wf.Plan.Symbol, wf.Question)
	}
	return fmt.Sprintf("Begin researching: %s\nQuestion: %s", task.Description, wf.Question)
}

// ──────────────────────────────────────────────
// Tool call extractor
// ──────────────────────────────────────────────

// extractNextTasks parses an optional ```json_next_tasks ... ``` block from
// the LLM's final answer. Returns the cleaned answer (block removed) and the
// parsed tasks. If no block is present or parsing fails, returns the original
// answer unchanged and nil tasks.
func extractNextTasks(answer string) (string, []model.SubTask) {
	const open = "```json_next_tasks"
	const close = "```"

	start := strings.Index(answer, open)
	if start == -1 {
		return answer, nil
	}
	afterOpen := start + len(open)
	end := strings.Index(answer[afterOpen:], close)
	if end == -1 {
		return answer, nil
	}
	jsonStr := strings.TrimSpace(answer[afterOpen : afterOpen+end])

	var tasks []model.SubTask
	if err := json.Unmarshal([]byte(jsonStr), &tasks); err != nil {
		log.Printf("[ReAct] extractNextTasks: parse error (ignoring): %v", err)
		return answer, nil
	}

	// Remove the block from the displayed answer
	clean := strings.TrimSpace(answer[:start] + answer[afterOpen+end+len(close):])
	return clean, tasks
}

func extractToolCall(tc llms.ToolCall) (string, map[string]interface{}) {
	if tc.FunctionCall == nil {
		return "", nil
	}
	name := tc.FunctionCall.Name
	args := make(map[string]interface{})
	_ = json.Unmarshal([]byte(tc.FunctionCall.Arguments), &args)
	return name, args
}

// ──────────────────────────────────────────────
// Formatting helpers
// ──────────────────────────────────────────────

func formatTAO(tao model.ThoughtActionObservation) string {
	return fmt.Sprintf("Thought: %s\nAction: %s\nAction Input: %s\nObservation: %s\n\n",
		tao.Thought, tao.Action, tao.ActionInput, tao.Observation.Output)
}

func formatScratchpadForReflection(pad *model.AgentScratchpad) string {
	var sb strings.Builder
	for i, tao := range pad.Cycles {
		sb.WriteString(fmt.Sprintf("[Cycle %d]\n", i+1))
		sb.WriteString(formatTAO(tao))
	}
	for _, ref := range pad.Reflections {
		sb.WriteString(fmt.Sprintf("[Reflection after cycle %d] assessment=%s\n  critique: %s\n  strategy: %s\n\n",
			ref.AfterCycle, ref.Assessment, ref.Critique, ref.Strategy))
	}
	return sb.String()
}

func countErrors(pad *model.AgentScratchpad) int {
	n := 0
	for _, tao := range pad.Cycles {
		if tao.Observation.Error != "" {
			n++
		}
	}
	return n
}

func truncate(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "…"
}
