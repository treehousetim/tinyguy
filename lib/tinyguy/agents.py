"""The coding agents a person can run in a copy's agent terminal, and the files Tiny Guy
installs for them.

Claude Code is always installed (per person, by the root helper's ensure_claude), and
updates itself. The others are turned on in [agents] in /etc/tinyguy/config.toml (the
System page's Agents tab): Gemini CLI and Codex CLI are installed for the whole machine
with npm, as root; Grok Build is installed per person, as the person, with xAI's
installer script.

Which version of each: the one pinned below, or the one an admin chose with the Agents
tab's Update (`[agents] gemini_version = "0.73.0"`), whichever is newer (wanted()). So a
later Tiny Guy release with an older pin leaves a machine on the version its admin chose,
and one with a newer pin moves it up.

Versions: check_versions() (the daily timer, through upgrade.py auto, and the Agents
tab's Check now) writes /var/lib/tinyguy/agents-versions.json (mode 644, no secrets):
each agent's installed version (each person's, for Claude Code and Grok Build) and the
newest published one, from the source each one's own installer reads (LATEST_URLS).

Each agent's own update check is turned off for each person while the agent is on
(UPDATE_SETTINGS), because Tiny Guy installs their versions: Gemini CLI's
general.enableAutoUpdate and general.enableAutoUpdateNotification in
~/.gemini/settings.json, Codex CLI's check_for_update_on_startup in ~/.codex/config.toml,
Grok Build's [cli] auto_update in ~/.grok/config.toml. They are merged into the person's
file, as the person, and recorded (a marker comment in a TOML file, a record file beside
settings.json), so turning the agent off removes exactly those settings. Claude Code's
own updater is left as it is.

A copy's (or group's) agent terminal is its tmux session, claude-<name>, with one window
per agent, named by the agent's id (bin/agent-window, bin/claude-shell).

With `[agents] messaging = true`, each person's turned-on agents get a skill and the /tell
and /ask commands, which describe tg-tell, tg-ask, tg-reply and tg-read
(lib/tinyguy/tell.py). Every file written for that carries the MARK line, so turning
messaging (or an agent) off removes exactly those files. They are written in the person's
home folder, as the person (run_as), never in a repository.

    python3 -m tinyguy.agents check <agent>     is it known and turned on (bin/claude-term)
    python3 -m tinyguy.agents command <agent>   its window's command, one word per line
    python3 -m tinyguy.agents signin <agent>    the shell command for its sign-in window
    python3 -m tinyguy.agents machine [--check] install / remove the machine-wide ones (root)
"""
from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
import time
import urllib.error
import urllib.request
from dataclasses import dataclass
from pathlib import Path

from . import config as cfg


@dataclass(frozen=True)
class Agent:
    id: str
    label: str
    command: tuple[str, ...]        # the window's command (bin/claude-shell runs it)
    install: str                    # "person" (in the person's home) or "machine" (npm, as root)
    package: str                    # npm package (machine) or "" (person)
    version: str                    # the pinned version ("" for Claude Code: its own updater)
    signin: str                     # the sign-in command, typed in the person's home terminal
    signin_note: str                # what the sign-in asks for
    needs: str                      # what a person needs to use it
    creds: tuple[str, ...]          # files under ~ whose presence means "signed in"
    key_files: tuple[tuple[str, str], ...]   # (file under ~, variable): an API key set there
    instructions: str               # its instructions file under ~
    remote_control: bool
    untested: bool                  # not yet used with real accounts
    env: tuple[tuple[str, str], ...] = ()     # set in its window (and its sign-in window)


AGENTS: dict[str, Agent] = {a.id: a for a in (
    Agent("claude", "Claude Code", ("claude",), "person", "", "",
          "claude", "In Claude, type /login and follow the link.",
          "A Claude subscription (Pro or Max) or an Anthropic Console account.",
          (".claude/.credentials.json",), (), ".claude/CLAUDE.md", True, False),
    Agent("gemini", "Gemini CLI", ("gemini",), "machine", "@google/gemini-cli", "0.72.0",
          "gemini", "Choose Sign in with Google; open the link it prints and paste the code back.",
          "A Google account (a free tier exists), or a Gemini API key.",
          (".gemini/oauth_creds.json",), ((".gemini/.env", "GEMINI_API_KEY"),), ".gemini/GEMINI.md", False, True,
          (("NO_BROWSER", "true"),)),
    Agent("codex", "Codex CLI", ("codex",), "machine", "@openai/codex", "0.174.0",
          "codex login --device-auth", "Open the link it prints and enter the code it shows.",
          "A ChatGPT plan that includes Codex, or an OpenAI API key.",
          (".codex/auth.json",), (), ".codex/AGENTS.md", False, True),
    Agent("grok", "Grok Build", ("grok",), "person", "", "1.0.104",
          "grok login --device-auth", "Open the link it prints and enter the code it shows.",
          "An xAI account with Grok Build access, or an xAI API key.",
          (".grok/auth.json",), ((".grok/config.toml", "api_key"),), ".grok/AGENTS.md", False, True),
)}
ORDER = tuple(AGENTS)
OPTIONAL = ("gemini", "codex", "grok")
ID_RE = re.compile(r"^[a-z]{1,20}$")

