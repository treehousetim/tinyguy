#!/usr/bin/env python3
"""tinyguy dashboard: projects, people's copies, and the access check for the web terminals.

Listens on a Unix socket only the edge Caddy (root) can open, which is the only thing
in front of it:
  GET  /auth          forward_auth target for every dashboard and terminal request
  GET  /api/state     JSON: the person's copies and groups (their list), host load
  GET  /api/catalog   JSON: the catalog (Add repository), with the person's copies of each entry
  GET  /api/whoami    JSON: the tailnet identity Caddy's /auth check resolved
  GET  /api/system    JSON: live system metrics with 5 minutes of history (visualizer)
  GET  /api/reboot    JSON: everyone's notice of a coming restart (lib/tinyguy/reboot.py)
  GET  /plugins/<id>/<version>/panel/...   a turned-on plugin's panel files (PANEL_CSP, panel_csp)
  GET  /plugins/<id>/<version>/files/<copy>/<path>   a file of the person's own copy, read by the
                      plugin's handler as them ([files] serve = true; FILES_CSP)
  GET  /plugins/view/<id>?copy=&panel=   one panel of a plugin, the whole window (plugin-view.html)
  GET  /*             the static page in ./static

Who may use it is decided by Tailscale identity, not a password: /auth asks
tailscaled who owns the connecting tailnet address (`tailscale whois`), then looks
the login up in the user list (lib/tinyguy/users.py). Members get their own account;
admins also the admin pages and the admin terminal; invited people only the welcome
wizard (see PATH_RULES).
/auth tells Caddy who it is in X-Tailnet-User, X-Tinyguy-User (Linux account)
and X-Tinyguy-Role, which it copies onto the request. Standard library only;
Python 3.11+.
"""

from __future__ import annotations

import ipaddress
import json
import logging
import mimetypes
import os
import posixpath
import re
import shutil
import socket
import socketserver
import subprocess
import sys
import threading
import time
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, unquote, urlsplit

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
from tinyguy import cleanup  # noqa: E402
from tinyguy import config as cfg  # noqa: E402
from tinyguy import users as usr  # noqa: E402
from tinyguy import lists  # noqa: E402
from tinyguy import provision  # noqa: E402
from tinyguy import reboot as rb  # noqa: E402
import sysmon  # noqa: E402
import api_v1  # noqa: E402
import api_v1_copies  # noqa: E402,F401  (each module adds its routes to api_v1 when imported)
import api_v1_sites  # noqa: E402,F401
import api_v1_agents  # noqa: E402,F401
import mcp  # noqa: E402

STATIC = Path(__file__).resolve().parent / "static"
# install.sh sets it (/etc/tinyguy/listen.env); `make dashboard` uses loopback TCP for development.
LISTEN = os.environ.get("TINYGUY_DASHBOARD_LISTEN", "unix:/run/tinyguy-dashboard/dashboard.sock")
TAILNET_NETS = [ipaddress.ip_network("100.64.0.0/10"), ipaddress.ip_network("fd7a:115c:a1e0::/48")]
IDENTITY_TTL = 60.0
STATE_TTL = 4.0

log = logging.getLogger("tinyguy-dashboard")


def run(args: list[str], cwd: Path | None = None, timeout: float = 5.0) -> str:
    try:
        r = subprocess.run(args, cwd=cwd, capture_output=True, text=True, timeout=timeout, check=False)
    except (OSError, subprocess.TimeoutExpired):
        return ""
    return r.stdout.strip() if r.returncode == 0 else ""


# ---------------------------------------------------------------- identity ---

class Identity:
    """Maps tailnet addresses to Tailscale logins, with a short cache."""

    def __init__(self, whois=None, owner=None):
        self._whois = whois or self._tailscale_whois
        self._owner = owner or self._tailscale_owner
        self._cache: dict[str, tuple[float, dict | None]] = {}
        self._own: tuple[float, set[str]] | None = None
        self._lock = threading.Lock()

    @staticmethod
    def _tailscale_whois(ip: str) -> dict | None:
        out = run(["tailscale", "whois", "--json", ip])
        if not out:
            return None
        d = json.loads(out)
        return {
            "login": d.get("UserProfile", {}).get("LoginName", ""),
            "name": d.get("UserProfile", {}).get("DisplayName", ""),
            "device": d.get("Node", {}).get("ComputedName", ""),
        }

    @staticmethod
    def _tailscale_owner() -> str:
        out = run(["tailscale", "status", "--json", "--peers=false"])
        if not out:
            return ""
        d = json.loads(out)
        uid = str(d.get("Self", {}).get("UserID", ""))
        return d.get("User", {}).get(uid, {}).get("LoginName", "")

    def owner(self) -> str:
        return self._owner()

    def own_addresses(self) -> set[str]:
        """This machine's tailnet addresses. `tailscale whois` names the machine's
        owner for them, so a connection from the machine itself (any local account)
        must not count as the owner."""
        if self._own is None or time.monotonic() - self._own[0] > 300:
            out = run(["tailscale", "ip"])
            self._own = (time.monotonic(), {str(ipaddress.ip_address(x)) for x in out.split() if x})
        return self._own[1]

    def lookup(self, ip: str) -> dict | None:
        now = time.monotonic()
        with self._lock:
            hit = self._cache.get(ip)
            if hit and now - hit[0] < IDENTITY_TTL:
                return hit[1]
        who = self._whois(ip)
        with self._lock:
            self._cache[ip] = (now, who)
        return who

    def check(self, ip: str) -> tuple[bool, dict | None, str]:
        """Is this a tailnet address Tailscale can name? (Whether that login may come
        in is the user list's to say: Access.decide.)"""
        try:
            addr = ipaddress.ip_address(ip)
        except ValueError:
            return False, None, "no client address"
        if not any(addr in n for n in TAILNET_NETS):
            return False, None, "not a tailnet address"
        who = self.lookup(ip)
        if not who or not who.get("login"):
            return False, None, "tailscale does not know this address"
        return True, who, "ok"


# Which paths each role may open. First match wins.
# "invited" people see only the welcome wizard and what its page needs.
STATIC_ASSET = (".css", ".js", ".svg", ".png", ".ico", ".webmanifest")
PATH_RULES: list[tuple[str, tuple[str, ...]]] = [
    ("/admin", ("admin",)),          # the Users page (/admin), and /admin/system's redirect to /settings
    ("/api/admin", ("admin",)),
    ("/term-admin", ("admin",)),     # the admin terminal (admin_account)
    ("/term-watch", ("admin",)),     # watching someone's terminal (read-only attach)
    ("/api/impersonate", ("admin",)),
    ("/printers", ("admin", "member")),  # the Printers page
    ("/settings", ("admin", "member")),  # Settings: Personal for everyone, the System tabs for admins
    ("/plugins", ("admin", "member")),   # plugins' panel files and copies' files (sandboxed), a panel's own page
    ("/welcome", ("invited", "admin", "member")),
    ("/docs", ("invited", "admin", "member")),        # the documentation (the ☰ menu's only page for invited people)
    ("/api/version", ("invited", "admin", "member")), # the version at the foot of the ☰ menu
    ("/api/welcome", ("invited", "admin", "member")),
    ("/api/whoami", ("invited", "admin", "member")),
]


AUTH_ROUTES = {"dashboard", "term-admin", "term-watch", "term", "site"}
# What /auth answers as X-Tinyguy-Role for the API and MCP: a tailnet device, nobody yet; the
# API token decides who it is (api_v1). The dashboard serves nothing else to it.
API_ROLE = "api"


def is_api_path(path: str) -> bool:
    """/api/v1/... and /mcp, in the form Caddy routes on (canonical_path): /auth and the
    dashboard decide this from the same text."""
    p = canonical_path(path)
    return p in ("/api/v1", "/api/v1/", "/mcp", "/mcp/") or p.startswith(("/api/v1/", "/mcp/"))


def content_length(headers) -> int:
    """Content-Length as a number; -1 when it isn't one (the caller refuses the request)."""
    try:
        return int(headers.get("Content-Length") or 0)
    except ValueError:
        return -1


def canonical_path(raw: str) -> str:
    """The path as Caddy routes it: %-escapes decoded, lower case, // and /./ and /../
    resolved. Every access decision uses this form, so a path spelled /TERM-ADMIN/ or
    /%74erm-admin/ is judged as /term-admin/."""
    # Not urlsplit: it reads a leading // as a host name ("//term-admin/" → host "term-admin").
    p = unquote((raw or "/").split("?", 1)[0].split("#", 1)[0] or "/").lower()
    trailing = p.endswith("/") and p != "/"
    p = posixpath.normpath("/" + p.lstrip("/"))
    p = "/" if p in (".", "//") else p.replace("//", "/")
    return p + "/" if trailing and p != "/" else p


def path_allowed(role: str, path: str) -> bool:
    path = canonical_path(path)
    for prefix, roles in PATH_RULES:
        if path == prefix or path.startswith(prefix + "/") or path.startswith(prefix + "?"):
            return role in roles
    if role == "invited":
        return path.endswith(STATIC_ASSET)
    return role in ("admin", "member")


class Access:
    """Who gets in and as whom: the user list and the machine account, re-read every
    few seconds, so `dev users ...` and config changes apply without a restart."""

    TTL = 3.0

    def __init__(self, identity: Identity, load_config=None, load_registry=None, current_user: str | None = None):
        self.identity = identity
        self._load_config = load_config or cfg.load
        self._load_registry = load_registry or usr.Registry.load
        self._me = current_user or os.environ.get("USER") or ""
        self._at = 0.0
        self._cached: tuple | None = None
        self._lock = threading.Lock()

    def _settings(self) -> tuple[str, "usr.Registry"]:
        with self._lock:
            if self._cached is None or time.monotonic() - self._at > self.TTL:
                try:
                    admin_account = self._load_config().admin_account
                except (cfg.ConfigError, OSError):
                    admin_account = self._me      # the account the dashboard runs as is the machine account
                try:
                    reg = self._load_registry()
                except usr.UsersError as e:
                    log.error("user list unreadable, nobody but the owner gets in: %s", e)
                    reg = usr.Registry([])
                self._cached = (admin_account, reg)
                self._at = time.monotonic()
            return self._cached

    def admin_account(self) -> str:
        return self._settings()[0]

    def decide(self, ip: str, path: str) -> tuple["usr.Access", dict | None, str]:
        """(access, whois, admin_account) for this client and requested path."""
        admin_account, reg = self._settings()
        try:
            if str(ipaddress.ip_address(ip)) in self.identity.own_addresses():
                return usr.Access(False, reason="connections from this machine itself aren't accepted here"), None, admin_account
        except ValueError:
            pass
        ok, who, why = self.identity.check(ip)
        if not ok:
            return usr.Access(False, reason=why), who, admin_account
        acc = usr.decide(who["login"], reg, self.identity.owner(), admin_account)
        if acc.allowed and not path_allowed(acc.role, path):
            acc = usr.Access(False, acc.login, acc.unix, acc.role, f"{acc.role} may not open {path}")
        return acc, who, admin_account


