#!/usr/bin/env python3.12
"""Record golden fixtures for lib/tinyguy/remotecontrol.py (and the Remote Control parts of
config.py and lists.py) from the Python code, for the Go port's parity tests.

Run: python3.12 testdata/golden/remotecontrol/record.py [path to the Python repo]
Default Python repo: ~/development/tinyguy (main, v0.18.43 or later). Writes the JSON files
beside this script. Nothing outside temporary folders is touched: tests/hermetic.py points
every TINYGUY_* path into a temporary folder, tmux, /proc and the clock are replaced by fakes
described in each case's "setup".

Conventions in the files:
- "fn": the Python function (dotted, relative to tinyguy.*) or the op name.
- "setup.files": {relative path: text} written under a fresh temporary folder (the case's
  <home> or <folder>); "setup.symlinks": {relative path: target}.
- Paths in args that start with "$HOME" / "$DIR" are that temporary folder.
- Tuples come out as JSON arrays; Python's -> None as null.
"""
from __future__ import annotations

import io
import json
import os
import sys
import tempfile
from contextlib import redirect_stdout
from dataclasses import asdict, is_dataclass
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
PYREPO = Path(sys.argv[1] if len(sys.argv) > 1 else os.path.expanduser("~/development/tinyguy")).resolve()
sys.path[:0] = [str(PYREPO / "tests"), str(PYREPO / "lib")]
import hermetic  # noqa: E402,F401
from tinyguy import config as cfg  # noqa: E402
from tinyguy import lists  # noqa: E402
from tinyguy import remotecontrol as rcs  # noqa: E402

TICK = 100        # SC_CLK_TCK in every case that reads /proc (fixed so the fixtures don't depend on the host)


def enc(v):
    if is_dataclass(v):
        return enc(asdict(v))
    if isinstance(v, dict):
        return {str(k): enc(x) for k, x in v.items()}
    if isinstance(v, (list, tuple)):
        return [enc(x) for x in v]
    if isinstance(v, Path):
        return str(v)
    if isinstance(v, bytes):
        import base64
        return {"base64": base64.b64encode(v).decode()}
    return v


class Group:
    def __init__(self, module: str, fname: str, note: str = ""):
        self.module, self.fname, self.note, self.cases = module, fname, note, []

    def add(self, name, fn, args=(), kwargs=None, setup=None, call=None, **extra):
        """Run call() (default: the function <fn> in tinyguy) and record its result or error."""
        c = {"name": name, "fn": fn, "args": enc(list(args)), "kwargs": enc(kwargs or {})}
        if setup is not None:
            c["setup"] = enc(setup)
        try:
            if call is None:
                mod, _, attr = fn.rpartition(".")
                target = {"remotecontrol": rcs, "config": cfg, "lists": lists}[mod]
                r = getattr(target, attr)(*args, **(kwargs or {}))
            else:
                r = call()
            c["result"] = enc(r)
        except Exception as e:  # noqa: BLE001
            c["error"] = {"type": type(e).__name__, "message": str(e)}
        c.update(enc(extra))
        if any(c["name"] == x["name"] for x in self.cases):
            raise SystemExit(f"duplicate case name {name} in {self.fname}")
        self.cases.append(c)
        return c

    def write(self):
        d = {"module": self.module, **({"note": self.note} if self.note else {}), "cases": self.cases}
        (HERE / self.fname).write_text(json.dumps(d, indent=1, ensure_ascii=False) + "\n")
        return len(self.cases)


def make_tree(root: Path, setup: dict):
    for rel, text in (setup.get("files") or {}).items():
        p = root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text)
    for rel in setup.get("dirs") or []:
        (root / rel).mkdir(parents=True, exist_ok=True)
    for rel, target in (setup.get("symlinks") or {}).items():
        p = root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        os.symlink(target, p)


def read_tree(root: Path) -> dict:
    out = {}
    for p in sorted(root.rglob("*")):
        if p.is_file() and not p.is_symlink():
            out[str(p.relative_to(root))] = p.read_text()
    return out


# ================================================================ names: pure functions
def names_group() -> Group:
    g = Group("tinyguy.remotecontrol", "names.json",
              "Pure naming helpers: constants, default_prefix, repo_default, _cut, folder_key, session_url, "
              "rc_arg, tmux_session.")
    g.add("constants", "constants", call=lambda: {
        "AGENT": rcs.AGENT, "NAME_MAX": rcs.NAME_MAX, "SEP": rcs.SEP, "TYPING_WINDOW": rcs.TYPING_WINDOW,
        "IDLE_AFTER": rcs.IDLE_AFTER, "KEY_MAX": rcs.KEY_MAX, "ID_RE": rcs._ID_RE.pattern, "BOX": rcs._BOX,
        "ESC_RE": rcs._ESC_RE.pattern, "RC_PART_MAX": cfg.RC_PART_MAX})

    for fq in ["tinyguy.example.com", "tinyguy.dev.example.com", "tinyguy.com", "example.com",
               "TinyGuy.Example.COM", "dev.example.com", "tinyguy", "", ".", "..", "tinyguy..example.com",
               ".tinyguy.example.com", "tinyguy.example.com.", "a.b.c.d.example.com", "tinyguy.tinyguy.example.com",
               "tinyguy.a.b", "tinyguy.a", "localhost", "box.example.com", "tinyguy-2.example.com",
               "xn--bcher-kva.example.com", "TINYGUY.COM", "tinyguy.", "  tinyguy.example.com",
               "ünïcode.example.com"]:
        g.add(f"default_prefix {fq!r}", "remotecontrol.default_prefix", [fq])

    for r in ["Org/web", "acme/api", "web", "", "a/b/c", "Org/", "/web", "Org/web.v2", "Org/Web"]:
        g.add(f"repo_default {r!r}", "remotecontrol.repo_default", [r])

    cuts = [
        ("short", ["example · web · main"]),
        ("exact 64", ["x" * 64]),
        ("65 chars", ["x" * 65]),
        ("empty", [""]),
        ("trailing space after cut", ["a" * 63 + " b"]),
        ("separator at cut end", ["a" * 61 + " · b"]),
        ("separator just past", ["a" * 60 + " · bcd"]),
        ("separator one char", ["a" * 62 + " ·b"]),
        ("dot without space before", ["a" * 63 + "·"]),
        ("trailing dot word", ["word ·"]),
        ("only separator", [" · "]),
        ("dot alone", ["·"]),
        ("space dot", [" ·"]),
        ("n=10", ["example · web · main", 10]),
        ("n=9", ["example · web · main", 9]),
        ("n=8", ["example · web · main", 8]),
        ("n=0", ["abc", 0]),
        ("n=3 spaces", ["a  ·  b", 3]),
        ("n=5 sep", ["ab · cd", 5]),
        ("double sep", ["a · · ", 64]),
        ("unicode", ["é" * 70]),
        ("emoji", ["😀" * 70]),
        ("trailing spaces", ["abc   "]),
        ("leading spaces kept", ["   abc"]),
        ("tab end", ["abc\t"]),
        ("negative n", ["abcdef", -2]),
    ]
    for name, args in cuts:
        g.add(f"_cut {name}", "remotecontrol._cut", args)

    for p in ["/home/tim/projects/web.v2", "/" + "x" * 300, "/" + "x" * 199, "/" + "x" * 200,
              "/home/a_b/projects/c d", "", "/home/tim/projects/über", "C:\\x", "/home/tim/projects/web-v2",
              "relative/path", "/home/tim/projects/a.b.c", "/home/tim/projects/😀"]:
        g.add(f"folder_key {p[:40]!r} len {len(p)}", "remotecontrol.folder_key", [p])

    for sid in ["cse_01Abc", "session_01Abc", "", "a/b", "x y", None, 5, "cse_", "cse", "CSE_01",
                "a" * 256, "a" * 257, "abc-DEF_123", "cse_cse_1", "é", "x\n", "01.2", True, ["cse_1"]]:
        g.add(f"session_url {sid!r}"[:60] + (f" len {len(sid)}" if isinstance(sid, str) else ""), "remotecontrol.session_url", [sid])

    argvs = [
        ["--continue", "--remote-control", "tg-a-b", "--x"],
        ["--rc=tg-a-b"],
        ["--remote-control"],
        ["--remote-control", "--continue"],
        ["--continue"],
        [],
        ["--rc", "name"],
        ["--rc"],
        ["--rc", "-x"],
        ["--remote-control=", "x"],
        ["--remote-control=a b"],
        ["--remote-control", "example · web · main"],
        ["--rc", "a", "--remote-control", "b"],
        ["--remote-control", "a", "--rc", "b"],
        ["--remote-controlx", "a"],
        ["--rcx=a"],
        ["-rc", "a"],
        ["--remote-control", ""],
        ["--remote-control", "-"],
        ["x", "--rc=a=b"],
        ["--remote-control==x"],
        ["--", "--rc", "a"],
    ]
    for a in argvs:
        g.add(f"rc_arg {a!r}", "remotecontrol.rc_arg", [a])

    for n in ["web", "web.v2", "a:b", "a.b:c.d", "", "..", "claude-x", "ü.ü"]:
        g.add(f"tmux_session {n!r}", "remotecontrol.tmux_session", [n])
    return g


