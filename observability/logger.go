// Package observability — structured slog logger with trace context propagation.
//
// Design goals:
//   - Uses Go 1.21+ stdlib log/slog (zero extra deps)
//   - Context-aware: FromCtx(ctx) auto-enriches with trace_id + span_id
//   - JSON handler in production (LOG_FORMAT=json or GIN_MODE=release),
//     pretty text handler in development (default)
//   - Package-level L variable + convenience wrappers Info/Warn/Error/Debug
//
// Usage:
//
//	observability.Info(ctx, "react done", "task_id", taskID, "cycles", 3)
//	observability.FromCtx(ctx).With("symbol", "bitcoin").Info("price fetched")
package observability

import (
	"context"
	"log/slog"
	"os"
)

// L is the global structured logger. Use FromCtx(ctx) in hot paths to get
// a logger pre-enriched with trace_id and span_id.
var L = newLogger()

func newLogger() *slog.Logger {
	level := slog.LevelInfo
	switch os.Getenv("LOG_LEVEL") {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}

	opts := &slog.HandlerOptions{Level: level}

	if os.Getenv("LOG_FORMAT") == "json" || os.Getenv("GIN_MODE") == "release" {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}

// FromCtx returns a logger pre-enriched with trace_id and span_id extracted
// from ctx via the in-process Tracer. Falls back to the global L if no span.
func FromCtx(ctx context.Context) *slog.Logger {
	traceID, spanID := SpanFromContext(ctx)
	if traceID == "" {
		return L
	}
	return L.With(
		slog.String("trace_id", traceID),
		slog.String("span_id", spanID),
	)
}

// ──────────────────────────────────────────────
// Convenience package-level wrappers
// ──────────────────────────────────────────────

// Info logs at INFO level, enriched with trace context.
func Info(ctx context.Context, msg string, args ...any) {
	FromCtx(ctx).Info(msg, args...)
}

// Warn logs at WARN level, enriched with trace context.
func Warn(ctx context.Context, msg string, args ...any) {
	FromCtx(ctx).Warn(msg, args...)
}

// Error logs at ERROR level, enriched with trace context.
func Error(ctx context.Context, msg string, args ...any) {
	FromCtx(ctx).Error(msg, args...)
}

// Debug logs at DEBUG level, enriched with trace context.
func Debug(ctx context.Context, msg string, args ...any) {
	FromCtx(ctx).Debug(msg, args...)
}

