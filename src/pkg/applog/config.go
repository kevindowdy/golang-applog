package applog

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// envPrefix namespaces every environment variable this package reads.
const envPrefix = "APPLOG_"

// Roll selects how the log file name is derived.
type Roll string

const (
	// RollDaily writes to <app>_YYYYMMDD.jsonl, starting a new file each day.
	//
	// Nothing is ever renamed, so any number of processes can append to the
	// same day's file safely, and a forwarder that reads "today's file by
	// date pattern" always finds it.
	RollDaily Roll = "daily"
	// RollNone writes to a single <app>.jsonl; rotation is left to logrotate.
	RollNone Roll = "none"
)

// Config is the resolved logging configuration of one process.
type Config struct {
	// AppName identifies the application in every record and in file names.
	AppName string
	// LogDir is the directory that holds the log files.
	LogDir string
	// Roll selects the file naming scheme.
	Roll Roll
	// Level is the minimum severity that is logged.
	Level slog.Level
	// Console echoes every record to ConsoleWriter (stderr by default).
	Console bool
	// File writes every record to a file under LogDir.
	File bool
	// UTC renders timestamps and dates in UTC rather than local time.
	UTC bool
	// RunID correlates every record emitted by this process.
	RunID string
	// ConsoleWriter is where console records go; nil means os.Stderr.
	ConsoleWriter io.Writer
	// RedactKeys are case-insensitive substrings; an attribute whose key
	// contains one has its value replaced with "[REDACTED]".
	RedactKeys []string
	// Clock supplies the time used for file naming; nil means time.Now.
	Clock func() time.Time

	// force requests rebuilding an existing configuration.
	force bool
}

// Option overrides one configuration value. Options win over environment
// variables, which win over library defaults.
type Option func(*Config)

// WithLogDir sets the directory log files are written to.
func WithLogDir(dir string) Option { return func(c *Config) { c.LogDir = dir } }

// WithRoll selects the log file naming scheme.
func WithRoll(r Roll) Option { return func(c *Config) { c.Roll = r } }

// WithLevel sets the minimum severity.
func WithLevel(l slog.Level) Option { return func(c *Config) { c.Level = l } }

// WithConsole turns the terminal echo on or off.
func WithConsole(on bool) Option { return func(c *Config) { c.Console = on } }

// WithFile turns the file sink on or off.
func WithFile(on bool) Option { return func(c *Config) { c.File = on } }

// WithUTC chooses UTC (true) or local (false) timestamps and file dates.
func WithUTC(on bool) Option { return func(c *Config) { c.UTC = on } }

// WithRunID sets the process-wide run ID.
func WithRunID(id string) Option { return func(c *Config) { c.RunID = id } }

// WithConsoleWriter redirects console output, mainly for tests.
func WithConsoleWriter(w io.Writer) Option { return func(c *Config) { c.ConsoleWriter = w } }

// WithRedactKeys replaces the default list of sensitive key fragments.
func WithRedactKeys(keys ...string) Option { return func(c *Config) { c.RedactKeys = keys } }

// WithClock injects the clock used for file naming, mainly for tests.
func WithClock(clock func() time.Time) Option { return func(c *Config) { c.Clock = clock } }

// WithForce rebuilds the configuration even if Setup already ran. Intended
// for tests; normal startup code should call Setup exactly once.
func WithForce() Option { return func(c *Config) { c.force = true } }

// defaultRedactKeys are key fragments that must never reach a log file.
var defaultRedactKeys = []string{
	"password", "passwd", "secret", "token", "api_key", "apikey",
	"authorization", "cookie", "credential", "private_key", "access_key",
}

// ConfigError reports an invalid configuration. When Setup returns one,
// nothing was installed and the previous default logger is untouched.
type ConfigError struct {
	// Problem describes what is wrong, including the offending variable.
	Problem string
}

// Error implements the error interface.
func (e *ConfigError) Error() string { return "applog: invalid configuration: " + e.Problem }

