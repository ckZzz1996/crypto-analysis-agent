package llm

// ──────────────────────────────────────────────────────────────────────────────
// Provider constants
// ──────────────────────────────────────────────────────────────────────────────

// Provider identifies the LLM backend.
// Set via LLM_PROVIDER in .env (default: "openai").
type Provider string

const (
	ProviderOpenAI Provider = "openai"
	ProviderClaude Provider = "claude"
	ProviderGemini Provider = "gemini"
	ProviderAzure  Provider = "azure"
)

// ──────────────────────────────────────────────────────────────────────────────
// GPT — OpenAI  (only latest, no legacy)
// ──────────────────────────────────────────────────────────────────────────────

const (
	// GPT-4.1 series
	GPT41     = "gpt-4.1"
	GPT41Mini = "gpt-4.1-mini"
	GPT41Nano = "gpt-4.1-nano"

	// GPT-4o series
	GPT4o     = "gpt-4o"
	GPT4oMini = "gpt-4o-mini"

	// o-series reasoning models
	O3     = "o3"
	O3Mini = "o3-mini"
	O4Mini = "o4-mini"

	// Default OpenAI model
	DefaultOpenAIModel = GPT41
)

// ──────────────────────────────────────────────────────────────────────────────
// Claude — Anthropic  (claude-4.5+ only)
// ──────────────────────────────────────────────────────────────────────────────

const (
	// Claude 4.x series
	Claude45Sonnet = "claude-sonnet-4-5" // claude-4.5 sonnet
	Claude4Sonnet  = "claude-sonnet-4-0" // claude-4.0 sonnet
	Claude4Opus    = "claude-opus-4-0"   // claude-4.0 opus

	// Claude 3.7 / 3.5 (still widely used, keep for compat)
	Claude37Sonnet = "claude-3-7-sonnet-20250219"
	Claude35Sonnet = "claude-3-5-sonnet-20241022"

	// Default Claude model
	DefaultClaudeModel = Claude45Sonnet

	// Anthropic OpenAI-compatible base URL
	AnthropicBaseURL = "https://api.anthropic.com/v1"
)

// ──────────────────────────────────────────────────────────────────────────────
// Gemini — Google  (gemini-2.0+ only)
// ──────────────────────────────────────────────────────────────────────────────

const (
	// Gemini 2.5
	Gemini25Pro   = "gemini-2.5-pro"
	Gemini25Flash = "gemini-2.5-flash"

	// Gemini 2.0
	Gemini20Flash     = "gemini-2.0-flash"
	Gemini20FlashLite = "gemini-2.0-flash-lite"

	// Default Gemini model
	DefaultGeminiModel = Gemini25Flash

	// Google Gemini OpenAI-compatible base URL
	GeminiBaseURL = "https://generativelanguage.googleapis.com/v1beta/openai"
)

// ──────────────────────────────────────────────────────────────────────────────
// Embedding models
// ──────────────────────────────────────────────────────────────────────────────

const (
	// OpenAI embeddings
	Embed3Small = "text-embedding-3-small" // dim=1536, fast & cheap
	Embed3Large = "text-embedding-3-large" // dim=3072, most accurate

	// Default
	DefaultEmbedModel = Embed3Small
)

// ──────────────────────────────────────────────────────────────────────────────
// providerDefaults maps each provider to its default model & base URL
// ──────────────────────────────────────────────────────────────────────────────

type providerDefault struct {
	model   string
	baseURL string // empty = use official OpenAI endpoint
}

var providerDefaults = map[Provider]providerDefault{
	ProviderOpenAI: {model: DefaultOpenAIModel, baseURL: ""},
	ProviderClaude: {model: DefaultClaudeModel, baseURL: AnthropicBaseURL},
	ProviderGemini: {model: DefaultGeminiModel, baseURL: GeminiBaseURL},
	ProviderAzure:  {model: GPT4o, baseURL: ""},
}

// DefaultModelFor returns the default model name for a given provider.
func DefaultModelFor(p Provider) string {
	if d, ok := providerDefaults[p]; ok {
		return d.model
	}
	return DefaultOpenAIModel
}

// DefaultBaseURLFor returns the official base URL for a provider (empty = OpenAI default).
func DefaultBaseURLFor(p Provider) string {
	if d, ok := providerDefaults[p]; ok {
		return d.baseURL
	}
	return ""
}

// ──────────────────────────────────────────────────────────────────────────────
// Purpose-based model routing
//
// Different pipeline stages have different needs:
//   - Planning / Synthesis / Reflection → need strong reasoning → heavy model
//   - ReAct tool-calling loops         → just pick tool + fill args → light model
//
// ChatWithPurpose routes to the appropriate model automatically.
// ──────────────────────────────────────────────────────────────────────────────

// Purpose identifies the pipeline stage for model routing.
type Purpose string

const (
	PurposePlan      Purpose = "planning"     // Plan-and-Solve: strong reasoning
	PurposeToolCall  Purpose = "tool_calling" // ReAct tool loops: lightweight
	PurposeSynthesis Purpose = "synthesis"    // Report generation: strong
	PurposeReflect   Purpose = "reflection"   // Quality evaluation: strong
	PurposeGeneral   Purpose = "general"      // Default fallback
)

// LightModelFor returns the lightweight (cheaper/faster) model for a provider.
// Used for tool-calling and simple tasks.
func LightModelFor(p Provider) string {
	switch p {
	case ProviderOpenAI:
		return GPT4oMini
	case ProviderClaude:
		return Claude4Sonnet // lighter than 4.5
	case ProviderGemini:
		return Gemini25Flash
	case ProviderAzure:
		return GPT4oMini
	default:
		return GPT4oMini
	}
}

// IsHeavyPurpose returns true if the purpose requires the full (heavy) model.
func IsHeavyPurpose(p Purpose) bool {
	switch p {
	case PurposePlan, PurposeSynthesis, PurposeReflect:
		return true
	default:
		return false
	}
}

// ParseProvider converts a string to a Provider, defaulting to OpenAI.
func ParseProvider(s string) Provider {
	switch Provider(s) {
	case ProviderClaude:
		return ProviderClaude
	case ProviderGemini:
		return ProviderGemini
	case ProviderAzure:
		return ProviderAzure
	default:
		return ProviderOpenAI
	}
}
