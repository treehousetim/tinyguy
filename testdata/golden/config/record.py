#!/usr/bin/env python3.12
"""Record golden fixtures for lib/tinyguy/config.py and lib/tinyguy/version.py.

Run from anywhere:  python3.12 testdata/golden/config/record.py
Writes config.json and version.json beside this file.

Conventions (for the Go tests that read the fixtures):
- Every case: {name, fn, args, kwargs, [setup], result | error}.
- error: {type, message}: the exception's class name and str(), verbatim except that the
  case's temporary folder is written "<TMP>".
- Dataclass values are encoded as an object of their fields (tuples as lists) plus
  "_props": the computed properties (Config.dashboard_fqdn, Project.path, ...).
- Paths: strings, with the case's temporary folder as "<TMP>" and the module's
  PROJECTS_DIR as "<PROJECTS>".
- Arguments that Python takes as a dataclass (AgentsConfig, PluginsConfig, RebootConfig,
  CatalogEntry, CatalogGroup, Project) are given as an object of the dataclass's fields;
  the "args_types" key names the class per argument position.
- File cases: setup.files is {relative path: text} written into a fresh <TMP> before the
  call (setup.modes {path: "0o..."} where it matters); result.files / result.modes is every
  file under <TMP> afterward (folders made on the way included as "dirs").
- setup.patch: module globals replaced for the case (values with <TMP>).
- setup.env: environment variables set for the case (null = unset).
- Messages that quote tomllib's own parse errors ("TOMLDecodeError" text inside a
  ConfigError) are marked "tomllib_message": true: a Go TOML library words them differently,
  so compare only the part before the parenthesis / colon there.
"""
from __future__ import annotations

import base64
import contextlib
import copy
import dataclasses
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401  (every TINYGUY_* path: the template, or a temporary folder)

from tinyguy import config as cfg  # noqa: E402
from tinyguy import version as ver  # noqa: E402

TMP_CUR: list[str] = []          # the current case's temporary folder (for normalizing)


def norm(s: str) -> str:
    for t in TMP_CUR:
        s = s.replace(t, "<TMP>")
    s = s.replace(str(cfg.PROJECTS_DIR), "<PROJECTS>")
    s = s.replace(str(hermetic.TMP), "<HERMETIC>")
    s = s.replace(str(ROOT), "<ROOT>")
    return s


PROPS = {
    "Config": ("dashboard_fqdn", "dashboard_in_wildcard", "catalog_repos"),
    "CatalogEntry": ("removed", "read_only"),
    "Project": ("path", "github", "tmux_session"),
    "Workspace": ("path", "tmux_session"),
}


def enc(x):
    if dataclasses.is_dataclass(x) and not isinstance(x, type):
        out = {f.name: enc(getattr(x, f.name)) for f in dataclasses.fields(x)}
        props = PROPS.get(type(x).__name__)
        if props:
            out["_props"] = {p: enc(getattr(x, p)) for p in props}
        return out
    if isinstance(x, (list, tuple)):
        return [enc(v) for v in x]
    if isinstance(x, dict):
        return {str(k): enc(v) for k, v in x.items()}
    if isinstance(x, Path):
        return norm(str(x))
    if isinstance(x, str):
        return norm(x)
    if isinstance(x, bytes):
        return {"base64": base64.b64encode(x).decode()}
    return x


def snapshot(tmp: Path) -> dict:
    files, modes, dirs = {}, {}, []
    for p in sorted(tmp.rglob("*")):
        rel = str(p.relative_to(tmp))
        if p.is_dir():
            dirs.append(rel)
            modes[rel + "/"] = oct(p.stat().st_mode & 0o777)
        else:
            files[rel] = p.read_text()
            modes[rel] = oct(p.stat().st_mode & 0o777)
    return {"files": {k: norm(v) for k, v in files.items()}, "modes": modes, "dirs": dirs}


class Recorder:
    def __init__(self, module: str):
        self.module = module
        self.cases: list[dict] = []
        self.names: set[str] = set()

    def add(self, name, fn, call, args=(), kwargs=None, setup=None, args_types=None, post=None):
        """call(*args, **kwargs) is run (args deep-copied); post(result) shapes the result."""
        assert name not in self.names, name
        self.names.add(name)
        kwargs = kwargs or {}
        case = {"name": name, "fn": fn, "args": enc(list(args)), "kwargs": enc(kwargs)}
        if args_types:
            case["args_types"] = args_types
        if setup:
            case["setup"] = setup
        try:
            r = call(*copy.deepcopy(list(args)), **copy.deepcopy(kwargs))
            case["result"] = enc(post(r) if post else r)
        except Exception as e:  # noqa: BLE001
            case["error"] = {"type": type(e).__name__, "message": norm(str(e))}
            if "TOMLDecodeError" in repr(e.__context__) or _looks_tomllib(str(e)):
                case["error"]["tomllib_message"] = True
        self.cases.append(case)
        return case

    def write(self, path: Path, notes: str = ""):
        broken = [c["name"] for c in self.cases if "<lambda>" in json.dumps(c.get("error", ""))]
        assert not broken, f"recorder bugs: {broken}"
        doc = {"module": self.module}
        if notes:
            doc["notes"] = notes
        doc["cases"] = self.cases
        path.write_text(json.dumps(doc, indent=1, ensure_ascii=False) + "\n")


def _looks_tomllib(msg: str) -> bool:
    return any(s in msg for s in ("(at line", "at end of document", "Invalid ", "Cannot declare", "Expected ", "Unclosed",
                                  "Illegal character"))


@contextlib.contextmanager
def tmpdir(files: dict | None = None, modes: dict | None = None):
    d = Path(tempfile.mkdtemp(prefix="golden-config-"))
    TMP_CUR[:] = [str(d), str(d.resolve())]
    try:
        for rel, text in (files or {}).items():
            p = d / rel
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text(text)
        for rel, m in (modes or {}).items():
            os.chmod(d / rel, int(m, 8))
        yield d
    finally:
        shutil.rmtree(d, ignore_errors=True)


@contextlib.contextmanager
def patched(mod, **values):
    old = {k: getattr(mod, k) for k in values}
    for k, v in values.items():
        setattr(mod, k, v)
    try:
        yield
    finally:
        for k, v in old.items():
            setattr(mod, k, v)


@contextlib.contextmanager
def env(**values):
    old = {k: os.environ.get(k) for k in values}
    for k, v in values.items():
        if v is None:
            os.environ.pop(k, None)
        else:
            os.environ[k] = v
    try:
        yield
    finally:
        for k, v in old.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v


def T(rel: str) -> str:
    """A path inside the case's temporary folder, as written in the fixture."""
    return "<TMP>/" + rel


def file_case(rec: Recorder, name, fn, func, files, args=(), kwargs=None, patch=None, envs=None, modes=None,
              snapshot_after=True, extra_setup=None):
    """Run func with "<TMP>/..." strings in args/kwargs/patch turned into real Paths."""
    setup = {"files": files}
    if modes:
        setup["modes"] = modes
    if patch:
        setup["patch"] = patch
    if envs:
        setup["env"] = envs
    if extra_setup:
        setup.update(extra_setup)
    holder = {}

    def realize(v, d):
        if isinstance(v, str) and v.startswith("<TMP>"):
            return Path(str(d) + v[len("<TMP>"):])
        if isinstance(v, list):
            return [realize(x, d) for x in v]
        if isinstance(v, dict):
            return {k: realize(x, d) for k, x in v.items()}
        return v

    def call(*a, **kw):
        with tmpdir(files, modes) as d:
            holder["d"] = d
            pv = {k: realize(v, d) for k, v in (patch or {}).items()}
            ev = {k: (str(realize(v, d)) if v is not None else None) for k, v in (envs or {}).items()}
            with patched(cfg, **pv), env(**ev):
                try:
                    r = func(*realize(list(a), d), **realize(kw, d))
                except Exception as e:
                    if snapshot_after:
                        e.args = e.args  # keep
                    raise
                out = {"return": enc(r)}
                if snapshot_after:
                    out.update(snapshot(d))
                return out
    # The error path: TMP_CUR stays set until the next tmpdir, so norm() still applies.
    return rec.add(name, fn, call, args, kwargs, setup=setup)


