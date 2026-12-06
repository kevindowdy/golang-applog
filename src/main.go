// Command demo is a runnable example of the applog module: it configures
// logging once, then logs through slog, a named logger and the legacy log
// package, so every call lands in both the terminal and the log file.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"

	"github.com/kevindowdy/golang-applog/src/pkg/applog"
)

// orders is a package-scope logger; applog.Named is safe before Setup runs.
var orders = applog.Named("orders")

// main configures logging and emits a few representative records.
func main() {
	// Configure once, at startup. Settings come from APPLOG_* variables.
	cfg, err := applog.Setup("applog-demo")
	// A SinkError means the file is unavailable but console logging works.
	if err != nil && !applog.IsSinkError(err) {
		fmt.Fprintln(os.Stderr, "logging setup failed:", err)
		os.Exit(1)
	}
	// Flush and release the file on exit.
	defer applog.Close()
	// Surface a degraded file sink through the logger that is now running.
	if err != nil {
		slog.Warn("file logging is unavailable", "error", err)
	}

	// Ambient attributes ride along on every record logged with this context.
	ctx := applog.ContextWithAttrs(context.Background(), slog.String("request_id", "demo-1"))

	// A plain slog call.
	slog.Info("demo started", "log_path", applog.LogPath(), "run_id", cfg.RunID)
	// A named logger with structured attributes.
	orders.InfoContext(ctx, "order created", "order_id", "A1", "total_cents", 1999)
	// Sensitive keys are redacted automatically.
	orders.WarnContext(ctx, "payment retry", "attempt", 2, "api_key", "never-logged")
	// An error attribute becomes the structured "exception" field.
	orders.ErrorContext(ctx, "payment failed", "error", errors.New("card declined"))
	// Legacy log package calls are captured too.
	log.Printf("legacy message from the log package")
}