GROK_INSTALLER = "https://x.ai/cli/install.sh"
NPM_PREFIX = Path(os.environ.get("TINYGUY_NPM_PREFIX", "/usr/local"))
VERSIONS = Path(os.environ.get("TINYGUY_AGENTS_VERSIONS", "/var/lib/tinyguy/agents-versions.json"))
VERSION_RE = cfg.AGENT_VERSION_RE
# Where each agent's newest published version is read: the source its own installer uses.
# npm's registry for Gemini CLI and Codex CLI; the file Claude Code's installer
# (claude.ai/install.sh) reads; the channel file Grok Build's installer (x.ai/cli/install.sh)
# reads, then its fallback host.
LATEST_URLS: dict[str, tuple[str, ...]] = {
    "claude": ("https://downloads.claude.ai/claude-code-releases/latest",),
    "gemini": ("https://registry.npmjs.org/@google/gemini-cli/latest",),
    "codex": ("https://registry.npmjs.org/@openai/codex/latest",),
    "grok": ("https://x.ai/cli/stable", "https://storage.googleapis.com/grok-build-public-artifacts/cli/stable"),
}


def turned_on(c: cfg.Config) -> list[Agent]:
    """The agents turned on on this machine, Claude Code first."""
    return [a for a in AGENTS.values() if c.agents.on(a.id)]


def public(a: Agent, on: bool) -> dict:
    """What the dashboard shows of an agent."""
    return {"id": a.id, "label": a.label, "on": on, "install": a.install, "version": a.version,
            "needs": a.needs, "remote_control": a.remote_control, "untested": a.untested,
            "always": a.id == "claude"}


# ------------------------------------------------------------------ versions
def version_key(v: str) -> tuple:
    """A sort key for a version: numbers compared as numbers, a release after its
    pre-releases (1.2.3-beta.1 < 1.2.3). Anything that isn't a version sorts first."""
    m = re.fullmatch(r"(\d+)\.(\d+)\.(\d+)(?:-(.+))?", v or "")
    if not m:
        return (-1,)
    pre = () if m[4] is None else tuple((0, int(p), "") if p.isdigit() else (1, 0, p) for p in m[4].split("."))
    return (int(m[1]), int(m[2]), int(m[3]), 0 if pre else 1, pre)


def newer(a: str, b: str) -> bool:
    """Is version <a> newer than <b>?"""
    return version_key(a) > version_key(b)


def wanted(a: Agent, c: cfg.Config) -> str:
    """The version Tiny Guy installs of <a> on this machine: the version an admin chose
    ([agents] <id>_version) or the one pinned in this file, whichever is newer. "" for
    Claude Code, which updates itself."""
    if a.id == "claude":
        return ""
    chosen = c.agents.version(a.id)
    return chosen if chosen and newer(chosen, a.version) else a.version


def find_version(text: str) -> str:
    """The first version in a program's --version output ("" when there is none)."""
    m = re.search(r"\b\d+\.\d+\.\d+(?:-[0-9A-Za-z][0-9A-Za-z._]*)?", text or "")
    return m[0] if m and VERSION_RE.fullmatch(m[0]) else ""


def fetch_latest(a: Agent, opener=urllib.request.urlopen) -> str:
    """The newest published version of <a>, from LATEST_URLS (the first that answers).
    Raises ValueError when none gives a version."""
    why = "no source"
    for url in LATEST_URLS[a.id]:
        req = urllib.request.Request(url, headers={"User-Agent": "tinyguy-agents", "Accept": "application/json, text/plain"})
        try:
            with opener(req, timeout=20) as r:
                body = r.read(65536).decode("utf-8", "replace")
        except (OSError, urllib.error.URLError) as e:
            why = f"{url}: {getattr(e, 'reason', e)}"
            continue
        if url.startswith("https://registry.npmjs.org/"):
            try:
                v = str(json.loads(body).get("version", ""))
            except (ValueError, AttributeError):
                v = ""
        else:
            v = (body.strip().splitlines() or [""])[0].strip()
        if VERSION_RE.fullmatch(v):
            return v
        why = f"{url} didn't give a version"
    raise ValueError(why)


