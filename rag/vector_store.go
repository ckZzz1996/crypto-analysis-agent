package rag

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"log"
	"math"
	"time"

	redisc "github.com/redis/go-redis/v9"

	inframilvus "crypto-analysis-agent/infra/milvus"
	"crypto-analysis-agent/llm"
	"crypto-analysis-agent/model"
)

// VectorStore is a thin adapter over infra/milvus.Client.
// It injects the llm.Client.Embed function so infra/milvus has no dependency
// on the llm package (keeping the dependency graph clean).
//
// Optionally, a Redis client can be attached via WithEmbedCache to cache
// embedding vectors, avoiding repeated API calls for identical queries.
type VectorStore struct {
	client  *inframilvus.Client
	embedFn func(ctx context.Context, text string) ([]float32, error)
	redis   *redisc.Client // optional embedding cache
}

const embedCacheTTL = 24 * time.Hour
const embedCachePrefix = "rag:embed:"

// NewVectorStore creates a VectorStore connected to Milvus.
func NewVectorStore(mc *inframilvus.Client, llmClient *llm.Client) *VectorStore {
	return &VectorStore{
		client:  mc,
		embedFn: llmClient.Embed,
	}
}

// WithEmbedCache attaches a Redis client for embedding result caching.
// Call this after NewVectorStore if Redis is available.
func (vs *VectorStore) WithEmbedCache(rc *redisc.Client) *VectorStore {
	vs.redis = rc
	return vs
}

// Close disconnects from Milvus.
func (vs *VectorStore) Close() { vs.client.Close() }

// EnsureCollection creates the collection and HNSW index if absent.
func (vs *VectorStore) EnsureCollection(ctx context.Context) error {
	return vs.client.EnsureCollection(ctx)
}

// Store embeds and inserts a document.
func (vs *VectorStore) Store(ctx context.Context, doc *model.KnowledgeDoc) error {
	return vs.client.Store(ctx, doc, vs.embedFn)
}

// Search returns up to topK documents similar to query.
func (vs *VectorStore) Search(ctx context.Context, query string, topK int) ([]model.KnowledgeDoc, error) {
	return vs.SearchWithOptions(ctx, query, inframilvus.SearchOptions{TopK: topK})
}

// SearchWithOptions exposes score threshold and expression filtering.
func (vs *VectorStore) SearchWithOptions(ctx context.Context, query string, opts inframilvus.SearchOptions) ([]model.KnowledgeDoc, error) {
	return vs.client.SearchWithOptions(ctx, query, opts, vs.cachedEmbed)
}

// Exists checks whether doc_id is already in the vector store (for dedup).
func (vs *VectorStore) Exists(ctx context.Context, docID string) (bool, error) {
	return vs.client.Exists(ctx, docID)
}

// ──────────────────────────────────────────────
// Embedding cache (Redis)
// ──────────────────────────────────────────────

// cachedEmbed wraps embedFn with a Redis cache.
// Cache key: sha256(text) → binary float32 slice, TTL 24h.
// Falls back to direct embedFn on any cache error.
func (vs *VectorStore) cachedEmbed(ctx context.Context, text string) ([]float32, error) {
	if vs.redis == nil {
		return vs.embedFn(ctx, text)
	}

	key := embedCacheKey(text)

	// Try cache hit
	data, err := vs.redis.Get(ctx, key).Bytes()
	if err == nil && len(data)%4 == 0 {
		return decodeEmbedding(data), nil
	}

	// Cache miss — call API
	emb, err := vs.embedFn(ctx, text)
	if err != nil {
		return nil, err
	}

	// Store in cache (fire-and-forget; errors are non-fatal)
	if setErr := vs.redis.Set(ctx, key, encodeEmbedding(emb), embedCacheTTL).Err(); setErr != nil {
		log.Printf("[rag/vector_store] embed cache write error: %v", setErr)
	}
	return emb, nil
}

func embedCacheKey(text string) string {
	sum := sha256.Sum256([]byte(text))
	return fmt.Sprintf("%s%x", embedCachePrefix, sum)
}

// encodeEmbedding packs []float32 into a compact binary byte slice (4 bytes/float, little-endian).
func encodeEmbedding(emb []float32) []byte {
	buf := make([]byte, len(emb)*4)
	for i, v := range emb {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
	}
	return buf
}

// decodeEmbedding unpacks the binary byte slice back to []float32.
func decodeEmbedding(data []byte) []float32 {
	emb := make([]float32, len(data)/4)
	for i := range emb {
		emb[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[i*4:]))
	}
	return emb
}
