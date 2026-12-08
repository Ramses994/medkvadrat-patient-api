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

smoke_err_class_from_body() {
  local body_file="${1-}"
  local raw=""
  if [[ -n "$body_file" && -f "$body_file" ]]; then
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