# ================================================================ describe
def describe_group() -> Group:
    g = Group("tinyguy.remotecontrol", "describe.json",
              "describe(name, facts, now, want). Note Python treats true/false as ints: an activity "
              "or started of true counts as 1 (see the 'bool' cases).")
    NOW = 1_000_000
    proc = {"pid": 42, "session_name": "tg-OWNx-main", "started": NOW - 900}
    cases = [
        ("off", {"on": False}, NOW, "example · web · main"),
        ("off with everything", {"on": False, "activity": NOW, "process": proc}, NOW, "w"),
        ("missing on", {}, NOW, ""),
        ("on truthy 1", {"on": 1}, NOW, ""),
        ("on string", {"on": "yes"}, NOW, ""),
        ("offline bare", {"on": True}, NOW, ""),
        ("offline want", {"on": True}, NOW, "example · web · main"),
        ("offline activity", {"on": True, "activity": NOW - 5}, NOW, ""),
        ("offline activity zero", {"on": True, "activity": 0}, NOW, ""),
        ("offline activity negative", {"on": True, "activity": -1}, NOW, ""),
        ("offline activity string", {"on": True, "activity": "5"}, NOW, ""),
        ("offline activity float", {"on": True, "activity": 5.0}, NOW, ""),
        ("offline activity bool", {"on": True, "activity": True}, NOW, ""),
        ("offline empty process", {"on": True, "process": {}, "activity": 7}, NOW, ""),
        ("offline null process", {"on": True, "process": None}, NOW, ""),
        ("connected full", {"on": True, "activity": NOW - 10, "process": proc,
                            "pointer": {"session_id": "cse_01X", "pid": 42}}, NOW, "want"),
        ("idle at IDLE_AFTER", {"on": True, "activity": NOW - rcs.IDLE_AFTER, "process": proc}, NOW, ""),
        ("connected just under IDLE_AFTER", {"on": True, "activity": NOW - rcs.IDLE_AFTER + 1, "process": proc}, NOW, ""),
        ("connected no activity", {"on": True, "process": proc}, NOW, ""),
        ("connected activity zero", {"on": True, "activity": 0, "process": proc}, NOW, ""),
        ("connected activity future", {"on": True, "activity": NOW + 100, "process": proc}, NOW, ""),
        ("idle activity bool", {"on": True, "activity": True, "process": proc}, NOW, ""),
        ("process no session_name keeps want", {"on": True, "activity": NOW, "process": {"pid": 1}}, NOW, "want"),
        ("process empty session_name keeps want", {"on": True, "activity": NOW,
                                                   "process": {"pid": 1, "session_name": ""}}, NOW, "want"),
        ("process started None", {"on": True, "activity": NOW, "process": {"pid": 1, "session_name": "s",
                                                                           "started": None}}, NOW, ""),
        ("process started string", {"on": True, "activity": NOW, "process": {"pid": 1, "session_name": "s",
                                                                             "started": "5"}}, NOW, ""),
        ("process started zero", {"on": True, "activity": NOW, "process": {"pid": 1, "session_name": "s",
                                                                           "started": 0}}, NOW, ""),
        ("process started bool", {"on": True, "activity": NOW, "process": {"pid": 1, "started": False}}, NOW, ""),
        ("pointer other pid", {"on": True, "activity": NOW, "process": proc,
                               "pointer": {"session_id": "cse_01X", "pid": 7}}, NOW, ""),
        ("pointer null pid", {"on": True, "activity": NOW, "process": proc,
                              "pointer": {"session_id": "cse_01X", "pid": None}}, NOW, ""),
        ("pointer no pid key", {"on": True, "activity": NOW, "process": proc,
                                "pointer": {"session_id": "session_01X"}}, NOW, ""),
        ("pointer bad id", {"on": True, "activity": NOW, "process": proc,
                            "pointer": {"session_id": "a/b", "pid": 42}}, NOW, ""),
        ("pointer empty id", {"on": True, "activity": NOW, "process": proc,
                              "pointer": {"session_id": "", "pid": 42}}, NOW, ""),
        ("pointer null", {"on": True, "activity": NOW, "process": proc, "pointer": None}, NOW, ""),
        ("pointer while offline ignored", {"on": True, "activity": NOW,
                                           "pointer": {"session_id": "cse_01X", "pid": None}}, NOW, ""),
        ("pointer pid string vs int", {"on": True, "activity": NOW, "process": proc,
                                       "pointer": {"session_id": "cse_01X", "pid": "42"}}, NOW, ""),
        ("process without pid, pointer pid set", {"on": True, "activity": NOW, "process": {"session_name": "s"},
                                                  "pointer": {"session_id": "cse_1", "pid": 3}}, NOW, ""),
        ("process without pid, pointer pid null", {"on": True, "activity": NOW, "process": {"session_name": "s"},
                                                   "pointer": {"session_id": "cse_1", "pid": None}}, NOW, ""),
    ]
    for name, facts, now, want in cases:
        g.add(name, "remotecontrol.describe", ["web", facts, now, want])
    g.add("default want", "remotecontrol.describe", ["web", {"on": True}, NOW])
    return g


