package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"crypto-analysis-agent/config"
	"crypto-analysis-agent/model"
)

// TwitterTool fetches social media posts from Twitter/X or Reddit
type TwitterTool struct {
	cfg    *config.Config
	client *http.Client
}

func NewTwitterTool(cfg *config.Config) *TwitterTool {
	return &TwitterTool{
		cfg:    cfg,
		client: &http.Client{Timeout: 15 * time.Second},
	}
}

func (t *TwitterTool) Name() string { return "search_social_media" }
func (t *TwitterTool) Description() string {
	return "Search recent social media posts (Twitter/X and Reddit) about a cryptocurrency to gauge market sentiment."
}
func (t *TwitterTool) Parameters() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"query": map[string]interface{}{
				"type":        "string",
				"description": "Search query, e.g. 'BTC Bitcoin bullish', '#Bitcoin'",
			},
			"limit": map[string]interface{}{
				"type":        "integer",
				"description": "Number of posts to return (default: 20)",
				"default":     20,
			},
		},
		"required": []string{"query"},
	}
}

// Call implements langchaingo tools.Tool interface — parses JSON input string
func (t *TwitterTool) Call(ctx context.Context, input string) (string, error) {
	var args map[string]interface{}
	if err := json.Unmarshal([]byte(input), &args); err != nil {
		args = map[string]interface{}{"query": input}
	}
	return t.Execute(ctx, args)
}

func (t *TwitterTool) Execute(ctx context.Context, args map[string]interface{}) (string, error) {
	query, _ := args["query"].(string)
	if query == "" {
		return "", fmt.Errorf("query is required")
	}
	limit := 20
	if l, ok := args["limit"].(float64); ok {
		limit = int(l)
	}

	posts, err := t.SearchPosts(ctx, query, limit)
	if err != nil {
		return "", err
	}

	b, _ := json.MarshalIndent(posts, "", "  ")
	return string(b), nil
}

// SearchPosts collects social posts from available sources
func (t *TwitterTool) SearchPosts(ctx context.Context, query string, limit int) ([]model.SocialPost, error) {
	var posts []model.SocialPost

	// Try Twitter first if token available
	if t.cfg.TwitterBearerToken != "" {
		twitterPosts, err := t.searchTwitter(ctx, query, limit/2+1)
		if err == nil {
			posts = append(posts, twitterPosts...)
		}
	}

	// Try Reddit
	redditPosts, err := t.searchReddit(ctx, query, limit/2+1)
	if err == nil {
		posts = append(posts, redditPosts...)
	}

	if len(posts) == 0 {
		return nil, fmt.Errorf("no social posts found for query: %s", query)
	}

	if len(posts) > limit {
		posts = posts[:limit]
	}
	return posts, nil
}

func (t *TwitterTool) searchTwitter(ctx context.Context, query string, limit int) ([]model.SocialPost, error) {
	endpoint := "https://api.twitter.com/2/tweets/search/recent"
	params := url.Values{}
	params.Set("query", query+" -is:retweet lang:en")
	params.Set("max_results", fmt.Sprintf("%d", max(10, min(limit, 100))))
	params.Set("tweet.fields", "created_at,public_metrics,author_id")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+t.cfg.TwitterBearerToken)

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Twitter API request failed: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Twitter API error %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		Data []struct {
			ID        string    `json:"id"`
			Text      string    `json:"text"`
			CreatedAt time.Time `json:"created_at"`
			Metrics   struct {
				LikeCount    int `json:"like_count"`
				RetweetCount int `json:"retweet_count"`
			} `json:"public_metrics"`
			AuthorID string `json:"author_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}

	posts := make([]model.SocialPost, 0, len(result.Data))
	for _, d := range result.Data {
		posts = append(posts, model.SocialPost{
			ID:        d.ID,
			Text:      d.Text,
			Author:    d.AuthorID,
			Source:    "twitter",
			Likes:     d.Metrics.LikeCount,
			Retweets:  d.Metrics.RetweetCount,
			CreatedAt: d.CreatedAt,
		})
	}
	return posts, nil
}

func (t *TwitterTool) searchReddit(ctx context.Context, query string, limit int) ([]model.SocialPost, error) {
	// Use Reddit's public JSON search endpoint (no auth needed for basic search)
	subreddits := []string{"Bitcoin", "CryptoCurrency", "BitcoinMarkets", "ethereum"}
	var allPosts []model.SocialPost

	for _, sub := range subreddits {
		if len(allPosts) >= limit {
			break
		}

		endpoint := fmt.Sprintf("https://www.reddit.com/r/%s/search.json", sub)
		params := url.Values{}
		params.Set("q", query)
		params.Set("sort", "new")
		params.Set("limit", "5")
		params.Set("restrict_sr", "1")
		params.Set("t", "week")

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", "StocksAnalysisAgent/1.0 (by /u/stocks_bot)")

		resp, err := t.client.Do(req)
		if err != nil {
			continue
		}

		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			continue
		}

		posts := parseRedditJSON(body, sub)
		allPosts = append(allPosts, posts...)
	}

	return allPosts, nil
}

func parseRedditJSON(body []byte, subreddit string) []model.SocialPost {
	var result struct {
		Data struct {
			Children []struct {
				Data struct {
					ID         string  `json:"id"`
					Title      string  `json:"title"`
					Selftext   string  `json:"selftext"`
					Author     string  `json:"author"`
					Score      int     `json:"score"`
					CreatedUTC float64 `json:"created_utc"`
					Permalink  string  `json:"permalink"`
				} `json:"data"`
			} `json:"children"`
		} `json:"data"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return nil
	}

	posts := make([]model.SocialPost, 0)
	for _, child := range result.Data.Children {
		d := child.Data
		text := d.Title
		if d.Selftext != "" && len(d.Selftext) < 500 {
			text = d.Title + "\n" + d.Selftext
		}
		// Skip removed or empty posts
		if strings.TrimSpace(text) == "" || d.Selftext == "[removed]" {
			continue
		}
		posts = append(posts, model.SocialPost{
			ID:        d.ID,
			Text:      text,
			Author:    d.Author,
			Source:    "reddit/r/" + subreddit,
			Likes:     d.Score,
			CreatedAt: time.Unix(int64(d.CreatedUTC), 0),
		})
	}
	return posts
}
