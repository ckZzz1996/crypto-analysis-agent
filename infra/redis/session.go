package redis

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"crypto-analysis-agent/model"
)

const (
	// SessionTTL is the TTL for conversation history keys.
	SessionTTL = 2 * time.Hour
	// PriceCacheTTL is the TTL for cached price data.
	PriceCacheTTL = 5 * time.Minute
	// AnalysisCacheTTL is the TTL for cached analysis reports.
	AnalysisCacheTTL = 30 * time.Minute
	// MaxSessionMessages is the maximum number of conversation turns kept.
	MaxSessionMessages = 20
)

// ──────────────────────────────────────────────────────────────────────────────
// Key helpers
// ──────────────────────────────────────────────────────────────────────────────

func sessionKey(sessionID string) string {
	return fmt.Sprintf("session:conv:%s", sessionID)
}

func sessionMetaKey(sessionID string) string {
	return fmt.Sprintf("session:meta:%s", sessionID)
}

func priceKey(symbol string) string {
	return fmt.Sprintf("cache:price:%s", symbol)
}

func analysisCacheKey(symbol, questionHash string) string {
	return fmt.Sprintf("cache:analysis:%s:%s", symbol, questionHash)
}

// ──────────────────────────────────────────────────────────────────────────────
// ConversationMessage — one turn in a session conversation
// ──────────────────────────────────────────────────────────────────────────────

// ConversationMessage is one turn stored in Redis for short-term recall.
type ConversationMessage struct {
	Role      string    `json:"role"` // "user" | "assistant"
	Content   string    `json:"content"`
	Symbol    string    `json:"symbol,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ──────────────────────────────────────────────────────────────────────────────
// Session history
// ──────────────────────────────────────────────────────────────────────────────

// AppendMessage appends a message to the session conversation history.
func AppendMessage(ctx context.Context, rdb *redis.Client, sessionID string, msg ConversationMessage) error {
	key := sessionKey(sessionID)
	data, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("redis: marshal message: %w", err)
	}
	pipe := rdb.Pipeline()
	pipe.RPush(ctx, key, data)
	pipe.LTrim(ctx, key, -int64(MaxSessionMessages), -1)
	pipe.Expire(ctx, key, SessionTTL)
	_, err = pipe.Exec(ctx)
	return err
}

// GetHistory returns the full conversation history for a session.
func GetHistory(ctx context.Context, rdb *redis.Client, sessionID string) ([]ConversationMessage, error) {
	raw, err := rdb.LRange(ctx, sessionKey(sessionID), 0, -1).Result()
	if err != nil {
		return nil, fmt.Errorf("redis: get session history: %w", err)
	}
	msgs := make([]ConversationMessage, 0, len(raw))
	for _, r := range raw {
		var msg ConversationMessage
		if json.Unmarshal([]byte(r), &msg) == nil {
			msgs = append(msgs, msg)
		}
	}
	return msgs, nil
}

// GetRecentContext returns the last n turns as a human-readable string for LLM injection.
func GetRecentContext(ctx context.Context, rdb *redis.Client, sessionID string, lastN int) string {
	msgs, err := GetHistory(ctx, rdb, sessionID)
	if err != nil || len(msgs) == 0 {
		return ""
	}
	start := len(msgs) - lastN
	if start < 0 {
		start = 0
	}
	result := "=== 对话历史 ===\n"
	for _, msg := range msgs[start:] {
		role := "用户"
		if msg.Role == "assistant" {
			role = "助手"
		}
		result += fmt.Sprintf("[%s] %s: %s\n", msg.CreatedAt.Format("01-02 15:04"), role, msg.Content)
	}
	return result
}

// ClearSession deletes all history for a session.
func ClearSession(ctx context.Context, rdb *redis.Client, sessionID string) error {
	return rdb.Del(ctx, sessionKey(sessionID)).Err()
}

// ──────────────────────────────────────────────────────────────────────────────
// Session metadata
// ──────────────────────────────────────────────────────────────────────────────

// SetSessionMeta stores an arbitrary metadata field for a session.
func SetSessionMeta(ctx context.Context, rdb *redis.Client, sessionID, field, value string) error {
	key := sessionMetaKey(sessionID)
	pipe := rdb.Pipeline()
	pipe.HSet(ctx, key, field, value)
	pipe.Expire(ctx, key, SessionTTL)
	_, err := pipe.Exec(ctx)
	return err
}

// GetSessionMeta retrieves a session metadata field.
func GetSessionMeta(ctx context.Context, rdb *redis.Client, sessionID, field string) string {
	val, _ := rdb.HGet(ctx, sessionMetaKey(sessionID), field).Result()
	return val
}

// ──────────────────────────────────────────────────────────────────────────────
// Price cache
// ──────────────────────────────────────────────────────────────────────────────

// CachePrice stores price data in Redis with PriceCacheTTL.
func CachePrice(ctx context.Context, rdb *redis.Client, symbol string, price *model.PriceData) error {
	data, err := json.Marshal(price)
	if err != nil {
		return err
	}
	return rdb.Set(ctx, priceKey(symbol), data, PriceCacheTTL).Err()
}

// GetCachedPrice retrieves cached price data; returns nil on miss.
func GetCachedPrice(ctx context.Context, rdb *redis.Client, symbol string) *model.PriceData {
	data, err := rdb.Get(ctx, priceKey(symbol)).Bytes()
	if err != nil {
		return nil
	}
	var price model.PriceData
	if json.Unmarshal(data, &price) != nil {
		return nil
	}
	return &price
}

// ──────────────────────────────────────────────────────────────────────────────
// Analysis result cache
// ──────────────────────────────────────────────────────────────────────────────

// CacheAnalysis stores a full analysis report for AnalysisCacheTTL.
func CacheAnalysis(ctx context.Context, rdb *redis.Client, symbol, questionHash string, report *model.ResearchReport) error {
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	return rdb.Set(ctx, analysisCacheKey(symbol, questionHash), data, AnalysisCacheTTL).Err()
}

// GetCachedAnalysis retrieves a cached report; returns nil on miss.
func GetCachedAnalysis(ctx context.Context, rdb *redis.Client, symbol, questionHash string) *model.ResearchReport {
	data, err := rdb.Get(ctx, analysisCacheKey(symbol, questionHash)).Bytes()
	if err != nil {
		return nil
	}
	var report model.ResearchReport
	if json.Unmarshal(data, &report) != nil {
		return nil
	}
	return &report
}
