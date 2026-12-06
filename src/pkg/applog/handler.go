package applog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// redacted replaces the value of any attribute whose key looks sensitive.
const redacted = "[REDACTED]"

// timestampLayout renders like Python's isoformat(timespec="milliseconds").
const timestampLayout = "2006-01-02T15:04:05.000-07:00"

// sink is one destination every record is written to.
type sink struct {
	// name labels the destination in internal error reports.
	name string
	// w receives one complete JSON line per call.
	w io.Writer
}

// core is the state shared by a Handler and every handler derived from it
// through WithAttrs, WithGroup or named.
type core struct {
	// cfg is the resolved configuration.
	cfg Config
	// level is the live minimum severity.
	level *slog.LevelVar
	// mu serialises writes so non-thread-safe writers (tests) stay intact.
	mu sync.Mutex
	// sinks are the destinations, written in order.
	sinks []sink
	// redact holds lower-cased key fragments to redact.
	redact []string
	// pid is cached because os.Getpid is called for every record otherwise.
	pid int
	// errMu guards lastReport.
	errMu sync.Mutex
	// lastReport rate-limits internal error reports per sink.
	lastReport map[string]time.Time
}

// timedWriter is implemented by sinks that route a record by its timestamp.
type timedWriter interface {
	// WriteAt writes p, which belongs to a record created at t.
	WriteAt(p []byte, t time.Time) (int, error)
}

// boundAttr is an attribute attached by With, remembered with the group path
// that was open at that moment.
type boundAttr struct {
	// path is the chain of open groups when the attribute was bound.
	path []string
	// attr is the attribute itself.
	attr slog.Attr
}

// Handler is a slog.Handler that renders each record as one JSON Lines entry
// and writes it to every configured sink.
//
// Obtain one through Setup; it is installed as the slog default so existing
// slog (and log) calls need no changes.
type Handler struct {
	// core is shared by all handlers derived from this one.
	core *core
	// name is the logger name stamped on records, "" meaning "derive it".
	name string
	// bound are attributes added through WithAttrs.
	bound []boundAttr
	// groups is the currently open group path.
	groups []string
}

// newHandler builds a Handler writing to sinks.
func newHandler(cfg Config, sinks []sink) *Handler {
	// Lower-case the redaction fragments once instead of per attribute.
	redact := make([]string, 0, len(cfg.RedactKeys))
	for _, k := range cfg.RedactKeys {
		if k = strings.ToLower(strings.TrimSpace(k)); k != "" {
			redact = append(redact, k)
		}
	}
	lv := new(slog.LevelVar)
	lv.Set(cfg.Level)
	return &Handler{core: &core{
		cfg:        cfg,
		level:      lv,
		sinks:      sinks,
		redact:     redact,
		pid:        os.Getpid(),
		lastReport: map[string]time.Time{},
	}}
}

// SetLevel changes the minimum severity at runtime.
func (h *Handler) SetLevel(l slog.Level) { h.core.level.Set(l) }

// Named returns a copy of the handler that stamps name as the record's logger.
func (h *Handler) Named(name string) *Handler {
	c := *h
	c.name = name
	return &c
}

// Enabled reports whether a record at level would be logged.
func (h *Handler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.core.level.Level()
}

// WithAttrs returns a handler whose records always carry attrs.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	// Nothing to add means the receiver can be reused as-is.
	if len(attrs) == 0 {
		return h
	}
	c := *h
	c.bound = make([]boundAttr, len(h.bound), len(h.bound)+len(attrs))
	copy(c.bound, h.bound)
	for _, a := range attrs {
		// Freeze the group path now; later WithGroup calls must not move it.
		c.bound = append(c.bound, boundAttr{path: append([]string(nil), h.groups...), attr: a})
	}
	return &c
}

// WithGroup returns a handler that nests subsequent attributes under name.
func (h *Handler) WithGroup(name string) slog.Handler {
	// slog specifies that an empty group name is a no-op.
	if name == "" {
		return h
	}
	c := *h
	c.groups = append(append([]string(nil), h.groups...), name)
	return &c
}

// exceptionInfo is the "exception" object of the log contract.
type exceptionInfo struct {
	// Type is the Go type of the error.
	Type string `json:"type"`
	// Message is err.Error().
	Message string `json:"message"`
	// Traceback is a stack trace, present only for errors that carry one.
	Traceback string `json:"traceback,omitempty"`
}

// entry is one JSON Lines record. Field order is the output order.
type entry struct {
	Timestamp string         `json:"timestamp"`
	LogID     string         `json:"log_id"`
	Level     string         `json:"level"`
	App       string         `json:"app"`
	RunID     string         `json:"run_id"`
	Logger    string         `json:"logger"`
	Module    string         `json:"module,omitempty"`
	Function  string         `json:"function,omitempty"`
	Line      int            `json:"line,omitempty"`
	Message   string         `json:"message"`
	PID       int            `json:"pid"`
	Extra     map[string]any `json:"extra,omitempty"`
	Exception *exceptionInfo `json:"exception,omitempty"`
}

