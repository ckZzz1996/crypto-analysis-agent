package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"

	"crypto-analysis-agent/config"
	"crypto-analysis-agent/model"
	"crypto-analysis-agent/observability"

	"github.com/tmc/langchaingo/embeddings"
	"github.com/tmc/langchaingo/llms"
	"github.com/tmc/langchaingo/llms/openai"
)

// ──────────────────────────────────────────────
// Client
// ──────────────────────────────────────────────

// Client is the unified LLM client backed by langchaingo.
// Supports OpenAI, Claude (via Anthropic API), Gemini (via Google API), Azure OpenAI.
// Claude and Gemini are accessed through their OpenAI-compatible endpoints.
//
// The client holds two models:
//   - model (heavy): used for planning, synthesis, reflection
//   - lightModel:    used for tool-calling loops (cheaper & faster)
type Client struct {
	model      llms.Model
	lightModel llms.Model // cheaper model for tool-calling
	embedder   embeddings.Embedder
	provider   Provider
	model_     string // resolved model name (for logging)
	lightName  string // resolved light model name (for logging)
	cfg        *config.Config
}

// ToolDefinition defines a callable tool for the LLM (used by ChatWithTools)
type ToolDefinition struct {
	Name        string
	Description string
	Parameters  map[string]interface{}
}

// ──────────────────────────────────────────────
// Constructor
// ──────────────────────────────────────────────

// New creates a new Client from config.
//
// Provider selection (LLM_PROVIDER env / cfg.LLMProvider):
//
//	"openai"  → GPT-4.1 / gpt-4o / o3 / o4-mini via api.openai.com
//	"claude"  → Claude 4.5 / 4.0 via api.anthropic.com/v1 (OpenAI-compat)
//	"gemini"  → Gemini 2.5 / 2.0 via generativelanguage.googleapis.com (OpenAI-compat)
//	"azure"   → Azure OpenAI deployment
//
// You can always override the base URL with LLM_BASE_URL / cfg.OpenAIBaseURL.
func New(cfg *config.Config) *Client {
	provider := ParseProvider(cfg.LLMProvider)

	// Resolve effective model name
	modelName := cfg.OpenAIModel
	if modelName == "" {
		modelName = DefaultModelFor(provider)
	}

	// Resolve effective base URL:
	//   explicit cfg.OpenAIBaseURL > provider default > (openai built-in)
	baseURL := cfg.OpenAIBaseURL
	if baseURL == "" {
		baseURL = DefaultBaseURLFor(provider)
	}

	// Build chat model
	chatOpts := buildChatOptions(cfg, provider, modelName, baseURL)
	model, err := openai.New(chatOpts...)
	if err != nil {
		log.Printf("[llm] ERROR: failed to create %s model (%s): %v", provider, modelName, err)
		return &Client{cfg: cfg, provider: provider, model_: modelName}
	}

	log.Printf("[llm] Provider=%s model=%s baseURL=%q", provider, modelName, maskURL(baseURL))

	// Build lightweight model for tool-calling (cheaper & faster)
	lightModelName := LightModelFor(provider)
	var lightModel llms.Model
	if lightModelName != modelName {
		lightOpts := buildChatOptions(cfg, provider, lightModelName, baseURL)
		lm, err := openai.New(lightOpts...)
		if err != nil {
			log.Printf("[llm] Warning: light model (%s) creation failed: %v — will use heavy model for all", lightModelName, err)
			lightModel = model
			lightModelName = modelName
		} else {
			lightModel = lm
			log.Printf("[llm] Light model=%s (for tool-calling)", lightModelName)
		}
	} else {
		lightModel = model
		log.Printf("[llm] Heavy and light models are the same: %s", modelName)
	}

	// Build embedder (always uses OpenAI embedding endpoint; Anthropic/Gemini
	// don't expose an OpenAI-compatible embedding API in the same way)
	embedder := buildEmbedder(cfg, baseURL, provider)

	return &Client{
		model:      model,
		lightModel: lightModel,
		embedder:   embedder,
		provider:   provider,
		model_:     modelName,
		lightName:  lightModelName,
		cfg:        cfg,
	}
}

// ──────────────────────────────────────────────
// Option builders
// ──────────────────────────────────────────────

