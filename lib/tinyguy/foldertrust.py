"""The coding agents' folder trust, recorded for the copies whose repository an admin chose.

Claude Code, Codex CLI and Grok Build each ask, the first time they start in a folder,
whether its files are trusted ("Is this a project you created or one you trust?").
Until the person answers yes, the agent holds back what the folder itself configures:
its settings, hooks, MCP servers and instructions. The question has to be answered in a
terminal, which is hard on a phone (Remote Control). Tiny Guy records the answer as yes,
in the person's own files and as the person, for these copies on their list:

- a copy from the catalog (origin "catalog");
- a copy an admin gave them (origin "given:<login>");
- a copy from earlier releases' shared list, which admins kept (origin "migrated");
- a New copy of a repository already on the list (origin "list"), while that repository
  is a catalog entry that isn't removed.

A copy the person added from their own GitHub (origin "github") keeps the question. A
group's folder (~/projects/<group>, where the group's agent runs) is trusted when every
copy in the group is. A copy inside a group's folder gets its own record: Claude Code and
Grok Build don't let a folder's record cover a separate git repository inside it.

Records are only added, never removed: one the person made stays, and so does one Tiny
Guy wrote when a copy or group no longer qualifies (its catalog entry removed, a copy from
GitHub added to the group).

Where each agent keeps the answer (<folder>: the folder's real path, links followed, as
each agent records it; only folders inside ~/projects, never ~/projects or above it):
  claude  ~/.claude.json: projects["<folder>"].hasTrustDialogAccepted = true. Edited under
          ~/.claude.json.lock (a folder: the lock Claude Code takes for its own writes),
          every other key kept, written to a file beside it and renamed over it. A file
          that doesn't exist is made with only that entry.
  codex   ~/.codex/config.toml: [projects."<folder>"] trust_level = "trusted".
  grok    ~/.grok/trusted_folders.toml: [folders."<folder>"] trusted = true and
          decided_at (Unix time), under trusted_folders.toml.lock (Grok Build's own lock).
  agy     keeps its answer in its own binary state, with no setting to write: it asks.
An answer already recorded in the Codex or Grok file (trusted or not) is left as it is.
Only the turned-on agents' files are written ([agents]): nothing for Claude Code while
`claude = false`.

When: the clone job, after the clone moves into place (`python3 -m tinyguy.foldertrust
mine <copy>`, as the person); `render workspace`, `groups` and `ungroup` (a group's
folder made, its copies moved in or out); the agents job's step for each person
(Helper.ensure_person_agents: Save on the Agents tab, which turning Claude Code on is);
and once for every person on upgrade (migration 0004).

    python3 -m tinyguy.foldertrust mine [<copy or group>...]   as the person: their list
"""
from __future__ import annotations

import contextlib
import fcntl
import json
import os
import sys
import tempfile
import time
from pathlib import Path

from . import config as cfg

# The agents with a folder-trust question whose answer is a setting in a file.
AGENTS = ("claude", "codex", "grok")
LABELS = {"claude": "Claude Code", "codex": "Codex CLI", "grok": "Grok Build"}
CLAUDE_FILE = ".claude.json"
CODEX_FILE = ".codex/config.toml"
GROK_FILE = ".grok/trusted_folders.toml"
# Claude Code's lock on ~/.claude.json (proper-lockfile): a folder, stale when its time is
# this many seconds old (its holder renews it while it holds it).
CLAUDE_LOCK_STALE = 10.0
LOCK_WAIT = 15.0


def qualifies(p: cfg.Project, c: cfg.Config) -> bool:
    """Is the copy <p> one whose folder trust Tiny Guy records (the module docstring)?"""
    o = p.origin or ""
    if o in ("catalog", "migrated") or o.startswith("given:"):
        return True
    if o == "list":
        return c.catalog_entry(p.repo) is not None
    return False


def agents_on(c: cfg.Config) -> list[str]:
    """The turned-on agents whose trust Tiny Guy records."""
    return [a for a in AGENTS if c.agents.on(a)]


def folders(c: cfg.Config, lst, names: list[str] | None = None) -> list[str]:
    """The folders (paths under ~) of <lst> (a lists.PersonalList) whose trust is recorded:
    projects/<copy> for each copy that qualifies, projects/<group> for each group whose
    copies all do. <names>: only these; a copy's name also picks its group, a group's
    name also picks its copies."""
    pick = None if names is None else set(names)

    def picked(*ns: str) -> bool:
        return pick is None or any(n in pick for n in ns)

    out: list[str] = []
    for p in lst.copies:
        w = lst.workspace_of(p.name)
        if picked(p.name, *([w.name] if w else [])) and qualifies(p, c):
            out.append(f"projects/{p.name}")
    for w in lst.groups:
        members = []
        for m in w.members:
            try:
                members.append(lst.copy(m.name))
            except KeyError:
                members.append(m)
        if members and picked(w.name, *(m.name for m in members)) and all(qualifies(m, c) for m in members):
            out.append(f"projects/{w.name}")
    return out


