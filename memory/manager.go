package memory

import (
	"context"
	"crypto/md5"
	"fmt"
	"log"
	"strings"
	"time"

	redisc "github.com/redis/go-redis/v9"

	"crypto-analysis-agent/config"
	inframysql "crypto-analysis-agent/infra/mysql"
	infraredis "crypto-analysis-agent/infra/redis"
	"crypto-analysis-agent/model"
)

// Manager is the unified memory interface used by the Orchestrator.
// It wraps ShortTermMemory (Redis) and LongTermMemory (MySQL) together.
type Manager struct {
	Short *ShortTermMemory
	Long  *LongTermMemory
}

// NewManager initialises both memory backends via infra constructors.
// Either backend failing is non-fatal — callers receive a partial Manager.
func NewManager(cfg *config.Config) *Manager {
	m := &Manager{}

	rdb, err := infraredis.New(cfg)
	if err != nil {
		log.Printf("[memory] Redis unavailable, short-term memory disabled: %v", err)
	} else {
		m.Short = newShortTermMemory(rdb.Underlying())
	}

	db, err := inframysql.New(cfg)
	if err != nil {
		log.Printf("[memory] MySQL unavailable, long-term memory disabled: %v", err)
	} else {
		m.Long = newLongTermMemory(db)
	}

	return m
}

// RedisClient returns the underlying *redis.Client, or nil if Redis is unavailable.
// Used by ResilientDispatcher for distributed rate limiting.
func (m *Manager) RedisClient() *redisc.Client {
	if m.Short == nil {
		return nil
	}
	return m.Short.rdb
}

// Close shuts down both backends gracefully
func (m *Manager) Close() {
	if m.Short != nil {
		if err := m.Short.Close(); err != nil {
			log.Printf("[memory] Redis close error: %v", err)
		}
	}
	if m.Long != nil {
		if err := m.Long.Close(); err != nil {
			log.Printf("[memory] MySQL close error: %v", err)
		}
	}
}

// ──────────────────────────────────────────────────────────
// Pre-run: load context to inject into Orchestrator
// ──────────────────────────────────────────────────────────

// LoadContext builds a memory context string to inject into the report prompt.
// It combines:
//  1. Short-term: recent conversation turns (Redis)
//  2. Long-term: past analyses for the same symbol + symbol insight (MySQL)
func (m *Manager) LoadContext(ctx context.Context, sessionID, symbol string) *MemoryContext {
	mc := &MemoryContext{SessionID: sessionID, Symbol: symbol}

	// 1. Short-term: conversation history
	if m.Short != nil {
		mc.ConversationContext = m.Short.GetRecentContext(ctx, sessionID, 6)
	}

	// 2. Long-term: symbol insight
	if m.Long != nil {
		insight, err := m.Long.GetSymbolInsight(ctx, symbol)
		if err == nil && insight != nil {
			mc.SymbolInsight = formatSymbolInsight(insight)
		}

		// Long-term: last 3 analyses for this symbol
		history, err := m.Long.GetAnalysisHistory(ctx, symbol, 3)
		if err == nil && len(history) > 0 {
			mc.PastAnalyses = formatAnalysisHistory(history)
		}

		// Long-term: recent timeseries data points for trend context
		tsData, err := m.Long.GetRecentTimeseries(ctx, symbol, 7)
		if err == nil && len(tsData) > 0 {
			mc.TrendContext = formatTimeseries(tsData)
		}
	}

	return mc
}

// ──────────────────────────────────────────────────────────
// Post-run: persist results
// ──────────────────────────────────────────────────────────

