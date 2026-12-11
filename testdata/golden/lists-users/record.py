#!/usr/bin/env python3.12
"""Record golden fixtures for lib/tinyguy/lists.py and lib/tinyguy/users.py.

Run from anywhere:  python3.12 testdata/golden/lists-users/record.py
Writes lists.json and users.json beside this script.

Conventions (shared by both files):
- "fn" names the Python callable: "lists.parse", "lists.PersonalList.copy" (args[0] is the
  list: self), "users.Registry.add" (args[0] is the registry: self), ...
- A PersonalList argument is {"unix", "copies": [project...], "groups": [{"name", "label",
  "members": [copy name | project dict], "formerly", "catalog", ...}]}; a member given by name
  is the list's copy of that name. It is built directly (no validation), so check() can see
  broken lists. A project dict has Project's fields (missing ones: their defaults).
- A PersonalList result is its as_dict() (version, account, copies, groups by member name).
- A Registry argument is {"users": [user dict...]} (User's fields; "created" always given).
- Strings starting with "<DIR>" are paths inside a fresh temporary folder made for the case;
  the same prefix replaces that folder in results and error messages. "setup.files" are files
  written there before the call; "files_after" in a result lists every file under <DIR>
  after the call (relative path -> {"text", "mode"}).
- Errors are {"type": exception class name, "message": str(e)}. KeyError's str() is the
  repr of the key (quoted): "key" is also given.
- Time: time.time() is patched to 1765000000 wherever the code reads the clock; TZ=UTC.
"""

from __future__ import annotations

import base64
import contextlib
import dataclasses
import io
import json
import os
import sys
import tempfile
import time
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[2]
sys.path.insert(0, str(REPO / "lib"))
sys.path.insert(0, str(REPO / "tests"))
os.environ["TZ"] = "UTC"
time.tzset()
import hermetic  # noqa: E402,F401  (every TINYGUY_* path into a temporary folder)

from tinyguy import config as cfg  # noqa: E402
from tinyguy import lists  # noqa: E402
from tinyguy import users as usr  # noqa: E402

NOW = 1765000000
CUR_DIR: list[str] = [""]


# ------------------------------------------------------------------ encoding
def enc(x):
    if isinstance(x, lists.PersonalList):
        return x.as_dict()
    if isinstance(x, cfg.Project):
        return {f.name: getattr(x, f.name) for f in dataclasses.fields(x)}
    if isinstance(x, cfg.Workspace):
        return {"name": x.name, "label": x.label, "members": [enc(m) for m in x.members], "source": x.source,
                "added_by": x.added_by, "formerly": list(x.formerly), "catalog": x.catalog}
    if isinstance(x, usr.Access):
        return {**dataclasses.asdict(x), "is_admin": x.is_admin}
    if isinstance(x, usr.User):
        return {**dataclasses.asdict(x), "is_admin": x.is_admin}
    if isinstance(x, usr.Registry):
        return {"users": [enc(u) for u in x.users]}
    if dataclasses.is_dataclass(x):
        return {k: enc(v) for k, v in dataclasses.asdict(x).items()}
    if isinstance(x, Path):
        return scrub(str(x))
    if isinstance(x, str):
        return scrub(x)
    if isinstance(x, bytes):
        return {"base64": base64.b64encode(x).decode()}
    if isinstance(x, set):
        return sorted(enc(v) for v in x)
    if isinstance(x, (list, tuple)):
        return [enc(v) for v in x]
    if isinstance(x, dict):
        return {k: enc(v) for k, v in x.items()}
    return x


def scrub(s: str) -> str:
    return s.replace(CUR_DIR[0], "<DIR>") if CUR_DIR[0] else s


def dec_path(v):
    if isinstance(v, str) and v.startswith("<DIR>"):
        return Path(CUR_DIR[0] + v[len("<DIR>"):])
    return v


def P(d: dict) -> cfg.Project:
    return cfg.Project(**d)


def L(d: dict) -> lists.PersonalList:
    copies = tuple(P(c) for c in d.get("copies", []))
    by = {c.name: c for c in copies}
    groups = []
    for g in d.get("groups", []):
        members = [by[m] if isinstance(m, str) else P(m) for m in g.get("members", [])]
        groups.append(cfg.Workspace(g["name"], g.get("label", g["name"]), members,
                                    source=g.get("source", ""), added_by=g.get("added_by", ""),
                                    formerly=tuple(g.get("formerly", [])), catalog=g.get("catalog", "")))
    return lists.PersonalList(d.get("unix", ""), copies, tuple(groups))


def W(d: dict) -> cfg.Workspace:
    return cfg.Workspace(d["name"], d.get("label", d["name"]), [P(m) for m in d.get("members", [])],
                         source=d.get("source", ""), added_by=d.get("added_by", ""),
                         formerly=tuple(d.get("formerly", [])), catalog=d.get("catalog", ""))


def U(d: dict) -> usr.User:
    return usr.User(**d)


def R(d: dict) -> usr.Registry:
    return usr.Registry([U(u) for u in d.get("users", [])], dec_path(d.get("path", "<DIR>/users.json")))


def files_under(root: str) -> dict:
    out = {}
    for f in sorted(Path(root).rglob("*")):
        if f.is_file():
            out[str(f.relative_to(root))] = {"text": f.read_text(), "mode": oct(f.stat().st_mode & 0o777)}
    return out


# ------------------------------------------------------------------ dispatch
class _Cfg:
    def __init__(self, repos):
        self.catalog_repos = list(repos)


def _plan_import(projects, workspaces, lst, folders, done, now=0):
    new, seen = lists.plan_import([P(p) for p in projects], [W(w) for w in workspaces], L(lst), set(folders),
                                  set(done), now)
    return {"list": new, "seen": seen}


def _plan_catalog(projects, workspaces, have_files, have_groups, now=0):
    e, g = lists.plan_catalog([P(p) for p in projects], [W(w) for w in workspaces], set(have_files),
                              set(have_groups), now)
    return {"entries": e, "groups": g}


def _save(lst, lists_dir):
    f = lists.save(L(lst), dec_path(lists_dir))
    return {"path": f, "files_after": files_under(CUR_DIR[0])}


def _with_removed(lst, name, at):
    return L(lst).with_removed(name, at)


def _import_legacy(config, people, folders, check_only=False, lists_dir="<DIR>/lists",
                   catalog_d="<DIR>/catalog.d", catalog_groups_d="<DIR>/catalog-groups.d"):
    logs = []
    homes = {k: set(v) for k, v in folders.items()}

    def look(unix, names):
        if unix not in homes:
            raise OSError(f"can't read /home/{unix}")
        return homes[unix] & set(names)

    with mock.patch.object(lists, "_people", lambda c: list(people)), \
            mock.patch.object(cfg, "PROJECTS_D", Path(CUR_DIR[0]) / "projects.d"), \
            mock.patch.object(cfg, "GROUPS_D", Path(CUR_DIR[0]) / "groups.d"):
        r = lists.import_legacy(dec_path(config), check_only=check_only, log=logs.append,
                                lists_dir=dec_path(lists_dir), catalog_d=dec_path(catalog_d),
                                catalog_groups_d=dec_path(catalog_groups_d), folders=look)
    return {"return": r, "log": logs, "files_after": files_under(CUR_DIR[0])}


