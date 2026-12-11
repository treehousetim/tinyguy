#!/usr/bin/env python3.12
"""Record golden fixtures of the Python plugins code, for the Go port's parity tests.

    python3.12 testdata/golden/plugins/record.py

Covers lib/tinyguy/plugins.py, pluginstore.py, pluginapply.py, pluginapi.py and pluginjob.py.
Everything runs hermetically: tests/hermetic.py sets every TINYGUY_* path to a temporary
folder, and every case here works in its own temporary folder (git sources are local
file:// repositories made on the spot; nothing touches the network, root or a real home).

Output: one JSON file per module, {"module", "notes", "cases": [{name, fn, args, kwargs,
setup?, result | error: {type, message}}]}.

Normalization (so the fixtures are the same on every run and machine):
    <TMP>               the temporary folder every case works in
    <REPO>              the checkout (config.REPO_ROOT)
    <PYTHON>            sys.executable
    <USER> / <UID>      the account running this
    <PID>               this process's pid
    <COMMIT:label>      a commit made by a setup (label: what it is); <COMMIT12:label> its
                        first 12 hex digits
    <TIME>              a Unix time within two days of now
    <HASH16>            a cache folder's name (the hash of an address under <TMP>)
Bytes (tar member contents) are given as text when ASCII; none of the results is bytes.
"""
from __future__ import annotations

import atexit
import contextlib
import copy
import dataclasses
import getpass
import io
import json
import os
import pwd
import re
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import time
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[2]
sys.path[:0] = [str(REPO / "tests"), str(REPO / "lib")]
import hermetic  # noqa: E402,F401  (every TINYGUY_* path: the template, or a temporary folder)

from tinyguy import agents as ag  # noqa: E402
from tinyguy import config as cfg  # noqa: E402
from tinyguy import lists  # noqa: E402
from tinyguy import pluginapi  # noqa: E402
from tinyguy import pluginapply as pa  # noqa: E402
from tinyguy import pluginjob  # noqa: E402
from tinyguy import plugins as pl  # noqa: E402
from tinyguy import pluginstore as ps  # noqa: E402
from tinyguy import provision  # noqa: E402
from tinyguy import users as usr  # noqa: E402

ME = getpass.getuser()
UID = os.getuid()
NOW = time.time()
BASE = Path(tempfile.mkdtemp(prefix="tg-golden-plugins-"))
atexit.register(shutil.rmtree, BASE, True)
TG = (0, 18, 0)

# ------------------------------------------------------------------ normalizing
REPL: list[tuple[str, str]] = []
COMMITS: dict[str, str] = {}


def add_repl(old: str, new: str) -> None:
    if old and (old, new) not in REPL:
        REPL.append((old, new))
        REPL.sort(key=lambda x: -len(x[0]))


add_repl(str(BASE), "<TMP>")
add_repl(os.path.realpath(BASE), "<TMP>")
add_repl(str(cfg.REPO_ROOT), "<REPO>")
add_repl(sys.executable, "<PYTHON>")
add_repl(f"tinyguy-plugin-{os.getpid()}", "tinyguy-plugin-<PID>")


def norm_str(s: str) -> str:
    for old, new in REPL:
        s = s.replace(old, new)
    for c, label in COMMITS.items():
        s = s.replace(c, f"<COMMIT:{label}>").replace(c[:12], f"<COMMIT12:{label}>")
    s = re.sub(rf"(?<![A-Za-z0-9]){re.escape(ME)}(?![A-Za-z0-9])", "<USER>", s)
    # a source's cache folder under <TMP> is named by its address's hash, and the address holds <TMP>
    s = re.sub(r"(<TMP>/[^\"']*?/cache\d*)/[0-9a-f]{16}\b", r"\1/<HASH16>", s)
    return s


def norm(o):
    if isinstance(o, str):
        return norm_str(o)
    if isinstance(o, bool) or o is None:
        return o
    if isinstance(o, (int, float)):
        if isinstance(o, (int, float)) and abs(o - NOW) < 2 * 86400:
            return "<TIME>"
        return o
    if isinstance(o, Path):
        return norm_str(str(o))
    if isinstance(o, (bytes, bytearray)):
        import base64
        return {"base64": base64.b64encode(bytes(o)).decode()}
    if isinstance(o, dict):
        return {norm_str(str(k)): norm(v) for k, v in o.items()}
    if isinstance(o, (list, tuple, set, frozenset)):
        return [norm(x) for x in (sorted(o) if isinstance(o, (set, frozenset)) else o)]
    if dataclasses.is_dataclass(o):
        return norm(dataclasses.asdict(o))
    return norm_str(repr(o))


# ------------------------------------------------------------------ recording
class Module:
    def __init__(self, module: str, file: str, notes: str = ""):
        self.module, self.file, self.notes, self.cases, self.names = module, file, notes, [], set()

    def case(self, name: str, fn: str, call, args=(), kwargs=None, setup=None, conv=None, note: str = ""):
        n, i = name, 2
        while n in self.names:
            n, i = f"{name} ({i})", i + 1
        self.names.add(n)
        c: dict = {"name": n, "fn": fn, "args": norm(list(args)), "kwargs": norm(kwargs or {})}
        if setup is not None:
            c["setup"] = norm(setup)
        try:
            r = call()
        except Exception as e:  # noqa: BLE001
            c["error"] = {"type": type(e).__name__, "message": norm_str(str(e))}
        else:
            c["result"] = norm(conv(r) if conv else r)
        if note:
            c["note"] = note
        self.cases.append(c)
        return c

    def simple(self, name: str, fn: str, func, *args, conv=None, setup=None, note="", **kwargs):
        return self.case(name, fn, lambda: func(*args, **kwargs), args, kwargs, setup, conv, note)

    def save(self) -> int:
        HERE.mkdir(parents=True, exist_ok=True)
        (HERE / self.file).write_text(json.dumps({"module": self.module, "notes": self.notes, "cases": self.cases},
                                                 indent=1, ensure_ascii=False) + "\n")
        return len(self.cases)


_FRESH = [0]


def fresh(name: str) -> Path:
    """A new folder under <TMP>, named deterministically (<name>-<n>)."""
    _FRESH[0] += 1
    d = BASE / f"{name}-{_FRESH[0]}"
    d.mkdir(mode=0o755)
    os.chmod(d, 0o755)
    return d


def listing(d: Path) -> list:
    """Every entry under <d>: [rel, kind, mode or link target]."""
    out = []
    if not os.path.lexists(d):
        return out
    for root, dirs, files in os.walk(d):
        for n in sorted(dirs + files):
            p = Path(root) / n
            st = os.lstat(p)
            rel = str(p.relative_to(d))
            if stat.S_ISLNK(st.st_mode):
                out.append([rel, "link", os.readlink(p)])
            elif stat.S_ISDIR(st.st_mode):
                out.append([rel, "dir", oct(stat.S_IMODE(st.st_mode))])
            else:
                out.append([rel, "file", oct(stat.S_IMODE(st.st_mode))])
        dirs[:] = [x for x in dirs if not os.path.islink(Path(root) / x)]
    return sorted(out)


# ------------------------------------------------------------------ TOML for the setups
def _key(k: str) -> str:
    return k if re.fullmatch(r"[A-Za-z0-9_-]+", k) else json.dumps(k)


def tv(v) -> str:
    if isinstance(v, bool):
        return "true" if v else "false"
    if isinstance(v, (int, float)):
        return str(v)
    if isinstance(v, str):
        return json.dumps(v, ensure_ascii=False)
    if isinstance(v, list):
        return "[" + ", ".join(tv(x) for x in v) + "]"
    if isinstance(v, dict):
        return "{" + ", ".join(f"{_key(k)} = {tv(x)}" for k, x in v.items()) + "}"
    raise TypeError(v)


def toml(d: dict, prefix: str = "") -> str:
    lines, tables = [], []
    for k, v in d.items():
        if isinstance(v, dict):
            tables.append((k, v, "t"))
        elif isinstance(v, list) and v and all(isinstance(x, dict) for x in v):
            tables.append((k, v, "a"))
        else:
            lines.append(f"{_key(k)} = {tv(v)}")
    out = "\n".join(lines) + ("\n" if lines else "")
    for k, v, kind in tables:
        full = prefix + _key(k)
        if kind == "t":
            out += f"\n[{full}]\n" + toml(v, full + ".")
        else:
            for item in v:
                out += f"\n[[{full}]]\n" + toml(item, full + ".")
    return out


BASE_M = {
    "id": "hello", "name": "Hello", "version": "1.0.0", "description": "A plugin for the tests.",
    "license": "MIT", "homepage": "https://example.com/hello",
    "requires": {"tinyguy": ">=0.18.0", "plugin_api": 1},
    "commands": {"names": ["tg-hello", "tg-hi"]},
    "agent_files": [
        {"kind": "skill", "name": "tinyguy-hello", "description": "Say hello to the other agents.",
         "body": "agent/skill.md"},
        {"kind": "command", "name": "hello", "description": "Say \"hello\" to an agent", "argument_hint": "<agent>",
         "allowed_commands": ["tg-hello"], "body": "agent/hello.md"}],
    "panels": [{"location": "agent-terminal", "label": "Hello", "page": "panel/index.html", "badge_action": "badge"}],
    "handle": {"admin_actions": ["reset"]},
    "settings": {"greeting": {"type": "text", "default": "hi", "label": "Greeting"},
                 "loud": {"type": "bool", "default": False, "label": "Shout"}},
}
DEL = object()


def mut(*changes, base=None) -> dict:
    """BASE_M with each (dotted path, value) set (DEL: removed). A path part that is a
    number indexes a list."""
    d = copy.deepcopy(base or BASE_M)
    for path, value in changes:
        parts = path.split(".")
        cur = d
        for p in parts[:-1]:
            cur = cur[int(p)] if isinstance(cur, list) else cur[p]
        last = parts[-1]
        if isinstance(cur, list):
            cur[int(last)] = value
        elif value is DEL:
            cur.pop(last, None)
        else:
            cur[last] = value
    return d


def mtext(*changes, version: str | None = None, base=None) -> str:
    d = mut(*changes, base=base)
    if version:
        d["version"] = version
    return toml(d)


def mdict(m: pl.Manifest) -> dict:
    d = dataclasses.asdict(m)
    d.pop("raw")
    return {"manifest": d, "summary": m.summary(), "files_needed": m.files_needed()}


BASE_MANIFEST = pl.parse_manifest(toml(BASE_M))

# ------------------------------------------------------------------ git sources
GIT_ENV = {**os.environ, "GIT_AUTHOR_DATE": "2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE": "2026-01-01T00:00:00Z",
           "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1"}


def sgit(repo: Path, *args: str) -> str:
    r = subprocess.run(["git", "-C", str(repo), "-c", "user.name=T", "-c", "user.email=t@example.com",
                        "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false", *args],
                       capture_output=True, text=True, check=True, env=GIT_ENV)
    return r.stdout.strip()


HANDLE = f"""#!{sys.executable}
import json, os, sys, time
call = json.load(sys.stdin)
action = call["request"]["action"]
if action == "file":
    print(json.dumps({{"error": "no such file"}}))
elif action == "badge":
    print(json.dumps({{"count": 3}}))
elif action == "echo":
    print(json.dumps({{"request": call["request"], "context": call["context"], "plugin": call.get("plugin")}}))
elif action == "sleep":
    time.sleep(30)
elif action == "big":
    sys.stdout.write("x" * 300000)
elif action == "text":
    print("not json")
elif action == "list":
    print("[1, 2]")
elif action == "fail":
    sys.exit(4)
elif action == "refuse":
    print(json.dumps({{"error": "no, not now"}}))
else:
    print(json.dumps({{"ok": action}}))
"""
SKILL_BODY = "Agents here: {{agents}}. Person: {{person}}. Greeting: {{settings.greeting}}.\n"
CMD_BODY = "Run `hello {{args}}` and say what it printed.\n"
SOURCE_FILES = {
    "bin/tg-hello": ("#!/bin/sh\necho hello\n", 0o755), "bin/tg-hi": ("#!/bin/sh\necho hi\n", 0o755),
    "agent/skill.md": (SKILL_BODY, 0o644), "agent/hello.md": (CMD_BODY, 0o644),
    "panel/index.html": ("<!doctype html><title>Hello</title><script src=panel.js></script>\n", 0o644),
    "panel/panel.js": ("console.log('hello');\n", 0o644), "handle": ("<the handler: HANDLE in record.py>", 0o755),
}
CATALOG = '[[plugin]]\nid = "hello"\nname = "Hello"\ndescription = "A plugin for the tests."\npath = "hello"\n'


class Source:
    """A plugin source in a temporary folder: catalog.toml and hello/, tagged hello/vX.Y.Z.
    Commit dates are fixed; commits are recorded as <COMMIT:label>."""

    def __init__(self, d: Path, name: str = "src", catalog: str = CATALOG):
        self.dir = d / name
        self.dir.mkdir()
        sgit(self.dir, "init", "-q", "-b", "main")
        (self.dir / "catalog.toml").write_text(catalog)
        self.url = "file://" + str(self.dir)
        self.name = name
        self.releases: list[str] = []

    def write(self, rel: str, text: str, mode: int = 0o644, folder: str = "hello") -> None:
        p = self.dir / folder / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text)
        os.chmod(p, mode)

    def release(self, version: str, text: str | None = None, extra: dict | None = None, label: str = "",
                folder: str = "hello") -> str:
        self.write("plugin.toml", text or mtext(version=version), folder=folder)
        for rel, (body, mode) in SOURCE_FILES.items():
            self.write(rel, HANDLE if rel == "handle" else body, mode, folder)
        for rel, body in (extra or {}).items():
            self.write(rel, body, folder=folder)
        sgit(self.dir, "add", "-A")
        sgit(self.dir, "commit", "-q", "-m", f"hello {version} {label}")
        sgit(self.dir, "tag", "-f", f"{folder}/v{version}")
        c = sgit(self.dir, "rev-parse", "HEAD")
        COMMITS.setdefault(c, f"{self.name}:{folder}@{version}{('/' + label) if label else ''}")
        self.releases.append(version)
        return c

    def setup(self) -> dict:
        return {"source": "a git repository (file://<TMP>/...) with catalog.toml (CATALOG) and hello/ "
                          "(the manifest built from BASE_M and SOURCE_FILES), tagged hello/v<version>",
                "releases": list(self.releases)}


# ------------------------------------------------------------------ tar archives
def tar_of(members: list[tuple]) -> io.BytesIO:
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w") as t:
        for name, kind, data, *mode in members:
            info = tarfile.TarInfo(name)
            if kind == "file":
                info.size, info.mode = len(data), (mode or [0o644])[0]
                t.addfile(info, io.BytesIO(data))
                continue
            info.type = {"dir": tarfile.DIRTYPE, "sym": tarfile.SYMTYPE, "link": tarfile.LNKTYPE,
                         "dev": tarfile.CHRTYPE, "fifo": tarfile.FIFOTYPE}[kind]
            if kind in ("sym", "link"):
                info.linkname = data
            t.addfile(info)
    buf.seek(0)
    return buf


def members_json(members):
    out = []
    for name, kind, data, *mode in members:
        m = {"name": name, "kind": kind}
        if kind == "file":
            if len(data) > 200:
                m["data"] = {"repeat": chr(data[0]), "size": len(data)}
            else:
                m["data"] = data.decode()
            m["mode"] = oct((mode or [0o644])[0])
        elif kind in ("sym", "link"):
            m["linkname"] = data
        out.append(m)
    return out


