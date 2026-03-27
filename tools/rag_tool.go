package tools

import (
	"context"
	"fmt"
	"strings"

	"crypto-analysis-agent/rag"
)

// RAGTool wraps KnowledgeBase.QueryAdvanced as a ReAct-callable tool.
// It extracts a topic filter from the query args (if provided) and passes
// it as a Milvus expression, narrowing the search to relevant topics.
type RAGTool struct {
	kb *rag.KnowledgeBase
}

func NewRAGTool(kb *rag.KnowledgeBase) *RAGTool {
	return &RAGTool{kb: kb}
}

func (t *RAGTool) Name() string { return "rag_search" }
func (t *RAGTool) Description() string {
	return "Search the crypto knowledge base for background information on a topic (e.g. BTC halving, ETH PoS, macro factors, DeFi). Returns relevant knowledge passages. Optionally pass 'topic_filter' to restrict search (e.g. 'btc', 'eth', 'macro', 'defi')."
}
func (t *RAGTool) Call(ctx context.Context, input string) (string, error) {
	return t.query(ctx, input, "")
}

func (t *RAGTool) Parameters() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"query": map[string]interface{}{
				"type":        "string",
				"description": "The topic or question to search for in the crypto knowledge base",
			},
			"topic_filter": map[string]interface{}{
				"type":        "string",
				"description": "Optional: restrict search to a specific topic prefix (e.g. 'btc', 'eth', 'macro', 'defi', 'technical_analysis')",
			},
		},
		"required": []string{"query"},
	}
}

func (t *RAGTool) Execute(ctx context.Context, args map[string]interface{}) (string, error) {
	query, _ := args["query"].(string)
	if query == "" {
		query, _ = args["input"].(string)
	}
	if query == "" {
		return "", fmt.Errorf("query is required")
	}

	// Optional topic filter: build a Milvus expression from the provided hint
	// or infer it from the query text.
	topicHint, _ := args["topic_filter"].(string)
	filter := buildTopicFilter(topicHint, query)

	return t.query(ctx, query, filter)
}

func (t *RAGTool) query(ctx context.Context, question, filter string) (string, error) {
	if t.kb == nil {
		return "Knowledge base not available", nil
	}
	result, err := t.kb.QueryAdvanced(ctx, question, 3, rag.QueryOpts{Filter: filter})
	if err != nil {
		return "", fmt.Errorf("RAG search failed: %w", err)
	}
	if result == "" {
		return "No relevant knowledge found for this query.", nil
	}
	return result, nil
}

// buildTopicFilter constructs a Milvus expression string to restrict the search
// to documents whose topic starts with the given prefix.
// If topicHint is empty, it tries to infer from keywords in the query.
func buildTopicFilter(topicHint, query string) string {
	topic := strings.ToLower(strings.TrimSpace(topicHint))
	if topic == "" {
		topic = inferTopicFromQuery(query)
	}
	if topic == "" {
		return "" // no filter — search all topics
	}
	return fmt.Sprintf(`topic like "%s%%"`, topic)
}

// inferTopicFromQuery uses keyword matching to guess the primary topic of a query.
func inferTopicFromQuery(q string) string {
	q = strings.ToLower(q)
	switch {
	case strings.Contains(q, "bitcoin") || strings.Contains(q, " btc ") || strings.HasPrefix(q, "btc"):
		return "btc"
	case strings.Contains(q, "ethereum") || strings.Contains(q, " eth ") || strings.HasPrefix(q, "eth"):
		return "eth"
	case strings.Contains(q, "defi") || strings.Contains(q, "uniswap") || strings.Contains(q, "aave"):
		return "defi"
	case strings.Contains(q, "macro") || strings.Contains(q, "fed") || strings.Contains(q, "interest rate"):
		return "macro"
	case strings.Contains(q, "technical") || strings.Contains(q, "rsi") || strings.Contains(q, "macd") || strings.Contains(q, "moving average"):
		return "technical"
	case strings.Contains(q, "regulation") || strings.Contains(q, "sec") || strings.Contains(q, "law"):
		return "crypto"
	default:
		return ""
	}
}
