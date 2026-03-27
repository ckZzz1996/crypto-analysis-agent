package memory

import (
	"context"

	redisc "github.com/redis/go-redis/v9"

	infraredis "crypto-analysis-agent/infra/redis"
	"crypto-analysis-agent/model"
)

// ConversationMessage re-exports the type from infra/redis so existing callers
// in this package and in memory/manager.go don't need to change their imports.
type ConversationMessage = infraredis.ConversationMessage

// ShortTermMemory manages ephemeral state in Redis.
// It is a thin adapter over infra/redis — all Redis key and serialisation
// logic lives in that package; this struct exists purely as a named handle
// that other memory-package code can hold a pointer to.
type ShortTermMemory struct {
	rdb *redisc.Client
}

// NewShortTermMemory creates a Redis-backed short-term memory.
// Connection and Ping are handled by infra/redis.New; callers should use
// memory.NewManager which calls that constructor.
func newShortTermMemory(rdb *redisc.Client) *ShortTermMemory {
	return &ShortTermMemory{rdb: rdb}
}

func (m *ShortTermMemory) Close() error { return m.rdb.Close() }

// ── Conversation history ──────────────────────────────────────────────────────

func (m *ShortTermMemory) AppendMessage(ctx context.Context, sessionID string, msg ConversationMessage) error {
	return infraredis.AppendMessage(ctx, m.rdb, sessionID, msg)
}

func (m *ShortTermMemory) GetHistory(ctx context.Context, sessionID string) ([]ConversationMessage, error) {
	return infraredis.GetHistory(ctx, m.rdb, sessionID)
}

func (m *ShortTermMemory) GetRecentContext(ctx context.Context, sessionID string, lastN int) string {
	return infraredis.GetRecentContext(ctx, m.rdb, sessionID, lastN)
}

func (m *ShortTermMemory) ClearSession(ctx context.Context, sessionID string) error {
	return infraredis.ClearSession(ctx, m.rdb, sessionID)
}

// ── Session metadata ──────────────────────────────────────────────────────────

func (m *ShortTermMemory) SetSessionMeta(ctx context.Context, sessionID, field, value string) error {
	return infraredis.SetSessionMeta(ctx, m.rdb, sessionID, field, value)
}

func (m *ShortTermMemory) GetSessionMeta(ctx context.Context, sessionID, field string) string {
	return infraredis.GetSessionMeta(ctx, m.rdb, sessionID, field)
}

// ── Price cache ───────────────────────────────────────────────────────────────

func (m *ShortTermMemory) CachePrice(ctx context.Context, symbol string, price *model.PriceData) error {
	return infraredis.CachePrice(ctx, m.rdb, symbol, price)
}

func (m *ShortTermMemory) GetCachedPrice(ctx context.Context, symbol string) *model.PriceData {
	return infraredis.GetCachedPrice(ctx, m.rdb, symbol)
}

// ── Analysis cache ────────────────────────────────────────────────────────────

func (m *ShortTermMemory) CacheAnalysis(ctx context.Context, symbol, questionHash string, report *model.ResearchReport) error {
	return infraredis.CacheAnalysis(ctx, m.rdb, symbol, questionHash, report)
}

func (m *ShortTermMemory) GetCachedAnalysis(ctx context.Context, symbol, questionHash string) *model.ResearchReport {
	return infraredis.GetCachedAnalysis(ctx, m.rdb, symbol, questionHash)
}
