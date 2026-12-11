#!/usr/bin/env python3.12
"""Record golden fixtures for lib/tinyguy/provision.py: the root helper's op_* operations,
called through Helper.handle() in dry-run mode, the way the tests build the helper.

Run from anywhere:  python3.12 testdata/golden/helper-ops/record.py
Writes one JSON file per op group beside this script, plus skipped.json (the cases that
reached the system and were left out).

The world every case starts from (rebuilt before each case; "<DIR>" is its folder):
- <DIR>/m.toml: domain example.com, users on, admin_account "tinyguy", [upgrade] channel
  "release", [dns] provider "digitalocean". The helper: Helper(load_config=cfg.load(m.toml,
  catalog_d=<DIR>/catalog.d), registry_path=<DIR>/users.json, lists_dir=<DIR>/lists,
  catalog_d=<DIR>/catalog.d, dry_run=True, dns_files={config: m.toml, env: dns.env, legacy:
  do.env, state: dns-apply.json, mail_env: mail.env, agents_state, agents_versions}).
- users.json: alice@example.com (alice, admin, active), pat@example.com (pat, member,
  active), bob@example.com (bob, member, active), sam@example.com (sam, member, invited,
  no code). created = 1765000000.
- The catalog: example-org/web ("Web app") and example-org/api ("API", branch "main").
- pat's list: copies web (example-org/web, label "Web app") and api (example-org/api), and
  group "team" (label "Team") holding both. alice's and bob's lists: empty.
- Homes: <DIR>/home-<account> (pwd.getpwnam and Helper._home answer these, uids alice
  1001, pat 1002, bob 1003, tinyguy 1000, sam 1004); pat's ~/projects/web and
  ~/projects/api each hold a .git folder.
- Every TINYGUY_* path (tests/hermetic.py) is inside <DIR> too.

Who sends the request ("who" in each case's name; merged into the request):
  anon    {}
  member  {"actor": "pat@example.com", "role": "member", "login": "pat@example.com"}
  admin   {"actor": "alice@example.com", "role": "admin", "login": "alice@example.com"}
  invited {"actor": "sam@example.com", "role": "invited", "login": "sam@example.com"}
  stranger{"actor": "nobody@example.com", "role": "member", "login": "nobody@example.com"}

Sandbox (as the tests do, and stricter):
- run_as runs the u_* function in this process, arguments and result through JSON (the
  tests' inline_run_as). audit() does nothing. time.time() is 1765000000, time.sleep does
  nothing, TZ=UTC. socket.gethostname() is "tinyguy". shutil.disk_usage() is 500 GiB total,
  400 used, 100 free. Restarts use the tests' FakeMachine (tests/test_reboot.py) in
  <DIR>/machine-root, dry_run on.
- secrets.token_hex(n) is the case's counter (1, 2, ...) as 2n hex digits;
  secrets.token_urlsafe(n) is base64url (no padding) of n bytes, each the counter's low
  byte; token_bytes(n) likewise.
- Anything that would reach the machine raises Blocked: as_user, subprocess, sockets,
  urllib, threads, os.chown/setuid, and (through an audit hook) any file opened, made or
  removed outside <DIR>, the repository and Python's own folders. A case that set off
  Blocked (even when the code caught it) is not recorded; skipped.json lists it.
- The recorder never runs as root (os.geteuid() != 0), so the code's root-only branches
  don't run.

Each case: {"name", "fn": "Helper.handle", "op", "args": [request], "kwargs": {},
"result": <JSON> | "error": {"type", "message"}, "files_changed": {path: text | null}}.
files_changed: files under <DIR> that the op wrote, changed (text) or removed (null),
relative to <DIR>, log/lock files left out. Strings in results and errors have the folder
replaced by "<DIR>". Requests are generated: for every op, every "who", the op's request
keys (read from its source and the helpers it hands req to) at their first ("good") value,
then each key in turn at each of its other values. Cases with the same outcome as an earlier
case of the same op and who are left out (only distinct behavior is kept), at most
MAX_PER_OP per op.
"""

