# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- `src/pkg/applog`: a structured logging module built on `log/slog`.
  `applog.Setup` installs a JSON Lines handler as the `slog` default so every
  `slog` call (and the legacy `log` package) is written to both the terminal
  and a daily file (`<app>_YYYYMMDD.jsonl`) that a log forwarder can scrape.
  Emits the same record shape as python-applog and dart-applog (`timestamp`,
  `log_id`, `level`, `app`, `run_id`, `logger`, `module`, `function`, `line`,
  `message`, `pid`, `extra`, `exception`).
- `applog.Named` loggers that are safe at package scope, context helpers
  (`ContextWithAttrs`, `ContextWithRunID`), automatic redaction of sensitive
  attribute keys, `APPLOG_*` environment configuration, runtime `SetLevel`,
  and graceful degradation to console-only logging when the log directory is
  unusable (`*SinkError`).
- `applog.HTTPMiddleware`: request IDs (`X-Request-ID`), panic recovery and a
  structured access log, plus `applog.RecordError` for handlers.
- Unit tests (95% coverage, race-clean) including multi-goroutine and
  multi-process writers, and an integration test that builds and runs the demo.

### Changed

- Module path is now `github.com/kevindowdy/golang-applog` and the declared Go
  version is 1.23 so the module can be imported by services still on 1.23.
- `src/main.go` is now a demo of the module instead of a placeholder.

### Removed

- Template placeholder code (`src/utilities/example_client.go`,
  `tests/example_test.go`).

## [0.1.0] - 2026-09-02

### Added

- Initial release of the template repository.
