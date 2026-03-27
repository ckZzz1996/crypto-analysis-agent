// Package milvus provides the Milvus vector-database infrastructure client.
// It handles connection, collection schema creation, document embedding storage,
// and ANN (approximate nearest-neighbour) search.
//
// Higher-level knowledge-base logic (seeding, ingestion, background refresh)
// lives in the rag/ package which depends on this package.
package milvus

import (
	"context"
	"fmt"
	"log"
	"time"

	milvusclient "github.com/milvus-io/milvus-sdk-go/v2/client"
	"github.com/milvus-io/milvus-sdk-go/v2/entity"

	"crypto-analysis-agent/config"
	"crypto-analysis-agent/model"
)

const (
	// VectorDimension is the embedding size for OpenAI text-embedding-ada-002.
	VectorDimension = 1536

	fieldID      = "id"
	fieldDocID   = "doc_id"
	fieldContent = "content"
	fieldSource  = "source"
	fieldTopic   = "topic"
	fieldVector  = "embedding"

	indexMetricType = entity.COSINE
)

// Client wraps the Milvus SDK client and owns the collection name.
type Client struct {
	mc         milvusclient.Client
	collection string
}

// New creates a Milvus client, verifies connectivity, and returns it.
// A hard 3-second deadline is enforced via goroutine+channel so that the
// gRPC dial (which may ignore context cancellation) never blocks startup.
func New(cfg *config.Config) (*Client, error) {
	type result struct {
		mc  milvusclient.Client
		err error
	}
	ch := make(chan result, 1)

	clientCfg := milvusclient.Config{Address: cfg.MilvusAddr}
	if cfg.MilvusUsername != "" {
		clientCfg.Username = cfg.MilvusUsername
		clientCfg.Password = cfg.MilvusPassword
	}

	go func() {
		mc, err := milvusclient.NewClient(context.Background(), clientCfg)
		ch <- result{mc, err}
	}()

	select {
	case r := <-ch:
		if r.err != nil {
			return nil, fmt.Errorf("milvus: connect to %s: %w", cfg.MilvusAddr, r.err)
		}
		log.Printf("[infra/milvus] connected at %s collection=%s", cfg.MilvusAddr, cfg.MilvusCollection)
		return &Client{mc: r.mc, collection: cfg.MilvusCollection}, nil
	case <-time.After(3 * time.Second):
		return nil, fmt.Errorf("milvus: connect to %s: timeout after 3s (server unavailable)", cfg.MilvusAddr)
	}
}

// Close disconnects from Milvus.
func (c *Client) Close() {
	if c.mc != nil {
		_ = c.mc.Close()
	}
}

// EnsureCollection creates the vector collection + HNSW index if absent,
// then loads it into memory for search.
func (c *Client) EnsureCollection(ctx context.Context) error {
	exists, err := c.mc.HasCollection(ctx, c.collection)
	if err != nil {
		return fmt.Errorf("milvus: check collection: %w", err)
	}
	if exists {
		log.Printf("[infra/milvus] collection '%s' already exists", c.collection)
		if err := c.mc.LoadCollection(ctx, c.collection, false); err != nil {
			log.Printf("[infra/milvus] warn: load collection: %v", err)
		}
		return nil
	}

	schema := &entity.Schema{
		CollectionName: c.collection,
		Description:    "Crypto knowledge base for RAG",
		AutoID:         true,
		Fields: []*entity.Field{
			{Name: fieldID, DataType: entity.FieldTypeInt64, PrimaryKey: true, AutoID: true},
			{Name: fieldDocID, DataType: entity.FieldTypeVarChar,
				TypeParams: map[string]string{entity.TypeParamMaxLength: "128"}},
			{Name: fieldContent, DataType: entity.FieldTypeVarChar,
				TypeParams: map[string]string{entity.TypeParamMaxLength: "4096"}},
			{Name: fieldSource, DataType: entity.FieldTypeVarChar,
				TypeParams: map[string]string{entity.TypeParamMaxLength: "256"}},
			{Name: fieldTopic, DataType: entity.FieldTypeVarChar,
				TypeParams: map[string]string{entity.TypeParamMaxLength: "256"}},
			{Name: fieldVector, DataType: entity.FieldTypeFloatVector,
				TypeParams: map[string]string{entity.TypeParamDim: fmt.Sprintf("%d", VectorDimension)}},
		},
	}
	if err := c.mc.CreateCollection(ctx, schema, 1); err != nil {
		return fmt.Errorf("milvus: create collection: %w", err)
	}
	log.Printf("[infra/milvus] created collection '%s'", c.collection)

	idx, err := entity.NewIndexHNSW(indexMetricType, 16, 200)
	if err != nil {
		return fmt.Errorf("milvus: build HNSW index params: %w", err)
	}
	if err := c.mc.CreateIndex(ctx, c.collection, fieldVector, idx, false); err != nil {
		return fmt.Errorf("milvus: create index: %w", err)
	}
	log.Printf("[infra/milvus] created HNSW index on '%s'", c.collection)

	if err := c.mc.LoadCollection(ctx, c.collection, false); err != nil {
		return fmt.Errorf("milvus: load collection: %w", err)
	}
	return nil
}

