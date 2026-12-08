#!/usr/bin/env python3
"""PTY checks for smoke_read_otp_code: no echo of the code; TTY restored on SIGTERM."""

from __future__ import annotations

import os
import pty
import select
import signal
import sys
import termios
import time


def _drain(master: int, buf: bytearray, deadline: float, want: bytes | None) -> None:
    while time.time() < deadline:
        readable, _, _ = select.select([master], [], [], 0.1)
        if master not in readable:
            if want is not None and want in buf:
                return
            continue
        try:
            chunk = os.read(master, 1024)
        except OSError:
            return
        if not chunk:
            return
        buf.extend(chunk)
        if want is not None and want in buf:
            return


def _echo_enabled(fd: int) -> bool:
    attrs = termios.tcgetattr(fd)
    return bool(attrs[3] & termios.ECHO)


def run_echo_test(root: str, marker: str, rec_path: str) -> int:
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


def run_sigterm_test(root: str, rec_path: str) -> int:
    """SIGTERM during OTP read must restore terminal echo before the process exits."""
    script = f"""
set -euo pipefail
source "{root}/dev-smoke-lib.sh"
OTP_PROMPT=1
smoke_read_otp_code
"""
    master, slave = pty.openpty()
    # Start with echo on so we can tell restore apart from the initial state.
    attrs = termios.tcgetattr(master)
    attrs[3] |= termios.ECHO
    termios.tcsetattr(master, termios.TCSANOW, attrs)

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
    echo_off_seen = False
    try:
        _drain(master, buf, deadline, b"Enter one-time code:")
        if b"Enter one-time code:" not in buf:
            open(rec_path, "wb").write(bytes(buf))
            return 2
        # Wait until the child has applied stty -echo.
        while time.time() < deadline:
            if not _echo_enabled(master):
                echo_off_seen = True
                break
            time.sleep(0.05)
        if not echo_off_seen:
            open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_ECHO_STILL_ON")
            return 5
        os.kill(pid, signal.SIGTERM)
        # Allow the TERM trap to restore and exit.
        while time.time() < deadline:
            waited_pid, _status = os.waitpid(pid, os.WNOHANG)
            if waited_pid == pid:
                break
            _drain(master, buf, time.time() + 0.05, None)
            time.sleep(0.05)
        else:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            os.waitpid(pid, 0)
            open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_TERM_TIMEOUT")
            return 6
        # Pty line discipline keeps the restored flags after the child exits.
        if not _echo_enabled(master):
            open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_ECHO_NOT_RESTORED")
            return 3
    finally:
        try:
            os.close(master)
        except OSError:
            pass
        try:
            os.waitpid(pid, os.WNOHANG)
        except ChildProcessError:
            pass

    open(rec_path, "wb").write(bytes(buf) + b"\nTERM_OK")
    return 0


def main() -> int:
    if len(sys.argv) >= 2 and sys.argv[1] == "--sigterm":
        if len(sys.argv) != 4:
            return 2
        return run_sigterm_test(sys.argv[2], sys.argv[3])
    if len(sys.argv) != 4:
        return 2
    return run_echo_test(sys.argv[1], sys.argv[2], sys.argv[3])


if __name__ == "__main__":
    sys.exit(main())
