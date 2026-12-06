// Package tests holds integration tests that exercise the built demo binary
// the way an operator (and the log forwarder) would see it.
package tests

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// forwarderEntry mirrors the fields custom-datadog-log-forwarder requires.
type forwarderEntry struct {
	Timestamp   string `json:"timestamp"`
	Level       string `json:"level"`
	LogID       string `json:"log_id"`
	Message     string `json:"message"`
	Application string `json:"app"`
}

// TestDemoBinaryWritesIdenticalTerminalAndFileOutput builds the demo, runs
// it, and checks that terminal and file carry the same lines, that every
// line satisfies the forwarder's contract, and that secrets stayed out.
func TestDemoBinaryWritesIdenticalTerminalAndFileOutput(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "demo")
	build := exec.Command("go", "build", "-o", bin, "../src")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build failed: %v\n%s", err, out)
	}

	logDir := t.TempDir()
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "APPLOG_LOG_DIR="+logDir, "APPLOG_LEVEL=debug")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("demo failed: %v\n%s", err, stderr.String())
	}

	files, _ := filepath.Glob(filepath.Join(logDir, "applog-demo_*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("want one daily file, got %v", files)
	}
	fileBytes, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	// The terminal copy and the file copy must be byte-for-byte identical.
	if !bytes.Equal(fileBytes, stderr.Bytes()) {
		t.Errorf("terminal and file differ:\nterminal:\n%s\nfile:\n%s", stderr.String(), fileBytes)
	}
	if strings.Contains(string(fileBytes), "never-logged") {
		t.Error("a redacted value reached the log file")
	}

	lines := strings.Split(strings.TrimRight(string(fileBytes), "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("want 5 records, got %d:\n%s", len(lines), fileBytes)
	}
	ids := map[string]bool{}
	for _, line := range lines {
		var e forwarderEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("not valid JSON: %v\n%s", err, line)
		}
		if e.Timestamp == "" || e.Level == "" || e.LogID == "" || e.Message == "" || e.Application != "applog-demo" {
			t.Errorf("forwarder-required field missing: %s", line)
		}
		if ids[e.LogID] {
			t.Errorf("duplicate log_id %s", e.LogID)
		}
		ids[e.LogID] = true
	}
}