# ================================================================ branch / titles / spec
def with_dir(setup, fn):
    with tempfile.TemporaryDirectory() as d:
        root = Path(d)
        make_tree(root, setup)
        return fn(root)


def files_group() -> Group:
    g = Group("tinyguy.remotecontrol", "branch_titles.json",
              "branch(folder) and titles(home, spec). setup.files are written under a temporary folder; "
              "branch's arg is a path relative to it, titles' home is that folder.")
    bcases = [
        ("plain branch", {"files": {"r/.git/HEAD": "ref: refs/heads/main\n"}}, "r"),
        ("slash branch", {"files": {"r/.git/HEAD": "ref: refs/heads/feature/login\n"}}, "r"),
        ("detached", {"files": {"r/.git/HEAD": "0123456789abcdef0123456789abcdef01234567\n"}}, "r"),
        ("no git", {"dirs": ["r"]}, "r"),
        ("no folder", {}, "r"),
        ("HEAD missing", {"dirs": ["r/.git"]}, "r"),
        ("whitespace around", {"files": {"r/.git/HEAD": "  ref: refs/heads/dev  \n\n"}}, "r"),
        ("not heads ref", {"files": {"r/.git/HEAD": "ref: refs/remotes/origin/main\n"}}, "r"),
        ("empty HEAD", {"files": {"r/.git/HEAD": ""}}, "r"),
        ("prefix only", {"files": {"r/.git/HEAD": "ref: refs/heads/"}}, "r"),
        ("gitdir file relative", {"files": {"r/.git": "gitdir: ../wt/r\n", "wt/r/HEAD": "ref: refs/heads/wt-branch\n"}},
         "r"),
        ("gitdir file no space", {"files": {"r/.git": "gitdir:../wt/r", "wt/r/HEAD": "ref: refs/heads/x\n"}}, "r"),
        ("gitdir file bad", {"files": {"r/.git": "nonsense\n"}}, "r"),
        ("gitdir file missing target", {"files": {"r/.git": "gitdir: ../nope\n"}}, "r"),
        ("gitdir file detached", {"files": {"r/.git": "gitdir: g\n", "r/g/HEAD": "abc\n"}}, "r"),
        ("unicode branch", {"files": {"r/.git/HEAD": "ref: refs/heads/fix-ü\n"}}, "r"),
        ("crlf", {"files": {"r/.git/HEAD": "ref: refs/heads/main\r\n"}}, "r"),
        ("symlinked folder", {"files": {"real/.git/HEAD": "ref: refs/heads/linked\n"}, "symlinks": {"r": "real"}}, "r"),
    ]
    for name, setup, rel in bcases:
        g.add(f"branch {name}", "remotecontrol.branch", ["$DIR/" + rel], setup=setup,
              call=lambda setup=setup, rel=rel: with_dir(setup, lambda root: rcs.branch(root / rel)))

    def T(name, sp, files=None):
        setup = {"files": files or {}}
        g.add(f"titles {name}", "remotecontrol.titles", ["$HOME", sp], setup=setup,
              call=lambda: with_dir(setup, lambda root: rcs.titles(str(root), sp)))

    T("empty", {})
    T("copy with rc_name", {"web": {"kind": "copy", "parts": ["example", "web", "fix-login"]}},
      {"projects/web/.git/HEAD": "ref: refs/heads/main\n"})
    T("copy branch as last part", {"web": {"kind": "copy", "parts": ["example", "web", ""]}},
      {"projects/web/.git/HEAD": "ref: refs/heads/main\n"})
    T("copy detached: name", {"web": {"kind": "copy", "parts": ["example", "web", ""]}},
      {"projects/web/.git/HEAD": "deadbeef\n"})
    T("copy no folder: name", {"web": {"kind": "copy", "parts": ["example", "web", ""]}})
    T("group", {"g": {"kind": "group", "parts": ["example", "Shop", ""]}})
    T("group branch not read", {"g": {"kind": "group", "parts": ["example", "Shop", ""]}},
      {"projects/g/.git/HEAD": "ref: refs/heads/main\n"})
    T("empty machine", {"web": {"kind": "copy", "parts": ["", "web", ""]}},
      {"projects/web/.git/HEAD": "ref: refs/heads/main\n"})
    T("all empty copy", {"web": {"kind": "copy", "parts": ["", "", ""]}})
    T("all empty group", {"g": {"kind": "group", "parts": ["", "", ""]}})
    T("copy two parts", {"web": {"kind": "copy", "parts": ["example", "web"]}},
      {"projects/web/.git/HEAD": "ref: refs/heads/main\n"})
    T("unknown kind", {"web": {"kind": "other", "parts": ["a", "b", ""]}})
    T("no parts", {"web": {"kind": "copy"}})
    T("null parts", {"web": {"kind": "copy", "parts": None}})
    T("non-string parts", {"web": {"kind": "group", "parts": [1, 0, "x"]}})
    T("duplicate titles", {"web": {"kind": "copy", "parts": ["example", "web", "main"]},
                           "web2": {"kind": "copy", "parts": ["example", "web", "main"]}})
    T("duplicate via branch", {"a": {"kind": "copy", "parts": ["m", "web", ""]},
                               "b": {"kind": "copy", "parts": ["m", "web", ""]}},
      {"projects/a/.git/HEAD": "ref: refs/heads/main\n", "projects/b/.git/HEAD": "ref: refs/heads/main\n"})
    T("three duplicates and one unique", {"a": {"kind": "group", "parts": ["m", "G", ""]},
                                          "b": {"kind": "group", "parts": ["m", "G", ""]},
                                          "c": {"kind": "group", "parts": ["m", "G", ""]},
                                          "d": {"kind": "group", "parts": ["m", "H", ""]}})
    T("long title cut", {"web": {"kind": "copy", "parts": ["m" * 30, "r" * 30, "b" * 30]}})
    T("long duplicate cut with tail", {"web": {"kind": "copy", "parts": ["m" * 30, "r" * 30, "b" * 30]},
                                       "web-other-name": {"kind": "copy", "parts": ["m" * 30, "r" * 30, "b" * 30]}})
    T("cut at separator", {"web": {"kind": "copy", "parts": ["m" * 30, "r" * 31, "b"]}})
    T("duplicate tail cut at separator", {"x" * 20: {"kind": "group", "parts": ["m" * 20, "r" * 20, ""]},
                                          "y" * 20: {"kind": "group", "parts": ["m" * 20, "r" * 20, ""]}})
    T("very long name tail", {"n" * 63: {"kind": "group", "parts": ["m", "G", ""]},
                              "o" * 63: {"kind": "group", "parts": ["m", "G", ""]}})
    T("dup after cut", {"a": {"kind": "group", "parts": ["x" * 70, "", ""]},
                        "b": {"kind": "group", "parts": ["x" * 64, "y", ""]}})
    T("copy rc_name equals other group", {"web": {"kind": "copy", "parts": ["m", "G", "x"]},
                                          "g": {"kind": "group", "parts": ["m", "G · x", ""]}})
    T("unicode parts", {"web": {"kind": "copy", "parts": ["ünï", "wéb", "fix-ü"]}})
    T("copy name used when branch empty and name has dots", {"web.v2": {"kind": "copy", "parts": ["m", "web", ""]}})
    T("gitdir worktree branch", {"web": {"kind": "copy", "parts": ["m", "web", ""]}},
      {"projects/web/.git": "gitdir: ../../wt\n", "wt/HEAD": "ref: refs/heads/feature/x\n"})
    return g


