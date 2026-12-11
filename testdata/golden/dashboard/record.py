#!/usr/bin/env python3.12
"""Record golden fixtures for the dashboard: dashboard/server.py, dashboard/api_v1.py,
api_v1_copies.py, api_v1_sites.py, api_v1_agents.py and dashboard/mcp.py.

Run from anywhere:  python3.12 testdata/golden/dashboard/record.py
Writes beside this file:
  server_pure.json   server.py's functions and constants: canonical_path, is_api_path,
                     path_allowed, same_origin, content_length, has_terminal, panel_csp,
                     files_csp, files_request, the path regexes, SECURITY_HEADERS, PATH_RULES,
                     Identity.check, Access.decide, Hub (op sequences), build_state,
                     list_from_helper
  server_http.json   the dashboard's HTTP routes, run through server.Handler on a loopback
                     socket: each request, the response (status, headers, body) and every
                     account-helper request it made (route -> helper payload mapping)
  server_auth.json   GET /auth (Caddy's forward_auth): who gets in, with which headers
  api_v1.json        the API framework's functions: split_path, parse_body, match, route,
                     _check_fields, bearer, _header, call_helper, ApiError, Ctx.helper,
                     the route table, dispatch_as
  api_v1_routes.json every /api/v1 route through api_v1.dispatch, with a scripted helper
  api_v1_parts.json  the route modules' helpers: strip_ansi, _int, _agent, _entry, _blockers,
                     _rc_entry, _clone_follow
  mcp.json           mcp.handle (JSON-RPC over POST /mcp) and its helpers (_tool, _arg_names,
                     _render, _check_type, _spec, _schema)

Conventions (for the Go tests that read the fixtures):
- Every case: {name, fn, args, kwargs, [setup], result | error}.
- error: {type, message} (exception class name and str()); an ApiError also has status, code
  and body (ApiError.body()).
- Bytes: {"$bytes_b64": "..."}; a long run of one byte: {"$bytes_repeat": [char, count]}.
- People and tokens (api_v1, mcp, server's API cases): setup.people and setup.tokens; the
  token check (the helper's api_token_check) is lib/tinyguy/apitokens.check at setup.now.
  setup.helper: {op: answer} the scripted account helper; an answer that is a list is used
  one item per call (the last one repeats); {"$raise": "OSError", "message": "..."} raises.
  An op not named answers {"ok": true}. Naming api_token_check in setup.helper replaces the
  token check with that answer.
- result.calls: every helper payload, in order (api_token_check included);
  result.audits: the audit lines (api_v1.BACKEND.audit).
- Jobs: ids are "%016x" of a counter starting at 1 per case; api_v1's clock is fixed at
  setup.now and its sleep returns at once; the job is waited for before the next request.
- server_http: Date is dropped from the response headers; a body is JSON (parsed) for
  application/json, text for text/plain, else {"sha256", "length"} (a file of
  dashboard/static or docs/). helper_calls: [{payload, timeout}] given to provision.request.
  /api/state's "generated" and "host" are "<TIME>" and "<HOST>" (its Content-Length "<LEN>"). Hub's clock is fixed at
  1800000000 unless a case says otherwise.
- mcp: the server version is patched to "golden"; Mcp-Session-Id is "session-0001".
- api_v1_routes / dispatch bodies: a str is sent as its UTF-8 bytes.

Not recorded (needs the real system, the network or wall-clock time): /api/reboot (kernel
release, now), /api/version (the git checkout), /api/printers, /api/printers/discover,
/api/scanners, /api/scan (CUPS/SANE commands), /api/system with a running sampler and
sysmon.py, host_info's numbers, Identity's tailscale calls (whois, status, ip), run(),
make_server / UnixHTTPServer / main, the audit's `logger` command (replaced by a recorder),
installed-plugin lookups (panel_file, plugin_flags, _panels with plugins: stubbed per case),
Hub.poll / page_read waiting (timeout 0 only), a job followed past two hours, _job_prune.
"""
from __future__ import annotations

import base64
import contextlib
import copy
import dataclasses
import hashlib
import http.client
import io
import json
import logging
import os
import socket
import sys
import tempfile
import threading
import time
import types
from http.server import ThreadingHTTPServer
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "dashboard"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401

logging.disable(logging.CRITICAL)

from tinyguy import apitokens  # noqa: E402
from tinyguy import config as cfg  # noqa: E402
from tinyguy import lists  # noqa: E402
from tinyguy import users as usr  # noqa: E402
import api_v1  # noqa: E402
import server  # noqa: E402  (imports api_v1_copies, api_v1_sites, api_v1_agents, mcp)
import api_v1_agents  # noqa: E402
import api_v1_copies  # noqa: E402
import api_v1_sites  # noqa: E402
import mcp  # noqa: E402

NOW = 1_800_000_000
mcp._version = "golden"


# ------------------------------------------------------------------ encoding
def enc(x):
    if isinstance(x, (bytes, bytearray)):
        return {"$bytes_b64": base64.b64encode(bytes(x)).decode()}
    if isinstance(x, api_v1.Route):
        return route_desc(x)
    if dataclasses.is_dataclass(x) and not isinstance(x, type):
        return {f.name: enc(getattr(x, f.name)) for f in dataclasses.fields(x) if not f.name.startswith("_")}
    if isinstance(x, dict):
        return {str(k): enc(v) for k, v in x.items()}
    if isinstance(x, (list, tuple)):
        return [enc(v) for v in x]
    if isinstance(x, (set, frozenset)):
        return sorted(enc(v) for v in x)
    if isinstance(x, Path):
        return str(x)
    if hasattr(x, "pattern") and hasattr(x, "fullmatch"):
        return {"$regex": x.pattern}
    return x


def route_desc(r) -> dict:
    return {"method": r.method, "path": r.path, "scope": r.scope, "summary": r.summary, "mcp": r.mcp,
            "body": {k: list(v) for k, v in r.body.items()} if r.body is not None else None,
            "query": {k: list(v) for k, v in r.query.items()} if r.query is not None else None,
            "params": list(r.params), "regex": r.regex.pattern}


def err(e: BaseException) -> dict:
    out = {"type": type(e).__name__, "message": str(e)}
    if isinstance(e, api_v1.ApiError):
        out.update(status=e.status, code=e.code, body=enc(e.body()))
    return out


class Rec:
    def __init__(self, module: str):
        self.module = module
        self.cases: list[dict] = []
        self.names: set[str] = set()

    def add(self, name, fn, call, args=(), kwargs=None, setup=None, post=None):
        n, i = name, 2
        while n in self.names:
            n, i = f"{name} #{i}", i + 1
        self.names.add(n)
        case = {"name": n, "fn": fn, "args": enc(list(args)), "kwargs": enc(kwargs or {})}
        if setup:
            case["setup"] = enc(setup)
        try:
            r = call()
        except Exception as e:                      # noqa: BLE001
            case["error"] = err(e)
        else:
            case["result"] = enc(post(r) if post else r)
        self.cases.append(case)
        return case

    def raw(self, case: dict):
        n, i = case["name"], 2
        while case["name"] in self.names:
            case["name"], i = f"{n} #{i}", i + 1
        self.names.add(case["name"])
        self.cases.append(enc(case))

    def write(self, path: Path, notes: str = ""):
        doc = {"module": self.module, "notes": notes, "cases": self.cases}
        path.write_text(json.dumps(doc, indent=1, ensure_ascii=False) + "\n")


# ------------------------------------------------------------------ people, tokens, the scripted helper
def tok(label: str) -> str:
    body = (label.replace(" ", "-") + "_" + "0" * 43)[:43]
    t = "tg_" + body
    assert apitokens.TOKEN_RE.fullmatch(t), t
    return t


PEOPLE = [
    {"login": "alice@example.com", "unix": "alice", "role": "admin", "status": "active"},
    {"login": "pat@example.com", "unix": "pat", "role": "member", "status": "active"},
    {"login": "bob@example.com", "unix": "bob", "role": "admin", "status": "active"},
    {"login": "sam@example.com", "unix": "sam", "role": "member", "status": "active"},
    {"login": "gone@example.com", "unix": "gone", "role": "member", "status": "revoked"},
    {"login": "new@example.com", "unix": "newbie", "role": "member", "status": "invited"},
]
TOKENS = [
    # label, login, account, scopes, expires
    ("alice-all", "alice@example.com", "alice", ["read", "control", "agents", "admin"], NOW + 30 * 86400),
    ("alice-read", "alice@example.com", "alice", ["read"], NOW + 30 * 86400),
    ("pat-all", "pat@example.com", "pat", ["read", "control", "agents"], NOW + 30 * 86400),
    ("pat-read", "pat@example.com", "pat", ["read"], NOW + 30 * 86400),
    ("pat-agents", "pat@example.com", "pat", ["agents"], NOW + 30 * 86400),
    ("pat-old", "pat@example.com", "pat", ["read"], NOW - 1),
    ("sam-all", "sam@example.com", "sam", ["read", "control", "agents"], NOW + 30 * 86400),
    ("gone-all", "gone@example.com", "gone", ["read", "control", "agents"], NOW + 30 * 86400),
    ("bob-all", "bob@example.com", "bob", ["read", "control", "agents", "admin"], NOW + 30 * 86400),
]
T = {label: tok(label) for label, *_ in TOKENS}
UNKNOWN_TOKEN = tok("never-made")


def token_setup() -> list[dict]:
    return [{"token": T[label], "id": f"{i + 1:012x}", "login": login, "account": acct, "name": label,
             "scopes": scopes, "created": NOW - 1000, "expires": exp}
            for i, (label, login, acct, scopes, exp) in enumerate(TOKENS)]


def token_data() -> dict:
    d = apitokens.empty()
    for t in token_setup():
        d["tokens"].append({"id": t["id"], "hash": apitokens.hash_token(t["token"]), "login": t["login"],
                            "account": t["account"], "name": t["name"], "scopes": list(t["scopes"]),
                            "created": t["created"], "expires": t["expires"], "last_used": 0})
    return d


class Scripted:
    """The account helper for the API cases: api_token_check by apitokens.check at NOW, and
    {op: answer} for the rest."""

    def __init__(self, answers: dict | None = None):
        self.answers = copy.deepcopy(answers or {})
        self.data = token_data()
        self.calls: list[dict] = []
        self.audits: list[str] = []
        self.lock = threading.Lock()

    def helper(self, payload: dict):
        with self.lock:
            self.calls.append(copy.deepcopy(payload))
        op = payload.get("op")
        if op == "api_token_check" and op not in self.answers:
            try:
                out, rec = apitokens.check(self.data, payload.get("token"), PEOPLE,
                                           str(payload.get("act_as") or ""), now=NOW)
            except apitokens.Refusal as e:
                return {"ok": False, "code": e.code, "error": e.message}
            if out.get("acting_as"):
                a = out["acting_as"]
                apitokens.note_acted(self.data, a["account"], out["login"], str(payload.get("what", "")),
                                     rec["name"], now=NOW)
                self.audit(f"as={a['login']} op={payload.get('what', '')} by={out['login']} via token {rec['name']}")
            return {"ok": True, **out}
        with self.lock:
            a = self.answers.get(op, {"ok": True})
            if isinstance(a, list):
                a = a.pop(0) if len(a) > 1 else a[0]
        a = copy.deepcopy(a)
        if isinstance(a, dict) and "$raise" in a:
            raise {"OSError": OSError, "FileNotFoundError": FileNotFoundError,
                   "ValueError": ValueError}[a["$raise"]](a.get("message", ""))
        return a

    def audit(self, text: str) -> None:
        with self.lock:
            self.audits.append(text)


class Counter:
    def __init__(self, fmt="%016x"):
        self.n, self.fmt = 0, fmt
        self.lock = threading.Lock()

    def __call__(self, *_a, **_k):
        with self.lock:
            self.n += 1
            return self.fmt % self.n


@contextlib.contextmanager
def api_env(answers=None):
    """api_v1 with the scripted helper, a fixed clock, counted job ids, no jobs."""
    sb = Scripted(answers)
    saved = (api_v1.BACKEND.helper, api_v1.BACKEND.audit, api_v1.secrets, api_v1.time)
    api_v1.BACKEND.helper, api_v1.BACKEND.audit = sb.helper, sb.audit
    api_v1.secrets = types.SimpleNamespace(token_hex=Counter())
    api_v1.time = types.SimpleNamespace(time=lambda: float(NOW), sleep=lambda s: None)
    mcp_secrets = mcp.secrets
    mcp.secrets = types.SimpleNamespace(token_urlsafe=lambda n=None: "session-0001")
    with api_v1.JOBS_LOCK:
        api_v1.JOBS.clear()
    try:
        yield sb
    finally:
        wait_jobs()
        api_v1.BACKEND.helper, api_v1.BACKEND.audit, api_v1.secrets, api_v1.time = saved
        mcp.secrets = mcp_secrets
        with api_v1.JOBS_LOCK:
            api_v1.JOBS.clear()


def wait_jobs():
    for _ in range(500):
        with api_v1.JOBS_LOCK:
            if all(j["state"] != "running" for j in api_v1.JOBS.values()):
                return
        time.sleep(0.01)
    raise RuntimeError("a job didn't finish")


def jobs_now() -> dict:
    with api_v1.JOBS_LOCK:
        return {k: {**api_v1._job_public(j), "login": j["login"]} for k, j in sorted(api_v1.JOBS.items())}


def api_setup(answers=None, **extra) -> dict:
    s = {"now": NOW, "people": PEOPLE, "tokens": token_setup()}
    if answers:
        s["helper"] = answers
    s.update(extra)
    return s


def H(label=None, act_as=None, **more) -> dict:
    h = {}
    if label:
        h["Authorization"] = f"Bearer {T.get(label, label)}"
    if act_as is not None:
        h["Act-As"] = act_as
    h.update(more)
    return h


