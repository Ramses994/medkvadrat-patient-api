#!/usr/bin/env bash
# Shared helpers for scripts/dev-smoke.sh. Sourced by the smoke script and its self-test.
# Output must stay free of URLs, phones, codes, bodies, and curl host text.

# Explicit API error_details.code allowlist for patient-cabinet smoke.
SMOKE_ALLOWED_ERR_CODES='
VALIDATION
INTERNAL
RATE_LIMITED
PILOT_ONLY
EMAIL_MISSING
EMAIL_UNAVAILABLE
MAX_NOT_LINKED
MAX_UNAVAILABLE
OTP_INVALID
OTP_EXPIRED
OTP_ATTEMPTS_EXCEEDED
UNAUTHORIZED
FORBIDDEN
NOT_FOUND
'

smoke_usage() {
  # No script path, URL, or phone in usage text.
  echo "Usage: provide BASE_URL and PHONE as two arguments." >&2
  echo "OTP: set OTP_CODE, or OTP_PROMPT=1 to read the code after the request," >&2
  echo "or SMOKE_REQUEST_ID with OTP_CODE to continue verify without a new request." >&2
  return 2
}

smoke_normalize_err_class() {
  local raw="${1-}"
  raw=$(printf '%s' "$raw" | tr -d '\r\n' | tr -d '[:space:]')
  if [[ -z "$raw" ]]; then
    printf '%s\n' "UNKNOWN"
    return 0
  fi
  local code
  while IFS= read -r code; do
    [[ -z "$code" ]] && continue
    if [[ "$raw" == "$code" ]]; then
      printf '%s\n' "$raw"
      return 0
    fi
  done <<< "$SMOKE_ALLOWED_ERR_CODES"
  printf '%s\n' "UNKNOWN"
}

# Exactly one JSON value in the body (rejects concatenated objects and truncated JSON).
smoke_json_valid() {
  local body_file="${1-}"
  [[ -n "$body_file" && -f "$body_file" ]] || return 1
  # Read via stdin so native jq on Windows still sees Git Bash /tmp files.
  # -s slurps every top-level value; require length == 1.
  jq -es 'select(length == 1) | .[0]' <"$body_file" >/dev/null 2>&1
}

smoke_err_class_from_body() {
  local body_file="${1-}"
  local raw=""
  if smoke_json_valid "$body_file"; then
    raw=$(jq -esr '.[0].error_details.code // empty' <"$body_file" 2>/dev/null || true)
  fi
  smoke_normalize_err_class "$raw"
}

# Map curl transport failure to a fixed class. Never prints curl stderr (may contain hosts).
smoke_transport_class() {
  printf '%s\n' "TRANSPORT"
}

# Map response parse / jq failure to a fixed class.
smoke_parse_class() {
  printf '%s\n' "PARSE"
}

# Classify an HTTP response for smoke accounting.
# Prints: "<http_code> <CLASS>" where CLASS is OK, TRANSPORT, PARSE, allowlisted code, or UNKNOWN.
# Exit 0 only when CLASS is OK (2xx and exactly one JSON value).
# Invalid / multi-value JSON is always PARSE (never UNKNOWN), including for HTTP 200 and 503.
smoke_classify_response() {
  local http_code="${1-}"
  local body_file="${2-}"
  local curl_rc="${3-0}"
  http_code=$(printf '%s' "$http_code" | tr -d '\n\r')
  if (( curl_rc != 0 )) || [[ -z "$http_code" || "$http_code" == "000" ]]; then
    printf '%s %s\n' "0" "$(smoke_transport_class)"
    return 1
  fi
  if ! smoke_json_valid "$body_file"; then
    printf '%s %s\n' "$http_code" "$(smoke_parse_class)"
    return 1
  fi
  if [[ "$http_code" =~ ^2 ]]; then
    printf '%s OK\n' "$http_code"
    return 0
  fi
  printf '%s %s\n' "$http_code" "$(smoke_err_class_from_body "$body_file")"
  return 1
}