def spec_group() -> Group:
    g = Group("tinyguy.remotecontrol", "spec.json",
              "spec(lst, machine). setup.list_json is the person's list file text, parsed with "
              "lists.parse(text, 'pat') into the PersonalList passed as lst.")

    def L(copies, groups=(), repo_names=None):
        return json.dumps({"version": 1, "copies": list(copies), "groups": list(groups),
                           **({"repo_names": repo_names} if repo_names is not None else {})})

    def S(name, text, machine):
        g.add(f"spec {name}", "remotecontrol.spec", ["$LIST", machine], setup={"list_json": text},
              call=lambda: rcs.spec(lists.parse(text, "pat"), machine))

    S("empty", L([]), "example")
    S("one copy", L([{"name": "web", "repo": "acme/web"}]), "example")
    S("copy rc_name", L([{"name": "web", "repo": "acme/web", "rc_name": "fix-login"}]), "example")
    S("repo_names", L([{"name": "web", "repo": "acme/web"}], repo_names={"acme/web": "site"}), "example")
    S("repo_names other case", L([{"name": "web", "repo": "Acme/Web"}], repo_names={"acme/web": "site"}), "m")
    S("repo_names empty value", L([{"name": "web", "repo": "acme/web"}], repo_names={"acme/web": ""}), "m")
    S("group label", L([{"name": "web", "repo": "acme/web"}, {"name": "api", "repo": "acme/api"}],
                       [{"name": "g", "label": "Shop", "copies": ["web", "api"]}]), "example")
    S("group rc_name", L([{"name": "web", "repo": "acme/web"}],
                         [{"name": "g", "label": "Shop", "copies": ["web"], "rc_name": "shop rc"}]), "example")
    S("group no label", L([{"name": "web", "repo": "acme/web"}], [{"name": "g", "copies": ["web"]}]), "m")
    S("group at first member's position",
      L([{"name": "a", "repo": "o/a"}, {"name": "b", "repo": "o/b"}, {"name": "c", "repo": "o/c"},
         {"name": "d", "repo": "o/d"}], [{"name": "g", "label": "G", "copies": ["c", "b"]}]), "m")
    S("two groups", L([{"name": "a", "repo": "o/a"}, {"name": "b", "repo": "o/b"}, {"name": "c", "repo": "o/c"}],
                      [{"name": "g2", "label": "Two", "copies": ["c"]},
                       {"name": "g1", "label": "One", "copies": ["a"]}]), "m")
    S("empty machine", L([{"name": "web", "repo": "acme/web"}]), "")
    S("rc_name whitespace kept as in file", L([{"name": "web", "repo": "acme/web", "rc_name": "  a   b "}]), "m")
    S("removed copy still listed", L([{"name": "web", "repo": "acme/web", "removed_at": 5}]), "m")
    S("two copies same repo", L([{"name": "web", "repo": "acme/web"}, {"name": "web2", "repo": "acme/web",
                                                                        "rc_name": "b2"}],
                                repo_names={"acme/web": "W"}), "m")
    return g


def machine_group() -> Group:
    g = Group("tinyguy.remotecontrol", "machine_prefix.json",
              "machine_prefix(c): setup gives the Config's domain, dashboard_host and [remote_control] table "
              "(parsed with config.parse_remote_control).")
    for name, domain, host, rc in [
        ("default from domain", "example.com", "", None),
        ("default from dev domain", "dev.example.com", "", None),
        ("dashboard_host set", "example.com", "tinyguy.dev.example.com", None),
        ("dashboard_host plain", "example.com", "box.example.com", None),
        ("prefix set", "example.com", "", {"prefix": "lab"}),
        ("prefix empty", "example.com", "", {"prefix": ""}),
        ("prefix whitespace", "example.com", "", {"prefix": "  my   lab  "}),
        ("prefix only spaces", "example.com", "", {"prefix": "   "}),
        ("domain tinyguy.example.com", "tinyguy.example.com", "tinyguy.example.com", None),
        ("bare tld", "com", "", None),
    ]:
        def call(domain=domain, host=host, rc=rc):
            c = cfg.Config(domain=domain, dashboard_host=host, remote_control=cfg.parse_remote_control(rc))
            return rcs.machine_prefix(c)
        g.add(name, "remotecontrol.machine_prefix", ["$CONFIG"],
              setup={"domain": domain, "dashboard_host": host, "remote_control": rc}, call=call)
    return g


# ================================================================ config + lists Remote Control parts
def config_group() -> Group:
    g = Group("tinyguy.config", "config_rc.json",
              "The Remote Control parts of config.py: rc_part_ok, parse_remote_control, remote_control_toml.")
    for v in ["", "lab", "x" * 40, "x" * 41, "a b", "a\nb", "a\tb", "\x7f", "\x80", "\x9f", "\xa0", "é" * 40,
              None, 5, True, ["a"], "😀" * 40, "😀" * 41, " lead", "\x1f"]:
        g.add(f"rc_part_ok {v!r}"[:100], "config.rc_part_ok", [v])
    for raw in [None, {}, {"prefix": "lab"}, {"prefix": ""}, {"prefix": "  a   b  "}, {"prefix": "x" * 41},
                {"prefix": "a\nb"}, {"prefix": 5}, {"prefix": None}, {"other": 1}, {"b": 1, "a": 2, "prefix": "x"},
                "lab", ["prefix"], 5, {"prefix": "\t"}]:
        g.add(f"parse_remote_control {raw!r}"[:100], "config.parse_remote_control", [raw])
    for p in ["", "lab", 'a"b', "a\\b", "ü", "😀", "a\u2028b"]:
        g.add(f"remote_control_toml {p!r}", "config.remote_control_toml", ["$RC"], setup={"prefix": p},
              call=lambda p=p: cfg.remote_control_toml(cfg.RemoteControlConfig(p)))
    return g