from __future__ import annotations

import base64
import builtins
import inspect
import json
import os
import re
import shutil
import signal
import socket
import subprocess
import sys
import threading
import time
import urllib.request
from pathlib import Path
from unittest import mock

sys.dont_write_bytecode = True     # leave no .pyc files in tests/ or lib/
HERE = Path(__file__).resolve().parent
REPO = HERE.parents[2]
sys.path.insert(0, str(REPO / "lib"))
sys.path.insert(0, str(REPO / "tests"))
os.environ["TZ"] = "UTC"
time.tzset()
import hermetic  # noqa: E402  (every TINYGUY_* path into a temporary folder)

os.environ["TINYGUY_SECRETS_DIR"] = str(hermetic.TMP / "secrets")   # hermetic.py leaves this one out
os.environ["TINYGUY_CHECKS"] = str(hermetic.TMP / "checks")

from tinyguy import config as cfg  # noqa: E402
from tinyguy import lists  # noqa: E402
from tinyguy import provision  # noqa: E402
from tinyguy import users as usr  # noqa: E402
from test_reboot import FakeMachine  # noqa: E402  (the tests' machine: GRUB, kernels, clock in a folder)

# import lazily-imported modules now, before the sandbox is up
import shlex, tomllib, hashlib, email.message, email.utils, smtplib, ipaddress, datetime, zoneinfo, difflib, fnmatch, glob, tempfile, uuid, functools, mimetypes, http.client, urllib.parse, ssl, fcntl, pwd, grp, stat, csv, io, textwrap, string, copy, contextlib, dataclasses  # noqa: E401,E402,F401
for _m in ("tinyguy.serve", "tinyguy.agents", "tinyguy.plugins", "tinyguy.pluginstore", "tinyguy.pluginjob",
           "tinyguy.pluginapply", "tinyguy.dnsprovider", "tinyguy.dnsjob", "tinyguy.mail", "tinyguy.reboot",
           "tinyguy.cleanup", "tinyguy.sshkeys", "tinyguy.apitokens", "tinyguy.copygit", "tinyguy.remotecontrol",
           "tinyguy.foldertrust", "tinyguy.agentjob", "tinyguy.version", "tinyguy.checks", "tinyguy.errors",
           "tinyguy.doppler", "tinyguy.secrets", "tinyguy.printers", "tinyguy.watch", "tinyguy.seed", "tinyguy.options",
           "tinyguy.recipe", "tinyguy.upgrade", "tinyguy.github", "tinyguy.gh"):
    try:
        __import__(_m)
    except ImportError:
        pass

NOW = 1765000000
DIR = hermetic.TMP
MAX_PER_OP = 60
CONF = ('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n\n'
        '[upgrade]\nchannel = "release"\n\n[dns]\nprovider = "digitalocean"\n')
