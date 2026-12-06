package applog

import (
	"context"
	"log/slog"
	"sync/atomic"
)

// Named returns a logger that stamps name as the record's "logger" field.
//
// The returned logger resolves slog.Default() on every call, so it is safe to
// create at package scope, before Setup has run, and it follows any later
// Setup (or test reconfiguration) automatically:
//
//	var logger = applog.Named("repository.user")
func Named(name string) *slog.Logger {
	return slog.New(&lazyHandler{name: name})
}

// lazyOp is a deferred WithAttrs or WithGroup call.
type lazyOp struct {
	// group, when non-empty, is a WithGroup name.
	group string
	// attrs are WithAttrs arguments.
	attrs []slog.Attr
}

// lazyCache remembers the derived handler for one default logger.
type lazyCache struct {
	// base is the default logger the derived handler was built from.
	base *slog.Logger
	// derived is the handler to use while base is still the default.
	derived slog.Handler
}

// lazyHandler defers choosing its destination until a record is logged.
type lazyHandler struct {
	// name is the logger name to stamp.
	name string
	// ops replays With* calls onto whichever handler is current.
	ops []lazyOp
	// cache avoids rebuilding the derived handler for every record.
	cache atomic.Pointer[lazyCache]
}

// resolve returns the current default handler specialised with the logger
// name and any replayed With* calls.
func (l *lazyHandler) resolve() slog.Handler {
	// Keying the cache on the *slog.Logger (always comparable) detects a
	// SetDefault without comparing handler values, which may be uncomparable.
	base := slog.Default()
	if c := l.cache.Load(); c != nil && c.base == base {
		return c.derived
	}
	var h slog.Handler
	if ah, ok := base.Handler().(*Handler); ok {
		// Our own handler carries the name natively.
		h = ah.Named(l.name)
	} else {
		// Any other handler (tests, before Setup) gets it as a plain attribute.
		h = base.Handler().WithAttrs([]slog.Attr{slog.String("logger", l.name)})
	}
	for _, op := range l.ops {
		if op.group != "" {
			h = h.WithGroup(op.group)
		} else {
			h = h.WithAttrs(op.attrs)
		}
	}
	l.cache.Store(&lazyCache{base: base, derived: h})
	return h
}

// Enabled reports whether the current default handler would log level.
func (l *lazyHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return l.resolve().Enabled(ctx, level)
}

// Handle forwards the record to the current default handler.
func (l *lazyHandler) Handle(ctx context.Context, r slog.Record) error {
	return l.resolve().Handle(ctx, r)
}

// WithAttrs records the call to replay it on the resolved handler.
func (l *lazyHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return l
	}
	return &lazyHandler{name: l.name, ops: appendOp(l.ops, lazyOp{attrs: attrs})}
}

// WithGroup records the call to replay it on the resolved handler.
func (l *lazyHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return l
	}
	return &lazyHandler{name: l.name, ops: appendOp(l.ops, lazyOp{group: name})}
}

// appendOp returns a copy of ops with op appended, never aliasing ops.
func appendOp(ops []lazyOp, op lazyOp) []lazyOp {
	out := make([]lazyOp, len(ops), len(ops)+1)
	copy(out, ops)
	return append(out, op)
}