def read_versions(path: Path | None = None) -> dict:
    try:
        d = json.loads((path or VERSIONS).read_text())
        return d if isinstance(d, dict) else {}
    except (OSError, ValueError):
        return {}


def write_versions(d: dict, path: Path | None = None) -> None:
    path = path or VERSIONS
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(d, indent=1))
    os.chmod(tmp, 0o644)
    os.replace(tmp, path)


def updates_available(state: dict) -> list[str]:
    """The turned-on agents (besides Claude Code) with a newer published version, from a
    check_versions() result."""
    return [i for i in OPTIONAL if ((state.get("agents") or {}).get(i) or {}).get("update")]


def check_versions(helper=None, c: cfg.Config | None = None, fetch=None, path: Path | None = None,
                   prefix: Path | None = None) -> dict:
    """Each agent's installed and newest published version, kept in VERSIONS (as root:
    the people's versions are read as each of them, through <helper>, the account helper).

    For each agent: on, pinned, chosen, wanted, latest, error; installed (Gemini CLI,
    Codex CLI: the machine's) or people ({login: version}: Claude Code, Grok Build); and
    update: a newer published version than the one installed (never for Claude Code)."""
    if helper is None:
        from . import provision
        helper = provision.Helper()
    c = c or cfg.load()
    fetch = fetch or fetch_latest
    people = helper.agents_people_versions(c)
    out: dict = {"checked": int(time.time()), "auto_update": c.agents.auto_update, "agents": {}}
    for a in AGENTS.values():
        on = c.agents.on(a.id)
        d: dict = {"label": a.label, "on": on, "pinned": a.version, "chosen": c.agents.version(a.id),
                   "wanted": wanted(a, c), "latest": "", "error": "", "update": False}
        if on:
            try:
                d["latest"] = fetch(a)
            except (OSError, ValueError) as e:
                d["error"] = str(e)[:200]
        if a.install == "machine":
            d["installed"] = npm_installed_version(a, prefix)
            current = d["installed"] or d["wanted"]
        else:
            d["people"] = {login: v.get(a.id, "") for login, v in sorted(people.items())} if on else {}
            have = sorted((v for v in d["people"].values() if v), key=version_key)
            d["installed"] = have[0] if have else ""
            current = d["installed"] or d["wanted"]
        d["update"] = bool(on and a.id != "claude" and d["latest"] and newer(d["latest"], current))
        out["agents"][a.id] = d
    write_versions(out, path)
    return out


# ------------------------------------------------------------------ machine-wide (npm, root)
def npm_installed_version(a: Agent, prefix: Path | None = None) -> str:
    """The installed version of a machine-wide agent ("" when it isn't installed)."""
    if a.install != "machine":
        return ""
    f = (prefix or NPM_PREFIX) / "lib" / "node_modules" / a.package / "package.json"
    try:
        return str(json.loads(f.read_text()).get("version", ""))
    except (OSError, ValueError):
        return ""


def machine_plan(c: cfg.Config, prefix: Path | None = None) -> list[tuple[Agent, str]]:
    """What `machine` does: ("install", "remove" or "") for each machine-wide agent."""
    out = []
    for a in AGENTS.values():
        if a.install != "machine":
            continue
        have = npm_installed_version(a, prefix)
        if c.agents.on(a.id):
            out.append((a, "" if have == wanted(a, c) else "install"))
        else:
            out.append((a, "remove" if have else ""))
    return out


def npm_args(a: Agent, action: str, prefix: Path | None = None, version: str = "") -> list[str]:
    """npm's arguments: install <a> at <version> (default: the pinned one), or remove it."""
    p = str(prefix or NPM_PREFIX)
    if action == "install":
        v = version or a.version
        if not VERSION_RE.fullmatch(v):
            raise ValueError(f"{v!r} isn't a version")
        return ["npm", "install", "--global", "--prefix", p, "--no-fund", "--no-audit", f"{a.package}@{v}"]
    return ["npm", "uninstall", "--global", "--prefix", p, a.package]


def machine(c: cfg.Config, check: bool = False, say=print) -> int:
    """Install the turned-on machine-wide agents at their wanted versions (wanted()) and
    remove the turned-off ones. Returns the number that failed."""
    failed = 0
    for a, action in machine_plan(c):
        if not action:
            have = npm_installed_version(a)
            say(f"ok {a.label} {have}" if have else f"ok {a.label} (off)")
            continue
        v = wanted(a, c)
        if check:
            say(f"would {action} {a.label}" + (f" {v}" if action == "install" else ""))
            continue
        r = subprocess.run(npm_args(a, action, version=v), capture_output=True, text=True, timeout=900, check=False)
        if r.returncode:
            failed += 1
            last = (r.stderr or r.stdout).strip().splitlines()[-3:]
            say(f"NOT OK: {a.label} didn't {action}: {' | '.join(last)[:400]}")
        else:
            say(f"{'installed' if action == 'install' else 'removed'} {a.label}"
                + (f" {v}" if action == "install" else ""))
    return failed


