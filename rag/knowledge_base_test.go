package rag

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"crypto-analysis-agent/model"
)

// ──────────────────────────────────────────────
// Helpers & Mocks
// ──────────────────────────────────────────────

// mockVectorStore replaces VectorStore for unit tests (no Milvus needed).
type mockVectorStore struct {
	docs      map[string]model.KnowledgeDoc
	searchFn  func(query string, topK int) ([]model.KnowledgeDoc, error)
	storeFn   func(doc *model.KnowledgeDoc) error
	existsFn  func(docID string) (bool, error)
	ensureFn  func() error
}

func newMockStore() *mockVectorStore {
	return &mockVectorStore{docs: make(map[string]model.KnowledgeDoc)}
}

// newKBWithMock creates a KnowledgeBase backed by a mockVectorStore.
// The returned kb.store is nil (real VectorStore), so we patch methods via
// a thin wrapper that satisfies the same call sites.
// Instead, we build a KnowledgeBase and replace internal fields.
func newTestKB(ms *mockVectorStore, opts ...KnowledgeBaseOption) *KnowledgeBase {
	kb := &KnowledgeBase{
		store: &VectorStore{}, // non-nil so nil checks pass
		cfg:   DefaultRAGOptConfig(),
	}
	for _, o := range opts {
		o(kb)
	}
	// Patch store methods via closure-based overrides on the mock
	kb.store = &VectorStore{
		client:  nil,
		embedFn: func(ctx context.Context, text string) ([]float32, error) { return []float32{0.1}, nil },
	}
	// We can't easily mock the infra client, so we test at the KnowledgeBase
	// level using exported functions that don't hit the store directly.
	// For store-dependent tests we use the mock callbacks.
	return kb
}

// staticLLMFn returns a fixed response for every call.
func staticLLMFn(response string) func(context.Context, string) (string, error) {
	return func(_ context.Context, _ string) (string, error) {
		return response, nil
	}
}

// countingLLMFn counts invocations and returns a fixed response.
func countingLLMFn(response string, counter *int32) func(context.Context, string) (string, error) {
	return func(_ context.Context, _ string) (string, error) {
		atomic.AddInt32(counter, 1)
		return response, nil
	}
}

// failingLLMFn always returns an error.
func failingLLMFn() func(context.Context, string) (string, error) {
	return func(_ context.Context, _ string) (string, error) {
		return "", fmt.Errorf("LLM unavailable")
	}
}

// ──────────────────────────────────────────────
// DefaultRAGOptConfig
// ──────────────────────────────────────────────

func TestDefaultRAGOptConfig(t *testing.T) {
	cfg := DefaultRAGOptConfig()

	if cfg.ScoreThreshold != 0.70 {
		t.Errorf("ScoreThreshold: got %.2f, want 0.70", cfg.ScoreThreshold)
	}
	if !cfg.HyDE {
		t.Error("HyDE should default to true")
	}
	if !cfg.MultiQuery {
		t.Error("MultiQuery should default to true")
	}
	if cfg.Rerank {
		t.Error("Rerank should default to false")
	}
	if cfg.ContextualCompression {
		t.Error("ContextualCompression should default to false")
	}
	if cfg.ChunkSize != 0 {
		t.Errorf("ChunkSize: got %d, want 0", cfg.ChunkSize)
	}
	if cfg.ChunkOverlap != 100 {
		t.Errorf("ChunkOverlap: got %d, want 100", cfg.ChunkOverlap)
	}
}

// ──────────────────────────────────────────────
// NewKnowledgeBase + Options
// ──────────────────────────────────────────────

func TestNewKnowledgeBase_Defaults(t *testing.T) {
	// store can be nil for this test — we only check option wiring
	kb := NewKnowledgeBase(nil)
	if kb == nil {
		t.Fatal("NewKnowledgeBase returned nil")
	}
	if kb.cfg.ScoreThreshold != 0.70 {
		t.Error("expected default config")
	}
	if kb.llmFn != nil {
		t.Error("llmFn should be nil without WithLLMFn")
	}
}

