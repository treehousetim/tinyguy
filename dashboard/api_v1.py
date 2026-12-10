"""Tiny Guy's API, version 1: https://<dashboard>/api/v1/... and the MCP tools (dashboard/mcp.py),
which run the same code.

Who is calling: the edge (Caddy) lets a request to /api/v1 or /mcp through only from a tailnet
device (server.py's /auth), with no identity of its own; the personal API token in
`Authorization: Bearer tg_…` decides who the caller is. The account helper checks the token
against its file (lib/tinyguy/apitokens.py, op api_token_check) on every call, so a revoked
token, an expired one, or a person taken off the user list stops working at once.

Acting as someone: any call may send `Act-As: <login>` (an MCP tool call: the argument act_as).
That one call then runs as that person. Only an admin's token may; acting as another admin, a
revoked person or someone without an account is refused. The helper records each such call in
its audit log and in the person's "acted as you" list; the answer carries "acting_as". The
person's own things stay theirs: their SSH keys, their API tokens, the removal drill-down
(copy_check, copy_files, copy_diff) and setting secret values (PERSON_ONLY_OPS).

A module adds its endpoints with @route and is imported by server.py:

    @route("GET", "/copies/{name}/branches", scope="read", summary="…", mcp="list_branches")
    def branches(ctx, params, body):      # params: path and query values (str); body: a dict
        r = ctx.helper({"op": "branches", "name": params["name"]})
        return 200, {"branches": r["branches"]}

- route(method, path, scope, summary, mcp=None, body=None, query=None): body and query are
  {"field": ("string"|"integer"|"boolean"|"array"|"object", required, "description")}.
  Required fields and their types are checked before the handler runs (bad_request).
- A handler returns (status, dict). A list is answered as {"items": [...]}. It raises
  ApiError(status, code, message, **extra) to refuse; extra keys go beside "error".
- ctx: login, unix, role (who the call runs as: the person acted as, when there is one),
  actor (the admin's login when acting as someone, else ""), token_name, scopes;
  ctx.helper(payload) (the person's login, actor and role added; a refusal raises
  ApiError(400, "refused", <the helper's text>)); ctx.job(kind, payload, follow=None) → 202.
- Errors: {"error": {"code": …, "message": …}}; codes bad_request, unauthorized, forbidden,
  not_found, conflict, refused, unavailable (and internal, for a bug).

dispatch(method, path, headers, body) is server.py's way in; the MCP server authenticates once
(authenticate(headers)) and runs each tool with dispatch_as(ctx, route, args, act_as=…).

Tests: TestBackend stands in for the account helper (people, tokens, and a fake for the other
operations):
    tb = TestBackend(helper=lambda p: {"ok": True, "branches": []}).install()
    tok = tb.token("alice@example.com")           # an active member, scopes read/control/agents
    status, body = dispatch("GET", "/api/v1/me", {"Authorization": f"Bearer {tok}"}, None)
    tb.uninstall()
"""

from __future__ import annotations

import json
import logging
import re
import secrets
import subprocess
import sys
import threading
import time
from dataclasses import dataclass, field
from pathlib import Path
from urllib.parse import parse_qs, unquote

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
from tinyguy import apitokens  # noqa: E402
from tinyguy import provision  # noqa: E402

log = logging.getLogger("tinyguy-api")

PREFIX = ("api", "v1")
MAX_BODY = 64 * 1024
TYPES = {"string": str, "integer": int, "boolean": bool, "array": list, "object": dict}
STATUS = {"bad_request": 400, "unauthorized": 401, "forbidden": 403, "not_found": 404, "conflict": 409,
          "refused": 400, "unavailable": 503, "internal": 500}
# The person's own, never done while an admin acts as them (the browser's View as refuses
# the same ones).
PERSON_ONLY_OPS = {"ssh_keys", "ssh_key_add", "ssh_key_remove", "copy_check", "copy_files", "copy_diff",
                   "secrets_set", "secrets_remove", "secrets_share", "api_tokens", "api_token_create",
                   "api_token_revoke", "github_add", "github_remove", "github_share"}
