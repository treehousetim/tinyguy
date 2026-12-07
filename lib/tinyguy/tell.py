"""tg-tell, tg-ask, tg-reply and tg-read: messages between the coding agents in one agent
terminal.

A copy's (or group's) agent terminal is a tmux session, claude-<name>, with one window per
agent, named by its id (bin/agent-window). With `[agents] messaging = true` in
/etc/tinyguy/config.toml:

    tg-tell <agent> <message...>   types this line into <agent>'s window and presses Enter:
        [from <me>: to answer, run  tg-tell <me> '<answer>'] <message>
    tg-ask <agent> [--wait SECONDS] <message...>
                                   types this line into <agent>'s window and presses Enter:
        [from <me>, ask <id>: answer with  tg-reply <id> '<answer>'  (or  tg-reply <id> -  with the answer on stdin)] <message>
                                   then waits (default 600 seconds, at most 1800) for the
                                   answer and prints it. Exit 3: no answer in time.
    tg-reply <id> <answer...>      answers an ask (or `tg-reply <id> -`: the answer on stdin)
    tg-read <agent> [lines]        prints the last <lines> (default 40) of <agent>'s window

<me> is the name of the window the command runs in. All of them work only inside an agent
terminal: $TMUX is set, and the session is one of this machine's copy or group sessions.
A message reaches tmux on stdin (load-buffer -), never in a process's arguments; an answer
reaches tg-ask through a file.

Asks, in the state folder (state_dir(), 700): tinyguy-asks/<id>.json (from, to, session,
created, deadline, the asker's pid, expired) and tinyguy-asks/<id>.answer, each mode 600.
tg-reply writes the answer file while the asker waits; once the ask has expired (tg-ask
timed out, was interrupted, or is no longer running) it types
"[late answer from <me> to ask <id>] <answer>" into the asker's window instead. Asks
older than a day are removed by the next tg-ask or tg-reply.

Limits, per session: one message every 3 seconds and 10 a minute (kept in the state
folder). tg-tell and tg-ask are refused inside the 3 seconds; tg-reply waits for its turn.
The session's pause switch, the tmux option @tg_messaging_paused (the agent terminal's tab
row sets it), stops all of them but tg-read.
"""
from __future__ import annotations

import fcntl
import json
import os
import re
import secrets
import signal
import stat
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path

from . import agents as ag
from . import config as cfg

MIN_GAP = 3            # seconds between two messages
PER_MINUTE = 10
MAX_QUEUE = 30         # seconds tg-reply waits for its turn at most
MAX_MESSAGE = 4000     # characters
MAX_ANSWER = 64 * 1024  # bytes, in the answer file
MAX_LATE = 2000        # characters of a late answer typed into the asker's window
DEFAULT_WAIT = 600     # seconds tg-ask waits
MAX_WAIT = 1800
POLL = 1.0             # seconds between tg-ask's looks for the answer file
ASK_TTL = 86400        # seconds an ask's files are kept
PASTE_DELAY = 0.3      # seconds between the paste and Enter
DEFAULT_LINES = 40
MAX_LINES = 2000
ASKS = "tinyguy-asks"
ID_CHARS = "abcdefghijklmnopqrstuvwxyz0123456789"
ID_RE = re.compile(r"[a-z0-9]{1,32}")
PAUSE_OPTION = "@tg_messaging_paused"
OFF = ("Messaging between agents is off on this machine. An admin turns it on in "
       "System settings → Agents.")
PAUSED = ("Messaging is paused in this terminal (the pause switch in the dashboard's "
          "agent tabs). Nothing was sent.")


class TellError(Exception):
    """Why a command refuses; printed, and the command exits 1."""


def tmux(args: list[str], stdin: str | None = None) -> subprocess.CompletedProcess:
    return subprocess.run(["tmux", *args], input=stdin, capture_output=True, text=True, timeout=10, check=False)


class Session:
    """Where the command runs: the tmux session and window, checked."""

    def __init__(self, c: cfg.Config, env: dict | None = None, run=tmux):
        env = os.environ if env is None else env
        self.run = run
        if not c.agents.messaging:
            raise TellError(OFF)
        if not env.get("TMUX") or not env.get("TMUX_PANE"):
            raise TellError("tg-tell, tg-ask, tg-reply and tg-read work only inside an agent terminal "
                            "(the dashboard's agent buttons on a copy or group).")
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

    def deliver(self, target: str, line: str) -> None:
        """Type <line> into <target>'s window and press Enter. The text goes to tmux on
        stdin, never in its arguments."""
        buf = f"tg-tell-{os.getpid()}"
        r = self.run(["load-buffer", "-b", buf, "-"], stdin=line)
        if r.returncode == 0:
            r = self.run(["paste-buffer", "-d", "-p", "-b", buf, "-t", target])
        if r.returncode == 0:
            time.sleep(PASTE_DELAY)     # the agent takes the paste in before Enter
            r = self.run(["send-keys", "-t", target, "Enter"])
        if r.returncode:
            raise TellError("tmux didn't deliver it: " + (r.stderr.strip().splitlines() or ["?"])[-1][:200])