# ------------------------------------------------------------------ server_pure
def record_server_pure() -> Rec:
    R = Rec("dashboard/server.py")
    A = R.add

    consts = {
        "SECURITY_HEADERS": server.SECURITY_HEADERS, "PANEL_CSP": server.PANEL_CSP, "FILES_CSP": server.FILES_CSP,
        "PANEL_TYPES": server.PANEL_TYPES, "PANEL_MAX": server.PANEL_MAX, "PATH_RULES": server.PATH_RULES,
        "STATIC_ASSET": server.STATIC_ASSET, "AUTH_ROUTES": server.AUTH_ROUTES, "API_ROLE": server.API_ROLE,
        "REAL_IDENTITY_PATHS": server.REAL_IDENTITY_PATHS, "SESSION_RE": server.SESSION_RE,
        "PANEL_PATH_RE": server.PANEL_PATH_RE, "FILES_PATH_RE": server.FILES_PATH_RE,
        "VIEW_PATH_RE": server.VIEW_PATH_RE, "TAILNET_NETS": [str(n) for n in server.TAILNET_NETS],
        "IDENTITY_TTL": server.IDENTITY_TTL, "STATE_TTL": server.STATE_TTL,
        "GOOGLE_STYLES": server.GOOGLE_STYLES, "GOOGLE_FONTS": server.GOOGLE_FONTS,
        "Handler.HELPER_TIMEOUTS": server.Handler.HELPER_TIMEOUTS, "Handler.OWN_POSTS": server.Handler.OWN_POSTS,
        "Handler.REMOVE_READS": server.Handler.REMOVE_READS, "Handler.LIST_OPS": server.Handler.LIST_OPS,
        "Handler.LOCAL_POSTS": server.Handler.LOCAL_POSTS, "Handler.POSTS (paths)": sorted(server.Handler.POSTS),
        "Hub.IMPERSONATE_TTL": server.Hub.IMPERSONATE_TTL, "Hub.WATCH_TTL": server.Hub.WATCH_TTL,
        "Hub.QUIET": server.Hub.QUIET, "Hub.PAGE": server.Hub.PAGE,
        "UnixHTTPServer.MAX_REQUESTS": server.UnixHTTPServer.MAX_REQUESTS,
        "UnixHTTPServer.request_queue_size": server.UnixHTTPServer.request_queue_size,
        "DOC_HEAD": server.DOC_HEAD, "Handler.server_version": server.Handler.server_version,
    }
    for k, v in consts.items():
        A(f"const {k}", f"server.{k}", lambda v=v: v)

    paths = ["/", "", "/index.html", "/admin", "/admin/", "/ADMIN", "/Admin/Users", "/%61dmin", "/admin?x=1",
             "/administrator", "/admin.html", "/api/admin", "/api/admin/users", "/api/administer", "/api/state",
             "/term-admin", "/term-admin/", "/TERM-ADMIN/", "/%74erm-admin/", "//term-admin/", "/./term-admin",
             "/x/../term-admin/", "/term-watch/?u=pat", "/term/", "/term", "/terminal", "/api/impersonate/start",
             "/api/impersonate", "/printers", "/printers/", "/settings", "/settings?tab=machine", "/settings/x",
             "/plugins/view/hello", "/plugins", "/welcome", "/welcome?code=abc", "/welcome/", "/welcomes",
             "/docs", "/docs/repo-config", "/api/version", "/api/welcome/status", "/api/whoami", "/style.css",
             "/app.js", "/favicon.svg", "/icon-512.png", "/favicon.ico", "/manifest.webmanifest", "/STYLE.CSS",
             "/x.css?y", "/api/v1/me", "/mcp", "/a/b/../../admin", "/../admin", "/%2e%2e/admin", "/admin%2f",
             "/api/v1", "/api/v1/", "/api/v1/../state", "/mcp/", "/mcp/x", "/mcpx", "/API/V1/copies?x=1",
             "/a//b", "///", "/.", "/..", "/a/./b/", "/a/b/..", "/%2F%2Fadmin", "/term-admin#frag",
             "/settings#tab", "/a%00b", "/docs/../admin"]
    for p in paths:
        A(f"canonical_path {p!r}", "server.canonical_path", lambda p=p: server.canonical_path(p), [p])
    A("canonical_path None", "server.canonical_path", lambda: server.canonical_path(None), [None])
    for p in paths:
        A(f"is_api_path {p!r}", "server.is_api_path", lambda p=p: server.is_api_path(p), [p])
    for role in ("admin", "member", "invited", "api", "", "Admin"):
        for p in paths:
            A(f"path_allowed {role!r} {p!r}", "server.path_allowed", lambda r=role, p=p: server.path_allowed(r, p),
              [role, p])

    for origin, host in [(None, None), ("", "tinyguy.example.com"), ("https://tinyguy.example.com", "tinyguy.example.com"),
                         ("https://TINYGUY.example.com", "tinyguy.example.com"),
                         ("https://tinyguy.example.com:443", "tinyguy.example.com"),
                         ("https://tinyguy.example.com:443", "tinyguy.example.com:443"),
                         ("https://evil.example.net", "tinyguy.example.com"), ("https://tinyguy.example.com", None),
                         ("https://tinyguy.example.com", ""), ("null", "tinyguy.example.com"),
                         ("http://tinyguy.example.com", "tinyguy.example.com"),
                         ("https://user@tinyguy.example.com", "tinyguy.example.com"),
                         ("tinyguy.example.com", "tinyguy.example.com")]:
        A(f"same_origin {origin!r} {host!r}", "server.same_origin", lambda o=origin, h=host: server.same_origin(o, h),
          [origin, host])

    for v in [None, "", "0", "12", "-5", "abc", " 7 ", "1.5", "99999999999"]:
        h = {} if v is None else {"Content-Length": v}
        A(f"content_length {v!r}", "server.content_length", lambda h=h: server.content_length(h), [h])

    pw = {"pat": 1001, "sam": 1299, "big": 1300, "low": 1000, "sys": 999, "root": 0, "alice": 1002}

    def getpwnam(name):
        if name not in pw:
            raise KeyError(name)
        return types.SimpleNamespace(pw_uid=pw[name])
    for unix, admin in [("", "tinyguy"), ("tinyguy", "tinyguy"), ("pat", "tinyguy"), ("sam", "tinyguy"),
                        ("big", "tinyguy"), ("low", "tinyguy"), ("sys", "tinyguy"), ("root", "tinyguy"),
                        ("nobody-here", "tinyguy"), ("root", "root"), ("pat", "")]:
        A(f"has_terminal {unix!r} admin={admin!r}", "server.has_terminal",
          lambda u=unix, a=admin: server.has_terminal(u, a, getpwnam=getpwnam), [unix, admin],
          setup={"passwd_uids": pw, "note": "getpwnam: the uid from passwd_uids, KeyError for any other name"})

    for fs in (False, True):
        for gf in (False, True):
            A(f"panel_csp files_serve={fs} google_fonts={gf}", "server.panel_csp",
              lambda fs=fs, gf=gf: server.panel_csp(fs, gf), [fs, gf])
    for gf in (False, True):
        A(f"files_csp google_fonts={gf}", "server.files_csp", lambda gf=gf: server.files_csp(gf), [gf])

    fpaths = ["/plugins/hello/1.0.0/files/web/index.html", "/plugins/hello/1.0.0/files/web/a/b/c.css",
              "/plugins/hello/1.0.0/files/web/a%20b.txt", "/plugins/hello/1.0.0/files/web/%2e%2e/x",
              "/plugins/hello/1.0.0/files/web/../x", "/plugins/hello/1.0.0/files/web/.git/config",
              "/plugins/hello/1.0.0/files/web/a//b", "/plugins/hello/1.0.0/files/web/a%2Fb",
              "/plugins/hello/1.0.0/files/web/a%5Cb", "/plugins/hello/1.0.0/files/web/a%00b",
              "/plugins/hello/1.0.0/files/web/%ff", "/plugins/hello/1.0.0/files/web/caf%C3%A9.md",
              "/plugins/hello/1.0.0/files/web/", "/plugins/hello/1.0.0/files/.web/x",
              "/plugins/Hello/1.0.0/files/web/x", "/plugins/h/1.0.0/files/web/x", "/plugins/hello/1.0/files/web/x",
              "/plugins/hello/1.0.0/files/web/x?y=1", "/plugins/hello/1.0.0/files/web-copy_2.x/readme",
              "/plugins/hello/1.0.0/panel/index.html", "/plugins/hello/1.0.0/files/web/a/" + "/".join(["p"] * 32),
              "/plugins/hello/1.0.0/files/web/" + "/".join(["p"] * 31), "/plugins/hello/1.0.0/files/web/" + "x" * 256,
              "/plugins/hello/1.0.0/files/web/" + "x" * 255, "/plugins/hello/1.0.0/files/web/a%7Fb",
              "/plugins/hello/1.0.0/files/web/%ED%A0%80"]
    for p in fpaths:
        A(f"files_request {p[:90]!r}", "server.files_request", lambda p=p: server.files_request(p), [p])

    rpaths = ["/plugins/hello/1.0.0/panel/index.html", "/plugins/hello/1.0.0/panel/a/b.js", "/plugins/hello/1.0.0/panel/",
              "/plugins/hello/1.0.0/panel", "/plugins/hello-world/10.20.30/panel/x.css", "/plugins/1hello/1.0.0/panel/x",
              "/plugins/hello/1.0.0/panel/a b", "/plugins/view/hello", "/plugins/view/hello/", "/plugins/view/Hello",
              "/plugins/view/hello/x", "/plugins/view/h", "/plugins/hello/1.0.0/files/web/x",
              "/plugins/hello/1234567.0.0/panel/x", "/plugins/hello/1.0.0/panel/" + "a" * 201]
    for name, rx in (("PANEL_PATH_RE", server.PANEL_PATH_RE), ("VIEW_PATH_RE", server.VIEW_PATH_RE),
                     ("FILES_PATH_RE", server.FILES_PATH_RE)):
        for p in rpaths + fpaths[:6]:
            A(f"{name}.fullmatch {p[:80]!r}", f"server.{name}.fullmatch",
              lambda rx=rx, p=p: (lambda m: list(m.groups()) if m else None)(rx.fullmatch(p)), [p],
              setup={"note": "result: the groups of the full match, or null"})
    for s in ["web", "claude-web", "a", "A.b_c-d", "-x", ".x", "", "a" * 81, "a" * 82, "~page", "a b", "a/b", "é"]:
        A(f"SESSION_RE {s[:30]!r}", "server.SESSION_RE.fullmatch", lambda s=s: bool(server.SESSION_RE.fullmatch(s)), [s])

    # Identity.check / Access.decide
    table = {"100.64.0.1": {"login": "alice@example.com", "device": "mac", "name": "Alice Example"},
             "100.64.0.2": {"login": "pat@example.com", "device": "phone"},
             "100.64.0.3": {"login": "stranger@example.com", "device": "ci"},
             "100.64.0.7": {"login": "", "device": "x"},
             "fd7a:115c:a1e0::2": {"login": "Pat@Example.com", "device": "v6"}}
    ident = FakeIdentity(table, owner="alice@example.com", own={"100.64.0.9"})
    for ip in ["100.64.0.1", "100.64.0.2", "100.64.0.3", "100.64.0.7", "100.64.0.8", "fd7a:115c:a1e0::2",
               "fd7a:115c:a1e0::99", "192.0.2.1", "127.0.0.1", "garbage", "", "100.128.0.1", "100.63.255.255",
               "fd7a:115c:a1e1::1"]:
        A(f"Identity.check {ip!r}", "server.Identity.check", lambda ip=ip: ident.check(ip), [ip],
          setup={"whois": table, "note": "whois: the table entry, None for any other address"})
    reg_users = [usr.User(p["login"], p["unix"], p["role"], p["status"], created=0) for p in PEOPLE]
    access = server.Access(ident, load_config=lambda: cfg.parse(AUTH_CFG),
                           load_registry=lambda: usr.Registry(list(reg_users)), current_user="tg")
    for ip, path in [("100.64.0.1", "/"), ("100.64.0.1", "/admin"), ("100.64.0.2", "/"), ("100.64.0.2", "/admin"),
                     ("100.64.0.2", "/api/admin/users"), ("100.64.0.2", "/settings"), ("100.64.0.3", "/"),
                     ("100.64.0.9", "/"), ("192.0.2.1", "/"), ("100.64.0.8", "/"), ("garbage", "/"),
                     ("fd7a:115c:a1e0::2", "/term/")]:
        A(f"Access.decide {ip} {path}", "server.Access.decide", lambda ip=ip, p=path: access.decide(ip, p), [ip, path],
          setup={"whois": table, "own_addresses": ["100.64.0.9"], "owner": "alice@example.com", "config": AUTH_CFG,
                 "users": PEOPLE})
    empty = server.Access(ident, load_config=lambda: cfg.parse(AUTH_CFG), load_registry=lambda: usr.Registry([]),
                          current_user="tg")
    for ip in ("100.64.0.1", "100.64.0.2"):
        A(f"Access.decide no admin yet {ip}", "server.Access.decide", lambda ip=ip: empty.decide(ip, "/"), [ip, "/"],
          setup={"whois": table, "own_addresses": ["100.64.0.9"], "owner": "alice@example.com", "config": AUTH_CFG,
                 "users": []})
    broken = server.Access(ident, load_config=lambda: (_ for _ in ()).throw(cfg.ConfigError("no config")),
                           load_registry=lambda: usr.Registry([]), current_user="tg")
    A("Access.admin_account without a config: the current user", "server.Access.admin_account",
      broken.admin_account, setup={"config": "raises ConfigError", "current_user": "tg"})
    A("Access.admin_account", "server.Access.admin_account", access.admin_account, setup={"config": AUTH_CFG})

    # Hub
    for name, ops in HUB_SEQUENCES:
        A(f"Hub {name}", "server.Hub", lambda ops=ops: run_hub(ops), [ops],
          setup={"clock": NOW, "note": "args[0]: [op, args...]; 'advance' moves the clock; result: each op's answer; "
                                       "watch ids are '%016x' of a counter starting at 1"})

    # build_state / list_from_helper
    for name, d in LIST_DICTS:
        A(f"build_state {name}", "server.build_state",
          lambda d=d: strip_state(server.build_state(cfg.load(), lists.PersonalList.from_dict(d))), [d],
          setup={"config": "config/TEMPLATE.toml.example (hermetic)", "cleanup": "off (hermetic)",
                 "note": "args[0] is lists.PersonalList.from_dict's input; generated/host replaced"})
    for name, ans in [("ok", {"ok": True, "account": "pat", "copies": [{"name": "web", "repo": "o/web"}], "groups": []}),
                      ("refused", {"ok": False, "error": "no such person"}), ("refused without text", {"ok": False}),
                      ("no helper", {"$raise": "FileNotFoundError", "message": "x"}),
                      ("helper error", {"$raise": "OSError", "message": "timed out"}),
                      ("bad answer", {"$raise": "ValueError", "message": "not JSON"})]:
        def call(ans=ans):
            calls = []

            def req(p, timeout=0):
                calls.append({"payload": p, "timeout": timeout})
                if "$raise" in ans:
                    raise {"OSError": OSError, "FileNotFoundError": FileNotFoundError, "ValueError": ValueError}[ans["$raise"]](ans["message"])
                return ans
            with mock.patch.object(server.provision, "request", req):
                try:
                    out = {"list": enc(server.list_from_helper("pat@example.com").as_dict())}
                except server.ListError as e:
                    out = {"error": err(e)}
            out["helper_calls"] = calls
            return out
        A(f"list_from_helper {name}", "server.list_from_helper", call, ["pat@example.com"],
          setup={"helper": {"my_list": ans}, "note": "result.list: PersonalList.as_dict(); or result.error"})
    return R


AUTH_CFG = {"domain": "example.com", "dashboard_host": "tinyguy.example.com", "users": True, "admin_account": "tinyguy"}


class FakeIdentity(server.Identity):
    def __init__(self, table, owner="owner@example.com", own=()):
        super().__init__(whois=lambda ip: table.get(ip), owner=lambda: owner)
        self._own_set = set(own)

    def own_addresses(self):
        return self._own_set


def strip_state(s: dict) -> dict:
    s = dict(s)
    if "generated" in s:
        s["generated"] = "<TIME>"
    if "host" in s:
        s["host"] = "<HOST>"
    return s


LIST_DICTS = [
    ("empty", {"account": "pat", "copies": [], "groups": []}),
    ("one copy", {"account": "pat", "copies": [{"name": "web", "repo": "o/web", "label": "Web", "branch": "main",
                                                "origin": "catalog", "added": 1700000000}], "groups": []}),
    ("copies and a group", {"account": "pat", "copies": [
        {"name": "web", "repo": "o/web", "label": "Web"}, {"name": "api", "repo": "o/api"},
        {"name": "docs", "repo": "o/docs", "branch": "dev"}],
        "groups": [{"name": "stack", "label": "Stack", "copies": ["web", "api", "nope"], "catalog": "c1"}]}),
    ("removed copy, cleanup off", {"account": "pat", "copies": [{"name": "old", "repo": "o/old", "removed_at": 1700000000}],
                                   "groups": []}),
    ("bad names left out", {"account": "pat", "copies": [{"name": "Bad Name", "repo": "o/x"}, {"name": "ok", "repo": "o/ok"},
                                                          "not a dict"], "groups": [{"name": "../g", "copies": ["ok"]}]}),
]


def run_hub(ops):
    clock = [float(NOW)]
    hub = server.Hub(clock=lambda: clock[0])
    out = []
    with mock.patch("secrets.token_hex", Counter()):
        for op, *a in ops:
            if op == "advance":
                clock[0] += a[0]
                out.append(None)
            elif op == "poll":
                out.append(list(hub.poll(a[0], a[1], timeout=0)))
            elif op == "page_read":
                out.append(hub.page_read(a[0], a[1], a[2], timeout=0))
            elif op == "draw":
                x = hub.watch(a[0], a[1])
                out.append(hub.draw(x, a[2]) if x else "no watch")
            elif op == "seq":
                out.append(hub.seq)
            else:
                r = getattr(hub, op)(*a)
                out.append(r)
    return out


PAT = {"login": "pat@example.com", "unix": "pat", "role": "member"}
HUB_SEQUENCES = [
    ("impersonate, expire", [["impersonating", "alice@example.com"], ["impersonate", "Alice@Example.com", PAT],
                             ["impersonating", "alice@example.com"], ["presence", "pat"], ["advance", 3600],
                             ["impersonating", "alice@example.com"], ["advance", 1],
                             ["impersonating", "alice@example.com"], ["presence", "pat"], ["seq"],
                             ["poll", "pat", 1], ["poll", "pat", 3], ["poll", "sam", 0]]),
    ("impersonate, stop", [["impersonate", "alice@example.com", PAT], ["stop_impersonating", "ALICE@example.com"],
                           ["stop_impersonating", "alice@example.com"], ["poll", "pat", 0]]),
    ("watch: start, beat, modes, stop", [
        ["start_watch", "alice@example.com", "pat", "web"], ["watch", "0000000000000001", "alice@example.com"],
        ["watch", "0000000000000001", "bob@example.com"], ["beat", "0000000000000001", "alice@example.com", "draw"],
        ["beat", "0000000000000001", "alice@example.com", "draw"], ["beat", "0000000000000001", "alice@example.com", "bogus"],
        ["beat", "0000000000000001", "bob@example.com", "help"], ["beat", "nope", "alice@example.com"],
        ["presence", "pat"], ["draw", "0000000000000001", "alice@example.com", {"kind": "dot", "pts": [[1, 2]]}],
        ["poll", "pat", 1], ["stop_watch", "0000000000000001", "bob@example.com"],
        ["stop_watch", "0000000000000001", "alice@example.com"], ["stop_watch", "0000000000000001", "alice@example.com"],
        ["presence", "pat"]]),
    ("watch expires without a beat", [
        ["start_watch", "alice@example.com", "pat", "web"], ["advance", 45], ["presence", "pat"], ["advance", 1],
        ["presence", "pat"], ["watch", "0000000000000001", "alice@example.com"], ["seq"]]),
    ("screen mirror", [
        ["page_watched", "pat"], ["page_report", "pat", {"path": "/", "html": "<p>x</p>"}], ["page_read", "pat", 0, 0],
        ["start_watch", "alice@example.com", "pat", "~page"], ["page_watched", "pat"],
        ["page_report", "pat", {"path": "/settings", "title": "Settings", "vw": 800, "vh": 600, "scroll": 10,
                                "pointer": [1, 2], "html": "<main>hi</main>", "extra": "ignored"}],
        ["page_read", "pat", 0, 0], ["page_report", "pat", {"scroll": 20}], ["page_read", "pat", 1, 1],
        ["page_read", "pat", 2, 1], ["page_read", "sam", 5, 0]]),
    ("quiet and touch", [["quiet", "pat", "web"], ["touch", "pat", "web"], ["quiet", "pat", "web"], ["advance", 1.9],
                         ["quiet", "pat", "web"], ["advance", 0.1], ["quiet", "pat", "web"], ["quiet", "pat", "other"]]),
    ("saw and recent", [["saw", "Pat@Example.com"], ["saw", ""], ["advance", 10], ["saw", "alice@example.com"],
                        ["advance", 5], ["recent"], ["advance", 290], ["recent"], ["recent", 400.0], ["advance", 1],
                        ["recent"]]),
]