# OTP request_id: type+format checked inside jq before Bash strips a trailing newline from $(...).
# Rejects a trailing \n inside the JSON string: jq $ can match before that newline, then $(...)
# would strip it — use length == 32 and \A...\z (absolute bounds), not ^.$.
# Prints nothing on failure (PARSE path for the caller).
smoke_extract_otp_request_id() {
  local body_file="${1-}"
  [[ -n "$body_file" && -f "$body_file" ]] || return 1
  local rid=""
  # -e fails on empty; string type + length + absolute hex bounds live entirely in jq.
  rid=$(jq -esr '
    if length != 1 then empty
    else
      (.[0].data.request_id) as $id
      | if ($id | type) == "string"
          and ($id | length) == 32
          and ($id | test("\\A[0-9a-f]{32}\\z"))
        then $id
        else empty
        end
    end
  ' <"$body_file" 2>/dev/null) || true
  [[ -n "$rid" ]] || return 1
  printf '%s\n' "$rid"
  return 0
}

smoke_valid_otp_request_id() {
  local rid="${1-}"
  [[ "$rid" =~ ^[0-9a-f]{32}$ ]]
}

# Restore saved TTY settings once. Idempotent after SMOKE_STTY_DONE=1: never fall
# through to unconditional `stty echo` (that would turn echo on when the original
# terminal had echo off). Echo is re-applied from SMOKE_STTY_HAD_ECHO because
# stty -g alone is not reliable on every pty.
#
# During the TERM handler stty often no-ops on a pty; do not mark DONE there so
# the EXIT trap can perform the same restore once outside signal context.
smoke_tty_restore() {
  if [[ "${SMOKE_STTY_DONE:-}" == "1" ]]; then
    return 0
  fi
  local had_saved=0
  if [[ -n "${SMOKE_STTY_SAVED-}" ]]; then
    had_saved=1
    stty "$SMOKE_STTY_SAVED" 2>/dev/null || true
  fi
  case "${SMOKE_STTY_HAD_ECHO-}" in
    1) stty echo 2>/dev/null || true ;;
    0) stty -echo 2>/dev/null || true ;;
    *)
      if (( had_saved == 0 )); then
        stty echo 2>/dev/null || true
      fi
      ;;
  esac
  if [[ "${SMOKE_STTY_IN_TERM:-}" == "1" ]]; then
    return 0
  fi
  unset SMOKE_STTY_SAVED
  unset SMOKE_STTY_HAD_ECHO
  SMOKE_STTY_DONE=1
}

smoke_tty_on_term() {
  SMOKE_STTY_IN_TERM=1
  smoke_tty_restore
  unset SMOKE_STTY_IN_TERM
  exit 143
}

# Read a one-time code. On a TTY: disable echo before the prompt and restore on EXIT/RETURN/TERM.
# Prints the code on stdout for the caller; never logs it.
smoke_read_otp_code() {
  if [[ -n "${OTP_CODE-}" ]]; then
    printf '%s\n' "$OTP_CODE"
    return 0
  fi
  if [[ "${OTP_PROMPT:-}" == "1" ]] || [[ -t 0 ]]; then
    local code=""
    if [[ -t 0 ]]; then
      unset SMOKE_STTY_DONE
      unset SMOKE_STTY_HAD_ECHO
      # Snapshot only — no TTY mutation yet.
      SMOKE_STTY_SAVED=$(stty -g 2>/dev/null || true)
      # Install restore handlers before any stty change (including the -echo below).
      trap smoke_tty_restore EXIT RETURN
      trap smoke_tty_on_term TERM
      # Infer original echo without ever turning echo on: compare -g before/after -echo.
      # Same snapshot ⇒ echo was already off; different ⇒ echo was on and is now off.
      stty -echo 2>/dev/null || true
      if [[ -n "${SMOKE_STTY_SAVED}" ]]; then
        _smoke_echo_probe=$(stty -g 2>/dev/null || true)
        if [[ "$SMOKE_STTY_SAVED" == "${_smoke_echo_probe}" ]]; then
          SMOKE_STTY_HAD_ECHO=0
        else
          SMOKE_STTY_HAD_ECHO=1
        fi
        unset _smoke_echo_probe
      fi
      echo "Enter one-time code:" >&2
      # Optional test-only pause between prompt and read (boundary SIGTERM coverage).
      # Use a builtin loop instead of external sleep so TERM traps are not deferred.
      if [[ -n "${SMOKE_OTP_BOUNDARY_SLEEP-}" ]]; then
        _smoke_boundary_end=$((SECONDS + ${SMOKE_OTP_BOUNDARY_SLEEP%.*}))
        while (( SECONDS < _smoke_boundary_end )); do
          IFS= read -rs -t 0.1 _smoke_boundary_ Ign || true
        done
        unset _smoke_boundary_end _smoke_boundary_Ign
      fi
      # Slice timed reads so SIGTERM runs the trap between iterations without
      # waiting for Enter or for a long single read -t window to expire.
      _smoke_read_limit="${SMOKE_OTP_READ_TIMEOUT:-300}"
      _smoke_read_waited=0
      code=""
      while (( _smoke_read_waited < _smoke_read_limit )); do
        if IFS= read -rs -t 1 code; then
          break
        fi
        _smoke_read_waited=$((_smoke_read_waited + 1))
      done
      unset _smoke_read_limit _smoke_read_waited
      smoke_tty_restore
      trap - EXIT RETURN TERM
      echo >&2
    else
      echo "Enter one-time code:" >&2
      _smoke_read_limit="${SMOKE_OTP_READ_TIMEOUT:-300}"
      _smoke_read_waited=0
      code=""
      while (( _smoke_read_waited < _smoke_read_limit )); do
        if IFS= read -r -t 1 code; then
          break
        fi
        _smoke_read_waited=$((_smoke_read_waited + 1))
      done
      unset _smoke_read_limit _smoke_read_waited
    fi
    printf '%s\n' "$code"
    return 0
  fi
  echo "Set OTP_CODE, or OTP_PROMPT=1 to read the code after the request" >&2
  return 1
}