HELPER_TIMEOUTS = {"reset": 2 * 3600 + 60, "clone": 2 * 3600 + 60}


class ApiError(Exception):
    def __init__(self, status: int, code: str, message: str, **extra):
        super().__init__(message)
        self.status = status
        self.code = code
        self.message = message
        self.extra = extra

    def body(self) -> dict:
        return {**self.extra, "error": {"code": self.code, "message": self.message}}


# ------------------------------------------------------------------ the account helper
def _helper_request(payload: dict) -> dict:
    return provision.request(payload, timeout=HELPER_TIMEOUTS.get(payload.get("op"), 900))


def _audit(text: str) -> None:
    log.info("api %s", text)
    subprocess.run(["logger", "-t", "tinyguy-users", "--", text], check=False, timeout=5)


class Backend:
    """What the API calls outside itself; TestBackend replaces it in tests."""
    helper = staticmethod(_helper_request)
    audit = staticmethod(_audit)


BACKEND = Backend()


def call_helper(payload: dict) -> dict:
    """The helper's answer; ApiError when it doesn't answer or refuses."""
    try:
        r = BACKEND.helper(payload)
    except FileNotFoundError:
        raise ApiError(503, "unavailable", "The account helper isn't running here (tinyguy-provision).") from None
    except (OSError, ValueError) as e:
        raise ApiError(503, "unavailable", f"The account helper didn't answer: {e}") from None
    if not isinstance(r, dict):
        raise ApiError(503, "unavailable", "The account helper gave an answer that isn't JSON.")
    if not r.get("ok", True):
        code = r.get("code") if r.get("code") in STATUS else "refused"
        raise ApiError(STATUS[code], code, str(r.get("error") or "refused"))
    return r


# ------------------------------------------------------------------ routes
@dataclass
class Route:
    method: str
    path: str
    scope: str
    summary: str
    fn: object
    mcp: str | None = None
    body: dict | None = None
    query: dict | None = None
    params: list = field(default_factory=list)   # the path's {names}, in order
    regex: re.Pattern = None                     # type: ignore[assignment]


ROUTES: list[Route] = []
SEGMENT_RE = re.compile(r"^(\{[a-z_][a-z0-9_]*\}|[a-z0-9._-]+)$")


def route(method: str, path: str, scope: str, summary: str, mcp: str | None = None,
          body: dict | None = None, query: dict | None = None):
    method = method.upper()
    if method not in ("GET", "POST", "PUT", "PATCH", "DELETE"):
        raise ValueError(f"{method} {path}: unknown method")
    if scope not in apitokens.SCOPES:
        raise ValueError(f"{method} {path}: unknown scope {scope!r}")
    parts = path.strip("/").split("/")
    if not path.startswith("/") or not all(SEGMENT_RE.fullmatch(p) for p in parts):
        raise ValueError(f"{method} {path}: a path is /literal/{{name}}/…")
    names = [p[1:-1] for p in parts if p.startswith("{")]
    for schema in (body or {}), (query or {}):
        for k, spec in schema.items():
            if not (isinstance(spec, tuple) and len(spec) == 3 and spec[0] in TYPES and isinstance(spec[1], bool)):
                raise ValueError(f"{method} {path}: {k}: a field is (type, required, description)")
    regex = re.compile("^/" + "/".join("([^/]+)" if p.startswith("{") else re.escape(p) for p in parts) + "$")

    def add(fn):
        for r in ROUTES:
            if r.method == method and r.regex.pattern == regex.pattern:
                raise ValueError(f"{method} {path} is registered twice")
            if mcp and r.mcp == mcp:
                raise ValueError(f"MCP tool {mcp} is registered twice")
        ROUTES.append(Route(method, path, scope, summary, fn, mcp, body, query, names, regex))
        return fn
    return add


def routes() -> list[Route]:
    return list(ROUTES)


def find_tool(name: str) -> Route | None:
    return next((r for r in ROUTES if r.mcp and r.mcp == name), None)


