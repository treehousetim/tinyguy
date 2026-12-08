"""Plugin API v1: the part of Tiny Guy a plugin's own code may use.

A plugin's programs (its commands, its handler) run as a person, never as root. They find
this module at /opt/tinyguy/core/lib (install.sh links /opt/tinyguy/core to the Tiny Guy
checkout; the handler also gets $TINYGUY_CORE):

    import sys; sys.path.insert(0, os.environ.get("TINYGUY_CORE", "/opt/tinyguy/core") + "/lib")
    from tinyguy import pluginapi

Everything named in __all__ stays as it is described here for as long as Tiny Guy provides
plugin API 1. Nothing else in the tinyguy package is part of the API: a plugin that imports
another module may break with any release.

Agent terminals: a copy's (or group's) agent terminal is a tmux session with one window per
coding agent, named by the agent's id. Terminal.current() is the terminal a command runs in
(checked: a Tiny Guy session and an agent's window); Terminal.of(<tmux session>) is one named
by the dashboard (a handler's context).

Handlers: handler(actions) reads the request the dashboard sends on stdin, calls
actions[request["action"]](request, context) and writes its answer (a JSON object) on stdout.
"""
from __future__ import annotations

import json
import os
import re
import stat
import subprocess
import sys
import time
from pathlib import Path

from . import agents as _ag
from . import config as _cfg
from . import lists as _lists
from . import plugins as _pl

__all__ = ["API", "Refused", "agents", "sessions", "is_on", "settings", "tmux", "Terminal",
           "private_dir", "runtime_dir", "state_dir", "handler"]

API = 1
PASTE_DELAY = 0.3             # seconds between a paste and Enter: the agent takes the paste in first
OPTION_RE = re.compile(r"@[a-z][a-z0-9_]{0,40}")


class Refused(Exception):
    """Why the plugin refuses; its message is for the person."""


def _config():
    try:
        return _cfg.load()
    except (OSError, _cfg.ConfigError) as e:
        raise Refused(f"this machine's config doesn't load: {e}") from None


# ------------------------------------------------------------------ the machine
def agents() -> list[dict]:
    """The coding agents turned on on this machine, Claude Code first: [{id, label}]."""
    return [{"id": a.id, "label": a.label} for a in _ag.turned_on(_config())]


def sessions() -> list[dict]:
    """The agent terminals of the person it runs as (their list), one per copy or group:
    [{name, label, tmux}]."""
    try:
        mine = _lists.load_mine()
    except (OSError, _lists.ListError) as e:
        raise Refused(f"your list doesn't load: {e}") from None
    return [{"name": s.name, "label": s.label, "tmux": s.tmux_session} for s in mine.sessions]


def is_on(plugin_id: str) -> bool:
    """Is this plugin installed and turned on on this machine?"""
    return plugin_id in _pl.on_plugins(_config(), _pl.read_state_or_empty())


def settings(plugin_id: str) -> dict:
    """The plugin's settings as an admin set them ({key: value}; each default where none is
    set). Empty when the plugin isn't installed."""
    try:
        m = _pl.installed_manifest(plugin_id)
    except _pl.PluginError:
        return {}
    return _pl.effective_settings(m, _pl.read_state_or_empty()["settings"].get(plugin_id))


# ------------------------------------------------------------------ tmux
def tmux(args: list[str], stdin: str | None = None, timeout: float = 10) -> subprocess.CompletedProcess:
    """tmux <args> as the person running this, text in and out; never raises for tmux's exit status."""
    return subprocess.run(["tmux", *args], input=stdin, capture_output=True, text=True, timeout=timeout, check=False)


