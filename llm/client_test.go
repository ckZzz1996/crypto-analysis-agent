package llm_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"crypto-analysis-agent/config"
	"crypto-analysis-agent/llm"
)

// ─── helpers ─────────────────────────────────────────────────────────────────

// mockServer returns a test HTTP server that always replies with a stock
// OpenAI-compatible chat completion response.
func mockServer(t *testing.T, content string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id": "chatcmpl-test", "object": "chat.completion",
			"model": "mock",
			"choices": []map[string]interface{}{
				{"index": 0, "message": map[string]interface{}{"role": "assistant", "content": content}, "finish_reason": "stop"},
			},
			"usage": map[string]interface{}{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	}))
}

// cfg builds a minimal config pointing at a mock server URL.
func cfg(provider, model, baseURL string) *config.Config {
	return &config.Config{
		OpenAIAPIKey:  "sk-test",
		LLMProvider:   provider,
		OpenAIModel:   model,
		OpenAIBaseURL: baseURL,
		LLMEmbedModel: llm.Embed3Small,
	}
}

// ─── Provider construction ────────────────────────────────────────────────────

func TestNewOpenAI(t *testing.T) {
	c := llm.New(cfg("openai", llm.GPT41, ""))
	if c == nil {
		t.Fatal("nil client")
	}
	if c.GetProvider() != llm.ProviderOpenAI {
		t.Errorf("want ProviderOpenAI, got %s", c.GetProvider())
	}
	t.Logf("✓ %s", c.ModelInfo())
}

func TestNewClaude(t *testing.T) {
	c := llm.New(cfg("claude", llm.Claude45Sonnet, ""))
	if c == nil {
		t.Fatal("nil client")
	}
	if c.GetProvider() != llm.ProviderClaude {
		t.Errorf("want ProviderClaude, got %s", c.GetProvider())
	}
	t.Logf("✓ %s", c.ModelInfo())
}

func TestNewGemini(t *testing.T) {
	c := llm.New(cfg("gemini", llm.Gemini25Flash, ""))
	if c == nil {
		t.Fatal("nil client")
	}
	if c.GetProvider() != llm.ProviderGemini {
		t.Errorf("want ProviderGemini, got %s", c.GetProvider())
	}
	t.Logf("✓ %s", c.ModelInfo())
}

func TestNewAzure(t *testing.T) {
	c := llm.New(&config.Config{
		OpenAIAPIKey:  "azure-key",
		LLMProvider:   "azure",
		OpenAIModel:   llm.GPT4o,
		OpenAIBaseURL: "https://myresource.openai.azure.com",
		LLMAPIVersion: "2025-01-01-preview",
		LLMEmbedModel: llm.Embed3Small,
	})
	if c == nil {
		t.Fatal("nil client")
	}
	if c.GetProvider() != llm.ProviderAzure {
		t.Errorf("want ProviderAzure, got %s", c.GetProvider())
	}
	t.Logf("✓ %s", c.ModelInfo())
}

// Unknown provider falls back to OpenAI
func TestNewUnknownProviderFallsBackToOpenAI(t *testing.T) {
	c := llm.New(cfg("whatever", "", ""))
	if c.GetProvider() != llm.ProviderOpenAI {
		t.Errorf("want ProviderOpenAI fallback, got %s", c.GetProvider())
	}
}

// ─── Custom base URL ─────────────────────────────────────────────────────────

func TestCustomBaseURL(t *testing.T) {
	urls := []struct{ provider, model, url string }{
		{"openai", llm.GPT41Mini, "https://my-openai-proxy.com/v1"},
		{"claude", llm.Claude4Sonnet, "https://my-claude-proxy.com/v1"},
		{"gemini", llm.Gemini20Flash, "https://my-gemini-proxy.com/v1beta/openai"},
		{"openai", llm.O4Mini, "http://localhost:11434/v1"}, // ollama-compatible
	}
	for _, u := range urls {
		t.Run(u.provider+"/"+u.model, func(t *testing.T) {
			c := llm.New(cfg(u.provider, u.model, u.url))
			if c == nil {
				t.Fatal("nil client")
			}
			t.Logf("✓ %s @ %s", c.ModelInfo(), u.url)
		})
	}
}

// ─── Default model selection ─────────────────────────────────────────────────

func TestDefaultModels(t *testing.T) {
	cases := []struct {
		provider  string
		wantModel string
	}{
		{"openai", llm.DefaultOpenAIModel},
		{"claude", llm.DefaultClaudeModel},
		{"gemini", llm.DefaultGeminiModel},
	}
	for _, tc := range cases {
		c := llm.New(cfg(tc.provider, "", "")) // empty model → uses default
		if !strings.Contains(c.ModelInfo(), tc.wantModel) {
			t.Errorf("provider=%s: want default model %q in ModelInfo %q", tc.provider, tc.wantModel, c.ModelInfo())
		}
		t.Logf("✓ provider=%s default=%s", tc.provider, tc.wantModel)
	}
}

// ─── Default base URLs ───────────────────────────────────────────────────────

func TestDefaultBaseURLs(t *testing.T) {
	if got := llm.DefaultBaseURLFor(llm.ProviderClaude); got != llm.AnthropicBaseURL {
		t.Errorf("claude base URL: want %s, got %s", llm.AnthropicBaseURL, got)
	}
	if got := llm.DefaultBaseURLFor(llm.ProviderGemini); got != llm.GeminiBaseURL {
		t.Errorf("gemini base URL: want %s, got %s", llm.GeminiBaseURL, got)
	}
	if got := llm.DefaultBaseURLFor(llm.ProviderOpenAI); got != "" {
		t.Errorf("openai base URL: want empty, got %s", got)
	}
}

