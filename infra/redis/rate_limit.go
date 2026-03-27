// Package redis provides Redis-backed distributed rate limiting and in-process
// circuit breaking for external tool calls.
//
// ResilientDispatcher wraps a ToolExecutor (defined by caller) and enforces:
//   1. Distributed rate limiting via go-redis/redis_rate (sliding window, Lua)
//   2. Per-tool in-process circuit breaker (Closed → Open → HalfOpen)
//   3. Exponential back-off retry (up to maxRetries)
//   4. Optional per-tool fallback function
package redis

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/go-redis/redis_rate/v10"
	redisc "github.com/redis/go-redis/v9"

	"crypto-analysis-agent/observability"
)

// ──────────────────────────────────────────────────────────────────────────────
// Circuit Breaker — sliding-window, three-state (Closed / Open / HalfOpen)
// ──────────────────────────────────────────────────────────────────────────────

type cbState int

const (
	cbClosed   cbState = iota
	cbOpen             // fast-fail
	cbHalfOpen         // one probe allowed
)

// CircuitBreakerConfig configures thresholds for one circuit breaker.
type CircuitBreakerConfig struct {
	FailureThreshold int           // failures within WindowSize that open the circuit
	WindowSize       time.Duration // sliding window duration
	OpenDuration     time.Duration // how long to stay open before moving to HalfOpen
}

// DefaultCBConfig is the circuit-breaker config applied to every tool by default.
var DefaultCBConfig = CircuitBreakerConfig{
	FailureThreshold: 5,
	WindowSize:       30 * time.Second,
	OpenDuration:     60 * time.Second,
}

type circuitBreaker struct {
	mu        sync.Mutex
	cfg       CircuitBreakerConfig
	state     cbState
	failures  []time.Time
	openedAt  time.Time
	halfProbe bool
}

func newCircuitBreaker(cfg CircuitBreakerConfig) *circuitBreaker {
	return &circuitBreaker{cfg: cfg}
}

func (cb *circuitBreaker) allow() error {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	now := time.Now()
	switch cb.state {
	case cbOpen:
		if now.Sub(cb.openedAt) >= cb.cfg.OpenDuration {
			cb.state = cbHalfOpen
			cb.halfProbe = false
			log.Printf("[circuit-breaker] -> HalfOpen")
		} else {
			return fmt.Errorf("circuit open, retry after %s",
				cb.openedAt.Add(cb.cfg.OpenDuration).Sub(now).Round(time.Second))
		}
	case cbHalfOpen:
		if cb.halfProbe {
			return fmt.Errorf("circuit half-open, probe in-flight")
		}
		cb.halfProbe = true
	}
	return nil
}

func (cb *circuitBreaker) recordSuccess() {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	if cb.state == cbHalfOpen {
		log.Printf("[circuit-breaker] -> Closed (probe ok)")
	}
	cb.state = cbClosed
	cb.failures = nil
	cb.halfProbe = false
}

func (cb *circuitBreaker) recordFailure() {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-cb.cfg.WindowSize)
	fresh := cb.failures[:0]
	for _, t := range cb.failures {
		if t.After(cutoff) {
			fresh = append(fresh, t)
		}
	}
	fresh = append(fresh, now)
	cb.failures = fresh

	if cb.state == cbHalfOpen {
		cb.state = cbOpen
		cb.openedAt = now
		cb.halfProbe = false
		log.Printf("[circuit-breaker] -> Open (probe failed)")
		return
	}
	if len(cb.failures) >= cb.cfg.FailureThreshold {
		cb.state = cbOpen
		cb.openedAt = now
		log.Printf("[circuit-breaker] -> Open (%d failures in %s)",
			len(cb.failures), cb.cfg.WindowSize)
	}
}

func (cb *circuitBreaker) gaugeValue() float64 {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	switch cb.state {
	case cbClosed:
		return 0
	case cbHalfOpen:
		return 1
	case cbOpen:
		return 2
	}
	return 0
}

func (cb *circuitBreaker) statusString(openedAt time.Time, openDur time.Duration) string {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	switch cb.state {
	case cbClosed:
		return "closed"
	case cbOpen:
		return fmt.Sprintf("open (until %s)", openedAt.Add(openDur).Format("15:04:05"))
	case cbHalfOpen:
		return "half-open"
	}
	return "unknown"
}

// ──────────────────────────────────────────────────────────────────────────────
// Rate Limiter config
// ──────────────────────────────────────────────────────────────────────────────

// RateLimiterConfig configures a per-tool Redis sliding-window rate limit.
type RateLimiterConfig struct {
	Rate redis_rate.Limit // e.g. redis_rate.PerMinute(30)
}

