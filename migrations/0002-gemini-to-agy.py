"""Gemini CLI out, agy (Antigravity CLI) in its place: since June 18, 2026 Gemini CLI doesn't
serve personal Google accounts (Google AI Pro and Ultra); Antigravity CLI (`agy`) is Google's
tool for them
(https://developers.googleblog.com/an-important-update-transitioning-gemini-cli-to-antigravity-cli/).

This migration doesn't change /etc/tinyguy/config.toml. Until the upgrade has worked, the
config keeps `[agents] gemini` and `gemini_version`, which this release reads as agy (gemini
= true is agy on) and the release before it still loads, so a rollback to that release finds
a config it knows. install.sh's last step, once every other step has worked, renames them
(`python3 -m tinyguy.config migrate-agents`). What this migration does is safe if the
previous release comes back:

- The machine-wide npm package @google/gemini-cli (installed as root under /usr/local) is
  uninstalled. (A rollback's setup/base.sh installs it again; this release's base.sh removes
  it whenever it is there: agents.RETIRED_NPM.)
- In each person's home folder, as the person: only what Tiny Guy wrote under ~/.gemini is
  removed. That is the update-settings record ~/.gemini/tinyguy-update-settings.json and
  the keys it lists in ~/.gemini/settings.json (when they still hold Tiny Guy's value,
  false), and the plugins' files under ~/.gemini/commands that carry a plugin's marker line.
  Everything else in ~/.gemini (Gemini CLI's sign-in, settings, history, GEMINI.md) stays.
- When the config has Gemini CLI on (agy, for this release), the agents job is requested
  (agentjob.request): setup/base.sh starts it at the end of the upgrade, and it installs
  agy for each person, as Save on the Agents tab does.

Safe to run twice; on a machine that never had Gemini CLI it changes nothing.
"""
from __future__ import annotations

import json
import os
import sys
import tomllib
from pathlib import Path

NPM_PACKAGE = "@google/gemini-cli"
# Where earlier releases wrote the plugins' command files for Gemini CLI (under ~).
OLD_COMMANDS = ".gemini/commands/"
# Run as the person (as_user, `python3 -I -c`): the update-settings part of what earlier
# releases' agents.u_update_settings removed when Gemini CLI was turned off. Prints a JSON
# list of what it changed.
SETTINGS_SCRIPT = r'''
import json, os, sys
home = sys.argv[1]
p = os.path.join(home, ".gemini", "settings.json")
rec = os.path.join(home, ".gemini", "tinyguy-update-settings.json")
keys = ("enableAutoUpdate", "enableAutoUpdateNotification")
done = []
if os.path.islink(p) or os.path.islink(rec) or not os.path.isfile(rec):
    print(json.dumps(done)); sys.exit(0)
try:
    with open(rec) as fh:
        record = json.load(fh)
    record = record if isinstance(record, dict) else {}
except (OSError, ValueError):
    record = {}
ours = [k for k in record.get("set", []) if k in keys]
try:
    with open(p) as fh:
        settings = json.load(fh)
    existed = True
except FileNotFoundError:
    settings, existed = {}, False
except (OSError, ValueError):
    print(json.dumps(done)); sys.exit(0)
general = settings.get("general", {}) if isinstance(settings, dict) else None
if existed and isinstance(general, dict):
    changed = False
    for k in ours:
        if general.get(k) is False:
            del general[k]
            changed = True
    if "general" in settings and not general and record.get("created_general"):
        del settings["general"]
        changed = True
    if not settings and record.get("created_file"):
        os.unlink(p)
        done.append("~/.gemini/settings.json (removed: Tiny Guy had made it)")
    elif changed:
        mode = os.stat(p).st_mode & 0o777
        tmp = p + ".tinyguy-migrating"
        with open(tmp, "w") as fh:
            fh.write(json.dumps(settings, indent=2) + "\n")
        os.chmod(tmp, mode)
        os.replace(tmp, p)
        done.append("Tiny Guy's keys in ~/.gemini/settings.json")
os.unlink(rec)
done.append("~/.gemini/tinyguy-update-settings.json")
print(json.dumps(done))
'''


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
    from tinyguy import agentjob
    from tinyguy import agents as ag
    from tinyguy import config as cfg
    from tinyguy import pluginapply as pa
    from tinyguy import plugins as pl
    from tinyguy import provision
    from tinyguy import users as usr

    notes = []
    path = cfg.MACHINE_CONFIG
    agy_on = False
    if path.is_file():
        try:
            agents = cfg.parse_agents(tomllib.loads(path.read_text()).get("agents"))
            agy_on = agents.agy and "gemini" in agents.legacy
        except (OSError, cfg.ConfigError, tomllib.TOMLDecodeError) as e:
            notes.append(f"{path} not read ({e})")
    notes.append(_npm_uninstall(ag, ctx["log"]))
    notes.append(_homes(ctx, ag, pa, pl, provision, usr))
    if agy_on:
        agentjob.request("migration 0002: agy (Antigravity CLI) in place of Gemini CLI")
        notes.append("[agents] gemini = true is agy for this release: the agents job installs agy for each "
                     "person at the end of the upgrade, and install.sh renames the key")
    return "; ".join(notes)


