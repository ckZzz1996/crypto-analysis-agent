package config

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
)

// Config holds all application configuration
type Config struct {
	// ── LLM ─────────────────────────────────────────────────────────────────
	// [必填] LLM API Key。缺失则启动时 Validate() 直接报错终止。
	OpenAIAPIKey string

	// [可选] 自定义 base URL，用于代理、兼容 OpenAI 协议的第三方服务（如 Azure、本地 Ollama）。
	// 留空则使用各 provider 默认地址。
	OpenAIBaseURL string

	// [可选] 模型名称。留空自动选择当前 provider 的默认最新模型。
	OpenAIModel string

	// [可选] LLM provider："openai" | "claude" | "gemini" | "azure"。默认 "openai"。
	LLMProvider string

	// [可选] OpenAI Organization ID，仅 openai provider 需要。
	LLMOrgID string

	// [可选] Azure API 版本，仅 azure provider 需要（如 "2024-02-01"）。
	LLMAPIVersion string

	// [可选] Embedding 模型名称。留空默认 "text-embedding-3-small"。
	// RAG 向量化时使用，Milvus 不可用时此配置无意义。
	LLMEmbedModel string

	// ── 外部数据 API ─────────────────────────────────────────────────────────
	// [可选] NewsAPI Key（https://newsapi.org）。
	// 留空时自动降级到 CryptoPanic 公开接口（无需 key，但条目更少）。
	NewsAPIKey string

	// [可选] CoinGecko API Key。
	// 留空仍可正常请求，但受免费限速（每分钟 10-30 次），高频使用建议填写。
	CoinGeckoAPIKey string

	// [可选] CoinGecko Base URL。默认 https://api.coingecko.com/api/v3，
	// 企业版或代理时可覆盖。
	CoinGeckoBaseURL string

	// [可选] Twitter v2 Bearer Token（https://developer.twitter.com）。
	// 留空则 search_social_media 工具跳过 Twitter，只从 Reddit 公开接口获取数据。
	TwitterBearerToken string

	// [可选] Reddit OAuth2 凭证，目前代码使用 Reddit 公开 JSON 接口，无需 OAuth，此字段暂未使用。
	RedditClientID     string
	RedditClientSecret string

	// [可选] CryptoPanic API Key（https://cryptopanic.com/developers/api）。
	// 留空时使用 CryptoPanic 公开接口（限速更严），NewsAPIKey 优先于此。
	CryptoPanicAPIKey string

	// ── Milvus（RAG 向量库）────────────────────────────────────────────────
	// [可选] Milvus 连接地址，默认 localhost:19530。
	// Milvus 不可用时 RAG 功能自动禁用，不影响主流程运行。
	MilvusAddr string

	// [可选] 向量集合名称，默认 "crypto_knowledge"。
	MilvusCollection string

	// [可选] Milvus 认证用户名/密码，开源版默认不需要。
	MilvusUsername string
	MilvusPassword string

	// ── Redis（短期记忆）────────────────────────────────────────────────────
	// [可选] Redis 连接地址，默认 localhost:6379。
	// Redis 不可用时会话历史和分析缓存自动禁用，主流程仍可运行（每次请求重新分析）。
	RedisAddr     string
	RedisPassword string
	RedisDB       int

	// ── MySQL（长期记忆）────────────────────────────────────────────────────
	// [可选] MySQL DSN。
	// 不可用时历史分析记录和情绪统计自动禁用，主流程仍可运行。
	MySQLDSN string

	// ── RAG Optimizations ────────────────────────────────────────────────────
	// [可选] 向量检索最低相似度阈值 (0-1)，低于此分数的结果将被过滤。默认 0.70。
	RAGScoreThreshold float64

	// [可选] 是否启用 HyDE（Hypothetical Document Embeddings）。
	// 先由 LLM 生成假设性答案，再用答案 embedding 检索，提升召回质量。默认 true。
	RAGHyDE bool

	// [可选] 是否启用 Multi-Query + RRF 融合检索。
	// 对查询生成多个变体分别检索，用 Reciprocal Rank Fusion 合并排名。默认 true。
	RAGMultiQuery bool

	// [可选] 是否启用 LLM 精排（Reranking）。
	// RRF 之后用轻量 LLM 对候选文档逐一打分，按分数重排。默认 false（有额外 LLM 开销）。
	RAGRerank bool

	// [可选] 是否启用上下文压缩（Contextual Compression）。
	// 用 LLM 从每个检索块中提取与问题直接相关的句子，减少下游 context 噪声。默认 false。
	RAGContextualCompression bool

	// [可选] 语义分块大小（字符数）。0 = 不分块，直接存整篇文档。建议长文档设为 600。默认 0。
	RAGChunkSize int

	// [可选] 分块重叠字符数，防止块边界截断语义。默认 100。
	RAGChunkOverlap int

	// ── HTTP Server ──────────────────────────────────────────────────────────
	// [必填] 监听端口，默认 8080。Validate() 会检查此项。
	ServerPort string

	// [可选] Gin 运行模式："debug" | "release"，默认 "debug"。
	ServerMode string
}

var cfg *Config

