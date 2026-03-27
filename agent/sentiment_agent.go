package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"crypto-analysis-agent/llm"
	"crypto-analysis-agent/model"
	"crypto-analysis-agent/tools"
)

// SentimentAgent analyzes market sentiment from social media
type SentimentAgent struct {
	llm         *llm.Client
	twitterTool *tools.TwitterTool
}

func NewSentimentAgent(llmClient *llm.Client, twitterTool *tools.TwitterTool) *SentimentAgent {
	return &SentimentAgent{
		llm:         llmClient,
		twitterTool: twitterTool,
	}
}

func (a *SentimentAgent) Name() string { return "SentimentAgent" }

// Analyze fetches social posts and classifies overall market sentiment
func (a *SentimentAgent) Analyze(ctx context.Context, plan *model.AnalysisPlan) (*model.SentimentResult, error) {
	log.Printf("[SentimentAgent] Analyzing sentiment for: %s", plan.DisplayName)

	// Fetch social posts
	query := fmt.Sprintf("%s %s crypto", plan.DisplayName, plan.Symbol)
	posts, err := a.twitterTool.SearchPosts(ctx, query, 20)
	if err != nil {
		log.Printf("[SentimentAgent] Warning: social media search failed: %v", err)
		// Fall through to LLM-only analysis
	}

	log.Printf("[SentimentAgent] Collected %d social posts", len(posts))

	// Build posts text for LLM analysis
	postsText := buildPostsText(posts)

	// Use LLM to analyze sentiment
	sentiment, err := a.classifySentiment(ctx, plan, postsText)
	if err != nil {
		return nil, fmt.Errorf("SentimentAgent LLM classification failed: %w", err)
	}

	sentiment.Posts = posts
	sentiment.SampleCount = len(posts)
	sentiment.Symbol = plan.Symbol

	log.Printf("[SentimentAgent] Sentiment: %s (bullish=%.0f%% bearish=%.0f%%)",
		sentiment.OverallSentiment, sentiment.BullishScore, sentiment.BearishScore)

	return sentiment, nil
}

func (a *SentimentAgent) classifySentiment(ctx context.Context, plan *model.AnalysisPlan, postsText string) (*model.SentimentResult, error) {
	systemP := `You are a crypto market sentiment analyst. Analyze the provided social media posts and news context to determine market sentiment.

Respond ONLY with valid JSON in this exact format:
{
  "overall_sentiment": "bullish|bearish|neutral",
  "bullish_score": 65,
  "bearish_score": 20,
  "neutral_score": 15,
  "summary": "Brief 2-3 sentence summary of overall market sentiment"
}

Rules:
- bullish_score + bearish_score + neutral_score must equal 100
- Be objective and data-driven
- Consider both retail and institutional perspectives`

	userMsg := fmt.Sprintf("Asset: %s (%s)\nFocus: %s\n\nSocial Media Posts:\n%s",
		plan.DisplayName, plan.Symbol, plan.Focus, postsText)

	response, err := a.llm.Chat(ctx, systemP, userMsg)
	if err != nil {
		return nil, err
	}

	jsonStr := extractJSON(response)
	if jsonStr == "" {
		// Return neutral sentiment if parsing fails
		return &model.SentimentResult{
			OverallSentiment: "neutral",
			BullishScore:     33,
			BearishScore:     33,
			NeutralScore:     34,
			Summary:          "Unable to determine sentiment from available data.",
		}, nil
	}

	var result model.SentimentResult
	if err := json.Unmarshal([]byte(jsonStr), &result); err != nil {
		return nil, fmt.Errorf("failed to parse sentiment JSON: %w", err)
	}
	return &result, nil
}

func buildPostsText(posts []model.SocialPost) string {
	if len(posts) == 0 {
		return "No social media posts available."
	}

	var sb strings.Builder
	limit := len(posts)
	if limit > 15 {
		limit = 15
	}
	for i := 0; i < limit; i++ {
		p := posts[i]
		sb.WriteString(fmt.Sprintf("[%s] @%s (likes:%d): %s\n\n",
			p.Source, p.Author, p.Likes, p.Text))
	}
	return sb.String()
}
