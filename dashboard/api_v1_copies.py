"""API v1: your copies and their git.

Each handler calls the account helper op the dashboard's own buttons call (my_list, copies,
project_add, clone, branches, copy_blockers, copy_remove) or one of the git ops made for this
(copies_git, git_status, git_branch, git_checkout, git_pull; lib/tinyguy/copygit.py), as
the person the call runs as. Removing a copy answers with the counts of what blocks it and
never the files, commits or stash entries themselves: those stay with the person
(the Remove dialog's drill-down)."""
from __future__ import annotations

from api_v1 import ApiError, route

SOURCES = ("catalog", "list", "github")
_NAME = {"name": ("string", True, "the copy's name")}


def _mine(ctx) -> tuple[dict, dict]:
    """(the list's copies by name, each one's group's name) from the helper's my_list."""
    r = ctx.helper({"op": "my_list"})
    copies = {c["name"]: c for c in r.get("copies") or []}
    group = {m: g["name"] for g in r.get("groups") or [] for m in g.get("copies") or []}
    return copies, group


def _entry(name: str, item: dict, live: dict, git: dict, group: str) -> dict:
    """One copy, from its list entry, the helper's `copies` entry and `copies_git` entry."""
    out = {"name": name, "repo": item.get("repo", ""), "label": item.get("label", ""),
           "branch": git.get("branch") or live.get("ref", "") or item.get("branch", ""),
           "cloned": bool(live.get("exists")),
           "dirty": int(live.get("changed") or 0), "ahead": int(git.get("ahead") or 0),
           "last_commit": git.get("last_commit") or {},
           "site": {"state": live.get("serve", "inactive"), "url": live.get("site", "")}}
    if live.get("clone"):
        out["clone"] = live["clone"]
    if group:
        out["group"] = group
    if item.get("removed_at"):
        out["removed_at"] = item["removed_at"]
    return out


def _remote_control(ctx) -> dict:
    """Each copy's Remote Control (the helper's rc_status), without the name, kind and group
    the copy's entry has already; {} when it can't be read, so the copies are listed without it."""
    try:
        sessions = ctx.helper({"op": "rc_status"}).get("sessions") or {}
    except ApiError:
        return {}
    return {n: {k: v for k, v in e.items() if k not in ("name", "kind", "group")} for n, e in sessions.items()}


def _all(ctx) -> dict:
    items, groups = _mine(ctx)
    live = ctx.helper({"op": "copies"}).get("copies") or {}
    git = ctx.helper({"op": "copies_git"}).get("copies") or {}
    rc = _remote_control(ctx)
    out = {n: _entry(n, i, live.get(n) or {}, git.get(n) or {}, groups.get(n, "")) for n, i in items.items()}
    for n, e in out.items():
        if n in rc:
            e["remote_control"] = rc[n]
    return out


def _one(ctx, name: str) -> dict:
    out = _all(ctx).get(name)
    if out is None:
        raise ApiError(404, "not_found", f"you have no copy called {name}")
    return out


@route("GET", "/copies", scope="read", mcp="list_copies",
       summary="Your copies: repository, branch, changes, commits ahead, last commit, site and Remote Control")
def copies(ctx, params, body):
    return 200, {"copies": list(_all(ctx).values())}


@route("GET", "/copies/{name}", scope="read", mcp="get_copy",
       summary="One copy, with its git status")
def copy_get(ctx, params, body):
    out = _one(ctx, params["name"])
    if out["cloned"] and not out.get("removed_at"):
        s = ctx.helper({"op": "git_status", "name": params["name"]})
        out["status"] = {k: s.get(k) for k in ("branch", "detached", "upstream", "ahead", "behind", "changed", "unpushed", "stash")}
    return 200, out


def _clone_follow(name: str):
    """Asked every 2 seconds after the clone started: the clone's state from `copies`."""
    def follow(ctx, answer):
        cp = (ctx.helper({"op": "copies"}).get("copies") or {}).get(name) or {}
        st = cp.get("clone") or {}
        if st.get("failed"):
            return "failed", st["failed"], {"failed": st["failed"]}
        if st.get("cloning"):
            return "running", f"{st.get('phase', '')} {st.get('pct') if st.get('pct') is not None else ''}".strip(), st
        if st.get("done") or cp.get("exists"):
            return "done", st.get("note", ""), {"name": name, "branch": cp.get("ref", "")}
        return "failed", "the clone stopped before it finished", {}
    return follow


@route("POST", "/copies", scope="control", mcp="create_copy",
       summary="Make a new copy: put a repository on your list and clone it (a job)",
       body={"from": ("string", True, "catalog, list or github"),
             "repo": ("string", True, "owner/name, or its GitHub address"),
             "branch": ("string", False, "the branch the copy starts on (default: the repository's)"),
             "name": ("string", False, "the copy's name (default: made from the repository)")})