def _capture(fn, *a, **kw):
    out, err = io.StringIO(), io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        try:
            code = fn(*a, **kw)
        except SystemExit as e:
            code = e.code
    return {"exit": code, "stdout": out.getvalue(), "stderr": err.getvalue()}


def _lists_main(argv):
    return _capture(lists.main, argv)


def _users_main(argv, users_file="<DIR>/users.json"):
    with mock.patch.object(usr, "USERS_FILE", dec_path(users_file)):
        return _capture(usr.main, argv)


def _reg_load(path):
    return usr.Registry.load(dec_path(path))


def _reg_save(reg):
    r = R(reg)
    r.save()
    return {"files_after": files_under(CUR_DIR[0])}


def _reg_call(method):
    def f(reg, *a, **kw):
        r = R(reg)
        out = getattr(r, method)(*a, **kw)
        return {"return": out, "registry": r}
    return f


def _invite(reg, login, unix="", role="member", admin_account="", now=None):
    r = R(reg)
    with mock.patch.object(usr.secrets, "token_urlsafe", lambda n: f"CODE-{n}-fixed"):
        u, code = r.invite(login, unix, role, admin_account, now)
    return {"return": {"user": u, "code": code}, "registry": r}


def _redeem(reg, login, code, now=None):
    r = R(reg)
    return {"return": r.redeem(login, code, now), "registry": r}


DISPATCH = {
    "lists.distinct": lambda repos: lists.distinct(repos),
    "lists._when": lambda v: lists._when(v),
    "lists.check": lambda lst: lists.check(L(lst)),
    "lists.parse": lambda text, unix: lists.parse(text, unix),
    "lists.dumps": lambda lst: lists.dumps(L(lst)),
    "lists.list_file": lambda unix, lists_dir=None: lists.list_file(unix, dec_path(lists_dir) if lists_dir else None),
    "lists.load": lambda unix, lists_dir: lists.load(unix, dec_path(lists_dir)),
    "lists.save": _save,
    "lists.free_name": lambda lst, base, on_disk=(): lists.free_name(L(lst), base, on_disk),
    "lists.every_list": lambda lists_dir, strict=False: lists.every_list(dec_path(lists_dir), strict),
    "lists.repos_in_use": lambda catalog_repos, lists_dir, strict=False:
        lists.repos_in_use(_Cfg(catalog_repos), dec_path(lists_dir), strict),
    "lists.legacy_id": lambda x: lists.legacy_id(W(x) if "members" in x else P(x)),
    "lists.plan_import": _plan_import,
    "lists.plan_catalog": _plan_catalog,
    "lists.read_marker": lambda lists_dir: lists.read_marker(dec_path(lists_dir)),
    "lists.import_legacy": _import_legacy,
    "lists.main": _lists_main,
    "lists.PersonalList.from_dict": lambda d, unix="": lists.PersonalList.from_dict(d, unix),
    "lists.PersonalList.as_dict": lambda lst: L(lst).as_dict(),
    "lists.PersonalList.copy": lambda lst, name: L(lst).copy(name),
    "lists.PersonalList.group": lambda lst, name: L(lst).group(name),
    "lists.PersonalList.workspace_of": lambda lst, name: L(lst).workspace_of(name),
    "lists.PersonalList.sessions": lambda lst: [s.name for s in L(lst).sessions],
    "lists.PersonalList.session": lambda lst, name: L(lst).session(name),
    "lists.PersonalList.repos": lambda lst: L(lst).repos,
    "lists.PersonalList.names": lambda lst: L(lst).names,
    "lists.PersonalList.copies_of": lambda lst, repo: L(lst).copies_of(repo),
    "lists.PersonalList.with_copy": lambda lst, p: L(lst).with_copy(P(p)),
    "lists.PersonalList.with_removed": _with_removed,
    "lists.PersonalList.removed": lambda lst: L(lst).removed,
    "lists.PersonalList.without_copy": lambda lst, name: L(lst).without_copy(name),
    "lists.PersonalList.with_group": lambda lst, w, old_name="": L(lst).with_group(
        cfg.Workspace(w["name"], w.get("label", w["name"]), [L(lst).copy(m) if isinstance(m, str) else P(m)
                                                               for m in w.get("members", [])],
                      formerly=tuple(w.get("formerly", [])), catalog=w.get("catalog", "")), old_name),
    "lists.PersonalList.without_group": lambda lst, name: L(lst).without_group(name),

    "users.suggest_unix": lambda login: usr.suggest_unix(login),
    "users.validate": lambda u, admin_account="": usr.validate(U(u), admin_account),
    "users.User.is_admin": lambda u: U(u).is_admin,
    "users.Registry.load": _reg_load,
    "users.Registry.save": _reg_save,
    "users.Registry.by_login": _reg_call("by_login"),
    "users.Registry.by_unix": _reg_call("by_unix"),
    "users.Registry.has_active_admin": _reg_call("has_active_admin"),
    "users.Registry.add": lambda reg, u, admin_account="": _reg_call("add")(reg, U(u), admin_account),
    "users.Registry.invite": _invite,
    "users.Registry.redeem": _redeem,
    "users.Registry.activate": _reg_call("activate"),
    "users.Registry.set_role": _reg_call("set_role"),
    "users.Registry.revoke": _reg_call("revoke"),
    "users.decide": lambda login, reg, owner, admin_account: usr.decide(login, R(reg), owner, admin_account),
    "users.invitation_text": lambda host, login, code, team="", expires=0:
        usr.invitation_text(host, login, code, team, expires),
    "users.main": _users_main,
}


def run(c: dict) -> dict:
    with tempfile.TemporaryDirectory(prefix="golden-") as d:
        CUR_DIR[0] = os.path.realpath(d)
        for rel, text in (c.get("setup", {}).get("files") or {}).items():
            f = Path(CUR_DIR[0]) / rel
            f.parent.mkdir(parents=True, exist_ok=True)
            f.write_text(text)
        for rel in c.get("setup", {}).get("dirs") or []:
            (Path(CUR_DIR[0]) / rel).mkdir(parents=True, exist_ok=True)
        out = dict(c)
        try:
            with mock.patch("time.time", lambda: float(NOW)):
                r = DISPATCH[c["fn"]](*c.get("args", []), **c.get("kwargs", {}))
            out["result"] = enc(r)
        except Exception as e:  # noqa: BLE001
            err = {"type": type(e).__name__, "message": scrub(str(e))}
            if isinstance(e, KeyError):
                err["key"] = e.args[0]
            out["error"] = err
        CUR_DIR[0] = ""
        return out


