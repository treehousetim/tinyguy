#!/usr/bin/env python3.12
"""Record golden fixtures of the Python agents area for the Go port's parity tests.

Covers lib/tinyguy/agents.py, agentjob.py, foldertrust.py and copygit.py. Run:

    python3.12 testdata/golden/agents/record.py

It writes agents.json, agentjob.json, foldertrust.json and copygit.json beside itself.
Everything runs hermetically (tests/hermetic.py: every TINYGUY_* path in a temporary
folder), in temporary homes, with no root, network, systemd or real home.

Each case: {name, fn, args, kwargs, setup?, result | error, ...observed}. Besides the
return value a case may record what it observed:
  after   the temporary home (or folder) afterwards: {files: {path: text}, modes: {path:
          "0644"}, links: {path: target}, dirs: [empty folders]}
  said    the lines passed to the say callback
  stdout / stderr   what a main() printed
  calls   the commands a fake runner (subprocess.run / systemd-run / npm) was given
  requested         the URLs a fake opener was asked for
  state   a state file's JSON afterwards
Paths are written with placeholders: <home> (the temporary home, links resolved),
<tmp> (another temporary folder), <repo> (the repository root).
Times are fixed: time.time() returns 1700000000 wherever the code reads it.
"""
from __future__ import annotations

import base64
import contextlib
import dataclasses
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
import tomllib
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401

from tinyguy import agentjob  # noqa: E402
from tinyguy import agents as ag  # noqa: E402
from tinyguy import config as cfg  # noqa: E402
from tinyguy import copygit  # noqa: E402
from tinyguy import foldertrust as ft  # noqa: E402
from tinyguy import lists  # noqa: E402
from tinyguy import provision  # noqa: E402

NOW = 1700000000
SUBS: list[tuple[str, str]] = []      # (real path, placeholder), longest first


def sub_path(real: str, placeholder: str) -> None:
    for p in {real, os.path.realpath(real)}:
        SUBS.append((p, placeholder))
    SUBS.sort(key=lambda x: -len(x[0]))


def norm(x):
    if isinstance(x, str):
        for real, ph in SUBS:
            x = x.replace(real, ph)
        return x
    if isinstance(x, Path):
        return norm(str(x))
    if isinstance(x, bytes):
        return {"base64": base64.b64encode(x).decode()}
    if dataclasses.is_dataclass(x) and not isinstance(x, type):
        return norm(dataclasses.asdict(x))
    if isinstance(x, dict):
        return {norm(str(k)) if not isinstance(k, str) else norm(k): norm(v) for k, v in x.items()}
    if isinstance(x, (list, tuple)):
        return [norm(v) for v in x]
    if isinstance(x, (set, frozenset)):
        return sorted(norm(v) for v in x)
    return x


def run(fn, *a, **kw):
    """(result, error) of fn(*a, **kw)."""
    try:
        return fn(*a, **kw), None
    except SystemExit as e:
        return None, {"type": "SystemExit", "message": str(e.code)}
    except BaseException as e:  # noqa: BLE001
        return None, {"type": type(e).__name__, "message": norm(str(e))}


class Recorder:
    def __init__(self, module: str, note: str = ""):
        self.module, self.note, self.cases = module, note, []

    def add(self, name, fn, args=(), kwargs=None, call=None, setup=None, **observed):
        """call(): runs it (defaults to the function itself on args)."""
        kwargs = kwargs or {}
        res, err = run(call) if call else run(eval_fn(fn), *args, **kwargs)
        c = {"name": name, "fn": fn, "args": norm(list(args)), "kwargs": norm(kwargs)}
        if setup is not None:
            c["setup"] = norm(setup)
        if err:
            c["error"] = err
        else:
            c["result"] = norm(res)
        for k, v in observed.items():
            c[k] = norm(v() if callable(v) else v)
        self.cases.append(c)
        return res, err

    def addx(self, name, fn, args, kwargs, setup, body):
        """body() -> (result-or-exception-wrapper, observed dict). For cases whose observation
        comes after the call."""
        out = {}
        res, err = run(body, out)
        c = {"name": name, "fn": fn, "args": norm(list(args)), "kwargs": norm(kwargs)}
        if setup is not None:
            c["setup"] = norm(setup)
        if err:
            c["error"] = err
        else:
            c["result"] = norm(res)
        for k, v in out.items():
            c[k] = norm(v)
        self.cases.append(c)

    def write(self):
        p = HERE / f"{self.module.split('.')[-1]}.json"
        doc = {"module": self.module, "note": self.note, "cases": self.cases}
        p.write_text(json.dumps(doc, indent=1, ensure_ascii=False, sort_keys=False) + "\n")
        return p, len(self.cases)


def eval_fn(dotted: str):
    mod, _, name = dotted.rpartition(".")
    m = {"tinyguy.agents": ag, "tinyguy.agentjob": agentjob, "tinyguy.foldertrust": ft,
         "tinyguy.copygit": copygit}[mod]
    return getattr(m, name)


# ------------------------------------------------------------------ helpers
def mkconfig(agents: dict | None = None, catalog: list | None = None) -> cfg.Config:
    return cfg.Config(domain="example.com", agents=cfg.AgentsConfig(**(agents or {})),
                      catalog=tuple(cfg.CatalogEntry(**e) for e in (catalog or [])))


def newhome() -> Path:
    d = Path(tempfile.mkdtemp(dir=hermetic.TMP, prefix="home-"))
    sub_path(str(d), "<home>")
    return d


def build(root: Path, setup: dict) -> None:
    for rel in setup.get("dirs", []):
        (root / rel).mkdir(parents=True, exist_ok=True)
    for rel, text in setup.get("files", {}).items():
        (root / rel).parent.mkdir(parents=True, exist_ok=True)
        (root / rel).write_text(text)
    for rel, mode in setup.get("modes", {}).items():
        os.chmod(root / rel, int(mode, 8))
    for rel, target in setup.get("links", {}).items():
        (root / rel).parent.mkdir(parents=True, exist_ok=True)
        os.symlink(target.replace("<home>", str(root)), root / rel)


def snapshot(root: Path, skip=(".git",)) -> dict:
    files, modes, links, dirs = {}, {}, {}, []
    for dp, dns, fns in os.walk(root):
        dns[:] = sorted(d for d in dns if d not in skip)
        rel_d = os.path.relpath(dp, root)
        for d in list(dns):
            p = Path(dp) / d
            if p.is_symlink():
                links[os.path.normpath(os.path.join(rel_d, d))] = os.readlink(p)
                dns.remove(d)
        if not dns and not fns and rel_d != ".":
            dirs.append(rel_d)
        for f in sorted(fns):
            p = Path(dp) / f
            rel = os.path.normpath(os.path.join(rel_d, f))
            if p.is_symlink():
                links[rel] = os.readlink(p)
                continue
            try:
                files[rel] = p.read_text()
            except UnicodeDecodeError:
                files[rel] = {"base64": base64.b64encode(p.read_bytes()).decode()}
            modes[rel] = oct(p.stat().st_mode & 0o777).replace("0o", "0")
    return {"files": files, "modes": modes, "links": links, "dirs": sorted(dirs)}


@contextlib.contextmanager
def fixed_time():
    with mock.patch("time.time", return_value=float(NOW)):
        yield


class Proc:
    def __init__(self, rc=0, out="", err=""):
        self.returncode, self.stdout, self.stderr = rc, out, err