class Terminal:
    """One agent terminal (a tmux session of this machine's), and the window this program
    runs in when it runs inside one (window: an agent's id, or "" from a handler)."""

    def __init__(self, session: str, window: str = "", run=tmux):
        self.session, self.window, self.run = session, window, run

    @classmethod
    def current(cls, env: dict | None = None, run=tmux) -> "Terminal":
        """The agent terminal this program runs in. Refused outside one, in a tmux session
        that isn't one of this machine's agent terminals, or in a window that isn't a
        turned-on agent's."""
        env = os.environ if env is None else env
        if not env.get("TMUX") or not env.get("TMUX_PANE"):
            raise Refused("this works only inside an agent terminal (the dashboard's agent buttons on a copy or group).")
        r = run(["display-message", "-p", "-t", env["TMUX_PANE"], "#{session_name}\t#{window_name}"])
        parts = r.stdout.rstrip("\n").split("\t")
        if r.returncode or len(parts) != 2:
            raise Refused("tmux didn't say which session this is.")
        t = cls.of(parts[0], run)
        if parts[1] not in {a["id"] for a in agents()}:
            raise Refused(f"This window ({parts[1]}) isn't an agent's window.")
        t.window = parts[1]
        return t

    @classmethod
    def of(cls, session: str, run=tmux) -> "Terminal":
        """The agent terminal whose tmux session is <session> (Refused when it isn't one)."""
        if session not in {s["tmux"] for s in sessions()}:
            raise Refused(f"This tmux session ({session}) isn't a copy's or a group's agent terminal.")
        return cls(session, "", run)

    def agents_running(self) -> list[str]:
        """The turned-on agents whose windows run in this terminal."""
        r = self.run(["list-windows", "-t", f"={self.session}", "-F", "#{window_name}"])
        names = set(r.stdout.split("\n")) if r.returncode == 0 else set()
        return [a["id"] for a in agents() if a["id"] in names]

    def target(self, agent: str) -> str:
        """tmux's target for <agent>'s window here; Refused when it isn't an agent, isn't
        turned on, or isn't running in this terminal."""
        on = {a["id"]: a["label"] for a in agents()}
        if agent not in _ag.AGENTS:
            raise Refused(f"{agent!r} isn't an agent. The agents: {', '.join(_ag.ORDER)}.")
        if agent not in on:
            raise Refused(f"{_ag.AGENTS[agent].label} isn't turned on on this machine.")
        if agent not in self.agents_running():
            raise Refused(f"{on[agent]} isn't running in this terminal: open its tab on the dashboard first.")
        return f"={self.session}:={agent}"

    def type_into(self, agent: str, line: str) -> None:
        """Type <line> into <agent>'s window and press Enter. The text reaches tmux on
        stdin, never in a program's arguments. Each newline or other non-printable character
        in <line> becomes a space (a newline would press Enter in the middle); everything
        else is typed as it is."""
        target = self.target(agent)
        line = "".join(ch if ch.isprintable() else " " for ch in line)
        buf = f"tinyguy-plugin-{os.getpid()}"
        r = self.run(["load-buffer", "-b", buf, "-"], stdin=line)
        if r.returncode == 0:
            r = self.run(["paste-buffer", "-d", "-p", "-b", buf, "-t", target])
        if r.returncode == 0:
            time.sleep(PASTE_DELAY)
            r = self.run(["send-keys", "-t", target, "Enter"])
        if r.returncode:
            raise Refused("tmux didn't deliver it: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])

    def capture(self, agent: str, lines: int) -> str:
        """The last <lines> lines (1 to 2000) of <agent>'s window."""
        if not isinstance(lines, int) or not 0 < lines <= 2000:
            raise Refused("lines must be a number from 1 to 2000")
        r = self.run(["capture-pane", "-p", "-J", "-t", self.target(agent), "-S", f"-{lines}"])
        if r.returncode:
            raise Refused("tmux didn't answer: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
        return "\n".join(r.stdout.rstrip("\n").split("\n")[-lines:])

    def option(self, name: str) -> str:
        """A user option of this tmux session (@name), "" when it isn't set."""
        if not OPTION_RE.fullmatch(name):
            raise Refused("a tmux user option is @ followed by lower-case letters, digits and _")
        return self.run(["show-options", "-q", "-v", "-t", f"={self.session}", name]).stdout.strip()

    def set_option(self, name: str, value: str) -> None:
        """Set a user option of this tmux session (@name) to <value> (printable, one line)."""
        if not OPTION_RE.fullmatch(name) or not _pl._one_line(value, 200, empty=True):
            raise Refused("a tmux user option is @name, with a value on one line")
        r = self.run(["set-option", "-t", f"={self.session}", name, value])
        if r.returncode:
            raise Refused("that agent terminal isn't running")


# ------------------------------------------------------------------ the person's folders
def private_dir(path: Path | str) -> Path:
    """<path>, made with mode 700 when missing (its parents too, 700); refused when it is a
    link, belongs to someone else, or others may open it."""
    d = Path(path)
    d.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    try:
        os.mkdir(d, 0o700)
    except FileExistsError:
        pass
    st = os.lstat(d)
    if not stat.S_ISDIR(st.st_mode) or st.st_uid != os.getuid() or st.st_mode & 0o077:
        raise Refused(f"{d} isn't a private folder of yours; remove it and try again.")
    return d


def _plugin_id(plugin_id: str) -> str:
    if not _pl.ID_RE.fullmatch(plugin_id or ""):
        raise Refused(f"{plugin_id!r} isn't a plugin id")
    return plugin_id


def runtime_dir(plugin_id: str, env: dict | None = None) -> Path:
    """The plugin's folder for this person's short-lived files (gone after a restart):
    $XDG_RUNTIME_DIR/tinyguy-<id> when that is a folder of this person's, else
    /tmp/tinyguy-<id>-<uid>. Mode 700."""
    env = os.environ if env is None else env
    pid, uid = _plugin_id(plugin_id), os.getuid()
    x = env.get("XDG_RUNTIME_DIR", "")
    if x:
        try:
            st = os.lstat(x)
            if stat.S_ISDIR(st.st_mode) and st.st_uid == uid:
                return private_dir(Path(x) / f"tinyguy-{pid}")
        except OSError:
            pass
    return private_dir(Path(env.get("TINYGUY_PLUGIN_TMP", "/tmp")) / f"tinyguy-{pid}-{uid}")


def state_dir(plugin_id: str, env: dict | None = None) -> Path:
    """The plugin's folder for this person's lasting files: ~/.local/state/tinyguy/plugins/<id>
    ($XDG_STATE_HOME when set). Mode 700."""
    env = os.environ if env is None else env
    base = env.get("XDG_STATE_HOME") or str(Path(env.get("HOME") or Path.home()) / ".local" / "state")
    return private_dir(Path(base) / "tinyguy" / "plugins" / _plugin_id(plugin_id))


# ------------------------------------------------------------------ handlers
def handler(actions: dict, stdin=None, stdout=None) -> int:
    """Answer one dashboard call. stdin holds {"api", "plugin": {id, version}, "request",
    "context": {login, unix, role, session: {name, tmux} or null, settings, agents}}.
    request["action"] picks the function: actions[action](request, context) returns a
    dict, written as JSON on stdout. Refused becomes {"error": <message>}. Returns the exit
    status (0; 2 when the input isn't a call)."""
    src, out = stdin or sys.stdin, stdout or sys.stdout
    try:
        call = json.loads(src.read(1024 * 1024))
        request, context = call["request"], call["context"]
        fn = actions[request["action"]]
    except (ValueError, KeyError, TypeError):
        out.write(json.dumps({"error": "not a call this plugin knows"}))
        return 2
    try:
        answer = fn(request, context)
        if not isinstance(answer, dict):
            raise Refused("the plugin's answer wasn't an object")
    except Refused as e:
        answer = {"error": str(e)}
    out.write(json.dumps(answer))
    return 0
