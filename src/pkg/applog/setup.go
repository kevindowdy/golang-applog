package applog

import (
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"sync"
)

// SinkError reports that the file sink could not be opened. Setup still
// installed console logging when it returns one, so the application keeps
// running (and keeps logging to the terminal) while the operator fixes the
// log directory; the sink retries on every write.
type SinkError struct {
	// Path is the file that could not be opened.
	Path string
	// Err is the underlying failure.
	Err error
}

// Error implements the error interface.
func (e *SinkError) Error() string {
	return fmt.Sprintf("applog: file logging unavailable for %s: %v", e.Path, e.Err)
}

// Unwrap exposes the underlying failure to errors.Is / errors.As.
func (e *SinkError) Unwrap() error { return e.Err }

// state is the process-wide record of what Setup installed.
var state struct {
	// mu guards every other field.
	mu sync.Mutex
	// cfg is the active configuration, nil before Setup.
	cfg *Config
	// handler is the installed handler.
	handler *Handler
	// file is the active file sink, nil when file logging is off.
	file *fileSink
	// prevLogger, prevOut and prevFlags restore the pre-Setup defaults.
	prevLogger *slog.Logger
	prevOut    io.Writer
	prevFlags  int
}

// Setup installs the structured logger as the slog default.
//
// After it returns, slog.Info / slog.Default() / Named loggers and the legacy
// log package all write JSON Lines to the terminal and to a file. Settings
// resolve as: library default, then APPLOG_* environment variable, then the
// explicit options given here.
//
// Setup is idempotent: later calls return the active configuration without
// touching the handlers, so libraries and applications can both call it.
// Pass WithForce to rebuild (tests only).
//
// Errors: a *ConfigError means nothing was installed. A *SinkError means the
// file could not be opened; console logging is installed and the returned
// Config is valid, so most callers should log the error and carry on.
func Setup(appName string, opts ...Option) (Config, error) {
	state.mu.Lock()
	defer state.mu.Unlock()

	cfg, err := resolveConfig(appName, opts)
	if err != nil {
		return Config{}, err
	}
	// Already configured: hand back the active configuration untouched.
	if state.cfg != nil && !cfg.force {
		return *state.cfg, nil
	}
	// A forced rebuild first tears down the previous installation.
	if state.cfg != nil {
		teardownLocked()
	}

	// Remember what to restore on Close / Reset.
	state.prevLogger = slog.Default()
	state.prevOut = log.Writer()
	state.prevFlags = log.Flags()

	var sinks []sink
	var sinkErr error
	if cfg.Console {
		out := cfg.ConsoleWriter
		if out == nil {
			out = os.Stderr
		}
		sinks = append(sinks, sink{name: "console", w: out})
	}
	if cfg.File {
		fs := newFileSink(cfg)
		// Probe now so a bad directory is reported at startup, not silently
		// on the first record; the sink stays installed and keeps retrying.
		if perr := fs.Probe(); perr != nil {
			sinkErr = &SinkError{Path: fs.Path(), Err: perr}
		}
		state.file = fs
		sinks = append(sinks, sink{name: "file", w: fs})
	}

	h := newHandler(cfg, sinks)
	state.handler = h
	// SetDefault also redirects the std log package through this handler.
	slog.SetDefault(slog.New(h))
	state.cfg = &cfg
	return cfg, sinkErr
}

// teardownLocked closes sinks and restores the previous defaults. The caller
// must hold state.mu.
func teardownLocked() error {
	var err error
	if state.file != nil {
		err = state.file.Close()
	}
	// Restore slog first, then the std log package, whose output SetDefault
	// rewired and which slog.SetDefault will not rewire back.
	if state.prevLogger != nil {
		slog.SetDefault(state.prevLogger)
		log.SetOutput(state.prevOut)
		log.SetFlags(state.prevFlags)
	}
	state.cfg, state.handler, state.file = nil, nil, nil
	state.prevLogger, state.prevOut = nil, nil
	return err
}

// Close releases the log file and restores the logger that was active before
// Setup. It is safe to call when Setup never ran, and safe to defer.
func Close() error {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.cfg == nil {
		return nil
	}
	return teardownLocked()
}

// Reset is Close for tests that need a clean slate between cases.
func Reset() { _ = Close() }

// ActiveConfig returns the configuration installed by Setup, if any.
func ActiveConfig() (Config, bool) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.cfg == nil {
		return Config{}, false
	}
	return *state.cfg, true
}

// LogPath returns the file currently receiving records, or "" when file
// logging is off or Setup has not run.
func LogPath() string {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.file == nil {
		return ""
	}
	return state.file.Path()
}

// SetLevel changes the minimum severity of the installed handler at runtime
// (for example from an admin endpoint). It reports false before Setup.
func SetLevel(level slog.Level) bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.handler == nil {
		return false
	}
	state.handler.SetLevel(level)
	return true
}

// IsSinkError reports whether err is (or wraps) a *SinkError.
func IsSinkError(err error) bool {
	var se *SinkError
	return errors.As(err, &se)
}
