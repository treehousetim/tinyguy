"""Remote Control's state for a person's copies and groups, as the API reports it.

Remote Control is on for a copy or group while ~/.config/tinyguy/rc/<name> exists; the copy's
agent terminal (tmux session claude-<name>) then runs Claude in its "claude" window with
`--remote-control <session name>` (bin/claude-shell; systemd/user/tinyguy-rc@.service starts
it). What is read, as the person (u_facts, through the account helper's run_as):

- the mark;
- the "claude" window of the tmux session: when its screen last changed, and its pane's process;
- under that pane, the Claude process started with --remote-control: its session name (from its
  command line) and when it started (/proc);
- Claude Code's bridge-pointer.json for the folder (~/.claude/projects/<folder key>/), which
  holds the Remote Control session's id while that Claude runs: the session's address on
  claude.ai. The file is Claude Code's own; when it isn't there or doesn't match the running
  Claude, the address is left out.

Whether the Claude app or claude.ai has the session open isn't readable on the machine.
"""
from __future__ import annotations

import json
import os
import re
import subprocess
from pathlib import Path

AGENT = "claude"
NAME_MAX = 64            # the longest session name made here
IDLE_AFTER = 300         # seconds without a screen change before a running session is idle
KEY_MAX = 200            # Claude Code hashes longer folder keys; those aren't worked out here
_ID_RE = re.compile(r"[A-Za-z0-9_-]{1,256}")


def session_name(account: str, name: str) -> str:
    """The name Remote Control shows in the Claude app: tg-<account>-<copy or group>, at most
    NAME_MAX characters. bin/claude-shell makes the same one."""
    return f"tg-{account}-{name}"[:NAME_MAX]


def folder_key(path: str) -> str:
    """Claude Code's folder name under ~/.claude/projects for a working folder: every
    character other than a letter or digit becomes '-'. "" for a key longer than KEY_MAX."""
    key = re.sub(r"[^a-zA-Z0-9]", "-", path)
    return key if len(key) <= KEY_MAX else ""


def session_url(session_id: str) -> str:
    """The address of a Remote Control session on claude.ai, from its id (cse_… is shown as
    session_…)."""
    if not isinstance(session_id, str) or not _ID_RE.fullmatch(session_id):
        return ""
    if session_id.startswith("cse_"):
        session_id = "session_" + session_id[4:]
    return f"https://claude.ai/code/{session_id}"


def rc_arg(argv: list[str]) -> str | None:
    """The session name given to --remote-control (or --rc) in a command line; None when the
    command has no such option, "" when it has one without a name."""
    for i, a in enumerate(argv):
        for opt in ("--remote-control", "--rc"):
            if a == opt:
                nxt = argv[i + 1] if i + 1 < len(argv) else ""
                return "" if nxt.startswith("-") else nxt
            if a.startswith(opt + "="):
                return a[len(opt) + 1:]
    return None


def tmux_session(name: str) -> str:
    return "claude-" + re.sub(r"[.:]", "_", name)


def describe(account: str, name: str, facts: dict, now: int) -> dict:
    """One copy's or group's Remote Control, from u_facts' entry:
    {on, state, session_name, agent, started_at?, last_activity?, url?}.

    state: off (Remote Control isn't on); offline (it is on, and no Claude with Remote Control
    runs in the agent terminal: it is starting, restarting, or stopped); connected (that Claude
    runs and its screen changed in the last IDLE_AFTER seconds); idle (it runs, and its screen
    hasn't changed for longer). Times are seconds since 1970. session_name is the running
    Claude's; with none running, the one the next start gives."""
    out = {"on": bool(facts.get("on")), "state": "off", "session_name": session_name(account, name), "agent": AGENT}
    if not out["on"]:
        return out
    proc = facts.get("process") or {}
    activity = facts.get("activity")
    if not proc:
        out["state"] = "offline"
        if isinstance(activity, int) and activity > 0:
            out["last_activity"] = activity
        return out
    if proc.get("session_name"):
        out["session_name"] = proc["session_name"]
    if isinstance(proc.get("started"), int):
        out["started_at"] = proc["started"]
    if isinstance(activity, int) and activity > 0:
        out["last_activity"] = activity
    out["state"] = "idle" if isinstance(activity, int) and activity > 0 and now - activity >= IDLE_AFTER else "connected"
    ptr = facts.get("pointer") or {}
    if ptr.get("session_id") and (ptr.get("pid") is None or ptr.get("pid") == proc.get("pid")):
        url = session_url(ptr["session_id"])
        if url:
            out["url"] = url
    return out