# ------------------------------------------------------------------ data
def proj(name, repo, label=None, **kw):
    d = {"name": name, "repo": repo, "label": label if label is not None else name}
    d.update(kw)
    return d


SAMPLE = {"unix": "alice",
          "copies": [proj("web", "Org/web", "Web", origin="catalog", added=1),
                     proj("api", "Org/api", "api", origin="catalog"),
                     proj("web-2", "org/WEB", "web (next)", branch="next", origin="list"),
                     proj("solo", "Other/solo", "solo", origin="github")],
          "groups": [{"name": "shop", "label": "Shop", "members": ["api", "web-2"], "catalog": "shop"}]}
EMPTY = {"unix": "alice"}
TWO_GROUPS = {"unix": "bob",
              "copies": [proj("a", "O/a"), proj("b", "O/b"), proj("c", "O/c"), proj("d", "O/d"), proj("e", "O/e")],
              "groups": [{"name": "g1", "members": ["b", "d"]}, {"name": "g2", "members": ["e"], "formerly": ["old"]}]}
REMOVED = {"unix": "alice", "copies": [proj("web", "Org/web", removed_at=1700000000), proj("api", "Org/api")]}


def file_v1(copies=None, groups=None, version=1, **extra):
    d = {"version": version, "copies": copies or [], "groups": groups or []}
    d.update(extra)
    return json.dumps(d)