# ====================================================================== plugins.py
def record_plugins() -> int:
    M = Module("tinyguy.plugins", "plugins.json",
               "Manifest results are {manifest: the dataclass fields (raw omitted), summary: Manifest.summary(), "
               "files_needed}. parse_manifest's args[0] is the plugin.toml text exactly. Not covered: "
               "tinyguy_version() (reads the checkout's release tags) and compatible(m) without a version (same).")
    M.case("constants", "constants", lambda: {
        "API": pl.API, "ID_RE": pl.ID_RE.pattern, "VERSION_RE": pl.VERSION_RE.pattern, "PATH_RE": pl.PATH_RE.pattern,
        "ACTION_RE": pl.ACTION_RE.pattern, "SETTING_RE": pl.SETTING_RE.pattern, "AGENT_NAME_RE": pl.AGENT_NAME_RE.pattern,
        "CHOICE_RE": pl.CHOICE_RE.pattern, "LICENSE_RE": pl.LICENSE_RE.pattern, "HOMEPAGE_RE": pl.HOMEPAGE_RE.pattern,
        "REQUIRES_RE": pl.REQUIRES_RE.pattern, "REL_RE": pl.REL_RE.pattern, "LOCATIONS": pl.LOCATIONS,
        "SETTING_TYPES": pl.SETTING_TYPES, "TEMPLATE_VARS": pl.TEMPLATE_VARS, "RESERVED": pl.RESERVED,
        "MAX_MANIFEST": pl.MAX_MANIFEST, "MAX_TEXT_SETTING": pl.MAX_TEXT_SETTING, "FILE_ACTION": pl.FILE_ACTION,
        "MAX_FILE": pl.MAX_FILE, "MAX_FILE_ANSWER": pl.MAX_FILE_ANSWER, "MAX_FILE_PATH": pl.MAX_FILE_PATH,
        "FILE_TYPES": pl.FILE_TYPES, "ROOT_PATH": pl.ROOT_PATH, "REQUEST_DAYS": pl.REQUEST_DAYS,
        "empty_state": pl.empty_state()})

    # versions
    for v in ("1.0.0", "0.0.0", "10.20.30", "999999.0.1", "1000000.0.0", "01.0.0", "1.0", "1.0.0.0", "v1.0.0", "",
              "1.0.0-beta", " 1.0.0", "1.a.0", None):
        M.simple(f"version_tuple {v!r}", "plugins.version_tuple", pl.version_tuple, v)
    M.simple("tag_for", "plugins.tag_for", pl.tag_for, "messaging", "1.2.3")
    for path, tag in (("hello", "hello/v1.0.0"), ("hello", "hello/v1.0"), ("hello", "other/v1.0.0"),
                      ("hello", "hello/1.0.0"), ("hello", "hellox/v1.0.0"), ("he", "hello/v1.0.0"),
                      ("hello", "hello/v01.0.0"), ("hello", "hello/v"), ("a-b", "a-b/v0.0.1")):
        M.simple(f"version_of_tag {path} {tag}", "plugins.version_of_tag", pl.version_of_tag, path, tag)

    # names
    for n in ("tg-hello", "tg-a", "tg-", "tg-Hello", "hello", "tg--x", "tg-" + "a" * 31, "tg-" + "a" * 32, "tg-a_b",
              "tg-0x"):
        M.simple(f"command_name_ok {n}", "plugins.command_name_ok", pl.command_name_ok, n)
    for pid, n in (("hello", "hello"), ("hello", "tinyguy-hello"), ("hello", "hello-world"),
                   ("hello", "tinyguy-hello-x"), ("hello", "hellox"), ("hello", "tinyguy-hellox"),
                   ("hello", "other"), ("hello", "tinyguy")):
        M.simple(f"skill_name_ok {pid} {n}", "plugins.skill_name_ok", pl.skill_name_ok, pid, n)
    for v, lim, empty in (("hello", 10, False), ("", 10, False), ("", 10, True), ("   ", 10, False), ("a\nb", 10, False),
                          ("abcdefghijk", 10, False), ("é ü", 10, False), ("a\tb", 10, False), ("a\x7fb", 10, False),
                          ("a​b", 10, False), (5, 10, False), ("tab ", 10, False)):
        M.simple(f"_one_line {v!r} {lim} {empty}", "plugins._one_line", pl._one_line, v, lim, empty)

    # Setting.check
    settings = [("bool", (), [True, False, 0, 1, "true", None]),
                ("choice", ("a", "b c"), ["a", "b c", "c", "", 1]),
                ("text", (), ["hi", "", "a" * 200, "a" * 201, "a\nb", 5, "é"])]
    for typ, choices, values in settings:
        s = pl.Setting("k", typ, None, "L", choices)
        for v in values:
            M.case(f"Setting.check {typ} {v!r}", "plugins.Setting.check", lambda s=s, v=v: s.check(v),
                   [v], setup={"setting": {"key": "k", "type": typ, "default": None, "label": "L", "choices": choices}})

    # parse_manifest: valid ones
    def pm(name, text, expect_id="", note=""):
        M.case(name, "plugins.parse_manifest", lambda: pl.parse_manifest(text, expect_id), [text, expect_id],
               conv=mdict, note=note)

    pm("manifest: the tests' manifest", toml(BASE_M))
    pm("manifest: expect_id matches", toml(BASE_M), "hello")
    minimal = {k: BASE_M[k] for k in ("id", "name", "version", "description", "license", "homepage", "requires")}
    pm("manifest: minimal (no extension points)", toml(minimal))
    pm("manifest: one skill only", mtext(("agent_files", [BASE_M["agent_files"][0]]), ("commands", DEL),
                                         ("panels", DEL), ("handle", DEL), ("settings", DEL)))
    pm("manifest: two skills and two commands", mtext(("agent_files", [
        {"kind": "skill", "name": "hello", "description": "d", "body": "a.md"},
        {"kind": "skill", "name": "hello-two", "description": "d", "body": "b.md"},
        {"kind": "command", "name": "one", "description": "d", "body": "c.md"},
        {"kind": "command", "name": "two", "description": "d", "body": "d/e.md", "argument_hint": ""}])))
    pm("manifest: one command only", mtext(("agent_files", [BASE_M["agent_files"][1]]), ("settings", DEL)))
    pm("manifest: panels in every location", mtext(("panels", [
        {"location": "agent-terminal", "label": "A", "page": "panel/a.html"},
        {"location": "card", "label": "B", "page": "panel/b/c.html"},
        {"location": "system-tab", "label": "C", "page": "panel/c.html"}])))
    pm("manifest: files serve and google_fonts", mtext(("files", {"serve": True, "google_fonts": True})))
    pm("manifest: files all false", mtext(("files", {"serve": False, "google_fonts": False})))
    pm("manifest: files empty table", mtext(("files", {})))
    pm("manifest: google_fonts only", mtext(("files", {"google_fonts": True}), ("handle", DEL), ("panels", DEL)))
    pm("manifest: handle with no admin actions", mtext(("handle", {})))
    pm("manifest: one setting (choice)", mtext(("settings", {"mode": {"type": "choice", "default": "b",
                                                                      "label": "Mode", "choices": ["a", "b", "C d"]}})))
    pm("manifest: settings empty table", mtext(("settings", {})))
    pm("manifest: one command name", mtext(("commands", {"names": ["tg-x"]}), ("agent_files", DEL)))
    pm("manifest: no commands names (empty list)", mtext(("commands", {"names": []}), ("agent_files", DEL)))
    pm("manifest: version with large parts", mtext(("version", "123456.0.99")))
    pm("manifest: requires with spaces", mtext(("requires.tinyguy", ">=  1.2.3")))
    pm("manifest: homepage with port and query", mtext(("homepage", "https://example.com:8443/a/b?x=1&y=%20#top")))
    pm("manifest: homepage host only", mtext(("homepage", "https://example.com")))
    pm("manifest: license with dots and plus", mtext(("license", "GPL-2.0+")))
    pm("manifest: unicode name", mtext(("name", "Héllo wörld")))
    pm("manifest: id two letters", mtext(("id", "ab"), ("agent_files", DEL)))
    pm("manifest: text setting default empty", mtext(("settings.greeting.default", "")))
    pm("manifest: 20 commands", mtext(("commands", {"names": [f"tg-c{i}" for i in range(20)]}), ("agent_files", DEL)))

    # parse_manifest: refusals
    refusals = [
        ("larger than 64 KB", toml(BASE_M) + "#" * (64 * 1024)),
        ("invalid TOML", "id = \n"),
        ("invalid TOML (unterminated)", 'id = "hello\n'),
        ("TOML too deep", "x = " + "[" * 2000 + "]" * 2000 + "\n"),
        ("reserved user_services", mtext(("user_services", {"a": 1}))),
        ("reserved hooks", mtext(("hooks", []))),
        ("unknown key", mtext(("extra", 1), ("zzz", 2))),
        ("missing license", mtext(("license", DEL))),
        ("missing several", toml({"id": "hello"})),
        ("id not text", mtext(("id", 5))),
        ("id upper case", mtext(("id", "Hello"))),
        ("id one letter", mtext(("id", "h"))),
        ("id starts with a digit", mtext(("id", "1hello"))),
        ("version not text", mtext(("version", 1))),
        ("version two numbers", mtext(("version", "1.0"))),
        ("requires not a table", mtext(("requires", "x"))),
        ("requires unknown key", mtext(("requires.other", 1))),
        ("requires missing plugin_api", mtext(("requires.plugin_api", DEL))),
        ("requires tinyguy a number", mtext(("requires.tinyguy", 18))),
        ("requires tinyguy no >=", mtext(("requires.tinyguy", "0.18.0"))),
        ("requires tinyguy >", mtext(("requires.tinyguy", ">0.18.0"))),
        ("plugin_api text", mtext(("requires.plugin_api", "1"))),
        ("plugin_api bool", mtext(("requires.plugin_api", True))),
        ("plugin_api zero", mtext(("requires.plugin_api", 0))),
        ("plugin_api 2", mtext(("requires.plugin_api", 2))),
        ("homepage http", mtext(("homepage", "http://example.com"))),
        ("homepage too long", mtext(("homepage", "https://example.com/" + "a" * 290))),
        ("homepage with space", mtext(("homepage", "https://example.com/a b"))),
        ("homepage a number", mtext(("homepage", 1))),
        ("license with space", mtext(("license", "MIT or GPL"))),
        ("license empty", mtext(("license", ""))),
        ("commands not a table", mtext(("commands", ["tg-x"]))),
        ("commands missing names", mtext(("commands", {}))),
        ("commands unknown key", mtext(("commands", {"names": [], "other": 1}))),
        ("commands names not a list", mtext(("commands", {"names": "tg-x"}))),
        ("commands upper case", mtext(("commands", {"names": ["tg-Hello"]}))),
        ("commands twice", mtext(("commands", {"names": ["tg-a", "tg-a"]}), ("agent_files", DEL))),
        ("commands not tg-", mtext(("commands", {"names": ["hello", "ls"]}), ("agent_files", DEL))),
        ("commands 21", mtext(("commands", {"names": [f"tg-c{i}" for i in range(21)]}))),
        ("handle not a table", mtext(("handle", True))),
        ("handle unknown key", mtext(("handle", {"x": 1}))),
        ("handle admin_actions bad", mtext(("handle", {"admin_actions": ["Reset"]}))),
        ("handle admin_actions twice", mtext(("handle", {"admin_actions": ["a", "a"]}))),
        ("files not bool", mtext(("files", {"serve": "yes"}))),
        ("files unknown key", mtext(("files", {"other": True}))),
        ("files serve without handle", mtext(("files", {"serve": True}), ("handle", DEL), ("panels", DEL))),
        ("files serve file admin-only", mtext(("files", {"serve": True}), ("handle", {"admin_actions": ["file"]}))),
        ("agent_files a table", mtext(("agent_files", {"kind": "skill"}))),
        ("agent_files 21", mtext(("agent_files", [{"kind": "command", "name": f"c{i}", "description": "d",
                                                    "body": "a.md"} for i in range(21)]))),
        ("agent_files unknown key", mtext(("agent_files.0.extra", 1))),
        ("agent_files missing body", mtext(("agent_files.0.body", DEL))),
        ("agent_files kind bad", mtext(("agent_files.0.kind", "prompt"))),
        ("agent_files name bad", mtext(("agent_files.1.name", "Hello"))),
        ("agent_files name a number", mtext(("agent_files.1.name", 5))),
        ("agent_files skill name", mtext(("agent_files.0.name", "greeter"))),
        ("agent_files twice", mtext(("agent_files", [BASE_M["agent_files"][1], BASE_M["agent_files"][1]]))),
        ("agent_files body not md", mtext(("agent_files.0.body", "agent/skill.txt"))),
        ("agent_files body upper case", mtext(("agent_files.0.body", "agent/Skill.md"))),
        ("agent_files body parent", mtext(("agent_files.0.body", "../skill.md"))),
        ("agent_files body absolute", mtext(("agent_files.0.body", "/skill.md"))),
        ("agent_files allowed_commands stray", mtext(("agent_files.1.allowed_commands", ["tg-hello", "tg-other", "x"]))),
        ("agent_files allowed_commands bad", mtext(("agent_files.1.allowed_commands", ["Tg"]))),
        ("agent_files skill argument_hint", mtext(("agent_files.0.argument_hint", "x"))),
        ("agent_files skill allowed_commands", mtext(("agent_files.0.allowed_commands", ["tg-hello"]))),
        ("agent_files skill empty allowed_commands", mtext(("agent_files.0.allowed_commands", []))),
        ("agent_files description too long", mtext(("agent_files.0.description", "d" * 501))),
        ("agent_files description empty", mtext(("agent_files.0.description", " "))),
        ("agent_files argument_hint too long", mtext(("agent_files.1.argument_hint", "a" * 81))),
        ("agent_files argument_hint newline", mtext(("agent_files.1.argument_hint", "a\nb"))),
        ("panels a table", mtext(("panels", {"location": "card"}))),
        ("panels 6", mtext(("panels", [{"location": "card", "label": "L", "page": "panel/a.html"}] * 6))),
        ("panels unknown key", mtext(("panels.0.size", 1))),
        ("panels missing page", mtext(("panels.0.page", DEL))),
        ("panels location bad", mtext(("panels.0.location", "sidebar"))),
        ("panels page outside panel/", mtext(("panels.0.page", "index.html"))),
        ("panels page not html", mtext(("panels.0.page", "panel/index.htm"))),
        ("panels page a number", mtext(("panels.0.page", 1))),
        ("panels badge without handle", mtext(("handle", DEL))),
        ("panels badge bad name", mtext(("panels.0.badge_action", "Badge"))),
        ("panels badge on a card", mtext(("panels.0.location", "card"))),
        ("panels badge admin-only", mtext(("handle", {"admin_actions": ["badge"]}))),
        ("panels label too long", mtext(("panels.0.label", "L" * 31))),
        ("settings not a table", mtext(("settings", [1]))),
        ("settings 21", mtext(("settings", {f"s{i}": {"type": "bool", "default": True, "label": "L"} for i in range(21)}))),
        ("settings key bad", mtext(("settings", {"Greeting": {"type": "bool", "default": True, "label": "L"}}))),
        ("settings unknown key", mtext(("settings.loud.help", "x"))),
        ("settings missing label", mtext(("settings.loud.label", DEL))),
        ("settings type bad", mtext(("settings.loud.type", "number"))),
        ("settings choice no choices", mtext(("settings", {"m": {"type": "choice", "default": "a", "label": "L"}}))),
        ("settings choice empty choices", mtext(("settings", {"m": {"type": "choice", "default": "a", "label": "L",
                                                                   "choices": []}}))),
        ("settings choice bad choice", mtext(("settings", {"m": {"type": "choice", "default": "a", "label": "L",
                                                                "choices": ["a", "b/c"]}}))),
        ("settings choices on bool", mtext(("settings.loud.choices", ["a"]))),
        ("settings label too long", mtext(("settings.loud.label", "L" * 101))),
        ("settings bool default text", mtext(("settings.loud.default", "false"))),
        ("settings choice default not a choice", mtext(("settings", {"m": {"type": "choice", "default": "z",
                                                                          "label": "L", "choices": ["a"]}}))),
        ("settings text default newline", mtext(("settings.greeting.default", "a\nb"))),
        ("settings text default too long", mtext(("settings.greeting.default", "a" * 201))),
        ("name too long", mtext(("name", "N" * 61))),
        ("name empty", mtext(("name", ""))),
        ("description newline", mtext(("description", "a\nb"))),
        ("description too long", mtext(("description", "d" * 301))),
    ]
    for name, text in refusals:
        pm(f"manifest refused: {name}", text)
    pm("manifest refused: expect_id differs", toml(BASE_M), "other")

    # compatible, effective_settings, check_settings, extension points
    for t in ((0, 17, 9), (0, 18, 0), (0, 18, 1), (1, 0, 0)):
        M.case(f"compatible {t}", "plugins.compatible", lambda t=t: pl.compatible(BASE_MANIFEST, t),
               [{"manifest_text": toml(BASE_M)}, list(t)])
    for saved in (None, {}, {"greeting": "yo"}, {"greeting": "a\nb", "loud": True}, {"loud": "yes", "other": 1},
                  {"greeting": 5}):
        M.case(f"effective_settings {saved!r}", "plugins.effective_settings",
               lambda saved=saved: pl.effective_settings(BASE_MANIFEST, saved), [{"manifest_text": toml(BASE_M)}, saved])
    for values in ({}, {"greeting": "yo"}, {"loud": True, "greeting": ""}, {"nope": 1}, {"b": 1, "a": 2},
                   {"loud": "yes"}, {"greeting": "a\nb"}, "x", [1], {"greeting": "a" * 201}):
        M.case(f"check_settings {values!r}", "plugins.check_settings",
               lambda values=values: pl.check_settings(BASE_MANIFEST, values), [{"manifest_text": toml(BASE_M)}, values])
    M.case("Manifest.setting greeting", "plugins.Manifest.setting", lambda: BASE_MANIFEST.setting("greeting"),
           [{"manifest_text": toml(BASE_M)}, "greeting"])
    M.case("Manifest.setting missing", "plugins.Manifest.setting", lambda: BASE_MANIFEST.setting("x"),
           [{"manifest_text": toml(BASE_M)}, "x"])

    # catalog
    def cat(name, text):
        M.case(name, "plugins.parse_catalog", lambda: pl.parse_catalog(text), [text])
    entry = {"id": "hello", "name": "Hello", "description": "A plugin.", "path": "hello"}
    cat("catalog: one plugin", toml({"plugin": [entry]}))
    cat("catalog: empty file", "")
    cat("catalog: two plugins", toml({"plugin": [entry, {"id": "messaging", "name": "Messaging",
                                                        "description": "Talk.", "path": "msg-1"}]}))
    for name, text in (
            ("too large", "#" * (256 * 1024 + 1)),
            ("invalid TOML", "[[plugin]\n"),
            ("unknown top key", toml({"other": 1})),
            ("plugin not a list", toml({"plugin": "x"})),
            ("plugin a table", "[plugin]\nid = \"hello\"\n"),
            ("201 plugins", toml({"plugin": [dict(entry, id=f"p{i}", path=f"p{i}") for i in range(201)]})),
            ("unknown key", toml({"plugin": [dict(entry, extra=1)]})),
            ("missing path", toml({"plugin": [{k: v for k, v in entry.items() if k != "path"}]})),
            ("bad id", toml({"plugin": [dict(entry, id="Hello")]})),
            ("id a number", toml({"plugin": [dict(entry, id=1)]})),
            ("bad path", toml({"plugin": [dict(entry, path="a/b")]})),
            ("path upper case", toml({"plugin": [dict(entry, path="Hello")]})),
            ("id twice", toml({"plugin": [entry, dict(entry, path="other")]})),
            ("path twice", toml({"plugin": [entry, dict(entry, id="other")]})),
            ("name too long", toml({"plugin": [dict(entry, name="n" * 61)]})),
            ("description newline", toml({"plugin": [dict(entry, description="a\nb")]}))):
        cat(f"catalog refused: {name}", text)

    # the state file
    d = fresh("state")

    def rs(name, content, fn="plugins.read_state", func=pl.read_state, kind="file"):
        p = d / f"{len(M.cases)}.json"
        if kind == "file":
            p.write_text(content)
        elif kind == "dir":
            p.mkdir()
        M.case(name, fn, lambda: func(p), [str(p)],
               setup={"file": str(p), "content": content} if kind == "file" else {"file": str(p), "kind": kind})
    for fn, func in (("plugins.read_state", pl.read_state), ("plugins.read_state_or_empty", pl.read_state_or_empty)):
        rs(f"{fn}: no file", None, fn, func, kind="missing")
        rs(f"{fn}: a folder", None, fn, func, kind="dir")
        rs(f"{fn}: valid", json.dumps({"installed": {"hello": {"version": "1.0.0"}}, "pins": {"u": {"hello@1.0.0": "c"}}}),
           fn, func)
        rs(f"{fn}: extra keys dropped", json.dumps({"installed": {}, "other": 1}), fn, func)
        rs(f"{fn}: not JSON", "{", fn, func)
        rs(f"{fn}: a list", "[]", fn, func)
        rs(f"{fn}: a part of the wrong shape", json.dumps({"pins": []}), fn, func)
        rs(f"{fn}: null part", json.dumps({"settings": None}), fn, func)
        rs(f"{fn}: empty file", "", fn, func)
    for name, content in (("valid", '{"a": 1}'), ("a list", "[1]"), ("not JSON", "x")):
        rs(f"read_json: {name}", content, "plugins.read_json", pl.read_json)
    rs("read_json: no file", None, "plugins.read_json", pl.read_json, kind="missing")

    def wj():
        p = d / "sub" / "w.json"
        pl.write_json(p, {"b": 1, "a": {"y": [1, 2], "x": "é"}})
        return {"text": p.read_text(), "mode": oct(stat.S_IMODE(p.stat().st_mode)), "listing": listing(p.parent)}
    M.case("write_json: indent 1, sorted keys, 644, parent made", "plugins.write_json", wj,
           [str(d / "sub" / "w.json"), {"b": 1, "a": {"y": [1, 2], "x": "é"}}])

    def ws():
        p = d / "ws" / "plugins.json"
        pl.write_state(pl.empty_state(), p)
        return p.read_text()
    M.case("write_state: empty state", "plugins.write_state", ws, [pl.empty_state(), str(d / "ws" / "plugins.json")])

    def lock_busy():
        p = d / "lk" / "plugins.json"
        with pl.locked(p):
            with pl.locked(p, wait=False):
                return "got it"
    M.case("locked: held elsewhere, no wait", "plugins.locked", lock_busy, [str(d / "lk" / "plugins.json")],
           {"wait": False}, setup={"held": "the same lock, by another open file"})

    def lock_free():
        p = d / "lk2" / "plugins.json"
        with pl.locked(p, wait=False):
            pass
        return listing(p.parent)
    M.case("locked: free (the lock file beside plugins.json)", "plugins.locked", lock_free,
           [str(d / "lk2" / "plugins.json")], {"wait": False})

    # installed plugins
    root = Path("/opt/tinyguy/plugins")
    for pid, v in (("hello", "current"), ("hello", "1.0.0"), ("Hello", "1.0.0"), ("hello", "1.0"), ("hello", "../x"),
                   ("h", "current"), ("hello", "")):
        M.simple(f"plugin_dir {pid} {v}", "plugins.plugin_dir", pl.plugin_dir, pid, v, root)
    r = fresh("inst")
    (r / "hello" / "1.0.0").mkdir(parents=True)
    (r / "hello" / "1.0.0" / "plugin.toml").write_text(toml(BASE_M))
    (r / "other" / "1.0.0").mkdir(parents=True)
    (r / "other" / "1.0.0" / "plugin.toml").write_text(toml(BASE_M))
    (r / "bad" / "1.0.0").mkdir(parents=True)
    (r / "bad" / "1.0.0" / "plugin.toml").write_text("id = 1\n")
    os.symlink("1.0.0", r / "hello" / "current")
    setup = {"root": str(r), "files": {"hello/1.0.0/plugin.toml": "BASE_M", "hello/current": "-> 1.0.0",
                                       "other/1.0.0/plugin.toml": "BASE_M (id hello)", "bad/1.0.0/plugin.toml": "id = 1"}}
    for pid, v in (("hello", "1.0.0"), ("hello", "current"), ("hello", "2.0.0"), ("other", "1.0.0"),
                   ("bad", "1.0.0"), ("nope", "current"), ("BAD", "current")):
        M.case(f"installed_manifest {pid} {v}", "plugins.installed_manifest",
               lambda pid=pid, v=v: pl.installed_manifest(pid, v, r), [pid, v, str(r)], setup=setup, conv=mdict)
    for on, installed in ((["hello", "other"], ["hello"]), ([], ["hello"]), (["bb", "aa"], ["aa", "bb", "cc"])):
        conf = fresh("conf") / "config.toml"
        text = f'domain = "example.com"\n\n[plugins]\non = {tv(on)}\n'
        conf.write_text(text)
        st = dict(pl.empty_state(), installed={p: {"version": "1.0.0"} for p in installed})
        M.case(f"on_plugins on={on} installed={installed}", "plugins.on_plugins",
               lambda conf=conf, st=st: pl.on_plugins(cfg.load(conf), st), [{"config_text": text}, st])

    # paths and types
    for rel in ("a", "a/b.md", "", "/a", "a/", "a//b", "./a", "a/./b", "a/../b", "..", ".hidden", "a\x00b", "a b/c",
                5, None, "ünï/x"):
        M.simple(f"safe_rel {rel!r}", "plugins.safe_rel", pl.safe_rel, rel, conv=lambda x: None if x is None else str(x))
    for path in ("index.html", "a/b/c.png", "", "/a", "a\\b", "a//b", "./a", "a/../b", ".git/config", "a/.env",
                 "a\x01b", "a\x7fb", "a\tb", "x" * 1024, "x" * 1025, "/".join(["a"] * 32), "/".join(["a"] * 33),
                 "a" * 255, "a" * 256, "dir/" + "a" * 256, "é/ü.txt", 5, None, "a/", "a b.html", "a?b#c"):
        M.simple(f"file_rel {path!r}"[:120], "plugins.file_rel", pl.file_rel, path)
    for t in ("text/html", "TEXT/HTML", "text/html; charset=latin1", " image/png ", "application/javascript",
              "image/svg+xml", "application/octet-stream", "", None, 5, "x" * 101, "font/woff2;", "video/webm",
              "application/x-sh", "text/javascript"):
        M.simple(f"file_type {t!r}"[:80], "plugins.file_type", pl.file_type, t)
    return M.save()