// Store embeds a document (via the provided embedFn) and inserts it into Milvus.
// embedFn should call llm.Client.Embed; it is injected to avoid a circular import.
func (c *Client) Store(ctx context.Context, doc *model.KnowledgeDoc, embedFn func(context.Context, string) ([]float32, error)) error {
	embedding, err := embedFn(ctx, doc.Content)
	if err != nil {
		return fmt.Errorf("milvus: embed doc %s: %w", doc.ID, err)
	}

	content := doc.Content
	if len(content) > 4000 {
		content = content[:4000]
	}

	_, err = c.mc.Insert(ctx, c.collection, "",
		entity.NewColumnVarChar(fieldDocID, []string{doc.ID}),
		entity.NewColumnVarChar(fieldContent, []string{content}),
		entity.NewColumnVarChar(fieldSource, []string{doc.Source}),
		entity.NewColumnVarChar(fieldTopic, []string{doc.Topic}),
		entity.NewColumnFloatVector(fieldVector, VectorDimension, [][]float32{embedding}),
	)
	if err != nil {
		return fmt.Errorf("milvus: insert doc '%s': %w", doc.ID, err)
	}
	if err := c.mc.Flush(ctx, c.collection, false); err != nil {
		log.Printf("[infra/milvus] warn: flush after insert: %v", err)
	}
	return nil
}

// SearchOptions controls retrieval behaviour for a single search call.
type SearchOptions struct {
	TopK           int     // number of candidates to retrieve
	ScoreThreshold float32 // minimum cosine similarity (0 = disabled)
	Filter         string  // Milvus boolean expression, e.g. `topic like "btc%"`
}

// Search performs ANN similarity search and returns up to topK documents.
// Kept for backward compatibility; delegates to SearchWithOptions.
func (c *Client) Search(ctx context.Context, query string, topK int, embedFn func(context.Context, string) ([]float32, error)) ([]model.KnowledgeDoc, error) {
	return c.SearchWithOptions(ctx, query, SearchOptions{TopK: topK}, embedFn)
}

// SearchWithOptions performs ANN search with optional score filtering and
// Milvus expression filtering. doc.Score is populated with the cosine similarity.
func (c *Client) SearchWithOptions(ctx context.Context, query string, opts SearchOptions, embedFn func(context.Context, string) ([]float32, error)) ([]model.KnowledgeDoc, error) {
	embedding, err := embedFn(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("milvus: embed query: %w", err)
	}

	topK := opts.TopK
	if topK <= 0 {
		topK = 5
	}

	sp, err := entity.NewIndexHNSWSearchParam(64) // ef = 64
	if err != nil {
		return nil, fmt.Errorf("milvus: build search params: %w", err)
	}

	results, err := c.mc.Search(
		ctx,
		c.collection,
		nil,
		opts.Filter,
		[]string{fieldDocID, fieldContent, fieldSource, fieldTopic},
		[]entity.Vector{entity.FloatVector(embedding)},
		fieldVector,
		indexMetricType,
		topK,
		sp,
	)
	if err != nil {
		return nil, fmt.Errorf("milvus: search: %w", err)
	}

	docs := make([]model.KnowledgeDoc, 0, topK)
	for _, result := range results {
		for i := 0; i < result.ResultCount; i++ {
			score := float32(0)
			if i < len(result.Scores) {
				score = result.Scores[i]
			}
			// Score threshold: skip low-relevance results
			if opts.ScoreThreshold > 0 && score < opts.ScoreThreshold {
				continue
			}
			var doc model.KnowledgeDoc
			doc.Score = score
			for _, col := range result.Fields {
				val, err := col.GetAsString(i)
				if err != nil {
					continue
				}
				switch col.Name() {
				case fieldDocID:
					doc.ID = val
				case fieldContent:
					doc.Content = val
				case fieldSource:
					doc.Source = val
				case fieldTopic:
					doc.Topic = val
				}
			}
			docs = append(docs, doc)
		}
	}
	return docs, nil
}

// Exists reports whether a document with the given doc_id already exists.
// Used for deduplication during incremental ingestion.
func (c *Client) Exists(ctx context.Context, docID string) (bool, error) {
	cols, err := c.mc.Query(ctx, c.collection, nil,
		fmt.Sprintf(`doc_id == "%s"`, docID),
		[]string{fieldDocID},
	)
	if err != nil {
		return false, fmt.Errorf("milvus: exists query: %w", err)
	}
	return len(cols) > 0 && cols[0].Len() > 0, nil
}