# ====================================================================== config.py
def record_config() -> Recorder:
    rec = Recorder("tinyguy.config")
    A = rec.add

    # ------------------------------------------------------------- the regular expressions
    regexes = {
        "NAME_RE": ["a", "A", "0", "tinyguy", "my-site", "my_site", "my.site", "a" * 63, "a" * 64, "", "-a", ".a",
                    "_a", "a b", "a/b", "a:b", "é", "a\n", "UPPER.lower-1_2"],
        "REPO_RE": ["owner/name", "o/a", "my-org/my.repo_x", "owner/", "/name", "owner", "own_er/name", "owner/na/me",
                    "own.er/name", "owner/name ", "Owner-1/Name.git", "owner/-x"],
        "HOST_RE": ["a", "abc", "a-b", "a1", "-a", "a-", "A", "a.b", "a" * 63, "a" * 64, "", "tinyguy"],
        "BRANCH_RE": ["main", "feature/x", "release-1.2", "a" * 200, "a" * 201, "-x", "a..b", "a//b", "a@{b", "x.lock",
                      "x/", "x.", "", "a b", "a~b", "a^b", "a:b", "v1.0", "@", "a@b", ".x", "x/.y"],
        "PLUGIN_ID_RE": ["ab", "a", "a-b", "a1", "1a", "Ab", "a_b", "a" * 41, "a" * 42, "messaging", "-ab"],
        "PLUGIN_SOURCE_RE": ["https://github.com/o/r", "https://github.com/o/r.git", "https://github.com/o/r/",
                             "https://github.com", "https://github.com/", "http://github.com/o/r",
                             "https://GitHub.com/o/r", "https://example.com:8443/o/r", "https://example.com:123456/o/r",
                             "https://example.com/o/../r", "https://example.com/o/./r", "https://example.com/o/..r",
                             "file:///srv/plugins", "file:///srv/plugins/", "file:///", "file://srv/plugins",
                             "file:///srv/../etc", "file:///srv/a b", "ext::sh -c x", "ssh://example.com/o/r",
                             "https://-example.com/o/r", "https://example.com/o r", "https://example.com/" + "a" * 290,
                             "https://example.com/" + "a" * 281, "https://example.com/o/r?x=1",
                             "https://user@example.com/o/r", "https://example.com/~u/r+x"],
        "AGENT_VERSION_RE": ["1.2.3", "0.0.0", "1.2.3-beta.1", "1.2", "1.2.3.4", "v1.2.3", "1234567.0.0",
                             "1.2.3-", "1.2.3-_x", "1.2.3-" + "a" * 40, "1.2.3-" + "a" * 41, "1.2.3+build", " 1.2.3"],
        "REBOOT_TIME_RE": ["04:00", "00:00", "23:59", "24:00", "4:00", "19:60", "12:5", "12:05 ", "ab:cd"],
    }
    for rx, values in regexes.items():
        if not values:
            continue
        pat = getattr(cfg, rx)
        for i, v in enumerate(values):
            A(f"{rx}.fullmatch #{i + 1} {v[:40]!r}", f"{rx}.fullmatch", lambda s, p=pat: bool(p.fullmatch(s)), [v])
    A("constants", "constants", lambda: {
        "NAME_RE": cfg.NAME_RE.pattern, "REPO_RE": cfg.REPO_RE.pattern, "HOST_RE": cfg.HOST_RE.pattern,
        "BRANCH_RE": cfg.BRANCH_RE.pattern, "PLUGIN_ID_RE": cfg.PLUGIN_ID_RE.pattern,
        "PLUGIN_SOURCE_RE": cfg.PLUGIN_SOURCE_RE.pattern, "AGENT_VERSION_RE": cfg.AGENT_VERSION_RE.pattern,
        "REBOOT_TIME_RE": cfg.REBOOT_TIME_RE.pattern, "BUILTIN_PLUGIN_SOURCE": cfg.BUILTIN_PLUGIN_SOURCE,
        "DNS_KEYS": sorted(cfg.DNS_KEYS), "AGENT_IDS": cfg.AGENT_IDS, "AGENT_SWITCHES": cfg.AGENT_SWITCHES,
        "AGENTS_ORDER": cfg.AGENTS_ORDER, "AGENTS_VERSION_KEYS": cfg.AGENTS_VERSION_KEYS,
        "AGENTS_RETIRED": cfg.AGENTS_RETIRED, "LEGACY_AGENT_KEYS": cfg.LEGACY_AGENT_KEYS,
        "AGENTS_KEYS": sorted(cfg.AGENTS_KEYS), "PLUGINS_KEYS": cfg.PLUGINS_KEYS, "REBOOT_DAYS": cfg.REBOOT_DAYS,
        "REBOOT_KEYS": cfg.REBOOT_KEYS, "LEGACY_LIST_KEYS": cfg.LEGACY_LIST_KEYS,
        "dnsprovider.DEFAULT_PROVIDER": cfg.dnsprovider.DEFAULT_PROVIDER, "dnsprovider.NAMES": cfg.dnsprovider.NAMES,
        "dnsprovider.MANUAL": cfg.dnsprovider.MANUAL,
        "defaults": {"AgentsConfig": cfg.AgentsConfig(), "PluginsConfig": cfg.PluginsConfig(),
                     "RebootConfig": cfg.RebootConfig(), "DnsConfig": cfg.DnsConfig()},
    })

    # ------------------------------------------------------------- normalize_source
    for i, v in enumerate(["https://github.com/o/r", "https://GitHub.COM/O/R", "https://github.com/o/r.git",
                           "https://github.com/o/r/", "https://github.com/o/r.git/", "https://github.com/o/r/.git",
                           "https://github.com/o/r.git.git", "https://example.com:8443/o/r", "https://Example.com/a",
                           "file:///srv/plugins", "file:///srv/plugins/", "file:///SRV/x.git", "file:///",
                           "https://github.com/", "https://github.com", "https://github.com/.git",
                           "http://github.com/o/r", "ssh://git@example.com/o/r", "", "file://x", 42, None,
                           "https://example.com/a/../b", "-https://example.com/a"]):
        A(f"normalize_source #{i + 1} {v!r}"[:80], "normalize_source", cfg.normalize_source, [v])

    # ------------------------------------------------------------- parse_dns
    dns_cases = [
        ("none", None), ("empty table", {}), ("not a table", "digitalocean"), ("list", ["x"]),
        ("cloudflare", {"provider": "cloudflare"}), ("every built-in: route53", {"provider": "route53"}),
        ("hetzner", {"provider": "hetzner"}), ("porkbun", {"provider": "porkbun"}),
        ("namecheap", {"provider": "namecheap"}), ("gandi", {"provider": "gandi"}),
        ("digitalocean", {"provider": "digitalocean"}),
        ("unknown provider", {"provider": "godaddy"}), ("provider not a string", {"provider": 3}),
        ("unknown key", {"provider": "gandi", "token": "x", "zone": "y"}),
        ("manual alone", {"provider": "manual"}),
        ("manual with module and dns", {"provider": "manual", "caddy_module": "github.com/caddy-dns/desec@v1.1.0",
                                        "caddy_dns": "desec {\n  token {env.DESEC_TOKEN}\n}"}),
        ("custom without provider", {"caddy_module": "github.com/caddy-dns/desec",
                                     "caddy_dns": "  desec {env.DESEC_TOKEN}  "}),
        ("custom with built-in provider", {"provider": "gandi", "caddy_module": "github.com/caddy-dns/desec",
                                          "caddy_dns": "desec {env.X}"}),
        ("module only", {"caddy_module": "github.com/caddy-dns/desec"}),
        ("dns only", {"caddy_dns": "desec {env.X}"}),
        ("dns whitespace only", {"caddy_dns": "   "}),
        ("module not a string", {"caddy_module": 1, "caddy_dns": "desec"}),
        ("dns not a string", {"caddy_module": "github.com/caddy-dns/desec", "caddy_dns": ["x"]}),
        ("bad module", {"caddy_module": "desec", "caddy_dns": "desec {env.X}"}),
        ("module upper case host", {"caddy_module": "GitHub.com/caddy-dns/desec", "caddy_dns": "desec"}),
        ("module with version", {"caddy_module": "github.com/caddy-dns/desec@v1.2.3+x", "caddy_dns": "desec"}),
        ("dns bad start", {"caddy_module": "github.com/caddy-dns/desec", "caddy_dns": "{env.X}"}),
        ("dns upper start", {"caddy_module": "github.com/caddy-dns/desec", "caddy_dns": "Desec x"}),
        ("dns unbalanced open", {"caddy_module": "github.com/caddy-dns/desec", "caddy_dns": "desec {env.X"}),
        ("dns unbalanced close first", {"caddy_module": "github.com/caddy-dns/desec", "caddy_dns": "desec }{"}),
        ("dns hash", {"caddy_module": "github.com/caddy-dns/desec", "caddy_dns": "desec # x"}),
        ("dns backtick", {"caddy_module": "github.com/caddy-dns/desec", "caddy_dns": "desec `x`"}),
        ("dns provider name only", {"caddy_module": "github.com/caddy-dns/desec", "caddy_dns": "desec"}),
    ]
    for n, raw in dns_cases:
        A(f"parse_dns: {n}", "parse_dns", cfg.parse_dns, [raw])

    # ------------------------------------------------------------- parse_agents / agents_toml / methods
    agents_cases = [
        ("none", None), ("empty", {}), ("not a table", True), ("all on", {"claude": True, "codex": True, "grok": True,
                                                                          "agy": True, "auto_update": True}),
        ("claude off", {"claude": False}), ("versions", {"codex_version": "0.5.1", "grok_version": "1.2.3-beta.1",
                                                         "agy_version": "10.20.30"}),
        ("bad version", {"codex_version": "v1"}), ("version not a string", {"grok_version": 1}),
        ("empty version", {"agy_version": ""}),
        ("switch not bool", {"codex": "yes"}), ("switch int", {"claude": 1}),
        ("unknown keys", {"cursor": True, "aider": False}), ("unknown and known", {"zzz": 1, "codex": True}),
        ("retired messaging", {"messaging": True, "codex": True}), ("retired messaging not bool", {"messaging": "on"}),
        ("legacy gemini on", {"gemini": True}), ("legacy gemini off", {"gemini": False, "codex": True}),
        ("legacy gemini_version", {"gemini_version": "anything at all"}),
        ("legacy gemini_version not string", {"gemini_version": 3}),
        ("legacy both", {"gemini": True, "gemini_version": "0.1.0"}),
        ("gemini and agy", {"gemini": True, "agy": False}),
        ("gemini and agy and unknown", {"gemini": True, "agy": False, "zzz": 1}),
        ("auto_update", {"auto_update": True}),
    ]
    for n, raw in agents_cases:
        A(f"parse_agents: {n}", "parse_agents", cfg.parse_agents, [raw])

    agents_in = [
        {}, {"claude": False}, {"agy": True}, {"codex": True, "codex_version": "1.2.3"},
        {"claude": False, "codex": True, "grok": True, "agy": True, "auto_update": True, "codex_version": "1.0.0",
         "grok_version": "2.0.0-rc.1", "agy_version": "3.0.0"},
    ]
    for i, a in enumerate(agents_in):
        A(f"agents_toml #{i + 1}", "agents_toml", lambda d: cfg.agents_toml(cfg.AgentsConfig(**d)), [a],
          args_types=["AgentsConfig"])
        for m in ("as_dict", "versions"):
            A(f"AgentsConfig.{m} #{i + 1}", f"AgentsConfig.{m}", lambda d, m=m: getattr(cfg.AgentsConfig(**d), m)(), [a],
              args_types=["AgentsConfig"])
        for agent in ("claude", "codex", "grok", "agy", "gemini", "auto_update", "messaging", ""):
            A(f"AgentsConfig.on #{i + 1} {agent!r}", "AgentsConfig.on",
              lambda d, x: cfg.AgentsConfig(**d).on(x), [a, agent], args_types=["AgentsConfig", "str"])
        for agent in ("claude", "codex", "grok", "agy", "gemini"):
            A(f"AgentsConfig.version #{i + 1} {agent!r}", "AgentsConfig.version",
              lambda d, x: cfg.AgentsConfig(**d).version(x), [a, agent], args_types=["AgentsConfig", "str"])
    A("AgentsConfig equality ignores legacy", "AgentsConfig.__eq__",
      lambda: cfg.AgentsConfig(agy=True, legacy=("gemini",)) == cfg.AgentsConfig(agy=True))

    # ------------------------------------------------------------- parse_plugins / plugins_toml
    plugins_cases = [
        ("none", None), ("empty", {}), ("not a table", []),
        ("unknown", {"sources": [], "auto": True, "pins": {}}),
        ("sources empty list", {"sources": []}),
        ("sources normalized", {"sources": ["https://GitHub.com/o/r.git/", "file:///srv/p/"]}),
        ("sources not a list", {"sources": "https://github.com/o/r"}),
        ("source bad", {"sources": ["http://github.com/o/r"]}),
        ("source not string", {"sources": [1]}),
        ("source names no repo", {"sources": ["https://github.com/.git"]}),
        ("duplicate after normalizing", {"sources": ["https://github.com/o/r", "https://GITHUB.com/o/r.git"]}),
        ("21 sources", {"sources": [f"https://example.com/o/r{i}" for i in range(21)]}),
        ("20 sources", {"sources": [f"https://example.com/o/r{i}" for i in range(20)]}),
        ("on ids", {"on": ["alpha", "beta-2", "alpha"]}),
        ("on bad id", {"on": ["Alpha"]}),
        ("on not list", {"on": "alpha"}),
        ("on one letter", {"on": ["a"]}),
        ("both", {"sources": ["https://github.com/treehousetim/tinyguy-plugins"], "on": ["messaging"]}),
    ]
    for n, raw in plugins_cases:
        A(f"parse_plugins: {n}", "parse_plugins", cfg.parse_plugins, [raw])
    for i, p in enumerate([{}, {"sources": [], "on": []}, {"sources": ["https://example.com/o/r", "file:///srv/p"],
                                                            "on": ["alpha", "beta"]}]):
        A(f"plugins_toml #{i + 1}", "plugins_toml",
          lambda d: cfg.plugins_toml(cfg.PluginsConfig(**{k: tuple(v) for k, v in d.items()})), [p],
          args_types=["PluginsConfig"])

    # ------------------------------------------------------------- parse_reboot / reboot_toml
    reboot_cases = [
        ("none", None), ("empty", {}), ("not a table", "auto"),
        ("full", {"auto": False, "day": "sun", "time": "23:59"}),
        ("unknown", {"when": "x", "auto": True}), ("auto not bool", {"auto": "yes"}),
        ("day bad", {"day": "monday"}), ("day upper", {"day": "Mon"}), ("day not string", {"day": 1}),
        ("time bad", {"time": "24:00"}), ("time short", {"time": "4:00"}), ("time not string", {"time": 400}),
        ("every day", {"day": "any"}),
    ] + [(f"day {d}", {"day": d}) for d in cfg.REBOOT_DAYS[1:]]
    for n, raw in reboot_cases:
        A(f"parse_reboot: {n}", "parse_reboot", cfg.parse_reboot, [raw])
    for i, r in enumerate([{}, {"auto": False, "day": "wed", "time": "13:30"}]):
        A(f"reboot_toml #{i + 1}", "reboot_toml", lambda d: cfg.reboot_toml(cfg.RebootConfig(**d)), [r],
          args_types=["RebootConfig"])

    # ------------------------------------------------------------- parse_upgrade
    for n, raw in [("empty", {}), ("main", {"channel": "main"}), ("release auto", {"channel": "release", "auto": True}),
                   ("bad channel", {"channel": "beta"}), ("auto not bool", {"auto": "nightly"}),
                   ("unknown key", {"channel": "main", "when": "x"}), ("not a table", "main"), ("none", None),
                   ("channel not string", {"channel": 1})]:
        A(f"parse_upgrade: {n}", "parse_upgrade", cfg.parse_upgrade, [raw])

    # ------------------------------------------------------------- _parse_projects / _parse_workspaces
    proj_cases = [
        ("empty", []), ("not a list", {"name": "a"}), ("item not table", ["a"]),
        ("one", [{"name": "site", "repo": "o/site"}]),
        ("label, branch, added_by, source", [{"name": "site", "repo": "o/site", "label": "My Site", "branch": "dev",
                                              "added_by": "pat@example.com", "_source": "projects.d/site.toml"}]),
        ("empty label falls back", [{"name": "site", "repo": "o/site", "label": ""}]),
        ("old machine-site keys ignored", [{"name": "site", "repo": "o/site", "host": "x", "static": True,
                                            "env": {"A": "1"}, "run": "npm start", "proxy_host": "y"}]),
        ("no name", [{"repo": "o/a"}]), ("bad name", [{"name": "a b", "repo": "o/a"}]),
        ("name not string", [{"name": 5, "repo": "o/a"}]),
        ("duplicate", [{"name": "a", "repo": "o/a"}, {"name": "a", "repo": "o/b"}]),
        ("bad repo", [{"name": "a", "repo": "a"}]), ("no repo", [{"name": "a"}]),
        ("repo not string", [{"name": "a", "repo": ["o/a"]}]),
        ("bad branch", [{"name": "a", "repo": "o/a", "branch": "a..b"}]),
        ("branch not string", [{"name": "a", "repo": "o/a", "branch": 3}]),
        ("branch false", [{"name": "a", "repo": "o/a", "branch": False}]),
        ("second bad", [{"name": "a", "repo": "o/a"}, {"name": "-b", "repo": "o/b"}]),
        ("label int", [{"name": "a", "repo": "o/a", "label": 7}]),
    ]
    for n, items in proj_cases:
        A(f"_parse_projects: {n}", "_parse_projects", cfg._parse_projects, [items])
    P = [{"name": "a", "repo": "o/a"}, {"name": "b", "repo": "o/b"}, {"name": "c", "repo": "o/c"}]
    ws_cases = [
        ("empty", [], True), ("not a list", {}, True), ("item not table", [3], True),
        ("pair", [{"name": "ab", "projects": ["a", "b"]}], True),
        ("label formerly source", [{"name": "ab", "label": "A and B", "projects": ["a", "b"],
                                    "formerly": ["old", "bad name", 3], "_source": "groups.d/ab.toml",
                                    "added_by": "pat@example.com"}], True),
        ("bad name", [{"name": "a b", "projects": ["a", "b"]}], True),
        ("name is a project", [{"name": "a", "projects": ["b", "c"]}], True),
        ("name used twice", [{"name": "x", "projects": ["a", "b"]}, {"name": "x", "projects": ["c", "a"]}], True),
        ("one member", [{"name": "x", "projects": ["a"]}], True),
        ("members not list", [{"name": "x", "projects": "a,b"}], True),
        ("unknown member strict", [{"name": "x", "projects": ["a", "zz"]}], True),
        ("unknown member not strict", [{"name": "x", "projects": ["a", "zz"]}], False),
        ("all unknown not strict", [{"name": "x", "projects": ["yy", "zz"]}], False),
        ("member twice across groups", [{"name": "x", "projects": ["a", "b"]}, {"name": "y", "projects": ["b", "c"]}],
         True),
        ("member twice in one group", [{"name": "x", "projects": ["a", "a"]}], True),
        ("no name", [{"projects": ["a", "b"]}], True),
    ]
    for n, items, strict in ws_cases:
        A(f"_parse_workspaces: {n}", "_parse_workspaces",
          lambda it, ps, strict: [enc(w) for w in cfg._parse_workspaces(it, cfg._parse_projects(ps), strict=strict)],
          [items, P], {"strict": strict}, args_types=["list", "list of [[project]] tables (parsed by _parse_projects)"])

    # ------------------------------------------------------------- parse_catalog_entry / parse_catalog_group
    ce_cases = [
        ("minimal", {"repo": "o/site"}),
        ("full", {"repo": "Owner/Site", "label": "Site", "branch": "dev", "added_by": "pat@example.com",
                  "added": 1700000000, "removed_at": 1700000100, "removed_by": "admin@example.com",
                  "_source": "catalog.d/owner__site.toml"}),
        ("unknown keys kept out", {"repo": "o/a", "future": [1, 2]}),
        ("empty label", {"repo": "o/a", "label": ""}),
        ("no repo", {"label": "x"}), ("no repo with source", {"_source": "catalog.d/x.toml"}),
        ("bad repo", {"repo": "nope", "_source": "catalog.d/x.toml"}),
        ("bad branch", {"repo": "o/a", "branch": "x.lock"}), ("branch not string", {"repo": "o/a", "branch": 1}),
        ("label not string", {"repo": "o/a", "label": 1}), ("added_by not string", {"repo": "o/a", "added_by": []}),
        ("removed_by not string", {"repo": "o/a", "removed_by": False}),
        ("removed_at negative", {"repo": "o/a", "removed_at": -1}),
        ("removed_at bool", {"repo": "o/a", "removed_at": True}),
        ("removed_at float", {"repo": "o/a", "removed_at": 1.5}),
        ("added string", {"repo": "o/a", "added": "1700000000"}),
        ("added zero", {"repo": "o/a", "added": 0}),
        ("read_only from config", {"repo": "o/a", "_source": "projects.toml"}),
    ]
    for n, d in ce_cases:
        A(f"parse_catalog_entry: {n}", "parse_catalog_entry", cfg.parse_catalog_entry, [d])
    cg_cases = [
        ("minimal", {"name": "pair", "repos": ["o/a"]}),
        ("full", {"name": "pair", "label": "Pair", "repos": ["o/a", "o/b", "o/a"], "added_by": "pat@example.com",
                  "_source": "catalog-groups.d/pair.toml"}),
        ("no name", {"repos": ["o/a"]}), ("bad name", {"name": "a/b", "repos": ["o/a"], "_source": "catalog-groups.d/x.toml"}),
        ("no repos", {"name": "x"}), ("empty repos", {"name": "x", "repos": []}),
        ("bad repo", {"name": "x", "repos": ["o/a", "bad"]}), ("repos not list", {"name": "x", "repos": "o/a"}),
        ("label not string", {"name": "x", "repos": ["o/a"], "label": 1}),
        ("added_by not string", {"name": "x", "repos": ["o/a"], "added_by": 2}),
        ("case-different repos kept", {"name": "x", "repos": ["o/a", "O/A"]}),
    ]
    for n, d in cg_cases:
        A(f"parse_catalog_group: {n}", "parse_catalog_group", cfg.parse_catalog_group, [d])

    # ------------------------------------------------------------- catalog_from_projects
    cfp_cases = [
        ("empty", [], ""),
        ("one", [{"name": "site", "repo": "o/site", "label": "Site", "added_by": "pat@example.com",
                  "source": "projects.toml"}], ""),
        ("same repo two names, prefer repo's name", [{"name": "alt", "repo": "o/site", "label": "Alt"},
                                                      {"name": "site", "repo": "O/Site", "label": "Main"}], ""),
        ("all on one branch", [{"name": "a", "repo": "o/a", "label": "A", "branch": "dev"},
                               {"name": "a2", "repo": "o/a", "label": "A2", "branch": "dev"}], ""),
        ("two branches", [{"name": "a", "repo": "o/a", "label": "A", "branch": "dev"},
                          {"name": "a2", "repo": "o/a", "label": "A2", "branch": "next"}], ""),
        ("one default one branch", [{"name": "x", "repo": "o/a", "label": "X", "branch": "dev"},
                                    {"name": "y", "repo": "o/a", "label": "Y"}], ""),
        ("source given", [{"name": "a", "repo": "o/a", "label": "A", "source": "projects.d/a.toml"}], "override.toml"),
        ("order kept", [{"name": "b", "repo": "o/b", "label": "B"}, {"name": "a", "repo": "o/a", "label": "A"}], ""),
    ]
    for n, ps, src in cfp_cases:
        A(f"catalog_from_projects: {n}", "catalog_from_projects",
          lambda ps, source: cfg.catalog_from_projects([cfg.Project(**p) for p in ps], source), [ps, src],
          args_types=["list of Project", "str"])

    # ------------------------------------------------------------- Project / Workspace properties
    for n in ("site", "my.site", "a:b", "x_y-z"):
        A(f"Project properties {n!r}", "Project", lambda n: cfg.Project(n, "o/" + n.replace(":", "-"), n), [n])
    A("Workspace properties", "Workspace",
      lambda: cfg.Workspace("pair.x", "Pair", [cfg.Project("a", "o/a", "A")]))

    # ------------------------------------------------------------- toml_string / catalog_toml / catalog_group_toml
    for i, s in enumerate(["plain", 'quote " and \\ backslash', "tab\tnewline\n", "é ñ → ✓", "emoji 😀",
                           "\x00\x01\x1f\x7f", " ", "", 42]):
        A(f"toml_string #{i + 1}", "toml_string", cfg.toml_string, [s])
    for i, e in enumerate([
        {"repo": "o/site", "label": "Site"},
        {"repo": "o/site", "label": 'My "Site"', "branch": "dev", "added_by": "pat@example.com", "added": 1700000000},
        {"repo": "o/site", "label": "Site", "removed_at": 1700000200, "removed_by": "admin@example.com", "added": 5},
    ]):
        A(f"catalog_toml #{i + 1}", "catalog_toml", lambda d: cfg.catalog_toml(cfg.CatalogEntry(**d)), [e],
          args_types=["CatalogEntry"])
    for i, g in enumerate([{"name": "pair", "label": "Pair", "repos": ["o/a", "o/b"]},
                           {"name": "solo", "label": "Solo \"one\"", "repos": ["o/a"], "added_by": "pat@example.com"},
                           {"name": "none", "label": "None", "repos": []}]):
        A(f"catalog_group_toml #{i + 1}", "catalog_group_toml",
          lambda d: cfg.catalog_group_toml(cfg.CatalogGroup(**{**d, "repos": tuple(d["repos"])})), [g],
          args_types=["CatalogGroup"])
    for r in ("Owner/Repo.Name", "o/a", "my-org/my_repo"):
        A(f"catalog_file {r}", "catalog_file", lambda r, d: cfg.catalog_file(r, Path(d)),
          [r, "/etc/tinyguy/catalog.d"])
    A("catalog_file default dir", "catalog_file", cfg.catalog_file, ["O/A"],
      setup={"note": "default dir: CATALOG_D = $TINYGUY_CATALOG_D (<HERMETIC>/catalog.d)"})
    A("catalog_group_file", "catalog_group_file", lambda n, d: cfg.catalog_group_file(n, Path(d)),
      ["Pair", "/etc/tinyguy/catalog-groups.d"])

    # ------------------------------------------------------------- parse (the whole file)
    base = {"domain": "example.com"}
    parse_cases = [
        ("minimal", [base]),
        ("no domain", [{}]), ("bad domain", [{"domain": "localhost"}]), ("domain upper", [{"domain": "Example.com"}]),
        ("domain not string", [{"domain": 1}]), ("subdomain", [{"domain": "dev.example.com"}]),
        ("dashboard_host", [{**base, "dashboard_host": "tinyguy.example.com"}]),
        ("dashboard_host deeper", [{"domain": "tinyguy.example.com", "dashboard_host": "tinyguy.example.com"}]),
        ("dashboard_host other", [{**base, "dashboard_host": "box.example.org"}]),
        ("dashboard_host bad", [{**base, "dashboard_host": "Box"}]),
        ("dashboard_host not string", [{**base, "dashboard_host": 1}]),
        ("admin_account", [{**base, "admin_account": "box_admin"}]),
        ("admin_account bad", [{**base, "admin_account": "Admin"}]),
        ("admin_account too long", [{**base, "admin_account": "a" * 33}]),
        ("admin_account empty", [{**base, "admin_account": ""}]),
        ("mail_domain", [{**base, "mail_domain": "mail.example.com"}]),
        ("mail_domain bad", [{**base, "mail_domain": "mail"}]),
        ("upgrade bad checked before domain", [{"upgrade": {"channel": "x"}}]),
        ("upgrade ok", [{**base, "upgrade": {"channel": "main", "auto": True}}]),
        ("users = true ignored", [{**base, "users": True}]),
        ("unknown root key ignored", [{**base, "whatever": [1]}]),
        ("dns error", [{**base, "dns": {"provider": "x"}}]),
        ("agents", [{**base, "agents": {"codex": True}}]),
        ("plugins", [{**base, "plugins": {"on": ["alpha"]}}]),
        ("reboot", [{**base, "reboot": {"day": "fri"}}]),
        ("reboot error", [{**base, "reboot": {"day": "x"}}]),
        ("legacy projects become catalog", [{**base, "project": [
            {"name": "site", "repo": "o/site", "label": "Site", "_source": "projects.toml"},
            {"name": "site-dev", "repo": "o/site", "branch": "dev"},
            {"name": "api", "repo": "o/api", "branch": "next"}]}]),
        ("legacy workspace becomes group", [{**base, "project": [
            {"name": "a", "repo": "o/a"}, {"name": "b", "repo": "o/b"}, {"name": "a2", "repo": "O/A"}],
            "workspace": [{"name": "pair", "label": "Pair", "projects": ["a", "b", "a2"], "added_by": "x@example.com"}]}]),
        ("legacy workspace with a member gone", [{**base, "project": [{"name": "a", "repo": "o/a"}],
                                                   "workspace": [{"name": "pair", "projects": ["a", "b"]}]}]),
        ("legacy project error", [{**base, "project": [{"name": "a"}]}]),
        ("workspace not list", [{**base, "workspace": {"name": "x"}}]),
        ("files win over config", [{**base, "project": [{"name": "site", "repo": "o/site", "label": "From config"}],
                                    "workspace": [{"name": "pair", "projects": ["site", "site"]}]},
                                   [{"repo": "O/Site", "label": "From file", "_source": "catalog.d/o__site.toml"},
                                    {"repo": "o/site", "label": "second file", "_source": "catalog.d/o__site2.toml"}],
                                   [{"name": "pair", "repos": ["o/x", "o/y"], "_source": "catalog-groups.d/pair.toml"}]]),
        ("catalog file error", [base, [{"repo": "bad", "_source": "catalog.d/bad.toml"}]]),
        ("catalog group error", [base, [], [{"name": "x", "repos": [], "_source": "catalog-groups.d/x.toml"}]]),
        ("removed entries kept", [base, [{"repo": "o/a", "removed_at": 5, "_source": "catalog.d/o__a.toml"},
                                         {"repo": "o/b", "_source": "catalog.d/o__b.toml"}]]),
        ("everything", [{**base, "dashboard_host": "box.example.com", "admin_account": "tinyguy",
                         "mail_domain": "example.com", "dns": {"provider": "cloudflare"},
                         "agents": {"claude": False, "agy": True, "agy_version": "1.0.0"},
                         "plugins": {"sources": ["https://example.com/o/plugins"], "on": ["alpha"]},
                         "reboot": {"auto": False}, "upgrade": {"channel": "main"}}]),
    ]
    for n, args in parse_cases:
        A(f"parse: {n}", "parse", cfg.parse, args)

    # ------------------------------------------------------------- Config methods
    cat = [{"repo": "o/Alpha", "label": "Alpha", "_source": "catalog.d/o__alpha.toml"},
           {"repo": "o/beta", "removed_at": 9, "_source": "catalog.d/o__beta.toml"},
           {"repo": "o/gamma", "_source": "catalog.d/o__gamma.toml"}]
    grp = [{"name": "ab", "repos": ["o/alpha", "o/beta"], "_source": "catalog-groups.d/ab.toml"}]
    cm_args = [base, cat, grp]
    for repo, inc in (("o/alpha", False), ("O/ALPHA", False), ("o/beta", False), ("o/beta", True), ("o/none", True)):
        A(f"Config.catalog_entry {repo} include_removed={inc}", "Config.catalog_entry",
          lambda r, include_removed: cfg.parse(*copy.deepcopy(cm_args)).catalog_entry(r, include_removed=include_removed), [repo],
          {"include_removed": inc}, setup={"config": {"parse_args": cm_args}})
    for name in ("ab", "AB", "zz"):
        A(f"Config.catalog_group {name}", "Config.catalog_group",
          lambda n: cfg.parse(*copy.deepcopy(cm_args)).catalog_group(n), [name],
          setup={"config": {"parse_args": cm_args}})
    for n, raw in [("in wildcard", {"domain": "example.com"}),
                   ("own name", {"domain": "example.com", "dashboard_host": "box.example.org"}),
                   ("deeper", {"domain": "example.com", "dashboard_host": "a.b.example.com"}),
                   ("same as domain", {"domain": "tinyguy.example.com", "dashboard_host": "tinyguy.example.com"}),
                   ("explicit in wildcard", {"domain": "example.com", "dashboard_host": "box.example.com"})]:
        A(f"Config properties: {n}", "Config.properties",
          lambda r: {p: getattr(cfg.parse(r), p) for p in PROPS["Config"]}, [raw])

    # ------------------------------------------------------------- replace_table / _toml_lines
    NEW = 'provider = "cloudflare"\n'
    rt = [
        ("absent", '# My machine\ndomain = "example.com"\n\n[upgrade]\nauto = true  # nightly\n', "dns", NEW),
        ("absent no trailing newline", 'domain = "example.com"', "dns", NEW),
        ("absent ends one newline", 'domain = "example.com"\n', "dns", NEW),
        ("absent ends two newlines", 'domain = "example.com"\n\n', "dns", NEW),
        ("empty file", "", "dns", NEW),
        ("body without newline", 'domain = "example.com"\n', "dns", 'provider = "gandi"'),
        ("present in the middle", 'domain = "example.com"\n\n# Who serves DNS\n[dns]  # see README\n# the old one:\n'
                                  'provider = "digitalocean"\n\n# Upgrades\n[upgrade]\nchannel = "main"\n', "dns", NEW),
        ("last table multiline", 'domain = "example.com"\n[[project]]\nname = "a"\nrepo = "o/a"\n[dns]\nprovider = "manual"\n'
                                 'caddy_module = "github.com/caddy-dns/desec@v1.1.0"\ncaddy_dns = """desec {\n[upgrade]\n'
                                 '  token {env.DESEC_TOKEN}\n}"""', "dns", NEW),
        ("no keys yet and arrays", 'domain = "x.org"\nlist = [\n  "[dns]",\n]\n[dns]\n# later\n[upgrade]\n', "dns", NEW),
        ("header no newline", 'domain = "x.org"\n[dns]', "dns", NEW),
        ("dotted key refused", 'dns.provider = "gandi"\n', "dns", NEW),
        ("inline table refused", 'dns = { provider = "gandi" }\n', "dns", NEW),
        ("twice refused", '[dns]\na = 1\n[dns]\nb = 2\n', "dns", NEW),
        ("quoted header", 'domain = "x.org"\n[ "dns" ]\nprovider = "gandi"\n', "dns", NEW),
        ("header with comment", '[agents] # the agents\ncodex = true\n\n[dns]\n', "agents", "agy = true\n"),
        ("keys separated by comments", '[agents]\ncodex = true\n# keep me\ngrok = true\n\n[reboot]\n', "agents",
         "agy = true\n"),
        ("table before array", '[plugins]\nsources = [\n "a",\n]\n[[project]]\nname = "a"\n', "plugins",
         'sources = []\non = []\n'),
        ("subtable kept", '[dns]\nprovider = "gandi"\n[dns.extra]\nx = 1\n', "dns", NEW),
        ("dotted key inside other table ok", '[upgrade]\ndns.x = 1\n', "dns", NEW),
        ("result invalid", 'domain = "x.org"\n[dns]\n', "dns", 'provider = \n'),
        ("result duplicates key", 'provider = "x"\n', "dns", NEW),
        ("literal strings and hashes", "a = 'x # y'\n[dns]\nprovider = 'a#b' # c\n[x]\n", "dns", NEW),
        ("escaped quote", 'a = "x \\" [dns]"\n[dns]\nprovider = "x"\n', "dns", NEW),
        ("multiline literal", "[dns]\ncaddy_dns = '''\n[x]\n'''\n[y]\n", "dns", NEW),
        ("inline table spanning lines", '[dns]\nx = { a = [\n1,\n2] }\n# after\n', "dns", NEW),
        ("reboot added", 'domain = "example.com"\n[agents]\ncodex = true\n', "reboot", cfg.reboot_toml(cfg.RebootConfig())),
        ("crlf", 'domain = "x.org"\r\n[dns]\r\nprovider = "gandi"\r\n', "dns", NEW),
    ]
    for n, text, name, body in rt:
        A(f"replace_table: {n}", "replace_table", cfg.replace_table, [text, name, body])
    for i, text in enumerate([
        '# c\n\nk = 1\n[t]\n[[a]]\nx = """\ny\n"""\nz = [\n1,\n]\n',
        "[ a . b ]  # c\n['q']\n[\"r s\"]\n",
        "s = 'it''s'\nt = \"a\\\"b\"\n",
        "x = {a = 1}\n y = 2\n",
        "a = ]]]\nb = [\n",
    ]):
        A(f"_toml_lines #{i + 1}", "_toml_lines", cfg._toml_lines, [text])

    # ------------------------------------------------------------- migrate_agents_text / strip_legacy_list_text
    for n, text in [
        ("no agents", 'domain = "example.com"\n'),
        ("no legacy keys", 'domain = "example.com"\n[agents]\nagy = true\n'),
        ("gemini on", '# box\ndomain = "example.com"\n\n[agents]\n# which agents\ncodex = true\ngemini = true\n'
                      'gemini_version = "0.9.0"\n\n[reboot]\nauto = false\n'),
        ("gemini off only", '[agents]\ngemini = false\n'),
        ("gemini_version only", '[agents]\ngemini_version = "x"\nclaude = false\n'),
        ("gemini and agy", '[agents]\ngemini = true\nagy = true\n'),
        ("bad toml", '[agents\n'),
        ("agents not a table", 'agents = 3\n'),
    ]:
        A(f"migrate_agents_text: {n}", "migrate_agents_text", cfg.migrate_agents_text, [text])
    for n, text in [
        ("none", 'domain = "example.com"\n[dns]\nprovider = "gandi"\n'),
        ("projects and workspaces", '# box\ndomain = "example.com"\n\n# the list\n[[project]]\nname = "a"\nrepo = "o/a"\n'
                                    '\n[[project]]\nname = "b"\nrepo = "o/b"\n[project.env]\nX = "1"\n\n'
                                    '[[ workspace ]]\nname = "ab"\nprojects = ["a", "b"]\n\n[dns]\nprovider = "gandi"\n'),
        ("multi-line values inside", '[[project]]\nname = "a"\nrepo = "o/a"\nbuild = """\n[dns]\n"""\n[upgrade]\nauto = true\n'),
        ("other array kept", '[[project]]\nname = "a"\n[[other]]\nx = 1\n'),
        ("inline project", 'project = [{name = "a", repo = "o/a"}]\n'),
        ("quoted array header", '[["project"]]\nname = "a"\n[x]\ny = 1\n'),
        ("bad toml", '[[project]\n'),
    ]:
        A(f"strip_legacy_list_text: {n}", "strip_legacy_list_text", cfg.strip_legacy_list_text, [text])

    # ------------------------------------------------------------- file cases
    tmpl = (ROOT / "config" / "TEMPLATE.toml.example").read_text()
    A("load: the template", "load", lambda: cfg.load(cfg.TEMPLATE_CONFIG),
      setup={"note": "path = <ROOT>/config/TEMPLATE.toml.example; its text is setup.text", "text": tmpl},
      args=[])
    cat_files = {
        "config.toml": 'domain = "example.com"\n[[project]]\nname = "site"\nrepo = "o/site"\nlabel = "Config site"\n'
                       '[[project]]\nname = "api"\nrepo = "o/api"\n[[workspace]]\nname = "pair"\nprojects = ["site", "api"]\n',
        "catalog.d/o__site.toml": 'repo = "o/site"\nlabel = "File site"\nadded = 5\n',
        "catalog.d/z.toml": 'repo = "o/zeta"\n',
        "catalog.d/ignored.txt": 'repo = "o/nope"\n',
        "catalog-groups.d/pair.toml": 'name = "pair"\nrepos = ["o/site"]\n',
        "other-groups/g.toml": 'name = "g"\nrepos = ["o/g"]\n',
    }
    file_case(rec, "load: explicit path reads only that file", "load", cfg.load, cat_files, [T("config.toml")])
    file_case(rec, "load: with catalog_d (groups beside it)", "load", cfg.load, cat_files, [T("config.toml")],
              {"catalog_d": T("catalog.d")})
    file_case(rec, "load: with catalog_d and catalog_groups_d", "load", cfg.load, cat_files, [T("config.toml")],
              {"catalog_d": T("catalog.d"), "catalog_groups_d": T("other-groups")})
    file_case(rec, "load: no path uses config_path and CATALOG_D", "load", cfg.load, cat_files, [],
              patch={"CATALOG_D": T("catalog.d"), "CATALOG_GROUPS_D": T("catalog-groups.d")},
              envs={"TINYGUY_CONFIG": T("config.toml")})
    file_case(rec, "load: missing catalog dirs", "load", cfg.load, {"config.toml": 'domain = "example.com"\n'},
              [T("config.toml")], {"catalog_d": T("nope.d")})
    file_case(rec, "load: missing file", "load", cfg.load, {}, [T("config.toml")])
    file_case(rec, "load: bad toml", "load", cfg.load, {"config.toml": 'domain = \n'}, [T("config.toml")])
    file_case(rec, "load: bad catalog file toml", "load", cfg.load,
              {"config.toml": 'domain = "example.com"\n', "catalog.d/x.toml": "repo = [\n"}, [T("config.toml")],
              {"catalog_d": T("catalog.d")})
    file_case(rec, "load: catalog file error names its file", "load", cfg.load,
              {"config.toml": 'domain = "example.com"\n', "catalog.d/x.toml": 'repo = "x"\n'}, [T("config.toml")],
              {"catalog_d": T("catalog.d")})
    file_case(rec, "load: project source is the file name", "load", cfg.load,
              {"cfg.toml": 'domain = "example.com"\n[[project]]\nname = "a"\nrepo = "o/a"\n_source = "kept"\n'
                           '[[project]]\nname = "b"\nrepo = "o/b"\n'}, [T("cfg.toml")])

    legacy = {
        "config.toml": 'domain = "example.com"\n[[project]]\nname = "a"\nrepo = "o/a"\n[[project]]\nname = "b"\nrepo = "o/b"\n'
                       '[[workspace]]\nname = "ab"\nprojects = ["a", "b"]\n',
        "projects.d/c.toml": 'name = "c"\nrepo = "o/c"\nadded_by = "pat@example.com"\n',
        "projects.d/d.toml": 'name = "d"\nrepo = "o/d"\nbranch = "dev"\n',
        "groups.d/cd.toml": 'name = "cd"\nprojects = ["c", "d"]\nadded_by = "pat@example.com"\n',
        "groups.d/gone.toml": 'name = "gone"\nprojects = ["x", "y"]\n',
        "groups.d/half.toml": 'name = "half"\nprojects = ["zz", "zz2"]\n',
    }
    ll = lambda *a, **k: (lambda r: {"projects": r[0], "workspaces": r[1]})(cfg.load_legacy(*a, **k))  # noqa: E731
    file_case(rec, "load_legacy: strict refuses a missing member", "load_legacy", ll, legacy, [T("config.toml")],
              {"projects_d": T("projects.d")})
    file_case(rec, "load_legacy: not strict", "load_legacy", ll, legacy, [T("config.toml")],
              {"projects_d": T("projects.d"), "strict": False})
    ok_legacy = {k: v for k, v in legacy.items() if k not in ("groups.d/gone.toml", "groups.d/half.toml")}
    file_case(rec, "load_legacy: strict ok", "load_legacy", ll, ok_legacy, [T("config.toml")],
              {"projects_d": T("projects.d")})
    file_case(rec, "load_legacy: explicit groups_d", "load_legacy", ll, ok_legacy, [T("config.toml")],
              {"projects_d": T("projects.d"), "groups_d": T("nope")})
    file_case(rec, "load_legacy: defaults PROJECTS_D GROUPS_D", "load_legacy", ll, ok_legacy, [T("config.toml")],
              patch={"PROJECTS_D": T("projects.d"), "GROUPS_D": T("groups.d")})
    file_case(rec, "load_legacy: duplicate name across file and dir", "load_legacy", ll,
              {**ok_legacy, "projects.d/a.toml": 'name = "a"\nrepo = "o/a2"\n'}, [T("config.toml")],
              {"projects_d": T("projects.d")})
    file_case(rec, "load_legacy: rest of file invalid", "load_legacy", ll,
              {"config.toml": 'domain = "x"\n'}, [T("config.toml")], {"projects_d": T("projects.d")})

    # config_path
    cp_patch = {"CONFIG_DIR": T("repo/config"), "DEFAULT_CONFIG": T("repo/config/projects.toml"),
                "TEMPLATE_CONFIG": T("repo/config/TEMPLATE.toml.example")}
    cp = lambda **k: cfg.config_path(**k)  # noqa: E731
    noenv = {"TINYGUY_CONFIG": None}
    file_case(rec, "config_path: TINYGUY_CONFIG wins", "config_path", cp, {}, [],
              {"machine_file": T("machine"), "machine_config": T("etc/config.toml")}, patch=cp_patch,
              envs={"TINYGUY_CONFIG": T("anything.toml")}, snapshot_after=False)
    file_case(rec, "config_path: machine config", "config_path", cp, {"etc/config.toml": "x"}, [],
              {"machine_file": T("machine"), "machine_config": T("etc/config.toml")}, patch=cp_patch, envs=noenv,
              snapshot_after=False)
    file_case(rec, "config_path: nothing at all", "config_path", cp, {}, [],
              {"machine_file": T("machine"), "machine_config": T("etc/config.toml")}, patch=cp_patch, envs=noenv,
              snapshot_after=False)
    file_case(rec, "config_path: empty machine file, default config", "config_path", cp,
              {"machine": "  \n", "repo/config/projects.toml": "x"}, [],
              {"machine_file": T("machine"), "machine_config": T("etc/config.toml")}, patch=cp_patch, envs=noenv,
              snapshot_after=False)
    file_case(rec, "config_path: machine named", "config_path", cp,
              {"machine": "box1\n", "repo/config/box1.toml": "x", "repo/config/projects.toml": "x"}, [],
              {"machine_file": T("machine"), "machine_config": T("etc/config.toml")}, patch=cp_patch, envs=noenv,
              snapshot_after=False)
    file_case(rec, "config_path: machine named but missing", "config_path", cp, {"machine": "box1"}, [],
              {"machine_file": T("machine"), "machine_config": T("etc/config.toml")}, patch=cp_patch, envs=noenv,
              snapshot_after=False)
    file_case(rec, "config_path: bad machine name", "config_path", cp, {"machine": "../etc/passwd"}, [],
              {"machine_file": T("machine"), "machine_config": T("etc/config.toml")}, patch=cp_patch, envs=noenv,
              snapshot_after=False)
    file_case(rec, "config_path: module defaults", "config_path", cp, {"etc/config.toml": "x"}, [], {},
              patch={**cp_patch, "MACHINE_CONFIG": T("etc/config.toml"), "MACHINE_FILE": T("machine")}, envs=noenv,
              snapshot_after=False)

    # write_file / config_lock
    file_case(rec, "write_file: new folder", "write_file", cfg.write_file, {}, [T("a/b/file.txt"), "hello\n"])
    file_case(rec, "write_file: replaces, mode 600", "write_file", cfg.write_file, {"f.txt": "old"},
              [T("f.txt"), "new"], {"mode": 0o600})

    def lock_once(p):
        with cfg.config_lock(p):
            return "held"
    file_case(rec, "config_lock: makes .config.lock beside the config", "config_lock", lock_once,
              {"etc/config.toml": 'domain = "example.com"\n'}, [T("etc/config.toml")])
    file_case(rec, "config_lock: makes the folder", "config_lock", lock_once, {}, [T("new/config.toml")])

    # legacy_list_missing
    llm_text = ('domain = "example.com"\n[[project]]\nname = "a"\nrepo = "O/A"\n[[project]]\nname = "b"\nrepo = "o/b"\n'
                '[[project]]\nname = "bad"\nrepo = "nope"\n[[project]]\nrepo = 3\n[[project]]\nname = "a2"\nrepo = "o/a"\n'
                '[[workspace]]\nname = "ab"\nprojects = ["a", "b"]\n[[workspace]]\nname = "cd"\n[[workspace]]\nprojects = []\n')
    file_case(rec, "legacy_list_missing: some missing", "legacy_list_missing",
              lambda t, a, b: cfg.legacy_list_missing(t, a, b),
              {"catalog.d/o__a.toml": 'repo = "o/a"\n', "catalog-groups.d/ab.toml": 'name = "ab"\nrepos = ["o/a"]\n'},
              [llm_text, T("catalog.d"), T("catalog-groups.d")], snapshot_after=False)
    file_case(rec, "legacy_list_missing: nothing there", "legacy_list_missing",
              lambda t, a, b: cfg.legacy_list_missing(t, a, b), {}, [llm_text, T("catalog.d"), T("catalog-groups.d")],
              snapshot_after=False)
    file_case(rec, "legacy_list_missing: no lists", "legacy_list_missing",
              lambda t, a, b: cfg.legacy_list_missing(t, a, b), {}, ['domain = "x.org"\nproject = 3\n', T("c"), T("g")],
              snapshot_after=False)

    # migrate_agents
    agents_cfg = ('# box\ndomain = "example.com"\n\n[agents]\n# which agents\ncodex = true\ngemini = true\n'
                  'gemini_version = "0.9.0"\n\n[reboot]\nauto = false\n')
    file_case(rec, "migrate_agents: no file", "migrate_agents", cfg.migrate_agents, {}, [T("config.toml")])
    file_case(rec, "migrate_agents: check", "migrate_agents", cfg.migrate_agents, {"config.toml": agents_cfg},
              [T("config.toml")], {"check": True})
    file_case(rec, "migrate_agents: check nothing to do", "migrate_agents", cfg.migrate_agents,
              {"config.toml": 'domain = "example.com"\n'}, [T("config.toml")], {"check": True})
    file_case(rec, "migrate_agents: renames", "migrate_agents", cfg.migrate_agents, {"config.toml": agents_cfg},
              [T("config.toml")])
    file_case(rec, "migrate_agents: nothing to do", "migrate_agents", cfg.migrate_agents,
              {"config.toml": 'domain = "example.com"\n[agents]\nagy = true\n'}, [T("config.toml")])
    file_case(rec, "migrate_agents: refused (gemini and agy)", "migrate_agents", cfg.migrate_agents,
              {"config.toml": '[agents]\ngemini = true\nagy = false\n'}, [T("config.toml")])
    file_case(rec, "migrate_agents: default path", "migrate_agents", cfg.migrate_agents, {"etc/config.toml": agents_cfg},
              [], patch={"MACHINE_CONFIG": T("etc/config.toml")})

    # migrate_catalog
    mc_cfg = ('# box\ndomain = "example.com"\n\n[[project]]\nname = "a"\nrepo = "o/a"\n\n[[workspace]]\nname = "ab"\n'
              'projects = ["a", "b"]\n[[project]]\nname = "b"\nrepo = "o/b"\n\n[dns]\nprovider = "gandi"\n')
    have = {"catalog.d/o__a.toml": 'repo = "o/a"\n', "catalog.d/o__b.toml": 'repo = "o/b"\n',
            "catalog-groups.d/ab.toml": 'name = "ab"\nrepos = ["o/a", "o/b"]\n'}
    mcargs = {"catalog_d": T("catalog.d"), "catalog_groups_d": T("catalog-groups.d")}
    file_case(rec, "migrate_catalog: no file", "migrate_catalog", cfg.migrate_catalog, {}, [T("config.toml")], mcargs)
    file_case(rec, "migrate_catalog: check, all in catalog", "migrate_catalog", cfg.migrate_catalog,
              {"config.toml": mc_cfg, **have}, [T("config.toml")], {**mcargs, "check": True})
    file_case(rec, "migrate_catalog: check, missing", "migrate_catalog", cfg.migrate_catalog,
              {"config.toml": mc_cfg, "catalog.d/o__a.toml": 'repo = "o/a"\n'}, [T("config.toml")],
              {**mcargs, "check": True})
    file_case(rec, "migrate_catalog: check, none", "migrate_catalog", cfg.migrate_catalog,
              {"config.toml": 'domain = "example.com"\n'}, [T("config.toml")], {**mcargs, "check": True})
    file_case(rec, "migrate_catalog: removes", "migrate_catalog", cfg.migrate_catalog,
              {"config.toml": mc_cfg, **have}, [T("config.toml")], mcargs)
    file_case(rec, "migrate_catalog: refused, missing", "migrate_catalog", cfg.migrate_catalog,
              {"config.toml": mc_cfg}, [T("config.toml")], mcargs)
    file_case(rec, "migrate_catalog: nothing to do", "migrate_catalog", cfg.migrate_catalog,
              {"config.toml": 'domain = "example.com"\n'}, [T("config.toml")], mcargs)
    file_case(rec, "migrate_catalog: default paths", "migrate_catalog", cfg.migrate_catalog,
              {"etc/config.toml": mc_cfg, **have}, [],
              patch={"MACHINE_CONFIG": T("etc/config.toml"), "CATALOG_D": T("catalog.d"),
                     "CATALOG_GROUPS_D": T("catalog-groups.d")})
    file_case(rec, "migrate_catalog: would read differently", "migrate_catalog", cfg.migrate_catalog,
              {"config.toml": 'project = [{name = "a", repo = "o/a"}]\n', **have}, [T("config.toml")], mcargs)

    # main
    def run_main(argv):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            try:
                code = cfg.main(argv)
            except SystemExit as e:
                code = {"SystemExit": e.code}
        return {"code": code, "stdout": out.getvalue(), "stderr": err.getvalue()}
    mp = {"MACHINE_CONFIG": T("etc/config.toml"), "CATALOG_D": T("catalog.d"), "CATALOG_GROUPS_D": T("catalog-groups.d")}
    for n, files, argv in [
        ("migrate-agents --check", {"etc/config.toml": agents_cfg}, ["migrate-agents", "--check"]),
        ("migrate-agents", {"etc/config.toml": agents_cfg}, ["migrate-agents"]),
        ("migrate-agents nothing", {"etc/config.toml": 'domain = "example.com"\n'}, ["migrate-agents"]),
        ("migrate-agents refused", {"etc/config.toml": '[agents]\ngemini = true\nagy = true\n'}, ["migrate-agents"]),
        ("migrate-catalog --check", {"etc/config.toml": mc_cfg}, ["migrate-catalog", "--check"]),
        ("migrate-catalog refused", {"etc/config.toml": mc_cfg}, ["migrate-catalog"]),
        ("migrate-catalog", {"etc/config.toml": mc_cfg, **have}, ["migrate-catalog"]),
        ("no file", {}, ["migrate-catalog"]),
        ("bad command", {}, ["migrate-everything"]),
        ("no command", {}, []),
    ]:
        file_case(rec, f"main: {n}", "main", run_main, files, [argv], patch=mp)
    return rec