def match(method: str, rel: str) -> tuple[Route, dict]:
    """(route, path values) for a path under /api/v1; ApiError 404 / 405."""
    found, allowed = [], []
    for r in ROUTES:
        m = r.regex.fullmatch(rel)
        if m:
            (found if r.method == method else allowed).append((r, m))
    if not found:
        if allowed:
            raise ApiError(405, "bad_request", f"{rel} doesn't take {method}; it takes "
                                               f"{', '.join(sorted({r.method for r, _ in allowed}))}.")
        raise ApiError(404, "not_found", f"There is no {method} {rel} in the API.")
    r, m = min(found, key=lambda x: len(x[0].params))    # /jobs/active before /jobs/{id}
    values = {}
    for name, raw in zip(r.params, m.groups()):
        v = unquote(raw)
        if not v or "/" in v or any(ord(c) < 32 for c in v) or v in (".", ".."):
            raise ApiError(404, "not_found", f"There is no {method} {rel} in the API.")
        values[name] = v
    return r, values


# ------------------------------------------------------------------ jobs
JOBS: dict[str, dict] = {}
JOBS_LOCK = threading.Lock()
JOB_KEEP = 3600          # a finished job is kept this long
JOB_MAX = 500
JOB_FOLLOW_MAX = 2 * 3600
TAIL = 4000


def _job_prune(now: float) -> None:
    for jid in [k for k, j in JOBS.items() if j["state"] != "running" and now - j["finished"] > JOB_KEEP]:
        JOBS.pop(jid, None)
    while len(JOBS) >= JOB_MAX:
        old = min(JOBS.values(), key=lambda j: j["started"])
        JOBS.pop(old["id"], None)


def _job_public(j: dict) -> dict:
    return {"id": j["id"], "kind": j["kind"], "state": j["state"], "started": int(j["started"]),
            "finished": int(j["finished"]) or None, "output_tail": j["output_tail"], "result": j["result"]}


# ------------------------------------------------------------------ the caller
@dataclass
class Ctx:
    login: str
    unix: str
    role: str
    actor: str = ""                  # the admin's login while acting as someone
    token_name: str = ""
    token_id: str = ""
    scopes: tuple = ()
    expires: int = 0
    owner: dict = field(default_factory=dict)    # the token's person: {login, unix, role}
    _token: str = field(default="", repr=False)

    @property
    def acting(self) -> bool:
        return bool(self.actor)

    def helper(self, payload: dict) -> dict:
        """The helper, as this person (their login, actor and role, as the dashboard sends them);
        while acting as someone, on the record and never for PERSON_ONLY_OPS."""
        op = str(payload.get("op", ""))
        if self.actor and op in PERSON_ONLY_OPS:
            raise ApiError(403, "forbidden", f"Only {self.login} can do this, not an admin acting as them.")
        if self.actor:
            BACKEND.audit(f"as={self.login} op={op} name={payload.get('name', '')} by={self.actor} "
                          f"via token {self.token_name}")
        return call_helper({**payload, "login": self.login, "actor": self.login, "role": self.role})

    def job(self, kind: str, payload: dict, follow=None) -> tuple[int, dict]:
        """A helper call that takes minutes, run in the background: 202 {"job": id}. GET
        /jobs/{id} gives its state (running, done or failed), output_tail and result (the
        helper's answer). follow(ctx, answer) -> (state, output_tail, result), when given, is
        asked every 2 seconds after the helper answered, for work the helper started and keeps
        doing on its own (a checks run), until it says done or failed."""
        now = time.time()
        jid = secrets.token_hex(8)
        j = {"id": jid, "kind": kind, "login": self.login, "state": "running", "started": now, "finished": 0,
             "output_tail": "", "result": None}
        with JOBS_LOCK:
            _job_prune(now)
            JOBS[jid] = j

        def run():
            try:
                r = self.helper(payload)
                tail = str(r.get("output") or "")[-TAIL:]
                state, result = "done", r
                if follow is not None:
                    until = time.time() + JOB_FOLLOW_MAX
                    while True:
                        state, tail, result = follow(self, r)
                        tail = str(tail or "")[-TAIL:]
                        if state != "running" or time.time() > until:
                            break
                        with JOBS_LOCK:
                            j.update(output_tail=tail, result=result)
                        time.sleep(2)
                    if state == "running":
                        state = "failed"
                        tail += "\n(stopped following it after two hours)"
            except ApiError as e:
                state, tail, result = "failed", "", e.body()
            except Exception as e:                    # noqa: BLE001 - the job says so
                log.exception("job %s (%s) failed", jid, kind)
                state, tail, result = "failed", "", {"error": {"code": "internal", "message": str(e)}}
            with JOBS_LOCK:
                j.update(state=state, output_tail=tail, result=result, finished=time.time())

        threading.Thread(target=run, name=f"api-job-{kind}", daemon=True).start()
        return 202, {"job": jid}