# ------------------------------------------------------------------ server_http: the HTTP routes
class Recorder:
    """provision.request / request_stream and Handler._audit for the server cases."""

    def __init__(self, answers):
        self.answers = copy.deepcopy(answers or {})
        self.calls: list[dict] = []
        self.audits: list[str] = []

    def _answer(self, op):
        a = self.answers.get(op, {"ok": True})
        if isinstance(a, list):
            a = a.pop(0) if len(a) > 1 else a[0]
        a = copy.deepcopy(a)
        if isinstance(a, dict) and "$raise" in a:
            raise {"OSError": OSError, "FileNotFoundError": FileNotFoundError,
                   "ValueError": ValueError}[a["$raise"]](a.get("message", ""))
        return a

    def request(self, payload, timeout=900):
        self.calls.append({"payload": copy.deepcopy(payload), "timeout": timeout})
        return self._answer(payload.get("op"))

    def request_stream(self, payload, body, n):
        data = b""
        while len(data) < n:
            chunk = body.read(min(1 << 20, n - len(data)))
            if not chunk:
                break
            data += chunk
        self.calls.append({"payload": copy.deepcopy(payload), "stream": enc(data), "n": n})
        return self._answer(payload.get("op"))


class ServerRig:
    def __init__(self):
        table = {"100.64.0.1": {"login": "alice@example.com", "device": "mac", "name": "Alice Example"},
                 "100.64.0.2": {"login": "pat@example.com", "device": "phone"},
                 "100.64.0.3": {"login": "stranger@example.com", "device": "ci"},
                 "100.64.0.4": {"login": "bob@example.com", "device": "laptop"},
                 "100.64.0.5": {"login": "gone@example.com", "device": "old"},
                 "100.64.0.6": {"login": "new@example.com", "device": "new"},
                 "100.64.0.10": {"login": "sam@example.com", "device": "sam-mac"},
                 "fd7a:115c:a1e0::2": {"login": "pat@example.com", "device": "v6"}}
        self.table = table
        handler = type("H", (server.Handler,), {})
        handler.identity = FakeIdentity(table, owner="alice@example.com", own={"100.64.0.9"})
        reg_users = [usr.User(p["login"], p["unix"], p["role"], p["status"], name=p["login"].split("@")[0].title(),
                              created=0) for p in PEOPLE]
        handler.access = server.Access(handler.identity, load_config=lambda: cfg.parse(AUTH_CFG),
                                       load_registry=lambda: usr.Registry(list(reg_users)), current_user="tg")
        handler.state = server.State()
        handler.sampler = None
        self.handler = handler
        self.srv = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        self.srv.daemon_threads = True
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.port = self.srv.server_address[1]

    def close(self):
        self.srv.shutdown()

    def send(self, req: dict) -> dict:
        method, path = req["method"], req["path"]
        headers = dict(req.get("headers") or {})
        body = req.get("body")
        raw_body = b""
        if isinstance(body, str):
            raw_body = body.encode()
        elif isinstance(body, dict) and "$bytes_b64" in body:
            raw_body = base64.b64decode(body["$bytes_b64"])
        elif isinstance(body, dict) and "$bytes_repeat" in body:
            ch, n = body["$bytes_repeat"]
            raw_body = ch.encode() * n
        if raw_body and not any(k.lower() == "content-length" for k in headers) and not req.get("no_length"):
            headers["Content-Length"] = str(len(raw_body))
        lines = [f"{method} {path} HTTP/1.1", "Host: " + headers.pop("Host", "tinyguy.example.com"), "Connection: close"]
        lines += [f"{k}: {v}" for k, v in headers.items()]
        data = ("\r\n".join(lines) + "\r\n\r\n").encode() + raw_body
        s = socket.create_connection(("127.0.0.1", self.port), timeout=20)
        try:
            s.sendall(data)
            chunks = []
            while True:
                try:
                    c = s.recv(65536)
                except ConnectionResetError:
                    break
                if not c:
                    break
                chunks.append(c)
        finally:
            s.close()
        resp = b"".join(chunks)

        class FS:
            def makefile(self, *a, **k):
                return io.BytesIO(resp)
        r = http.client.HTTPResponse(FS(), method=method)
        r.begin()
        out_body = r.read()
        hdrs = {k: v for k, v in r.getheaders() if k.lower() != "date"}
        if path.split("?")[0] == "/api/state" and "Content-Length" in hdrs:
            hdrs["Content-Length"] = "<LEN>"          # the host's numbers are in the body
        ctype = r.getheader("Content-Type", "")
        if method == "HEAD" or not out_body:
            b = None if not out_body else out_body.decode()
        elif ctype.startswith("application/json"):
            b = json.loads(out_body)
            if path.split("?")[0] == "/api/state" and isinstance(b, dict):
                b = strip_state(b)
        elif ctype.startswith("text/") and len(out_body) < 4000:
            b = out_body.decode()
        else:
            b = {"sha256": hashlib.sha256(out_body).hexdigest(), "length": len(out_body)}
        return {"status": r.status, "headers": hdrs, "body": b}


RIG: ServerRig | None = None

MEMBER = {"X-Tailnet-User": "pat@example.com", "X-Tinyguy-User": "pat", "X-Tinyguy-Role": "member"}
ADMIN = {"X-Tailnet-User": "alice@example.com", "X-Tinyguy-User": "alice", "X-Tinyguy-Role": "admin"}
VIEWAS = {**MEMBER, "X-Tinyguy-Actor": "alice@example.com"}
JSON = {"Content-Type": "application/json"}


def http_case(R: Rec, name: str, reqs: list[dict], helper=None, setup_extra=None, hub_setup=None, patches=None,
              api_answers=None):
    """Send reqs in order to a fresh Hub; record the responses and every helper request."""
    rec = Recorder(helper)
    clock = [float(NOW)]
    hub = server.Hub(clock=lambda: clock[0])
    for op, *a in hub_setup or []:
        getattr(hub, op)(*a)
    RIG.handler.hub = hub
    RIG.handler.state = server.State()
    server.Handler._site_names = (0.0, "", "")
    setup = dict(setup_extra or {})
    if helper:
        setup["helper"] = helper
    if hub_setup:
        setup["hub"] = hub_setup
    stack = contextlib.ExitStack()
    with stack:
        stack.enter_context(mock.patch.object(server.provision, "request", rec.request))
        stack.enter_context(mock.patch.object(server.provision, "request_stream", rec.request_stream))
        stack.enter_context(mock.patch.object(server.Handler, "_audit", lambda self, t: rec.audits.append(t)))
        stack.enter_context(mock.patch("secrets.token_hex", Counter()))
        for target, value in (patches or {}).items():
            stack.enter_context(mock.patch(target, value))
        api = stack.enter_context(api_env(api_answers))
        responses = [RIG.send(r) for r in reqs]
        wait_jobs()
    result = {"responses": responses, "helper_calls": rec.calls, "audits": rec.audits}
    if api.calls or api_answers:
        result["api_helper_calls"] = api.calls
        result["api_audits"] = api.audits
        setup.update(now=NOW, people=PEOPLE, tokens=token_setup())
        if api_answers:
            setup["api_helper"] = api_answers
    R.raw({"name": name, "fn": "server.Handler.http", "args": reqs, "kwargs": {}, "setup": setup or None,
           "result": result} if setup else {"name": name, "fn": "server.Handler.http", "args": reqs, "kwargs": {},
                                            "result": result})


def G(path, headers=None, method="GET"):
    return {"method": method, "path": path, "headers": dict(headers or {})}


def P(path, body, headers=None, **kw):
    h = dict(headers or {})
    if "Content-Type" not in h and not kw.pop("no_ctype", False):
        h.update(JSON)
    if isinstance(body, dict) and not any(k.startswith("$") for k in body):
        body = json.dumps(body)
    elif not isinstance(body, (str, dict)) and body is not None:
        body = json.dumps(body)
    r = {"method": "POST", "path": path, "headers": h, "body": body}
    r.update(kw)
    return r


FULL_BODY = {"code": "abc123", "name": "web", "email": "pat@example.com", "token": "ghp_example", "shared": True,
             "id": "id1", "label": "Label", "projects": ["web", "api"], "add": "docs", "remove": "api",
             "repo": "o/web", "branch": "dev", "repos": ["o/web"], "group": "g1", "people": ["pat@example.com"],
             "value": "v", "login": "sam@example.com", "admin": True, "role": "admin", "from": "catalog", "on": "on",
             "grace_days": 7, "scopes": ["read"], "days": 30, "key": "ssh-ed25519 AAAA pat@example.com",
             "enabled": True, "account": "pat", "action": "run", "check": "lint", "to": "v1.2.3",
             "channel": "stable", "auto": True, "day": "sun", "time": "03:00", "undo": True, "provider": "cloudflare",
             "values": {"CF_API_TOKEN": "x"}, "codex": True, "grok": False, "agy": True, "auto_update": True,
             "agent": "claude", "version": "1.0.0", "plugin": "hello", "request": {"a": 1}, "source": "github:o/p",
             "commit": "abc", "sources": ["github:o/p"], "uri": "ipp://printer.example.com/ipp", "default": True,
             "info": "Front desk", "location": "Lobby", "job": "12", "level": "copy"}


