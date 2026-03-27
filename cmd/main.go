package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"crypto-analysis-agent/agent"
	"crypto-analysis-agent/api"
	"crypto-analysis-agent/config"
	inframilvus "crypto-analysis-agent/infra/milvus"
	"crypto-analysis-agent/llm"
	"crypto-analysis-agent/mcp"
	"crypto-analysis-agent/memory"
	"crypto-analysis-agent/prompt"
	"crypto-analysis-agent/rag"
	"crypto-analysis-agent/routing"
	"crypto-analysis-agent/tools"
)

func main() {
	// ── Load Config ──────────────────────────────────────────
	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		log.Fatalf("[main] Configuration error: %v", err)
	}
	for _, w := range cfg.Warnings() {
		log.Printf("[main] Warning: %s", w)
	}
	log.Printf("[main] Starting crypto-analysis-agent | model=%s | port=%s", cfg.OpenAIModel, cfg.ServerPort)

	// ── LLM Client (langchaingo) ─────────────────────────────
	llmClient := llm.New(cfg)
	log.Printf("[main] LLM client initialized: %s", llmClient.ModelInfo())

	// ── MCP Tools ────────────────────────────────────────────
	priceTool := tools.NewPriceTool(cfg)
	newsTool := tools.NewNewsTool(cfg)
	twitterTool := tools.NewTwitterTool(cfg)
	technicalTool := tools.NewTechnicalTool(cfg, priceTool)
	onchainTool := tools.NewOnchainTool()
	macroTool := tools.NewMacroTool()

	mcpServer := mcp.NewServer()
	mcpServer.Register(priceTool)
	mcpServer.Register(newsTool)
	mcpServer.Register(twitterTool)
	mcpServer.Register(technicalTool)
	mcpServer.Register(onchainTool)
	mcpServer.Register(macroTool)

	mcpClient := mcp.NewClient(mcpServer)
	_ = mcpClient // available for tool-calling agents

	log.Printf("[main] MCP tools registered: %d tools", mcpServer.Count())

	// ── Skills (prompt templates) ────────────────────────────
	// Load domain skills from mcp/skills/*.md files
	if err := mcpServer.Skills.LoadSkillsFromDir("mcp/skills"); err != nil {
		log.Printf("[main] Warning: skills dir load failed: %v (skills disabled)", err)
	}
	log.Printf("[main] Skills registered: %d skills", mcpServer.Skills.Count())

	// ── Memory (Redis + MySQL) ───────────────────────────────
	memManager := memory.NewManager(cfg)
	defer memManager.Close()

	// ── RAG / Milvus ─────────────────────────────────────────
	var knowledgeBase *rag.KnowledgeBase
	var vectorStore *rag.VectorStore
	milvusClient, err := inframilvus.New(cfg)
	if err != nil {
		log.Printf("[main] Warning: Milvus unavailable, RAG disabled: %v", err)
	} else {
		vectorStore = rag.NewVectorStore(milvusClient, llmClient)

		// Attach Redis embedding cache if available (avoids repeated embed API calls)
		if redisForEmbed := memManager.RedisClient(); redisForEmbed != nil {
			vectorStore = vectorStore.WithEmbedCache(redisForEmbed)
			log.Printf("[main] RAG: Redis embedding cache enabled")
		}

		// RAG 的 LLM 调用走轻量模型（HyDE/扩展/精排/压缩），降低成本
		ragLLMFn := func(ctx context.Context, prompt string) (string, error) {
			return llmClient.ChatWithPurpose(ctx, llm.PurposeToolCall,
				"You are a concise crypto expert assistant.", prompt)
		}

		knowledgeBase = rag.NewKnowledgeBase(vectorStore,
			rag.WithLLMFn(ragLLMFn),
			rag.WithRAGOptConfig(rag.RAGOptConfig{
				ScoreThreshold:        float32(cfg.RAGScoreThreshold),
				HyDE:                  cfg.RAGHyDE,
				MultiQuery:            cfg.RAGMultiQuery,
				Rerank:                cfg.RAGRerank,
				ContextualCompression: cfg.RAGContextualCompression,
				ChunkSize:             cfg.RAGChunkSize,
				ChunkOverlap:          cfg.RAGChunkOverlap,
			}),
		)
		log.Printf("[main] RAG 优化: HyDE=%v MultiQ=%v Rerank=%v Compress=%v Chunk=%d Threshold=%.2f",
			cfg.RAGHyDE, cfg.RAGMultiQuery, cfg.RAGRerank,
			cfg.RAGContextualCompression, cfg.RAGChunkSize, cfg.RAGScoreThreshold)
		// Initialize knowledge base in background (non-blocking)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := knowledgeBase.Initialize(ctx); err != nil {
				log.Printf("[main] Warning: Knowledge base initialization failed: %v", err)
			}
		}()
	}

	// ── Agents ───────────────────────────────────────────────
	ragTool := tools.NewRAGTool(knowledgeBase)
	baseDispatcher := tools.NewToolDispatcher(priceTool, newsTool, twitterTool, technicalTool, ragTool, onchainTool, macroTool)
	mcpServer.Register(ragTool)

	// Wrap with resilience: per-tool circuit breaker + rate limiter + fallback
	dispatcher := tools.NewResilientDispatcher(baseDispatcher, memManager.RedisClient()).
		WithFallback("search_crypto_news", func(ctx context.Context, args map[string]interface{}) (string, error) {
			// Fallback: return a minimal result indicating degraded mode
			symbol, _ := args["symbol"].(string)
			return `{"total":0,"items":[],"note":"news service temporarily unavailable for ` + symbol + `"}`, nil
		}).
		WithFallback("search_social_media", func(ctx context.Context, args map[string]interface{}) (string, error) {
			return `[]`, nil
		})

	// ── Prompt Registry (versioned YAML prompts) ─────────────────
	promptRegistry := prompt.NewRegistry()
	if err := promptRegistry.LoadDir("prompt/prompts"); err != nil {
		log.Printf("[main] Warning: prompt registry load failed: %v (using hardcoded prompts)", err)
	} else {
		log.Printf("[main] Prompt registry: %d prompt(s) loaded", len(promptRegistry.List()))
	}

	// ── Semantic Router (intent classifier) ──────────────────────
	intentRouter := routing.NewRouter(llmClient)
	log.Printf("[main] Semantic router: enabled (lightweight LLM intent classification)")

	orchestrator := agent.NewOrchestrator(agent.OrchestratorConfig{
		LLM:            llmClient,
		Tools:          dispatcher,
		KB:             knowledgeBase,
		Memory:         memManager,
		Skills:         mcpServer.Skills,
		Router:         intentRouter,
		PromptRegistry: promptRegistry,
	})

	// ── Gin HTTP Server ──────────────────────────────────────
	gin.SetMode(cfg.ServerMode)
	r := gin.New()
	r.Use(gin.Logger())
	r.Use(gin.Recovery())
	r.Use(corsMiddleware())

	handler := api.NewHandler(orchestrator, memManager).
		WithResilientDispatcher(dispatcher).
		WithPromptRegistry(promptRegistry)
	handler.RegisterRoutes(r)

	log.Printf("[main] Metrics: http://localhost:%s/metrics", cfg.ServerPort)
	log.Printf("[main] Grafana:  http://localhost:3000  (admin/admin)")
	log.Printf("[main] Prometheus: http://localhost:9090")

	srv := &http.Server{
		Addr:         ":" + cfg.ServerPort,
		Handler:      r,
		ReadTimeout:  5 * time.Minute,
		WriteTimeout: 5 * time.Minute,
		IdleTimeout:  60 * time.Second,
	}

	// Start server in goroutine
	go func() {
		log.Printf("[main] Server listening on http://localhost:%s", cfg.ServerPort)
		log.Printf("[main] API endpoint: POST http://localhost:%s/api/v1/analyze", cfg.ServerPort)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[main] Server error: %v", err)
		}
	}()

	// ── Graceful Shutdown ────────────────────────────────────
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("[main] Shutting down server...")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		log.Fatalf("[main] Server forced to shutdown: %v", err)
	}
	if vectorStore != nil {
		vectorStore.Close()
	}
	log.Println("[main] Server exited cleanly")
}

func corsMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Access-Control-Allow-Origin", "*")
		c.Header("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}
		c.Next()
	}
}
