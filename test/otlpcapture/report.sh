#!/usr/bin/env bash
# Print the Claude Code usage report from the tracker's stored rows.
#
# Usage: ./report.sh [data-dir] [days]
#   data-dir  directory the tracker writes to (default: data)
#   days      IST days to cover, including today (default: 7)
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
data_dir="${1:-data}"
days="${2:-7}"

if ! command -v duckdb >/dev/null; then
  echo "report: duckdb is not installed (brew install duckdb)" >&2
  exit 1
fi
if ! [[ "$days" =~ ^[1-9][0-9]*$ ]]; then
  echo "report: days must be a positive whole number, got '$days'" >&2
  exit 1
fi
data_dir="$(cd "$data_dir" 2>/dev/null && pwd)" || { echo "report: no data directory '$1'" >&2; exit 1; }

# A table with no files yet reads from an empty file, so the report still
# runs on day one.
empty="$(mktemp)"
trap 'rm -f "$empty"' EXIT
glob_or_empty() {
  if compgen -G "$data_dir/$1/*.ndjson" >/dev/null; then
    echo "$data_dir/$1/*.ndjson"
  else
    echo "$empty"
  fi
}
events_glob="$(glob_or_empty events)"
metrics_glob="$(glob_or_empty metrics)"

# Paths go to DuckDB as SQL string literals; double any single quote.
sql_quote() { printf "'%s'" "${1//\'/\'\'}"; }

duckdb -no-agent :memory: <<SQL
SET VARIABLE events_glob = $(sql_quote "$events_glob");
SET VARIABLE metrics_glob = $(sql_quote "$metrics_glob");
SET VARIABLE days = $days;
.read $(sql_quote "$here/sql/load.sql")
.read $(sql_quote "$here/sql/insights.sql")
.mode box
.read $(sql_quote "$here/sql/report.sql")
SQL