# ====================================================================== version.py
def record_version() -> Recorder:
    rec = Recorder("tinyguy.version")
    A = rec.add
    for out in ["v0.3.0-0-gabc1234", "v0.3.0-3-gabc1234", "v0.3.0-3-gabc1234-dirty", "v0.3.0-0-gabc1234-dirty",
                "v1.0.0-12-g0123456789abcdef0123456789abcdef01234567", "v10.20.30-100-gdeadbee", "", "unreleased",
                "v0.3-0-gabc1234", "0.3.0-0-gabc1234", "v0.3.0-0-gABC1234", "v0.3.0-x-gabc1234", "v0.3.0-0-abc1234",
                "v0.3.0-0-gabc1234-modified", "v0.3.0-rc1-0-gabc1234", " v0.3.0-0-gabc1234", "v0.3.0-0-gabc1234\n",
                "v0.3.0-007-gabc1234", "abc1234"]:
        A(f"parse_describe {out!r}", "parse_describe", ver.parse_describe, [out])

    # current(): a throwaway git repository with fixed dates, so the hashes are fixed too.
    genv = {"GIT_AUTHOR_NAME": "Test", "GIT_AUTHOR_EMAIL": "test@example.com", "GIT_COMMITTER_NAME": "Test",
            "GIT_COMMITTER_EMAIL": "test@example.com", "GIT_AUTHOR_DATE": "2026-01-02T03:04:05Z",
            "GIT_COMMITTER_DATE": "2026-01-02T03:04:05Z", "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_CONFIG_SYSTEM": os.devnull, "GIT_CONFIG_NOSYSTEM": "1", "TZ": "UTC"}

    def git(d, *a):
        subprocess.run(["git", "-C", str(d), *a], check=True, capture_output=True, env={**os.environ, **genv})

    steps_doc = {
        "no git": [],
        "no tags": [["init", "-q", "-b", "main"], ["commit", "-q", "--allow-empty", "-m", "one"]],
        "exact tag": [["init", "-q", "-b", "main"], ["commit", "-q", "--allow-empty", "-m", "one"], ["tag", "v0.1.0"]],
        "two past tag": [["init", "-q", "-b", "main"], ["commit", "-q", "--allow-empty", "-m", "one"], ["tag", "v0.1.0"],
                         ["commit", "-q", "--allow-empty", "-m", "two"], ["commit", "-q", "--allow-empty", "-m", "three"]],
        "modified": [["init", "-q", "-b", "main"], ["add", "f.txt"], ["commit", "-q", "-m", "one"], ["tag", "v0.2.0"],
                     ["!write", "f.txt", "changed\n"]],
        "non-release tag ignored": [["init", "-q", "-b", "main"], ["commit", "-q", "--allow-empty", "-m", "one"],
                                    ["tag", "release-1"]],
        "newest of two tags": [["init", "-q", "-b", "main"], ["commit", "-q", "--allow-empty", "-m", "one"],
                               ["tag", "v0.1.0"], ["commit", "-q", "--allow-empty", "-m", "two"], ["tag", "v0.2.0"],
                               ["commit", "-q", "--allow-empty", "-m", "three"]],
    }
    for n, steps in steps_doc.items():
        def call(steps=steps):
            with tmpdir({"f.txt": "one\n"} if n == "modified" else {}) as d, env(**genv):
                for s in steps:
                    if s[0] == "!write":
                        (d / s[1]).write_text(s[2])
                    else:
                        git(d, *s)
                with patched(ver, ROOT=d):
                    return ver.current()
        A(f"current: {n}", "current", call,
          setup={"git_env": {k: v for k, v in genv.items() if not k.startswith("GIT_CONFIG")},
                 "files": {"f.txt": "one\n"} if n == "modified" else {},
                 "git_steps": steps, "patch": {"ROOT": "<TMP>"},
                 "note": "a fresh folder; each step is `git -C <TMP> <args>` (\"!write\" writes a file); commit hashes "
                         "are fixed by the dates and identity in git_env"})
    return rec


def main() -> int:
    c = record_config()
    c.write(HERE / "config.json", notes=(
        "Recorded by record.py from lib/tinyguy/config.py with python3.12 under tests/hermetic.py. "
        "See record.py's docstring for the conventions (<TMP>, <PROJECTS>, <HERMETIC>, <ROOT>, _props, args_types, "
        "setup.files/patch/env, tomllib_message)."))
    v = record_version()
    v.write(HERE / "version.json", notes="Recorded by record.py from lib/tinyguy/version.py with python3.12.")
    print(f"config: {len(c.cases)} cases, version: {len(v.cases)} cases")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
