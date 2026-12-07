"""The coding agents a person can run in a copy's agent terminal, and the files Tiny Guy
installs for them.

Each one is turned on or off in [agents] in /etc/tinyguy/config.toml (the System page's
Agents tab); none is required. Claude Code is on unless `claude = false`, the others are
off unless turned on. Claude Code is installed per person (the root helper's
ensure_claude) and updates itself; Codex CLI is installed for the whole machine with npm,
as root; Antigravity CLI and Grok Build are installed per person, as the person, with
Google's and xAI's installer scripts. An agent turned off is removed (its programs, not
the person's settings); Claude Code's Remote Control goes off with it.

Which version of each: the one pinned below, or the one an admin chose with the Agents
tab's Update (`[agents] codex_version = "0.175.0"`), whichever is newer (wanted()). So a
later Tiny Guy release with an older pin leaves a machine on the version its admin chose,
and one with a newer pin moves it up. Antigravity CLI's installer always installs the
newest published version (it takes no version), so for it the wanted version is the
lowest one Tiny Guy accepts: a person's older agy is brought up with `agy update`, which
also installs the newest.

Versions: check_versions() (the daily timer, through upgrade.py auto, and the Agents
tab's Check now) writes /var/lib/tinyguy/agents-versions.json (mode 644, no secrets):
each agent's installed version (each person's, for Claude Code, Antigravity CLI and
Grok Build) and the
newest published one, from the source each one's own installer reads (LATEST_URLS).

Each agent's own update check is turned off for each person while the agent is on
(UPDATE_SETTINGS), because Tiny Guy installs their versions: Codex CLI's
check_for_update_on_startup in ~/.codex/config.toml, Grok Build's [cli] auto_update in
~/.grok/config.toml. They are merged into the person's file, as the person, and recorded
(a marker comment above each line), so turning the agent off removes exactly those
settings. Antigravity CLI has no settings key for it: its windows (and its sign-in window)
get AGY_CLI_DISABLE_AUTO_UPDATE=true in their environment (Agent.env). Claude Code's own
updater is left as it is.

A copy's (or group's) agent terminal is its tmux session, claude-<name>, with one window
per agent, named by the agent's id (bin/agent-window, bin/claude-shell).

Plugins give the agents skills and slash commands (a plugin's agent_files,
lib/tinyguy/pluginapply.py). Where each agent keeps them is PLUGIN_FILES below. Every file
written for a plugin carries its marker (tinyguy:<plugin id>), so turning the plugin (or an
agent) off removes exactly those files (u_sync_marked). They are written in the person's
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
    exact: bool = True              # its installer installs a version it is given (False: only the newest)
    full_label: str = ""            # the label with what it is, where that helps (the Agents tab); "" = label


AGENTS: dict[str, Agent] = {a.id: a for a in (
    Agent("claude", "Claude Code", ("claude",), "person", "", "",
          "claude", "In Claude, type /login and follow the link.",
          "A Claude subscription (Pro or Max) or an Anthropic Console account.",
          (".claude/.credentials.json",), (), ".claude/CLAUDE.md", True, False),
    Agent("codex", "Codex CLI", ("codex",), "machine", "@openai/codex", "0.174.0",
          "codex login --device-auth", "Open the link it prints and enter the code it shows.",
          "A ChatGPT plan that includes Codex, or an OpenAI API key.",
          (".codex/auth.json",), (), ".codex/AGENTS.md", False, True),
    Agent("grok", "Grok Build", ("grok",), "person", "", "1.0.104",
          "grok login --device-auth", "Open the link it prints and enter the code it shows.",
          "An xAI account with Grok Build access, or an xAI API key.",
          (".grok/auth.json",), ((".grok/config.toml", "api_key"),), ".grok/AGENTS.md", False, False),   # used with real accounts
    # Antigravity CLI keeps its sign-in in the system keyring when one answers over D-Bus,
    # and otherwise in ~/.gemini/antigravity-cli/antigravity-oauth-token; its windows set
    # AGY_CLI_FORCE_FILE_TOKEN_STORAGE so it is always that file, which u_signed_in reads.
    Agent("agy", "agy", ("agy",), "person", "", "1.5.25",
          "agy", "Choose Google OAuth; open the link it prints, sign in, and paste the code it shows back here.",
          "A Google account (Google AI Pro and Ultra included), or a Google Cloud project.",
          (".gemini/antigravity-cli/antigravity-oauth-token",), (), ".gemini/AGENTS.md", False, True,
          (("AGY_CLI_DISABLE_AUTO_UPDATE", "true"), ("AGY_CLI_FORCE_FILE_TOKEN_STORAGE", "true")), exact=False,
          full_label="agy (Antigravity CLI)"),
)}
ORDER = tuple(AGENTS)
# Each agent installed per person: its program, under the person's home folder (Codex CLI is
# the machine's: npm_program()).
PERSON_PROGRAMS = {"claude": ".local/bin/claude", "grok": ".grok/bin/grok", "agy": ".local/bin/agy"}
OPTIONAL = ("codex", "grok", "agy")
ID_RE = re.compile(r"^[a-z]{1,20}$")

GROK_INSTALLER = "https://x.ai/cli/install.sh"
AGY_INSTALLER = "https://antigravity.google/cli/install.sh"
# The release manifest Antigravity CLI's installer reads ($DOWNLOAD_BASE_URL/manifests/<platform>.json
# in antigravity.google/cli/install.sh): {"version", "url", "sha512"}.
AGY_MANIFEST = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json"
# npm packages of agents earlier releases installed for the whole machine: removed by
# machine() (setup/base.sh) whenever they are there. Gemini CLI doesn't serve personal
# Google accounts since June 18, 2026; agy (Antigravity CLI) is installed in its place.
RETIRED_NPM = ("@google/gemini-cli",)
NPM_PREFIX = Path(os.environ.get("TINYGUY_NPM_PREFIX", "/usr/local"))
VERSIONS = Path(os.environ.get("TINYGUY_AGENTS_VERSIONS", "/var/lib/tinyguy/agents-versions.json"))
VERSION_RE = cfg.AGENT_VERSION_RE
# Where each agent's newest published version is read: the source its own installer uses.
# npm's registry for Codex CLI; the file Claude Code's installer (claude.ai/install.sh)
# reads; the channel file Grok Build's installer (x.ai/cli/install.sh) reads, then its
# fallback host; the release manifest Antigravity CLI's installer reads (JSON).
LATEST_URLS: dict[str, tuple[str, ...]] = {
    "claude": ("https://downloads.claude.ai/claude-code-releases/latest",),
    "codex": ("https://registry.npmjs.org/@openai/codex/latest",),
    "grok": ("https://x.ai/cli/stable", "https://storage.googleapis.com/grok-build-public-artifacts/cli/stable"),
    "agy": (AGY_MANIFEST,),
}


def npm_program(a: Agent, prefix: Path | None = None) -> Path:
    """A machine-wide agent's program (npm's bin folder)."""
    return (prefix or NPM_PREFIX) / "bin" / a.command[0]


def turned_on(c: cfg.Config) -> list[Agent]:
    """The agents turned on on this machine, Claude Code first."""
    return [a for a in AGENTS.values() if c.agents.on(a.id)]


def public(a: Agent, on: bool) -> dict:
    """What the dashboard shows of an agent."""
    return {"id": a.id, "label": a.label, "on": on, "install": a.install, "version": a.version,
            "needs": a.needs, "remote_control": a.remote_control, "untested": a.untested,
            "updates_itself": a.id == "claude", "exact": a.exact,
            "full_label": a.full_label or a.label}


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
        if url.startswith("https://registry.npmjs.org/") or url.endswith(".json"):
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

    For each agent: on, pinned, chosen, wanted, latest, error; installed (Codex CLI: the
    machine's) or people ({login: version}: Claude Code, Antigravity CLI, Grok Build); and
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
    for pkg in RETIRED_NPM:
        if not (NPM_PREFIX / "lib" / "node_modules" / pkg).exists():
            continue
        if check:
            say(f"would remove {pkg} (an agent earlier releases installed)")
            continue
        r = subprocess.run(["npm", "uninstall", "--global", "--prefix", str(NPM_PREFIX), pkg],
                           capture_output=True, text=True, timeout=900, check=False)
        if r.returncode:
            failed += 1
            say(f"NOT OK: {pkg} wasn't removed: {' | '.join((r.stderr or r.stdout).strip().splitlines()[-3:])[:400]}")
        else:
            say(f"removed {pkg} (an agent earlier releases installed)")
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


def agy_install_script() -> str:
    """Antigravity CLI's installer, run as the person (as_user). It reads Google's release
    manifest, downloads the newest release, checks it against the manifest's SHA-512,
    puts agy in ~/.local/bin, and adds ~/.local/bin to PATH in ~/.bashrc and ~/.profile
    (lines under "# Added by Antigravity CLI installer"). It takes no version."""
    return f"curl -fsSL {AGY_INSTALLER} | bash"


# Removing Antigravity CLI: what its installer added (the program, its download folder, the
# PATH lines it wrote, with the blank lines it wrote above them; perl is in Debian's
# essential perl-base), not the person's settings, sign-in and conversations in
# ~/.gemini/antigravity-cli and ~/.gemini/config, which stay for when it is turned on again.
AGY_REMOVE = r"""
set -u
rm -f "$HOME/.local/bin/agy"
rm -rf "$HOME/.cache/antigravity"
for rc in "$HOME/.bashrc" "$HOME/.profile" "$HOME/.zshrc"; do
  if [ -f "$rc" ] && [ ! -L "$rc" ] && grep -qxF '# Added by Antigravity CLI installer' "$rc"; then
    perl -0pi -e 's/(^|\n)\n*# Added by Antigravity CLI installer\nexport PATH="[^"\n]*\/\.local\/bin:\$PATH"\n/$1/g' "$rc"
  fi
