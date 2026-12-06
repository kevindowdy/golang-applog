# golang-applog

A reusable, structured logging module for Go applications. Call
`applog.Setup()` once at startup; from then on **every** log call in the
process — `slog.Info`, a package-level `applog.Named(...)` logger, even the
legacy `log.Printf` — is written as one [JSON Lines](https://jsonlines.org/)
record to **both the terminal and a file** that a log forwarder can scrape.

It is the Go sibling of [python-applog](https://github.com/rhody-technologies/python-applog)
and [dart-applog](https://github.com/kevindowdy/dart-applog) and emits the
same record shape (see [Log format](#log-format)).

## Why

- **Standard library underneath.** Built on `log/slog`; no third-party
  dependencies. It *adds a destination and a format*, it does not replace
  `slog`: your code keeps calling `slog` exactly as before.
- **Nothing is missed.** `Setup` installs the handler as the `slog` default,
  and `slog.SetDefault` also reroutes the standard `log` package, so
  dependencies that still call `log.Printf` end up in the same file.
- **Scrapable.** One complete line per record, written with a single
  `O_APPEND` write, in daily files (`<app>_YYYYMMDD.jsonl`) that match what
  [custom-datadog-log-forwarder](https://github.com/kevindowdy/custom-datadog-log-forwarder)
  looks for.
- **Safe by default.** Attributes whose key looks sensitive (`password`,
  `token`, `api_key`, `authorization`, `cookie`, …) are replaced with
  `[REDACTED]`. Logging never panics and a broken log directory degrades to
  console-only logging instead of crashing the app.

## Install

```sh
go get github.com/kevindowdy/golang-applog@latest
```

```go
import "github.com/kevindowdy/golang-applog/src/pkg/applog"
```

Requires Go 1.23+ (the module itself declares `go 1.23` so it can be imported
by services that have not moved to 1.24).

## Quick start

```go
package main

import (
	"log/slog"

	"github.com/kevindowdy/golang-applog/src/pkg/applog"
)

func main() {
	// Once, at startup.
	if _, err := applog.Setup("my-app"); err != nil && !applog.IsSinkError(err) {
		panic(err) // invalid configuration; nothing was installed
	}
	defer applog.Close()

	// Everywhere else: plain slog.
	slog.Info("started", "port", 8080)
}
```

Run the bundled demo to see it end to end:

```sh
APPLOG_LOG_DIR=./logs go run ./src
```

### One logger per package

`applog.Named` is safe at package scope — it resolves the active handler on
each call, so it works before `Setup` runs (and keeps working if tests
reconfigure logging):

```go
var logger = applog.Named("repository.user")

func (r *Repo) Get(ctx context.Context, id string) (*User, error) {
	logger.DebugContext(ctx, "loading user", "user_id", id)
	// ...
}
```

Always prefer the `*Context` methods: they carry the request ID and any other
ambient attributes (below) into the record.

### Correlating work

```go
// Attach attributes to every record logged under this context, at any depth.
ctx = applog.ContextWithAttrs(ctx, slog.String("user_id", id))

// Give a sub-task its own run ID (the process keeps its own).
ctx = applog.ContextWithRunID(ctx, applog.NewRunID())
```

### HTTP servers

```go
mux := http.NewServeMux()
// ... register routes ...
handler := applog.HTTPMiddleware(mux, applog.WithQuietPaths("/healthz"))
```

`HTTPMiddleware` adopts (or generates) an `X-Request-ID`, echoes it in the
response, stores it as `request_id` in the context so every layer's records
carry it, recovers panics (logging the stack as `exception.traceback`), and
writes one access record per request: method, path, route pattern, status,
bytes and `duration_ms`, at INFO / WARNING (4xx) / ERROR (5xx). Query strings
and bodies are never logged. Handlers can attach the failure that caused a
non-2xx response with `applog.RecordError(w, err)`.

## Log format

One JSON object per line:

```json
{"timestamp":"2026-10-27T14:30:52.294+00:00","log_id":"3f2b9c1e7a4d4f0e9b6a5d8c1e2f7a90","level":"INFO","app":"order-api","run_id":"9881fbb8efee432f8d4454dd5bb03d39","logger":"orders","module":"order_service","function":"(*Service).Create","line":32,"message":"order created","pid":99807,"extra":{"order_id":"A1","request_id":"c0ffee","total_cents":1999}}
```

| Field | Notes |
|---|---|
| `timestamp` | ISO-8601 with milliseconds and numeric offset (UTC by default). |
| `log_id` | UUID4 hex, unique per event. The terminal and file copies of one event are the same bytes, so they share it. The forwarder dedups on it. |
| `level` | `DEBUG`, `INFO`, `WARNING`, `ERROR`, `CRITICAL` (`slog.LevelWarn` renders as `WARNING`). |
| `app`, `run_id` | Application name and a per-process correlation ID (override per context with `ContextWithRunID`). |
| `logger` | The `Named` logger, or the caller's package path. A top-level `"logger"` attribute overrides it. |
| `module`, `function`, `line` | Source file stem, function and line of the call site. |
| `message`, `pid` | The message and the process ID. |
| `extra` | Every attribute, with `With`/`WithGroup`/`slog.Group` nesting preserved. |
| `exception` | Present when an attribute named `error`/`err` holds an `error`: `{type, message, traceback?}`. |

Attribute values that JSON cannot carry never break a line: `NaN`/`Inf`
become strings, durations render as `"1.5s"`, errors as their message, and
anything unmarshalable falls back to `fmt`'s `%+v`.

## Configuration

Settings resolve in order: **library default → `APPLOG_*` environment
variable → explicit option to `Setup`.** Changing where logs go never
requires editing code.

| Setting | Option | Environment variable | Default |
|---|---|---|---|
| App name | `Setup(appName, …)` (required) | — | — |
| Log directory | `WithLogDir` | `APPLOG_LOG_DIR` | `/var/log/apps/<app>` |
| File naming | `WithRoll` | `APPLOG_FILE_ROLL` (`daily`/`none`) | `daily` → `<app>_YYYYMMDD.jsonl`; `none` → `<app>.jsonl` |
| Level | `WithLevel` | `APPLOG_LEVEL` (`DEBUG`…`CRITICAL`) | `INFO` |
| Terminal echo (stderr) | `WithConsole` | `APPLOG_CONSOLE` | `true` |
| File sink | `WithFile` | `APPLOG_FILE` | `true` |
| UTC timestamps and file dates | `WithUTC` | `APPLOG_UTC` | `true` |
| Run ID | `WithRunID` | `APPLOG_RUN_ID` | fresh UUID4 |
| Redacted key fragments | `WithRedactKeys` | — | `password`, `secret`, `token`, `api_key`, `authorization`, `cookie`, … |

Change the level of a running process with `applog.SetLevel`.

### Errors from `Setup`

- `*ConfigError` — the configuration is invalid (bad level, empty app name…).
  Nothing was installed.
- `*SinkError` — the log file could not be opened. Console logging **is**
  installed and the returned `Config` is valid; the file sink retries on every
  write, so it heals once the directory is fixed. Log it and carry on.

`Setup` is idempotent: a second call returns the active configuration without
adding handlers or duplicating lines (`WithForce` rebuilds, for tests).

## Concurrency and rotation

- Each record is one `write(2)` to a file opened `O_APPEND`, so many
  goroutines **and** many processes can share one file without interleaving
  lines. The test suite proves both (8 goroutines × 250 records, and 6 real
  OS processes × 200 records each).
- The module never renames or truncates anything. `daily` simply opens a new
  file when the date changes; the date comes from the *record's* timestamp,
  so a record is always in the file that matches its date.
- If an external tool deletes or renames the file (logrotate, an operator),
  the next write reopens it — the same job `WatchedFileHandler` does in
  python-applog.
- The forwarder reads each *complete* line, so the trailing newline is only
  ever written together with the rest of the record.

## Development

```sh
go build ./...
gofmt -l .
go vet ./...
go test -race -cover ./...
```

Project layout:

```
src/main.go           Demo binary (go run ./src)
src/pkg/applog/       The importable module code
tests/                Integration test: builds and runs the demo binary
```

See [CHANGELOG.md](CHANGELOG.md) for release history and
[CONTRIBUTING.md](CONTRIBUTING.md) for the contribution workflow.

## License

Licensed under the terms in [LICENSE](LICENSE).
