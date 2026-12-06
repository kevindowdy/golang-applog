package applog

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

// helperEnv switches the test binary into "writer process" mode.
const helperEnv = "APPLOG_TEST_HELPER_DIR"

func TestConcurrentGoroutinesNeverCorruptLines(t *testing.T) {
	dir, _ := setupTest(t, WithConsole(false))
	const goroutines, perG = 8, 250

	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perG; i++ {
				slog.Info("concurrent", "g", g, "i", i, "pad", "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx")
			}
		}()
	}
	wg.Wait()

	assertAllLinesIntact(t, readLogFile(t, dir), goroutines*perG)
}

// TestHelperWriterProcess is not a real test: when helperEnv is set it acts as
// one of the writer processes spawned by TestMultipleProcessesShareOneFile.
func TestHelperWriterProcess(t *testing.T) {
	dir := os.Getenv(helperEnv)
	if dir == "" {
		t.Skip("only runs as a spawned helper")
	}
	id, _ := strconv.Atoi(os.Getenv("APPLOG_TEST_HELPER_ID"))
	if _, err := Setup("shared", WithLogDir(dir), WithConsole(false), WithForce()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		slog.Info("from process", "proc", id, "i", i)
	}
	Reset()
}

func TestMultipleProcessesShareOneFile(t *testing.T) {
	dir := t.TempDir()
	const procs, perProc = 6, 200

	cmds := make([]*exec.Cmd, procs)
	for p := 0; p < procs; p++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperWriterProcess$")
		cmd.Env = append(os.Environ(), helperEnv+"="+dir, "APPLOG_TEST_HELPER_ID="+strconv.Itoa(p))
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds[p] = cmd
	}
	for p, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("writer %d failed: %v", p, err)
		}
	}

	files, _ := filepath.Glob(filepath.Join(dir, "shared_*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("want one shared file, got %v", files)
	}
	recs := readLogFile(t, dir)
	assertAllLinesIntact(t, recs, procs*perProc)

	// Every (proc, i) pair must appear exactly once: nothing lost or doubled.
	seen := map[string]int{}
	for _, rec := range recs {
		e := extraOf(t, rec)
		seen[fmt.Sprint(e["proc"], "/", e["i"])]++
	}
	for k, n := range seen {
		if n != 1 {
			t.Errorf("record %s appeared %d times", k, n)
		}
	}
}

// assertAllLinesIntact checks count and log_id uniqueness; parsing already
// proved each line is valid JSON.
func assertAllLinesIntact(t *testing.T, recs []map[string]any, want int) {
	t.Helper()
	if len(recs) != want {
		t.Fatalf("got %d records, want %d", len(recs), want)
	}
	ids := map[string]bool{}
	for _, rec := range recs {
		id, _ := rec["log_id"].(string)
		if !hex32.MatchString(id) || ids[id] {
			t.Fatalf("bad or duplicate log_id %q", id)
		}
		ids[id] = true
	}
}
