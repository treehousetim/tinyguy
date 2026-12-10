"""A copy's git, for the API (dashboard/api_v1_copies.py) and the account helper's git_*
operations: what changed, what isn't pushed, a new branch, a switch of branch. Every function
runs as the copy's person (provision.run_as), in their home; the copy's work never leaves it
except as counts, paths and statuses.

Branch names are checked here (git check-ref-format) before any git command sees them, and
git is always given the name after `--` or as a ref it was verified to be.
"""

from __future__ import annotations

import re
from pathlib import Path

from . import cleanup
from .cleanup import GitError, _git, _text

FILES_LIMIT = 500
BRANCH_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._/+@-]{0,199}$")


def _branch_name(copy: Path, name: str) -> str:
    """name, when git accepts it as a branch name (and it doesn't start with '-')."""
    if not isinstance(name, str) or not BRANCH_RE.fullmatch(name):
        raise GitError(f"{name!r} isn't a branch name")
    _git(copy, "check-ref-format", "--branch", name)
    return name


def _current(copy: Path) -> str:
    return _text(_git(copy, "branch", "--show-current", ok=(0, 1))).strip()


def _open(home: str, name: str) -> Path:
    copy = cleanup._copy_path(home, name)
    if not cleanup.is_repo(copy):
        raise GitError(f"~/projects/{name} isn't a git copy")
    return copy


def status(copy: Path) -> dict:
    """{branch ("" when detached), detached, upstream, ahead, behind, files: [{path, status}],
    changed (all of them), truncated, unpushed: {branch: commits not on a remote}, stash}."""
    st = cleanup._status(copy)
    unpushed = {}
    for br, _up in cleanup._branches(copy):
        n = cleanup._unpushed(copy, f"refs/heads/{br}")
        if n:
            unpushed[br] = n
    branch = _current(copy)
    up = ""
    ahead = behind = 0
    if branch:
        up = _text(_git(copy, "for-each-ref", "--format=%(upstream:short)", f"refs/heads/{branch}")).strip()
        if up:
            a, _, b = _text(_git(copy, "rev-list", "--left-right", "--count", f"{branch}...{up}", ok=(0, 128))).partition("\t")
            ahead, behind = int(a or 0), int(b.strip() or 0)
    return {"branch": branch, "detached": not branch, "upstream": up, "ahead": ahead, "behind": behind,
            "files": [{"path": p, "status": k} for k, p in st[:FILES_LIMIT]], "changed": len(st),
            "truncated": len(st) > FILES_LIMIT, "unpushed": unpushed, "stash": len(cleanup._stash(copy))}


def last_commit(copy: Path) -> dict:
    if not cleanup._has_commit(copy, "HEAD"):
        return {}
    h, s, t = _text(_git(copy, "log", "-1", "--format=%h%x1f%s%x1f%ct")).strip().split("\x1f")
    return {"hash": h, "subject": s, "when": int(t or 0)}


def u_overview(home: str, names: list[str]) -> dict:
    """For each copy that is a git folder: {branch, ahead (commits on its branch not on its
    upstream; 0 with none), last_commit}."""
    out = {}
    for n in names:
        try:
            copy = _open(home, n)
            s = status(copy)
            out[n] = {"branch": s["branch"], "ahead": s["ahead"], "unpushed": sum(s["unpushed"].values()),
                      "last_commit": last_commit(copy)}
        except GitError:
            continue
    return out


def u_status(home: str, name: str) -> dict:
    try:
        copy = _open(home, name)
        return {**status(copy), "last_commit": last_commit(copy)}
    except GitError as e:
        return {"error": str(e)}


def u_branch_create(home: str, name: str, branch: str, start: str) -> dict:
    """A new branch (from `start`, a branch or "" for where the copy is), switched to. Refused
    with uncommitted changes, or when the branch exists."""
    try:
        copy = _open(home, name)
        branch = _branch_name(copy, branch)
        if cleanup._status(copy):
            return {"error": "this copy has uncommitted changes: commit or stash them first"}
        if cleanup._has_commit(copy, f"refs/heads/{branch}"):
            return {"error": f"the branch {branch} exists"}
        args = ["switch", "-q", "-c", branch]
        if start:
            start = _branch_name(copy, start)
            if cleanup._has_commit(copy, f"refs/heads/{start}"):
                args.append(f"refs/heads/{start}")
            elif cleanup._has_commit(copy, f"refs/remotes/origin/{start}"):
                args += ["--no-track", f"refs/remotes/origin/{start}"]
            else:
                return {"error": f"there is no branch {start} in this copy"}
        _git(copy, *args, timeout=120)
        return {"branch": _current(copy)}
    except GitError as e:
        return {"error": str(e)}


def u_checkout(home: str, name: str, branch: str) -> dict:
    """Switch to a branch the copy has, or make one tracking origin's. git refuses when
    uncommitted changes would be lost."""
    try:
        copy = _open(home, name)
        branch = _branch_name(copy, branch)
        if cleanup._has_commit(copy, f"refs/heads/{branch}"):
            _git(copy, "switch", "-q", branch, timeout=120)
        elif cleanup._has_commit(copy, f"refs/remotes/origin/{branch}"):
            _git(copy, "switch", "-q", "-c", branch, "--track", f"refs/remotes/origin/{branch}", timeout=120)
        else:
            return {"error": f"there is no branch {branch} in this copy (pull to fetch the remote's)"}
        return {"branch": _current(copy)}
    except GitError as e:
        return {"error": str(e)}


def u_pull(home: str, name: str, token: str = "") -> dict:
    """git pull --ff-only, with GitHub access through gh's credential helper (with `token`
    as GH_TOKEN when one was given). Returns {branch, output (the last lines), changed}."""
    import os
    import subprocess
    try:
        copy = _open(home, name)
        if not _current(copy):
            return {"error": "this copy isn't on a branch: switch to one first"}
        before = _text(_git(copy, "rev-parse", "HEAD", ok=(0, 128))).strip()
        env = {**os.environ, **cleanup.GIT_ENV, **({"GH_TOKEN": token} if token else {})}
        r = subprocess.run(["git", *cleanup.GIT_OPTS, "-C", str(copy), "-c", "credential.helper=",
                            "-c", "credential.helper=!gh auth git-credential", "pull", "--ff-only", "--no-rebase"],
                           capture_output=True, text=True, timeout=600, env=env, check=False)
        tail = "\n".join(((r.stdout + r.stderr).strip().splitlines() or [""])[-8:])
        if r.returncode:
            return {"error": "git pull: " + (tail or "failed")[-300:]}
        after = _text(_git(copy, "rev-parse", "HEAD", ok=(0, 128))).strip()
        return {"branch": _current(copy), "output": tail, "changed": before != after}
    except (GitError, subprocess.SubprocessError, OSError) as e:
        return {"error": str(e)}
