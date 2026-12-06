package applog

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// recordAt builds a record with an explicit timestamp, as if it had been
// created at t.
func recordAt(t time.Time, msg string) slog.Record {
	return slog.NewRecord(t, slog.LevelInfo, msg, 0)
}

func TestDailyRollNamesFilesByRecordDate(t *testing.T) {
	dir, _ := setupTest(t, WithConsole(false))
	h := slog.Default().Handler()

	day1 := time.Date(2026, 3, 9, 23, 59, 59, 0, time.UTC)
	day2 := day1.Add(2 * time.Second)
	_ = h.Handle(context.Background(), recordAt(day1, "late"))
	_ = h.Handle(context.Background(), recordAt(day2, "early"))
	_ = h.Handle(context.Background(), recordAt(day1, "straggler"))

	for name, wantMsgs := range map[string][]string{
		"test-app_20260309.jsonl": {"late", "straggler"},
		"test-app_20260310.jsonl": {"early"},
	} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("expected %s: %v", name, err)
		}
		var got []string
		for _, rec := range parseLines(t, string(data)) {
			got = append(got, rec["message"].(string))
		}
		if strings.Join(got, ",") != strings.Join(wantMsgs, ",") {
			t.Errorf("%s = %v, want %v", name, got, wantMsgs)
		}
	}
}

func TestDailyRollHonoursTimeZoneSetting(t *testing.T) {
	loc := time.FixedZone("UTC+5", 5*3600)
	t0 := time.Date(2026, 3, 9, 22, 0, 0, 0, time.UTC) // 03:00 next day at UTC+5

	for _, utc := range []bool{true, false} {
		s := newFileSink(Config{AppName: "app", LogDir: "d", Roll: RollDaily, UTC: utc})
		got := filepath.Base(s.pathFor(t0.In(loc)))
		want := "app_20260309.jsonl"
		if !utc {
			// Local() is the machine zone; compare against it explicitly.
			want = "app_" + t0.Local().Format("20060102") + ".jsonl"
		}
		if got != want {
			t.Errorf("utc=%v: got %s, want %s", utc, got, want)
		}
	}
}

func TestAppNameResemblingATimeLayoutIsNotReinterpreted(t *testing.T) {
	s := newFileSink(Config{AppName: "Jan-Monday-2006", LogDir: "d", Roll: RollDaily, UTC: true})
	got := filepath.Base(s.pathFor(time.Date(2026, 3, 9, 0, 0, 0, 0, time.UTC)))
	if got != "Jan-Monday-2006_20260309.jsonl" {
		t.Errorf("file name = %s", got)
	}
}

func TestFileIsReopenedAfterExternalDeletion(t *testing.T) {
	dir, _ := setupTest(t, WithConsole(false))
	slog.Info("before")
	path := LogPath()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	slog.Info("after")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("file not recreated: %v", err)
	}
	recs := parseLines(t, string(data))
	if len(recs) != 1 || recs[0]["message"] != "after" {
		t.Errorf("records after deletion = %v (dir %s)", recs, dir)
	}
}

func TestFileIsReopenedAfterExternalRename(t *testing.T) {
	setupTest(t, WithConsole(false))
	slog.Info("one")
	path := LogPath()
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	slog.Info("two")

	rotated, _ := os.ReadFile(path + ".1")
	fresh, _ := os.ReadFile(path)
	if len(parseLines(t, string(rotated))) != 1 || len(parseLines(t, string(fresh))) != 1 {
		t.Errorf("rotated=%q fresh=%q", rotated, fresh)
	}
}

func TestWritesAfterCloseAreRefused(t *testing.T) {
	s := newFileSink(Config{AppName: "app", LogDir: t.TempDir(), Roll: RollNone, UTC: true})
	if _, err := s.Write([]byte("a\n")); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("b\n")); err == nil {
		t.Error("a write after Close must fail instead of resurrecting the file")
	}
	// Closing again is fine.
	if err := s.Close(); err != nil {
		t.Errorf("second close: %v", err)
	}
}