def lists_group() -> Group:
    g = Group("tinyguy.lists", "lists_rc.json",
              "The Remote Control parts of lists.py: _rc_part, _rc_name, parse refusals for rc_name / repo_names, "
              "PersonalList.repo_name / with_repo_name / with_rc_name. Results of the with_* ops are the "
              "PersonalList as lists.dumps writes it (parsed back to JSON).")
    for v in ["", "a", "  a   b  ", "x" * 40, "x" * 41, "a\nb", None, 5, "\t", "a\u00a0b", "a\u3000b"]:
        g.add(f"_rc_part {v!r}"[:100], "lists._rc_part", [v])
    for x in [{}, {"rc_name": "a"}, {"rc_name": "x" * 41}, {"rc_name": 5}, {"rc_name": " a  b "}, {"rc_name": None}]:
        g.add(f"_rc_name {x!r}"[:100], "lists._rc_name", [x])

    base = [{"name": "web", "repo": "acme/web"}]
    for name, d in [
        ("rc_name too long", {"version": 1, "copies": [{"name": "web", "repo": "acme/web", "rc_name": "x" * 41}]}),
        ("rc_name not string", {"version": 1, "copies": [{"name": "web", "repo": "acme/web", "rc_name": 5}]}),
        ("rc_name newline group", {"version": 1, "copies": base,
                                   "groups": [{"name": "g", "copies": ["web"], "rc_name": "a\nb"}]}),
        ("repo_names not table", {"version": 1, "copies": base, "repo_names": ["acme/web"]}),
        ("repo_names bad repo", {"version": 1, "copies": base, "repo_names": {"acme": "x"}}),
        ("repo_names bad value", {"version": 1, "copies": base, "repo_names": {"acme/web": "x" * 41}}),
        ("repo_names non-string value", {"version": 1, "copies": base, "repo_names": {"acme/web": 3}}),
        ("repo_names ok", {"version": 1, "copies": base, "repo_names": {"acme/web": "W", "acme/api": ""}}),
        ("rc_name ok", {"version": 1, "copies": [{"name": "web", "repo": "acme/web", "rc_name": "fix"}]}),
    ]:
        text = json.dumps(d)
        g.add(f"parse {name}", "lists.parse", [text, "pat"],
              call=lambda text=text: json.loads(lists.dumps(lists.parse(text, "pat"))))

    text = json.dumps({"version": 1, "copies": [{"name": "web", "repo": "acme/web"}, {"name": "api", "repo": "acme/api"},
                                                 {"name": "lib", "repo": "acme/lib", "rc_name": "old"}],
                       "groups": [{"name": "g", "label": "G", "copies": ["lib"]}],
                       "repo_names": {"acme/web": "site"}})

    def op(fn, *a):
        def call():
            lst = lists.parse(text, "pat")
            r = getattr(lst, fn)(*a)
            return json.loads(lists.dumps(r)) if isinstance(r, lists.PersonalList) else r
        return call
    for repo in ["acme/web", "ACME/WEB", "acme/api", "", "nope"]:
        g.add(f"repo_name {repo!r}", "lists.PersonalList.repo_name", [repo], setup={"list_json": text},
              call=op("repo_name", repo))
    for repo, v in [("acme/api", "API"), ("acme/web", ""), ("ACME/web", "new"), ("acme/web", "  a  b "),
                    ("bad", "x"), ("acme/api", "x" * 41), ("acme/api", 5), ("o/n", "x"), ("acme/web", "\t ")]:
        g.add(f"with_repo_name {repo!r} {v!r}"[:100], "lists.PersonalList.with_repo_name", [repo, v],
              setup={"list_json": text}, call=op("with_repo_name", repo, v))
    for n, v in [("web", "fix"), ("lib", ""), ("lib", "new  name"), ("g", "shop"), ("g", ""), ("nope", "x"),
                 ("web", "x" * 41), ("web", None), ("api", " ")]:
        g.add(f"with_rc_name {n!r} {v!r}"[:100], "lists.PersonalList.with_rc_name", [n, v],
              setup={"list_json": text}, call=op("with_rc_name", n, v))
    return g


# ================================================================ screens
E = "\x1b"


def screens_group() -> Group:
    g = Group("tinyguy.remotecontrol", "screens.json",
              "prompt_empty(screen) and _cells(screen) on tmux capture-pane -p -e text. _cells' result is "
              "lines of [character, dim, reverse].")
    D, ND, R, NR, Z = f"{E}[2m", f"{E}[22m", f"{E}[7m", f"{E}[27m", f"{E}[0m"
    screens = [
        ("empty", ""),
        ("bare prompt", "> "),
        ("bare prompt no space", ">"),
        ("chevron prompt", "❯ "),
        ("prompt with draft", "> hello"),
        ("chevron draft", "❯ fix it"),
        ("prompt dim placeholder", f"> {D}Try \"refactor\"{ND}"),
        ("boxed empty", "╭────╮\n│ >  │\n╰────╯"),
        ("boxed ascii bar", "| > |"),
        ("heavy box", "┃ > ┃"),
        ("boxed draft", "│ > hi │"),
        ("boxed placeholder", f"│ > {D}Try{Z} │"),
        ("cursor reverse space", f"> {R} {NR}"),
        ("cursor reverse letter then dim", f"> {R}T{NR}{D}ry \"x\"{ND}"),
        ("cursor reverse dim letter", f"> {R}{D}T{NR}ry{ND}"),
        ("cursor reverse letter alone", f"> {R}T{NR}"),
        ("cursor reverse letter then plain", f"> {R}T{NR}ry"),
        ("cursor at end of draft", f"> hi{R} {NR}"),
        ("menu line", "❯ 1. Yes\n  2. No"),
        ("menu then prompt below", "❯ 1. Yes\n> "),
        ("prompt then text below", "> \nsome output"),
        ("prompt above draft prompt", "> \n> draft"),
        ("draft above empty prompt", "> draft\n> "),
        ("no prompt", "Welcome to Claude\nok"),
        ("marker no space", ">x"),
        ("marker tab", ">\t"),
        ("color codes", f"{E}[38;5;12m> {E}[0m"),
        ("truecolor codes", f"{E}[38;2;1;2;3m> {E}[48;2;9;9;9m{D}hint{Z}"),
        ("color code with 2 in params", f"{E}[38;5;2m> x"),
        ("color 38;2 with 7", f"{E}[38;2;7;7;7m> {E}[0m"),
        ("sgr reset in middle", f"> {D}hint{Z}x"),
        ("sgr empty is reset", f"> {D}hint{E}[mx"),
        ("osc title", f"{E}]0;title\x07> "),
        ("osc st", f"{E}]8;;http://example.com{E}\\link{E}]8;;{E}\\\n> "),
        ("cursor move escape", f"{E}[2J{E}[H> "),
        ("two-char escape", f"{E}=> "),
        ("lone escape at end", f"> {E}"),
        ("control chars dropped", "> \x07\x08"),
        ("carriage return", "> \r"),
        ("trailing spaces", ">      "),
        ("leading spaces", "     > "),
        ("dim marker", f"{D}> {ND}"),
        ("reverse marker", f"{R}>{NR} "),
        ("prompt in dim placeholder after spaces", f">    {D}hint{ND}   "),
        ("sgr colon params", f"{E}[38:5:1m> "),
        ("sgr 1;2 bold dim", f"> {E}[1;2mhint"),
        ("sgr 2 then 22 then text", f"> {D}a{ND}b"),
        ("wide chars", "> 日本"),
        ("nbsp after marker", "> \u00a0"),
        ("nbsp as separator", ">\u00a0"),
        ("box chars inside text", "> │"),
        ("crlf lines", "> draft\r\n> \r\n"),
        ("many lines empty last", "out\nmore\n> \n\n\n"),
        ("reverse then dim then text", f"> {R} {NR}x"),
        ("reverse space then dim", f"> {R} {NR}{D}hint{ND}"),
        ("reverse dim then plain", f"> {R}{D}x{Z}y"),
        ("reverse two cells", f"> {R}ab{NR}"),
        ("reverse letter dim next only", f"> {R}a{NR}{D}b{ND}c"),
        ("unicode prompt with box", "│ ❯ │"),
        ("box only", "│ │"),
        ("marker only boxed", "│>│"),
    ]
    for name, s in screens:
        g.add(f"prompt_empty {name}", "remotecontrol.prompt_empty", [s])
    for name, s in screens[:40]:
        g.add(f"_cells {name}", "remotecontrol._cells", [s])
    return g