// resolveConfig applies library defaults, then APPLOG_* environment
// variables, then explicit options, in increasing order of precedence.
func resolveConfig(appName string, opts []Option) (Config, error) {
	// An application name is the one value without a sensible default.
	name := strings.TrimSpace(appName)
	if name == "" {
		return Config{}, &ConfigError{Problem: "app name must not be empty"}
	}
	// File names are built from the app name, so path separators are unsafe.
	if strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return Config{}, &ConfigError{Problem: fmt.Sprintf("app name %q must not contain path separators", name)}
	}

	// Library defaults.
	cfg := Config{
		AppName:    name,
		LogDir:     filepath.Join("/var/log/apps", name),
		Roll:       RollDaily,
		Level:      slog.LevelInfo,
		Console:    true,
		File:       true,
		UTC:        true,
		RedactKeys: defaultRedactKeys,
	}

	// Environment variables override the defaults.
	if err := applyEnv(&cfg); err != nil {
		return Config{}, err
	}

	// Explicit options override the environment.
	for _, opt := range opts {
		opt(&cfg)
	}

	// A run ID is generated last so an explicit value always wins.
	if cfg.RunID == "" {
		cfg.RunID = NewRunID()
	}
	// Validate values that options could have set to nonsense.
	if cfg.Roll != RollDaily && cfg.Roll != RollNone {
		return Config{}, &ConfigError{Problem: fmt.Sprintf("roll %q must be %q or %q", cfg.Roll, RollDaily, RollNone)}
	}
	if cfg.File && strings.TrimSpace(cfg.LogDir) == "" {
		return Config{}, &ConfigError{Problem: "log dir must not be empty when file logging is on"}
	}
	return cfg, nil
}

// applyEnv overlays every recognised APPLOG_* variable onto cfg.
func applyEnv(cfg *Config) error {
	// APPLOG_LOG_DIR: directory for log files.
	if v, ok := os.LookupEnv(envPrefix + "LOG_DIR"); ok && strings.TrimSpace(v) != "" {
		cfg.LogDir = v
	}
	// APPLOG_FILE_ROLL: "daily" or "none".
	if v, ok := os.LookupEnv(envPrefix + "FILE_ROLL"); ok && strings.TrimSpace(v) != "" {
		cfg.Roll = Roll(strings.ToLower(strings.TrimSpace(v)))
	}
	// APPLOG_LEVEL: minimum severity.
	if v, ok := os.LookupEnv(envPrefix + "LEVEL"); ok && strings.TrimSpace(v) != "" {
		level, err := ParseLevel(v)
		if err != nil {
			return &ConfigError{Problem: envPrefix + "LEVEL: " + err.Error()}
		}
		cfg.Level = level
	}
	// The boolean variables share one parser so errors read consistently.
	for _, b := range []struct {
		name string
		dst  *bool
	}{
		{"CONSOLE", &cfg.Console},
		{"FILE", &cfg.File},
		{"UTC", &cfg.UTC},
	} {
		if v, ok := os.LookupEnv(envPrefix + b.name); ok && strings.TrimSpace(v) != "" {
			parsed, err := parseBool(v)
			if err != nil {
				return &ConfigError{Problem: fmt.Sprintf("%s%s=%q: %v", envPrefix, b.name, v, err)}
			}
			*b.dst = parsed
		}
	}
	// APPLOG_RUN_ID lets a parent process hand its run ID to children.
	if v, ok := os.LookupEnv(envPrefix + "RUN_ID"); ok && strings.TrimSpace(v) != "" {
		cfg.RunID = strings.TrimSpace(v)
	}
	return nil
}

// parseBool accepts the same truthy spellings as python-applog plus their
// falsy counterparts, and rejects everything else rather than guessing.
func parseBool(s string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	}
	// Anything else is a typo worth failing fast on.
	return false, fmt.Errorf("expected true or false")
}