def copy_create(ctx, params, body):
    source = str(body.get("from", ""))
    if source not in SOURCES:
        raise ApiError(400, "bad_request", "from must be catalog, list or github")
    if not body.get("repo"):
        raise ApiError(400, "bad_request", "repo is required")
    added = ctx.helper({"op": "project_add", "from": source, "repo": str(body["repo"]),
                        "branch": str(body.get("branch", "") or ""), "name": str(body.get("name", "") or "")})
    name = added["name"]
    status, out = ctx.job("clone", {"op": "clone", "name": name}, follow=_clone_follow(name))
    return status, {**out, "name": name, "repo": added.get("repo", ""), "branch": added.get("branch", "")}


def _blockers(b: dict) -> dict:
    """The counts of what blocks removing a copy, from the helper's copy_blockers: nothing of
    what is in it."""
    return {"git": bool(b.get("git", True)), "working": int(b.get("working") or 0),
            "unpushed": {k: int(v) for k, v in (b.get("branches") or {}).items()}, "stash": int(b.get("stash") or 0)}


def _blocked(blockers: dict) -> ApiError:
    return ApiError(409, "blocked", "this copy has work that isn't on GitHub: commit and push it, or throw it away "
                                    "in the dashboard, then remove the copy", blockers=blockers)


@route("DELETE", "/copies/{name}", scope="control", mcp="remove_copy",
       summary="Remove a copy (it is kept until cleanup deletes it). Refused with 409 while it has work that isn't on GitHub")
def copy_delete(ctx, params, body):
    name = params["name"]
    check = ctx.helper({"op": "copy_blockers", "name": name})
    if check.get("blocked"):
        raise _blocked(_blockers(check))
    try:
        r = ctx.helper({"op": "copy_remove", "name": name})
    except ApiError:
        again = ctx.helper({"op": "copy_blockers", "name": name})      # work appeared since the check
        if again.get("blocked"):
            raise _blocked(_blockers(again))
        raise
    return 200, {"removed": True, "removed_at": r.get("removed_at"),
                 "delete_on": (r.get("cleanup") or {}).get("delete_on")}


@route("GET", "/copies/{name}/status", scope="read", mcp="get_status",
       summary="A copy's changed files with their status, unpushed commits per branch and stash count")
def status(ctx, params, body):
    r = ctx.helper({"op": "git_status", "name": params["name"]})
    r.pop("ok", None)
    return 200, r


@route("GET", "/copies/{name}/branches", scope="read", mcp="list_branches",
       summary="The repository's branches on GitHub, with the copy's current one")
def branches(ctx, params, body):
    name = params["name"]
    item = _mine(ctx)[0].get(name)
    if item is None:
        raise ApiError(404, "not_found", f"you have no copy called {name}")
    r = ctx.helper({"op": "branches", "repo": item["repo"]})
    live = (ctx.helper({"op": "copies"}).get("copies") or {}).get(name) or {}
    return 200, {"repo": r.get("repo", item["repo"]), "default": r.get("default", ""),
                 "current": live.get("ref", ""), "branches": r.get("branches", [])}


@route("POST", "/copies/{name}/branches", scope="control", mcp="create_branch",
       summary="Make a branch in a copy and switch to it. Refused with uncommitted changes",
       body={"branch": ("string", True, "the new branch's name"),
             "from": ("string", False, "the branch to start from (default: where the copy is)")})
def branch_create(ctx, params, body):
    if not body.get("branch"):
        raise ApiError(400, "bad_request", "branch is required")
    r = ctx.helper({"op": "git_branch", "name": params["name"], "branch": str(body["branch"]),
                    "from": str(body.get("from", "") or "")})
    return 201, {"branch": r.get("branch", body["branch"])}


@route("POST", "/copies/{name}/checkout", scope="control", mcp="checkout",
       summary="Switch a copy to a branch (a remote branch is made local). git refuses when changes would be lost",
       body={"branch": ("string", True, "the branch")})
def checkout(ctx, params, body):
    if not body.get("branch"):
        raise ApiError(400, "bad_request", "branch is required")
    r = ctx.helper({"op": "git_checkout", "name": params["name"], "branch": str(body["branch"])})
    return 200, {"branch": r.get("branch", body["branch"])}


@route("POST", "/copies/{name}/pull", scope="control", mcp="pull",
       summary="git pull --ff-only in a copy, with your GitHub access")
def pull(ctx, params, body):
    r = ctx.helper({"op": "git_pull", "name": params["name"]})
    return 200, {"branch": r.get("branch", ""), "changed": bool(r.get("changed")), "output": r.get("output", "")}
