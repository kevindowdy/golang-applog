package applog

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// fileExt is the extension of every log file. JSON Lines files conventionally
// use .jsonl.
const fileExt = ".jsonl"

// fileSink appends records to a log file under a directory.
//
// It is safe for concurrent use by goroutines, and safe for many processes to
// share one file because every record is written with a single write(2) call
// to a file opened with O_APPEND. It never renames or truncates files; with
// RollDaily it simply opens a differently named file when the date changes.
type fileSink struct {
	// mu serialises writes and (re)opens within this process.
	mu sync.Mutex
	// dir is the directory that holds the files.
	dir string
	// app is the application name used in file names.
	app string
	// roll selects the naming scheme.
	roll Roll
	// utc picks the time zone used for the date in daily file names.
	utc bool
	// clock returns the current time.
	clock func() time.Time
	// file is the currently open file, nil when closed.
	file *os.File
	// path is the path of file.
	path string
	// closed makes Write fail after Close instead of silently reopening.
	closed bool
}

// newFileSink builds a sink; it does not touch the file system until the
// first write or an explicit open.
func newFileSink(cfg Config) *fileSink {
	// Default the clock so callers can leave it unset.
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	return &fileSink{dir: cfg.LogDir, app: cfg.AppName, roll: cfg.Roll, utc: cfg.UTC, clock: clock}
}

// pathFor returns the file path that records written at t belong to.
func (s *fileSink) pathFor(t time.Time) string {
	// A single file when no daily roll is requested.
	if s.roll == RollNone {
		return filepath.Join(s.dir, s.app+fileExt)
	}
	// Daily files use the same time zone as the record timestamps, so a
	// record's date always matches the file it lands in.
	if s.utc {
		t = t.UTC()
	} else {
		t = t.Local()
	}
	// The date is formatted separately from the app name so an app name that
	// resembles a time layout (e.g. "Jan") is never reinterpreted.
	return filepath.Join(s.dir, s.app+"_"+t.Format("20060102")+fileExt)
}

// Write appends p (one complete JSON line) to the file for the current time.
func (s *fileSink) Write(p []byte) (int, error) {
	return s.WriteAt(p, s.clock())
}

// WriteAt appends p to the file that a record created at t belongs to, so a
// record's timestamp date always matches the date in its file name even when
// it is written a moment after midnight.
func (s *fileSink) WriteAt(p []byte, t time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Refuse writes after Close so a late log cannot resurrect the file.
	if s.closed {
		return 0, os.ErrClosed
	}
	// Open or reopen the file if the day changed or it was moved away.
	if err := s.ensureOpen(t); err != nil {
		return 0, err
	}
	// One Write call per record keeps O_APPEND writes atomic across processes.
	return s.file.Write(p)
}

// ensureOpen makes sure s.file points at the correct, still-linked file for
// a record created at t.
func (s *fileSink) ensureOpen(t time.Time) error {
	want := s.pathFor(t)
	// Reuse the open file when it is still the right one.
	if s.file != nil && want == s.path && s.stillLinked() {
		return nil
	}
	// Release the stale handle before opening its replacement.
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
	// Create the directory lazily so a missing dir heals itself.
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	// Append-only, create if missing; permissions allow a forwarder user to read.
	f, err := os.OpenFile(want, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open log file: %w", err)
	}
	s.file, s.path = f, want
	return nil
}

// stillLinked reports whether the open file is still the one at s.path.
//
// It detects an external tool (logrotate, an operator) that deleted or
// renamed the file, the same job WatchedFileHandler does in python-applog.
func (s *fileSink) stillLinked() bool {
	onDisk, err := os.Stat(s.path)
	if err != nil {
		return false
	}
	open, err := s.file.Stat()
	if err != nil {
		return false
	}
	return os.SameFile(onDisk, open)
}

// Probe opens the file now so configuration problems surface at startup.
func (s *fileSink) Probe() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensureOpen(s.clock())
}

// Path returns the path of the file currently (or most recently) in use.
func (s *fileSink) Path() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path != "" {
		return s.path
	}
	return s.pathFor(s.clock())
}

// Close flushes nothing (writes are unbuffered) and releases the file.
func (s *fileSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.file == nil {
		return nil
	}
	err := s.file.Close()
	s.file = nil
	// Closing an already-closed file is not worth reporting.
	if errors.Is(err, os.ErrClosed) {
		return nil
	}
	return err
}