# ------------------------------------------------------------------ the state folder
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
    return _private_dir(Path(env.get("TINYGUY_TELL_TMP", "/tmp")) / f"tinyguy-tell-{uid}", uid)


def _private_dir(d: Path, uid: int | None = None) -> Path:
    """<d>, made 700 if missing; refused when it is a link, someone else's, or open to others."""
    uid = os.getuid() if uid is None else uid
    try:
        os.mkdir(d, 0o700)
    except FileExistsError:
        pass
    st = os.lstat(d)
    if not stat.S_ISDIR(st.st_mode) or st.st_uid != uid or st.st_mode & 0o077:
        raise TellError(f"{d} isn't a private folder of yours; remove it and try again.")
    return d


def take_turn(folder: Path, session: str, now: float | None = None, queue: bool = False,
              sleep=None) -> None:
    """Record a message for <session>, or refuse it when it is too soon after the last
    one or the eleventh in a minute. With <queue> (tg-reply), a message too soon after
    the last one waits for its turn instead, for up to MAX_QUEUE seconds."""
    sleep = sleep or time.sleep
    waited = 0.0
    while True:
        wait = _turn(folder, session, time.time() if now is None else now, queue and waited < MAX_QUEUE)
        if not wait:
            return
        sleep(wait)
        waited += wait
        if now is not None:
            now += wait


def _turn(folder: Path, session: str, now: float, queue: bool) -> float:
    f = folder / ("tinyguy-tell-" + re.sub(r"[^A-Za-z0-9._-]", "_", session) + ".json")
    fd = os.open(f, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "r+") as fh:
        fcntl.flock(fh, fcntl.LOCK_EX)
        try:
            sent = [float(t) for t in json.loads(fh.read() or "[]") if isinstance(t, (int, float))]
        except ValueError:
            sent = []
        sent = [t for t in sent if now - 60 < t <= now]
        if len(sent) >= PER_MINUTE:
            raise TellError(f"{PER_MINUTE} messages in the last minute already; wait "
                            f"{60 - (now - min(sent)):.0f}s.")
        if sent and now - max(sent) < MIN_GAP:
            if queue:
                return MIN_GAP - (now - max(sent))
            raise TellError(f"Wait {MIN_GAP - (now - max(sent)):.0f}s: one message every {MIN_GAP} seconds.")
        sent.append(now)
        fh.seek(0)
        fh.truncate()
        fh.write(json.dumps(sent))
    return 0.0


