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


def _set_echo(fd: int, enabled: bool) -> None:
    attrs = termios.tcgetattr(fd)
    if enabled:
        attrs[3] |= termios.ECHO
    else:
        attrs[3] &= ~termios.ECHO
    termios.tcsetattr(fd, termios.TCSANOW, attrs)


def _exit_status(status: int) -> int | None:
    if os.WIFEXITED(status):
        return os.WEXITSTATUS(status)
    return None


def _spawn_otp_reader(root: str, slave: int, master: int) -> int:
    script = f"""
set -euo pipefail
source "{root}/dev-smoke-lib.sh"
OTP_PROMPT=1
smoke_read_otp_code
"""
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
    return pid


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


def run_sigterm_test(root: str, rec_path: str, *, initial_echo: bool) -> int:
    """SIGTERM during OTP read must restore the original TTY echo and exit 143."""
    master, slave = pty.openpty()
    # Line discipline lives on the slave; set both ends so parent checks match child.
    _set_echo(slave, initial_echo)
    _set_echo(master, initial_echo)

    pid = _spawn_otp_reader(root, slave, master)
    os.close(slave)
    buf = bytearray()
    deadline = time.time() + 8
    child_status: int | None = None
    label = b"echo_on" if initial_echo else b"echo_off"
    try:
        _drain(master, buf, deadline, b"Enter one-time code:")
        if b"Enter one-time code:" not in buf:
            open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_NO_PROMPT_" + label)
            return 2
        if initial_echo:
            # Wait until the child has applied stty -echo.
            echo_off_seen = False
            while time.time() < deadline:
                if not _echo_enabled(master):
                    echo_off_seen = True
                    break
                time.sleep(0.05)
            if not echo_off_seen:
                open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_ECHO_STILL_ON")
                return 5
        os.kill(pid, signal.SIGTERM)
        # Allow the TERM trap to restore and exit 143.
        while time.time() < deadline:
            waited_pid, status = os.waitpid(pid, os.WNOHANG)
            if waited_pid == pid:
                child_status = status
                break
            _drain(master, buf, time.time() + 0.05, None)
            time.sleep(0.05)
        else:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            _pid, status = os.waitpid(pid, 0)
            child_status = status
            open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_TERM_TIMEOUT_" + label)
            return 6
        exit_code = _exit_status(child_status) if child_status is not None else None
        if exit_code != 143:
            detail = b"none" if exit_code is None else str(exit_code).encode()
            open(rec_path, "wb").write(
                bytes(buf) + b"\nFAIL_EXIT_" + label + b"=" + detail
            )
            return 7
        # Pty line discipline keeps the restored flags after the child exits.
        if _echo_enabled(master) != initial_echo:
            open(rec_path, "wb").write(
                bytes(buf) + b"\nFAIL_ECHO_NOT_RESTORED_" + label
            )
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

    open(rec_path, "wb").write(bytes(buf) + b"\nTERM_OK_" + label)
    return 0


def run_pre_prompt_noecho_test(root: str, marker: str, rec_path: str) -> int:
    """With echo initially off: pre-prompt keystrokes must not echo; SIGTERM keeps echo off."""
    master, slave = pty.openpty()
    _set_echo(slave, False)
    _set_echo(master, False)

    pid = _spawn_otp_reader(root, slave, master)
    os.close(slave)
    buf = bytearray()
    deadline = time.time() + 8
    child_status: int | None = None
    early_sent = False
    try:
        # Type before the prompt exists — must never appear if echo stays off
        # (a probe `stty echo` would leak these keystrokes into the transcript).
        while time.time() < deadline and not early_sent:
            try:
                os.write(master, marker.encode())
                early_sent = True
            except BrokenPipeError:
                open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_EARLY_WRITE")
                return 8
            _drain(master, buf, time.time() + 0.05, b"Enter one-time code:")
            if b"Enter one-time code:" in buf:
                break
            time.sleep(0.01)

        _drain(master, buf, deadline, b"Enter one-time code:")
        if b"Enter one-time code:" not in buf:
            open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_NO_PROMPT_pre")
            return 2

        if marker.encode() in buf:
            open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_PRE_PROMPT_ECHO")
            return 3

        os.kill(pid, signal.SIGTERM)
        while time.time() < deadline:
            waited_pid, status = os.waitpid(pid, os.WNOHANG)
            if waited_pid == pid:
                child_status = status
                break
            _drain(master, buf, time.time() + 0.05, None)
            time.sleep(0.05)
        else:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            os.waitpid(pid, 0)
            open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_TERM_TIMEOUT_pre")
            return 6

        exit_code = _exit_status(child_status) if child_status is not None else None
        if exit_code != 143:
            detail = b"none" if exit_code is None else str(exit_code).encode()
            open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_EXIT_pre=" + detail)
            return 7
        if _echo_enabled(master):
            open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_ECHO_FORCED_ON_pre")
            return 5
        if marker.encode() in buf:
            open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_MARKER_IN_TRANSCRIPT")
            return 4
    finally:
        try:
            os.close(master)
        except OSError:
            pass
        try:
            os.waitpid(pid, os.WNOHANG)
        except ChildProcessError:
            pass

    open(rec_path, "wb").write(bytes(buf) + b"\nPRE_PROMPT_OK")
    return 0


def main() -> int:
    if len(sys.argv) >= 2 and sys.argv[1] == "--pre-prompt-noecho":
        if len(sys.argv) != 5:
            return 2
        return run_pre_prompt_noecho_test(sys.argv[2], sys.argv[3], sys.argv[4])
    if len(sys.argv) >= 2 and sys.argv[1] in ("--sigterm", "--sigterm-noecho"):
        if len(sys.argv) != 4:
            return 2
        initial_echo = sys.argv[1] == "--sigterm"
        return run_sigterm_test(sys.argv[2], sys.argv[3], initial_echo=initial_echo)
    if len(sys.argv) != 4:
        return 2
    return run_echo_test(sys.argv[1], sys.argv[2], sys.argv[3])


if __name__ == "__main__":
    sys.exit(main())
