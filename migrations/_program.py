"""What every migrations/NNNN-*.py runs: `<checkout>/bin/tinyguy migrate run NNNN`.

A migration's work is in Tiny Guy's program (internal/migrations). The files in migrations/
stay Python because the release before the first Go one upgrades with Python: its upgrader
switches the checkout, then runs each NNNN-*.py's run(ctx) with python3 (in a process of its
own, or, in releases before 0.18.0, in the upgrader's own process). So run(ctx) runs the
program of the release just checked out and returns its note.

bin/tinyguy isn't in git: setup/binary.sh makes it for the commit the checkout is on (the
Go upgrader runs that script before any migration; a Python upgrader doesn't know it, so
this file runs it first, as the checkout's owner, the machine account). Without the
script, the program must be there already.

This file's name doesn't start with four digits: upgraders don't take it for a migration.
"""
from __future__ import annotations

import os
import pwd
import subprocess
from pathlib import Path

# Under the upgrader's own limit for one migration (1800 seconds), so this file's message,
# not the upgrader's, is the one reported.
TIMEOUT = 1500


def _last(text: str, default: str) -> str:
    lines = text.strip().splitlines()
    return lines[-1] if lines else default


def prepare(repo: Path, log) -> None:
    """setup/binary.sh, as the checkout's owner, when the checkout has it."""
    script = repo / "setup" / "binary.sh"
    if not script.is_file():
        return
    cmd = ["bash", str(script)]
    owner = pwd.getpwuid(repo.stat().st_uid).pw_name
    if os.geteuid() == 0 and owner != "root":
        cmd = ["sudo", "-u", owner, "-H", *cmd]
    r = subprocess.run(cmd, cwd=str(repo), stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                       timeout=TIMEOUT, check=False)
    for line in r.stdout.strip().splitlines():
        log(line)
    if r.returncode:
        raise RuntimeError(f"setup/binary.sh failed: {_last(r.stdout, f'exit status {r.returncode}')}")


def run(mid: str, ctx) -> str:
    """Migration mid ("0001") in the checkout's program: its log lines to ctx["log"], its
    note returned, its failure raised with its message."""
    repo = Path(ctx["repo"])
    prepare(repo, ctx["log"])
    program = repo / "bin" / "tinyguy"
    if not os.access(program, os.X_OK):
        raise RuntimeError(f"{program} isn't there: this release's migrations run in its program")
    env = {**os.environ, "TINYGUY_REPO": str(repo)}
    r = subprocess.run([str(program), "migrate", "run", mid], env=env, capture_output=True, text=True,
                       timeout=TIMEOUT, check=False)
    for line in r.stderr.splitlines():
        ctx["log"](line)
    if r.returncode:
        raise RuntimeError(_last(r.stderr, f"exit status {r.returncode}"))
    return _last(r.stdout, "")