// DefaultRateLimits provides sensible defaults keyed by tool name.
var DefaultRateLimits = map[string]RateLimiterConfig{
	"get_crypto_price":       {Rate: redis_rate.PerMinute(30)}, // CoinGecko free tier
	"get_technical_analysis": {Rate: redis_rate.PerMinute(30)}, // same CoinGecko backend
	"search_crypto_news":     {Rate: redis_rate.PerHour(100)},  // NewsAPI free: 100/day
	"search_social_media":    {Rate: redis_rate.PerMinute(10)}, // Twitter basic
	"get_onchain_data":       {Rate: redis_rate.PerMinute(60)}, // blockchain.com
	"get_macro_indicators":   {Rate: redis_rate.PerMinute(12)}, // alternative.me ~1/5s
	"rag_search":             {Rate: redis_rate.PerSecond(20)}, // local Milvus
}

// ──────────────────────────────────────────────────────────────────────────────
// ToolExecutor — interface implemented by tools.ToolDispatcher
// ──────────────────────────────────────────────────────────────────────────────

// ToolExecutor is the narrow interface that ResilientDispatcher needs from the
// tool layer.  tools.ToolDispatcher satisfies this interface.
type ToolExecutor interface {
	Execute(ctx context.Context, name string, args map[string]interface{}) (string, error)
	ToolNames() []string
	// Get returns a tool by name. Used by the resilience wrapper to expose
	// individual tool definitions to callers (e.g. for LLM tool schema building).
	Get(name string) (interface{}, bool)
}

// FallbackFn is invoked when the circuit is open or all retries are exhausted.
type FallbackFn func(ctx context.Context, args map[string]interface{}) (string, error)

// ──────────────────────────────────────────────────────────────────────────────
// ResilientDispatcher
// ──────────────────────────────────────────────────────────────────────────────

// ResilientDispatcher wraps a ToolExecutor adding:
//   - Per-tool Redis sliding-window rate limiter (go-redis/redis_rate)
//   - Per-tool in-process circuit breaker
//   - Exponential back-off retry (max 3 attempts)
//   - Optional per-tool fallback function
type ResilientDispatcher struct {
	inner      ToolExecutor
	limiter    *redis_rate.Limiter
	cbs        map[string]*circuitBreaker
	rateCfgs   map[string]RateLimiterConfig
	fallbacks  map[string]FallbackFn
	mu         sync.RWMutex
	maxRetries int
}

// NewResilientDispatcher wraps inner with resilience layers.
// Pass a non-nil *redis.Client to enable distributed rate limiting; pass nil
// to run without rate limiting (circuit breaker + retry still active).
func NewResilientDispatcher(inner ToolExecutor, rdb *redisc.Client) *ResilientDispatcher {
	d := &ResilientDispatcher{
		inner:      inner,
		cbs:        make(map[string]*circuitBreaker),
		rateCfgs:   make(map[string]RateLimiterConfig),
		fallbacks:  make(map[string]FallbackFn),
		maxRetries: 3,
	}
	if rdb != nil {
		d.limiter = redis_rate.NewLimiter(rdb)
		log.Printf("[infra/redis] distributed rate limiter enabled")
	} else {
		log.Printf("[infra/redis] Redis unavailable — rate limiting disabled")
	}
	for name, cfg := range DefaultRateLimits {
		d.rateCfgs[name] = cfg
	}
	for _, name := range inner.ToolNames() {
		d.cbs[name] = newCircuitBreaker(DefaultCBConfig)
	}
	return d
}

// WithFallback registers a fallback function for toolName.
func (d *ResilientDispatcher) WithFallback(toolName string, fn FallbackFn) *ResilientDispatcher {
	d.mu.Lock()
	d.fallbacks[toolName] = fn
	d.mu.Unlock()
	return d
}

// WithCircuitBreaker overrides the circuit-breaker config for toolName.
func (d *ResilientDispatcher) WithCircuitBreaker(toolName string, cfg CircuitBreakerConfig) *ResilientDispatcher {
	d.mu.Lock()
	d.cbs[toolName] = newCircuitBreaker(cfg)
	d.mu.Unlock()
	return d
}

// WithRateLimiter overrides the rate-limit config for toolName.
func (d *ResilientDispatcher) WithRateLimiter(toolName string, cfg RateLimiterConfig) *ResilientDispatcher {
	d.mu.Lock()
	d.rateCfgs[toolName] = cfg
	d.mu.Unlock()
	return d
}