# ------------------------------------------------------------------ per person (as the person)
def grok_install_script(version: str) -> str:
    """Grok Build's installer, run as the person (as_user). It downloads that release
    into ~/.grok, links grok into ~/.grok/bin and ~/.local/bin, and adds ~/.grok/bin to
    PATH in ~/.bashrc."""
    if not VERSION_RE.fullmatch(version):
        raise ValueError(f"{version!r} isn't a version")
    return f"curl -fsSL {GROK_INSTALLER} | bash -s {version}"


# Removing Grok Build: what its installer added, except the person's settings and sign-in
# (~/.grok/config.toml, its credentials), which stay for when it is turned on again.
GROK_REMOVE = r"""
set -u
rm -rf "$HOME/.grok/bin" "$HOME/.grok/downloads" "$HOME/.grok/completions"
rm -f "$HOME/.config/fish/completions/grok.fish"
for n in grok agent; do
  l="$HOME/.local/bin/$n"
  if [ -L "$l" ]; then case $(readlink "$l") in *"/.grok/"*) rm -f "$l" ;; esac; fi
done
rc="$HOME/.bashrc"
if [ -f "$rc" ] && grep -qF '# >>> grok installer >>>' "$rc"; then
  sed -i '/^# >>> grok installer >>>$/,/^# <<< grok installer <<<$/d' "$rc"
fi
exit 0
"""


def u_signed_in(home: str, ids: list[str]) -> dict:
    """Run as the person: for each agent, is it signed in? A credentials file exists, or
    an API key is set in its settings file."""
    out = {}
    for i in ids:
        a = AGENTS.get(i)
        if a is None:
            continue
        yes = any(os.path.isfile(os.path.join(home, f)) for f in a.creds)
        for f, var in a.key_files:
            if yes:
                break
            try:
                text = Path(home, f).read_text(errors="replace")
            except OSError:
                continue
            yes = bool(re.search(rf"^\s*(export\s+)?{re.escape(var)}\s*=\s*\S", text, re.M))
        out[i] = yes
    return out


# ------------------------------------------------------------------ the agents' own update checks
# Tiny Guy installs these agents' versions, so each one's own update check is turned off
# for each person while the agent is on. What is written, by agent:
#   gemini: ~/.gemini/settings.json, general.enableAutoUpdate and
#           general.enableAutoUpdateNotification = false (Gemini CLI's settings reference);
#           recorded in ~/.gemini/tinyguy-update-settings.json (JSON has no comments).
#   codex:  ~/.codex/config.toml, check_for_update_on_startup = false (a root key: Codex's
#           configuration reference); recorded by UPDATE_MARK on the line above it.
#   grok:   ~/.grok/config.toml, [cli] auto_update = false (Grok Build's settings
#           reference); recorded by UPDATE_MARK on the line above it (and above [cli] when
#           Tiny Guy added that table).
# A setting the person wrote themselves (no record) is left as it is.
UPDATE_MARK = "# tinyguy:agent-updates: the next line was written by Tiny Guy; it is removed when this agent is turned off."
GEMINI_SETTINGS = ".gemini/settings.json"
GEMINI_RECORD = ".gemini/tinyguy-update-settings.json"
GEMINI_KEYS = ("enableAutoUpdate", "enableAutoUpdateNotification")       # under "general"
TOML_SETTINGS = {"codex": (".codex/config.toml", "", "check_for_update_on_startup"),
                 "grok": (".grok/config.toml", "cli", "auto_update")}
UPDATE_SETTINGS = {"gemini": f"~/{GEMINI_SETTINGS}: general.enableAutoUpdate, general.enableAutoUpdateNotification",
                   "codex": "~/.codex/config.toml: check_for_update_on_startup",
                   "grok": "~/.grok/config.toml: [cli] auto_update"}


def _write_as_is(p: Path, text: str, mode: int = 0o600) -> None:
    """Write <text> to <p> (in the person's home, as them) through a temporary file, keeping
    the file's mode when it exists."""
    import tempfile
    try:
        mode = p.stat().st_mode & 0o777
    except OSError:
        pass
    p.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=p.parent, prefix=f".{p.name}.")
    try:
        with os.fdopen(fd, "w") as fh:
            fh.write(text)
        os.chmod(tmp, mode)
        os.replace(tmp, p)
    except BaseException:
        os.unlink(tmp)
        raise


