#!/usr/bin/env bash
# Negative self-test for scripts/dev-smoke-lib.sh (no network, no PII in output).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=dev-smoke-lib.sh
source "${ROOT}/dev-smoke-lib.sh"

fail() {
  echo "selftest fail: $*" >&2
  exit 1
}

# 1) Unknown / arbitrary API error code → UNKNOWN (valid JSON only)
got=$(smoke_normalize_err_class 'LEAKY_CODE_WITH_HOST')
[[ "$got" == "UNKNOWN" ]] || fail "unknown api code got=$got"
got=$(smoke_normalize_err_class 'EMAIL_UNAVAILABLE')
[[ "$got" == "EMAIL_UNAVAILABLE" ]] || fail "allowlisted code got=$got"

tmp=$(mktemp)
printf '%s' '{"success":false,"error_details":{"code":"not-a-real-code","message":"x"}}' >"$tmp"
got=$(smoke_err_class_from_body "$tmp")
rm -f "$tmp"
[[ "$got" == "UNKNOWN" ]] || fail "body unknown code got=$got"

# 2) Transport / parse fixed classes (no host text)
got=$(smoke_transport_class)
[[ "$got" == "TRANSPORT" ]] || fail "transport got=$got"
got=$(smoke_parse_class)
[[ "$got" == "PARSE" ]] || fail "parse got=$got"

curl_noise=$'curl: (7) Failed to connect to 192.168.2.104 port 8082 after 0 ms: Could not connect to server\n'
[[ "$(smoke_transport_class)" != *192.168* ]] || fail "transport leaked host"
# Drain stdin on the right so printf cannot hit SIGPIPE (141) under pipefail.
out=$(printf '%s' "$curl_noise" | { cat >/dev/null; smoke_transport_class; })
[[ "$out" == "TRANSPORT" ]] || fail "transport with noise got=$out"
[[ "$out" != *192.168* ]] || fail "transport noise leaked"