def record_server_http() -> Rec:
    R = Rec("dashboard/server.py (HTTP)")

    # ---- GET routes that ask the account helper
    gets = [
        ("/api/welcome/status", MEMBER), ("/api/admin/seed", ADMIN), ("/api/admin/seed", MEMBER),
        ("/api/admin/users", ADMIN), ("/api/admin/users", MEMBER), ("/api/admin/dns", ADMIN),
        ("/api/admin/system", ADMIN), ("/api/admin/mail", ADMIN), ("/api/admin/agents", ADMIN),
        ("/api/admin/plugins", ADMIN), ("/api/agents/status", MEMBER), ("/api/agents/signin-link?agent=codex", MEMBER),
        ("/api/agents/signin-link", MEMBER), ("/api/agents/session?name=web", MEMBER), ("/api/projects/repos", MEMBER),
        ("/api/catalog", MEMBER), ("/api/admin/catalog", ADMIN), ("/api/admin/catalog/give?repo=o/web&group=g1", ADMIN),
        ("/api/admin/catalog/give", ADMIN), ("/api/projects/copies", MEMBER),
        ("/api/admin/watch/sessions?unix=pat", ADMIN), ("/api/github/list", MEMBER), ("/api/github/list", ADMIN),
        ("/api/doppler/list", MEMBER), ("/api/secrets/list", MEMBER), ("/api/projects/options?name=web", MEMBER),
        ("/api/projects/checks?name=web", MEMBER), ("/api/projects/errors?name=web", MEMBER),
        ("/api/projects/remove-check?name=web", MEMBER),
        ("/api/projects/remove-files?name=web&kind=working&ref=main&path=a.txt", MEMBER),
        ("/api/projects/remove-diff?name=web&kind=stash&ref=stash@{0}&path=a%20b.txt", MEMBER),
        ("/api/projects/remove-check?name=web", VIEWAS), ("/api/projects/remove-diff?name=web", VIEWAS),
        ("/api/admin/cleanup", ADMIN), ("/api/tokens", MEMBER), ("/api/tokens", VIEWAS), ("/api/ssh/keys", MEMBER),
        ("/api/ssh/keys", VIEWAS), ("/api/admin/ssh", ADMIN), ("/api/projects/recipe?repo=o/web", MEMBER),
        ("/api/projects/branches?repo=o/web", MEMBER), ("/api/projects/branches?repo=a&repo=b", MEMBER),
        ("/api/welcome/status", VIEWAS), ("/api/projects/options?name=web", VIEWAS),
        ("/api/admin/reboot", ADMIN), ("/api/admin/reboot", MEMBER),
    ]
    for path, h in gets:
        who = "admin" if h is ADMIN else "view-as" if h is VIEWAS else "member"
        http_case(R, f"GET {path} as {who}", [G(path, h)])
    # the helper's answers and failures
    for name, ans in [("refused", {"ok": False, "error": "no such copy"}), ("answer without ok", {"copies": {}}),
                      ("not running", {"$raise": "FileNotFoundError", "message": "/run/x.sock"}),
                      ("no answer", {"$raise": "OSError", "message": "timed out"}),
                      ("bad answer", {"$raise": "ValueError", "message": "Expecting value"})]:
        http_case(R, f"GET /api/projects/copies: helper {name}", [G("/api/projects/copies", MEMBER)],
                  helper={"copies": ans})
    http_case(R, "GET /api/admin/reboot: helper refuses", [G("/api/admin/reboot", ADMIN)],
              helper={"reboot_get": {"ok": False, "error": "nope"}})
    http_case(R, "GET /api/admin/reboot: helper fails", [G("/api/admin/reboot", ADMIN)],
              helper={"reboot_get": {"$raise": "OSError", "message": "boom"}})
    http_case(R, "GET /api/admin/reboot: who has the dashboard open", [G("/api/state", MEMBER), G("/api/admin/reboot", ADMIN)],
              helper={"reboot_get": {"ok": True, "auto": False}, "my_list": {"ok": True, "account": "pat", "copies": [],
                                                                                 "groups": []}})

    # ---- GETs answered by the dashboard itself
    http_case(R, "GET /api/system without a sampler", [G("/api/system", MEMBER)])
    for h, who in ((MEMBER, "member"), (ADMIN, "admin")):
        for p in ("/api/admin/dns/job", "/api/admin/agents/job", "/api/admin/plugins/job"):
            http_case(R, f"GET {p} as {who}", [G(p, h)])
    http_case(R, "GET /api/agents", [G("/api/agents", MEMBER)])
    http_case(R, "GET /api/plugins/panels (none installed)", [G("/api/plugins/panels", MEMBER)])
    http_case(R, "GET /api/upgrade/progress", [G("/api/upgrade/progress", MEMBER)])
    for q, h, who in [("", MEMBER, "member"), ("", ADMIN, "admin"), ("?start=x", ADMIN, "admin"),
                      ("?start=-3&count=500", ADMIN, "admin"), ("?count=abc", ADMIN, "admin")]:
        http_case(R, f"GET /api/upgrade/notes{q} as {who}", [G("/api/upgrade/notes" + q, h)])
    http_case(R, "GET /api/upgrade as member", [G("/api/upgrade", MEMBER)])
    http_case(R, "GET /api/upgrade as admin (no state files)", [G("/api/upgrade", ADMIN)])
    http_case(R, "GET /api/whoami as member", [G("/api/whoami", {**MEMBER, "X-Tailnet-Device": "phone"})])
    http_case(R, "GET /api/whoami as admin from its own device (Tailscale's name)",
              [G("/api/whoami", {**ADMIN, "X-Forwarded-For": "100.64.0.1"})])
    http_case(R, "GET /api/whoami viewing as", [G("/api/whoami", VIEWAS)])
    http_case(R, "GET /api/whoami nobody", [G("/api/whoami", {})])
    http_case(R, "GET /api/state", [G("/api/state", MEMBER)],
              helper={"my_list": {"ok": True, "account": "pat", "copies": [{"name": "web", "repo": "o/web", "label": "Web"}],
                                  "groups": []}})
    http_case(R, "GET /api/state: helper refuses", [G("/api/state", MEMBER)],
              helper={"my_list": {"ok": False, "error": "you have no account"}})
    http_case(R, "GET /api/state: cached for a moment, forgotten after a list change",
              [G("/api/state", MEMBER), G("/api/state", MEMBER), P("/api/projects/add", {"repo": "o/x"}, MEMBER),
               G("/api/state", MEMBER)],
              helper={"my_list": {"ok": True, "account": "pat", "copies": [], "groups": []}})
    for p, h in [("/api/watch/poll", MEMBER), ("/api/watch/poll?since=0", MEMBER), ("/api/watch/poll?since=abc", MEMBER),
                 ("/api/watch/poll?since=-1", MEMBER)]:
        http_case(R, f"GET {p}", [G(p, h)])
    http_case(R, "GET /api/watch/poll?since=1 with an event", [G("/api/watch/poll?since=1", MEMBER)],
              hub_setup=[["impersonate", "alice@example.com", PAT]])
    http_case(R, "GET /api/watch/poll?since=0 while impersonated", [G("/api/watch/poll?since=0", MEMBER)],
              hub_setup=[["impersonate", "alice@example.com", PAT]])
    http_case(R, "GET /api/admin/watch/page: no such watch", [G("/api/admin/watch/page?id=nope", ADMIN)])
    http_case(R, "GET /api/admin/watch/page: a terminal watch isn't a page watch",
              [P("/api/admin/watch/start", {"unix": "pat", "session": "web"}, ADMIN),
               G("/api/admin/watch/page?id=0000000000000001", ADMIN)])
    http_case(R, "GET /api/admin/watch/page: waiting, then a snapshot",
              [P("/api/admin/watch/start", {"unix": "pat", "session": "~page"}, ADMIN),
               P("/api/watch/page", {"path": "/", "title": "Home", "html": "<p>hi</p>", "junk": 1}, MEMBER),
               G("/api/admin/watch/page?id=0000000000000001&since=0&html=0", ADMIN),
               G("/api/admin/watch/page?id=0000000000000001&since=x", ADMIN),
               G("/api/admin/watch/page?id=0000000000000001", {**ADMIN, "X-Tailnet-User": "bob@example.com"})])

    # ---- pages and static files
    for p, h in [("/", MEMBER), ("/index.html", MEMBER), ("/style.css", MEMBER), ("/app.js", MEMBER),
                 ("/favicon.svg", MEMBER), ("/manifest.webmanifest", MEMBER), ("/icon-512.png", MEMBER),
                 ("/nope.js", MEMBER), ("/../server.py", MEMBER), ("/%2e%2e/server.py", MEMBER),
                 ("/welcome", MEMBER), ("/welcome/", MEMBER), ("/docs", MEMBER), ("/docs/", MEMBER),
                 ("/docs/repo-config", MEMBER), ("/docs/api", MEMBER), ("/docs/nope", MEMBER), ("/docs/Bad", MEMBER),
                 ("/admin", ADMIN), ("/admin/users", ADMIN), ("/admin/system", ADMIN), ("/admin/system/", ADMIN),
                 ("/settings", MEMBER), ("/settings", ADMIN), ("/settings.html", MEMBER), ("/settings/", ADMIN),
                 ("/printers", MEMBER), ("/plugins/view/hello", MEMBER), ("/plugins/view/hello/", MEMBER),
                 ("/plugins/hello/1.0.0/panel/index.html", MEMBER), ("/plugins/hello/1.0.0/files/web/index.html", MEMBER),
                 ("/plugins/x", MEMBER)]:
        http_case(R, f"GET {p} as {'admin' if h is ADMIN else 'member'}", [G(p, h)])
    http_case(R, "HEAD / (headers, no body)", [G("/", MEMBER, method="HEAD")])

    # plugin files with the plugin checks stubbed (no plugin installed in the fixtures)
    with tempfile.TemporaryDirectory() as td:
        f = Path(td) / "index.html"
        f.write_text("<!doctype html><p>panel</p>")
        for flags in ((False, False), (True, False), (False, True), (True, True)):
            http_case(R, f"GET a panel file, flags {flags}", [G("/plugins/hello/1.0.0/panel/index.html", MEMBER)],
                      setup_extra={"patch": {"server.panel_file": ["<the file>", "text/html; charset=utf-8"],
                                             "server.plugin_flags": list(flags)},
                                   "file": "<!doctype html><p>panel</p>"},
                      patches={"server.panel_file": lambda *a, **k: (f, "text/html; charset=utf-8"),
                               "server.plugin_flags": lambda *a, fl=flags, **k: fl})
    data = base64.b64encode(b"<h1>hello</h1>").decode()
    for name, flags, ans, h in [
            ("served", (True, False), {"ok": True, "type": "text/html", "data": data}, MEMBER),
            ("served with google fonts", (True, True), {"ok": True, "type": "text/markdown; charset=x", "data": data}, MEMBER),
            ("viewing as: audited", (True, False), {"ok": True, "type": "text/html", "data": data}, VIEWAS),
            ("files not served", (False, False), {"ok": True, "type": "text/html", "data": data}, MEMBER),
            ("helper refuses", (True, False), {"ok": False, "error": "no"}, MEMBER),
            ("type not allowed", (True, False), {"ok": True, "type": "application/x-sh", "data": data}, MEMBER),
            ("bad base64", (True, False), {"ok": True, "type": "text/html", "data": "@@@"}, MEMBER),
            ("helper fails", (True, False), {"$raise": "OSError", "message": "x"}, MEMBER)]:
        http_case(R, f"GET a copy's file: {name}", [G("/plugins/hello/1.0.0/files/web/docs/a%20b.html?x=1", h)],
                  helper={"plugin_file": ans}, setup_extra={"patch": {"server.plugin_flags": list(flags)}},
                  patches={"server.plugin_flags": lambda *a, fl=flags, **k: fl})
    http_case(R, "GET a copy's file: a path the route refuses", [G("/plugins/hello/1.0.0/files/web/.env", MEMBER)],
              setup_extra={"patch": {"server.plugin_flags": [True, False]}},
              patches={"server.plugin_flags": lambda *a, **k: (True, False)})

    # ---- the API's pass opens nothing else
    for m, p in [("GET", "/api/state"), ("GET", "/"), ("POST", "/api/projects/add"), ("DELETE", "/api/x")]:
        r = G(p, {"X-Tinyguy-Role": "api"}, method=m)
        if m == "POST":
            r = P(p, {"repo": "o/x"}, {"X-Tinyguy-Role": "api"})
        http_case(R, f"{m} {p} with X-Tinyguy-Role: api", [r])
    for m in ("DELETE", "PUT", "PATCH"):
        http_case(R, f"{m} a non-API path", [G("/api/projects/add", MEMBER, method=m)])

    # ---- POST routes: each one's helper request
    for path in sorted(server.Handler.POSTS):
        h = ADMIN if path.startswith("/api/admin/") else MEMBER
        http_case(R, f"POST {path} (every field)", [P(path, FULL_BODY, h)])
        http_case(R, f"POST {path} (empty object)", [P(path, "{}", h)])
    http_case(R, "POST /api/projects/add with odd values", [P("/api/projects/add", {"repo": 5, "name": None, "from": ["x"]}, MEMBER)])
    http_case(R, "POST /api/admin/invite as a member (the helper decides)", [P("/api/admin/invite", {"login": "x@example.com"}, MEMBER)])
    http_case(R, "POST /api/projects/serve viewing as someone: audited", [P("/api/projects/serve", {"name": "web", "on": "on"}, VIEWAS)])
    for path in server.Handler.OWN_POSTS:
        http_case(R, f"POST {path} viewing as someone", [P(path, {"name": "x"}, VIEWAS)])
    http_case(R, "POST /api/projects/reset: the long timeout", [P("/api/projects/reset", {"name": "web"}, MEMBER)])
    http_case(R, "POST /api/admin/cleanup/run: the long timeout", [P("/api/admin/cleanup/run", {}, ADMIN)])
    http_case(R, "POST /api/admin/catalog/give: answered", [P("/api/admin/catalog/give", {"repo": "o/web", "people": ["pat@example.com"]}, ADMIN)],
              helper={"give": {"ok": True, "results": [{"login": "pat@example.com", "ok": True}]}})
    for name, ans in [("refused", {"ok": False, "error": "that repository isn't on GitHub"}),
                      ("not running", {"$raise": "FileNotFoundError", "message": "x"}),
                      ("no answer", {"$raise": "OSError", "message": "connection refused"})]:
        http_case(R, f"POST /api/projects/add: helper {name}", [P("/api/projects/add", {"repo": "o/web"}, MEMBER)],
                  helper={"project_add": ans})
    # refusals before the helper
    http_case(R, "POST unknown path", [P("/api/nope", {}, MEMBER)])
    http_case(R, "POST without JSON content type", [P("/api/projects/add", {"repo": "o"}, {**MEMBER, "Content-Type": "text/plain"})])
    http_case(R, "POST with no content type", [P("/api/projects/add", {"repo": "o"}, MEMBER, no_ctype=True)])
    http_case(R, "POST application/json; charset=utf-8", [P("/api/projects/add", {"repo": "o"}, {**MEMBER, "Content-Type": "application/json; charset=utf-8"})])
    http_case(R, "POST empty body", [P("/api/projects/add", None, MEMBER)])
    http_case(R, "POST body over 16 KB", [P("/api/projects/add", {"$bytes_repeat": [" ", 16385]}, MEMBER)])
    http_case(R, "POST body of exactly 16 KB", [P("/api/projects/add", "{}" + " " * 16382, MEMBER)])
    http_case(R, "POST bad JSON", [P("/api/projects/add", "{nope", MEMBER)])
    http_case(R, "POST JSON that isn't an object", [P("/api/projects/add", "[1,2]", MEMBER)])
    http_case(R, "POST Content-Length not a number", [P("/api/projects/add", None, {**MEMBER, **JSON, "Content-Length": "ab"})])

    # ---- local POSTs: View as, Watch
    imp = "/api/impersonate/start"
    http_case(R, "impersonate: a member", [P(imp, {"login": "sam@example.com"}, MEMBER)])
    http_case(R, "impersonate: nobody", [P(imp, {"login": "nobody@example.com"}, ADMIN)])
    http_case(R, "impersonate: revoked person", [P(imp, {"login": "gone@example.com"}, ADMIN)])
    http_case(R, "impersonate: yourself", [P(imp, {"login": "ALICE@example.com"}, ADMIN)])
    http_case(R, "impersonate: another admin", [P(imp, {"login": "bob@example.com"}, ADMIN)])
    http_case(R, "impersonate: by account name, then stop",
              [P(imp, {"login": "pat"}, ADMIN), G("/api/watch/poll?since=0", MEMBER), P("/api/impersonate/stop", {}, ADMIN),
               P("/api/impersonate/stop", {}, ADMIN)])
    http_case(R, "impersonate stop as a member (allowed, nothing to stop)", [P("/api/impersonate/stop", {}, MEMBER)])
    http_case(R, "impersonate: not JSON", [P(imp, {"login": "pat"}, {**ADMIN, "Content-Type": "text/plain"})])
    http_case(R, "impersonate: too large", [P(imp, {"$bytes_repeat": [" ", 32769]}, ADMIN)])
    http_case(R, "impersonate: empty", [P(imp, None, ADMIN)])
    http_case(R, "impersonate: bad JSON", [P(imp, "{", ADMIN)])
    http_case(R, "impersonate: a list", [P(imp, "[]", ADMIN)])
    http_case(R, "impersonate: helper notice fails quietly", [P(imp, {"login": "pat@example.com"}, ADMIN)],
              helper={"watch_notice": {"$raise": "OSError", "message": "x"}})
    ws = "/api/admin/watch/start"
    http_case(R, "watch start as a member", [P(ws, {"unix": "pat", "session": "web"}, MEMBER)])
    for body in ({"unix": "nobody", "session": "web"}, {"unix": "pat", "session": "-bad"}, {"unix": "pat"},
                 {"unix": "gone", "session": "web"}):
        http_case(R, f"watch start refused {json.dumps(body)}", [P(ws, body, ADMIN)])
    http_case(R, "watch: start, beat, draw, keys, stop", [
        P(ws, {"unix": "pat@example.com", "session": "claude-web"}, ADMIN),
        P("/api/admin/watch/beat", {"id": "0000000000000001"}, ADMIN),
        P("/api/admin/watch/beat", {"id": "0000000000000001", "mode": "draw"}, ADMIN),
        P("/api/admin/watch/draw", {"id": "0000000000000001", "kind": "stroke", "pts": [[1.234, 2.345], [3, 4]]}, ADMIN),
        P("/api/admin/watch/draw", {"id": "0000000000000001", "kind": "line", "pts": [[1, 2]]}, ADMIN),
        P("/api/admin/watch/draw", {"id": "0000000000000001", "kind": "dot", "pts": []}, ADMIN),
        P("/api/admin/watch/draw", {"id": "0000000000000001", "kind": "dot", "pts": [[1, "2"]]}, ADMIN),
        P("/api/admin/watch/draw", {"id": "0000000000000001", "kind": "dot", "pts": [[1, 2, 3]]}, ADMIN),
        P("/api/admin/watch/keys", {"id": "0000000000000001", "data": "ls\r"}, ADMIN),
        P("/api/admin/watch/beat", {"id": "0000000000000001", "mode": "help"}, ADMIN),
        P("/api/admin/watch/keys", {"id": "0000000000000001", "data": ""}, ADMIN),
        P("/api/admin/watch/keys", {"id": "0000000000000001", "data": "ls\r"}, ADMIN),
        P("/api/watch/activity", {"session": "claude-web"}, MEMBER),
        P("/api/admin/watch/keys", {"id": "0000000000000001", "data": "ls\r"}, ADMIN),
        P("/api/admin/watch/beat", {"id": "0000000000000001"}, {**ADMIN, "X-Tailnet-User": "bob@example.com"}),
        G("/api/watch/poll?since=1", MEMBER),
        P("/api/admin/watch/stop", {"id": "0000000000000001"}, ADMIN),
        P("/api/admin/watch/stop", {"id": "0000000000000001"}, ADMIN),
        P("/api/admin/watch/beat", {"id": "0000000000000001"}, ADMIN)])
    http_case(R, "watch the page: no notice", [P(ws, {"unix": "pat", "session": "~page"}, ADMIN),
                                               P("/api/watch/page", {"path": "/x"}, MEMBER),
                                               P("/api/watch/page", {"path": "/x"}, {**MEMBER, "X-Tinyguy-User": ""})])
    http_case(R, "page report while nobody watches", [P("/api/watch/page", {"path": "/"}, MEMBER)])
    http_case(R, "watch activity: bad session / no account", [P("/api/watch/activity", {"session": "-x"}, MEMBER),
                                                               P("/api/watch/activity", {"session": "web"}, {})])

    # ---- seed upload
    su = "/api/admin/seed/upload?repo=o/web&name=dump.sql"
    oct_ = {"Content-Type": "application/octet-stream"}
    http_case(R, "seed upload as a member", [P(su, "hello", {**MEMBER, **oct_})])
    http_case(R, "seed upload not octet-stream", [P(su, "hello", {**ADMIN, **JSON})])
    http_case(R, "seed upload chunked", [P(su, "5\r\nhello\r\n0\r\n\r\n", {**ADMIN, **oct_, "Transfer-Encoding": "chunked"},
                                           no_length=True)])
    http_case(R, "seed upload empty", [P(su, None, {**ADMIN, **oct_, "Content-Length": "0"})])
    http_case(R, "seed upload", [P(su, "hello", {**ADMIN, **oct_})], helper={"seed_put": {"ok": True, "size": 5}})
    http_case(R, "seed upload refused", [P(su, "hello", {**ADMIN, **oct_})],
              helper={"seed_put": {"ok": False, "error": "no such repository"}})
    http_case(R, "seed upload, helper not running", [P(su, "hello", {**ADMIN, **oct_})],
              helper={"seed_put": {"$raise": "FileNotFoundError", "message": "x"}})
    http_case(R, "seed upload, helper fails", [P(su, "hello", {**ADMIN, **oct_})],
              helper={"seed_put": {"$raise": "OSError", "message": "broken pipe"}})

    # ---- /api/v1 and /mcp through the dashboard
    http_case(R, "GET /api/v1/me", [G("/api/v1/me", {"Authorization": f"Bearer {T['pat-all']}", "X-Tinyguy-Role": "api"})])
    http_case(R, "GET /api/v1/me without a token", [G("/api/v1/me", {"X-Tinyguy-Role": "api"})])
    http_case(R, "DELETE /api/v1/me", [G("/api/v1/me", {"Authorization": f"Bearer {T['pat-all']}"}, method="DELETE")])
    http_case(R, "PUT /api/v1/me", [G("/api/v1/me", {"Authorization": f"Bearer {T['pat-all']}"}, method="PUT")])
    http_case(R, "PATCH /API/V1/me/", [G("/API/V1/me/", {"Authorization": f"Bearer {T['pat-all']}"}, method="PATCH")])
    http_case(R, "POST /api/v1/copies/web/pull", [P("/api/v1/copies/web/pull", "{}", {"Authorization": f"Bearer {T['pat-all']}"})],
              api_answers={"git_pull": {"ok": True, "branch": "main", "changed": True, "output": "Updating"}})
    http_case(R, "POST /api/v1 with a body that isn't JSON-typed",
              [P("/api/v1/copies/web/pull", "{}", {"Authorization": f"Bearer {T['pat-all']}", "Content-Type": "text/plain"})])
    http_case(R, "POST /api/v1 without a body or content type",
              [P("/api/v1/copies/web/pull", None, {"Authorization": f"Bearer {T['pat-all']}"}, no_ctype=True)])
    http_case(R, "POST /api/v1 body too large", [P("/api/v1/copies/web/pull", None, {"Authorization": f"Bearer {T['pat-all']}",
                                                                                     **JSON, "Content-Length": "70000"})])
    http_case(R, "POST /api/v1 Content-Length not a number", [P("/api/v1/copies/web/pull", None, {
        "Authorization": f"Bearer {T['pat-all']}", **JSON, "Content-Length": "x"})])
    http_case(R, "GET /mcp", [G("/mcp", {"Authorization": f"Bearer {T['pat-all']}"})])
    http_case(R, "POST /mcp ping", [P("/mcp", {"jsonrpc": "2.0", "id": 1, "method": "ping"}, {"Authorization": f"Bearer {T['pat-all']}"})])
    http_case(R, "POST /mcp initialize", [P("/mcp", {"jsonrpc": "2.0", "id": "a", "method": "initialize", "params": {}},
                                            {"Authorization": f"Bearer {T['pat-all']}"})])
    http_case(R, "POST /mcp notification", [P("/mcp", {"jsonrpc": "2.0", "method": "notifications/initialized"},
                                              {"Authorization": f"Bearer {T['pat-all']}"})])
    http_case(R, "POST /mcp without a token", [P("/mcp", {"jsonrpc": "2.0", "id": 1, "method": "ping"}, {})])
    http_case(R, "POST /mcp/ (trailing slash)", [P("/mcp/", {"jsonrpc": "2.0", "id": 1, "method": "ping"},
                                                   {"Authorization": f"Bearer {T['pat-all']}"})])
    http_case(R, "POST /mcp body over 1 MB", [P("/mcp", None, {"Authorization": f"Bearer {T['pat-all']}", **JSON,
                                                               "Content-Length": str((1 << 20) + 1)})])
    return R


# ------------------------------------------------------------------ server_auth
def auth_req(ip, uri, route="dashboard", host="tinyguy.example.com", origin=None, accept=None, extra_query=""):
    h = {"X-Forwarded-For": ip, "X-Forwarded-Uri": uri, "X-Forwarded-Host": host}
    if origin is not None:
        h["Origin"] = origin
    if accept is not None:
        h["Accept"] = accept
    q = f"?route={route}" if route is not None else ""
    return G(f"/auth{q}{extra_query}", h)


