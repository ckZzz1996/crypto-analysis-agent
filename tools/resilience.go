package tools

import (
	"context"

	redisc "github.com/redis/go-redis/v9"

	infraredis "crypto-analysis-agent/infra/redis"
)

// Re-export infra types so call sites in other packages don't need to change.
type (
	CircuitBreakerConfig = infraredis.CircuitBreakerConfig
	RateLimiterConfig    = infraredis.RateLimiterConfig
	FallbackFn           = infraredis.FallbackFn
)

// ResilientDispatcher wraps ToolDispatcher with distributed rate limiting,
// circuit breaking, retry, and fallback.  All logic lives in infra/redis.
type ResilientDispatcher struct {
	inner *infraredis.ResilientDispatcher
}

// toolExecutorAdapter adapts *ToolDispatcher to satisfy infraredis.ToolExecutor.
// ToolDispatcher.Get returns (Tool, bool); ToolExecutor requires (interface{}, bool).
type toolExecutorAdapter struct {
	d *ToolDispatcher
}

func (a *toolExecutorAdapter) Execute(ctx context.Context, name string, args map[string]interface{}) (string, error) {
	return a.d.Execute(ctx, name, args)
}

func (a *toolExecutorAdapter) ToolNames() []string {
	return a.d.ToolNames()
}

func (a *toolExecutorAdapter) Get(name string) (interface{}, bool) {
	return a.d.Get(name)
}

// NewResilientDispatcher creates a ResilientDispatcher.
// Pass a non-nil *redis.Client to enable distributed rate limiting.
func NewResilientDispatcher(base *ToolDispatcher, rdb *redisc.Client) *ResilientDispatcher {
	return &ResilientDispatcher{
		inner: infraredis.NewResilientDispatcher(&toolExecutorAdapter{d: base}, rdb),
	}
}

func (d *ResilientDispatcher) WithFallback(toolName string, fn FallbackFn) *ResilientDispatcher {
	d.inner.WithFallback(toolName, fn)
	return d
}

func (d *ResilientDispatcher) WithCircuitBreaker(toolName string, cfg CircuitBreakerConfig) *ResilientDispatcher {
	d.inner.WithCircuitBreaker(toolName, cfg)
	return d
}

func (d *ResilientDispatcher) WithRateLimiter(toolName string, cfg RateLimiterConfig) *ResilientDispatcher {
	d.inner.WithRateLimiter(toolName, cfg)
	return d
}

// Execute dispatches to the inner resilient dispatcher.
func (d *ResilientDispatcher) Execute(ctx context.Context, name string, args map[string]interface{}) (string, error) {
	return d.inner.Execute(ctx, name, args)
}

// Get delegates to the underlying ToolDispatcher.
func (d *ResilientDispatcher) Get(name string) (Tool, bool) {
	t, ok := d.inner.Get(name)
	if !ok {
		return nil, false
	}
	tool, ok := t.(Tool)
	return tool, ok
}

// ToolNames returns all registered tool names.
func (d *ResilientDispatcher) ToolNames() []string {
	return d.inner.ToolNames()
}

// CircuitStatus returns per-tool circuit-breaker state for the health endpoint.
func (d *ResilientDispatcher) CircuitStatus() map[string]string {
	return d.inner.CircuitStatus()
}
