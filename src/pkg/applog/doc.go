// Package applog is a reusable, structured logging module for Go applications.
//
// It does not replace log/slog. Call Setup once at startup; from then on every
// call made through the standard library (slog.Info, slog.Default(), a logger
// from Named, and even the legacy log.Printf) is rendered as one JSON Lines
// record and written to both the terminal (stderr) and a file that an existing
// log forwarder can scrape.
//
// Minimal usage:
//
//	if _, err := applog.Setup("my-app"); err != nil {
//		// Nothing was installed (bad configuration) or file logging is
//		// degraded; see the error types in this package.
//	}
//	defer applog.Close()
//
//	var logger = applog.Named("orders") // safe at package scope
//	logger.InfoContext(ctx, "order created", "order_id", id)
//
// The record shape is shared with python-applog and dart-applog; see the
// README for the field list.
package applog
