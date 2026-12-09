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

# Validate an unsigned integer before any arithmetic. On failure prints fixed
# class CONFIG to stderr (never the raw value) and returns 1.
# Successful values are normalized to decimal (08 -> 8) so callers never do
# octal arithmetic or trigger bash diagnostics on leading zeros.
smoke_validate_uint() {
  local raw="${1-}"
  local min="${2-0}"
  local max="${3-3600}"
  local norm=0
  if [[ ! "$raw" =~ ^[0-9]+$ ]]; then
    printf '%s\n' "CONFIG" >&2
    return 1
  fi
  # Cap digit length before $((...)) to avoid overflow / bash stderr.
  if (( ${#raw} > 10 )); then
    printf '%s\n' "CONFIG" >&2
    return 1
  fi
  # 10# forces decimal even for leading zeros (08, 010, ...).
  norm=$((10#$raw))
  if (( norm < min || norm > max )); then
    printf '%s\n' "CONFIG" >&2
    return 1
  fi
  printf '%s\n' "$norm"
  return 0
}

# Fractional wall clock for OTP read deadlines. Prefer EPOCHREALTIME (bash 5+);
# otherwise date/python3/perl. Never fall back to integer SECONDS (whole-second
# skew). On failure prints only CONFIG (no paths/raw values) and returns 1.
# SMOKE_FORCE_NO_EPOCHREALTIME=1 skips EPOCHREALTIME for self-tests.
smoke_now() {
  local ts=""
  if [[ -z "${SMOKE_FORCE_NO_EPOCHREALTIME-}" && -n "${EPOCHREALTIME-}" ]]; then
    printf '%s\n' "$EPOCHREALTIME"
    return 0
  fi
  # GNU date; reject literal %N (non-GNU date).
  ts="$(date +%s.%N 2>/dev/null || true)"
  if [[ "$ts" =~ ^[0-9]+\.[0-9]+$ ]]; then
    printf '%s\n' "$ts"
    return 0
  fi
  if command -v python3 >/dev/null 2>&1; then
    ts="$(python3 -c 'import time; print("%.6f" % time.time())' 2>/dev/null || true)"
    if [[ "$ts" =~ ^[0-9]+\.[0-9]+$ ]]; then
      printf '%s\n' "$ts"
      return 0
    fi
  fi
  if command -v perl >/dev/null 2>&1; then
    ts="$(perl -MTime::HiRes=time -e 'printf "%.6f\n", time' 2>/dev/null || true)"
    if [[ "$ts" =~ ^[0-9]+\.[0-9]+$ ]]; then
      printf '%s\n' "$ts"
      return 0
    fi
  fi
  printf '%s\n' "CONFIG" >&2
  return 1
}

smoke_time_add() {
  awk -v a="${1-0}" -v b="${2-0}" 'BEGIN { printf "%.6f\n", a + b }'
}

smoke_time_sub() {
  awk -v a="${1-0}" -v b="${2-0}" 'BEGIN { r = a - b; if (r < 0) r = 0; printf "%.6f\n", r }'
}

# Exit 0 if $1 > $2.
smoke_time_gt() {
  awk -v a="${1-0}" -v b="${2-0}" 'BEGIN { exit !(a > b) }'
}

# Exit 0 if $1 <= $2.
smoke_time_le() {
  awk -v a="${1-0}" -v b="${2-0}" 'BEGIN { exit !(a <= b) }'
}

# Read one completed line with timed slices, accumulating fragments into the named
# variable (same shell — required so TERM traps still fire during read).
# Fractional wall-clock deadline from the start of reading; each read -t is capped
# by the remaining budget. Newline after the deadline is rejected.
# EOF without \n clears the out-var and returns 1.
# silent=1 uses read -rs (TTY OTP). Requires numeric limit already validated.
smoke_read_line_accum() {
  local -n _smoke_out="${1-}"
  local silent="${2-0}"
  local limit="${3-300}"
  local chunk="" rc=0 completed=0
  local now="" deadline="" remaining="" slice_t=""
  local read_base=( -r -n 1 )
  _smoke_out=""
  if [[ "$silent" == "1" ]]; then
    read_base=( -rs -n 1 )
  fi
  now="$(smoke_now)" || { _smoke_out=""; return 1; }
  deadline="$(smoke_time_add "$now" "$limit")"
  while true; do
    now="$(smoke_now)" || { _smoke_out=""; return 1; }
    if smoke_time_gt "$now" "$deadline"; then
      break
    fi
    remaining="$(smoke_time_sub "$deadline" "$now")"
    # Too little budget left for a useful timed read.
    if ! smoke_time_gt "$remaining" "0.001"; then
      break
    fi
    # Cap each slice at 1s, but never exceed the remaining deadline budget.
    if smoke_time_gt "$remaining" "1"; then
      slice_t="1"
    else
      slice_t="$remaining"
    fi
    chunk=""
    set +e
    IFS= read -t "$slice_t" "${read_base[@]}" chunk
    rc=$?
    set -e
    if (( rc == 0 )); then
      # bash read -n treats newline as a delimiter and yields an empty chunk.
      if [[ -z "$chunk" || "$chunk" == $'\n' || "$chunk" == $'\r' ]]; then
        now="$(smoke_now)" || { _smoke_out=""; return 1; }
        # Accept the line only if the newline arrived at/before the deadline.
        if smoke_time_le "$now" "$deadline"; then
          completed=1
        fi
        break
      fi
      _smoke_out+="$chunk"
      continue
    fi
    if (( rc == 1 )); then
      # EOF without newline: never hand a partial fragment to verify.
      break
    fi
    # Timeout / interrupted slice: keep any rare partial char, then continue.
    if [[ -n "$chunk" ]]; then
      if [[ "$chunk" == $'\n' || "$chunk" == $'\r' ]]; then
        now="$(smoke_now)" || { _smoke_out=""; return 1; }
        if smoke_time_le "$now" "$deadline"; then
          completed=1
        fi
        break
      fi
      _smoke_out+="$chunk"
    fi
  done
  if (( completed != 1 )); then
    _smoke_out=""
    return 1
  fi
  return 0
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
# Prints the code on stdout only after a completed line; never logs it.
smoke_read_otp_code() {
  if [[ -n "${OTP_CODE-}" ]]; then
    printf '%s\n' "$OTP_CODE"
    return 0
  fi
  if [[ "${OTP_PROMPT:-}" == "1" ]] || [[ -t 0 ]]; then
    local code="" read_limit="" boundary_secs=""
    read_limit="$(smoke_validate_uint "${SMOKE_OTP_READ_TIMEOUT:-300}" 1 3600)" || return 1
    if [[ -n "${SMOKE_OTP_BOUNDARY_SLEEP-}" ]]; then
      boundary_secs="$(smoke_validate_uint "${SMOKE_OTP_BOUNDARY_SLEEP}" 0 60)" || return 1
    fi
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
      # Builtin sliced reads — external sleep would defer TERM until it finishes.
      if [[ -n "$boundary_secs" ]]; then
        _smoke_boundary_end=$((SECONDS + boundary_secs))
        while (( SECONDS < _smoke_boundary_end )); do
          IFS= read -rs -t 0.1 _smoke_boundary_ign || true
        done
        unset _smoke_boundary_end _smoke_boundary_ign
      fi
      # Char-at-a-time so fragments across 1s slices accumulate until newline.
      stty -icanon min 1 time 0 2>/dev/null || true
      set +e
      smoke_read_line_accum code 1 "$read_limit"
      _smoke_line_rc=$?
      set -e
      smoke_tty_restore
      trap - EXIT RETURN TERM
      echo >&2
      if (( _smoke_line_rc != 0 )); then
        unset _smoke_line_rc
        return 1
      fi
      unset _smoke_line_rc
    else
      echo "Enter one-time code:" >&2
      set +e
      smoke_read_line_accum code 0 "$read_limit"
      _smoke_line_rc=$?
      set -e
      if (( _smoke_line_rc != 0 )); then
        unset _smoke_line_rc
        return 1
      fi
      unset _smoke_line_rc
    fi
    printf '%s\n' "$code"
    return 0
  fi
  echo "Set OTP_CODE, or OTP_PROMPT=1 to read the code after the request" >&2
  return 1
}
