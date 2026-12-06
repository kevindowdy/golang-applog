package applog

import (
	"fmt"
	"log/slog"
	"strings"
)

// LevelCritical is the severity above slog.LevelError. slog has no built-in
// critical level, but the cross-language log contract does.
const LevelCritical slog.Level = slog.LevelError + 4

// levelName maps a slog level to the contract's canonical level name.
//
// The names are the Python logging names (WARNING, not WARN) so that a
// forwarder sees identical values regardless of which language wrote the line.
func levelName(l slog.Level) string {
	// Check from the most severe level down so ranges between named levels
	// round down to the nearest named severity.
	switch {
	case l >= LevelCritical:
		return "CRITICAL"
	case l >= slog.LevelError:
		return "ERROR"
	case l >= slog.LevelWarn:
		return "WARNING"
	case l >= slog.LevelInfo:
		return "INFO"
	default:
		return "DEBUG"
	}
}

// ParseLevel converts a level name (case-insensitive) to a slog.Level.
//
// It accepts DEBUG, INFO, WARN, WARNING, ERROR, CRITICAL and FATAL, and
// returns an error naming the accepted values for anything else.
func ParseLevel(name string) (slog.Level, error) {
	// Normalise so " warning " and "Warning" are accepted.
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "DEBUG":
		return slog.LevelDebug, nil
	case "INFO":
		return slog.LevelInfo, nil
	case "WARN", "WARNING":
		return slog.LevelWarn, nil
	case "ERROR":
		return slog.LevelError, nil
	case "CRITICAL", "FATAL":
		return LevelCritical, nil
	}
	// Anything else is a configuration mistake worth failing fast on.
	return 0, fmt.Errorf("invalid level %q; expected one of DEBUG, INFO, WARNING, ERROR, CRITICAL", name)
}
