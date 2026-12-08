"""Removing your own copy, and cleanup (garbage collection).

Remove my copy (a person, on a cloned copy of their own; the account helper's copy_remove):
the copy's folder is checked as its person first. Any of these blocks it, and nothing is
removed (there is no way around it):
  - changes in the working folder: modified, added, deleted and untracked files (files git
    ignores don't count);
  - commits on any local branch that aren't on a remote (`git log --branches --not
    --remotes`), branches never pushed included, and commits only a detached HEAD has;
  - any stash entry.
The dashboard shows what would be lost (details(): by working folder, branch and stash; each
commit and stash entry opens to its files, each file to its diff), read as the person when
the dialog opens and never stored. When nothing blocks, the copy's site stops (its service,
route and containers) and the copy is marked on the person's list (removed_at, lib/tinyguy/
lists.py). Keep unmarks it.

Cleanup (the account helper's cleanup_run: daily, from tinyguy-cleanup.timer, when it is on;
and an admin's Run cleanup now) deletes each marked copy whose grace period has passed:
  1. the copy is checked again, as its person; any work that appeared unmarks it instead;
  2. its compose project goes (a copy is its compose project and its folder, docs/REPO-
     CONFIG.md "One Docker, two copies"): `docker compose --project-name <its project> down
     -v --remove-orphans`, then any container, volume or network still labeled with that
     project;
  3. its folder, its state folder (~/.config/tinyguy/serve/<copy>: ports, options.env,
     secrets.env, the seed marker), its Remote Control mark and units, its per-copy option
     values (options.json's copy level), its port slot and route (serve.json);
  4. it comes off its person's list;
  5. an audit log entry.
A copy whose folder is gone but which still has a route, a port slot, a site or Remote
Control unit, a state folder, or containers and volumes under its compose project (found by
comparing serve.json, the user units and the state folders with ~/projects) is cleaned the
same way, with no grace period; a copy still on its person's list and not marked stays on
the list. Then each removed catalog entry no copy is left of (lists.repos_in_use) loses its
machine-level settings (tombstones()).

The settings: SETTINGS (/var/lib/tinyguy/cleanup.json, 644, written by the account helper
only): {"on": bool, "grace_days": int}. No file is off: an upgraded machine starts with
cleanup off, so nothing is deleted after an upgrade until an admin turns it on (Settings →
Machine → Cleanup). install.sh writes {"on": true} when it creates /etc/tinyguy/config.toml,
which happens only on a fresh install. The file isn't config.toml, so turning cleanup on
never gives config.toml a key the release before doesn't know.

What runs as whom: every u_* function runs as the copy's person (provision.run_as), in
their home, with their rootless Docker; the account helper (root) changes only its own
files (serve.json, options.json, the lists, the catalog, the token and secret files).
"""

from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import tempfile
import time
from dataclasses import asdict, dataclass
from pathlib import Path

from . import serve as srv

SETTINGS = Path(os.environ.get("TINYGUY_CLEANUP", "/var/lib/tinyguy/cleanup.json"))
LAST = Path(os.environ.get("TINYGUY_CLEANUP_LAST", "/var/lib/tinyguy/cleanup-last.json"))
GRACE_DAYS = 7
MAX_GRACE_DAYS = 365
DAY = 86400


# ---------------------------------------------------------------- settings
@dataclass(frozen=True)
class Settings:
    on: bool = False
    grace_days: int = GRACE_DAYS
    changed_by: str = ""
    changed_at: int = 0


def _when(v) -> int:
    return v if isinstance(v, int) and not isinstance(v, bool) and v >= 0 else 0


def read_settings(path: Path | None = None) -> Settings:
    """The cleanup settings; off (and 7 days) when there is no file or it can't be read."""
    f = SETTINGS if path is None else path
    try:
        d = json.loads(f.read_text())
    except (OSError, ValueError):
        return Settings()
    if not isinstance(d, dict):
        return Settings()
    g = d.get("grace_days", GRACE_DAYS)
    if not (isinstance(g, int) and not isinstance(g, bool) and 1 <= g <= MAX_GRACE_DAYS):
        g = GRACE_DAYS
    return Settings(on=d.get("on") is True, grace_days=g, changed_by=str(d.get("changed_by", ""))[:200],
                    changed_at=_when(d.get("changed_at", 0)))


