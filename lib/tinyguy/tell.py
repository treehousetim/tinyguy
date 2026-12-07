"""tg-tell and tg-read: messages between the coding agents in one agent terminal.

A copy's (or group's) agent terminal is a tmux session, claude-<name>, with one window per
agent, named by its id (bin/agent-window). With `[agents] messaging = true` in
/etc/tinyguy/config.toml:

    tg-tell <agent> <message...>   types "[from <this agent>] <message>" into <agent>'s
                                   window and presses Enter
    tg-read <agent> [lines]        prints the last <lines> (default 40) of <agent>'s window

Both work only inside an agent terminal: $TMUX is set, and the session is one of this
machine's copy or group sessions. "This agent" is the name of the window tg-tell runs in.
The message reaches tmux on stdin (load-buffer -), never in a process's arguments.

Limits on tg-tell, per session: one message every 3 seconds and 10 a minute (kept in
$XDG_RUNTIME_DIR, or /tmp/tinyguy-tell-<uid>); and the session's pause switch, the tmux
option @tg_messaging_paused (the agent terminal's tab row sets it).
"""
from __future__ import annotations

import fcntl
import json
import os
import re
import stat
import subprocess
import sys
import time
from pathlib import Path

from . import agents as ag
from . import config as cfg

MIN_GAP = 3            # seconds between two messages
PER_MINUTE = 10
MAX_MESSAGE = 4000     # characters
DEFAULT_LINES = 40
MAX_LINES = 2000
PAUSE_OPTION = "@tg_messaging_paused"
OFF = ("Messaging between agents is off on this machine. An admin turns it on in "
       "System settings → Agents.")


class TellError(Exception):
    """Why tg-tell / tg-read refuses; printed, and the command exits 1."""


def tmux(args: list[str], stdin: str | None = None) -> subprocess.CompletedProcess:
    return subprocess.run(["tmux", *args], input=stdin, capture_output=True, text=True, timeout=10, check=False)


class Session:
    """Where tg-tell / tg-read runs: the tmux session and window, checked."""

    def __init__(self, c: cfg.Config, env: dict | None = None, run=tmux):
        env = os.environ if env is None else env
        self.run = run
        if not c.agents.messaging:
            raise TellError(OFF)
        if not env.get("TMUX") or not env.get("TMUX_PANE"):
            raise TellError("tg-tell and tg-read work only inside an agent terminal "
                            "(the dashboard's Agents button on a copy or group).")
        r = run(["display-message", "-p", "-t", env["TMUX_PANE"], "#{session_name}\t#{window_name}"])
        parts = r.stdout.rstrip("\n").split("\t")
        if r.returncode or len(parts) != 2:
            raise TellError("tmux didn't say which session this is.")
        self.session, self.me = parts
        if self.session not in {s.tmux_session for s in c.sessions}:
            raise TellError(f"This tmux session ({self.session}) isn't a copy's or a group's agent terminal.")
        if self.me not in ag.AGENTS or not c.agents.on(self.me):
            raise TellError(f"This window ({self.me}) isn't an agent's window.")
        self.config = c

    def target(self, agent: str) -> str:
        if agent not in ag.AGENTS:
            raise TellError(f"{agent!r} isn't an agent. The agents: {', '.join(ag.ORDER)}.")
        if not self.config.agents.on(agent):
            raise TellError(f"{ag.AGENTS[agent].label} isn't turned on on this machine.")
        r = self.run(["list-windows", "-t", f"={self.session}", "-F", "#{window_name}"])
        if agent not in r.stdout.split("\n"):
            raise TellError(f"{ag.AGENTS[agent].label} isn't running in this terminal: open its tab "
                            "on the dashboard first.")
        return f"={self.session}:={agent}"

    def paused(self) -> bool:
        r = self.run(["show-options", "-q", "-v", "-t", f"={self.session}", PAUSE_OPTION])
        return r.stdout.strip() == "1"


# ------------------------------------------------------------------ the rate limit
def state_dir(env: dict | None = None, uid: int | None = None) -> Path:
    """$XDG_RUNTIME_DIR when it is a folder of this account's, else /tmp/tinyguy-tell-<uid>
    (made 700; refused when it is a link or someone else's)."""
    env = os.environ if env is None else env
    uid = os.getuid() if uid is None else uid
    x = env.get("XDG_RUNTIME_DIR", "")
    if x:
        try:
            st = os.lstat(x)
            if stat.S_ISDIR(st.st_mode) and st.st_uid == uid:
                return Path(x)
        except OSError:
            pass
    d = Path(env.get("TINYGUY_TELL_TMP", "/tmp")) / f"tinyguy-tell-{uid}"
    try:
        os.mkdir(d, 0o700)
    except FileExistsError:
        pass
    st = os.lstat(d)
    if not stat.S_ISDIR(st.st_mode) or st.st_uid != uid or st.st_mode & 0o077:
        raise TellError(f"{d} isn't a private folder of yours; remove it and try again.")
    return d


