package agent

import (
	"context"
	"fmt"
	"log"

	"crypto-analysis-agent/mcp"
	"crypto-analysis-agent/model"
	"crypto-analysis-agent/tools"
)

// ResearchAgent collects news and information about a cryptocurrency
type ResearchAgent struct {
	mcpClient *mcp.Client
	newsTool  *tools.NewsTool
}

func NewResearchAgent(mcpClient *mcp.Client, newsTool *tools.NewsTool) *ResearchAgent {
	return &ResearchAgent{
		mcpClient: mcpClient,
		newsTool:  newsTool,
	}
}

func (a *ResearchAgent) Name() string { return "ResearchAgent" }

// Research fetches news for the given plan
func (a *ResearchAgent) Research(ctx context.Context, plan *model.AnalysisPlan) (*model.NewsResult, error) {
	log.Printf("[ResearchAgent] Searching news for: %s (%s)", plan.DisplayName, plan.Focus)

	queries := buildNewsQueries(plan)
	var allItems []model.NewsItem
	seen := make(map[string]bool)

	for _, q := range queries {
		result, err := a.newsTool.SearchNews(ctx, q, 8)
		if err != nil {
			log.Printf("[ResearchAgent] Warning: news search failed for '%s': %v", q, err)
			continue
		}
		for _, item := range result.Items {
			if !seen[item.URL] {
				seen[item.URL] = true
				allItems = append(allItems, item)
			}
		}
	}

	// Limit to top 15 articles
	if len(allItems) > 15 {
		allItems = allItems[:15]
	}

	log.Printf("[ResearchAgent] Found %d unique news articles", len(allItems))
	return &model.NewsResult{
		Query: queries[0],
		Items: allItems,
		Total: len(allItems),
	}, nil
}

func buildNewsQueries(plan *model.AnalysisPlan) []string {
	queries := []string{
		fmt.Sprintf("%s %s", plan.DisplayName, plan.Focus),
		fmt.Sprintf("%s cryptocurrency news", plan.DisplayName),
		fmt.Sprintf("%s price", plan.DisplayName),
	}
	return queries
}
