"""Supervise the dispatched process tree and retain its inherited DEV lock during cleanup."""

import ctypes
import os
from pathlib import Path
import select
import signal
import subprocess
import sys
import time
import uuid

CHILDREN = Path("/proc/thread-self/children")


def force_cleanup(campaign_id):
    # A Linux subreaper adopts even the detached make/Compose children as their parents exit.
    while children := CHILDREN.read_text().split():
        for pid in map(int, children):
            os.kill(pid, signal.SIGKILL)
        for pid in map(int, children):
            os.waitpid(pid, 0)
    while True:
        try:
            ids = subprocess.check_output([
                "docker", "ps", "-aq", "--filter", f"label=io.cozy.load.campaign={campaign_id}",
            ], timeout=30).split()
            if not ids:
                return
            subprocess.run(["docker", "rm", "-f", *ids], check=True, timeout=60)
        except (OSError, subprocess.SubprocessError) as error:
            print(f"Cannot verify k6 cleanup, keeping the DEV lock: {error}", file=sys.stderr, flush=True)
            time.sleep(5)


def supervise(check, runtime=180 * 60, grace=15 * 60):
    # PR_SET_CHILD_SUBREAPER makes the entire process tree recoverable after a forced stop.
    if ctypes.CDLL(None, use_errno=True).prctl(36, 1, 0, 0, 0) != 0:
        raise OSError(ctypes.get_errno(), "cannot supervise campaign descendants")
    CHILDREN.read_text()  # Check procfs before launching any workload.
    campaign_id = uuid.uuid4().hex
    command = ["/bin/true"] if check else ["/bin/bash", "campaigns/run-campaign.sh", "dev-load", "--locked-dispatch"]
    events = select.poll()
    events.register(0, select.POLLIN)
    if events.poll(0):
        return 2
    with subprocess.Popen(command, stdin=subprocess.DEVNULL, pass_fds=() if check else (9,),
                          env={**os.environ, "COZY_LOAD_CAMPAIGN": campaign_id}) as campaign:
        pidfd = os.pidfd_open(campaign.pid)
        try:
            events.register(pidfd, select.POLLIN)
            if any(fd == pidfd for fd, _ in events.poll(runtime * 1000)):
                status = campaign.wait()
                if status < 0 and not check:
                    force_cleanup(campaign_id)
                return status if status in (0, 1, 2) else 2
        finally:
            os.close(pidfd)
        # Dispatch EOF, pane closure and the runtime deadline all allow one graceful stop.
        campaign.terminate()
        try:
            if campaign.wait(timeout=grace) < 0 and not check:
                force_cleanup(campaign_id)
        except subprocess.TimeoutExpired:
            print("Grace period expired, forcing campaign cleanup", file=sys.stderr, flush=True)
            force_cleanup(campaign_id)
            campaign.wait()
        return 2


if __name__ == "__main__":
    sys.exit(supervise(sys.argv[1:] == ["--check"]))