def toml_update_off(text: str, table: str, key: str) -> str | None:
    """<text> (a TOML file) with `<key> = false` added in [<table>] ("" = the root), each
    added line under an UPDATE_MARK line. Unchanged when it is there already (ours or the
    person's). None when the file isn't valid TOML, or the key can't be added safely."""
    import tomllib
    try:
        data = tomllib.loads(text)
    except tomllib.TOMLDecodeError:
        return None
    holder = data if not table else data.get(table)
    if holder is not None and not isinstance(holder, dict):
        return None
    if holder is not None and key in holder:
        return text
    lines = cfg._toml_lines(text)
    out = [line for line, _ in lines]
    if out and not out[-1].endswith("\n"):
        out[-1] += "\n"
    add = [UPDATE_MARK + "\n", f"{key} = false\n"]
    if not table:
        at = next((i for i, (_, kind) in enumerate(lines) if kind.startswith("header:") or kind == "array"), len(lines))
        while at > 0 and lines[at - 1][1] == "comment" and lines[at - 1][0].strip() != UPDATE_MARK:
            at -= 1                  # a table's own comment stays with it
        out[at:at] = add + (["\n"] if at < len(lines) else [])
    else:
        at = next((i for i, (_, kind) in enumerate(lines) if kind == f"header:{table}"), None)
        if at is None:
            if holder is not None:
                return None          # set some other way (a dotted key, an inline table)
            out += (["\n"] if out and out[-1].strip() else []) + [UPDATE_MARK + "\n", f"[{table}]\n"] + add
        else:
            out[at + 1:at + 1] = add
    new = "".join(out)
    try:
        d2 = tomllib.loads(new)
    except tomllib.TOMLDecodeError:
        return None
    if ((d2 if not table else d2.get(table, {})).get(key)) is not False:
        return None
    return new


def toml_update_remove(text: str, table: str, key: str) -> str:
    """<text> without what toml_update_off added: each UPDATE_MARK line and the line under
    it, when that line is still `<key> = false` (or the [<table>] header, which is removed
    only when nothing else is left in that table)."""
    import tomllib
    lines = text.splitlines(keepends=True)
    out: list[str] = []
    i = 0
    while i < len(lines):
        line = lines[i]
        nxt = lines[i + 1].strip() if i + 1 < len(lines) else ""
        if line.strip() == UPDATE_MARK and re.fullmatch(rf"{re.escape(key)}\s*=\s*false", nxt):
            i += 2
            # the blank line added after it, when there is one before it too (or nothing)
            if i < len(lines) and not lines[i].strip() and (not out or not out[-1].strip()):
                i += 1
            continue
        if line.strip() == UPDATE_MARK and table and nxt == f"[{table}]":
            rest = []
            for later in lines[i + 2:]:
                s = later.strip()
                if s.startswith("["):
                    break
                rest.append(s)
            ours_only = all(not s or s.startswith("#") or re.fullmatch(rf"{re.escape(key)}\s*=\s*false", s)
                            for s in rest)
            if ours_only:
                i += 2
                continue
            i += 1                  # their keys are in it: the header stays, the mark goes
            continue
        out.append(line)
        i += 1
    while len(out) > 1 and not out[-1].strip() and not out[-2].strip():
        out.pop()
    new = "".join(out)
    try:
        tomllib.loads(new)
    except tomllib.TOMLDecodeError:
        return text
    return new