# ================================================================ /proc and tmux reads with fakes
class Fakes:
    """tmux, /proc, the clock and SC_CLK_TCK as data."""

    def __init__(self, f: dict):
        self.f, self.calls = f, []

    def run(self, cmd, **kw):
        self.calls.append(list(cmd))
        if self.f.get("tmux_error"):
            raise OSError("no tmux")
        key = " ".join(cmd[1:3])
        if cmd[1] == "list-windows":
            fmt = cmd[-1]
            out = self.f.get("windows_facts" if fmt.count("\t") == 3 else "windows", "")
            return mock.Mock(returncode=self.f.get("windows_rc", 0), stdout=out, stderr="")
        if cmd[1] == "list-clients":
            c = self.f.get("clients", {"rc": 0, "out": ""})
            return mock.Mock(returncode=c["rc"], stdout=c["out"], stderr="")
        if cmd[1] == "capture-pane":
            c = self.f.get("capture", {"rc": 0, "out": "> "})
            return mock.Mock(returncode=c["rc"], stdout=c["out"], stderr="")
        if cmd[1] == "send-keys":
            rc = self.f.get("send_keys_rc", [0, 0])
            n = sum(1 for c in self.calls if c[1] == "send-keys") - 1
            return mock.Mock(returncode=rc[min(n, len(rc) - 1)], stdout="", stderr="")
        raise AssertionError(key)

    def patches(self):
        procs = {int(k): tuple(v) for k, v in (self.f.get("procs") or {}).items()}
        argv = {int(k): v for k, v in (self.f.get("argv") or {}).items()}
        return [mock.patch.object(rcs.subprocess, "run", side_effect=self.run),
                mock.patch.object(rcs, "_procs", side_effect=lambda: procs),
                mock.patch.object(rcs, "_argv", side_effect=lambda pid: argv.get(pid, [])),
                mock.patch.object(rcs, "_boot_time", side_effect=lambda: self.f.get("boot", 0)),
                mock.patch.object(rcs.os, "sysconf", side_effect=lambda n: TICK),
                mock.patch.object(rcs.time, "time", side_effect=lambda: self.f.get("now", 1_000_000))]


def run_faked(setup: dict, fn):
    fk = Fakes(setup.get("fakes") or {})
    with tempfile.TemporaryDirectory() as d:
        home = Path(d)
        make_tree(home, setup)
        ps = fk.patches()
        for p in ps:
            p.start()
        try:
            r = fn(home)
        finally:
            for p in ps:
                p.stop()
        files_after = read_tree(home / ".config" / "tinyguy") if (home / ".config" / "tinyguy").is_dir() else {}
    return {"return": r, "tmux_calls": fk.calls,
            "typed_after": files_after.get("rc-titles.json")}


WEB_KEY_NOTE = "$KEY(projects/web)"   # Claude Code's folder key of <home>/projects/web (realpath), see folder_key