class Hub:
    """Live help between an admin and a person, in memory (a restart ends it all):

    - impersonation: admin login -> the person they're acting as (View as), 1 hour;
    - watches: an admin following one of a person's tmux sessions (view / draw / help);
    - events: what the person's dashboard is told (who's watching, the admin's
      drawings), fetched by long-poll;
    - activity: when the person last used the mouse or keys on a watched terminal,
      which pauses the admin's typing in help mode (QUIET seconds)."""

    IMPERSONATE_TTL = 3600
    WATCH_TTL = 45           # a watch without a heartbeat for this long is over
    QUIET = 2.0              # help mode waits this long after the person's own input

    def __init__(self, clock=time.time):
        self.clock = clock
        self.cond = threading.Condition()
        self.imp: dict[str, dict] = {}
        self.watches: dict[str, dict] = {}
        self.events: list[tuple[int, str, dict]] = []
        self.seq = 1     # never 0: since=0 is a page's first call (answered at once), so a later call never asks for it
        self.activity: dict[tuple[str, str], float] = {}
        # Screen mirror (Watch → Their screen): each person's latest page snapshot, kept only
        # while an admin watches their screen (session "~page"), in memory.
        self.mirror: dict[str, dict] = {}
        # When each login last asked the dashboard anything (an open page asks every few
        # seconds): Reboot now's list of who is working. In memory only.
        self.seen: dict[str, float] = {}

    # -- who has the dashboard open
    def saw(self, login: str) -> None:
        if login:
            with self.cond:
                self.seen[login.lower()] = self.clock()

    def recent(self, within: float = 300.0) -> list[dict]:
        """Logins seen in the last <within> seconds, most recent first, with seconds since."""
        now = self.clock()
        with self.cond:
            items = [(t, k) for k, t in self.seen.items() if now - t <= within]
        return [{"login": k, "ago": int(now - t)} for t, k in sorted(items, reverse=True)]

    # -- impersonation
    def impersonating(self, admin_login: str) -> dict | None:
        with self.cond:
            x = self.imp.get(admin_login.lower())
            if x and x["until"] < self.clock():
                self.imp.pop(admin_login.lower(), None)
                self._emit(x["unix"], self._presence_event(x["unix"]))
                return None
            return x

    def impersonate(self, admin_login: str, target: dict) -> None:
        with self.cond:
            self.imp[admin_login.lower()] = {**target, "admin": admin_login, "until": self.clock() + self.IMPERSONATE_TTL}
            self._emit(target["unix"], self._presence_event(target["unix"]))

    def stop_impersonating(self, admin_login: str) -> dict | None:
        with self.cond:
            x = self.imp.pop(admin_login.lower(), None)
            if x:
                self._emit(x["unix"], self._presence_event(x["unix"]))
            return x

    # -- watches
    def _live(self):
        now = self.clock()
        for wid in [w for w, x in self.watches.items() if now - x["seen"] > self.WATCH_TTL]:
            x = self.watches.pop(wid)
            self._emit(x["unix"], self._presence_event(x["unix"]))

    def start_watch(self, admin_login: str, unix: str, session: str) -> str:
        import secrets
        wid = secrets.token_hex(8)
        with self.cond:
            self._live()
            self.watches[wid] = {"admin": admin_login, "unix": unix, "session": session, "mode": "view",
                                 "seen": self.clock()}
            self._emit(unix, self._presence_event(unix))
        return wid

    def watch(self, wid: str, admin_login: str) -> dict | None:
        with self.cond:
            self._live()
            x = self.watches.get(wid)
            return x if x and x["admin"] == admin_login else None

    def beat(self, wid: str, admin_login: str, mode: str | None = None) -> dict | None:
        with self.cond:
            x = self.watches.get(wid)
            if not x or x["admin"] != admin_login:
                return None
            x["seen"] = self.clock()
            if mode in ("view", "draw", "help") and mode != x["mode"]:
                x["mode"] = mode
                self._emit(x["unix"], self._presence_event(x["unix"]))
            return x

    def stop_watch(self, wid: str, admin_login: str) -> dict | None:
        with self.cond:
            x = self.watches.get(wid)
            if not x or x["admin"] != admin_login:
                return None
            self.watches.pop(wid)
            self._emit(x["unix"], self._presence_event(x["unix"]))
            return x

    # -- what the person sees
    def _presence_event(self, unix: str) -> dict:
        now = self.clock()
        watching = [{"admin": x["admin"], "session": x["session"], "mode": x["mode"]}
                    for x in self.watches.values() if x["unix"] == unix and now - x["seen"] <= self.WATCH_TTL]
        acting = [x["admin"] for x in self.imp.values() if x["unix"] == unix and x["until"] >= now]
        return {"type": "presence", "watching": watching, "acting": acting}

    def presence(self, unix: str) -> dict:
        with self.cond:
            self._live()
            return self._presence_event(unix)

    def _emit(self, unix: str, ev: dict) -> None:
        self.seq += 1
        self.events.append((self.seq, unix, ev))
        del self.events[:-500]
        self.cond.notify_all()

    def draw(self, x: dict, ev: dict) -> None:
        with self.cond:
            self._emit(x["unix"], {**ev, "type": "draw", "session": x["session"], "admin": x["admin"]})

    def poll(self, unix: str, since: int, timeout: float = 25.0) -> tuple[int, list[dict]]:
        """Events for this person after `since` (waits up to `timeout` for one)."""
        end = self.clock() + timeout
        with self.cond:
            while True:
                out = [ev for s, u, ev in self.events if s > since and u == unix]
                left = end - self.clock()
                if out or left <= 0:
                    return self.seq, out
                self.cond.wait(min(left, 5.0))

    # -- screen mirror
    PAGE = "~page"

    def page_watched(self, unix: str) -> bool:
        with self.cond:
            self._live()
            return any(x["unix"] == unix and x["session"] == self.PAGE for x in self.watches.values())

    def page_report(self, unix: str, report: dict) -> bool:
        """The person's page: its view (path, size, scroll, pointer) and, when it changed, its
        HTML. Kept only while someone watches their screen; True if so."""
        if not self.page_watched(unix):
            with self.cond:
                self.mirror.pop(unix, None)
            return False
        with self.cond:
            m = self.mirror.setdefault(unix, {"seq": 0, "html_seq": 0})
            m["seq"] += 1
            for k in ("path", "title", "vw", "vh", "scroll", "pointer"):
                if k in report:
                    m[k] = report[k]
            if isinstance(report.get("html"), str):
                m["html"] = report["html"]
                m["html_seq"] = m["seq"]
            m["at"] = self.clock()
            self.cond.notify_all()
        return True

    def page_read(self, unix: str, since: int, html_since: int, timeout: float = 8.0) -> dict:
        """The latest snapshot after `since` (waits up to `timeout`); the HTML only when it
        changed after `html_since`."""
        end = self.clock() + timeout
        with self.cond:
            while True:
                m = self.mirror.get(unix)
                left = end - self.clock()
                if (m and m["seq"] > since) or left <= 0:
                    break
                self.cond.wait(min(left, 2.0))
            if not m:
                return {"seq": since, "waiting": True}
            out = {k: m.get(k) for k in ("seq", "html_seq", "path", "title", "vw", "vh", "scroll", "pointer", "at")}
            if m.get("html_seq", 0) > html_since:
                out["html"] = m.get("html", "")
            return out

    # -- the person's own input pauses help mode
    def touch(self, unix: str, session: str) -> None:
        with self.cond:
            self.activity[(unix, session)] = self.clock()

    def quiet(self, unix: str, session: str) -> bool:
        with self.cond:
            return self.clock() - self.activity.get((unix, session), 0) >= self.QUIET


SESSION_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,80}$")
# Paths that always use the admin's own identity, also while they act as someone.
REAL_IDENTITY_PATHS = ("/api/impersonate", "/admin", "/api/admin", "/term-admin", "/term-watch")


def has_terminal(unix: str, admin_account: str, getpwnam=None) -> bool:
    """Does this account have a web terminal? The admin account's (tinyguy-term), or a
    person's own (tinyguy-term@<account>): a regular account, uid 1001-1299 (never a
    system account). Caddy finds the terminal's socket from the account name."""
    if not unix:
        return False
    if unix == admin_account:
        return True
    import pwd
    try:
        uid = (getpwnam or pwd.getpwnam)(unix).pw_uid
    except KeyError:
        return False
    return 1000 < uid < 1300


def same_origin(origin: str | None, host: str | None) -> bool:
    """A request with an Origin header must come from this dashboard's own page.

    Stops other web pages open in the same browser from driving the terminal
    (cross-site WebSocket hijacking): the tailnet check alone would let them in,
    since they run on an allowed device.
    """
    if not origin:
        return True  # not a browser cross-origin request (e.g. navigation, curl)
    if not host:
        return False
    return urlsplit(origin).netloc.lower() == host.lower()


# ------------------------------------------------------------------- state ---

# This checkout's version (lib/tinyguy/version.py), worked out once at start: an upgrade
# restarts the dashboard, so it stays right.
from tinyguy import version as _version
VERSION = _version.current()


def host_info() -> dict:
    load = os.getloadavg()
    mem = {}
    try:
        for line in Path("/proc/meminfo").read_text().splitlines():
            k, v = line.split(":", 1)
            mem[k] = int(v.split()[0]) * 1024
    except OSError:
        pass
    du = shutil.disk_usage("/")
    up = float(Path("/proc/uptime").read_text().split()[0]) if Path("/proc/uptime").exists() else 0
    return {
        "hostname": socket.gethostname(),
        "load": [round(x, 2) for x in load],
        "cpus": os.cpu_count(),
        "mem_total": mem.get("MemTotal", 0),
        "mem_available": mem.get("MemAvailable", 0),
        "disk_total": du.total,
        "disk_free": du.free,
        "uptime": int(up),
    }


class ListError(Exception):
    """A person's list couldn't be read; the message is for the page."""


def list_from_helper(login: str) -> lists.PersonalList:
    """<login>'s list, from the account helper (`my_list`)."""
    try:
        resp = provision.request({"op": "my_list", "login": login}, timeout=30)
    except FileNotFoundError:
        raise ListError("user management isn't running here (tinyguy-provision)") from None
    except (OSError, ValueError) as e:
        raise ListError(f"the account helper didn't answer: {e}") from None
    if not resp.get("ok"):
        raise ListError(str(resp.get("error") or "the account helper didn't give your list"))
    return lists.PersonalList.from_dict(resp)


class State:
    """/api/state for each person: built from their list (load_list: the account helper's
    `my_list`), and kept for STATE_TTL per person."""

    def __init__(self, load_list=None):
        self._lock = threading.Lock()
        self._load_list = load_list or list_from_helper
        self._cache: dict[tuple[str, str], tuple[float, dict]] = {}

    def get(self, unix: str, login: str) -> dict:
        key = (unix, login.lower())
        with self._lock:
            now = time.monotonic()
            hit = self._cache.get(key)
            if hit is not None and now - hit[0] <= STATE_TTL:
                return hit[1]
            for k in [k for k, (at, _) in self._cache.items() if now - at > STATE_TTL]:
                del self._cache[k]
            value = self._build(login)
            self._cache[key] = (time.monotonic(), value)
            return value

    def forget(self, login: str) -> None:
        """<login>'s list changed (an add, a remove, a group): their next /api/state is built
        again."""
        with self._lock:
            for k in [k for k in self._cache if k[1] == login.lower()]:
                del self._cache[k]

    def _build(self, login: str) -> dict:
        try:
            c = cfg.load()
        except (cfg.ConfigError, OSError) as e:
            return {"error": f"config: {e}", "projects": [], "sessions": [], "host": host_info()}
        try:
            lst = self._load_list(login)
        except ListError as e:
            return {"error": str(e), "projects": [], "sessions": [], "host": host_info()}
        return build_state(c, lst)


