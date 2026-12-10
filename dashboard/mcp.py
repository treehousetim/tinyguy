"""Tiny Guy's MCP server: POST /mcp, the MCP streamable HTTP transport (JSON-RPC 2.0, one plain
JSON response per request, no SSE stream), standard library only.

Every request carries the same personal API token as the REST API (`Authorization: Bearer tg_…`);
a request without a valid one gets 401 with `WWW-Authenticate: Bearer`. The tools are the API v1
routes registered with `mcp=` (dashboard/api_v1.py), one tool per route, listed only when the
token has the route's scope. A tool call runs through api_v1.dispatch_as, the code path of the
REST API, so auth, scopes, Act-As, audit and errors are the same. `act_as` on any tool is the
REST API's `Act-As` header for that one call; an `Act-As` header on the /mcp request applies to
every call in it that has no `act_as`.

Methods: initialize, notifications/initialized (and any other notification: 202), ping,
tools/list, tools/call. One JSON-RPC message per request (no batches). The Mcp-Session-Id
returned by initialize is never required back: every request stands alone.

server.py calls handle(method, headers, body) and sends what it returns: (status, extra
headers, a JSON object or None for no body).
"""
from __future__ import annotations

import json
import secrets

import api_v1

PROTOCOL = "2025-06-18"
PROTOCOLS = (PROTOCOL, "2025-03-26")
SERVER_NAME = "tinyguy"
MAX_BODY = 1 << 20

# JSON-RPC error codes
PARSE_ERROR = -32700
INVALID_REQUEST = -32600
METHOD_NOT_FOUND = -32601
INVALID_PARAMS = -32602
INTERNAL_ERROR = -32603

ACT_AS = "act_as"
ACT_AS_SCHEMA = {"type": "string",
                 "description": "An admin's token only: run this one call as this person (their login). "
                               "Refused for another admin, a revoked person or someone without an account."}
PATH_PARAMS = {
    "name": "The copy's name (for agent tools, a group's name works too)",
    "agent": "The coding agent: claude, codex, grok or agy",
    "id": "The job's id",
}
TYPES = {"string": "string", "integer": "integer", "boolean": "boolean", "array": "array", "object": "object"}

_version: str | None = None


def _server_version() -> str:
    global _version
    if _version is None:
        try:
            from tinyguy import version
            _version = version.current().get("version") or "unreleased"
        except Exception:                 # noqa: BLE001 - the version is informational
            _version = "unreleased"
    return _version


# ------------------------------------------------------------------ HTTP
def _rpc_error(id_, code: int, message: str) -> dict:
    return {"jsonrpc": "2.0", "id": id_, "error": {"code": code, "message": message}}


def _result(id_, result: dict) -> dict:
    return {"jsonrpc": "2.0", "id": id_, "result": result}


def _unauthorized(message: str, invalid: bool) -> tuple[int, dict, dict]:
    challenge = 'Bearer realm="tinyguy"' + (', error="invalid_token"' if invalid else "")
    return 401, {"WWW-Authenticate": challenge}, {"error": {"code": "unauthorized", "message": message}}


def handle(method: str, headers, body: bytes) -> tuple[int, dict, dict | None]:
    """One HTTP request to /mcp -> (status, extra response headers, JSON body or None)."""
    if (method or "").upper() != "POST":
        # No server-to-client stream (GET) and no session to end (DELETE).
        return 405, {"Allow": "POST"}, {"error": {"code": "bad_request", "message": "/mcp takes POST only."}}

    if not api_v1.bearer(headers):
        return _unauthorized("Send an API token: Authorization: Bearer tg_… "
                             "(make one in Settings → Personal → API tokens).", invalid=False)
    try:
        ctx = api_v1.authenticate(headers, what="mcp")
    except api_v1.ApiError as e:
        if e.status == 401:
            return _unauthorized(e.message, invalid=True)
        return e.status, {}, e.body()

    version = api_v1._header(headers, "MCP-Protocol-Version")
    if version and version not in PROTOCOLS:
        return 400, {}, _rpc_error(None, INVALID_REQUEST, f"Unsupported MCP-Protocol-Version {version}; "
                                                          f"supported: {', '.join(PROTOCOLS)}")
    if len(body or b"") > MAX_BODY:
        return 413, {}, _rpc_error(None, INVALID_REQUEST, "The request is larger than 1 MB.")
    try:
        msg = json.loads(body or b"")
    except (ValueError, UnicodeDecodeError):
        return 400, {}, _rpc_error(None, PARSE_ERROR, "Parse error: the body isn't JSON.")
    if isinstance(msg, list):
        return 400, {}, _rpc_error(None, INVALID_REQUEST, "Send one JSON-RPC message per request (no batches).")

    extra: dict = {}
    reply = _message(msg, ctx, extra)
    if reply is None:                              # a notification or a response: nothing to say
        return 202, {}, None
    return 200, extra, reply


