#!/usr/bin/env python3.12
"""Records golden fixtures for lib/tinyguy/serve.py, render.py and errorlog.py, so the Go
port can be checked against what the Python does.

Run: python3.12 testdata/golden/serve-render/record.py   (from anywhere)

Hermetic: tests/hermetic.py points every TINYGUY_* path at a temporary folder; HOME is a
folder inside it; PATH holds no real programs (a case that needs `docker` or `doppler`
gets a fake one, see CONVENTIONS); the running account is "alice". Nothing touches root,
the network, the real home or real Docker/systemd/tmux.

Each output file: {"module", "conventions", "cases": [{name, fn, args, kwargs, setup?,
result | error, stdout?, stderr?, after?}]}.
"""

from __future__ import annotations

import base64
import contextlib
import io
import json
import os
import re
import shutil
import sys
from dataclasses import asdict, is_dataclass
from pathlib import Path

OUT = Path(__file__).resolve().parent
REPO = OUT.parents[2]
REAL_HOME = Path.home()
sys.path[:0] = [str(REPO / "tests"), str(REPO / "lib")]
import hermetic  # noqa: E402  (sets every TINYGUY_* path to a temporary folder)

TMP = hermetic.TMP
HOME = TMP / "home"
HOME.mkdir()
os.environ["HOME"] = str(HOME)
EMPTY_BIN = TMP / "emptybin"
EMPTY_BIN.mkdir()
FAKE_BIN = TMP / "fakebin"
FAKE_DOCKER = TMP / "fakedocker"
_keep = {k: v for k, v in os.environ.items() if k.startswith("TINYGUY_") or k == "HOME"}
os.environ.clear()                  # nothing of the real environment: only what's listed in CONVENTIONS["process"]
os.environ.update(_keep)
os.environ["PATH"] = str(EMPTY_BIN)
os.environ["USER"] = "alice"
BASE_ENV = dict(os.environ)

from tinyguy import config as cfg  # noqa: E402
from tinyguy import errorlog  # noqa: E402
from tinyguy import lists  # noqa: E402
from tinyguy import render  # noqa: E402
from tinyguy import serve  # noqa: E402

lists.me = lambda: "alice"          # the running account, whatever the real one is
MODULES = {"serve": serve, "render": render, "errorlog": errorlog}

# ------------------------------------------------------------------ normalizing

_REPL: list[tuple[str, str]] = []
for p, tag in ((HOME, "$HOME"), (TMP, "$TMP"), (REPO, "$REPO"), (REAL_HOME, "$REALHOME")):
    for s in {str(p), str(Path(p).resolve())}:
        _REPL.append((s, tag))
_REPL.sort(key=lambda x: -len(x[0]))


def norm_str(s: str) -> str:
    for a, b in _REPL:
        s = s.replace(a, b)
    return s


def enc(x):
    if is_dataclass(x) and not isinstance(x, type):
        return enc(asdict(x))
    if isinstance(x, Path):
        return norm_str(str(x))
    if isinstance(x, str):
        return norm_str(x)
    if isinstance(x, dict):
        return {norm_str(str(k)): enc(v) for k, v in x.items()}
    if isinstance(x, (list, tuple)):
        return [enc(v) for v in x]
    if isinstance(x, (set, frozenset)):
        return sorted(enc(v) for v in x)
    if isinstance(x, bytes):
        return {"$base64": base64.b64encode(x).decode()}
    return x


# ------------------------------------------------------------------ args and setup

COPY = HOME / "projects" / "web"


def expand(s: str) -> str:
    return s.replace("$COPY", str(COPY)).replace("$HOME", str(HOME)).replace("$TMP", str(TMP))


def workspace(w: dict) -> cfg.Workspace:
    return cfg.Workspace(w["name"], w.get("label", w["name"]),
                         [cfg.Project(m, f"owner/{m}", m) for m in w["members"]],
                         formerly=tuple(w.get("formerly", ())), catalog=w.get("catalog", ""))


def dec(x):
    if isinstance(x, dict):
        if "$path" in x:
            return Path(expand(x["$path"]))
        if "$recipe" in x:
            return serve.Recipe(**dec(x["$recipe"]))
        if "$entry" in x:
            return errorlog.Entry(**x["$entry"])
        if "$config" in x:
            return cfg.parse(dec(x["$config"]))
        if "$workspace" in x:
            return workspace(x["$workspace"])
        if "$environ" in x:
            return dict(os.environ)
        if "$str" in x:
            return expand(x["$str"])
        if "$tuple" in x:
            return tuple(dec(v) for v in x["$tuple"])
        return {k: dec(v) for k, v in x.items()}
    if isinstance(x, list):
        return [dec(v) for v in x]
    return x