# ====================================================================== pluginstore.py
def record_pluginstore() -> int:
    M = Module("tinyguy.pluginstore", "pluginstore.json",
               "Git-backed cases use local file:// sources made by Source in record.py (fixed commit dates; "
               "commits shown as <COMMIT:label>); TRUSTED_OWNERS includes the account running the recorder "
               "except where a case says otherwise. Results that are folders are listing()s: [rel, kind, mode or "
               "link target]. Not covered: fetch over https (network), MAX_CACHE and MAX_TAGS limits (need very "
               "large sources), git timeouts.")
    M.case("constants", "constants", lambda: {
        "COMMIT_RE": ps.COMMIT_RE.pattern, "MAX_FILES": ps.MAX_FILES, "MAX_FILE": ps.MAX_FILE,
        "MAX_TOTAL": ps.MAX_TOTAL, "MAX_DEPTH": ps.MAX_DEPTH, "NAME_PART_RE": ps.NAME_PART_RE.pattern,
        "GIT_TIMEOUT": ps.GIT_TIMEOUT, "FETCH_TIMEOUT": ps.FETCH_TIMEOUT, "MAX_TAGS": ps.MAX_TAGS,
        "MAX_CACHE": ps.MAX_CACHE})
    M.simple("git_env", "pluginstore.git_env", ps.git_env)
    for url in ("https://github.com/treehousetim/tinyguy-plugins", "file:///srv/plugins", ""):
        M.simple(f"cache_dir {url!r}", "pluginstore.cache_dir", ps.cache_dir, url, Path("/var/lib/tinyguy/plugin-sources"))

    with mock.patch.object(ps, "TRUSTED_OWNERS", {0, UID}):
        d = fresh("store")
        M.simple("check_file_source: missing folder", "pluginstore.check_file_source", ps.check_file_source,
                 f"file://{d}/missing")
        open_dir = d / "open"
        open_dir.mkdir()
        os.chmod(open_dir, 0o777)
        M.simple("check_file_source: a folder others may write", "pluginstore.check_file_source",
                 ps.check_file_source, f"file://{open_dir}", setup={"mode": "0o777"})
        gw = d / "gw"
        gw.mkdir()
        os.chmod(gw, 0o775)
        M.simple("check_file_source: group-writable folder", "pluginstore.check_file_source",
                 ps.check_file_source, f"file://{gw}", setup={"mode": "0o775"})
        ok_dir = d / "ok"
        ok_dir.mkdir()
        M.simple("check_file_source: private folder", "pluginstore.check_file_source", ps.check_file_source,
                 f"file://{ok_dir}")
        os.symlink(ok_dir, d / "link")
        M.simple("check_file_source: through a link of an owner's", "pluginstore.check_file_source",
                 ps.check_file_source, f"file://{d}/link")
    with mock.patch.object(ps, "TRUSTED_OWNERS", {0}):
        mine = fresh("notroot")
        def not_roots():
            try:
                ps.check_file_source(f"file://{mine}")
            except pl.PluginError as e:
                raise pl.PluginError(re.sub(r"^(file://\S+): \S+ must", r"\1: <FOLDER> must", str(e))) from None
        M.case("check_file_source: a folder root doesn't own", "pluginstore.check_file_source",
               not_roots, [f"file://{mine}"],
               setup={"TRUSTED_OWNERS": [0]},
               note="the folder named is the first on the way root doesn't own: machine-dependent above <TMP>; "
                    "the recorder runs in a per-user temp folder; <FOLDER> stands for it")

    for url in ("ssh://git@example.com/x", "https://example.com/a/../b", "file:///a/../b", "", "ext::sh -c x",
                "--upload-pack=x", "https://example.com/x y"):
        M.simple(f"fetch refused {url!r}", "pluginstore.fetch", ps.fetch, url, Path("/nonexistent/cache"))

    with mock.patch.object(ps, "TRUSTED_OWNERS", {0, UID}):
        d = fresh("git")
        src = Source(d)
        c1 = src.release("1.0.0")
        src.release("1.1.0")
        sgit(src.dir, "tag", "-a", "-m", "annotated", "hello/v1.2.0")       # annotated, on 1.1.0's commit
        sgit(src.dir, "tag", "other")
        cache = d / "cache"
        repo = ps.fetch(src.url, cache)
        setup = dict(src.setup(), extra_tags=["hello/v1.2.0 (annotated, at 1.1.0's commit)", "other (at 1.1.0's commit)"])
        M.case("fetch: a file:// source (clone, then the cache's listing)", "pluginstore.fetch",
               lambda: {"repo": repo, "is_cache_dir": repo == ps.cache_dir(src.url, cache),
                        "cache_mode": oct(stat.S_IMODE(cache.stat().st_mode))}, [src.url, str(cache)], setup=setup)
        M.case("fetch: again (fetch only)", "pluginstore.fetch", lambda: ps.fetch(src.url, cache),
               [src.url, str(cache)], setup=setup)
        M.case("head", "pluginstore.head", lambda: ps.head(repo), ["<the fetched cache>"], setup=setup)
        M.case("tags (annotated followed)", "pluginstore.tags", lambda: ps.tags(repo), ["<the fetched cache>"],
               setup=setup)
        for rel, commit, limit in (("catalog.toml", c1, 256 * 1024), ("hello/plugin.toml", c1, 256 * 1024),
                                   ("hello", c1, 256 * 1024), ("missing.toml", c1, 256 * 1024),
                                   ("catalog.toml", c1, 10), ("../x", c1, 1024), ("catalog.toml", "abc", 1024),
                                   ("catalog.toml", "0" * 40, 1024), ("/etc/passwd", c1, 1024),
                                   ("hello/plugin.toml", c1, 1024)):
            M.case(f"read_file {rel} limit={limit} commit={'c1' if commit == c1 else commit}", "pluginstore.read_file",
                   lambda rel=rel, commit=commit, limit=limit: ps.read_file(repo, commit, rel, limit),
                   ["<the fetched cache>", commit, rel, limit], setup=setup)

        st = pl.empty_state()
        M.case("pin: first sight", "pluginstore.pin", lambda: [ps.pin(st, "u", "hello", "1.0.0", "a" * 40), st["pins"]],
               [{"pins": {}}, "u", "hello", "1.0.0", "a" * 40])
        M.case("pin: again with another commit", "pluginstore.pin",
               lambda: [ps.pin(st, "u", "hello", "1.0.0", "b" * 40), st["pins"]],
               [{"pins": {"u": {"hello@1.0.0": "a" * 40}}}, "u", "hello", "1.0.0", "b" * 40])
        M.case("pinned_path: first sight", "pluginstore.pinned_path",
               lambda: [ps.pinned_path(st, "u", "hello", "hello"), st["paths"]], [{"paths": {}}, "u", "hello", "hello"])
        M.case("pinned_path: again with another folder", "pluginstore.pinned_path",
               lambda: [ps.pinned_path(st, "u", "hello", "moved"), st["paths"]],
               [{"paths": {"u": {"hello": "hello"}}}, "u", "hello", "moved"])

        st = pl.empty_state()
        M.case("scan: first look (pins recorded)", "pluginstore.scan",
               lambda: {"scan": ps.scan(src.url, repo, st, TG), "state": st}, [src.url, "<the fetched cache>",
                                                                               pl.empty_state(), list(TG)], setup=setup)
        M.case("scan: an old Tiny Guy (nothing compatible)", "pluginstore.scan",
               lambda: ps.scan(src.url, repo, pl.empty_state(), (0, 17, 0)),
               [src.url, "<the fetched cache>", pl.empty_state(), [0, 17, 0]], setup=setup)
        moved = pl.empty_state()
        moved["pins"][src.url] = {"hello@1.0.0": "f" * 40}
        moved["paths"][src.url] = {}
        M.case("scan: a moved tag", "pluginstore.scan", lambda: ps.scan(src.url, repo, moved, TG),
               [src.url, "<the fetched cache>", {"pins": {"<url>": {"hello@1.0.0": "f" * 40}}}, list(TG)], setup=setup)
        pmoved = pl.empty_state()
        pmoved["paths"][src.url] = {"hello": "old-hello"}
        M.case("scan: a plugin whose folder moved", "pluginstore.scan", lambda: ps.scan(src.url, repo, pmoved, TG),
               [src.url, "<the fetched cache>", {"paths": {"<url>": {"hello": "old-hello"}}}, list(TG)], setup=setup)
        M.case("newest: of the first scan", "pluginstore.newest",
               lambda: ps.newest(ps.scan(src.url, repo, pl.empty_state(), TG)["plugins"][0]),
               [{"plugin": "the first scan's hello"}], setup=setup)
        for name, vs in (("none", []), ("moved first", [{"version": "2.0.0", "compatible": True, "moved": True, "error": ""},
                                                        {"version": "1.0.0", "compatible": True, "moved": False,
                                                         "error": ""}]),
                         ("incompatible", [{"version": "1.0.0", "compatible": False, "moved": False, "error": ""}]),
                         ("error", [{"version": "1.0.0", "compatible": True, "moved": False, "error": "x"}])):
            M.simple(f"newest: {name}", "pluginstore.newest", ps.newest, {"versions": vs})

        # a broken source: version_info and scan errors
        d2 = fresh("git2")
        bad = Source(d2, "bad")
        bad.release("1.0.0", text=mtext(version="1.0.1"), label="says 1.0.1")
        bad.release("2.0.0", text=mtext(("id", "other"), version="2.0.0"), label="says id other")
        bad.release("3.0.0", text="id = \n", label="invalid TOML")
        sgit(bad.dir, "tag", "hello/vx")
        sgit(bad.dir, "tag", "hello/v1.0")
        brepo = ps.fetch(bad.url, d2 / "cache")
        M.case("scan: versions with errors (tag says 1.0.0, 2.0.0 id other, 3.0.0 bad TOML)", "pluginstore.scan",
               lambda: ps.scan(bad.url, brepo, pl.empty_state(), TG), [bad.url, "<the fetched cache>", pl.empty_state(),
                                                                       list(TG)],
               setup=dict(bad.setup(), extra_tags=["hello/vx", "hello/v1.0"]))
        d3 = fresh("git3")
        nocat = Source(d3, "nocat", catalog="[[plugin]]\nid = 1\n")
        nocat.release("1.0.0")
        nrepo = ps.fetch(nocat.url, d3 / "cache")
        M.case("scan: a bad catalog", "pluginstore.scan", lambda: ps.scan(nocat.url, nrepo, pl.empty_state(), TG),
               [nocat.url, "<the fetched cache>", pl.empty_state(), list(TG)],
               setup=dict(nocat.setup(), catalog="[[plugin]]\\nid = 1\\n"))
        d4 = fresh("git4")
        empty = d4 / "empty"
        empty.mkdir()
        sgit(empty, "init", "-q", "-b", "main")
        erepo = ps.fetch("file://" + str(empty), d4 / "cache")
        M.case("head: a source with no commits", "pluginstore.head", lambda: ps.head(erepo), ["<the fetched cache>"],
               setup={"source": "an empty git repository"})
        M.case("scan: a source with no commits", "pluginstore.scan",
               lambda: ps.scan("file://" + str(empty), erepo, pl.empty_state(), TG),
               ["file://<TMP>/.../empty", "<the fetched cache>", pl.empty_state(), list(TG)],
               setup={"source": "an empty git repository"})
        M.simple("fetch: not a git repository", "pluginstore.fetch", ps.fetch, f"file://{d4}", d4 / "cache2",
                 setup={"source": "a folder that isn't a git repository"})

        # install_version, set_current, current_version, remove_version, remove_all
        root = d / "opt"
        entry = pl.CatalogEntry("hello", "Hello", "A plugin for the tests.", "hello")
        c11 = next(c for c, l in COMMITS.items() if l == "src:hello@1.1.0")
        M.case("install_version 1.0.0", "pluginstore.install_version",
               lambda: (lambda r: {"manifest_id": r[0].id, "version": r[0].version, "dir": r[1],
                                   "listing": listing(root)})(ps.install_version(repo, entry, "1.0.0", c1, root)),
               ["<the fetched cache>", dataclasses.asdict(entry), "1.0.0", c1, str(root)], setup=setup)
        M.case("install_version 1.0.0 again (replaced)", "pluginstore.install_version",
               lambda: (lambda r: listing(root))(ps.install_version(repo, entry, "1.0.0", c1, root)),
               ["<the fetched cache>", dataclasses.asdict(entry), "1.0.0", c1, str(root)], setup=setup)
        M.case("install_version: tag says 1.1.0, asked 1.0.0", "pluginstore.install_version",
               lambda: ps.install_version(repo, entry, "1.0.0", c11, root),
               ["<the fetched cache>", dataclasses.asdict(entry), "1.0.0", c11, str(root)], setup=setup)
        M.case("archive: bad commit", "pluginstore.archive", lambda: ps.archive(repo, "xyz", "hello", root / "z"),
               ["<the fetched cache>", "xyz", "hello", str(root / "z")])
        M.case("archive: bad path", "pluginstore.archive", lambda: ps.archive(repo, c1, "../x", root / "z"),
               ["<the fetched cache>", c1, "../x", str(root / "z")])
        M.case("archive: unknown commit", "pluginstore.archive",
               lambda: ps.archive(repo, "0" * 40, "hello", root / "zz"), ["<the fetched cache>", "0" * 40, "hello",
                                                                         str(root / "zz")])
        M.case("set_current 1.0.0", "pluginstore.set_current",
               lambda: (ps.set_current("hello", "1.0.0", root), listing(root / "hello"))[1],
               ["hello", "1.0.0", str(root)], setup={"installed": ["1.0.0"]})
        M.case("set_current: not installed", "pluginstore.set_current", lambda: ps.set_current("hello", "9.9.9", root),
               ["hello", "9.9.9", str(root)], setup={"installed": ["1.0.0"]})
        M.case("set_current: bad version", "pluginstore.set_current", lambda: ps.set_current("hello", "x", root),
               ["hello", "x", str(root)])
        M.case("current_version", "pluginstore.current_version", lambda: ps.current_version("hello", root),
               ["hello", str(root)], setup={"current": "-> 1.0.0"})
        M.case("current_version: none", "pluginstore.current_version", lambda: ps.current_version("nope", root),
               ["nope", str(root)])
        (root / "odd").mkdir()
        os.symlink("../elsewhere", root / "odd" / "current")
        M.case("current_version: a link that isn't a version", "pluginstore.current_version",
               lambda: ps.current_version("odd", root), ["odd", str(root)], setup={"current": "-> ../elsewhere"})
        M.case("current_version: bad id", "pluginstore.current_version", lambda: ps.current_version("Bad", root),
               ["Bad", str(root)])
        ps.install_version(repo, entry, "1.1.0", c11, root)
        M.case("remove_version: the current one stays", "pluginstore.remove_version",
               lambda: (ps.remove_version("hello", "1.0.0", root), listing(root / "hello"))[1],
               ["hello", "1.0.0", str(root)], setup={"installed": ["1.0.0", "1.1.0"], "current": "1.0.0"},
               conv=lambda x: sorted({e[0].split("/")[0] for e in x}))
        M.case("remove_version: another goes", "pluginstore.remove_version",
               lambda: (ps.remove_version("hello", "1.1.0", root), listing(root / "hello"))[1],
               ["hello", "1.1.0", str(root)], setup={"installed": ["1.0.0", "1.1.0"], "current": "1.0.0"},
               conv=lambda x: sorted({e[0].split("/")[0] for e in x}))
        M.case("remove_version: empty version does nothing", "pluginstore.remove_version",
               lambda: (ps.remove_version("hello", "", root), listing(root / "hello"))[1], ["hello", "", str(root)],
               conv=lambda x: sorted({e[0].split("/")[0] for e in x}))
        M.case("remove_version: bad version", "pluginstore.remove_version",
               lambda: ps.remove_version("hello", "../x", root), ["hello", "../x", str(root)])
        M.case("remove_all", "pluginstore.remove_all",
               lambda: (ps.remove_all("hello", root), sorted(os.listdir(root)))[1], ["hello", str(root)],
               setup={"plugins": ["hello", "odd"]})
        M.case("remove_all: bad id", "pluginstore.remove_all", lambda: ps.remove_all("../x", root), ["../x", str(root)])

    # check_tree
    t = fresh("tree")
    for rel, (body, mode) in SOURCE_FILES.items():
        p = t / "good" / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(body)
        os.chmod(p, mode)
    shutil.copytree(t / "good", t / "noexec")
    os.chmod(t / "noexec" / "bin" / "tg-hi", 0o644)
    shutil.copytree(t / "good", t / "missing")
    os.unlink(t / "missing" / "panel" / "index.html")
    shutil.copytree(t / "good", t / "linked")
    os.unlink(t / "linked" / "agent" / "skill.md")
    os.symlink("hello.md", t / "linked" / "agent" / "skill.md")
    shutil.copytree(t / "good", t / "dirhandle")
    os.unlink(t / "dirhandle" / "handle")
    (t / "dirhandle" / "handle").mkdir()
    for name in ("good", "noexec", "missing", "linked", "dirhandle"):
        M.case(f"check_tree: {name}", "pluginstore.check_tree", lambda name=name: ps.check_tree(t / name, BASE_MANIFEST),
               [str(t / name), {"manifest_text": toml(BASE_M)}], setup={"tree": listing(t / name)})

    # extract
    big = b"x" * (10 * 1024 * 1024 + 1)
    cases = [
        ("plain files and folders", [("p/", "dir", None), ("p/bin/", "dir", None),
                                     ("p/bin/x", "file", b"#!/bin/sh\n", 0o775), ("p/a.txt", "file", b"a", 0o666)]),
        ("files without their folders", [("p/a/b/c.txt", "file", b"c"), ("p/d", "file", b"d", 0o700)]),
        ("hidden names allowed", [("p/.well", "file", b"w"), ("p/_x+y-z.1", "file", b"y")]),
        ("a symbolic link", [("p/", "dir", None), ("p/l", "sym", "/etc/passwd")]),
        ("a hard link", [("p/a", "file", b"a"), ("p/l", "link", "p/a")]),
        ("a device", [("p/dev", "dev", None)]),
        ("a fifo", [("p/f", "fifo", None)]),
        ("outside the path", [("q/a", "file", b"a")]),
        ("a prefix that isn't the folder", [("pp/a", "file", b"a")]),
        ("a .. part", [("p/../x", "file", b"a")]),
        ("a . part", [("p/./x", "file", b"a")]),
        ("an empty part", [("p//x", "file", b"a")]),
        ("a name with a space", [("p/a b", "file", b"a")]),
        ("a name with a colon", [("p/a:b", "file", b"a")]),
        ("a name of a lone dot-dash", [("p/.-x", "file", b"a")]),
        ("too deep", [("p/" + "/".join(["d"] * 13), "file", b"a")]),
        ("deep enough", [("p/" + "/".join(["d"] * 12), "file", b"a")]),
        ("a file too large", [("p/big", "file", big)]),
        ("a file and a folder of the same name", [("p/a", "file", b"a"), ("p/a/b", "file", b"b")]),
        ("the same file twice", [("p/a", "file", b"a"), ("p/a", "file", b"b")]),
        ("only the folder itself", [("p", "dir", None)]),
    ]
    for name, members in cases:
        dest = fresh("x") / "out"

        def run(members=members, dest=dest):
            written = ps.extract(tar_of(members), "p", dest)
            return {"written": written, "listing": listing(dest)}
        M.case(f"extract: {name}", "pluginstore.extract", run, [{"tar": members_json(members)}, "p", "<new folder>"],
               note="the result's listing is of the new folder")
    many = [(f"p/f{i}", "file", b"") for i in range(ps.MAX_FILES + 1)]
    M.case("extract: too many files", "pluginstore.extract",
           lambda: ps.extract(tar_of(many), "p", fresh("x") / "out"),
           [{"tar": f"{ps.MAX_FILES + 1} empty files p/f0 .. p/f{ps.MAX_FILES}"}, "p", "<new folder>"])
    total = [(f"p/f{i}", "file", b"x" * (9 * 1024 * 1024)) for i in range(6)]
    M.case("extract: too many bytes in all", "pluginstore.extract",
           lambda: ps.extract(tar_of(total), "p", fresh("x") / "out"),
           [{"tar": "six files p/f0 .. p/f5 of 9 MB each (x)"}, "p", "<new folder>"])
    ex = fresh("x")
    (ex / "out").mkdir()
    M.case("extract: the folder exists already", "pluginstore.extract",
           lambda: ps.extract(tar_of([("p/a", "file", b"a")]), "p", ex / "out"),
           [{"tar": [{"name": "p/a", "kind": "file", "data": "a"}]}, "p", str(ex / "out")])
    for name, path in (("hello/a", "hello"), ("hello", "hello"), ("hello/", "hello"), ("other/a", "hello"),
                       ("hello/../a", "hello"), ("hello/a/.git", "hello"), ("hello/" + "/".join(["a"] * 13), "hello"),
                       ("hello/" + "a" * 100, "hello"), ("hello/" + "a" * 101, "hello"), ("hello/.a", "hello"),
                       ("hello/..a", "hello"), ("hello/ü", "hello")):
        M.simple(f"_member_rel {name[:60]!r}", "pluginstore._member_rel", ps._member_rel, name, path,
                 conv=lambda x: None if x is None else str(x))
    return M.save()