func TestNewKnowledgeBase_WithOptions(t *testing.T) {
	called := false
	llmFn := func(_ context.Context, _ string) (string, error) {
		called = true
		return "ok", nil
	}
	customCfg := RAGOptConfig{
		ScoreThreshold: 0.85,
		HyDE:           false,
		MultiQuery:     false,
		Rerank:         true,
		ChunkSize:      500,
		ChunkOverlap:   50,
	}
	kb := NewKnowledgeBase(nil, WithLLMFn(llmFn), WithRAGOptConfig(customCfg))

	if kb.llmFn == nil {
		t.Fatal("llmFn should be set")
	}
	_, _ = kb.llmFn(context.Background(), "test")
	if !called {
		t.Error("llmFn was not wired correctly")
	}
	if kb.cfg.ScoreThreshold != 0.85 {
		t.Errorf("ScoreThreshold: got %.2f, want 0.85", kb.cfg.ScoreThreshold)
	}
	if kb.cfg.HyDE {
		t.Error("HyDE should be false")
	}
	if !kb.cfg.Rerank {
		t.Error("Rerank should be true")
	}
	if kb.cfg.ChunkSize != 500 {
		t.Errorf("ChunkSize: got %d, want 500", kb.cfg.ChunkSize)
	}
}

// ──────────────────────────────────────────────
// chunkDoc
// ──────────────────────────────────────────────

func TestChunkDoc_NoChunking(t *testing.T) {
	kb := &KnowledgeBase{cfg: RAGOptConfig{ChunkSize: 0}}
	doc := model.KnowledgeDoc{ID: "d1", Content: "short text", Topic: "test", Source: "test"}

	chunks := kb.chunkDoc(doc)
	if len(chunks) != 1 {
		t.Fatalf("expected 1 chunk, got %d", len(chunks))
	}
	if chunks[0].ID != "d1" {
		t.Errorf("expected original ID, got %s", chunks[0].ID)
	}
}

func TestChunkDoc_ContentShorterThanChunkSize(t *testing.T) {
	kb := &KnowledgeBase{cfg: RAGOptConfig{ChunkSize: 100, ChunkOverlap: 20}}
	doc := model.KnowledgeDoc{ID: "d1", Content: "short", Topic: "t", Source: "s"}

	chunks := kb.chunkDoc(doc)
	if len(chunks) != 1 {
		t.Fatalf("expected 1 chunk for short content, got %d", len(chunks))
	}
}

func TestChunkDoc_SplitsLongContent(t *testing.T) {
	kb := &KnowledgeBase{cfg: RAGOptConfig{ChunkSize: 10, ChunkOverlap: 3}}
	// 25 runes => should produce multiple chunks
	doc := model.KnowledgeDoc{ID: "d1", Content: "abcdefghijklmnopqrstuvwxy", Topic: "t", Source: "s"}

	chunks := kb.chunkDoc(doc)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}

	// Check chunk IDs have correct format
	for i, c := range chunks {
		expectedID := fmt.Sprintf("d1-c%d", i)
		if c.ID != expectedID {
			t.Errorf("chunk %d: ID=%q, want %q", i, c.ID, expectedID)
		}
		if c.Topic != "t" || c.Source != "s" {
			t.Errorf("chunk %d: metadata not preserved", i)
		}
		if len([]rune(c.Content)) > 10 {
			t.Errorf("chunk %d: content too long (%d runes)", i, len([]rune(c.Content)))
		}
	}

	// First chunk should start with 'a'
	if !strings.HasPrefix(chunks[0].Content, "a") {
		t.Errorf("first chunk should start with 'a', got %q", chunks[0].Content[:1])
	}
}

func TestChunkDoc_OverlapContent(t *testing.T) {
	kb := &KnowledgeBase{cfg: RAGOptConfig{ChunkSize: 10, ChunkOverlap: 5}}
	// With step = 10-5 = 5, runes: 0-9, 5-14, 10-19, 15-19
	doc := model.KnowledgeDoc{ID: "d1", Content: "01234567890123456789"}

	chunks := kb.chunkDoc(doc)
	if len(chunks) < 3 {
		t.Fatalf("expected >=3 chunks with overlap, got %d", len(chunks))
	}

	// Verify overlapping: chunk 0 ends overlap with chunk 1 start
	c0 := chunks[0].Content
	c1 := chunks[1].Content
	// Last 5 chars of c0 should equal first 5 chars of c1
	c0tail := string([]rune(c0)[5:])
	c1head := string([]rune(c1)[:5])
	if c0tail != c1head {
		t.Errorf("overlap mismatch: c0 tail=%q, c1 head=%q", c0tail, c1head)
	}
}

func TestChunkDoc_OverlapExceedsSize(t *testing.T) {
	// overlap >= size should be clamped to size/4
	kb := &KnowledgeBase{cfg: RAGOptConfig{ChunkSize: 10, ChunkOverlap: 20}}
	doc := model.KnowledgeDoc{ID: "d1", Content: "abcdefghijklmnopqrstu"}

	chunks := kb.chunkDoc(doc)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	// Should not panic or infinite loop
}

