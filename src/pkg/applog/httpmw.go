package applog

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"
)

// RequestIDHeader carries the correlation ID between clients and servers. The
// Flutter app generates one per request, so a single ID ties the app's log
// line to the backend's.
const RequestIDHeader = "X-Request-ID"

// maxRequestIDLen bounds client-supplied IDs so they cannot bloat log lines.
const maxRequestIDLen = 64

// httpLoggerName is the logger name of access-log records.
const httpLoggerName = "http"

// HTTPOption customises HTTPMiddleware.
type HTTPOption func(*httpConfig)

// httpConfig holds the middleware settings.
type httpConfig struct {
	// quiet maps exact paths (health checks) to DEBUG-level access logs.
	quiet map[string]bool
}

// WithQuietPaths demotes access logs for the exact paths (typically health
// checks) to DEBUG so they do not drown out real traffic.
func WithQuietPaths(paths ...string) HTTPOption {
	return func(c *httpConfig) {
		for _, p := range paths {
			c.quiet[p] = true
		}
	}
}

// ErrorRecorder is implemented by the ResponseWriter that HTTPMiddleware
// passes down. Handlers call RecordError (see RecordError) so the access log
// line for a failed request carries the error that caused it.
type ErrorRecorder interface {
	// RecordError remembers err for the access log of this request.
	RecordError(err error)
}

// RecordError attaches err to the in-flight request's access log line when w
// was produced by HTTPMiddleware; otherwise it does nothing.
func RecordError(w http.ResponseWriter, err error) {
	// Unwrap through any wrappers placed above ours via http.ResponseController
	// semantics (Unwrap), until a recorder is found.
	for w != nil {
		if rec, ok := w.(ErrorRecorder); ok {
			rec.RecordError(err)
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

// statusRecorder wraps a ResponseWriter to capture what was sent.
type statusRecorder struct {
	http.ResponseWriter
	// status is the first status code written, 0 until then.
	status int
	// bytes counts body bytes written.
	bytes int64
	// err is the error recorded through RecordError.
	err error
}

// WriteHeader records the first status code and forwards it.
func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

// Write counts bytes and defaults the status to 200 like net/http does.
func (s *statusRecorder) Write(p []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(p)
	s.bytes += int64(n)
	return n, err
}

// RecordError implements ErrorRecorder.
func (s *statusRecorder) RecordError(err error) { s.err = err }

// Unwrap lets http.ResponseController reach Flusher, Hijacker and friends.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// HTTPMiddleware logs every request and makes each log line emitted while
// serving it correlatable.
//
// For each request it:
//   - adopts a sane inbound X-Request-ID or generates one, echoes it in the
//     response, and stores it (as "request_id") in the context so every layer
//     logging with *Context methods carries it automatically;
//   - recovers panics, logging them with a stack trace and answering 500;
//   - logs one access record: method, path, route pattern, status, bytes and
//     duration, at INFO (2xx/3xx), WARNING (4xx) or ERROR (5xx).
//
// Query strings and bodies are never logged, because they routinely carry
// credentials and personal data.
func HTTPMiddleware(next http.Handler, opts ...HTTPOption) http.Handler {
	cfg := &httpConfig{quiet: map[string]bool{}}
	for _, o := range opts {
		o(cfg)
	}
	logger := Named(httpLoggerName)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := requestID(r)
		w.Header().Set(RequestIDHeader, id)

		// Every downstream log line gets request_id without extra plumbing.
		ctx := ContextWithAttrs(r.Context(), slog.String("request_id", id))
		req := r.WithContext(ctx)
		rec := &statusRecorder{ResponseWriter: w}

		// A panic must not kill the connection without a trace in the logs.
		defer func() {
			if p := recover(); p != nil {
				// http.ErrAbortHandler is net/http's deliberate abort signal.
				if p == http.ErrAbortHandler {
					panic(p)
				}
				perr := &PanicError{Value: p, Stack: string(debug.Stack())}
				rec.err = perr
				if rec.status == 0 {
					rec.Header().Set("Content-Type", "application/json")
					rec.WriteHeader(http.StatusInternalServerError)
					_, _ = rec.Write([]byte(`{"error":"internal server error"}` + "\n"))
				}
			}
			logRequest(ctx, logger, cfg, req, rec, time.Since(start))
		}()

		next.ServeHTTP(rec, req)
	})
}

// logRequest emits the access-log record for one finished request.
func logRequest(ctx context.Context, logger *slog.Logger, cfg *httpConfig, r *http.Request, rec *statusRecorder, d time.Duration) {
	status := rec.status
	// A handler that wrote nothing implicitly answered 200.
	if status == 0 {
		status = http.StatusOK
	}
	level := slog.LevelInfo
	switch {
	case status >= 500:
		level = slog.LevelError
	case status >= 400:
		level = slog.LevelWarn
	}
	// Health checks and similar probes stay out of the way unless they fail.
	if cfg.quiet[r.URL.Path] && level < slog.LevelWarn {
		level = slog.LevelDebug
	}

	attrs := []slog.Attr{
		slog.String("method", r.Method),
		slog.String("path", r.URL.Path),
		slog.Int("status", status),
		slog.Float64("duration_ms", float64(d.Microseconds())/1000),
		slog.Int64("bytes", rec.bytes),
	}
	// The matched pattern ("GET /users/{id}") groups requests by route.
	if r.Pattern != "" {
		attrs = append(attrs, slog.String("route", r.Pattern))
	}
	if rec.err != nil {
		var pe *PanicError
		if status >= 500 || errors.As(rec.err, &pe) {
			// Server faults become the record's structured exception.
			attrs = append(attrs, slog.Any("error", rec.err))
		} else {
			// Client faults are expected; keep them as plain text.
			attrs = append(attrs, slog.String("error", rec.err.Error()))
		}
	}
	logger.LogAttrs(ctx, level, "request completed", attrs...)
}

// requestID returns a valid inbound request ID or a fresh one.
func requestID(r *http.Request) string {
	if id := r.Header.Get(RequestIDHeader); validRequestID(id) {
		return id
	}
	return NewRunID()
}

// validRequestID accepts short IDs made of safe characters only, so a client
// cannot inject newlines, huge values or markup into log files.
func validRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDLen {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}
