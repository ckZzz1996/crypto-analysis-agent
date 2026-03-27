package mcp

import (
	"context"
	"fmt"
	"sync"

	"github.com/tmc/langchaingo/llms"

	"crypto-analysis-agent/llm"
	"crypto-analysis-agent/tools"
)

// Server is the MCP Tool Server that registers and dispatches tools.
// It bridges between our tools.Tool interface and langchaingo llms.Tool.
// It also manages a SkillRegistry for reusable prompt templates.
type Server struct {
	mu     sync.RWMutex
	tools  map[string]tools.Tool
	Skills *SkillRegistry
}

// NewServer creates a new MCP Server
func NewServer() *Server {
	return &Server{
		tools:  make(map[string]tools.Tool),
		Skills: NewSkillRegistry(),
	}
}

// Register adds a tool to the server
func (s *Server) Register(t tools.Tool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tools[t.Name()] = t
}

// ListTools returns all registered tool definitions as langchaingo llms.Tool
func (s *Server) ListTools() []llms.Tool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]llms.Tool, 0, len(s.tools))
	for _, t := range s.tools {
		result = append(result, tools.ToLLMTool(t))
	}
	return result
}

// ListToolDefinitions returns all registered tools as our llm.ToolDefinition
func (s *Server) ListToolDefinitions() []llm.ToolDefinition {
	s.mu.RLock()
	defer s.mu.RUnlock()

	defs := make([]llm.ToolDefinition, 0, len(s.tools))
	for _, t := range s.tools {
		defs = append(defs, llm.ToolDefinition{
			Name:        t.Name(),
			Description: t.Description(),
			Parameters:  t.Parameters(),
		})
	}
	return defs
}

// Execute dispatches a tool call by name
func (s *Server) Execute(ctx context.Context, toolName string, args map[string]interface{}) (string, error) {
	s.mu.RLock()
	t, ok := s.tools[toolName]
	s.mu.RUnlock()

	if !ok {
		return "", fmt.Errorf("tool '%s' not found", toolName)
	}

	return t.Execute(ctx, args)
}

// Count returns the number of registered tools
func (s *Server) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.tools)
}
