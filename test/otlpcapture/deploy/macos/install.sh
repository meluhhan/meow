#!/usr/bin/env bash
# Installs the Claude Code usage tracker as a per-user background service
# (launchd LaunchAgent) and adds the telemetry keys to the user's Claude Code
# settings (~/.claude/settings.json), so every Claude Code on this Mac reports
# to it. Safe to re-run: it upgrades in place.
#
# Why user settings and not /Library/.../managed-settings.json: when the org
# has server-managed settings in the Claude admin console, Claude Code uses
# only that managed source ("first-wins") and ignores the local file. User
# settings still apply underneath it.
#
# Usage: deploy/macos/install.sh
set -euo pipefail

readonly LABEL="com.wohlig.claudetrack"
readonly ADDR="127.0.0.1:4318"
readonly APP_DIR="${HOME}/Library/Application Support/claudetrack"
readonly BIN="${APP_DIR}/bin/claudetrack"
readonly DATA_DIR="${APP_DIR}/data"
readonly SETTINGS_OUT="${APP_DIR}/managed-settings.json"
readonly CONF_DIR="${HOME}/.config/claudetrack"
readonly TOKEN_FILE="${CONF_DIR}/token"
readonly HELPER="${CONF_DIR}/otel-headers.sh"
readonly LOG_DIR="${HOME}/Library/Logs/claudetrack"
readonly PLIST="${HOME}/Library/LaunchAgents/${LABEL}.plist"
readonly USER_SETTINGS="${HOME}/.claude/settings.json"

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly here
readonly module_root="${here}/../.."
readonly domain="gui/$(id -u)"

die() { echo "install: $*" >&2; exit 1; }
step() { echo "==> $*"; }

# render TEMPLATE OUT KEY=VALUE...: replaces @KEY@ with VALUE. Values must
# not contain characters that would break sed, XML or JSON.
render() {
  local template="$1" out="$2" expr=() pair key value
  shift 2
  for pair in "$@"; do
    key="${pair%%=*}" value="${pair#*=}"
    [[ "${value}" != *[\|\&\<\>\"\\]* ]] || die "unsafe character in ${key}: ${value}"
    expr+=(-e "s|@${key}@|${value}|g")
  done
  sed "${expr[@]}" "${template}" > "${out}"
  ! grep -q '@[A-Z_]*@' "${out}" || die "unrendered placeholder in ${out}"
}

[[ "$(uname -s)" == "Darwin" ]] || die "macOS only"
for cmd in go launchctl plutil curl openssl lsof jq; do
  command -v "${cmd}" >/dev/null || die "missing command: ${cmd}"
done
[[ "${HELPER}" != *" "* ]] || die "home directory path contains a space: ${HOME}"

step "Building tracker"
mkdir -p "${APP_DIR}/bin" "${DATA_DIR}" "${LOG_DIR}" "$(dirname "${PLIST}")"
chmod 700 "${APP_DIR}" "${DATA_DIR}" "${LOG_DIR}"
tmp_bin="$(mktemp "${APP_DIR}/bin/.claudetrack.XXXXXX")"
trap 'rm -f "${tmp_bin}"' EXIT
(cd "${module_root}" && go build -trimpath -o "${tmp_bin}" .)
chmod 755 "${tmp_bin}"

step "Token and headers helper"
mkdir -p "${CONF_DIR}" && chmod 700 "${CONF_DIR}"
if [[ ! -s "${TOKEN_FILE}" ]]; then
  (umask 077 && openssl rand -hex 32 > "${TOKEN_FILE}")
  echo "    created ${TOKEN_FILE}"
fi
chmod 600 "${TOKEN_FILE}"
install -m 700 "${here}/otel-headers.sh" "${HELPER}"
[[ "$("${HELPER}")" == '{"Authorization":"Bearer '* ]] || die "headers helper did not produce a token header"

step "Stopping old service (if any)"
launchctl bootout "${domain}/${LABEL}" 2>/dev/null || true
for _ in 1 2 3 4 5 6 7 8 9 10; do
  launchctl print "${domain}/${LABEL}" >/dev/null 2>&1 || break
  sleep 0.5
done
if lsof -nP -iTCP:"${ADDR##*:}" -sTCP:LISTEN >/dev/null 2>&1; then
  die "port ${ADDR##*:} is already in use by: $(lsof -nP -iTCP:"${ADDR##*:}" -sTCP:LISTEN | awk 'NR==2{print $1" (pid "$2")"}')"
fi
mv -f "${tmp_bin}" "${BIN}"

step "Starting service ${LABEL}"
render "${here}/${LABEL}.plist.tmpl" "${PLIST}" \
  "BIN=${BIN}" "ADDR=${ADDR}" "DATA_DIR=${DATA_DIR}" \
  "TOKEN_FILE=${TOKEN_FILE}" "LOG_FILE=${LOG_DIR}/tracker.log"
plutil -lint -s "${PLIST}" || die "invalid plist ${PLIST}"
launchctl bootstrap "${domain}" "${PLIST}"

step "Health check"
status=""
for _ in $(seq 1 20); do
  status="$(curl -s -o /dev/null -w '%{http_code}' -X POST "http://${ADDR}/v1/logs" || true)"
  [[ "${status}" == "401" ]] && break
  sleep 0.5
done
[[ "${status}" == "401" ]] || die "tracker not answering (got '${status}'); see ${LOG_DIR}/tracker.log"
echo "    tracker is up and refuses unauthenticated requests"

step "Claude Code settings"
render "${here}/managed-settings.json.tmpl" "${SETTINGS_OUT}" \
  "ENDPOINT=http://${ADDR}" "HEADERS_HELPER=${HELPER}"
plutil -convert xml1 -o /dev/null "${SETTINGS_OUT}" || die "invalid JSON ${SETTINGS_OUT}"

mkdir -p "$(dirname "${USER_SETTINGS}")"
[[ -s "${USER_SETTINGS}" ]] || echo '{}' > "${USER_SETTINGS}"
jq -e 'type == "object"' "${USER_SETTINGS}" >/dev/null || die "${USER_SETTINGS} is not a JSON object; fix it first"
merged="$(jq --slurpfile m "${SETTINGS_OUT}" \
  '.env = ((.env // {}) + $m[0].env) | .otelHeadersHelper = $m[0].otelHeadersHelper' "${USER_SETTINGS}")"
if [[ "${merged}" == "$(jq . "${USER_SETTINGS}")" ]]; then
  echo "    ${USER_SETTINGS} already set"
else
  cp -p "${USER_SETTINGS}" "${USER_SETTINGS}.bak-claudetrack"
  tmp_settings="$(mktemp "${USER_SETTINGS}.XXXXXX")"
  printf '%s\n' "${merged}" > "${tmp_settings}"
  chmod 600 "${tmp_settings}"
  mv -f "${tmp_settings}" "${USER_SETTINGS}"
  echo "    updated ${USER_SETTINGS} (backup: ${USER_SETTINGS}.bak-claudetrack)"
fi

echo
echo "Done. Restart any open Claude Code sessions; new ones report automatically."