def record_server_auth() -> Rec:
    R = Rec("dashboard/server.py (/auth)")
    pw = {"pat": 1001, "sam": 1005, "alice": 1002, "bob": 999}

    def getpwnam(name):
        if name not in pw:
            raise KeyError(name)
        return types.SimpleNamespace(pw_uid=pw[name])
    base = {"whois": RIG.table, "own_addresses": ["100.64.0.9"], "owner": "alice@example.com", "config": AUTH_CFG,
            "users": PEOPLE, "passwd_uids": pw,
            "note": "Caddy's forward_auth request: X-Forwarded-For/-Uri/-Host; has_terminal reads passwd_uids"}

    def case(name, reqs, hub_setup=None):
        http_case(R, name, reqs, setup_extra=dict(base), hub_setup=hub_setup,
                  patches={"pwd.getpwnam": getpwnam, "server.cfg.load": lambda: cfg.parse(AUTH_CFG)})

    case("no route", [auth_req("100.64.0.2", "/", route=None)])
    case("unknown route", [auth_req("100.64.0.2", "/", route="admin")])
    case("two routes", [auth_req("100.64.0.2", "/", extra_query="&route=dashboard")])
    case("empty route", [auth_req("100.64.0.2", "/", route="")])
    for ip, who in [("100.64.0.1", "alice (admin)"), ("100.64.0.2", "pat (member)"), ("100.64.0.4", "bob (admin)"),
                    ("100.64.0.6", "new (invited)"), ("100.64.0.3", "stranger"), ("100.64.0.5", "gone (revoked)"),
                    ("100.64.0.10", "sam (member)"), ("fd7a:115c:a1e0::2", "pat over IPv6"),
                    ("192.0.2.1", "off the tailnet"), ("100.64.0.8", "unknown device"), ("100.64.0.9", "this machine"),
                    ("garbage", "no address")]:
        for uri in ("/", "/admin", "/api/admin/users", "/settings", "/welcome?code=abc", "/style.css", "/api/whoami",
                    "/term/", "/TERM-ADMIN/", "/%74erm-admin/", "/docs", "/printers", "/x/../admin"):
            case(f"dashboard {who} {uri}", [auth_req(ip, uri)])
    case("dashboard: X-Forwarded-For list (first one counts)", [auth_req("100.64.0.2, 10.0.0.1", "/")])
    case("dashboard: no X-Forwarded-Uri", [G("/auth?route=dashboard", {"X-Forwarded-For": "100.64.0.2"})])
    case("dashboard: Host instead of X-Forwarded-Host, same origin",
         [G("/auth?route=dashboard", {"X-Forwarded-For": "100.64.0.2", "X-Forwarded-Uri": "/",
                                      "Host": "tinyguy.example.com", "Origin": "https://tinyguy.example.com"})])
    case("dashboard: invited, without Host", [G("/auth?route=dashboard", {"X-Forwarded-For": "100.64.0.6",
                                                                          "X-Forwarded-Uri": "/", "Host": ""})])
    for origin in ("https://tinyguy.example.com", "https://evil.example.net", "null", "https://TINYGUY.EXAMPLE.COM"):
        case(f"dashboard origin {origin}", [auth_req("100.64.0.2", "/api/state", origin=origin)])
    for accept in ("text/html,application/xhtml+xml", "*/*", "application/json"):
        case(f"refusal page for Accept {accept}", [auth_req("100.64.0.3", "/", accept=accept)])
        case(f"invited refusal page for Accept {accept}", [auth_req("100.64.0.6", "/", accept=accept)])
    for ip in ("100.64.0.3", "100.64.0.2", "100.64.0.9", "192.0.2.1", "100.64.0.8", "garbage"):
        for uri in ("/api/v1/me", "/API/v1/copies?x=1", "/mcp", "/mcp/", "/api/v1/../state"):
            case(f"api {ip} {uri}", [auth_req(ip, uri)])
    # copy sites
    for host, ip in [("web-pat.example.com", "100.64.0.2"), ("web-pat.example.com:443", "100.64.0.2"),
                     ("WEB-PAT.EXAMPLE.COM.", "100.64.0.2"), ("tinyguy.example.com", "100.64.0.2"),
                     ("a.b.example.com", "100.64.0.2"), ("web-pat.example.net", "100.64.0.2"), ("example.com", "100.64.0.2"),
                     ("web-pat.example.com", "100.64.0.6"), ("web-pat.example.com", "100.64.0.3"),
                     ("web-pat.example.com", "100.64.0.1"), ("web-pat.example.com", "192.0.2.1")]:
        case(f"site {host} from {ip}", [auth_req(ip, "/anything?x=1", route="site", host=host)])
    case("site: another origin is fine", [auth_req("100.64.0.2", "/", route="site", host="web-pat.example.com",
                                                   origin="https://api-pat.example.com")])
    # terminals
    for ip, who in [("100.64.0.1", "alice"), ("100.64.0.2", "pat"), ("100.64.0.4", "bob (uid 999)"),
                    ("100.64.0.10", "sam"), ("100.64.0.6", "invited")]:
        case(f"term {who}", [auth_req(ip, "/term/?arg=x", route="term")])
        case(f"term {who}, uri not under /term", [auth_req(ip, "/other", route="term")])
        case(f"term-admin {who}", [auth_req(ip, "/whatever", route="term-admin")])
    for uri, who in [("/term-watch/?u=pat&arg=~watch:web", "100.64.0.1"), ("/term-watch/?u=pat@example.com&arg=~watch:web", "100.64.0.1"),
                     ("/term-watch/?u=pat&arg=~watch:web&arg=x", "100.64.0.1"), ("/term-watch/?u=pat&arg=~watch:web%26x", "100.64.0.1"),
                     ("/term-watch/?u=pat&arg=~watch%3Dweb", "100.64.0.1"), ("/term-watch/?u=pat&arg=web", "100.64.0.1"),
                     ("/term-watch/?u=nobody&arg=~watch:web", "100.64.0.1"), ("/term-watch/?u=gone&arg=~watch:web", "100.64.0.1"),
                     ("/term-watch/?arg=~watch:web", "100.64.0.1"), ("/term-watch/?u=pat&arg=~watch:web", "100.64.0.2")]:
        case(f"term-watch {who} {uri}", [auth_req(who, uri, route="term-watch")])
    # View as
    imp = [["impersonate", "alice@example.com", PAT]]
    for uri in ("/", "/api/state", "/admin", "/api/admin/users", "/term-admin/", "/api/impersonate/stop", "/settings",
                "/term-watch/"):
        case(f"viewing as pat: {uri}", [auth_req("100.64.0.1", uri)], hub_setup=imp)
    case("viewing as pat: term", [auth_req("100.64.0.1", "/term/", route="term")], hub_setup=imp)
    case("viewing as pat: site", [auth_req("100.64.0.1", "/", route="site", host="web-pat.example.com")], hub_setup=imp)
    case("viewing as an invited person: refused", [auth_req("100.64.0.1", "/")],
         hub_setup=[["impersonate", "alice@example.com", {"login": "new@example.com", "unix": "newbie", "role": "invited"}]])
    case("viewing as an invited person: /welcome", [auth_req("100.64.0.1", "/welcome")],
         hub_setup=[["impersonate", "alice@example.com", {"login": "new@example.com", "unix": "newbie", "role": "invited"}]])
    case("a member's impersonation entry is ignored", [auth_req("100.64.0.2", "/")],
         hub_setup=[["impersonate", "pat@example.com", {"login": "sam@example.com", "unix": "sam", "role": "member"}]])
    return R


# ------------------------------------------------------------------ api_v1 (framework)
def route_of(method, path):
    return next(r for r in api_v1.ROUTES if r.method == method and r.path == path)


def record_api_v1() -> Rec:
    R = Rec("dashboard/api_v1.py")
    A = R.add
    for k, v in {"PREFIX": api_v1.PREFIX, "MAX_BODY": api_v1.MAX_BODY, "STATUS": api_v1.STATUS,
                 "PERSON_ONLY_OPS": api_v1.PERSON_ONLY_OPS, "HELPER_TIMEOUTS": api_v1.HELPER_TIMEOUTS,
                 "JOB_KEEP": api_v1.JOB_KEEP, "JOB_MAX": api_v1.JOB_MAX, "JOB_FOLLOW_MAX": api_v1.JOB_FOLLOW_MAX,
                 "TAIL": api_v1.TAIL, "SEGMENT_RE": api_v1.SEGMENT_RE, "TYPES": list(api_v1.TYPES),
                 "apitokens.SCOPES": apitokens.SCOPES}.items():
        A(f"const {k}", f"api_v1.{k}", lambda v=v: v)
    A("routes(): every route, in registration order", "api_v1.routes", lambda: [route_desc(r) for r in api_v1.routes()])
    for name in ["whoami", "get_job", "list_copies", "remove_copy", "prompt_agent", "nope", ""]:
        A(f"find_tool {name!r}", "api_v1.find_tool", lambda n=name: (lambda r: route_desc(r) if r else None)(api_v1.find_tool(n)), [name])

    for raw in ["/api/v1/me", "/api/v1/me/", "/api/v1", "/api/v1/", "/API/V1/me", "/api/%761/me", "api/v1/me",
                "/api/v2/me", "/api/me", "/", "", None, "/api/v1/copies/web?lines=5&x=", "/api/v1/copies/web?a=1&a=2",
                "/api/v1/copies/web#frag?x=1", "/api/v1/copies/web?x=1#frag", "/api/v1/copies//web",
                "/api/v1/copies/./web", "/api/v1/copies/%2E%2E/web", "/api/v1/copies/a%2Fb", "/api/v1/copies/a%20b",
                "/api/v1/copies/web?q=%C3%A9&r=a+b", "/api/v1/jobs/active", "//api/v1/me", "/api/v1/me//",
                "/api/v1/copies/..", "/api/v1/copies/web?=x&y"]:
        A(f"split_path {raw!r}", "api_v1.split_path", lambda raw=raw: api_v1.split_path(raw), [raw])

    for b in [None, b"", "", {"a": 1}, b'{"a": 1}', '{"a": [1, 2]}', b"[1]", b'"x"', b"nope", b"{", b"\xff\xfe",
              "  {} ", b"null"]:
        A(f"parse_body {b!r}"[:80], "api_v1.parse_body", lambda b=b: api_v1.parse_body(b), [b])
    big = b"{" + b" " * (api_v1.MAX_BODY - 1) + b"}"
    A("parse_body exactly MAX_BODY bytes", "api_v1.parse_body", lambda: api_v1.parse_body(big),
      [{"$bytes_repeat_note": "b'{' + b' ' * 65534 + b'}' (65536 bytes)"}])
    A("parse_body MAX_BODY + 1 bytes", "api_v1.parse_body", lambda: api_v1.parse_body(big + b" "),
      [{"$bytes_repeat_note": "b'{' + b' ' * 65534 + b'} ' (65537 bytes)"}])
    A("parse_body a large str (only bytes are size-checked)", "api_v1.parse_body",
      lambda: api_v1.parse_body((big + b" ").decode()), [{"$str_note": "'{' + ' ' * 65534 + '} ' (65537 chars)"}])

    for m, rel in [("GET", "/me"), ("POST", "/me"), ("DELETE", "/me"), ("GET", "/nope"), ("GET", "/copies"),
                   ("POST", "/copies"), ("PUT", "/copies"), ("GET", "/copies/web"), ("DELETE", "/copies/web"),
                   ("PATCH", "/copies/web"), ("GET", "/copies/web/branches"), ("POST", "/copies/web/branches"),
                   ("GET", "/copies/web/agents"), ("POST", "/copies/web/agents/claude"),
                   ("GET", "/copies/web/agents/claude"), ("POST", "/copies/web/agents/claude/prompt"),
                   ("GET", "/copies/web/agents/claude/screen"), ("GET", "/copies/web/site"), ("POST", "/copies/web/site"),
                   ("GET", "/copies/web/logs"), ("POST", "/copies/web/migrate"), ("POST", "/copies/web/reset"),
                   ("GET", "/copies/web/checks"), ("POST", "/copies/web/checks/run"), ("GET", "/copies/web/errors"),
                   ("GET", "/copies/web/rc"), ("POST", "/copies/web/rc"), ("GET", "/remote-control"),
                   ("GET", "/jobs/abc"), ("GET", "/copies/web/status"), ("POST", "/copies/web/checkout"),
                   ("POST", "/copies/web/pull"), ("GET", "/copies/a%2Fb"), ("GET", "/copies/%2E"),
                   ("GET", "/copies/%2e%2e"), ("GET", "/copies/a%00b"), ("GET", "/copies/a%1Fb"), ("GET", "/copies/%20"),
                   ("GET", "/copies/caf%C3%A9"), ("GET", "/copies/web/"), ("GET", "/copies/WEB"), ("GET", "/Copies/web"),
                   ("GET", ""), ("GET", "/")]:
        A(f"match {m} {rel!r}", "api_v1.match", lambda m=m, rel=rel: (lambda r: [route_desc(r[0])["method"] + " " + r[0].path, r[1]])(api_v1.match(m, rel)),
          [m, rel], setup={"note": "result: ['<METHOD> <route path>', path values]"})

    # route(): the registry's refusals
    for args, kw in [(("GET", "/x", "read", "x"), {}), (("get", "/me", "read", "x"), {}), (("HEAD", "/x", "read", "x"), {}),
                     (("GET", "/x", "root", "x"), {}), (("GET", "x", "read", "x"), {}), (("GET", "/a/{Bad}", "read", "x"), {}),
                     (("GET", "/a/B", "read", "x"), {}), (("GET", "/a//b", "read", "x"), {}), (("GET", "/a/{b}c", "read", "x"), {}),
                     (("GET", "/", "read", "x"), {}),
                     (("POST", "/x", "read", "x"), {"body": {"a": ("str", True, "")}}),
                     (("POST", "/x", "read", "x"), {"body": {"a": ("string", "yes", "")}}),
                     (("POST", "/x", "read", "x"), {"body": {"a": ("string", True)}}),
                     (("POST", "/x", "read", "x"), {"query": {"a": ["string", True, ""]}}),
                     (("GET", "/me", "read", "x"), {}), (("GET", "/x9", "read", "x"), {"mcp": "whoami"}),
                     (("POST", "/copies/{other}", "read", "x"), {})]:
        def call(args=args, kw=kw):
            before = len(api_v1.ROUTES)
            try:
                api_v1.route(*args, **kw)(lambda c, p, b: (200, {}))
            finally:
                added = api_v1.ROUTES[before:]
                del api_v1.ROUTES[before:]
            return {"registered": [route_desc(r) for r in added]}
        A(f"route {args} {kw}", "api_v1.route", call, list(args), kw,
          setup={"note": "registered against the module's routes; any route added is removed afterwards"})

    schemas = {
        "logs": {"lines": ("integer", False, ""), "since": ("boolean", False, "")},
        "create": {"from": ("string", True, ""), "n": ("integer", False, ""), "on": ("boolean", False, ""),
                   "list": ("array", False, ""), "obj": ("object", False, ""), "age": ("integer", False, "")},
    }
    for schema, values, where, strict in [
            ("logs", {}, "query", False), ("logs", {"lines": "10"}, "query", False), ("logs", {"lines": "-10"}, "query", False),
            ("logs", {"lines": "1234567890123"}, "query", False), ("logs", {"lines": "abc"}, "query", False),
            ("logs", {"lines": "1.5"}, "query", False), ("logs", {"lines": ""}, "query", False),
            ("logs", {"since": "TRUE"}, "query", False), ("logs", {"since": "0"}, "query", False),
            ("logs", {"since": "yes"}, "query", False), ("logs", {"other": "x"}, "query", False),
            ("logs", {"lines": None}, "query", False),
            ("create", {}, "body", True), ("create", {"from": None}, "body", True), ("create", {"from": "x"}, "body", True),
            ("create", {"from": 5}, "body", True), ("create", {"from": "x", "n": True}, "body", True),
            ("create", {"from": "x", "n": 1.0}, "body", True), ("create", {"from": "x", "n": 3}, "body", True),
            ("create", {"from": "x", "on": 1}, "body", True), ("create", {"from": "x", "list": {}}, "body", True),
            ("create", {"from": "x", "obj": []}, "body", True), ("create", {"from": "x", "age": "3"}, "body", True),
            ("create", {"from": "x", "zzz": 1, "aaa": 2}, "body", True), ("create", {"from": "x", "zzz": 1}, "body", False)]:
        A(f"_check_fields {schema} {values} {where} strict={strict}", "api_v1._check_fields",
          lambda s=schema, v=values, w=where, st=strict: api_v1._check_fields(schemas[s], v, w, st),
          [{k: list(x) for k, x in schemas[schema].items()}, values, where, strict])
    A("_check_fields no schema, strict", "api_v1._check_fields", lambda: api_v1._check_fields(None, {"x": 1}, "body", True),
      [None, {"x": 1}, "body", True])
    A("_check_fields empty schema, strict", "api_v1._check_fields", lambda: api_v1._check_fields({}, {"x": 1}, "body", True),
      [{}, {"x": 1}, "body", True])

    for h in [None, {}, {"Authorization": "Bearer abc"}, {"authorization": "bearer  abc "}, {"AUTHORIZATION": "BEARER abc"},
              {"Authorization": "Basic abc"}, {"Authorization": "Bearer"}, {"Authorization": "Bearer "},
              {"Authorization": "Token abc"}, {"Authorization": "  Bearer abc"}, {"Authorization": "Bearer a b"}]:
        A(f"bearer {h}", "api_v1.bearer", lambda h=h: api_v1.bearer(h), [h])
    for h, name in [({"Act-As": " pat "}, "Act-As"), ({"act-as": "pat"}, "Act-As"), ({}, "Act-As"), (None, "X"),
                    ({"X": None}, "X"), ({"X": 5}, "X")]:
        A(f"_header {h} {name}", "api_v1._header", lambda h=h, n=name: api_v1._header(h, n), [h, name])

    for name, ans in [("ok", {"ok": True, "x": 1}), ("no ok key", {"x": 1}), ("refused", {"ok": False, "error": "nope"}),
                      ("refused without text", {"ok": False}), ("refused with code", {"ok": False, "code": "not_found", "error": "gone"}),
                      ("refused with conflict", {"ok": False, "code": "conflict", "error": "taken"}),
                      ("refused with an unknown code", {"ok": False, "code": "teapot", "error": "x"}),
                      ("refused with unauthorized", {"ok": False, "code": "unauthorized", "error": "who"}),
                      ("refused with unavailable", {"ok": False, "code": "unavailable", "error": "down"}),
                      ("refused with internal", {"ok": False, "code": "internal", "error": "bug"}),
                      ("not a dict", ["x"]), ("None", None), ("not running", {"$raise": "FileNotFoundError", "message": "x"}),
                      ("OSError", {"$raise": "OSError", "message": "timed out"}),
                      ("ValueError", {"$raise": "ValueError", "message": "Expecting value: line 1"})]:
        def call(ans=ans):
            with api_env({"x": ans}):
                return api_v1.call_helper({"op": "x"})
        A(f"call_helper {name}", "api_v1.call_helper", call, [{"op": "x"}], setup={"helper": {"x": ans}})

    for args, kw in [((404, "not_found", "gone"), {}), ((409, "blocked", "busy"), {"blockers": {"git": True}}),
                     ((400, "bad_request", "x"), {"error": "shadowed"})]:
        A(f"ApiError.body {args} {kw}", "api_v1.ApiError.body", lambda a=args, k=kw: api_v1.ApiError(*a, **k).body(), list(args), kw)

    # Ctx.helper: the person's login, actor and role; PERSON_ONLY_OPS while acting
    for name, ctx_kw, payload in [
            ("as themselves", {"login": "pat@example.com", "unix": "pat", "role": "member"}, {"op": "copies"}),
            ("payload's own login is replaced", {"login": "pat@example.com", "unix": "pat", "role": "member"},
             {"op": "copies", "login": "x", "actor": "y", "role": "admin"}),
            ("acting: audited", {"login": "pat@example.com", "unix": "pat", "role": "member", "actor": "alice@example.com",
                                 "token_name": "laptop"}, {"op": "serve", "name": "web"}),
            ("acting: audited without a name", {"login": "pat@example.com", "unix": "pat", "role": "member",
                                                "actor": "alice@example.com", "token_name": "laptop"}, {"op": "copies"})] + [
            (f"acting: {op} refused", {"login": "pat@example.com", "unix": "pat", "role": "member", "actor": "alice@example.com",
                                       "token_name": "laptop"}, {"op": op}) for op in sorted(api_v1.PERSON_ONLY_OPS)] + [
            ("not acting: copy_files allowed", {"login": "pat@example.com", "unix": "pat", "role": "member"}, {"op": "copy_files"})]:
        def call(ctx_kw=ctx_kw, payload=payload):
            with api_env() as sb:
                try:
                    out = {"answer": api_v1.Ctx(**ctx_kw).helper(payload)}
                except api_v1.ApiError as e:
                    out = {"error": err(e)}
                return {**out, "calls": sb.calls, "audits": sb.audits}
        A(f"Ctx.helper {name}", "api_v1.Ctx.helper", call, [payload], {"ctx": ctx_kw})

    A("_job_public", "api_v1._job_public", lambda: api_v1._job_public(
        {"id": "j", "kind": "clone", "login": "x", "state": "done", "started": 1800000000.7, "finished": 1800000005.2,
         "output_tail": "t", "result": {"ok": True}}),
      [{"id": "j", "kind": "clone", "login": "x", "state": "done", "started": 1800000000.7, "finished": 1800000005.2,
        "output_tail": "t", "result": {"ok": True}}])
    A("_job_public running", "api_v1._job_public", lambda: api_v1._job_public(
        {"id": "j", "kind": "clone", "state": "running", "started": 5, "finished": 0, "output_tail": "", "result": None}),
      [{"id": "j", "kind": "clone", "state": "running", "started": 5, "finished": 0, "output_tail": "", "result": None}])

    # authenticate / dispatch_as directly
    for name, h, act_as, what in [("pat", H("pat-all"), None, ""), ("no token", {}, None, ""),
                                  ("header Act-As", H("alice-all", "pat@example.com"), None, "GET /me"),
                                  ("act_as given overrides the header", H("alice-all", "bob@example.com"), "pat", "x"),
                                  ("act_as empty overrides the header", H("alice-all", "pat@example.com"), "", "x"),
                                  ("refused", H(UNKNOWN_TOKEN), None, "")]:
        def call(h=h, act_as=act_as, what=what):
            with api_env() as sb:
                try:
                    c = api_v1.authenticate(h, act_as, what)
                    out = {"ctx": {k: v for k, v in enc(c).items()}, "acting": c.acting}
                except api_v1.ApiError as e:
                    out = {"error": err(e)}
                return {**out, "calls": sb.calls, "audits": sb.audits}
        A(f"authenticate {name}", "api_v1.authenticate", call, [h, act_as, what], setup=api_setup())

    for name, label, hdr_act, rt, params, body, act_as, answers in [
            ("whoami", "pat-all", None, ("GET", "/me"), {}, None, "", None),
            ("act_as in params", "alice-all", None, ("GET", "/me"), {"act_as": "pat@example.com"}, None, "", None),
            ("act_as argument", "alice-all", None, ("GET", "/me"), {}, None, "pat", None),
            ("act_as refused", "alice-all", None, ("GET", "/me"), {}, None, "bob@example.com", None),
            ("already acting as that person: no second check", "alice-all", "pat@example.com", ("GET", "/me"), {}, None,
             "PAT@example.com", None),
            ("acting, act_as names someone else", "alice-all", "pat@example.com", ("GET", "/me"), {}, None, "sam", None),
            ("missing path param", "pat-all", None, ("GET", "/copies/{name}"), {}, None, "", None),
            ("path param with a slash", "pat-all", None, ("GET", "/copies/{name}"), {"name": "a/b"}, None, "", None),
            ("path param ..", "pat-all", None, ("GET", "/copies/{name}"), {"name": ".."}, None, "", None),
            ("path param not a string", "pat-all", None, ("GET", "/copies/{name}"), {"name": 5}, None, "", None),
            ("body from params", "pat-all", None, ("POST", "/copies/{name}/branches"),
             {"name": "web", "branch": "feat", "from": "main"}, None, "", {"git_branch": {"ok": True, "branch": "feat"}}),
            ("explicit body", "pat-all", None, ("POST", "/copies/{name}/checkout"), {"name": "web"}, {"branch": "dev"}, "",
             {"git_checkout": {"ok": True}}),
            ("query values converted to text", "pat-all", None, ("GET", "/copies/{name}/logs"),
             {"name": "web", "lines": 10}, None, "", {"site_log": {"ok": True, "log": "x"}}),
            ("boolean query converted", "pat-all", None, ("GET", "/copies/{name}/errors"),
             {"name": "web", "since_start": True}, None, "", {"errors": {"ok": True, "groups": []}}),
            ("list query converted to JSON text", "pat-all", None, ("GET", "/copies/{name}/errors"),
             {"name": "web", "since_start": [1]}, None, "", None),
            ("unknown body field via params goes to query (ignored)", "pat-all", None, ("POST", "/copies/{name}/pull"),
             {"name": "web", "extra": "x"}, None, "", {"git_pull": {"ok": True}}),
            ("body field that the route lacks, explicit body", "pat-all", None, ("POST", "/copies/{name}/pull"),
             {"name": "web"}, {"extra": 1}, "", None),
            ("scope missing", "pat-read", None, ("POST", "/copies/{name}/pull"), {"name": "web"}, None, "", None)]:
        def call(label=label, hdr_act=hdr_act, rt=rt, params=params, body=body, act_as=act_as, answers=answers):
            with api_env(answers) as sb:
                ctx = api_v1.authenticate(H(label, hdr_act))
                st, out = api_v1.dispatch_as(ctx, route_of(*rt), params, body, act_as=act_as)
                return {"status": st, "body": out, "calls": sb.calls, "audits": sb.audits}
        A(f"dispatch_as {name}", "api_v1.dispatch_as", call, [list(rt), params, body],
          {"act_as": act_as, "ctx": {"token": label, "act_as_header": hdr_act}}, setup=api_setup(answers))
    return R


