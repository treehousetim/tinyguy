"""Applying the Agents tab's settings: install and remove coding agents, in the background.

The System page's Agents tab saves [agents] in /etc/tinyguy/config.toml through the
account helper (op agents_set), which starts this job as its own transient systemd unit
(tinyguy-agents-apply). It:

  1. installs the turned-on machine-wide agents (Gemini CLI, Codex CLI: npm, as root, at
     the pinned versions) and removes the turned-off ones (lib/tinyguy/agents.py);
  2. for each active person: installs Grok Build with xAI's script, as the person, when
     it is on (removes it when it is off), and writes or removes their messaging files
     (a skill and a /tell command per agent), as the person.

The job's state is /var/lib/tinyguy/agents-apply.json (root's, mode 644: the dashboard
reads it): running, started, finished, error, and the last lines of its output, without
terminal colour codes.

    python3 -m tinyguy.agentjob run | status
"""
from __future__ import annotations

import argparse
import json
import os
import sys
import time
from pathlib import Path

from . import agents as ag
from . import config as cfg
from .upgrade import strip_ansi

STATE = Path(os.environ.get("TINYGUY_AGENTS_APPLY_STATE", "/var/lib/tinyguy/agents-apply.json"))
UNIT = "tinyguy-agents-apply"
OUTPUT_TAIL = 8000


def read_state(path: Path | None = None) -> dict:
    try:
        return json.loads((path or STATE).read_text())
    except (OSError, ValueError):
        return {}


def write_state(d: dict, path: Path | None = None) -> None:
    path = path or STATE
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(d, indent=1))
    os.chmod(tmp, 0o644)
    os.replace(tmp, path)


def unit_active() -> bool:
    import subprocess
    return subprocess.run(["systemctl", "is-active", "--quiet", UNIT + ".service"], check=False).returncode == 0


def running(path: Path | None = None, active=unit_active) -> bool:
    return bool(read_state(path).get("running")) and active()


def person(helper, u, c: cfg.Config, say) -> int:
    """One person's agents: Grok Build installed or removed, and their messaging files.
    Returns the number of steps that failed."""
    failed = 0
    try:
        msg = helper.ensure_person_agents(u, c)
        for line in msg:
            say(f"{u.login}: {line}")
    except Exception as e:  # noqa: BLE001  (one person's failure doesn't stop the others)
        failed += 1
        say(f"{u.login}: NOT OK: {str(e)[:300]}")
    return failed


def run(helper=None, c: cfg.Config | None = None, state: Path | None = None) -> dict:
    """The job (as root). <helper> is the account helper (provision.Helper)."""
    from . import provision
    helper = helper or provision.Helper()
    c = c or cfg.load()
    st = {"running": True, "started": int(time.time()), "finished": 0, "error": "", "output": ""}
    write_state(st, state)
    lines: list[str] = []

    def say(text: str) -> None:
        lines.append(strip_ansi(text))
        st["output"] = "\n".join(lines)[-OUTPUT_TAIL:]
        write_state(st, state)

    failed = 0
    say("Machine-wide agents (npm):")
    failed += ag.machine(c, say=lambda t: say("  " + t))
    people = [u for u in helper.registry().users if u.status == "active" and provision.account_exists(u.unix)]
    say(f"People ({len(people)}):")
    for u in people:
        failed += person(helper, u, c, lambda t: say("  " + t))
    st.update(running=False, finished=int(time.time()), output="\n".join(lines)[-OUTPUT_TAIL:],
              error="" if not failed else f"{failed} step(s) didn't work; the NOT OK lines say which")
    write_state(st, state)
    return st


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="tinyguy-agentjob")
    ap.add_argument("what", choices=["run", "status"])
    a = ap.parse_args(argv)
    if a.what == "status":
        print(json.dumps(read_state(), indent=1))
        return 0
    if os.geteuid() != 0:
        print("agentjob run is for root (the account helper starts it)", file=sys.stderr)
        return 2
    return 0 if not run()["error"] else 1


if __name__ == "__main__":
    sys.exit(main())