# 3) usage without args: no script path, URL, or phone
set +e
usage_out="$(smoke_usage 2>&1)"
usage_rc=$?
set -e
[[ "$usage_rc" -eq 2 ]] || fail "usage rc=$usage_rc"
[[ "$usage_out" != *\$0* && "$usage_out" != *dev-smoke.sh* ]] || fail "usage leaked script path"
[[ "$usage_out" != *://* && "$usage_out" != *127.0.0.1* && "$usage_out" != *localhost* ]] || fail "usage leaked url-like text"
[[ "$usage_out" != *7999* ]] || fail "usage leaked phone-like text"
[[ "$usage_out" == *"two arguments"* ]] || fail "usage missing guidance"

# 4) JSON validity before success / error class (via smoke_classify_response)
tmp=$(mktemp)
printf '%s' 'not-json' >"$tmp"
set +e
classified="$(smoke_classify_response 200 "$tmp" 0)"
crc=$?
set -e
[[ "$crc" -ne 0 ]] || fail "invalid json 200 must fail"
[[ "$classified" == "200 PARSE" ]] || fail "invalid json 200 got=$classified"

printf '%s' 'not-json' >"$tmp"
set +e
classified="$(smoke_classify_response 503 "$tmp" 0)"
crc=$?
set -e
[[ "$crc" -ne 0 ]] || fail "invalid json 503 must fail"
[[ "$classified" == "503 PARSE" ]] || fail "invalid json 503 got=$classified"

printf '%s' '{"success":false,"error_details":{"code":"EMAIL_UNAVAILABLE","message":"x"}}' >"$tmp"
set +e
classified="$(smoke_classify_response 503 "$tmp" 0)"
crc=$?
set -e
[[ "$crc" -ne 0 ]] || fail "503 allowlisted must fail step"
[[ "$classified" == "503 EMAIL_UNAVAILABLE" ]] || fail "503 allowlisted got=$classified"

printf '%s' '{"success":false,"error_details":{"code":"WEIRD","message":"x"}}' >"$tmp"
set +e
classified="$(smoke_classify_response 503 "$tmp" 0)"
crc=$?
set -e
[[ "$classified" == "503 UNKNOWN" ]] || fail "valid json unknown class got=$classified"

printf '%s' '{"success":true,"data":{}}' >"$tmp"
set +e
classified="$(smoke_classify_response 200 "$tmp" 0)"
crc=$?
set -e
[[ "$crc" -eq 0 && "$classified" == "200 OK" ]] || fail "valid 200 got=$classified rc=$crc"

# Two concatenated JSON documents must be PARSE (profile 200 and error 503).
printf '%s' '{"success":true,"data":{"patient_id":1}}{"success":true,"data":{"extra":true}}' >"$tmp"
set +e
classified="$(smoke_classify_response 200 "$tmp" 0)"
crc=$?
set -e
[[ "$crc" -ne 0 && "$classified" == "200 PARSE" ]] || fail "multi json 200 got=$classified"

printf '%s' '{"success":false,"error_details":{"code":"EMAIL_UNAVAILABLE","message":"x"}}{"success":false,"error_details":{"code":"INTERNAL","message":"y"}}' >"$tmp"
set +e
classified="$(smoke_classify_response 503 "$tmp" 0)"
crc=$?
set -e
[[ "$crc" -ne 0 && "$classified" == "503 PARSE" ]] || fail "multi json 503 got=$classified"
rm -f "$tmp"

# 5) OTP request_id must be 32 lowercase hex; never print invalid values
tmp=$(mktemp)
printf '%s' '{"success":true,"data":{"request_id":"not-a-valid-id"}}' >"$tmp"
set +e
rid="$(smoke_extract_otp_request_id "$tmp")"
rrc=$?
set -e
[[ "$rrc" -ne 0 && -z "$rid" ]] || fail "invalid request_id must not extract: rid=$rid"

printf '%s' '{"success":true,"data":{"request_id":"ABCDEF0123456789abcdef0123456789"}}' >"$tmp"
set +e
rid="$(smoke_extract_otp_request_id "$tmp")"
rrc=$?
set -e
[[ "$rrc" -ne 0 && -z "$rid" ]] || fail "uppercase hex must be rejected"

printf '%s' '{"success":true,"data":{"request_id":"abcdef0123456789abcdef0123456789"}}' >"$tmp"
rid="$(smoke_extract_otp_request_id "$tmp")"
[[ "$rid" == "abcdef0123456789abcdef0123456789" ]] || fail "valid request_id got=$rid"

printf '%s' '{"success":true,"data":{"request_id":123}}' >"$tmp"
set +e
rid="$(smoke_extract_otp_request_id "$tmp")"
rrc=$?
set -e
[[ "$rrc" -ne 0 && -z "$rid" ]] || fail "numeric request_id must be PARSE path"

# Format check lives in jq (reject even if Bash $(...) would strip a trailing newline).
printf '%s' '{"success":true,"data":{"request_id":"abcdef0123456789abcdef01234567890"}}' >"$tmp"
set +e
rid="$(smoke_extract_otp_request_id "$tmp")"
rrc=$?
set -e
[[ "$rrc" -ne 0 && -z "$rid" ]] || fail "33-char hex must be rejected in jq"

printf '%s' '{"success":true,"data":{"request_id":"abcdef0123456789abcdef0123456789"}}{"success":true,"data":{"request_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}' >"$tmp"
set +e
rid="$(smoke_extract_otp_request_id "$tmp")"
rrc=$?
set -e
[[ "$rrc" -ne 0 && -z "$rid" ]] || fail "multi-doc request_id must be PARSE"

# JSON string with a trailing \n: jq $ can match before it; must still be PARSE (no print).
printf '%s' '{"success":true,"data":{"request_id":"abcdef0123456789abcdef0123456789\n"}}' >"$tmp"
set +e
rid="$(smoke_extract_otp_request_id "$tmp")"
rrc=$?
set -e
[[ "$rrc" -ne 0 && -z "$rid" ]] || fail "request_id with trailing newline must be PARSE"
rm -f "$tmp"

smoke_valid_otp_request_id "abcdef0123456789abcdef0123456789" || fail "valid id rejected"
smoke_valid_otp_request_id "nope" && fail "invalid id accepted"

# 5b) Numeric settings must be validated before arithmetic (fixed CONFIG, no raw value).
got=$(smoke_validate_uint 30 1 3600) || fail "valid uint rejected"
[[ "$got" == "30" ]] || fail "valid uint got=$got"
got=$(smoke_validate_uint 08 1 3600) || fail "leading-zero uint rejected"
[[ "$got" == "8" ]] || fail "leading-zero uint not normalized got=$got"
set +e
err=$(mktemp)
out=$(smoke_validate_uint 'not-a-number' 1 3600 2>"$err")
vrc=$?
set -e
err_txt=$(cat "$err" 2>/dev/null || true)
rm -f "$err"
[[ "$vrc" -ne 0 && -z "$out" ]] || fail "non-numeric uint must fail silently on stdout"
[[ "$err_txt" == "CONFIG" ]] || fail "non-numeric uint class got=$err_txt"
[[ "$err_txt" != *not-a-number* ]] || fail "non-numeric uint leaked raw value"

set +e
err=$(mktemp)
out=$(smoke_validate_uint 99999999999 1 3600 2>"$err")
vrc=$?
set -e
err_txt=$(cat "$err" 2>/dev/null || true)
rm -f "$err"
[[ "$vrc" -ne 0 && -z "$out" && "$err_txt" == "CONFIG" ]] || fail "overlong uint must be CONFIG"
[[ "$err_txt" != *99999999999* ]] || fail "overlong uint leaked raw value"

set +e
err=$(mktemp)
out=$(SMOKE_OTP_READ_TIMEOUT=abc OTP_PROMPT=1 smoke_read_otp_code 2>"$err")
rrc=$?
set -e
err_txt=$(cat "$err" 2>/dev/null || true)
rm -f "$err"
[[ "$rrc" -ne 0 && -z "$out" ]] || fail "bad SMOKE_OTP_READ_TIMEOUT must not yield a code"
[[ "$err_txt" == *CONFIG* ]] || fail "bad timeout class got=$err_txt"
[[ "$err_txt" != *abc* ]] || fail "bad timeout leaked raw value"

# EOF without newline must not yield a partial code (non-TTY pipe).
set +e
out=$(printf '%s' 'partialotp' | OTP_PROMPT=1 SMOKE_OTP_READ_TIMEOUT=5 smoke_read_otp_code 2>/dev/null)
eof_rc=$?
set -e
[[ "$eof_rc" -ne 0 && -z "$out" ]] || fail "EOF without newline must not return a code"

# Fractional smoke_now without EPOCHREALTIME (date/python/perl); never SECONDS.
set +e
err=$(mktemp)
out=$(SMOKE_FORCE_NO_EPOCHREALTIME=1 smoke_now 2>"$err")
now_rc=$?
set -e
err_txt=$(cat "$err" 2>/dev/null || true)
rm -f "$err"
[[ "$now_rc" -eq 0 && "$out" =~ ^[0-9]+\.[0-9]+$ ]] || fail "smoke_now fallback must yield fractional time"
[[ "$err_txt" != *CONFIG* ]] || fail "smoke_now fallback unexpectedly CONFIG"
[[ "$err_txt" != */* && "$err_txt" != *EPOCH* ]] || fail "smoke_now fallback leaked diagnostic text"

# 6) Silent OTP prompt on a pty: entered code must not appear in the session transcript.
# Requires a Unix pty (Linux CI). Windows Python has no termios — skip there.
if command -v python3 >/dev/null 2>&1 && python3 -c 'import pty, termios' >/dev/null 2>&1; then
  marker='otp-marker-7c1e654321'
  rec=$(mktemp)
  set +e
  trap '' PIPE
  python3 "${ROOT}/dev-smoke_pty_test.py" "$ROOT" "$marker" "$rec"
  pty_rc=$?
  trap - PIPE
  set -e
  transcript=$(cat "$rec" 2>/dev/null || true)
  rm -f "$rec"
  [[ "$pty_rc" -eq 0 ]] || fail "pty otp prompt rc=$pty_rc transcript_len=${#transcript}"
  [[ "$transcript" != *"$marker"* ]] || fail "otp code leaked into pty transcript"

  # SIGTERM during OTP read must restore original echo and exit 143 (echo initially on).
  rec=$(mktemp)
  set +e
  trap '' PIPE
  python3 "${ROOT}/dev-smoke_pty_test.py" --sigterm "$ROOT" "$rec"
  pty_term_rc=$?
  trap - PIPE
  set -e
  term_transcript=$(cat "$rec" 2>/dev/null || true)
  rm -f "$rec"
  [[ "$pty_term_rc" -eq 0 ]] || fail "pty sigterm restore rc=$pty_term_rc len=${#term_transcript}"

  # Same with echo initially off: restore must not force echo on; child exits 143.
  rec=$(mktemp)
  set +e
  trap '' PIPE
  python3 "${ROOT}/dev-smoke_pty_test.py" --sigterm-noecho "$ROOT" "$rec"
  pty_term_rc=$?
  trap - PIPE
  set -e
  term_transcript=$(cat "$rec" 2>/dev/null || true)
  rm -f "$rec"
  [[ "$pty_term_rc" -eq 0 ]] || fail "pty sigterm noecho rc=$pty_term_rc len=${#term_transcript}"

  # SIGTERM on the prompt/read boundary (must not wait for Enter); exit 143 + TTY restore.
  rec=$(mktemp)
  set +e
  trap '' PIPE
  python3 "${ROOT}/dev-smoke_pty_test.py" --sigterm-boundary "$ROOT" "$rec"
  pty_term_rc=$?
  trap - PIPE
  set -e
  term_transcript=$(cat "$rec" 2>/dev/null || true)
  rm -f "$rec"
  [[ "$pty_term_rc" -eq 0 ]] || fail "pty sigterm boundary rc=$pty_term_rc len=${#term_transcript}"

  rec=$(mktemp)
  set +e
  trap '' PIPE
  python3 "${ROOT}/dev-smoke_pty_test.py" --sigterm-boundary-noecho "$ROOT" "$rec"
  pty_term_rc=$?
  trap - PIPE
  set -e
  term_transcript=$(cat "$rec" 2>/dev/null || true)
  rm -f "$rec"
  [[ "$pty_term_rc" -eq 0 ]] || fail "pty sigterm boundary noecho rc=$pty_term_rc len=${#term_transcript}"

  # Echo initially off: pre-prompt input must not echo; SIGTERM must not leave echo on.
  rec=$(mktemp)
  pre_marker='otp-pre-9f3a21c8'
  set +e
  trap '' PIPE
  python3 "${ROOT}/dev-smoke_pty_test.py" --pre-prompt-noecho "$ROOT" "$pre_marker" "$rec"
  pty_pre_rc=$?
  trap - PIPE
  set -e
  pre_transcript=$(cat "$rec" 2>/dev/null || true)
  rm -f "$rec"
  [[ "$pty_pre_rc" -eq 0 ]] || fail "pty pre-prompt noecho rc=$pty_pre_rc len=${#pre_transcript}"
  [[ "$pre_transcript" != *"$pre_marker"* ]] || fail "pre-prompt input leaked into pty transcript"

  # Fragmented OTP input across a >1s pause must assemble; incomplete input must not verify.
  rec=$(mktemp)
  frag_marker='otpfrag12ab'
  set +e
  trap '' PIPE
  python3 "${ROOT}/dev-smoke_pty_test.py" --fragmented "$ROOT" "$frag_marker" "$rec"
  pty_frag_rc=$?
  trap - PIPE
  set -e
  frag_transcript=$(cat "$rec" 2>/dev/null || true)
  rm -f "$rec"
  [[ "$pty_frag_rc" -eq 0 ]] || fail "pty fragmented input rc=$pty_frag_rc len=${#frag_transcript}"
  [[ "$frag_transcript" != *"$frag_marker"* ]] || fail "fragmented otp leaked into pty transcript"

  rec=$(mktemp)
  set +e
  trap '' PIPE
  python3 "${ROOT}/dev-smoke_pty_test.py" --incomplete-timeout "$ROOT" "partialotp" "$rec"
  pty_inc_rc=$?
  trap - PIPE
  set -e
  inc_transcript=$(cat "$rec" 2>/dev/null || true)
  rm -f "$rec"
  [[ "$pty_inc_rc" -eq 0 ]] || fail "pty incomplete timeout rc=$pty_inc_rc len=${#inc_transcript}"
  [[ "$inc_transcript" != *partialotp* ]] || fail "incomplete otp leaked into pty transcript"

  # Fractional wall-clock deadline: mid char before deadline; finish before vs after.
  rec=$(mktemp)
  set +e
  trap '' PIPE
  python3 "${ROOT}/dev-smoke_pty_test.py" --deadline-before "$ROOT" "earlyotp1" "$rec"
  pty_db_rc=$?
  trap - PIPE
  set -e
  db_transcript=$(cat "$rec" 2>/dev/null || true)
  rm -f "$rec"
  [[ "$pty_db_rc" -eq 0 ]] || fail "pty deadline before rc=$pty_db_rc len=${#db_transcript}"
  [[ "$db_transcript" != *earlyotp1* ]] || fail "early otp leaked into pty transcript"

  rec=$(mktemp)
  set +e
  trap '' PIPE
  python3 "${ROOT}/dev-smoke_pty_test.py" --deadline-exceeded "$ROOT" "lateotp99" "$rec"
  pty_dl_rc=$?
  trap - PIPE
  set -e
  dl_transcript=$(cat "$rec" 2>/dev/null || true)
  rm -f "$rec"
  [[ "$pty_dl_rc" -eq 0 ]] || fail "pty deadline exceeded rc=$pty_dl_rc len=${#dl_transcript}"
  [[ "$dl_transcript" != *lateotp99* ]] || fail "late otp leaked into pty transcript"

  # Same boundaries without EPOCHREALTIME (date/python/perl fractional fallback).
  rec=$(mktemp)
  set +e
  trap '' PIPE
  python3 "${ROOT}/dev-smoke_pty_test.py" --deadline-before-no-epoch "$ROOT" "earlyotp2" "$rec"
  pty_db_rc=$?
  trap - PIPE
  set -e
  db_transcript=$(cat "$rec" 2>/dev/null || true)
  rm -f "$rec"
  [[ "$pty_db_rc" -eq 0 ]] || fail "pty deadline before no-epoch rc=$pty_db_rc len=${#db_transcript}"
  [[ "$db_transcript" != *earlyotp2* ]] || fail "early otp no-epoch leaked into pty transcript"

  rec=$(mktemp)
  set +e
  trap '' PIPE
  python3 "${ROOT}/dev-smoke_pty_test.py" --deadline-exceeded-no-epoch "$ROOT" "lateotp88" "$rec"
  pty_dl_rc=$?
  trap - PIPE
  set -e
  dl_transcript=$(cat "$rec" 2>/dev/null || true)
  rm -f "$rec"
  [[ "$pty_dl_rc" -eq 0 ]] || fail "pty deadline exceeded no-epoch rc=$pty_dl_rc len=${#dl_transcript}"
  [[ "$dl_transcript" != *lateotp88* ]] || fail "late otp no-epoch leaked into pty transcript"
else
  echo "selftest note: pty unavailable; otp prompt echo check skipped" >&2
fi

echo "dev-smoke selftest ok"