func TestChunkDoc_NegativeOverlap(t *testing.T) {
	kb := &KnowledgeBase{cfg: RAGOptConfig{ChunkSize: 10, ChunkOverlap: -5}}
	doc := model.KnowledgeDoc{ID: "d1", Content: "abcdefghijklmnop"}

	chunks := kb.chunkDoc(doc)
	if len(chunks) < 1 {
		t.Fatal("expected at least 1 chunk")
	}
}

func TestChunkDoc_ChineseContent(t *testing.T) {
	// Verify rune-based chunking works correctly for CJK characters
	kb := &KnowledgeBase{cfg: RAGOptConfig{ChunkSize: 5, ChunkOverlap: 1}}
	doc := model.KnowledgeDoc{ID: "cn1", Content: "比特币是一种去中心化的数字货币"}

	chunks := kb.chunkDoc(doc)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks for Chinese text, got %d", len(chunks))
	}
	for i, c := range chunks {
		runeLen := len([]rune(c.Content))
		if runeLen > 5 {
			t.Errorf("chunk %d: %d runes > ChunkSize 5", i, runeLen)
		}
	}
}

// ──────────────────────────────────────────────
// reciprocalRankFusion
// ──────────────────────────────────────────────

func TestReciprocalRankFusion_SingleList(t *testing.T) {
	docs := []model.KnowledgeDoc{
		{ID: "a", Content: "doc A", Score: 0.9},
		{ID: "b", Content: "doc B", Score: 0.7},
	}
	merged := reciprocalRankFusion([][]model.KnowledgeDoc{docs}, 60.0)

	if len(merged) != 2 {
		t.Fatalf("expected 2 docs, got %d", len(merged))
	}
	if merged[0].ID != "a" {
		t.Errorf("first doc should be 'a', got %q", merged[0].ID)
	}
}

func TestReciprocalRankFusion_MultipleLists(t *testing.T) {
	list1 := []model.KnowledgeDoc{
		{ID: "a", Content: "A"},
		{ID: "b", Content: "B"},
	}
	list2 := []model.KnowledgeDoc{
		{ID: "b", Content: "B"},
		{ID: "c", Content: "C"},
	}
	merged := reciprocalRankFusion([][]model.KnowledgeDoc{list1, list2}, 60.0)

	// "b" appears in both lists (rank 2 in list1, rank 1 in list2), so should be ranked highest
	if len(merged) != 3 {
		t.Fatalf("expected 3 unique docs, got %d", len(merged))
	}
	if merged[0].ID != "b" {
		t.Errorf("expected 'b' first (in both lists), got %q", merged[0].ID)
	}
}

func TestReciprocalRankFusion_EmptyInput(t *testing.T) {
	merged := reciprocalRankFusion(nil, 60.0)
	if len(merged) != 0 {
		t.Errorf("expected empty result, got %d", len(merged))
	}

	merged = reciprocalRankFusion([][]model.KnowledgeDoc{{}}, 60.0)
	if len(merged) != 0 {
		t.Errorf("expected empty result for empty list, got %d", len(merged))
	}
}

func TestReciprocalRankFusion_EmptyIDs(t *testing.T) {
	// Docs with empty IDs should be skipped
	list := []model.KnowledgeDoc{
		{ID: "", Content: "no id"},
		{ID: "a", Content: "A"},
	}
	merged := reciprocalRankFusion([][]model.KnowledgeDoc{list}, 60.0)
	if len(merged) != 1 {
		t.Fatalf("expected 1 doc (empty ID skipped), got %d", len(merged))
	}
	if merged[0].ID != "a" {
		t.Errorf("expected 'a', got %q", merged[0].ID)
	}
}

func TestReciprocalRankFusion_ScoreIsSet(t *testing.T) {
	list := []model.KnowledgeDoc{{ID: "x", Content: "X"}}
	merged := reciprocalRankFusion([][]model.KnowledgeDoc{list}, 60.0)
	if merged[0].Score <= 0 {
		t.Error("RRF score should be positive")
	}
}

// ──────────────────────────────────────────────
// expandQuery
// ──────────────────────────────────────────────

func TestExpandQuery_NoLLM(t *testing.T) {
	kb := &KnowledgeBase{llmFn: nil}
	queries := kb.expandQuery(context.Background(), "BTC price")
	if len(queries) != 1 || queries[0] != "BTC price" {
		t.Errorf("without LLM, should return original query only; got %v", queries)
	}
}

