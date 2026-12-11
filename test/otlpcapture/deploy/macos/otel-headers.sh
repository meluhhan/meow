#!/bin/sh
# Claude Code's otelHeadersHelper: prints the tracker's auth header as JSON.
# The token stays in a 0600 file, so it never sits in the world-readable
# managed-settings.json. On any problem it prints {} so Claude Code keeps
# working (the tracker then answers 401 and nothing is stored).
token_file="${HOME}/.config/claudetrack/token"
token="$(tr -d '[:space:]' < "$token_file" 2>/dev/null)"
case "$token" in
  ''|*[!A-Za-z0-9_-]*) printf '{}\n' ;;
  *) printf '{"Authorization":"Bearer %s"}\n' "$token" ;;
esac