# ================================================================== agents.py
def record_agents() -> Recorder:
    R = Recorder("tinyguy.agents", "lib/tinyguy/agents.py. Constants are recorded as cases of fn 'const:<NAME>'.")
    # constants
    for name in ("ORDER", "PERSON_PROGRAMS", "OPTIONAL", "GROK_INSTALLER", "AGY_INSTALLER", "AGY_MANIFEST",
                 "RETIRED_NPM", "LATEST_URLS", "UPDATE_MARK", "TOML_SETTINGS", "UPDATE_SETTINGS",
                 "SHARED_SKILL", "PLUGIN_FILES", "AGY_REMOVE", "GROK_REMOVE"):
        R.cases.append({"name": f"const {name}", "fn": f"const:{name}", "args": [], "kwargs": {},
                        "result": norm(getattr(ag, name))})
    R.cases.append({"name": "const ID_RE", "fn": "const:ID_RE", "args": [], "kwargs": {}, "result": ag.ID_RE.pattern})
    R.cases.append({"name": "const VERSION_RE", "fn": "const:VERSION_RE", "args": [], "kwargs": {},
                    "result": ag.VERSION_RE.pattern})
    for aid, a in ag.AGENTS.items():
        R.cases.append({"name": f"registry {aid}", "fn": "const:AGENTS", "args": [aid], "kwargs": {},
                        "result": norm(a)})

    def A(i):
        return ag.AGENTS[i]

    # npm_program
    for aid in ag.ORDER:
        R.add(f"npm_program {aid} prefix /usr/local", "tinyguy.agents.npm_program",
              call=lambda aid=aid: ag.npm_program(A(aid), Path("/usr/local")), args=[aid, "/usr/local"])
    R.add("npm_program codex prefix /opt/npm", "tinyguy.agents.npm_program", args=["codex", "/opt/npm"],
          call=lambda: ag.npm_program(A("codex"), Path("/opt/npm")))

    # turned_on / public
    configs = {
        "defaults": {},
        "claude off": {"claude": False},
        "all on": {"claude": True, "codex": True, "grok": True, "agy": True},
        "only codex": {"claude": False, "codex": True},
        "grok and agy": {"grok": True, "agy": True},
    }
    for label, agents in configs.items():
        R.add(f"turned_on {label}", "tinyguy.agents.turned_on", args=[], setup={"config": {"agents": agents}},
              call=lambda agents=agents: [a.id for a in ag.turned_on(mkconfig(agents))])
    for aid in ag.ORDER:
        for on in (True, False):
            R.add(f"public {aid} on={on}", "tinyguy.agents.public", args=[aid, on],
                  call=lambda aid=aid, on=on: ag.public(A(aid), on))

    # version_key / newer
    vers = ["1.2.3", "0.0.0", "10.20.30", "1.2.3-beta.1", "1.2.3-beta.2", "1.2.3-beta.10", "1.2.3-alpha",
            "1.2.3-1", "1.2.3-rc.1.x", "1.2", "1.2.3.4", "v1.2.3", "", "abc", "01.002.3", "1.2.3-",
            "1.2.3-a.b.c", "999999.0.0", "1.2.3 ", " 1.2.3", "1.2.3-0", "1.2.3-x-y"]
    for v in vers:
        R.add(f"version_key {v!r}", "tinyguy.agents.version_key", args=[v])
    R.add("version_key None", "tinyguy.agents.version_key", args=[None])
    pairs = [("1.2.4", "1.2.3"), ("1.2.3", "1.2.4"), ("1.2.3", "1.2.3"), ("1.10.0", "1.9.9"), ("2.0.0", "10.0.0"),
             ("1.2.3", "1.2.3-beta.1"), ("1.2.3-beta.1", "1.2.3"), ("1.2.3-beta.10", "1.2.3-beta.2"),
             ("1.2.3-beta", "1.2.3-alpha"), ("1.2.3-2", "1.2.3-beta"), ("1.2.3-beta", "1.2.3-2"),
             ("1.2.3-1.2", "1.2.3-1"), ("1.2.3", ""), ("", "1.2.3"), ("", ""), ("x", "y"), ("0.0.1", "nope"),
             ("1.0.120", "1.0.104"), ("0.174.0", "0.175.0"), ("1.5.26", "1.5.25"), ("1.2.3-a.1", "1.2.3-a.b")]
    for a, b in pairs:
        R.add(f"newer {a!r} {b!r}", "tinyguy.agents.newer", args=[a, b])

    # wanted
    wcases = [("claude", {}), ("claude", {"claude": True}), ("codex", {}), ("codex", {"codex_version": "0.175.0"}),
              ("codex", {"codex_version": "0.100.0"}), ("codex", {"codex_version": "0.174.0"}),
              ("grok", {"grok_version": "99.2.0"}), ("grok", {"grok_version": "1.0.104-beta.1"}), ("grok", {}),
              ("agy", {}), ("agy", {"agy_version": "1.5.26"}), ("agy", {"agy_version": "1.0.0"}),
              ("codex", {"codex_version": "0.174.0-rc.1"}), ("codex", {"codex_version": "0.174.1-rc.1"})]
    for aid, agents in wcases:
        R.add(f"wanted {aid} {agents}", "tinyguy.agents.wanted", args=[aid], setup={"config": {"agents": agents}},
              call=lambda aid=aid, agents=agents: ag.wanted(A(aid), mkconfig(agents)))

    # find_version
    fv = ["codex-cli 0.174.0", "1.0.104", "grok 1.0.104 (abc123)", "2.0.31 (Claude Code)", "agy version 1.5.25-beta.3",
          "no version here", "", "1.2", "v1.2.3", "1.2.3.4", "x1.2.3", "1.2.3-", "1.2.3-_bad", "1234567.1.1",
          "version 1.2.3-rc.1+build", "1.2.3-" + "a" * 41, "1.2.3-" + "a" * 40, "first 1.0.0 then 2.0.0",
          "1.2.3abc", "ver=10.20.30\n", "foo_1.2.3", "1.2.3-a.b_c"]
    for t in fv:
        R.add(f"find_version {t!r}", "tinyguy.agents.find_version", args=[t])
    R.add("find_version None", "tinyguy.agents.find_version", args=[None])

    # fetch_latest (a fake opener answering in turn)
    def opener_for(responses, seen):
        it = iter(responses)

        def op(req, timeout=0):
            seen.append({"url": req.full_url, "headers": dict(sorted(req.header_items())), "timeout": timeout})
            r = next(it)
            if "error" in r:
                kind, msg = r["error"]
                if kind == "URLError":
                    import urllib.error
                    raise urllib.error.URLError(msg)
                raise OSError(msg)

            class Resp(io.BytesIO):
                def __enter__(self):
                    return self

                def __exit__(self, *a):
                    return False
            return Resp(r["body"].encode() if isinstance(r["body"], str) else r["body"])
        return op

    fl = [("claude", [{"body": "2.1.0\n"}]),
          ("claude", [{"body": "  2.1.0  \nmore\n"}]),
          ("claude", [{"body": ""}]),
          ("claude", [{"body": "<html>"}]),
          ("claude", [{"error": ("OSError", "down")}]),
          ("claude", [{"error": ("URLError", "timed out")}]),
          ("codex", [{"body": '{"version": "0.175.0", "name": "@openai/codex"}'}]),
          ("codex", [{"body": '{"version": "1.2.3; x"}'}]),
          ("codex", [{"body": "not json"}]),
          ("codex", [{"body": "[1, 2]"}]),
          ("codex", [{"body": '{"version": 5}'}]),
          ("codex", [{"body": '{"name": "x"}'}]),
          ("grok", [{"body": "1.0.120\r\n"}]),
          ("grok", [{"error": ("OSError", "down")}, {"body": "1.0.120\r\n"}]),
          ("grok", [{"body": "nope"}, {"body": "1.0.121"}]),
          ("grok", [{"body": "nope"}, {"body": "still nope"}]),
          ("grok", [{"error": ("URLError", "refused")}, {"error": ("OSError", "down")}]),
          ("agy", [{"body": '{"version": "1.5.30", "url": "https://example.com/agy", "sha512": "00"}'}]),
          ("agy", [{"body": '{"version": "v1.5.30"}'}]),
          ("agy", [{"body": "1.5.30"}])]
    for i, (aid, responses) in enumerate(fl):
        seen: list = []
        R.add(f"fetch_latest {aid} #{i}", "tinyguy.agents.fetch_latest", args=[aid],
              setup={"responses": [{"error": list(r["error"])} if "error" in r else r for r in responses]},
              call=lambda aid=aid, responses=responses, seen=seen: ag.fetch_latest(A(aid), opener_for(responses, seen)),
              requested=seen)

    # read_versions / write_versions
    for label, text in [("missing", None), ("object", '{"checked": 1, "agents": {}}'), ("list", "[1]"),
                        ("not json", "{"), ("empty", ""), ("string", '"x"')]:
        d = Path(tempfile.mkdtemp(dir=hermetic.TMP))
        sub_path(str(d), "<tmp>")
        p = d / "v.json"
        if text is not None:
            p.write_text(text)
        R.add(f"read_versions {label}", "tinyguy.agents.read_versions", args=["<tmp>/v.json"],
              setup={"files": {} if text is None else {"v.json": text}},
              call=lambda p=p: ag.read_versions(p))
    d = Path(tempfile.mkdtemp(dir=hermetic.TMP))
    sub_path(str(d), "<tmp>")
    val = {"checked": NOW, "agents": {"agy": {"latest": "1.5.30", "update": True}}}
    R.add("write_versions", "tinyguy.agents.write_versions", args=[val, "<tmp>/sub/v.json"],
          call=lambda: ag.write_versions(val, d / "sub" / "v.json"), after=lambda: snapshot(d))

    # updates_available
    for label, st in [("empty", {}), ("none", {"agents": None}),
                      ("some", {"agents": {"agy": {"update": True}, "grok": {"update": True}, "codex": {"update": False},
                                           "claude": {"update": True}}}),
                      ("codex only", {"agents": {"codex": {"update": 1}}}),
                      ("null agent", {"agents": {"codex": None, "grok": {"update": "yes"}}}),
                      ("order", {"agents": {"agy": {"update": True}, "codex": {"update": True}}})]:
        R.add(f"updates_available {label}", "tinyguy.agents.updates_available", args=[st])

    # npm_installed_version
    for label, files in [("installed", {"lib/node_modules/@openai/codex/package.json": '{"version": "0.174.0"}'}),
                         ("missing", {}), ("bad json", {"lib/node_modules/@openai/codex/package.json": "{"}),
                         ("no version", {"lib/node_modules/@openai/codex/package.json": '{"name": "x"}'}),
                         ("numeric version", {"lib/node_modules/@openai/codex/package.json": '{"version": 3}'})]:
        pre = Path(tempfile.mkdtemp(dir=hermetic.TMP))
        sub_path(str(pre), "<tmp>")
        build(pre, {"files": files})
        R.add(f"npm_installed_version codex {label}", "tinyguy.agents.npm_installed_version", args=["codex", "<tmp>"],
              setup={"prefix_files": files}, call=lambda pre=pre: ag.npm_installed_version(A("codex"), pre))
    R.add("npm_installed_version grok (a person's agent)", "tinyguy.agents.npm_installed_version",
          args=["grok", "<tmp>"], call=lambda: ag.npm_installed_version(A("grok"), Path("/nonexistent")))

    # machine_plan
    pkg = "lib/node_modules/@openai/codex/package.json"
    for label, agents, files in [("off, none", {}, {}), ("off, installed", {}, {pkg: '{"version": "0.1.0"}'}),
                                 ("on, none", {"codex": True}, {}),
                                 ("on, at pin", {"codex": True}, {pkg: '{"version": "0.174.0"}'}),
                                 ("on, older", {"codex": True}, {pkg: '{"version": "0.170.0"}'}),
                                 ("on, chosen newer", {"codex": True, "codex_version": "0.180.0"},
                                  {pkg: '{"version": "0.174.0"}'}),
                                 ("on, chosen newer, installed", {"codex": True, "codex_version": "0.180.0"},
                                  {pkg: '{"version": "0.180.0"}'}),
                                 ("on, newer installed", {"codex": True}, {pkg: '{"version": "0.190.0"}'})]:
        pre = Path(tempfile.mkdtemp(dir=hermetic.TMP))
        sub_path(str(pre), "<tmp>")
        build(pre, {"files": files})
        R.add(f"machine_plan {label}", "tinyguy.agents.machine_plan", args=["<tmp>"],
              setup={"config": {"agents": agents}, "prefix_files": files},
              call=lambda agents=agents, pre=pre: [[a.id, act] for a, act in ag.machine_plan(mkconfig(agents), pre)])

    # npm_args
    for args in [("codex", "install", "/usr/local", ""), ("codex", "install", "/usr/local", "0.180.0"),
                 ("codex", "install", "/p", "1.2.3-beta.1"), ("codex", "install", "/p", "1.2.3; rm -rf /"),
                 ("codex", "install", "/p", "latest"), ("codex", "remove", "/usr/local", ""),
                 ("codex", "uninstall", "/p", "x"), ("grok", "install", "/p", "1.0.0")]:
        aid, action, prefix, v = args
        R.add(f"npm_args {args}", "tinyguy.agents.npm_args", args=list(args),
              call=lambda aid=aid, action=action, prefix=prefix, v=v: ag.npm_args(A(aid), action, Path(prefix), v))

    # machine (NPM_PREFIX a temporary folder; npm faked)
    mcases = [
        ("check, all off, nothing installed", {}, {}, True, {}),
        ("check, codex on", {"codex": True}, {}, True, {}),
        ("check, codex off but installed, retired there", {},
         {pkg: '{"version": "0.1.0"}', "lib/node_modules/@google/gemini-cli/package.json": "{}"}, True, {}),
        ("check, codex at its version", {"codex": True}, {pkg: '{"version": "0.174.0"}'}, True, {}),
        ("run, install ok", {"codex": True, "codex_version": "0.180.0"}, {}, False, {"default": [0, "", ""]}),
        ("run, install fails", {"codex": True}, {}, False,
         {"default": [1, "", "npm ERR! one\nnpm ERR! two\nnpm ERR! three\nnpm ERR! four\n"]}),
        ("run, install fails stdout only", {"codex": True}, {}, False, {"default": [1, "only stdout\n", ""]}),
        ("run, remove and retired ok", {}, {pkg: '{"version": "0.1.0"}',
                                            "lib/node_modules/@google/gemini-cli/package.json": "{}"}, False,
         {"default": [0, "", ""]}),
        ("run, retired removal fails", {}, {"lib/node_modules/@google/gemini-cli/package.json": "{}"}, False,
         {"default": [1, "", "EACCES\n"]}),
        ("run, ok at version", {"codex": True}, {pkg: '{"version": "0.174.0"}'}, False, {"default": [0, "", ""]}),
    ]
    for label, agents, files, check, npm in mcases:
        pre = Path(tempfile.mkdtemp(dir=hermetic.TMP))
        sub_path(str(pre), "<prefix>")
        build(pre, {"files": files})
        said, calls = [], []

        def fake_run(cmd, npm=npm, calls=calls, **kw):
            calls.append(cmd)
            rc, out, err = npm["default"]
            return Proc(rc, out, err)

        def go(agents=agents, check=check, pre=pre, said=said, fake_run=fake_run):
            with mock.patch.object(ag, "NPM_PREFIX", pre), mock.patch.object(ag.subprocess, "run", fake_run):
                return ag.machine(mkconfig(agents), check=check, say=said.append)
        R.add(f"machine {label}", "tinyguy.agents.machine", args=[], kwargs={"check": check},
              setup={"config": {"agents": agents}, "NPM_PREFIX": "<prefix>", "prefix_files": files,
                     "npm_result": npm.get("default")},
              call=go, said=said, calls=calls)

    # check_versions
    class H:
        def __init__(self, people):
            self.people = people

        def agents_people_versions(self, c):
            return self.people
    people = {"pat@example.com": {"claude": "2.0.1", "grok": "1.0.100", "agy": "1.5.25"},
              "al@example.com": {"claude": "2.0.3", "grok": "", "agy": "1.5.26"}}
    latest = {"claude": "2.1.0", "agy": "99.0.0", "codex": "0.0.1", "grok": "1.0.200"}
    cvc = [("all on, codex fails", {"agy": True, "codex": True, "grok": True}, people, {"codex": "ValueError:registry down"}, {}),
           ("defaults", {}, people, {}, {}),
           ("codex installed older", {"codex": True}, {}, {}, {pkg: '{"version": "0.170.0"}'}),
           ("codex newest older than installed", {"codex": True}, {}, {"codex": "0.100.0"}, {pkg: '{"version": "0.174.0"}'}),
           ("codex not installed, latest newer than wanted", {"codex": True}, {}, {"codex": "0.200.0"}, {}),
           ("grok nobody has it", {"grok": True}, {"pat@example.com": {"grok": ""}}, {}, {}),
           ("grok missing key for a person", {"grok": True}, {"pat@example.com": {}}, {}, {}),
           ("auto_update on", {"agy": True, "auto_update": True, "agy_version": "1.6.0"}, people, {}, {}),
           ("fetch OSError", {"grok": True}, people, {"grok": "OSError:" + "x" * 250}, {}),
           ("claude off", {"claude": False, "agy": True}, people, {}, {})]
    for label, agents, ppl, override, files in cvc:
        pre = Path(tempfile.mkdtemp(dir=hermetic.TMP))
        sub_path(str(pre), "<prefix>")
        build(pre, {"files": files})
        out = pre / "v.json"

        def fetch(a, override=override):
            v = override.get(a.id, latest[a.id])
            if ":" in v:
                kind, msg = v.split(":", 1)
                raise {"ValueError": ValueError, "OSError": OSError}[kind](msg)
            return v

        def go(agents=agents, ppl=ppl, fetch=fetch, pre=pre, out=out):
            with fixed_time():
                return ag.check_versions(H(ppl), mkconfig(agents), fetch=fetch, path=out, prefix=pre)
        latest_used = {**latest, **override}
        R.add(f"check_versions {label}", "tinyguy.agents.check_versions", args=[],
              setup={"config": {"agents": agents}, "people_versions": ppl,
                     "latest": {k: (v if ":" not in v else {"raise": v.split(":", 1)[0], "message": v.split(":", 1)[1]})
                                for k, v in latest_used.items()},
                     "prefix_files": files, "time": NOW},
              call=go, state=lambda out=out: json.loads(out.read_text()) if out.exists() else None)

    # grok_install_script / agy_install_script
    for v in ["1.0.104", "1.0.104-beta.1", "latest", "1.0; rm -rf ~", "", "1.0.0.0"]:
        R.add(f"grok_install_script {v!r}", "tinyguy.agents.grok_install_script", args=[v])
    R.add("agy_install_script", "tinyguy.agents.agy_install_script")

    # u_signed_in
    sicases = [
        ("nothing", {}, ["claude", "codex", "grok", "agy"]),
        ("claude creds", {".claude/.credentials.json": "{}"}, ["claude", "codex"]),
        ("codex auth", {".codex/auth.json": "{}"}, ["codex"]),
        ("grok auth", {".grok/auth.json": "{}"}, ["grok"]),
        ("grok api key", {".grok/config.toml": 'api_key = "xai-123"\n'}, ["grok"]),
        ("grok export api key", {".grok/config.toml": "  export api_key=abc\n"}, ["grok"]),
        ("grok empty key", {".grok/config.toml": "api_key = \n"}, ["grok"]),
        ("grok commented key", {".grok/config.toml": "# api_key = x\n"}, ["grok"]),
        ("grok other key", {".grok/config.toml": "my_api_key = x\n"}, ["grok"]),
        ("grok key in table", {".grok/config.toml": "[cli]\napi_key = \"x\"\n"}, ["grok"]),
        ("agy token", {".gemini/antigravity-cli/antigravity-oauth-token": "t"}, ["agy"]),
        ("unknown ids skipped", {}, ["nope", "claude", "", "gemini"]),
        ("dir not file", {}, ["claude"]),
    ]
    for label, files, ids in sicases:
        h = newhome()
        build(h, {"files": files, "dirs": [".claude/.credentials.json"] if label == "dir not file" else []})
        R.add(f"u_signed_in {label}", "tinyguy.agents.u_signed_in", args=["<home>", ids],
              setup={"home_files": files, **({"home_dirs": [".claude/.credentials.json"]} if label == "dir not file" else {})},
              call=lambda h=h, ids=ids: ag.u_signed_in(str(h), ids))

    # toml_update_off / toml_update_remove
    M = ag.UPDATE_MARK
    tcases = [
        ("", "", "check_for_update_on_startup"),
        ('model = "o3"\n', "", "check_for_update_on_startup"),
        ('model = "o3"', "", "check_for_update_on_startup"),
        ('model = "o3"\n\n[projects."/x"]\ntrust_level = "trusted"\n', "", "check_for_update_on_startup"),
        ('model = "o3"\n\n# my projects\n[projects."/x"]\ntrust_level = "trusted"\n', "", "check_for_update_on_startup"),
        ('[[profiles]]\nname = "a"\n', "", "check_for_update_on_startup"),
        ("# just a comment\n", "", "check_for_update_on_startup"),
        ("check_for_update_on_startup = true\n", "", "check_for_update_on_startup"),
        ("check_for_update_on_startup = false\n", "", "check_for_update_on_startup"),
        ("not = valid = toml\n", "", "check_for_update_on_startup"),
        ("", "cli", "auto_update"),
        ('api_key = "x"\n', "cli", "auto_update"),
        ('api_key = "x"\n\n[cli]\ntheme = "dark"\n', "cli", "auto_update"),
        ('[cli]\nauto_update = true\n', "cli", "auto_update"),
        ('cli = "string"\n', "cli", "auto_update"),
        ('cli.theme = "dark"\n', "cli", "auto_update"),
        ('cli = { theme = "dark" }\n', "cli", "auto_update"),
        ('[cli]\n[other]\nx = 1\n', "cli", "auto_update"),
        ('[ cli ] # comment\ntheme = 1\n', "cli", "auto_update"),
        ('x = """\n[cli]\n"""\n', "cli", "auto_update"),
        ('x = """\n[cli]\n"""\n', "", "check_for_update_on_startup"),
        ("a = [\n 1,\n 2,\n]\n[t]\nb = 1\n", "", "check_for_update_on_startup"),
        (f"{M}\ncheck_for_update_on_startup = false\n", "", "check_for_update_on_startup"),
        ("a = 1\n\n\n", "cli", "auto_update"),
    ]
    for text, table, key in tcases:
        R.add(f"toml_update_off {table or 'root'} {text!r}", "tinyguy.agents.toml_update_off", args=[text, table, key])
    rcases = [
        (f'model = "o3"\n{M}\ncheck_for_update_on_startup = false\n', "", "check_for_update_on_startup"),
        (f'{M}\ncheck_for_update_on_startup = false\n\n[projects."/x"]\ntrust_level = "trusted"\n', "",
         "check_for_update_on_startup"),
        (f'a = 1\n\n{M}\ncheck_for_update_on_startup = false\n\n[t]\nb = 2\n', "", "check_for_update_on_startup"),
        (f'{M}\ncheck_for_update_on_startup = true\n', "", "check_for_update_on_startup"),
        (f'{M}\ncheck_for_update_on_startup=false\n', "", "check_for_update_on_startup"),
        ('check_for_update_on_startup = false\n', "", "check_for_update_on_startup"),
        (f'api_key = "x"\n\n{M}\n[cli]\n{M}\nauto_update = false\n', "cli", "auto_update"),
        (f'api_key = "x"\n\n{M}\n[cli]\n{M}\nauto_update = false\ntheme = "dark"\n', "cli", "auto_update"),
        (f'[cli]\n{M}\nauto_update = false\ntheme = "dark"\n', "cli", "auto_update"),
        (f'{M}\n[cli]\n{M}\nauto_update = false\n# note\n\n[other]\nx = 1\n', "cli", "auto_update"),
        (f'{M}\n[cli]\n{M}\nauto_update = false\n\n\n\n', "cli", "auto_update"),
        ("", "", "check_for_update_on_startup"),
        (f"{M}\n", "", "check_for_update_on_startup"),
        (f'{M}\n[cli]\nauto_update = false\n', "cli", "auto_update"),
        (f'x = 1\n{M}\ncheck_for_update_on_startup = false\ncheck_for_update_on_startup = true\n', "",
         "check_for_update_on_startup"),
    ]
    for text, table, key in rcases:
        R.add(f"toml_update_remove {table or 'root'} {text!r}", "tinyguy.agents.toml_update_remove", args=[text, table, key])
    # round trips
    for text, table, key in tcases:
        off = ag.toml_update_off(text, table, key)
        if off is not None and off != text:
            R.add(f"toml_update_remove roundtrip {table or 'root'} {text!r}", "tinyguy.agents.toml_update_remove",
                  args=[off, table, key])

    # u_update_settings
    ucases = [
        ("nothing, both on", {}, ["codex", "grok"]),
        ("nothing, none on", {}, []),
        ("codex file, codex on", {".codex/config.toml": 'model = "o3"\n'}, ["codex"]),
        ("their own setting", {".codex/config.toml": "check_for_update_on_startup = true\n"}, ["codex"]),
        ("ours already", {".codex/config.toml": f"{M}\ncheck_for_update_on_startup = false\n"}, ["codex"]),
        ("ours, turned off", {".codex/config.toml": f'model = "o3"\n{M}\ncheck_for_update_on_startup = false\n',
                              ".grok/config.toml": f'{M}\n[cli]\n{M}\nauto_update = false\n'}, []),
        ("invalid toml", {".codex/config.toml": "=\n", ".grok/config.toml": "[cli\n"}, ["codex", "grok"]),
        ("not ours, turned off", {".codex/config.toml": "check_for_update_on_startup = false\n"}, []),
        ("grok with cli table", {".grok/config.toml": '[cli]\ntheme = "dark"\n'}, ["grok"]),
    ]
    for label, files, on in ucases:
        h = newhome()
        build(h, {"files": files})
        R.add(f"u_update_settings {label}", "tinyguy.agents.u_update_settings", args=["<home>", on],
              setup={"home_files": files}, call=lambda h=h, on=on: ag.u_update_settings(str(h), on),
              after=lambda h=h: snapshot(h))
    h = newhome()
    build(h, {"files": {"real.toml": "x = 1\n"}, "links": {".codex/config.toml": "<home>/real.toml"}})
    R.add("u_update_settings codex is a link", "tinyguy.agents.u_update_settings", args=["<home>", ["codex"]],
          setup={"home_files": {"real.toml": "x = 1\n"}, "home_links": {".codex/config.toml": "<home>/real.toml"}},
          call=lambda h=h: ag.u_update_settings(str(h), ["codex"]), after=lambda h=h: snapshot(h))
    h = newhome()
    build(h, {"files": {".grok/config.toml": "x = 1\n"}, "modes": {".grok/config.toml": "0640"}})
    R.add("u_update_settings keeps mode", "tinyguy.agents.u_update_settings", args=["<home>", ["grok"]],
          setup={"home_files": {".grok/config.toml": "x = 1\n"}, "modes": {".grok/config.toml": "0640"}},
          call=lambda h=h: ag.u_update_settings(str(h), ["grok"]), after=lambda h=h: snapshot(h))
    h = newhome()
    build(h, {"dirs": [".codex/config.toml"]})
    R.add("u_update_settings unreadable (a folder)", "tinyguy.agents.u_update_settings", args=["<home>", ["codex"]],
          setup={"home_dirs": [".codex/config.toml"]}, call=lambda h=h: ag.u_update_settings(str(h), ["codex"]))

    # plugin_file_path
    for aid in ag.ORDER:
        for kind in ("skill", "command"):
            R.add(f"plugin_file_path {aid} {kind}", "tinyguy.agents.plugin_file_path", args=[aid, kind, "review"])
    R.add("plugin_file_path unknown agent", "tinyguy.agents.plugin_file_path", args=["nope", "skill", "x"])
    R.add("plugin_file_path unknown kind", "tinyguy.agents.plugin_file_path", args=["claude", "hook", "x"])

    # u_sync_marked
    MK = "<!-- tinyguy:notes -->"
    MK2 = "<!-- tinyguy:other -->"
    smc = [
        ("write new", {}, {".claude/skills/n/SKILL.md": f"{MK}\nhi\n"}, [], [MK], []),
        ("unchanged", {".claude/skills/n/SKILL.md": f"{MK}\nhi\n"}, {".claude/skills/n/SKILL.md": f"{MK}\nhi\n"}, [], [MK], []),
        ("rewrite ours", {".claude/skills/n/SKILL.md": f"{MK}\nold\n"}, {".claude/skills/n/SKILL.md": f"{MK}\nnew\n"}, [], [MK], []),
        ("theirs kept", {".claude/skills/n/SKILL.md": "mine\n"}, {".claude/skills/n/SKILL.md": f"{MK}\nnew\n"}, [], [MK], []),
        ("quote only is theirs", {".claude/skills/n/SKILL.md": f"see {MK} here\n"}, {".claude/skills/n/SKILL.md": f"{MK}\n"}, [], [MK], []),
        ("trailing space marker still ours", {".claude/commands/x.md": f"{MK}   \nold\n"}, {".claude/commands/x.md": f"{MK}\n"}, [], [MK], []),
        ("remove ours with own dir", {".claude/skills/n/SKILL.md": f"{MK}\nhi\n"}, {}, [".claude/skills/n/SKILL.md"], [MK], ["n"]),
        ("remove ours, dir not own", {".claude/skills/n/SKILL.md": f"{MK}\nhi\n"}, {}, [".claude/skills/n/SKILL.md"], [MK], []),
        ("remove ours, dir not empty", {".claude/skills/n/SKILL.md": f"{MK}\nhi\n", ".claude/skills/n/other": "x"}, {},
         [".claude/skills/n/SKILL.md"], [MK], ["n"]),
        ("candidate theirs not removed", {".claude/commands/x.md": "mine\n"}, {}, [".claude/commands/x.md"], [MK], []),
        ("candidate missing", {}, {}, [".claude/commands/x.md"], [MK], []),
        ("candidate wanted not removed", {".claude/commands/x.md": f"{MK}\n"}, {".claude/commands/x.md": f"{MK}\n"},
         [".claude/commands/x.md"], [MK], []),
        ("other marker ours too", {".codex/prompts/x.md": f"{MK2}\n"}, {}, [".codex/prompts/x.md"], [MK, MK2], []),
        ("outside paths ignored", {}, {"../evil.md": f"{MK}\n", "/abs.md": f"{MK}\n", "a/../../b.md": f"{MK}\n"},
         ["../x", "/etc/passwd"], [MK], []),
        ("sorted writes and removes", {"b.md": f"{MK}\n", "a.md": f"{MK}\n"}, {"d.md": f"{MK}\n", "c.md": f"{MK}\n"},
         ["b.md", "a.md"], [MK], []),
        ("no marks", {}, {"a.md": "x"}, [], [], []),
        ("short mark", {}, {"a.md": "x"}, [], ["short"], []),
        ("mark with newline", {}, {"a.md": "x"}, [], ["0123456789\nx"], []),
        ("mark not a string", {}, {"a.md": "x"}, [], [12345678901], []),
    ]
    for label, files, want, cands, marks, own in smc:
        h = newhome()
        build(h, {"files": files})
        R.add(f"u_sync_marked {label}", "tinyguy.agents.u_sync_marked", args=["<home>", want, cands, marks, own],
              setup={"home_files": files},
              call=lambda h=h, want=want, cands=cands, marks=marks, own=own: ag.u_sync_marked(str(h), want, cands, marks, own),
              after=lambda h=h: snapshot(h))
    h = newhome()
    build(h, {"files": {"real.md": f"{MK}\n"}, "links": {"link.md": "<home>/real.md"}})
    R.add("u_sync_marked link kept and not removed", "tinyguy.agents.u_sync_marked",
          args=["<home>", {"link.md": f"{MK}\nnew\n"}, ["link.md"], [MK], []],
          setup={"home_files": {"real.md": f"{MK}\n"}, "home_links": {"link.md": "<home>/real.md"}},
          call=lambda h=h: ag.u_sync_marked(str(h), {"link.md": f"{MK}\nnew\n"}, ["link.md"], [MK], []),
          after=lambda h=h: snapshot(h))
    h = newhome()
    build(h, {"files": {"real.md": f"{MK}\n"}, "links": {"gone.md": "<home>/real.md"}})
    R.add("u_sync_marked link candidate not removed", "tinyguy.agents.u_sync_marked",
          args=["<home>", {}, ["gone.md"], [MK], []],
          setup={"home_files": {"real.md": f"{MK}\n"}, "home_links": {"gone.md": "<home>/real.md"}},
          call=lambda h=h: ag.u_sync_marked(str(h), {}, ["gone.md"], [MK], []), after=lambda h=h: snapshot(h))
    R.add("u_sync_marked marks a tuple", "tinyguy.agents.u_sync_marked", args=["<home>", {}, [], "tuple", []],
          setup={"note": "marks passed as a tuple (not a list): treated as no marks"},
          call=lambda: ag.u_sync_marked("/nonexistent", {}, [], (MK,), []))

    # window_command / signin_shell
    for aid in ag.ORDER:
        R.add(f"window_command {aid}", "tinyguy.agents.window_command", args=[aid], call=lambda aid=aid: ag.window_command(A(aid)))
        R.add(f"signin_shell {aid}", "tinyguy.agents.signin_shell", args=[aid], call=lambda aid=aid: ag.signin_shell(A(aid)))

    # main
    mains = [(["check", "claude"], {}), (["check", "codex"], {}), (["check", "codex"], {"codex": True}),
             (["check", "nope"], {}), (["check"], {}), (["command", "agy"], {"agy": True}),
             (["command", "claude"], {"claude": False}), (["env", "agy"], {"agy": True}), (["env", "claude"], {}),
             (["signin", "grok"], {"grok": True}), (["signin", "codex"], {}), (["machine"], {}),
             (["machine", "--check"], {"codex": True}), (["bogus"], {}), ([], {})]
    for argv, agents in mains:
        pre = Path(tempfile.mkdtemp(dir=hermetic.TMP))
        out, err = io.StringIO(), io.StringIO()

        def go(argv=argv, agents=agents, pre=pre, out=out, err=err):
            with mock.patch.object(cfg, "load", lambda *a, **k: mkconfig(agents)), \
                    mock.patch.object(ag, "NPM_PREFIX", pre), mock.patch("os.geteuid", return_value=1000), \
                    contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                return ag.main(argv)
        R.add(f"main {' '.join(argv) or '(none)'} {agents}", "tinyguy.agents.main", args=[argv],
              setup={"config": {"agents": agents}, "euid": 1000, "NPM_PREFIX": "empty folder"},
              call=go, stdout=lambda out=out: out.getvalue(), stderr=lambda err=err: err.getvalue())

    # signin_links
    url = "https://accounts.google.com/o/oauth2/auth?client_id=abc&redirect_uri=https%3A%2F%2Fexample.com&scope=x"
    screens = [
        ("none", "no links here\n"),
        ("one", f"Open {url} to sign in\n"),
        ("two lines two links", "https://example.com/a\nthen https://example.com/b\n"),
        ("two on one line takes first", "https://example.com/a https://example.com/b\n"),
        ("wrapped", "Go to https://example.com/device?code=ABCD\n-EFGH&x=1\nmore text\n"),
        ("wrapped indented", "  https://example.com/aaaa\n    bbbb\n    cccc\ndone\n"),
        ("wrapped indent too deep", "https://example.com/aaaa\n     bbbb\n"),
        ("not at end of line", "https://example.com/a .\nbbbb\n"),
        ("next line has a space", "https://example.com/a\nbb bb\n"),
        ("trailing spaces stripped", "https://example.com/a   \nbbb\n"),
        ("http not https", "http://example.com/a\n"),
        ("empty", ""),
        ("url at last line", "x\nhttps://example.com/z"),
        ("wrap then another link", "https://example.com/aa\nbb\nhttps://example.com/cc\n"),
        ("wrap continues over blank?", "https://example.com/aa\n\nbb\n"),
        ("unicode stops", "https://example.com/é\n"),
        ("quotes and brackets", "see (https://example.com/a?b=[1]&c='2') ok\n"),
        ("crlf", "https://example.com/aa\r\nbb\r\n"),
    ]
    for label, s in screens:
        R.add(f"signin_links {label}", "tinyguy.agents.signin_links", args=[s])
    R.add("signin_links width ignored", "tinyguy.agents.signin_links", args=["https://example.com/a\nb\n"], kwargs={"width": 22})
    return R