func TestExpandQuery_WithLLM(t *testing.T) {
	kb := &KnowledgeBase{
		llmFn: staticLLMFn("Bitcoin current market price\nBTC trading value today"),
	}
	queries := kb.expandQuery(context.Background(), "BTC price")

	if len(queries) < 2 {
		t.Fatalf("expected >=2 queries, got %d: %v", len(queries), queries)
	}
	if queries[0] != "BTC price" {
		t.Errorf("first query should be original, got %q", queries[0])
	}
}

func TestExpandQuery_LLMFailure(t *testing.T) {
	kb := &KnowledgeBase{llmFn: failingLLMFn()}
	queries := kb.expandQuery(context.Background(), "BTC price")
	if len(queries) != 1 {
		t.Errorf("on LLM failure, should return original only; got %v", queries)
	}
}

func TestExpandQuery_MaxThreeQueries(t *testing.T) {
	// LLM returns 5 lines but expand should cap at 3 total
	kb := &KnowledgeBase{
		llmFn: staticLLMFn("q1\nq2\nq3\nq4\nq5"),
	}
	queries := kb.expandQuery(context.Background(), "BTC")
	if len(queries) > 3 {
		t.Errorf("should cap at 3 queries, got %d", len(queries))
	}
}

func TestExpandQuery_SkipsDuplicateOfOriginal(t *testing.T) {
	kb := &KnowledgeBase{
		llmFn: staticLLMFn("BTC price\nBitcoin value"),
	}
	queries := kb.expandQuery(context.Background(), "BTC price")
	for i, q := range queries {
		if i > 0 && strings.EqualFold(q, "BTC price") {
			t.Error("duplicate of original should be skipped")
		}
	}
}

func TestExpandQuery_SkipsEmptyLines(t *testing.T) {
	kb := &KnowledgeBase{
		llmFn: staticLLMFn("\n\nBitcoin value\n\n"),
	}
	queries := kb.expandQuery(context.Background(), "BTC")
	for _, q := range queries {
		if q == "" {
			t.Error("empty lines should be skipped")
		}
	}
}

// ──────────────────────────────────────────────
// generateHypoDoc (HyDE)
// ──────────────────────────────────────────────

func TestGenerateHypoDoc_NoLLM(t *testing.T) {
	kb := &KnowledgeBase{llmFn: nil}
	result := kb.generateHypoDoc(context.Background(), "BTC analysis")
	if result != "BTC analysis" {
		t.Errorf("without LLM, should return original question; got %q", result)
	}
}

func TestGenerateHypoDoc_Success(t *testing.T) {
	expected := "Bitcoin is a digital currency that has seen significant price increases."
	kb := &KnowledgeBase{llmFn: staticLLMFn(expected)}
	result := kb.generateHypoDoc(context.Background(), "Why is BTC going up?")
	if result != expected {
		t.Errorf("got %q, want %q", result, expected)
	}
}

func TestGenerateHypoDoc_LLMFailure(t *testing.T) {
	kb := &KnowledgeBase{llmFn: failingLLMFn()}
	result := kb.generateHypoDoc(context.Background(), "question")
	if result != "question" {
		t.Errorf("on failure, should fallback to question; got %q", result)
	}
}

func TestGenerateHypoDoc_EmptyResponse(t *testing.T) {
	kb := &KnowledgeBase{llmFn: staticLLMFn("   ")}
	result := kb.generateHypoDoc(context.Background(), "question")
	if result != "question" {
		t.Errorf("on empty response, should fallback; got %q", result)
	}
}

// ──────────────────────────────────────────────
// scoreDoc
// ──────────────────────────────────────────────

func TestScoreDoc_ParsesInteger(t *testing.T) {
	kb := &KnowledgeBase{llmFn: staticLLMFn("8")}
	score := kb.scoreDoc(context.Background(), "q", "doc")
	if score != 8.0 {
		t.Errorf("got %.1f, want 8.0", score)
	}
}

func TestScoreDoc_ParsesFloat(t *testing.T) {
	kb := &KnowledgeBase{llmFn: staticLLMFn("7.5")}
	score := kb.scoreDoc(context.Background(), "q", "doc")
	if score != 7.5 {
		t.Errorf("got %.1f, want 7.5", score)
	}
}

func TestScoreDoc_ClampsNegative(t *testing.T) {
	kb := &KnowledgeBase{llmFn: staticLLMFn("-3")}
	score := kb.scoreDoc(context.Background(), "q", "doc")
	if score != 0 {
		t.Errorf("negative should clamp to 0, got %.1f", score)
	}
}

