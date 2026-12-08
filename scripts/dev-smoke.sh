#!/usr/bin/env bash
# Dev-only smoke: OTP → /api/me + catalog reads. Does not book or cancel.
# Requires: curl, jq. Tested on Linux and Git Bash (GNU or BSD date for slot window).
#
# One-time codes are never returned in the HTTP body (no data.dev_code).
#
# OTP supply modes:
#   1) OTP_CODE=<code> — use a known code (pilot AUTH_PILOT_CODE, or code from a mail catcher).
#   2) OTP_PROMPT=1 — create the OTP request, then read the code from stdin (mail catcher).
#   3) SMOKE_REQUEST_ID=<id> OTP_CODE=<code> — continue verify/select without a new OTP request.
#      After a fresh request the script prints request_id=... so you can export SMOKE_REQUEST_ID
#      for a later continue run. Never paste codes into logs or commit them.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=dev-smoke-lib.sh
source "${ROOT}/dev-smoke-lib.sh"

if [[ -z "${1-}" || -z "${2-}" ]]; then
  smoke_usage
  exit 1
fi
BASE_URL="${1%/}"
PHONE="$2"

if ! command -v curl >/dev/null || ! command -v jq >/dev/null; then
  echo "This script needs curl and jq in PATH" >&2
  exit 1
fi

TMP="$(mktemp -d "${TMPDIR:-/tmp}/mekv-smoke.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
BODY="${TMP}/body"
CURL_ERR="${TMP}/curl.err"

if date -u -d "today" +%F >/dev/null 2>&1; then
  DF=$(date -u -d "today" +%F)
  DT1=$(date -u -d "today + 1 day" +%F)
else
  DF=$(date -u +%F)
  DT1=$(date -u -v+1d +%F 2>/dev/null || date -u +%F)
fi

ok=0
fail=0
failed=()
step=0
LAST_CODE=
LAST_ERR_CLASS=

fail_step() {
  local name="$1"
  echo "step failed: ${name} status=${LAST_CODE:-0} class=${LAST_ERR_CLASS:-UNKNOWN}" >&2
  exit 1
}

do_curl() {
  local name="$1"
  local method="$2"
  local url="$3"
  shift 3
  step=$((step + 1))
  : >"$CURL_ERR"
  local curl_rc=0
  LAST_CODE=$(
    curl -sS -o "$BODY" -w '%{http_code}' -X "$method" \
      "$@" \
      "$url" 2>"$CURL_ERR"
  ) || curl_rc=$?
  LAST_CODE=$(printf '%s' "${LAST_CODE:-}" | tr -d '\n\r')
  # Drop any curl diagnostic text that may include hostnames; keep only fixed classes.
  if (( curl_rc != 0 )) || [[ -z "$LAST_CODE" || "$LAST_CODE" == "000" ]]; then
    LAST_CODE=0
    LAST_ERR_CLASS="$(smoke_transport_class)"
  else
    LAST_ERR_CLASS="$(smoke_err_class_from_body "$BODY")"
  fi
  : >"$CURL_ERR"

  echo "----- step ${step}: ${name} -----"
  echo "  status: ${LAST_CODE}"
  if [[ ! "$LAST_CODE" =~ ^2 ]]; then
    echo "  error_class: ${LAST_ERR_CLASS}"
  fi
  echo
  if [[ "$LAST_CODE" =~ ^2 ]]; then
    ok=$((ok + 1))
  else
    fail=$((fail + 1))
    failed+=("${name} (${LAST_CODE}/${LAST_ERR_CLASS})")
  fi
}

read_otp_code() {
  if [[ -n "${OTP_CODE-}" ]]; then
    printf '%s\n' "$OTP_CODE"
    return 0
  fi
  if [[ "${OTP_PROMPT:-}" == "1" ]] || [[ -t 0 ]]; then
    echo "Enter one-time code:" >&2
    local code=""
    IFS= read -r code || true
    printf '%s\n' "$code"
    return 0
  fi
  echo "Set OTP_CODE, or OTP_PROMPT=1 to read the code after the request" >&2
  return 1
}

# --- auth ---
RID="${SMOKE_REQUEST_ID-}"
if [[ -z "$RID" ]]; then
  do_curl "auth otp request" "POST" "${BASE_URL}/api/auth/otp/request" \
    -H "Content-Type: application/json" \
    -d "$(jq -n --arg p "$PHONE" '{phone: $p}')"
  [[ "$LAST_CODE" =~ ^2 ]] || fail_step "auth otp request"
  RID=$(jq -r '.data.request_id // empty' <"$BODY" 2>/dev/null || true)
  if [[ -z "$RID" || "$RID" == "null" ]]; then
    LAST_ERR_CLASS="$(smoke_parse_class)"
    fail_step "auth otp request"
  fi
  # Safe opaque id only; use as SMOKE_REQUEST_ID to continue later without a new request.
  echo "request_id=${RID}"