def facts_group() -> Group:
    g = Group("tinyguy.remotecontrol", "facts.json",
              "u_facts / _rc_process / _pointer / _read_typed with fakes. setup.fakes: windows_facts = tmux "
              "list-windows output (session, window, activity, pane pid), procs = {pid: [ppid, start ticks]}, argv "
              "= {pid: argv}, boot = boot time, SC_CLK_TCK = 100. Paths with $KEY(projects/web) are "
              "folder_key(realpath(<home>/projects/web)). result.return is the function's answer; "
              "tmux_calls the commands run.")

    def subst(home: Path, files: dict) -> dict:
        key = rcs.folder_key(os.path.realpath(home / "projects" / "web"))
        return {k.replace(WEB_KEY_NOTE, key): v for k, v in files.items()}

    def F(name, setup, names):
        def call():
            def fn(home):
                # files whose path names the folder key are written now that <home> is known
                extra = subst(home, setup.get("keyed_files") or {})
                make_tree(home, {"files": extra})
                return rcs.u_facts(str(home), names)
            return run_faked(setup, fn)
        g.add(f"u_facts {name}", "remotecontrol.u_facts", ["$HOME", names], setup=setup, call=call)

    marks = {".config/tinyguy/rc/web": "", ".config/tinyguy/rc/api": "", ".config/tinyguy/rc/g": ""}
    ptr = {f".claude/projects/{WEB_KEY_NOTE}/bridge-pointer.json":
           json.dumps({"sessionId": "cse_01W", "environmentId": "e", "source": "repl", "pid": 300})}
    base_fakes = {"windows_facts": "claude-web\tclaude\t990\t100\nclaude-web\tcodex\t991\t101\n"
                                   "claude-api\tclaude\t500\t200\n",
                  "procs": {"100": [1, 0], "300": [100, 5000], "200": [1, 0], "301": [200, 10]},
                  "argv": {"100": ["bash", "claude-shell", "web"],
                           "300": ["claude", "--continue", "--remote-control", "tg-x-web"],
                           "200": ["bash", "claude-shell", "api"], "301": ["sleep", "3"]},
                  "boot": 900_000}
    F("full", {"files": marks, "dirs": ["projects/web"], "keyed_files": ptr, "fakes": base_fakes},
      ["web", "api", "g", "off"])
    F("nothing on reads nothing", {"files": {}, "fakes": base_fakes}, ["off", "web"])
    F("no names", {"files": marks, "fakes": base_fakes}, [])
    F("tmux fails", {"files": marks, "fakes": {**base_fakes, "windows_rc": 1}}, ["web"])
    F("tmux missing", {"files": marks, "fakes": {**base_fakes, "tmux_error": True}}, ["web"])
    F("mark is a folder not a file", {"dirs": [".config/tinyguy/rc/web"], "fakes": base_fakes}, ["web"])
    F("typed title wins for same pid", {"files": {**marks, ".config/tinyguy/rc-titles.json":
                                                  json.dumps({"web": {"pid": 300, "title": "typed · web"}})},
                                        "dirs": ["projects/web"], "fakes": base_fakes}, ["web"])
    F("typed title for another pid ignored", {"files": {**marks, ".config/tinyguy/rc-titles.json":
                                                        json.dumps({"web": {"pid": 9, "title": "old"}})},
                                              "fakes": base_fakes}, ["web"])
    F("typed title not a string ignored", {"files": {**marks, ".config/tinyguy/rc-titles.json":
                                                     json.dumps({"web": {"pid": 300, "title": 5}})},
                                           "fakes": base_fakes}, ["web"])
    F("no boot time: started null", {"files": marks, "fakes": {**base_fakes, "boot": 0}}, ["web"])
    F("bad window lines skipped", {"files": marks, "fakes": {**base_fakes, "windows_facts":
                                                             "claude-web\tclaude\tx\t100\nclaude-web\tclaude\t1\n"
                                                             "claude-api\tclaude\t5\t200\n"}}, ["web", "api"])
    F("later window line wins", {"files": marks, "fakes": {**base_fakes, "windows_facts":
                                                           "claude-web\tclaude\t1\t200\nclaude-web\tclaude\t2\t100\n"}},
      ["web"])
    F("dotted name session", {"files": {".config/tinyguy/rc/web.v2": ""},
                              "fakes": {**base_fakes, "windows_facts": "claude-web_v2\tclaude\t7\t100\n"}}, ["web.v2"])
    F("deeper rc process (grandchild), --rc=",
      {"files": marks, "fakes": {**base_fakes, "procs": {"100": [1, 0], "110": [100, 1], "300": [110, 250]},
                                 "argv": {"100": ["bash"], "110": ["node", "x"], "300": ["claude", "--rc=deep"]}}},
      ["web"])
    F("pane process itself has --rc: not counted",
      {"files": marks, "fakes": {**base_fakes, "procs": {"100": [1, 0]},
                                 "argv": {"100": ["claude", "--remote-control", "x"]}}}, ["web"])
    F("lowest child pid searched first",
      {"files": marks, "fakes": {**base_fakes, "procs": {"100": [1, 0], "302": [100, 1], "301": [100, 2]},
                                 "argv": {"302": ["claude", "--rc", "b"], "301": ["claude", "--rc", "a"]}}}, ["web"])
    F("pointer pid not int", {"files": marks, "dirs": ["projects/web"], "fakes": base_fakes,
                              "keyed_files": {f".claude/projects/{WEB_KEY_NOTE}/bridge-pointer.json":
                                              json.dumps({"sessionId": "cse_1", "pid": True})}}, ["web"])
    F("pointer without sessionId", {"files": marks, "dirs": ["projects/web"], "fakes": base_fakes,
                                    "keyed_files": {f".claude/projects/{WEB_KEY_NOTE}/bridge-pointer.json":
                                                    json.dumps({"pid": 300})}}, ["web"])
    F("pointer bad json", {"files": marks, "dirs": ["projects/web"], "fakes": base_fakes,
                           "keyed_files": {f".claude/projects/{WEB_KEY_NOTE}/bridge-pointer.json": "{nope"}}, ["web"])
    F("pointer list json", {"files": marks, "dirs": ["projects/web"], "fakes": base_fakes,
                            "keyed_files": {f".claude/projects/{WEB_KEY_NOTE}/bridge-pointer.json": "[1]"}}, ["web"])

    # _rc_process directly
    for name, pane, procs, argv, boot in [
        ("child", 100, {100: (1, 0), 300: (100, 5000)}, {300: ["claude", "--remote-control", "s"]}, 900_000),
        ("none", 100, {100: (1, 0), 300: (100, 5)}, {300: ["sleep"]}, 900_000),
        ("pane missing from procs", 100, {300: (100, 5)}, {300: ["claude", "--rc", "s"]}, 1),
        ("no boot", 100, {100: (1, 0), 300: (100, 5000)}, {300: ["claude", "--rc", "s"]}, 0),
        ("arg is argv[0] not counted", 100, {100: (1, 0), 300: (100, 5)}, {300: ["--rc", "s"]}, 1),
        ("bfs order", 1, {1: (0, 0), 2: (1, 0), 3: (1, 0), 4: (2, 0), 5: (3, 0)},
         {4: ["c", "--rc", "deep-2"], 3: ["c", "--rc", "shallow"]}, 1),
        ("cycle", 1, {1: (2, 0), 2: (1, 0)}, {}, 1),
        ("empty name", 1, {1: (0, 0), 2: (1, 0)}, {2: ["c", "--remote-control"]}, 10),
        ("floor ticks", 1, {1: (0, 0), 2: (1, 199)}, {2: ["c", "--rc", "x"]}, 10),
    ]:
        def call(pane=pane, procs=procs, argv=argv, boot=boot):
            with mock.patch.object(rcs, "_argv", side_effect=lambda pid: argv.get(pid, [])):
                return rcs._rc_process(pane, procs, boot, TICK)
        g.add(f"_rc_process {name}", "remotecontrol._rc_process", [pane, "$PROCS", boot, TICK],
              setup={"procs": {str(k): list(v) for k, v in procs.items()},
                     "argv": {str(k): v for k, v in argv.items()}}, call=call)

    # deep chain: more than 64 processes searched stops
    chain = {i: (i - 1, 0) for i in range(1, 80)}
    def chain_call(argv_map):
        def call():
            with mock.patch.object(rcs, "_argv", side_effect=lambda pid: argv_map.get(pid, [])):
                return rcs._rc_process(1, chain, 1, TICK)
        return call
    for name, am in [("stops after 64", {79: ["c", "--rc", "far"]}), ("within 64", {50: ["c", "--rc", "near"]}),
                     ("at 65th", {65: ["c", "--rc", "edge65"]}), ("at 66th", {66: ["c", "--rc", "edge66"]})]:
        g.add(f"_rc_process {name}", "remotecontrol._rc_process", [1, "$PROCS", 1, TICK],
              setup={"procs": {str(k): list(v) for k, v in chain.items()},
                     "argv": {str(k): v for k, v in am.items()}}, call=chain_call(am))

    # _read_typed
    for name, text in [("missing", None), ("ok", json.dumps({"web": {"pid": 1, "title": "t"}})),
                       ("not dict", "[1]"), ("bad json", "{"), ("non-dict entries dropped",
                                                                json.dumps({"a": 1, "b": {"x": 1}, "c": "s"}))]:
        setup = {"files": {".config/tinyguy/rc-titles.json": text} if text is not None else {}}
        g.add(f"_read_typed {name}", "remotecontrol._read_typed", ["$HOME"], setup=setup,
              call=lambda setup=setup: with_dir(setup, lambda root: rcs._read_typed(root)))
    g.add("_write_typed format", "remotecontrol._write_typed", ["$HOME", {"web": {"pid": 3, "title": "é · x"},
                                                                          "a": {"title": "t", "pid": 1}}],
          call=lambda: with_dir({}, lambda root: (rcs._write_typed(root, {"web": {"pid": 3, "title": "é · x"},
                                                                          "a": {"title": "t", "pid": 1}}),
                                                  (root / ".config/tinyguy/rc-titles.json").read_text())[1]),
          note="result is the file's text after the write")
    return g