# ================================================================== agentjob.py
def record_agentjob() -> Recorder:
    R = Recorder("tinyguy.agentjob", "lib/tinyguy/agentjob.py. unit_active (systemctl) is not run; running() takes a fake active.")
    for name in ("UNIT", "OUTPUT_TAIL"):
        R.cases.append({"name": f"const {name}", "fn": f"const:{name}", "args": [], "kwargs": {}, "result": getattr(agentjob, name)})

    def tmpd():
        d = Path(tempfile.mkdtemp(dir=hermetic.TMP))
        sub_path(str(d), "<tmp>")
        return d

    for label, text in [("missing", None), ("object", '{"running": true, "kind": "apply"}'), ("bad", "nope"),
                        ("list", "[1, 2]"), ("empty", "")]:
        d = tmpd()
        if text is not None:
            (d / "s.json").write_text(text)
        R.add(f"read_state {label}", "tinyguy.agentjob.read_state", args=["<tmp>/s.json"],
              setup={"files": {} if text is None else {"s.json": text}}, call=lambda d=d: agentjob.read_state(d / "s.json"))
    d = tmpd()
    R.add("write_state", "tinyguy.agentjob.write_state", args=[{"running": True, "output": "é"}, "<tmp>/a/s.json"],
          call=lambda d=d: agentjob.write_state({"running": True, "output": "é"}, d / "a" / "s.json"),
          after=lambda d=d: snapshot(d))

    for label, st, active in [("running and active", {"running": True}, True), ("running not active", {"running": True}, False),
                              ("not running, active", {"running": False}, True), ("no state", None, True),
                              ("running truthy", {"running": 1}, True)]:
        d = tmpd()
        if st is not None:
            (d / "s.json").write_text(json.dumps(st))
        R.add(f"running {label}", "tinyguy.agentjob.running", args=["<tmp>/s.json"],
              setup={"state": st, "unit_active": active},
              call=lambda d=d, active=active: agentjob.running(d / "s.json", active=lambda: active))

    for reason in ["migration 0002: gemini on", "  padded  \n", "x" * 300, ""]:
        d = tmpd()
        R.add(f"request {reason[:30]!r}", "tinyguy.agentjob.request", args=[reason, "<tmp>/p/pending"],
              call=lambda d=d, reason=reason: agentjob.request(reason, d / "p" / "pending"), after=lambda d=d: snapshot(d))

    # start_unit
    for label, proc in [("starts", (0, "", "")), ("fails", (1, "", "Failed to start\nUnit tinyguy-agents-apply.service already exists.\n")),
                        ("fails no stderr", (1, "", "")), ("fails long", (5, "", "e" * 300 + "\n"))]:
        d = tmpd()
        calls = []

        def runner(cmd, proc=proc, calls=calls, **kw):
            calls.append({"cmd": cmd, "kwargs": {k: v for k, v in sorted(kw.items())}})
            return Proc(*proc)

        def go(d=d, runner=runner):
            with fixed_time():
                return agentjob.start_unit("update", d / "s.json", runner)
        R.add(f"start_unit {label}", "tinyguy.agentjob.start_unit", args=["update", "<tmp>/s.json"],
              setup={"runner_result": list(proc), "time": NOW}, call=go, calls=calls,
              state=lambda d=d: json.loads((d / "s.json").read_text()))

    # start_pending
    spc = [("no pending", None, False, False, (0, "", "")),
           ("check", "migration 0002", True, False, (0, "", "")),
           ("running already", "migration 0002", False, True, (0, "", "")),
           ("starts", "migration 0002", False, False, (0, "", "")),
           ("fails", "migration 0002", False, False, (1, "", "boom\n"))]
    for label, pending, check, active, proc in spc:
        d = tmpd()
        if pending is not None:
            (d / "pending").write_text(pending + "\n")
        if active:
            (d / "s.json").write_text('{"running": true}')
        said, calls = [], []

        def runner(cmd, proc=proc, calls=calls, **kw):
            calls.append(cmd)
            return Proc(*proc)

        def go(d=d, check=check, active=active, runner=runner, said=said):
            with fixed_time():
                return agentjob.start_pending(check, d / "pending", d / "s.json", active=lambda: active,
                                              runner=runner, say=said.append)
        R.add(f"start_pending {label}", "tinyguy.agentjob.start_pending", args=[check, "<tmp>/pending", "<tmp>/s.json"],
              setup={"pending": pending, "state_running": active, "unit_active": active, "runner_result": list(proc)},
              call=go, said=said, calls=calls, after=lambda d=d: snapshot(d))

    # run (fake helper; ag.machine real with npm faked; account_exists true)
    class U:
        def __init__(self, login, status="active", unix=None):
            self.login, self.status, self.unix = login, status, unix or login.split("@")[0]

    class Reg:
        def __init__(self, users):
            self.users = users

    class FakeHelper:
        def __init__(self, users, lines, dry_run=False, fails=None, vpath=None):
            self._users, self._lines, self.dry_run, self._fails = users, lines, dry_run, fails or {}
            self.agents_versions = vpath

        def registry(self):
            return Reg(self._users)

        def ensure_person_agents(self, u, c):
            if u.login in self._fails:
                raise RuntimeError(self._fails[u.login])
            return list(self._lines)

        def agents_people_versions(self, c):
            return {u.login: {"grok": "1.0.104"} for u in self._users}

        def fetch_latest(self, a):
            return {"claude": "2.1.0", "codex": "0.174.0", "grok": "1.0.104", "agy": "1.5.25"}[a.id]

    users = [U("pat@example.com"), U("al@example.com"), U("old@example.com", status="removed")]
    runc = [("defaults", {}, users, ["Grok Build removed", "plugin files: 0 plugin(s)"], {}, False, (0, "", ""), {}, "apply", True),
            ("a person fails with color", {}, users, ["ok"], {"al@example.com": "\x1b[31mboom\x1b[0m " + "z" * 400}, False,
             (0, "", ""), {}, "apply", True),
            ("codex on, npm installs", {"codex": True, "grok": True, "grok_version": "99.2.0", "agy": True}, users[:1],
             ["Grok Build 99.2.0 ready"], {}, False, (0, "", ""),
             {"lib/node_modules/@openai/codex/package.json": '{"version": "0.174.0"}'}, "update", True),
            ("codex on, npm fails", {"codex": True}, users[:1], [], {}, False, (1, "", "npm ERR! x\n"), {}, "apply", False),
            ("dry run", {"codex": True, "agy": True}, users[:1], ["would install"], {}, True, (0, "", ""), {}, "auto", True),
            ("nobody", {}, [], [], {}, False, (0, "", ""), {}, "apply", False)]
    for label, agents, us, lines, fails, dry, proc, files, kind, recheck in runc:
        d = tmpd()
        pre = d / "npm"
        build(pre, {"files": files})
        vpath = d / "versions.json"
        h = FakeHelper(us, lines, dry, fails, vpath)

        def fake_run(cmd, proc=proc, **kw):
            return Proc(*proc)

        def go(h=h, agents=agents, d=d, kind=kind, recheck=recheck, pre=pre, fake_run=fake_run):
            with fixed_time(), mock.patch.object(ag, "NPM_PREFIX", pre), mock.patch.object(ag.subprocess, "run", fake_run), \
                    mock.patch.object(provision, "account_exists", return_value=True):
                return agentjob.run(h, mkconfig(agents), d / "s.json", kind=kind, recheck=recheck)
        R.add(f"run {label}", "tinyguy.agentjob.run", args=[], kwargs={"kind": kind, "recheck": recheck},
              setup={"config": {"agents": agents}, "users": [vars(u) for u in us], "account_exists": True,
                     "ensure_person_agents_lines": lines, "ensure_person_agents_raises": fails, "dry_run": dry,
                     "npm_result": list(proc), "npm_prefix_files": files, "time": NOW,
                     "people_versions": "every user: {grok: 1.0.104}",
                     "fetch_latest": {"claude": "2.1.0", "codex": "0.174.0", "grok": "1.0.104", "agy": "1.5.25"}},
              call=go, state=lambda d=d: json.loads((d / "s.json").read_text()),
              versions=lambda vpath=vpath: json.loads(vpath.read_text()) if vpath.exists() else None)

    # daily
    class DH:
        def __init__(self, job):
            self.job, self.calls = job, []

        def auto_update_agents(self, st, say):
            self.calls.append(sorted(st["agents"]))
            return self.job
    dc = [("up to date", {}, {"agents": {"agy": {"latest": "1.5.25", "update": False}}}, None),
          ("newer, auto off", {"agy": True}, {"agents": {"agy": {"latest": "99.0.0", "update": True}}}, None),
          ("newer, auto on, job ok", {"agy": True, "grok": True, "auto_update": True},
           {"agents": {"agy": {"latest": "99.0.0", "update": True}, "grok": {"latest": "99.2.0", "update": True}}},
           {"error": "", "installed": {"agy": "99.0.0", "grok": "99.2.0"}}),
          ("newer, auto on, job fails", {"agy": True, "auto_update": True},
           {"agents": {"agy": {"latest": "99.0.0", "update": True}}}, {"error": "1 step(s) didn't work", "installed": {}}),
          ("newer, auto on, no job", {"agy": True, "auto_update": True},
           {"agents": {"agy": {"latest": "99.0.0", "update": True}}}, None)]
    for label, agents, st, job in dc:
        h = DH(job)
        said = []

        def go(h=h, agents=agents, st=st, said=said):
            with mock.patch.object(ag, "check_versions", return_value=st):
                return agentjob.daily(h, mkconfig(agents), say=said.append)
        R.add(f"daily {label}", "tinyguy.agentjob.daily", args=[],
              setup={"config": {"agents": agents}, "check_versions_returns": st, "auto_update_agents_returns": job},
              call=go, said=said, auto_update_called=lambda h=h: len(h.calls))

    # main
    for argv, euid in [(["status"], 1000), (["run"], 1000), (["daily"], 1000), (["start-pending"], 1000),
                       (["start-pending", "--check"], 1000), (["nope"], 1000), (["run", "--kind", "auto"], 0)]:
        d = tmpd()
        (d / "s.json").write_text('{"running": false, "kind": "apply"}')
        (d / "pending").write_text("upgrade\n")
        out, err = io.StringIO(), io.StringIO()

        def go(argv=argv, euid=euid, d=d, out=out, err=err):
            with mock.patch.object(agentjob, "STATE", d / "s.json"), mock.patch.object(agentjob, "PENDING", d / "pending"), \
                    mock.patch("os.geteuid", return_value=euid), contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                return agentjob.main(argv)
        R.add(f"main {' '.join(argv)} euid={euid}", "tinyguy.agentjob.main", args=[argv],
              setup={"STATE": '{"running": false, "kind": "apply"}', "PENDING": "upgrade\n", "euid": euid},
              call=go, stdout=lambda out=out: out.getvalue(), stderr=lambda err=err: err.getvalue())
    return R


