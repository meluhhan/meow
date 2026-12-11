# claude-track

Tracks how a team uses **Claude Code**: who uses it, how much, which models, what it costs, and what it produces (commits, PRs, lines changed, accepted edits). It also flags usage that wastes money.

It works from Claude Code's built-in OpenTelemetry. Nobody launches Claude differently, and no GitHub or repo access is needed: commits and PRs come from Claude Code's own counters. Only metadata is stored, never prompts, responses or code.

```
Claude Code (terminal, VS Code / Antigravity / Cursor extension, Desktop Code tab)
   │  OTLP/HTTP, bearer token
   ▼
tracker (Go)  ──▶  allowlist + strip content  ──▶  append-only NDJSON (fsync)  ──▶  DuckDB SQL report
```

**Status:** the local, single-machine version is built and tested (below). The planned team version runs the same tracker as a service, with BigQuery storage and a dashboard.

## Quick start (macOS)

Requirements: Go, `jq`, and `duckdb` (for the report).

```sh
cd test/otlpcapture
deploy/macos/install.sh      # background service + Claude Code settings, no sudo
# restart any open Claude Code sessions, then just work
./report.sh "$HOME/Library/Application Support/claudetrack/data" 7
```

What `install.sh` does:
1. builds the tracker;
2. runs it as a launchd service that starts at login, restarts on crash and listens on `127.0.0.1:4318`;
3. creates a private token;
4. adds the telemetry keys to `~/.claude/settings.json`, backing it up first.

`deploy/macos/uninstall.sh` reverses all of this and keeps your data.

## What the report shows

| Section | Examples |
|---|---|
| Per person | sessions, requests, cost, % Opus, commits, PRs, lines added, edit accept %, cost per commit and per PR, active minutes |
| Usage quality | cache-hit %, starting context size, Opus used for light sessions, error % and rate limits, blocked tool calls |
| Tips | "Opus used for 3 light sessions costing $0.75: use Sonnet or Haiku" · "Sessions start with ~49k tokens: disable unused MCP servers" |
| Data checks | event cost vs metric cost (they should match), suspect timestamps, unknown users |

## Design choices

- **Metadata only.** Events and attributes are allowlisted. Prompt, response and tool-input fields are dropped even if someone turns content logging on. Unknown fields are counted, never stored.
- **Never breaks Claude Code.** If the tracker is down, Claude runs normally (tested); only that period's data is lost.
- **Durable:**
  - rows are fsync'd before the tracker replies 200, and it replies 503 with `Retry-After` when storage fails;
  - a torn last line is repaired on start;
  - writes are refused when free disk space runs low.
- **Correct counts:**
  - each row has a SHA-256 dedupe key, so retries are never double-counted;
  - metrics use delta temporality, and cumulative is converted if it shows up;
  - days are counted in IST, and clock skew is flagged.
- **Secure by default:**
  - a bearer token is checked in constant time;
  - the token lives in a 0600 file. It's not in argv, the plist or the settings; Claude Code gets it from a headers helper;
  - the tracker refuses to listen off loopback without a token;
  - body size and decompressed size are capped, and the server has timeouts.

Note: if your organization pushes **server-managed settings** from the Claude admin console, Claude Code ignores `/Library/Application Support/ClaudeCode/managed-settings.json`, because only one managed source is used. That's why the installer writes user settings. For a team rollout, put the same `env` block in the admin console's managed settings instead.

## Layout

| Path | What |
|---|---|
| `test/otlpcapture/main.go` | Flags, token loading, HTTP server, clean shutdown |
| `test/otlpcapture/internal/receiver` | OTLP/HTTP handler: auth, limits, protobuf and JSON, gzip |
| `test/otlpcapture/internal/rows` | Flattens OTLP into privacy-safe rows, allowlists, dedupe keys |
| `test/otlpcapture/internal/store` | Append-only daily NDJSON with fsync, torn-line repair and a low-disk guard |
| `test/otlpcapture/internal/pipeline` | Wires receiver → rows → store |
| `test/otlpcapture/sql/` | DuckDB load, insights and report |
| `test/otlpcapture/deploy/macos/` | LaunchAgent, headers helper, install and uninstall |

More detail: [test/otlpcapture/README.md](test/otlpcapture/README.md).

## Develop

```sh
cd test/otlpcapture
gofmt -l . && go vet ./... && go test -race -cover ./...
```

The tests run on sanitized real Claude Code exports (`internal/rows/testdata`). Real captures (`fixtures/`) and usage data (`data/`) hold work emails and are git-ignored.