func TestScoreDoc_ClampsAbove10(t *testing.T) {
	kb := &KnowledgeBase{llmFn: staticLLMFn("15")}
	score := kb.scoreDoc(context.Background(), "q", "doc")
	if score != 10 {
		t.Errorf("above 10 should clamp to 10, got %.1f", score)
	}
}

func TestScoreDoc_LLMFailure(t *testing.T) {
	kb := &KnowledgeBase{llmFn: failingLLMFn()}
	score := kb.scoreDoc(context.Background(), "q", "doc")
	if score != 5.0 {
		t.Errorf("on failure, should return 5.0, got %.1f", score)
	}
}

func TestScoreDoc_UnparsableResponse(t *testing.T) {
	kb := &KnowledgeBase{llmFn: staticLLMFn("this is not a number")}
	score := kb.scoreDoc(context.Background(), "q", "doc")
	if score != 5.0 {
		t.Errorf("on unparsable response, should return 5.0, got %.1f", score)
	}
}

func TestScoreDoc_NumberInText(t *testing.T) {
	// "The relevance is 9" — should extract 9 from words
	kb := &KnowledgeBase{llmFn: staticLLMFn("The relevance is 9")}
	score := kb.scoreDoc(context.Background(), "q", "doc")
	// It splits by fields and parses first number: "The" fails, "relevance" fails, "is" fails, "9" succeeds
	if score != 9.0 {
		t.Errorf("should extract 9 from text, got %.1f", score)
	}
}

// ──────────────────────────────────────────────
// rerankDocs
// ──────────────────────────────────────────────

func TestRerankDocs_SingleDoc(t *testing.T) {
	kb := &KnowledgeBase{llmFn: staticLLMFn("8")}
	docs := []model.KnowledgeDoc{{ID: "a", Content: "A"}}
	result := kb.rerankDocs(context.Background(), "q", docs)
	if len(result) != 1 || result[0].ID != "a" {
		t.Error("single doc should pass through")
	}
}

func TestRerankDocs_NoLLM(t *testing.T) {
	kb := &KnowledgeBase{llmFn: nil}
	docs := []model.KnowledgeDoc{{ID: "a"}, {ID: "b"}}
	result := kb.rerankDocs(context.Background(), "q", docs)
	if len(result) != 2 {
		t.Errorf("without LLM should return as-is, got %d", len(result))
	}
}

func TestRerankDocs_ReordersCorrectly(t *testing.T) {
	// Use prompt content to determine score (goroutines run concurrently,
	// so we can't rely on call order)
	kb := &KnowledgeBase{
		llmFn: func(_ context.Context, prompt string) (string, error) {
			if strings.Contains(prompt, "high relevance") {
				return "9", nil
			}
			return "3", nil
		},
	}
	docs := []model.KnowledgeDoc{
		{ID: "low", Content: "low relevance"},
		{ID: "high", Content: "high relevance"},
	}
	result := kb.rerankDocs(context.Background(), "q", docs)
	if result[0].ID != "high" {
		t.Errorf("highest scored doc should be first, got %q", result[0].ID)
	}
}

func TestRerankDocs_SemaphoreLimits(t *testing.T) {
	// Create more docs than maxParallelLLM to verify semaphore doesn't deadlock
	var maxConcurrent int32
	var current int32
	kb := &KnowledgeBase{
		llmFn: func(_ context.Context, _ string) (string, error) {
			c := atomic.AddInt32(&current, 1)
			for {
				old := atomic.LoadInt32(&maxConcurrent)
				if c <= old {
					break
				}
				if atomic.CompareAndSwapInt32(&maxConcurrent, old, c) {
					break
				}
			}
			time.Sleep(10 * time.Millisecond) // simulate work
			atomic.AddInt32(&current, -1)
			return "5", nil
		},
	}

	docs := make([]model.KnowledgeDoc, maxParallelLLM+3)
	for i := range docs {
		docs[i] = model.KnowledgeDoc{ID: fmt.Sprintf("d%d", i), Content: fmt.Sprintf("doc %d", i)}
	}

	result := kb.rerankDocs(context.Background(), "q", docs)
	if len(result) != len(docs) {
		t.Errorf("expected %d docs back, got %d", len(docs), len(result))
	}
	if atomic.LoadInt32(&maxConcurrent) > maxParallelLLM {
		t.Errorf("max concurrent %d exceeded limit %d", maxConcurrent, maxParallelLLM)
	}
}

