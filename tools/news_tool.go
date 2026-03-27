package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"crypto-analysis-agent/config"
	"crypto-analysis-agent/model"
)

// NewsTool fetches crypto news using NewsAPI and CryptoPanic
type NewsTool struct {
	cfg    *config.Config
	client *http.Client
}

func NewNewsTool(cfg *config.Config) *NewsTool {
	return &NewsTool{
		cfg:    cfg,
		client: &http.Client{Timeout: 15 * time.Second},
	}
}

func (t *NewsTool) Name() string { return "search_crypto_news" }
func (t *NewsTool) Description() string {
	return "Search recent news articles about a cryptocurrency. Returns title, description, source, URL and publish time."
}
func (t *NewsTool) Parameters() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"query": map[string]interface{}{
				"type":        "string",
				"description": "Search query, e.g. 'Bitcoin price surge', 'BTC ETF approval'",
			},
			"limit": map[string]interface{}{
				"type":        "integer",
				"description": "Number of articles to return (default: 10, max: 20)",
				"default":     10,
			},
		},
		"required": []string{"query"},
	}
}

// Call implements langchaingo tools.Tool interface — parses JSON input string
func (t *NewsTool) Call(ctx context.Context, input string) (string, error) {
	var args map[string]interface{}
	if err := json.Unmarshal([]byte(input), &args); err != nil {
		args = map[string]interface{}{"query": input}
	}
	return t.Execute(ctx, args)
}

func (t *NewsTool) Execute(ctx context.Context, args map[string]interface{}) (string, error) {
	query, _ := args["query"].(string)
	if query == "" {
		return "", fmt.Errorf("query is required")
	}
	limit := 10
	if l, ok := args["limit"].(float64); ok {
		limit = int(l)
		if limit > 20 {
			limit = 20
		}
	}

	result, err := t.SearchNews(ctx, query, limit)
	if err != nil {
		return "", err
	}

	b, _ := json.MarshalIndent(result, "", "  ")
	return string(b), nil
}

// SearchNews fetches news from available sources
func (t *NewsTool) SearchNews(ctx context.Context, query string, limit int) (*model.NewsResult, error) {
	var items []model.NewsItem
	var fetchErr error

	// Try NewsAPI first
	if t.cfg.NewsAPIKey != "" {
		items, fetchErr = t.fetchFromNewsAPI(ctx, query, limit)
	}

	// Fall back to CryptoPanic if NewsAPI not configured or failed
	if (fetchErr != nil || len(items) == 0) && t.cfg.CryptoPanicAPIKey != "" {
		items, fetchErr = t.fetchFromCryptoPanic(ctx, query, limit)
	}

	// Final fallback: use CryptoPanic public endpoint (no key needed for basic access)
	if fetchErr != nil || len(items) == 0 {
		items, fetchErr = t.fetchFromCryptoPanicPublic(ctx, query, limit)
	}

	if fetchErr != nil {
		return nil, fetchErr
	}

	return &model.NewsResult{
		Query: query,
		Items: items,
		Total: len(items),
	}, nil
}

func (t *NewsTool) fetchFromNewsAPI(ctx context.Context, query string, limit int) ([]model.NewsItem, error) {
	endpoint := "https://newsapi.org/v2/everything"
	params := url.Values{}
	params.Set("q", query)
	params.Set("language", "en")
	params.Set("sortBy", "publishedAt")
	params.Set("pageSize", fmt.Sprintf("%d", limit))
	params.Set("apiKey", t.cfg.NewsAPIKey)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("NewsAPI request failed: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("NewsAPI error %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		Status   string `json:"status"`
		Articles []struct {
			Title       string `json:"title"`
			Description string `json:"description"`
			URL         string `json:"url"`
			Source      struct {
				Name string `json:"name"`
			} `json:"source"`
			PublishedAt time.Time `json:"publishedAt"`
		} `json:"articles"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}

	items := make([]model.NewsItem, 0, len(result.Articles))
	for _, a := range result.Articles {
		items = append(items, model.NewsItem{
			Title:       a.Title,
			Description: a.Description,
			URL:         a.URL,
			Source:      a.Source.Name,
			PublishedAt: a.PublishedAt,
		})
	}
	return items, nil
}

func (t *NewsTool) fetchFromCryptoPanic(ctx context.Context, query string, limit int) ([]model.NewsItem, error) {
	endpoint := "https://cryptopanic.com/api/v1/posts/"
	params := url.Values{}
	params.Set("auth_token", t.cfg.CryptoPanicAPIKey)
	params.Set("filter", "hot")
	params.Set("public", "true")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("CryptoPanic request failed: %w", err)
	}
	defer resp.Body.Close()

	return t.parseCryptoPanicResponse(resp, limit)
}

func (t *NewsTool) fetchFromCryptoPanicPublic(ctx context.Context, query string, limit int) ([]model.NewsItem, error) {
	endpoint := "https://cryptopanic.com/api/v1/posts/"
	params := url.Values{}
	params.Set("public", "true")
	params.Set("filter", "hot")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("CryptoPanic public request failed: %w", err)
	}
	defer resp.Body.Close()

	return t.parseCryptoPanicResponse(resp, limit)
}

func (t *NewsTool) parseCryptoPanicResponse(resp *http.Response, limit int) ([]model.NewsItem, error) {
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("CryptoPanic error %d", resp.StatusCode)
	}

	var result struct {
		Results []struct {
			Title       string    `json:"title"`
			URL         string    `json:"url"`
			PublishedAt time.Time `json:"published_at"`
			Source      struct {
				Title string `json:"title"`
			} `json:"source"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}

	items := make([]model.NewsItem, 0)
	for i, r := range result.Results {
		if i >= limit {
			break
		}
		items = append(items, model.NewsItem{
			Title:       r.Title,
			URL:         r.URL,
			Source:      r.Source.Title,
			PublishedAt: r.PublishedAt,
		})
	}
	return items, nil
}