def build_state(c: cfg.Config, lst: lists.PersonalList) -> dict:
    """A person's copies (lst: their list), and the agent terminals they're worked in: one per
    copy, or one per group covering several copies. The dashboard draws them with the
    person's own clones (the account helper's `copies`)."""
    projects = {}
    sweep = cleanup.read_settings()
    for p in lst.copies:
        w = lst.workspace_of(p.name)
        projects[p.name] = {
            "name": p.name,
            "label": p.label,
            "repo": p.repo,
            "github": p.github,
            "branch": p.branch,
            "origin": p.origin,
            "session": w.name if w else p.name,
        }
        if p.removed_at:        # Remove my copy: deleted by cleanup on delete_on (when cleanup is on)
            due = cleanup.delete_on(p.removed_at, sweep)
            projects[p.name].update(removed_at=p.removed_at, delete_on=due if sweep.on else 0,
                                    delete_day=cleanup.day(due) if sweep.on else "")
    cards = []
    for s in lst.sessions:
        members = s.members if isinstance(s, cfg.Workspace) else [s]
        cards.append({
            "name": s.name,
            "label": s.label,
            "workspace": isinstance(s, cfg.Workspace),
            "catalog": s.catalog if isinstance(s, cfg.Workspace) else "",
            "members": [projects[m.name] for m in members],
        })
    return {"generated": int(time.time()), "domain": c.domain, "config": cfg.config_path().name,
            "projects": list(projects.values()), "sessions": cards, "host": host_info()}


# ------------------------------------------------------------------- http ---

SECURITY_HEADERS = {
    "Content-Security-Policy": (
        "default-src 'self'; frame-src 'self'; connect-src 'self'; img-src 'self' data:; "
        "style-src 'self'; script-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"
    ),
    "X-Content-Type-Options": "nosniff",
    "Referrer-Policy": "no-referrer",
    "Cache-Control": "no-store",
}


# A plugin's panel files: a sandboxed document (the `sandbox` directive gives it an opaque
# origin even when opened on its own), only its own scripts and styles, no network.
PANEL_CSP = ("default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; "
             "connect-src 'none'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'; sandbox allow-scripts")
PANEL_TYPES = {".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8",
               ".css": "text/css; charset=utf-8", ".svg": "image/svg+xml", ".png": "image/png",
               ".jpg": "image/jpeg", ".webp": "image/webp", ".json": "application/json"}
PANEL_PATH_RE = re.compile(r"/plugins/([a-z][a-z0-9-]{1,40})/([0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6})/(panel/[A-Za-z0-9._/-]{1,200})")
PANEL_MAX = 5 * 1024 * 1024
GOOGLE_STYLES, GOOGLE_FONTS = "https://fonts.googleapis.com", "https://fonts.gstatic.com"


def panel_csp(files_serve: bool = False, google_fonts: bool = False) -> str:
    """A panel's CSP: PANEL_CSP, and for a plugin with [files] serve = true, frames of this
    origin (the files route); with google_fonts, Google Fonts' stylesheets and fonts."""
    if not files_serve and not google_fonts:
        return PANEL_CSP
    style = "style-src 'self' 'unsafe-inline'" + (f" {GOOGLE_STYLES}" if google_fonts else "")
    out = ["default-src 'none'", "script-src 'self'", style, "img-src 'self' data:"]
    if google_fonts:
        out.append(f"font-src 'self' data: {GOOGLE_FONTS}")
    if files_serve:
        out.append("frame-src 'self'")
    out += ["connect-src 'none'", "frame-ancestors 'self'", "base-uri 'none'", "form-action 'none'", "sandbox allow-scripts"]
    return "; ".join(out)


# A file of a person's copy (the files route): a sandboxed document with an opaque origin,
# its own scripts and styles inline or from this origin, no network. No frame-ancestors: the
# file is framed by a plugin panel, whose sandbox gives it an opaque origin, and a browser
# compares each ancestor's origin with 'self' (which an opaque origin never matches).
def files_csp(google_fonts: bool = False) -> str:
    g_style, g_font = (f" {GOOGLE_STYLES}", f" {GOOGLE_FONTS}") if google_fonts else ("", "")
    return ("default-src 'none'; script-src 'self' 'unsafe-inline'; "
            f"style-src 'self' 'unsafe-inline'{g_style}; font-src 'self' data:{g_font}; "
            "img-src 'self' data: blob:; media-src 'self'; connect-src 'none'; frame-src 'self'; "
            "base-uri 'self'; form-action 'none'; sandbox allow-scripts")


FILES_CSP = files_csp()
FILES_PATH_RE = re.compile(r"/plugins/([a-z][a-z0-9-]{1,40})/([0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6})/files/"
                           r"([A-Za-z0-9][A-Za-z0-9._-]{0,62})/([^?#]{1,3072})")
VIEW_PATH_RE = re.compile(r"/plugins/view/([a-z][a-z0-9-]{1,40})/?")


def files_request(path: str) -> dict | None:
    """What a /plugins/<id>/<version>/files/<copy>/<path> address asks for ({id, version, copy,
    path}, the path %-decoded and checked: plugins.file_rel), or None."""
    from tinyguy import plugins as pl
    m = FILES_PATH_RE.fullmatch(path)
    if not m:
        return None
    try:
        rel = pl.file_rel(unquote(m[4], errors="strict"))
    except UnicodeDecodeError:
        return None
    return {"id": m[1], "version": m[2], "copy": m[3], "path": rel} if rel else None


def plugin_flags(pid: str, version: str, c: "cfg.Config", st: dict, root: Path | None = None) -> tuple[bool, bool] | None:
    """([files] serve, google_fonts) of a turned-on plugin at its installed <version>; None
    for any other."""
    from tinyguy import plugins as pl
    if pid not in pl.on_plugins(c, st) or st["installed"][pid].get("version") != version:
        return None
    try:
        m = pl.installed_manifest(pid, version, root)
    except pl.PluginError:
        return None
    return m.files_serve, m.google_fonts


def requested_plugins(index: dict, st: dict) -> list[str]:
    """The names of the plugins requested and not expired (plugins.json "pending"), for the
    ☰ dot and the upgrade banner."""
    from tinyguy import pluginjob
    names = {r.get("id"): r.get("name") for r in index.get("requests", []) if isinstance(r, dict)}
    return [str(names.get(pid) or pid) for pid, want in sorted(st["pending"].items())
            if isinstance(want, dict) and not pluginjob.expired(want)]


def panel_file(path: str, c: "cfg.Config", st: dict, root: Path | None = None,
               admin: bool = False) -> tuple[Path, str] | None:
    """The file a /plugins/<id>/<version>/panel/... address names, and its type: only of a
    plugin that is on, at its installed version, a plain file (no links on the way), of an
    allowed type. A system-tab panel's page, and every file of a plugin whose panels are all
    system-tab ones, only for <admin>. None for anything else."""
    from tinyguy import plugins as pl
    m = PANEL_PATH_RE.fullmatch(path)
    if not m or m[1] not in pl.on_plugins(c, st) or st["installed"][m[1]].get("version") != m[2]:
        return None
    rel = pl.safe_rel(m[3])
    ctype = PANEL_TYPES.get(Path(m[3]).suffix.lower())
    if rel is None or ctype is None or any(x.startswith(".") for x in rel.parts):
        return None
    if not admin:
        try:
            panels = pl.installed_manifest(m[1], m[2], root).panels
        except pl.PluginError:
            return None
        if all(x.location == "system-tab" for x in panels) or m[3] in {x.page for x in panels if x.location == "system-tab"}:
            return None
    base = pl.plugin_dir(m[1], m[2], root)
    f = base
    for part in rel.parts:
        f = f / part
        if f.is_symlink():
            return None
    try:
        st_ = f.lstat()
    except OSError:
        return None
    import stat as stat_
    if not stat_.S_ISREG(st_.st_mode) or st_.st_size > PANEL_MAX:
        return None
    return f, ctype


# The /docs pages' head and header: the stylesheet, the ☰ menu (nav.js) and the profile button.
DOC_HEAD = (
    "<link rel=stylesheet href=/style.css><script src=/nav.js defer></script>"
    "<body class=page><header class=top>"
    "<button type=button class='icon-btn nav-btn' id=nav-btn aria-label=Menu aria-expanded=false aria-controls=nav-drawer>"
    "<svg viewBox='0 0 24 24' aria-hidden=true><rect x=3 y=4 width=18 height=13 rx=2 />"
    "<path d='M8 21h8M12 17v4M7 9l3 2-3 2M12 13h4'/></svg></button>"
    "<a class=brand href=/ title=Dashboard aria-label='tinyguy: dashboard'><span>tinyguy</span></a>"
    "<div class=who id=who></div></header>"
)