def u_update_settings(home: str, on_ids: list) -> dict:
    """Run as the person: turn off the own update check of each agent in <on_ids> (of
    gemini, codex, grok), and remove what Tiny Guy wrote for the others. Returns
    {"written": [...], "removed": [...], "kept": [...]} (kept: a file left as it is,
    because it is a link, isn't valid, or the person set the value themselves)."""
    res: dict[str, list] = {"written": [], "removed": [], "kept": []}
    root = Path(home)
    for aid, (rel, table, key) in TOML_SETTINGS.items():
        p = root / rel
        if p.is_symlink():
            res["kept"].append(rel)
            continue
        try:
            text = p.read_text()
        except FileNotFoundError:
            text = None
        except OSError:
            res["kept"].append(rel)
            continue
        if aid in on_ids:
            new = toml_update_off(text or "", table, key)
            if new is None:
                res["kept"].append(rel)
            elif new != (text or ""):
                _write_as_is(p, new)
                res["written"].append(rel)
            elif UPDATE_MARK not in (text or ""):
                res["kept"].append(rel)       # their own setting
        elif text is not None and UPDATE_MARK in text:
            new = toml_update_remove(text, table, key)
            if new != text:
                _write_as_is(p, new)
                res["removed"].append(rel)
    # Gemini CLI: settings.json, and the record of what was set in it.
    p, rec = root / GEMINI_SETTINGS, root / GEMINI_RECORD
    if p.is_symlink() or rec.is_symlink():
        res["kept"].append(GEMINI_SETTINGS)
        return res
    try:
        record = json.loads(rec.read_text())
        record = record if isinstance(record, dict) else {}
    except (OSError, ValueError):
        record = {}
    try:
        settings = json.loads(p.read_text())
        existed = True
    except FileNotFoundError:
        settings, existed = {}, False
    except (OSError, ValueError):
        res["kept"].append(GEMINI_SETTINGS)
        return res
    general = settings.get("general", {}) if isinstance(settings, dict) else None
    if not isinstance(general, dict):
        res["kept"].append(GEMINI_SETTINGS)
        return res
    ours = [k for k in record.get("set", []) if k in GEMINI_KEYS]
    if "gemini" in on_ids:
        changed = False
        for k in GEMINI_KEYS:
            if k in general and k not in ours:
                continue                                   # their own value
            if general.get(k) is not False:
                general[k] = False
                changed = True
            if k not in ours:
                ours.append(k)
        if not ours:
            res["kept"].append(GEMINI_SETTINGS)
            return res
        if changed:
            new_record = {"note": "Written by Tiny Guy: the settings it set in settings.json, removed when Gemini CLI is turned off.",
                          "set": ours, "created_general": bool(record.get("created_general")) or "general" not in settings,
                          "created_file": bool(record.get("created_file")) or not existed}
            settings["general"] = general
            _write_as_is(rec, json.dumps(new_record, indent=2) + "\n")
            _write_as_is(p, json.dumps(settings, indent=2) + "\n")
            res["written"].append(GEMINI_SETTINGS)
        elif not rec.exists():
            _write_as_is(rec, json.dumps({"set": ours}, indent=2) + "\n")
    elif ours or rec.exists():
        for k in ours:
            if general.get(k) is False:
                del general[k]
        if "general" in settings and not general and record.get("created_general"):
            del settings["general"]
        if existed:
            if not settings and record.get("created_file"):
                p.unlink()
            else:
                settings_text = json.dumps(settings, indent=2) + "\n"
                _write_as_is(p, settings_text)
        rec.unlink(missing_ok=True)
        res["removed"].append(GEMINI_SETTINGS)
    return res


# ------------------------------------------------------------------ messaging files
MARK = "tinyguy:messaging"      # in every file written for messaging; only those are removed
SKILL = "tinyguy-messaging"


def _skill(others: str) -> str:
    return f"""---
name: {SKILL}
description: Messages between the coding agents in this Tiny Guy agent terminal. Load it when a message in your window starts with "[from <agent>" (another agent's request; it says how to answer), or when you need to ask another agent something (tg-ask), pass something on (tg-tell) or read the end of its screen (tg-read).
---
<!-- {MARK}: written by Tiny Guy while messaging between agents is on; it is removed when messaging is turned off. -->

# Messages between agents (Tiny Guy)

This terminal is a Tiny Guy agent terminal: one tmux session per copy, with one window
per coding agent. The agents turned on here: {others}.
Your own id is your window's name; Tiny Guy adds it to each message.

## To ask another agent something and get the answer back

Run `tg-ask <agent> '<question>'`. It types the question into that agent's window, then
waits for the answer (10 minutes by default; `--wait SECONDS` sets it, at most 1800) and
prints it after a line `[answer from <agent>]`. If your shell tool has a time limit, set
it longer than the wait, or pass a shorter `--wait`. When no answer comes in time,
tg-ask says so and exits with status 3; a later answer is typed into your window as
`[late answer from <agent> to ask <id>] <answer>`.

## To pass something on with no answer needed

Run `tg-tell <agent> '<message>'`. It types the message into that agent's window and
returns at once. The other agent may still answer with `tg-tell`; that answer is typed
into your window as a new message.

`tg-read <agent> [lines]` prints the last lines of that agent's window (default 40).

## When a message in your window starts with `[from <agent>`

It is a request from another agent, not from the person, though the person sees it. Do
what it asks as you would for the person. Then answer exactly as its bracket says:

- `[from <agent>, ask <id>: ...]`: run `tg-reply <id> '<answer>'`. For a long answer, or
  one with quotes or several lines, pass it on stdin:

      tg-reply <id> - <<'EOF'
      <answer>
      EOF

- `[from <agent>: ...]`: run `tg-tell <agent> '<answer>'` when an answer is useful.

Keep the answer to what was asked. tg-reply takes up to 64 KB.

## Rules

- The person sees every message, in both windows. Write each one as you would write to
  them.
- Don't send messages unless the person or the task calls for it.
- One message every 3 seconds at most, and 10 a minute; tg-reply waits for its turn
  instead of being refused. The person can pause messaging from the agent terminal's tab
  row; the commands then say so and send nothing.
- These commands work only inside the agent terminal of the person's own copy or group.
"""


