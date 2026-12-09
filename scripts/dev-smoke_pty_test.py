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


def _wait_child_exit(
    pid: int, master: int, buf: bytearray, deadline: float
) -> int | None:
    """Wait until child exits; return wait status or None on timeout."""
    while time.time() < deadline:
        waited_pid, status = os.waitpid(pid, os.WNOHANG)
        if waited_pid == pid:
            return status
        _drain(master, buf, time.time() + 0.05, None)
        time.sleep(0.05)
    return None


def _spawn_otp_reader(
    root: str,
    slave: int,
    master: int,
    *,
    boundary_sleep: str | None = None,
    read_timeout: str = "30",
) -> int:
    exports = f'OTP_PROMPT=1\nSMOKE_OTP_READ_TIMEOUT="{read_timeout}"\n'
    if boundary_sleep is not None:
        exports += f'SMOKE_OTP_BOUNDARY_SLEEP="{boundary_sleep}"\n'
    script = f"""
set -euo pipefail
source "{root}/dev-smoke-lib.sh"
{exports}smoke_read_otp_code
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
SMOKE_OTP_READ_TIMEOUT=30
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


def run_sigterm_test(
    root: str,
    rec_path: str,
    *,
    initial_echo: bool,
    boundary: bool = False,
) -> int:
    """SIGTERM during OTP read must restore the original TTY echo and exit 143."""
    master, slave = pty.openpty()
    # Line discipline lives on the slave; set both ends so parent checks match child.
    _set_echo(slave, initial_echo)
    _set_echo(master, initial_echo)

    # Boundary: integer seconds of builtin pause after prompt (TERM-interruptible).
    boundary_sleep = "1" if boundary else None
    pid = _spawn_otp_reader(
        root, slave, master, boundary_sleep=boundary_sleep, read_timeout="30"
    )
    os.close(slave)
    buf = bytearray()
    deadline = time.time() + 8
    label = b"echo_on" if initial_echo else b"echo_off"
    if boundary:
        label = b"boundary_" + label
    try:
        _drain(master, buf, deadline, b"Enter one-time code:")
        if b"Enter one-time code:" not in buf:
            open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_NO_PROMPT_" + label)
            return 2
        if initial_echo and not boundary:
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
        # Signal immediately at the prompt/read boundary (no Enter).
        os.kill(pid, signal.SIGTERM)
        # Must exit promptly — do not wait out the full OTP read timeout.
        term_deadline = time.time() + 2.0
        child_status = _wait_child_exit(pid, master, buf, term_deadline)
        if child_status is None:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            _pid, status = os.waitpid(pid, 0)
            open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_TERM_TIMEOUT_" + label)
            return 6
        exit_code = _exit_status(child_status)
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

    pid = _spawn_otp_reader(root, slave, master, read_timeout="30")
    os.close(slave)
    buf = bytearray()
    deadline = time.time() + 8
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
        child_status = _wait_child_exit(pid, master, buf, time.time() + 2.0)
        if child_status is None:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            os.waitpid(pid, 0)
            open(rec_path, "wb").write(bytes(buf) + b"\nFAIL_TERM_TIMEOUT_pre")
            return 6

        exit_code = _exit_status(child_status)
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


def run_fragmented_input_test(root: str, marker: str, rec_path: str) -> int:
    """Two chunks with a >1s pause must still assemble into the full OTP line."""
    if len(marker) < 4:
        return 2
    mid = len(marker) // 2
    part1, part2 = marker[:mid], marker[mid:]
    script = f"""
set -euo pipefail
source "{root}/dev-smoke-lib.sh"
OTP_PROMPT=1
SMOKE_OTP_READ_TIMEOUT=30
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
    deadline = time.time() + 12
    phase = 0
    try:
        while time.time() < deadline:
            readable, _, _ = select.select([master], [], [], 0.1)
            if master in readable:
                try:
                    chunk = os.read(master, 1024)
                except OSError:
                    break
                if not chunk:
                    break
                buf.extend(chunk)
            if phase == 0 and b"Enter one-time code:" in buf:
                try:
                    os.write(master, part1.encode())
                except BrokenPipeError:
                    break
                phase = 1
                time.sleep(1.2)
                try:
                    os.write(master, (part2 + "\n").encode())
                except BrokenPipeError:
                    break
                phase = 2
            if b"READY" in buf or b"FAIL_CODE" in buf:
                break
            waited_pid, _status = os.waitpid(pid, os.WNOHANG)
            if waited_pid == pid and (b"READY" in buf or b"FAIL_CODE" in buf):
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