def write_settings(s: Settings, path: Path | None = None) -> None:
    _write_json(SETTINGS if path is None else path, {"version": 1, **asdict(s)}, 0o644)


def _write_json(f: Path, d: dict, mode: int) -> None:
    f.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=f.parent, prefix=f".{f.name}.")
    try:
        with os.fdopen(fd, "w") as fh:
            fh.write(json.dumps(d, indent=1, sort_keys=True) + "\n")
        os.chmod(tmp, mode)
        os.replace(tmp, f)
    except BaseException:
        Path(tmp).unlink(missing_ok=True)
        raise


def fresh_install(path: Path | None = None) -> bool:
    """A fresh install's settings: on, 7 days. Only when there is no file (install.sh calls
    this where it creates /etc/tinyguy/config.toml). True when it wrote one."""
    f = SETTINGS if path is None else path
    if f.exists():
        return False
    write_settings(Settings(on=True, changed_by="install", changed_at=int(time.time())), f)
    return True


def delete_on(removed_at: int, s: Settings) -> int:
    """From when cleanup deletes a copy marked at <removed_at>: the start of the day (the
    machine's time zone) after the grace period has passed, so the daily run that day
    deletes it, and the date shown is that day."""
    t = time.localtime(int(removed_at) + s.grace_days * DAY)
    return int(time.mktime((t.tm_year, t.tm_mon, t.tm_mday + 1, 0, 0, 0, 0, 0, -1)))


def day(t: int) -> str:
    """The date of <t> in the machine's time zone (YYYY-MM-DD), as the dashboard shows it."""
    return time.strftime("%Y-%m-%d", time.localtime(int(t)))


def read_last(path: Path | None = None) -> dict:
    try:
        d = json.loads((LAST if path is None else path).read_text())
    except (OSError, ValueError):
        return {}
    return d if isinstance(d, dict) else {}


def write_last(report: dict, path: Path | None = None) -> None:
    _write_json(LAST if path is None else path, report, 0o600)


# ---------------------------------------------------------------- git, as the person
# Every read of a copy runs git in it as its person (provision.run_as). Pathspecs are taken
# literally; no pager, external diff, text conversion or file system monitor runs.
GIT_ENV = {"GIT_LITERAL_PATHSPECS": "1", "GIT_OPTIONAL_LOCKS": "0", "GIT_TERMINAL_PROMPT": "0",
           "GIT_PAGER": "cat", "PAGER": "cat", "LC_ALL": "C.UTF-8"}
GIT_OPTS = ["-c", "core.fsmonitor=false", "-c", "core.quotepath=off", "-c", "color.ui=false",
            "-c", "diff.noprefix=false", "-c", "diff.mnemonicPrefix=false"]
WORKING_LIMIT = 500        # files listed for the working folder (the count is of all of them)
COMMITS_LIMIT = 100        # commits listed for a branch
FILES_LIMIT = 500          # files listed for a commit or stash entry
DIFF_LIMIT = 200_000       # bytes of one file's diff
COUNT_LIMIT = 2_000_000    # an untracked file larger than this: its lines aren't counted
HASH_RE = re.compile(r"^[0-9a-f]{7,64}$")
STASH_RE = re.compile(r"^stash@\{[0-9]{1,4}\}$")


class GitError(Exception):
    pass


def _git(copy: Path, *args: str, ok=(0,), timeout: float = 60) -> bytes:
    env = {**os.environ, **GIT_ENV}
    try:
        r = subprocess.run(["git", *GIT_OPTS, "-C", str(copy), *args], capture_output=True, timeout=timeout,
                           env=env, check=False)
    except (OSError, subprocess.SubprocessError) as e:
        raise GitError(f"git {args[0]}: {e}") from None
    if r.returncode not in ok:
        raise GitError(f"git {args[0]}: {r.stderr.decode(errors='replace').strip()[-300:]}")
    return r.stdout


def _text(b: bytes) -> str:
    return b.decode("utf-8", errors="replace")


def _z(b: bytes) -> list[str]:
    return [_text(x) for x in b.split(b"\0") if x]


def _has_commit(copy: Path, rev: str) -> bool:
    try:
        _git(copy, "rev-parse", "--verify", "-q", f"{rev}^{{commit}}")
        return True
    except GitError:
        return False


