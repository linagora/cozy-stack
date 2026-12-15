"""Run a dispatched campaign on the load runner's existing tmux server."""

import os
from pathlib import Path
import signal
import socket
import subprocess
import sys
import tempfile

SETTING_NAMES = {"PATH", "EXPECTED_STACK_SHA", "GITHUB_STEP_SUMMARY", "GRAFANA_URL", "HTTPS_PROXY", "NO_PROXY"}
SETTING_PREFIXES = ("DEV_", "SEED_", "MIXED_", "FANOUT_", "CAPACITY_", "COZY_", "COMPOSE_", "DOCKER_", "SSL_CERT_")
LOCAL_SETTING_NAMES = SETTING_NAMES | {
    "COZY_STACK_IMAGE", "COMPOSE_FILE", "DEV_LOAD_PROFILE", "DEV_LOAD_STEPS", "DEV_LOAD_GRAFANA_URL", "DEV_LOCK_FILE",
}


def dispatch(mode):
    check = mode == "check"
    if not check:
        subprocess.run(["make", "install"], check=True)
    with tempfile.TemporaryDirectory(prefix="cozy-load-") as directory, socket.socket(socket.AF_UNIX) as listener:
        path = os.path.join(directory, "control")
        listener.bind(path)
        listener.listen(1)
        listener.settimeout(15)
        subprocess.run([
            "tmux", "-N", "new-session", "-d", "-E", "-s", os.path.basename(directory),
            "-e", f"HOME={os.environ['HOME']}",
            sys.executable, os.path.abspath(__file__), "--worker", path, mode,
        ], check=True, timeout=15)
        control, _ = listener.accept()
    with control:
        # The campaign writes to the same private log even after GitHub closes its end.
        socket.send_fds(control, [b"L"], [sys.stdout.fileno()])
        if not check:
            for name, value in os.environ.items():
                allowed = name in LOCAL_SETTING_NAMES if mode == "local" else (name in SETTING_NAMES or name.startswith(SETTING_PREFIXES))
                if allowed and name.isascii() and name.isidentifier():
                    control.sendall(os.fsencode(f"{name}={value}") + b"\0")
            control.sendall(b"\0")
        status = control.recv(1)
        if status not in (b"0", b"1", b"2"):
            raise OSError("tmux worker exited without a campaign status")
        return int(status)


def worker(path, mode):
    os.umask(0o077)
    with socket.socket(socket.AF_UNIX) as control:
        control.connect(path)
        _, fds, _, _ = socket.recv_fds(control, 1, 1)
        if not fds:  # The dispatch ended before startup.
            return 2
        # A pane hangup (or Ctrl-C) closes the same input as a cancelled Actions job.
        for sig in (signal.SIGHUP, signal.SIGINT, signal.SIGTERM):
            signal.signal(sig, lambda *_: control.shutdown(socket.SHUT_RD))
        command = [sys.executable, "campaigns/lib/supervise-campaign.py", "--check"] if mode == "check" else ["/bin/bash", "campaigns/run-campaign.sh", "dev-load", "--watch-dispatch", mode]
        env = {key: os.environ[key] for key in ("HOME", "USER", "LOGNAME") if key in os.environ}
        with os.fdopen(fds[0], "wb") as log:
            result = subprocess.run(
                command,
                stdin=control, stdout=log, stderr=log, start_new_session=True,
                cwd=Path(__file__).resolve().parents[2],
                env={**env, "PATH": os.defpath},
            )
            status = result.returncode
            if status not in (0, 1, 2):
                log.write(f"Campaign process exited with status {status}\n".encode())
                status = 2
        try:
            control.sendall(str(status).encode())
        except BrokenPipeError:  # Cleanup finished after the dispatch was cancelled.
            pass
        return status


if __name__ == "__main__":
    try:
        if len(sys.argv) == 4 and sys.argv[1] == "--worker" and sys.argv[3] in ("check", "dev", "local"):
            sys.exit(worker(sys.argv[2], sys.argv[3]))
        if sys.argv[1:] not in ([], ["--check"], ["--local"]):
            sys.exit("usage: actions-campaign.py [--check | --local]")
        sys.exit(dispatch(sys.argv[1][2:] if len(sys.argv) > 1 else "dev"))
    except (OSError, subprocess.SubprocessError) as error:
        print(f"Load launcher: {error}", file=sys.stderr)
        sys.exit(2)