// Load reads configuration from environment variables (and optional .env file)
func Load() *Config {
	// Try to load .env file (ignore error if it doesn't exist)
	if err := godotenv.Load(); err != nil {
		log.Println("[config] No .env file found, reading from environment")
	}

	redisDB, _ := strconv.Atoi(getEnv("REDIS_DB", "0"))
	ragChunkSize, _ := strconv.Atoi(getEnv("RAG_CHUNK_SIZE", "0"))
	ragChunkOverlap, _ := strconv.Atoi(getEnv("RAG_CHUNK_OVERLAP", "100"))

	cfg = &Config{
		// LLM — base
		OpenAIAPIKey:  getEnv("OPENAI_API_KEY", ""),
		OpenAIBaseURL: getEnv("OPENAI_BASE_URL", ""),
		OpenAIModel:   getEnv("OPENAI_MODEL", "gpt-5.1"),

		// LLM — extended
		LLMProvider:   getEnv("LLM_PROVIDER", "openai"),
		LLMOrgID:      getEnv("LLM_ORG_ID", ""),
		LLMAPIVersion: getEnv("LLM_API_VERSION", ""),
		LLMEmbedModel: getEnv("LLM_EMBED_MODEL", "text-embedding-3-small"),

		// External APIs
		NewsAPIKey:         getEnv("NEWS_API_KEY", ""),
		CoinGeckoAPIKey:    getEnv("COINGECKO_API_KEY", ""),
		CoinGeckoBaseURL:   getEnv("COINGECKO_BASE_URL", "https://api.coingecko.com/api/v3"),
		TwitterBearerToken: getEnv("TWITTER_BEARER_TOKEN", ""),
		RedditClientID:     getEnv("REDDIT_CLIENT_ID", ""),
		RedditClientSecret: getEnv("REDDIT_CLIENT_SECRET", ""),
		CryptoPanicAPIKey:  getEnv("CRYPTOPANIC_API_KEY", ""),

		// Milvus
		MilvusAddr:       getEnv("MILVUS_ADDR", "localhost:19530"),
		MilvusCollection: getEnv("MILVUS_COLLECTION", "crypto_knowledge"),
		MilvusUsername:   getEnv("MILVUS_USERNAME", ""),
		MilvusPassword:   getEnv("MILVUS_PASSWORD", ""),

		// Redis
		RedisAddr:     getEnv("REDIS_ADDR", "localhost:6379"),
		RedisPassword: getEnv("REDIS_PASSWORD", ""),
		RedisDB:       redisDB,

		// MySQL
		MySQLDSN: getEnv("MYSQL_DSN", "root:password@tcp(localhost:3306)/stocks_agent?charset=utf8mb4&parseTime=True&loc=Local"),

		// RAG Optimizations
		RAGScoreThreshold:     getEnvFloat("RAG_SCORE_THRESHOLD", 0.70),
		RAGHyDE:              getEnvBool("RAG_HYDE", true),
		RAGMultiQuery:        getEnvBool("RAG_MULTI_QUERY", true),
		RAGRerank:            getEnvBool("RAG_RERANK", false),
		RAGContextualCompression: getEnvBool("RAG_CONTEXTUAL_COMPRESSION", false),
		RAGChunkSize:         ragChunkSize,
		RAGChunkOverlap:      ragChunkOverlap,

		// Server
		ServerPort: getEnv("SERVER_PORT", "8080"),
		ServerMode: getEnv("SERVER_MODE", "debug"),
	}

	return cfg
}

// Get returns the current config (must call Load first)
func Get() *Config {
	if cfg == nil {
		return Load()
	}
	return cfg
}

// Validate checks that required configuration is present and returns
// an error listing all missing fields. Call at startup for fail-fast.
func (c *Config) Validate() error {
	var missing []string
	if c.OpenAIAPIKey == "" {
		missing = append(missing, "OPENAI_API_KEY")
	}
	if c.ServerPort == "" {
		missing = append(missing, "SERVER_PORT")
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required config: %s", strings.Join(missing, ", "))
	}
	return nil
}

// Warnings returns non-fatal configuration warnings about degraded functionality.
// These do NOT prevent startup; they just indicate reduced capability.
func (c *Config) Warnings() []string {
	var warns []string
	if c.NewsAPIKey == "" && c.CryptoPanicAPIKey == "" {
		warns = append(warns, "NEWS_API_KEY and CRYPTOPANIC_API_KEY both unset — news tool falling back to CryptoPanic public endpoint (rate-limited, fewer results)")
	}
	if c.TwitterBearerToken == "" {
		warns = append(warns, "TWITTER_BEARER_TOKEN not set — search_social_media tool will only use Reddit public API")
	}
	if c.CoinGeckoAPIKey == "" {
		warns = append(warns, "COINGECKO_API_KEY not set — price/technical tools subject to free-tier rate limit (~30 req/min)")
	}
	if c.RedisAddr == "" || c.RedisAddr == "localhost:6379" {
		// only warn if Redis is actually unreachable — connection attempt happens at runtime
	}
	if c.MilvusAddr == "" {
		warns = append(warns, "MILVUS_ADDR not set — RAG knowledge base disabled")
	}
	return warns
}

func getEnv(key, defaultValue string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return defaultValue
}

func getEnvFloat(key string, defaultValue float64) float64 {
	if val := os.Getenv(key); val != "" {
		if f, err := strconv.ParseFloat(val, 64); err == nil {
			return f
		}
	}
	return defaultValue
}

func getEnvBool(key string, defaultValue bool) bool {
	if val := os.Getenv(key); val != "" {
		if b, err := strconv.ParseBool(val); err == nil {
			return b
		}
	}
	return defaultValue
}

func getEnvInt(key string, defaultValue int) int {
	if val := os.Getenv(key); val != "" {
		if i, err := strconv.Atoi(val); err == nil {
			return i
		}
	}
	return defaultValue
}
