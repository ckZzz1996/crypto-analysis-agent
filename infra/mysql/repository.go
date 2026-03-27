package mysql

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// ──────────────────────────────────────────────────────────────────────────────
// GORM Models (one struct = one MySQL table)
// ──────────────────────────────────────────────────────────────────────────────

// AnalysisRecord persists every completed analysis for long-term recall.
type AnalysisRecord struct {
	ID           uint      `gorm:"primarykey;autoIncrement"`
	SessionID    string    `gorm:"type:varchar(128);index;not null"`
	RequestID    string    `gorm:"type:varchar(128);uniqueIndex;not null"`
	Symbol       string    `gorm:"type:varchar(32);index;not null"`
	DisplayName  string    `gorm:"type:varchar(32)"`
	Question     string    `gorm:"type:text;not null"`
	Sentiment    string    `gorm:"type:varchar(16)"` // bullish | bearish | neutral
	PriceAtTime  float64   `gorm:"type:decimal(20,4)"`
	PriceChange  float64   `gorm:"type:decimal(10,4)"`
	Conclusion   string    `gorm:"type:text"`
	FullMarkdown string    `gorm:"type:longtext"`
	CreatedAt    time.Time `gorm:"index"`
	UpdatedAt    time.Time
}

// SymbolInsight aggregates learning about a symbol over time.
type SymbolInsight struct {
	ID              uint      `gorm:"primarykey;autoIncrement"`
	Symbol          string    `gorm:"type:varchar(32);uniqueIndex;not null"`
	DisplayName     string    `gorm:"type:varchar(32)"`
	AnalysisCount   int       `gorm:"default:0"`
	LastSentiment   string    `gorm:"type:varchar(16)"`
	LastPrice       float64   `gorm:"type:decimal(20,4)"`
	BullishCount    int       `gorm:"default:0"`
	BearishCount    int       `gorm:"default:0"`
	NeutralCount    int       `gorm:"default:0"`
	CommonQuestions string    `gorm:"type:text"` // JSON array of top questions
	LastAnalysedAt  time.Time `gorm:"index"`
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// SessionSummary stores a rolled-up summary of a conversation session.
type SessionSummary struct {
	ID           uint   `gorm:"primarykey;autoIncrement"`
	SessionID    string `gorm:"type:varchar(128);uniqueIndex;not null"`
	SymbolsAsked string `gorm:"type:text"` // comma-separated
	TurnCount    int    `gorm:"default:0"`
	Summary      string `gorm:"type:text"`
	StartedAt    time.Time
	LastActiveAt time.Time `gorm:"index"`
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// SymbolTimeseries records a data point each time a symbol is analysed.
type SymbolTimeseries struct {
	ID          uint      `gorm:"primarykey;autoIncrement"`
	Symbol      string    `gorm:"type:varchar(32);index:idx_sym_time;not null"`
	RecordedAt  time.Time `gorm:"type:datetime;index:idx_sym_time;not null"`
	Price       float64   `gorm:"type:decimal(20,4)"`
	Sentiment   string    `gorm:"type:varchar(20)"`
	RSI         float64   `gorm:"type:decimal(6,2)"`
	MA7         float64   `gorm:"type:decimal(20,4)"`
	MA30        float64   `gorm:"type:decimal(20,4)"`
	PctChange24 float64   `gorm:"type:decimal(10,4)"`
	CreatedAt   time.Time
}

// ──────────────────────────────────────────────────────────────────────────────
// AnalysisRecord repository
// ──────────────────────────────────────────────────────────────────────────────

// SaveAnalysis persists a completed analysis record.
func (d *DB) SaveAnalysis(ctx context.Context, r *AnalysisRecord) error {
	if err := d.WithContext(ctx).Create(r).Error; err != nil {
		return fmt.Errorf("mysql: save analysis: %w", err)
	}
	return nil
}

// GetAnalysisHistory returns up to limit analyses for symbol (most recent first).
func (d *DB) GetAnalysisHistory(ctx context.Context, symbol string, limit int) ([]AnalysisRecord, error) {
	var records []AnalysisRecord
	err := d.WithContext(ctx).
		Where("symbol = ?", symbol).
		Order("created_at DESC").
		Limit(limit).
		Find(&records).Error
	return records, err
}

// GetSessionHistory returns all analyses for a session (oldest first).
func (d *DB) GetSessionHistory(ctx context.Context, sessionID string) ([]AnalysisRecord, error) {
	var records []AnalysisRecord
	err := d.WithContext(ctx).
		Where("session_id = ?", sessionID).
		Order("created_at ASC").
		Find(&records).Error
	return records, err
}

// ──────────────────────────────────────────────────────────────────────────────
// SymbolInsight repository
// ──────────────────────────────────────────────────────────────────────────────

// UpsertSymbolInsight creates or updates aggregated insight for symbol.
func (d *DB) UpsertSymbolInsight(ctx context.Context, symbol, displayName, sentiment string, price float64) error {
	var insight SymbolInsight
	d.WithContext(ctx).Where("symbol = ?", symbol).FirstOrCreate(&insight, SymbolInsight{
		Symbol:      symbol,
		DisplayName: displayName,
	})
	insight.AnalysisCount++
	insight.LastSentiment = sentiment
	insight.LastPrice = price
	insight.LastAnalysedAt = time.Now()
	insight.DisplayName = displayName
	switch sentiment {
	case "bullish":
		insight.BullishCount++
	case "bearish":
		insight.BearishCount++
	default:
		insight.NeutralCount++
	}
	return d.WithContext(ctx).Save(&insight).Error
}

// GetSymbolInsight retrieves insight for symbol; returns nil if not found.
func (d *DB) GetSymbolInsight(ctx context.Context, symbol string) (*SymbolInsight, error) {
	var insight SymbolInsight
	result := d.WithContext(ctx).Where("symbol = ?", symbol).First(&insight)
	if result.Error == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &insight, result.Error
}

// GetTopSymbols returns the most-analysed symbols.
func (d *DB) GetTopSymbols(ctx context.Context, limit int) ([]SymbolInsight, error) {
	var insights []SymbolInsight
	err := d.WithContext(ctx).
		Order("analysis_count DESC").
		Limit(limit).
		Find(&insights).Error
	return insights, err
}

// ──────────────────────────────────────────────────────────────────────────────
// SessionSummary repository
// ──────────────────────────────────────────────────────────────────────────────

// UpsertSessionSummary creates or updates a session summary.
func (d *DB) UpsertSessionSummary(ctx context.Context, sessionID, symbols, summary string, turnCount int) error {
	var ss SessionSummary
	d.WithContext(ctx).Where("session_id = ?", sessionID).FirstOrCreate(&ss, SessionSummary{
		SessionID: sessionID,
		StartedAt: time.Now(),
	})
	if symbols != "" {
		ss.SymbolsAsked = symbols
	}
	if summary != "" {
		ss.Summary = summary
	}
	ss.TurnCount = turnCount
	ss.LastActiveAt = time.Now()
	return d.WithContext(ctx).Save(&ss).Error
}

// GetSessionSummary retrieves the persisted summary for sessionID.
func (d *DB) GetSessionSummary(ctx context.Context, sessionID string) (*SessionSummary, error) {
	var ss SessionSummary
	result := d.WithContext(ctx).Where("session_id = ?", sessionID).First(&ss)
	if result.Error == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &ss, result.Error
}

// GetRecentSessions returns recently active sessions (most recent first).
func (d *DB) GetRecentSessions(ctx context.Context, limit int) ([]SessionSummary, error) {
	var sessions []SessionSummary
	err := d.WithContext(ctx).
		Order("last_active_at DESC").
		Limit(limit).
		Find(&sessions).Error
	return sessions, err
}

// ──────────────────────────────────────────────────────────────────────────────
// SymbolTimeseries repository
// ──────────────────────────────────────────────────────────────────────────────

// SaveTimeseries appends one data point.
func (d *DB) SaveTimeseries(ctx context.Context, ts *SymbolTimeseries) error {
	return d.WithContext(ctx).Create(ts).Error
}

// GetRecentTimeseries returns the most recent limit points (ascending by time).
func (d *DB) GetRecentTimeseries(ctx context.Context, symbol string, limit int) ([]SymbolTimeseries, error) {
	var records []SymbolTimeseries
	err := d.WithContext(ctx).
		Where("symbol = ?", symbol).
		Order("recorded_at DESC").
		Limit(limit).
		Find(&records).Error
	if err != nil {
		return nil, err
	}
	// Reverse to ascending order
	for i, j := 0, len(records)-1; i < j; i, j = i+1, j-1 {
		records[i], records[j] = records[j], records[i]
	}
	return records, nil
}
