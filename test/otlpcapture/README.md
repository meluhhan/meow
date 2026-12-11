# claudetrack (local)

A Claude Code usage tracker for one Mac.
- It runs 24/7 as a background service.
- Every Claude Code on the machine reports to it automatically: terminal, VS Code/Antigravity extensions, and the Code tab in Claude Desktop.
- It stores metadata only: tokens, cost, model, commits, PRs, lines changed, and edit and tool decisions. Never prompts, responses or code.

The company version has the same shape. Fleet pushes the same settings file, and the endpoint is the GKE ingest instead of `127.0.0.1`.

```
login → launchd starts tracker (restarts on crash)
Claude Code starts → reads ~/.claude/settings.json → telemetry on → otel-headers.sh adds token
  → POST 127.0.0.1:4318/v1/{metrics,logs} → flatten + strip content → fsync'd NDJSON → report.sh
```

## Install

```sh
deploy/macos/install.sh
```

The script:
1. builds the binary;
2. creates the token (`~/.config/claudetrack/token`, mode 0600) if it's missing;
3. installs the LaunchAgent `com.wohlig.claudetrack` and starts it;
4. checks that the tracker answers;
5. merges the telemetry keys into `~/.claude/settings.json`, backing it up first.

No sudo is needed. Restart open Claude Code sessions once.

Why user settings and not `/Library/Application Support/ClaudeCode/managed-settings.json`: if your org has server-managed settings in the Claude admin console, Claude Code uses only one managed source ("first-wins"), so it ignores that local file. User settings still apply.

Re-run `install.sh` at any time to upgrade; it's safe to repeat. To remove the tracker, run `deploy/macos/uninstall.sh`. It removes only the keys it added, and keeps the data and the token.

| What | Where |
|------|-------|
| Binary | `~/Library/Application Support/claudetrack/bin/claudetrack` |
| Data | `~/Library/Application Support/claudetrack/data/{events,metrics}/YYYY-MM-DD.ndjson` |
| Log | `~/Library/Logs/claudetrack/tracker.log` |
| Token + headers helper | `~/.config/claudetrack/` |
| Service | `~/Library/LaunchAgents/com.wohlig.claudetrack.plist` |

Status: `launchctl print gui/$(id -u)/com.wohlig.claudetrack | grep state`

## Report

```sh
./report.sh "$HOME/Library/Application Support/claudetrack/data" 7   # last 7 days, IST
```

It shows:
- per person: cost, model mix, commits, PRs, cost per commit and per PR;
- usage quality: cache hits, starting context, Opus on light sessions, errors, denials;
- tips, a daily view, and data checks (event cost should equal metric cost).

Needs `duckdb`.

## Safety

- **Tracker down:** Claude Code carries on unaffected (tested). That data is lost, never corrupted.
- **Crash:** launchd restarts the tracker within about 10s, and never in a tight loop.
- **Auth:**
  - a bearer token is checked in constant time;
  - the token lives only in a 0600 file. It's not in argv, the plist or the settings file; Claude Code gets it from `otel-headers.sh`;
  - the tracker refuses a token file that other users can read;
  - it refuses to listen off loopback without a token.
- **Durability:**
  - rows are fsync'd before the tracker replies 200, and it replies 503 if storage fails;
  - a torn last line is repaired on start;
  - writes are refused when free disk space drops below 512 MiB;
  - retries are deduped in SQL.
- **Privacy:** allowlisted events and attributes only. Prompt, response and tool-input fields are dropped even if content logging is turned on.

## Develop

```sh
gofmt -l . && go vet ./... && go test -race -cover ./...
go build -o otlpcapture . && CLAUDETRACK_TOKEN=dev ./otlpcapture -addr 127.0.0.1:8080 -capture-dir fixtures
```

Flags: `-addr` (default `127.0.0.1:4318`), `-data-dir`, `-token-file`, `-capture-dir` (keeps raw requests as fixtures), `-max-body-bytes`, `-min-free-mb`, `-v`.

`data/` and `fixtures/` hold real work emails. They're git-ignored: never commit or share them.

| Path | Role |
|------|------|
| `main.go` | Flags, token loading, HTTP server, clean shutdown |
| `internal/receiver` | HTTP handler: auth, size and type checks, OTLP decoding |
| `internal/rows` | Flattens OTLP into privacy-safe rows; allowlists; dedupe keys |
| `internal/store` | Append-only daily NDJSON: fsync, torn-line repair, low-disk guard |
| `internal/pipeline` | receiver → rows → store wiring; keeps fixtures (optional) |
| `internal/fixture` | Raw request capture for tests |
| `sql/` | DuckDB load (dedupe, delta conversion), insights, report |
| `deploy/macos/` | LaunchAgent, headers helper, settings template, install and uninstall |