// SaveResult persists the completed analysis to both memory layers.
func (m *Manager) SaveResult(ctx context.Context, sessionID string, report *model.ResearchReport) {
	sentiment := ""
	price := 0.0
	if report.Sentiment != nil {
		sentiment = report.Sentiment.OverallSentiment
	}
	if report.MarketData != nil && report.MarketData.Price != nil {
		price = report.MarketData.Price.CurrentPrice
	}

	// ── Short-term: append user question + assistant summary to session ──
	if m.Short != nil {
		userMsg := ConversationMessage{
			Role:      "user",
			Content:   report.Question,
			Symbol:    report.Symbol,
			CreatedAt: time.Now(),
		}
		_ = m.Short.AppendMessage(ctx, sessionID, userMsg)

		// Store a brief assistant summary (not the full markdown)
		summary := report.Conclusion
		if summary == "" {
			summary = truncateStr(report.FullMarkdown, 500)
		}
		assistantMsg := ConversationMessage{
			Role:      "assistant",
			Content:   summary,
			Symbol:    report.Symbol,
			CreatedAt: time.Now(),
		}
		_ = m.Short.AppendMessage(ctx, sessionID, assistantMsg)

		// Cache the price
		if report.MarketData != nil && report.MarketData.Price != nil {
			_ = m.Short.CachePrice(ctx, report.Symbol, report.MarketData.Price)
		}

		// Store last symbol in session meta
		_ = m.Short.SetSessionMeta(ctx, sessionID, "last_symbol", report.Symbol)
		_ = m.Short.SetSessionMeta(ctx, sessionID, "last_question", report.Question)
	}

	// ── Long-term: persist full analysis record ──
	if m.Long != nil {
		record := &AnalysisRecord{
			SessionID:    sessionID,
			RequestID:    fmt.Sprintf("req_%d", time.Now().UnixNano()),
			Symbol:       report.Symbol,
			DisplayName:  report.DisplayName,
			Question:     report.Question,
			Sentiment:    sentiment,
			PriceAtTime:  price,
			Conclusion:   report.Conclusion,
			FullMarkdown: report.FullMarkdown,
		}
		if err := m.Long.SaveAnalysis(ctx, record); err != nil {
			log.Printf("[memory] Warning: failed to save analysis record: %v", err)
		}

		// Update symbol-level insight
		if err := m.Long.UpsertSymbolInsight(ctx, report.Symbol, report.DisplayName, sentiment, price); err != nil {
			log.Printf("[memory] Warning: failed to upsert symbol insight: %v", err)
		}

		// Append timeseries data point for trend tracking
		ts := &SymbolTimeseries{
			Symbol:     report.Symbol,
			RecordedAt: time.Now(),
			Price:      price,
			Sentiment:  sentiment,
		}
		if report.MarketData != nil && report.MarketData.Indicators != nil {
			ind := report.MarketData.Indicators
			ts.RSI = ind.RSI14
			ts.MA7 = ind.MA7
			ts.MA30 = ind.MA30
		}
		if report.MarketData != nil && report.MarketData.Price != nil {
			ts.PctChange24 = report.MarketData.Price.PriceChangePct24h
		}
		if err := m.Long.SaveTimeseries(ctx, ts); err != nil {
			log.Printf("[memory] Warning: failed to save timeseries: %v", err)
		}

		// Update session summary
		lastSymbol := report.Symbol
		history, _ := m.Long.GetSessionHistory(ctx, sessionID)
		symbolSet := map[string]bool{lastSymbol: true}
		for _, r := range history {
			symbolSet[r.Symbol] = true
		}
		symbols := make([]string, 0, len(symbolSet))
		for s := range symbolSet {
			symbols = append(symbols, s)
		}
		if err := m.Long.UpsertSessionSummary(ctx, sessionID, strings.Join(symbols, ","), "", len(history)+1); err != nil {
			log.Printf("[memory] Warning: failed to upsert session summary: %v", err)
		}
	}
}

// ──────────────────────────────────────────────────────────
// Cache helpers
// ──────────────────────────────────────────────────────────

// GetCachedPrice fetches a price from Redis cache (nil = miss)
func (m *Manager) GetCachedPrice(ctx context.Context, symbol string) *model.PriceData {
	if m.Short == nil {
		return nil
	}
	return m.Short.GetCachedPrice(ctx, symbol)
}

// QuestionHash returns a short hash of a question for cache keying
func QuestionHash(q string) string {
	return fmt.Sprintf("%x", md5.Sum([]byte(strings.ToLower(strings.TrimSpace(q)))))[:8]
}