# ------------------------------------------------------------------ asks
class Asks:
    """The pending asks in <folder>/tinyguy-asks: <id>.json and <id>.answer, mode 600.
    lock() serialises the answer's hand-over between tg-reply and the waiting tg-ask."""

    def __init__(self, folder: Path):
        self.dir = _private_dir(folder / ASKS)

    def record(self, ask_id: str) -> Path:
        return self.dir / f"{ask_id}.json"

    def answer(self, ask_id: str) -> Path:
        return self.dir / f"{ask_id}.answer"

    def lock(self):
        fh = os.fdopen(os.open(self.dir / ".lock", os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600), "r+")
        fcntl.flock(fh, fcntl.LOCK_EX)
        return fh

    def create(self, rec: dict) -> str:
        """Write a new ask's record under a new id; returns the id."""
        for _ in range(20):
            ask_id = "".join(secrets.choice(ID_CHARS) for _ in range(6))
            try:
                fd = os.open(self.record(ask_id), os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
            except FileExistsError:
                continue
            with os.fdopen(fd, "w") as fh:
                fh.write(json.dumps({**rec, "id": ask_id}))
            return ask_id
        raise TellError("No free ask id; try again.")

    def load(self, ask_id: str) -> dict | None:
        try:
            fd = os.open(self.record(ask_id), os.O_RDONLY | os.O_NOFOLLOW)
        except OSError:
            return None
        with os.fdopen(fd) as fh:
            try:
                rec = json.loads(fh.read())
            except ValueError:
                return None
        return rec if isinstance(rec, dict) else None

    def write(self, path: Path, text: str) -> None:
        """Write <path> whole, mode 600: a temporary file in the same folder, then renamed."""
        fd, tmp = tempfile.mkstemp(dir=self.dir, prefix=".tmp-")
        try:
            with os.fdopen(fd, "w") as fh:
                fh.write(text)
            os.replace(tmp, path)
        except BaseException:
            os.unlink(tmp)
            raise

    def remove(self, ask_id: str) -> None:
        self.record(ask_id).unlink(missing_ok=True)
        self.answer(ask_id).unlink(missing_ok=True)

    def clean(self, now: float | None = None) -> None:
        """Remove the files of asks older than a day."""
        now = time.time() if now is None else now
        for p in self.dir.iterdir():
            if p.name == ".lock":
                continue
            try:
                if now - p.lstat().st_mtime > ASK_TTL:
                    p.unlink()
            except OSError:
                pass


def _alive(pid) -> bool:
    if not isinstance(pid, int) or pid <= 0:
        return False
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


def waiting(rec: dict, now: float | None = None) -> bool:
    """Is the asker still waiting for this ask's answer?"""
    now = time.time() if now is None else now
    return (not rec.get("expired") and isinstance(rec.get("deadline"), (int, float))
            and now < rec["deadline"] + 5 and _alive(rec.get("pid")))


# ------------------------------------------------------------------ message text
def one_line(text: str) -> str:
    """Printable characters on one line: a newline would press Enter in the middle."""
    return " ".join("".join(ch if ch.isprintable() or ch in "\t\n" else " " for ch in text).split())


def printable(text: str) -> str:
    """Printable characters, newlines and tabs; other control characters become spaces."""
    return "".join(ch if ch.isprintable() or ch in "\t\n" else " " for ch in text)


def tell_envelope(me: str, text: str) -> str:
    return f"[from {me}: to answer, run  tg-tell {me} '<answer>'] {text}"


def ask_envelope(me: str, ask_id: str, text: str) -> str:
    return (f"[from {me}, ask {ask_id}: answer with  tg-reply {ask_id} '<answer>'  "
            f"(or  tg-reply {ask_id} -  with the answer on stdin)] {text}")


def late_envelope(me: str, ask_id: str, answer: str) -> str:
    return f"[late answer from {me} to ask {ask_id}] {one_line(answer)[:MAX_LATE]}"


def _message(words: list[str], stdin, usage: str) -> str:
    text = " ".join(words)
    if not words:
        src = stdin if stdin is not None else sys.stdin
        text = "" if src.isatty() else src.read(MAX_MESSAGE + 1)
    text = one_line(text)
    if not text:
        raise TellError(f"No message: {usage}")
    if len(text) > MAX_MESSAGE:
        raise TellError(f"The message is longer than {MAX_MESSAGE} characters.")
    return text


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
        raise TellError(PAUSED)
    text = _message(words, stdin, "tg-tell <agent> <message...>")
    take_turn(folder or state_dir(env), s.session)
    s.deliver(target, tell_envelope(s.me, text))
    return f"Sent to {agent}."


def ask(argv: list[str], c: cfg.Config | None = None, env: dict | None = None, run=tmux,
        stdin=None, folder: Path | None = None, poll: float | None = None) -> tuple[str, int]:
    """Send a question and wait for its answer. Returns (what to print, exit code):
    0 with the answer, 3 when none came in time (or tg-ask was interrupted)."""
    usage = "usage: tg-ask <agent> [--wait SECONDS] <message...>   (or the message on stdin)"
    if len(argv) < 1 or argv[0] in ("-h", "--help"):
        raise TellError(usage)
    agent, words, wait = argv[0], argv[1:], DEFAULT_WAIT
    if words and (words[0] == "--wait" or words[0].startswith("--wait=")):
        if words[0] == "--wait":
            value, words = (words[1] if len(words) > 1 else ""), words[2:]
        else:
            value, words = words[0][len("--wait="):], words[1:]
        if not value.isdigit() or not 0 < int(value) <= MAX_WAIT:
            raise TellError(f"--wait takes a number of seconds from 1 to {MAX_WAIT}.")
        wait = int(value)
    s = Session(c or cfg.load(), env, run)
    if agent == s.me:
        raise TellError("That is this agent's own window.")
    target = s.target(agent)
    if s.paused():
        raise TellError(PAUSED)
    text = _message(words, stdin, "tg-ask <agent> <message...>")
    folder = folder or state_dir(env)
    asks = Asks(folder)
    asks.clean()
    take_turn(folder, s.session)
    now = time.time()
    ask_id = asks.create({"from": s.me, "to": agent, "session": s.session, "created": now,
                          "deadline": now + wait, "pid": os.getpid(), "expired": False})
    try:
        s.deliver(target, ask_envelope(s.me, ask_id, text))
    except BaseException:
        asks.remove(ask_id)
        raise
    return _wait(asks, ask_id, agent, now + wait, wait, POLL if poll is None else poll)


class _Stop(Exception):
    """SIGTERM or SIGHUP while tg-ask waits."""


def _stop(signum, frame):
    raise _Stop()


def _wait(asks: Asks, ask_id: str, agent: str, deadline: float, wait: int, poll: float) -> tuple[str, int]:
    answer_file = asks.answer(ask_id)
    old = {}
    if threading.current_thread() is threading.main_thread():
        for sig in (signal.SIGTERM, signal.SIGHUP):
            old[sig] = signal.signal(sig, _stop)
    try:
        try:
            while time.time() < deadline:
                if answer_file.exists():
                    break
                time.sleep(poll)
        except (KeyboardInterrupt, _Stop):
            pass
        with asks.lock():
            try:
                fd = os.open(answer_file, os.O_RDONLY | os.O_NOFOLLOW)
            except FileNotFoundError:
                fd = None
            if fd is not None:
                with os.fdopen(fd) as fh:
                    answer = fh.read()
                asks.remove(ask_id)
                return f"[answer from {agent}]\n{answer}", 0
            rec = asks.load(ask_id)
            if rec is not None:
                rec["expired"] = True
                asks.write(asks.record(ask_id), json.dumps(rec))
    finally:
        for sig, h in old.items():
            signal.signal(sig, h)
    return (f"{agent} hasn't answered ask {ask_id} yet (waited up to {wait} seconds). If it "
            f"answers later, the answer will be typed into this window as "
            f"\"[late answer from {agent} to ask {ask_id}] <answer>\"."), 3


def reply(argv: list[str], c: cfg.Config | None = None, env: dict | None = None, run=tmux,
          stdin=None, folder: Path | None = None, sleep=None) -> str:
    usage = "usage: tg-reply <id> <answer...>   (or  tg-reply <id> -  with the answer on stdin)"
    if len(argv) < 2 or argv[0] in ("-h", "--help"):
        raise TellError(usage)
    ask_id, words = argv[0], argv[1:]
    if not ID_RE.fullmatch(ask_id):
        raise TellError(f"{ask_id!r} isn't an ask id (letters a-z and digits).")
    s = Session(c or cfg.load(), env, run)
    if words == ["-"]:
        src = stdin if stdin is not None else sys.stdin
        answer = "" if src.isatty() else src.read(MAX_ANSWER + 1)
    else:
        answer = " ".join(words)
    answer = printable(answer).strip("\n")
    if not answer.strip():
        raise TellError(f"No answer: {usage[7:]}")
    note = ""
    raw = answer.encode()
    if len(raw) > MAX_ANSWER:
        answer = raw[:MAX_ANSWER].decode(errors="ignore")
        note = f" The answer was longer than {MAX_ANSWER // 1024} KB; only the first {MAX_ANSWER // 1024} KB went."
    folder = folder or state_dir(env)
    asks = Asks(folder)
    asks.clean()
    rec = asks.load(ask_id)
    if rec is None or rec.get("session") != s.session or rec.get("to") != s.me:
        raise TellError(f"There is no ask {ask_id} for {s.me} in this terminal.")
    if s.paused():
        raise TellError(PAUSED)
    take_turn(folder, s.session, queue=True, sleep=sleep)
    asker = rec.get("from", "")
    with asks.lock():
        rec = asks.load(ask_id)
        if rec is None:
            raise TellError(f"There is no ask {ask_id} for {s.me} in this terminal.")
        if asks.answer(ask_id).exists():
            raise TellError(f"Ask {ask_id} is already answered.")
        if waiting(rec):
            asks.write(asks.answer(ask_id), answer)
            return f"Answered ask {ask_id}: {asker} was waiting and has the answer.{note}"
        asks.remove(ask_id)         # taken: a second tg-reply finds no ask
    # The asker stopped waiting: type the answer into its window.
    try:
        s.deliver(s.target(asker), late_envelope(s.me, ask_id, answer))
    except BaseException:
        asks.write(asks.record(ask_id), json.dumps(rec))
        raise
    cut = " (cut to its first 2000 characters, on one line)" if len(one_line(answer)) > MAX_LATE else " (on one line)"
    return f"{asker} had stopped waiting for ask {ask_id}; the answer was typed into its window{cut}."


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


COMMANDS = {"tell": "tg-tell", "ask": "tg-ask", "reply": "tg-reply", "read": "tg-read"}


def main(argv: list[str] | None = None) -> int:
    argv = sys.argv[1:] if argv is None else argv
    if not argv or argv[0] not in COMMANDS:
        print("usage: python3 -m tinyguy.tell tell|ask|reply|read ...", file=sys.stderr)
        return 2
    what, rest = argv[0], argv[1:]
    try:
        if what == "ask":
            out, code = ask(rest)
            print(out)
            return code
        print({"tell": tell, "reply": reply, "read": read}[what](rest))
    except TellError as e:
        print(f"{COMMANDS[what]}: {e}", file=sys.stderr)
        return 1
    except cfg.ConfigError as e:
        print(f"this machine's config doesn't load: {e}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
