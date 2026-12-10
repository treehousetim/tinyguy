"""The coding agents' folder trust for the copies people have already: once, on upgrade.

This release records the answer to Claude Code's, Codex CLI's and Grok Build's "Do you
trust this folder?" question for the copies whose repository an admin chose (from the
catalog, given by an admin, or from earlier releases' shared list) and for the groups made
only of such copies (lib/tinyguy/foldertrust.py). Clones made from this release on get it
when they are cloned; this migration records it for the copies cloned before.

For each person on the user list whose account exists, and for the machine account: as
the person (provision.Helper.folder_trust), in their own ~/.claude.json,
~/.codex/config.toml and ~/.grok/trusted_folders.toml, for the turned-on agents only
(nothing for Claude Code while `[agents] claude = false`). Every other key in those files
stays as it is. A person whose files can't be written is logged and skipped; the upgrade
goes on, and the agents job (Save on the Agents tab) records it later.

Nothing in /etc/tinyguy changes, so the release before this one runs as before if the
upgrade fails. Safe to run twice; a machine without a config (a fresh install) or without
people changes nothing.
"""
from __future__ import annotations

import os
import sys
from pathlib import Path


def run(ctx) -> str:
    """Runs the work in a new Python process with this release's code. The upgrader that calls
    this is the previous release's, and its process has that release's tinyguy modules
    loaded already; importing them here would give the old ones."""
    import subprocess
    repo = Path(ctx["repo"])
    env = {**os.environ, "PYTHONPATH": str(repo / "lib")}
    r = subprocess.run([sys.executable, str(Path(__file__).resolve()), "--child", str(repo)],
                       env=env, capture_output=True, text=True, timeout=1500, check=False)
    for line in r.stderr.splitlines():
        ctx["log"](line)
    if r.returncode:
        raise RuntimeError((r.stderr.strip().splitlines() or [f"exit status {r.returncode}"])[-1])
    return (r.stdout.strip().splitlines() or [""])[-1]


def _work(ctx) -> str:
    sys.path.insert(0, str(Path(ctx["repo"]) / "lib"))
    from tinyguy import config as cfg
    from tinyguy import foldertrust as ft
    from tinyguy import provision
    from tinyguy import users as usr

    if not cfg.MACHINE_CONFIG.is_file():
        return "no config: nothing to do"
    c = cfg.load()
    if not ft.agents_on(c):
        return "no turned-on agent keeps a folder trust: nothing to do"
    helper = provision.Helper()
    accounts = [u.unix for u in usr.Registry.load().users if u.status == "active"]
    if c.admin_account not in accounts:
        accounts.append(c.admin_account)
    done = 0
    for unix in accounts:
        if not provision.account_exists(unix):
            continue
        line = helper.folder_trust(unix, c)
        ctx["log"](f"  {unix}: {line}")
        done += not line.startswith("NOT OK")
    return f"folder trust recorded for {done} account(s)"


if __name__ == "__main__" and sys.argv[1:2] == ["--child"]:      # run(): the work, in its own process
    try:
        print(_work({"repo": sys.argv[2], "log": lambda line: print(line, file=sys.stderr)}))
    except Exception as e:  # noqa: BLE001  (its message is the error run() reports)
        print(str(e) or type(e).__name__, file=sys.stderr)
        sys.exit(1)
