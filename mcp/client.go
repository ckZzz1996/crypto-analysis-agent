package mcp

import (
	"context"
	"fmt"

	"crypto-analysis-agent/llm"
)

// Client wraps the MCP Server for use by Agents, converting tools to LLM definitions
type Client struct {
	server *Server
}

// NewClient creates a new MCP Client bound to a Server
func NewClient(server *Server) *Client {
	return &Client{server: server}
}

// GetToolDefinitions returns all registered tools as llm.ToolDefinition
func (c *Client) GetToolDefinitions() []llm.ToolDefinition {
	return c.server.ListToolDefinitions()
}

// GetToolDefinitionsByName returns only the specified tools as llm.ToolDefinition
func (c *Client) GetToolDefinitionsByName(names ...string) []llm.ToolDefinition {
	nameSet := make(map[string]bool, len(names))
	for _, n := range names {
		nameSet[n] = true
	}

	all := c.GetToolDefinitions()
	filtered := make([]llm.ToolDefinition, 0)
	for _, d := range all {
		if nameSet[d.Name] {
			filtered = append(filtered, d)
		}
	}
	return filtered
}

// Execute dispatches a tool call
func (c *Client) Execute(ctx context.Context, toolName string, args map[string]interface{}) (string, error) {
	result, err := c.server.Execute(ctx, toolName, args)
	if err != nil {
		return "", fmt.Errorf("MCP tool '%s' execution failed: %w", toolName, err)
	}
	return result, nil
}

// ToolHandler returns a function that can be passed to llm.ChatWithTools
func (c *Client) ToolHandler(ctx context.Context) func(name string, args map[string]interface{}) (string, error) {
	return func(name string, args map[string]interface{}) (string, error) {
		return c.Execute(ctx, name, args)
	}
}

// ── Skill access ────────────────────────────────────────────────────────────

// GetSkill returns a skill by name from the server's SkillRegistry.
func (c *Client) GetSkill(name string) (*Skill, bool) {
	return c.server.Skills.Get(name)
}

// RenderSkill returns the rendered content of a skill with variable substitution.
// Returns empty string if skill is not found.
func (c *Client) RenderSkill(name string, vars map[string]string) string {
	s, ok := c.server.Skills.Get(name)
	if !ok {
		return ""
	}
	return s.Render(vars)
}

// ListSkills returns all registered skills.
func (c *Client) ListSkills() []*Skill {
	return c.server.Skills.ListAll()
}

// ListSkillsByCategory returns skills matching the given category.
func (c *Client) ListSkillsByCategory(category string) []*Skill {
	return c.server.Skills.ListByCategory(category)
}

// SearchSkills returns skills matching the query string.
func (c *Client) SearchSkills(query string) []*Skill {
	return c.server.Skills.Search(query)
}