else
  echo "continue request_id"
fi

CODE="$(read_otp_code)" || exit 1
if [[ -z "$CODE" ]]; then
  LAST_CODE=0
  LAST_ERR_CLASS="$(smoke_parse_class)"
  fail_step "otp code"
fi

do_curl "auth otp verify" "POST" "${BASE_URL}/api/auth/otp/verify" \
  -H "Content-Type: application/json" \
  -d "$(jq -n --arg r "$RID" --arg c "$CODE" '{request_id: $r, code: $c}')"
[[ "$LAST_CODE" =~ ^2 ]] || fail_step "auth otp verify"
ACCESS=$(jq -r '.data.access // empty' <"$BODY" 2>/dev/null || true)

if [[ -z "$ACCESS" || "$ACCESS" == "null" ]]; then
  CAND=$(jq -r '((.data.patient_candidates) // [])[0].patient_id // empty' <"$BODY" 2>/dev/null || true)
  if [[ -z "$CAND" || "$CAND" == "null" ]]; then
    LAST_ERR_CLASS="$(smoke_parse_class)"
    fail_step "auth otp verify"
  fi
  do_curl "auth otp select-patient" "POST" "${BASE_URL}/api/auth/otp/select-patient" \
    -H "Content-Type: application/json" \
    -d "$(jq -n --arg r "$RID" --argjson p "$CAND" '{request_id: $r, patient_id: $p}')"
  [[ "$LAST_CODE" =~ ^2 ]] || fail_step "auth otp select-patient"
  ACCESS=$(jq -r '.data.access // empty' <"$BODY" 2>/dev/null || true)
fi

if [[ -z "$ACCESS" || "$ACCESS" == "null" ]]; then
  LAST_ERR_CLASS="$(smoke_parse_class)"
  fail_step "auth otp verify"
fi
AUTH=(-H "Authorization: Bearer ${ACCESS}")

do_curl "me profile" "GET" "${BASE_URL}/api/me/profile" "${AUTH[@]}"
[[ "$LAST_CODE" =~ ^2 ]] || fail_step "me profile"

do_curl "me appointments upcoming" "GET" "${BASE_URL}/api/me/appointments?status=upcoming" "${AUTH[@]}"
[[ "$LAST_CODE" =~ ^2 ]] || fail_step "me appointments upcoming"

do_curl "catalog doctors" "GET" "${BASE_URL}/api/catalog/doctors" "${AUTH[@]}"
[[ "$LAST_CODE" =~ ^2 ]] || fail_step "catalog doctors"
DOCTOR_IDS=$(jq -r '.data[]? | select((.full_name // "") | test("test|expert|docexpert"; "i") | not) | .doctor_id // empty' <"$BODY" 2>/dev/null | awk 'NF' || true)
if [[ -z "${DOCTOR_IDS}" ]]; then
  LAST_ERR_CLASS="$(smoke_parse_class)"
  fail_step "catalog doctors"
fi

do_curl "booking options" "GET" "${BASE_URL}/api/catalog/booking-options" "${AUTH[@]}"
[[ "$LAST_CODE" =~ ^2 ]] || fail_step "booking options"
SUBJ=$(jq -r '.data[0].pl_subj_id // empty' <"$BODY" 2>/dev/null || true)
EXAM=$(jq -r '.data[0].pl_exam_id // empty' <"$BODY" 2>/dev/null || true)
if [[ -n "$SUBJ" && "$SUBJ" != "null" && -n "$EXAM" && "$EXAM" != "null" ]]; then
  do_curl "catalog slots" "GET" \
    "${BASE_URL}/api/catalog/slots?pl_subj_id=${SUBJ}&pl_exam_id=${EXAM}&date_from=${DF}&date_to=${DT1}" \
    "${AUTH[@]}"
  [[ "$LAST_CODE" =~ ^2 ]] || fail_step "catalog slots"
else
  echo "step skipped: booking options empty"
fi

echo "========== SUMMARY =========="
if (( fail == 0 )); then
  echo "OK: ${ok} / FAIL: ${fail}"
else
  echo "OK: ${ok} / FAIL: ${fail}"
  echo "Failed:"
  for f in "${failed[@]}"; do
    echo "  - $f"
  done
  exit 1
fi