def _write(path: Path, text: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(expand(text))


FAKE_DOCKER_SH = f"""#!/bin/sh
D={FAKE_DOCKER}
for a in "$@"; do
  case "$a" in
    config) /bin/cat "$D/config.json"; exit 0;;
    ps) /bin/cat "$D/ps.txt" 2>/dev/null; exit 0;;
    logs) if [ -f "$D/logs.err" ]; then /bin/cat "$D/logs.err" >&2; exit 1; fi; /bin/cat "$D/logs.txt" 2>/dev/null; exit 0;;
    info) exit "$(/bin/cat "$D/info.rc" 2>/dev/null || echo 0)";;
  esac
done
exit 1
"""


def materialize(setup: dict) -> None:
    global COPY
    shutil.rmtree(HOME, ignore_errors=True)
    HOME.mkdir()
    for d in (FAKE_BIN, FAKE_DOCKER, TMP / "lists", TMP / "seed", TMP / "out", TMP / "sources", TMP / "nosources"):
        shutil.rmtree(d, ignore_errors=True)
    os.environ.clear()
    os.environ.update(BASE_ENV)
    cfg.PROJECTS_DIR = HOME / "projects"
    COPY = HOME / "projects" / setup.get("copy", "web")
    if setup.get("copy_exists", True):
        COPY.mkdir(parents=True)
    for d in setup.get("dirs", []):
        (COPY / d).mkdir(parents=True, exist_ok=True)
    for d in setup.get("home_dirs", []):
        (HOME / d).mkdir(parents=True, exist_ok=True)
    for rel, text in setup.get("files", {}).items():
        _write(COPY / rel, text)
    for rel, text in setup.get("home_files", {}).items():
        _write(HOME / rel, text)
    for d in setup.get("tmp_dirs", []):
        (TMP / d).mkdir(parents=True, exist_ok=True)
    for rel, text in setup.get("tmp_files", {}).items():
        _write(TMP / rel, text)
    for rel in setup.get("exec", []):
        os.chmod(COPY / rel, 0o755)
    for rel, target in setup.get("symlinks", {}).items():
        (COPY / rel).parent.mkdir(parents=True, exist_ok=True)
        (COPY / rel).symlink_to(expand(target))
    for rel, target in setup.get("home_symlinks", {}).items():
        (HOME / rel).parent.mkdir(parents=True, exist_ok=True)
        (HOME / rel).symlink_to(expand(target))
    if "docker" in setup or "fake_bins" in setup:
        FAKE_BIN.mkdir()
        os.environ["PATH"] = str(FAKE_BIN)
    if "docker" in setup:
        FAKE_DOCKER.mkdir()
        dk = setup["docker"]
        (FAKE_BIN / "docker").write_text(FAKE_DOCKER_SH)
        os.chmod(FAKE_BIN / "docker", 0o755)
        if "config" in dk:
            (FAKE_DOCKER / "config.json").write_text(json.dumps(dk["config"]))
        if "ps" in dk:
            (FAKE_DOCKER / "ps.txt").write_text(expand(dk["ps"]))
        if "logs" in dk:
            (FAKE_DOCKER / "logs.txt").write_text(dk["logs"])
        if "logs_error" in dk:
            (FAKE_DOCKER / "logs.err").write_text(dk["logs_error"])
        (FAKE_DOCKER / "info.rc").write_text(str(dk.get("info_rc", 0)))
    for name, rc in setup.get("fake_bins", {}).items():
        (FAKE_BIN / name).write_text(f"#!/bin/sh\nexit {rc}\n")
        os.chmod(FAKE_BIN / name, 0o755)
    if "mark_errors_start" in setup:
        sd = serve.state_dir(HOME, COPY.name)
        sd.mkdir(parents=True, exist_ok=True)
        serve.mark_errors_start(COPY, serve.detect(COPY), sd)
        mark = json.loads((sd / serve.ERRORS_START).read_text())
        mark["started"] = setup["mark_errors_start"]["started"]
        (sd / serve.ERRORS_START).write_text(json.dumps(mark) + "\n")
    for rel, text in setup.get("append_after_mark", {}).items():
        with open(COPY / rel, "a") as fh:
            fh.write(text)
    if "config_file" in setup:
        _write(TMP / "case-config.toml", setup["config_file"])
        os.environ["TINYGUY_CONFIG"] = str(TMP / "case-config.toml")
    if "list" in setup:
        (TMP / "lists").mkdir(exist_ok=True)
        (TMP / "lists" / "alice.json").write_text(json.dumps(setup["list"]))
    for k, v in setup.get("env", {}).items():
        os.environ[k] = expand(v)


TIME_RE = re.compile(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}[+-]\d{4}")
STARTED_RE = re.compile(r'"started": \d+(?:\.\d+)?')


def snapshot(root: Path) -> dict:
    out = {}
    if not root.exists():
        return out
    for p in sorted(root.rglob("*")):
        rel = p.relative_to(root).as_posix()
        if p.is_symlink():
            out[rel] = {"link": norm_str(os.readlink(p))}
        elif p.is_dir():
            out[rel] = {"dir": True}
        else:
            text = TIME_RE.sub("$TIME", norm_str(p.read_text(errors="replace")))
            out[rel] = {"file": STARTED_RE.sub('"started": "$TIME"', text)}
    return out


# ------------------------------------------------------------------ running a case


def resolve(fn: str):
    mod, *rest = fn.split(".")
    obj = MODULES[mod]
    for part in rest:
        obj = getattr(obj, part)
    return obj


def run(case: dict) -> dict:
    setup = case.get("setup")
    materialize(setup or {})
    fn = resolve(case["fn"])
    args = dec(case.get("args", []))
    kwargs = dec(case.get("kwargs", {}))
    out, err = io.StringIO(), io.StringIO()
    rec = {k: case[k] for k in ("name", "fn", "args", "kwargs", "setup", "note") if k in case}
    rec.setdefault("args", [])
    rec.setdefault("kwargs", {})
    cwd = os.getcwd()
    try:
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            result = fn(*args, **kwargs)
        r = enc(result)
        if "redact" in case:
            for k in case["redact"]:
                if isinstance(r, dict) and r.get(k) is not None:
                    r[k] = "$TIME"
        rec["result"] = r
    except SystemExit as e:
        rec["error"] = {"type": "SystemExit", "code": e.code if isinstance(e.code, int) or e.code is None else 1,
                        "message": norm_str(str(e.code)) if e.code is not None else ""}
    except Exception as e:  # noqa: BLE001
        rec["error"] = {"type": type(e).__name__, "message": norm_str(str(e))}
    finally:
        os.chdir(cwd)
    if out.getvalue():
        rec["stdout"] = norm_str(out.getvalue())
    if err.getvalue():
        rec["stderr"] = norm_str(err.getvalue())
    if case.get("observe"):
        where = {"home": HOME, "copy": COPY, "state": serve.state_dir(HOME, COPY.name), "tmp-out": TMP / "out"}
        rec["after"] = {k: snapshot(where[k]) for k in case["observe"]}
    return rec


GROUPS: dict[str, dict] = {}


def C(group: str, name: str, fn: str, *args, setup=None, observe=None, redact=None, note=None, **kwargs):
    g = GROUPS.setdefault(group, {"cases": []})
    case = {"name": name, "fn": fn, "args": list(args), "kwargs": kwargs}
    if setup is not None:
        case["setup"] = setup
    if observe:
        case["observe"] = observe
    if redact:
        case["redact"] = redact
    if note:
        case["note"] = note
    base, n = name, 2
    while any(c["name"] == name for c in g["cases"]):     # the same label twice (a long value cut short)
        name, n = f"{base} [{n}]", n + 1
    case["name"] = name
    g["cases"].append(case)


def P(s: str) -> dict:
    return {"$path": s}


def R(**fields) -> dict:
    fields.setdefault("source", "test")
    return {"$recipe": fields}


# ================================================================== errorlog

E = "errorlog"
for t in ["2026-12-08T14:02:11Z", "2026-12-08 14:02:11", "2026-12-08T14:02:11.250Z", "2026-12-08T14:02:11,5",
          "2026-12-08T14:02:11+02:00", "2026-12-08T14:02:11-0530", "2026-12-08T14:02:11.123456789+00:00",
          "x 2026/12/08 14:02:11 y", "[08-Dec-2026 14:02:11 UTC] PHP Warning", "08-Foo-2026 14:02:11",
          "2026-13-40T25:61:61Z", "2026/02/30 01:02:03", "no time here", "", "1765202531",
          "2026-12-08T14:02:11 +01:00", "level=error 2026/12/08 14:02:11 then 2026-12-09T00:00:00Z"]:
    C(E, f"when {t!r}", "errorlog.when", t)
for t in ["2026-12-08T14:02:11Z message", "[2026-12-08 14:02:11.123] msg", "2026/12/08 14:02:11 [error] x",
          "[08-Dec-2026 14:02:11 UTC] PHP Fatal error: x", "08-Dec-2026 14:02:11 Europe/Berlin msg",
          "   2026-12-08T14:02:11+02:00   padded", "no leading time 2026-12-08T14:02:11Z", "[2026-12-08T14:02:11Z]x",
          "[08-Dec-2026 14:02:11] WARNING: [pool www] x"]:
    C(E, f"without_time {t!r}", "errorlog.without_time", t)
for v in ["error", "ERROR", " Err ", "severe", "critical", "crit", "alert", "fatal", "emergency", "emerg", "panic",
          "warning", "info", "", "50", "60", "49", "400", "499", "500", "550", "600", " 50 ", "-50", "5.0",
          50, 59, 60, 99, 100, 399, 400, 500, 30, 55.5, True, False, None, [50], {"x": 1}]:
    C(E, f"json_level {json.dumps(v)}", "errorlog.json_level", v)

DATA = REPO / "tests" / "data" / "errors"
for fname, fmt, stamped in [("php-fpm-docker.log", "php-fpm", True), ("php-fpm-slowlog.log", "php-fpm", False),
                            ("php_errors.log", "php-fpm", False), ("nginx.log", "nginx", True),
                            ("nginx.log", "nginx", False), ("app.jsonl", "json-lines", False),
                            ("plain.log", "plain", False)]:
    text = (DATA / fname).read_text()
    C(E, f"parse tests/data/errors/{fname} as {fmt}{' stamped' if stamped else ''}", "errorlog.parse", text, fmt,
      stamped=stamped)
    C(E, f"group tests/data/errors/{fname} as {fmt}{' stamped' if stamped else ''}", "errorlog.group",
      [[fname, fmt, [{"$entry": asdict(e)} for e in errorlog.parse(text, fmt, stamped)]]],
      note="args[0] entries are errorlog.parse's output for the same text")

PHP = [
    ("fatal with trace", "[08-Dec-2026 14:02:11 UTC] PHP Fatal error:  Uncaught Exception: boom in /app/x.php:3\n"
     "Stack trace:\n#0 {main}\n  thrown in /app/x.php on line 3\n"),
    ("parse error", "PHP Parse error:  syntax error, unexpected '}' in /app/a.php on line 9\n"),
    ("recoverable", "PHP Recoverable fatal error:  Object of class X could not be converted in /a.php on line 2\n"),
    ("warning", "[08-Dec-2026 14:02:11 Europe/Berlin] PHP Warning:  Undefined variable $x in /a.php on line 4\n"),
    ("notice ignored", "PHP Notice:  Undefined index: a in /a.php on line 1\nPHP Deprecated: x\n"),
    ("fpm master lines", "[08-Dec-2026 14:02:11] WARNING: [pool www] server reached pm.max_children setting (5)\n"
     "[08-Dec-2026 14:02:12] ERROR: unable to bind listening socket\n[08-Dec-2026 14:02:13] ALERT: oops\n"
     "[08-Dec-2026 14:02:14] EMERG: fatal\n[08-Dec-2026 14:02:15] NOTICE: ready to handle connections\n"),
    ("child killed", "[08-Dec-2026 14:02:11] WARNING: [pool www] child 8 exited on signal 9 (SIGKILL) after 1.0 seconds\n"
     "[08-Dec-2026 14:02:12] WARNING: [pool www] child 9, script '/a.php' (request: \"GET /a.php\") execution timed out (3.0 sec), terminating\n"),
    ("child said into stderr", "[08-Dec-2026 14:02:11] WARNING: [pool www] child 7 said into stderr: \"PHP Fatal error:  Uncaught Error: x in /a.php:2\"\n"
     "[08-Dec-2026 14:02:11] WARNING: [pool www] child 7 said into stderr: \"Stack trace:\"\n"
     "[08-Dec-2026 14:02:11] WARNING: [pool www] child 7 said into stderr: \"#0 {main}\" ...\n"
     "[08-Dec-2026 14:02:11] WARNING: [pool www] child 7 said into stdout: \"hello\"\n"),
    ("access log between", "PHP Fatal error:  x in /a.php:1\n172.18.0.1 -  08/Dec/2026:14:02:11 +0000 \"GET /index.php\" 500\n"
     "Stack trace:\n#0 {main}\n"),
    ("trace without error", "Stack trace:\n#0 {main}\n"),
    ("slowlog", "[08-Dec-2026 20:52:14]  [pool www] pid 7\nscript_filename = /var/www/html/slow.php\n"
     "[0x0000ffff8fc15150] usleep() /var/www/html/slow.php:3\n[0x0000ffff8fc150c0] main() /var/www/html/slow.php:9\n"
     "\nPHP Warning:  after slow in /a.php on line 1\n"),
    ("slowlog head only", "[08-Dec-2026 20:52:14]  [pool www] pid 7\nsomething else\n"),
    ("long trace capped", "PHP Fatal error:  deep\n" + "".join(f"#{i} /a.php(1): f()\n" for i in range(60))),
    ("blank and crlf", "\r\n\n   \nPHP Warning:  x\r\n"),
]
for label, text in PHP:
    C(E, f"parse php-fpm {label}", "errorlog.parse", text, "php-fpm")
NGINX = [
    ("levels", "2026/12/08 20:19:16 [error] 26#26: *5 open() failed\n2026/12/08 20:19:17 [crit] 1#1: crit thing\n"
     "2026/12/08 20:19:18 [alert] 1#1: alert thing\n2026/12/08 20:19:19 [emerg] 1#1: emerg thing\n"
     "2026/12/08 20:19:20 [warn] 1#1: warn ignored\n2026/12/08 20:19:21 [notice] 1#1: notice\n"),
    ("not at line start", "x 2026/12/08 20:19:16 [error] 26#26: no\n"),
    ("stamped", "2026-12-08T20:19:16.123456789Z 2026/12/08 20:19:16 [error] 26#26: *5 a\n"
     "2026-12-08T20:19:16.5Z plain\n"),
]
for label, text in NGINX:
    C(E, f"parse nginx {label}", "errorlog.parse", text, "nginx", stamped=label == "stamped")
JSONL = [
    ("pino", '{"level":50,"time":1765202531123,"msg":"db down","err":{"message":"ECONNREFUSED","stack":"Error: x\\n    at a\\n    at b"}}\n'
     '{"level":60,"time":1765202531,"msg":"fatal"}\n{"level":30,"msg":"info"}\n'),
    ("monolog", '[2026-12-08] {"message":"Q failed","level":400,"level_name":"ERROR","datetime":"2026-12-08T14:02:11.000000+00:00","context":{"exception":{"trace":["#0 a","#1 b"]}}}\n'
     '{"message":"crit","level":500}\n{"message":"warn","level":300}\n'),
    ("python logging", '{"levelname":"ERROR","message":"boom","asctime":"2026-12-08 14:02:11,123","exc_info":"Traceback (most recent call last):\\n  File x\\nValueError: y"}\n'),
    ("slog", '{"time":"2026-12-08T14:02:11.5+01:00","level":"ERROR","msg":"x","error":"disk full"}\n'),
    ("severity and error string", '{"severity":"CRITICAL","error":"only error"}\n{"severity":"error"}\n'),
    ("bad lines", 'not json\n{bad json}\n[1,2]\n"str"\n{"level":"error","message":"   ","msg":"fallback msg"}\n'),
    ("no message", '{"level":"fatal","code":7,"other":"' + "x" * 400 + '"}\n'),
    ("bool time and level", '{"level":true,"msg":"no"}\n{"level":"error","time":true,"ts":1765202531.25,"msg":"ts"}\n'),
    ("stack list and exception string", '{"level":"error","msg":"a","stack":["l1","l2",3]}\n{"level":"error","msg":"b","exception":"E\\nF"}\n'
     '{"level":"error","msg":"c","error":{"stack":"S1\\nS2","message":"m"}}\n'),
    ("level key order", '{"severity":"info","level":"error","msg":"level wins"}\n{"levelname":"error","severity":"info","msg":"severity wins"}\n'),
]
for label, text in JSONL:
    C(E, f"parse json-lines {label}", "errorlog.parse", text, "json-lines")
C(E, "parse json-lines stamped", "errorlog.parse",
  '2026-12-08T14:02:11.000000001Z {"level":"error","msg":"no own time"}\n2026-12-08T14:02:12Z {"level":"error","msg":"own","time":"2026-12-01T00:00:00Z"}\n',
  "json-lines", stamped=True)
PLAIN = [
    ("levels", "2026-12-08 14:02:11 ERROR something\n2026-12-08 14:02:12 FATAL bad\n2026-12-08 14:02:13 CRITICAL c\n"
     "x RuntimeException thrown\nERRORS plural no\nWARNING w\n"),
    ("java trace", "2026-12-08T14:02:11Z ERROR x\n\tat a.b(C.java:1)\nCaused by: y\n... 3 more\nnext line ends\n    indented after end\n"),
    ("python traceback alone", "Traceback (most recent call last):\n  File \"a.py\", line 1\nValueError: v\n"),
    ("traceback after error", "2026-12-08 14:02:11 ERROR job failed\nTraceback (most recent call last):\n  File \"a.py\", line 1\nKeyError: 'k'\n"),
    ("traceback no end", "Traceback (most recent call last):\n  File \"a.py\", line 1\n"),
    ("traceback stamped", "2026-12-08T10:00:00Z Traceback (most recent call last):\n2026-12-08T10:00:01Z   File x\n2026-12-08T10:00:02Z E: e\n"),
    ("long line", "ERROR " + "y" * 5000 + "\n"),
]
for label, text in PLAIN:
    C(E, f"parse plain {label}", "errorlog.parse", text, "plain", stamped=label == "traceback stamped")
C(E, "parse unknown format", "errorlog.parse", "x", "csv")
for m in ["Uncaught Exception at /app/index.php:3", "error in file.php(5) on line 12", "id 123 and 45.6 seconds",
          "uuid 123e4567-e89b-12d3-a456-426614174000 end", "addr 0xDEADbeef and deadbeef12 and abcdefab",
          "hash 1a2b3c4d5e6f", "  many   spaces\tand\nnewlines  ", "x" * 600 + " 1", "Main.java:12) at line 7",
          "no numbers here", "abcdefgh (all letters, 8) and 12345678", "v1.2.3 build 42", ""]:
    C(E, f"normalize {m[:60]!r}", "errorlog.normalize", m)
ent = lambda msg, lvl="error", t=None, d=None: {"$entry": {"message": msg, "level": lvl, "time": t, "detail": d or []}}  # noqa: E731
C(E, "group repeats and order", "errorlog.group",
  [["a.log", "plain", [ent("job 1 failed", t=100.0), ent("job 2 failed", "fatal", 200.0, ["d"]), ent("other", t=150.0)]],
   ["svc", "nginx", [ent("job 3 failed", t=300.0), ent("no time")]]])
C(E, "group none times keep last", "errorlog.group",
  [["a", "plain", [ent("x 1", t=5.0), ent("x 2"), ent("y")]]])
C(E, "group empty", "errorlog.group", [])
C(E, "group same time by sequence", "errorlog.group",
  [["a", "plain", [ent("first", t=1.0), ent("second", t=1.0), ent("third", t=1.0)]]])
C(E, "group caps at 200", "errorlog.group", [["a", "plain", [ent(f"m{chr(97 + i % 26)}{chr(97 + i // 26)}", t=float(i)) for i in range(230)]]])

# ================================================================== serve: the file

S = "serve-file"
C(S, "drop_other_hosts nested", "serve.drop_other_hosts",
  {"serve": {"command": "x", "x-toby-timeout": 5}, "x-top": {"a": 1},
   "errors": {"files": [{"path": "a", "x-tag": 1}, "b"]}, "plain": [1, 2]})
C(S, "drop_other_hosts with prefix", "serve.drop_other_hosts", {"x-a": 1, "b": {"x-c": 2}}, "root")
C(S, "drop_other_hosts empty", "serve.drop_other_hosts", {})
LOAD = {
    "empty": "",
    "minimal": "[serve]\ncommand = \"npm start\"\n",
    "spec 1": "spec = 1\n[serve]\ncommand = \"x\"\n",
    "spec 2": "spec = 2\n",
    "spec 0": "spec = 0\n",
    "spec true": "spec = true\n",
    "spec string": "spec = \"1\"\n",
    "spec float": "spec = 1.0\n",
    "unknown top": "foo = 1\nbar = 2\n",
    "x- top ignored": "x-other = 1\n[x-host]\na = 1\n[serve]\ncommand = \"x\"\nx-timeout = 3\n",
    "seed_files not table": "seed_files = [\"a\"]\n",
    "serve not table": "serve = 1\n",
    "links not table": "links = \"x\"\n",
    "env not table": "env = []\n",
    "options not table": "options = 3\n",
    "checks not table": "checks = 3\n",
    "errors not table": "errors = \"x\"\n",
    "secrets not table passes": "secrets = 3\n",
    "bad toml": "[serve\n",
    "bad toml duplicate": "a = 1\na = 2\n",
}
for label, text in LOAD.items():
    C(S, f"load_file {label}", "serve.load_file", text,
      note="TOML parser messages after \"doesn't parse: \" are Python tomllib's" if label.startswith("bad toml") else None)

PARSE = {
    "command": {"command": "npm run dev"},
    "command with dir": {"command": "x", "dir": "app"},
    "static": {"static": "public"},
    "static with dir": {"static": "dist/site", "dir": "web", "health": "/index.html"},
    "static with command": {"static": "public", "command": "x"},
    "static with kind compose": {"static": "public", "kind": "compose"},
    "static abs": {"static": "/srv"},
    "static parent": {"static": "../x"},
    "kind command no command": {"kind": "command"},
    "kind bad": {"kind": "docker"},
    "unknown keys": {"command": "x", "zzz": 1, "aaa": 2},
    "source not allowed": {"command": "x", "source": "y"},
    "links key not allowed": {"command": "x", "links": []},
    "string type": {"command": 3},
    "multi-line": {"command": "a\nb"},
    "list type": {"command": "x", "needs": "docker"},
    "list of non-strings": {"command": "x", "notes": [1]},
    "proxy_host not bool": {"command": "x", "proxy_host": "yes"},
    "proxy_host true": {"command": "x", "proxy_host": True},
    "dir abs": {"command": "x", "dir": "/abs"},
    "dir parent": {"command": "x", "dir": "a/../.."},
    "dir empty": {"command": "x", "dir": ""},
    "health ok": {"command": "x", "health": "/up?x=1"},
    "health no slash": {"command": "x", "health": "up"},
    "health space": {"command": "x", "health": "/a b"},
    "health too long": {"command": "x", "health": "/" + "a" * 201},
    "compose without copy": {"up": "docker compose up -d", "kind": "compose"},
    "compose with files": {"compose_files": ["docker/compose.yml"]},
    "compose files abs": {"compose_files": ["/etc/compose.yml"]},
    "scripts": {"up": "./up.sh", "compose_files": ["compose.yaml"]},
    "scripts no up": {"kind": "scripts", "compose_files": ["compose.yaml"]},
    "scripts down only": {"down": "./down", "compose_files": ["compose.yaml"]},
    "compose needs kept": {"compose_files": ["c.yml"], "needs": ["node", "docker"]},
    "prepare default command": {"command": "x", "prepare": "make"},
    "prepare default compose": {"compose_files": ["c.yml"], "prepare": "make"},
    "prepare_when missing ok": {"command": "x", "prepare": "make", "prepare_when": "missing:vendor/autoload.php"},
    "prepare_when missing abs": {"command": "x", "prepare_when": "missing:/x"},
    "prepare_when bad": {"command": "x", "prepare_when": "sometimes"},
    "prepare_when images": {"compose_files": ["c.yml"], "prepare": "build", "prepare_when": "images"},
    "needs unknown": {"command": "x", "needs": ["docker", "php", "ruby"]},
    "needs node prepare": {"command": "x", "needs": ["node"], "prepare": "npm ci", "dir": "src"},
    "doppler ok": {"command": "x", "doppler": ["proj/dev", "a.b_c-d/stg"]},
    "doppler bad": {"command": "x", "doppler": ["proj"]},
    "doppler already needed": {"command": "x", "doppler": ["p/c"], "needs": ["doppler"]},
    "everything": {"command": "x", "migrate": "m", "seed": "s", "reset": "r", "notes": ["n1"], "project_name": "p",
                   "site_service": "web", "health": "/h"},
}
for label, raw in PARSE.items():
    C(S, f"parse {label}", "serve.parse", raw)
C(S, "parse compose finds file in copy", "serve.parse", {"up": "docker compose up -d", "kind": "compose"}, P("$COPY"),
  setup={"files": {"compose.yml": "services: {}\n", "docker-compose.yml": "x"}})
C(S, "parse compose finds file in dir", "serve.parse", {"dir": "docker"}, P("$COPY"),
  setup={"files": {"docker/docker-compose.yaml": "x"}})
C(S, "parse compose dir missing", "serve.parse", {"dir": "nope"}, P("$COPY"), setup={})
C(S, "parse command with package.json", "serve.parse", {"command": "npm run dev"}, P("$COPY"),
  setup={"files": {"package.json": "{}"}})
C(S, "parse command with package.json and prepare", "serve.parse", {"command": "npm run dev", "prepare": "npm ci"}, P("$COPY"),
  setup={"files": {"package.json": "{}"}})

LINKS = {"none": None, "not table": ["/a"], "ok": {"/": "Home", "/admin": "  Admin panel  "},
         "no slash": {"admin": "x"}, "space": {"/a b": "x"}, "empty desc": {"/": "  "}, "newline desc": {"/": "a\nb"},
         "desc not string": {"/": 3}, "long desc": {"/": "d" * 200}}
for label, raw in LINKS.items():
    C(S, f"parse_links {label}", "serve.parse_links", raw)
ENVS = {"none": None, "not table": "x", "ok": {"APP_ENV": "local", "URL": "${SITE_URL}/api"},
        "bool and numbers": {"DEBUG": True, "OFF": False, "N": 3, "F": 1.5},
        "lowercase": {"app": "x"}, "reserved": {"PORT": "1"}, "reserved prefix": {"PORT_2": "1"},
        "compose prefix": {"COMPOSE_FILE": "x"}, "compose profiles": {"COMPOSE_PROFILES": "x"},
        "tinyguy prefix": {"TINYGUY_X": "1"}, "seed dir": {"SEED_DIR": "x"}, "errors url": {"ERRORS_URL": "x"},
        "list value": {"A": [1]}, "newline": {"A": "a\nb"}, "denied option still ok in env": {"NODE_OPTIONS": "--x"},
        "too long name": {"A" * 65: "x"}}
for label, raw in ENVS.items():
    C(S, f"parse_env {label}", "serve.parse_env", raw)
CHECKS = {
    "none": None,
    "ok": {"test": {"run": "./test", "required": True}, "lint": {"run": "npm run lint", "needs": "site",
                                                              "report": "out/junit.xml", "timeout": 60}},
    "bad name": {"Test": {"run": "x"}},
    "bad name unicode": {"tést": {"run": "x"}},
    "not table": {"test": "x"},
    "unknown key": {"t": {"run": "x", "zz": 1, "aa": 2}},
    "no run": {"t": {}},
    "run not string": {"t": {"run": 1}},
    "run multi-line": {"t": {"run": "a\nb"}},
    "run tab ok": {"t": {"run": "a\tb"}},
    "run u2028": {"t": {"run": "a b"}},
    "run blank": {"t": {"run": "   "}},
    "needs bad": {"t": {"run": "x", "needs": "docker"}},
    "needs none": {"t": {"run": "x", "needs": "none"}},
    "report abs": {"t": {"run": "x", "report": "/tmp/r.xml"}},
    "report not string": {"t": {"run": "x", "report": 1}},
    "report empty": {"t": {"run": "x", "report": ""}},
    "required not bool": {"t": {"run": "x", "required": "yes"}},
    "timeout bool": {"t": {"run": "x", "timeout": True}},
    "timeout zero": {"t": {"run": "x", "timeout": 0}},
    "timeout float": {"t": {"run": "x", "timeout": 1.5}},
    "timeout big": {"t": {"run": "x", "timeout": 99999}},
}
for label, raw in CHECKS.items():
    C(S, f"parse_checks {label}", "serve.parse_checks", raw)
SECRETS = [
    ("none", [None]), ("not table", [[1]]), ("ok", [{"API_KEY": "  The API key  ", "DB_PASSWORD": "p" * 400}]),
    ("lowercase", [{"api": "x"}]), ("denied", [{"NODE_OPTIONS": "x"}]), ("reserved", [{"HOME": "x"}]),
    ("compose profiles", [{"COMPOSE_PROFILES": "x"}]), ("allowed node env", [{"NODE_ENV": "x"}]),
    ("suffix denied", [{"HTTP_PROXY": "x"}]), ("desc empty", [{"A": " "}]), ("desc not string", [{"A": 1}]),
    ("desc control", [{"A": "a\x07b"}]), ("in env", [{"A": "x"}, {"A": "1"}]), ("in options", [{"A": "x"}, {}, {"A": {}}]),
    ("options not dict", [{"A": "x"}, None, ["A"]]),
]
for label, a in SECRETS:
    C(S, f"parse_secrets {label}", "serve.parse_secrets", *a)
for n in ["dump.sql.gz", "a", "_x", "-x", ".hidden", "a..b", "a/b", "", "A" * 255, "A" * 256, "ok-name_1.tar"]:
    C(S, f"seed_name_ok {n[:40]!r}", "serve.seed_name_ok", n)
SEEDF = {"none": None, "ok": {"dump.sql.gz": "  Database dump  ", "media.tar": "m" * 300},
         "bad name": {"../x": "d"}, "desc empty": {"a": ""}, "desc newline": {"a": "x\ny"}, "desc not str": {"a": 1}}
for label, raw in SEEDF.items():
    C(S, f"parse_seed_files {label}", "serve.parse_seed_files", raw)
ERRS = {
    "none": None,
    "files plain": {"files": ["storage/logs/laravel.log"]},
    "services with format": {"services": ["php", {"service": "nginx", "format": "nginx"}], "format": "php-fpm"},
    "mixed": {"files": [{"path": "log/app.jsonl", "format": "json-lines"}, "log/x.log"], "services": ["web"]},
    "unknown key": {"files": ["a"], "zz": 1},
    "bad default format": {"files": ["a"], "format": "csv"},
    "files not list": {"files": "a"},
    "entry unknown keys": {"files": [{"path": "a", "service": "b"}]},
    "entry no name": {"files": [{"format": "plain"}]},
    "entry empty name": {"services": [""]},
    "entry not string": {"files": [3]},
    "entry bad format": {"services": [{"service": "a", "format": "xml"}]},
    "file abs": {"files": ["/var/log/x"]},
    "file parent": {"files": ["../x"]},
    "file newline": {"files": ["a\nb"]},
    "service bad name": {"services": ["-web"]},
    "service too long": {"services": ["a" * 65]},
    "empty": {},
    "only format": {"format": "nginx"},
}
for label, raw in ERRS.items():
    C(S, f"parse_errors {label}", "serve.parse_errors", raw)
for p in ["a", "a/b", "./a", "", "/a", "a/../b", "..", "a/..b", "a/.."]:
    C(S, f"_rel_ok {p!r}", "serve._rel_ok", p)

TOML = {
    "command minimal": dict(kind="command", command="npm run dev", implied=["kind"]),
    "command with everything": dict(kind="command", command="x", dir="app", prepare="npm ci",
                                    prepare_when="missing:app/node_modules", migrate="m", seed="s", reset="r",
                                    proxy_host=True, doppler=["p/c"], health="/up", env={"A": "1"},
                                    secrets={"K": "the key — ünïcode"}, links=[["/", "Home"], ["/a", "A"]],
                                    checks=[{"name": "test", "run": "./t", "needs": "site", "report": "r.xml",
                                             "required": True, "timeout": 30},
                                            {"name": "lint", "run": "l", "needs": "none", "report": "",
                                             "required": False, "timeout": 0}],
                                    seed_files=[["dump.sql", "Dump"]],
                                    errors=[{"file": "a.log", "format": "plain"}, {"service": "web", "format": "nginx"},
                                            {"file": "b.jsonl", "format": "json-lines"}]),
    "static implied": dict(kind="command", static="public", command="python3 -m http.server", implied=["kind", "command"]),
    "compose implied": dict(kind="compose", up="docker compose up -d", down="docker compose down",
                            compose_files=["compose.yml"], implied=["kind", "compose_files"], site_service="web"),
    "dir dot skipped": dict(kind="compose", dir=".", compose_files=["c.yml"], up="u", down="d"),
    "only services errors": dict(kind="command", command="x", errors=[{"service": "web", "format": "plain"}]),
}
for label, fields in TOML.items():
    C(S, f"Recipe.to_toml {label}", "serve.Recipe.to_toml", R(**fields))

# ================================================================== serve: detect, rules, describe

D = "serve-detect"
TG = ".tinyguy.toml"
DETECT = {
    "empty folder": {},
    "rule 3 top level": {"files": {"compose.yaml": "services: {}\n"}},
    "rule 3 compose name order": {"files": {"docker-compose.yml": "x", "compose.yml": "x"}},
    "rule 3 docker folder": {"files": {"docker/docker-compose.yml": "x", "docker/migrate": "#!/bin/sh\n"}},
    "rule 3 with install and migrate": {"files": {"compose.yaml": "x", "install.sh": "", "migrate.sh": ""}},
    "rule 3 install beats migrate names": {"files": {"compose.yaml": "x", "install": "", "install.sh": "", "migrate": "",
                                                     "migrate.sh": ""}},
    "rule 3 composer": {"files": {"compose.yaml": "x", "composer.json": "{}"}},
    "rule 3 composer in src with script": {"files": {"docker/compose.yaml": "x", "src/composer.json": "{}",
                                                     "docker/composer": "#!/bin/sh\n"}},
    "rule 3 composer in src docker image": {"files": {"docker/compose.yaml": "x", "src/composer.json": "{}"}},
    "rule 2 top level": {"files": {"compose.yaml": "x", "up.sh": "#!/bin/sh\ndocker compose -p shop up -d\n",
                                   "down.sh": "docker compose down\n", "migrate.sh": ""}},
    "rule 2 up without down": {"files": {"compose.yml": "x", "up": "docker compose up -d\n"}},
    "rule 2 doppler": {"files": {"compose.yaml": "x", "up.sh": "doppler run --project shop --config dev -- \\\n  docker compose up -d\n",
                                 "down.sh": "doppler run -p shop -c stg -- docker compose down\n"}},
    "rule 2 docker folder scripts": {"files": {"docker/compose.yaml": "x", "docker/up.sh": "./lib/start\n",
                                               "docker/lib/start": "doppler secrets download --project api --config prd\n",
                                               "docker/lib/notes.txt": "doppler run --project no --config no\n",
                                               "docker/install.sh": ""},
                                     "exec": ["docker/lib/start"]},
    "rule 2 project from COMPOSE_PROJECT_NAME": {"files": {"compose.yaml": "x", "up.sh": "export COMPOSE_PROJECT_NAME=fixed\ndocker compose up -d\n"}},
    "rule 4 npm": {"files": {"package.json": json.dumps({"scripts": {"dev": "vite"}})}},
    "rule 4 npm ci": {"files": {"package.json": json.dumps({"scripts": {"dev": "vite"}}), "package-lock.json": "{}"}},
    "rule 4 yarn next": {"files": {"package.json": json.dumps({"scripts": {"dev": "next dev"}, "dependencies": {"next": "1"}}),
                                   "yarn.lock": ""}},
    "rule 4 pnpm dev dependency next": {"files": {"package.json": json.dumps({"scripts": {"dev": "x"}, "devDependencies": {"next": "1"}}),
                                                  "pnpm-lock.yaml": "", "yarn.lock": ""}},
    "rule 4 src": {"files": {"src/package.json": json.dumps({"scripts": {"dev": "x"}})}},
    "rule 4 no dev script": {"files": {"package.json": json.dumps({"scripts": {"start": "x"}})}},
    "rule 4 bad json": {"files": {"package.json": "{"}},
    "rule 4 not object": {"files": {"package.json": "[1]"}},
    "rule 4 scripts null": {"files": {"package.json": json.dumps({"scripts": None})}},
    "compose beats package.json": {"files": {"compose.yaml": "x", "package.json": json.dumps({"scripts": {"dev": "x"}})}},
    "file command": {"files": {TG: "[serve]\ncommand = \"bin/dev\"\nhealth = \"/up\"\n"}},
    "file refused": {"files": {TG: "[serve]\ncomand = \"x\"\n"}},
    "file refused top level": {"files": {TG: "nope = 1\n"}},
    "file refused spec": {"files": {TG: "spec = 9\n"}},
    "file refused links": {"files": {TG: "[links]\nadmin = \"x\"\n"}},
    "file refused env": {"files": {TG: "[env]\nPATH = \"x\"\n"}},
    "file refused checks": {"files": {TG: "[checks.T]\nrun = \"x\"\n"}},
    "file refused secrets": {"files": {TG: "[secrets]\nGIT_TOKEN = \"x\"\n"}},
    "file refused seed_files": {"files": {TG: "[seed_files]\n\"../x\" = \"d\"\n"}},
    "file refused errors": {"files": {TG: "[errors]\n"}},
    "file refused ignored kept": {"files": {TG: "x-a = 1\nbad = 2\n"}},
    "file only extras with rule 3": {"files": {TG: "[serve]\nhealth = \"/health\"\nnotes = [\"n\"]\nseed = \"./seed\"\nreset = \"./reset\"\n",
                                               "compose.yaml": "x"}},
    "file only extras no rule": {"files": {TG: "[serve]\nhealth = \"/health\"\n"}},
    "file extras refused": {"files": {TG: "[serve]\nhealth = \"nope\"\n", "compose.yaml": "x"}},
    "file no serve with links": {"files": {TG: "[links]\n\"/\" = \"Home\"\n", "compose.yaml": "x"}},
    "file compose implied": {"files": {TG: "[serve]\nsite_service = \"web\"\nproject_name = \"legacy\"\n", "compose.yml": "x"}},
    "file compose none found": {"files": {TG: "[serve]\nsite_service = \"web\"\n"}},
    "file full": {"files": {TG: """spec = 1
x-toby = { a = 1 }

[serve]
command = "npm run dev -- --port $PORT"
prepare = "npm ci"
proxy_host = true
health = "/"
x-timeout = 5

[env]
API_URL = "${SITE_URL}/api"
DEBUG = true

[links]
"/" = "Home"
"/admin" = "Admin"

[checks.test]
run = "npm test"
required = true
report = "junit.xml"

[checks.e2e]
run = "npx playwright test"
needs = "site"
timeout = 5000

[secrets]
STRIPE_KEY = "Stripe test key"

[options.FEATURE_X]
label = "Feature X"
default = false

[seed_files]
"dump.sql.gz" = "Database dump"

[errors]
files = ["storage/logs/app.log", { path = "logs/app.jsonl", format = "json-lines", x-tag = 1 }]
services = [{ service = "nginx", format = "nginx" }]
""", "package.json": "{}"}},
}
for label, setup in DETECT.items():
    C(D, f"detect {label}", "serve.detect", P("$COPY"), setup=setup)
for label in ("empty folder", "rule 3 top level", "file refused", "file only extras no rule"):
    C(D, f"from_file {label}", "serve.from_file", P("$COPY"), setup=DETECT[label])
for label in ("empty folder", "rule 3 top level", "rule 2 top level", "rule 4 yarn next", "file full", "file refused",
              "file compose implied"):
    C(D, f"describe {label} (no docker)", "serve.describe", P("$COPY"), setup=DETECT[label],
      note="no docker on PATH: compose_services gives {}")
COMPOSE_CONFIG = {"services": {
    "web": {"ports": [{"target": 80, "published": "8080"}, "443/tcp"], "container_name": "shop-web"},
    "db": {"ports": ["5432"], "container_name": "shop-db"},
    "worker": {},
    "mail": {"ports": ["127.0.0.1:1025:1025", "8025:8025/tcp"]}},
    "networks": {"default": {}, "shared": {"external": True, "name": "proxy-net"}, "other": {"external": True},
                 "none": None}}
C(D, "describe compose with fake docker", "serve.describe", P("$COPY"),
  setup={"files": {"compose.yaml": "x"}, "docker": {"config": COMPOSE_CONFIG}})
C(D, "describe compose shared project", "serve.describe", P("$COPY"),
  setup={"files": {"compose.yaml": "x", "up.sh": "docker compose --project-name shop up -d\n"},
         "docker": {"config": COMPOSE_CONFIG}})
C(D, "describe seeded", "serve.describe", P("$COPY"),
  setup={"files": {TG: "[serve]\ncommand = \"x\"\nseed = \"./seed\"\n[seed_files]\n\"a.sql\" = \"A\"\n",
                   ".git/config": "[remote \"origin\"]\n\turl = git@example.com:Owner/Shop.git\n"},
         "home_files": {".config/tinyguy/serve/web/seeded": "seed 2026-12-08T00:00:00+0000\n"}})
C(D, "compose_services fake docker", "serve.compose_services", P("$COPY"),
  R(kind="compose", compose_files=["compose.yaml"]), setup={"files": {"compose.yaml": "x"}, "docker": {"config": COMPOSE_CONFIG}})
C(D, "compose_services no files", "serve.compose_services", P("$COPY"), R(kind="compose"), setup={})
C(D, "compose_services no docker", "serve.compose_services", P("$COPY"), R(kind="compose", compose_files=["c.yml"]), setup={})
C(D, "compose_services empty output", "serve.compose_services", P("$COPY"),
  R(kind="compose", compose_files=["c.yml"]), setup={"docker": {"config": {}}})

FIXED = [
    ("literal in up", R(kind="scripts", up="docker compose -p shop up -d", down="docker compose down"), {}),
    ("literal in down", R(kind="scripts", up="./up", down="docker-compose --project-name=shop2 down"), {}),
    ("in up script", R(kind="scripts", up="./bin/up.sh --fast", down="docker compose down"),
     {"files": {"bin/up.sh": "COMPOSE_PROJECT_NAME='named'\n"}}),
    ("in up script with dir", R(kind="scripts", dir="docker", up="bash up.sh", down="docker compose down"),
     {"files": {"docker/up.sh": "docker compose -pdirname up\n"}}),
    ("script symlink ignored", R(kind="scripts", up="./up.sh", down="x"), {"files": {"real.sh": "docker compose -p no up\n"},
                                                                          "symlinks": {"up.sh": "real.sh"}}),
    ("rule 2 project_name", R(kind="scripts", up="./up", down="./down", project_name="ruled", source="rule 2: up"), {}),
    ("file project_name unused", R(kind="compose", up="docker compose up -d", down="d", project_name="mine",
                                   source=".tinyguy.toml"), {}),
    ("variable name", R(kind="scripts", up="docker compose -p ${NAME:-x} up", down="d"), {}),
    ("bad quoting", R(kind="scripts", up="docker compose -p 'unterminated up", down="d"), {}),
    ("none", R(kind="compose", up="docker compose up -d", down="docker compose down"), {}),
]
for label, r, setup in FIXED:
    C(D, f"fixed_project {label}", "serve.fixed_project", P("$COPY"), r, setup=setup)

OPTS = {
    "no file": {},
    "refused file": {TG: "bad = 1\n"},
    "none declared": {TG: "[serve]\ncommand = \"x\"\n"},
    "good": {TG: """[options.FEATURE]
label = "Feature"
default = true
help = "Turns it on"
restart = "web"
[options.MODE]
choices = ["a", "b"]
default = "b"
[options.NAME]
[options.NUM]
default = 3
[options.NODE_ENV]
type = "choice"
choices = ["development", "production"]
[options.COMPOSE_PROFILES]
type = "text"
"""},
    "errors": {TG: """[options.lower]
[options.PATH]
[options.NODE_OPTIONS]
[options.A]
zz = 1
[options.B]
type = "number"
[options.C]
label = 3
help = 4
[options.D]
choices = "a"
[options.E]
type = "choice"
[options.F]
default = []
[options.G]
type = "bool"
default = "maybe"
[options.H]
restart = "bad name!"
[options.I]
choices = ["x"]
default = "y"
[options.OK]
default = "fine"
"""},
    "not table entry": {TG: "[options]\nX = 1\n"},
    "long label": {TG: "[options.L]\nlabel = \"" + "l" * 200 + "\"\nhelp = \"" + "h" * 400 + "\"\n"},
}
for label, files in OPTS.items():
    C(D, f"declared_options {label}", "serve.declared_options", P("$COPY"), setup={"files": files})

# ================================================================== serve: names and small pure functions

N = "serve-names"
for text in ["doppler run --project shop --config dev -- x", "doppler run -p a -c b", "doppler run --project=a --config=b",
             "doppler secrets download --project a --no-file --format env --config b",
             "doppler run \\\n  --project a \\\n  --config b -- cmd", "docker run --project a --config b",
             "doppler run --project a --config b; doppler run --project a --config b; doppler run -p c -c d",
             "doppler run --config b --project a", "nothing here", ""]:
    C(N, f"doppler_refs {text[:50]!r}", "serve.doppler_refs", text)
for text in ["docker compose -p shop up -d", "docker compose --project-name shop up", "docker compose --project-name=shop up",
             "docker compose -pshop up", "docker compose -p=shop up", "docker-compose -p old up",
             "/usr/bin/docker-compose -p abs up", "docker compose -f a.yml -p after up",
             "docker compose --file a.yml --profile x -p after2 up", "docker compose run -p 8080:80 web",
             "docker compose --ansi never -p x up", "docker compose --verbose -p x up", "COMPOSE_PROJECT_NAME=lit docker compose up",
             "export COMPOSE_PROJECT_NAME=\"quoted\"", "COMPOSE_PROJECT_NAME=${X:-y} docker compose up",
             "COMPOSE_PROJECT_NAME=-bad", "docker compose -p ${NAME} up", "docker compose -p", "echo 'unbalanced",
             "docker compose \\\n  -p cont up", "# docker compose -p comment up", "docker compose up -d", "docker -p x compose",
             "FOO=1 COMPOSE_PROJECT_NAME=second", "x;COMPOSE_PROJECT_NAME=semi", "docker compose -p 'a b' up", ""]:
    C(N, f"script_project {text[:60]!r}", "serve.script_project", text)
for n in ["web", "web-PROJ-116", "__x", "-a", "Über.copy", "a.b_c", "!!!", ""]:
    C(N, f"copy_project {n!r}", "serve.copy_project", n)
for n, acct in [("web", "alice"), ("web-PROJ-116", "bob"), ("Web.Site_2", "alice"), ("---", "alice"), ("", "a"),
                ("web-proj-116-remove-the-old-checkout-flow-and-replace-it-entirely", "alice"),
                ("x" * 70, "bob"), ("a-" * 40, "longaccountname")]:
    C(N, f"host_label {n[:40]!r} {acct}", "serve.host_label", n, acct)
REMOTES = {
    "ssh": "[core]\n\tbare = false\n[remote \"origin\"]\n\turl = git@example.com:Owner/Repo.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n",
    "https": "[remote \"origin\"]\n\turl = https://example.com/owner/repo\n",
    "https slash": "[remote \"origin\"]\n\turl = https://example.com/owner/repo.name/\n",
    "upstream only": "[remote \"upstream\"]\n\turl = https://example.com/a/b\n",
    "origin after other": "[remote \"upstream\"]\n\turl = https://example.com/a/b\n[remote \"origin\"]\n\turl=https://example.com/c/d.git\n",
    "no url": "[remote \"origin\"]\n\tfetch = x\n[branch \"main\"]\n\turl = y\n",
    "local path": "[remote \"origin\"]\n\turl = /srv/repo\n",
}
for label, text in REMOTES.items():
    C(N, f"repo_of {label}", "serve.repo_of", P("$COPY"), setup={"files": {".git/config": text}})
C(N, "repo_of no git", "serve.repo_of", P("$COPY"), setup={})
for label, text in {"branch": "ref: refs/heads/feature/x\n", "detached": "0123abcd\n", "other ref": "ref: refs/tags/v1\n"}.items():
    C(N, f"read_branch {label}", "serve.read_branch", P("$COPY"), setup={"files": {".git/HEAD": text}})
C(N, "read_branch none", "serve.read_branch", P("$COPY"), setup={})
for n in ["web", "web-PROJ-116", "a.b c", "--x--", "ünï"]:
    C(N, f"copy_key {n!r}", "serve.copy_key", n)
for text in ["A=1\nB = two \n#C=3\nD\nE==x\n=v\n", "", "X=1\r\nY=2", " #A=1\n"]:
    C(N, f"_kv {text[:30]!r}", "serve._kv", text)
for v, env in [("${SITE_URL}/api", {"SITE_URL": "https://web-alice.example.com"}), ("${MISSING}x", {}),
               ("$PORT ${PORT}", {"PORT": "20000"}), ("${1BAD} ${a_b}", {"a_b": "ok"}), ("${A}${A}", {"A": "z"}),
               ("no vars", {})]:
    C(N, f"expand {v!r}", "serve.expand", v, env)
NAMES = ["APP_ENV", "A", "a", "1A", "PATH", "PORT", "PORT_1", "SITE_URL", "COMPOSE_FILE", "COMPOSE_PROFILES", "TINYGUY_X",
         "NODE_ENV", "NODE_OPTIONS", "LD_PRELOAD", "PYTHONSTARTUP", "MY_OPTS", "JAVA_TOOL_OPTIONS", "HTTP_PROXY", "MY_PROXY",
         "PIP_INDEX_URL", "COPY_WEB_URL", "LANG", "LANGUAGE", "LC_ALL", "GOPROXY", "GOFLAGS", "EDITOR", "ERRORS_URL",
         "SEED_DIR", "DOPPLER_TOKEN", "NPM_REGISTRY", "MY_PATH", "MY_HOOK", "A" * 64, "A" * 65, "FEATURE_X", "SSLKEYLOGFILE",
         "NO_PROXY", "NO_PROXYX", "GODEBUG", "X-Y"]
for n in NAMES:
    C(N, f"option_name_ok {n[:20]}", "serve.option_name_ok", n)
    C(N, f"env_name_ok {n[:20]}", "serve.env_name_ok", n)
    C(N, f"option_allowed {n[:20]}", "serve.option_allowed", n)
for v in ["", "ok value", "a" * 500, "a" * 501, "tab\there", "nl\nx", "del\x7f", "nel\x85", "ls ", "ünïcode ✓"]:
    C(N, f"option_value_ok {v[:20]!r} len {len(v)}", "serve.option_value_ok", v)
for v in ["", "x", "a" * 4096, "a" * 4097, "nl\nx", "cr\rx", "ps "]:
    C(N, f"secret_value_ok {v[:20]!r} len {len(v)}", "serve.secret_value_ok", v)
DECL = {"A": {"default": "1"}, "B": {"default": ""}}
C(N, "effective_options levels", "serve.effective_options", DECL,
  [["repository", {"A": "2", "X": "free"}], ["branch", None], ["copy", {"A": "3", "B": "b"}]])
C(N, "effective_options none", "serve.effective_options", {}, [])
C(N, "effective_options defaults only", "serve.effective_options", DECL, [["repository", {}]])
C(N, "state_dir", "serve.state_dir", P("$HOME"), "web")
C(N, "state_dir empty name", "serve.state_dir", P("$HOME"), "")
C(N, "seed_dir", "serve.seed_dir", "Owner/Shop.Site")
C(N, "doppler_token_file", "serve.doppler_token_file", P("$HOME"), "owner/repo")
C(N, "doppler_token present", "serve.doppler_token", P("$HOME"), "owner/repo",
  setup={"home_files": {".config/tinyguy/doppler/owner__repo.token": "  dp.st.example \n"}})
C(N, "doppler_token missing", "serve.doppler_token", P("$HOME"), "owner/repo", setup={})
for uid, start in [(1001, 100000), (1000, 165536), (33, 200000)]:
    C(N, f"acl_spec {uid} {start}", "serve.acl_spec", uid, start)
C(N, "subuid_start not found", "serve.subuid_start", "nobody-here-xyz",
  note="reads the real /etc/subuid; absent on the recording machine, so None")
SVC = {"web": {"container": "", "targets": [3000]}, "nginx": {"container": "x", "targets": [443, 80]},
       "db": {"container": "", "targets": [5432]}, "worker": {"container": "", "targets": []}}
for pinned in ["", "db", "worker", "missing"]:
    C(N, f"site_service pinned {pinned!r}", "serve.site_service", SVC, pinned)
C(N, "site_service no 80 first by name", "serve.site_service",
  {"z": {"container": "", "targets": [1]}, "b": {"container": "", "targets": [2]}, "a": {"container": "", "targets": []}})
C(N, "site_service none", "serve.site_service", {})
C(N, "port_plan site first", "serve.port_plan", SVC, "web", 20000)
C(N, "port_plan unknown site", "serve.port_plan", SVC, "nope", 20010)
C(N, "port_plan capped at 10", "serve.port_plan",
  {"a": {"container": "", "targets": list(range(1, 8))}, "b": {"container": "", "targets": list(range(10, 16))}}, "b", 0)
PLAN = [["nginx", 443, 20000], ["nginx", 80, 20001], ["db", 5432, 20002]]
C(N, "override_yaml with names", "serve.override_yaml", PLAN,
  {"nginx": {"container": "shop-nginx"}, "db": {"container": ""}, "cache": {"container": "shop-cache"}})
C(N, "override_yaml no reset", "serve.override_yaml", PLAN,
  {"nginx": {"container": "shop-nginx"}, "cache": {"container": "shop-cache"}}, reset_names=False)
C(N, "override_yaml plan only", "serve.override_yaml", PLAN)
C(N, "override_yaml empty", "serve.override_yaml", [])
C(N, "shared_project_warning", "serve.shared_project_warning", "shop", "the up command, docker compose -p shop up")
SR = R(kind="command", command="x", seed_files=[["a.sql", "Database"], ["b.tar", "Media"]])
C(N, "missing_seed_files no SEED_DIR", "serve.missing_seed_files", SR, {})
C(N, "missing_seed_files some", "serve.missing_seed_files", SR, {"SEED_DIR": "$TMP/seed/o__r"},
  setup={"tmp_files": {"seed/o__r/a.sql": "x"}}, note="SEED_DIR value: $TMP expanded by the test before calling")
C(N, "missing_seed_message", "serve.missing_seed_message", SR, ["a.sql", "b.tar"])
for t in [None, 0, 5, 1800, 3600, 3601, 99999]:
    C(N, f"check_timeout {t}", "serve.check_timeout", {"timeout": t} if t is not None else {})
CHK = [{"name": "test", "run": "./test", "needs": "none", "report": "", "required": True, "timeout": 0},
       {"name": "e2e", "run": "npx playwright test", "needs": "site", "report": "junit.xml", "required": True, "timeout": 0},
       {"name": "lint", "run": "npm run lint", "needs": "none", "report": "", "required": False, "timeout": 10},
       {"name": "smoke", "run": "curl $SITE_URL", "needs": "site", "report": "", "required": False, "timeout": 0}]
C(N, "checks_summary", "serve.checks_summary", CHK)
C(N, "checks_summary empty", "serve.checks_summary", [])
C(N, "checks_prompt top folder", "serve.checks_prompt", "web", R(kind="command", command="x", checks=CHK))
C(N, "checks_prompt dir none required", "serve.checks_prompt", "web-2",
  R(kind="command", command="x", dir="app", checks=CHK[2:]))
C(N, "checks_prompt none", "serve.checks_prompt", "web", R(kind="command", command="x"))
ERRL = [{"file": "storage/logs/app.log", "format": "plain"}, {"service": "nginx", "format": "nginx"}]
C(N, "errors_prompt", "serve.errors_prompt", "web", R(kind="compose", errors=ERRL))
C(N, "errors_prompt none", "serve.errors_prompt", "web", R(kind="compose"))
RES = {"copy": "web", "declared": True, "read_bytes": 2097152, "since": 1765200000.0, "sources": ["a.log", "service nginx"],
       "count": 3, "groups": [{"source": "a.log", "format": "plain", "count": 2, "first_seen": 1765200001.0,
                               "message": "ERROR x", "level": "error", "last_seen": 1765200100.5, "detail": ["  at a", "  at b"]},
                              {"source": "service nginx", "format": "nginx", "count": 1, "first_seen": None,
                               "message": "boom", "level": "fatal", "last_seen": None, "detail": []}],
       "notes": ["service db: couldn't be read (x)"]}
C(N, "errors_text full", "serve.errors_text", RES)
C(N, "errors_text one no since", "serve.errors_text", {**RES, "since": None, "count": 1, "groups": [], "notes": []})
C(N, "errors_text not declared", "serve.errors_text", {**RES, "declared": False, "notes": [".tinyguy.toml: bad"]})
JUNIT = {
    "suites": """<?xml version="1.0"?>
<testsuites><testsuite name="s"><testcase name="ok" classname="A"/><testcase name="bad" classname="A">
<failure message=" expected 1 ">  trace here  </failure></testcase><testcase name="err"><error/></testcase>
<testcase name="skipped"><skipped/></testcase></testsuite></testsuites>""",
    "single suite ns": """<testsuite xmlns="urn:x"><testcase name="a"><failure message="m">t</failure></testcase></testsuite>""",
    "single testcase": """<testcase name="only"/>""",
    "wrong root": """<html><testcase name="x"/></html>""",
    "not xml": "not xml at all",
    "empty suites": "<testsuites/>",
}
for label, text in JUNIT.items():
    C(N, f"junit_cases {label}", "serve.junit_cases", P("$COPY/report.xml"), setup={"files": {"report.xml": text}},
      note="ParseError text after \"the report isn't JUnit XML (\" is Python expat's" if label == "not xml" else None)
C(N, "junit_cases missing", "serve.junit_cases", P("$COPY/report.xml"), setup={})
C(N, "junit_cases many failures capped", "serve.junit_cases", P("$COPY/r.xml"),
  setup={"files": {"r.xml": "<testsuite>" + "".join(f'<testcase name="t{i}"><failure message="{"m" * 600}">{"x" * 2500}</failure></testcase>'
                                                   for i in range(105)) + "</testsuite>"}})

# ================================================================== serve: per-copy state (as the person)

T = "serve-state"
SD = ".config/tinyguy/serve/web/"
FULL_TG = DETECT["file full"]["files"][TG]
C(T, "copy_env full", "serve.copy_env", P("$HOME"), "web", setup={
    "files": {TG: FULL_TG + "\n", ".git/config": REMOTES["ssh"]},
    "home_files": {SD + "ports.env": "PORT=20010\nPORT_1=20011\nSITE_URL=https://web-alice.example.com\nSITE_HOST=web-alice.example.com\n",
                   ".config/tinyguy/serve/api/ports.env": "PORT=20020\nSITE_URL=https://api-alice.example.com\n",
                   ".config/tinyguy/serve/web-PROJ-1/ports.env": "PORT=20030\n",
                   SD + "options.env": "FEATURE_X=true\nNODE_OPTIONS=--require x\nAPI_URL=overridden\nBAD=a\x07b\n",
                   SD + "secrets.env": "STRIPE_KEY=sk_test_example\nOTHER=undeclared\n"}})
C(T, "copy_env no file", "serve.copy_env", P("$HOME"), "web", setup={
    "home_files": {SD + "ports.env": "PORT=20010\n", SD + "options.env": "MY_FLAG=1\n"}})
C(T, "copy_env nothing", "serve.copy_env", P("$HOME"), "web", setup={"copy_exists": False})
C(T, "copy_env seed_files without origin", "serve.copy_env", P("$HOME"), "web",
  setup={"files": {TG: "[serve]\ncommand = \"x\"\n[seed_files]\n\"a\" = \"b\"\n[env]\nHOME_DIR = \"${HOME}/x\"\n"}})
C(T, "copy_env refused file", "serve.copy_env", P("$HOME"), "web",
  setup={"files": {TG: "bad = 1\n"}, "home_files": {SD + "ports.env": "PORT=1\n"}})
C(T, "secret_values", "serve.secret_values", P("$HOME"), "web", {"A": "x", "B": "y", "NODE_OPTIONS": "z", "E": "e"},
  setup={"home_files": {SD + "secrets.env": "A=1\nB=\nNODE_OPTIONS=x\nC=3\nE=" + "e" * 5000 + "\n"}})
C(T, "secret_values none", "serve.secret_values", P("$HOME"), "web", {"A": "x"}, setup={})
for label, text in {"ok": '["A", 3, "B"]', "not list": '{"A": 1}', "bad json": "[", "empty": ""}.items():
    C(T, f"doppler_names {label}", "serve.doppler_names", P("$HOME"), "web",
      setup={"home_files": {SD + "secrets.doppler": text}})
C(T, "seeded yes", "serve.seeded", P("$HOME"), "web", setup={"home_files": {SD + "seeded": "x"}})
C(T, "seeded no", "serve.seeded", P("$HOME"), "web", setup={})
C(T, "mark_seeded", "serve.mark_seeded", P("$HOME"), "web", "reset", setup={}, observe=["state"])
for label, text in {"ok": json.dumps({"run": {"started": 1.0}, "results": {"t": {"status": "passed"}}}),
                    "bad json": "{", "list": "[1]", "wrong types": json.dumps({"run": 3, "results": [1], "x": 1})}.items():
    C(T, f"read_checks {label}", "serve.read_checks", P("$HOME/" + SD), setup={"home_files": {SD + "checks.json": text}})
C(T, "read_checks missing", "serve.read_checks", P("$HOME/" + SD), setup={})
C(T, "checks_running no lock", "serve.checks_running", P("$HOME/" + SD), setup={})
C(T, "checks_running unlocked file", "serve.checks_running", P("$HOME/" + SD), setup={"home_files": {SD + "checks.lock": ""}})
CHECKS_TG = """[serve]
command = "x"
[checks.test]
run = "./test"
required = true
[checks.e2e]
run = "./e2e"
needs = "site"
required = true
timeout = 7200
[checks.lint]
run = "./lint"
timeout = 60
[checks.fresh]
run = "./fresh"
required = true
"""
CHECKS_JSON = json.dumps({"run": {"started": 100.0, "names": ["test", "e2e", "lint"], "current": "e2e", "finished": None,
                                  "stopped": False},
                          "results": {"test": {"status": "failed", "exit": 1, "finished": 110.0, "tail": "x"},
                                      "e2e": {"status": "running", "started": 111.0},
                                      "lint": {"status": "waiting"}, "gone": {"status": "passed"}}})
for brief in (False, True):
    C(T, f"checks_state brief={brief}", "serve.checks_state", P("$HOME"), "web", brief=brief,
      setup={"files": {TG: CHECKS_TG}, "home_files": {SD + "checks.json": CHECKS_JSON}})
C(T, "checks_state refused file", "serve.checks_state", P("$HOME"), "web", setup={"files": {TG: "[checks.Bad]\nrun = \"x\"\n"}})
C(T, "checks_state no results", "serve.checks_state", P("$HOME"), "web", setup={"files": {TG: CHECKS_TG}})
PNAME = [
    ("own", {"files": {"compose.yaml": "x"}}, R(kind="compose", up="docker compose up -d", down="docker compose down",
                                                  compose_files=["compose.yaml"]), "web-PROJ-7", None),
    ("fixed", {"files": {"compose.yaml": "x"}}, R(kind="scripts", up="docker compose -p shop up -d", down="d"), "web", None),
    ("kept file", {"home_files": {".config/tinyguy/serve/web/compose.project": "legacy_name\n"}},
     R(kind="compose", up="u", down="d"), "web", None),
    ("kept file invalid", {"home_files": {".config/tinyguy/serve/web/compose.project": "Bad Name\n"}},
     R(kind="compose", up="u", down="d"), "web", None),
    ("found by override", {"docker": {"ps": "oldproj\t/x/compose.yml,$HOME/.config/tinyguy/serve/web/compose.override.yml\n"
                                              "other\t/y/compose.yml\nweb\t$HOME/.config/tinyguy/serve/web/compose.override.yml\n"},
                           "home_dirs": [".config/tinyguy/serve/web"]},
     R(kind="compose", up="u", down="d"), "web", "env"),
    ("found earlier name", {"docker": {"ps": "zeta\t$HOME/.config/tinyguy/serve/web/compose.override.yml\n"
                                               "alpha\t$HOME/.config/tinyguy/serve/web/compose.override.yml\n"},
                            "home_dirs": [".config/tinyguy/serve/web"]},
     R(kind="compose", up="u", down="d"), "web", "env"),
    ("no docker with env", {}, R(kind="compose", up="u", down="d"), "web", "env"),
]
for label, setup, r, name, env in PNAME:
    args = [P("$HOME"), name, P("$COPY"), r] + ([{"$environ": True}] if env else [])
    C(T, f"project_name {label}", "serve.project_name", *args, setup={**setup, "copy": name},
      observe=["state"] if env else None,
      note=None)
ERR_TG = """[serve]
command = "x"
[errors]
files = ["logs/app.log", { path = "logs/app.jsonl", format = "json-lines" }, "logs/missing.log", "link.log"]
services = ["nginx"]
"""
APP_LOG = "2026-12-08 10:00:00 ERROR first failure 1\n2026-12-08 10:05:00 ERROR first failure 2\n"
JSON_LOG = '{"level":"error","msg":"json one","time":"2026-12-08T11:00:00Z"}\n'
C(T, "read_errors all", "serve.read_errors", P("$HOME"), "web",
  setup={"files": {TG: ERR_TG, "logs/app.log": APP_LOG, "logs/app.jsonl": JSON_LOG}, "symlinks": {"link.log": "/etc/hosts"}})
C(T, "read_errors not declared", "serve.read_errors", P("$HOME"), "web", setup={"files": {TG: "[serve]\ncommand = \"x\"\n"}})
C(T, "read_errors refused file", "serve.read_errors", P("$HOME"), "web", setup={"files": {TG: "[errors]\n"}})
C(T, "read_errors since start without mark", "serve.read_errors", P("$HOME"), "web", since_start=True,
  setup={"files": {TG: ERR_TG, "logs/app.log": APP_LOG}})
C(T, "read_errors since start", "serve.read_errors", P("$HOME"), "web", since_start=True,
  setup={"files": {TG: ERR_TG, "logs/app.log": APP_LOG, "logs/app.jsonl": JSON_LOG},
         "mark_errors_start": {"started": 1765200000.0},
         "append_after_mark": {"logs/app.log": "2026-12-08 12:00:00 ERROR after start 3\n"}},
  note="setup.mark_errors_start: serve.mark_errors_start ran after the files were written, then its time was set to "
       "started; append_after_mark: then this text was appended")
C(T, "read_errors compose services", "serve.read_errors", P("$HOME"), "web",
  setup={"files": {TG: "[errors]\nservices = [{ service = \"nginx\", format = \"nginx\" }, \"php\"]\n", "compose.yaml": "x"},
         "home_files": {SD + "ports.env": "PORT=20010\n"},
         "docker": {"ps": "", "logs": "2026-12-08T10:00:00.000000000Z 2026/12/08 10:00:00 [error] 1#1: *1 upstream gone\n"
                                      "2026-12-08T10:00:01.000000000Z 2026/12/08 10:00:01 [error] 1#1: *2 upstream gone\n"}},
  note="fake docker answers every `docker compose logs` with setup.docker.logs")
C(T, "read_errors compose logs fail", "serve.read_errors", P("$HOME"), "web",
  setup={"files": {TG: "[errors]\nservices = [\"php\"]\n", "compose.yaml": "x"},
         "home_files": {SD + "ports.env": "PORT=20010\n"},
         "docker": {"logs_error": "line one\nno such service: php\n"}})
C(T, "read_errors compose not started", "serve.read_errors", P("$HOME"), "web",
  setup={"files": {TG: "[errors]\nservices = [\"php\", \"web\"]\n", "compose.yaml": "x"}})
C(T, "read_errors services without compose", "serve.read_errors", P("$HOME"), "web",
  setup={"files": {TG: "[serve]\ncommand = \"x\"\n[errors]\nservices = [\"php\"]\n"}})
C(T, "error_count no mark", "serve.error_count", P("$HOME"), "web", setup={"files": {TG: ERR_TG}})
C(T, "error_count since start", "serve.error_count", P("$HOME"), "web",
  setup={"files": {TG: ERR_TG, "logs/app.log": APP_LOG}, "mark_errors_start": {"started": 1765200000.0},
         "append_after_mark": {"logs/app.log": "ERROR new one\nERROR new two\n"}})
C(T, "mark_errors_start", "serve.mark_errors_start", P("$COPY"), R(kind="command", errors=[{"file": "missing.log", "format": "plain"},
                                                                                           {"service": "x", "format": "plain"}]),
  P("$TMP/out"), setup={"tmp_dirs": ["out"]}, observe=["tmp-out"], note="the file's started time is the current time")
C(T, "_inside", "serve._inside", P("$COPY"), "a/b.log", setup={})
C(T, "_inside escapes", "serve._inside", P("$COPY"), "../x", setup={})
C(T, "_inside via link", "serve._inside", P("$COPY"), "l/x", setup={"symlinks": {"l": "/etc"}})
C(T, "_file_tail from start", "serve._file_tail", P("$COPY/a.log"), 6, setup={"files": {"a.log": "line1\nline2\nline3\n"}})
C(T, "_file_tail whole", "serve._file_tail", P("$COPY/a.log"), setup={"files": {"a.log": "line1\nline2\n"}})

# refusals of the runner's operations (they stop before running anything)
C(T, "start no copy", "serve.start", "web", setup={"copy_exists": False}, observe=["state"])
C(T, "start no ports", "serve.start", "web", setup={"files": {"compose.yaml": "x"}}, observe=["state"])
C(T, "start nothing to serve", "serve.start", "web", setup={"home_files": {SD + "ports.env": "PORT=20010\n"}}, observe=["state"])
C(T, "start missing seed files", "serve.start", "web",
  setup={"files": {TG: "[serve]\ncommand = \"x\"\n[seed_files]\n\"dump.sql\" = \"Database dump\"\n",
                   ".git/config": REMOTES["https"]}, "home_files": {SD + "ports.env": "PORT=20010\n"}}, observe=["state"])
C(T, "start missing secrets then docker not running", "serve.start", "web",
  setup={"files": {TG: "[serve]\nsite_service = \"web\"\n[secrets]\nA_KEY = \"a\"\nB_KEY = \"b\"\n", "compose.yaml": "x"},
         "home_files": {SD + "ports.env": "PORT=20010\n", SD + "secrets.env": "A_KEY=1\n"},
         "docker": {"info_rc": 1}}, observe=["state"])
C(T, "start node not installed", "serve.start", "web",
  setup={"files": {"package.json": json.dumps({"scripts": {"dev": "vite"}})},
         "home_files": {SD + "ports.env": "PORT=20010\n"}}, observe=["state"])
C(T, "start doppler not installed", "serve.start", "web",
  setup={"files": {TG: "[serve]\ncommand = \"x\"\ndoppler = [\"p/c\"]\n"},
         "home_files": {SD + "ports.env": "PORT=20010\n"}}, observe=["state"])
C(T, "start doppler no token", "serve.start", "web",
  setup={"files": {TG: "[serve]\ncommand = \"x\"\ndoppler = [\"p/c\"]\n"}, "fake_bins": {"doppler": 1},
         "home_files": {SD + "ports.env": "PORT=20010\n"}}, observe=["state"])
C(T, "start no site service", "serve.start", "web",
  setup={"files": {TG: "[serve]\nsite_service = \"app\"\n[errors]\nfiles = [\"x.log\"]\n", "compose.yaml": "x"},
         "home_files": {SD + "ports.env": "PORT=20010\n"},
         "docker": {"config": {"services": {"db": {"ports": ["5432"]}, "cache": {}}}}},
  observe=["state"], redact=None, note="state/errors.start holds the current time")
C(T, "start no site service none found", "serve.start", "web",
  setup={"files": {"compose.yaml": "x"}, "home_files": {SD + "ports.env": "PORT=20010\n"},
         "docker": {"config": {"services": {}}}}, observe=["state"])
C(T, "migrate none", "serve.migrate", "web", setup={"files": {"compose.yaml": "x"}})
C(T, "reset none", "serve.reset", "web", setup={"files": {"compose.yaml": "x"}})
C(T, "reset wait start failed", "serve.reset", "web", wait=True,
  setup={"files": {TG: "[serve]\ncommand = \"x\"\nreset = \"./reset\"\n"},
         "home_files": {SD + "start.state": "failed `./up` (exit 2)\n"}})
C(T, "reset no ports", "serve.reset", "web", setup={"files": {TG: "[serve]\ncommand = \"x\"\nreset = \"./reset\"\n"}})
C(T, "reset missing seed files", "serve.reset", "web",
  setup={"files": {TG: "[serve]\ncommand = \"x\"\nreset = \"./reset\"\n[seed_files]\n\"a.sql\" = \"A\"\n\"b.sql\" = \"B\"\n",
                   ".git/config": REMOTES["https"]},
         "home_files": {SD + "ports.env": "PORT=20010\n"}, "tmp_files": {"seed/owner__repo/a.sql": "x"}})
C(T, "stop not docker", "serve.stop", "web",
  setup={"files": {TG: "[serve]\ncommand = \"x\"\n"}, "home_files": {SD + "start.state": "ready\n"}}, observe=["state"])
C(T, "check no copy", "serve.check", "web", setup={})
C(T, "check refused file", "serve.check", "web", setup={"dirs": [".git"], "files": {TG: "[checks.X]\nrun = \"x\"\n"}})
C(T, "check no checks", "serve.check", "web", setup={"dirs": [".git"], "files": {TG: "[serve]\ncommand = \"x\"\n"}})
C(T, "check unknown names", "serve.check", "web", ["nope", "test", "zz"],
  setup={"dirs": [".git"], "files": {TG: CHECKS_TG}})
C(T, "wait_for_site not served", "serve.wait_for_site", "web", R(kind="none"), {})
C(T, "wait_for_site never started", "serve.wait_for_site", "web", R(kind="command", command="x"), {"PORT": ""})
C(T, "check_env command", "serve.check_env", P("$HOME"), "web", P("$COPY"), R(kind="command", command="x"),
  setup={"home_files": {SD + "ports.env": "PORT=20010\n", ".config/tinyguy/doppler/owner__repo.token": "tok\n"},
         "files": {".git/config": REMOTES["https"]}},
  note="result: the process environment (the case's PATH, HOME, USER and TINYGUY_* paths) plus copy_env")
C(T, "compose_env", "serve.compose_env", P("$HOME"), "web", P("$COPY"),
  R(kind="compose", compose_files=["compose.yaml", "docker/extra.yml"]),
  setup={"home_files": {SD + "ports.env": "PORT=20010\n", SD + "compose.override.yml": "x"}},
  note="result: the process environment plus copy_env, COMPOSE_FILE and COMPOSE_PROJECT_NAME")
C(T, "compose_env no ports", "serve.compose_env", P("$HOME"), "web", P("$COPY"), R(kind="compose", compose_files=["c.yml"]),
  setup={})

# the CLI
for label, argv, setup in [
    ("prompt checks and errors", ["prompt", "web"], {"files": {TG: CHECKS_TG + "[errors]\nfiles = [\"a.log\"]\n"}}),
    ("prompt no file", ["prompt", "web"], {"files": {"compose.yaml": "x"}}),
    ("prompt nothing", ["prompt", "web"], {"files": {TG: "[serve]\ncommand = \"x\"\n"}}),
    ("env", ["env", "web"], {"files": {TG: CHECKS_TG + "[env]\nAPP = \"${PORT}\"\n"},
                             "home_files": {SD + "ports.env": "PORT=20010\nSITE_URL=https://web-alice.example.com\n"}}),
    ("env empty", ["env", "web"], {}),
    ("describe by name", ["describe", "web"], {"files": {"package.json": json.dumps({"scripts": {"dev": "x"}})}}),
    ("describe by path", ["describe", "$COPY"], {"files": {TG: "[serve]\nstatic = \"public\"\n"}}),
    ("errors text", ["errors", "web"], {"files": {TG: ERR_TG, "logs/app.log": APP_LOG}}),
    ("errors json", ["errors", "web", "--json"], {"files": {TG: ERR_TG, "logs/app.log": APP_LOG}}),
    ("errors since start no mark", ["errors", "web", "--since-start"], {"files": {TG: ERR_TG}}),
    ("errors not declared", ["errors", "web"], {"files": {"compose.yaml": "x"}}),
    ("error-counts", ["error-counts", "web", "bad/name", "other"], {"files": {TG: ERR_TG}}),
    ("names refused", ["stop", "web", "extra"], {}),
    ("unknown op", ["explode", "web"], {}),
    ("no copy arg", ["describe"], {}),
]:
    C(T, f"main {label}", "serve.main", [{"$str": a} if "$" in a else a for a in argv], setup=setup)

# ================================================================== render

RD = "render"
BASE = {"domain": "example.com"}
CONFIGS = {
    "default dashboard": BASE,
    "dashboard in wildcard": {**BASE, "dashboard_host": "tinyguy.example.com"},
    "dashboard own name": {"domain": "tinyguy.example.com", "dashboard_host": "tinyguy.example.com"},
    "dashboard two levels": {**BASE, "dashboard_host": "a.b.example.com"},
    "dashboard other domain": {**BASE, "dashboard_host": "dash.example.org"},
}
for label, raw in CONFIGS.items():
    C(RD, f"dashboard_caddy {label}", "render.dashboard_caddy", {"$config": raw})
for prov in ["digitalocean", "cloudflare", "route53", "hetzner", "porkbun", "gandi"]:
    C(RD, f"tls_dns_caddy {prov}", "render.tls_dns_caddy", {"$config": {**BASE, "dns": {"provider": prov}}})
C(RD, "tls_dns_caddy custom module", "render.tls_dns_caddy",
  {"$config": {**BASE, "dns": {"caddy_module": "example.com/caddy-dns/custom@v1.0.0",
                               "caddy_dns": "desec {\n  token {env.DESEC_TOKEN}\n}"}}})
W2 = {"name": "both", "label": "Both", "members": ["app", "site"]}
C(RD, "workspace_settings new", "render.workspace_settings", {"$workspace": W2}, None)
C(RD, "workspace_settings keeps others", "render.workspace_settings", {"$workspace": W2},
  json.dumps({"model": "x", "permissions": {"allow": ["Bash"], "additionalDirectories": ["/old"]}}))
C(RD, "workspace_settings bad json", "render.workspace_settings", {"$workspace": W2}, "{nope")
C(RD, "workspace_settings not object", "render.workspace_settings", {"$workspace": W2}, "[1]")
C(RD, "workspace_settings empty string", "render.workspace_settings", {"$workspace": W2}, "")
C(RD, "sync fresh", "render.sync", {"$config": CONFIGS["dashboard own name"]}, P("$HOME/out/dashboard.caddy"),
  setup={}, observe=["home"])
C(RD, "sync unchanged", "render.sync", {"$config": BASE}, P("$HOME/out/dashboard.caddy"),
  setup={"home_files": {"out/dashboard.caddy": render.dashboard_caddy(cfg.parse(BASE)),
                        "out/tls-dns.caddy": render.tls_dns_caddy(cfg.parse(BASE))}}, observe=["home"])
C(RD, "sync tls file given", "render.sync", {"$config": BASE}, P("$HOME/out/d.caddy"), P("$HOME/elsewhere/t.caddy"),
  setup={"home_files": {"out/d.caddy": "old\n"}}, observe=["home"])
WS_SETUP = {"copy": "app", "files": {".git/HEAD": "ref: refs/heads/main\n"},
            "home_dirs": ["projects/site/.git"], "tmp_files": {"sources/both/CLAUDE.md": "# both\n",
                                                               "sources/both/notes.md": "n\n"}}
C(RD, "sync_workspace first", "render.sync_workspace", {"$workspace": W2}, P("$TMP/sources"), setup=WS_SETUP,
  observe=["home"], note="no systemctl or tmux on PATH: nothing is running")
C(RD, "sync_workspace already done", "render.sync_workspace", {"$workspace": W2}, P("$TMP/sources"), setup={
    "copy_exists": False, "home_dirs": ["projects/both/app", "projects/both/site"],
    "home_symlinks": {"projects/app": "both/app", "projects/site": "both/site", "projects/both/CLAUDE.md": "$TMP/sources/both/CLAUDE.md"},
    "home_files": {"projects/both/.claude/settings.json": json.dumps(
        {"permissions": {"additionalDirectories": ["$HOME/projects/app", "$HOME/projects/site"]}}, indent=2) + "\n"},
    "tmp_files": {"sources/both/CLAUDE.md": "# both\n"}}, observe=["home"])
C(RD, "sync_workspace renamed and real file kept", "render.sync_workspace",
  {"$workspace": {**W2, "formerly": ["old-both"], "catalog": "cat"}}, P("$TMP/sources"), setup={
      "copy_exists": False, "home_dirs": ["projects/old-both/app"], "home_files": {"projects/old-both/CLAUDE.md": "mine\n",
                                                                                   ".config/tinyguy/rc/app": ""},
      "home_symlinks": {"projects/app": "old-both/app"},
      "tmp_files": {"sources/cat/CLAUDE.md": "# cat\n", "sources/both/CLAUDE.md": "unused\n"}}, observe=["home"])
C(RD, "sync_workspace no sources", "render.sync_workspace", {"$workspace": W2}, P("$TMP/nosources"),
  setup={"copy_exists": False}, observe=["home"])
C(RD, "ungroup", "render.ungroup", "both", ["app", "site"], setup={
    "copy_exists": False, "home_dirs": ["projects/both/app", "projects/both/site"],
    "home_symlinks": {"projects/app": "both/app", "projects/both/CLAUDE.md": "/nowhere"},
    "home_files": {"projects/both/.claude/settings.json": "{}", "projects/site": "a real file\n",
                   ".config/tinyguy/rc/both": ""}}, observe=["home"])
C(RD, "ungroup with other files", "render.ungroup", "both", ["app"], setup={
    "copy_exists": False, "home_dirs": ["projects/both/app"],
    "home_files": {"projects/both/keep.txt": "x"}}, observe=["home"])
C(RD, "ungroup nothing there", "render.ungroup", "both", ["app"], setup={"copy_exists": False}, observe=["home"])

CONF_FILE = 'domain = "example.com"\ndashboard_host = "tinyguy.example.com"\n'
for label, argv, setup in [
    ("dns-providers", ["dns-providers"], {}),
    ("check", ["check"], {"config_file": CONF_FILE}),
    ("check legacy agents", ["check"], {"config_file": CONF_FILE + "[agents]\ngemini = true\n"}),
    ("path", ["path"], {"config_file": CONF_FILE}),
    ("domain", ["domain"], {"config_file": CONF_FILE}),
    ("dashboard-host", ["dashboard-host"], {"config_file": 'domain = "example.com"\n'}),
    ("users", ["users"], {"config_file": CONF_FILE + 'admin_account = "machine"\n'}),
    ("dashboard", ["dashboard"], {"config_file": 'domain = "tinyguy.example.com"\ndashboard_host = "tinyguy.example.com"\n'}),
    ("tls-dns", ["tls-dns"], {"config_file": CONF_FILE + '[dns]\nprovider = "cloudflare"\n'}),
    ("dns-provider", ["dns-provider"], {"config_file": CONF_FILE + '[dns]\nprovider = "porkbun"\n'}),
    ("dns-module", ["dns-module"], {"config_file": CONF_FILE + '[dns]\nprovider = "hetzner"\n'}),
    ("dns-module custom", ["dns-module"], {"config_file": CONF_FILE + '[dns]\ncaddy_module = "example.com/caddy-dns/custom@v1.0.0"\n'
                                                                       'caddy_dns = "desec {env.DESEC_TOKEN} {$OTHER:x} {env.DESEC_TOKEN}"\n'}),
    ("dns-env-file", ["dns-env-file"], {"config_file": CONF_FILE}),
    ("dns-env-vars", ["dns-env-vars"], {"config_file": CONF_FILE + '[dns]\nprovider = "route53"\n'}),
    ("dns-env-vars custom", ["dns-env-vars"], {"config_file": CONF_FILE + '[dns]\ncaddy_module = "example.com/caddy-dns/custom@v1.0.0"\n'
                                                                           'caddy_dns = "desec {env.DESEC_TOKEN} {$OTHER:x} {env.DESEC_TOKEN}"\n'}),
    ("sync", ["sync"], {"config_file": CONF_FILE}),
    ("bad config", ["domain"], {"config_file": "domain = \n"}),
    ("config refused", ["domain"], {"config_file": "nodomain = 1\n"}),
    ("workspace none", ["workspace", "nope"], {"config_file": CONF_FILE}),
    ("workspace no copies", ["workspace", "both"], {"config_file": CONF_FILE, "copy_exists": False,
                                                    "list": {"version": 1, "copies": [{"name": "app", "repo": "o/app"},
                                                                                      {"name": "site", "repo": "o/site"}],
                                                             "groups": [{"name": "both", "copies": ["app", "site"]}]}}),
    ("workspace bad list", ["workspace", "both"], {"config_file": CONF_FILE, "list": {"version": 9}}),
    ("groups empty", ["groups"], {"config_file": CONF_FILE}),
    ("groups", ["groups"], {"config_file": CONF_FILE, "copy": "app", "dirs": [".git"],
                            "list": {"version": 1, "copies": [{"name": "app", "repo": "o/app"}, {"name": "site", "repo": "o/site"},
                                                              {"name": "x", "repo": "o/x"}, {"name": "y", "repo": "o/y"}],
                                     "groups": [{"name": "both", "copies": ["app", "site"]},
                                                {"name": "nocopy", "copies": ["x", "y"]}]}}),
    ("workspace", ["workspace", "both"], {"config_file": CONF_FILE, "copy": "app", "dirs": [".git"],
                                          "list": {"version": 1, "copies": [{"name": "app", "repo": "o/app"},
                                                                            {"name": "site", "repo": "o/site"}],
                                                   "groups": [{"name": "both", "label": "Both", "copies": ["app", "site"]}]}}),
    ("ungroup", ["ungroup", "both", "app"], {"config_file": CONF_FILE, "copy_exists": False,
                                             "home_dirs": ["projects/both/app/.git"]}),
    ("unknown", ["explode"], {}),
]:
    C(RD, f"main {label}", "render.main", argv, setup=setup,
      observe=["home"] if label in ("sync", "ungroup", "workspace no copies", "groups", "workspace") else None,
      note="TOML parser message is Python tomllib's" if label == "bad config" else None)


# ================================================================== write

CONVENTIONS = {
    "args": "JSON values; {\"$environ\": true} is the process environment (a dict: CONVENTIONS.process, with PATH as setup makes it); {\"$str\": s} is s with $COPY, $HOME, $TMP expanded; {\"$path\": s} is a pathlib.Path (s with $COPY, $HOME, $TMP expanded); "
            "{\"$recipe\": fields} is serve.Recipe(**fields); {\"$entry\": fields} is errorlog.Entry(**fields); "
            "{\"$config\": raw} is config.parse(raw); {\"$workspace\": {name, label?, members: [copy names], formerly?, "
            "catalog?}} is a config.Workspace whose members are Project(name, 'owner/<name>', name)",
    "paths": "$HOME is the case's home folder (emptied before each case), $COPY is $HOME/projects/<setup.copy or 'web'> "
             "(created unless setup.copy_exists is false), $TMP the hermetic temporary folder (tests/hermetic.py sets every "
             "TINYGUY_* path under it: seed folder $TMP/seed, lists $TMP/lists), $REPO the repository; config.PROJECTS_DIR "
             "is $HOME/projects. Paths in results, messages and output are written with these names.",
    "setup": "files: {path under $COPY: text}; home_files / tmp_files: under $HOME / $TMP; dirs / home_dirs / tmp_dirs: folders; "
             "exec: files made executable; symlinks / home_symlinks: {path: target} ($COPY/$HOME/$TMP expanded in texts "
             "and targets); docker: a fake `docker` is the only program on PATH: `... config ...` prints setup.docker.config "
             "as JSON, `ps` prints .ps, `compose logs` prints .logs (or .logs_error on stderr, exit 1), `info` exits .info_rc "
             "(default 0); fake_bins: {name: exit code} programs on PATH; config_file: TINYGUY_CONFIG's text; list: the "
             "running account's list file ($TMP/lists/alice.json); env: extra environment. Without docker/fake_bins PATH "
             "holds no programs (no docker, systemctl, tmux, setfacl, bash, node, doppler).",
    "process": "the process environment is only HOME, PATH, USER=alice and tests/hermetic.py's TINYGUY_* paths "
               "(plus setup.env / TINYGUY_CONFIG); the running account is alice.",
    "results": "result: the return value JSON-encoded (dataclasses as dicts, tuples as lists, Paths as strings, sets "
               "sorted); error: the exception's type and str(); SystemExit: its code and message; stdout/stderr: what "
               "was printed; after: the folder trees named by observe (home=$HOME, state=the copy's state folder, "
               "tmp-out=$TMP/out), each {relative path: {dir} | {file: text} | {link: target}}, with "
               "YYYY-MM-DDTHH:MM:SS+zzzz times and the number after \"started\": (errors.start) written $TIME.",
}
MODULE_FOR = {"errorlog": "lib/tinyguy/errorlog.py", "serve-file": "lib/tinyguy/serve.py (the .tinyguy.toml file)",
              "serve-detect": "lib/tinyguy/serve.py (detect, the rules, describe, options)",
              "serve-names": "lib/tinyguy/serve.py (names, small pure functions, prompts)",
              "serve-state": "lib/tinyguy/serve.py (a copy's state, errors, the runner's refusals, the CLI)",
              "render": "lib/tinyguy/render.py"}

total = 0
for group, g in GROUPS.items():
    cases = [run(c) for c in g["cases"]]
    total += len(cases)
    doc = {"module": MODULE_FOR[group], "conventions": CONVENTIONS, "cases": cases}
    text = json.dumps(doc, indent=1, ensure_ascii=False) + "\n"
    if "$REALHOME" in text:
        for c in cases:
            if "$REALHOME" in json.dumps(c, ensure_ascii=False):
                print("LEAK", c["name"], json.dumps(c)[:3000], file=sys.__stdout__)
        raise SystemExit(f"{group}: the real home leaked")
    (OUT / f"{group}.json").write_text(text)
    print(f"{group}.json: {len(cases)} cases", file=sys.__stdout__)
print(f"total: {total}", file=sys.__stdout__)