def _header(headers, name: str) -> str:
    if headers is None:
        return ""
    v = headers.get(name) if hasattr(headers, "get") else None
    if v is None and isinstance(headers, dict):
        v = next((val for k, val in headers.items() if k.lower() == name.lower()), None)
    return str(v or "").strip()


def bearer(headers) -> str:
    auth = _header(headers, "Authorization")
    scheme, _, tok = auth.partition(" ")
    return tok.strip() if scheme.lower() == "bearer" else ""


def _check(token: str, act_as: str, what: str) -> Ctx:
    r = call_helper({"op": "api_token_check", "token": token, "act_as": act_as, "what": what})
    t = r.get("token") or {}
    owner = {"login": r["login"], "unix": r["account"], "role": r["role"]}
    base = dict(token_name=t.get("name", ""), token_id=t.get("id", ""), scopes=tuple(t.get("scopes") or ()),
                expires=int(t.get("expires") or 0), owner=owner, _token=token)
    a = r.get("acting_as")
    if a:
        return Ctx(a["login"], a["account"], a["role"], actor=r["login"], **base)
    return Ctx(owner["login"], owner["unix"], owner["role"], **base)


def authenticate(headers, act_as: str | None = None, what: str = "") -> Ctx:
    """The caller, from the Bearer token (and Act-As: the header, unless act_as is given).
    ApiError 401 / 403 when refused."""
    token = bearer(headers)
    if not token:
        raise ApiError(401, "unauthorized", "Send an API token: Authorization: Bearer tg_… "
                                            "(make one in Settings → Personal → API tokens).")
    return _check(token, _header(headers, "Act-As") if act_as is None else act_as, what)


# ------------------------------------------------------------------ running a route
def _check_fields(schema: dict | None, values: dict, where: str, strict: bool) -> None:
    for k, (typ, required, _desc) in (schema or {}).items():
        if k not in values or values[k] is None:
            if required:
                raise ApiError(400, "bad_request", f"{k} is required ({where}).")
            continue
        v = values[k]
        if where == "query":
            if typ == "integer" and not re.fullmatch(r"-?[0-9]{1,12}", v):
                raise ApiError(400, "bad_request", f"{k} is a whole number.")
            if typ == "boolean" and v.lower() not in ("true", "false", "1", "0"):
                raise ApiError(400, "bad_request", f"{k} is true or false.")
            continue
        ok = isinstance(v, TYPES[typ]) and not (typ == "integer" and isinstance(v, bool))
        if not ok:
            raise ApiError(400, "bad_request", f"{k} is {'an' if typ[0] in 'aeio' else 'a'} {typ}.")
    if strict and schema is not None:
        extra = sorted(set(values) - set(schema))
        if extra:
            raise ApiError(400, "bad_request", f"Unknown field {extra[0]!r}; this call takes "
                                               f"{', '.join(schema) or 'no fields'}.")


