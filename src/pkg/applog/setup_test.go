package applog

import (
	"errors"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupIsIdempotent(t *testing.T) {
	dir, console := setupTest(t)

	// A second Setup (say, from a library) must not add handlers or lines.
	cfg2, err := Setup("other-name", WithLogDir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.AppName != "test-app" || cfg2.LogDir != dir {
		t.Errorf("second Setup must return the active config, got %+v", cfg2)
	}
	slog.Info("once")

	if n := len(readLogFile(t, dir)); n != 1 {
		t.Errorf("want exactly one file line, got %d", n)
	}
	if n := len(parseLines(t, console.String())); n != 1 {
		t.Errorf("want exactly one console line, got %d", n)
	}
}

func TestCloseRestoresPreviousLoggers(t *testing.T) {
	prevLogger := slog.Default()
	prevFlags := log.Flags()

	setupTest(t)
	if slog.Default() == prevLogger {
		t.Fatal("Setup did not install a logger")
	}
	if err := Close(); err != nil {
		t.Fatal(err)
	}

	if slog.Default() != prevLogger {
		t.Error("slog default not restored")
	}
	if log.Flags() != prevFlags {
		t.Errorf("std log flags not restored: %d", log.Flags())
	}
	if _, ok := ActiveConfig(); ok {
		t.Error("ActiveConfig should be empty after Close")
	}
	// Closing twice, or without Setup, is harmless.
	if err := Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestEnvironmentOverridesDefaultsAndOptionsOverrideEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPLOG_LOG_DIR", dir)
	t.Setenv("APPLOG_LEVEL", "debug")
	t.Setenv("APPLOG_CONSOLE", "false")
	t.Setenv("APPLOG_FILE_ROLL", "none")
	t.Setenv("APPLOG_UTC", "off")
	t.Setenv("APPLOG_RUN_ID", "parent-run")

	cfg, err := Setup("env-app", WithForce(), WithLevel(slog.LevelError))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Reset)

	if cfg.LogDir != dir || cfg.Console || cfg.Roll != RollNone || cfg.UTC || cfg.RunID != "parent-run" {
		t.Errorf("environment not applied: %+v", cfg)
	}
	if cfg.Level != slog.LevelError {
		t.Errorf("explicit option must beat APPLOG_LEVEL=debug, got %v", cfg.Level)
	}
	slog.Error("to file")
	if _, err := os.Stat(filepath.Join(dir, "env-app.jsonl")); err != nil {
		t.Errorf("RollNone should write <app>.jsonl: %v", err)
	}
}

func TestInvalidConfigurationFailsFastWithoutInstalling(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(Reset)

	cases := map[string]struct {
		app  string
		env  map[string]string
		opts []Option
		want string
	}{
		"empty app":      {app: "  ", want: "app name"},
		"path in app":    {app: "a/b", want: "path separators"},
		"dotdot app":     {app: "..", want: "path separators"},
		"bad level":      {app: "x", env: map[string]string{"APPLOG_LEVEL": "loud"}, want: "APPLOG_LEVEL"},
		"bad bool":       {app: "x", env: map[string]string{"APPLOG_CONSOLE": "maybe"}, want: "APPLOG_CONSOLE"},
		"bad roll":       {app: "x", opts: []Option{WithRoll("weekly")}, want: "roll"},
		"empty dir":      {app: "x", opts: []Option{WithLogDir(" ")}, want: "log dir"},
		"bad roll (env)": {app: "x", env: map[string]string{"APPLOG_FILE_ROLL": "hourly"}, want: "roll"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			for _, k := range []string{"LEVEL", "CONSOLE", "FILE_ROLL", "LOG_DIR"} {
				t.Setenv("APPLOG_"+k, "")
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			_, err := Setup(tc.app, append([]Option{WithForce()}, tc.opts...)...)
			var ce *ConfigError
			if !errors.As(err, &ce) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want ConfigError containing %q, got %v", tc.want, err)
			}
			if slog.Default() != prev {
				t.Error("a failed Setup must not replace the default logger")
			}
		})
	}
}

func TestUnwritableDirDegradesToConsole(t *testing.T) {
	// A regular file where the directory should be makes MkdirAll fail.
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"LOG_DIR", "LEVEL", "CONSOLE", "FILE"} {
		t.Setenv("APPLOG_"+k, "")
	}
	console := &syncBuffer{}

	cfg, err := Setup("degraded", WithForce(), WithLogDir(filepath.Join(blocker, "logs")), WithConsoleWriter(console))
	t.Cleanup(Reset)

	if !IsSinkError(err) {
		t.Fatalf("want SinkError, got %v", err)
	}
	if cfg.AppName != "degraded" {
		t.Errorf("a SinkError must still return the valid config: %+v", cfg)
	}
	slog.Info("still logging")
	if rec := last(t, parseLines(t, console.String())); rec["message"] != "still logging" {
		t.Errorf("console logging must survive a broken file sink: %v", rec)
	}
}

func TestFileSinkRecoversWhenDirectoryAppears(t *testing.T) {
	base := t.TempDir()
	blocker := filepath.Join(base, "blocker")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"LOG_DIR", "LEVEL", "CONSOLE", "FILE"} {
		t.Setenv("APPLOG_"+k, "")
	}
	logDir := filepath.Join(blocker, "logs")
	_, err := Setup("heal", WithForce(), WithLogDir(logDir), WithConsole(false))
	t.Cleanup(Reset)
	if !IsSinkError(err) {
		t.Fatalf("want SinkError, got %v", err)
	}

	// The operator fixes the problem while the app keeps running.
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	slog.Info("after the fix")

	if got := last(t, readLogFile(t, logDir)); got["message"] != "after the fix" {
		t.Errorf("sink did not recover: %v", got)
	}
}

func TestLogPathAndActiveConfig(t *testing.T) {
	dir, _ := setupTest(t)
	if p := LogPath(); !strings.HasPrefix(p, dir) || !strings.HasSuffix(p, ".jsonl") {
		t.Errorf("LogPath = %q", p)
	}
	if cfg, ok := ActiveConfig(); !ok || cfg.AppName != "test-app" {
		t.Errorf("ActiveConfig = %+v, %v", cfg, ok)
	}
}

func TestFileLoggingCanBeDisabled(t *testing.T) {
	dir, console := setupTest(t, WithFile(false))
	slog.Info("console only")
	if files, _ := filepath.Glob(filepath.Join(dir, "*")); len(files) != 0 {
		t.Errorf("no file expected, found %v", files)
	}
	if LogPath() != "" {
		t.Errorf("LogPath should be empty")
	}
	if !strings.Contains(console.String(), "console only") {
		t.Error("console copy missing")
	}
}

func TestParseLevel(t *testing.T) {
	for in, want := range map[string]slog.Level{
		"debug": slog.LevelDebug, " INFO ": slog.LevelInfo, "warn": slog.LevelWarn,
		"Warning": slog.LevelWarn, "error": slog.LevelError, "critical": LevelCritical, "fatal": LevelCritical,
	} {
		if got, err := ParseLevel(in); err != nil || got != want {
			t.Errorf("ParseLevel(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := ParseLevel("nope"); err == nil {
		t.Error("expected an error for an unknown level")
	}
}