func TestRerankDocs_ContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	kb := &KnowledgeBase{
		llmFn: func(_ context.Context, _ string) (string, error) {
			return "8", nil
		},
	}
	docs := []model.KnowledgeDoc{{ID: "a", Content: "A"}, {ID: "b", Content: "B"}}
	result := kb.rerankDocs(ctx, "q", docs)
	// Should not panic, returns docs (possibly with score 0 due to cancellation)
	if len(result) != 2 {
		t.Errorf("expected 2 docs, got %d", len(result))
	}
}

// ──────────────────────────────────────────────
// compressDocs / compressChunk
// ──────────────────────────────────────────────

func TestCompressDocs_NoLLM(t *testing.T) {
	kb := &KnowledgeBase{llmFn: nil}
	docs := []model.KnowledgeDoc{{ID: "a", Content: "full content"}}
	result := kb.compressDocs(context.Background(), "q", docs)
	if result[0].Content != "full content" {
		t.Error("without LLM should return original content")
	}
}

func TestCompressDocs_CompressesContent(t *testing.T) {
	kb := &KnowledgeBase{
		llmFn: staticLLMFn("relevant sentence only"),
	}
	docs := []model.KnowledgeDoc{
		{ID: "a", Content: "a lot of irrelevant text plus relevant sentence only and more noise"},
	}
	result := kb.compressDocs(context.Background(), "q", docs)
	if result[0].Content != "relevant sentence only" {
		t.Errorf("expected compressed content, got %q", result[0].Content)
	}
}

func TestCompressChunk_TooShortFallback(t *testing.T) {
	// If LLM returns less than 10 runes, fallback to original
	kb := &KnowledgeBase{llmFn: staticLLMFn("short")}
	original := "this is the original long content"
	result := kb.compressChunk(context.Background(), "q", original)
	if result != original {
		t.Errorf("too-short compression should fallback; got %q", result)
	}
}

func TestCompressChunk_LLMFailure(t *testing.T) {
	kb := &KnowledgeBase{llmFn: failingLLMFn()}
	original := "original content here"
	result := kb.compressChunk(context.Background(), "q", original)
	if result != original {
		t.Errorf("on failure, should return original; got %q", result)
	}
}

func TestCompressChunk_ChineseRuneLength(t *testing.T) {
	// "比特币分析" is 5 runes, less than 10 threshold — should fallback
	kb := &KnowledgeBase{llmFn: staticLLMFn("比特币分析")}
	original := "比特币是一种去中心化的数字货币，具有很高的投资价值"
	result := kb.compressChunk(context.Background(), "q", original)
	if result != original {
		t.Error("5-rune Chinese response should trigger fallback")
	}

	// "比特币是一种去中心" is 9 runes, less than 10 — fallback
	kb2 := &KnowledgeBase{llmFn: staticLLMFn("比特币是一种去中心")}
	result2 := kb2.compressChunk(context.Background(), "q", original)
	if result2 != original {
		t.Error("9-rune Chinese response should trigger fallback")
	}

	// "比特币是一种去中心化" is 10 runes — should accept
	kb3 := &KnowledgeBase{llmFn: staticLLMFn("比特币是一种去中心化")}
	result3 := kb3.compressChunk(context.Background(), "q", original)
	if result3 != "比特币是一种去中心化" {
		t.Errorf("10-rune Chinese response should be accepted, got %q", result3)
	}
}