def run(ctx: Ctx, r: Route, params: dict, body: dict) -> tuple[int, dict]:
    """The route as this caller: scope, fields, the handler; (status, answer)."""
    if r.scope not in ctx.scopes:
        raise ApiError(403, "forbidden", f"This token ({ctx.token_name}) doesn't have the {r.scope} scope.")
    _check_fields(r.query, {k: v for k, v in params.items() if k not in r.params}, "query", strict=False)
    _check_fields(r.body, body, "body", strict=True)
    out = r.fn(ctx, dict(params), dict(body))
    if not (isinstance(out, tuple) and len(out) == 2):
        raise ApiError(500, "internal", f"{r.method} {r.path} answered something that isn't (status, body).")
    status, obj = out
    if isinstance(obj, list):
        obj = {"items": obj}
    obj = dict(obj or {})
    if ctx.actor:
        obj["acting_as"] = ctx.login
    return int(status), obj


def _guard(fn, *a) -> tuple[int, dict]:
    try:
        return fn(*a)
    except ApiError as e:
        return e.status, e.body()
    except Exception as e:                            # noqa: BLE001 - one call fails, not the server
        log.exception("API call failed")
        return 500, {"error": {"code": "internal", "message": f"The call hit an error ({type(e).__name__})."}}


def split_path(raw: str) -> tuple[str, dict]:
    """(the path under /api/v1, as /a/b with each part still %-escaped; the query's values)."""
    path, _, q = (raw or "").partition("?")
    path = path.split("#", 1)[0]
    parts = path.split("/")[1:] if path.startswith("/") else path.split("/")
    if parts and parts[-1] == "":
        parts = parts[:-1]
    if [unquote(p).lower() for p in parts[:2]] != list(PREFIX):
        raise ApiError(404, "not_found", "The API is under /api/v1.")
    rest = parts[2:]
    if any(p == "" or unquote(p) in (".", "..") for p in rest):
        raise ApiError(404, "not_found", f"There is no {path} in the API.")
    query = {k: v[-1] for k, v in parse_qs(q, keep_blank_values=True).items()}
    return "/" + "/".join(rest), query


def parse_body(body) -> dict:
    if body is None or body == b"" or body == "":
        return {}
    if isinstance(body, dict):
        return body
    if isinstance(body, (bytes, bytearray)) and len(body) > MAX_BODY:
        raise ApiError(400, "bad_request", f"The request body is larger than {MAX_BODY // 1024} KB.")
    try:
        d = json.loads(body)
    except ValueError:
        raise ApiError(400, "bad_request", "The request body isn't JSON.") from None
    if not isinstance(d, dict):
        raise ApiError(400, "bad_request", "The request body is a JSON object.")
    return d


def dispatch(method: str, path: str, headers, body) -> tuple[int, dict]:
    """One call to /api/v1/… : (status, answer). Never raises."""
    def go():
        rel, query = split_path(path)
        m = (method or "").upper()
        ctx = authenticate(headers, what=f"{m} {unquote(rel)}")
        r, values = match(m, rel)
        return run(ctx, r, {**query, **values}, parse_body(body))
    return _guard(go)


def dispatch_as(ctx: Ctx, r: Route, params: dict, body: dict | None = None, act_as: str = "",
                via: str = "mcp") -> tuple[int, dict]:
    """A route for a caller authenticate() gave (the MCP server's tools/call). params: the
    path's and query's values; body: the body's fields (None: the fields of params the route's
    body names are its body). act_as: run this one call as that person. Never raises."""
    def go():
        p = {k: v for k, v in (params or {}).items() if k != "act_as"}
        who = act_as or (params or {}).get("act_as") or ""
        b = body
        if b is None:
            b = {k: p.pop(k) for k in list(p) if r.body and k in r.body and k not in r.params}
        for name in r.params:
            v = p.get(name)
            if not isinstance(v, str) or not v or "/" in v or v in (".", ".."):
                raise ApiError(400, "bad_request", f"{name} is required.")
        p = {k: v if isinstance(v, str) else json.dumps(v) if not isinstance(v, bool) else str(v).lower()
             for k, v in p.items()}
        concrete = r.path
        for name in r.params:
            concrete = concrete.replace("{" + name + "}", p[name])
        c = ctx
        if who and str(who).strip().lower() != (ctx.login.lower() if ctx.actor else ""):
            c = _check(ctx._token, str(who), f"{via} {r.mcp or ''}: {r.method} {concrete}".strip())
        return run(c, r, p, b or {})
    return _guard(go)


