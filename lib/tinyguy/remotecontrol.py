"""Remote Control's state for a person's copies and groups, as the API reports it.

Remote Control is on for a copy or group while ~/.config/tinyguy/rc/<name> exists; the copy's
agent terminal (tmux session claude-<name>) then runs Claude in its "claude" window with
`--remote-control <session name>` (bin/claude-shell; systemd/user/tinyguy-rc@.service starts
it).

The session's name (title) is `<machine prefix> · <repository prefix> · <copy name>` for a copy
outside a group and `<machine prefix> · <group prefix>` for a group; empty parts are left out,
and it is cut to NAME_MAX characters. The machine prefix is [remote_control] prefix in the
machine's config (default: default_prefix of the dashboard's address); the repository
prefix, the copy name and the group prefix are on the person's list (lists.PersonalList
repo_names, rc_name), and default to the repository's name, the copy's checked-out branch and
the group's label. When two of a person's sessions would have the same title, each gets
` · <its copy or group name>` added. A running Claude is renamed by typing `/rename <title>`
into its window (u_sync), only while nobody is typing there.

What is read, as the person (u_facts, through the account helper's run_as):

- the mark;
- the "claude" window of the tmux session: when its screen last changed, and its pane's process;
- under that pane, the Claude process started with --remote-control: its session name (the
  title u_sync last typed into that same process, else its command line's) and when it
  started (/proc);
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
import sys
import tempfile
import time
from collections import Counter
from pathlib import Path

from . import config as cfg

AGENT = "claude"
NAME_MAX = 64            # the longest session name made here
SEP = " · "              # between the parts of a session name
TYPING_WINDOW = 20       # seconds since a terminal attached to the session was last used: no renaming
IDLE_AFTER = 300         # seconds without a screen change before a running session is idle
KEY_MAX = 200            # Claude Code hashes longer folder keys; those aren't worked out here
_ID_RE = re.compile(r"[A-Za-z0-9_-]{1,256}")


# ----------------------------------------------------------------- session names
def default_prefix(fqdn: str) -> str:
    """The machine prefix when none is set: the first label of the dashboard's address, after
    a leading "tinyguy" label when two or more labels follow it (tinyguy.example.com ->
    example, tinyguy.dev.example.com -> dev, tinyguy.com -> tinyguy)."""
    labels = [x for x in fqdn.lower().split(".") if x]
    if len(labels) >= 3 and labels[0] == "tinyguy":
        labels = labels[1:]
    return labels[0] if labels else ""


def machine_prefix(c: cfg.Config) -> str:
    """The machine prefix in effect: [remote_control] prefix, else default_prefix."""
    return c.remote_control.prefix or default_prefix(c.dashboard_fqdn)


def repo_default(repo: str) -> str:
    """The repository prefix when none is set: the repository's name (Org/web -> web)."""
    return repo.rsplit("/", 1)[-1]


def spec(lst, machine: str) -> dict:
    """What titles() needs for a person's sessions (<lst>: their lists.PersonalList), as JSON
    for run_as: {name: {"kind": "copy" or "group", "parts": [machine, middle, last]}} for every
    group and every copy outside one. A copy's last part "" is its checked-out branch (read
    where the copy is); a group's is always ""."""
    out = {}
    for s in lst.sessions:
        if isinstance(s, cfg.Workspace):
            out[s.name] = {"kind": "group", "parts": [machine, s.rc_name or s.label, ""]}
        else:
            out[s.name] = {"kind": "copy", "parts": [machine, lst.repo_name(s.repo) or repo_default(s.repo),
                                                     s.rc_name]}
    return out


def branch(folder: Path) -> str:
    """The branch checked out in a git folder (.git/HEAD, or the HEAD a .git file points to);
    "" when HEAD is detached or can't be read."""
    try:
        git = folder / ".git"
        if git.is_file():
            line = git.read_text(errors="replace").strip()
            if not line.startswith("gitdir:"):
                return ""
            git = folder / line[len("gitdir:"):].strip()
        head = (git / "HEAD").read_text(errors="replace").strip()
    except OSError:
        return ""
    return head[len("ref: refs/heads/"):] if head.startswith("ref: refs/heads/") else ""


def _cut(text: str, n: int = NAME_MAX) -> str:
    """<text> at most <n> characters, without a separator left at its end."""
    out = text[:n].rstrip()
    return out[:-1].rstrip() if out.endswith(SEP.strip()) and out[:-1].endswith(" ") else out


def titles(home: str, sp: dict) -> dict:
    """{name: {"title": str, "branch"?: str}} for spec()'s answer. "branch": a copy's checked-out
    branch (in <home>/projects/<name>), when it has one; a copy without a copy name gets it as
    its last part, else its name. Titles two or more sessions
    share get SEP + the copy's or group's name added."""
    out: dict = {}
    for name, e in sp.items():
        parts = list(e.get("parts") or [])
        out[name] = {}
        if e.get("kind") == "copy" and len(parts) == 3:
            b = branch(Path(home) / "projects" / name)
            if b:
                out[name]["branch"] = b
            parts[2] = parts[2] or b or name
        out[name]["title"] = _cut(SEP.join(str(x) for x in parts if x))
    counts = Counter(e["title"] for e in out.values())
    shared = {t for t, k in counts.items() if k > 1}
    for name, e in out.items():
        if e["title"] in shared:
            tail = SEP + name
            e["title"] = _cut(_cut(e["title"], NAME_MAX - len(tail)) + tail)
    return out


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