// GetCachedAnalysis fetches a cached analysis result (nil = miss)
func (m *Manager) GetCachedAnalysis(ctx context.Context, symbol, question string) *model.ResearchReport {
	if m.Short == nil {
		return nil
	}
	return m.Short.GetCachedAnalysis(ctx, symbol, QuestionHash(question))
}

// CacheAnalysis stores an analysis result in Redis
func (m *Manager) CacheAnalysis(ctx context.Context, symbol, question string, report *model.ResearchReport) {
	if m.Short == nil {
		return
	}
	_ = m.Short.CacheAnalysis(ctx, symbol, QuestionHash(question), report)
}

// ──────────────────────────────────────────────────────────
// MemoryContext — injected into Orchestrator WorkflowContext
// ──────────────────────────────────────────────────────────

// MemoryContext holds pre-loaded memory to inject into analysis prompts
type MemoryContext struct {
	SessionID           string
	Symbol              string
	ConversationContext string // recent turns from Redis
	SymbolInsight       string // aggregated historical data from MySQL
	PastAnalyses        string // last N analyses from MySQL
	TrendContext        string // recent timeseries data points from MySQL
}

// ToPromptString formats the memory context for LLM injection
func (mc *MemoryContext) ToPromptString() string {
	if mc == nil {
		return ""
	}
	var parts []string
	if mc.ConversationContext != "" {
		parts = append(parts, mc.ConversationContext)
	}
	if mc.SymbolInsight != "" {
		parts = append(parts, mc.SymbolInsight)
	}
	if mc.PastAnalyses != "" {
		parts = append(parts, mc.PastAnalyses)
	}
	if mc.TrendContext != "" {
		parts = append(parts, mc.TrendContext)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "\n\n")
}

// ──────────────────────────────────────────────────────────
// Formatting helpers
// ──────────────────────────────────────────────────────────

func formatSymbolInsight(i *SymbolInsight) string {
	total := i.BullishCount + i.BearishCount + i.NeutralCount
	if total == 0 {
		return ""
	}
	bullPct := float64(i.BullishCount) / float64(total) * 100
	bearPct := float64(i.BearishCount) / float64(total) * 100
	return fmt.Sprintf(
		"=== %s 历史分析记忆 ===\n"+
			"历史分析次数: %d 次\n"+
			"历史情绪分布: 看涨 %.0f%% | 看跌 %.0f%% | 中性 %.0f%%\n"+
			"上次分析价格: $%.2f\n"+
			"上次情绪: %s\n"+
			"上次分析时间: %s",
		i.DisplayName, i.AnalysisCount,
		bullPct, bearPct, 100-bullPct-bearPct,
		i.LastPrice, i.LastSentiment,
		i.LastAnalysedAt.Format("2006-01-02 15:04"),
	)
}

func formatAnalysisHistory(records []AnalysisRecord) string {
	if len(records) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("=== 近期分析记录 ===\n")
	for _, r := range records {
		sb.WriteString(fmt.Sprintf(
			"[%s] 问题: %s | 情绪: %s | 价格: $%.2f\n结论: %s\n\n",
			r.CreatedAt.Format("2006-01-02"),
			truncateStr(r.Question, 80),
			r.Sentiment,
			r.PriceAtTime,
			truncateStr(r.Conclusion, 200),
		))
	}
	return sb.String()
}

func truncateStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

// formatTimeseries produces a compact trend summary from recent timeseries data.
func formatTimeseries(records []SymbolTimeseries) string {
	if len(records) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("=== 近期趋势数据 ===\n")
	sb.WriteString("日期       | 价格         | 24h变化   | RSI   | 情绪\n")
	for _, r := range records {
		dir := "+"
		if r.PctChange24 < 0 {
			dir = ""
		}
		sb.WriteString(fmt.Sprintf("%-10s | $%-10.0f | %s%.1f%%   | %.1f  | %s\n",
			r.RecordedAt.Format("01-02 15:04"),
			r.Price, dir, r.PctChange24, r.RSI, r.Sentiment))
	}
	return sb.String()
}