# ------------------------------------------------------------------ api_v1_routes: every route through dispatch
def D(method, path, label="pat-all", body=None, act_as=None, headers=None):
    h = H(label, act_as) if label else {}
    h.update(headers or {})
    if isinstance(body, bytes):
        body = body.decode()
    return {"method": method, "path": path, "headers": h, "body": body}


MY_LIST = {"ok": True, "account": "pat",
           "copies": [{"name": "web", "repo": "o/web", "label": "Web", "branch": "main"},
                      {"name": "api", "repo": "o/api", "removed_at": 1700000000},
                      {"name": "docs", "repo": "o/docs"}],
           "groups": [{"name": "stack", "copies": ["web", "api"]}]}
COPIES = {"ok": True, "copies": {
    "web": {"exists": True, "ref": "dev", "changed": 3, "serve": "active", "site": "https://web-pat.example.com",
            "health": "ok", "ports": [3000], "serve_note": "started 5 minutes ago"},
    "api": {"exists": True, "ref": "main"},
    "docs": {"exists": False, "clone": {"cloning": True, "phase": "Receiving objects", "pct": 40}}}}
COPIES_GIT = {"ok": True, "copies": {"web": {"branch": "feature", "ahead": 2,
                                             "last_commit": {"sha": "abc1234", "subject": "Fix it", "when": 1700000000}}}}
RC_STATUS = {"ok": True, "sessions": {
    "web": {"name": "web", "kind": "copy", "on": True, "state": "connected", "session_name": "mac · web",
            "agent": "claude", "started_at": 1799990000, "last_activity": 1799999000,
            "url": "https://claude.ai/code/session_x", "group": "stack", "extra": "kept in the list"},
    "stack": {"name": "stack", "kind": "group", "on": True, "state": "idle"},
    "docs": {"name": "docs", "on": False, "state": "off"}}}
GIT_STATUS = {"ok": True, "branch": "dev", "detached": False, "upstream": "origin/dev", "ahead": 1, "behind": 0,
              "changed": [{"path": "a.txt", "status": "M"}], "unpushed": {"dev": 1}, "stash": 2, "extra": "dropped in get_copy"}
ALL = {"my_list": MY_LIST, "copies": COPIES, "copies_git": COPIES_GIT, "rc_status": RC_STATUS, "git_status": GIT_STATUS}