class Handler(BaseHTTPRequestHandler):
    server_version = "tinyguy-dashboard"
    sys_version = ""
    identity: Identity
    access: "Access"
    state: State
    sampler: "sysmon.Sampler | None" = None
    hub: "Hub" = None  # type: ignore[assignment]

    def log_message(self, fmt, *args):  # route through logging, no default stderr spam
        line = re.sub(r"([?&]code=)[^&\s\"]+", r"\1REDACTED", fmt % args)   # invitation codes stay out of the log
        fwd = self.headers.get("X-Forwarded-For", self.client_address[0]) if getattr(self, "headers", None) else "-"
        log.info("%s %s", fwd, line)

    def _send(self, code: int, body: bytes, ctype: str, extra: dict | None = None):
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        for k, v in {**SECURITY_HEADERS, **(extra or {})}.items():
            self.send_header(k, v)
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def _json(self, obj, code: int = 200):
        self._send(code, json.dumps(obj).encode(), "application/json")

    _site_names: tuple[float, str, str] = (0.0, "", "")

    def _is_site_host(self, host: str | None) -> bool:
        """<label>.<domain>, and not the dashboard's name (the config, read once a minute)."""
        t, domain, dash = Handler._site_names
        if time.time() - t > 60:
            try:
                c = cfg.load()
                domain, dash = c.domain.lower(), c.dashboard_fqdn.lower()
            except Exception:                       # noqa: BLE001  (no config: no copy sites)
                domain, dash = "", ""
            Handler._site_names = (time.time(), domain, dash)
        h = (host or "").split(":")[0].lower().rstrip(".")
        return bool(domain) and h.endswith("." + domain) and h != dash and "." not in h[: -len(domain) - 1]

    def _client_ip(self) -> str:
        # Caddy's forward_auth and reverse_proxy set X-Forwarded-For to the real
        # client. Only Caddy can reach this socket, so it is trusted.
        xff = self.headers.get("X-Forwarded-For", "")
        return xff.split(",")[0].strip() if xff else self.client_address[0]

    def do_HEAD(self):
        self.do_GET()

    def do_GET(self):
        path = urlsplit(self.path).path
        if path == "/auth":
            return self._auth()
        if self._api_entry():
            return None
        if path.startswith("/api/") and self.hub is not None:
            self.hub.saw(self._login())
        if path == "/api/state":
            return self._json(self.state.get(self.headers.get("X-Tinyguy-User", ""), self._login()))
        if path == "/api/reboot":            # everyone: a coming restart, for the notice on every page
            try:
                r = cfg.load().reboot
            except (OSError, cfg.ConfigError):
                r = cfg.RebootConfig()
            return self._json({"ok": True, **rb.notice(rb.Where(), r, os.uname().release, time.time())})
        if path == "/api/admin/reboot":      # the Machine tab and Reboot now's dialog (the helper's reboot_get)
            if self.headers.get("X-Tinyguy-Role", "") != "admin":
                return self._json({"ok": False, "error": "admins only"}, 403)
            try:
                resp = provision.request({"op": "reboot_get", **self._actor()}, timeout=60)
            except (OSError, ValueError) as e:
                return self._json({"ok": False, "error": f"the account helper didn't answer: {e}"}, 502)
            if resp.get("ok"):
                resp["dashboard"] = self.hub.recent() if self.hub is not None else []
            return self._json(resp, 200 if resp.get("ok", True) else 400)
        if path == "/api/system":
            if self.sampler is None:
                return self._json({"error": "sampler not running"}, 503)
            return self._json(self.sampler.snapshot())
        if path == "/api/welcome/status":
            return self._helper({"op": "status", "login": self._login()})
        if path == "/api/admin/seed":         # Settings → Machine → Seed files (the helper's seed_list)
            if self.headers.get("X-Tinyguy-Role", "") != "admin":
                return self._json({"ok": False, "error": "admins only"}, 403)
            return self._helper({"op": "seed_list", **self._actor()})
        if path == "/api/admin/users":
            return self._helper({"op": "list", **self._actor()})
        if path == "/api/admin/dns":
            return self._helper({"op": "dns_get", **self._actor()})
        if path == "/api/admin/system":
            return self._helper({"op": "system_get", **self._actor()})
        if path == "/api/admin/mail":
            return self._helper({"op": "mail_status", **self._actor()})
        if path == "/api/admin/dns/job":       # the DNS change being applied (read here: the helper restarts meanwhile)
            from tinyguy import dnsjob
            if self.headers.get("X-Tinyguy-Role", "") != "admin":
                return self._json({"ok": False, "error": "admins only"}, 403)
            return self._json({"ok": True, **dnsjob.read_state()})
        if path == "/api/admin/agents":
            return self._helper({"op": "agents_get", **self._actor()})
        if path == "/api/admin/agents/job":    # the agents being installed (read here, as the DNS job)
            from tinyguy import agentjob
            if self.headers.get("X-Tinyguy-Role", "") != "admin":
                return self._json({"ok": False, "error": "admins only"}, 403)
            return self._json({"ok": True, **agentjob.read_state()})
        if path == "/api/agents":              # the turned-on agents (the agent tabs, the profile menu)
            from tinyguy import agents as ag
            try:
                c = cfg.load()
            except (OSError, cfg.ConfigError) as e:
                return self._json({"ok": False, "error": str(e)}, 500)
            return self._json({"ok": True,
                               "agents": [{"id": a.id, "label": a.label, "remote_control": a.remote_control,
                                           "untested": a.untested} for a in ag.turned_on(c)]})
        if path == "/api/plugins/panels":       # the turned-on plugins' panels (agent tabs, cards, System)
            return self._json(self._panels())
        if path == "/api/admin/plugins":
            return self._helper({"op": "plugins_list", **self._actor()})
        if path == "/api/admin/plugins/job":   # the plugins job (read here, as the agents job)
            from tinyguy import pluginjob
            if self.headers.get("X-Tinyguy-Role", "") != "admin":
                return self._json({"ok": False, "error": "admins only"}, 403)
            return self._json({"ok": True, **pluginjob.read_job()})
        if VIEW_PATH_RE.fullmatch(path):       # one panel, the whole window (plugin-view.js)
            return self._static("/plugin-view.html")
        if FILES_PATH_RE.fullmatch(path):
            return self._copy_file(path)
        if path.startswith("/plugins/"):
            return self._plugin_file(path)
        if path == "/api/agents/status":
            return self._helper({"op": "agents_status", "login": self._login()})
        if path == "/api/agents/signin-link":
            agent = (parse_qs(urlsplit(self.path).query).get("agent") or [""])[0]
            return self._helper({"op": "agents_signin_link", "login": self._login(), "agent": agent})
        if path == "/api/agents/session":
            name = (parse_qs(urlsplit(self.path).query).get("name") or [""])[0]
            return self._helper({"op": "agents_session", "login": self._login(), "name": name})
        if path == "/api/projects/repos":
            return self._helper({"op": "repos", "login": self._login()})
        if path == "/api/catalog":               # the catalog, for Add repository (anyone signed in)
            return self._helper({"op": "catalog", "login": self._login()})
        if path == "/api/admin/catalog":         # Settings → Catalog: every entry, removed ones too
            return self._helper({"op": "catalog_admin", **self._actor()})
        if path == "/api/admin/catalog/give":    # Give…'s dialog: the people, and what of it each has
            q = parse_qs(urlsplit(self.path).query)
            return self._helper({"op": "give_people", **self._actor(), "repo": (q.get("repo") or [""])[0],
                                 "group": (q.get("group") or [""])[0]})
        if path == "/api/projects/copies":
            return self._helper({"op": "copies", "login": self._login()})
        if path == "/api/watch/poll":
            q = parse_qs(urlsplit(self.path).query)
            try:
                since = int((q.get("since") or ["0"])[0])
            except ValueError:
                since = 0
            unix = self.headers.get("X-Tinyguy-User", "")
            if since <= 0:              # first call: where things stand now, at once
                return self._json({"ok": True, "seq": self.hub.seq, "events": [self.hub.presence(unix)]})
            seq, events = self.hub.poll(unix, since)
            return self._json({"ok": True, "seq": seq, "events": events})
        if path == "/api/admin/watch/page":     # Watch → Their screen: the latest snapshot
            q = parse_qs(urlsplit(self.path).query)
            me = self.headers.get("X-Tailnet-User", "")
            x = self.hub.watch(str((q.get("id") or [""])[0]), me)
            if not x or x["session"] != self.hub.PAGE:
                return self._json({"ok": False, "error": "that watch has ended"}, 410)
            try:
                since, hs = int((q.get("since") or ["0"])[0]), int((q.get("html") or ["0"])[0])
            except ValueError:
                since, hs = 0, 0
            return self._json({"ok": True, **self.hub.page_read(x["unix"], since, hs)})
        if path == "/api/admin/watch/sessions":
            unix = (parse_qs(urlsplit(self.path).query).get("unix") or [""])[0]
            return self._helper({"op": "watch_sessions", **self._actor(), "unix": unix})
        if path == "/api/github/list":
            return self._helper({"op": "github_list", "login": self._login(),
                                 "role": self.headers.get("X-Tinyguy-Role", "")})
        if path == "/api/doppler/list":
            return self._helper({"op": "doppler_list", "login": self._login(),
                                 "role": self.headers.get("X-Tinyguy-Role", "")})
        if path == "/api/secrets/list":        # the secrets repositories declare, and which have a value (never values)
            return self._helper({"op": "secrets_list", "login": self._login(),
                                 "role": self.headers.get("X-Tinyguy-Role", "")})
        if path == "/api/upgrade/progress":  # everyone: an upgrade running, and its estimate (nav.js covers the page)
            from tinyguy import upgrade as up
            return self._json({"ok": True, **up.progress()})
        if path == "/api/upgrade/notes":     # admins: the notes of releases start..start+count of /api/upgrade's list
            from tinyguy import upgrade as up
            if self.headers.get("X-Tinyguy-Role", "") != "admin":
                return self._json({"ok": True, "releases": []})
            q = parse_qs(urlsplit(self.path).query)
            try:
                start = max(0, int((q.get("start") or ["0"])[0]))
                count = min(50, max(1, int((q.get("count") or ["5"])[0])))
            except ValueError:
                return self._json({"ok": False, "error": "start and count are numbers"}, 400)
            avail = [r for r in up.read_state().get("available") or [] if isinstance(r, dict)]
            return self._json({"ok": True, "total": len(avail), "releases": [
                {"tag": r.get("tag", ""), "notes": r.get("notes", "")} for r in avail[start:start + count]]})
        if path == "/api/upgrade":           # releases and the last upgrade (admins see it all)
            from tinyguy import agents as ag
            from tinyguy import upgrade as up
            if self.headers.get("X-Tinyguy-Role", "") != "admin":
                return self._json({"ok": True})
            # and the coding agents and plugins with a newer version (the daily check's files)
            from tinyguy import plugins as pl
            index = pl.read_json(pl.INDEX)
            st = dict(up.read_state())
            # without each release's notes: the page asks /api/upgrade/notes when they're opened
            st["available"] = [{k: v for k, v in r.items() if k != "notes"} for r in st.get("available") or []
                               if isinstance(r, dict)]
            return self._json({"ok": True, **st, **up.settings(),
                               "agent_updates": [ag.AGENTS[i].label for i in ag.updates_available(ag.read_versions())],
                               "plugin_updates": [str(u.get("name", "")) for u in index.get("updates", [])
                                                  if isinstance(u, dict)],
                               "plugin_requested": requested_plugins(index, pl.read_state_or_empty())})
        if path == "/api/printers":          # queues and jobs (anyone signed in)
            from tinyguy import printers as pr
            return self._json({"ok": True, "queues": pr.queues(), "jobs": pr.jobs(),
                               "manage": self.headers.get("X-Tinyguy-Role", "") == "admin",
                               "me": self.headers.get("X-Tinyguy-User", "")})
        if path == "/api/printers/discover":
            from tinyguy import printers as pr
            try:
                return self._json({"ok": True, "printers": pr.discover()})
            except pr.PrintError as e:
                return self._json({"ok": False, "error": str(e)}, 500)
        if path == "/api/scanners":
            from tinyguy import printers as pr
            return self._json({"ok": True, "scanners": pr.scanners()})
        if path == "/api/projects/options":
            name = (parse_qs(urlsplit(self.path).query).get("name") or [""])[0]
            return self._helper({"op": "options_get", "login": self._login(), "name": name})
        if path == "/api/projects/checks":
            name = (parse_qs(urlsplit(self.path).query).get("name") or [""])[0]
            return self._helper({"op": "checks", "login": self._login(), "name": name})
        if path == "/api/projects/errors":
            name = (parse_qs(urlsplit(self.path).query).get("name") or [""])[0]
            return self._helper({"op": "errors", "login": self._login(), "name": name})
        if path in self.REMOVE_READS:          # Remove my copy's dialog: what the copy holds, read as its person
            q = {k: v[0] for k, v in parse_qs(urlsplit(self.path).query).items()}
            if self.headers.get("X-Tinyguy-Actor", ""):     # an admin viewing as them: only the person sees it
                return self._json({"ok": False, "error": "Only the copy's own person sees what it holds."}, 403)
            op = self.REMOVE_READS[path]
            return self._helper({"op": op, "login": self._login(), "name": q.get("name", ""), "kind": q.get("kind", ""),
                                 "ref": q.get("ref", ""), "path": q.get("path", "")})
        if path == "/api/admin/cleanup":       # Settings → Machine → Cleanup
            return self._helper({"op": "cleanup_get", **self._actor()})
        if path == "/api/tokens":              # Settings → Personal → API tokens
            if self.headers.get("X-Tinyguy-Actor", ""):
                return self._json({"ok": False, "error": "Only the person themselves sees their API tokens."}, 403)
            return self._helper({"op": "api_tokens", "login": self._login()})
        if path == "/api/ssh/keys":            # Settings → Personal → SSH keys
            return self._helper({"op": "ssh_keys", "login": self._login()})
        if path == "/api/admin/ssh":           # Settings → Machine → SSH for people
            return self._helper({"op": "ssh_get", **self._actor()})
        if path == "/api/projects/recipe":
            repo = (parse_qs(urlsplit(self.path).query).get("repo") or [""])[0]
            return self._helper({"op": "recipe", "login": self._login(), "repo": repo})
        if path == "/api/projects/branches":
            repo = (parse_qs(urlsplit(self.path).query).get("repo") or [""])[0]
            return self._helper({"op": "branches", "login": self._login(), "repo": repo})
        if path in ("/welcome", "/welcome/"):
            return self._static("/welcome.html")
        if path in ("/docs", "/docs/"):
            return self._docs_index()
        m = re.fullmatch(r"/docs/([a-z0-9-]+)/?", path)
        if m:   # /docs/repo-config -> docs/REPO-CONFIG.md (only files in docs/)
            f = cfg.REPO_ROOT / "docs" / f"{m[1].upper()}.md"
            return self._doc(f, self._doc_title(f)) if f.is_file() else self._send(404, b"Not found\n", "text/plain; charset=utf-8")
        if path in ("/admin", "/admin/", "/admin/users"):
            return self._static("/admin.html")
        if path in ("/admin/system", "/admin/system/"):
            # Its tabs are Settings' tabs. The browser keeps the address's #tab across the redirect;
            # without one, Settings opens on Machine (?tab=), as this page did.
            return self._send(302, b"", "text/plain; charset=utf-8", {"Location": "/settings?tab=machine"})
        if path in ("/settings", "/settings/"):
            return self._settings_page()
        if path in ("/printers", "/printers/"):
            return self._static("/printers.html")
        if path == "/api/version":
            return self._json(VERSION)
        if path == "/api/whoami":
            # Set by Caddy from /auth's answer (copy_headers), never from the browser.
            login = self.headers.get("X-Tailnet-User", "")
            return self._json({
                "login": login,
                "name": self._display_name(login),
                "device": self.headers.get("X-Tailnet-Device", ""),
                "user": self.headers.get("X-Tinyguy-User", ""),
                "role": self.headers.get("X-Tinyguy-Role", ""),
                "admin_account": self.access.admin_account(),
                # Set while an admin acts as this person (View as): the admin's own login.
                "actor": self.headers.get("X-Tinyguy-Actor", ""),
            })
        return self._static(path)

    def _panels(self) -> dict:
        """The panels of the turned-on plugins: plugin, name, version, location, label, src
        (its page's address) and badge (an action the dashboard calls for a count). A
        system-tab panel only for admins."""
        from tinyguy import plugins as pl
        try:
            c = cfg.load()
        except (OSError, cfg.ConfigError) as e:
            return {"ok": False, "error": str(e)}
        st, out = pl.read_state_or_empty(), []
        admin = self.headers.get("X-Tinyguy-Role", "") == "admin"
        for pid in pl.on_plugins(c, st):
            version = st["installed"][pid]["version"]
            try:
                m = pl.installed_manifest(pid, version)
            except pl.PluginError:
                continue
            for i, p in enumerate(m.panels):
                if p.location == "system-tab" and not admin:
                    continue
                out.append({"plugin": pid, "name": m.name, "version": version, "location": p.location,
                            "label": p.label, "src": f"/plugins/{pid}/{version}/{p.page}", "badge": p.badge_action,
                            "index": i})
        return {"ok": True, "panels": out}

    def _plugin_file(self, path: str):
        from tinyguy import plugins as pl
        try:
            c, st = cfg.load(), pl.read_state_or_empty()
            found = panel_file(path, c, st, admin=self.headers.get("X-Tinyguy-Role", "") == "admin")
            flags = plugin_flags(path.split("/")[2], path.split("/")[3], c, st) if found else None
        except (OSError, cfg.ConfigError, pl.PluginError):
            found = flags = None
        if found is None or flags is None:
            return self._send(404, b"Not found\n", "text/plain; charset=utf-8")
        f, ctype = found
        # No Cross-Origin-Resource-Policy: the panel's own document has an opaque origin, so
        # same-origin would stop it loading its scripts and styles. PANEL_CSP keeps it sandboxed.
        self._send(200, f.read_bytes(), ctype, {"Content-Security-Policy": panel_csp(*flags)})

    def _copy_file(self, path: str):
        """The files route: the plugin's handler reads the file as the person (the helper's
        plugin_file, which checks the plugin, the version, the copy and the answer), sent as a
        sandboxed document (FILES_CSP). 404 for anything refused."""
        import base64
        from tinyguy import plugins as pl
        want = files_request(path)
        try:
            flags = plugin_flags(want["id"], want["version"], cfg.load(), pl.read_state_or_empty()) if want else None
        except (OSError, cfg.ConfigError, pl.PluginError):
            flags = None
        if flags is None or not flags[0]:
            return self._send(404, b"Not found\n", "text/plain; charset=utf-8")
        actor = self.headers.get("X-Tinyguy-Actor", "")
        if actor:               # an admin acting as this person: on the record
            self._audit(f"as={self._login()} op=plugin_file id={want['id']} copy={want['copy']} by={actor}")
        try:
            r = provision.request({"op": "plugin_file", "login": self._login(), **want}, timeout=60)
        except (OSError, ValueError):
            r = {}
        ctype = pl.file_type(r.get("type")) if r.get("ok") else None
        try:
            body = base64.b64decode(r.get("data") or "", validate=True) if ctype else b""
        except ValueError:
            ctype = None
        if ctype is None or len(body) > pl.MAX_FILE:
            return self._send(404, b"Not found\n", "text/plain; charset=utf-8")
        # No Cross-Origin-Resource-Policy, as for panel files: the panel's document, which loads
        # these, has an opaque origin.
        self._send(200, body, ctype, {"Content-Security-Policy": files_csp(flags[1]),
                                      "Cache-Control": "private, max-age=10"})

    def _display_name(self, login: str) -> str:
        """The person's name for the profile menu: Tailscale's display name for the device
        that is asking (when that device belongs to <login>; not while an admin acts as
        someone), or the name on the user list."""
        if not login:
            return ""
        try:
            who = self.identity.lookup(self._client_ip())
        except (OSError, ValueError):           # tailscale unavailable: the name is optional
            who = None
        if who and who.get("login", "").lower() == login.lower() and who.get("name"):
            return who["name"]
        try:
            u = self.access._settings()[1].by_login(login)
        except (AttributeError, usr.UsersError):
            u = None
        return u.name if u else ""

    # ------------------------------------------------ the account helper
    # Who is asking comes from Caddy, which copied it from /auth's answer and
    # stripped any browser-sent copy; this socket is reachable from Caddy only.
    def _login(self) -> str:
        return self.headers.get("X-Tailnet-User", "")

    def _actor(self) -> dict:
        return {"actor": self._login(), "role": self.headers.get("X-Tinyguy-Role", "")}

    # Operations that may take longer than the helper's usual 15 minutes (a reset loading a
    # large database dump; a cleanup run deleting several copies).
    HELPER_TIMEOUTS = {"reset": 2 * 3600 + 60, "cleanup_run": 2 * 3600 + 60}
    # Changes only the person makes, never an admin viewing the dashboard as them (View as).
    OWN_POSTS = {"/api/ssh/keys/add": "add or remove their SSH keys", "/api/ssh/keys/remove": "add or remove their SSH keys",
                 "/api/tokens/create": "make or revoke their API tokens", "/api/tokens/revoke": "make or revoke their API tokens"}
    REMOVE_READS = {"/api/projects/remove-check": "copy_check", "/api/projects/remove-files": "copy_files",
                    "/api/projects/remove-diff": "copy_diff"}

    def _helper(self, payload: dict):
        actor = self.headers.get("X-Tinyguy-Actor", "")
        if actor:               # an admin acting as this person: on the record
            self._audit(f"as={self._login()} op={payload.get('op')} name={payload.get('name', '')} by={actor}")
        try:
            resp = provision.request(payload, timeout=self.HELPER_TIMEOUTS.get(payload.get("op"), 900))
        except FileNotFoundError:
            return self._json({"ok": False, "error": "user management isn't running here (tinyguy-provision)"}, 503)
        except (OSError, ValueError) as e:
            return self._json({"ok": False, "error": f"the account helper didn't answer: {e}"}, 502)
        if payload.get("op") in self.LIST_OPS and resp.get("ok") and getattr(self, "state", None) is not None:
            self.state.forget(self._login())          # the page's next /api/state shows the change
        if payload.get("op") == "give" and resp.get("ok") and getattr(self, "state", None) is not None:
            for x in resp.get("results") or []:       # each person given something: their next /api/state
                self.state.forget(str(x.get("login", "")))
        return self._json(resp, 200 if resp.get("ok", True) else 400)

    # Operations that change the person's own list.
    LIST_OPS = {"project_add", "project_remove", "group_create", "group_update", "group_remove", "copy_remove",
                "copy_keep", "rc_names"}

    POSTS = {
        "/api/welcome/account": lambda self, b: {"op": "welcome", "login": self._login(), "code": b.get("code", "")},
        "/api/welcome/git": lambda self, b: {"op": "git", "login": self._login(),
                                             "name": b.get("name", ""), "email": b.get("email", "")},
        "/api/welcome/github": lambda self, b: {"op": "github", "login": self._login(), "token": b.get("token", "")},
        # GitHub tokens: a person's own; shared ones (shared: true) are added, rechecked, removed by admins
        "/api/github/add": lambda self, b: {"op": "github_add", **self._actor(), "login": self._login(),
                                            "token": b.get("token", ""), "name": b.get("name", ""),
                                            "shared": bool(b.get("shared"))},
        "/api/github/remove": lambda self, b: {"op": "github_remove", **self._actor(), "login": self._login(),
                                               "id": b.get("id", ""), "shared": bool(b.get("shared"))},
        "/api/github/recheck": lambda self, b: {"op": "github_recheck", **self._actor(), "login": self._login(),
                                                "id": b.get("id", ""), "shared": bool(b.get("shared"))},
        "/api/github/share": lambda self, b: {"op": "github_share", **self._actor(), "login": self._login(),
                                              "id": b.get("id", ""), "shared": bool(b.get("shared"))},
        # Groups: each person's own, of their own copies.
        "/api/groups/create": lambda self, b: {"op": "group_create", "login": self._login(), "label": b.get("label", ""),
                                               "projects": b.get("projects", [])},
        "/api/groups/update": lambda self, b: {"op": "group_update", "login": self._login(),
                                               "name": b.get("name", ""), "label": b.get("label", ""),
                                               "add": b.get("add", ""), "remove": b.get("remove", "")},
        "/api/groups/remove": lambda self, b: {"op": "group_remove", "login": self._login(), "name": b.get("name", "")},
        # The catalog (Settings → Catalog): admins.
        "/api/admin/catalog/add": lambda self, b: {"op": "catalog_add", **self._actor(), "repo": b.get("repo", ""),
                                                   "label": b.get("label", ""), "branch": b.get("branch", "")},
        "/api/admin/catalog/update": lambda self, b: {"op": "catalog_update", **self._actor(), "repo": b.get("repo", ""),
                                                      **{k: b[k] for k in ("label", "branch") if k in b}},
        "/api/admin/catalog/remove": lambda self, b: {"op": "catalog_remove", **self._actor(), "repo": b.get("repo", "")},
        "/api/admin/catalog/groups/create": lambda self, b: {"op": "catalog_group_create", **self._actor(),
                                                             "label": b.get("label", ""), "repos": b.get("repos", [])},
        "/api/admin/catalog/groups/update": lambda self, b: {"op": "catalog_group_update", **self._actor(),
                                                             "name": b.get("name", ""),
                                                             **{k: b[k] for k in ("label", "repos") if k in b}},
        "/api/admin/catalog/groups/remove": lambda self, b: {"op": "catalog_group_remove", **self._actor(),
                                                             "name": b.get("name", "")},
        "/api/admin/catalog/give": lambda self, b: {"op": "give", **self._actor(), "repo": b.get("repo", ""),
                                                    "group": b.get("group", ""), "people": b.get("people", [])},
        # Doppler tokens: their own things (named, owned, private or shared, applied to repositories)
        "/api/doppler/add": lambda self, b: {"op": "doppler_add", "login": self._login(), "name": b.get("name", ""),
                                             "token": b.get("token", ""), "shared": bool(b.get("shared")),
                                             "repos": b.get("repos", [])},
        "/api/doppler/update": lambda self, b: {"op": "doppler_update", "login": self._login(), "id": b.get("id", ""),
                                                **{k: b[k] for k in ("name", "shared", "repos") if k in b}},
        "/api/secrets/set": lambda self, b: {"op": "secrets_set", **self._actor(), "login": self._login(),
                                             "repo": b.get("repo", ""), "name": b.get("name", ""),
                                             "value": b.get("value", ""), "shared": bool(b.get("shared"))},
        "/api/secrets/remove": lambda self, b: {"op": "secrets_remove", **self._actor(), "login": self._login(),
                                                "repo": b.get("repo", ""), "name": b.get("name", ""),
                                                "shared": bool(b.get("shared"))},
        "/api/secrets/share": lambda self, b: {"op": "secrets_share", **self._actor(), "login": self._login(),
                                               "repo": b.get("repo", ""), "name": b.get("name", ""),
                                               "shared": bool(b.get("shared"))},
        "/api/doppler/delete": lambda self, b: {"op": "doppler_delete", **self._actor(), "login": self._login(),
                                                "id": b.get("id", "")},
        "/api/admin/invite": lambda self, b: {"op": "invite", **self._actor(), "login": b.get("login", ""),
                                              "admin": bool(b.get("admin")),
                                              "email": bool(b.get("email"))},
        "/api/admin/role": lambda self, b: {"op": "set_role", **self._actor(), "login": b.get("login", ""),
                                            "new_role": b.get("role", "")},
        "/api/admin/revoke": lambda self, b: {"op": "revoke", **self._actor(), "login": b.get("login", "")},
        # Their list: anyone with an account, as themselves (their own GitHub login).
        "/api/projects/add": lambda self, b: {"op": "project_add", "login": self._login(), "from": b.get("from", ""),
                                              "repo": b.get("repo", ""), "branch": b.get("branch", ""),
                                              "name": b.get("name", ""), "label": b.get("label", "")},
        "/api/projects/remove": lambda self, b: {"op": "project_remove", "login": self._login(), "name": b.get("name", "")},
        "/api/projects/remove-copy": lambda self, b: {"op": "copy_remove", "login": self._login(), "name": b.get("name", "")},
        "/api/projects/keep": lambda self, b: {"op": "copy_keep", "login": self._login(), "name": b.get("name", "")},
        "/api/admin/cleanup/settings": lambda self, b: {"op": "cleanup_settings", **self._actor(), "on": b.get("on"),
                                                        "grace_days": b.get("grace_days")},
        "/api/admin/cleanup/run": lambda self, b: {"op": "cleanup_run", **self._actor()},
        # SSH keys: each person's own (not while an admin views the page as them); admins: the
        # switch, and anyone's key out
        "/api/tokens/create": lambda self, b: {"op": "api_token_create", "login": self._login(), "name": b.get("name", ""),
                                               "scopes": b.get("scopes"), "days": b.get("days")},
        "/api/tokens/revoke": lambda self, b: {"op": "api_token_revoke", "login": self._login(), "id": b.get("id", "")},
        "/api/ssh/keys/add": lambda self, b: {"op": "ssh_key_add", "login": self._login(), "key": b.get("key", "")},
        "/api/ssh/keys/remove": lambda self, b: {"op": "ssh_key_remove", "login": self._login(), "id": b.get("id", "")},
        "/api/admin/ssh/settings": lambda self, b: {"op": "ssh_settings", **self._actor(), "enabled": b.get("enabled")},
        "/api/admin/ssh/remove": lambda self, b: {"op": "ssh_remove", **self._actor(), "account": b.get("account", ""),
                                                  "id": b.get("id", "")},
        "/api/projects/clone": lambda self, b: {"op": "clone", "login": self._login(), "name": b.get("name", "")},
        "/api/projects/repo-check": lambda self, b: {"op": "repo_check", "login": self._login(), "repo": b.get("repo", "")},
        "/api/projects/rc": lambda self, b: {"op": "rc", "login": self._login(), "name": b.get("name", ""),
                                             "on": b.get("on", "")},
        # A Remote Control session's name: the repository prefix (every copy of that repository on
        # the list), this copy's name or a group's prefix. Only the keys in the body change.
        "/api/projects/rc-names": lambda self, b: {"op": "rc_names", "login": self._login(), "name": b.get("name", ""),
                                                   **{k: b[k] for k in ("repo_prefix", "copy_name", "group_prefix")
                                                      if k in b}},
        "/api/projects/rc-names/get": lambda self, b: {"op": "rc_names_get", "login": self._login(),
                                                       "name": b.get("name", "")},
        "/api/projects/serve": lambda self, b: {"op": "serve", "login": self._login(), "name": b.get("name", ""),
                                                "on": b.get("on", "")},
        "/api/projects/migrate": lambda self, b: {"op": "migrate", "login": self._login(), "name": b.get("name", "")},
        "/api/projects/checks": lambda self, b: {"op": "checks_run", "login": self._login(), "name": b.get("name", ""),
                                                 "action": b.get("action", ""), "check": b.get("check", "")},
        "/api/projects/reset": lambda self, b: {"op": "reset", "login": self._login(), "name": b.get("name", "")},
        "/api/admin/seed/remove": lambda self, b: {"op": "seed_remove", **self._actor(), "repo": b.get("repo", ""),
                                                   "name": b.get("name", "")},
        "/api/admin/upgrade": lambda self, b: {"op": "upgrade_start", **self._actor(), "to": b.get("to", "")},
        "/api/admin/upgrade/check": lambda self, b: {"op": "upgrade_check", **self._actor()},
        "/api/admin/upgrade/settings": lambda self, b: {"op": "upgrade_settings", **self._actor(),
                                                        "channel": b.get("channel"), "auto": b.get("auto")},
        "/api/admin/mail/test": lambda self, b: {"op": "mail_test", **self._actor()},
        "/api/admin/reboot/settings": lambda self, b: {"op": "reboot_settings", **self._actor(), "auto": b.get("auto"),
                                                       "day": b.get("day"), "time": b.get("time")},
        "/api/admin/rc-prefix": lambda self, b: {"op": "rc_prefix", **self._actor(), "prefix": b.get("prefix", "")},
        "/api/admin/reboot/now": lambda self, b: {"op": "reboot_now", **self._actor()},
        "/api/admin/reboot/cancel": lambda self, b: {"op": "reboot_cancel", **self._actor(), "undo": bool(b.get("undo"))},
        # DNS provider: the credentials in these bodies go to the helper only; neither this
        # log (request lines) nor the helper's audit log has them.
        "/api/admin/dns/check": lambda self, b: {"op": "dns_check", **self._actor(), "provider": b.get("provider", ""),
                                                 "values": b.get("values", {})},
        "/api/admin/dns/set": lambda self, b: {"op": "dns_set", **self._actor(), "provider": b.get("provider", ""),
                                               "values": b.get("values", {})},
        "/api/admin/dns/apply": lambda self, b: {"op": "dns_apply", **self._actor()},
        "/api/admin/agents/set": lambda self, b: {"op": "agents_set", **self._actor(), "codex": b.get("codex"),
                                                  "grok": b.get("grok"), "agy": b.get("agy"),
                                                  "auto_update": b.get("auto_update")},
        "/api/admin/agents/check": lambda self, b: {"op": "agents_check", **self._actor()},
        "/api/admin/agents/update": lambda self, b: {"op": "agents_update", **self._actor(), "agent": b.get("agent", ""),
                                                     "version": b.get("version", "")},
        "/api/plugins/call": lambda self, b: {"op": "plugin_call", "login": self._login(), "id": b.get("plugin", ""),
                                              "name": b.get("name", ""), "request": b.get("request")},
        "/api/admin/plugins/check": lambda self, b: {"op": "plugins_check", **self._actor()},
        # install and update name the version and the commit the admin was shown (the helper refuses without both)
        "/api/admin/plugins/install": lambda self, b: {"op": "plugins_install", **self._actor(), "id": b.get("id", ""),
                                                       "source": b.get("source", ""), "version": b.get("version", ""),
                                                       "commit": b.get("commit", "")},
        "/api/admin/plugins/update": lambda self, b: {"op": "plugins_update", **self._actor(), "id": b.get("id", ""),
                                                      "version": b.get("version", ""), "commit": b.get("commit", "")},
        "/api/admin/plugins/remove": lambda self, b: {"op": "plugins_remove", **self._actor(), "id": b.get("id", "")},
        "/api/admin/plugins/on": lambda self, b: {"op": "plugins_on", **self._actor(), "id": b.get("id", ""),
                                                  "on": b.get("on")},
        "/api/admin/plugins/settings": lambda self, b: {"op": "plugins_settings", **self._actor(), "id": b.get("id", ""),
                                                        "values": b.get("values")},
        "/api/admin/plugins/sources": lambda self, b: {"op": "plugins_sources", **self._actor(),
                                                       "sources": b.get("sources")},
        "/api/agents/close": lambda self, b: {"op": "agents_close", "login": self._login(), "name": b.get("name", ""),
                                              "agent": b.get("agent", "")},
        "/api/admin/dns/records": lambda self, b: {"op": "dns_records", **self._actor()},
        "/api/admin/printers": lambda self, b: {"op": "printers", **self._actor(), "action": b.get("action", ""),
                                                "name": b.get("name", ""), "uri": b.get("uri", ""),
                                                "default": bool(b.get("default")), "info": b.get("info", ""),
                                                "location": b.get("location", "")},
        "/api/printers/cancel": lambda self, b: {"op": "printers", **self._actor(), "login": self._login(),
                                                 "action": "cancel", "job": b.get("job", "")},
        "/api/projects/option": lambda self, b: {"op": "options_set", "login": self._login(), "name": b.get("name", ""),
                                                 "level": b.get("level", ""), "key": b.get("key", ""),
                                                 "value": b.get("value")},
    }

    # ------------------------------------------------ live help (View as, Watch)
    def _audit(self, text: str) -> None:
        log.info("live-help %s", text)
        subprocess.run(["logger", "-t", "tinyguy-users", "--", text], check=False, timeout=5)

    def _target(self, login_or_unix: str) -> dict | None:
        """An active person, by login or account name."""
        try:
            reg = self.access._load_registry()
        except usr.UsersError:
            return None
        key = login_or_unix.lower()
        u = next((x for x in reg.users if x.status == "active" and key in (x.login.lower(), x.unix)), None)
        return {"login": u.login, "unix": u.unix, "role": u.role} if u else None

    _scan_lock = threading.Lock()

    def _scan(self, body: dict):
        """Scan with a scanner on the network; the file comes straight back (nothing kept)."""
        from tinyguy import printers as pr
        fmt = str(body.get("format", "pdf"))
        if not self._scan_lock.acquire(blocking=False):
            return self._json({"ok": False, "error": "a scan is already running; try again in a moment"}, 409)
        try:
            data = pr.scan(str(body.get("device", "")), str(body.get("mode", "Color")),
                           int(body.get("resolution", 300)), fmt)
        except (pr.PrintError, ValueError) as e:
            return self._json({"ok": False, "error": str(e) or "scan failed"}, 400)
        finally:
            self._scan_lock.release()
        name = time.strftime("scan-%Y%m%d-%H%M%S.") + ("jpg" if fmt == "jpeg" else fmt)
        self._audit(f"scan by={self._login()} {len(data)} bytes")
        return self._send(200, data, pr.FORMATS[fmt], {"Content-Disposition": f'attachment; filename="{name}"'})

    def _local_post(self, path: str, body: dict):
        if path == "/api/scan":
            return self._scan(body)
        me = self._login()
        role = self.headers.get("X-Tinyguy-Role", "")
        unix = self.headers.get("X-Tinyguy-User", "")
        hub = self.hub
        if canonical_path(path).startswith(("/api/admin/", "/api/impersonate/")) and role != "admin" \
                and path != "/api/impersonate/stop":
            return self._json({"ok": False, "error": "admins only"}, 403)
        if path == "/api/impersonate/start":
            if role != "admin":
                return self._json({"ok": False, "error": "admins only"}, 403)
            t = self._target(str(body.get("login", "")))
            if not t:
                return self._json({"ok": False, "error": "no active person with that login"}, 400)
            if t["login"].lower() == me.lower():
                return self._json({"ok": False, "error": "that's you"}, 400)
            if t["role"] == "admin":
                return self._json({"ok": False, "error": f"{t['login']} is an admin. Admins can't view the "
                                                         "dashboard as another admin."}, 403)
            hub.impersonate(me, t)
            self._audit(f"impersonate start login={t['login']} by={me}")
            self._helper_quiet({"op": "watch_notice", "actor": me, "role": "admin", "unix": t["unix"], "session": "",
                                "text": f"{me} is using your account (support)"})
            return self._json({"ok": True, "as": t["login"]})
        if path == "/api/impersonate/stop":
            x = hub.stop_impersonating(me)
            if x:
                self._audit(f"impersonate stop login={x['login']} by={me}")
            return self._json({"ok": True})
        if path == "/api/admin/watch/start":
            t = self._target(str(body.get("unix", "")))
            session = str(body.get("session", ""))
            if not t or not (SESSION_RE.fullmatch(session) or session == hub.PAGE):
                return self._json({"ok": False, "error": "no such person or session"}, 400)
            wid = hub.start_watch(me, t["unix"], session)
            self._audit(f"watch start account={t['unix']} session={session} by={me}")
            if session != hub.PAGE:             # their page shows its own notice
                self._helper_quiet({"op": "watch_notice", "actor": me, "role": "admin", "unix": t["unix"],
                                    "session": session, "text": f"{me} is watching this terminal"})
            return self._json({"ok": True, "id": wid})
        if path in ("/api/admin/watch/beat", "/api/admin/watch/draw", "/api/admin/watch/keys", "/api/admin/watch/stop"):
            wid = str(body.get("id", ""))
            if path.endswith("/stop"):
                x = hub.stop_watch(wid, me)
                if x:
                    self._audit(f"watch stop account={x['unix']} session={x['session']} by={me}")
                    self._helper_quiet({"op": "watch_notice", "actor": me, "role": "admin", "unix": x["unix"],
                                        "session": x["session"], "text": f"{me} stopped watching"})
                return self._json({"ok": True})
            x = hub.beat(wid, me, body.get("mode") if path.endswith("/beat") else None)
            if not x:
                return self._json({"ok": False, "error": "that watch has ended"}, 410)
            if path.endswith("/beat"):
                return self._json({"ok": True, "mode": x["mode"]})
            if path.endswith("/draw"):
                kind = body.get("kind")
                pts = body.get("pts")
                if kind not in ("stroke", "dot") or not isinstance(pts, list) or not 0 < len(pts) <= 400 or not all(
                        isinstance(p, list) and len(p) == 2 and all(isinstance(v, (int, float)) for v in p) for p in pts):
                    return self._json({"ok": False, "error": "bad drawing"}, 400)
                hub.draw(x, {"kind": kind, "pts": [[round(float(a), 2), round(float(b), 2)] for a, b in pts]})
                return self._json({"ok": True})
            # keys: help mode only, and only while the person is quiet
            data = body.get("data")
            if x["mode"] != "help" or not isinstance(data, str) or not 0 < len(data) <= 2000:
                return self._json({"ok": False, "error": "help mode is off"}, 400)
            if not hub.quiet(x["unix"], x["session"]):
                return self._json({"ok": True, "paused": True})
            return self._helper({"op": "watch_keys", "actor": me, "role": "admin", "unix": x["unix"],
                                 "session": x["session"], "data": data, "quiet": Hub.QUIET})
        if path == "/api/watch/page":           # the person's page reports itself (kept only while watched)
            unix = self.headers.get("X-Tinyguy-User", "")
            watched = bool(unix) and hub.page_report(unix, {k: body[k] for k in
                ("path", "title", "vw", "vh", "scroll", "pointer", "html") if k in body})
            return self._json({"ok": True, "watched": watched})
        if path == "/api/watch/activity":
            session = str(body.get("session", ""))
            if SESSION_RE.fullmatch(session) and unix:
                hub.touch(unix, session)
            return self._json({"ok": True})
        return None

    def _helper_quiet(self, payload: dict) -> None:
        try:
            provision.request(payload, timeout=15)
        except (OSError, ValueError):
            pass

    LOCAL_POSTS = ("/api/scan", "/api/watch/page", "/api/impersonate/start", "/api/impersonate/stop", "/api/admin/watch/start", "/api/admin/watch/beat",
                   "/api/admin/watch/draw", "/api/admin/watch/keys", "/api/admin/watch/stop", "/api/watch/activity")

    def _seed_upload(self):
        """POST /api/admin/seed/upload?repo=owner/name&name=file, the file as the body
        (application/octet-stream, with a Content-Length up to provision.SEED_MAX). The body
        goes to the account helper as it arrives, 1 MB at a time (provision.request_stream):
        nothing is kept here, in memory or on disk. Only the helper writes the file."""
        if self.headers.get("X-Tinyguy-Role", "") != "admin":
            self.close_connection = True
            return self._json({"ok": False, "error": "admins only"}, 403)
        if self.headers.get("Content-Type", "") != "application/octet-stream":
            self.close_connection = True
            return self._json({"ok": False, "error": "send the file as application/octet-stream"}, 415)
        if self.headers.get("Transfer-Encoding"):
            self.close_connection = True
            return self._json({"ok": False, "error": "send a Content-Length"}, 411)
        n = content_length(self.headers)
        if not 0 < n <= provision.SEED_MAX:
            self.close_connection = True
            return self._json({"ok": False, "error": f"a seed file is 1 byte to {provision.SEED_MAX // 1024 ** 3} GB"}, 413)
        q = parse_qs(urlsplit(self.path).query)
        payload = {"op": "seed_put", **self._actor(), "repo": (q.get("repo") or [""])[0],
                   "name": (q.get("name") or [""])[0], "size": n}

        class Counted:                      # how much of the body was read
            def __init__(self, f):
                self.f, self.read_bytes = f, 0

            def read(self, k):
                b = self.f.read(k)
                self.read_bytes += len(b)
                return b

        body = Counted(self.rfile)
        self.connection.settimeout(600)     # a browser that stops sending ends the upload
        try:
            resp = provision.request_stream(payload, body, n)
        except FileNotFoundError:
            resp = {"ok": False, "error": "user management isn't running here (tinyguy-provision)"}
        except (OSError, ValueError) as e:
            resp = {"ok": False, "error": f"the upload stopped: {e}"}
        if body.read_bytes < n:             # refused before the end: the rest isn't read
            self.close_connection = True
        return self._json(resp, 200 if resp.get("ok") else 400)

    def do_POST(self):
        path = urlsplit(self.path).path
        if self._api_entry():
            return None
        if self.hub is not None:
            self.hub.saw(self._login())
        if path == "/api/admin/seed/upload":
            return self._seed_upload()
        if path in self.LOCAL_POSTS:
            if not self.headers.get("Content-Type", "").startswith("application/json"):
                return self._json({"ok": False, "error": "send JSON"}, 415)
            n = content_length(self.headers)
            if not 0 < n <= (4 * 1024 * 1024 if path == "/api/watch/page" else 32768):   # a page snapshot is bigger
                return self._json({"ok": False, "error": "request too large or empty"}, 413)
            try:
                body = json.loads(self.rfile.read(n))
                if not isinstance(body, dict):
                    raise ValueError
            except ValueError:
                return self._json({"ok": False, "error": "bad JSON"}, 400)
            return self._local_post(path, body)
        make = self.POSTS.get(path)
        if make is None:
            return self._send(404, b"Not found\n", "text/plain; charset=utf-8")
        if path in self.OWN_POSTS and self.headers.get("X-Tinyguy-Actor", ""):
            return self._json({"ok": False, "error": f"Only the person themselves can {self.OWN_POSTS[path]}."}, 403)
        # JSON only: a cross-site form can't send it (and /auth already refused other origins).
        if not self.headers.get("Content-Type", "").startswith("application/json"):
            return self._json({"ok": False, "error": "send JSON"}, 415)
        n = content_length(self.headers)
        if not 0 < n <= 16384:
            return self._json({"ok": False, "error": "request too large or empty"}, 413)
        try:
            body = json.loads(self.rfile.read(n))
            if not isinstance(body, dict):
                raise ValueError
        except ValueError:
            return self._json({"ok": False, "error": "bad JSON"}, 400)
        return self._helper(make(self, body))

    def _auth(self):
        ip = self._client_ip()
        host = self.headers.get("X-Forwarded-Host") or self.headers.get("Host")
        q_auth = parse_qs(urlsplit(self.path).query)
        route = (q_auth.get("route") or [""])[0]
        # Caddy sets exactly one route on every /auth call; anything else didn't come from it.
        if len(q_auth.get("route") or []) != 1 or route not in AUTH_ROUTES:
            log.warning("refused %s: /auth without a known route (%r)", ip, self.path)
            return self._refuse("Not allowed.\n")
        # A copy site's route is only for copy-site names (<copy>-<person>.<domain>), never the
        # dashboard's.
        if route == "site" and not self._is_site_host(host):
            log.warning("refused %s: route=site for %s", ip, host)
            return self._refuse("Not allowed.\n")
        # Copy sites may call each other from the browser (their own CORS rules apply);
        # the dashboard and terminals accept only their own origin.
        if route != "site" and not same_origin(self.headers.get("Origin"), host):
            log.warning("refused %s: cross-origin request from %s", ip, self.headers.get("Origin"))
            return self._refuse("Cross-origin request refused.\n")
        # The path the browser asked for (Caddy's forward_auth passes it along), in the
        # form Caddy routes on; and, from the terminal routes, which terminal it is.
        path = canonical_path(self.headers.get("X-Forwarded-Uri", "/"))
        if route == "dashboard" and is_api_path(path):
            return self._auth_api(ip)
        if route == "term-admin":
            path = "/term-admin/"
        elif route == "term-watch":
            path = "/term-watch/"
        elif route == "term" and not path.startswith("/term"):
            path = "/term/"
        elif route == "site":               # a copy's site: any set-up person, no page rules
            path = "/"
        acc, who, admin_account = self.access.decide(ip, path)
        if not acc.allowed:
            log.warning("refused %s (%s) %s: %s", ip, acc.login or "?", path, acc.reason)
            msg = f"Not allowed: {acc.reason}.\n"
            if acc.login and acc.reason == "not on this machine's user list":
                msg += f"\nYou're signed in to Tailscale as {acc.login}. Ask an admin to invite that login.\n"
            if acc.role == "invited":       # invited, but not set up yet: only their link opens
                msg = (f"You're invited ({acc.login}), but your account isn't set up yet.\n\n"
                       "Open the link from your invitation: it looks like\n"
                       f"  https://{self.headers.get('Host', 'this-server')}/welcome?code=...\n"
                       "and walks you through the setup. Lost it, or it expired? Ask an admin for a new one.\n")
            return self._refuse(msg)
        headers = {
            "X-Tailnet-User": acc.login,
            "X-Tailnet-Device": (who or {}).get("device", ""),
            "X-Tinyguy-User": acc.unix,
            "X-Tinyguy-Role": acc.role,
        }
        if route == "site":
            if acc.role not in ("admin", "member"):
                return self._refuse("Not allowed.\n")
            return self._send(204, b"", "text/plain", headers)
        uri = urlsplit(self.headers.get("X-Forwarded-Uri", "/"))
        if path.startswith("/term-watch"):
            # Watching someone: their own terminal (ttyd as them), read-only attach only.
            # Exactly one arg, so ttyd can't be handed a second one this check didn't see.
            if uri.query.count("arg=") > 1 or re.search(r"%(3d|26)", uri.query, re.I):
                return self._refuse("Not allowed.\n")
            q = parse_qs(uri.query)
            t = self._target((q.get("u") or [""])[0]) if acc.role == "admin" else None
            arg = (q.get("arg") or [""])[0]
            if not t or not arg.startswith("~watch:"):
                return self._refuse("Not allowed.\n")
            headers["X-Tinyguy-User"] = t["unix"]
            return self._send(204, b"", "text/plain", headers)
        imp = self.hub.impersonating(acc.login) if acc.role == "admin" and self.hub else None
        if imp and not any(path == p or path.startswith(p + "/") for p in REAL_IDENTITY_PATHS):
            # View as: everything else is theirs (their copies, their terminal, their role).
            if not path_allowed(imp["role"], path):
                return self._refuse("Not allowed while viewing as someone.\n")
            headers.update({"X-Tailnet-User": imp["login"], "X-Tinyguy-User": imp["unix"],
                            "X-Tinyguy-Role": imp["role"], "X-Tinyguy-Actor": acc.login})
            acc = usr.Access(True, imp["login"], imp["unix"], imp["role"], "viewing as")
        # /term-admin is admins only (PATH_RULES) and Caddy's route to it is fixed; /term
        # goes to the socket of X-Tinyguy-User's own terminal.
        if path.startswith("/term-admin") and acc.role != "admin":
            return self._refuse("Not allowed.\n")
        if path.startswith("/term") and not path.startswith("/term-admin") \
                and not has_terminal(acc.unix, admin_account):
            return self._refuse("No terminal for this account yet.\n")
        return self._send(204, b"", "text/plain", headers)

    def _auth_api(self, ip: str):
        """/api/v1 and /mcp: a device on the tailnet (tailscale whois knows its address; not this
        machine itself), whoever its login is. No person's identity goes with it: X-Tinyguy-Role
        is API_ROLE, and the dashboard takes the caller from the API token alone."""
        try:
            own = str(ipaddress.ip_address(ip)) in self.identity.own_addresses()
        except ValueError:
            own = False
        if own:
            return self._refuse("Not allowed: connections from this machine itself aren't accepted here.\n")
        ok, who, why = self.identity.check(ip)
        if not ok:
            log.warning("refused %s (API): %s", ip, why)
            return self._refuse(f"Not allowed: {why}.\n")
        return self._send(204, b"", "text/plain", {"X-Tailnet-User": "", "X-Tailnet-Device": (who or {}).get("device", ""),
                                                   "X-Tinyguy-User": "", "X-Tinyguy-Role": API_ROLE})

    # ------------------------------------------------ /api/v1 and /mcp
    def _api_entry(self) -> bool:
        """True when this request was answered here: the API or MCP, or a request /auth let
        through as API_ROLE for anything else (refused)."""
        api = is_api_path(self.path)
        if not api:
            if self.headers.get("X-Tinyguy-Role", "") == API_ROLE:
                self._json({"ok": False, "error": "Not allowed."}, 403)
                return True
            return False
        n = content_length(self.headers)
        if n < 0 or n > (mcp.MAX_BODY if canonical_path(self.path).startswith("/mcp") else api_v1.MAX_BODY):
            self._send_api(413 if n > 0 else 400, {"error": {"code": "bad_request",
                                                             "message": "The request body is too large or its length isn't a number."}})
            self.close_connection = True
            return True
        raw = self.rfile.read(n) if n else b""
        if canonical_path(self.path).startswith("/mcp"):
            status, extra, obj = mcp.handle(self.command, self.headers, raw)
            if obj is None:
                self._send(status, b"", "application/json", extra)
            else:
                self._send(status, json.dumps(obj).encode(), "application/json", extra)
            return True
        if raw and not self.headers.get("Content-Type", "").startswith("application/json"):
            self._send_api(415, {"error": {"code": "bad_request", "message": "Send JSON (Content-Type: application/json)."}})
            return True
        status, obj = api_v1.dispatch(self.command, self.path, self.headers, raw)
        self._send_api(status, obj)
        return True

    def _send_api(self, status: int, obj: dict):
        extra = {"Cache-Control": "no-store"}
        if status == 401:
            extra["WWW-Authenticate"] = 'Bearer realm="tinyguy"'
        self._send(status, json.dumps(obj).encode(), "application/json", extra)

    def do_DELETE(self):
        if not self._api_entry():
            self._send(404, b"Not found\n", "text/plain; charset=utf-8")

    def do_PUT(self):
        self.do_DELETE()

    def do_PATCH(self):
        self.do_DELETE()

    def _refuse(self, text: str):
        """/auth's 403, which Caddy hands to the browser as it is: for a page (a browser asks for
        text/html), a small page a phone shows at a readable size; otherwise the plain text."""
        if "text/html" not in self.headers.get("Accept", ""):
            return self._send(403, text.encode(), "text/plain; charset=utf-8")
        import html as h
        paras = "".join(f"<p>{h.escape(p).replace(chr(10), '<br>')}</p>" for p in text.strip().split("\n\n"))
        page = ("<!doctype html><html lang=en><meta charset=utf-8>"
                "<meta name=viewport content='width=device-width,initial-scale=1'>"
                "<meta name=color-scheme content='light dark'><title>Not allowed · tinyguy</title>"
                f"<main>{paras}</main></html>")
        return self._send(403, page.encode(), "text/html; charset=utf-8")

    @staticmethod
    def _doc_title(f: Path) -> str:
        for line in f.read_text().splitlines():
            if line.startswith("# "):
                return line[2:].replace("`", "").strip()
        return f.stem

    def _docs_index(self):
        """/docs: this Tiny Guy's documentation (docs/*.md), each rendered at /docs/<name>."""
        import html as h
        items = "".join(f"<li><a href='/docs/{f.stem.lower()}'>{h.escape(self._doc_title(f))}</a></li>"
                        for f in sorted((cfg.REPO_ROOT / "docs").glob("*.md")))
        page = (f"<!doctype html><meta charset=utf-8><meta name=viewport content='width=device-width,initial-scale=1,viewport-fit=cover'>"
                f"<meta name=color-scheme content='light dark'><title>Docs · tinyguy</title>{DOC_HEAD}"
                f"<main class='doc'><article class='md'><h1>Documentation</h1>"
                f"<ul>{items}</ul></article></main>")
        return self._send(200, page.encode(), "text/html; charset=utf-8")

    def _doc(self, f: Path, title: str):
        """A Markdown doc from this repository, rendered (lib/tinyguy/markdown.py)."""
        try:
            text = f.read_text()
        except OSError:
            return self._send(404, b"Not found\n", "text/plain; charset=utf-8")
        from tinyguy import markdown
        page = (f"<!doctype html><meta charset=utf-8><meta name=viewport content='width=device-width,initial-scale=1,viewport-fit=cover'>"
                f"<meta name=color-scheme content='light dark'><title>{title} · tinyguy</title>{DOC_HEAD}"
                f"<main class='doc'><article class='md'>{markdown.render(text)}</article></main>")
        return self._send(200, page.encode(), "text/html; charset=utf-8")

    ADMIN_PART = re.compile(rb"<!-- admin -->.*?<!-- /admin -->\n?", re.S)

    def _settings_page(self):
        """settings.html. For anyone but an admin, without its admin parts (each between
        <!-- admin --> and <!-- /admin -->): the tabs, the System tabs' sections and their
        scripts, so a member's page is the Personal section alone."""
        body = (STATIC / "settings.html").read_bytes()
        if self.headers.get("X-Tinyguy-Role", "") != "admin":
            body = self.ADMIN_PART.sub(b"", body)
        self._send(200, body, "text/html; charset=utf-8")

    def _static(self, path: str):
        rel = "index.html" if path in ("", "/") else path.lstrip("/")
        f = (STATIC / rel).resolve()
        if STATIC.resolve() not in f.parents or not f.is_file():
            return self._send(404, b"Not found\n", "text/plain; charset=utf-8")
        if f.name.lower() == "settings.html":    # its admin parts only for admins, whatever the address
            return self._settings_page()
        ctype = mimetypes.guess_type(f.name)[0] or "application/octet-stream"
        if ctype.startswith("text/") or ctype in ("application/javascript",):
            ctype += "; charset=utf-8"
        self._send(200, f.read_bytes(), ctype)


class UnixHTTPServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    """HTTP on a Unix socket: only root (the edge Caddy) and this account can open its
    folder, so no other account on the machine can reach the dashboard except
    through Caddy and /auth. At most MAX_REQUESTS requests at once (long polls hold one
    each); further connections wait for a free slot."""
    daemon_threads = True
    MAX_REQUESTS = 256
    # Connections waiting to be accepted. Python's default is 5: a page load (a dozen files, each
    # with Caddy's /auth check) overflowed it, and Caddy got "resource temporarily unavailable"
    # for whichever file lost (often style.css, so the page showed unstyled).
    request_queue_size = 512

    def __init__(self, *a, **kw):
        self._slots = threading.BoundedSemaphore(self.MAX_REQUESTS)
        super().__init__(*a, **kw)

    def process_request(self, request, client_address):
        self._slots.acquire()
        try:
            super().process_request(request, client_address)
        except Exception:
            self._slots.release()
            raise

    def process_request_thread(self, request, client_address):
        try:
            super().process_request_thread(request, client_address)
        finally:
            self._slots.release()

    def get_request(self):
        sock, _ = super().get_request()
        return sock, ("unix", 0)      # handlers expect a (host, port) client address


def make_server(listen: str, handler) -> socketserver.BaseServer:
    """unix:<path> on a machine; host:port only for development (`make dashboard`)."""
    if listen.startswith("unix:"):
        path = Path(listen[5:])
        if path.exists():
            path.unlink()
        srv = UnixHTTPServer(str(path), handler)
        os.chmod(path, 0o660)
        return srv
    host, port = listen.rsplit(":", 1)
    class TCPServer(ThreadingHTTPServer):
        request_queue_size = 512          # as UnixHTTPServer's
    srv = TCPServer((host, int(port)), handler)
    srv.daemon_threads = True
    return srv


def main() -> int:
    logging.basicConfig(level=logging.INFO, format="%(levelname)s %(message)s")
    Handler.identity = Identity()
    Handler.access = Access(Handler.identity)
    Handler.state = State()
    Handler.hub = Hub()
    Handler.sampler = sysmon.Sampler()
    Handler.sampler.start()
    srv = make_server(LISTEN, Handler)
    log.info("listening on %s", LISTEN)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass
    return 0


if __name__ == "__main__":
    sys.exit(main())