def run_incomplete_timeout_test(root: str, marker: str, rec_path: str) -> int:
    """Incomplete input must not be returned when SMOKE_OTP_READ_TIMEOUT expires."""
    script = f"""
set -euo pipefail
source "{root}/dev-smoke-lib.sh"
OTP_PROMPT=1
SMOKE_OTP_READ_TIMEOUT=2
set +e
code="$(smoke_read_otp_code)"
rc=$?
set -e
if (( rc == 0 )) || [[ -n "$code" ]]; then
  echo FAIL_PARTIAL
else
  echo TIMEOUT_OK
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
            if master in readable:
                try:
                    chunk = os.read(master, 1024)
                except OSError:
                    break
                if not chunk:
                    break
                buf.extend(chunk)
            if (not sent) and b"Enter one-time code:" in buf:
                try:
                    os.write(master, marker.encode())  # no newline
                except BrokenPipeError:
                    break
                sent = True
            if b"TIMEOUT_OK" in buf or b"FAIL_PARTIAL" in buf:
                break
            waited_pid, _status = os.waitpid(pid, os.WNOHANG)
            if waited_pid == pid:
                _drain(master, buf, time.time() + 0.3, None)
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
    if b"FAIL_PARTIAL" in buf:
        return 4
    if b"TIMEOUT_OK" not in buf:
        return 2
    if marker.encode() in buf:
        return 3
    return 0


def _run_deadline_line_test(
    root: str,
    marker: str,
    rec_path: str,
    *,
    timeout_s: str,
    mid_delay_s: float,
    finish_delay_s: float,
    expect_ok: bool,
    force_no_epochrealtime: bool = False,
) -> int:
    """Send a mid char before the deadline, then finish the line before/after it."""
    if len(marker) < 4:
        return 2
    mid = len(marker) // 2
    part1, part2 = marker[:mid], marker[mid:]
    ok_token = b"DEADLINE_BEFORE_OK" if expect_ok else b"DEADLINE_OK"
    fail_token = b"FAIL_EARLY" if expect_ok else b"FAIL_LATE"
    force_export = (
        "SMOKE_FORCE_NO_EPOCHREALTIME=1\n" if force_no_epochrealtime else ""
    )
    if expect_ok:
        script = f"""
set -euo pipefail
source "{root}/dev-smoke-lib.sh"
OTP_PROMPT=1
SMOKE_OTP_READ_TIMEOUT={timeout_s}
{force_export}set +e
code="$(smoke_read_otp_code)"
rc=$?
set -e
if (( rc == 0 )) && [[ "$code" == "{marker}" ]]; then
  echo DEADLINE_BEFORE_OK
else
  echo FAIL_EARLY
fi
"""
    else:
        script = f"""
set -euo pipefail
source "{root}/dev-smoke-lib.sh"
OTP_PROMPT=1
SMOKE_OTP_READ_TIMEOUT={timeout_s}
{force_export}set +e
code="$(smoke_read_otp_code)"
rc=$?
set -e
if (( rc == 0 )) || [[ -n "$code" ]]; then
  echo FAIL_LATE
else
  echo DEADLINE_OK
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
    deadline = time.time() + 10
    phase = 0
    try:
        while time.time() < deadline:
            readable, _, _ = select.select([master], [], [], 0.1)
            if master in readable:
                try:
                    chunk = os.read(master, 1024)
                except OSError:
                    break
                if not chunk:
                    break
                buf.extend(chunk)
            if phase == 0 and b"Enter one-time code:" in buf:
                # Intermediate character(s) before the deadline.
                try:
                    os.write(master, part1.encode())
                except BrokenPipeError:
                    break
                phase = 1
                time.sleep(mid_delay_s)
                time.sleep(finish_delay_s)
                try:
                    os.write(master, (part2 + "\n").encode())
                except BrokenPipeError:
                    break
                phase = 2
            if ok_token in buf or fail_token in buf:
                break
            waited_pid, _status = os.waitpid(pid, os.WNOHANG)
            if waited_pid == pid:
                _drain(master, buf, time.time() + 0.3, None)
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
    if fail_token in buf:
        return 4
    if ok_token not in buf:
        return 2
    if marker.encode() in buf:
        return 3
    return 0