# ================================================================== foldertrust.py
def record_foldertrust() -> Recorder:
    R = Recorder("tinyguy.foldertrust", "lib/tinyguy/foldertrust.py. Grok's decided_at is time.time() = 1700000000.")
    for name in ("AGENTS", "LABELS", "CLAUDE_FILE", "CODEX_FILE", "GROK_FILE", "CLAUDE_LOCK_STALE", "LOCK_WAIT"):
        R.cases.append({"name": f"const {name}", "fn": f"const:{name}", "args": [], "kwargs": {}, "result": norm(getattr(ft, name))})
    CATALOG = [{"repo": "Org/web", "label": "Web"}, {"repo": "Org/api", "label": "API"},
               {"repo": "Org/gone", "label": "Gone", "removed_at": 9, "removed_by": "admin@example.com"}]

    def proj(name, repo, origin):
        return cfg.Project(name, repo, name, origin=origin, added=1)

    for origin, repo in [("catalog", "Org/web"), ("catalog", "Org/gone"), ("given:admin@example.com", "Someone/else"),
                         ("given:", "X/y"), ("migrated", "Someone/else"), ("github", "Org/web"), ("github", "Me/mine"),
                         ("list", "org/WEB"), ("list", "Org/gone"), ("list", "Me/mine"), ("", "Org/web"),
                         ("Catalog", "Org/web"), ("given", "Org/web"), (None, "Org/web")]:
        R.add(f"qualifies {origin!r} {repo}", "tinyguy.foldertrust.qualifies", args=[{"name": "x", "repo": repo, "origin": origin}],
              setup={"config": {"catalog": CATALOG}},
              call=lambda origin=origin, repo=repo: ft.qualifies(cfg.Project("x", repo, "x", origin=origin), mkconfig(None, CATALOG)))
    for agents in [{}, {"claude": False}, {"claude": False, "codex": True, "grok": True, "agy": True},
                   {"codex": True}, {"agy": True}]:
        R.add(f"agents_on {agents}", "tinyguy.foldertrust.agents_on", args=[], setup={"config": {"agents": agents}},
              call=lambda agents=agents: ft.agents_on(mkconfig(agents)))

    # folders
    copies = [("web", "Org/web", "catalog"), ("api", "Org/api", "list"), ("mine", "Me/mine", "github"),
              ("tool", "X/tool", "given:a@example.com"), ("solo", "Org/web", "migrated")]
    groups = [("shop", ["web", "api"]), ("mixed", ["mine", "tool"])]

    def mklist(copies, groups):
        ps = {n: proj(n, r, o) for n, r, o in copies}
        lst = lists.PersonalList("pat", tuple(ps.values()))
        for g, ms in groups:
            lst = lst.with_group(cfg.Workspace(g, g.title(), [ps[m] for m in ms]))
        return lst
    lsetup = {"copies": [{"name": n, "repo": r, "origin": o} for n, r, o in copies],
              "groups": [{"name": g, "members": ms} for g, ms in groups]}
    for names in [None, ["web"], ["shop"], ["mixed"], ["mine"], ["tool"], ["nope"], [], ["solo", "api"]]:
        R.add(f"folders names={names}", "tinyguy.foldertrust.folders", args=[], kwargs={"names": names},
              setup={"config": {"catalog": CATALOG}, "list": lsetup},
              call=lambda names=names: ft.folders(mkconfig(None, CATALOG), mklist(copies, groups), names))
    # a group member that the list's copies don't have (falls back to the member itself)
    lst2 = lists.PersonalList("pat", (proj("web", "Org/web", "catalog"),),
                              (cfg.Workspace("g", "G", [proj("web", "Org/web", "catalog"), proj("ghost", "Org/api", "catalog")]),))
    R.add("folders member missing from copies", "tinyguy.foldertrust.folders", args=[],
          setup={"config": {"catalog": CATALOG}, "list": {"copies": [{"name": "web", "repo": "Org/web", "origin": "catalog"}],
                 "groups": [{"name": "g", "members": [{"name": "web", "repo": "Org/web", "origin": "catalog"},
                                                      {"name": "ghost", "repo": "Org/api", "origin": "catalog"}]}]},
                 "note": "groups built directly (lists.check not run)"},
          call=lambda: ft.folders(mkconfig(None, CATALOG), lst2))
    lst3 = lists.PersonalList("pat", (), (cfg.Workspace("empty", "E", []),))
    R.add("folders empty group", "tinyguy.foldertrust.folders", args=[],
          setup={"list": {"copies": [], "groups": [{"name": "empty", "members": []}]}},
          call=lambda: ft.folders(mkconfig(), lst3))

    # claude_trust
    P1, P2 = "/home/pat/projects/web", "/home/pat/projects/shop"
    ctc = [(None, [P1]), (None, [P1, P2]), (None, []), ("{}", [P1]), ('{"numStartups": 3}', [P1]),
           ('{"projects": {"/home/pat/projects/web": {"hasTrustDialogAccepted": true}}}', [P1]),
           ('{"projects": {"/home/pat/projects/web": {"hasTrustDialogAccepted": false, "x": 1}}}', [P1]),
           ('{"projects": {"/home/pat/projects/web": {"allowedTools": []}}}', [P1, P2]),
           ('{"projects": {"/home/pat/projects/web": "odd"}}', [P1, P2]),
           ('{"projects": {"/home/pat/projects/web": null}}', [P1]),
           ('{"projects": {"/home/pat/projects/web": {"hasTrustDialogAccepted": 1}}}', [P1]),
           ('{"projects": []}', [P1]), ('{"projects": null}', [P1]), ("[]", [P1]), ("not json", [P1]), ("", [P1]),
           ('{"a": "é", "projects": {}}', ["/home/pat/projects/ünï"]),
           ('{\n  "projects": {"/home/pat/projects/web": {"hasTrustDialogAccepted": true}}\n}', [P1]),
           ("{}", [P1, P1])]
    for text, paths in ctc:
        R.add(f"claude_trust {text!r} {paths}", "tinyguy.foldertrust.claude_trust", args=[text, paths])

    for v in [True, False, 0, 17, "x", 'a"b', "é", 1.5, None]:
        R.add(f"_toml_value {v!r}", "tinyguy.foldertrust._toml_value", args=[v])

    tt = [("", "projects", P1, [("trust_level", "trusted")]),
          ('model = "o3"', "projects", P1, [("trust_level", "trusted")]),
          ('model = "o3"\n', "projects", P1, [("trust_level", "trusted")]),
          (f'[projects."{P1}"]\ntrust_level = "untrusted"\n', "projects", P1, [("trust_level", "trusted")]),
          (f'[projects."{P1}"]\nother = 1\n', "projects", P1, [("trust_level", "trusted")]),
          (f'[projects]\n"{P1}" = 3\n', "projects", P1, [("trust_level", "trusted")]),
          ('projects = 3\n', "projects", P1, [("trust_level", "trusted")]),
          ("bad = \n", "projects", P1, [("trust_level", "trusted")]),
          (f'[projects."{P2}"]\ntrust_level = "trusted"\n', "projects", P1, [("trust_level", "trusted")]),
          ("", "folders", P1, [("trusted", True), ("decided_at", NOW)]),
          (f'[folders."{P1}"]\ntrusted = false\n', "folders", P1, [("trusted", True), ("decided_at", NOW)]),
          ("", "projects", '/home/pat/projects/we"ird', [("trust_level", "trusted")]),
          ("", "projects", "/home/pat/projects/ünï", [("trust_level", "trusted")]),
          ("x = 1\n\n\n", "projects", P1, [("trust_level", "trusted")]),
          ("[projects]\n", "projects", P1, [("trust_level", "trusted")]),
          ("a = [\n1,\n", "projects", P1, [("trust_level", "trusted")])]
    for text, table, key, items in tt:
        R.add(f"toml_trust {table} {text!r} {key}", "tinyguy.foldertrust.toml_trust", args=[text, table, key, [list(i) for i in items]],
              call=lambda text=text, table=table, key=key, items=items: ft.toml_trust(text, table, key, items))

    # u_trust (a temporary home)
    def home_with(files=None, dirs=None, links=None):
        h = newhome()
        build(h, {"files": files or {}, "dirs": dirs or [], "links": links or {}})
        return h
    base_dirs = ["projects/web", "projects/shop/api", "projects/other"]
    utc = [
        ("claude new file", {}, base_dirs, {}, ["projects/web", "projects/shop"], ["claude"]),
        ("all three", {}, base_dirs, {}, ["projects/web", "projects/shop"], ["claude", "codex", "grok"]),
        ("agy and unknown ignored", {}, base_dirs, {}, ["projects/web"], ["agy", "nope", "codex"]),
        ("missing and outside skipped", {}, base_dirs, {"projects/out": "<home>/elsewhere"},
         ["projects/missing", "projects", "projects/../projects/web", "projects/out", ".", "/etc", "projects/web", "projects/web"],
         ["claude"]),
        ("link inside projects resolves", {}, base_dirs, {"projects/api": "<home>/projects/shop/api"},
         ["projects/api"], ["claude"]),
        ("nothing wanted", {}, base_dirs, {}, [], ["claude", "codex"]),
        ("claude existing kept keys", {".claude.json": '{"numStartups": 2, "projects": {"P": {"x": 1}}}'}, base_dirs, {},
         ["projects/web"], ["claude"]),
        ("claude already trusted", {".claude.json": "WEBTRUSTED"}, base_dirs, {}, ["projects/web"], ["claude"]),
        ("claude not an object", {".claude.json": "[1]"}, base_dirs, {}, ["projects/web"], ["claude"]),
        ("codex keeps an answer", {".codex/config.toml": 'model = "o3"\n\n[projects."WEB"]\ntrust_level = "untrusted"\n'},
         base_dirs, {}, ["projects/web", "projects/other"], ["codex"]),
        ("codex invalid", {".codex/config.toml": "x = \n"}, base_dirs, {}, ["projects/web"], ["codex"]),
        ("grok existing", {".grok/trusted_folders.toml": '[folders."/x"]\ntrusted = true\ndecided_at = 5\n'}, base_dirs, {},
         ["projects/web"], ["grok"]),
    ]
    for label, files, dirs, links, wanted, agents in utc:
        h = home_with(dirs=dirs, links=links)
        rp = os.path.realpath(h)
        real_files = {k: v.replace("WEBTRUSTED", json.dumps({"projects": {f"{rp}/projects/web": {"hasTrustDialogAccepted": True}}}))
                      .replace("WEB", f"{rp}/projects/web") for k, v in files.items()}
        build(h, {"files": real_files})

        def go(h=h, wanted=wanted, agents=agents):
            with fixed_time():
                return ft.u_trust(str(h), wanted, agents)
        R.add(f"u_trust {label}", "tinyguy.foldertrust.u_trust", args=["<home>", wanted, agents],
              setup={"home_dirs": dirs, "home_links": links, "home_files": norm(real_files), "time": NOW},
              call=go, after=lambda h=h: snapshot(h))
    # links on the agent files
    h = home_with(dirs=["projects/web"], files={"real.json": "{}", "real.toml": ""},
                  links={".claude.json": "<home>/real.json", ".codex/config.toml": "<home>/real.toml",
                         ".grok/trusted_folders.toml": "<home>/real.toml"})
    R.add("u_trust agent files are links", "tinyguy.foldertrust.u_trust", args=["<home>", ["projects/web"], ["claude", "codex", "grok"]],
          setup={"home_dirs": ["projects/web"], "home_files": {"real.json": "{}", "real.toml": ""},
                 "home_links": {".claude.json": "<home>/real.json", ".codex/config.toml": "<home>/real.toml",
                                ".grok/trusted_folders.toml": "<home>/real.toml"}},
          call=lambda h=h: ft.u_trust(str(h), ["projects/web"], ["claude", "codex", "grok"]), after=lambda h=h: snapshot(h))
    # claude lock held (fresh): TimeoutError reported as kept
    h = home_with(dirs=["projects/web", ".claude.json.lock"])

    def held(h=h):
        with mock.patch.object(ft, "LOCK_WAIT", 0.0):
            return ft.u_trust(str(h), ["projects/web"], ["claude"])
    R.add("u_trust claude lock held", "tinyguy.foldertrust.u_trust", args=["<home>", ["projects/web"], ["claude"]],
          setup={"home_dirs": ["projects/web", ".claude.json.lock"], "note": "lock folder fresh; LOCK_WAIT 0"},
          call=held, after=lambda h=h: snapshot(h))
    # stale claude lock: taken over
    h = home_with(dirs=["projects/web", ".claude.json.lock"])
    os.utime(h / ".claude.json.lock", (NOW - 100, NOW - 100))
    R.add("u_trust claude lock stale", "tinyguy.foldertrust.u_trust", args=["<home>", ["projects/web"], ["claude"]],
          setup={"home_dirs": ["projects/web", ".claude.json.lock"], "note": "lock folder's mtime 100s+ old"},
          call=lambda h=h: ft.u_trust(str(h), ["projects/web"], ["claude"]), after=lambda h=h: snapshot(h))
    # grok lock held by another open file
    h = home_with(dirs=["projects/web", ".grok"])
    lf = h / ".grok/trusted_folders.toml.lock"

    def grok_held(h=h, lf=lf):
        import fcntl
        fd = os.open(lf, os.O_RDWR | os.O_CREAT, 0o600)
        fcntl.flock(fd, fcntl.LOCK_EX)
        try:
            with mock.patch.object(ft, "LOCK_WAIT", 0.0):
                return ft.u_trust(str(h), ["projects/web"], ["grok"])
        finally:
            os.close(fd)
    R.add("u_trust grok lock held", "tinyguy.foldertrust.u_trust", args=["<home>", ["projects/web"], ["grok"]],
          setup={"home_dirs": ["projects/web", ".grok"], "note": "trusted_folders.toml.lock flocked by another holder; LOCK_WAIT 0"},
          call=grok_held, after=lambda h=h: snapshot(h))

    # lock_dir / lock_file directly
    d = Path(tempfile.mkdtemp(dir=hermetic.TMP))
    sub_path(str(d), "<tmp>")

    def ld_free(d=d):
        with ft.lock_dir(str(d / "a.lock"), wait=0):
            inside = (d / "a.lock").is_dir()
        return {"held_inside": inside, "removed_after": not (d / "a.lock").exists()}
    R.add("lock_dir free", "tinyguy.foldertrust.lock_dir", args=["<tmp>/a.lock"], kwargs={"wait": 0}, call=ld_free)
    (d / "b.lock").mkdir()

    def ld_held(d=d):
        with ft.lock_dir(str(d / "b.lock"), wait=0):
            return "entered"
    R.add("lock_dir held", "tinyguy.foldertrust.lock_dir", args=["<tmp>/b.lock"], kwargs={"wait": 0},
          setup={"dirs": ["b.lock"]}, call=ld_held)
    (d / "c.lock").mkdir()
    os.utime(d / "c.lock", (time.time() - 60, time.time() - 60))

    def ld_stale(d=d):
        with ft.lock_dir(str(d / "c.lock"), wait=0):
            pass
        return {"removed_after": not (d / "c.lock").exists()}
    R.add("lock_dir stale taken over", "tinyguy.foldertrust.lock_dir", args=["<tmp>/c.lock"], kwargs={"wait": 0},
          setup={"dirs": ["c.lock"], "mtime_age": 60}, call=ld_stale)

    def lf_free(d=d):
        with ft.lock_file(d / "x" / "f.lock", wait=0):
            pass
        return {"exists_after": (d / "x" / "f.lock").is_file()}
    R.add("lock_file free (made)", "tinyguy.foldertrust.lock_file", args=["<tmp>/x/f.lock"], kwargs={"wait": 0}, call=lf_free)

    def lf_dir(d=d):
        (d / "dirlock").mkdir()
        with ft.lock_file(d / "dirlock", wait=0):
            return "entered"
    R.add("lock_file on a folder", "tinyguy.foldertrust.lock_file", args=["<tmp>/dirlock"], kwargs={"wait": 0}, call=lf_dir)

    def lf_held(d=d):
        import fcntl
        fd = os.open(d / "h.lock", os.O_RDWR | os.O_CREAT, 0o600)
        fcntl.flock(fd, fcntl.LOCK_EX)
        try:
            with ft.lock_file(d / "h.lock", wait=0):
                return "entered"
        finally:
            os.close(fd)
    R.add("lock_file held", "tinyguy.foldertrust.lock_file", args=["<tmp>/h.lock"], kwargs={"wait": 0},
          setup={"note": "flocked by another holder"}, call=lf_held)

    # summary
    for res in [{"folders": [], "written": {}, "kept": []}, {"folders": ["a", "b"], "written": {"claude": 0}, "kept": []},
                {"folders": ["a"], "written": {"claude": 2, "codex": 0, "grok": 1}, "kept": []},
                {"folders": ["a"], "written": {"codex": 1}, "kept": ["~/.claude.json is a link: left as it is", "x"]},
                {"folders": ["a"], "written": {"claude": 0}, "kept": ["why"]}, {}]:
        R.add(f"summary {res}", "tinyguy.foldertrust.summary", args=[res])

    # mine (Path.home patched)
    for label, agents in [("claude on", {}), ("all off", {"claude": False}), ("codex and grok", {"claude": False, "codex": True, "grok": True})]:
        for names in (None, ["web"]):
            h = home_with(dirs=["projects/web", "projects/api", "projects/mine", "projects/tool", "projects/solo", "projects/shop", "projects/mixed"])

            def go(h=h, agents=agents, names=names):
                with fixed_time(), mock.patch.object(Path, "home", classmethod(lambda cls: h)):
                    return ft.mine(mkconfig(agents, CATALOG), mklist(copies, groups), names)
            R.add(f"mine {label} names={names}", "tinyguy.foldertrust.mine", args=[], kwargs={"names": names},
                  setup={"config": {"agents": agents, "catalog": CATALOG}, "list": lsetup,
                         "home_dirs": ["projects/" + n for n in ("web", "api", "mine", "tool", "solo", "shop", "mixed")],
                         "time": NOW},
                  call=go, after=lambda h=h: snapshot(h))

    # main
    for label, argv, fail in [("ok", ["mine"], None), ("names", ["mine", "web"], None), ("config error", ["mine"], "config"),
                              ("list error", ["mine"], "list"), ("kept exits 1", ["mine"], "kept"), ("bad what", ["nope"], None)]:
        h = home_with(dirs=["projects/web"], files={".claude.json": "[1]"} if fail == "kept" else {})
        out, err = io.StringIO(), io.StringIO()

        def load(*a, fail=fail, **k):
            if fail == "config":
                raise cfg.ConfigError("config.toml: domain is missing")
            return mkconfig({}, CATALOG)

        def load_mine(fail=fail):
            if fail == "list":
                raise lists.ListError("~/.tinyguy/list.json isn't JSON")
            return lists.PersonalList("pat", (proj("web", "Org/web", "catalog"),))

        def go(h=h, argv=argv, load=load, load_mine=load_mine, out=out, err=err):
            with fixed_time(), mock.patch.object(Path, "home", classmethod(lambda cls: h)), \
                    mock.patch.object(cfg, "load", load), mock.patch.object(lists, "load_mine", load_mine), \
                    contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                return ft.main(argv)
        R.add(f"main {label}", "tinyguy.foldertrust.main", args=[argv],
              setup={"config": {"catalog": CATALOG}, "list": {"copies": [{"name": "web", "repo": "Org/web", "origin": "catalog"}]},
                     "home_dirs": ["projects/web"], "home_files": {".claude.json": "[1]"} if fail == "kept" else {},
                     "fail": fail},
              call=go, stdout=lambda out=out: out.getvalue(), stderr=lambda err=err: err.getvalue())
    return R