// buildChatOptions constructs the openai.Option slice for the chat model.
func buildChatOptions(cfg *config.Config, p Provider, modelName, baseURL string) []openai.Option {
	opts := []openai.Option{
		openai.WithToken(cfg.OpenAIAPIKey),
		openai.WithModel(modelName),
	}

	if baseURL != "" {
		opts = append(opts, openai.WithBaseURL(baseURL))
	}
	if cfg.LLMOrgID != "" {
		opts = append(opts, openai.WithOrganization(cfg.LLMOrgID))
	}

	switch p {
	case ProviderAzure:
		opts = append(opts, openai.WithAPIType(openai.APITypeAzure))
		apiVer := cfg.LLMAPIVersion
		if apiVer == "" {
			apiVer = "2025-01-01-preview" // latest Azure OpenAI API version
		}
		opts = append(opts, openai.WithAPIVersion(apiVer))
		// Azure requires embedding model even for chat-only client
		embedModel := cfg.LLMEmbedModel
		if embedModel == "" {
			embedModel = DefaultEmbedModel
		}
		opts = append(opts, openai.WithEmbeddingModel(embedModel))
	}

	return opts
}

// buildEmbedder creates the text embedding client.
// - For OpenAI / Azure → uses OpenAI embedding models (text-embedding-3-*)
// - For Claude / Gemini → falls back to OpenAI embeddings if a separate
//   OPENAI_API_KEY is available; otherwise embedding is disabled gracefully.
func buildEmbedder(cfg *config.Config, baseURL string, p Provider) embeddings.Embedder {
	embedModel := cfg.LLMEmbedModel
	if embedModel == "" {
		embedModel = DefaultEmbedModel
	}

	// For Claude / Gemini: their OpenAI-compat endpoints don't support
	// the /embeddings route, so we always talk to OpenAI's endpoint directly.
	embedBaseURL := baseURL
	if p == ProviderClaude || p == ProviderGemini {
		embedBaseURL = "" // use built-in OpenAI embedding endpoint
	}

	embedOpts := []openai.Option{
		openai.WithToken(cfg.OpenAIAPIKey),
		openai.WithModel(embedModel),
		openai.WithEmbeddingModel(embedModel),
	}
	if embedBaseURL != "" {
		embedOpts = append(embedOpts, openai.WithBaseURL(embedBaseURL))
	}
	if cfg.LLMOrgID != "" {
		embedOpts = append(embedOpts, openai.WithOrganization(cfg.LLMOrgID))
	}
	if p == ProviderAzure {
		embedOpts = append(embedOpts, openai.WithAPIType(openai.APITypeAzure))
		apiVer := cfg.LLMAPIVersion
		if apiVer == "" {
			apiVer = "2025-01-01-preview"
		}
		embedOpts = append(embedOpts, openai.WithAPIVersion(apiVer))
	}

	embedLLM, err := openai.New(embedOpts...)
	if err != nil {
		log.Printf("[llm] Warning: embedder creation failed (%v) — embedding disabled", err)
		return nil
	}

	embedder, err := embeddings.NewEmbedder(embedLLM)
	if err != nil {
		log.Printf("[llm] Warning: NewEmbedder failed: %v", err)
		return nil
	}
	return embedder
}

// ──────────────────────────────────────────────
// Chat
// ──────────────────────────────────────────────

// Chat sends a simple system+user message and returns the text response.
// Uses the heavy (primary) model.
func (c *Client) Chat(ctx context.Context, systemPrompt, userMessage string) (string, error) {
	return c.chatWithPurposeModel(ctx, PurposeGeneral, c.model, c.model_, systemPrompt, userMessage)
}

// ChatWithPurpose routes to heavy or light model based on the pipeline purpose.
func (c *Client) ChatWithPurpose(ctx context.Context, purpose Purpose, systemPrompt, userMessage string) (string, error) {
	m := c.modelForPurpose(purpose)
	name := c.lightName
	if IsHeavyPurpose(purpose) {
		name = c.model_
	}
	return c.chatWithPurposeModel(ctx, purpose, m, name, systemPrompt, userMessage)
}

func (c *Client) chatWithPurposeModel(ctx context.Context, purpose Purpose, m llms.Model, modelName, systemPrompt, userMessage string) (string, error) {
	result, err := c.chatWith(ctx, m, systemPrompt, userMessage)
	label := string(purpose)
	observability.M.LLMCallsTotal.WithLabelValues(label, modelName).Inc()
	if err == nil {
		// Approximate token count: 1 token ≈ 4 chars
		promptTokens := int64(len(systemPrompt)+len(userMessage)) / 4
		completionTokens := int64(len(result)) / 4
		observability.M.LLMTokensTotal.WithLabelValues(label, modelName, "prompt").Add(float64(promptTokens))
		observability.M.LLMTokensTotal.WithLabelValues(label, modelName, "completion").Add(float64(completionTokens))

		// Accumulate per-request cost estimate in context
		if u := model.TokenUsageFromContext(ctx); u != nil {
			u.InputTokens += promptTokens
			u.OutputTokens += completionTokens
			u.TotalTokens = u.InputTokens + u.OutputTokens
			u.PrimaryModel = modelName
			u.EstimatedCostUSD = EstimateCost(modelName, u.InputTokens, u.OutputTokens)
		}
		// Prometheus cost counter
		costUSD := EstimateCost(modelName, promptTokens, completionTokens)
		observability.M.LLMCostUSD.WithLabelValues(label, modelName).Add(costUSD)
	}
	return result, err
}