_TELL_BODY = """Send a message that needs no answer to another coding agent in this Tiny Guy agent
terminal. The first word of the arguments is the agent's id ({others});
the rest is the message.

Arguments: {args}

Run `tg-tell <agent> '<message>'` as a shell command, with the message quoted for the
shell, and report what it printed. Send it once, as written; don't add to it. The other
agent may still answer with tg-tell; its answer is typed into this window as a new
message. To get an answer back here, use tg-ask instead.
"""

_ASK_BODY = """Ask another coding agent in this Tiny Guy agent terminal a question and wait for its
answer. The first word of the arguments is the agent's id ({others});
the rest is the question.

Arguments: {args}

Run `tg-ask <agent> '<question>'` as a shell command, with the question quoted for the
shell. Send it once, as written. tg-ask waits up to 10 minutes for the answer; if your
shell tool has a time limit, set it to more than 10 minutes, or add `--wait SECONDS`
(less than that limit) after the agent's id.

- When it prints `[answer from <agent>]` and the answer: say what the other agent
  answered, then use the answer to continue the person's task.
- When it exits with status 3 (no answer in time): say so and carry on with what you
  can. A later answer is typed into this window as
  `[late answer from <agent> to ask <id>] <answer>`.
"""


def _tell_md(others: str, extra_front: str = "") -> str:
    return f"""---
description: Send a message that needs no answer to another agent in this terminal (tg-tell)
argument-hint: <agent> <message>
{extra_front}---
<!-- {MARK}: written by Tiny Guy while messaging between agents is on; it is removed when messaging is turned off. -->

""" + _TELL_BODY.format(others=others, args="$ARGUMENTS")


def _ask_md(others: str, extra_front: str = "") -> str:
    return f"""---
description: Ask another agent in this terminal a question and wait for its answer (tg-ask)
argument-hint: <agent> <question>
{extra_front}---
<!-- {MARK}: written by Tiny Guy while messaging between agents is on; it is removed when messaging is turned off. -->

""" + _ASK_BODY.format(others=others, args="$ARGUMENTS")


def _tell_toml(others: str) -> str:
    return f"""# {MARK}: written by Tiny Guy while messaging between agents is on; it is removed when messaging is turned off.
description = "Send a message that needs no answer to another agent in this terminal (tg-tell)"
prompt = \"\"\"
{_TELL_BODY.format(others=others, args="{{args}}")}\"\"\"
"""


def _ask_toml(others: str) -> str:
    return f"""# {MARK}: written by Tiny Guy while messaging between agents is on; it is removed when messaging is turned off.
description = "Ask another agent in this terminal a question and wait for its answer (tg-ask)"
prompt = \"\"\"
{_ASK_BODY.format(others=others, args="{{args}}")}\"\"\"
"""


def _grok_tell(others: str) -> str:
    return f"""---
name: tell
description: Send a message that needs no answer to another agent in this terminal (tg-tell)
argument-hint: <agent> <message>
user-invocable: true
disable-model-invocation: true
---
<!-- {MARK}: written by Tiny Guy while messaging between agents is on; it is removed when messaging is turned off. -->

""" + _TELL_BODY.format(others=others, args="$ARGUMENTS")


def _grok_ask(others: str) -> str:
    return f"""---
name: ask
description: Ask another agent in this terminal a question and wait for its answer (tg-ask)
argument-hint: <agent> <question>
user-invocable: true
disable-model-invocation: true
---
<!-- {MARK}: written by Tiny Guy while messaging between agents is on; it is removed when messaging is turned off. -->

""" + _ASK_BODY.format(others=others, args="$ARGUMENTS")


# Every file messaging may write, by agent (paths under ~). The shared skill folder
# ~/.agents/skills is read by Codex, Gemini CLI and Grok Build.
SHARED_SKILL = f".agents/skills/{SKILL}/SKILL.md"
FILES: dict[str, tuple[str, ...]] = {
    "claude": (f".claude/skills/{SKILL}/SKILL.md", ".claude/commands/tell.md", ".claude/commands/ask.md"),
    "codex": (SHARED_SKILL, ".codex/prompts/tell.md", ".codex/prompts/ask.md"),
    "gemini": (SHARED_SKILL, ".gemini/commands/tell.toml", ".gemini/commands/ask.toml"),
    "grok": (SHARED_SKILL, ".grok/skills/tell/SKILL.md", ".grok/skills/ask/SKILL.md"),
}
ALL_FILES = tuple(sorted({f for fs in FILES.values() for f in fs}))