// ─── Chat via mock server ─────────────────────────────────────────────────────

func TestChatOpenAI(t *testing.T) {
	srv := mockServer(t, "BTC looks bullish")
	defer srv.Close()

	c := llm.New(cfg("openai", llm.GPT41, srv.URL))
	resp, err := c.Chat(t.Context(), "You are an analyst", "analyze BTC")
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	if !strings.Contains(resp, "bullish") {
		t.Errorf("unexpected response: %s", resp)
	}
	t.Logf("✓ Chat response: %s", resp)
}

func TestChatClaude(t *testing.T) {
	srv := mockServer(t, "ETH fundamentals strong")
	defer srv.Close()

	// Claude via custom proxy pointing to mock server
	c := llm.New(cfg("claude", llm.Claude45Sonnet, srv.URL))
	resp, err := c.Chat(t.Context(), "You are an analyst", "analyze ETH")
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	if !strings.Contains(resp, "strong") {
		t.Errorf("unexpected response: %s", resp)
	}
	t.Logf("✓ Chat response: %s", resp)
}

func TestChatGemini(t *testing.T) {
	srv := mockServer(t, "SOL ecosystem growing")
	defer srv.Close()

	c := llm.New(cfg("gemini", llm.Gemini25Pro, srv.URL))
	resp, err := c.Chat(t.Context(), "You are an analyst", "analyze SOL")
	if err != nil {
		t.Fatalf("Chat failed: %v", err)
	}
	if !strings.Contains(resp, "growing") {
		t.Errorf("unexpected response: %s", resp)
	}
	t.Logf("✓ Chat response: %s", resp)
}

// ─── ModelInfo ───────────────────────────────────────────────────────────────

func TestModelInfo(t *testing.T) {
	cases := []struct {
		provider, model string
		wantProvider    string
	}{
		{"openai", llm.GPT41, "openai"},
		{"openai", llm.O3Mini, "openai"},
		{"openai", llm.O4Mini, "openai"},
		{"claude", llm.Claude45Sonnet, "claude"},
		{"claude", llm.Claude4Opus, "claude"},
		{"gemini", llm.Gemini25Pro, "gemini"},
		{"gemini", llm.Gemini20Flash, "gemini"},
	}
	for _, tc := range cases {
		c := llm.New(cfg(tc.provider, tc.model, ""))
		info := c.ModelInfo()
		if !strings.Contains(info, tc.wantProvider) {
			t.Errorf("model=%s: want %q in ModelInfo, got %q", tc.model, tc.wantProvider, info)
		}
		if !strings.Contains(info, tc.model) {
			t.Errorf("model=%s: expected model name in ModelInfo, got %q", tc.model, info)
		}
		t.Logf("✓ %s", info)
	}
}

// ─── Accessors ───────────────────────────────────────────────────────────────

func TestModelAccessor(t *testing.T) {
	c := llm.New(cfg("openai", llm.GPT41Mini, ""))
	if c.Model() == nil {
		t.Fatal("expected non-nil Model()")
	}
}

func TestEmbedderAccessor(t *testing.T) {
	c := llm.New(cfg("openai", llm.GPT41Mini, ""))
	if c.Embedder() == nil {
		t.Fatal("expected non-nil Embedder()")
	}
}

// Claude/Gemini embedder gracefully returns nil (no embedding endpoint)
func TestEmbedderNilForClaudeGemini(t *testing.T) {
	for _, p := range []string{"claude", "gemini"} {
		c := llm.New(cfg(p, "", ""))
		// Embedder may be nil (no OpenAI fallback key available in test)
		// but should NOT panic
		_ = c.Embedder()
		t.Logf("✓ provider=%s embedder=%v (nil is OK without OpenAI key)", p, c.Embedder())
	}
}

// ─── Model constants sanity check ────────────────────────────────────────────

func TestModelConstants(t *testing.T) {
	// OpenAI
	for _, m := range []string{llm.GPT41, llm.GPT41Mini, llm.GPT41Nano, llm.GPT4o, llm.GPT4oMini, llm.O3, llm.O3Mini, llm.O4Mini} {
		if m == "" {
			t.Errorf("empty OpenAI model constant")
		}
	}
	// Claude
	for _, m := range []string{llm.Claude45Sonnet, llm.Claude4Sonnet, llm.Claude4Opus, llm.Claude37Sonnet, llm.Claude35Sonnet} {
		if m == "" {
			t.Errorf("empty Claude model constant")
		}
	}
	// Gemini
	for _, m := range []string{llm.Gemini25Pro, llm.Gemini25Flash, llm.Gemini20Flash, llm.Gemini20FlashLite} {
		if m == "" {
			t.Errorf("empty Gemini model constant")
		}
	}
	t.Log("✓ all model constants non-empty")
}

// ─── Embed models ─────────────────────────────────────────────────────────────

func TestEmbedModelSelection(t *testing.T) {
	for _, m := range []string{"", llm.Embed3Small, llm.Embed3Large} {
		c := llm.New(&config.Config{OpenAIAPIKey: "sk-test", LLMProvider: "openai", LLMEmbedModel: m})
		if c == nil {
			t.Fatalf("nil client for embed model %q", m)
		}
	}
}
