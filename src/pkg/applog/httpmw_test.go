package applog

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// serve runs one request through the middleware wrapped around h.
func serve(t *testing.T, h http.Handler, req *http.Request, opts ...HTTPOption) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	HTTPMiddleware(h, opts...).ServeHTTP(w, req)
	return w
}

func TestMiddlewareLogsAccessRecordWithRoute(t *testing.T) {
	dir, _ := setupTest(t, WithConsole(false))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello"))
	})

	resp := serve(t, mux, httptest.NewRequest("GET", "/users/42?token=secret", nil))

	rec := last(t, readLogFile(t, dir))
	e := extraOf(t, rec)
	if rec["message"] != "request completed" || rec["level"] != "INFO" || rec["logger"] != "http" {
		t.Errorf("record = %v", rec)
	}
	if e["method"] != "GET" || e["path"] != "/users/42" || e["route"] != "GET /users/{id}" || e["status"] != float64(200) || e["bytes"] != float64(5) {
		t.Errorf("extra = %v", e)
	}
	if d, ok := e["duration_ms"].(float64); !ok || d < 0 {
		t.Errorf("duration_ms = %v", e["duration_ms"])
	}
	if e["request_id"] == "" || e["request_id"] != resp.Header().Get(RequestIDHeader) {
		t.Errorf("request id must be logged and echoed: %v vs %q", e["request_id"], resp.Header().Get(RequestIDHeader))
	}
	// The query string carries credentials; it must never be logged.
	if strings.Contains(rec["message"].(string), "secret") || strings.Contains(e["path"].(string), "secret") {
		t.Errorf("query string leaked: %v", rec)
	}
}

func TestMiddlewarePropagatesRequestIDToDownstreamLogs(t *testing.T) {
	dir, _ := setupTest(t, WithConsole(false))
	inner := Named("service")
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner.InfoContext(r.Context(), "deep in the stack")
	})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set(RequestIDHeader, "client-req-1")

	serve(t, h, req)

	recs := readLogFile(t, dir)
	if len(recs) != 2 {
		t.Fatalf("want service + access records, got %d", len(recs))
	}
	for _, rec := range recs {
		if extraOf(t, rec)["request_id"] != "client-req-1" {
			t.Errorf("record without the request id: %v", rec)
		}
	}
}

func TestMiddlewareRejectsUnsafeInboundRequestIDs(t *testing.T) {
	setupTest(t, WithConsole(false))
	for _, bad := range []string{"has space", "new\nline", strings.Repeat("a", 65), "semi;colon", "<script>"} {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set(RequestIDHeader, bad)
		got := serve(t, http.NotFoundHandler(), req).Header().Get(RequestIDHeader)
		if got == bad || !hex32.MatchString(got) {
			t.Errorf("unsafe id %q was accepted (got %q)", bad, got)
		}
	}
}

func TestMiddlewareLevelsByStatus(t *testing.T) {
	dir, _ := setupTest(t, WithConsole(false))
	for _, tc := range []struct {
		status int
		level  string
	}{{200, "INFO"}, {302, "INFO"}, {404, "WARNING"}, {429, "WARNING"}, {500, "ERROR"}, {502, "ERROR"}} {
		serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status) }),
			httptest.NewRequest("GET", "/", nil))
		if got := last(t, readLogFile(t, dir))["level"]; got != tc.level {
			t.Errorf("status %d logged at %v, want %s", tc.status, got, tc.level)
		}
	}
}

func TestRecordErrorAppearsInAccessLog(t *testing.T) {
	dir, _ := setupTest(t, WithConsole(false))
	fail := func(status int, err error) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			RecordError(w, err)
			w.WriteHeader(status)
		})
	}

	serve(t, fail(400, errors.New("bad json")), httptest.NewRequest("POST", "/", nil))
	client := last(t, readLogFile(t, dir))
	if extraOf(t, client)["error"] != "bad json" {
		t.Errorf("4xx error should be a plain extra field: %v", client)
	}
	if _, has := client["exception"]; has {
		t.Errorf("4xx must not produce an exception: %v", client)
	}

	serve(t, fail(500, errors.New("db down")), httptest.NewRequest("GET", "/", nil))
	server := last(t, readLogFile(t, dir))
	if exc, _ := server["exception"].(map[string]any); exc["message"] != "db down" {
		t.Errorf("5xx error should be the structured exception: %v", server)
	}
}

func TestRecordErrorIsANoOpOutsideTheMiddleware(t *testing.T) {
	// Must not panic and must not need a recorder.
	RecordError(httptest.NewRecorder(), errors.New("ignored"))
	RecordError(nil, errors.New("ignored"))
}

func TestRecordErrorFindsRecorderThroughWrappers(t *testing.T) {
	dir, _ := setupTest(t, WithConsole(false))
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		RecordError(&wrapper{w}, errors.New("via wrapper"))
		w.WriteHeader(400)
	})
	serve(t, h, httptest.NewRequest("GET", "/", nil))
	if extraOf(t, last(t, readLogFile(t, dir)))["error"] != "via wrapper" {
		t.Error("recorder behind an Unwrap chain was not found")
	}
}

// wrapper is a ResponseWriter decorator exposing Unwrap like net/http expects.
type wrapper struct{ http.ResponseWriter }

func (w *wrapper) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func TestMiddlewareRecoversPanics(t *testing.T) {
	dir, _ := setupTest(t, WithConsole(false))
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { panic("kaboom") })

	resp := serve(t, h, httptest.NewRequest("GET", "/boom", nil))

	if resp.Code != 500 || !strings.Contains(resp.Body.String(), "internal server error") {
		t.Errorf("response = %d %q", resp.Code, resp.Body.String())
	}
	rec := last(t, readLogFile(t, dir))
	exc := rec["exception"].(map[string]any)
	if rec["level"] != "ERROR" || exc["message"] != "panic: kaboom" || !strings.Contains(exc["traceback"].(string), "TestMiddlewareRecoversPanics") {
		t.Errorf("panic record = %v", rec)
	}
}

func TestMiddlewareRepanicsOnAbortHandler(t *testing.T) {
	setupTest(t, WithConsole(false))
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) })
	defer func() {
		if r := recover(); r != http.ErrAbortHandler {
			t.Errorf("recovered %v, want http.ErrAbortHandler re-panicked", r)
		}
	}()
	serve(t, h, httptest.NewRequest("GET", "/", nil))
}

func TestQuietPathsDropToDebugUnlessTheyFail(t *testing.T) {
	dir, _ := setupTest(t, WithConsole(false), WithLevel(slog.LevelDebug))
	status := 200
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) })

	serve(t, h, httptest.NewRequest("GET", "/healthz", nil), WithQuietPaths("/healthz"))
	if got := last(t, readLogFile(t, dir))["level"]; got != "DEBUG" {
		t.Errorf("healthy probe logged at %v", got)
	}
	status = 503
	serve(t, h, httptest.NewRequest("GET", "/healthz", nil), WithQuietPaths("/healthz"))
	if got := last(t, readLogFile(t, dir))["level"]; got != "ERROR" {
		t.Errorf("failing probe logged at %v", got)
	}
}

func TestMiddlewarePreservesFlusher(t *testing.T) {
	setupTest(t, WithConsole(false))
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("Flush through the middleware failed: %v", err)
		}
	})
	serve(t, h, httptest.NewRequest("GET", "/", nil))
}