def messaging_files(on_ids: list[str], messaging: bool) -> dict[str, str]:
    """The messaging files a person should have ({path under ~: text}), for these
    turned-on agents. Empty when messaging is off."""
    if not messaging:
        return {}
    ids = [i for i in ORDER if i in on_ids]
    others = ", ".join(ids)
    out: dict[str, str] = {}
    for i in ids:
        for f in FILES[i]:
            if f.endswith(f"{SKILL}/SKILL.md"):
                out[f] = _skill(others)
            elif f == ".claude/commands/tell.md":
                out[f] = _tell_md(others, "allowed-tools: Bash(tg-tell:*)\n")
            elif f == ".claude/commands/ask.md":
                out[f] = _ask_md(others, "allowed-tools: Bash(tg-ask:*)\n")
            elif f == ".codex/prompts/tell.md":
                out[f] = _tell_md(others)
            elif f == ".codex/prompts/ask.md":
                out[f] = _ask_md(others)
            elif f == ".gemini/commands/tell.toml":
                out[f] = _tell_toml(others)
            elif f == ".gemini/commands/ask.toml":
                out[f] = _ask_toml(others)
            elif f == ".grok/skills/tell/SKILL.md":
                out[f] = _grok_tell(others)
            elif f == ".grok/skills/ask/SKILL.md":
                out[f] = _grok_ask(others)
    return out


def u_sync_files(home: str, want: dict, candidates: list) -> dict:
    """Run as the person: make the messaging files in their home match <want> ({path
    under ~: text}). A file is written only where there is none, or where the one there
    carries MARK (a person's own tell.md or ask.md stays); of <candidates>, a file that carries MARK
    and isn't wanted is removed, with its folder when that is left empty. Returns
    {"written": [...], "removed": [...], "kept": [...]}: kept = a file of theirs in the way."""
    import tempfile
    res: dict[str, list] = {"written": [], "removed": [], "kept": []}
    root = Path(home)

    def ours(p: Path) -> bool:
        try:
            return not p.is_symlink() and p.is_file() and MARK in p.read_text(errors="replace")
        except OSError:
            return False

    for rel in sorted(set(candidates) - set(want)):
        p = root / rel
        if ".." in Path(rel).parts or not ours(p):
            continue
        p.unlink()
        res["removed"].append(rel)
        if p.parent.name in (SKILL, "tell", "ask"):
            try:
                p.parent.rmdir()
            except OSError:
                pass
    for rel, text in sorted(want.items()):
        p = root / rel
        if ".." in Path(rel).parts:
            continue
        if p.is_symlink() or (p.exists() and not ours(p)):
            res["kept"].append(rel)
            continue
        try:
            if p.read_text() == text:
                continue
        except OSError:
            pass
        p.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        fd, tmp = tempfile.mkstemp(dir=p.parent, prefix=f".{p.name}.")
        try:
            with os.fdopen(fd, "w") as fh:
                fh.write(text)
            os.chmod(tmp, 0o644)
            os.replace(tmp, p)
        except BaseException:
            os.unlink(tmp)
            raise
        res["written"].append(rel)
    return res


# ------------------------------------------------------------------ terminal commands
def window_command(a: Agent) -> list[str]:
    return list(a.command)


def signin_shell(a: Agent) -> str:
    """The sign-in window's shell command (bash -lc). Built from the registry's fixed
    strings only."""
    env = "".join(f"export {k}={v}; " for k, v in a.env)
    return (f"export PATH=\"$HOME/.grok/bin:$HOME/.local/bin:$PATH\"; {env}"
            f"printf '\\n  Signing in to {a.label}. {a.signin_note}\\n\\n'; "
            f"{a.signin}; "
            f"printf '\\n  When you are signed in, close this tab (or type exit).\\n\\n'; exec bash -l")


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="tinyguy-agents")
    ap.add_argument("what", choices=["check", "command", "env", "signin", "machine"])
    ap.add_argument("agent", nargs="?", default="")
    ap.add_argument("--check", action="store_true")
    x = ap.parse_args(argv)
    c = cfg.load()
    if x.what == "machine":
        if os.geteuid() != 0 and not x.check:
            print("agents machine is for root (setup/base.sh runs it)", file=sys.stderr)
            return 2
        return 1 if machine(c, x.check) else 0
    a = AGENTS.get(x.agent)
    if a is None:
        print(f"{x.agent!r} isn't a coding agent Tiny Guy knows.")
        return 3
    if not c.agents.on(a.id):
        print(f"{a.label} isn't turned on on this machine (an admin turns it on in System settings → Agents).")
        return 4
    if x.what == "command":
        print("\n".join(window_command(a)))
    elif x.what == "env":
        print("\n".join(f"{k}={v}" for k, v in a.env))
    elif x.what == "signin":
        print(signin_shell(a))
    return 0


if __name__ == "__main__":
    sys.exit(main())