def lists_cases() -> list[dict]:
    C = []

    def add(name, fn, *args, setup=None, **kwargs):
        c = {"name": name, "fn": fn, "args": list(args), "kwargs": kwargs}
        if setup:
            c["setup"] = setup
        C.append(c)

    # distinct
    add("distinct empty", "lists.distinct", [])
    add("distinct keeps first spelling", "lists.distinct", ["Org/web", "org/WEB", "Org/api", "ORG/API", "x/y"])
    add("distinct already distinct", "lists.distinct", ["b/b", "a/a"])
    add("distinct all same", "lists.distinct", ["A/b", "a/B", "a/b"])

    # _when
    for i, v in enumerate([0, 5, 1765000000, -1, True, False, 1.5, "12", None, [1]]):
        add(f"_when value {i} ({json.dumps(v)})", "lists._when", v)

    # PersonalList accessors
    add("copy found", "lists.PersonalList.copy", SAMPLE, "api")
    add("copy of a group name raises KeyError", "lists.PersonalList.copy", SAMPLE, "shop")
    add("copy missing raises KeyError", "lists.PersonalList.copy", SAMPLE, "nope")
    add("copy on empty list", "lists.PersonalList.copy", EMPTY, "web")
    add("group found", "lists.PersonalList.group", SAMPLE, "shop")
    add("group: a copy name is not a group", "lists.PersonalList.group", SAMPLE, "web")
    add("group missing", "lists.PersonalList.group", EMPTY, "shop")
    add("workspace_of member", "lists.PersonalList.workspace_of", SAMPLE, "web-2")
    add("workspace_of outside", "lists.PersonalList.workspace_of", SAMPLE, "web")
    add("workspace_of group name itself", "lists.PersonalList.workspace_of", SAMPLE, "shop")
    add("workspace_of unknown", "lists.PersonalList.workspace_of", SAMPLE, "zzz")
    add("workspace_of in second group", "lists.PersonalList.workspace_of", TWO_GROUPS, "e")
    add("sessions sample", "lists.PersonalList.sessions", SAMPLE)
    add("sessions two groups", "lists.PersonalList.sessions", TWO_GROUPS)
    add("sessions empty", "lists.PersonalList.sessions", EMPTY)
    add("sessions group whose members come late", "lists.PersonalList.sessions",
        {"unix": "x", "copies": [proj("z", "O/z"), proj("y", "O/y"), proj("x", "O/x")],
         "groups": [{"name": "g", "members": ["x", "y"]}]})
    add("session copy", "lists.PersonalList.session", SAMPLE, "web")
    add("session group", "lists.PersonalList.session", SAMPLE, "shop")
    add("session member gives group", "lists.PersonalList.session", SAMPLE, "api")
    add("session missing", "lists.PersonalList.session", SAMPLE, "nope")
    add("session on empty", "lists.PersonalList.session", EMPTY, "x")
    add("repos sample", "lists.PersonalList.repos", SAMPLE)
    add("repos empty", "lists.PersonalList.repos", EMPTY)
    add("names sample", "lists.PersonalList.names", SAMPLE)
    add("names empty", "lists.PersonalList.names", EMPTY)
    add("copies_of case-insensitive", "lists.PersonalList.copies_of", SAMPLE, "ORG/web")
    add("copies_of one", "lists.PersonalList.copies_of", SAMPLE, "other/SOLO")
    add("copies_of none", "lists.PersonalList.copies_of", SAMPLE, "Org/none")
    add("removed none", "lists.PersonalList.removed", SAMPLE)
    add("removed one", "lists.PersonalList.removed", REMOVED)

    # changes
    add("with_copy adds at the end", "lists.PersonalList.with_copy", SAMPLE,
        proj("new", "Org/new", origin="catalog", added=7))
    add("with_copy name of a copy taken", "lists.PersonalList.with_copy", SAMPLE, proj("web", "Org/x"))
    add("with_copy name of a group taken", "lists.PersonalList.with_copy", SAMPLE, proj("shop", "Org/x"))
    add("with_copy to empty", "lists.PersonalList.with_copy", EMPTY, proj("one", "O/one", branch="dev"))
    add("with_removed marks", "lists.PersonalList.with_removed", SAMPLE, "solo", 1765000123)
    add("with_removed 0 unmarks (Keep)", "lists.PersonalList.with_removed", REMOVED, "web", 0)
    add("with_removed missing raises KeyError", "lists.PersonalList.with_removed", SAMPLE, "nope", 5)
    add("with_removed group name raises KeyError", "lists.PersonalList.with_removed", SAMPLE, "shop", 5)
    add("without_copy outside a group", "lists.PersonalList.without_copy", SAMPLE, "solo")
    add("without_copy in a group refused", "lists.PersonalList.without_copy", SAMPLE, "api")
    add("without_copy unknown is a no-op", "lists.PersonalList.without_copy", SAMPLE, "nope")
    add("with_group new", "lists.PersonalList.with_group", SAMPLE,
        {"name": "pair", "label": "Pair", "members": ["web", "solo"]})
    add("with_group replaces old_name", "lists.PersonalList.with_group", SAMPLE,
        {"name": "store", "label": "Store", "members": ["api", "web-2", "web"], "formerly": ["shop"]}, old_name="shop")
    add("with_group member already in a group", "lists.PersonalList.with_group", SAMPLE,
        {"name": "pair", "members": ["api", "solo"]})
    add("with_group name taken by a copy", "lists.PersonalList.with_group", SAMPLE,
        {"name": "solo", "members": ["web"]})
    add("with_group name taken by a group", "lists.PersonalList.with_group", SAMPLE,
        {"name": "shop", "members": ["web"]})
    add("with_group no members", "lists.PersonalList.with_group", SAMPLE, {"name": "empty", "members": []})
    add("with_group bad name", "lists.PersonalList.with_group", SAMPLE, {"name": "-bad", "members": ["web"]})
    add("with_group member not on the list", "lists.PersonalList.with_group", SAMPLE,
        {"name": "pair", "members": ["web", proj("ghost", "O/ghost")]})
    add("with_group old_name not found keeps groups", "lists.PersonalList.with_group", SAMPLE,
        {"name": "pair", "members": ["web"]}, old_name="nope")
    add("without_group", "lists.PersonalList.without_group", SAMPLE, "shop")
    add("without_group unknown", "lists.PersonalList.without_group", SAMPLE, "nope")

    # as_dict / from_dict
    add("as_dict sample", "lists.PersonalList.as_dict", SAMPLE)
    add("as_dict removed_at only when set", "lists.PersonalList.as_dict", REMOVED)
    add("as_dict empty", "lists.PersonalList.as_dict", EMPTY)
    add("as_dict two groups", "lists.PersonalList.as_dict", TWO_GROUPS)
    sample_dict = lists.PersonalList.as_dict(L(SAMPLE))
    add("from_dict round trip", "lists.PersonalList.from_dict", sample_dict)
    add("from_dict unix overrides account", "lists.PersonalList.from_dict", sample_dict, unix="carol")
    add("from_dict empty dict", "lists.PersonalList.from_dict", {})
    add("from_dict nulls", "lists.PersonalList.from_dict", {"copies": None, "groups": None, "account": "x"})
    add("from_dict drops bad names and non-dicts", "lists.PersonalList.from_dict",
        {"account": "a", "copies": [{"name": "ok", "repo": "O/ok"}, {"name": "-no"}, "str", 5, {"repo": "O/x"},
                                    {"name": "x" * 64}],
         "groups": [{"name": "g", "copies": ["ok", "missing"]}, {"name": ".bad", "copies": ["ok"]}, None]})
    add("from_dict defaults: label from name, branch null, times", "lists.PersonalList.from_dict",
        {"copies": [{"name": "n", "repo": "O/n", "label": "", "branch": None, "added": -4, "removed_at": True},
                    {"name": "m", "added": 12, "removed_at": 13, "origin": "given:pat@example.com"}],
         "groups": [{"name": "g", "label": None, "copies": ["n", "m"], "catalog": None,
                     "formerly": ["ok-old", "-bad", 7]}]})
    add("from_dict numeric name kept as string", "lists.PersonalList.from_dict",
        {"copies": [{"name": 42, "repo": "O/x"}]})

    # check
    add("check sample ok", "lists.check", SAMPLE)
    add("check empty ok", "lists.check", EMPTY)
    add("check bad copy name", "lists.check", {"copies": [proj("bad name", "O/x")]})
    add("check bad copy name empty", "lists.check", {"copies": [proj("", "O/x")]})
    add("check bad repo", "lists.check", {"copies": [proj("web", "noslash")]})
    add("check bad repo empty", "lists.check", {"copies": [proj("web", "")]})
    add("check bad repo two slashes", "lists.check", {"copies": [proj("web", "a/b/c")]})
    for b in ["-x", "a..b", "a//b", "a@{b", "x.lock", "x/", "x.", "sp ace", "a" * 201]:
        add(f"check bad branch {b[:20]!r}", "lists.check", {"copies": [proj("web", "O/web", branch=b)]})
    for b in ["main", "feature/x", "v1.2", "a_b-c"]:
        add(f"check good branch {b}", "lists.check", {"copies": [proj("web", "O/web", branch=b)]})
    add("check two copies same name", "lists.check", {"copies": [proj("web", "O/a"), proj("web", "O/b")]})
    add("check bad group name", "lists.check",
        {"copies": [proj("web", "O/a")], "groups": [{"name": "bad/name", "members": ["web"]}]})
    add("check group name equals copy", "lists.check",
        {"copies": [proj("web", "O/a")], "groups": [{"name": "web", "members": ["web"]}]})
    add("check two groups same name", "lists.check",
        {"copies": [proj("a", "O/a"), proj("b", "O/b")],
         "groups": [{"name": "g", "members": ["a"]}, {"name": "g", "members": ["b"]}]})
    add("check group no copies", "lists.check", {"copies": [proj("a", "O/a")], "groups": [{"name": "g", "members": []}]})
    add("check group member not on list", "lists.check",
        {"copies": [proj("a", "O/a")], "groups": [{"name": "g", "members": ["a", proj("z", "O/z")]}]})
    add("check copy in two groups", "lists.check",
        {"copies": [proj("a", "O/a"), proj("b", "O/b")],
         "groups": [{"name": "g1", "members": ["a", "b"]}, {"name": "g2", "members": ["b"]}]})
    add("check name max length 63 ok", "lists.check", {"copies": [proj("a" * 63, "O/a")]})
    add("check name 64 too long", "lists.check", {"copies": [proj("a" * 64, "O/a")]})
    add("check name starting with dot", "lists.check", {"copies": [proj(".a", "O/a")]})
    add("check first error wins (name before repo)", "lists.check", {"copies": [proj("bad name", "bad")]})

    # parse
    v1 = file_v1([{"name": "web", "repo": "Org/web", "branch": "", "label": "Web app", "origin": "catalog",
                   "added": 1765000000},
                  {"name": "api", "repo": "Org/api", "origin": "catalog", "added": 1765000001, "removed_at": 1765000100}],
                 [{"name": "shop", "label": "Shop", "copies": ["web", "api"], "catalog": "shop", "formerly": []}])
    add("parse docstring example", "lists.parse", v1, "alice")
    add("parse empty lists", "lists.parse", file_v1(), "alice")
    add("parse missing keys", "lists.parse", '{"version": 1}', "alice")
    add("parse extra keys ignored", "lists.parse", file_v1(extra="x"), "alice")
    add("parse not JSON", "lists.parse", "{nope", "alice")
    add("parse empty text", "lists.parse", "", "alice")
    add("parse version 2", "lists.parse", file_v1(version=2), "alice")
    add("parse version missing", "lists.parse", '{"copies": []}', "alice")
    add("parse version string", "lists.parse", '{"version": "1"}', "alice")
    add("parse array top", "lists.parse", "[]", "alice")
    add("parse number top", "lists.parse", "1", "alice")
    add("parse copies not list", "lists.parse", '{"version": 1, "copies": {}}', "alice")
    add("parse groups not list", "lists.parse", '{"version": 1, "groups": "x"}', "alice")
    add("parse copy not dict", "lists.parse", '{"version": 1, "copies": ["web"]}', "alice")
    add("parse copy name not str", "lists.parse", '{"version": 1, "copies": [{"name": 1}]}', "alice")
    add("parse group copies not list", "lists.parse",
        file_v1([{"name": "a", "repo": "O/a"}], [{"name": "g", "copies": "a"}]), "alice")
    add("parse group copies missing", "lists.parse", file_v1([{"name": "a", "repo": "O/a"}], [{"name": "g"}]), "alice")
    add("parse group copies non-str", "lists.parse", file_v1([{"name": "a", "repo": "O/a"}], [{"name": "g", "copies": [1]}]),
        "alice")
    add("parse group missing members", "lists.parse",
        file_v1([{"name": "a", "repo": "O/a"}], [{"name": "g", "copies": ["a", "x", "y"]}]), "alice")
    add("parse breaks check: bad repo", "lists.parse", file_v1([{"name": "a", "repo": "nope"}]), "alice")
    add("parse breaks check: duplicate", "lists.parse", file_v1([{"name": "a", "repo": "O/a"}, {"name": "a", "repo": "O/b"}]),
        "alice")
    add("parse breaks check: empty group", "lists.parse", file_v1([{"name": "a", "repo": "O/a"}], [{"name": "g", "copies": []}]),
        "alice")
    add("parse label defaults to name", "lists.parse", file_v1([{"name": "a", "repo": "O/a", "label": ""}]), "alice")
    add("parse bad times become 0", "lists.parse",
        file_v1([{"name": "a", "repo": "O/a", "added": "x", "removed_at": -3}]), "alice")
    add("parse unicode label", "lists.parse", file_v1([{"name": "a", "repo": "O/a", "label": "Café ☕ 𝄞"}]), "alice")
    add("parse formerly filters bad names", "lists.parse",
        file_v1([{"name": "a", "repo": "O/a"}], [{"name": "g", "copies": ["a"], "formerly": ["old", "bad name"]}]), "alice")

    # dumps
    add("dumps sample", "lists.dumps", SAMPLE)
    add("dumps empty", "lists.dumps", EMPTY)
    add("dumps removed and unicode", "lists.dumps",
        {"unix": "a", "copies": [proj("a", "O/a", "Café ☕", removed_at=9, added=3)]})

    # list_file
    add("list_file default dir", "lists.list_file", "alice", "<DIR>/lists")
    for bad in ["", "a/b", ".hidden", ".."]:
        add(f"list_file refuses {bad!r}", "lists.list_file", bad, "<DIR>/lists")
    add("list_file odd but allowed", "lists.list_file", "a.b-c_d", "<DIR>/lists")

    # load
    add("load no file: empty list", "lists.load", "alice", "<DIR>/lists")
    add("load no folder: empty list", "lists.load", "alice", "<DIR>/missing")
    add("load file", "lists.load", "alice", "<DIR>/lists", setup={"files": {"lists/alice.json": v1}})
    add("load bad JSON", "lists.load", "alice", "<DIR>/lists", setup={"files": {"lists/alice.json": "nope"}})
    add("load wrong version", "lists.load", "alice", "<DIR>/lists",
        setup={"files": {"lists/alice.json": file_v1(version=0)}})
    add("load bad account name", "lists.load", "../x", "<DIR>/lists")
    add("load file is a folder", "lists.load", "alice", "<DIR>/lists", setup={"dirs": ["lists/alice.json"]})

    # save
    add("save sample", "lists.save", SAMPLE, "<DIR>/lists")
    add("save empty makes folder", "lists.save", EMPTY, "<DIR>/deep/lists")
    add("save refuses broken list", "lists.save", {"unix": "alice", "copies": [proj("a", "bad")]}, "<DIR>/lists")
    add("save refuses bad account", "lists.save", {"unix": ".x"}, "<DIR>/lists")
    add("save replaces existing", "lists.save", REMOVED, "<DIR>/lists",
        setup={"files": {"lists/alice.json": "old"}})

    # free_name
    add("free_name free", "lists.free_name", SAMPLE, "new")
    add("free_name taken by copy", "lists.free_name", SAMPLE, "web")
    add("free_name taken -2 too", "lists.free_name", SAMPLE, "web", on_disk=["web-3"])
    add("free_name taken by group", "lists.free_name", SAMPLE, "shop")
    add("free_name on disk", "lists.free_name", EMPTY, "x", on_disk=["x", "x-2"])
    add("free_name empty base", "lists.free_name", EMPTY, "")
    add("free_name empty base taken", "lists.free_name", EMPTY, "", on_disk=["copy"])
    add("free_name trailing dash and dot trimmed", "lists.free_name", EMPTY, "abc-.-")
    add("free_name only dashes", "lists.free_name", EMPTY, "--..")
    add("free_name trimmed to 60", "lists.free_name", EMPTY, "a" * 70)
    add("free_name trimmed to 60 then trailing dash", "lists.free_name", EMPTY, "a" * 59 + "-bc")
    add("free_name None base", "lists.free_name", EMPTY, None)

    # every_list / repos_in_use
    good_b = file_v1([{"name": "x", "repo": "B/x"}, {"name": "y", "repo": "org/WEB"}])
    files3 = {"lists/alice.json": v1, "lists/bob.json": good_b, "lists/broken.json": "nope",
              "lists/notes.txt": "x", "lists/.legacy-imported.json": "{}"}
    add("every_list skips broken", "lists.every_list", "<DIR>/lists", setup={"files": files3})
    add("every_list strict raises", "lists.every_list", "<DIR>/lists", strict=True, setup={"files": files3})
    add("every_list no folder", "lists.every_list", "<DIR>/none")
    add("every_list empty folder", "lists.every_list", "<DIR>/lists", setup={"dirs": ["lists"]})
    add("every_list strict, folder named .json", "lists.every_list", "<DIR>/lists", strict=True,
        setup={"dirs": ["lists/dir.json"]})
    add("repos_in_use catalog and lists", "lists.repos_in_use", ["Zed/z", "org/web", "Abc/a"], "<DIR>/lists",
        setup={"files": {"lists/alice.json": v1, "lists/bob.json": good_b}})
    add("repos_in_use nothing", "lists.repos_in_use", [], "<DIR>/none")
    add("repos_in_use strict broken", "lists.repos_in_use", ["A/a"], "<DIR>/lists", strict=True,
        setup={"files": {"lists/x.json": "{}"}})

    # legacy
    add("legacy_id copy", "lists.legacy_id", proj("Web", "Org/WEB"))
    add("legacy_id group", "lists.legacy_id", {"name": "shop", "members": []})
    lp = [proj("app", "Tim/App", "App"), proj("app-2", "Tim/app", "App next", branch="next"),
          proj("bot", "Tim/bot"), proj("crm", "Tim/crm")]
    lw = [{"name": "kaw", "label": "KAW", "members": [proj("app", "Tim/App", "App"),
                                                      proj("app-2", "Tim/app", "App next", branch="next")],
           "formerly": ["kaw-old"], "added_by": "tim@example.com"}]
    add("plan_import fresh", "lists.plan_import", lp, lw, EMPTY, ["app", "app-2", "kaw", "bot"], [], now=NOW)
    add("plan_import nothing on disk", "lists.plan_import", lp, lw, EMPTY, [], [], now=NOW)
    add("plan_import all done", "lists.plan_import", lp, lw, EMPTY, ["app", "bot"],
        ["copy:app:tim/app", "copy:app-2:tim/app", "copy:bot:tim/bot", "copy:crm:tim/crm", "group:kaw"])
    add("plan_import name taken", "lists.plan_import", lp, lw,
        {"unix": "tim", "copies": [proj("app", "Other/thing")]}, ["app", "app-2", "bot"], [], now=5)
    add("plan_import group name taken", "lists.plan_import", lp, lw,
        {"unix": "tim", "copies": [proj("kaw", "Other/kaw")]}, ["app", "app-2"], [], now=5)
    add("plan_import member already grouped", "lists.plan_import", lp, lw,
        {"unix": "tim", "copies": [proj("app", "Tim/app")], "groups": [{"name": "mine", "members": ["app"]}]},
        ["app", "app-2"], [], now=5)
    add("plan_import group with one member on disk", "lists.plan_import", lp, lw, EMPTY, ["app-2"], [], now=0)
    add("plan_import copy done, group not", "lists.plan_import", lp, lw,
        {"unix": "tim", "copies": [proj("app", "Tim/App", origin="migrated")]}, ["app", "app-2"],
        ["copy:app:tim/app"], now=1)
    add("plan_import empty shared list", "lists.plan_import", [], [], SAMPLE, ["web"], [])
    add("plan_import existing list breaks rules", "lists.plan_import", [], [],
        {"unix": "x", "copies": [proj("a", "bad")]}, [], [])

    add("plan_catalog fresh", "lists.plan_catalog", lp, lw, [], [], now=NOW)
    add("plan_catalog have files", "lists.plan_catalog", lp, lw, ["tim__app.toml"], ["kaw"], now=NOW)
    add("plan_catalog only branched", "lists.plan_catalog",
        [proj("x", "O/r", "X", branch="dev"), proj("y", "o/R", "Y", branch="dev")], [], [], [])
    add("plan_catalog mixed branches", "lists.plan_catalog",
        [proj("x", "O/r", "X", branch="dev"), proj("y", "O/r", "Y", branch="main")], [], [], [])
    add("plan_catalog label from named project", "lists.plan_catalog",
        [proj("other", "O/r", "Other"), proj("R", "O/r", "Named")], [], [], [])
    add("plan_catalog nothing", "lists.plan_catalog", [], [], [], [])

    add("read_marker missing", "lists.read_marker", "<DIR>/lists")
    add("read_marker good", "lists.read_marker", "<DIR>/lists",
        setup={"files": {"lists/.legacy-imported.json": json.dumps({"tim": ["copy:a:o/a", 3], "pat": "x", "z": []})}})
    add("read_marker bad JSON", "lists.read_marker", "<DIR>/lists",
        setup={"files": {"lists/.legacy-imported.json": "nope"}})
    add("read_marker not a dict", "lists.read_marker", "<DIR>/lists",
        setup={"files": {"lists/.legacy-imported.json": "[1]"}})

    conf = ('domain = "example.com"\nadmin_account = "tinyguy"\n\n[[project]]\nname = "kawmeetup-app"\n'
            'repo = "Tim/kawmeetup-app"\nlabel = "KAW app"\n\n[[project]]\nname = "bot-bridge"\n'
            'repo = "Tim/bot-bridge"\n')
    legacy_files = {"config.toml": conf,
                    "projects.d/kawmeetup-app-2.toml": 'name = "kawmeetup-app-2"\nrepo = "Tim/kawmeetup-app"\nbranch = "next"\n',
                    "projects.d/clarity.toml": 'name = "clarity-crm"\nrepo = "Tim/clarity-crm"\n',
                    "groups.d/kaw.toml": 'name = "kaw-meetup"\nlabel = "KAW"\nprojects = ["kawmeetup-app", "kawmeetup-app-2"]\n'}
    homes = {"tim": ["kawmeetup-app", "kawmeetup-app-2", "kaw-meetup", "bot-bridge"], "pat": ["clarity-crm"],
             "tinyguy": ["bot-bridge"]}
    add("import_legacy full", "lists.import_legacy", "<DIR>/config.toml", ["tim", "pat", "tinyguy"], homes,
        setup={"files": legacy_files})
    add("import_legacy check only", "lists.import_legacy", "<DIR>/config.toml", ["tim", "pat", "tinyguy"], homes,
        check_only=True, setup={"files": legacy_files})
    marker = {"tim": sorted(["copy:kawmeetup-app:tim/kawmeetup-app", "copy:bot-bridge:tim/bot-bridge",
                             "copy:kawmeetup-app-2:tim/kawmeetup-app", "copy:clarity-crm:tim/clarity-crm",
                             "group:kaw-meetup"])}
    add("import_legacy done before", "lists.import_legacy", "<DIR>/config.toml", ["tim"], homes,
        setup={"files": {**legacy_files, "lists/.legacy-imported.json": json.dumps(marker),
                         "catalog.d/tim__kawmeetup-app.toml": "repo = \"Tim/kawmeetup-app\"\nlabel = \"KAW app\"\n",
                         "catalog.d/tim__bot-bridge.toml": "repo = \"Tim/bot-bridge\"\nlabel = \"bot-bridge\"\n",
                         "catalog.d/tim__clarity-crm.toml": "repo = \"Tim/clarity-crm\"\nlabel = \"clarity-crm\"\n",
                         "catalog-groups.d/kaw-meetup.toml":
                             'name = "kaw-meetup"\nlabel = "KAW"\nrepos = ["Tim/kawmeetup-app"]\n'}})
    add("import_legacy unreadable home logged", "lists.import_legacy", "<DIR>/config.toml", ["tim", "broken"], homes,
        setup={"files": legacy_files})
    add("import_legacy broken list logged", "lists.import_legacy", "<DIR>/config.toml", ["tim"], homes,
        setup={"files": {**legacy_files, "lists/tim.json": "nope"}})
    add("import_legacy no projects", "lists.import_legacy", "<DIR>/config.toml", ["tim"], homes,
        setup={"files": {"config.toml": 'domain = "example.com"\n'}})

    add("main no args", "lists.main", [])
    add("main bad choice", "lists.main", ["nope"])
    add("main import-legacy not root", "lists.main", ["import-legacy"])

    return C


