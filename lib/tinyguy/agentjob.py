"""Applying the Agents tab's settings: install, update and remove coding agents, in the
background.

The System page's Agents tab saves [agents] in /etc/tinyguy/config.toml through the
account helper (op agents_set, or agents_update for a version), which starts this job as
its own transient systemd unit (tinyguy-agents-apply). It:

  1. installs the turned-on machine-wide agents (Codex CLI: npm, as root, at its wanted
     version, agents.wanted()) and removes the turned-off ones (lib/tinyguy/agents.py);
  2. for each active person, as the person: installs Grok Build with xAI's script at its
     wanted version, and Antigravity CLI with Google's script (the newest release; `agy
     update` when theirs is older than the wanted version), when each is on (removes
     each when it is off), writes or removes the
     turned-on plugins' files for each turned-on agent (lib/tinyguy/pluginapply.py), and
     turns off each turned-on agent's own update check in their settings (removing Tiny
     Guy's setting for the turned-off ones);
  3. checks the versions again (agents.check_versions), for the Agents tab.

The job's state is /var/lib/tinyguy/agents-apply.json (root's, mode 644: the dashboard
reads it): kind (apply, update, auto), running, started, finished, error, installed (the
version of each turned-on agent it installed or found), and the last lines of its
output, without terminal colour codes.

An upgrade can ask for this job (request(): migration 0002 does when the config has Gemini
CLI on, which this release reads as agy): it leaves /var/lib/tinyguy/agents-apply.pending, and
setup/base.sh, at the end of the upgrade (as root, with the new release's code), starts the
job with `start-pending`, the same way the Agents tab's Save does, once the machine-wide
agents are in place.

The daily timer (tinyguy-upgrade.service: upgrade.py auto, after Tiny Guy's own upgrade
step) runs `daily`: the version check, and with [agents] auto_update = true, the newest
published version of each agent that has a newer one, installed by this job in the
timer's own process.

    python3 -m tinyguy.agentjob run [--kind apply|update] | daily | status | start-pending [--check]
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
PENDING = Path(os.environ.get("TINYGUY_AGENTS_PENDING", "/var/lib/tinyguy/agents-apply.pending"))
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
    """Is a unit that runs this job active: its own (started by the account helper), or the
    daily timer's (tinyguy-upgrade.service, with [agents] auto_update)? `is-active` with
    several units answers 0 when at least one is."""
    import subprocess
    return subprocess.run(["systemctl", "is-active", "--quiet", UNIT + ".service", "tinyguy-upgrade.service"],
                          check=False).returncode == 0


def running(path: Path | None = None, active=unit_active) -> bool:
    return bool(read_state(path).get("running")) and active()


def person(helper, u, c: cfg.Config, say) -> int:
    """One person's agents: Grok Build installed or removed, and their plugins' files.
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


def request(reason: str, path: Path | None = None) -> None:
    """Ask for the job at the end of this upgrade (setup/base.sh runs start-pending)."""
    path = path or PENDING
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(reason.strip()[:200] + "\n")
    os.chmod(path, 0o644)


def start_unit(kind: str = "apply", state: Path | None = None, runner=None) -> str:
    """Start the job as its own transient unit (as the account helper's Save does). Returns
    "" when it started, or why it didn't."""
    import subprocess
    runner = runner or subprocess.run
    write_state({"running": True, "kind": kind, "started": int(time.time()), "finished": 0, "error": "",
                 "output": ""}, state)
    cmd = ["systemd-run", "--quiet", "--collect", f"--unit={UNIT}", "--property=TimeoutStartSec=3600",
           f"--setenv=PYTHONPATH={cfg.REPO_ROOT / 'lib'}", "/usr/bin/python3", "-m", "tinyguy.agentjob", "run",
           "--kind", kind]
    r = runner(cmd, capture_output=True, text=True, timeout=30, check=False)
    if r.returncode:
        why = (r.stderr.strip().splitlines() or ["?"])[-1][:200]
        write_state({"running": False, "kind": kind, "finished": int(time.time()),
                     "error": f"couldn't start: {why}", "output": ""}, state)
        return why
    return ""


