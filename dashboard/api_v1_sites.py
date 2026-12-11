"""API v1: a copy's site, logs, migrate, reset, checks, errors and Remote Control.

Each handler calls the account helper op the dashboard's own buttons call
(copies, serve, site_log, migrate, reset, checks, checks_run, errors, rc), as the
person the call runs as. Remote Control's state comes from rc_status
(lib/tinyguy/remotecontrol.py)."""
from __future__ import annotations

from api_v1 import ApiError, route

ACTIONS = {"start": "on", "stop": "off", "restart": "restart"}
LOG_LINES = 200, 5000           # the default, the most

_NAME = {"name": ("string", True, "the copy's name")}


def _copy(ctx, name: str) -> dict:
    """One copy's entry from the helper's `copies` op, the way the dashboard lists it."""
    r = ctx.helper({"op": "copies"})
    cp = (r.get("copies") or {}).get(name)
    if cp is None or not cp.get("exists"):
        raise ApiError(404, "not_found", f"you have no copy called {name}")
    return cp


@route("GET", "/copies/{name}/site", scope="read", mcp="get_site",
       summary="A copy's site: state, address, health and ports")
def site_get(ctx, params, body):
    cp = _copy(ctx, params["name"])
    out = {"state": cp.get("serve", "inactive"), "url": cp.get("site", ""),
           "health": cp.get("health", ""), "ports": cp.get("ports", [])}
    if cp.get("serve_note"):
        out["note"] = cp["serve_note"]
    return 200, out


@route("POST", "/copies/{name}/site", scope="control", mcp="set_site",
       summary="Start, stop or restart a copy's site",
       body={"action": ("string", True, "start, stop or restart")})
def site_set(ctx, params, body):
    on = ACTIONS.get(str(body.get("action", "")))
    if on is None:
        raise ApiError(400, "bad_request", "action must be start, stop or restart")
    r = ctx.helper({"op": "serve", "name": params["name"], "on": on})
    return 200, {"url": r.get("site", ""), "action": body["action"]}


@route("GET", "/copies/{name}/logs", scope="read", mcp="get_logs",
       summary="The end of a copy's site log",
       query={"lines": ("integer", False, "how many lines, 1 to 5000 (default 200)")})
def logs(ctx, params, body):
    raw = params.get("lines")
    try:
        lines = LOG_LINES[0] if raw in (None, "") else int(raw)
    except (TypeError, ValueError):
        lines = 0
    if not 1 <= lines <= LOG_LINES[1]:
        raise ApiError(400, "bad_request", f"lines must be a whole number from 1 to {LOG_LINES[1]}")
    r = ctx.helper({"op": "site_log", "name": params["name"], "lines": lines})
    return 200, {"log": r.get("log", "")}


@route("POST", "/copies/{name}/migrate", scope="control", mcp="migrate",
       summary="Run a copy's migrate command")
def migrate(ctx, params, body):
    r = ctx.helper({"op": "migrate", "name": params["name"]})
    return 200, {"output": r.get("output", "")}


@route("POST", "/copies/{name}/reset", scope="control", mcp="reset_data",
       summary="Reset a copy's data; confirm must be the copy's name",
       body={"confirm": ("string", True, "the copy's name, to confirm")})
def reset(ctx, params, body):
    if body.get("confirm") != params["name"]:
        raise ApiError(400, "bad_request", f"confirm must be the copy's name, {params['name']}")
    r = ctx.helper({"op": "reset", "name": params["name"]})
    return 200, {"started": bool(r.get("started")), "output": r.get("output", "")}


@route("GET", "/copies/{name}/checks", scope="read", mcp="get_checks",
       summary="A copy's checks and their last results")
def checks_get(ctx, params, body):
    r = ctx.helper({"op": "checks", "name": params["name"]})
    return 200, {k: v for k, v in r.items() if k != "ok"}


@route("POST", "/copies/{name}/checks/run", scope="control", mcp="run_checks",
       summary="Run a copy's checks (all, or one) as a job",
       body={"check": ("string", False, "one check's name (default: all)")})
def checks_run(ctx, params, body):
    payload = {"op": "checks_run", "name": params["name"], "action": "run"}
    if body.get("check"):
        payload["check"] = str(body["check"])
    return ctx.job("checks_run", payload)


@route("GET", "/copies/{name}/errors", scope="read", mcp="get_errors",
       summary="A copy's errors, grouped",
       query={"since_start": ("boolean", False, "only those since the copy last started")})
def errors(ctx, params, body):
    since = str(params.get("since_start", "")).lower() in ("1", "true", "yes")
    r = ctx.helper({"op": "errors", "name": params["name"], "since_start": since})
    return 200, {k: v for k, v in r.items() if k != "ok"}


RC_FIELDS = ("on", "state", "session_name", "agent", "started_at", "last_activity", "url", "group")


def _rc_entry(e: dict) -> dict:
    return {k: e[k] for k in RC_FIELDS if k in e}


@route("GET", "/copies/{name}/rc", scope="read", mcp="get_remote_control",
       summary="A copy's or group's Remote Control: on; state (connected: Claude runs with Remote Control and "
               "its screen changed in the last 5 minutes; idle: it runs and its screen hasn't changed for "
               "longer; offline: on, with no such Claude running; off); session_name, the name the Claude app "
               "shows (the running Claude's; with none running, the name its next start gets: the machine "
               "prefix, then the repository prefix and the copy's name, or the group prefix); agent; started_at and last_activity (seconds since 1970); url, the session on claude.ai, "
               "when Claude Code's files show it; group, for a copy in a group (the group's Claude is its Claude)")
def rc_get(ctx, params, body):
    r = ctx.helper({"op": "rc_status", "name": params["name"]})
    e = (r.get("sessions") or {}).get(params["name"])
    if e is None:
        raise ApiError(404, "not_found", f"you have no copy or group called {params['name']}")
    return 200, _rc_entry(e)


@route("GET", "/remote-control", scope="read", mcp="list_remote_control",
       summary="Every Remote Control that is on, across your copies and groups: each one's name, kind "
               "(copy or group) and the fields of GET /copies/{name}/rc")
def rc_list(ctx, params, body):
    r = ctx.helper({"op": "rc_status"})
    return 200, {"sessions": [{"name": n, "kind": e.get("kind", "copy"), **_rc_entry(e)}
                              for n, e in (r.get("sessions") or {}).items() if e.get("on")]}


@route("POST", "/copies/{name}/rc", scope="control", mcp="set_remote_control",
       summary="Turn a copy's Remote Control on or off",
       body={"on": ("boolean", True, "true to turn it on, false to turn it off")})
def rc(ctx, params, body):
    if not isinstance(body.get("on"), bool):
        raise ApiError(400, "bad_request", "on must be true or false")
    r = ctx.helper({"op": "rc", "name": params["name"], "on": "on" if body["on"] else "off"})
    return 200, {"on": body["on"], "rc": r.get("rc", "")}