def take_turn(folder: Path, session: str, now: float | None = None) -> None:
    """Record a message for <session>, or refuse it when it is too soon after the last
    one or the tenth in a minute."""
    now = time.time() if now is None else now
    f = folder / ("tinyguy-tell-" + re.sub(r"[^A-Za-z0-9._-]", "_", session) + ".json")
    fd = os.open(f, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "r+") as fh:
        fcntl.flock(fh, fcntl.LOCK_EX)
        try:
            sent = [float(t) for t in json.loads(fh.read() or "[]") if isinstance(t, (int, float))]
        except ValueError:
            sent = []
        sent = [t for t in sent if now - 60 < t <= now]
        if sent and now - max(sent) < MIN_GAP:
            raise TellError(f"Wait {MIN_GAP - (now - max(sent)):.0f}s: one message every {MIN_GAP} seconds.")
        if len(sent) >= PER_MINUTE:
            raise TellError(f"{PER_MINUTE} messages in the last minute already; wait "
                            f"{60 - (now - min(sent)):.0f}s.")
        sent.append(now)
        fh.seek(0)
        fh.truncate()
        fh.write(json.dumps(sent))


# ------------------------------------------------------------------ the commands
def tell(argv: list[str], c: cfg.Config | None = None, env: dict | None = None, run=tmux,
         stdin=None, folder: Path | None = None) -> str:
    if len(argv) < 1 or argv[0] in ("-h", "--help"):
        raise TellError("usage: tg-tell <agent> <message...>   (or the message on stdin)")
    agent, words = argv[0], argv[1:]
    s = Session(c or cfg.load(), env, run)
    if agent == s.me:
        raise TellError("That is this agent's own window.")
    target = s.target(agent)
    if s.paused():
        raise TellError("Messaging is paused in this terminal (the pause switch in the dashboard's "
                        "agent tabs). Nothing was sent.")
    text = " ".join(words)
    if not words:
        src = stdin if stdin is not None else sys.stdin
        text = "" if src.isatty() else src.read(MAX_MESSAGE + 1)
    # One line: a newline would press Enter in the middle of the message.
    text = " ".join("".join(ch if ch.isprintable() or ch in "\t\n" else " " for ch in text).split())
    if not text:
        raise TellError("No message: tg-tell <agent> <message...>")
    if len(text) > MAX_MESSAGE:
        raise TellError(f"The message is longer than {MAX_MESSAGE} characters.")
    take_turn(folder or state_dir(env), s.session)
    buf = f"tg-tell-{os.getpid()}"
    r = run(["load-buffer", "-b", buf, "-"], stdin=f"[from {s.me}] {text}")
    if r.returncode == 0:
        r = run(["paste-buffer", "-d", "-p", "-b", buf, "-t", target])
    if r.returncode == 0:
        time.sleep(0.3)             # the agent takes the paste in before Enter
        r = run(["send-keys", "-t", target, "Enter"])
    if r.returncode:
        raise TellError("tmux didn't deliver it: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
    return f"Sent to {agent}."


def read(argv: list[str], c: cfg.Config | None = None, env: dict | None = None, run=tmux) -> str:
    if len(argv) not in (1, 2) or argv[0] in ("-h", "--help"):
        raise TellError("usage: tg-read <agent> [lines]")
    lines = DEFAULT_LINES
    if len(argv) == 2:
        if not argv[1].isdigit() or not 0 < int(argv[1]) <= MAX_LINES:
            raise TellError(f"lines must be a number from 1 to {MAX_LINES}")
        lines = int(argv[1])
    s = Session(c or cfg.load(), env, run)
    target = s.target(argv[0])
    r = run(["capture-pane", "-p", "-J", "-t", target, "-S", f"-{lines}"])
    if r.returncode:
        raise TellError("tmux didn't answer: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])
    out = r.stdout.rstrip("\n").split("\n")
    return "\n".join(out[-lines:])


def main(argv: list[str] | None = None) -> int:
    argv = sys.argv[1:] if argv is None else argv
    if not argv or argv[0] not in ("tell", "read"):
        print("usage: python3 -m tinyguy.tell tell|read ...", file=sys.stderr)
        return 2
    try:
        print((tell if argv[0] == "tell" else read)(argv[1:]))
    except TellError as e:
        print(f"{'tg-tell' if argv[0] == 'tell' else 'tg-read'}: {e}", file=sys.stderr)
        return 1
    except cfg.ConfigError as e:
        print(f"this machine's config doesn't load: {e}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