# ================================================================== copygit.py
GIT_ENV = {"GIT_AUTHOR_NAME": "Pat", "GIT_AUTHOR_EMAIL": "pat@example.com", "GIT_COMMITTER_NAME": "Pat",
           "GIT_COMMITTER_EMAIL": "pat@example.com", "GIT_AUTHOR_DATE": "2026-01-01T00:00:00Z",
           "GIT_COMMITTER_DATE": "2026-01-01T00:00:00Z", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"}


def record_copygit() -> Recorder:
    R = Recorder("tinyguy.copygit", "lib/tinyguy/copygit.py on real local repositories (git, no network: origin is a "
                 "bare repository in the temporary home). Commits use fixed names and dates, so hashes are stable. "
                 "Messages that quote git's own stderr depend on git's version (recorded with "
                 + subprocess.run(["git", "--version"], capture_output=True, text=True).stdout.strip() + ").")
    os.environ.update(GIT_ENV)
    R.cases.append({"name": "const FILES_LIMIT", "fn": "const:FILES_LIMIT", "args": [], "kwargs": {}, "result": copygit.FILES_LIMIT})
    R.cases.append({"name": "const BRANCH_RE", "fn": "const:BRANCH_RE", "args": [], "kwargs": {}, "result": copygit.BRANCH_RE.pattern})

    def g(cwd, *a):
        subprocess.run(["git", *a], cwd=cwd, check=True, capture_output=True)

    def fresh(steps=()):
        """A home with ~/projects/app cloned from <home>/o.git (main, one commit "first",
        pushed), then <steps> applied (recorded in setup)."""
        home = newhome()
        origin = home / "o.git"
        g(home, "init", "-q", "--bare", "-b", "main", str(origin))
        (home / "projects").mkdir()
        app = home / "projects" / "app"
        g(home, "clone", "-q", str(origin), str(app))
        g(app, "checkout", "-q", "-B", "main")
        (app / "a").write_text("1\n")
        g(app, "add", "-A")
        g(app, "commit", "-qm", "first")
        g(app, "push", "-q", "-u", "origin", "main")
        for s in steps:
            kind = s[0]
            if kind == "write":
                (app / s[1]).parent.mkdir(parents=True, exist_ok=True)
                (app / s[1]).write_text(s[2])
            elif kind == "rm":
                (app / s[1]).unlink()
            elif kind == "git":
                g(app, *s[1:])
            elif kind == "git-home":
                g(home, *s[1:])
            elif kind == "mkdir":
                (home / s[1]).mkdir(parents=True)
        return home
    BASE = ("home with ~/projects/app cloned from <home>/o.git (bare, branch main); a = '1\\n' committed as 'first' "
            "and pushed (-u origin main); author/committer Pat <pat@example.com>, dates 2026-01-01T00:00:00Z; then steps")

    def setup(steps):
        return {"base": BASE, "steps": [list(s) for s in steps]}

    # _branch_name
    h = fresh()
    for name in ["feat", "feat/x", "a.b", "v1+2@x", "-x", "a b", "--detach", "a..b", "x.lock", "", "a/", "a//b", "@",
                 "a@{1}", "x" * 200, "x" * 201, "é", "HEAD", "a~1", "a^", "a:b", "a\\b", ".a", "a.", 5, None]:
        R.add(f"_branch_name {name!r}", "tinyguy.copygit._branch_name", args=["<home>/projects/app", name],
              setup=setup([]), call=lambda name=name, h=h: copygit._branch_name(h / "projects/app", name))

    # status / last_commit / u_status
    scases = [
        ("clean", []),
        ("changes", [("write", "a", "2\n"), ("write", "b", "x\n"), ("write", "d/e f", "y\n")]),
        ("staged add and delete", [("write", "n", "1\n"), ("git", "add", "n"), ("git", "rm", "-q", "a")]),
        ("ahead one", [("write", "a", "3\n"), ("git", "commit", "-qam", "second")]),
        ("behind one", [("git-home", "clone", "-q", "o.git", "other"), ("write", "../../other/a", "9\n"),
                        ("git", "-C", "../../other", "commit", "-qam", "theirs"), ("git", "-C", "../../other", "push", "-q"),
                        ("git", "fetch", "-q")]),
        ("unpushed other branch", [("git", "switch", "-q", "-c", "side"), ("write", "s", "1\n"), ("git", "add", "s"),
                                   ("git", "commit", "-qm", "side work"), ("git", "switch", "-q", "main")]),
        ("detached", [("git", "checkout", "-q", "--detach", "HEAD")]),
        ("stash", [("write", "a", "5\n"), ("git", "stash", "-q")]),
        ("unicode name", [("write", "ünï cødé.txt", "x\n")]),
        ("no upstream branch", [("git", "switch", "-q", "-c", "loose")]),
    ]
    for label, steps in scases:
        h = fresh(steps)
        R.add(f"u_status {label}", "tinyguy.copygit.u_status", args=["<home>", "app"], setup=setup(steps),
              call=lambda h=h: copygit.u_status(str(h), "app"))
    # many files: truncated
    h = fresh()
    for i in range(505):
        (h / "projects/app" / f"f{i:03d}").write_text("x\n")

    def trunc(h=h):
        s = copygit.status(h / "projects/app")
        return {**s, "files": {"count": len(s["files"]), "first": s["files"][0], "last": s["files"][-1]}}
    R.add("status 505 untracked files (truncated; files summarized)", "tinyguy.copygit.status", args=["<home>/projects/app"],
          setup={**setup([]), "extra": "505 untracked files f000..f504 containing 'x\\n'",
                 "note": "result.files is summarized here as {count, first, last}"}, call=trunc)
    # empty repo (no commits)
    h = newhome()
    (h / "projects").mkdir()
    g(h / "projects", "init", "-q", "-b", "main", "empty")
    R.add("u_status no commits", "tinyguy.copygit.u_status", args=["<home>", "empty"],
          setup={"steps": [["git init -b main ~/projects/empty"]]}, call=lambda h=h: copygit.u_status(str(h), "empty"))
    R.add("last_commit no commits", "tinyguy.copygit.last_commit", args=["<home>/projects/empty"],
          setup={"steps": [["git init -b main ~/projects/empty"]]}, call=lambda h=h: copygit.last_commit(h / "projects/empty"))
    h = fresh([("write", "a", "3\n"), ("git", "commit", "-qam", "second: with\ttab")])
    R.add("last_commit", "tinyguy.copygit.last_commit", args=["<home>/projects/app"],
          setup=setup([("write", "a", "3\n"), ("git", "commit", "-qam", "second: with\ttab")]),
          call=lambda h=h: copygit.last_commit(h / "projects/app"))
    # refusals of u_status
    h = fresh([("mkdir", "projects/plain")])
    for name in ["../app", "missing", "plain", "", ".hidden", "a/b", "x" * 63, "x" * 64]:
        R.add(f"u_status {name!r}", "tinyguy.copygit.u_status", args=["<home>", name], setup=setup([("mkdir", "projects/plain")]),
              call=lambda h=h, name=name: copygit.u_status(str(h), name))

    # u_overview
    steps = [("write", "a", "3\n"), ("git", "commit", "-qam", "second"), ("mkdir", "projects/plain")]
    h = fresh(steps)
    R.add("u_overview", "tinyguy.copygit.u_overview", args=["<home>", ["app", "missing", "plain", "../x"]], setup=setup(steps),
          call=lambda h=h: copygit.u_overview(str(h), ["app", "missing", "plain", "../x"]))
    steps2 = [("git", "switch", "-q", "-c", "side"), ("write", "s", "1\n"), ("git", "add", "s"), ("git", "commit", "-qm", "side")]
    h = fresh(steps2)
    R.add("u_overview unpushed branch without upstream", "tinyguy.copygit.u_overview", args=["<home>", ["app"]],
          setup=setup(steps2), call=lambda h=h: copygit.u_overview(str(h), ["app"]))
    R.add("u_overview empty", "tinyguy.copygit.u_overview", args=["<home>", []], call=lambda: copygit.u_overview("/nonexistent", []))

    # u_branch_create
    bcases = [
        ("new from here", [], "feat", ""),
        ("uncommitted", [("write", "a", "2\n")], "feat", ""),
        ("exists", [("git", "branch", "feat")], "feat", ""),
        ("exists main", [], "main", ""),
        ("from local branch", [("git", "branch", "base")], "feat", "base"),
        ("from remote branch", [("git", "push", "-q", "origin", "HEAD:refs/heads/rel"), ("git", "fetch", "-q")], "feat", "rel"),
        ("from missing", [], "feat", "nope"),
        ("bad name", [], "-x", ""),
        ("bad name a..b", [], "a..b", ""),
        ("bad name x.lock", [], "x.lock", ""),
        ("bad start", [], "feat", "--detach"),
        ("empty name", [], "", ""),
        ("slash name", [], "tim/feature-1", ""),
    ]
    for label, steps, br, start in bcases:
        h = fresh(steps)
        R.add(f"u_branch_create {label}", "tinyguy.copygit.u_branch_create", args=["<home>", "app", br, start], setup=setup(steps),
              call=lambda h=h, br=br, start=start: copygit.u_branch_create(str(h), "app", br, start),
              branch_after=lambda h=h: copygit._current(h / "projects/app"))
    R.add("u_branch_create not a copy", "tinyguy.copygit.u_branch_create", args=["<home>", "missing", "feat", ""],
          setup=setup([]), call=lambda h=h: copygit.u_branch_create(str(h), "missing", "feat", ""))

    # u_checkout
    ccases = [
        ("local", [("git", "branch", "side")], "side"),
        ("remote", [("git", "push", "-q", "origin", "HEAD:refs/heads/rel"), ("git", "fetch", "-q")], "rel"),
        ("missing", [], "nope"),
        ("same", [], "main"),
        ("bad", [], "a b"),
        ("would lose changes", [("git", "switch", "-q", "-c", "side"), ("write", "a", "side\n"), ("git", "commit", "-qam", "side"),
                                ("git", "switch", "-q", "main"), ("write", "a", "dirty\n")], "side"),
    ]
    for label, steps, br in ccases:
        h = fresh(steps)
        R.add(f"u_checkout {label}", "tinyguy.copygit.u_checkout", args=["<home>", "app", br], setup=setup(steps),
              call=lambda h=h, br=br: copygit.u_checkout(str(h), "app", br),
              branch_after=lambda h=h: copygit._current(h / "projects/app"))
    R.add("u_checkout not a copy", "tinyguy.copygit.u_checkout", args=["<home>", "../etc", "main"],
          call=lambda h=h: copygit.u_checkout(str(h), "../etc", "main"))

    # u_pull (local origin)
    other = [("git-home", "clone", "-q", "o.git", "other"), ("write", "../../other/a", "9\n"),
             ("git", "-C", "../../other", "commit", "-qam", "theirs"), ("git", "-C", "../../other", "push", "-q")]
    pcases = [("up to date", []), ("fast-forward", other),
              ("detached", [("git", "checkout", "-q", "--detach", "HEAD")]),
              ("diverged", other + [("write", "a", "mine\n"), ("git", "commit", "-qam", "mine")]),
              ("no upstream", [("git", "switch", "-q", "-c", "loose")])]
    for label, steps in pcases:
        h = fresh(steps)
        R.add(f"u_pull {label}", "tinyguy.copygit.u_pull", args=["<home>", "app"], setup=setup(steps),
              call=lambda h=h: copygit.u_pull(str(h), "app"))
    R.add("u_pull not a copy", "tinyguy.copygit.u_pull", args=["<home>", "missing"],
          call=lambda h=h: copygit.u_pull(str(h), "missing"))
    return R


def main() -> int:
    for k in [k for k in os.environ if k.startswith("GH_") or k == "GITHUB_TOKEN"]:
        os.environ.pop(k)
    sub_path(str(ROOT), "<repo>")
    total = 0
    for rec in (record_agents, record_agentjob, record_foldertrust, record_copygit):
        p, n = rec().write()
        total += n
        print(f"{p.name}: {n} cases")
    print(f"total: {total}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