def record_api_routes() -> Rec:
    R = Rec("dashboard/api_v1.py + api_v1_copies.py + api_v1_sites.py + api_v1_agents.py (dispatch)")

    def case(name, reqs, answers=None):
        def call():
            with api_env(answers) as sb:
                out = []
                for q in reqs:
                    b = q["body"]
                    if isinstance(b, dict) and "$bytes_repeat" in b:
                        b = b["$bytes_repeat"][0].encode() * b["$bytes_repeat"][1]
                    elif isinstance(b, str):
                        b = b.encode()
                    st, body = api_v1.dispatch(q["method"], q["path"], q["headers"], b)
                    wait_jobs()
                    out.append({"status": st, "body": body})
                return {"responses": out, "calls": sb.calls, "audits": sb.audits, "jobs": jobs_now()}
        R.add(name, "api_v1.dispatch", call, reqs, setup=api_setup(answers))

    # --- the caller
    case("GET /me", [D("GET", "/api/v1/me")])
    case("GET /me admin", [D("GET", "/api/v1/me", "alice-all")])
    case("GET /me without a token", [D("GET", "/api/v1/me", None)])
    case("GET /me Basic auth", [D("GET", "/api/v1/me", None, headers={"Authorization": "Basic cGF0OnB3"})])
    case("GET /me lower-case bearer", [D("GET", "/api/v1/me", None, headers={"authorization": f"bearer {T['pat-all']}"})])
    case("GET /me token not tg_", [D("GET", "/api/v1/me", "ghp_example")])
    case("GET /me unknown token", [D("GET", "/api/v1/me", UNKNOWN_TOKEN)])
    case("GET /me expired token", [D("GET", "/api/v1/me", "pat-old")])
    case("GET /me revoked person's token", [D("GET", "/api/v1/me", "gone-all")])
    case("GET /me Act-As pat by alice", [D("GET", "/api/v1/me", "alice-all", act_as="pat@example.com")])
    case("GET /me Act-As by account name", [D("GET", "/api/v1/me", "alice-all", act_as="pat")])
    case("GET /me Act-As self", [D("GET", "/api/v1/me", "alice-all", act_as="Alice@Example.com")])
    case("GET /me Act-As another admin", [D("GET", "/api/v1/me", "alice-all", act_as="bob@example.com")])
    case("GET /me Act-As revoked", [D("GET", "/api/v1/me", "alice-all", act_as="gone@example.com")])
    case("GET /me Act-As invited", [D("GET", "/api/v1/me", "alice-all", act_as="new@example.com")])
    case("GET /me Act-As nobody", [D("GET", "/api/v1/me", "alice-all", act_as="nobody@example.com")])
    case("GET /me Act-As by a member", [D("GET", "/api/v1/me", "pat-all", act_as="sam@example.com")])
    case("GET /me Act-As blank", [D("GET", "/api/v1/me", "alice-all", act_as="  ")])
    case("Act-As: the route runs as pat", [D("GET", "/api/v1/copies/web/status", "alice-all", act_as="pat@example.com")],
         {"git_status": GIT_STATUS})
    case("Act-As: a read-only admin token", [D("POST", "/api/v1/copies/web/pull", "alice-read", act_as="pat@example.com")])
    # --- paths and methods
    case("not under /api/v1", [D("GET", "/api/v2/me")])
    case("unknown path", [D("GET", "/api/v1/nope")])
    case("unknown path, no token: the token is checked first", [D("GET", "/api/v1/nope", None)])
    case("wrong method", [D("DELETE", "/api/v1/me")])
    case("wrong method, several allowed", [D("PUT", "/api/v1/copies/web")])
    case("method in lower case", [D("get", "/api/v1/me")])
    case("upper-case prefix, trailing slash", [D("GET", "/API/V1/me/")])
    case("encoded slash in a name", [D("GET", "/api/v1/copies/a%2Fb")])
    case("dot segment", [D("GET", "/api/v1/copies/./web")])
    case("double slash", [D("GET", "/api/v1/copies//web")])
    case("control character in a name", [D("GET", "/api/v1/copies/a%01b")])
    case("encoded name", [D("GET", "/api/v1/copies/caf%C3%A9/status")], {"git_status": {"ok": True}})
    case("/jobs/active is a job id", [D("GET", "/api/v1/jobs/active")])
    # --- bodies
    case("body not JSON", [D("POST", "/api/v1/copies/web/checkout", body=b"nope")])
    case("body a list", [D("POST", "/api/v1/copies/web/checkout", body=b"[1]")])
    case("body too large", [D("POST", "/api/v1/copies/web/checkout", body={"$bytes_repeat": [" ", 65537]})])
    case("body unknown field", [D("POST", "/api/v1/copies/web/checkout", body=b'{"branch": "x", "force": true}')])
    case("body wrong type", [D("POST", "/api/v1/copies/web/checkout", body=b'{"branch": 5}')])
    case("body required field missing", [D("POST", "/api/v1/copies/web/checkout", body=b"{}")])
    case("body required field null", [D("POST", "/api/v1/copies/web/checkout", body=b'{"branch": null}')])
    case("body on a route without a body schema (ignored)", [D("POST", "/api/v1/copies/web/pull", body=b'{"x": 1}')],
         {"git_pull": {"ok": True}})
    case("scope missing", [D("POST", "/api/v1/copies/web/pull", "pat-read")])
    case("scope agents only: read refused", [D("GET", "/api/v1/copies", "pat-agents")])
    # --- the helper's failures
    for name, ans in [("refused", {"ok": False, "error": "no such copy"}), ("refused not_found", {"ok": False, "code": "not_found", "error": "gone"}),
                      ("refused conflict", {"ok": False, "code": "conflict", "error": "busy"}),
                      ("not running", {"$raise": "FileNotFoundError", "message": "x"}),
                      ("OSError", {"$raise": "OSError", "message": "timed out"}), ("not JSON", ["x"])]:
        case(f"helper {name}", [D("POST", "/api/v1/copies/web/migrate")], {"migrate": ans})
    case("a handler bug is internal", [D("GET", "/api/v1/copies")], {"my_list": {"ok": True, "copies": [{"repo": "x"}]}})

    # --- copies
    case("GET /copies", [D("GET", "/api/v1/copies")], ALL)
    case("GET /copies, Remote Control unreadable", [D("GET", "/api/v1/copies")], {**ALL, "rc_status": {"ok": False, "error": "x"}})
    case("GET /copies, empty", [D("GET", "/api/v1/copies")], {"my_list": {"ok": True}, "copies": {"ok": True}, "copies_git": {"ok": True},
                                                            "rc_status": {"ok": True}})
    case("GET /copies acting", [D("GET", "/api/v1/copies", "alice-all", act_as="pat")], ALL)
    case("GET /copies/web", [D("GET", "/api/v1/copies/web")], ALL)
    case("GET /copies/api (removed)", [D("GET", "/api/v1/copies/api")], ALL)
    case("GET /copies/docs (not cloned)", [D("GET", "/api/v1/copies/docs")], ALL)
    case("GET /copies/nope", [D("GET", "/api/v1/copies/nope")], ALL)
    case("POST /copies bad from", [D("POST", "/api/v1/copies", body=b'{"from": "gitlab", "repo": "o/x"}')])
    case("POST /copies repo empty", [D("POST", "/api/v1/copies", body=b'{"from": "github", "repo": ""}')])
    case("POST /copies repo missing", [D("POST", "/api/v1/copies", body=b'{"from": "github"}')])
    case("POST /copies refused", [D("POST", "/api/v1/copies", body=b'{"from": "github", "repo": "o/x"}')],
         {"project_add": {"ok": False, "error": "that repository isn't on GitHub"}})
    clone_ok = {"project_add": {"ok": True, "name": "x", "repo": "o/x", "branch": "main"},
                "clone": {"ok": True, "output": "Cloning into x..."},
                "copies": [{"ok": True, "copies": {"x": {"clone": {"cloning": True, "phase": "Receiving", "pct": 40}}}},
                           {"ok": True, "copies": {"x": {"clone": {"cloning": True, "phase": "Resolving"}}}},
                           {"ok": True, "copies": {"x": {"exists": True, "ref": "main", "clone": {"done": True, "note": "cloned"}}}}]}
    case("POST /copies: a clone job, followed to done",
         [D("POST", "/api/v1/copies", body=b'{"from": "github", "repo": "o/x", "branch": "", "name": "x"}'),
          D("GET", "/api/v1/jobs/0000000000000001"), D("GET", "/api/v1/jobs/0000000000000001", "sam-all"),
          D("GET", "/api/v1/jobs/0000000000000002")], clone_ok)
    case("POST /copies: clone fails", [D("POST", "/api/v1/copies", body=b'{"from": "catalog", "repo": "o/x"}'),
                                       D("GET", "/api/v1/jobs/0000000000000001")],
         {**clone_ok, "copies": {"ok": True, "copies": {"x": {"clone": {"failed": "Repository not found"}}}}})
    case("POST /copies: clone stops", [D("POST", "/api/v1/copies", body=b'{"from": "list", "repo": "o/x"}'),
                                       D("GET", "/api/v1/jobs/0000000000000001")],
         {**clone_ok, "copies": {"ok": True, "copies": {}}})
    case("POST /copies: the clone op is refused", [D("POST", "/api/v1/copies", body=b'{"from": "github", "repo": "o/x"}'),
                                                   D("GET", "/api/v1/jobs/0000000000000001")],
         {**clone_ok, "clone": {"ok": False, "error": "disk full"}})
    case("POST /copies: the follow hits a bug", [D("POST", "/api/v1/copies", body=b'{"from": "github", "repo": "o/x"}'),
                                                 D("GET", "/api/v1/jobs/0000000000000001")],
         {**clone_ok, "copies": {"ok": True, "copies": {"x": "not a dict"}}})
    case("DELETE /copies/web", [D("DELETE", "/api/v1/copies/web")],
         {"copy_blockers": {"ok": True, "blocked": False}, "copy_remove": {"ok": True, "removed_at": 1800000000,
                                                                           "cleanup": {"delete_on": 1800604800}}})
    case("DELETE /copies/web without cleanup", [D("DELETE", "/api/v1/copies/web")], {"copy_blockers": {"ok": True}})
    blk = {"ok": True, "blocked": True, "git": True, "working": 2, "branches": {"dev": 3, "x": "1"}, "stash": 1,
           "files": ["secret.txt"]}
    case("DELETE /copies/web blocked", [D("DELETE", "/api/v1/copies/web")], {"copy_blockers": blk})
    case("DELETE /copies/web blocked, no git", [D("DELETE", "/api/v1/copies/web")],
         {"copy_blockers": {"ok": True, "blocked": True, "git": False}})
    case("DELETE /copies/web: work appeared", [D("DELETE", "/api/v1/copies/web")],
         {"copy_blockers": [{"ok": True, "blocked": False}, blk], "copy_remove": {"ok": False, "error": "it has work"}})
    case("DELETE /copies/web: refused for another reason", [D("DELETE", "/api/v1/copies/web")],
         {"copy_blockers": {"ok": True, "blocked": False}, "copy_remove": {"ok": False, "error": "no such copy"}})
    case("GET /copies/web/status", [D("GET", "/api/v1/copies/web/status")], {"git_status": GIT_STATUS})
    case("GET /copies/web/branches", [D("GET", "/api/v1/copies/web/branches")],
         {**ALL, "branches": {"ok": True, "repo": "o/web", "default": "main", "branches": ["main", "dev"]}})
    case("GET /copies/web/branches, bare answer", [D("GET", "/api/v1/copies/web/branches")], {**ALL, "branches": {"ok": True}})
    case("GET /copies/nope/branches", [D("GET", "/api/v1/copies/nope/branches")], ALL)
    case("POST /copies/web/branches", [D("POST", "/api/v1/copies/web/branches", body=b'{"branch": "feat", "from": "main"}')],
         {"git_branch": {"ok": True, "branch": "feat"}})
    case("POST /copies/web/branches, bare answer", [D("POST", "/api/v1/copies/web/branches", body=b'{"branch": "feat"}')])
    case("POST /copies/web/branches empty branch", [D("POST", "/api/v1/copies/web/branches", body=b'{"branch": ""}')])
    case("POST /copies/web/branches refused", [D("POST", "/api/v1/copies/web/branches", body=b'{"branch": "x"}')],
         {"git_branch": {"ok": False, "error": "you have uncommitted changes"}})
    case("POST /copies/web/checkout", [D("POST", "/api/v1/copies/web/checkout", body=b'{"branch": "dev"}')],
         {"git_checkout": {"ok": True, "branch": "dev"}})
    case("POST /copies/web/checkout, bare answer", [D("POST", "/api/v1/copies/web/checkout", body=b'{"branch": "dev"}')])
    case("POST /copies/web/checkout empty", [D("POST", "/api/v1/copies/web/checkout", body=b'{"branch": ""}')])
    case("POST /copies/web/pull", [D("POST", "/api/v1/copies/web/pull")],
         {"git_pull": {"ok": True, "branch": "main", "changed": 1, "output": "Fast-forward"}})
    case("POST /copies/web/pull, bare answer", [D("POST", "/api/v1/copies/web/pull")])

    # --- sites
    case("GET /copies/web/site", [D("GET", "/api/v1/copies/web/site")], {"copies": COPIES})
    case("GET /copies/api/site (no note)", [D("GET", "/api/v1/copies/api/site")], {"copies": COPIES})
    case("GET /copies/docs/site (not cloned)", [D("GET", "/api/v1/copies/docs/site")], {"copies": COPIES})
    case("GET /copies/nope/site", [D("GET", "/api/v1/copies/nope/site")], {"copies": COPIES})
    for action in ("start", "stop", "restart", "reload", ""):
        case(f"POST /copies/web/site {action!r}", [D("POST", "/api/v1/copies/web/site", body=json.dumps({"action": action}).encode())],
             {"serve": {"ok": True, "site": "https://web-pat.example.com"}})
    for q in ("", "?lines=", "?lines=1", "?lines=5000", "?lines=5001", "?lines=0", "?lines=-1", "?lines=abc", "?lines=1.5",
              "?lines=007"):
        case(f"GET /copies/web/logs{q}", [D("GET", "/api/v1/copies/web/logs" + q)], {"site_log": {"ok": True, "log": "line\n"}})
    case("POST /copies/web/migrate", [D("POST", "/api/v1/copies/web/migrate")], {"migrate": {"ok": True, "output": "migrated"}})
    case("POST /copies/web/reset confirm wrong", [D("POST", "/api/v1/copies/web/reset", body=b'{"confirm": "api"}')])
    case("POST /copies/web/reset", [D("POST", "/api/v1/copies/web/reset", body=b'{"confirm": "web"}')],
         {"reset": {"ok": True, "started": True, "output": "resetting"}})
    case("GET /copies/web/checks", [D("GET", "/api/v1/copies/web/checks")],
         {"checks": {"ok": True, "checks": [{"name": "lint", "state": "passed"}], "running": False}})
    case("POST /copies/web/checks/run", [D("POST", "/api/v1/copies/web/checks/run"), D("GET", "/api/v1/jobs/0000000000000001")],
         {"checks_run": {"ok": True, "output": "started"}})
    case("POST /copies/web/checks/run one", [D("POST", "/api/v1/copies/web/checks/run", body=b'{"check": "lint"}'),
                                             D("GET", "/api/v1/jobs/0000000000000001")],
         {"checks_run": {"ok": True, "output": "x" * 4100}})
    case("POST /copies/web/checks/run empty check", [D("POST", "/api/v1/copies/web/checks/run", body=b'{"check": ""}')])
    for q in ("", "?since_start=true", "?since_start=1", "?since_start=0", "?since_start=False", "?since_start=yes"):
        case(f"GET /copies/web/errors{q}", [D("GET", "/api/v1/copies/web/errors" + q)],
             {"errors": {"ok": True, "groups": [{"message": "boom", "count": 2}]}})
    case("GET /copies/web/rc", [D("GET", "/api/v1/copies/web/rc")], {"rc_status": RC_STATUS})
    case("GET /copies/stack/rc", [D("GET", "/api/v1/copies/stack/rc")], {"rc_status": RC_STATUS})
    case("GET /copies/nope/rc", [D("GET", "/api/v1/copies/nope/rc")], {"rc_status": RC_STATUS})
    case("GET /remote-control", [D("GET", "/api/v1/remote-control")], {"rc_status": RC_STATUS})
    case("GET /remote-control none", [D("GET", "/api/v1/remote-control")], {"rc_status": {"ok": True}})
    for body in (b'{"on": true}', b'{"on": false}', b'{"on": "yes"}', b'{}'):
        case(f"POST /copies/web/rc {body.decode()}", [D("POST", "/api/v1/copies/web/rc", body=body)],
             {"rc": {"ok": True, "rc": "on"}})

    # --- agents
    case("GET /copies/web/agents", [D("GET", "/api/v1/copies/web/agents")],
         {"agent_list": {"ok": True, "agents": [{"agent": "claude", "installed": 1, "running": True, "quiet_for_seconds": 12},
                                                {"agent": "codex", "installed": True, "running": False}]}})
    case("GET /copies/web/agents none", [D("GET", "/api/v1/copies/web/agents")])
    case("GET /copies/web/agents agents-only token", [D("GET", "/api/v1/copies/web/agents", "pat-agents")])
    for agent, body, ans in [("claude", b'{"action": "start"}', {"ok": True, "started": True}),
                             ("codex", b'{"action": "start"}', {"ok": True}),
                             ("claude", b'{"action": "stop"}', {"ok": True}),
                             ("claude", b'{"action": "pause"}', {"ok": True}),
                             ("gpt", b'{"action": "start"}', {"ok": True}),
                             ("Claude", b'{"action": "start"}', {"ok": True})]:
        case(f"POST /copies/web/agents/{agent} {body.decode()}", [D("POST", f"/api/v1/copies/web/agents/{agent}", body=body)],
             {"agent_start": ans, "agents_close": ans})
    case("POST agents start, read token", [D("POST", "/api/v1/copies/web/agents/claude", "pat-read", body=b'{"action": "start"}')])
    case("POST agents start acting", [D("POST", "/api/v1/copies/web/agents/claude", "alice-all", act_as="pat",
                                        body=b'{"action": "start"}')], {"agent_start": {"ok": True, "started": True}})
    screen = "\x1b[1mhello\x1b[0m\r\n\x1b]0;title\x07world\x07\x1b(B done\tok\x7f"
    for name, body in [("no wait", {"text": "run the tests"}), ("wait", {"text": "run", "wait": 30, "lines": 10}),
                       ("blank text", {"text": "   "}), ("too long", {"text": "x" * 16001}), ("max length", {"text": "x" * 16000}),
                       ("text not a string", {"text": 5}), ("wait as text", {"text": "x", "wait": "5"}),
                       ("wait 601", {"text": "x", "wait": 601}), ("wait -1", {"text": "x", "wait": -1}),
                       ("wait true", {"text": "x", "wait": True}), ("lines 0", {"text": "x", "lines": 0}),
                       ("lines 2001", {"text": "x", "lines": 2001}), ("wait 0 explicit", {"text": "x", "wait": 0}),
                       ("wait null", {"text": "x", "wait": None})]:
        case(f"POST prompt {name}", [D("POST", "/api/v1/copies/web/agents/claude/prompt", body=json.dumps(body).encode())],
             {"agent_prompt": {"ok": True, "quiet": True, "screen": screen}})
    case("POST prompt unknown agent", [D("POST", "/api/v1/copies/web/agents/nope/prompt", body=b'{"text": "x"}')])
    case("POST prompt acting: audited", [D("POST", "/api/v1/copies/web/agents/claude/prompt", "alice-all", act_as="pat",
                                           body=b'{"text": "hi"}')], {"agent_prompt": {"ok": True}})
    for q in ("", "?lines=50", "?lines=0", "?lines=2001", "?lines=abc", "?lines=", "?lines=%2010"):
        case(f"GET screen{q}", [D("GET", "/api/v1/copies/web/agents/claude/screen" + q)],
             {"agent_screen": {"ok": True, "screen": screen, "quiet_for_seconds": 4}})
    case("GET screen unknown agent", [D("GET", "/api/v1/copies/web/agents/nope/screen")])
    case("GET screen bare answer", [D("GET", "/api/v1/copies/web/agents/codex/screen")])
    # --- jobs
    case("GET /jobs/unknown", [D("GET", "/api/v1/jobs/0000000000000001")])
    case("GET /jobs acting: the job is the person's",
         [D("POST", "/api/v1/copies/web/checks/run", "alice-all", act_as="pat"),
          D("GET", "/api/v1/jobs/0000000000000001", "alice-all"),
          D("GET", "/api/v1/jobs/0000000000000001", "alice-all", act_as="pat"),
          D("GET", "/api/v1/jobs/0000000000000001")], {"checks_run": {"ok": True, "output": "ok"}})
    case("job helper crash", [D("POST", "/api/v1/copies/web/checks/run"), D("GET", "/api/v1/jobs/0000000000000001")],
         {"checks_run": {"$raise": "OSError", "message": "socket closed"}})
    return R


# ------------------------------------------------------------------ api_v1_parts: the route modules' helpers
class FakeCtx:
    def __init__(self, answers):
        self.sb = Scripted(answers)

    def helper(self, payload):
        r = self.sb.helper(payload)
        if not isinstance(r, dict):
            raise api_v1.ApiError(503, "unavailable", "not JSON")
        if not r.get("ok", True):
            raise api_v1.ApiError(400, "refused", str(r.get("error") or "refused"))
        return r


def record_api_parts() -> Rec:
    R = Rec("dashboard/api_v1_agents.py, api_v1_copies.py, api_v1_sites.py (helpers)")
    A = R.add
    for k, v in {"api_v1_agents.WAIT_MAX": api_v1_agents.WAIT_MAX, "api_v1_agents.LINES_DEFAULT": api_v1_agents.LINES_DEFAULT,
                 "api_v1_agents.LINES_MAX": api_v1_agents.LINES_MAX, "api_v1_agents.TEXT_MAX": api_v1_agents.TEXT_MAX,
                 "api_v1_agents._ANSI_RE": api_v1_agents._ANSI_RE, "agents.ORDER": api_v1_agents.ag.ORDER,
                 "api_v1_copies.SOURCES": api_v1_copies.SOURCES, "api_v1_sites.ACTIONS": api_v1_sites.ACTIONS,
                 "api_v1_sites.LOG_LINES": api_v1_sites.LOG_LINES, "api_v1_sites.RC_FIELDS": api_v1_sites.RC_FIELDS}.items():
        A(f"const {k}", k, lambda v=v: v)
    for s in ["", None, "plain", "\x1b[31mred\x1b[0m", "\x1b[1;2;3m", "\x1b[?25l\x1b[?25h", "\x1b]0;title\x07after",
              "\x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\", "\x1bMup", "\x1b7save\x1b8", "tab\tnew\nline",
              "cr\r\nbell\x07nul\x00del\x7f", "\x1b[", "\x1b", "\x1b]unterminated", "\x0bv\x0cf", "é ✓ ​",
              "\x1b[38;5;196mx\x1b[48;2;1;2;3my", "\x1b(B\x1b)0"]:
        A(f"strip_ansi {s!r}", "api_v1_agents.strip_ansi", lambda s=s: api_v1_agents.strip_ansi(s), [s])
    for v in [None, "", 0, 5, 600, 601, -1, "5", " 7 ", "abc", "-3", "1.5", True, False, 3.0, "０"]:
        A(f"_int {v!r} wait 0..600", "api_v1_agents._int", lambda v=v: api_v1_agents._int(v, "wait", 0, 600, 0),
          [v, "wait", 0, 600, 0])
    for v in [None, 0, 1, 2000, 2001, "80"]:
        A(f"_int {v!r} lines 1..2000", "api_v1_agents._int", lambda v=v: api_v1_agents._int(v, "lines", 1, 2000, 80),
          [v, "lines", 1, 2000, 80])
    for a in ["claude", "codex", "grok", "agy", "Claude", "", "gpt", None]:
        A(f"_agent {a!r}", "api_v1_agents._agent", lambda a=a: api_v1_agents._agent({} if a is None else {"agent": a}),
          [{} if a is None else {"agent": a}])

    for name, args in [
            ("minimal", ["x", {}, {}, {}, ""]),
            ("full", ["web", {"repo": "o/web", "label": "Web", "branch": "main", "removed_at": 1700000000},
                      {"exists": True, "ref": "dev", "changed": "3", "serve": "active", "site": "https://web-pat.example.com",
                       "clone": {"cloning": True}}, {"branch": "feature", "ahead": 2, "last_commit": {"sha": "abc"}}, "stack"]),
            ("branch from live ref", ["w", {"branch": "main"}, {"ref": "dev"}, {}, ""]),
            ("branch from the list", ["w", {"branch": "main"}, {}, {"branch": ""}, ""]),
            ("nulls", ["w", {}, {"changed": None, "exists": 0}, {"ahead": None, "last_commit": None}, ""])]:
        A(f"_entry {name}", "api_v1_copies._entry", lambda a=args: api_v1_copies._entry(*a), args)
    for b in [{}, {"git": False}, {"working": "2", "branches": {"a": "1", "b": 0}, "stash": None},
              {"git": True, "working": 0, "branches": None, "stash": 3, "files": ["x"]}]:
        A(f"_blockers {b}", "api_v1_copies._blockers", lambda b=b: api_v1_copies._blockers(b), [b])
    for e in [{}, {"on": True, "state": "idle", "name": "x", "kind": "copy", "extra": 1},
              {k: k for k in api_v1_sites.RC_FIELDS}]:
        A(f"_rc_entry {e}", "api_v1_sites._rc_entry", lambda e=e: api_v1_sites._rc_entry(e), [e])
    for name, copies in [
            ("failed", {"x": {"clone": {"failed": "Repository not found"}}}),
            ("cloning with pct", {"x": {"clone": {"cloning": True, "phase": "Receiving", "pct": 40}}}),
            ("cloning pct 0", {"x": {"clone": {"cloning": True, "phase": "Receiving", "pct": 0}}}),
            ("cloning no phase", {"x": {"clone": {"cloning": True}}}),
            ("done", {"x": {"clone": {"done": True, "note": "cloned"}, "ref": "main"}}),
            ("exists without clone state", {"x": {"exists": True}}),
            ("gone", {}), ("not a copy", {"y": {"exists": True}})]:
        def call(copies=copies):
            ctx = FakeCtx({"copies": {"ok": True, "copies": copies}})
            return {"answer": list(api_v1_copies._clone_follow("x")(ctx, {"ok": True})), "calls": ctx.sb.calls}
        A(f"_clone_follow {name}", "api_v1_copies._clone_follow", call, ["x"],
          setup={"helper": {"copies": {"ok": True, "copies": copies}},
                 "note": "the follow function called once: (state, output_tail, result)"})
    return R