def describe(name: str, facts: dict, now: int, want: str = "") -> dict:
    """One copy's or group's Remote Control, from u_facts' entry:
    {on, state, session_name, agent, started_at?, last_activity?, url?}.

    state: off (Remote Control isn't on); offline (it is on, and no Claude with Remote Control
    runs in the agent terminal: it is starting, restarting, or stopped); connected (that Claude
    runs and its screen changed in the last IDLE_AFTER seconds); idle (it runs, and its screen
    hasn't changed for longer). Times are seconds since 1970. session_name is the running
    Claude's; with none running, <want> (titles(): the one the next start gives)."""
    out = {"on": bool(facts.get("on")), "state": "off", "session_name": want, "agent": AGENT}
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
    typed = _read_typed(h)
    for n in names:
        w = windows.get(tmux_session(n))
        if not on[n] or w is None:
            continue
        out[n]["activity"] = w[0]
        proc = _rc_process(w[1], procs, boot, tick) if procs else {}
        if proc:
            t = typed.get(n) or {}
            if t.get("pid") == proc["pid"] and isinstance(t.get("title"), str):
                proc["session_name"] = t["title"]
            out[n]["process"] = proc
            out[n]["pointer"] = _pointer(h, h / "projects" / n)
    return out


# ----------------------------------------------------------------- renaming, as the person
def _windows() -> dict[str, int]:
    """{tmux session: its "claude" window's pane pid}."""
    out = {}
    try:
        r = subprocess.run(["tmux", "list-windows", "-a", "-F", "#{session_name}\t#{window_name}\t#{pane_pid}"],
                           capture_output=True, text=True, timeout=10, check=False)
        for line in r.stdout.splitlines() if r.returncode == 0 else []:
            x = line.split("\t")
            if len(x) == 3 and x[1] == AGENT and x[2].isdigit():
                out[x[0]] = int(x[2])
    except (OSError, subprocess.SubprocessError):
        pass
    return out


def _typed_file(home: Path) -> Path:
    return home / ".config" / "tinyguy" / "rc-titles.json"


def _read_typed(home: Path) -> dict:
    """The titles u_sync typed: {name: {"pid": int, "title": str}}."""
    try:
        d = json.loads(_typed_file(home).read_text())
    except (OSError, ValueError):
        return {}
    return {k: v for k, v in d.items() if isinstance(v, dict)} if isinstance(d, dict) else {}


def _write_typed(home: Path, typed: dict) -> None:
    f = _typed_file(home)
    try:
        f.parent.mkdir(parents=True, exist_ok=True)
        fd, tmp = tempfile.mkstemp(dir=f.parent, prefix=".rc-titles.")
        with os.fdopen(fd, "w") as fh:
            json.dump(typed, fh, indent=1, sort_keys=True, ensure_ascii=False)
        os.replace(tmp, f)
    except OSError:
        pass


_ESC_RE = re.compile(r"\x1b(?:\[([0-9;:?]*)([@-~])|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])")
_BOX = "│┃|"


def _cells(screen: str) -> list[list[tuple[str, bool, bool]]]:
    """The screen's lines as cells (character, dim, reverse), from tmux capture-pane -e: SGR 2
    starts dim and 22 or 0 ends it, 7 starts reverse and 27 or 0 ends it; other escapes are
    left out."""
    lines: list[list[tuple[str, bool, bool]]] = [[]]
    dim = rev = False
    i = 0
    while i < len(screen):
        ch = screen[i]
        if ch == "\x1b":
            m = _ESC_RE.match(screen, i)
            if not m:
                i += 1
                continue
            if m.group(2) == "m":
                ps = [int(x) if x.isdigit() else 0 for x in re.split(r"[;:]", m.group(1) or "0")]
                j = 0
                while j < len(ps):
                    p = ps[j]
                    if p in (38, 48, 58):       # a color: 5;n or 2;r;g;b follows
                        j += 3 if j + 1 < len(ps) and ps[j + 1] == 5 else 5
                        continue
                    if p == 0:
                        dim = rev = False
                    elif p == 2:
                        dim = True
                    elif p == 22:
                        dim = False
                    elif p == 7:
                        rev = True
                    elif p == 27:
                        rev = False
                    j += 1
            i = m.end()
            continue
        if ch == "\n":
            lines.append([])
        elif ch >= " ":
            lines[-1].append((ch, dim, rev))
        i += 1
    return lines