def users_cases() -> list[dict]:
    C = []

    def add(name, fn, *args, setup=None, **kwargs):
        c = {"name": name, "fn": fn, "args": list(args), "kwargs": kwargs}
        if setup:
            c["setup"] = setup
        C.append(c)

    def user(login, unix, role="member", status="invited", **kw):
        d = {"login": login, "unix": unix, "role": role, "status": status, "name": "", "invite_hash": "",
             "invite_expires": 0, "created": 1700000000}
        d.update(kw)
        return d

    for login in ["alice.smith@example.com", "Bob@example.com", "123@example.com", "_x_@example.com",
                  "a+b@example.com", "noat", "@example.com", "---@example.com", "é@example.com",
                  "x" * 40 + "@example.com", "a" * 30 + "-b@example.com", "user@github", "Ünïcode.Name@example.com",
                  "a..b@example.com", "9lives@example.com", "-lead@example.com", ""]:
        add(f"suggest_unix {login[:40]!r}", "users.suggest_unix", login)

    good = user("pat@example.com", "pat")
    add("validate ok", "users.validate", good)
    add("validate ok active admin", "users.validate", user("pat@example.com", "pat", "admin", "active"))
    add("validate login upper", "users.validate", user("Pat@example.com", "pat"))
    add("validate login no at", "users.validate", user("pat", "pat"))
    add("validate login space", "users.validate", user("p at@example.com", "pat"))
    add("validate login two ats", "users.validate", user("a@b@example.com", "pat"))
    add("validate login empty", "users.validate", user("", "pat"))
    add("validate unix upper", "users.validate", user("pat@example.com", "Pat"))
    add("validate unix starts with digit", "users.validate", user("pat@example.com", "1pat"))
    add("validate unix too long", "users.validate", user("pat@example.com", "p" * 32))
    add("validate unix 31 ok", "users.validate", user("pat@example.com", "p" * 31))
    add("validate unix underscore", "users.validate", user("pat@example.com", "p_t"))
    add("validate unix empty", "users.validate", user("pat@example.com", ""))
    for r in sorted(usr.RESERVED):
        add(f"validate reserved {r}", "users.validate", user("pat@example.com", r))
    add("validate admin_account reserved", "users.validate", good, admin_account="pat")
    add("validate admin_account other ok", "users.validate", good, admin_account="tinyguy2")
    add("validate bad role", "users.validate", user("pat@example.com", "pat", role="owner"))
    add("validate bad status", "users.validate", user("pat@example.com", "pat", status="gone"))
    add("validate login before unix", "users.validate", user("BAD", "root", role="x"))

    for role in ("admin", "member"):
        for st in ("active", "invited", "revoked"):
            add(f"User.is_admin {role} {st}", "users.User.is_admin", user("a@example.com", "a", role, st))

    tim = user("tim@example.com", "tim", "admin", "active", name="Tim")
    pat = user("pat@example.com", "pat", "member", "invited",
               invite_hash="0" * 64, invite_expires=NOW + 100)
    gone = user("gone@example.com", "gone", "member", "revoked")
    mem = user("mem@example.com", "mem", "member", "active")
    REG = {"users": [tim, pat, gone, mem]}
    NOADMIN = {"users": [pat, mem]}

    # load / save
    add("Registry.load missing", "users.Registry.load", "<DIR>/users.json")
    add("Registry.load file", "users.Registry.load", "<DIR>/users.json",
        setup={"files": {"users.json": json.dumps({"users": [tim, {**mem, "extra": "dropped"}]})}})
    add("Registry.load no users key", "users.Registry.load", "<DIR>/users.json", setup={"files": {"users.json": "{}"}})
    add("Registry.load bad JSON", "users.Registry.load", "<DIR>/users.json", setup={"files": {"users.json": "nope"}})
    add("Registry.load folder", "users.Registry.load", "<DIR>/users.json", setup={"dirs": ["users.json"]})
    add("Registry.load missing required field", "users.Registry.load", "<DIR>/users.json",
        setup={"files": {"users.json": json.dumps({"users": [{"login": "a@example.com"}]})}})
    add("Registry.save", "users.Registry.save", {**REG, "path": "<DIR>/etc/users.json"})
    add("Registry.save empty", "users.Registry.save", {"users": []})

    add("by_login exact", "users.Registry.by_login", REG, "tim@example.com")
    add("by_login lowercases", "users.Registry.by_login", REG, "TIM@Example.com")
    add("by_login missing", "users.Registry.by_login", REG, "x@example.com")
    add("by_unix found", "users.Registry.by_unix", REG, "pat")
    add("by_unix case-sensitive", "users.Registry.by_unix", REG, "PAT")
    add("has_active_admin yes", "users.Registry.has_active_admin", REG)
    add("has_active_admin no", "users.Registry.has_active_admin", NOADMIN)
    add("has_active_admin revoked admin", "users.Registry.has_active_admin",
        {"users": [user("a@example.com", "a", "admin", "revoked"), user("b@example.com", "b", "admin", "invited")]})
    add("has_active_admin empty", "users.Registry.has_active_admin", {"users": []})

    add("add ok", "users.Registry.add", REG, user("new@example.com", "newbie"))
    add("add login listed", "users.Registry.add", REG, user("tim@example.com", "tim2"))
    add("add unix taken", "users.Registry.add", REG, user("tim2@example.com", "tim"))
    add("add invalid", "users.Registry.add", REG, user("x@example.com", "root"))
    add("add admin_account", "users.Registry.add", REG, user("x@example.com", "tinyguy2"), admin_account="tinyguy2")

    add("invite new", "users.Registry.invite", REG, "  New.Person@Example.com ", now=NOW)
    add("invite new admin with unix", "users.Registry.invite", REG, "boss@example.com", "boss", "admin", now=NOW)
    add("invite again refreshes code", "users.Registry.invite", REG, "pat@example.com", now=NOW + 5)
    add("invite revoked re-invites", "users.Registry.invite", REG, "gone@example.com", now=NOW)
    add("invite active refused", "users.Registry.invite", REG, "mem@example.com", now=NOW)
    add("invite bad login", "users.Registry.invite", REG, "nope", now=NOW)
    add("invite suggested unix reserved", "users.Registry.invite", REG, "root@example.com", now=NOW)
    add("invite suggested unix taken", "users.Registry.invite", REG, "tim@other.example.com", now=NOW)
    add("invite admin_account", "users.Registry.invite", REG, "tg@example.com", "tg", admin_account="tg", now=NOW)
    add("invite bad role", "users.Registry.invite", REG, "r@example.com", role="owner", now=NOW)
    add("invite now from clock", "users.Registry.invite", REG, "clock@example.com")

    import hashlib
    code = "CODE-24-fixed"
    h = hashlib.sha256(code.encode()).hexdigest()
    inv = user("inv@example.com", "inv", invite_hash=h, invite_expires=NOW + 10)
    IREG = {"users": [tim, inv, gone, mem, user("nohash@example.com", "nohash")]}
    add("redeem ok", "users.Registry.redeem", IREG, "inv@example.com", code, now=NOW)
    add("redeem ok at expiry", "users.Registry.redeem", IREG, "inv@example.com", code, now=NOW + 10)
    add("redeem uppercase login", "users.Registry.redeem", IREG, "INV@example.com", code, now=NOW)
    add("redeem expired", "users.Registry.redeem", IREG, "inv@example.com", code, now=NOW + 11)
    add("redeem wrong code", "users.Registry.redeem", IREG, "inv@example.com", "wrong", now=NOW)
    add("redeem expired checked before code", "users.Registry.redeem", IREG, "inv@example.com", "wrong", now=NOW + 99)
    add("redeem not listed", "users.Registry.redeem", IREG, "x@example.com", code, now=NOW)
    add("redeem active", "users.Registry.redeem", IREG, "mem@example.com", code, now=NOW)
    add("redeem revoked", "users.Registry.redeem", IREG, "gone@example.com", code, now=NOW)
    add("redeem no hash", "users.Registry.redeem", IREG, "nohash@example.com", code, now=NOW)
    add("redeem now from clock", "users.Registry.redeem", IREG, "inv@example.com", code)

    add("activate", "users.Registry.activate", IREG, "inv@example.com")
    add("activate revoked", "users.Registry.activate", IREG, "gone@example.com")
    add("activate missing", "users.Registry.activate", IREG, "x@example.com")
    add("set_role promote", "users.Registry.set_role", REG, "mem@example.com", "admin")
    add("set_role same", "users.Registry.set_role", REG, "tim@example.com", "admin")
    add("set_role last admin refused", "users.Registry.set_role", REG, "tim@example.com", "member")
    add("set_role bad role", "users.Registry.set_role", REG, "mem@example.com", "owner")
    add("set_role missing", "users.Registry.set_role", REG, "x@example.com", "admin")
    add("set_role uppercase login", "users.Registry.set_role", REG, "MEM@example.com", "admin")
    two_admins = {"users": [tim, user("ann@example.com", "ann", "admin", "active")]}
    add("set_role demote with two admins", "users.Registry.set_role", two_admins, "tim@example.com", "member")
    add("set_role invited admin demoted", "users.Registry.set_role",
        {"users": [tim, user("ia@example.com", "ia", "admin", "invited")]}, "ia@example.com", "member")
    add("revoke member", "users.Registry.revoke", IREG, "inv@example.com")
    add("revoke last admin refused", "users.Registry.revoke", REG, "tim@example.com")
    add("revoke admin with two", "users.Registry.revoke", two_admins, "ann@example.com")
    add("revoke missing", "users.Registry.revoke", REG, "x@example.com")
    add("revoke again", "users.Registry.revoke", REG, "gone@example.com")

    # decide
    for login in ["", None, "tim@example.com", "TIM@EXAMPLE.COM", "pat@example.com", "gone@example.com",
                  "mem@example.com", "stranger@example.com"]:
        add(f"decide {login!r} with admin", "users.decide", login, REG, "owner@example.com", "tinyguy")
    for login, owner in [("owner@example.com", "Owner@Example.com"), ("mem@example.com", "owner@example.com"),
                         ("owner@example.com", ""), ("", "owner@example.com")]:
        add(f"decide bootstrap {login!r} owner {owner!r}", "users.decide", login, NOADMIN, owner, "tinyguy")
    add("decide bootstrap empty registry", "users.decide", "owner@example.com", {"users": []}, "owner@example.com", "admin1")
    add("decide owner listed as member once admin exists", "users.decide", "mem@example.com", REG, "mem@example.com", "tinyguy")

    # invitation_text
    add("invitation_text default", "users.invitation_text", "tinyguy.example.com", "pat@example.com", "abc123")
    add("invitation_text team and expiry", "users.invitation_text", "tinyguy.example.com", "pat@example.com", "abc123",
        team="Acme", expires=NOW + 48 * 3600)
    add("invitation_text expiry single-digit day", "users.invitation_text", "dev.example.com", "x@github", "C",
        expires=1767312000)

    # main (non-root: only list works; changes refused)
    ufile = {"users.json": json.dumps({"users": [tim, pat, gone, mem]})}
    add("main default list empty", "users.main", [])
    add("main list table", "users.main", ["list"], setup={"files": ufile})
    add("main list json (no invite_hash)", "users.main", ["list", "--json"], setup={"files": ufile})
    add("main list expired invite", "users.main", ["list"],
        setup={"files": {"users.json": json.dumps({"users": [user("old@example.com", "old", invite_expires=NOW - 1)]})}})
    add("main list bad file", "users.main", ["list"], setup={"files": {"users.json": "nope"}})
    for argv in (["invite", "x@example.com"], ["role", "tim@example.com", "member"], ["revoke", "tim@example.com"],
                 ["docker", "tim@example.com"]):
        add(f"main {argv[0]} not root", "users.main", argv, setup={"files": ufile})
    add("main bad role choice", "users.main", ["role", "tim@example.com", "owner"])
    add("main unknown command", "users.main", ["nope"])
    return C