# ====================================================================== pluginapply.py
def record_pluginapply() -> int:
    M = Module("tinyguy.pluginapply", "pluginapply.json",
               "Manifest args are given as {manifest_text}. Command links point at "
               "<root>/<id>/current/bin/<name>. call_handler runs the handler as the account running the "
               "recorder (scope=False; no systemd). Not covered: use_scope() (true only as root on a systemd "
               "machine), call_handler as root or in a systemd scope, _kill's scope stop.")
    M.case("constants", "constants", lambda: {
        "MAX_ANSWER": pa.MAX_ANSWER, "MAX_REQUEST": pa.MAX_REQUEST, "HANDLER_TIMEOUT": pa.HANDLER_TIMEOUT,
        "SYSTEM_DIRS": pa.SYSTEM_DIRS, "SCOPE_LIMITS": pa.SCOPE_LIMITS, "LEGACY_MARKS": pa.LEGACY_MARKS,
        "VAR_RE": pa.VAR_RE.pattern, "ARGS_TEXT": pa.ARGS_TEXT, "PLUGIN_FILES": ag.PLUGIN_FILES})
    for pid in ("hello", "messaging"):
        M.simple(f"mark {pid}", "pluginapply.mark", pa.mark, pid)
        M.simple(f"mark_lines {pid}", "pluginapply.mark_lines", pa.mark_lines, pid)
    M.simple("link_target", "pluginapply.link_target", pa.link_target, "hello", "tg-hello", Path("/opt/tinyguy/plugins"))
    M.simple("link_target: bad id", "pluginapply.link_target", pa.link_target, "Hello", "tg-hello",
             Path("/opt/tinyguy/plugins"))

    MT = {"manifest_text": toml(BASE_M)}
    m = BASE_MANIFEST
    # commands
    d = fresh("cmd")
    sysd = d / "sbin"
    sysd.mkdir()
    (sysd / "tg-hi").write_text("")
    (sysd / "tg-dead").symlink_to("/nonexistent")
    root = Path("/opt/tinyguy/plugins")
    M.simple("blocked_commands", "pluginapply.blocked_commands", pa.blocked_commands,
             ["tg-hello", "tg-hi", "tg-dead"], (str(d / "none"), str(sysd)),
             setup={"system_dirs": {"sbin": ["tg-hi (file)", "tg-dead (dangling link)"]}})
    empty_sys = (str(d / "none"),)

    def cc(name, mm, others, bin_files=None, system_dirs=empty_sys, args_m=MT):
        b = fresh("bin")
        for n, kind in (bin_files or {}).items():
            if kind == "file":
                (b / n).write_text("x")
            else:
                os.symlink(kind, b / n)
        M.case(name, "pluginapply.check_commands", lambda: pa.check_commands(mm, others, b, root, system_dirs),
               [args_m, others, "<bin>", str(root), system_dirs],
               setup={"bin": bin_files or {}, "system_dirs": "sbin holds tg-hi" if system_dirs != empty_sys else "empty"})
    cc("check_commands: free", m, {})
    cc("check_commands: its own records", m, {"tg-hello": "hello"})
    cc("check_commands: another plugin's", m, {"tg-hi": "other"})
    cc("check_commands: a file in bin", m, {}, {"tg-hello": "file"})
    cc("check_commands: its own link in bin", m, {}, {"tg-hello": "/opt/tinyguy/plugins/hello/current/bin/tg-hello"})
    cc("check_commands: someone else's link", m, {}, {"tg-hello": "/opt/tinyguy/plugins/other/current/bin/tg-hello"})
    cc("check_commands: a dangling link", m, {}, {"tg-hi": "/nowhere"})
    cc("check_commands: on root's PATH", m, {}, system_dirs=(str(d / "none"), str(sysd)))
    cc("check_commands: a bad name", dataclasses.replace(m, commands=("ls",)), {},
       args_m={"manifest_text": toml(BASE_M), "commands replaced by": ["ls"]})

    def lc():
        b = fresh("bin") / "bin"
        r = pa.link_commands(m, {}, b, root)
        r2 = pa.link_commands(m, {}, b, root)
        return {"names": r, "again": r2, "bin": listing(b), "bin_mode": oct(stat.S_IMODE(b.stat().st_mode))}
    M.case("link_commands (twice: the second keeps the links)", "pluginapply.link_commands", lc,
           [MT, {}, "<bin, not there yet>", str(root)])

    def lc_bad():
        b = fresh("bin")
        (b / "tg-hi").write_text("x")
        return pa.link_commands(m, {}, b, root)
    M.case("link_commands: refused (a file in the way)", "pluginapply.link_commands", lc_bad,
           [MT, {}, "<bin with a file tg-hi>", str(root)])

    def uc():
        b = fresh("bin")
        pa.link_commands(m, {}, b, root)
        os.symlink("/opt/tinyguy/plugins/other/current/bin/tg-other", b / "tg-other")
        (b / "tg-file").write_text("x")
        gone = pa.unlink_commands("hello", ["tg-hello", "tg-other", "tg-file", "tg-missing", "", ".", "..", "a/b", 5,
                                            "tg-hi"], b, root)
        return {"removed": gone, "bin": listing(b)}
    M.case("unlink_commands", "pluginapply.unlink_commands", uc,
           ["hello", ["tg-hello", "tg-other", "tg-file", "tg-missing", "", ".", "..", "a/b", 5, "tg-hi"], "<bin>",
            str(root)], setup={"bin": "hello's two links, tg-other (another plugin's link), tg-file (a file)"})

    # agent files
    M.case("agent_paths", "pluginapply.agent_paths", lambda: pa.agent_paths(m), [MT])
    M.case("own_dirs", "pluginapply.own_dirs", lambda: pa.own_dirs(m), [MT])
    none_m = pl.parse_manifest(toml({k: BASE_M[k] for k in ("id", "name", "version", "description", "license",
                                                             "homepage", "requires")}))
    M.case("agent_paths: none", "pluginapply.agent_paths", lambda: pa.agent_paths(none_m), [{"manifest": "minimal"}])
    vals = {"agents": "claude, codex", "person": "pat@example.com", "args": "$ARGUMENTS", "settings.greeting": "hi"}
    for t in ("plain", "{{agents}}", "{{ agents }}", "{{person}} and {{args}}", "{{settings.greeting}}!",
              "{{nope}}", "{{}}", "{{settings.other}}", "{agents}", "{{{agents}}}", "{{ag ents}}", "{{a-b.c_d}}",
              "{{agents}}{{agents}}", "{{\nagents\n}}", "{{ person}}"):
        M.simple(f"fill {t!r}", "pluginapply.fill", pa.fill, t, vals)
    for t in ("plain", 'say "hi"', "back\\slash", "tab\there", "new\nline", "é ü 日本", "del\x7f", "\x00", "emoji 😀"):
        M.simple(f"_q {t!r}", "pluginapply._q", pa._q, t)
    for agents, person, s in ((["claude", "codex"], "pat@example.com", {"greeting": "hi", "loud": False}),
                              ([], "a\nb\tc", {"loud": True}), (["agy"], "x" * 300, {"n": 5, "t": "  a   b  "}),
                              (["claude"], "pat", {"c": "a\x00b​c"})):
        M.simple(f"template_values {agents} {person[:10]!r}", "pluginapply.template_values", pa.template_values,
                 agents, person, s)
    values = pa.template_values(["claude", "grok"], "pat@example.com", {"greeting": "hi", "loud": False})
    for agent in ag.PLUGIN_FILES:
        for f in m.agent_files:
            body = SKILL_BODY if f.kind == "skill" else CMD_BODY
            M.simple(f"render_file {agent} {f.kind}", "pluginapply.render_file", pa.render_file, "hello", agent, f, body,
                     values)
    odd = pl.AgentFile("command", "odd", "Odd \"one\" é\x7f", "a.md", "", ("tg-a", "tg-b"))
    for agent in ("claude", "grok"):
        M.simple(f"render_file {agent} command, no hint, two allowed", "pluginapply.render_file", pa.render_file,
                 "hello", agent, odd, "Body {{args}}", values)
    M.simple("render_file: unknown variable", "pluginapply.render_file", pa.render_file, "hello", "claude",
             m.agent_files[0], "{{secret}}", values)

    pdir = fresh("pdir")
    (pdir / "agent").mkdir()
    (pdir / "agent" / "skill.md").write_text(SKILL_BODY)
    (pdir / "agent" / "hello.md").write_text(CMD_BODY)
    psetup = {"plugin_dir": {"agent/skill.md": SKILL_BODY, "agent/hello.md": CMD_BODY}}
    for agents in (["claude"], ["claude", "codex", "grok", "agy"], [], ["claude", "nope"]):
        M.case(f"render_files {agents}", "pluginapply.render_files",
               lambda agents=agents: pa.render_files(m, pdir, agents, "pat@example.com", {"greeting": "yo", "loud": True}),
               [MT, "<plugin dir>", agents, "pat@example.com", {"greeting": "yo", "loud": True}], setup=psetup)
    M.case("check_templates: fine", "pluginapply.check_templates", lambda: pa.check_templates(m, pdir), [MT, "<plugin dir>"],
           setup=psetup)
    bdir = fresh("pdir")
    (bdir / "agent").mkdir()
    (bdir / "agent" / "skill.md").write_text("{{settings.nope}}")
    (bdir / "agent" / "hello.md").write_text(CMD_BODY)
    M.case("check_templates: unknown variable", "pluginapply.check_templates", lambda: pa.check_templates(m, bdir),
           [MT, "<plugin dir>"], setup={"plugin_dir": {"agent/skill.md": "{{settings.nope}}", "agent/hello.md": CMD_BODY}})
    M.case("check_templates: a missing body", "pluginapply.check_templates",
           lambda: pa.check_templates(m, fresh("pdir")), [MT, "<empty plugin dir>"])

    # person_plan and sync_person
    r = fresh("opt")
    vdir = r / "hello" / "1.0.0"
    vdir.mkdir(parents=True)
    (vdir / "plugin.toml").write_text(toml(BASE_M))
    shutil.copytree(pdir / "agent", vdir / "agent")
    conf = fresh("conf") / "config.toml"
    ctext = 'domain = "example.com"\n\n[plugins]\non = ["hello"]\n\n[agents]\ngrok = true\n'
    conf.write_text(ctext)
    c = cfg.load(conf)
    st = dict(pl.empty_state(), installed={"hello": {"version": "1.0.0"}}, settings={"hello": {"greeting": "yo"}},
              agent_paths={"gone": [".claude/skills/gone/SKILL.md", ".claude/commands/gone.md"]})
    plan_setup = {"config_text": ctext, "root": {"hello/1.0.0/plugin.toml": "BASE_M", **{
        f"hello/1.0.0/{k}": v for k, v in psetup["plugin_dir"].items()}}}
    M.case("person_plan", "pluginapply.person_plan", lambda: pa.person_plan(c, st, "pat@example.com", r),
           [{"config_text": ctext}, st, "pat@example.com", "<root>"], setup=plan_setup)
    M.case("person_plan only=gone", "pluginapply.person_plan",
           lambda: pa.person_plan(c, st, "pat@example.com", r, only="gone"),
           [{"config_text": ctext}, st, "pat@example.com", "<root>"], {"only": "gone"}, setup=plan_setup)
    st_off = dict(pl.empty_state(), installed={"hello": {"version": "1.0.0"}})
    c_off = dataclasses.replace(c, plugins=dataclasses.replace(c.plugins, on=()))
    M.case("person_plan: nothing on, nothing recorded", "pluginapply.person_plan",
           lambda: pa.person_plan(c_off, st_off, "pat@example.com", r),
           [{"config_text": ctext.replace('on = ["hello"]', "on = []")}, st_off, "pat@example.com", "<root>"],
           setup=plan_setup)

    home = fresh("home")
    (home / ".claude" / "skills" / "gone").mkdir(parents=True)
    (home / ".claude" / "skills" / "gone" / "SKILL.md").write_text("x\n" + pa.mark_lines("gone")[0] + "\n")
    (home / ".claude" / "commands").mkdir(parents=True)
    (home / ".claude" / "commands" / "hello.md").write_text("my own\n")
    (home / ".claude" / "commands" / "gone.md").write_text("mine, quoting tinyguy:gone\n")

    def direct_run_as(unix, fn, *args, timeout=0):
        return fn(*args)

    def sp():
        lines = pa.sync_person(ME, str(home), "pat@example.com", c, st, direct_run_as, r)
        files = {str(p.relative_to(home)): p.read_text() for p in sorted(home.rglob("*")) if p.is_file()}
        return {"lines": lines, "home": files}
    M.case("sync_person", "pluginapply.sync_person", sp,
           ["<USER>", "<home>", "pat@example.com", {"config_text": ctext}, st, "<run_as: calls the function itself>",
            "<root>"],
           setup=dict(plan_setup, home={".claude/skills/gone/SKILL.md": "x\\n<mark line of gone>\\n",
                                        ".claude/commands/hello.md": "my own\\n (the person's own)",
                                        ".claude/commands/gone.md": "mine, quoting tinyguy:gone\\n"}),
           note="run_as here calls agents.u_sync_marked in-process (the job uses provision.run_as as the person)")

    # handler_env, handler_command
    pw = pwd.struct_passwd(("pat", "x", 1001, 1002, "Pat", "/home/pat", "/bin/bash"))
    pwj = {"pw_name": "pat", "pw_uid": 1001, "pw_gid": 1002, "pw_dir": "/home/pat"}
    clear = {k: "" for k in ("TINYGUY_CONFIG", "TINYGUY_PLUGINS_STATE", "TINYGUY_PLUGINS_DIR")}
    with mock.patch.dict(os.environ, clear):
        M.simple("handler_env: no test paths", "pluginapply.handler_env", pa.handler_env, pw, "hello",
                 Path("/opt/tinyguy/plugins/hello/1.0.0"), setup={"environ": clear})
    tp = {"TINYGUY_CONFIG": "/etc/tinyguy/test.toml", "TINYGUY_PLUGINS_STATE": "/srv/plugins.json",
          "TINYGUY_PLUGINS_DIR": "", "TINYGUY_PLUGINS_JOB": "/srv/job.json"}
    with mock.patch.dict(os.environ, tp):
        M.simple("handler_env: test paths passed on", "pluginapply.handler_env", pa.handler_env, pw, "hello",
                 Path("/opt/tinyguy/plugins/hello/1.0.0"), setup={"environ": tp})
    M.case("handler_command: no scope", "pluginapply.handler_command",
           lambda: pa.handler_command(pw, Path("/opt/x/handle"), "tinyguy-plugin-hello-abc", False),
           [pwj, "/opt/x/handle", "tinyguy-plugin-hello-abc", False])
    M.case("handler_command: scope", "pluginapply.handler_command",
           lambda: pa.handler_command(pw, Path("/opt/x/handle"), "tinyguy-plugin-hello-abc", True),
           [pwj, "/opt/x/handle", "tinyguy-plugin-hello-abc", True])

    # call_handler (os.waitid is Linux-only: elsewhere _exited polls, which gives the same answers here)
    shim = contextlib.ExitStack()
    if not hasattr(os, "waitid"):
        shim.enter_context(mock.patch.object(pa, "_exited", lambda proc: proc.poll() is not None))
    hdir = fresh("handler")
    (hdir / "handle").write_text(HANDLE)
    os.chmod(hdir / "handle", 0o755)
    ctx = {"login": "pat@example.com", "unix": "pat", "role": "member", "session": None, "settings": {}, "agents": []}
    for action, kw in (("hello", {}), ("badge", {}), ("echo", {}), ("refuse", {}), ("text", {}), ("list", {}),
                       ("fail", {}), ("big", {}), ("sleep", {"timeout": 1}), ("big", {"cap": 1024 * 1024}),
                       ("hello", {"cap": 5})):
        payload = {"api": 1, "plugin": {"id": "hello", "version": "1.0.0"}, "request": {"action": action}, "context": ctx}
        M.case(f"call_handler {action} {kw}", "pluginapply.call_handler",
               lambda payload=payload, kw=kw: pa.call_handler(ME, "hello", hdir, payload, scope=False, **kw),
               ["<USER>", "hello", "<plugin dir>", payload], {"scope": False, **kw},
               setup={"handle": "HANDLE in record.py (by action)"})
    M.case("call_handler: no handle program", "pluginapply.call_handler",
           lambda: pa.call_handler(ME, "hello", fresh("nohandle"), {"request": {"action": "x"}}, scope=False),
           ["<USER>", "hello", "<empty dir>", {"request": {"action": "x"}}], {"scope": False})
    M.case("call_handler: someone else (not root)", "pluginapply.call_handler",
           lambda: pa.call_handler("root", "hello", hdir, {"request": {"action": "x"}}, scope=False),
           ["root", "hello", "<plugin dir>", {"request": {"action": "x"}}], {"scope": False},
           note="the recorder doesn't run as root")
    M.case("call_handler: no such account", "pluginapply.call_handler",
           lambda: pa.call_handler("nobody-here-x", "hello", hdir, {}, scope=False),
           ["nobody-here-x", "hello", "<plugin dir>", {}], {"scope": False})
    shim.close()
    return M.save()