done
exit 0
"""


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
#   codex:  ~/.codex/config.toml, check_for_update_on_startup = false (a root key: Codex's
#           configuration reference); recorded by UPDATE_MARK on the line above it.
#   grok:   ~/.grok/config.toml, [cli] auto_update = false (Grok Build's settings
#           reference); recorded by UPDATE_MARK on the line above it (and above [cli] when
#           Tiny Guy added that table).
#   agy: nothing in a file. Antigravity CLI's own updater is turned off by
#           AGY_CLI_DISABLE_AUTO_UPDATE=true in the environment (its troubleshooting page),
#           which its windows and its sign-in window get (Agent.env).
# A setting the person wrote themselves (no record) is left as it is.
UPDATE_MARK = "# tinyguy:agent-updates: the next line was written by Tiny Guy; it is removed when this agent is turned off."
TOML_SETTINGS = {"codex": (".codex/config.toml", "", "check_for_update_on_startup"),
                 "grok": (".grok/config.toml", "cli", "auto_update")}
UPDATE_SETTINGS = {"codex": "~/.codex/config.toml: check_for_update_on_startup",
                   "grok": "~/.grok/config.toml: [cli] auto_update",
                   "agy": "AGY_CLI_DISABLE_AUTO_UPDATE=true in its windows' environment"}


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
    codex and grok), and remove what Tiny Guy wrote for the others. Returns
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
    return res


# ------------------------------------------------------------------ plugins' files for the agents
# Where each agent reads a skill and a slash command (paths under ~, {name}: the skill's or
# command's name). The shared skill folder ~/.agents/skills is read by Codex and Grok Build.
# Antigravity CLI reads global skills from ~/.gemini/config/skills (shared with the
# Antigravity app) and, for the CLI alone, ~/.gemini/antigravity-cli/skills; it has no
# separate command files: each skill is also its slash command (/<name>), so a plugin's
# command is written as a skill in the CLI's own folder. Every file is Markdown with a YAML
# front matter (lib/tinyguy/pluginapply.py writes each form).
SHARED_SKILL = ".agents/skills/{name}/SKILL.md"
PLUGIN_FILES: dict[str, dict[str, str]] = {
    "claude": {"skill": ".claude/skills/{name}/SKILL.md", "command": ".claude/commands/{name}.md"},
    "codex": {"skill": SHARED_SKILL, "command": ".codex/prompts/{name}.md"},
    "grok": {"skill": SHARED_SKILL, "command": ".grok/skills/{name}/SKILL.md"},
    "agy": {"skill": ".gemini/config/skills/{name}/SKILL.md",
                    "command": ".gemini/antigravity-cli/skills/{name}/SKILL.md"},
}


def plugin_file_path(agent: str, kind: str, name: str) -> str:
    """Where <agent> keeps the skill or command <name> (a path under ~)."""
    return PLUGIN_FILES[agent][kind].format(name=name)


def u_sync_marked(home: str, want: dict, candidates: list, marks: list, own_dirs: list) -> dict:
    """Run as the person: make the marked files in their home match <want> ({path under ~:
    text}). A file is ours when one of its lines is exactly one of <marks> (whole lines, so
    a file that only quotes a marker isn't). A file is written only where there is none, or
    where the one there is ours (a person's own file of the same name stays); of
    <candidates>, a file that is ours and isn't wanted is removed, with its folder when that
    is left empty and its name is in <own_dirs>. Links are never followed or replaced.
    Returns {"written": [...], "removed": [...], "kept": [...]}: kept = a file of theirs in
    the way."""
    import tempfile
    res: dict[str, list] = {"written": [], "removed": [], "kept": []}
    root = Path(home)
    marks = set(marks) if isinstance(marks, list) else set()
    if not marks or any(not isinstance(m, str) or len(m) < 10 or "\n" in m for m in marks):
        raise ValueError("marker lines are needed")

    def ours(p: Path) -> bool:
        try:
            if p.is_symlink() or not p.is_file():
                return False
            return any(line.rstrip() in marks for line in p.read_text(errors="replace").splitlines())
        except OSError:
            return False

    def inside(rel: str) -> bool:
        parts = Path(rel).parts
        return bool(parts) and not Path(rel).is_absolute() and ".." not in parts

    for rel in sorted(set(candidates) - set(want)):
        p = root / rel
        if not inside(rel) or not ours(p):
            continue
        p.unlink()
        res["removed"].append(rel)
        if p.parent.name in own_dirs:
            try:
                p.parent.rmdir()
            except OSError:
                pass
    for rel, text in sorted(want.items()):
        p = root / rel
        if not inside(rel):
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
    strings only. When the agent's program isn't there yet (turned on a moment ago, and the
    agents job is still installing it), it waits up to 15 minutes for it, saying so."""
    env = "".join(f"export {k}={v}; " for k, v in a.env)
    prog = a.signin.split()[0]
    return (f"export PATH=\"$HOME/.grok/bin:$HOME/.local/bin:$PATH\"; {env}"
            f"printf '\\n  Signing in to {a.label}. {a.signin_note}\\n\\n'; "
            f"if ! command -v {prog} >/dev/null; then "
            f"printf '  {a.label} is being installed for you. Sign-in starts when it is ready.\\n'; "
            f"for i in $(seq 180); do sleep 5; command -v {prog} >/dev/null && break; done; fi; "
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


# ------------------------------------------------------------------ sign-in links
_URL_CHARS = r"A-Za-z0-9\-._~:/?#\[\]@!$&'()*+,;=%"
_URL_START = re.compile(r"https://[" + _URL_CHARS + r"]+")
_URL_REST = re.compile(r"[" + _URL_CHARS + r"]+")


def signin_links(screen: str, width: int = 0) -> list[str]:
    """The https links on a terminal screen (tmux capture-pane text), with links wrapped onto
    several lines (by the terminal, or by the program printing them, as agy does) joined
    again: a link that runs to the end of its line continues on the next when that line is
    link characters only (after an indent of up to 4 spaces, which agy uses). Oldest first.
    <width> isn't needed."""
    lines = screen.splitlines()
    links, i = [], 0
    while i < len(lines):
        line = lines[i].rstrip()
        for m in _URL_START.finditer(line):
            url, j = m.group(0), i
            # continued: the link reaches the end of a full-width line
            while m.end() == len(line) and j + 1 < len(lines):
                raw = lines[j + 1].rstrip()
                nxt = raw.lstrip(" ")
                if len(raw) - len(nxt) > 4:                 # an indent of a few spaces at most
                    break
                cont = _URL_REST.match(nxt)
                if not cont or cont.end() != len(nxt):      # only link characters, the whole line
                    break
                url += cont.group(0)
                j += 1
                line, m = nxt, cont
            links.append(url)
            i = j
            break
        i += 1
    return links