# ------------------------------------------------------------------ writing, as the person
def _write(p: Path, text: str) -> None:
    """<text> into <p> through a file beside it, renamed over it (the file is never
    truncated), keeping the file's mode (0600 for a new one)."""
    try:
        mode = p.stat().st_mode & 0o777
    except FileNotFoundError:
        mode = 0o600
    p.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=p.parent, prefix=f".{p.name}.tinyguy-")
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(text)
            fh.flush()
            os.fsync(fh.fileno())
        os.chmod(tmp, mode)
        os.replace(tmp, p)
    except BaseException:
        with contextlib.suppress(OSError):
            os.unlink(tmp)
        raise


@contextlib.contextmanager
def lock_dir(path: str, stale: float = CLAUDE_LOCK_STALE, wait: float | None = None):
    """Hold the lock folder <path> (proper-lockfile's form, which Claude Code uses): made
    with mkdir, taken over when its time is older than <stale> seconds, removed at the
    end. TimeoutError after <wait> seconds (LOCK_WAIT)."""
    end = time.monotonic() + (LOCK_WAIT if wait is None else wait)
    while True:
        try:
            os.mkdir(path, 0o700)
            break
        except FileExistsError:
            try:
                if time.time() - os.stat(path).st_mtime > stale:
                    os.rmdir(path)
                    continue
            except FileNotFoundError:
                continue
            except OSError:
                pass
            if time.monotonic() > end:
                raise TimeoutError(f"{path} is held") from None
            time.sleep(0.1)
    try:
        yield
    finally:
        with contextlib.suppress(OSError):
            os.rmdir(path)