# ------------------------------------------------------------------ JSON-RPC
def _message(msg, ctx, session: dict) -> dict | None:
    if not isinstance(msg, dict) or msg.get("jsonrpc") != "2.0":
        return _rpc_error(msg.get("id") if isinstance(msg, dict) else None, INVALID_REQUEST, "Not a JSON-RPC 2.0 message")
    if "method" not in msg:                        # a response to a server request: none are sent
        return None
    method, params = msg["method"], msg.get("params") or {}
    notification = "id" not in msg
    id_ = msg.get("id")
    if not isinstance(method, str) or not isinstance(params, dict) or (
            not notification and not isinstance(id_, (str, int))) or isinstance(id_, bool):
        return None if notification else _rpc_error(id_ if isinstance(id_, (str, int)) else None,
                                                    INVALID_REQUEST, "Invalid request")
    if notification:                               # notifications/initialized, cancelled, …
        return None
    try:
        if method == "initialize":
            return _result(id_, _initialize(params, session))
        if method == "ping":
            return _result(id_, {})
        if method == "tools/list":
            return _result(id_, {"tools": [t for _, t in _tools(ctx)]})
        if method == "tools/call":
            return _tools_call(id_, params, ctx)
        return _rpc_error(id_, METHOD_NOT_FOUND, f"Method not found: {method}")
    except Exception as e:                         # noqa: BLE001 - a JSON-RPC error, never a 500
        return _rpc_error(id_, INTERNAL_ERROR, f"Internal error: {type(e).__name__}")


def _initialize(params: dict, session: dict) -> dict:
    asked = params.get("protocolVersion")
    session["Mcp-Session-Id"] = secrets.token_urlsafe(24)
    return {
        "protocolVersion": asked if asked in PROTOCOLS else PROTOCOL,
        "capabilities": {"tools": {}},
        "serverInfo": {"name": SERVER_NAME, "title": "Tiny Guy", "version": _server_version()},
        "instructions": "Tiny Guy's API: your copies of repositories, their branches, sites, checks, errors "
                        "and coding agents. Each tool is one API v1 endpoint. A tool that starts a long job "
                        "returns {\"job\": id}; get_job reports how it is going.",
    }


# ------------------------------------------------------------------ tools
def _arg_names(route) -> tuple[list[str], dict[str, str], dict[str, str]]:
    """The route's path parameters, and its query and body fields keyed by the tool argument
    that carries each one. A query or body field with a path parameter's name (POST
    /copies/{name}/branches {name}) is the argument `<query|body>_<field>`."""
    path = list(route.params)
    taken = set(path) | {ACT_AS}
    query, body = {}, {}
    for kind, fields, out in (("query", route.query or {}, query), ("body", route.body or {}, body)):
        for field in fields:
            arg = field if field not in taken else f"{kind}_{field}"
            out[arg] = field
            taken.add(arg)
    return path, query, body


def _spec(spec) -> tuple[str, bool, str]:
    """A route's field schema: (type, required, description)."""
    typ, required, desc = (tuple(spec) + ("string", False, ""))[:3]
    return typ, bool(required), desc


def _schema(spec) -> dict:
    typ, _required, desc = _spec(spec)
    s = {"type": TYPES.get(typ, "string")}
    if desc:
        s["description"] = desc
    return s


