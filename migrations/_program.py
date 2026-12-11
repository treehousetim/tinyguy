"""What every migrations/NNNN-*.py runs: `<checkout>/bin/tinyguy migrate run NNNN`.

A migration's work is in Tiny Guy's program (internal/migrations). The files in migrations/
stay Python because the release before the first Go one upgrades with Python: its upgrader
switches the checkout, then runs each NNNN-*.py's run(ctx) with python3 (in a process of its
own, or, in releases before 0.18.0, in the upgrader's own process). So run(ctx) runs the
program of the release just checked out and returns its note.

bin/tinyguy isn't in git: setup/build-tinyguy.sh builds it for the commit the checkout is
on (the Go upgrader runs that script before any migration; a Python upgrader doesn't know
it, so this file runs it first). It runs as root, as the Go upgrader runs it: the script
builds as the checkout's owner (the build cache and downloads in the owner's home,
bin/tinyguy the owner's), and as root it installs the Go toolchain when there is none,
which a machine upgrading from a Python release doesn't have yet. Once bin/tinyguy is built
from the checkout's commit, the script answers "ok" and builds nothing, so the next
migrations don't build again. Without the script, the program must be there already.

This file's name doesn't start with four digits: upgraders don't take it for a migration.
"""
from __future__ import annotations

import os
import subprocess
from pathlib import Path

# Under the upgrader's own limit for one migration (1800 seconds), so this file's message,
# not the upgrader's, is the one reported.
TIMEOUT = 1500


def _last(text: str, default: str) -> str:
    lines = text.strip().splitlines()
    return lines[-1] if lines else default


def prepare(repo: Path, log) -> None:
    """setup/build-tinyguy.sh, as root, when the checkout has it."""
    script = repo / "setup" / "build-tinyguy.sh"
    if not script.is_file():
        return
    r = subprocess.run(["bash", str(script)], cwd=str(repo), stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                       text=True, timeout=TIMEOUT, check=False)
    for line in r.stdout.strip().splitlines():
        log(line)
    if r.returncode:
        raise RuntimeError(f"setup/build-tinyguy.sh failed: {_last(r.stdout, f'exit status {r.returncode}')}")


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

