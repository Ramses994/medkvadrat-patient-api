#!/usr/bin/env python3
"""PTY check: smoke_read_otp_code must not echo the typed one-time code."""

from __future__ import annotations

import os
import pty
import select
import sys
import time


def main() -> int:
    if len(sys.argv) != 4:
        return 2
    root, marker, rec_path = sys.argv[1], sys.argv[2], sys.argv[3]
    script = f"""
set -euo pipefail
source "{root}/dev-smoke-lib.sh"
OTP_PROMPT=1
code="$(smoke_read_otp_code)" || code=""
if [[ "$code" == "{marker}" ]]; then
  echo READY
else
  echo FAIL_CODE
fi
"""
    master, slave = pty.openpty()
    pid = os.fork()
    if pid == 0:
        os.setsid()
        os.dup2(slave, 0)
        os.dup2(slave, 1)
        os.dup2(slave, 2)
        if slave > 2:
            os.close(slave)
        if master > 2:
            os.close(master)
        os.execlp("bash", "bash", "-c", script)

    os.close(slave)
    buf = bytearray()
    deadline = time.time() + 8
    sent = False
    try:
        while time.time() < deadline:
            readable, _, _ = select.select([master], [], [], 0.1)
            if master not in readable:
                if sent and (b"READY" in buf or b"FAIL_CODE" in buf):
                    break
                waited_pid, _status = os.waitpid(pid, os.WNOHANG)
                if waited_pid == pid and (b"READY" in buf or b"FAIL_CODE" in buf):
                    break
                continue
            try:
                chunk = os.read(master, 1024)
            except OSError:
                break
            if not chunk:
                break
            buf.extend(chunk)
            # Send immediately when the prompt appears — no artificial delay.
            if (not sent) and b"Enter one-time code:" in buf:
                try:
                    os.write(master, (marker + "\n").encode())
                except BrokenPipeError:
                    break
                sent = True
            if b"READY" in buf or b"FAIL_CODE" in buf:
                break
    finally:
        try:
            os.close(master)
        except OSError:
            pass
        try:
            os.waitpid(pid, 0)
        except ChildProcessError:
            pass

    open(rec_path, "wb").write(bytes(buf))
    if b"FAIL_CODE" in buf:
        return 4
    if b"READY" not in buf:
        return 2
    if marker.encode() in buf:
        return 3
    return 0


if __name__ == "__main__":
    sys.exit(main())