def _empty_tree(copy: Path) -> str:
    return _text(_git(copy, "hash-object", "-t", "tree", "/dev/null")).strip()


def _base(copy: Path) -> str:
    """What the working folder is compared with: HEAD, or an empty tree before the first commit."""
    return "HEAD" if _has_commit(copy, "HEAD") else _empty_tree(copy)


def is_repo(copy: Path) -> bool:
    return (copy / ".git").exists()


def _status(copy: Path) -> list[tuple[str, str]]:
    """(status, path) of each changed file in the working folder, the index included."""
    out = []
    for e in _z(_git(copy, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames")):
        xy, path = e[:2], e[3:]
        if xy == "??":
            kind = "untracked"
        elif "D" in xy:
            kind = "deleted"
        elif "A" in xy:
            kind = "added"
        else:
            kind = "modified"
        out.append((kind, path))
    return out


def _numstat(raw: bytes) -> dict[str, tuple[int | None, int | None]]:
    """git's --numstat -z: {path: (added, removed)}; a binary file's are None."""
    out = {}
    for e in _z(raw):
        parts = e.split("\t", 2)
        if len(parts) == 3:
            a, r, path = parts
            out[path] = (int(a) if a.isdigit() else None, int(r) if r.isdigit() else None)
    return out


def _file_lines(f: Path) -> tuple[int | None, bool]:
    """(lines, binary) of an untracked file; lines None when it isn't read (too large, not a file)."""
    try:
        if f.is_symlink() or not f.is_file():
            return None, False
        if f.stat().st_size > COUNT_LIMIT:
            return None, False
        data = f.read_bytes()
    except OSError:
        return None, False
    if b"\0" in data[:8000]:
        return None, True
    return data.count(b"\n") + (1 if data and not data.endswith(b"\n") else 0), False


def _branches(copy: Path) -> list[tuple[str, str]]:
    """(branch, its upstream's ref or "") for each local branch."""
    out = []
    for line in _text(_git(copy, "for-each-ref", "--format=%(refname)%09%(upstream)", "refs/heads")).splitlines():
        ref, _, up = line.partition("\t")
        if ref.startswith("refs/heads/"):
            out.append((ref[len("refs/heads/"):], up))
    return out


def _detached(copy: Path) -> bool:
    try:
        _git(copy, "symbolic-ref", "-q", "HEAD")
        return False
    except GitError:
        return _has_commit(copy, "HEAD")


def _unpushed(copy: Path, ref: str, extra: tuple[str, ...] = ()) -> int:
    return int(_text(_git(copy, "rev-list", "--count", ref, "--not", "--remotes", *extra)).strip() or 0)


def _stash(copy: Path) -> list[dict]:
    if not _has_commit(copy, "refs/stash"):
        return []
    out = []
    raw = _text(_git(copy, "stash", "list", "--format=%gd%x1f%H%x1f%ct%x1f%gs"))
    for line in raw.splitlines():
        p = line.split("\x1f")
        if len(p) == 4:
            out.append({"ref": p[0], "hash": p[1], "date": int(p[2] or 0), "subject": p[3]})
    return out


def blockers(copy: Path) -> dict:
    """What blocks removing the copy at <copy>, counted: {exists, git, working, branches
    ({branch: commits not on a remote}), stash, blocked}. A folder that isn't a git
    repository is blocked (nothing can tell what would be lost)."""
    if not copy.exists():
        return {"exists": False, "git": False, "working": 0, "branches": {}, "stash": 0, "blocked": False}
    if not is_repo(copy):
        return {"exists": True, "git": False, "working": 0, "branches": {}, "stash": 0, "blocked": True}
    working = len(_status(copy))
    branches = {}
    for name, _up in _branches(copy):
        n = _unpushed(copy, f"refs/heads/{name}")
        if n:
            branches[name] = n
    if _detached(copy):
        n = _unpushed(copy, "HEAD", ("--branches",))
        if n:
            branches["HEAD (detached)"] = n
    stash = len(_stash(copy))
    return {"exists": True, "git": True, "working": working, "branches": branches, "stash": stash,
            "blocked": bool(working or branches or stash)}


def _working(copy: Path) -> dict:
    status = _status(copy)
    counts = _numstat(_git(copy, "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", _base(copy)))
    files = []
    for kind, path in status[:WORKING_LIMIT]:
        if kind == "untracked":
            lines, binary = _file_lines(copy / path)
            added, removed = (None, None) if binary or lines is None else (lines, 0)
        else:
            added, removed = counts.get(path, (0, 0))
            binary = path in counts and added is None
        files.append({"path": path, "status": kind, "added": added, "removed": removed, "binary": binary})
    return {"count": len(status), "files": files, "truncated": len(status) > WORKING_LIMIT}


def _short_remote(ref: str) -> str:
    return ref[len("refs/remotes/"):] if ref.startswith("refs/remotes/") else ref


def _branch_detail(copy: Path, name: str, up: str, count: int) -> dict:
    ref = "HEAD" if name == "HEAD (detached)" else f"refs/heads/{name}"
    extra = ("--branches",) if ref == "HEAD" else ()
    raw = _text(_git(copy, "log", ref, "--not", "--remotes", *extra, f"-n{COMMITS_LIMIT}",
                     "--format=%H%x1f%h%x1f%ct%x1f%s"))
    commits = []
    for line in raw.splitlines():
        p = line.split("\x1f")
        if len(p) == 4:
            commits.append({"hash": p[0], "short": p[1], "date": int(p[2] or 0), "subject": p[3]})
    if ref != "HEAD" and not (up and _has_commit(copy, up)):
        up = f"refs/remotes/origin/{name}" if _has_commit(copy, f"refs/remotes/origin/{name}") else ""
    if ref == "HEAD":
        note = "detached HEAD: commits on no branch"
    elif up:
        ahead = int(_text(_git(copy, "rev-list", "--count", f"{up}..{ref}")).strip() or 0)
        note = f"{ahead} ahead of {_short_remote(up)}"
    else:
        note = "never pushed"
    return {"name": name, "count": count, "note": note, "upstream": _short_remote(up) if ref != "HEAD" else "",
            "commits": commits, "truncated": count > len(commits)}


def details(copy: Path) -> dict:
    """What removing the copy would lose, for the dialog: blockers(), and {working: {count,
    files: [{path, status, added, removed, binary}]}, branches: [{name, count, note,
    upstream, commits: [{hash, short, date, subject}]}], stash: [{ref, hash, date,
    subject}]}. Diffs aren't in it: file_diff() reads one when it is opened."""
    b = blockers(copy)
    out = {**b, "working": {"count": 0, "files": [], "truncated": False}, "branches": [], "stash": []}
    if not b["exists"] or not b["git"]:
        return out
    if b["working"]:
        out["working"] = _working(copy)
    ups = dict(_branches(copy))
    out["branches"] = [_branch_detail(copy, name, ups.get(name, ""), n) for name, n in b["branches"].items()]
    out["stash"] = _stash(copy)
    return out


def _resolve(copy: Path, kind: str, ref: str) -> list[tuple[str, str, str]]:
    """The (from, to, status for added files) pairs a commit or stash entry's files come from."""
    if kind == "commit":
        if not HASH_RE.fullmatch(ref) or not _has_commit(copy, ref):
            raise GitError(f"no commit {ref} in this copy")
        parents = _text(_git(copy, "rev-list", "--parents", "-n1", ref)).split()
        return [(parents[1] if len(parents) > 1 else _empty_tree(copy), parents[0], "added")]
    if kind == "stash":
        if not STASH_RE.fullmatch(ref) or not _has_commit(copy, ref):
            raise GitError(f"no stash entry {ref} in this copy")
        w = _text(_git(copy, "rev-parse", "--verify", "-q", f"{ref}^{{commit}}")).strip()
        pairs = [(f"{w}^1", w, "added")]
        if _has_commit(copy, f"{w}^3"):              # its untracked files
            pairs.append((_empty_tree(copy), f"{w}^3", "untracked"))
        return pairs
    raise GitError("kind must be commit or stash")


STATUS = {"A": "added", "D": "deleted", "M": "modified", "T": "modified"}


def item_files(copy: Path, kind: str, ref: str) -> dict:
    """A commit's or stash entry's files: {files: [{path, status, added, removed, binary}],
    count, truncated}."""
    files: list[dict] = []
    for a, b, added_as in _resolve(copy, kind, ref):
        files += item_files_between(copy, a, b, added_as)
    return {"files": files[:FILES_LIMIT], "count": len(files), "truncated": len(files) > FILES_LIMIT}


def _capped(copy: Path, args: list[str], ok=(0,)) -> tuple[str, bool]:
    """git's output, at most DIFF_LIMIT bytes (truncated: whether there was more)."""
    env = {**os.environ, **GIT_ENV}
    p = subprocess.Popen(["git", *GIT_OPTS, "-C", str(copy), *args], stdout=subprocess.PIPE,
                         stderr=subprocess.DEVNULL, env=env)
    try:
        data = p.stdout.read(DIFF_LIMIT + 1)
    finally:
        p.kill() if p.poll() is None else None
        p.stdout.close()
        p.wait(timeout=30)
    return _text(data[:DIFF_LIMIT]), len(data) > DIFF_LIMIT


def _size(copy: Path, rev: str, path: str) -> int | None:
    try:
        return int(_text(_git(copy, "cat-file", "-s", f"{rev}:{path}")).strip())
    except (GitError, ValueError):
        return None


def file_diff(copy: Path, kind: str, ref: str, path: str) -> dict:
    """One file's diff in the working folder (kind "working"), a commit or a stash entry:
    {path, status, diff, truncated} or, for a binary file, {path, status, binary: true,
    size}. The path must be one the working folder, commit or stash entry lists."""
    if kind == "working":
        entry = next((f for f in _working(copy)["files"] if f["path"] == path), None)
        if entry is None:
            raise GitError(f"{path} isn't changed in the working folder")
        base = _base(copy)
        if entry["binary"]:
            try:
                size = (copy / path).lstat().st_size
            except OSError:
                size = _size(copy, base, path)
            return {"path": path, "status": entry["status"], "binary": True, "size": size}
        if entry["status"] == "untracked":
            text, cut = _capped(copy, ["diff", "--no-index", "--no-ext-diff", "--no-textconv", "--", "/dev/null", path],
                                ok=(0, 1))
        else:
            text, cut = _capped(copy, ["diff", "--no-ext-diff", "--no-textconv", "--no-renames", base, "--", path])
        return {"path": path, "status": entry["status"], "diff": text, "truncated": cut}
    for a, b, added_as in _resolve(copy, kind, ref):
        listed = item_files_between(copy, a, b, added_as)
        entry = next((f for f in listed if f["path"] == path), None)
        if entry is None:
            continue
        if entry["binary"]:
            size = _size(copy, a if entry["status"] == "deleted" else b, path)
            return {"path": path, "status": entry["status"], "binary": True, "size": size}
        text, cut = _capped(copy, ["diff", "--no-ext-diff", "--no-textconv", "--no-renames", a, b, "--", path])
        return {"path": path, "status": entry["status"], "diff": text, "truncated": cut}
    raise GitError(f"{path} isn't in {ref}")


def item_files_between(copy: Path, a: str, b: str, added_as: str) -> list[dict]:
    """The files that differ between <a> and <b> (an added one's status is <added_as>)."""
    counts = _numstat(_git(copy, "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", a, b))
    names = _z(_git(copy, "diff", "--name-status", "-z", "--no-renames", "--no-ext-diff", a, b))
    out = []
    for st, p in zip(names[0::2], names[1::2]):
        add, rem = counts.get(p, (0, 0))
        out.append({"path": p, "status": added_as if st == "A" else STATUS.get(st[:1], "modified"),
                    "added": add, "removed": rem, "binary": p in counts and add is None})
    return out


# The u_* functions: run as the copy's person (provision.run_as). Errors come back as a
# Refused-like message ("error"), never a traceback.
def _copy_path(home: str, name: str) -> Path:
    if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,62}", name):
        raise GitError(f"{name!r} isn't a copy's name")
    return Path(home) / "projects" / name


def u_blockers(home: str, name: str) -> dict:
    return blockers(_copy_path(home, name))


def u_details(home: str, name: str) -> dict:
    try:
        return details(_copy_path(home, name))
    except GitError as e:
        return {"exists": True, "git": True, "blocked": True, "error": str(e),
                "working": {"count": 0, "files": [], "truncated": False}, "branches": [], "stash": []}


def u_item_files(home: str, name: str, kind: str, ref: str) -> dict:
    try:
        return item_files(_copy_path(home, name), kind, ref)
    except GitError as e:
        return {"error": str(e)}


def u_file_diff(home: str, name: str, kind: str, ref: str, path: str) -> dict:
    if not isinstance(path, str) or not path or len(path) > 4096 or "\0" in path:
        return {"error": "no such file"}
    try:
        return file_diff(_copy_path(home, name), kind, ref, path)
    except GitError as e:
        return {"error": str(e)}


# ---------------------------------------------------------------- teardown, as the person
def _env() -> dict:
    uid = os.getuid()
    run = os.environ.get("XDG_RUNTIME_DIR") or f"/run/user/{uid}"
    return {**os.environ, "XDG_RUNTIME_DIR": run,
            "DBUS_SESSION_BUS_ADDRESS": os.environ.get("DBUS_SESSION_BUS_ADDRESS") or f"unix:path={run}/bus",
            "DOCKER_HOST": os.environ.get("DOCKER_HOST") or f"unix://{run}/docker.sock"}


def _run(args: list[str], env: dict, cwd: Path | None = None, timeout: float = 300) -> subprocess.CompletedProcess:
    try:
        return subprocess.run(args, capture_output=True, text=True, env=env, cwd=str(cwd) if cwd else None,
                              timeout=timeout, check=False)
    except FileNotFoundError:
        return subprocess.CompletedProcess(args, 127, "", f"{args[0]}: not found")
    except subprocess.TimeoutExpired:
        return subprocess.CompletedProcess(args, 124, "", f"{' '.join(args[:3])}: took longer than {timeout:g}s")


def session_name(name: str) -> str:
    """The copy's agent terminal's tmux session (as bin/claude-term names it)."""
    return "claude-" + re.sub(r"[.:]", "_", name)


def _docker(env: dict) -> str:
    """"yes" when the person's Docker answers, "none" when they have no Docker, else why it doesn't."""
    if not shutil.which("docker", path=env.get("PATH")):
        return "none"
    if _run(["docker", "info", "--format", "{{.ServerVersion}}"], env, timeout=60).returncode == 0:
        return "yes"
    _run(["systemctl", "--user", "start", "docker.service"], env, timeout=120)
    if _run(["docker", "info", "--format", "{{.ServerVersion}}"], env, timeout=60).returncode == 0:
        return "yes"
    home = Path(env.get("HOME") or Path.home())
    if not any(_exists(p) for p in (home / ".local" / "share" / "docker",
                                    home / ".config" / "systemd" / "user" / "docker.service")):
        return "none"                    # no rootless Docker was ever set up for them: nothing of theirs runs there
    return "your Docker isn't answering"


def _exists(p: Path) -> bool:
    try:
        return p.exists()
    except OSError:
        return True                      # can't tell: treated as there


def _projects(home: Path, name: str, copy: Path, env: dict) -> tuple[list[str], dict]:
    """The copy's compose project names (its own, a kept earlier one, any its override file
    started), and how to run compose for it ({files, cwd, shared}: shared is where a name
    every copy of the repository uses is set)."""
    how: dict = {"files": [], "cwd": None, "shared": ""}
    if is_repo(copy):
        r = srv.detect(copy)
        proj, where = srv.project_name(home, name, copy, r, env)
        how["shared"] = where
        ov = srv.state_dir(home, name) / "compose.override.yml"
        if r.compose_files:
            how["files"] = [str(copy / f) for f in r.compose_files] + ([str(ov)] if ov.exists() else [])
            how["cwd"] = copy / r.dir
    else:
        kept = srv._read(srv.state_dir(home, name) / srv.PROJECT_FILE).strip()
        proj = kept if re.fullmatch(r"[a-z0-9][a-z0-9_-]*", kept) else srv.copy_project(name)
    names = [proj] + sorted(srv.started_here(home, name, env) - {proj})
    return names, how


LABEL = "label=com.docker.compose.project={}"


def _compose_down(project: str, how: dict, env: dict, home: Path) -> list[str]:
    """`docker compose down -v --remove-orphans` for <project>, then anything still labeled
    with it. Returns what is left (problems)."""
    e = {**env, "COMPOSE_PROFILES": "*"}
    e.pop("COMPOSE_FILE", None)
    done = False
    if how["files"] and how["cwd"] and Path(how["cwd"]).is_dir():
        r = _run(["docker", "compose", "--project-name", project, "down", "-v", "--remove-orphans"],
                 {**e, "COMPOSE_FILE": ":".join(how["files"])}, cwd=how["cwd"], timeout=600)
        done = r.returncode == 0
    if not done:                         # no compose files (the folder is gone): by the project's name
        _run(["docker", "compose", "--project-name", project, "down", "-v", "--remove-orphans"], e, cwd=home,
             timeout=600)
    for kind, rm in (("ps", ["docker", "rm", "-f"]), ("volume", ["docker", "volume", "rm", "-f"]),
                     ("network", ["docker", "network", "rm"])):
        ids = _labeled(kind, project, env)
        if ids:
            _run([*rm, *ids], env, timeout=300)
    left = []
    for kind, what in (("ps", "containers"), ("volume", "volumes")):
        ids = _labeled(kind, project, env)
        if ids:
            left.append(f"{len(ids)} {what} of compose project {project} are still there")
    return left


def _labeled(kind: str, project: str, env: dict) -> list[str]:
    args = (["docker", "ps", "-aq"] if kind == "ps" else ["docker", kind, "ls", "-q"]) + \
        ["--filter", LABEL.format(project)]
    r = _run(args, env, timeout=60)
    return r.stdout.split() if r.returncode == 0 else []


def _remove_tree(path: Path, env: dict) -> str:
    """Delete a folder of the person's. Files their containers made (owned by their
    subordinate IDs) are deleted from inside their rootless Docker's user namespace
    (nsenter -U, where they own them). "" when it is gone, else why not."""
    if path.is_symlink():
        path.unlink()
        return ""
    if not path.exists():
        return ""
    shutil.rmtree(path, ignore_errors=True)
    if not path.exists():
        return ""
    run = Path(env["XDG_RUNTIME_DIR"])
    for pid_file in (run / "dockerd-rootless" / "child_pid", run / "docker.pid"):
        try:
            pid = pid_file.read_text().strip()
        except OSError:
            continue
        if pid.isdigit():
            _run(["nsenter", "-U", "--preserve-credentials", "-t", pid, "--", "rm", "-rf", "--", str(path)], env,
                 timeout=600)
            if not path.exists():
                return ""
    return f"{path} couldn't be deleted completely"


def _stop_units(home: Path, name: str, env: dict) -> None:
    for unit in (f"tinyguy-serve@{name}.service", f"tinyguy-rc@{name}.service"):
        _run(["systemctl", "--user", "disable", "--now", unit], env, timeout=240)
        _run(["systemctl", "--user", "reset-failed", unit], env, timeout=30)
        # without their systemd running: the links that would start it
        (home / ".config" / "systemd" / "user" / "default.target.wants" / unit).unlink(missing_ok=True)
    _run(["tmux", "kill-session", "-t", f"={session_name(name)}"], env, timeout=30)
    (home / ".config" / "tinyguy" / "rc" / name).unlink(missing_ok=True)


def teardown(home: Path, name: str, others: list[str], recheck: bool = True) -> dict:
    """Delete the copy <name>: its site, Remote Control and agent terminal stopped, its
    compose project down with its volumes, its folder and its state folder deleted. With
    recheck (a copy whose folder is there), blockers() first, and again once its units are
    stopped: work found then keeps everything ({"blocked": ...}). <others>: the person's other
    copies' names, so a compose project name every copy of a repository shares isn't taken
    down while another copy has it. {ok, done: [...], problems: [...]}."""
    copy = home / "projects" / name
    env = _env()
    done: list[str] = []
    problems: list[str] = []
    if recheck and copy.exists():
        b = blockers(copy)
        if b["blocked"]:
            return {"ok": False, "blocked": b, "done": [], "problems": []}
    _stop_units(home, name, env)
    done.append("site, Remote Control and agent terminal stopped")
    if recheck and copy.exists():
        b = blockers(copy)
        if b["blocked"]:
            return {"ok": False, "blocked": b, "done": done, "problems": []}
    docker = _docker(env)
    if docker == "yes":
        projects, how = _projects(home, name, copy, env)
        for p in projects:
            if how["shared"] and p == projects[0] and _shared_elsewhere(home, p, others):
                done.append(f"compose project {p} kept: another of your copies uses it too ({how['shared']})")
                continue
            left = _compose_down(p, how, env, home)
            problems += left
            if not left:
                done.append(f"compose project {p} down, with its volumes")
    elif docker != "none":
        problems.append(docker)
    if problems:                         # the folder stays until its containers and volumes are gone
        return {"ok": False, "done": done, "problems": problems}
    had = [label for path, label in ((copy, f"~/projects/{name}"), (srv.state_dir(home, name), "its state folder"))
           if path.is_symlink() or path.exists()]
    for path in (copy, srv.state_dir(home, name), home / "projects" / f".cloning-{name}"):
        why = _remove_tree(path, env)
        if why:
            problems.append(why)
    (home / "projects" / f".cloning-{name}.log").unlink(missing_ok=True)
    if had and not problems:
        done.append(" and ".join(had) + " deleted")
    return {"ok": not problems, "done": done, "problems": problems}


def _shared_elsewhere(home: Path, project: str, others: list[str]) -> bool:
    for n in others:
        c = home / "projects" / n
        if is_repo(c):
            try:
                if srv.fixed_project(c, srv.detect(c))[0] == project:
                    return True
            except (OSError, ValueError):
                continue
    return False


def u_teardown(home: str, name: str, others: list[str], recheck: bool = True) -> dict:
    try:
        return teardown(_copy_path(home, name).parent.parent, name, [str(x) for x in others], recheck)
    except GitError as e:
        return {"ok": False, "done": [], "problems": [str(e)]}


def u_leftover_names(home: str) -> dict:
    """The person's copies Tiny Guy keeps something for, from their state folders
    (~/.config/tinyguy/serve/<name>) and their site and Remote Control units' links:
    {"names": {name: [what]}}. (u_present says which of them have a folder.)"""
    h = Path(home)
    found: dict[str, list[str]] = {}
    sd = h / ".config" / "tinyguy" / "serve"
    if sd.is_dir():
        for d in sd.iterdir():
            if d.is_dir() and not d.is_symlink():
                found.setdefault(d.name, []).append("state folder")
    wants = h / ".config" / "systemd" / "user" / "default.target.wants"
    if wants.is_dir():
        for f in wants.iterdir():
            m = re.fullmatch(r"tinyguy-(serve|rc)@(.+)\.service", f.name)
            if m:
                found.setdefault(m.group(2), []).append("site unit" if m.group(1) == "serve" else "Remote Control unit")
    return {"names": {n: w for n, w in found.items() if re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,62}", n)}}


def u_present(home: str, names: list[str]) -> list[str]:
    """Which ~/projects/<name> are there (following links), or being cloned."""
    h = Path(home) / "projects"
    return [n for n in names if (h / n).exists() or (h / f".cloning-{n}").exists()]


# ---------------------------------------------------------------- the daily timer
def main(argv: list[str] | None = None) -> int:
    import argparse
    import sys
    ap = argparse.ArgumentParser(prog="tinyguy-cleanup")
    ap.add_argument("what", choices=["daily", "fresh", "status"])
    a = ap.parse_args(argv)
    if a.what == "fresh":                # install.sh, where it creates /etc/tinyguy/config.toml
        print("cleanup: on (a fresh install)" if fresh_install() else "cleanup: settings kept")
        return 0
    s = read_settings()
    if a.what == "status":
        print(json.dumps({"settings": asdict(s), "last": read_last()}, indent=1))
        return 0
    if not s.on:                         # tinyguy-cleanup.timer: nothing to do while it is off
        print("cleanup is off (Settings → Machine → Cleanup)")
        return 0
    from . import provision
    try:
        r = provision.request({"op": "cleanup_run", "scheduled": True}, timeout=6 * 3600)
    except OSError as e:
        print(f"NOT OK: the account helper didn't answer: {e}", file=sys.stderr)
        return 1
    if not r.get("ok"):
        print(f"NOT OK: {r.get('error')}", file=sys.stderr)
        return 1
    print(summary(r.get("report") or {}))
    return 0


def summary(report: dict) -> str:
    """One line for the journal (names of copies and repositories, never their contents)."""
    if report.get("off"):
        return "cleanup is off"
    parts = [f"{len(report.get(k) or [])} {label}" for k, label in
             (("removed", "copies deleted"), ("kept", "kept (work appeared)"), ("waiting", "waiting"),
              ("leftovers", "leftovers cleaned"), ("catalog", "catalog entries cleaned"), ("errors", "problems"))]
    return "cleanup: " + ", ".join(parts)


if __name__ == "__main__":
    raise SystemExit(main())