MODULE_NOTES = {
    "lists": ("Golden cases for lib/tinyguy/lists.py. See record.py's docstring for the argument "
              "encoding. Error messages from json (parse 'not JSON (...)') and OSError strerror are "
              "Python/OS wording; a Go port may match only the prefix."),
    "users": ("Golden cases for lib/tinyguy/users.py. secrets.token_urlsafe(24) is patched to return "
              "'CODE-24-fixed' in invite cases; the invite_hash is sha256 of that. time.time() is "
              "1765000000 and TZ=UTC. users.main runs as a non-root account (changes refused) with "
              "USERS_FILE patched; config comes from config/TEMPLATE.toml.example via tests/hermetic.py."),
}


def main() -> int:
    total = 0
    for module, cases in (("lists", lists_cases()), ("users", users_cases())):
        names = [c["name"] for c in cases]
        dup = {n for n in names if names.count(n) > 1}
        assert not dup, dup
        out = {"module": f"tinyguy.{module}", "source": f"lib/tinyguy/{module}.py", "note": MODULE_NOTES[module],
               "cases": [run(c) for c in cases]}
        (HERE / f"{module}.json").write_text(json.dumps(out, indent=1, ensure_ascii=False) + "\n")
        total += len(cases)
        print(f"{module}.json: {len(cases)} cases")
    print(f"total: {total}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