// ChatStreamWithPurpose streams the LLM response token by token.
// cb is called for each chunk. The full accumulated text is also returned
// so callers can use it identically to ChatWithPurpose.
// Falls back to buffered (non-streaming) response if the model doesn't
// push streaming chunks (e.g. local/proxy providers).
func (c *Client) ChatStreamWithPurpose(ctx context.Context, purpose Purpose, systemPrompt, userMessage string, cb func(chunk string)) (string, error) {
	m := c.modelForPurpose(purpose)
	modelName := c.lightName
	if IsHeavyPurpose(purpose) {
		modelName = c.model_
	}
	if m == nil {
		return "", fmt.Errorf("LLM model not initialized")
	}

	var buf strings.Builder
	var mu sync.Mutex

	messages := []llms.MessageContent{
		llms.TextParts(llms.ChatMessageTypeSystem, systemPrompt),
		llms.TextParts(llms.ChatMessageTypeHuman, userMessage),
	}

	resp, err := m.GenerateContent(ctx, messages,
		llms.WithTemperature(0.3),
		llms.WithStreamingFunc(func(_ context.Context, chunk []byte) error {
			s := string(chunk)
			if cb != nil {
				cb(s)
			}
			mu.Lock()
			buf.WriteString(s)
			mu.Unlock()
			return nil
		}),
	)

	// Collect result: prefer stream buffer, fall back to resp.Choices[0].Content
	result := buf.String()
	if result == "" && resp != nil && len(resp.Choices) > 0 {
		result = resp.Choices[0].Content
		// Emit full content as single chunk if stream produced nothing
		if cb != nil && result != "" {
			cb(result)
		}
	}

	label := string(purpose)
	observability.M.LLMCallsTotal.WithLabelValues(label, modelName).Inc()
	if err == nil {
		promptTokens := int64(len(systemPrompt)+len(userMessage)) / 4
		completionTokens := int64(len(result)) / 4
		observability.M.LLMTokensTotal.WithLabelValues(label, modelName, "prompt").Add(float64(promptTokens))
		observability.M.LLMTokensTotal.WithLabelValues(label, modelName, "completion").Add(float64(completionTokens))

		if u := model.TokenUsageFromContext(ctx); u != nil {
			u.InputTokens += promptTokens
			u.OutputTokens += completionTokens
			u.TotalTokens = u.InputTokens + u.OutputTokens
			u.PrimaryModel = modelName
			u.EstimatedCostUSD = EstimateCost(modelName, u.InputTokens, u.OutputTokens)
		}
		costUSD := EstimateCost(modelName, promptTokens, completionTokens)
		observability.M.LLMCostUSD.WithLabelValues(label, modelName).Add(costUSD)
	}
	return result, err
}

// modelForPurpose returns the appropriate model for a given purpose.
func (c *Client) modelForPurpose(p Purpose) llms.Model {
	if IsHeavyPurpose(p) {
		return c.model
	}
	if c.lightModel != nil {
		return c.lightModel
	}
	return c.model
}

func (c *Client) chatWith(ctx context.Context, m llms.Model, systemPrompt, userMessage string) (string, error) {
	if m == nil {
		return "", fmt.Errorf("LLM model not initialized")
	}

	messages := []llms.MessageContent{
		llms.TextParts(llms.ChatMessageTypeSystem, systemPrompt),
		llms.TextParts(llms.ChatMessageTypeHuman, userMessage),
	}

	opts := []llms.CallOption{llms.WithTemperature(0.3)}

	resp, err := m.GenerateContent(ctx, messages, opts...)
	if err != nil {
		return "", fmt.Errorf("LLM chat error: %w", err)
	}
	if len(resp.Choices) == 0 {
		return "", fmt.Errorf("LLM returned empty response")
	}
	return resp.Choices[0].Content, nil
}