def start_pending(check: bool = False, path: Path | None = None, state: Path | None = None,
                  active=None, runner=None, say=print) -> int:
    """setup/base.sh's step: when an upgrade asked for the job (request()), start it, unless
    it is running already. Returns 1 when it didn't start."""
    path = path or PENDING
    try:
        reason = path.read_text().strip()
    except OSError:
        return 0
    if check:
        say(f"would install the turned-on agents for each person ({reason})")
        return 0
    if running(state, active=active or unit_active):
        say(f"the agents job is running already ({reason}); it installs the turned-on agents")
        path.unlink(missing_ok=True)
        return 0
    why = start_unit("apply", state, runner)
    if why:
        say(f"NOT OK: the agents job didn't start: {why}")
        return 1
    path.unlink(missing_ok=True)
    say(f"started installing the turned-on agents for each person ({reason}; System settings → Agents shows it)")
    return 0


def run(helper=None, c: cfg.Config | None = None, state: Path | None = None, kind: str = "apply",
        recheck: bool = True) -> dict:
    """The job (as root). <helper> is the account helper (provision.Helper)."""
    from . import provision
    helper = helper or provision.Helper()
    c = c or cfg.load()
    st = {"running": True, "kind": kind, "started": int(time.time()), "finished": 0, "error": "", "output": "",
          "installed": {}}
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
    for a in ag.turned_on(c):
        if a.install == "machine":
            st["installed"][a.id] = "" if getattr(helper, "dry_run", False) else ag.npm_installed_version(a)
        elif a.id != "claude":
            st["installed"][a.id] = ag.wanted(a, c)
    if recheck and not getattr(helper, "dry_run", False):
        try:
            ag.check_versions(helper, c, fetch=getattr(helper, "fetch_latest", None),
                              path=getattr(helper, "agents_versions", None))
        except Exception as e:  # noqa: BLE001  (the install itself is done; the check runs again daily)
            say(f"Version check didn't run: {str(e)[:300]}")
    st.update(running=False, finished=int(time.time()), output="\n".join(lines)[-OUTPUT_TAIL:],
              error="" if not failed else f"{failed} step(s) didn't work; the NOT OK lines say which")
    write_state(st, state)
    return st


def daily(helper=None, c: cfg.Config | None = None, say=print) -> dict:
    """The daily timer's agents step (upgrade.py auto, after Tiny Guy's upgrade step): check
    the versions; with [agents] auto_update = true, install the newer ones (the job, here).
    Returns the version check."""
    from . import provision
    helper = helper or provision.Helper()
    c = c or cfg.load()
    st = ag.check_versions(helper, c, fetch=getattr(helper, "fetch_latest", None),
                           path=getattr(helper, "agents_versions", None))
    newer = ag.updates_available(st)
    say("agents: " + (", ".join(f"{i} {st['agents'][i]['latest']} available" for i in newer) or "up to date"))
    if c.agents.auto_update and newer:
        job = helper.auto_update_agents(st, say)
        if job is not None:
            say("agents: " + (job["error"] or "installed " + ", ".join(f"{k} {v}" for k, v in job["installed"].items())))
    return st


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="tinyguy-agentjob")
    ap.add_argument("what", choices=["run", "daily", "status", "start-pending"])
    ap.add_argument("--kind", choices=["apply", "update"], default="apply")
    ap.add_argument("--check", action="store_true")
    a = ap.parse_args(argv)
    if a.what == "status":
        print(json.dumps(read_state(), indent=1))
        return 0
    if a.what == "start-pending" and a.check:
        return start_pending(check=True)
    if os.geteuid() != 0:
        print(f"agentjob {a.what} is for root (the account helper and the daily timer start it)", file=sys.stderr)
        return 2
    if a.what == "daily":
        daily()
        return 0
    if a.what == "start-pending":
        return start_pending()
    return 0 if not run(kind=a.kind)["error"] else 1


if __name__ == "__main__":
    sys.exit(main())