# ----------------------------------------------------------------- read as the person
def _procs() -> dict[int, tuple[int, int]]:
    """{pid: (parent pid, start time in clock ticks since boot)} from /proc."""
    out = {}
    try:
        pids = os.listdir("/proc")
    except OSError:
        return out
    for d in pids:
        if not d.isdigit():
            continue
        try:
            stat = Path(f"/proc/{d}/stat").read_text()
        except OSError:
            continue
        fields = stat[stat.rfind(")") + 2:].split()
        try:
            out[int(d)] = (int(fields[1]), int(fields[19]))
        except (IndexError, ValueError):
            continue
    return out


def _boot_time() -> int:
    try:
        for line in Path("/proc/stat").read_text().splitlines():
            if line.startswith("btime "):
                return int(line.split()[1])
    except (OSError, ValueError):
        pass
    return 0


def _argv(pid: int) -> list[str]:
    try:
        return Path(f"/proc/{pid}/cmdline").read_bytes().decode(errors="replace").split("\0")[:-1]
    except OSError:
        return []


def _rc_process(pane_pid: int, procs: dict, boot: int, tick: int) -> dict:
    """The process under a pane started with --remote-control: {pid, session_name, started}."""
    children: dict[int, list[int]] = {}
    for pid, (ppid, _) in procs.items():
        children.setdefault(ppid, []).append(pid)
    todo, seen = [pane_pid], set()
    while todo:
        pid = todo.pop(0)
        if pid in seen or len(seen) > 64:
            continue
        seen.add(pid)
        name = rc_arg(_argv(pid)[1:])
        if name is not None and pid != pane_pid:
            started = boot + procs[pid][1] // tick if boot and pid in procs else None
            return {"pid": pid, "session_name": name, "started": started}
        todo.extend(sorted(children.get(pid, [])))
    return {}


def _pointer(home: Path, folder: Path) -> dict:
    """Claude Code's bridge-pointer.json for a folder: {session_id, pid}; {} when there is none."""
    try:
        key = folder_key(os.path.realpath(folder))
        if not key:
            return {}
        data = json.loads((home / ".claude" / "projects" / key / "bridge-pointer.json").read_text())
    except (OSError, ValueError):
        return {}
    if not isinstance(data, dict) or not isinstance(data.get("sessionId"), str):
        return {}
    pid = data.get("pid")
    return {"session_id": data["sessionId"], "pid": pid if isinstance(pid, int) and not isinstance(pid, bool) else None}


def u_facts(home: str, names: list[str]) -> dict:
    """For the account helper's rc_status, run as the person: each name's mark, its Claude
    window's last screen change, the Remote Control process and Claude Code's bridge pointer."""
    h = Path(home)
    on = {n: (h / ".config" / "tinyguy" / "rc" / n).is_file() for n in names}
    out: dict = {n: {"on": on[n]} for n in names}
    if not any(on.values()):
        return out
    windows: dict[str, tuple[int, int]] = {}
    try:
        r = subprocess.run(["tmux", "list-windows", "-a", "-F",
                            "#{session_name}\t#{window_name}\t#{window_activity}\t#{pane_pid}"],
                           capture_output=True, text=True, timeout=10, check=False)
        for line in r.stdout.splitlines() if r.returncode == 0 else []:
            x = line.split("\t")
            if len(x) == 4 and x[1] == AGENT and x[2].isdigit() and x[3].isdigit():
                windows[x[0]] = (int(x[2]), int(x[3]))
    except (OSError, subprocess.SubprocessError):
        pass
    procs = _procs() if windows else {}
    boot, tick = _boot_time(), os.sysconf("SC_CLK_TCK")
    for n in names:
        w = windows.get(tmux_session(n))
        if not on[n] or w is None:
            continue
        out[n]["activity"] = w[0]
        proc = _rc_process(w[1], procs, boot, tick) if procs else {}
        if proc:
            out[n]["process"] = proc
            out[n]["pointer"] = _pointer(h, h / "projects" / n)
    return out