def _npm_uninstall(ag, log) -> str:
    """@google/gemini-cli, installed for the whole machine by earlier releases."""
    import shutil
    import subprocess
    prefix = ag.NPM_PREFIX
    if not (prefix / "lib" / "node_modules" / NPM_PACKAGE).exists():
        return f"no {NPM_PACKAGE} installed"
    if not shutil.which("npm"):
        return f"NOT OK: {NPM_PACKAGE} is in {prefix}/lib/node_modules, and npm isn't there to remove it"
    r = subprocess.run(["npm", "uninstall", "--global", "--prefix", str(prefix), NPM_PACKAGE],
                       capture_output=True, text=True, timeout=600, check=False)
    if r.returncode:
        last = " | ".join((r.stderr or r.stdout).strip().splitlines()[-3:])[:300]
        log(f"  npm uninstall {NPM_PACKAGE}: {last}")
        return f"NOT OK: {NPM_PACKAGE} wasn't uninstalled (npm uninstall --global --prefix {prefix} {NPM_PACKAGE})"
    return f"uninstalled {NPM_PACKAGE}"


def _homes(ctx, ag, pa, pl, provision, usr) -> str:
    """Tiny Guy's files under each person's ~/.gemini, removed as the person."""
    st = pl.read_state_or_empty()
    marked = {pid: sorted(p for p in paths if p.startswith(OLD_COMMANDS))
              for pid, paths in (st.get("agent_paths") or {}).items()}
    marked = {pid: paths for pid, paths in marked.items() if paths}
    settings = files = 0
    for u in usr.Registry.load().users:
        if u.status != "active" or not provision.account_exists(u.unix):
            continue
        home = str(provision.Helper._home(u))
        r = provision.as_user(u.unix, ["python3", "-I", "-c", SETTINGS_SCRIPT, home], timeout=60)
        try:
            done = json.loads(r.stdout) if r.returncode == 0 else None
        except ValueError:
            done = None
        if done is None:
            ctx["log"](f"  {u.login}: Tiny Guy's Gemini CLI update settings weren't removed: "
                       + ((r.stderr or r.stdout).strip().splitlines() or ["no answer"])[-1][:200])
        else:
            settings += bool(done)
        for pid, paths in marked.items():
            try:
                res = provision.run_as(u.unix, ag.u_sync_marked, home, {}, paths, pa.mark_lines(pid), [],
                                       timeout=30)
                files += len(res["removed"])
            except (provision.AsUserError, provision.Refused) as e:
                ctx["log"](f"  {u.login}: the {pid} plugin's Gemini CLI files weren't removed: {e}")
    return (f"removed Tiny Guy's Gemini CLI update settings for {settings} person(s) and {files} plugin file(s) "
            f"under ~/.gemini/commands; the rest of each ~/.gemini stays")


if __name__ == "__main__" and sys.argv[1:2] == ["--child"]:      # run(): the work, in its own process
    try:
        print(_work({"repo": sys.argv[2], "log": lambda line: print(line, file=sys.stderr)}))
    except Exception as e:  # noqa: BLE001  (its message is the error run() reports)
        print(str(e) or type(e).__name__, file=sys.stderr)
        sys.exit(1)