def sync_group() -> Group:
    g = Group("tinyguy.remotecontrol", "sync.json",
              "u_sync(home, spec, rename) with fakes. setup.fakes: windows = tmux list-windows output (session, "
              "window, pane pid); procs/argv as in facts.json; clients = list-clients {rc, out} (client_activity "
              "per line); capture = capture-pane {rc, out}; send_keys_rc = return codes of the two send-keys "
              "calls; now = time.time(). result: return, tmux_calls, typed_after (rc-titles.json text after, "
              "null when not written).")
    NOW = 1_000_000
    sp = {"web": {"kind": "copy", "parts": ["example", "web", ""]},
          "g": {"kind": "group", "parts": ["example", "Shop", ""]},
          "api": {"kind": "copy", "parts": ["example", "api", "fix"]}}
    files = {"projects/web/.git/HEAD": "ref: refs/heads/main\n", ".config/tinyguy/rc/web": ""}
    fakes = {"windows": "claude-web\tclaude\t100\nclaude-g\tclaude\t200\nclaude-web\tcodex\t101\nother\tclaude\t9\n",
             "procs": {"100": [1, 0], "300": [100, 5000], "200": [1, 0], "400": [200, 10]},
             "argv": {"300": ["claude", "--remote-control", "example · web · main"],
                      "400": ["claude", "--remote-control", "tg-old-g"]},
             "boot": 900_000, "now": NOW, "clients": {"rc": 0, "out": f"{NOW - 100}\n"},
             "capture": {"rc": 0, "out": "│ > │"}}

    def S(name, setup, rename, spec=sp):
        def call():
            return run_faked(setup, lambda home: rcs.u_sync(str(home), spec, rename))
        g.add(f"u_sync {name}", "remotecontrol.u_sync", ["$HOME", spec, rename], setup=setup, call=call)

    S("no rename: pending", {"files": files, "fakes": fakes}, False)
    S("rename when safe", {"files": files, "fakes": fakes}, True)
    S("rename refused: recent typing", {"files": files, "fakes": {**fakes, "clients": {"rc": 0, "out": f"{NOW - 5}\n"}}},
      True)
    S("rename: typing exactly TYPING_WINDOW ago is safe",
      {"files": files, "fakes": {**fakes, "clients": {"rc": 0, "out": f"{NOW - rcs.TYPING_WINDOW}\n"}}}, True)
    S("rename: no clients attached", {"files": files, "fakes": {**fakes, "clients": {"rc": 0, "out": ""}}}, True)
    S("rename: list-clients fails", {"files": files, "fakes": {**fakes, "clients": {"rc": 1, "out": ""}}}, True)
    S("rename: draft on screen", {"files": files, "fakes": {**fakes, "capture": {"rc": 0, "out": "> half typed"}}}, True)
    S("rename: capture fails", {"files": files, "fakes": {**fakes, "capture": {"rc": 1, "out": "> "}}}, True)
    S("rename: first send-keys fails", {"files": files, "fakes": {**fakes, "send_keys_rc": [1, 0]}}, True)
    S("rename: Enter fails", {"files": files, "fakes": {**fakes, "send_keys_rc": [0, 1]}}, True)
    S("no tmux windows", {"files": files, "fakes": {**fakes, "windows": ""}}, True)
    S("tmux missing", {"files": files, "fakes": {**fakes, "tmux_error": True}}, True)
    S("already right title: nothing typed",
      {"files": files, "fakes": {**fakes, "argv": {"300": ["claude", "--rc", "example · web · main"],
                                                    "400": ["claude", "--rc", "example · Shop"]}}}, True)
    S("typed title kept for same pid",
      {"files": {**files, ".config/tinyguy/rc-titles.json":
                 json.dumps({"g": {"pid": 400, "title": "example · Shop"}, "gone": {"pid": 1, "title": "x"}})},
       "fakes": fakes}, False)
    S("typed title for old pid dropped",
      {"files": {**files, ".config/tinyguy/rc-titles.json": json.dumps({"g": {"pid": 9, "title": "example · Shop"}})},
       "fakes": fakes}, False)
    S("typed entries unchanged: no write",
      {"files": {**files, ".config/tinyguy/rc-titles.json": json.dumps({"g": {"pid": 400, "title": "example · Shop"}})},
       "fakes": {**fakes, "argv": {"300": ["claude", "--rc", "example · web · main"],
                                   "400": ["claude", "--rc", "tg-old-g"]}}}, False)
    S("window without rc process", {"files": files, "fakes": {**fakes, "argv": {}}}, True)
    S("no procs", {"files": files, "fakes": {**fakes, "procs": {}}}, True)
    S("empty spec", {"files": files, "fakes": fakes}, True, {})
    S("duplicate titles in spec", {"files": files, "fakes": fakes}, False,
      {"web": {"kind": "group", "parts": ["m", "G", ""]}, "g": {"kind": "group", "parts": ["m", "G", ""]}})
    return g


def main_group() -> Group:
    g = Group("tinyguy.remotecontrol", "main.json",
              "main(argv): `python3 -m tinyguy.remotecontrol title <name>`. setup: list_json (the person's list, "
              "what lists.load_mine returns), domain/dashboard_host/remote_control (cfg.load()'s answer), "
              "files under $HOME. result: {exit, stdout}.")

    def M(name, argv, list_json=None, rc=None, files=None, load_error=False, domain="example.com"):
        setup = {"list_json": list_json, "domain": domain, "remote_control": rc, "files": files or {},
                 **({"list_error": True} if load_error else {})}

        def call():
            def fn(home: Path):
                def load_mine():
                    if load_error:
                        raise lists.ListError("not JSON")
                    return lists.parse(list_json or json.dumps({"version": 1}), "pat")
                buf = io.StringIO()
                with mock.patch.object(lists, "load_mine", side_effect=load_mine), \
                        mock.patch.object(cfg, "load", side_effect=lambda: cfg.Config(
                            domain=domain, remote_control=cfg.parse_remote_control(rc))), \
                        mock.patch.dict(os.environ, {"HOME": str(home)}), redirect_stdout(buf):
                    code = rcs.main(argv)
                return {"exit": code, "stdout": buf.getvalue()}
            return with_dir(setup, fn)
        g.add(name, "remotecontrol.main", [argv], setup=setup, call=call)

    lj = json.dumps({"version": 1, "copies": [{"name": "web", "repo": "acme/web"},
                                              {"name": "lib", "repo": "acme/lib", "rc_name": "fix"}],
                     "groups": [{"name": "g", "label": "Shop", "copies": ["lib"]}]})
    M("no args", [])
    M("wrong verb", ["name", "web"])
    M("too many", ["title", "web", "x"])
    M("copy with branch", ["title", "web"], lj, files={"projects/web/.git/HEAD": "ref: refs/heads/main\n"})
    M("copy without branch", ["title", "web"], lj)
    M("group", ["title", "g"], lj)
    M("group member is not a session", ["title", "lib"], lj)
    M("unknown name", ["title", "nope"], lj)
    M("prefix set", ["title", "g"], lj, rc={"prefix": "lab"})
    M("list unreadable", ["title", "web"], lj, load_error=True)
    M("empty domain", ["title", "g"], json.dumps({"version": 1, "copies": [{"name": "a", "repo": "o/a"}],
                                                 "groups": [{"name": "g", "label": "", "copies": ["a"]}]}),
      domain="")
    return g


def main():
    groups = [names_group(), describe_group(), files_group(), spec_group(), machine_group(), config_group(),
              lists_group(), screens_group(), facts_group(), sync_group(), main_group()]
    total = 0
    for gr in groups:
        n = gr.write()
        total += n
        print(f"{gr.fname}: {n}")
    print(f"total: {total}")


if __name__ == "__main__":
    main()
