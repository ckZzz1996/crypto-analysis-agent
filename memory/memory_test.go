package memory_test

import (
	"context"
	"testing"
	"time"

	"crypto-analysis-agent/memory"
	"crypto-analysis-agent/model"
)

// TestManagerNilSafe verifies Manager works gracefully when both backends are nil
func TestManagerNilSafe(t *testing.T) {
	m := &memory.Manager{} // Short = nil, Long = nil
	ctx := context.Background()

	mc := m.LoadContext(ctx, "sess_test", "bitcoin")
	if mc == nil {
		t.Fatal("LoadContext should return non-nil MemoryContext")
	}
	if mc.ToPromptString() != "" {
		t.Errorf("expected empty prompt string with no backends, got: %s", mc.ToPromptString())
	}

	if m.GetCachedPrice(ctx, "bitcoin") != nil {
		t.Error("expected nil cached price with no Redis")
	}
	if m.GetCachedAnalysis(ctx, "bitcoin", "test") != nil {
		t.Error("expected nil cached analysis with no Redis")
	}

	// must not panic
	m.SaveResult(ctx, "sess_test", &model.ResearchReport{
		Symbol:      "bitcoin",
		DisplayName: "BTC",
		Question:    "test",
		Conclusion:  "test conclusion",
	})
	m.CacheAnalysis(ctx, "bitcoin", "test", &model.ResearchReport{})
	m.Close()
}

// TestMemoryContextToPromptString verifies prompt building
func TestMemoryContextToPromptString(t *testing.T) {
	mc := &memory.MemoryContext{
		SessionID:           "sess_123",
		Symbol:              "bitcoin",
		ConversationContext: "=== dialog ===\nuser: analyze BTC\n",
		SymbolInsight:       "=== BTC insight ===\ncount: 5\n",
	}
	prompt := mc.ToPromptString()
	if prompt == "" {
		t.Fatal("expected non-empty prompt string")
	}
	t.Logf("prompt length: %d", len(prompt))
}

// TestQuestionHash verifies deterministic 8-char hash
func TestQuestionHash(t *testing.T) {
	q := "BTC analysis"
	h1 := memory.QuestionHash(q)
	h2 := memory.QuestionHash(q)
	h3 := memory.QuestionHash("  BTC analysis  ")

	if h1 != h2 {
		t.Errorf("hash not deterministic: %s != %s", h1, h2)
	}
	if h1 != h3 {
		t.Errorf("trim not working: %s != %s", h1, h3)
	}
	if len(h1) != 8 {
		t.Errorf("expected 8-char hash, got len=%d val=%s", len(h1), h1)
	}
}

// TestConversationMessage verifies struct fields
func TestConversationMessage(t *testing.T) {
	msg := memory.ConversationMessage{
		Role:      "user",
		Content:   "analyze ETH",
		Symbol:    "ethereum",
		CreatedAt: time.Now(),
	}
	if msg.Role != "user" || msg.Symbol != "ethereum" {
		t.Errorf("unexpected fields: %+v", msg)
	}
}