UIDS = {"tinyguy": 1000, "alice": 1001, "pat": 1002, "bob": 1003, "sam": 1004}
WHO = {
    "anon": {},
    "member": {"actor": "pat@example.com", "role": "member", "login": "pat@example.com"},
    "admin": {"actor": "alice@example.com", "role": "admin", "login": "alice@example.com"},
    "invited": {"actor": "sam@example.com", "role": "invited", "login": "sam@example.com"},
    "stranger": {"actor": "nobody@example.com", "role": "member", "login": "nobody@example.com"},
}
IDENTITY_KEYS = {"actor", "role", "login"}
SSH_KEY = "ssh-ed25519 " + base64.b64encode(b"\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + bytes(range(32))).decode() + " pat@laptop"
GH_TOKEN = "ghp_" + "A1b2C3d4E5" * 4
DP_TOKEN = "dp.pt." + "abcdefghij" * 4

# Each request key's values: the first is the "good" one used while another key varies.
VALUES = {
    "name": ["web", "", "nope", "../etc", "team", "Web App!", 5],
    "repo": ["example-org/web", "", "bad repo", "other/app", "Example-Org/Web", "example-org/api", 7],
    "branch": ["main", "", "feature/x", "bad..branch", "-x", "a b"],
    "label": ["Web app", "", "x" * 100, "<b>", "Team\x01", 3],
    "code": ["wrong", ""],
    "agent": ["claude", "codex", "grok", "agy", "nope", ""],
    "version": ["", "1.2.3", "latest", "bad version!"],
    "text": ["hello", "", "x" * 5000],
    "wait": [0, 5, -1, "x", 10000],
    "lines": [80, 0, 100000, "x", -5],
    "on": [True, False, "yes", None],
    "source": ["https://example.com/plugins.git", "", "file:///nope", "bad"],
    "sources": [["https://example.com/plugins.git"], [], "x", ["bad"]],
    "values": [{}, {"x": 1}, "bad"],
    "request": [{}, "bad", {"path": "/x"}],
    "copy": ["web", "", "nope"],
    "path": ["README.md", "", "../x", "/etc/passwd"],
    "email": ["pat@example.com", "bad", "", True, False],
    "projects": [["web", "api"], [], "web", ["nope"], ["web"]],
    "add": [["web"], [], ["nope"], "x"],
    "remove": [["api"], [], ["nope"], "x"],
    "to": ["", "v1.0.0", "main", "bad tag!"],
    "auto": [True, False, "x"],
    "channel": ["release", "main", "nope", ""],
    "day": ["sun", "mon", "x", ""],
    "time": ["03:00", "25:00", "x", ""],
    "undo": [False, True],
    "id": ["", "abcdef012345", "x", "web"],
    "shared": [False, True, "x"],
    "token": ["", GH_TOKEN, DP_TOKEN, "bad"],
    "repos": [["example-org/web"], [], "x", ["bad repo"], ["example-org/web", "example-org/api"]],
    "people": [{"pat@example.com": ["example-org/web"]}, {}, "x", {"nobody@example.com": ["example-org/web"]},
               {"pat@example.com": ["bad repo"]}, [{"login": "pat@example.com", "repos": ["example-org/web"]}]],
    "from": ["", "web", "main", "nope"],
    "since_start": [False, True],
    "action": ["", "run", "x", "add", "remove", "default", "cancel", "list"],
    "check": ["", "x"],
    "session": ["", "x", "pat-web"],
    "data": ["", "x", "\x1b[A"],
    "quiet": [False, True],
    "key": ["", "x", SSH_KEY, "ssh-rsa bad"],
    "level": ["copy", "project", "x", ""],
    "value": ["", "x", "on", True],
    "admin": [False, True],
    "new_role": ["admin", "member", "x", ""],
    "act_as": ["", "pat"],
    "what": ["", "read", "x"],
    "days": [30, 0, -1, 366, "x"],
    "scopes": [["read"], [], ["x"], "x", ["read", "write"]],
    "enabled": [True, False, "x"],
    "account": ["pat", "nope", ""],
    "grace_days": [7, 0, -1, 1000, "x"],
    "scheduled": [False, True],
    "default": [False, True],
    "info": ["", "Office"],
    "job": ["", "1"],
    "location": ["", "Office"],
    "uri": ["", "ipp://printer.example.com/ipp/print", "bad"],
    "kind": ["working", "commit", "stash", "x", ""],
    "commit": ["", "abc1234", "x"],
    "ref": ["", "stash@{0}", "HEAD"],
    "group": ["", "team", "nope"],
    "provider": ["digitalocean", "cloudflare", "manual", "x", ""],
    "size": [100, 0, -1, 6 * 1024 ** 3, "x"],
    "unix": ["pat", "nope", ""],
}
SKIP_KEYS = {"_peer_uid"}


# ------------------------------------------------------------------ sandbox
class Blocked(Exception):
    pass


STATE = {"active": False, "blocked": [], "counter": 0}
ALLOW = [str(DIR), str(REPO), "/nonexistent", sys.prefix, sys.base_prefix, sys.exec_prefix, os.path.dirname(os.__file__), "/dev/null"]
ALLOW = [os.path.realpath(p) for p in ALLOW] + ALLOW
WRITE_EVENTS = {"os.remove", "os.rename", "os.mkdir", "os.rmdir", "os.chmod", "os.symlink", "os.link",
                "os.truncate", "shutil.rmtree", "shutil.copyfile", "shutil.move", "os.utime"}
BLOCK_EVENTS = {"subprocess.Popen", "os.system", "os.exec", "os.posix_spawn", "os.spawn", "os.fork",
                "socket.connect", "socket.bind", "socket.getaddrinfo", "urllib.Request", "os.chown", "os.kill",
                "os.setuid", "os.putenv"}


def _allowed(p) -> bool:
    if isinstance(p, int):
        return True
    if isinstance(p, bytes):
        p = p.decode(errors="replace")
    p = os.fspath(p)
    if not os.path.isabs(p):
        p = os.path.join(os.getcwd(), p)
    rp = os.path.realpath(p)
    return any(rp == a or rp.startswith(a.rstrip("/") + "/") or p.startswith(a.rstrip("/") + "/") for a in ALLOW)


def _block(why: str):
    STATE["blocked"].append(why)
    raise Blocked(why)


def _hook(event, args):
    if not STATE["active"]:
        return
    if event in BLOCK_EVENTS:
        _block(f"{event} {str(args)[:120]}")
    if event == "open":
        path = args[0]
        if path is not None and not _allowed(path):
            _block(f"open {path}")
    elif event in WRITE_EVENTS or event in ("os.listdir", "os.scandir"):
        for a in args[:2]:
            if isinstance(a, (str, bytes, os.PathLike)) and not _allowed(a):
                _block(f"{event} {a}")


sys.addaudithook(_hook)


class FakePw:
    def __init__(self, unix):
        self.pw_name = unix
        self.pw_uid = UIDS[unix]
        self.pw_gid = UIDS[unix]
        self.pw_dir = str(DIR / f"home-{unix}")
        self.pw_shell = "/bin/bash"
        self.pw_gecos = ""
        self.pw_passwd = "x"


def fake_getpwnam(unix):
    if unix in UIDS:
        return FakePw(unix)
    raise KeyError(f"getpwnam(): name not found: '{unix}'")


def fake_getpwuid(uid):
    for k, v in UIDS.items():
        if v == uid:
            return FakePw(k)
    raise KeyError(f"getpwuid(): uid not found: {uid}")


def inline_run_as(unix, fn, *args, timeout=120):
    fake_getpwnam(unix)
    provision._fn_ref(fn)
    return json.loads(json.dumps(fn(*json.loads(json.dumps(list(args))))))


def _count() -> int:
    STATE["counter"] += 1
    return STATE["counter"]


def token_hex(n=32):
    return f"{_count():0{2 * n}x}"[-2 * n:]


def token_bytes(n=32):
    return bytes([_count() & 0xFF]) * n


def token_urlsafe(n=32):
    return base64.urlsafe_b64encode(token_bytes(n)).rstrip(b"=").decode()


def blocker(name):
    def f(*a, **kw):
        _block(name)
    return f


class Timeout(Exception):
    pass


def _alarm(signum, frame):
    raise Timeout()


def patches():
    return [
        mock.patch.object(provision, "audit"),
        mock.patch.object(provision, "run_as", side_effect=inline_run_as),
        mock.patch.object(provision, "as_user", side_effect=blocker("as_user")),
        mock.patch.object(provision.Helper, "_home", staticmethod(lambda u: DIR / f"home-{u if isinstance(u, str) else u.unix}")),
        mock.patch("pwd.getpwnam", side_effect=fake_getpwnam),
        mock.patch("pwd.getpwuid", side_effect=fake_getpwuid),
        mock.patch("time.time", return_value=float(NOW)),
        mock.patch("time.sleep", return_value=None),
        mock.patch("socket.gethostname", return_value="tinyguy"),
        mock.patch("secrets.token_hex", side_effect=token_hex),
        mock.patch("secrets.token_bytes", side_effect=token_bytes),
        mock.patch("secrets.token_urlsafe", side_effect=token_urlsafe),
        mock.patch("subprocess.run", side_effect=blocker("subprocess.run")),
        mock.patch("subprocess.Popen", side_effect=blocker("subprocess.Popen")),
        mock.patch("subprocess.check_output", side_effect=blocker("subprocess.check_output")),
        mock.patch("subprocess.call", side_effect=blocker("subprocess.call")),
        mock.patch("urllib.request.urlopen", side_effect=blocker("urlopen")),
        mock.patch("socket.create_connection", side_effect=blocker("socket.create_connection")),
        mock.patch("threading.Thread.start", side_effect=blocker("thread")),
        mock.patch("os.chown", side_effect=blocker("os.chown")),
        mock.patch("shutil.chown", side_effect=blocker("shutil.chown")),
        mock.patch("os.getlogin", return_value="tinyguy"),
        mock.patch("shutil.disk_usage", return_value=shutil._ntuple_diskusage(500 * 1024 ** 3, 400 * 1024 ** 3, 100 * 1024 ** 3)),
        mock.patch.object(provision, "port_listeners", return_value=[]),
        mock.patch.object(provision, "site_health", side_effect=blocker("site_health")),
    ]


# ------------------------------------------------------------------ the world
def build_world():
    for child in DIR.iterdir():
        if child.is_dir() and not child.is_symlink():
            shutil.rmtree(child)
        else:
            child.unlink()
    for sub in ("projects.d", "groups.d", "projects", "certificates", "doppler", "npm", "plugins", "bin"):
        (DIR / sub).mkdir()
    (DIR / "m.toml").write_text(CONF)
    usr.Registry([usr.User("alice@example.com", "alice", "admin", "active", created=NOW),
                  usr.User("pat@example.com", "pat", "member", "active", created=NOW),
                  usr.User("bob@example.com", "bob", "member", "active", created=NOW),
                  usr.User("sam@example.com", "sam", "member", "invited", created=NOW)], DIR / "users.json").save()
    for e in (cfg.CatalogEntry("example-org/web", "Web app", "", "alice@example.com", added=NOW),
              cfg.CatalogEntry("example-org/api", "API", "main", "alice@example.com", added=NOW)):
        cfg.write_file(cfg.catalog_file(e.repo, DIR / "catalog.d"), cfg.catalog_toml(e))
    raw = {"project": [{"name": "web", "repo": "example-org/web", "label": "Web app"},
                       {"name": "api", "repo": "example-org/api"}],
           "workspace": [{"name": "team", "label": "Team", "projects": ["web", "api"]}]}
    ps = cfg._parse_projects(raw["project"])
    lists.save(lists.PersonalList("pat", tuple(ps), tuple(cfg._parse_workspaces(raw["workspace"], ps))), DIR / "lists")
    for unix in UIDS:
        (DIR / f"home-{unix}").mkdir()
    for name in ("web", "api"):
        (DIR / "home-pat" / "projects" / name / ".git").mkdir(parents=True)
    m = FakeMachine(DIR / "machine-root")
    m.dry_run = True
    MACHINE[:] = [m]


MACHINE: list = []


def helper() -> provision.Helper:
    files = {"config": DIR / "m.toml", "env": DIR / "dns.env", "legacy": DIR / "do.env",
             "state": DIR / "dns-apply.json", "mail_env": DIR / "mail.env",
             "agents_state": DIR / "agents-apply.json", "agents_versions": DIR / "agents-versions.json"}
    h = provision.Helper(load_config=lambda: cfg.load(DIR / "m.toml", catalog_d=DIR / "catalog.d"),
                         registry_path=DIR / "users.json", catalog_d=DIR / "catalog.d", lists_dir=DIR / "lists",
                         dry_run=True, dns_files=files, reboot_machine=MACHINE[0])
    h.fetch_latest = blocker("fetch_latest")
    return h


SKIP_FILES = re.compile(r"(^|/)\.lock$|\.lock$|(^|/)__pycache__/")


def snapshot() -> dict:
    out = {}
    for f in sorted(DIR.rglob("*")):
        rel = str(f.relative_to(DIR))
        if f.is_file() and not SKIP_FILES.search(rel):
            try:
                out[rel] = f.read_text()
            except UnicodeDecodeError:
                out[rel] = {"base64": base64.b64encode(f.read_bytes()).decode()}
    return out


# ------------------------------------------------------------------ encoding
def scrub(s: str) -> str:
    for d in (str(DIR), os.path.realpath(DIR)):
        s = s.replace(d, "<DIR>")
    return s


def enc(x):
    if isinstance(x, str):
        return scrub(x)
    if isinstance(x, Path):
        return scrub(str(x))
    if isinstance(x, bytes):
        return {"base64": base64.b64encode(x).decode(), "note": "bytes"}
    if isinstance(x, (list, tuple)):
        return [enc(v) for v in x]
    if isinstance(x, set):
        return sorted(enc(v) for v in x)
    if isinstance(x, dict):
        return {str(k): enc(v) for k, v in x.items()}
    if dataclasses.is_dataclass(x):
        return enc(dataclasses.asdict(x))
    return x


# ------------------------------------------------------------------ request keys per op
def op_keys() -> dict[str, list[str]]:
    src = inspect.getsource(provision.Helper)
    bodies = {}
    for chunk in re.split(r"\n    def ", src):
        m = re.match(r"(\w+)\(", chunk)
        if m:
            bodies[m.group(1)] = chunk

    def keys(name, seen):
        if name in seen or name not in bodies:
            return set()
        seen.add(name)
        b = bodies[name]
        out = set(re.findall(r'req(?:\.get\(|\[)"(\w+)"', b))
        for callee in re.findall(r'self\.(_\w+)\([^)\n]*\breq\b', b):
            out |= keys(callee, seen)
        return out

    return {n[3:]: sorted(keys(n, set()) - IDENTITY_KEYS - SKIP_KEYS) for n in bodies if n.startswith("op_")}


def requests_for(op: str, ks: list[str]):
    base = {k: VALUES[k][0] for k in ks if VALUES.get(k)}
    yield "base", base
    for k in ks:
        for i, v in enumerate(VALUES.get(k, [])[1:], 1):
            yield f"{k}={json.dumps(v)[:40]}", {**base, k: v}
        if k in base:
            yield f"{k}=missing", {kk: vv for kk, vv in base.items() if kk != k}


def run_case(op: str, req: dict) -> tuple[dict | None, str]:
    build_world()
    before = snapshot()
    h = helper()
    STATE.update(blocked=[], counter=0)
    out: dict = {}
    ps = patches()
    for p in ps:
        p.start()
    STATE["active"] = True
    signal.alarm(10)
    try:
        out["result"] = enc(h.handle(json.loads(json.dumps(req))))
    except Blocked:
        pass
    except Timeout:
        STATE["blocked"].append("timeout")
    except Exception as e:  # noqa: BLE001
        out["error"] = {"type": type(e).__name__, "message": scrub(str(e))}
        if isinstance(e, KeyError):
            out["error"]["key"] = enc(e.args[0]) if e.args else None
    finally:
        signal.alarm(0)
        STATE["active"] = False
        for p in reversed(ps):
            p.stop()
    if STATE["blocked"]:
        return None, STATE["blocked"][0]
    after = snapshot()
    changed = {k: enc(v) for k, v in after.items() if before.get(k) != v}
    changed.update({k: None for k in before if k not in after})
    out["files_changed"] = changed
    return out, ""


GROUPS = [
    ("users", {"list", "invite", "set_role", "revoke", "welcome", "my_list", "status", "docker", "git"}),
    ("agents", lambda op: op.startswith("agents_") or op.startswith("agent_")),
    ("plugins", lambda op: op.startswith("plugin")),
    ("groups", lambda op: op.startswith("group_")),
    ("system", {"upgrade_check", "upgrade_start", "upgrade_settings", "reboot_get", "reboot_settings", "reboot_now",
                "reboot_cancel", "system_get", "mail_status", "mail_test", "cleanup_get", "cleanup_settings", "cleanup_run"}),
    ("dns", lambda op: op.startswith("dns_")),
    ("github", lambda op: op.startswith("github") or op in ("repos", "repo_check", "branches")),
    ("catalog", lambda op: op.startswith("catalog") or op in ("give", "give_people")),
    ("copies", {"project_add", "project_remove", "copies", "errors", "rc", "rc_status", "clone", "serve", "site_log",
                "migrate", "checks", "checks_run", "reset", "seed_list", "seed_remove", "options_get", "options_set",
                "recipe", "copy_check", "copy_blockers", "copy_files", "copy_diff", "copy_remove", "copy_keep",
                "copies_git", "git_status", "git_branch", "git_checkout", "git_pull"}),
    ("secrets", lambda op: op.startswith("doppler_") or op.startswith("secrets_")),
    ("access", lambda op: op.startswith("api_token") or op.startswith("ssh_")),
    ("misc", lambda op: True),
]


def group_of(op: str) -> str:
    for name, test in GROUPS:
        if (op in test) if isinstance(test, set) else test(op):
            return name
    return "misc"


def main():
    signal.signal(signal.SIGALRM, _alarm)
    logging_off()
    keys = op_keys()
    files: dict[str, list] = {}
    skipped: list[dict] = []
    total = 0
    for op in sorted(keys):
        ks = keys[op]
        kept = 0
        for who, ident in WHO.items():
            seen: set[str] = set()
            for variant, extra in requests_for(op, ks):
                if kept >= MAX_PER_OP:
                    break
                req = {"op": op, **ident, **extra}
                out, why = run_case(op, req)
                if out is None:
                    skipped.append({"op": op, "who": who, "variant": variant, "reason": scrub(why)[:200]})
                    continue
                sig = json.dumps(out, sort_keys=True)
                if sig in seen:
                    continue
                seen.add(sig)
                kept += 1
                files.setdefault(group_of(op), []).append(
                    {"name": f"{op}/{who}/{variant}", "fn": "Helper.handle", "op": op, "args": [enc(req)], "kwargs": {},
                     **out})
        # an op the requests never reached past the refusals: unknown op too
    files.setdefault("misc", []).append(
        {"name": "unknown_op", "fn": "Helper.handle", "op": "rm -rf /", "args": [{"op": "rm -rf /"}], "kwargs": {},
         **run_case("rm -rf /", {"op": "rm -rf /"})[0]})
    for name, cases in sorted(files.items()):
        total += len(cases)
        (HERE / f"{name}.json").write_text(json.dumps({"module": "tinyguy.provision", "group": name,
                                                        "world": "see record.py's docstring", "cases": cases},
                                                       indent=1, ensure_ascii=False) + "\n")
    (HERE / "skipped.json").write_text(json.dumps(skipped, indent=1) + "\n")
    print(f"{total} cases in {len(files)} files; {len(skipped)} skipped requests "
          f"({len({s['op'] for s in skipped})} ops touched)")


def logging_off():
    import logging
    logging.disable(logging.CRITICAL)


import dataclasses  # noqa: E402

if __name__ == "__main__":
    main()