# ------------------------------------------------------------------ tests
class TestBackend:
    """The account helper for tests: people, tokens (lib/tinyguy/apitokens.py's own rules)
    and `helper` (a function) for every other operation; .calls and .audits record what
    reached it."""

    __test__ = False      # not a unittest case

    def __init__(self, helper=None):
        self.fake = helper or (lambda payload: {"ok": True})
        self.data = apitokens.empty()
        self.people: list[dict] = []
        self.calls: list[dict] = []
        self.audits: list[str] = []
        self._saved = None

    def person(self, login: str, role: str = "member", status: str = "active", unix: str | None = None) -> dict:
        p = next((x for x in self.people if x["login"] == login), None)
        if p is None:
            p = {"login": login, "unix": unix or re.sub(r"[^a-z0-9]", "", login.split("@")[0].lower())[:20] or "u",
                 "role": role, "status": status}
            self.people.append(p)
        p.update(role=role, status=status)
        return p

    def token(self, login: str, scopes=("read", "control", "agents"), name: str = "test", role: str | None = None,
              days: int = 90) -> str:
        p = next((x for x in self.people if x["login"] == login), None)
        if p is None or role is not None:
            p = self.person(login, role or (p or {}).get("role", "member"))
        n = name if not any(t["name"] == name and t["account"] == p["unix"] for t in self.data["tokens"]) \
            else f"{name} {len(self.data['tokens'])}"
        tok, _ = apitokens.create(self.data, p["login"], p["unix"], p["role"] == "admin", n, list(scopes), days)
        return tok

    def helper(self, payload: dict) -> dict:
        self.calls.append(dict(payload))
        if payload.get("op") == "api_token_check":
            try:
                out, rec = apitokens.check(self.data, payload.get("token"), self.people,
                                           str(payload.get("act_as") or ""))
            except apitokens.Refusal as e:
                return {"ok": False, "code": e.code, "error": e.message}
            apitokens.touch(rec)
            if out.get("acting_as"):
                a = out["acting_as"]
                apitokens.note_acted(self.data, a["account"], out["login"], str(payload.get("what", "")),
                                     rec["name"])
                self.audit(f"as={a['login']} op={payload.get('what', '')} by={out['login']} via token {rec['name']}")
            return {"ok": True, **out}
        return self.fake(payload)

    def audit(self, text: str) -> None:
        self.audits.append(text)

    def install(self) -> "TestBackend":
        self._saved = (BACKEND.helper, BACKEND.audit)
        BACKEND.helper, BACKEND.audit = self.helper, self.audit
        return self

    def uninstall(self) -> None:
        if self._saved:
            BACKEND.helper, BACKEND.audit = self._saved
            self._saved = None

    def __enter__(self):
        return self.install()

    def __exit__(self, *exc):
        self.uninstall()


# ------------------------------------------------------------------ the framework's own routes
@route("GET", "/me", scope="read", summary="Who the token belongs to, and who this call runs as.", mcp="whoami")
def me(ctx: Ctx, params: dict, body: dict):
    return 200, {"login": ctx.login, "unix": ctx.unix, "role": ctx.role,
                 "token": {"name": ctx.token_name, "scopes": list(ctx.scopes), "expires": ctx.expires,
                           "login": ctx.owner.get("login", ctx.login)}}


@route("GET", "/jobs/{id}", scope="read", summary="A background job's state (running, done or failed), "
       "the end of its output, and its result.", mcp="get_job")
def job(ctx: Ctx, params: dict, body: dict):
    with JOBS_LOCK:
        j = JOBS.get(params["id"])
        if j is None or j["login"] != ctx.login:
            raise ApiError(404, "not_found", "There is no such job (jobs are kept an hour after they end, "
                                             "and not across a restart of the dashboard).")
        return 200, _job_public(j)