// Execute dispatches a tool call: rate-limit → circuit-break → retry → fallback.
func (d *ResilientDispatcher) Execute(ctx context.Context, name string, args map[string]interface{}) (string, error) {
	ctx, span := observability.Start(ctx, "tool.execute", "tool", name)
	defer span.End()

	d.mu.RLock()
	cb := d.cbs[name]
	rateCfg, hasRate := d.rateCfgs[name]
	fallback := d.fallbacks[name]
	d.mu.RUnlock()

	start := time.Now()

	// ── 1. Distributed rate limit ──────────────────────────────────────────
	if d.limiter != nil && hasRate {
		key := "ratelimit:tool:" + name
		for {
			res, err := d.limiter.Allow(ctx, key, rateCfg.Rate)
			if err != nil {
				log.Printf("[infra/redis] rate limiter error for '%s': %v (skipping limit)", name, err)
				break
			}
			if res.Allowed > 0 {
				break
			}
			observability.M.RateLimitHits.WithLabelValues(name).Inc()
			wait := res.RetryAfter
			if wait <= 0 {
				wait = 200 * time.Millisecond
			}
			log.Printf("[infra/redis] tool=%s rate limited, retry after %s", name, wait.Round(time.Millisecond))
			select {
			case <-ctx.Done():
				return "", fmt.Errorf("rate limit wait cancelled for '%s': %w", name, ctx.Err())
			case <-time.After(wait):
			}
		}
	}

	// ── 2. Ensure circuit breaker ──────────────────────────────────────────
	if cb == nil {
		d.mu.Lock()
		if d.cbs[name] == nil {
			d.cbs[name] = newCircuitBreaker(DefaultCBConfig)
		}
		cb = d.cbs[name]
		d.mu.Unlock()
	}

	if err := cb.allow(); err != nil {
		span.RecordError(err)
		observability.M.ToolCallsTotal.WithLabelValues(name, "circuit_open").Inc()
		observability.M.CircuitState.WithLabelValues(name).Set(2)
		log.Printf("[infra/redis] tool=%s circuit open: %v", name, err)
		if fallback != nil {
			observability.M.ToolCallsTotal.WithLabelValues(name, "fallback").Inc()
			return fallback(ctx, args)
		}
		return "", fmt.Errorf("tool '%s' unavailable (circuit open): %w", name, err)
	}

	// ── 3. Retry with exponential back-off ────────────────────────────────
	var lastErr error
	for attempt := 0; attempt <= d.maxRetries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1<<uint(attempt-1)) * 500 * time.Millisecond
			log.Printf("[infra/redis] tool=%s retry %d/%d after %s", name, attempt, d.maxRetries, backoff)
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		result, err := d.inner.Execute(ctx, name, args)
		if err == nil {
			cb.recordSuccess()
			observability.M.CircuitState.WithLabelValues(name).Set(0)
			observability.M.ToolCallsTotal.WithLabelValues(name, "ok").Inc()
			observability.M.ToolCallDuration.WithLabelValues(name).Observe(time.Since(start).Seconds())
			span.SetAttr("attempts", fmt.Sprintf("%d", attempt+1))
			return result, nil
		}
		lastErr = err
		span.RecordError(err)
		log.Printf("[infra/redis] tool=%s attempt %d failed: %v", name, attempt+1, err)
		cb.recordFailure()
		observability.M.CircuitState.WithLabelValues(name).Set(cb.gaugeValue())
		if ctx.Err() != nil {
			break
		}
	}

	observability.M.ToolCallsTotal.WithLabelValues(name, "error").Inc()
	observability.M.ToolCallDuration.WithLabelValues(name).Observe(time.Since(start).Seconds())

	if fallback != nil {
		log.Printf("[infra/redis] tool=%s retries exhausted, using fallback", name)
		observability.M.ToolCallsTotal.WithLabelValues(name, "fallback").Inc()
		return fallback(ctx, args)
	}
	return "", fmt.Errorf("tool '%s' failed after %d attempts: %w", name, d.maxRetries+1, lastErr)
}

// ToolNames returns all registered tool names.
func (d *ResilientDispatcher) ToolNames() []string {
	return d.inner.ToolNames()
}

// Get delegates to the underlying ToolExecutor.
func (d *ResilientDispatcher) Get(name string) (interface{}, bool) {
	return d.inner.Get(name)
}

// CircuitStatus returns per-tool circuit-breaker state for monitoring.
func (d *ResilientDispatcher) CircuitStatus() map[string]string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make(map[string]string, len(d.cbs))
	for name, cb := range d.cbs {
		out[name] = cb.statusString(cb.openedAt, cb.cfg.OpenDuration)
	}
	return out
}