def _tool(route) -> dict:
    path, query, body = _arg_names(route)
    props, required = {}, []
    for p in path:
        props[p] = {"type": "string"}
        if p in PATH_PARAMS:
            props[p]["description"] = PATH_PARAMS[p]
        required.append(p)
    for args, fields in ((query, route.query or {}), (body, route.body or {})):
        for arg, field in args.items():
            spec = fields[field]
            props[arg] = _schema(spec)
            if _spec(spec)[1]:
                required.append(arg)
    props[ACT_AS] = dict(ACT_AS_SCHEMA)
    schema = {"type": "object", "properties": props, "additionalProperties": False}
    if required:
        schema["required"] = required
    tool = {"name": route.mcp,
            "description": f"{route.summary} ({route.method} /api/v1{route.path})".strip(),
            "inputSchema": schema,
            "annotations": {"readOnlyHint": route.method == "GET", "openWorldHint": False}}
    if route.method in ("GET", "PUT", "DELETE"):
        tool["annotations"]["idempotentHint"] = True
    return tool


def _routes():
    return [r for r in api_v1.routes() if r.mcp]


def _tools(ctx) -> list[tuple[object, dict]]:
    """(route, tool) for each route with an MCP name whose scope the token has."""
    return [(r, _tool(r)) for r in _routes() if r.scope in ctx.scopes]


def _text_result(text: str, error: bool = False) -> dict:
    r = {"content": [{"type": "text", "text": text}]}
    if error:
        r["isError"] = True
    return r


def _check_type(arg: str, value, spec) -> str:
    typ = _spec(spec)[0]
    ok = {"string": lambda v: isinstance(v, str),
          "integer": lambda v: isinstance(v, int) and not isinstance(v, bool),
          "boolean": lambda v: isinstance(v, bool),
          "array": lambda v: isinstance(v, list),
          "object": lambda v: isinstance(v, dict)}.get(typ, lambda v: True)(value)
    return "" if ok else f"{arg} must be {'an' if typ[0] in 'aeio' else 'a'} {typ}"


def _tools_call(id_, params: dict, ctx) -> dict:
    name, args = params.get("name"), params.get("arguments") or {}
    if not isinstance(name, str) or not isinstance(args, dict):
        return _rpc_error(id_, INVALID_PARAMS, "tools/call needs a tool name and an arguments object")
    match = api_v1.find_tool(name)
    if match is None or match.scope not in ctx.scopes:
        why = "" if match is None else f" (the token doesn't have the {match.scope} scope)"
        return _rpc_error(id_, INVALID_PARAMS, f"Unknown tool: {name}{why}")

    path, query, body = _arg_names(match)
    problems = [f"unknown argument {a}" for a in args if a not in path and a not in query and a not in body
                and a != ACT_AS]
    values, data = {}, {}
    for p in path:
        v = args.get(p)
        if not isinstance(v, str) or not v:
            problems.append(f"{p} is required and must be a string")
        else:
            values[p] = v
    for args_of, fields, out in ((query, match.query or {}, values),
                                           (body, match.body or {}, data)):
        for arg, field in args_of.items():
            spec = fields[field]
            if arg not in args or args[arg] is None:
                if _spec(spec)[1]:
                    problems.append(f"{arg} is required")
                continue
            bad = _check_type(arg, args[arg], spec)
            if bad:
                problems.append(bad)
                continue
            out[field] = args[arg]
    act_as = args.get(ACT_AS)
    if act_as is not None and (not isinstance(act_as, str) or not act_as):
        problems.append(f"{ACT_AS} must be a person's login")
    if problems:
        return _result(id_, _text_result("bad_request: " + "; ".join(problems), error=True))

    status, payload = api_v1.dispatch_as(ctx, match, values, data, act_as=act_as or "")
    return _result(id_, _render(status, payload))


def _render(status: int, payload) -> dict:
    payload = payload if payload is not None else {}
    acting = payload.get("acting_as") if isinstance(payload, dict) else None
    prefix = f"(acting as {acting})\n" if acting else ""
    if status >= 400:
        err = payload.get("error") if isinstance(payload, dict) else None
        err = err if isinstance(err, dict) else {}
        text = f"{err.get('code') or 'error'}: {err.get('message') or f'HTTP {status}'}"
        rest = {k: v for k, v in payload.items() if k not in ("error", "acting_as")} if isinstance(payload, dict) else {}
        if rest:
            text += "\n" + json.dumps(rest, indent=2, ensure_ascii=False)
        return _text_result(prefix + text, error=True)
    return _text_result(prefix + json.dumps(payload, indent=2, ensure_ascii=False))