def run_deadline_before_test(
    root: str, marker: str, rec_path: str, *, force_no_epochrealtime: bool = False
) -> int:
    """Line finished before the fractional deadline must be accepted."""
    # timeout=1s; mid char at once; finish ~0.3s later (well under deadline).
    return _run_deadline_line_test(
        root,
        marker,
        rec_path,
        timeout_s="1",
        mid_delay_s=0.05,
        finish_delay_s=0.25,
        expect_ok=True,
        force_no_epochrealtime=force_no_epochrealtime,
    )


def run_deadline_exceeded_test(
    root: str, marker: str, rec_path: str, *, force_no_epochrealtime: bool = False
) -> int:
    """Line finished after the fractional deadline must be rejected."""
    # timeout=1s; mid char early; finish after ~1.2s total (> deadline).
    return _run_deadline_line_test(
        root,
        marker,
        rec_path,
        timeout_s="1",
        mid_delay_s=0.05,
        finish_delay_s=1.15,
        expect_ok=False,
        force_no_epochrealtime=force_no_epochrealtime,
    )


def main() -> int:
    if len(sys.argv) >= 2 and sys.argv[1] == "--pre-prompt-noecho":
        if len(sys.argv) != 5:
            return 2
        return run_pre_prompt_noecho_test(sys.argv[2], sys.argv[3], sys.argv[4])
    if len(sys.argv) >= 2 and sys.argv[1] == "--fragmented":
        if len(sys.argv) != 5:
            return 2
        return run_fragmented_input_test(sys.argv[2], sys.argv[3], sys.argv[4])
    if len(sys.argv) >= 2 and sys.argv[1] == "--incomplete-timeout":
        if len(sys.argv) != 5:
            return 2
        return run_incomplete_timeout_test(sys.argv[2], sys.argv[3], sys.argv[4])
    if len(sys.argv) >= 2 and sys.argv[1] == "--deadline-before":
        if len(sys.argv) != 5:
            return 2
        return run_deadline_before_test(sys.argv[2], sys.argv[3], sys.argv[4])
    if len(sys.argv) >= 2 and sys.argv[1] == "--deadline-exceeded":
        if len(sys.argv) != 5:
            return 2
        return run_deadline_exceeded_test(sys.argv[2], sys.argv[3], sys.argv[4])
    if len(sys.argv) >= 2 and sys.argv[1] == "--deadline-before-no-epoch":
        if len(sys.argv) != 5:
            return 2
        return run_deadline_before_test(
            sys.argv[2], sys.argv[3], sys.argv[4], force_no_epochrealtime=True
        )
    if len(sys.argv) >= 2 and sys.argv[1] == "--deadline-exceeded-no-epoch":
        if len(sys.argv) != 5:
            return 2
        return run_deadline_exceeded_test(
            sys.argv[2], sys.argv[3], sys.argv[4], force_no_epochrealtime=True
        )
    if len(sys.argv) >= 2 and sys.argv[1] in (
        "--sigterm",
        "--sigterm-noecho",
        "--sigterm-boundary",
        "--sigterm-boundary-noecho",
    ):
        if len(sys.argv) != 4:
            return 2
        initial_echo = sys.argv[1] in ("--sigterm", "--sigterm-boundary")
        boundary = sys.argv[1] in (
            "--sigterm-boundary",
            "--sigterm-boundary-noecho",
        )
        return run_sigterm_test(
            sys.argv[2],
            sys.argv[3],
            initial_echo=initial_echo,
            boundary=boundary,
        )
    if len(sys.argv) != 4:
        return 2
    return run_echo_test(sys.argv[1], sys.argv[2], sys.argv[3])


if __name__ == "__main__":
    sys.exit(main())