# ------------------------------------------------------------------ mcp
def record_mcp() -> Rec:
    R = Rec("dashboard/mcp.py")
    A = R.add
    for k, v in {"PROTOCOL": mcp.PROTOCOL, "PROTOCOLS": mcp.PROTOCOLS, "SERVER_NAME": mcp.SERVER_NAME,
                 "MAX_BODY": mcp.MAX_BODY, "PARSE_ERROR": mcp.PARSE_ERROR, "INVALID_REQUEST": mcp.INVALID_REQUEST,
                 "METHOD_NOT_FOUND": mcp.METHOD_NOT_FOUND, "INVALID_PARAMS": mcp.INVALID_PARAMS,
                 "INTERNAL_ERROR": mcp.INTERNAL_ERROR, "ACT_AS": mcp.ACT_AS, "ACT_AS_SCHEMA": mcp.ACT_AS_SCHEMA,
                 "PATH_PARAMS": mcp.PATH_PARAMS}.items():
        A(f"const {k}", f"mcp.{k}", lambda v=v: v)

    for r in api_v1.routes():
        A(f"_tool {r.method} {r.path}", "mcp._tool", lambda r=r: mcp._tool(r), [route_desc(r)])
        A(f"_arg_names {r.method} {r.path}", "mcp._arg_names", lambda r=r: mcp._arg_names(r), [route_desc(r)])
    synthetic = [
        api_v1.Route("POST", "/t/{name}/branches", "control", "Create a branch", None, "t_create",
                     {"name": ("string", True, "The branch"), "from": ("string", False, ""),
                      "act_as": ("string", False, "clashes with act_as")},
                     {"name": ("integer", False, "query name"), "body_name": ("boolean", True, "")}, ["name"],
                     api_v1.re.compile("^/t/([^/]+)/branches$")),
        api_v1.Route("PUT", "/t/{id}", "read", "  ", None, "t_put", None, None, ["id"], api_v1.re.compile("^/t/([^/]+)$")),
        api_v1.Route("PATCH", "/t", "admin", "Patch", None, "t_patch", {"x": ("weird", False, "")}, None, [],
                     api_v1.re.compile("^/t$")),
    ]
    for r in synthetic:
        A(f"_tool synthetic {r.method} {r.path}", "mcp._tool", lambda r=r: mcp._tool(r), [route_desc(r)])
        A(f"_arg_names synthetic {r.method} {r.path}", "mcp._arg_names", lambda r=r: mcp._arg_names(r), [route_desc(r)])
    for spec in [("string", True, "d"), ("integer",), (), ["boolean", 0, ""], ("weird", True, "x")]:
        A(f"_spec {spec}", "mcp._spec", lambda s=spec: mcp._spec(s), [list(spec)])
        A(f"_schema {spec}", "mcp._schema", lambda s=spec: mcp._schema(s), [list(spec)])
    for arg, value, typ in [("a", "x", "string"), ("a", 5, "string"), ("n", 5, "integer"), ("n", True, "integer"),
                            ("n", 5.0, "integer"), ("b", False, "boolean"), ("b", 0, "boolean"), ("l", [], "array"),
                            ("l", {}, "array"), ("o", {}, "object"), ("o", [], "object"), ("w", 1, "weird"),
                            ("i", "1", "integer")]:
        A(f"_check_type {arg} {value!r} {typ}", "mcp._check_type", lambda a=arg, v=value, t=typ: mcp._check_type(a, v, (t, False, "")),
          [arg, value, [typ, False, ""]])
    for st, payload in [(200, {"a": 1, "é": "ü"}), (200, None), (202, {"job": "x"}), (200, {"acting_as": "pat@example.com", "x": 1}),
                        (404, {"error": {"code": "not_found", "message": "gone"}}),
                        (409, {"error": {"code": "blocked", "message": "busy"}, "blockers": {"git": True}, "acting_as": "pat"}),
                        (500, {}), (400, {"error": "text"}), (403, {"error": {"message": "no code"}}), (400, ["x"]),
                        (200, ["x"]), (400, None)]:
        A(f"_render {st} {payload}", "mcp._render", lambda s=st, p=payload: mcp._render(s, p), [st, payload])

    def case(name, method, headers, body, answers=None):
        def call():
            with api_env(answers) as sb:
                raw = body
                if isinstance(body, dict) and "$bytes_repeat" in body:
                    raw = body["$bytes_repeat"][0].encode() * body["$bytes_repeat"][1]
                elif isinstance(body, dict) and "$bytes_b64" in body:
                    raw = base64.b64decode(body["$bytes_b64"])
                elif isinstance(body, (dict, list)):
                    raw = json.dumps(body).encode()
                elif isinstance(body, str):
                    raw = body.encode()
                st, extra, obj = mcp.handle(method, headers, raw)
                wait_jobs()
                return {"status": st, "headers": extra, "body": obj, "calls": sb.calls, "audits": sb.audits}
        a_body = body if not isinstance(body, (dict, list)) or (isinstance(body, dict) and any(k.startswith("$") for k in body)) \
            else json.dumps(body)
        R.add(name, "mcp.handle", call, [method, headers, a_body], setup=api_setup(answers))

    def rpc(method, params=None, id_=1):
        m = {"jsonrpc": "2.0", "id": id_, "method": method}
        if params is not None:
            m["params"] = params
        return m

    def call_(name, arguments=None, id_=1):
        p = {"name": name}
        if arguments is not None:
            p["arguments"] = arguments
        return rpc("tools/call", p, id_)

    pat, alice = H("pat-all"), H("alice-all")
    case("GET", "GET", pat, None)
    case("DELETE", "DELETE", pat, None)
    case("lower-case post", "post", pat, rpc("ping"))
    case("no method", None, pat, None)
    case("no token", "POST", {}, rpc("ping"))
    case("Basic auth", "POST", {"Authorization": "Basic x"}, rpc("ping"))
    case("bad token", "POST", H("tg_nope"), rpc("ping"))
    case("unknown token", "POST", H(UNKNOWN_TOKEN), rpc("ping"))
    case("expired token", "POST", H("pat-old"), rpc("ping"))
    case("Act-As refused (403, not 401)", "POST", H("alice-all", "bob@example.com"), rpc("ping"))
    case("Act-As by a member (403)", "POST", H("pat-all", "sam"), rpc("ping"))
    case("helper not running", "POST", pat, rpc("ping"), {"api_token_check": {"$raise": "FileNotFoundError"}})
    for v in ("2025-06-18", "2025-03-26", "2024-11-05", ""):
        case(f"MCP-Protocol-Version {v!r}", "POST", {**pat, "MCP-Protocol-Version": v}, rpc("ping"))
    case("body over 1 MB", "POST", pat, {"$bytes_repeat": [" ", (1 << 20) + 1]})
    case("body exactly 1 MB of spaces", "POST", pat, {"$bytes_repeat": [" ", 1 << 20]})
    case("empty body", "POST", pat, "")
    case("not JSON", "POST", pat, "{nope")
    case("not UTF-8", "POST", pat, {"$bytes_b64": base64.b64encode(b"\xff\xfe").decode()})
    case("batch", "POST", pat, [rpc("ping")])
    case("empty batch", "POST", pat, [])
    case("a number", "POST", pat, "5")
    case("a string", "POST", pat, '"x"')
    case("null", "POST", pat, "null")
    case("jsonrpc 1.0", "POST", pat, {"jsonrpc": "1.0", "id": 3, "method": "ping"})
    case("no jsonrpc", "POST", pat, {"id": 3, "method": "ping"})
    case("a response (no method)", "POST", pat, {"jsonrpc": "2.0", "id": 3, "result": {}})
    case("notification", "POST", pat, {"jsonrpc": "2.0", "method": "notifications/initialized"})
    case("notification cancelled", "POST", pat, {"jsonrpc": "2.0", "method": "notifications/cancelled", "params": {"requestId": 1}})
    case("notification with bad params", "POST", pat, {"jsonrpc": "2.0", "method": "x", "params": [1]})
    case("method not a string", "POST", pat, {"jsonrpc": "2.0", "id": 1, "method": 5})
    case("params a list", "POST", pat, {"jsonrpc": "2.0", "id": 1, "method": "ping", "params": [1]})
    case("params null", "POST", pat, {"jsonrpc": "2.0", "id": 1, "method": "ping", "params": None})
    case("id bool", "POST", pat, {"jsonrpc": "2.0", "id": True, "method": "ping"})
    case("id float", "POST", pat, {"jsonrpc": "2.0", "id": 1.5, "method": "ping"})
    case("id null", "POST", pat, {"jsonrpc": "2.0", "id": None, "method": "ping"})
    case("id object", "POST", pat, {"jsonrpc": "2.0", "id": {}, "method": "ping"})
    case("id string", "POST", pat, rpc("ping", id_="abc"))
    case("ping", "POST", pat, rpc("ping"))
    case("ping with params", "POST", pat, rpc("ping", {"x": 1}))
    case("unknown method", "POST", pat, rpc("resources/list"))
    case("initialize", "POST", pat, rpc("initialize", {"protocolVersion": "2025-06-18", "capabilities": {},
                                                       "clientInfo": {"name": "t", "version": "1"}}))
    case("initialize older protocol", "POST", pat, rpc("initialize", {"protocolVersion": "2025-03-26"}))
    case("initialize unknown protocol", "POST", pat, rpc("initialize", {"protocolVersion": "1999-01-01"}))
    case("initialize no params", "POST", pat, rpc("initialize"))
    for label in ("pat-all", "pat-read", "pat-agents", "alice-all"):
        case(f"tools/list {label}", "POST", H(label), rpc("tools/list"))
    case("tools/list acting (Act-As header)", "POST", H("alice-all", "pat"), rpc("tools/list"))
    # tools/call
    case("call whoami", "POST", pat, call_("whoami", {}))
    case("call whoami, no arguments", "POST", pat, call_("whoami"))
    case("call whoami, arguments null", "POST", pat, rpc("tools/call", {"name": "whoami", "arguments": None}))
    case("call without a name", "POST", pat, rpc("tools/call", {"arguments": {}}))
    case("call name not a string", "POST", pat, rpc("tools/call", {"name": 5}))
    case("call arguments a list", "POST", pat, rpc("tools/call", {"name": "whoami", "arguments": []}))
    case("call unknown tool", "POST", pat, call_("nope", {}))
    case("call a tool without the scope", "POST", H("pat-read"), call_("pull", {"name": "web"}))
    case("call unknown argument", "POST", pat, call_("whoami", {"x": 1, "y": 2}))
    case("call missing path argument", "POST", pat, call_("get_copy", {}))
    case("call path argument empty", "POST", pat, call_("get_copy", {"name": ""}))
    case("call path argument not a string", "POST", pat, call_("get_copy", {"name": 5}))
    case("call required body argument missing", "POST", pat, call_("checkout", {"name": "web"}))
    case("call required body argument null", "POST", pat, call_("checkout", {"name": "web", "branch": None}))
    case("call body argument wrong type", "POST", pat, call_("checkout", {"name": "web", "branch": 5}))
    case("call several problems", "POST", pat, call_("prompt_agent", {"agent": 1, "text": 2, "wait": "x", "zz": 0}))
    case("call act_as empty", "POST", alice, call_("whoami", {"act_as": ""}))
    case("call act_as not a string", "POST", alice, call_("whoami", {"act_as": 5}))
    case("call act_as null (ignored)", "POST", alice, call_("whoami", {"act_as": None}))
    case("call act_as pat", "POST", alice, call_("whoami", {"act_as": "pat@example.com"}))
    case("call act_as another admin", "POST", alice, call_("whoami", {"act_as": "bob@example.com"}))
    case("call act_as by a member", "POST", pat, call_("whoami", {"act_as": "sam"}))
    case("call while the request acts as pat", "POST", H("alice-all", "pat"), call_("whoami", {}))
    case("call while the request acts as pat, act_as sam", "POST", H("alice-all", "pat"), call_("whoami", {"act_as": "sam"}))
    case("call while the request acts as pat, act_as pat", "POST", H("alice-all", "pat"),
         call_("whoami", {"act_as": "PAT@example.com"}))
    case("call get_logs lines integer", "POST", pat, call_("get_logs", {"name": "web", "lines": 10}),
         {"site_log": {"ok": True, "log": "a\nb\n"}})
    case("call get_logs lines text", "POST", pat, call_("get_logs", {"name": "web", "lines": "10"}))
    case("call get_logs lines 0", "POST", pat, call_("get_logs", {"name": "web", "lines": 0}))
    case("call get_errors since_start", "POST", pat, call_("get_errors", {"name": "web", "since_start": True}),
         {"errors": {"ok": True, "groups": []}})
    case("call read_agent_screen", "POST", pat, call_("read_agent_screen", {"name": "web", "agent": "claude", "lines": 5}),
         {"agent_screen": {"ok": True, "screen": "\x1b[1mhi\x1b[0m", "quiet_for_seconds": 1}})
    case("call prompt_agent", "POST", pat, call_("prompt_agent", {"name": "web", "agent": "claude", "text": "hi", "wait": 5}),
         {"agent_prompt": {"ok": True, "quiet": False, "screen": "working…"}})
    case("call create_branch", "POST", pat, call_("create_branch", {"name": "web", "branch": "feat", "from": "main"}),
         {"git_branch": {"ok": True, "branch": "feat"}})
    case("call remove_copy blocked", "POST", pat, call_("remove_copy", {"name": "web"}),
         {"copy_blockers": {"ok": True, "blocked": True, "working": 1}})
    case("call remove_copy blocked acting", "POST", alice, call_("remove_copy", {"name": "web", "act_as": "pat"}),
         {"copy_blockers": {"ok": True, "blocked": True, "working": 1}})
    case("call get_copy not found", "POST", pat, call_("get_copy", {"name": "nope"}), ALL)
    case("call list_copies", "POST", pat, call_("list_copies", {}), ALL)
    case("call run_checks: a job", "POST", pat, call_("run_checks", {"name": "web"}), {"checks_run": {"ok": True}})
    case("call get_job", "POST", pat, call_("get_job", {"id": "0000000000000001"}))
    case("call helper refuses", "POST", pat, call_("migrate", {"name": "web"}), {"migrate": {"ok": False, "error": "no migrate command"}})
    case("call helper fails", "POST", pat, call_("migrate", {"name": "web"}), {"migrate": {"$raise": "OSError", "message": "x"}})
    case("call set_remote_control", "POST", pat, call_("set_remote_control", {"name": "web", "on": False}), {"rc": {"ok": True, "rc": "off"}})
    case("call start_stop_agent bad action", "POST", pat, call_("start_stop_agent", {"name": "web", "agent": "claude", "action": "x"}))
    case("call tools/call as a notification", "POST", pat, {"jsonrpc": "2.0", "method": "tools/call", "params": {"name": "whoami"}})
    return R


def main() -> int:
    global RIG
    out = {}
    out["server_pure.json"] = record_server_pure()
    RIG = ServerRig()
    try:
        out["server_http.json"] = record_server_http()
        out["server_auth.json"] = record_server_auth()
    finally:
        RIG.close()
    out["api_v1.json"] = record_api_v1()
    out["api_v1_routes.json"] = record_api_routes()
    out["api_v1_parts.json"] = record_api_parts()
    out["mcp.json"] = record_mcp()
    notes = ("Recorded by record.py with python3.12 under tests/hermetic.py; see record.py's docstring for the "
             "conventions (setup.people/tokens/now, setup.helper, $bytes_b64, $bytes_repeat, job ids, Date dropped).")
    total = 0
    for fname, rec in out.items():
        rec.write(HERE / fname, notes=notes)
        total += len(rec.cases)
        print(f"{fname}: {len(rec.cases)} cases")
    print(f"total: {total}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
