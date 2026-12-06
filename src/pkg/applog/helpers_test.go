package applog

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// syncBuffer is a goroutine-safe bytes.Buffer standing in for the terminal.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p under the lock.
func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns everything written so far.
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// setupTest installs applog with a temp log dir and a captured console, and
// restores the previous defaults when the test ends.
func setupTest(t *testing.T, opts ...Option) (dir string, console *syncBuffer) {
	t.Helper()
	// Environment from the developer's shell must not leak into tests.
	for _, k := range []string{"LOG_DIR", "FILE_ROLL", "LEVEL", "CONSOLE", "FILE", "UTC", "RUN_ID"} {
		t.Setenv(envPrefix+k, "")
	}
	dir = t.TempDir()
	console = &syncBuffer{}
	all := append([]Option{WithLogDir(dir), WithConsoleWriter(console), WithForce()}, opts...)
	if _, err := Setup("test-app", all...); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	t.Cleanup(Reset)
	return dir, console
}

// parseLines decodes newline-separated JSON objects, failing on any bad line.
func parseLines(t *testing.T, data string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for i, line := range strings.Split(strings.TrimRight(data, "\n"), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("line %d is not valid JSON: %v\n%s", i+1, err, line)
		}
		out = append(out, m)
	}
	return out
}

// readLogFile returns the parsed records of the only log file in dir.
func readLogFile(t *testing.T, dir string) []map[string]any {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*"+fileExt))
	if err != nil || len(files) != 1 {
		t.Fatalf("want exactly one log file in %s, got %v (err %v)", dir, files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return parseLines(t, string(data))
}

// last returns the final record or fails.
func last(t *testing.T, recs []map[string]any) map[string]any {
	t.Helper()
	if len(recs) == 0 {
		t.Fatal("no records")
	}
	return recs[len(recs)-1]
}

// extraOf returns rec["extra"] as a map.
func extraOf(t *testing.T, rec map[string]any) map[string]any {
	t.Helper()
	e, ok := rec["extra"].(map[string]any)
	if !ok {
		t.Fatalf("record has no extra object: %v", rec)
	}
	return e
}