func TestCompressDocs_SemaphoreLimits(t *testing.T) {
	var maxConcurrent int32
	var current int32
	kb := &KnowledgeBase{
		llmFn: func(_ context.Context, _ string) (string, error) {
			c := atomic.AddInt32(&current, 1)
			for {
				old := atomic.LoadInt32(&maxConcurrent)
				if c <= old {
					break
				}
				if atomic.CompareAndSwapInt32(&maxConcurrent, old, c) {
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
			atomic.AddInt32(&current, -1)
			return "this is compressed content that is long enough", nil
		},
	}

	docs := make([]model.KnowledgeDoc, maxParallelLLM+3)
	for i := range docs {
		docs[i] = model.KnowledgeDoc{ID: fmt.Sprintf("d%d", i), Content: fmt.Sprintf("original content document number %d", i)}
	}

	result := kb.compressDocs(context.Background(), "q", docs)
	if len(result) != len(docs) {
		t.Errorf("expected %d, got %d", len(docs), len(result))
	}
	if atomic.LoadInt32(&maxConcurrent) > maxParallelLLM {
		t.Errorf("max concurrent %d exceeded limit %d", maxConcurrent, maxParallelLLM)
	}
}

// ──────────────────────────────────────────────
// formatDocs
// ──────────────────────────────────────────────

func TestFormatDocs_Empty(t *testing.T) {
	result := formatDocs(nil)
	if !strings.Contains(result, "Relevant Background Knowledge") {
		t.Error("should contain header even for empty docs")
	}
}

func TestFormatDocs_WithScore(t *testing.T) {
	docs := []model.KnowledgeDoc{
		{ID: "a", Content: "doc A", Source: "s1", Topic: "t1", Score: 0.85},
	}
	result := formatDocs(docs)
	if !strings.Contains(result, "Score: 0.850") {
		t.Errorf("should contain score, got:\n%s", result)
	}
	if !strings.Contains(result, "doc A") {
		t.Error("should contain content")
	}
}

func TestFormatDocs_WithoutScore(t *testing.T) {
	docs := []model.KnowledgeDoc{
		{ID: "a", Content: "doc A", Source: "s1", Topic: "t1", Score: 0},
	}
	result := formatDocs(docs)
	if strings.Contains(result, "Score") {
		t.Error("zero score should not show Score field")
	}
}

func TestFormatDocs_MultipleDocuments(t *testing.T) {
	docs := []model.KnowledgeDoc{
		{ID: "a", Content: "first", Source: "s1", Topic: "t1", Score: 0.9},
		{ID: "b", Content: "second", Source: "s2", Topic: "t2", Score: 0.8},
	}
	result := formatDocs(docs)
	if !strings.Contains(result, "[1]") || !strings.Contains(result, "[2]") {
		t.Error("should number documents starting from 1")
	}
}

// ──────────────────────────────────────────────
// truncate
// ──────────────────────────────────────────────

func TestTruncate_ShortString(t *testing.T) {
	result := truncate("hello", 10)
	if result != "hello" {
		t.Errorf("short string should not be truncated, got %q", result)
	}
}

func TestTruncate_ExactLength(t *testing.T) {
	result := truncate("hello", 5)
	if result != "hello" {
		t.Errorf("exact length should not be truncated, got %q", result)
	}
}

func TestTruncate_LongString(t *testing.T) {
	result := truncate("hello world", 5)
	if result != "hello…" {
		t.Errorf("expected 'hello…', got %q", result)
	}
}

func TestTruncate_Chinese(t *testing.T) {
	result := truncate("比特币价格分析", 3)
	if result != "比特币…" {
		t.Errorf("expected '比特币…', got %q", result)
	}
}

// ──────────────────────────────────────────────
// getCryptoKnowledgeDocs (seed docs)
// ──────────────────────────────────────────────

func TestGetCryptoKnowledgeDocs(t *testing.T) {
	docs := getCryptoKnowledgeDocs()
	if len(docs) == 0 {
		t.Fatal("seed docs should not be empty")
	}

	ids := make(map[string]bool)
	for _, d := range docs {
		if d.ID == "" {
			t.Error("seed doc has empty ID")
		}
		if d.Content == "" {
			t.Errorf("seed doc %s has empty content", d.ID)
		}
		if d.Topic == "" {
			t.Errorf("seed doc %s has empty topic", d.ID)
		}
		if d.Source == "" {
			t.Errorf("seed doc %s has empty source", d.ID)
		}
		if ids[d.ID] {
			t.Errorf("duplicate seed doc ID: %s", d.ID)
		}
		ids[d.ID] = true
	}

	// Check that we have BTC and ETH docs at minimum
	hasTopics := make(map[string]bool)
	for _, d := range docs {
		hasTopics[d.Topic] = true
	}
	for _, required := range []string{"btc_history", "eth_mechanism"} {
		if !hasTopics[required] {
			t.Errorf("seed docs missing topic %q", required)
		}
	}
}

// ──────────────────────────────────────────────
// IngestAnalysisReport (unit-level logic)
// ──────────────────────────────────────────────

func TestIngestAnalysisReport_NilReport(t *testing.T) {
	kb := &KnowledgeBase{store: &VectorStore{}}
	err := kb.IngestAnalysisReport(context.Background(), nil)
	if err != nil {
		t.Errorf("nil report should return nil, got %v", err)
	}
}

func TestIngestAnalysisReport_NilStore(t *testing.T) {
	kb := &KnowledgeBase{store: nil}
	report := &model.ResearchReport{Symbol: "bitcoin", Conclusion: "test"}
	err := kb.IngestAnalysisReport(context.Background(), report)
	if err != nil {
		t.Errorf("nil store should return nil, got %v", err)
	}
}

func TestIngestAnalysisReport_EmptyContent(t *testing.T) {
	kb := &KnowledgeBase{store: &VectorStore{}}
	report := &model.ResearchReport{Symbol: "bitcoin", Conclusion: "", FullMarkdown: ""}
	err := kb.IngestAnalysisReport(context.Background(), report)
	if err != nil {
		t.Errorf("empty content should return nil, got %v", err)
	}
}

// ──────────────────────────────────────────────
// QueryAdvanced — nil store guard
// ──────────────────────────────────────────────

func TestQueryAdvanced_NilStore(t *testing.T) {
	kb := &KnowledgeBase{store: nil, cfg: DefaultRAGOptConfig()}
	result, err := kb.QueryAdvanced(context.Background(), "BTC", 5, QueryOpts{})
	if err != nil {
		t.Errorf("nil store should not error, got %v", err)
	}
	if result != "" {
		t.Errorf("nil store should return empty, got %q", result)
	}
}

// ──────────────────────────────────────────────
// IngestDocuments — nil store guard
// ──────────────────────────────────────────────

func TestIngestDocuments_NilStore(t *testing.T) {
	kb := &KnowledgeBase{store: nil}
	_, err := kb.IngestDocuments(context.Background(), []model.KnowledgeDoc{{ID: "a"}})
	if err == nil {
		t.Error("nil store should error")
	}
}

// ──────────────────────────────────────────────
// Query routes to QueryAdvanced
// ──────────────────────────────────────────────

func TestQuery_RoutesToQueryAdvanced(t *testing.T) {
	kb := &KnowledgeBase{store: nil, cfg: DefaultRAGOptConfig()}
	// With nil store, both should return empty
	result, err := kb.Query(context.Background(), "test", 5)
	if err != nil || result != "" {
		t.Errorf("expected empty result with nil store, got %q / %v", result, err)
	}
}

// ──────────────────────────────────────────────
// StartBackgroundRefresh
// ──────────────────────────────────────────────

func TestStartBackgroundRefresh_Cancellation(t *testing.T) {
	kb := &KnowledgeBase{store: nil, cfg: DefaultRAGOptConfig()}
	ctx, cancel := context.WithCancel(context.Background())

	var called int32
	refreshFn := func(_ context.Context) []model.KnowledgeDoc {
		atomic.AddInt32(&called, 1)
		return nil
	}

	kb.StartBackgroundRefresh(ctx, 50*time.Millisecond, refreshFn)

	// Let it tick once or twice
	time.Sleep(130 * time.Millisecond)
	cancel()
	time.Sleep(30 * time.Millisecond)

	count := atomic.LoadInt32(&called)
	if count == 0 {
		t.Error("refresh function should have been called at least once")
	}
	t.Logf("refresh called %d times before cancellation", count)
}

// ──────────────────────────────────────────────
// Encoding helpers (vector_store.go)
// ──────────────────────────────────────────────

func TestEncodeDecodeEmbedding(t *testing.T) {
	original := []float32{0.1, 0.2, -0.5, 1.0, 0.0, 3.14159}
	encoded := encodeEmbedding(original)

	if len(encoded) != len(original)*4 {
		t.Fatalf("encoded length: got %d, want %d", len(encoded), len(original)*4)
	}

	decoded := decodeEmbedding(encoded)
	if len(decoded) != len(original) {
		t.Fatalf("decoded length: got %d, want %d", len(decoded), len(original))
	}

	for i := range original {
		if decoded[i] != original[i] {
			t.Errorf("index %d: got %f, want %f", i, decoded[i], original[i])
		}
	}
}

func TestEncodeDecodeEmbedding_Empty(t *testing.T) {
	encoded := encodeEmbedding(nil)
	if len(encoded) != 0 {
		t.Errorf("empty input should produce empty output, got %d bytes", len(encoded))
	}
	decoded := decodeEmbedding(nil)
	if len(decoded) != 0 {
		t.Errorf("empty input should produce empty output, got %d floats", len(decoded))
	}
}

func TestEmbedCacheKey_Deterministic(t *testing.T) {
	k1 := embedCacheKey("hello world")
	k2 := embedCacheKey("hello world")
	k3 := embedCacheKey("different text")

	if k1 != k2 {
		t.Errorf("same input should produce same key: %q vs %q", k1, k2)
	}
	if k1 == k3 {
		t.Error("different inputs should produce different keys")
	}
	if !strings.HasPrefix(k1, embedCachePrefix) {
		t.Errorf("key should start with prefix %q, got %q", embedCachePrefix, k1)
	}
}



