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

smoke_json_valid() {
  local body_file="${1-}"
  [[ -n "$body_file" && -f "$body_file" ]] || return 1
  # Read via stdin so native jq on Windows still sees Git Bash /tmp files.
  jq -e . <"$body_file" >/dev/null 2>&1
}

smoke_err_class_from_body() {
  local body_file="${1-}"
  local raw=""
  if smoke_json_valid "$body_file"; then
    raw=$(jq -r '.error_details.code // empty' <"$body_file" 2>/dev/null || true)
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
# Exit 0 only when CLASS is OK (2xx and valid JSON).
# Invalid JSON is always PARSE (never UNKNOWN), including for HTTP 200 and 503.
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

# OTP request_id from JSON body: exactly 32 lowercase hex chars. Prints nothing on failure.
smoke_extract_otp_request_id() {
  local body_file="${1-}"
  smoke_json_valid "$body_file" || return 1
  local rid
  rid=$(jq -r 'if ((.data.request_id|type)=="string") then .data.request_id else empty end' <"$body_file" 2>/dev/null || true)
  smoke_valid_otp_request_id "$rid" || return 1
  printf '%s\n' "$rid"
  return 0
}

smoke_valid_otp_request_id() {
  local rid="${1-}"
  [[ "$rid" =~ ^[0-9a-f]{32}$ ]]
}

# Read a one-time code. On a TTY uses read -rs so the code is not echoed.
# Prints the code on stdout for the caller; never logs it.
smoke_read_otp_code() {
  if [[ -n "${OTP_CODE-}" ]]; then
    printf '%s\n' "$OTP_CODE"
    return 0
  fi
  if [[ "${OTP_PROMPT:-}" == "1" ]] || [[ -t 0 ]]; then
    echo "Enter one-time code:" >&2
    local code=""
    if [[ -t 0 ]]; then
      # Disable local echo explicitly; read -rs alone is not enough on every pty.
      stty -echo 2>/dev/null || true
      IFS= read -rs code || true
      stty echo 2>/dev/null || true
      # Restore the cursor line after silent input.
      echo >&2
    else
      IFS= read -r code || true
    fi
    printf '%s\n' "$code"
    return 0
  fi
  echo "Set OTP_CODE, or OTP_PROMPT=1 to read the code after the request" >&2
  return 1
}
