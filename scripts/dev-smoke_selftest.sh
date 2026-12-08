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
out=$(printf '%s' "$curl_noise" | { smoke_transport_class; true; })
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
rm -f "$tmp"

smoke_valid_otp_request_id "abcdef0123456789abcdef0123456789" || fail "valid id rejected"
smoke_valid_otp_request_id "nope" && fail "invalid id accepted"

# 6) Silent OTP prompt on a pty: entered code must not appear in the session transcript.
# Requires a Unix pty (Linux CI). Windows Python has no termios — skip there.
if command -v python3 >/dev/null 2>&1 && python3 -c 'import pty' >/dev/null 2>&1; then
  marker='otp-marker-7c1e654321'
  rec=$(mktemp)
  set +e
  python3 - "$ROOT" "$marker" "$rec" <<'PY'
import os, pty, select, sys, time

root, marker, rec_path = sys.argv[1], sys.argv[2], sys.argv[3]
script = f"""
set -euo pipefail
source "{root}/dev-smoke-lib.sh"
OTP_PROMPT=1
code="$(smoke_read_otp_code)"
[[ "$code" == "{marker}" ]]
echo READY
"""
master, slave = pty.openpty()
pid = os.fork()
if pid == 0:
    os.setsid()
    os.dup2(slave, 0)
    os.dup2(slave, 1)
    os.dup2(slave, 2)
    os.close(master)
    os.execlp("bash", "bash", "-lc", script)
os.close(slave)
buf = b""
deadline = time.time() + 5
sent = False
while time.time() < deadline:
    r, _, _ = select.select([master], [], [], 0.1)
    if master in r:
        try:
            chunk = os.read(master, 1024)
        except OSError:
            break
        if not chunk:
            break
        buf += chunk
        if (not sent) and b"Enter one-time code:" in buf:
            # Give stty -echo a moment after the prompt.
            time.sleep(0.05)
            os.write(master, (marker + "\n").encode())
            sent = True
        if b"READY" in buf:
            break
    elif sent and b"READY" in buf:
        break
os.close(master)
os.waitpid(pid, 0)
open(rec_path, "wb").write(buf)
if b"READY" not in buf:
    sys.exit(2)
# Typed secrets must not be echoed into the visible session transcript.
if marker.encode() in buf:
    sys.exit(3)
sys.exit(0)
PY
  pty_rc=$?
  set -e
  transcript=$(cat "$rec" 2>/dev/null || true)
  rm -f "$rec"
  [[ "$pty_rc" -eq 0 ]] || fail "pty otp prompt rc=$pty_rc transcript_len=${#transcript}"
  [[ "$transcript" != *"$marker"* ]] || fail "otp code leaked into pty transcript"
else
  echo "selftest note: pty unavailable; otp prompt echo check skipped" >&2
fi

echo "dev-smoke selftest ok"
