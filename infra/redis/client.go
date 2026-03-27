// Package redis provides the Redis infrastructure client and shared key
// helpers for the crypto-analysis-agent.
//
// All Redis-dependent subsystems (session memory, price cache, analysis cache,
// workflow checkpoint, rate limiter) obtain their *redis.Client from here
// so connection parameters live in exactly one place.
package redis

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/redis/go-redis/v9"

	"crypto-analysis-agent/config"
)

// Client wraps *redis.Client to allow future extension (metrics, tracing, etc.)
// without changing call sites.
type Client struct {
	*redis.Client
}

// New creates a Redis client and verifies connectivity with a Ping.
// Returns an error if Redis is unreachable — callers should treat this as
// non-fatal and disable Redis-dependent features gracefully.
func New(cfg *config.Config) (*Client, error) {
	rdb := redis.NewClient(&redis.Options{
		Addr:     cfg.RedisAddr,
		Password: cfg.RedisPassword,
		DB:       cfg.RedisDB,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if err := rdb.Ping(ctx).Err(); err != nil {
		_ = rdb.Close()
		return nil, fmt.Errorf("redis: connection failed at %s: %w", cfg.RedisAddr, err)
	}

	log.Printf("[infra/redis] connected at %s db=%d", cfg.RedisAddr, cfg.RedisDB)
	return &Client{rdb}, nil
}

// Underlying returns the raw *redis.Client for libraries that require it
// directly (e.g. go-redis/redis_rate).
func (c *Client) Underlying() *redis.Client {
	return c.Client
}