@contextlib.contextmanager
def lock_file(path: Path, wait: float | None = None):
    """An exclusive flock on <path>: a file (made when missing) or a folder. TimeoutError
    after <wait> seconds (LOCK_WAIT)."""
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    if path.is_dir() and not path.is_symlink():
        fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
    else:
        fd = os.open(path, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    try:
        end = time.monotonic() + (LOCK_WAIT if wait is None else wait)
        while True:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                if time.monotonic() > end:
                    raise TimeoutError(f"{path} is held") from None
                time.sleep(0.1)
        yield
    finally:
        os.close(fd)


def claude_trust(text: str | None, paths: list[str]) -> tuple[str | None, int]:
    """~/.claude.json's text (None: no file) with projects[<path>].hasTrustDialogAccepted =
    true for each path, every other key kept. Returns (new text, entries changed); new text
    None when the file can't be changed safely (not JSON, not an object)."""
    if text is None:
        data: dict = {}
    else:
        try:
            data = json.loads(text)
        except ValueError:
            return None, 0
        if not isinstance(data, dict):
            return None, 0
    projects = data.get("projects")
    if projects is None:
        projects = {}
    elif not isinstance(projects, dict):
        return None, 0
    n = 0
    for p in paths:
        e = projects.get(p)
        if isinstance(e, dict) and e.get("hasTrustDialogAccepted") is True:
            continue
        if e is not None and not isinstance(e, dict):
            continue
        projects[p] = {**(e or {}), "hasTrustDialogAccepted": True}
        n += 1
    if not n:
        return text, 0
    data["projects"] = projects
    return json.dumps(data, indent=2, ensure_ascii=False), n


def _toml_value(v) -> str:
    if isinstance(v, bool):
        return "true" if v else "false"
    if isinstance(v, int):
        return str(v)
    return json.dumps(str(v), ensure_ascii=False)


def toml_trust(text: str, table: str, key: str, items: list[tuple[str, object]]) -> str | None:
    """<text> (a TOML file) with a [<table>."<key>"] table holding <items> added at its end.
    Unchanged when that table has the first item's key already (an answer recorded, yes or
    no). None when the text isn't valid TOML, or the table is there in another form."""
    import tomllib
    try:
        data = tomllib.loads(text)
    except tomllib.TOMLDecodeError:
        return None
    holder = data.get(table)
    if holder is not None and not isinstance(holder, dict):
        return None
    entry = (holder or {}).get(key)
    if entry is not None:
        return text if isinstance(entry, dict) and items[0][0] in entry else None
    block = f"[{table}.{_toml_value(key)}]\n" + "".join(f"{k} = {_toml_value(v)}\n" for k, v in items)
    head = text if not text or text.endswith("\n") else text + "\n"
    new = head + ("\n" if head.strip() else "") + block
    try:
        got = tomllib.loads(new).get(table, {}).get(key, {})
    except tomllib.TOMLDecodeError:
        return None
    return new if all(got.get(k) == v for k, v in items) else None


def _claude(root: Path, paths: list[str]) -> tuple[int, str]:
    f = root / CLAUDE_FILE
    if f.is_symlink():
        return 0, f"~/{CLAUDE_FILE} is a link: left as it is"
    with lock_dir(str(f) + ".lock"):
        try:
            text = f.read_text(encoding="utf-8")
        except FileNotFoundError:
            text = None
        new, n = claude_trust(text, paths)
        if new is None:
            return 0, f"~/{CLAUDE_FILE} isn't a JSON object: left as it is"
        if n:
            _write(f, new)
    return n, ""


def _toml_agent(root: Path, rel: str, lock: Path, table: str, paths: list[str],
                items) -> tuple[int, str]:
    f = root / rel
    if f.is_symlink():
        return 0, f"~/{rel} is a link: left as it is"
    with lock_file(lock):
        try:
            text = f.read_text(encoding="utf-8")
        except FileNotFoundError:
            text = ""
        n = 0
        for p in paths:
            new = toml_trust(text, table, p, items())
            if new is None:
                return 0, f"~/{rel} can't take [{table}.\"{p}\"]: left as it is"
            if new != text:
                text, n = new, n + 1
        if n:
            _write(f, text)
    return n, ""


def _codex(root: Path, paths: list[str]) -> tuple[int, str]:
    # Codex CLI takes no lock on the file; a lock on its folder keeps Tiny Guy's own writers apart.
    (root / ".codex").mkdir(mode=0o700, exist_ok=True)
    return _toml_agent(root, CODEX_FILE, root / ".codex", "projects", paths,
                       lambda: [("trust_level", "trusted")])


def _grok(root: Path, paths: list[str]) -> tuple[int, str]:
    return _toml_agent(root, GROK_FILE, root / (GROK_FILE + ".lock"), "folders", paths,
                       lambda: [("trusted", True), ("decided_at", int(time.time()))])


WRITERS = {"claude": _claude, "codex": _codex, "grok": _grok}


def u_trust(home: str, wanted: list[str], agents: list[str]) -> dict:
    """Run as the person: record folder trust for each folder of <wanted> (paths under
    <home>) for each agent of <agents>. A folder that is missing, or whose real path isn't
    inside ~/projects, is skipped. Returns {"folders": [real paths], "written": {agent:
    entries added}, "kept": [why a file was left as it is]}."""
    root = Path(home)
    top = os.path.realpath(root / "projects")
    real: list[str] = []
    for rel in wanted:
        p = os.path.realpath(root / rel)
        if p.startswith(top + os.sep) and os.path.isdir(p) and p not in real:
            real.append(p)
    res: dict = {"folders": real, "written": {}, "kept": []}
    if not real:
        return res
    for a in agents:
        fn = WRITERS.get(a)
        if fn is None:
            continue
        try:
            n, why = fn(root, real)
        except (OSError, TimeoutError) as e:
            n, why = 0, f"{LABELS[a]}: {e}"
        res["written"][a] = n
        if why:
            res["kept"].append(why)
    return res


def summary(res: dict) -> str:
    """One line for a step's output."""
    done = [f"{LABELS[a]} {n}" for a, n in res.get("written", {}).items() if n]
    out = (f"folder trust recorded ({', '.join(done)})" if done
           else f"folder trust: up to date ({len(res.get('folders', []))} folder(s))")
    return out + "".join(f"; {k}" for k in res.get("kept", []))


def mine(c: cfg.Config, lst, names: list[str] | None = None) -> dict:
    """As the person (their own process): record it for their own list's copies and groups."""
    agents = agents_on(c)
    if not agents:
        return {"folders": [], "written": {}, "kept": []}
    return u_trust(str(Path.home()), folders(c, lst, names), agents)


def main(argv: list[str] | None = None) -> int:
    import argparse
    from . import lists
    ap = argparse.ArgumentParser(prog="tinyguy-foldertrust")
    ap.add_argument("what", choices=["mine"])
    ap.add_argument("names", nargs="*")
    a = ap.parse_args(argv)
    try:
        c = cfg.load()
        lst = lists.load_mine()
    except (cfg.ConfigError, lists.ListError, OSError) as e:
        print(f"folder trust: {e}", file=sys.stderr)
        return 2
    res = mine(c, lst, a.names or None)
    print(summary(res))
    return 1 if res["kept"] else 0


if __name__ == "__main__":
    sys.exit(main())
