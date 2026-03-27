package memory

import (
	"context"

	inframysql "crypto-analysis-agent/infra/mysql"
)

// Re-export infra/mysql types so callers in this package keep working.
type (
	AnalysisRecord   = inframysql.AnalysisRecord
	SymbolInsight    = inframysql.SymbolInsight
	SessionSummary   = inframysql.SessionSummary
	SymbolTimeseries = inframysql.SymbolTimeseries
)

// LongTermMemory manages persistent storage in MySQL.
// It is a thin adapter over infra/mysql.DB — all GORM models and queries
// live in that package.
type LongTermMemory struct {
	db *inframysql.DB
}

func newLongTermMemory(db *inframysql.DB) *LongTermMemory {
	return &LongTermMemory{db: db}
}

func (m *LongTermMemory) Close() error { return m.db.Close() }

func (m *LongTermMemory) SaveAnalysis(ctx context.Context, r *AnalysisRecord) error {
	return m.db.SaveAnalysis(ctx, r)
}

func (m *LongTermMemory) GetAnalysisHistory(ctx context.Context, symbol string, limit int) ([]AnalysisRecord, error) {
	return m.db.GetAnalysisHistory(ctx, symbol, limit)
}

func (m *LongTermMemory) GetSessionHistory(ctx context.Context, sessionID string) ([]AnalysisRecord, error) {
	return m.db.GetSessionHistory(ctx, sessionID)
}

func (m *LongTermMemory) UpsertSymbolInsight(ctx context.Context, symbol, displayName, sentiment string, price float64) error {
	return m.db.UpsertSymbolInsight(ctx, symbol, displayName, sentiment, price)
}

func (m *LongTermMemory) GetSymbolInsight(ctx context.Context, symbol string) (*SymbolInsight, error) {
	return m.db.GetSymbolInsight(ctx, symbol)
}

func (m *LongTermMemory) GetTopSymbols(ctx context.Context, limit int) ([]SymbolInsight, error) {
	return m.db.GetTopSymbols(ctx, limit)
}

func (m *LongTermMemory) UpsertSessionSummary(ctx context.Context, sessionID, symbols, summary string, turnCount int) error {
	return m.db.UpsertSessionSummary(ctx, sessionID, symbols, summary, turnCount)
}

func (m *LongTermMemory) GetSessionSummary(ctx context.Context, sessionID string) (*SessionSummary, error) {
	return m.db.GetSessionSummary(ctx, sessionID)
}

func (m *LongTermMemory) GetRecentSessions(ctx context.Context, limit int) ([]SessionSummary, error) {
	return m.db.GetRecentSessions(ctx, limit)
}

func (m *LongTermMemory) SaveTimeseries(ctx context.Context, ts *SymbolTimeseries) error {
	return m.db.SaveTimeseries(ctx, ts)
}

func (m *LongTermMemory) GetRecentTimeseries(ctx context.Context, symbol string, limit int) ([]SymbolTimeseries, error) {
	return m.db.GetRecentTimeseries(ctx, symbol, limit)
}