# ====================================================================== pluginapi.py
def record_pluginapi() -> int:
    M = Module("tinyguy.pluginapi", "pluginapi.json",
               "Terminal cases use a fake tmux (run=): setup.tmux maps a tmux subcommand to "
               "[returncode, stdout, stderr] (anything else: [0, '', '']); results are {value, calls} with every "
               "tmux call made ({args, stdin}). PASTE_DELAY is 0 while recording. The config's agents: "
               "claude and grok on. The person's list (sessions): one copy, web. Not covered: tmux() itself "
               "(runs tmux).")
    M.case("constants", "constants", lambda: {"API": pluginapi.API, "PASTE_DELAY": pluginapi.PASTE_DELAY,
                                              "OPTION_RE": pluginapi.OPTION_RE.pattern, "__all__": pluginapi.__all__})
    d = fresh("api")
    conf = d / "config.toml"
    ctext = 'domain = "example.com"\n\n[plugins]\non = ["hello", "off-one"]\n\n[agents]\ngrok = true\n'
    conf.write_text(ctext)
    lists_dir = d / "lists"
    lists.save(lists.PersonalList(ME, (cfg.Project("web", "acme/web", "web"),)), lists_dir)
    sessions_now = lists.load_mine(lists_dir).sessions
    tm = sessions_now[0].tmux_session
    add_repl(tm, "<TMUX:web>")
    state = d / "plugins.json"
    root = d / "opt"
    (root / "hello" / "1.0.0").mkdir(parents=True)
    (root / "hello" / "1.0.0" / "plugin.toml").write_text(toml(BASE_M))
    os.symlink("1.0.0", root / "hello" / "current")
    pl.write_state(dict(pl.empty_state(), installed={"hello": {"version": "1.0.0"}, "other": {"version": "1.0.0"}},
                        settings={"hello": {"greeting": "yo", "loud": "nope"}}), state)
    env_setup = {"config_text": ctext, "list": {"unix": "<USER>", "copies": [{"name": "web", "repo": "acme/web"}]},
                 "plugins.json": {"installed": ["hello", "other"], "settings": {"hello": {"greeting": "yo", "loud": "nope"}}},
                 "root": {"hello/1.0.0/plugin.toml": "BASE_M", "hello/current": "-> 1.0.0"}}
    real_load = cfg.load
    patches = [mock.patch.object(pluginapi._cfg, "load", lambda: real_load(conf)),
               mock.patch.object(lists, "LISTS_DIR", lists_dir),
               mock.patch.dict(os.environ, {"TINYGUY_LISTS_DIR": str(lists_dir)}),
               mock.patch.object(pl, "STATE", state), mock.patch.object(pl, "ROOT", root),
               mock.patch.object(pluginapi, "PASTE_DELAY", 0)]
    with contextlib.ExitStack() as stack:
        for p in patches:
            stack.enter_context(p)
        M.simple("agents", "pluginapi.agents", pluginapi.agents, setup=env_setup)
        M.simple("sessions", "pluginapi.sessions", pluginapi.sessions, setup=env_setup)
        for pid in ("hello", "other", "off-one", "nope"):
            M.simple(f"is_on {pid}", "pluginapi.is_on", pluginapi.is_on, pid, setup=env_setup)
        for pid in ("hello", "nope", "Bad"):
            M.simple(f"settings {pid}", "pluginapi.settings", pluginapi.settings, pid, setup=env_setup)

        def fake(script):
            calls = []

            def run(args, stdin=None, timeout=10):
                calls.append({"args": list(args), "stdin": stdin})
                rc, out, err = script.get(args[0], (0, "", ""))
                return subprocess.CompletedProcess(args, rc, out, err)
            return run, calls

        def term(name, fn, script, act, args=(), env_note=None):
            run, calls = fake(script)

            def call():
                return {"value": act(run), "calls": calls}
            M.case(name, fn, call, list(args), setup=dict(env_setup, tmux=script, **({"env": env_note} if env_note else {})))

        here = {"TMUX": "/tmp/tmux-1/default,1,0", "TMUX_PANE": "%1"}
        win = {"display-message": (0, f"{tm}\tclaude\n", ""), "list-windows": (0, "claude\ngrok\nbash\n", "")}
        term("Terminal.current: inside claude's window", "pluginapi.Terminal.current", win,
             lambda run: (lambda t: {"session": t.session, "window": t.window})(pluginapi.Terminal.current(here, run)),
             [here], env_note=here)
        term("Terminal.current: outside tmux", "pluginapi.Terminal.current", win,
             lambda run: pluginapi.Terminal.current({}, run), [{}])
        term("Terminal.current: no pane", "pluginapi.Terminal.current", win,
             lambda run: pluginapi.Terminal.current({"TMUX": "x"}, run), [{"TMUX": "x"}])
        term("Terminal.current: tmux fails", "pluginapi.Terminal.current", {"display-message": (1, "", "no server")},
             lambda run: pluginapi.Terminal.current(here, run), [here])
        term("Terminal.current: one field", "pluginapi.Terminal.current", {"display-message": (0, "only\n", "")},
             lambda run: pluginapi.Terminal.current(here, run), [here])
        term("Terminal.current: not an agent terminal", "pluginapi.Terminal.current",
             {"display-message": (0, "other\tclaude\n", "")}, lambda run: pluginapi.Terminal.current(here, run), [here])
        term("Terminal.current: not an agent's window", "pluginapi.Terminal.current",
             {"display-message": (0, f"{tm}\tbash\n", "")}, lambda run: pluginapi.Terminal.current(here, run), [here])
        term("Terminal.current: an agent that is off", "pluginapi.Terminal.current",
             {"display-message": (0, f"{tm}\tcodex\n", "")}, lambda run: pluginapi.Terminal.current(here, run), [here])
        term("Terminal.of: an agent terminal", "pluginapi.Terminal.of", {},
             lambda run: (lambda t: {"session": t.session, "window": t.window})(pluginapi.Terminal.of(tm, run)), [tm])
        term("Terminal.of: not one", "pluginapi.Terminal.of", {}, lambda run: pluginapi.Terminal.of("x", run), ["x"])
        T = pluginapi.Terminal
        term("agents_running", "pluginapi.Terminal.agents_running", win, lambda run: T(tm, "", run).agents_running())
        term("agents_running: tmux fails", "pluginapi.Terminal.agents_running", {"list-windows": (1, "claude\n", "")},
             lambda run: T(tm, "", run).agents_running())
        for agent in ("claude", "grok", "codex", "nope", "agy"):
            term(f"target {agent}", "pluginapi.Terminal.target", {"list-windows": (0, "claude\n", "")},
                 lambda run, agent=agent: T(tm, "", run).target(agent), [agent])
        for line in ("hello there", "two\nlines\tand tab", "é ü 😀", ""):
            term(f"type_into {line!r}", "pluginapi.Terminal.type_into", win,
                 lambda run, line=line: T(tm, "", run).type_into("claude", line), ["claude", line])
        for fail in ("load-buffer", "paste-buffer", "send-keys"):
            term(f"type_into: {fail} fails", "pluginapi.Terminal.type_into",
                 dict(win, **{fail: (1, "", "line one\nno such window\n")}),
                 lambda run: T(tm, "", run).type_into("claude", "hi"), ["claude", "hi"])
        term("type_into: fails with no message", "pluginapi.Terminal.type_into", dict(win, **{"send-keys": (1, "", "")}),
             lambda run: T(tm, "", run).type_into("claude", "hi"), ["claude", "hi"])
        term("type_into: not running", "pluginapi.Terminal.type_into", {"list-windows": (0, "bash\n", "")},
             lambda run: T(tm, "", run).type_into("claude", "hi"), ["claude", "hi"])
        cap = dict(win, **{"capture-pane": (0, "a\nb\nc\nd\n\n", "")})
        for n in (2, 10, 1, 0, 2001, 2000, "5", True):
            term(f"capture {n!r}", "pluginapi.Terminal.capture", cap,
                 lambda run, n=n: T(tm, "", run).capture("claude", n), ["claude", n])
        term("capture: tmux fails", "pluginapi.Terminal.capture", dict(win, **{"capture-pane": (1, "", "gone\n")}),
             lambda run: T(tm, "", run).capture("claude", 5), ["claude", 5])
        for name in ("@x", "@tinyguy_state", "x", "@X", "@" + "a" * 41, "@" + "a" * 42, "@a-b"):
            term(f"option {name}", "pluginapi.Terminal.option", {"show-options": (0, " value \n", "")},
                 lambda run, name=name: T(tm, "", run).option(name), [name])
        for name, value, rc in (("@x", "v", 0), ("@x", "", 0), ("@x", "a\nb", 0), ("@x", "v" * 201, 0), ("x", "v", 0),
                                ("@x", "v", 1), ("@x", "v" * 200, 0)):
            term(f"set_option {name} {value[:10]!r} rc={rc}", "pluginapi.Terminal.set_option",
                 {"set-option": (rc, "", "no session")},
                 lambda run, name=name, value=value: T(tm, "", run).set_option(name, value), [name, value])

    # the person's folders
    f = fresh("dirs")
    M.case("private_dir: new (parents too)", "pluginapi.private_dir",
           lambda: (lambda p: {"path": p, "listing": listing(f / "a")})(pluginapi.private_dir(f / "a" / "b" / "c")),
           [str(f / "a" / "b" / "c")])
    M.case("private_dir: existing private", "pluginapi.private_dir", lambda: pluginapi.private_dir(f / "a" / "b" / "c"),
           [str(f / "a" / "b" / "c")])
    (f / "open").mkdir(mode=0o755)
    os.chmod(f / "open", 0o755)
    M.case("private_dir: others may open it", "pluginapi.private_dir", lambda: pluginapi.private_dir(f / "open"),
           [str(f / "open")], setup={"mode": "0o755"})
    (f / "file").write_text("x")
    M.case("private_dir: a file", "pluginapi.private_dir", lambda: pluginapi.private_dir(f / "file"), [str(f / "file")])
    (f / "real").mkdir(mode=0o700)
    os.symlink(f / "real", f / "link")
    M.case("private_dir: a link", "pluginapi.private_dir", lambda: pluginapi.private_dir(f / "link"), [str(f / "link")])
    xdg = f / "xdg"
    xdg.mkdir(mode=0o700)
    tmp = f / "tmp"
    tmp.mkdir()
    add_repl(f"-{UID}", "-<UID>")
    for name, env in (("XDG_RUNTIME_DIR of mine", {"XDG_RUNTIME_DIR": str(xdg), "TINYGUY_PLUGIN_TMP": str(tmp)}),
                      ("XDG_RUNTIME_DIR missing", {"XDG_RUNTIME_DIR": str(f / "none"), "TINYGUY_PLUGIN_TMP": str(tmp)}),
                      ("XDG_RUNTIME_DIR a file", {"XDG_RUNTIME_DIR": str(f / "file"), "TINYGUY_PLUGIN_TMP": str(tmp)}),
                      ("no XDG_RUNTIME_DIR", {"TINYGUY_PLUGIN_TMP": str(tmp)})):
        M.simple(f"runtime_dir: {name}", "pluginapi.runtime_dir", pluginapi.runtime_dir, "hello", env)
    M.simple("runtime_dir: bad id", "pluginapi.runtime_dir", pluginapi.runtime_dir, "../x", {"TINYGUY_PLUGIN_TMP": str(tmp)})
    M.simple("runtime_dir: empty id", "pluginapi.runtime_dir", pluginapi.runtime_dir, "", {"TINYGUY_PLUGIN_TMP": str(tmp)})
    for name, env in (("XDG_STATE_HOME", {"XDG_STATE_HOME": str(f / "state"), "HOME": str(f / "home")}),
                      ("HOME", {"HOME": str(f / "home")}), ("empty XDG_STATE_HOME", {"XDG_STATE_HOME": "",
                                                                                     "HOME": str(f / "home2")})):
        M.simple(f"state_dir: {name}", "pluginapi.state_dir", pluginapi.state_dir, "hello", env)
    M.simple("state_dir: bad id", "pluginapi.state_dir", pluginapi.state_dir, "Hello", {"HOME": str(f / "home")})

    # handler
    def hello(req, ctx):
        return {"hi": req.get("name", ""), "login": ctx.get("login")}

    def refuse(req, ctx):
        raise pluginapi.Refused("not now")

    def listy(req, ctx):
        return [1]

    def boom(req, ctx):
        raise ValueError("boom")
    actions = {"hello": hello, "refuse": refuse, "list": listy, "boom": boom}
    call = {"api": 1, "plugin": {"id": "hello", "version": "1.0.0"}, "context": {"login": "pat@example.com"}}
    for name, text in (("ok", json.dumps(dict(call, request={"action": "hello", "name": "Pat"}))),
                       ("Refused", json.dumps(dict(call, request={"action": "refuse"}))),
                       ("not an object", json.dumps(dict(call, request={"action": "list"}))),
                       ("unknown action", json.dumps(dict(call, request={"action": "nope"}))),
                       ("no action", json.dumps(dict(call, request={}))),
                       ("no context", json.dumps({"request": {"action": "hello"}})),
                       ("not JSON", "{"), ("empty", ""), ("a list", "[]"), ("request not an object",
                                                                            json.dumps(dict(call, request="x"))),
                       ("action a list", json.dumps(dict(call, request={"action": ["hello"]}))),
                       ("another exception", json.dumps(dict(call, request={"action": "boom"})))):
        def run(text=text):
            out = io.StringIO()
            rc = pluginapi.handler(actions, io.StringIO(text), out)
            return {"exit": rc, "stdout": out.getvalue()}
        M.case(f"handler: {name}", "pluginapi.handler", run, ["<actions>", text],
               setup={"actions": {"hello": "returns {hi: request.name or '', login: context.login}",
                                  "refuse": "raises Refused('not now')", "list": "returns [1]",
                                  "boom": "raises ValueError('boom')"}})
    return M.save()


