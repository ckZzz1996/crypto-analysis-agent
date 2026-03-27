package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	redisc "github.com/redis/go-redis/v9"

	infraredis "crypto-analysis-agent/infra/redis"
)

// RedisCheckpointStore implements the CheckpointStore interface (defined in engine.go)
// by delegating raw JSON I/O to infra/redis.CheckpointStore and handling
// the *State ↔ JSON conversion here in the workflow package.
type RedisCheckpointStore struct {
	inner *infraredis.CheckpointStore
}

// NewRedisCheckpointStore creates a checkpoint store backed by Redis.
// If client is nil, checkpointing is a no-op.
func NewRedisCheckpointStore(client *redisc.Client, ttl time.Duration) *RedisCheckpointStore {
	return &RedisCheckpointStore{inner: infraredis.NewCheckpointStore(client, ttl)}
}

// Save serialises state to JSON and persists it in Redis.
func (s *RedisCheckpointStore) Save(ctx context.Context, requestID, afterNode string, state *State) error {
	return s.inner.Save(ctx, requestID, afterNode, state)
}

// Load retrieves and deserialises the last checkpoint for requestID.
// Returns ("", nil, nil) if no checkpoint exists.
func (s *RedisCheckpointStore) Load(ctx context.Context, requestID string) (string, *State, error) {
	afterNode, raw, err := s.inner.LoadRaw(ctx, requestID)
	if err != nil {
		return "", nil, err
	}
	if raw == nil {
		return "", nil, nil
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return "", nil, fmt.Errorf("checkpoint: unmarshal state: %w", err)
	}
	return afterNode, &st, nil
}

// Delete removes the checkpoint after successful pipeline completion.
func (s *RedisCheckpointStore) Delete(ctx context.Context, requestID string) error {
	return s.inner.Delete(ctx, requestID)
}