def prompt_empty(screen: str) -> bool:
    """Whether a Claude window's screen (tmux capture-pane -p -e) shows Claude's prompt with
    nothing typed in it: the last line that starts (after box edges and spaces) with ">" or
    "❯" and a space has only spaces and dim text (the placeholder) after it. One reverse-video
    cell right after the marker is the cursor: a space, dim, or followed by dim text (the
    placeholder's first letter). A menu line ("❯ 1. Yes") or a draft is not empty."""
    for line in reversed(_cells(screen)):
        a, b = 0, len(line)
        while a < b and (line[a][0].isspace() or line[a][0] in _BOX):
            a += 1
        while b > a and (line[b - 1][0].isspace() or line[b - 1][0] in _BOX):
            b -= 1
        cells = line[a:b]
        if not cells or cells[0][0] not in ">❯":
            continue
        if len(cells) > 1 and not cells[1][0].isspace():
            continue
        rest = cells[2:]
        if rest and rest[0][2]:
            ch, dim, _ = rest[0]
            if not (ch.isspace() or dim or (len(rest) > 1 and rest[1][1])):
                return False
            rest = rest[1:]
        return all(ch.isspace() or dim for ch, dim, _ in rest)
    return False


def _tmux(*args: str) -> subprocess.CompletedProcess | None:
    try:
        return subprocess.run(["tmux", *args], capture_output=True, text=True, timeout=10, check=False)
    except (OSError, subprocess.SubprocessError):
        return None


def _safe_to_type(session: str) -> bool:
    """Nobody used a terminal attached to <session> in the last TYPING_WINDOW seconds, and its
    Claude window shows an empty prompt."""
    r = _tmux("list-clients", "-t", f"={session}", "-F", "#{client_activity}")
    if r is None or r.returncode:
        return False
    now = time.time()
    if any(x.isdigit() and now - int(x) < TYPING_WINDOW for x in r.stdout.split()):
        return False
    r = _tmux("capture-pane", "-p", "-e", "-t", f"={session}:{AGENT}")
    return r is not None and r.returncode == 0 and prompt_empty(r.stdout)


def _rename(session: str, title: str) -> bool:
    """Type /rename <title> and Enter into <session>'s Claude window."""
    target = f"={session}:{AGENT}"
    r = _tmux("send-keys", "-t", target, "-l", f"/rename {title}")
    if r is None or r.returncode:
        return False
    r = _tmux("send-keys", "-t", target, "Enter")
    return r is not None and r.returncode == 0


def u_sync(home: str, sp: dict, rename: bool) -> dict:
    """Run as the person: for every name in spec()'s answer, {"want": its title, "branch"?,
    "now"?: the running Claude's title, "pending"?: True, "on": the mark exists}. With
    <rename>, a running Claude whose title isn't <want> is renamed (/rename typed into its
    window) when that is safe (_safe_to_type); otherwise, or without <rename>, it is
    "pending". The titles typed are kept per process in ~/.config/tinyguy/rc-titles.json."""
    h = Path(home)
    want = titles(home, sp)
    out: dict = {}
    for n, t in want.items():
        out[n] = {"want": t["title"], **({"branch": t["branch"]} if t.get("branch") else {}),
                  "on": (h / ".config" / "tinyguy" / "rc" / n).is_file()}
    windows = _windows()
    panes = {n: windows[tmux_session(n)] for n in out if tmux_session(n) in windows}
    if not panes:
        return out
    procs, boot, tick = _procs(), _boot_time(), os.sysconf("SC_CLK_TCK")
    typed, kept = _read_typed(h), {}
    for n, pane in panes.items():
        proc = _rc_process(pane, procs, boot, tick) if procs else {}
        if not proc:
            continue
        t = typed.get(n) or {}
        now = t["title"] if t.get("pid") == proc["pid"] and isinstance(t.get("title"), str) else proc["session_name"]
        if now != out[n]["want"]:
            if rename and _safe_to_type(tmux_session(n)) and _rename(tmux_session(n), out[n]["want"]):
                now = out[n]["want"]
            else:
                out[n]["pending"] = True
        if now != proc["session_name"]:
            kept[n] = {"pid": proc["pid"], "title": now}
        out[n]["now"] = now
    if kept != {n: v for n, v in typed.items() if n in out}:
        _write_typed(h, {**{n: v for n, v in typed.items() if n not in out}, **kept})
    return out


def main(argv: list[str] | None = None) -> int:
    """`python3 -m tinyguy.remotecontrol title <name>`, run by bin/claude-shell as the person:
    the title of their copy's or group's Remote Control session. Exit 1, printing nothing,
    when it can't be worked out."""
    argv = sys.argv[1:] if argv is None else argv
    if len(argv) != 2 or argv[0] != "title":
        return 1
    try:
        from . import lists
        sp = spec(lists.load_mine(), machine_prefix(cfg.load()))
        title = titles(os.environ.get("HOME") or str(Path.home()), sp)[argv[1]]["title"]
    except Exception:  # noqa: BLE001  (claude-shell then uses its own name)
        return 1
    if not title:
        return 1
    print(title)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