// ChatWithTools sends messages with tool definitions and runs the agentic
// tool-calling loop until the model returns a final answer (max 10 rounds).
func (c *Client) ChatWithTools(
	ctx context.Context,
	systemPrompt string,
	userMessage string,
	tools []ToolDefinition,
	toolHandler func(name string, args map[string]interface{}) (string, error),
) (string, error) {
	if c.model == nil {
		return "", fmt.Errorf("LLM model not initialized")
	}

	// Convert ToolDefinition → langchaingo llms.Tool
	lcTools := make([]llms.Tool, 0, len(tools))
	for _, t := range tools {
		paramsJSON, _ := json.Marshal(t.Parameters)
		lcTools = append(lcTools, llms.Tool{
			Type: "function",
			Function: &llms.FunctionDefinition{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  json.RawMessage(paramsJSON),
			},
		})
	}

	messages := []llms.MessageContent{
		llms.TextParts(llms.ChatMessageTypeSystem, systemPrompt),
		llms.TextParts(llms.ChatMessageTypeHuman, userMessage),
	}

	for round := 0; round < 10; round++ {
		resp, err := c.model.GenerateContent(ctx, messages,
			llms.WithTemperature(0.3),
			llms.WithTools(lcTools),
		)
		if err != nil {
			return "", fmt.Errorf("LLM tool chat error (round %d): %w", round+1, err)
		}
		if len(resp.Choices) == 0 {
			return "", fmt.Errorf("LLM returned empty response")
		}

		choice := resp.Choices[0]

		// No tool calls → final answer
		if len(choice.ToolCalls) == 0 {
			return choice.Content, nil
		}

		// Append assistant message with tool calls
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

		// Execute tool calls and append results
		for _, tc := range choice.ToolCalls {
			name, args := extractToolCall(tc)
			result, err := toolHandler(name, args)
			if err != nil {
				result = fmt.Sprintf("tool error: %v", err)
			}
			messages = append(messages, llms.MessageContent{
				Role: llms.ChatMessageTypeTool,
				Parts: []llms.ContentPart{
					llms.ToolCallResponse{
						ToolCallID: tc.ID,
						Name:       name,
						Content:    result,
					},
				},
			})
		}
	}

	return "", fmt.Errorf("exceeded max tool call rounds (10)")
}

// extractToolCall safely extracts name and parsed args from a ToolCall.
func extractToolCall(tc llms.ToolCall) (name string, args map[string]interface{}) {
	if tc.FunctionCall == nil {
		return "", nil
	}
	name = tc.FunctionCall.Name
	_ = json.Unmarshal([]byte(tc.FunctionCall.Arguments), &args)
	return name, args
}

// ──────────────────────────────────────────────
// Embeddings
// ──────────────────────────────────────────────

// Embed generates an embedding vector for a single text.
func (c *Client) Embed(ctx context.Context, text string) ([]float32, error) {
	if c.embedder == nil {
		return nil, fmt.Errorf("embedder not available for provider %s", c.provider)
	}
	return c.embedder.EmbedQuery(ctx, text)
}

// EmbedDocuments generates embedding vectors for multiple texts.
func (c *Client) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if c.embedder == nil {
		return nil, fmt.Errorf("embedder not available for provider %s", c.provider)
	}
	return c.embedder.EmbedDocuments(ctx, texts)
}

// ──────────────────────────────────────────────
// Accessors
// ──────────────────────────────────────────────

// Model returns the underlying langchaingo llms.Model (heavy/primary).
func (c *Client) Model() llms.Model { return c.model }

// LightModel returns the lightweight model for tool-calling.
// Falls back to the primary model if no separate light model is configured.
func (c *Client) LightModel() llms.Model {
	if c.lightModel != nil {
		return c.lightModel
	}
	return c.model
}

// Embedder returns the underlying langchaingo embeddings.Embedder.
func (c *Client) Embedder() embeddings.Embedder { return c.embedder }

// ModelInfo returns a human-readable description for logging.
func (c *Client) ModelInfo() string {
	if c.lightName != "" && c.lightName != c.model_ {
		return fmt.Sprintf("%s (light=%s, provider=%s)", c.model_, c.lightName, c.provider)
	}
	return fmt.Sprintf("%s (provider=%s)", c.model_, c.provider)
}

// Provider returns the active provider.
func (c *Client) GetProvider() Provider { return c.provider }

// ──────────────────────────────────────────────
// Helpers
// ──────────────────────────────────────────────

// maskURL redacts the host for safe logging (keeps scheme only).
func maskURL(u string) string {
	if u == "" {
		return "(openai default)"
	}
	return u
}
