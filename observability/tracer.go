// Package observability provides lightweight distributed tracing for the
// crypto-analysis-agent pipeline.
//
// Design goals:
//   - Zero external dependencies (uses only stdlib)
//   - Drop-in compatible interface: if you later add go.opentelemetry.io/otel,
//     swap the Tracer implementation without changing call sites
//   - Spans carry: operation name, start/end time, attributes (k=v pairs), error
//   - Exported via structured log lines AND an in-memory ring buffer (last 200 spans)
//     that can be surfaced via /api/v1/traces
//
// Usage:
//
//	ctx, span := observability.Start(ctx, "react_execute.task", "task_id", taskID)
//	defer span.End()
//	span.SetAttr("tool", "get_crypto_price")
//	span.RecordError(err)
package observability

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"
)

// ──────────────────────────────────────────────────────────────────────────────
// Span
// ──────────────────────────────────────────────────────────────────────────────

// Span represents a single unit of work.
type Span struct {
	TraceID   string            `json:"trace_id"`
	SpanID    string            `json:"span_id"`
	ParentID  string            `json:"parent_id,omitempty"`
	Name      string            `json:"name"`
	StartTime time.Time         `json:"start_time"`
	EndTime   time.Time         `json:"end_time,omitempty"`
	Duration  time.Duration     `json:"duration_ms,omitempty"`
	Attrs     map[string]string `json:"attrs,omitempty"`
	Error     string            `json:"error,omitempty"`
	ended     bool
}

// SetAttr sets a key-value attribute on the span.
func (s *Span) SetAttr(key, value string) {
	if s == nil {
		return
	}
	if s.Attrs == nil {
		s.Attrs = make(map[string]string)
	}
	s.Attrs[key] = value
}

// RecordError marks the span as failed and stores the error message.
func (s *Span) RecordError(err error) {
	if s == nil || err == nil {
		return
	}
	s.Error = err.Error()
}

// End closes the span, recording its duration and emitting a structured log line.
func (s *Span) End() {
	if s == nil || s.ended {
		return
	}
	s.ended = true
	s.EndTime = time.Now()
	s.Duration = s.EndTime.Sub(s.StartTime)
	global.record(s)
}

// ──────────────────────────────────────────────────────────────────────────────
// Context key
// ──────────────────────────────────────────────────────────────────────────────

type ctxKey struct{}

type ctxSpan struct {
	traceID string
	spanID  string
}

// ──────────────────────────────────────────────────────────────────────────────
// Tracer
// ──────────────────────────────────────────────────────────────────────────────

// Tracer creates and manages spans.
type Tracer struct {
	mu      sync.Mutex
	ring    []*Span // ring buffer of completed spans
	ringIdx int
	ringCap int
}

var global = &Tracer{ringCap: 500, ring: make([]*Span, 500)}

// Start creates a new span as a child of any span already in ctx.
// Additional key=value pairs can be passed as attrs (must be even count).
//
//	ctx, span := observability.Start(ctx, "plan_step")
//	defer span.End()
func Start(ctx context.Context, name string, attrs ...string) (context.Context, *Span) {
	return global.Start(ctx, name, attrs...)
}

// SpanFromContext returns the active span's IDs from context (empty strings if none).
func SpanFromContext(ctx context.Context) (traceID, spanID string) {
	if v, ok := ctx.Value(ctxKey{}).(*ctxSpan); ok && v != nil {
		return v.traceID, v.spanID
	}
	return "", ""
}

// RecentSpans returns up to n completed spans from the ring buffer (newest first).
func RecentSpans(n int) []*Span {
	return global.RecentSpans(n)
}

func (t *Tracer) Start(ctx context.Context, name string, attrs ...string) (context.Context, *Span) {
	traceID, parentID := SpanFromContext(ctx)
	if traceID == "" {
		traceID = newID()
	}
	spanID := newID()

	span := &Span{
		TraceID:   traceID,
		SpanID:    spanID,
		ParentID:  parentID,
		Name:      name,
		StartTime: time.Now(),
	}
	// Parse attrs pairs
	for i := 0; i+1 < len(attrs); i += 2 {
		span.SetAttr(attrs[i], attrs[i+1])
	}

	newCtx := context.WithValue(ctx, ctxKey{}, &ctxSpan{traceID: traceID, spanID: spanID})
	return newCtx, span
}

func (t *Tracer) record(s *Span) {
	t.mu.Lock()
	t.ring[t.ringIdx%t.ringCap] = s
	t.ringIdx++
	t.mu.Unlock()

	status := "ok"
	if s.Error != "" {
		status = "error"
	}
	attrsJSON, _ := json.Marshal(s.Attrs)
	log.Printf("[trace] trace=%s span=%s parent=%s name=%q status=%s dur=%s attrs=%s err=%q",
		s.TraceID[:8], s.SpanID[:8], shortID(s.ParentID),
		s.Name, status, s.Duration.Round(time.Millisecond),
		attrsJSON, s.Error)
}

func (t *Tracer) RecentSpans(n int) []*Span {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []*Span
	total := t.ringIdx
	start := total - n
	if start < 0 {
		start = 0
	}
	for i := total - 1; i >= start; i-- {
		if s := t.ring[i%t.ringCap]; s != nil {
			out = append(out, s)
		}
	}
	return out
}

func shortID(s string) string {
	if len(s) >= 8 {
		return s[:8]
	}
	return s
}

// newID generates a short random hex ID.
func newID() string {
	return fmt.Sprintf("%x", time.Now().UnixNano()^int64(pseudoRand()))
}

var randState uint64 = 0x123456789abcdef0

func pseudoRand() uint64 {
	randState ^= randState << 13
	randState ^= randState >> 7
	randState ^= randState << 17
	return randState
}
