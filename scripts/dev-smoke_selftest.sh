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

# 1) Unknown / arbitrary API error code → UNKNOWN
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

# Simulate curl -sS stderr with a host; helpers must never echo it.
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

echo "dev-smoke selftest ok"