# ====================================================================== pluginjob.py
class Machine:
    """A machine as tests/test_plugins.py's PluginCase makes it: config, user list, users,
    the plugins' folders, a source, and the root helper."""

    def __init__(self, name: str, sources: int = 1):
        self.d = fresh(name)
        self.srcs = [Source(self.d, f"src{i}" if i else "src") for i in range(sources)]
        self.src = self.srcs[0]
        self.home = self.d / "home"
        self.home.mkdir()
        self.conf = self.d / "config.toml"
        urls = ", ".join(f'"{s.url}"' for s in self.srcs)
        self.conf.write_text(f'domain = "example.com"\n\n[plugins]\nsources = [{urls}]\non = []\n')
        self.lists_dir = self.d / "lists"
        lists.save(lists.PersonalList(ME, (cfg.Project("web", "acme/web", "web"),)), self.lists_dir)
        reg_path = self.d / "users.json"
        reg = usr.Registry.load(reg_path)
        reg.users += [usr.User(login="pat@example.com", unix=ME, role="member", status="active"),
                      usr.User(login="alice@example.com", unix="nobody-here-x", role="admin", status="active")]
        reg.save()
        self.w = pluginjob.Where(root=self.d / "opt", state=self.d / "plugins.json", index=self.d / "index.json",
                                 cache=self.d / "cache", bin=self.d / "bin", job=self.d / "job.json")
        self.w.bin.mkdir()
        files = {"config": self.conf, "env": self.d / "dns.env", "legacy": self.d / "do.env",
                 "state": self.d / "dns.json", "mail_env": self.d / "mail.env", "agents_state": self.d / "agents.json",
                 "agents_versions": self.d / "agents-versions.json"}
        self.h = provision.Helper(load_config=lambda: cfg.load(self.conf), registry_path=reg_path, dns_files=files,
                                  plugin_where=self.w, jobs_inline=True)
        self.stack = contextlib.ExitStack()
        for p in (mock.patch.object(lists, "LISTS_DIR", self.lists_dir),
                  mock.patch.dict(os.environ, {"TINYGUY_LISTS_DIR": str(self.lists_dir)}),
                  mock.patch.object(pl, "tinyguy_version", lambda: TG), mock.patch.object(provision, "audit", lambda *a: None),
                  mock.patch.object(provision.Helper, "_home", staticmethod(lambda u: self.home)),
                  mock.patch.object(provision, "account_exists", lambda unix: unix == ME),
                  mock.patch.object(pl, "STATE", self.w.state), mock.patch.object(pl, "ROOT", self.w.root),
                  mock.patch.object(ps, "TRUSTED_OWNERS", {0, UID})):
            self.stack.enter_context(p)
        for s in self.srcs:
            add_repl(s.url, f"file://<TMP>/<{s.name}>")

    def close(self):
        self.stack.close()

    def config_text(self) -> str:
        return self.conf.read_text()

    def run(self, kind, pid="", source="", version="", actor="alice@example.com", commit=""):
        return pluginjob.run(self.h, self.w, kind, pid, source, version, actor, commit)

    def commit_of(self, version, src=None):
        """The commit the source's tag hello/v<version> points to now (what an admin would see)."""
        return sgit((src or self.src).dir, "rev-parse", f"hello/v{version}^{{commit}}")

    def snapshot(self) -> dict:
        st = json.loads(self.w.state.read_text()) if self.w.state.exists() else None
        return {"state": st, "opt": listing(self.w.root), "bin": listing(self.w.bin),
                "plugins_on": list(cfg.load(self.conf).plugins.on),
                "home": sorted(str(p.relative_to(self.home)) for p in self.home.rglob("*") if p.is_file())}

    def setup(self, steps: list[str]) -> dict:
        return {"machine": "Machine in record.py: config with [plugins] sources = the source(s), on = []; users "
                           "pat@example.com (the account running the recorder, active) and alice@example.com "
                           "(admin, no account); Tiny Guy 0.18.0", "sources": [s.setup() for s in self.srcs],
                "steps": steps}


