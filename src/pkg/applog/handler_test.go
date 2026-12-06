package applog

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"math"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// hex32 matches the 32-character lowercase hex IDs used for log_id and run_id.
var hex32 = regexp.MustCompile(`^[0-9a-f]{32}$`)

func TestRecordCarriesTheFullContract(t *testing.T) {
	dir, _ := setupTest(t, WithRunID("run-123"))

	slog.Info("order created", "order_id", "A1", "total_cents", 1999)

	rec := last(t, readLogFile(t, dir))
	// Fields every language must emit (the forwarder requires the first five).
	for _, key := range []string{"timestamp", "log_id", "level", "app", "run_id", "logger", "message", "pid"} {
		if _, ok := rec[key]; !ok {
			t.Errorf("record is missing contract field %q: %v", key, rec)
		}
	}
	if rec["level"] != "INFO" || rec["app"] != "test-app" || rec["run_id"] != "run-123" {
		t.Errorf("unexpected identity fields: %v", rec)
	}
	if rec["message"] != "order created" {
		t.Errorf("message = %v", rec["message"])
	}
	if !hex32.MatchString(rec["log_id"].(string)) {
		t.Errorf("log_id %q is not a 32-char hex string", rec["log_id"])
	}
	// Source location is the test file that called slog.Info.
	if rec["module"] != "handler_test" || !strings.HasPrefix(rec["function"].(string), "TestRecordCarriesTheFullContract") {
		t.Errorf("source fields wrong: module=%v function=%v", rec["module"], rec["function"])
	}
	if rec["line"].(float64) <= 0 {
		t.Errorf("line = %v", rec["line"])
	}
	if !strings.HasSuffix(rec["logger"].(string), "/src/pkg/applog") {
		t.Errorf("logger should default to the caller's package path, got %v", rec["logger"])
	}
	// Timestamps look like Python's isoformat(timespec="milliseconds") in UTC.
	if !regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}\+00:00$`).MatchString(rec["timestamp"].(string)) {
		t.Errorf("timestamp format: %v", rec["timestamp"])
	}
	extra := extraOf(t, rec)
	if extra["order_id"] != "A1" || extra["total_cents"] != float64(1999) {
		t.Errorf("extra = %v", extra)
	}
}

func TestConsoleAndFileShareOneLogID(t *testing.T) {
	dir, console := setupTest(t)

	slog.Warn("disk almost full")

	fileRec := last(t, readLogFile(t, dir))
	consoleRec := last(t, parseLines(t, console.String()))
	if fileRec["log_id"] != consoleRec["log_id"] {
		t.Errorf("file and console copies must share log_id: %v vs %v", fileRec["log_id"], consoleRec["log_id"])
	}
	if fileRec["level"] != "WARNING" {
		t.Errorf("slog.Warn must render as WARNING, got %v", fileRec["level"])
	}
}

func TestEveryRecordGetsADistinctLogID(t *testing.T) {
	dir, _ := setupTest(t)

	for i := 0; i < 50; i++ {
		slog.Info("tick", "i", i)
	}

	seen := map[string]bool{}
	for _, rec := range readLogFile(t, dir) {
		id := rec["log_id"].(string)
		if seen[id] {
			t.Fatalf("duplicate log_id %s", id)
		}
		seen[id] = true
	}
	if len(seen) != 50 {
		t.Errorf("want 50 records, got %d", len(seen))
	}
}

func TestLevelNamesAndFiltering(t *testing.T) {
	dir, _ := setupTest(t, WithLevel(slog.LevelInfo))

	slog.Debug("dropped")
	slog.Info("i")
	slog.Warn("w")
	slog.Error("e")
	slog.Log(context.Background(), LevelCritical, "c")

	var got []string
	for _, rec := range readLogFile(t, dir) {
		got = append(got, rec["level"].(string))
	}
	if want := "INFO,WARNING,ERROR,CRITICAL"; strings.Join(got, ",") != want {
		t.Errorf("levels = %v, want %s", got, want)
	}
}

func TestSetLevelTakesEffectAtRuntime(t *testing.T) {
	dir, _ := setupTest(t, WithLevel(slog.LevelError))
	slog.Info("hidden")
	if !SetLevel(slog.LevelDebug) {
		t.Fatal("SetLevel reported not configured")
	}
	slog.Debug("visible")

	recs := readLogFile(t, dir)
	if len(recs) != 1 || recs[0]["message"] != "visible" {
		t.Errorf("records = %v", recs)
	}
}

func TestWithAttrsAndGroupsNestUnderExtra(t *testing.T) {
	dir, _ := setupTest(t)

	l := slog.Default().With("component", "billing").WithGroup("http").With("method", "GET")
	l.Info("handled", "status", 200)
	slog.Info("grouped", slog.Group("user", slog.String("id", "u1"), slog.Int("age", 3)))
	slog.Info("empty group is omitted", slog.Group("nothing"))
	slog.Info("inline", slog.Group("", slog.String("a", "b")))

	recs := readLogFile(t, dir)
	e := extraOf(t, recs[0])
	if e["component"] != "billing" {
		t.Errorf("bound attr before the group must stay top-level: %v", e)
	}
	httpGroup := e["http"].(map[string]any)
	if httpGroup["method"] != "GET" || httpGroup["status"] != float64(200) {
		t.Errorf("group members wrong: %v", httpGroup)
	}
	if u := extraOf(t, recs[1])["user"].(map[string]any); u["id"] != "u1" || u["age"] != float64(3) {
		t.Errorf("slog.Group wrong: %v", u)
	}
	if _, has := recs[2]["extra"]; has {
		t.Errorf("empty group should leave no extra: %v", recs[2])
	}
	if extraOf(t, recs[3])["a"] != "b" {
		t.Errorf("inline group should merge: %v", recs[3])
	}
}

func TestContextAttrsAndRunID(t *testing.T) {
	dir, _ := setupTest(t, WithRunID("proc-run"))

	ctx := ContextWithAttrs(context.Background(), slog.String("request_id", "r-1"))
	ctx = ContextWithAttrs(ctx, slog.String("user_id", "u-9"))
	slog.InfoContext(ctx, "with ctx", "k", "v")
	slog.InfoContext(ContextWithRunID(context.Background(), "job-7"), "sub run")
	slog.Info("plain")

	recs := readLogFile(t, dir)
	e := extraOf(t, recs[0])
	if e["request_id"] != "r-1" || e["user_id"] != "u-9" || e["k"] != "v" {
		t.Errorf("ambient attrs missing: %v", e)
	}
	if recs[0]["run_id"] != "proc-run" {
		t.Errorf("run_id = %v", recs[0]["run_id"])
	}
	if recs[1]["run_id"] != "job-7" {
		t.Errorf("context run id not applied: %v", recs[1]["run_id"])
	}
	if recs[2]["run_id"] != "proc-run" {
		t.Errorf("run id must fall back to the process one: %v", recs[2]["run_id"])
	}
	if _, has := recs[2]["extra"]; has {
		t.Errorf("ambient attrs leaked into an unrelated record: %v", recs[2])
	}
}

func TestContextAttrsDoNotAliasSiblings(t *testing.T) {
	base := ContextWithAttrs(context.Background(), slog.String("a", "1"))
	one := ContextWithAttrs(base, slog.String("b", "2"))
	two := ContextWithAttrs(base, slog.String("c", "3"))
	if len(attrsFromContext(one)) != 2 || attrsFromContext(one)[1].Key != "b" || attrsFromContext(two)[1].Key != "c" {
		t.Errorf("sibling contexts share state: %v %v", attrsFromContext(one), attrsFromContext(two))
	}
}

func TestErrorAttrBecomesException(t *testing.T) {
	dir, _ := setupTest(t)

	slog.Error("query failed", "error", fmt.Errorf("select users: %w", errors.New("connection reset")), "table", "users")
	slog.Error("panic", "error", &PanicError{Value: "boom", Stack: "goroutine 1 [running]:\nmain.main()"})
	slog.Error("second error stays in extra", "error", errors.New("first"), "err", errors.New("second"))

	recs := readLogFile(t, dir)
	exc := recs[0]["exception"].(map[string]any)
	if exc["message"] != "select users: connection reset" || exc["type"] != "*fmt.wrapError" {
		t.Errorf("exception = %v", exc)
	}
	if _, has := exc["traceback"]; has {
		t.Errorf("plain errors carry no traceback: %v", exc)
	}
	if extraOf(t, recs[0])["table"] != "users" {
		t.Errorf("other attrs must stay in extra")
	}
	if _, in := extraOf(t, recs[0])["error"]; in {
		t.Errorf("lifted error must not be duplicated in extra")
	}
	pe := recs[1]["exception"].(map[string]any)
	if pe["type"] != "*applog.PanicError" || !strings.Contains(pe["traceback"].(string), "main.main()") {
		t.Errorf("panic exception = %v", pe)
	}
	if extraOf(t, recs[2])["err"] != "second" {
		t.Errorf("only the first error is lifted: %v", recs[2])
	}
}

func TestTypedNilErrorDoesNotPanic(t *testing.T) {
	dir, _ := setupTest(t)
	var e *brokenErr
	slog.Info("nil error pointer", "error", e)
	if got := last(t, readLogFile(t, dir)); got["message"] != "nil error pointer" {
		t.Errorf("record lost: %v", got)
	}
}

// brokenErr has an Error method that panics on a nil receiver.
type brokenErr struct{ msg string }

func (b *brokenErr) Error() string { return b.msg }

func TestSensitiveKeysAreRedacted(t *testing.T) {
	dir, console := setupTest(t)

	slog.Info("login",
		"password", "hunter2",
		"API-Key", "k-123",
		"authToken", "t-456",
		slog.Group("headers", slog.String("Authorization", "Bearer abc"), slog.String("accept", "json")),
		slog.Group("cookie", slog.String("sid", "s-1")),
		"user", "kd",
	)

	e := extraOf(t, last(t, readLogFile(t, dir)))
	for _, k := range []string{"password", "API-Key", "authToken"} {
		if e[k] != "[REDACTED]" {
			t.Errorf("%s = %v, want redacted", k, e[k])
		}
	}
	if h := e["headers"].(map[string]any); h["Authorization"] != "[REDACTED]" || h["accept"] != "json" {
		t.Errorf("headers = %v", h)
	}
	if e["cookie"] != "[REDACTED]" {
		t.Errorf("a group under a sensitive key is redacted whole: %v", e["cookie"])
	}
	if e["user"] != "kd" {
		t.Errorf("non-sensitive value changed: %v", e["user"])
	}
	for _, secret := range []string{"hunter2", "k-123", "t-456", "Bearer abc", "s-1"} {
		if strings.Contains(console.String(), secret) {
			t.Errorf("secret %q leaked to the console", secret)
		}
	}
}

func TestRedactKeysCanBeReplaced(t *testing.T) {
	dir, _ := setupTest(t, WithRedactKeys("ssn"))
	slog.Info("x", "password", "visible", "user_ssn", "123")
	e := extraOf(t, last(t, readLogFile(t, dir)))
	if e["password"] != "visible" || e["user_ssn"] != "[REDACTED]" {
		t.Errorf("extra = %v", e)
	}
}

func TestAwkwardValuesNeverBreakALine(t *testing.T) {
	dir, _ := setupTest(t)
	loc := time.FixedZone("x", 3600)

	slog.Info("values",
		"nan", math.NaN(),
		"inf", math.Inf(1),
		"dur", 1500*time.Millisecond,
		"when", time.Date(2026, 1, 2, 3, 4, 5, 6_000_000, loc),
		"chan", make(chan int),
		"struct", struct {
			A int `json:"a"`
		}{A: 7},
		"nilval", nil,
		"u", uint64(math.MaxUint64),
		"html", "<a href='x'>&</a>",
	)

	rec := last(t, readLogFile(t, dir))
	e := extraOf(t, rec)
	if e["nan"] != "NaN" || e["inf"] != "+Inf" {
		t.Errorf("non-finite floats must become strings: %v %v", e["nan"], e["inf"])
	}
	if e["dur"] != "1.5s" {
		t.Errorf("duration = %v", e["dur"])
	}
	if e["when"] != "2026-01-02T02:04:05.006+00:00" {
		t.Errorf("time = %v (must be rendered in the configured zone)", e["when"])
	}
	if _, ok := e["chan"].(string); !ok {
		t.Errorf("unmarshalable value must fall back to a string: %v", e["chan"])
	}
	if s := e["struct"].(map[string]any); s["a"] != float64(7) {
		t.Errorf("struct = %v", s)
	}
	if e["html"] != "<a href='x'>&</a>" {
		t.Errorf("HTML characters must stay readable: %v", e["html"])
	}
}

func TestLegacyLogPackageIsCaptured(t *testing.T) {
	dir, console := setupTest(t)

	log.Printf("legacy %s", "call")

	rec := last(t, readLogFile(t, dir))
	if rec["message"] != "legacy call" || rec["level"] != "INFO" {
		t.Errorf("log.Printf was not routed through applog: %v", rec)
	}
	if !strings.Contains(console.String(), "legacy call") {
		t.Errorf("legacy call not echoed to console")
	}
}

func TestNamedLoggerWorksBeforeSetup(t *testing.T) {
	// Created at "package scope" time, before any configuration exists.
	early := Named("repository.user").With("layer", "repo")

	dir, _ := setupTest(t)
	early.Info("loaded", "id", "u1")

	rec := last(t, readLogFile(t, dir))
	if rec["logger"] != "repository.user" {
		t.Errorf("logger = %v", rec["logger"])
	}
	if e := extraOf(t, rec); e["layer"] != "repo" || e["id"] != "u1" {
		t.Errorf("extra = %v", e)
	}
}

func TestNamedLoggerFollowsReconfiguration(t *testing.T) {
	l := Named("svc")
	dirA, _ := setupTest(t)
	l.Info("first")
	// A forced re-Setup (as tests do) must redirect existing named loggers.
	dirB := t.TempDir()
	if _, err := Setup("test-app", WithLogDir(dirB), WithConsole(false), WithForce()); err != nil {
		t.Fatal(err)
	}
	l.Info("second")

	if got := last(t, readLogFile(t, dirA)); got["message"] != "first" {
		t.Errorf("dirA = %v", got)
	}
	if got := last(t, readLogFile(t, dirB)); got["message"] != "second" {
		t.Errorf("dirB = %v", got)
	}
}

func TestNamedLoggerWithoutSetupUsesPlainAttribute(t *testing.T) {
	Reset()
	var sink syncBuffer
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&sink, nil)))

	Named("early").Info("hello")

	if !strings.Contains(sink.String(), "logger=early") {
		t.Errorf("foreign handlers should receive the name as an attribute: %s", sink.String())
	}
}

func TestLoggerReservedKeyOverridesName(t *testing.T) {
	dir, _ := setupTest(t)
	slog.Info("x", "logger", "custom.name")
	rec := last(t, readLogFile(t, dir))
	if rec["logger"] != "custom.name" {
		t.Errorf("logger = %v", rec["logger"])
	}
	if _, has := rec["extra"]; has {
		t.Errorf("reserved key must not also appear in extra: %v", rec)
	}
}

func TestNewRunIDShape(t *testing.T) {
	a, b := NewRunID(), NewRunID()
	if !hex32.MatchString(a) || a == b {
		t.Errorf("run ids %q %q", a, b)
	}
	// Version nibble must be 4 (UUID4).
	if a[12] != '4' {
		t.Errorf("not a version-4 UUID: %s", a)
	}
}

func TestSplitFunction(t *testing.T) {
	for in, want := range map[string][2]string{
		"github.com/x/y/api.createUser":       {"github.com/x/y/api", "createUser"},
		"github.com/x/y/api.(*Server).Handle": {"github.com/x/y/api", "(*Server).Handle"},
		"main.main":                           {"main", "main"},
		"github.com/x/y/api.handler.func1":    {"github.com/x/y/api", "handler.func1"},
		"nopackage":                           {"", "nopackage"},
		// The Go runtime escapes dots in the last path element as %2e.
		"gopkg.in/yaml%2ev3.Marshal":           {"gopkg.in/yaml%2ev3", "Marshal"},
		"github.com/kevindowdy/a.b/c.d.Method": {"github.com/kevindowdy/a.b/c", "d.Method"},
	} {
		if pkg, fn := splitFunction(in); pkg != want[0] || fn != want[1] {
			t.Errorf("splitFunction(%q) = %q, %q; want %q, %q", in, pkg, fn, want[0], want[1])
		}
	}
}

func TestNamedLoggerGroupsAreReplayed(t *testing.T) {
	l := Named("grp").WithGroup("db").With("table", "users")
	dir, _ := setupTest(t)
	l.Info("q", "rows", 3)

	db := extraOf(t, last(t, readLogFile(t, dir)))["db"].(map[string]any)
	if db["table"] != "users" || db["rows"] != float64(3) {
		t.Errorf("db group = %v", db)
	}
}

func TestLocalTimestampsWhenUTCDisabled(t *testing.T) {
	dir, _ := setupTest(t, WithUTC(false))
	slog.Info("local")
	ts := last(t, readLogFile(t, dir))["timestamp"].(string)
	parsed, err := time.Parse(timestampLayout, ts)
	if err != nil {
		t.Fatalf("timestamp %q does not parse: %v", ts, err)
	}
	_, wantOffset := time.Now().Local().Zone()
	if _, gotOffset := parsed.Zone(); gotOffset != wantOffset {
		t.Errorf("offset = %d, want local %d", gotOffset, wantOffset)
	}
}

func TestClockIsUsedForProbeAndPath(t *testing.T) {
	fixed := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	dir := t.TempDir()
	s := newFileSink(Config{AppName: "app", LogDir: dir, Roll: RollDaily, UTC: true, Clock: func() time.Time { return fixed }})
	if err := s.Probe(); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if filepath.Base(s.Path()) != "app_20300102.jsonl" {
		t.Errorf("path = %s", s.Path())
	}
}

func TestParseBoolRejectsGarbage(t *testing.T) {
	for _, ok := range []string{"1", "TRUE", "yes", "On"} {
		if v, err := parseBool(ok); err != nil || !v {
			t.Errorf("parseBool(%q) = %v, %v", ok, v, err)
		}
	}
	for _, no := range []string{"0", "False", "no", "OFF"} {
		if v, err := parseBool(no); err != nil || v {
			t.Errorf("parseBool(%q) = %v, %v", no, v, err)
		}
	}
	if _, err := parseBool("maybe"); err == nil {
		t.Error("garbage must be rejected")
	}
}

func TestNilContextIsTolerated(t *testing.T) {
	if RunIDFromContext(nil) != "" || attrsFromContext(nil) != nil { //nolint:staticcheck // slog callers may pass nil
		t.Error("nil context must yield zero values")
	}
}