// bufPool recycles encoding buffers to keep logging allocation-light.
var bufPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

// Handle renders r and writes it to every sink.
//
// slog ignores the returned error, so failures are also reported (rate
// limited) on stderr; one failing sink never prevents the others from
// receiving the record.
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	c := h.core
	// Records created by hand may have no time; stamp them now.
	t := r.Time
	if t.IsZero() {
		t = time.Now()
	}
	if c.cfg.UTC {
		t = t.UTC()
	} else {
		t = t.Local()
	}

	e := entry{
		Timestamp: t.Format(timestampLayout),
		LogID:     newUUID4Hex(),
		Level:     levelName(r.Level),
		App:       c.cfg.AppName,
		RunID:     c.cfg.RunID,
		Logger:    h.name,
		Message:   r.Message,
		PID:       c.pid,
	}
	// A context-scoped run ID overrides the process-wide one.
	if id := RunIDFromContext(ctx); id != "" {
		e.RunID = id
	}

	// Source location comes from the program counter slog captured.
	pkg := h.fillSource(&e, r.PC)
	if e.Logger == "" {
		e.Logger = pkg
	}

	h.fillExtra(ctx, &e, r)

	// Encode into a pooled buffer; Encode appends the trailing newline.
	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer bufPool.Put(buf)
	enc := json.NewEncoder(buf)
	// Keep <, > and & readable instead of < escapes.
	enc.SetEscapeHTML(false)
	if err := enc.Encode(&e); err != nil {
		// Only possible with a pathological attribute; log that fact instead.
		h.report("encode", err)
		return err
	}

	// Write the identical bytes to every sink so copies share one log_id.
	c.mu.Lock()
	defer c.mu.Unlock()
	var firstErr error
	for _, s := range c.sinks {
		var err error
		// Sinks that care about the record's time (daily files) get it.
		if tw, ok := s.w.(timedWriter); ok {
			_, err = tw.WriteAt(buf.Bytes(), t)
		} else {
			_, err = s.w.Write(buf.Bytes())
		}
		if err != nil {
			h.report(s.name, err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// fillSource sets module, function and line from pc and returns the package
// path of the caller (or "" when unknown).
func (h *Handler) fillSource(e *entry, pc uintptr) string {
	// pc is 0 for records that were not produced through a Logger method.
	if pc == 0 {
		return ""
	}
	frame, _ := runtime.CallersFrames([]uintptr{pc}).Next()
	pkg, fn := splitFunction(frame.Function)
	// "module" matches Python's record.module: the source file's stem.
	file := filepath.Base(frame.File)
	e.Module = strings.TrimSuffix(file, filepath.Ext(file))
	e.Function = fn
	e.Line = frame.Line
	return pkg
}

// splitFunction splits "github.com/x/y/pkg.Type.Method" into the package
// path ("github.com/x/y/pkg") and the function ("Type.Method").
func splitFunction(full string) (pkg, fn string) {
	// The package path ends at the first dot after the final slash.
	slash := strings.LastIndex(full, "/")
	dot := strings.Index(full[slash+1:], ".")
	if dot < 0 {
		return "", full
	}
	dot += slash + 1
	return full[:dot], full[dot+1:]
}

// fillExtra builds e.Extra (and e.Exception) from ambient context
// attributes, bound attributes, and the record's own attributes.
func (h *Handler) fillExtra(ctx context.Context, e *entry, r slog.Record) {
	extra := map[string]any{}
	// Ambient attributes (request IDs and the like) come first so that
	// explicit attributes can override them.
	for _, a := range attrsFromContext(ctx) {
		h.insert(extra, nil, a, e)
	}
	for _, b := range h.bound {
		h.insert(extra, b.path, b.attr, e)
	}
	r.Attrs(func(a slog.Attr) bool {
		h.insert(extra, h.groups, a, e)
		return true
	})
	if len(extra) > 0 {
		e.Extra = extra
	}
}

// insert stores a under path inside dst, applying redaction, group
// flattening, exception lifting and the reserved "logger" key.
func (h *Handler) insert(dst map[string]any, path []string, a slog.Attr, e *entry) {
	// LogValuers (for example slog.GroupValue producers) resolve first.
	a.Value = a.Value.Resolve()
	// An empty attribute is documented as "ignore me".
	if a.Equal(slog.Attr{}) {
		return
	}
	top := len(path) == 0

	// An inline group (empty key) merges its members into the current level.
	if a.Value.Kind() == slog.KindGroup && a.Key == "" {
		for _, m := range a.Value.Group() {
			h.insert(dst, path, m, e)
		}
		return
	}

	// Sensitive keys never reach the log, whatever their value kind.
	if h.sensitive(a.Key) {
		h.target(dst, path)[a.Key] = redacted
		return
	}

	if a.Value.Kind() == slog.KindGroup {
		members := a.Value.Group()
		// slog specifies that groups without attributes are omitted.
		if len(members) == 0 {
			return
		}
		sub := append(append([]string(nil), path...), a.Key)
		for _, m := range members {
			h.insert(dst, sub, m, e)
		}
		return
	}

	// Reserved top-level key: names the logger instead of becoming extra.
	if top && a.Key == "logger" && a.Value.Kind() == slog.KindString {
		e.Logger = a.Value.String()
		return
	}

	// The first top-level error attribute becomes the contract's "exception".
	if top && (a.Key == "error" || a.Key == "err") && a.Value.Kind() == slog.KindAny {
		if err, ok := a.Value.Any().(error); ok && err != nil && e.Exception == nil {
			e.Exception = describeError(err)
			return
		}
	}

	h.target(dst, path)[a.Key] = h.value(a.Value)
}

// target returns the map at path inside dst, creating nested maps on demand.
func (h *Handler) target(dst map[string]any, path []string) map[string]any {
	cur := dst
	for _, g := range path {
		next, ok := cur[g].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[g] = next
		}
		cur = next
	}
	return cur
}

// sensitive reports whether key matches one of the redaction fragments.
func (h *Handler) sensitive(key string) bool {
	// Normalise separators so "api-key", "API_KEY" and "apiKey" agree.
	norm := strings.ToLower(strings.ReplaceAll(key, "-", "_"))
	for _, frag := range h.core.redact {
		if strings.Contains(norm, frag) {
			return true
		}
	}
	return false
}

// value converts a resolved slog.Value into something encoding/json handles.
func (h *Handler) value(v slog.Value) any {
	switch v.Kind() {
	case slog.KindString:
		return v.String()
	case slog.KindInt64:
		return v.Int64()
	case slog.KindUint64:
		return v.Uint64()
	case slog.KindBool:
		return v.Bool()
	case slog.KindFloat64:
		f := v.Float64()
		// JSON cannot represent NaN or Inf and would fail the whole line.
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Sprint(f)
		}
		return f
	case slog.KindDuration:
		// Human readable ("1.5s"); call sites needing numbers log *_ms.
		return v.Duration().String()
	case slog.KindTime:
		t := v.Time()
		if h.core.cfg.UTC {
			t = t.UTC()
		}
		return t.Format(timestampLayout)
	default:
		return h.anyValue(v.Any())
	}
}

// anyValue converts an arbitrary value, falling back to a string so one odd
// attribute can never make a record unloggable.
func (h *Handler) anyValue(v any) any {
	if v == nil {
		return nil
	}
	if err, ok := v.(error); ok {
		return safeError(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%+v", v)
	}
	return json.RawMessage(b)
}

// safeError calls err.Error() and survives typed-nil receivers that panic.
func safeError(err error) (msg string) {
	defer func() {
		if recover() != nil {
			msg = "<error with panicking Error method>"
		}
	}()
	return err.Error()
}

// tracebacker is implemented by errors that carry a stack trace.
type tracebacker interface{ Traceback() string }

// describeError builds the "exception" object for err.
func describeError(err error) *exceptionInfo {
	info := &exceptionInfo{Type: fmt.Sprintf("%T", err), Message: safeError(err)}
	// Errors such as PanicError expose their stack for the traceback field.
	var tb tracebacker
	if errors.As(err, &tb) {
		info.Traceback = tb.Traceback()
	}
	return info
}

// PanicError wraps a recovered panic value together with its stack so it can
// be logged as a regular error with a traceback.
type PanicError struct {
	// Value is whatever was passed to panic.
	Value any
	// Stack is the formatted goroutine stack at the time of recovery.
	Stack string
}

// Error implements the error interface.
func (p *PanicError) Error() string { return fmt.Sprintf("panic: %v", p.Value) }

// Traceback returns the captured stack, surfaced as exception.traceback.
func (p *PanicError) Traceback() string { return p.Stack }

// report writes a rate-limited note about an internal failure to stderr.
//
// The logger must never take the application down or spam it, so each sink
// is reported at most once every 30 seconds.
func (h *Handler) report(sinkName string, err error) {
	c := h.core
	c.errMu.Lock()
	defer c.errMu.Unlock()
	now := time.Now()
	if last, ok := c.lastReport[sinkName]; ok && now.Sub(last) < 30*time.Second {
		return
	}
	c.lastReport[sinkName] = now
	fmt.Fprintf(os.Stderr, "applog: %s sink failed: %v\n", sinkName, err)
}