def record_pluginjob() -> int:
    M = Module("tinyguy.pluginjob", "pluginjob.json",
               "Job cases call pluginjob.run(helper, where, kind, id, source, version, actor, commit) on a Machine "
               "(record.py) and give {job: the job state it returns, after: snapshot of plugins.json, the plugins' "
               "folder, the command links, [plugins] on and the person's home files}. The commit argument is "
               "the reviewed commit (what an admin saw). People's files are written through provision.run_as as "
               "the account running the recorder. Not covered: unit_active() (systemctl), main()'s root-only "
               "paths (daily, requests, request, run as root), Where()'s defaults (environment paths).")
    M.case("constants", "constants", lambda: {"UNIT": pluginjob.UNIT, "OUTPUT_TAIL": pluginjob.OUTPUT_TAIL,
                                              "KINDS": pluginjob.KINDS})
    d = fresh("job")
    jf = d / "job.json"
    M.case("read_job: no file", "pluginjob.read_job", lambda: pluginjob.read_job(jf), [str(jf)])
    M.case("write_job then read_job", "pluginjob.write_job",
           lambda: (pluginjob.write_job({"running": True, "kind": "check"}, jf), pluginjob.read_job(jf), jf.read_text())[1:],
           [{"running": True, "kind": "check"}, str(jf)])
    for running, active in ((True, True), (True, False), (False, True)):
        jf2 = d / f"run-{running}-{active}.json"
        pluginjob.write_job({"running": running}, jf2)
        M.case(f"running: running={running} unit active={active}", "pluginjob.running",
               lambda jf2=jf2, active=active: pluginjob.running(jf2, lambda: active),
               [str(jf2), f"<active: returns {active}>"], setup={"job": {"running": running}})
    M.case("running: no file", "pluginjob.running", lambda: pluginjob.running(d / "none.json", lambda: True),
           [str(d / "none.json"), "<active: returns True>"])

    conf = d / "config.toml"
    ctext = 'domain = "example.com"\n\n[plugins]\non = ["aa", "hello", "bb"]\n'
    conf.write_text(ctext)
    c = cfg.load(conf)
    for pid, on in (("hello", True), ("hello", False), ("new", True), ("new", False)):
        M.case(f"_with_on {pid} {on}", "pluginjob._with_on", lambda pid=pid, on=on: pluginjob._with_on(c, pid, on).plugins.on,
               [{"config_text": ctext}, pid, on])
    st = dict(pl.empty_state(), installed={"aa": {}, "hello": {}, "bb": {}},
              commands={"aa": ["tg-a"], "hello": ["tg-hello"], "bb": ["tg-b1", "tg-b2"], "off": ["tg-off"]},
              agent_paths={"aa": [".claude/skills/aa/SKILL.md"]})
    for pid, key in (("hello", "commands"), ("xx", "commands"), ("aa", "agent_paths"), ("hello", "agent_paths")):
        M.case(f"_others {pid} {key}", "pluginjob._others", lambda pid=pid, key=key: pluginjob._others(c, st, pid, key),
               [{"config_text": ctext}, st, pid, key])

    now = 1_800_000_000
    for want in ({"since": now}, {"since": now - 30 * 86400}, {"since": now - 30 * 86400 - 1}, {}, {"since": "x"},
                 {"since": float(now - 31 * 86400)}, {"since": True}):
        M.simple(f"expired {want!r}", "pluginjob.expired", pluginjob.expired, want, now)

    def ver(v, commit, comp=True, moved=False, err="", name="Hello"):
        return {"version": v, "commit": commit, "compatible": comp, "moved": moved, "error": err,
                "manifest": {"name": name} if name else None}
    index = {"sources": [
        {"url": "https://example.com/a", "plugins": [
            {"id": "hello", "versions": [ver("2.0.0", "c" * 40, comp=False), ver("1.1.0", "b" * 40), ver("1.0.0", "a" * 40)]},
            {"id": "noname", "versions": [ver("1.0.0", "d" * 40, name="")]},
            {"id": "none", "versions": [ver("1.0.0", "e" * 40, moved=True)]}]},
        {"url": "https://example.com/b", "plugins": [{"id": "hello", "versions": [ver("9.0.0", "f" * 40)]}]}]}
    for src, pid in (("https://example.com/a", "hello"), ("https://example.com/b", "hello"),
                     ("https://example.com/a", "none"), ("https://example.com/a", "x"), ("https://example.com/c", "hello")):
        M.simple(f"newest_in {src[-1]} {pid}", "pluginjob.newest_in", pluginjob.newest_in, index, src, pid)
    M.simple("newest_in: empty index", "pluginjob.newest_in", pluginjob.newest_in, {}, "u", "hello")
    st2 = dict(pl.empty_state(), installed={
        "hello": {"version": "1.0.0", "source": "https://example.com/a"},
        "noname": {"version": "0.9.0", "source": "https://example.com/a"},
        "none": {"version": "0.1.0", "source": "https://example.com/a"},
        "same": {"version": "1.1.0", "source": "https://example.com/b"},
        "nosource": {"version": "1.0.0"}})
    M.simple("updates", "pluginjob.updates", pluginjob.updates, index, st2)
    st3 = dict(pl.empty_state(), pending={
        "hello": {"source": "https://example.com/a", "on": True, "since": 4102444800, "by": "installer"},
        "noname": {"source": "https://example.com/a", "since": 0},
        "none": {"source": "https://example.com/a", "on": 1, "since": 4102444800},
        "bare": {}})
    M.simple("requests", "pluginjob.requests", pluginjob.requests, index, st3,
             note="expired is computed against the current time: since 0 is expired, 4102444800 (2100) isn't")
    w = pluginjob.Where(root=d / "opt", state=d / "hr.json", index=d / "idx.json", cache=d / "cache", bin=d / "bin",
                        job=d / "job2.json")
    pl.write_state(st3, w.state)

    def hr():
        said = []
        lines = pluginjob.handle_requests(None, w, index, said.append)
        return {"lines": lines, "said": said}
    M.case("handle_requests", "pluginjob.handle_requests", hr, [None, "<where>", index, "<say>"],
           setup={"plugins.json": st3})

    def req(pid, source, on, by, pre=None):
        wq = pluginjob.Where(root=d / "opt", state=fresh("req") / "plugins.json", index=d / "i.json",
                             cache=d / "cache", bin=d / "bin", job=d / "j.json")
        if pre is not None:
            pl.write_state(pre, wq.state)
        pluginjob.request(wq, pid, source, on, by)
        return pl.read_state(wq.state)
    for args, pre in ((("hello", "https://GitHub.com/treehousetim/tinyguy-plugins.git/", True, "installer"), None),
                      (("hello", "file:///srv/plugins/", False, "alice@example.com"), None),
                      (("hello", "https://example.com/x", True, "x"), dict(pl.empty_state(), installed={"hello": {}})),
                      (("Bad", "https://example.com/x", True, "x"), None),
                      (("hello", "ssh://example.com/x", True, "x"), None)):
        M.case(f"request {args[0]} {args[1]}", "pluginjob.request", lambda args=args, pre=pre: req(*args, pre=pre),
               ["<where>", *args], setup={"plugins.json": pre} if pre else None)

    def rc():
        b = fresh("bin")
        sysd = fresh("sbin")
        (sysd / "tg-hi").write_text("")
        r = Path("/opt/tinyguy/plugins")
        pa.link_commands(BASE_MANIFEST, {}, b, r)
        wr = pluginjob.Where(root=r, state=fresh("rc") / "plugins.json", index=d / "i.json", cache=d / "cache", bin=b,
                             job=d / "j.json")
        pl.write_state(dict(pl.empty_state(), commands={"hello": ["tg-hello", "tg-hi"]}), wr.state)
        said, audits = [], []
        with mock.patch.object(pa.blocked_commands, "__defaults__", ((str(sysd),),)), \
                mock.patch.object(provision, "audit", lambda *a: audits.append(list(a))):
            gone = pluginjob.recheck_commands(wr, said.append)
        return {"unlinked": gone, "said": said, "audit": audits, "state": pl.read_state(wr.state), "bin": listing(b)}
    M.case("recheck_commands: tg-hi became a program on root's PATH", "pluginjob.recheck_commands", rc,
           ["<where>", "<say>"], setup={"bin": "hello's links tg-hello, tg-hi", "root's PATH": "a folder holding tg-hi",
                                        "plugins.json": {"commands": {"hello": ["tg-hello", "tg-hi"]}}})

    # save_settings
    sw = pluginjob.Where(root=d / "sopt", state=d / "s.json", index=d / "i.json", cache=d / "cache", bin=d / "bin",
                         job=d / "j.json")
    (sw.root / "hello" / "1.0.0").mkdir(parents=True)
    (sw.root / "hello" / "1.0.0" / "plugin.toml").write_text(toml(BASE_M))
    for vals in ({"greeting": "yo"}, {"loud": True}, {"nope": 1}, {"loud": "x"}, "x"):
        def ss(vals=vals):
            pl.write_state(dict(pl.empty_state(), installed={"hello": {"version": "1.0.0"}},
                                settings={"hello": {"greeting": "old", "stale": 1}}), sw.state)
            return {"returned": pluginjob.save_settings(sw, "hello", vals), "state_settings": pl.read_state(sw.state)["settings"]}
        M.case(f"save_settings {vals!r}", "pluginjob.save_settings", ss, ["<where>", "hello", vals],
               setup={"plugins.json": {"installed": {"hello": {"version": "1.0.0"}},
                                       "settings": {"hello": {"greeting": "old", "stale": 1}}},
                      "root": {"hello/1.0.0/plugin.toml": "BASE_M"}})
    M.case("save_settings: not installed", "pluginjob.save_settings",
           lambda: (pl.write_state(pl.empty_state(), sw.state), pluginjob.save_settings(sw, "hello", {}))[1],
           ["<where>", "hello", {}])

    # main
    jm = d / "main-job.json"
    pluginjob.write_job({"running": False, "kind": "check", "error": ""}, jm)

    def main(argv):
        out, err = io.StringIO(), io.StringIO()
        with mock.patch.object(pluginjob, "JOB", jm), contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            try:
                rc = pluginjob.main(argv)
            except SystemExit as e:
                rc = f"SystemExit {e.code}"
        return {"exit": rc, "stdout": out.getvalue(), "stderr": err.getvalue()}
    for argv in (["status"], ["daily"], ["run", "--kind", "check"], ["request", "hello"], ["run", "--kind", "nope"],
                 ["bogus"]):
        M.case(f"main {' '.join(argv)}", "pluginjob.main", lambda argv=argv: main(argv), [argv],
               setup={"job.json": {"running": False, "kind": "check", "error": ""}, "euid": "not root"},
               note="argparse errors go to stderr with the program name tinyguy-pluginjob")

    # ------------------------------------------------------------------ the job's kinds
    def scenario(name, build, act, note=""):
        mc = Machine("m")
        steps: list[str] = []
        try:
            build(mc, steps)
            args = act(mc)
            M.case(name, "pluginjob.run", lambda: {"job": mc.run(*args), "after": mc.snapshot()},
                   list(args), setup=mc.setup(steps), note=note)
        finally:
            mc.close()

    def install_steps(mc, steps, version="1.0.0", on=False):
        j = mc.run("check")
        assert not j["error"], j
        j = mc.run("install", "hello", mc.src.url, version, commit=mc.commit_of(version))
        assert not j["error"], j
        steps.append(f"run install hello {version} (reviewed commit)")
        if on:
            j = mc.run("on", "hello")
            assert not j["error"], j
            steps.append("run on hello")

    def rel(mc, steps, *versions, **kw):
        for v in versions:
            mc.src.release(v, **kw)
            steps.append(f"release {v}" + (f" ({kw})" if kw else ""))

    scenario("check: one release", lambda mc, s: rel(mc, s, "1.0.0"), lambda mc: ("check",))
    scenario("check: a source that isn't there", lambda mc, s: (
        mc.conf.write_text(mc.conf.read_text().replace(mc.src.url, mc.src.url + "-missing")), s.append(
            "config's source is the source's address + '-missing'")),
        lambda mc: ("check",))
    scenario("check: no sources", lambda mc, s: (mc.conf.write_text('domain = "example.com"\n\n[plugins]\nsources = []\n'),
                                               s.append("[plugins] sources = []")), lambda mc: ("check",))
    scenario("install: 1.0.0, off", lambda mc, s: (rel(mc, s, "1.0.0"), mc.run("check"), s.append("run check")),
             lambda mc: ("install", "hello", mc.src.url, "1.0.0", "alice@example.com", mc.commit_of("1.0.0")))
    scenario("install: without a reviewed commit", lambda mc, s: rel(mc, s, "1.0.0"),
             lambda mc: ("install", "hello", mc.src.url, "1.0.0", "alice@example.com", ""))
    scenario("install: not one of the machine's sources", lambda mc, s: rel(mc, s, "1.0.0"),
             lambda mc: ("install", "hello", "https://example.com/other", "1.0.0", "alice@example.com", ""))
    scenario("install: no such tag", lambda mc, s: rel(mc, s, "1.0.0"),
             lambda mc: ("install", "hello", mc.src.url, "2.0.0", "alice@example.com", "0" * 40))
    scenario("install: the reviewed commit differs", lambda mc, s: rel(mc, s, "1.0.0"),
             lambda mc: ("install", "hello", mc.src.url, "1.0.0", "alice@example.com", "b" * 40))
    scenario("install: not in the catalog", lambda mc, s: rel(mc, s, "1.0.0"),
             lambda mc: ("install", "nope", mc.src.url, "1.0.0", "alice@example.com", ""))
    scenario("install: too new for this Tiny Guy",
             lambda mc, s: rel(mc, s, "1.0.0", text=mtext(("requires.tinyguy", ">=0.99.0"), version="1.0.0"),
                               label="needs 0.99"),
             lambda mc: ("install", "hello", mc.src.url, "1.0.0", "alice@example.com", mc.commit_of("1.0.0")))

    def moved_tag(mc, s):
        rel(mc, s, "1.0.0")
        mc.run("check")
        s.append("run check (pins 1.0.0)")
        mc.src.write("panel/extra.html", "x")
        sgit(mc.src.dir, "add", "-A")
        sgit(mc.src.dir, "commit", "-q", "-m", "moved")
        sgit(mc.src.dir, "tag", "-f", "hello/v1.0.0")
        COMMITS.setdefault(sgit(mc.src.dir, "rev-parse", "HEAD"), "src:hello@1.0.0/moved")
        s.append("commit again and move the tag hello/v1.0.0 to it")
    scenario("install: a moved tag", moved_tag, lambda mc: ("install", "hello", mc.src.url, "1.0.0", "alice@example.com",
                                                            ""))

    def moved_path(mc, s):
        rel(mc, s, "1.0.0")
        mc.run("check")
        s.append("run check (pins the folder hello)")
        (mc.src.dir / "catalog.toml").write_text(CATALOG.replace('path = "hello"', 'path = "hello2"'))
        mc.src.release("1.0.0", folder="hello2", label="in hello2")
        s.append("catalog's path becomes hello2; release 1.0.0 in hello2/ (tag hello2/v1.0.0)")
    scenario("install: the catalog moved the plugin", moved_path,
             lambda mc: ("install", "hello", mc.src.url, "1.0.0", "alice@example.com", ""))

    def link_inside(mc, s):
        mc.src.write("plugin.toml", mtext(version="1.0.0"))
        for r_, (body, mode) in SOURCE_FILES.items():
            mc.src.write(r_, HANDLE if r_ == "handle" else body, mode)
        os.symlink("/etc/passwd", mc.src.dir / "hello" / "panel" / "passwd.html")
        sgit(mc.src.dir, "add", "-A")
        sgit(mc.src.dir, "commit", "-q", "-m", "a link")
        sgit(mc.src.dir, "tag", "hello/v1.0.0")
        COMMITS.setdefault(sgit(mc.src.dir, "rev-parse", "HEAD"), "src:hello@1.0.0/with a link")
        s.append("release 1.0.0 with hello/panel/passwd.html a symbolic link to /etc/passwd")
    scenario("install: a link in the plugin", link_inside,
             lambda mc: ("install", "hello", mc.src.url, "1.0.0", "alice@example.com", ""))
    scenario("install: a missing file the manifest names",
             lambda mc, s: rel(mc, s, "1.0.0", text=mtext(("panels.0.page", "panel/missing.html"), version="1.0.0"),
                               label="names panel/missing.html"),
             lambda mc: ("install", "hello", mc.src.url, "1.0.0", "alice@example.com", ""))
    scenario("install: a template with an unknown variable",
             lambda mc, s: rel(mc, s, "1.0.0", extra={"agent/skill.md": "{{secret}}"}, label="skill uses {{secret}}"),
             lambda mc: ("install", "hello", mc.src.url, "1.0.0", "alice@example.com", ""))

    def other_source():
        mc = Machine("m2", sources=2)
        steps: list[str] = []
        try:
            rel(mc, steps, "1.0.0")
            mc.srcs[1].release("1.0.0")
            steps.append("release 1.0.0 in src1 too")
            install_steps(mc, steps)
            args = ("install", "hello", mc.srcs[1].url, "1.0.0", "alice@example.com", "")
            M.case("install: installed from another source", "pluginjob.run",
                   lambda: {"job": mc.run(*args), "after": mc.snapshot()}, list(args), setup=mc.setup(steps))
        finally:
            mc.close()
    other_source()
    scenario("install: turned on by a request (pending on)", lambda mc, s: (
        rel(mc, s, "1.0.0"), pluginjob.request(mc.w, "hello", mc.src.url, True, "installer"),
        s.append("request hello from the source, on")),
        lambda mc: ("install", "hello", mc.src.url, "1.0.0", "alice@example.com", ""))
    scenario("on", lambda mc, s: (rel(mc, s, "1.0.0"), install_steps(mc, s)), lambda mc: ("on", "hello"))
    scenario("on: with grok and agy on", lambda mc, s: (
        rel(mc, s, "1.0.0"), mc.conf.write_text(mc.conf.read_text() + "\n[agents]\nagy = true\ngrok = true\n"),
        s.append("config: [agents] agy = true, grok = true"), install_steps(mc, s)), lambda mc: ("on", "hello"))
    scenario("on: not installed", lambda mc, s: rel(mc, s, "1.0.0"), lambda mc: ("on", "hello"))
    scenario("on: a command name taken in bin", lambda mc, s: (
        rel(mc, s, "1.0.0"), install_steps(mc, s), (mc.w.bin / "tg-hi").write_text("x"),
        s.append("bin/tg-hi is a file")), lambda mc: ("on", "hello"))
    scenario("on: again (already on)", lambda mc, s: (rel(mc, s, "1.0.0"), install_steps(mc, s, on=True)),
             lambda mc: ("on", "hello"))
    scenario("off", lambda mc, s: (rel(mc, s, "1.0.0"), install_steps(mc, s, on=True)), lambda mc: ("off", "hello"))
    scenario("off: not on", lambda mc, s: (rel(mc, s, "1.0.0"), install_steps(mc, s)), lambda mc: ("off", "hello"))

    def settings_changed(mc, s):
        rel(mc, s, "1.0.0")
        install_steps(mc, s, on=True)
        pluginjob.save_settings(mc.w, "hello", {"greeting": "good morning"})
        s.append("save_settings hello {greeting: good morning}")
    scenario("settings: on (files written again)", settings_changed, lambda mc: ("settings", "hello"))
    scenario("settings: off", lambda mc, s: (rel(mc, s, "1.0.0"), install_steps(mc, s)), lambda mc: ("settings", "hello"))
    scenario("remove: on", lambda mc, s: (rel(mc, s, "1.0.0"), install_steps(mc, s, on=True)),
             lambda mc: ("remove", "hello"))
    scenario("remove: not installed", lambda mc, s: None, lambda mc: ("remove", "hello"))
    scenario("update: nothing newer", lambda mc, s: (rel(mc, s, "1.0.0"), install_steps(mc, s)),
             lambda mc: ("update", "hello"))
    scenario("update: not installed", lambda mc, s: None, lambda mc: ("update", "hello"))

    def newer(mc, s, on=True):
        rel(mc, s, "1.0.0")
        install_steps(mc, s, on=on)
        rel(mc, s, "1.1.0")
    scenario("update: to 1.1.0 (on)", newer, lambda mc: ("update", "hello", "", "1.1.0", "alice@example.com",
                                                        mc.commit_of("1.1.0")))
    scenario("update: to 1.1.0 (off, the previous kept)", lambda mc, s: newer(mc, s, False),
             lambda mc: ("update", "hello", "", "1.1.0", "alice@example.com", mc.commit_of("1.1.0")))
    scenario("update: without a reviewed commit", newer, lambda mc: ("update", "hello"))
    scenario("update: reviewed commit differs", newer, lambda mc: ("update", "hello", "", "1.1.0", "alice@example.com",
                                                                  "b" * 40))
    scenario("update: reviewed version differs", newer, lambda mc: ("update", "hello", "", "1.0.5", "alice@example.com",
                                                                   mc.commit_of("1.1.0")))

    def rollback(mc, s):
        rel(mc, s, "1.0.0")
        install_steps(mc, s, on=True)
        rel(mc, s, "1.1.0", text=mtext(("commands.names", ["tg-hello", "tg-hi", "tg-new"]), version="1.1.0"),
            extra={"bin/tg-new": "#!/bin/sh\n"}, label="adds tg-new")
        os.chmod(mc.src.dir / "hello" / "bin" / "tg-new", 0o755)
        sgit(mc.src.dir, "commit", "-q", "-am", "exec")
        sgit(mc.src.dir, "tag", "-f", "hello/v1.1.0")
        COMMITS.setdefault(sgit(mc.src.dir, "rev-parse", "HEAD"), "src:hello@1.1.0/adds tg-new, executable")
        (mc.w.bin / "tg-new").write_text("someone else's\n")
        s.append("bin/tg-new made executable in the source (tag moved before any check); bin/tg-new is a file")
    scenario("install: a failed update rolls back", rollback,
             lambda mc: ("install", "hello", mc.src.url, "1.1.0", "alice@example.com", ""))

    def older(mc, s):
        rel(mc, s, "1.0.0", "1.1.0")
        install_steps(mc, s, "1.1.0")
    scenario("install: an older version (off: the newer kept)", older,
             lambda mc: ("install", "hello", mc.src.url, "1.0.0", "alice@example.com", ""))
    scenario("unknown kind", lambda mc, s: None, lambda mc: ("nope", "hello"))

    def daily_case():
        mc = Machine("md")
        steps: list[str] = []
        try:
            rel(mc, steps, "1.0.0")
            install_steps(mc, steps)
            rel(mc, steps, "1.1.0")
            st_ = pl.read_state(mc.w.state)
            st_["pending"]["hello2"] = {"source": mc.src.url, "on": True, "since": 0, "by": "installer"}
            st_["pending"]["fresh"] = {"source": mc.src.url, "on": False, "since": int(time.time()), "by": "x"}
            pl.write_state(st_, mc.w.state)
            steps.append("plugins.json pending: hello2 (since 0), fresh (since now)")
            said: list[str] = []
            M.case("daily", "pluginjob.daily",
                   lambda: {"index": pluginjob.daily(mc.h, mc.w, said.append), "said": said, "after": mc.snapshot()},
                   ["<helper>", "<where>", "<say>"], setup=mc.setup(steps))
        finally:
            mc.close()
    daily_case()
    return M.save()


def main() -> None:
    total = 0
    for fn in (record_plugins, record_pluginstore, record_pluginapply, record_pluginapi, record_pluginjob):
        n = fn()
        print(f"{fn.__name__}: {n} cases")
        total += n
    print(f"total: {total} cases")


if __name__ == "__main__":
    main()
