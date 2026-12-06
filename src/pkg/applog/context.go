package applog

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
)

// ctxKey is the private type for context keys so they cannot collide with
// keys defined in other packages.
type ctxKey int

const (
	// runIDKey stores a run ID override in a context.
	runIDKey ctxKey = iota
	// attrsKey stores ambient attributes in a context.
	attrsKey
)

// NewRunID returns a fresh 32-character hex ID suitable for a run or request.
func NewRunID() string {
	// A UUID4 without dashes keeps parity with the Python implementation.
	return newUUID4Hex()
}

// newUUID4Hex returns a random RFC 4122 version 4 UUID as 32 hex characters.
func newUUID4Hex() string {
	// Sixteen random bytes carry the 122 random bits of a UUID4.
	var b [16]byte
	// crypto/rand never returns an error on supported platforms; if it ever
	// does, the zero-filled remainder still yields a well-formed ID.
	_, _ = rand.Read(b[:])
	// Stamp the version (4) and variant (10xx) bits.
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	// Hex-encode without separators.
	return hex.EncodeToString(b[:])
}

// ContextWithRunID returns a context whose log records carry runID instead of the
// process-wide run ID. Use it for a sub-unit of work (a job, a batch item)
// that deserves its own correlation ID.
func ContextWithRunID(ctx context.Context, runID string) context.Context {
	return context.WithValue(ctx, runIDKey, runID)
}

// RunIDFromContext returns the run ID override stored by ContextWithRunID, or ""
// when the context has none.
func RunIDFromContext(ctx context.Context) string {
	// A nil context is tolerated because slog callers sometimes pass one.
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(runIDKey).(string)
	return id
}

// ContextWithAttrs returns a context carrying ambient attributes. Every record
// logged with that context (via the *Context logging methods) gets the
// attributes added under "extra", at every layer of the call stack, without
// each layer having to pass them along.
func ContextWithAttrs(ctx context.Context, attrs ...slog.Attr) context.Context {
	// Copy the existing slice so sibling contexts never share a backing array.
	existing := attrsFromContext(ctx)
	merged := make([]slog.Attr, 0, len(existing)+len(attrs))
	merged = append(merged, existing...)
	merged = append(merged, attrs...)
	return context.WithValue(ctx, attrsKey, merged)
}

// attrsFromContext returns the ambient attributes stored in ctx, if any.
func attrsFromContext(ctx context.Context) []slog.Attr {
	// A nil context is tolerated because slog callers sometimes pass one.
	if ctx == nil {
		return nil
	}
	attrs, _ := ctx.Value(attrsKey).([]slog.Attr)
	return attrs
}
