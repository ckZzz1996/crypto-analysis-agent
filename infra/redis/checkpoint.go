package redis

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	redisc "github.com/redis/go-redis/v9"
)

const defaultCheckpointTTL = time.Hour

// CheckpointStore persists workflow state snapshots so a pipeline can be
// resumed after a crash without re-running completed nodes.
type CheckpointStore struct {
	client *redisc.Client
	ttl    time.Duration
}

// NewCheckpointStore creates a checkpoint store backed by Redis.
// If client is nil, Save/Load/Delete are no-ops.
func NewCheckpointStore(client *redisc.Client, ttl time.Duration) *CheckpointStore {
	if ttl == 0 {
		ttl = defaultCheckpointTTL
	}
	return &CheckpointStore{client: client, ttl: ttl}
}

// checkpointSnapshot is the JSON-serializable envelope stored in Redis.
type checkpointSnapshot struct {
	AfterNode string          `json:"after_node"`
	StateJSON json.RawMessage `json:"state"`
}

func checkpointKey(requestID string) string {
	return fmt.Sprintf("checkpoint:%s", requestID)
}

// Save persists state after node afterNode completes.
// statePayload must be JSON-marshallable.
func (s *CheckpointStore) Save(ctx context.Context, requestID, afterNode string, statePayload interface{}) error {
	if s.client == nil {
		return nil
	}
	stateBytes, err := json.Marshal(statePayload)
	if err != nil {
		return fmt.Errorf("checkpoint: marshal state: %w", err)
	}
	snap := checkpointSnapshot{AfterNode: afterNode, StateJSON: stateBytes}
	b, err := json.Marshal(snap)
	if err != nil {
		return fmt.Errorf("checkpoint: marshal envelope: %w", err)
	}
	if err := s.client.Set(ctx, checkpointKey(requestID), b, s.ttl).Err(); err != nil {
		return fmt.Errorf("checkpoint: redis set: %w", err)
	}
	log.Printf("[infra/redis/checkpoint] saved after '%s' for %s (%d bytes)", afterNode, requestID, len(b))
	return nil
}

// LoadRaw returns the last-saved node name and raw state JSON for requestID.
// Returns ("", nil, nil) if no checkpoint exists.
func (s *CheckpointStore) LoadRaw(ctx context.Context, requestID string) (string, json.RawMessage, error) {
	if s.client == nil {
		return "", nil, fmt.Errorf("checkpoint: redis client is nil")
	}
	b, err := s.client.Get(ctx, checkpointKey(requestID)).Bytes()
	if err == redisc.Nil {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("checkpoint: redis get: %w", err)
	}
	var snap checkpointSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return "", nil, fmt.Errorf("checkpoint: unmarshal: %w", err)
	}
	log.Printf("[infra/redis/checkpoint] loaded after '%s' for %s", snap.AfterNode, requestID)
	return snap.AfterNode, snap.StateJSON, nil
}

// Delete removes the checkpoint after successful pipeline completion.
func (s *CheckpointStore) Delete(ctx context.Context, requestID string) error {
	if s.client == nil {
		return nil
	}
	return s.client.Del(ctx, checkpointKey(requestID)).Err()
}
