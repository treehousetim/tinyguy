"""Records golden fixtures of lib/tinyguy/upgrade.py, reboot.py and cleanup.py, for the Go port.

Run with python3.12 from anywhere:

    python3.12 testdata/golden/upgrade-reboot-cleanup/record.py

It imports the code from this checkout's lib/ after tests/hermetic.py (every TINYGUY_* path in
a temporary folder), sets TZ=UTC, and never runs anything as root, on the network, or with
the real Docker/systemd: commands that would change the machine are faked (see "fakes" in
each JSON file). Temporary paths in results are replaced with placeholders:
    <root>       the case's own temporary folder (a fake machine's root, a copy's home, ...)
    <hermetic>   tests/hermetic.py's temporary folder (the TINYGUY_* files)
    <time>       a wall-clock timestamp that can't be fixed
Bytes are written as {"base64": "..."}; tuples as lists; dataclasses as objects.
"""
from __future__ import annotations

import base64
import contextlib
import dataclasses
import datetime as dt
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.error
from pathlib import Path
from unittest import mock

os.environ["TZ"] = "UTC"
time.tzset()

HERE = Path(__file__).resolve().parent
GO = HERE.parents[2]
sys.path.insert(0, str(GO / "lib"))
sys.path.insert(0, str(GO / "tests"))
import hermetic  # noqa: E402

from tinyguy import cleanup  # noqa: E402
from tinyguy import config as cfg  # noqa: E402
from tinyguy import reboot as rb  # noqa: E402
from tinyguy import serve as srv  # noqa: E402
from tinyguy import upgrade as up  # noqa: E402

GIT_ENV = {"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t",
           "GIT_COMMITTER_EMAIL": "t@example.com", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null",
           "GIT_AUTHOR_DATE": "2026-01-02T03:04:05Z", "GIT_COMMITTER_DATE": "2026-01-02T03:04:05Z"}
os.environ.update(GIT_ENV)

BASE = Path(tempfile.mkdtemp(prefix="golden-urc-"))


# ------------------------------------------------------------------ encoding
SUBS: list[tuple[str, str]] = []


def _sub(s: str) -> str:
    for a, b in SUBS:
        s = s.replace(a, b)
    return s


def enc(x):
    if isinstance(x, bool) or x is None or isinstance(x, (int, float)):
        return x
    if isinstance(x, str):
        return _sub(x)
    if isinstance(x, bytes):
        return {"base64": base64.b64encode(x).decode()}
    if isinstance(x, Path):
        return _sub(str(x))
    if isinstance(x, (dt.datetime, dt.date)):
        return x.isoformat()
    if dataclasses.is_dataclass(x) and not isinstance(x, type):
        return {f.name: enc(getattr(x, f.name)) for f in dataclasses.fields(x)}
    if isinstance(x, dict):
        return {str(enc(k)) if not isinstance(k, str) else _sub(k): enc(v) for k, v in x.items()}
    if isinstance(x, (set, frozenset)):
        return sorted(enc(v) for v in x)
    if isinstance(x, (list, tuple)):
        return [enc(v) for v in x]
    return repr(x)


@contextlib.contextmanager
def substituting(*pairs):
    """Replace these paths (and their resolved forms) in what is recorded."""
    added = []
    for path, label in pairs:
        for p in {str(path), os.path.realpath(str(path))}:
            added.append((p, label))
    added.sort(key=lambda t: -len(t[0]))
    SUBS[:0] = added
    try:
        yield
    finally:
        del SUBS[:len(added)]


SUBS.extend(sorted({(str(hermetic.TMP), "<hermetic>"), (os.path.realpath(hermetic.TMP), "<hermetic>"),
                    (str(GO), "<repo>"), (os.path.realpath(GO), "<repo>")}, key=lambda t: -len(t[0])))


class Rec:
    def __init__(self, module: str, fakes: dict | None = None):
        self.module, self.cases, self.fakes = module, [], fakes or {}
        self.names = set()

    def case(self, name, fn, call, args=(), kwargs=None, setup=None, after=None, record_args=None,
             result=None):
        """Run call(); record its result or exception. after(): extra observed state."""
        assert name not in self.names, name
        self.names.add(name)
        c = {"name": name, "fn": fn,
             "args": enc(list(args)) if record_args is None else enc(record_args),
             "kwargs": enc(kwargs or {})}
        if setup:
            c["setup"] = enc(setup)
        try:
            r = call()
            c["result"] = enc(r if result is None else result(r))
        except BaseException as e:                                     # noqa: BLE001
            if isinstance(e, KeyboardInterrupt):
                raise
            c["error"] = {"type": type(e).__name__, "message": enc(str(e))}
        if after:
            c["after"] = enc(after())
        self.cases.append(c)
        return c

    def write(self, filename: str, notes: str = ""):
        d = {"module": self.module, "recorded_with": f"python {sys.version.split()[0]}, TZ=UTC",
             "notes": notes, "fakes": self.fakes, "cases": self.cases}
        (HERE / filename).write_text(json.dumps(d, indent=1, ensure_ascii=False, sort_keys=False) + "\n")
        return len(self.cases)


def fresh(name: str) -> Path:
    p = BASE / name
    if p.exists():
        shutil.rmtree(p)
    p.mkdir(parents=True)
    return p


def capture(fn):
    """fn()'s return value, stdout and stderr."""
    out, err = io.StringIO(), io.StringIO()
    code = None
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        try:
            code = fn()
        except SystemExit as e:
            code = {"SystemExit": e.code}
    return {"return": code, "stdout": out.getvalue(), "stderr": err.getvalue()}


FIXED_NOW = 1_765_000_000


# ================================================================== upgrade.py
def record_upgrade() -> int:
    R = Rec("tinyguy.upgrade", {
        "time.time": f"fixed at {FIXED_NOW} where a case says so (setup.time)",
        "opener": "a fake urllib opener: answers with setup.response (status, headers, body) or raises HTTPError(code)",
    })

    # strip_ansi
    for i, s in enumerate(["plain", "\x1b[32mgreen\x1b[0m", "\x1b[1;31mbold red\x1b[m text",
                           "\x1b]0;title\x07after", "\x1b]8;;http://example.com\x1b\\link\x1b]8;;\x1b\\",
                           "sgr0\x1b(B\x1b[m done", "\x1b=keypad\x1b>", "\x1b[2K\x1b[1Gline", "\x1b[?25lhidden\x1b[?25h",
                           "", "multi\n\x1b[33mline\x1b[0m\n", "lone \x1b escape", "\x1bMreverse", "\x1b*0x"]):
        R.case(f"strip_ansi/{i}", "strip_ansi", lambda s=s: up.strip_ansi(s), [s])

    # parse_tag
    for t in ["v1.2.3", "v0.0.0", "v10.20.30", "1.2.3", "v1.2", "v1.2.3.4", "v1.2.3-rc1", "", "V1.2.3",
              "v01.002.0003", "v1.2.3\n", " v1.2.3", "vx.y.z", "v999999999999.0.1"]:
        R.case(f"parse_tag/{t!r}", "parse_tag", lambda t=t: up.parse_tag(t), [t])
    R.case("parse_tag/None", "parse_tag", lambda: up.parse_tag(None), [None])

    # pending
    rels = [{"tag": "v1.3.0"}, {"tag": "v1.2.10"}, {"tag": "v1.2.2"}, {"tag": "v1.2.1"}, {"tag": "v0.9.0"}]
    for cur in ["v1.2.2", "v1.3.0", "", "garbage", "v0.0.1", "v2.0.0", "v1.2.9"]:
        R.case(f"pending/{cur or 'empty'}", "pending", lambda cur=cur: up.pending(rels, cur), [rels, cur])

    # progress
    states = {
        "empty": {},
        "running": {"running": True, "started": 100, "target": "v1.2.3"},
        "durations": {"durations": [60, 120, 90]},
        "durations-mixed": {"durations": [60, 0, -5, "x", 30.7, True, None, 45]},
        "legacy-one": {"started": 100, "finished": 160},
        "legacy-error": {"started": 100, "finished": 160, "error": "boom"},
        "legacy-running": {"started": 100, "finished": 160, "running": True},
        "legacy-not-after": {"started": 160, "finished": 100},
        "failed": {"error": "boom", "started": 1, "finished": 2, "target": "v1.0.0"},
        "failed-running": {"error": "boom", "running": True},
        "rounding": {"durations": [1, 2]},
        "rounding2": {"durations": [1, 2, 2]},
        "rounding3": {"durations": [3, 4]},
        "nulls": {"started": None, "finished": None, "target": None},
        "target-number": {"target": 5},
    }
    for k, st in states.items():
        R.case(f"progress/{k}", "progress", lambda st=st: up.progress(dict(st)), [st])

    # settings(path)
    toml_cases = {
        "missing": None,
        "no-table": "[machine]\nname = \"x\"\n",
        "main": "[upgrade]\nchannel = \"main\"\nauto = true\n",
        "release": "[upgrade]\nchannel = \"release\"\n",
        "bogus-channel": "[upgrade]\nchannel = \"nightly\"\nauto = false\n",
        "auto-string": "[upgrade]\nauto = \"true\"\n",
        "auto-int": "[upgrade]\nauto = 1\n",
        "invalid-toml": "[upgrade\nchannel=",
        "empty-table": "[upgrade]\n",
        "channel-int": "[upgrade]\nchannel = 3\n",
    }
    for k, text in toml_cases.items():
        root = fresh(f"up-settings-{k}")
        f = root / "config.toml"
        if text is not None:
            f.write_text(text)
        with substituting((root, "<root>")):
            R.case(f"settings/{k}", "settings", lambda f=f: up.settings(f), [f],
                   setup={"files": {"config.toml": text}} if text is not None else {"files": {}})

    # fetch_releases with a fake opener
    class Resp:
        def __init__(self, body, headers):
            self.body, self.headers = body, headers

        def __enter__(self):
            return io.BytesIO(json.dumps(self.body).encode())

        def __exit__(self, *a):
            return False

    class RespWithHeaders(io.BytesIO):
        def __init__(self, body, headers):
            super().__init__(json.dumps(body).encode())
            self.headers = headers

    def opener_for(body=None, etag="", code=None, seen=None):
        def opener(req, timeout=30):
            if seen is not None:
                seen.append({"url": req.full_url, "headers": dict(sorted(req.header_items())), "timeout": timeout})
            if code is not None:
                raise urllib.error.HTTPError(req.full_url, code, {304: "Not Modified", 404: "Not Found",
                                                                  500: "Internal Server Error"}.get(code, "x"), {}, None)
            return RespWithHeaders(body, {"ETag": etag} if etag else {})
        return opener

    gh = [
        {"tag_name": "v1.2.0", "name": "One two", "body": "notes 1.2", "html_url": "https://example.com/r/v1.2.0",
         "published_at": "2026-01-02T00:00:00Z"},
        {"tag_name": "v1.10.0", "name": "", "body": None, "html_url": "https://example.com/r/v1.10.0",
         "published_at": "2026-03-01T00:00:00Z"},
        {"tag_name": "v1.3.0", "draft": True, "name": "draft"},
        {"tag_name": "v1.4.0", "prerelease": True},
        {"tag_name": "nightly"},
        {"tag_name": "v1.9.9"},
        {"name": "no tag"},
        {"tag_name": "v0.1.0", "name": None, "body": "", "html_url": "", "published_at": ""},
    ]
    fr_cases = [
        ("normal-with-etag", {"body": gh, "etag": 'W/"abc"'}, None),
        ("normal-no-etag", {"body": gh}, None),
        ("empty", {"body": []}, None),
        ("304-with-cache", {"code": 304}, {"repo": "example/tinyguy", "etag": 'W/"old"', "data": gh[:2]}),
        ("304-cache-other-repo", {"code": 304}, {"repo": "example/other", "etag": 'W/"old"', "data": gh[:2]}),
        ("304-no-cache", {"code": 304}, None),
        ("304-cache-data-not-list", {"code": 304}, {"repo": "example/tinyguy", "etag": 'W/"old"', "data": {}}),
        ("404", {"code": 404}, None),
        ("500", {"code": 500}, None),
        ("200-replaces-cache", {"body": gh[:1], "etag": 'W/"new"'},
         {"repo": "example/tinyguy", "etag": 'W/"old"', "data": gh}),
        ("cache-invalid-json", {"body": gh[:1]}, "not json"),
        ("cache-without-etag", {"body": gh[:1]}, {"repo": "example/tinyguy", "data": gh}),
    ]
    for name, resp, cache in fr_cases:
        root = fresh(f"up-fetch-{name}")
        cf = root / "upgrade-releases.json"
        if cache is not None:
            cf.write_text(cache if isinstance(cache, str) else json.dumps(cache))
        seen: list = []
        op = opener_for(seen=seen, **resp)
        with substituting((root, "<root>")):
            R.case(f"fetch_releases/{name}", "fetch_releases",
                   lambda op=op, cf=cf: up.fetch_releases("example/tinyguy", opener=op, cache=cf),
                   record_args=["example/tinyguy"],
                   setup={"response": resp, "cache_file": cache},
                   after=lambda cf=cf, seen=seen: {"requests": seen,
                                                   "cache_file": json.loads(cf.read_text()) if cf.exists() and cf.read_text().startswith("{") else (cf.read_text() if cf.exists() else None)})

    # done_ids
    for k, text in {"missing": None, "empty": "", "lines": "0001 0001-agents 1700000000\n0002 0002-x 1\n\n  \n0003\n",
                    "spaces": "  0004   0004-y  5\n"}.items():
        root = fresh(f"up-done-{k}")
        f = root / "migrations.done"
        if text is not None:
            f.write_text(text)
        with substituting((root, "<root>")):
            R.case(f"done_ids/{k}", "done_ids", lambda f=f: up.done_ids(f), [f], setup={"migrations.done": text})

    # migration_files
    root = fresh("up-migfiles")
    names = ["0002-b.py", "0001-a.py", "0010-z.py", "001-short.py", "0003-c.txt", "abcd-x.py", "0004_noddash.py",
             "0005-.py", "README.md"]
    for n in names:
        (root / n).write_text("")
    with substituting((root, "<root>")):
        R.case("migration_files/mixed", "migration_files", lambda: [p.name for p in up.migration_files(root)], [root],
               setup={"files": names}, record_args=["<root>"])
        R.case("migration_files/missing-folder", "migration_files",
               lambda: up.migration_files(root / "nope"), record_args=["<root>/nope"])

    # run_migrations (each migration runs in a new python process)
    mig = {
        "0001-note.py": "def run(ctx):\n    ctx['log']('working')\n    return 'did a thing'\n",
        "0002-none.py": "def run(ctx):\n    return None\n",
        "0003-done-already.py": "def run(ctx):\n    raise SystemExit('should not run')\n",
        "0004-multi.py": "def run(ctx):\n    print('noise')\n    return 'last line'\n",
    }
    root = fresh("up-mig-ok")
    for n, t in mig.items():
        (root / n).write_text(t)
    done = root / "done"
    done.write_text("0003 0003-done-already 1\n")
    logs: list = []
    with substituting((root, "<root>")):
        R.case("run_migrations/ok", "run_migrations",
               lambda: up.run_migrations(root, done, log=logs.append), record_args=["<root>", "<root>/done"],
               setup={"migrations": mig, "migrations.done": "0003 0003-done-already 1\n"},
               after=lambda: {"log": logs, "migrations.done": re.sub(r" \d{9,}\n", " <time>\n", done.read_text())})
    fails = {
        "raise": "def run(ctx):\n    raise RuntimeError('disk full')\n",
        "raise-empty": "def run(ctx):\n    raise ValueError()\n",
        "exit": "import sys\ndef run(ctx):\n    sys.exit(3)\n",
        "log-then-raise": "def run(ctx):\n    ctx['log']('step 1')\n    raise RuntimeError('step 2 failed')\n",
        "no-run": "x = 1\n",
    }
    for k, t in fails.items():
        root = fresh(f"up-mig-{k}")
        (root / "0001-first.py").write_text("def run(ctx):\n    return 'first'\n")
        (root / "0002-bad.py").write_text(t)
        (root / "0003-after.py").write_text("def run(ctx):\n    return 'never'\n")
        done = root / "done"
        logs = []
        with substituting((root, "<root>")):
            R.case(f"run_migrations/fail-{k}", "run_migrations",
                   lambda root=root, done=done, logs=logs: up.run_migrations(root, done, log=logs.append),
                   record_args=["<root>", "<root>/done"],
                   setup={"migrations": {"0001-first.py": "def run(ctx):\n    return 'first'\n", "0002-bad.py": t,
                                         "0003-after.py": "def run(ctx):\n    return 'never'\n"}},
                   after=lambda done=done, logs=logs: {"log": logs, "migrations.done": re.sub(
                       r" \d{9,}\n", " <time>\n", done.read_text()) if done.exists() else None})

    # github_repo
    for k, url in {"https": "https://github.com/example/tinyguy.git", "https-no-git": "https://github.com/example/tinyguy",
                   "ssh": "git@github.com:example/tinyguy.git", "ssh-url": "ssh://git@github.com/example/tiny.guy.git",
                   "not-github": "https://example.com/example/tinyguy.git", "too-deep": "https://github.com/a/b/c",
                   "none": None}.items():
        root = fresh(f"up-gh-{k}")
        subprocess.run(["git", "init", "-q", "-b", "main", str(root)], check=True)
        if url:
            subprocess.run(["git", "-C", str(root), "remote", "add", "origin", url], check=True)
        with substituting((root, "<root>")):
            R.case(f"github_repo/{k}", "github_repo", lambda root=root: up.github_repo(root), record_args=["<root>"],
                   setup={"origin": url})

    # check
    def check_case(name, releases, current, err=None):
        written = {}

        def rel(repo):
            if err:
                raise err
            return releases

        with mock.patch.object(up, "github_repo", return_value="example/tinyguy"), \
                mock.patch.object(up.ver, "current", return_value=current), \
                mock.patch.object(up.time, "time", return_value=FIXED_NOW + 0.5), \
                mock.patch.object(up, "read_state", return_value={"keep": "me", "available": [{"tag": "old"}]}), \
                mock.patch.object(up, "write_state", side_effect=lambda d: written.update(state=json.loads(json.dumps(d)))), \
                mock.patch.object(up, "settings", return_value={"channel": "release", "auto": True}):
            R.case(f"check/{name}", "check", lambda: up.check(rel), record_args=[],
                   setup={"time": FIXED_NOW + 0.5, "github_repo": "example/tinyguy", "version.current": current,
                          "settings": {"channel": "release", "auto": True},
                          "state_before": {"keep": "me", "available": [{"tag": "old"}]},
                          "releases": releases, "releases_error": None if err is None else
                          {"type": type(err).__name__, "message": str(err)}},
                   after=lambda: written)

    rl = [{"tag": "v1.3.0", "name": "1.3", "notes": "n3", "url": "u3", "date": "d3", "extra": 1},
          {"tag": "v1.2.0", "name": "1.2", "notes": "n2", "url": "u2", "date": "d2"},
          {"tag": "v1.1.0", "name": "1.1", "notes": "n1", "url": "u1", "date": "d1"}]
    check_case("behind", rl, {"version": "v1.1.0", "tag": "v1.1.0"})
    check_case("current", rl, {"version": "v1.3.0", "tag": "v1.3.0"})
    check_case("unreleased", rl, {"version": "unreleased", "tag": ""})
    check_case("no-releases", [], {"version": "v1.0.0", "tag": "v1.0.0"})
    check_case("no-version-keys", rl[:1], {})
    check_case("error-upgrade", rl, {"version": "v1"}, up.UpgradeError("GitHub has no public repository example/x"))
    check_case("error-os", rl, {"version": "v1"}, OSError("timed out"))
    check_case("error-value", rl, {"version": "v1"}, ValueError("x" * 400))

    # run(): not root
    with mock.patch.object(up.os, "geteuid", return_value=1000):
        R.case("run/not-root", "run", lambda: up.run(), setup={"euid": 1000})

    # run(): as root, with git, setup and GitHub faked
    def run_case(name, *, channel="release", to="", published=("v1.3.0", "v1.2.0"), tags=("v1.2.0", "v1.3.0"),
                 on_main=True, migrations=(), setup_fails=False, fetch_error=None, prior=None):
        gitcalls, setupcalls, states, logs = [], [], [], []
        state = {"st": dict(prior or {})}

        def fake_git(*args, as_user=None):
            gitcalls.append({"args": list(args), "as_user": as_user})
            if args[0] == "rev-parse":
                return "0123456789abcdef0123456789abcdef01234567"
            if args[0] == "tag":
                return "\n".join(tags)
            if args[0] == "merge-base" and not on_main:
                raise up.UpgradeError("git merge-base: exit 1")
            return ""

        def fake_fetch(repo):
            if fetch_error:
                raise fetch_error
            return [{"tag": t} for t in published]

        def fake_setup(owner, log):
            setupcalls.append(owner)
            if setup_fails:
                raise up.UpgradeError("bash /repo/setup/base.sh failed:\nlast line")
            log("installed")

        def write_state(d):
            state["st"] = json.loads(json.dumps(d))
            states.append(state["st"])

        pw = mock.Mock(pw_name="tinyguy")
        with mock.patch.object(up.os, "geteuid", return_value=0), \
                mock.patch.object(up.pwd, "getpwuid", return_value=pw), \
                mock.patch.object(up, "_git", side_effect=fake_git), \
                mock.patch.object(up, "fetch_releases", side_effect=fake_fetch), \
                mock.patch.object(up, "github_repo", return_value="example/tinyguy"), \
                mock.patch.object(up, "settings", return_value={"channel": channel, "auto": False}), \
                mock.patch.object(up, "_run_setup", side_effect=fake_setup), \
                mock.patch.object(up, "run_migrations", side_effect=lambda log: (
                    [log(f"migration {m}.py: done") for m in migrations] and list(migrations))), \
                mock.patch.object(up, "plugins_requests", return_value=["a plugin is offered in Settings → Plugins"]), \
                mock.patch.object(up, "read_state", side_effect=lambda: state["st"]), \
                mock.patch.object(up, "write_state", side_effect=write_state), \
                mock.patch.object(up, "check", return_value={}), \
                mock.patch.object(up.time, "time", side_effect=[FIXED_NOW, FIXED_NOW + 42, FIXED_NOW + 42, FIXED_NOW + 42]):
            R.case(f"run/{name}", "run", lambda: up.run(to, log=logs.append), kwargs={"to": to},
                   setup={"euid": 0, "checkout_owner": "tinyguy", "settings": {"channel": channel, "auto": False},
                          "published_releases": list(published), "tags": list(tags), "tag_on_main": on_main,
                          "migrations_run": list(migrations), "setup_fails": setup_fails, "state_before": prior or {},
                          "fetch_error": None if fetch_error is None else {"type": type(fetch_error).__name__,
                                                                            "message": str(fetch_error)},
                          "time": [FIXED_NOW, FIXED_NOW + 42],
                          "head": "0123456789abcdef0123456789abcdef01234567"},
                   after=lambda: {"git": gitcalls, "setup_runs": setupcalls, "log": logs, "states_written": states})

    run_case("newest-release")
    run_case("to-older", to="v1.2.0")
    run_case("no-published", published=())
    run_case("not-published", to="v9.9.9")
    run_case("no-tag", tags=("v1.2.0",))
    run_case("not-on-main", on_main=False)
    run_case("main-channel", channel="main")
    run_case("main-channel-with-to", channel="main", to="v1.2.0")
    run_case("with-migrations", migrations=("0001-agents",))
    run_case("setup-fails", setup_fails=True)
    run_case("fetch-oserror", fetch_error=OSError("connection reset"))
    run_case("fetch-valueerror", fetch_error=ValueError("Expecting value: line 1 column 1 (char 0)"))
    run_case("legacy-duration", prior={"started": 100, "finished": 160})
    run_case("durations-capped", prior={"durations": [1, 2, 3, 4, 5]})

    # plugins_requests without a pending request
    R.case("plugins_requests/none-pending", "plugins_requests", lambda: up.plugins_requests(log=lambda m: None),
           setup={"plugins.json": None})

    # main
    with mock.patch.object(up, "read_state", return_value={"current": "v1.2.3", "checked": 5}):
        R.case("main/status", "main", lambda: capture(lambda: up.main(["status"])), [["status"]],
               setup={"state": {"current": "v1.2.3", "checked": 5}})
    with mock.patch.object(up.os, "geteuid", return_value=1000):
        R.case("main/run-not-root", "main", lambda: capture(lambda: up.main(["run"])), [["run"]], setup={"euid": 1000})
    R.case("main/bad-choice", "main", lambda: capture(lambda: up.main(["bogus"])), [["bogus"]])
    for k, st in {"ok": {"current": "v1.0.0", "latest": "v1.2.0", "available": [{}, {}]},
                  "err": {"check_error": "GitHub has no public repository example/x"},
                  "empty": {}}.items():
        with mock.patch.object(up, "check", return_value=st):
            R.case(f"main/check-{k}", "main", lambda: capture(lambda: up.main(["check"])), [["check"]],
                   setup={"check_returns": st})
    return R.write("upgrade.json", "agents_daily, plugins_daily, plugins_requests with a pending request and "
                   "_run_setup run real subprocesses (pluginjob, agentjob, base.sh, install.sh as root): not recorded. "
                   "run() is recorded with _git, fetch_releases, _run_setup, run_migrations, plugins_requests, check, "
                   "read_state/write_state and the clock faked (setup says what each answered).")


# ================================================================== reboot.py
GRUB_SAMPLE = (GO / "tests" / "data" / "grub-debian13.cfg").read_text()
OLD, NEW = "6.12.118+deb13-amd64", "6.12.121+deb13-amd64"
UUID = "9b2e8f4a-1c3d-4e5f-8a6b-7c8d9e0f1a2b"
ADV = f"gnulinux-advanced-{UUID}"
OLD_ENTRY = f"{ADV}>gnulinux-{OLD}-advanced-{UUID}"
NEW_ENTRY = f"{ADV}>gnulinux-{NEW}-advanced-{UUID}"


def set_up(text: str = GRUB_SAMPLE) -> str:
    return text.replace('set default="0"', 'set default="${saved_entry}"').replace(" quiet\n", " quiet panic=10\n")


class FakeMachine(rb.Machine):
    """tests/test_reboot.py's FakeMachine: a machine in a temporary folder."""

    def __init__(self, root: Path, release: str = OLD, grub: str | None = None):
        super().__init__(rb.Where.under(root), out=self.say)
        self.said, self.ran = [], []
        self.answers: dict[str, tuple[int, str]] = {}
        self.clock = float(FIXED_NOW)
        self.kernel = release
        self.bootid = "boot-1"
        self.sb = False
        self.free = 700 << 20
        self.fs = ("ext4", "/dev/nvme0n1p2")
        self.programs = {"grub-reboot", "grub-set-default", "grub-editenv", "update-grub"}
        self.down: set = set()
        self.ports: set[int] = set()
        w = self.w
        for k in (OLD, NEW):
            (w.boot / f"vmlinuz-{k}").parent.mkdir(parents=True, exist_ok=True)
            (w.boot / f"vmlinuz-{k}").write_bytes(b"k" * 100)
            (w.boot / f"initrd.img-{k}").write_bytes(b"i" * 1000)
        w.grub_cfg.parent.mkdir(parents=True, exist_ok=True)
        w.grub_cfg.write_text(set_up() if grub is None else grub)
        w.grubenv.write_text("# GRUB Environment Block\nsaved_entry=" + OLD_ENTRY + "\n" + "#" * 900)
        w.reboot_required.parent.mkdir(parents=True, exist_ok=True)
        w.reboot_required.write_text("*** System restart required ***\n")

    def say(self, line):
        self.said.append(line)

    def ask(self, args, timeout=30):
        self.ran.append(list(args))
        return self.answers.get(args[0], (0, ""))

    def act(self, args, timeout=120):
        if self.dry_run:
            self.out("would run: " + " ".join(args))
            return 0, ""
        self.ran.append(list(args))
        if args[0] == "update-grub" and self.answers.get("update-grub", (0, ""))[0] == 0:
            self.w.grub_cfg.write_text(set_up(self.w.grub_cfg.read_text()))
        if args[0] == "grub-set-default" and self.answers.get("grub-set-default", (0, ""))[0] == 0:
            self.w.grubenv.write_text(f"saved_entry={args[1]}\n")
        return self.answers.get(args[0], (0, ""))

    def has(self, program):
        return program in self.programs

    def now(self):
        return self.clock

    def local(self, t=None):
        return dt.datetime.fromtimestamp(self.clock if t is None else t)

    def sleep(self, seconds):
        self.clock += seconds

    def release(self):
        return self.kernel

    def boot_id(self):
        return self.bootid

    def secure_boot(self):
        return self.sb

    def boot_free(self):
        return self.free

    def boot_fs(self):
        return self.fs

    def timezone(self):
        return "Etc/UTC"

    def upgradable(self):
        return []

    def tailscale_up(self):
        return "Tailscale has no address" if "tailscale" in self.down else ""

    def dashboard_up(self):
        return "the dashboard doesn't answer on its socket" if "dashboard" in self.down else ""

    def unit_active(self, unit):
        return "helper" not in self.down

    def edge_up(self):
        return "the edge web server (Caddy) isn't running" if "edge" in self.down else ""

    def listeners(self, port):
        return [1001] if port in self.ports else []


FAKE_MACHINE = {
    "where": "rb.Where.under(<root>): every path of Where under <root> (its absolute path with the leading / dropped)",
    "files": {
        "<root>/boot/vmlinuz-6.12.118+deb13-amd64": "100 bytes", "<root>/boot/vmlinuz-6.12.121+deb13-amd64": "100 bytes",
        "<root>/boot/initrd.img-6.12.118+deb13-amd64": "1000 bytes",
        "<root>/boot/initrd.img-6.12.121+deb13-amd64": "1000 bytes",
        "<root>/boot/grub/grub.cfg": "tests/data/grub-debian13.cfg with 'set default=\"0\"' -> "
                                     "'set default=\"${saved_entry}\"' and ' quiet\\n' -> ' quiet panic=10\\n' (set_up)",
        "<root>/boot/grub/grubenv": "'# GRUB Environment Block\\nsaved_entry=<OLD_ENTRY>\\n' + 900 '#'",
        "<root>/run/reboot-required": "*** System restart required ***\\n",
    },
    "OLD": OLD, "NEW": NEW, "OLD_ENTRY": OLD_ENTRY, "NEW_ENTRY": NEW_ENTRY,
    "release": "OLD unless setup.release", "clock": FIXED_NOW, "boot_id": "boot-1", "secure_boot": False,
    "boot_free": 700 << 20, "boot_fs": ["ext4", "/dev/nvme0n1p2"],
    "programs": ["grub-reboot", "grub-set-default", "grub-editenv", "update-grub"],
    "ask": "records the command in 'ran'; answers setup.answers[args[0]] or (0, '')",
    "act": "dry run: says 'would run: <args>'; else records in 'ran', answers like ask; update-grub (when it "
           "answers 0) rewrites grub.cfg with set_up(); grub-set-default (when it answers 0) writes grubenv "
           "'saved_entry=<arg>\\n'",
    "sleep": "advances the clock", "timezone": "Etc/UTC", "upgradable": [],
    "health": "setup.down names the failing checks: tailscale, dashboard, helper, edge",
    "listeners": "a port in setup.ports has a listener",
    "audit": "rb.audit replaced: each call recorded in after.audit as [action, detail, actor] (dry run: as the real one, "
             "says 'would record: ...')",
    "tell_admins": "rb.tell_admins replaced: records [subject, body] in after.emails and returns ''",
    "uuid": "rb.uuid.uuid4 replaced: hex 'abcdef0123456789...' so attempt ids are 'abcdef012345'",
    "upgrade.read_state": "{} (no upgrade running) unless setup.upgrade_running",
}


def machine_case(R: Rec, name: str, fn: str, call, *, setup: dict | None = None, release=OLD, grub=None,
                 prep=None, record_args=None, kwargs=None, keep_dry_audit=True):
    """A FakeMachine scenario: prep(m) sets it up, call(m) is recorded; after: what it did."""
    root = fresh("rb-" + re.sub(r"[^A-Za-z0-9]+", "-", name))
    m = FakeMachine(root, release=release, grub=grub)
    audits, emails = [], []

    def fake_audit(action, detail, actor, mm=None):
        if mm is not None and mm.dry_run:
            mm.out(f"would record: reboot {action} {detail} by={actor or '?'}")
            return
        audits.append([action, detail, actor])

    def fake_tell(mm, subject, body):
        emails.append([subject, body])
        return ""

    up_state = {"running": True} if (setup or {}).get("upgrade_running") else {}
    with substituting((root, "<root>")), \
            mock.patch.object(rb, "audit", side_effect=fake_audit), \
            mock.patch.object(rb, "tell_admins", side_effect=fake_tell), \
            mock.patch.object(rb.uuid, "uuid4", return_value=mock.Mock(hex="abcdef0123456789abcdef0123456789")), \
            mock.patch.object(up, "read_state", return_value=up_state):
        if prep:
            prep(m)
        m.ran.clear()
        m.said.clear()

        def after():
            def j(p):
                try:
                    return json.loads(p.read_text())
                except (OSError, ValueError):
                    return None
            return {"ran": m.ran, "said": m.said, "audit": audits, "emails": emails,
                    "state": j(m.w.state), "notice": j(m.w.notice), "clock": m.clock}
        R.case(name, fn, lambda: call(m), record_args=record_args if record_args is not None else ["<machine>"],
               kwargs=kwargs, setup={"release": release, **({"grub": "custom (see grub_text)", "grub_text": grub}
                                                            if grub is not None else {}), **(setup or {})},
               after=after)


def record_reboot() -> int:
    R = Rec("tinyguy.reboot", {"FakeMachine": FAKE_MACHINE})

    # version_key
    for k in [OLD, NEW, "6.12.99+deb13-amd64", "6.1.0-28-amd64", "6.1.0-28-cloud-amd64", "5.10", "1.0~rc1", "6.12.9_x",
              "", "abc", "6.0.0-rt-amd64", "10.0.0"]:
        R.case(f"version_key/{k or 'empty'}", "version_key", lambda k=k: rb.version_key(k), [k])
    pairs = [("6.12.99+deb13-amd64", "6.12.118+deb13-amd64"), ("6.1.0-28-amd64", "6.1.0-28-cloud-amd64"),
             ("6.1.0-amd64", "6.1.0-28-amd64"), ("6.1", "6.1.0"), ("6.1.0-rc1", "6.1.0-1")]
    for a, b in pairs:
        R.case(f"version_key/less/{a}<{b}", "version_key(a) < version_key(b)",
               lambda a=a, b=b: rb.version_key(a) < rb.version_key(b), [a, b])

    # waiting_kernel
    for run, ks in [(OLD, [OLD, NEW]), (NEW, [OLD, NEW]), (OLD, []), (OLD, [OLD]), ("6.12.200+deb13-amd64", [OLD, NEW]),
                    (OLD, ["6.1.0-28-amd64", OLD]), ("", [OLD])]:
        R.case(f"waiting_kernel/{run or 'empty'}/{len(ks)}-{ks[-1] if ks else ''}", "waiting_kernel",
               lambda run=run, ks=ks: rb.waiting_kernel(run, ks), [run, ks])

    # installed_kernels
    for k, files in {"normal": [f"vmlinuz-{NEW}", f"vmlinuz-{OLD}", "vmlinuz-6.12.99+deb13-amd64", "initrd.img-x",
                                "config-6.1"],
                     "odd-names": ["vmlinuz-", "vmlinuz-abc", "vmlinuz-6.1 space", "vmlinuz-6.1.0;rm", "vmlinuz-6.1.0-1-amd64",
                                   "vmlinuz-5.10.0-30-amd64.old"],
                     "empty": [], "no-boot": None}.items():
        root = fresh(f"rb-inst-{k}")
        w = rb.Where.under(root)
        if files is not None:
            w.boot.mkdir(parents=True)
            for f in files:
                (w.boot / f).write_text("x")
        R.case(f"installed_kernels/{k}", "installed_kernels", lambda w=w: rb.installed_kernels(w),
               record_args=["<where>"], setup={"boot_files": files})

    # parse_upgradable
    apt = ("Listing...\n"
           "linux-image-amd64/stable-security 6.12.121-1 amd64 [upgradable from: 6.12.118-1]\n"
           "curl/stable 8.14.1-2+deb13u1 amd64 [upgradable from: 8.14.1-2]\n"
           "base-files/stable-updates,stable 13.8 amd64 [upgradable from: 13.7]\n"
           "  openssl/trixie-security,trixie 3.5.1-1+deb13u2 arm64 [upgradable from: 3.5.1-1+deb13u1]  \n"
           "WARNING: apt does not have a stable CLI interface.\n"
           "broken line without brackets\n"
           "zlib1g/stable 1:1.3 amd64 [upgradable from: 1:1.2]\n")
    R.case("parse_upgradable/mixed", "parse_upgradable", lambda: rb.parse_upgradable(apt), [apt])
    R.case("parse_upgradable/empty", "parse_upgradable", lambda: rb.parse_upgradable(""), [""])
    R.case("parse_upgradable/listing-only", "parse_upgradable", lambda: rb.parse_upgradable("Listing... Done\n"),
           ["Listing... Done\n"])

    # parse_grub_cfg
    grubs = {
        "debian13-sample": GRUB_SAMPLE,
        "debian13-set-up": set_up(),
        "no-submenu-boot-path": (
            "menuentry 'Debian GNU/Linux' --class debian $menuentry_id_option 'gnulinux-simple-X' {\n"
            "\tlinux\t/boot/vmlinuz-6.1.0-28-amd64 root=UUID=X ro quiet\n}\n"
            "menuentry \"Debian, with Linux 6.1.0-28-amd64\" $menuentry_id_option \"gnulinux-6.1.0-28-amd64-advanced-X\" {\n"
            "\tif [ x$feature_all_video_module = xy ]; then\n\t  insmod all_video\n\tfi\n"
            "\tlinuxefi /vmlinuz-6.1.0-28-amd64 root=UUID=X ro\n}\n"
            "menuentry 'Debian, with Linux 6.1.0-28-amd64 (recovery mode)' $menuentry_id_option 'gnulinux-6.1.0-28-amd64-recovery-X' {\n"
            "\tlinux16 /boot/vmlinuz-6.1.0-28-amd64 single\n}\n"),
        "no-ids": ("submenu 'Advanced' {\n  menuentry 'A' {\n    linux /vmlinuz-1.0\n  }\n  menuentry 'B' {\n  }\n}\n"),
        "stray-braces": "}\n}\nmenuentry 'X' $menuentry_id_option 'x' {\n linux /boot/notvmlinuz\n}\n",
        "comments-blank": "# menuentry 'commented' {\n\n   \nmenuentry 'Y' $menuentry_id_option 'y' {\n#linux /vmlinuz-9\n}\n",
        "unclosed": "menuentry 'Open' $menuentry_id_option 'open' {\n linux /vmlinuz-2.0\n",
        "menu-without-brace": "menuentry 'NoBrace' $menuentry_id_option 'nb'\n linux /vmlinuz-3.0\n",
        "nested-submenus": ("submenu 'Outer' $menuentry_id_option 'outer' {\n submenu 'Inner' {\n"
                            "  menuentry 'Deep' $menuentry_id_option 'deep' {\n   linux /boot/vmlinuz-4.0 ro\n  }\n }\n}\n"),
        "empty": "",
    }
    for k, text in grubs.items():
        R.case(f"parse_grub_cfg/{k}", "parse_grub_cfg", lambda text=text: rb.parse_grub_cfg(text),
               record_args=[text] if k != "debian13-sample" else ["<tests/data/grub-debian13.cfg>"],
               setup={"input_file": "tests/data/grub-debian13.cfg"} if k == "debian13-sample" else
               ({"input": "set_up(tests/data/grub-debian13.cfg)"} if k == "debian13-set-up" else None))

    # entry_for
    sample = rb.parse_grub_cfg(GRUB_SAMPLE)
    nosub = rb.parse_grub_cfg(grubs["no-submenu-boot-path"])
    for k in [OLD, NEW, "6.1.0-99-amd64", ""]:
        R.case(f"entry_for/sample/{k or 'empty'}", "entry_for", lambda k=k: rb.entry_for(sample, k),
               record_args=["<parse_grub_cfg(debian13-sample)>", k])
    for k in ["6.1.0-28-amd64", "x"]:
        R.case(f"entry_for/no-submenu/{k}", "entry_for", lambda k=k: rb.entry_for(nosub, k),
               record_args=["<parse_grub_cfg(no-submenu-boot-path)>", k])
    only_simple = [rb.Entry("gnulinux-simple-X", "Debian", "6.1", False), rb.Entry("r", "Debian (recovery mode)", "6.1", True)]
    R.case("entry_for/only-simple", "entry_for", lambda: rb.entry_for(only_simple, "6.1"), [only_simple, "6.1"])
    R.case("entry_for/only-recovery", "entry_for", lambda: rb.entry_for(only_simple[1:], "6.1"), [only_simple[1:], "6.1"])

    # read_grubenv
    for k, text in {"normal": "# GRUB Environment Block\nsaved_entry=a>b\nnext_entry=c\n" + "#" * 50,
                    "equals-in-value": "saved_entry=x=y\n", "no-equals": "junk\n", "missing": None, "empty": "",
                    "binary": b"saved_entry=\xff\xfe\n"}.items():
        root = fresh(f"rb-env-{k}")
        f = root / "grubenv"
        if isinstance(text, bytes):
            f.write_bytes(text)
        elif text is not None:
            f.write_text(text)
        R.case(f"read_grubenv/{k}", "read_grubenv", lambda f=f: rb.read_grubenv(f), record_args=["<root>/grubenv"],
               setup={"grubenv": enc(text)})

    # grub_problems
    gp = {"set-up": (set_up(), True), "sample": (GRUB_SAMPLE, True), "no-next-entry": ('set default="${saved_entry}"\n', True),
          "savedefault": (set_up() + "  savedefault  \n", True), "no-grubenv": (set_up(), False), "empty": ("", False),
          "no-cfg": (None, True)}
    for k, (text, env) in gp.items():
        root = fresh(f"rb-gp-{k}")
        w = rb.Where.under(root)
        w.grubenv.parent.mkdir(parents=True)
        if env:
            w.grubenv.write_text("saved_entry=x\n")
        if text is not None:
            w.grub_cfg.write_text(text)
        with substituting((root, "<root>")):
            R.case(f"grub_problems/{k}", "grub_problems", lambda w=w: rb.grub_problems(w), record_args=["<where>"],
                   setup={"grub_cfg": "set_up(sample)" if text == set_up() else (
                       "sample" if text == GRUB_SAMPLE else (
                           "set_up(sample) + '  savedefault  \\n'" if k == "savedefault" else text)),
                       "grubenv": env})
    root = fresh("rb-gp-text")
    w = rb.Where.under(root)
    with substituting((root, "<root>")):
        R.case("grub_problems/text-given", "grub_problems",
               lambda: rb.grub_problems(w, "next_entry"), record_args=["<where>", "next_entry"],
               setup={"grubenv": False, "note": "text passed: grub.cfg isn't read"})

    # on_calendar / next_run
    for d in cfg.REBOOT_DAYS:
        for t in ("04:00", "23:59"):
            r = cfg.RebootConfig(True, d, t)
            R.case(f"on_calendar/{d}-{t}", "on_calendar", lambda r=r: rb.on_calendar(r), [r])
    base = dt.datetime(2026, 12, 9, 12, 30)        # a Wednesday
    for d, t, now in [("any", "04:00", base), ("any", "13:00", base), ("any", "12:30", base), ("wed", "12:31", base),
                      ("wed", "12:30", base), ("wed", "04:00", base), ("mon", "04:00", base), ("sun", "00:00", base),
                      ("any", "00:00", dt.datetime(2026, 12, 31, 23, 59, 59)), ("fri", "04:00", dt.datetime(2026, 2, 26, 5)),
                      ("tue", "04:00", dt.datetime(2026, 12, 8, 3, 59, 59, 999))]:
        r = cfg.RebootConfig(True, d, t)
        R.case(f"next_run/{d}-{t}-{now.isoformat()}", "next_run", lambda r=r, now=now: rb.next_run(r, now), [r, now])

    # units
    for r in [cfg.RebootConfig(), cfg.RebootConfig(False, "sat", "02:15")]:
        with substituting((rb.REPO, "<repo>")):
            R.case(f"units/{r.day}-{r.time}", "units", lambda r=r: rb.units(r), [r],
                   setup={"note": "<repo> is the checkout (cfg.REPO_ROOT)"})
    R.case("constants/texts", "GRUB_DROPIN_TEXT, SYSCTL_TEXT, WATCHDOG_TEXT, MARK",
           lambda: {"GRUB_DROPIN_TEXT": rb.GRUB_DROPIN_TEXT, "SYSCTL_TEXT": rb.SYSCTL_TEXT,
                    "WATCHDOG_TEXT": rb.WATCHDOG_TEXT, "MARK": rb.MARK, "NOTICE_HOURS": rb.NOTICE_HOURS,
                    "NOW_DELAY": rb.NOW_DELAY, "CHECK_FOR": rb.CHECK_FOR, "CHECK_EVERY": rb.CHECK_EVERY,
                    "HISTORY": rb.HISTORY, "GRUB_WRITABLE": rb.GRUB_WRITABLE, "NOW_UNIT": rb.NOW_UNIT})

    # Where.under
    R.case("Where.under", "Where.under", lambda: rb.Where.under(Path("/r")), ["/r"],
           setup={"env": "hermetic: TINYGUY_REBOOT_STATE, TINYGUY_REBOOT_NOTICE, TINYGUY_SERVE_DB, "
                         "TINYGUY_MACHINE_CONFIG in <hermetic>"})

    # _result / busy
    R.case("_result/full", "_result", lambda: rb._result({"kernel": "k", "previous": "p", "actor": "a", "kind": "now",
                                                         "started": 5, "extra": 1}, "kept", ["r"]),
           [{"kernel": "k", "previous": "p", "actor": "a", "kind": "now", "started": 5, "extra": 1}, "kept", ["r"]])
    R.case("_result/empty", "_result", lambda: rb._result({}, "unknown", []), [{}, "unknown", []])
    for k, st in {"none": {}, "same-boot": {"attempt": {"boot_id": "boot-1", "started": 0}},
                  "recent": {"attempt": {"boot_id": "x", "started": FIXED_NOW - 3599}},
                  "hour-old": {"attempt": {"boot_id": "x", "started": FIXED_NOW - 3600}},
                  "old": {"attempt": {"boot_id": "x"}}, "pending": {"pending": {"at": 1}},
                  "pending-none": {"pending": None}, "both": {"attempt": {"boot_id": "boot-1"}, "pending": {"at": 1}}}.items():
        machine_case(R, f"busy/{k}", "busy", lambda m, st=st: rb.busy(m, st), record_args=["<machine>", st])

    # checks / signed
    machine_case(R, "checks/all-pass", "checks", lambda m: rb.checks(m, NEW, OLD), record_args=["<machine>", NEW, OLD])
    machine_case(R, "checks/same-kernel", "checks", lambda m: rb.checks(m, OLD, OLD), record_args=["<machine>", OLD, OLD])
    machine_case(R, "checks/grub-not-set-up", "checks", lambda m: rb.checks(m, NEW, OLD), grub=GRUB_SAMPLE,
                 record_args=["<machine>", NEW, OLD])
    machine_case(R, "checks/no-grub", "checks", lambda m: rb.checks(m, NEW, OLD),
                 prep=lambda m: m.w.grub_cfg.unlink(), setup={"grub_cfg": None}, record_args=["<machine>", NEW, OLD])
    machine_case(R, "checks/no-grub-upgrade-running", "checks", lambda m: rb.checks(m, NEW, OLD),
                 prep=lambda m: m.w.grub_cfg.unlink(), setup={"grub_cfg": None, "upgrade_running": True},
                 record_args=["<machine>", NEW, OLD])
    machine_case(R, "checks/upgrade-running", "checks", lambda m: rb.checks(m, NEW, OLD),
                 setup={"upgrade_running": True}, record_args=["<machine>", NEW, OLD])

    def missing_prep(m):
        (m.w.boot / f"initrd.img-{NEW}").unlink()
        with open(m.w.boot / f"initrd.img-{OLD}", "r+b") as f:
            f.truncate(60 << 20)
        m.free = 10 << 20
        m.w.grub_cfg.write_text(set_up().replace(f"gnulinux-{NEW}-advanced", "gnulinux-other-advanced")
                                .replace(f"vmlinuz-{NEW}", "vmlinuz-other"))
    machine_case(R, "checks/missing-files-entry-space", "checks", lambda m: rb.checks(m, NEW, OLD), prep=missing_prep,
                 setup={"removed": [f"boot/initrd.img-{NEW}"], f"boot/initrd.img-{OLD}": "60 MiB",
                        "boot_free": 10 << 20, "grub_cfg": f"set_up(sample) with gnulinux-{NEW}-advanced -> "
                        f"gnulinux-other-advanced and vmlinuz-{NEW} -> vmlinuz-other"},
                 record_args=["<machine>", NEW, OLD])

    def empty_prep(m):
        (m.w.boot / f"vmlinuz-{NEW}").write_bytes(b"")
        (m.w.boot / f"initrd.img-{NEW}").write_bytes(b"")
    machine_case(R, "checks/empty-files", "checks", lambda m: rb.checks(m, NEW, OLD), prep=empty_prep,
                 setup={"empty": [f"boot/vmlinuz-{NEW}", f"boot/initrd.img-{NEW}"]}, record_args=["<machine>", NEW, OLD])

    def no_initrds(m):
        for f in m.w.boot.glob("initrd.img-*"):
            f.unlink()
        m.free = 70 << 20
    machine_case(R, "checks/no-initrds-default-64mb", "checks", lambda m: rb.checks(m, NEW, OLD), prep=no_initrds,
                 setup={"removed": "every boot/initrd.img-*", "boot_free": 70 << 20}, record_args=["<machine>", NEW, OLD])
    machine_case(R, "checks/no-running-entry", "checks", lambda m: rb.checks(m, NEW, "6.0.0-1-amd64"),
                 record_args=["<machine>", NEW, "6.0.0-1-amd64"])

    def no_programs(m):
        m.programs = set()
    machine_case(R, "checks/no-grub-programs", "checks", lambda m: rb.checks(m, NEW, OLD), prep=no_programs,
                 setup={"programs": []}, record_args=["<machine>", NEW, OLD])
    for fs in (("ext4", "/dev/mapper/vg-boot"), ("btrfs", "/dev/sda2"), ("ext4", "/dev/md0"), ("", ""), ("vfat", "/dev/sda1"),
               ("xfs", "/dev/sda2"), ("ext2", "/dev/md127p1")):
        machine_case(R, f"checks/fs-{fs[0] or 'none'}-{fs[1] or 'none'}", "checks", lambda m: rb.checks(m, NEW, OLD),
                     prep=lambda m, fs=fs: setattr(m, "fs", fs), setup={"boot_fs": list(fs)},
                     record_args=["<machine>", NEW, OLD])

    def sb(answers, programs=("sbverify",)):
        def p(m):
            m.sb = True
            m.programs |= set(programs)
            m.answers.update(answers)
        return p
    machine_case(R, "checks/secure-boot-sbverify-signed", "checks", lambda m: rb.checks(m, NEW, OLD),
                 prep=sb({"sbverify": (0, "image signature issuers:\n - /CN=Debian Secure Boot CA\nsignature 1\n")}),
                 setup={"secure_boot": True, "programs+": ["sbverify"],
                        "answers": {"sbverify": [0, "image signature issuers:\n - /CN=Debian Secure Boot CA\nsignature 1\n"]}},
                 record_args=["<machine>", NEW, OLD])
    machine_case(R, "checks/secure-boot-sbverify-unsigned", "checks", lambda m: rb.checks(m, NEW, OLD),
                 prep=sb({"sbverify": (1, "No signature table present")}),
                 setup={"secure_boot": True, "programs+": ["sbverify"], "answers": {"sbverify": [1, "No signature table present"]}},
                 record_args=["<machine>", NEW, OLD])
    machine_case(R, "checks/secure-boot-sbverify-rc0-no-signature", "checks", lambda m: rb.checks(m, NEW, OLD),
                 prep=sb({"sbverify": (0, "image signature issuers:\n")}),
                 setup={"secure_boot": True, "programs+": ["sbverify"], "answers": {"sbverify": [0, "image signature issuers:\n"]}},
                 record_args=["<machine>", NEW, OLD])

    def dpkg(s_ans, w_ans):
        def p(m):
            m.sb = True
            answers = {("dpkg-query", "-S"): s_ans, ("dpkg-query", "-W"): w_ans}

            def ask(args, timeout=30):
                m.ran.append(list(args))
                return answers.get(tuple(args[:2]), (1, ""))
            m.ask = ask
        return p
    for k, s_ans, w_ans in [("signed", (0, f"linux-image-{NEW}: /boot/vmlinuz-{NEW}"), (0, "linux-signed-amd64")),
                            ("unsigned-source", (0, f"linux-image-{NEW}: /boot/vmlinuz-{NEW}"), (0, "linux")),
                            ("unsigned-pkg", (0, f"linux-image-{NEW}-unsigned: /boot/vmlinuz-{NEW}"), (0, "linux-signed-amd64")),
                            ("no-package", (1, "no path found"), (0, "")),
                            ("w-fails", (0, f"linux-image-{NEW}: x"), (1, "")),
                            ("empty-pkg", (0, ": x"), (0, "linux-signed"))]:
        machine_case(R, f"checks/secure-boot-dpkg-{k}", "checks", lambda m: rb.checks(m, NEW, OLD), prep=dpkg(s_ans, w_ans),
                     setup={"secure_boot": True, "ask": "answers by (args[0], args[1]); else [1, '']",
                            "answers": {"dpkg-query -S": list(s_ans), "dpkg-query -W": list(w_ans)}},
                     record_args=["<machine>", NEW, OLD])
    machine_case(R, "signed/sbverify-direct", "signed", lambda m: rb.signed(m, m.w.boot / f"vmlinuz-{NEW}"),
                 prep=sb({"sbverify": (0, "signature 12\n")}),
                 setup={"programs+": ["sbverify"], "answers": {"sbverify": [0, "signature 12\n"]}},
                 record_args=["<machine>", f"<root>/boot/vmlinuz-{NEW}"])
    machine_case(R, "checks/secure-boot-no-image", "checks", lambda m: rb.checks(m, NEW, OLD),
                 prep=lambda m: (sb({"sbverify": (1, "x")})(m), (m.w.boot / f"vmlinuz-{NEW}").unlink()),
                 setup={"secure_boot": True, "removed": [f"boot/vmlinuz-{NEW}"], "programs+": ["sbverify"],
                        "answers": {"sbverify": [1, "x"]}}, record_args=["<machine>", NEW, OLD])

    # needed / running_sites
    machine_case(R, "needed/yes", "needed", lambda m: rb.needed(m))
    machine_case(R, "needed/no-file", "needed", lambda m: rb.needed(m), prep=lambda m: m.w.reboot_required.unlink(),
                 setup={"removed": ["run/reboot-required"]})
    machine_case(R, "needed/running-newest", "needed", lambda m: rb.needed(m), release=NEW)

    def serve_db(text, ports):
        def p(m):
            m.w.serve_db.parent.mkdir(parents=True, exist_ok=True)
            if text is not None:
                m.w.serve_db.write_text(text)
            m.ports = set(ports)
        return p
    sites_json = json.dumps({"sites": {"web-bob": {"port": 7000}, "api-bob": {"port": "7010"}, "bad": {"port": "x"},
                                       "none": {}, "zed": {"port": 7020}}})
    for k, text, ports in [("some", sites_json, [7000, 7010]), ("none-listening", sites_json, []),
                           ("no-file", None, [7000]), ("invalid", "nope", []), ("sites-list", '{"sites": []}', []),
                           ("top-list", "[1]", [])]:
        machine_case(R, f"running_sites/{k}", "running_sites", lambda m: rb.running_sites(m), prep=serve_db(text, ports),
                     setup={"serve.json": text, "ports": ports})

    # health / sites_down
    for down in [[], ["tailscale"], ["dashboard", "helper"], ["tailscale", "dashboard", "helper", "edge"], ["edge"]]:
        machine_case(R, f"health/{'-'.join(down) or 'all-up'}", "health", lambda m: rb.health(m, []),
                     prep=lambda m, down=down: setattr(m, "down", set(down)), setup={"down": down},
                     record_args=["<machine>", []])
    sites = [{"site": "a", "port": 7000}, {"site": "b", "port": "7010"}]
    machine_case(R, "sites_down/one", "sites_down", lambda m: rb.sites_down(m, sites),
                 prep=lambda m: setattr(m, "ports", {7000}), setup={"ports": [7000]}, record_args=["<machine>", sites])

    # restart
    def with_sites(m):
        serve_db(json.dumps({"sites": {"web-bob": {"port": 7000}, "api-bob": {"port": 7010}}}), [7000])(m)
    machine_case(R, "restart/new-kernel", "restart", lambda m: rb.restart(m, "alice@example.com", "now"), prep=with_sites,
                 setup={"serve.json": {"sites": {"web-bob": {"port": 7000}, "api-bob": {"port": 7010}}}, "ports": [7000]},
                 record_args=["<machine>", "alice@example.com", "now"])
    machine_case(R, "restart/same-kernel", "restart", lambda m: rb.restart(m, "alice@example.com", "now"), release=NEW,
                 record_args=["<machine>", "alice@example.com", "now"])
    machine_case(R, "restart/schedule-kind", "restart", lambda m: rb.restart(m, "schedule", "schedule"),
                 record_args=["<machine>", "schedule", "schedule"])

    def refuse_prep(m):
        (m.w.boot / f"vmlinuz-{NEW}").unlink()
        (m.w.boot / f"initrd.img-{NEW}").unlink()
        (m.w.boot / f"vmlinuz-{OLD}").unlink()
    machine_case(R, "restart/refused-schedule", "restart", lambda m: rb.restart(m, "schedule", "schedule"), prep=refuse_prep,
                 setup={"removed": [f"boot/vmlinuz-{NEW}", f"boot/initrd.img-{NEW}", f"boot/vmlinuz-{OLD}"]},
                 record_args=["<machine>", "schedule", "schedule"])

    def refuse_twice(m):
        (m.w.boot / f"initrd.img-{NEW}").unlink()
        rb.restart(m, "schedule", "schedule")
    machine_case(R, "restart/refused-schedule-second-time-no-email", "restart",
                 lambda m: rb.restart(m, "schedule", "schedule"), prep=refuse_twice,
                 setup={"removed": [f"boot/initrd.img-{NEW}"], "before": "restart(m, 'schedule', 'schedule') once already"},
                 record_args=["<machine>", "schedule", "schedule"])
    machine_case(R, "restart/refused-now-no-email", "restart", lambda m: rb.restart(m, "alice@example.com", "now"),
                 prep=lambda m: (m.w.boot / f"initrd.img-{NEW}").unlink(), setup={"removed": [f"boot/initrd.img-{NEW}"]},
                 record_args=["<machine>", "alice@example.com", "now"])
    machine_case(R, "restart/one-at-a-time", "restart", lambda m: rb.restart(m, "bob@example.com", "now"),
                 prep=lambda m: rb.restart(m, "alice@example.com", "now"),
                 setup={"before": "restart(m, 'alice@example.com', 'now') succeeded"},
                 record_args=["<machine>", "bob@example.com", "now"])

    def stale(m):
        rb.restart(m, "alice@example.com", "now")
        m.bootid, m.clock = "boot-2", m.clock + 7200
    machine_case(R, "restart/stale-attempt", "restart", lambda m: rb.restart(m, "alice@example.com", "now"), prep=stale,
                 setup={"before": "restart(m, 'alice@example.com', 'now') succeeded; then boot_id boot-2, clock +7200"},
                 record_args=["<machine>", "alice@example.com", "now"])
    machine_case(R, "restart/grub-reboot-fails", "restart", lambda m: rb.restart(m, "alice@example.com", "now"),
                 prep=lambda m: m.answers.update({"grub-reboot": (1, "error: environment block too small")}),
                 setup={"answers": {"grub-reboot": [1, "error: environment block too small"]}},
                 record_args=["<machine>", "alice@example.com", "now"])
    machine_case(R, "restart/grub-set-default-fails", "restart", lambda m: rb.restart(m, "alice@example.com", "now"),
                 prep=lambda m: m.answers.update({"grub-set-default": (2, "x" * 400)}),
                 setup={"answers": {"grub-set-default": [2, "x" * 400]}},
                 record_args=["<machine>", "alice@example.com", "now"])
    machine_case(R, "restart/dry-run", "restart", lambda m: rb.restart(m, "schedule", "schedule"),
                 prep=lambda m: setattr(m, "dry_run", True), setup={"dry_run": True},
                 record_args=["<machine>", "schedule", "schedule"])

    def pending_prep(m):
        st = {"pending": {"at": FIXED_NOW + 60, "actor": "a@example.com", "kernel": NEW, "previous": OLD}}
        rb.save_state(m, st)
    machine_case(R, "restart/pending-ignored", "restart", lambda m: rb.restart(m, "a@example.com", "now"), prep=pending_prep,
                 setup={"state": {"pending": {"at": FIXED_NOW + 60, "actor": "a@example.com", "kernel": NEW, "previous": OLD}}},
                 record_args=["<machine>", "a@example.com", "now"])

    def long_history(m):
        rb.save_state(m, {"history": [{"result": "kept", "n": i} for i in range(25)]})
    machine_case(R, "restart/history-capped", "restart", lambda m: rb.restart(m, "a@example.com", "now"), prep=long_history,
                 setup={"state": {"history": "25 entries {'result': 'kept', 'n': i}"}},
                 record_args=["<machine>", "a@example.com", "now"])

    # boot_check
    def restarted(m, ports=(7000,)):
        serve_db(json.dumps({"sites": {"web-bob": {"port": 7000}}}), [7000])(m)
        rb.restart(m, "alice@example.com", "now")
        m.bootid, m.kernel, m.clock = "boot-2", NEW, m.clock + 120
        m.ports = set(ports)
    RESTARTED = {"before": "serve.json {'sites': {'web-bob': {'port': 7000}}}, port 7000 up; restart(m, "
                           "'alice@example.com', 'now'); then boot_id boot-2, release NEW, clock +120"}
    machine_case(R, "boot_check/nothing", "boot_check", lambda m: rb.boot_check(m))
    machine_case(R, "boot_check/kept", "boot_check", lambda m: rb.boot_check(m), prep=restarted, setup=RESTARTED)

    def waits(m):
        restarted(m)
        m.down = {"edge"}
        n = {"i": 0}

        def sleep(s):
            n["i"] += 1
            m.clock += s
            if n["i"] == 3:
                m.down = set()
        m.sleep = sleep
    machine_case(R, "boot_check/waits-then-kept", "boot_check", lambda m: rb.boot_check(m), prep=waits,
                 setup={**RESTARTED, "down": ["edge"], "sleep": "the third sleep brings edge back"})
    machine_case(R, "boot_check/site-down-kept", "boot_check", lambda m: rb.boot_check(m),
                 prep=lambda m: restarted(m, ports=()), setup={**RESTARTED, "ports_after": []})

    def slow_site(m):
        restarted(m, ports=())
        real = m.sleep

        def sleep(s):
            real(s)
            m.ports = {7000}
        m.sleep = sleep
    machine_case(R, "boot_check/slow-site", "boot_check", lambda m: rb.boot_check(m), prep=slow_site,
                 setup={**RESTARTED, "ports_after": [], "sleep": "the first sleep brings port 7000 up"})

    def helper_down(m):
        restarted(m)
        m.down = {"helper"}
    machine_case(R, "boot_check/revert", "boot_check", lambda m: rb.boot_check(m), prep=helper_down,
                 setup={**RESTARTED, "down": ["helper"]})

    def reverted_boot(m):
        helper_down(m)
        rb.boot_check(m)
        m.bootid, m.kernel = "boot-3", OLD
    machine_case(R, "boot_check/after-revert", "boot_check", lambda m: rb.boot_check(m), prep=reverted_boot,
                 setup={**RESTARTED, "down": ["helper"], "then": "boot_check(m) (reverting); boot_id boot-3, release OLD"})

    def reverted_wrong(m):
        helper_down(m)
        rb.boot_check(m)
        m.bootid, m.kernel = "boot-3", "6.12.200+deb13-amd64"
    machine_case(R, "boot_check/after-revert-wrong-kernel", "boot_check", lambda m: rb.boot_check(m), prep=reverted_wrong,
                 setup={**RESTARTED, "down": ["helper"],
                        "then": "boot_check(m) (reverting); boot_id boot-3, release 6.12.200+deb13-amd64"})
    machine_case(R, "boot_check/new-kernel-never-came-up", "boot_check", lambda m: rb.boot_check(m),
                 prep=lambda m: (restarted(m), setattr(m, "kernel", OLD)), setup={**RESTARTED, "release_after": OLD})

    def same_fail(m):
        rb.restart(m, "alice@example.com", "now")
        m.bootid = "boot-2"
        m.down = {"tailscale"}
    machine_case(R, "boot_check/same-kernel-failed", "boot_check", lambda m: rb.boot_check(m), prep=same_fail, release=NEW,
                 setup={"before": "restart(m, 'alice@example.com', 'now'); boot_id boot-2", "down": ["tailscale"]})
    machine_case(R, "boot_check/not-yet", "boot_check", lambda m: rb.boot_check(m),
                 prep=lambda m: rb.restart(m, "alice@example.com", "now"),
                 setup={"before": "restart(m, 'alice@example.com', 'now')"})

    def never(m):
        rb.restart(m, "alice@example.com", "now")
        m.clock += 4000
    machine_case(R, "boot_check/never-happened", "boot_check", lambda m: rb.boot_check(m), prep=never,
                 setup={"before": "restart(m, 'alice@example.com', 'now'); clock +4000"})

    def left_entry(m):
        restarted(m)
        m.w.grubenv.write_text(f"saved_entry={OLD_ENTRY}\nnext_entry={NEW_ENTRY}\n")
    machine_case(R, "boot_check/one-time-entry-left", "boot_check", lambda m: rb.boot_check(m), prep=left_entry,
                 setup={**RESTARTED, "grubenv_after": f"saved_entry={OLD_ENTRY}\\nnext_entry={NEW_ENTRY}\\n"})

    def kept_set_default_fails(m):
        restarted(m)
        m.answers["grub-set-default"] = (1, "cannot write")
    machine_case(R, "boot_check/kept-set-default-fails", "boot_check", lambda m: rb.boot_check(m),
                 prep=kept_set_default_fails, setup={**RESTARTED, "answers": {"grub-set-default": [1, "cannot write"]}})

    def kept_no_entry(m):
        restarted(m)
        m.w.grub_cfg.write_text(set_up().replace(f"vmlinuz-{NEW}", "vmlinuz-other"))
    machine_case(R, "boot_check/kept-no-menu-entry", "boot_check", lambda m: rb.boot_check(m), prep=kept_no_entry,
                 setup={**RESTARTED, "grub_cfg_after": f"set_up(sample) with vmlinuz-{NEW} -> vmlinuz-other"})

    def dry(m):
        restarted(m)
        m.dry_run = True
    machine_case(R, "boot_check/dry-run", "boot_check", lambda m: rb.boot_check(m), prep=dry,
                 setup={**RESTARTED, "dry_run": True})

    # scheduled
    with mock.patch.object(rb, "load_settings", return_value=cfg.RebootConfig(auto=False)):
        machine_case(R, "scheduled/off", "scheduled", lambda m: rb.scheduled(m), setup={"settings": {"auto": False}})
    machine_case(R, "scheduled/not-needed", "scheduled", lambda m: rb.scheduled(m), release=NEW)
    machine_case(R, "scheduled/not-asked", "scheduled", lambda m: rb.scheduled(m),
                 prep=lambda m: m.w.reboot_required.unlink(), setup={"removed": ["run/reboot-required"]})
    machine_case(R, "scheduled/due", "scheduled", lambda m: rb.scheduled(m))

    def went_back(m):
        rb.save_state(m, {"history": [{"kernel": NEW, "previous": OLD, "result": "reverted", "reasons": ["x"]}]})
    machine_case(R, "scheduled/went-back-before", "scheduled", lambda m: rb.scheduled(m), prep=went_back,
                 setup={"state": {"history": [{"kernel": NEW, "previous": OLD, "result": "reverted", "reasons": ["x"]}]}})
    machine_case(R, "scheduled/dry-run", "scheduled", lambda m: rb.scheduled(m), prep=lambda m: setattr(m, "dry_run", True),
                 setup={"dry_run": True})
    machine_case(R, "scheduled/refused", "scheduled", lambda m: rb.scheduled(m),
                 prep=lambda m: (m.w.boot / f"initrd.img-{NEW}").unlink(), setup={"removed": [f"boot/initrd.img-{NEW}"]})

    def canceled_tonight(m):
        m.clock = dt.datetime(2026, 12, 7, 12, 0).timestamp()
        rb.cancel(m, "alice@example.com")
        m.clock = dt.datetime(2026, 12, 8, 4, 0).timestamp()
    machine_case(R, "scheduled/canceled-tonight", "scheduled", lambda m: rb.scheduled(m), prep=canceled_tonight,
                 setup={"before": "clock 2026-12-07T12:00Z; cancel(m, 'alice@example.com'); clock 2026-12-08T04:00Z"})

    # start_now / reboot_now_due / cancel
    machine_case(R, "start_now/ok", "start_now", lambda m: rb.start_now(m, "alice@example.com"),
                 record_args=["<machine>", "alice@example.com"])
    machine_case(R, "start_now/delay", "start_now", lambda m: rb.start_now(m, "alice@example.com", delay=5),
                 record_args=["<machine>", "alice@example.com"], kwargs={"delay": 5})
    machine_case(R, "start_now/already-counting", "start_now", lambda m: rb.start_now(m, "bob@example.com"),
                 prep=lambda m: rb.start_now(m, "alice@example.com"), setup={"before": "start_now(m, 'alice@example.com')"},
                 record_args=["<machine>", "bob@example.com"])
    machine_case(R, "start_now/in-progress", "start_now", lambda m: rb.start_now(m, "bob@example.com"),
                 prep=lambda m: rb.restart(m, "alice@example.com", "now"),
                 setup={"before": "restart(m, 'alice@example.com', 'now')"}, record_args=["<machine>", "bob@example.com"])
    machine_case(R, "start_now/refused", "start_now", lambda m: rb.start_now(m, "alice@example.com"), grub=GRUB_SAMPLE,
                 record_args=["<machine>", "alice@example.com"])
    machine_case(R, "start_now/systemd-run-fails", "start_now", lambda m: rb.start_now(m, "alice@example.com"),
                 prep=lambda m: m.answers.update({"systemd-run": (1, "Failed to start transient timer unit")}),
                 setup={"answers": {"systemd-run": [1, "Failed to start transient timer unit"]}},
                 record_args=["<machine>", "alice@example.com"])
    machine_case(R, "reboot_now_due/none", "reboot_now_due", lambda m: rb.reboot_now_due(m))
    machine_case(R, "reboot_now_due/due", "reboot_now_due", lambda m: rb.reboot_now_due(m),
                 prep=lambda m: rb.start_now(m, "alice@example.com"), setup={"before": "start_now(m, 'alice@example.com')"})

    def due_refused(m):
        rb.start_now(m, "alice@example.com")
        (m.w.boot / f"initrd.img-{NEW}").unlink()
    machine_case(R, "reboot_now_due/refused", "reboot_now_due", lambda m: rb.reboot_now_due(m), prep=due_refused,
                 setup={"before": "start_now(m, 'alice@example.com')", "removed": [f"boot/initrd.img-{NEW}"]})
    machine_case(R, "cancel/pending", "cancel", lambda m: rb.cancel(m, "bob@example.com"),
                 prep=lambda m: rb.start_now(m, "alice@example.com"), setup={"before": "start_now(m, 'alice@example.com')"},
                 record_args=["<machine>", "bob@example.com"])
    for when in [dt.datetime(2026, 12, 7, 12, 0), dt.datetime(2026, 12, 7, 3, 0), dt.datetime(2026, 12, 7, 4, 0)]:
        machine_case(R, f"cancel/scheduled-{when.isoformat()}", "cancel", lambda m: rb.cancel(m, "alice@example.com"),
                     prep=lambda m, when=when: setattr(m, "clock", when.timestamp()),
                     setup={"clock": when.timestamp(), "settings": "TEMPLATE config's [reboot] (defaults)"},
                     record_args=["<machine>", "alice@example.com"])
    with mock.patch.object(rb, "load_settings", return_value=cfg.RebootConfig(True, "sun", "02:00")):
        machine_case(R, "cancel/scheduled-weekly", "cancel", lambda m: rb.cancel(m, "alice@example.com"),
                     prep=lambda m: setattr(m, "clock", dt.datetime(2026, 12, 9, 12, 0).timestamp()),
                     setup={"clock": dt.datetime(2026, 12, 9, 12, 0).timestamp(),
                            "settings": {"auto": True, "day": "sun", "time": "02:00"}},
                     record_args=["<machine>", "alice@example.com"])
    machine_case(R, "cancel/undo", "cancel", lambda m: rb.cancel(m, "alice@example.com", undo=True),
                 prep=lambda m: rb.cancel(m, "alice@example.com"), setup={"before": "cancel(m, 'alice@example.com')"},
                 record_args=["<machine>", "alice@example.com"], kwargs={"undo": True})

    # notice
    def notice_case(name, pub, r, release, now, boot_id="boot-1", required=True, files=None):
        root = fresh("rb-notice-" + name)
        w = rb.Where.under(root)
        if pub is not None:
            w.notice.parent.mkdir(parents=True, exist_ok=True)
            w.notice.write_text(pub if isinstance(pub, str) else json.dumps(pub))
        w.boot_id.parent.mkdir(parents=True, exist_ok=True)
        if boot_id is not None:
            w.boot_id.write_text(boot_id + "\n")
        w.boot.mkdir(parents=True, exist_ok=True)
        for k in (files if files is not None else [OLD, NEW]):
            (w.boot / f"vmlinuz-{k}").write_text("k")
        if required:
            w.reboot_required.parent.mkdir(parents=True, exist_ok=True)
            w.reboot_required.write_text("x")
        R.case(f"notice/{name}", "notice", lambda: rb.notice(w, r, release, now),
               record_args=["<where>", r, release, now],
               setup={"reboot-notice.json": pub, "boot_id": boot_id, "reboot_required": required,
                      "kernels": files if files is not None else [OLD, NEW]})
    at4 = dt.datetime(2026, 12, 8, 4, 0).timestamp()
    defr = cfg.RebootConfig()
    notice_case("now-pending", {"pending": {"at": FIXED_NOW + 30, "kernel": NEW}}, defr, OLD, FIXED_NOW)
    notice_case("now-pending-old", {"pending": {"at": FIXED_NOW - 601, "kernel": NEW}}, cfg.RebootConfig(auto=False), OLD, FIXED_NOW)
    notice_case("now-pending-recent-past", {"pending": {"at": FIXED_NOW - 599.5, "kernel": None}}, defr, OLD, FIXED_NOW)
    notice_case("pending-not-dict", {"pending": [1]}, cfg.RebootConfig(auto=False), OLD, FIXED_NOW)
    notice_case("restarting", {"restarting": FIXED_NOW - 10, "boot_id": "boot-1"}, defr, OLD, FIXED_NOW)
    notice_case("restarting-other-boot", {"restarting": FIXED_NOW - 10, "boot_id": "boot-0"}, cfg.RebootConfig(auto=False),
                OLD, FIXED_NOW)
    notice_case("restarting-too-old", {"restarting": FIXED_NOW - 600, "boot_id": "boot-1"}, cfg.RebootConfig(auto=False),
                OLD, FIXED_NOW)
    notice_case("schedule-within", {}, defr, OLD, at4 - 3 * 3600)
    notice_case("schedule-too-far", {}, defr, OLD, at4 - 3 * 3600 - 1)
    notice_case("schedule-skipped", {"skip": "2026-12-08"}, defr, OLD, at4 - 3600)
    notice_case("schedule-auto-off", {}, cfg.RebootConfig(auto=False), OLD, at4 - 3600)
    notice_case("schedule-no-kernel", {}, defr, NEW, at4 - 3600)
    notice_case("schedule-not-required", {}, defr, OLD, at4 - 3600, required=False)
    notice_case("no-notice-file", None, defr, OLD, at4 - 60, boot_id=None)
    notice_case("invalid-notice-file", "[not a dict]", defr, OLD, at4 - 60)

    # watchdog_facts / status
    def wd(m):
        m.answers["systemctl"] = (0, "RuntimeWatchdogUSec=30s\nRebootWatchdogUSec=10min\n")
        m.w.watchdog_dev.parent.mkdir(parents=True, exist_ok=True)
        m.w.watchdog_dev.write_text("")
    machine_case(R, "watchdog_facts/device", "watchdog_facts", lambda m: rb.watchdog_facts(m), prep=wd,
                 setup={"answers": {"systemctl": [0, "RuntimeWatchdogUSec=30s\nRebootWatchdogUSec=10min\n"]},
                        "files": ["dev/watchdog0"]})
    machine_case(R, "watchdog_facts/fails", "watchdog_facts", lambda m: rb.watchdog_facts(m),
                 prep=lambda m: m.answers.update({"systemctl": (1, "A=B")}), setup={"answers": {"systemctl": [1, "A=B"]}})

    def status_prep(m):
        m.w.panic_now.parent.mkdir(parents=True, exist_ok=True)
        m.w.panic_now.write_text("10\n")
        m.w.cmdline.write_text("BOOT_IMAGE=/vmlinuz root=UUID=x ro quiet panic=10\n")
        m.w.reboot_pkgs.write_text("linux-image-6.12.121+deb13-amd64\nlibc6\n")
        m.w.sysctl_file.parent.mkdir(parents=True, exist_ok=True)
        m.w.sysctl_file.write_text(rb.SYSCTL_TEXT)
        rb.save_state(m, {"skip": "2026-12-01", "history": [{"result": "kept", "n": i} for i in range(12)]})
    machine_case(R, "status/full", "status", lambda m: rb.status(m), prep=status_prep,
                 setup={"files": {"proc/sys/kernel/panic": "10\n",
                                  "proc/cmdline": "BOOT_IMAGE=/vmlinuz root=UUID=x ro quiet panic=10\n",
                                  "run/reboot-required.pkgs": "linux-image-6.12.121+deb13-amd64\nlibc6\n",
                                  "etc/sysctl.d/90-tinyguy-panic.conf": "SYSCTL_TEXT"},
                        "state": {"skip": "2026-12-01", "history": "12 entries {'result': 'kept', 'n': i}"},
                        "settings": "TEMPLATE config's [reboot] (defaults)"})

    def status_attempt(m):
        rb.restart(m, "alice@example.com", "now")
        st = rb.read_state(m.w)
        st["skip"] = "2030-01-01"
        rb.save_state(m, st)
    machine_case(R, "status/attempt", "status", lambda m: rb.status(m, cfg.RebootConfig(False, "mon", "05:30")),
                 prep=status_attempt, setup={"before": "restart(m, 'alice@example.com', 'now'); state skip 2030-01-01"},
                 record_args=["<machine>", cfg.RebootConfig(False, "mon", "05:30")])
    machine_case(R, "status/no-grub", "status", lambda m: rb.status(m), release=NEW,
                 prep=lambda m: (m.w.grub_cfg.unlink(), m.w.grubenv.write_text("saved_entry=Debian GNU/Linux\n")),
                 setup={"removed": ["boot/grub/grub.cfg"], "grubenv": "saved_entry=Debian GNU/Linux\n"})
    machine_case(R, "status/saved-by-title", "status", lambda m: rb.status(m),
                 prep=lambda m: m.w.grubenv.write_text("saved_entry=Debian GNU/Linux\n"),
                 setup={"grubenv": "saved_entry=Debian GNU/Linux\n"})

    # setup
    def setup_case(name, prep=None, check=False, release=OLD, grub=None, extra=None):
        def p(m):
            m.programs.add("update-grub")
            if prep:
                prep(m)
        machine_case(R, f"setup/{name}", "setup", lambda m: rb.setup(m, check=check), prep=p, release=release, grub=grub,
                     kwargs={"check": check}, setup=extra)
    setup_case("fresh-check", check=True, grub=GRUB_SAMPLE)
    setup_case("fresh", grub=GRUB_SAMPLE)

    def all_done(m):
        m.w.grub_dropin.parent.mkdir(parents=True, exist_ok=True)
        m.w.grub_dropin.write_text(rb.GRUB_DROPIN_TEXT)
        m.w.sysctl_file.parent.mkdir(parents=True, exist_ok=True)
        m.w.sysctl_file.write_text(rb.SYSCTL_TEXT)
        for n, t in rb.units(rb.load_settings(m.w)).items():
            m.w.unit_dir.mkdir(parents=True, exist_ok=True)
            (m.w.unit_dir / n).write_text(t)
    setup_case("all-done", prep=all_done, extra={"files": "grub dropin, sysctl file, every unit already written",
                                                "systemctl is-enabled": "answers 0"})
    setup_case("all-done-check", prep=all_done, check=True, extra={"files": "as all-done"})

    def all_done_disabled(m):
        all_done(m)
        m.answers["systemctl"] = (1, "")
    setup_case("all-done-not-enabled", prep=all_done_disabled,
               extra={"files": "as all-done", "answers": {"systemctl": [1, ""]}})
    setup_case("no-grub", prep=lambda m: m.w.grub_cfg.unlink(), extra={"removed": ["boot/grub/grub.cfg"]})
    setup_case("no-update-grub", prep=lambda m: m.programs.discard("update-grub"), extra={"programs-": ["update-grub"]})

    def ug_fails(m):
        m.answers["update-grub"] = (1, "grub-mkconfig: error")
    setup_case("update-grub-fails-new", prep=ug_fails, grub=GRUB_SAMPLE,
               extra={"answers": {"update-grub": [1, "grub-mkconfig: error"]}})

    def ug_fails_old(m):
        ug_fails(m)
        m.w.grub_dropin.parent.mkdir(parents=True, exist_ok=True)
        m.w.grub_dropin.write_text("# old\n")
    setup_case("update-grub-fails-old", prep=ug_fails_old, grub=GRUB_SAMPLE,
               extra={"answers": {"update-grub": [1, "grub-mkconfig: error"]}, "grub_dropin": "# old\n"})

    def unknown_saved(m):
        all_done(m)
        m.w.grubenv.write_text("saved_entry=nope\n")
    setup_case("saved-entry-unknown", prep=unknown_saved, extra={"files": "as all-done", "grubenv": "saved_entry=nope\n"})
    setup_case("saved-entry-unknown-check", prep=unknown_saved, check=True,
               extra={"files": "as all-done", "grubenv": "saved_entry=nope\n"})

    def unknown_saved_fail(m):
        unknown_saved(m)
        m.answers["grub-set-default"] = (1, "denied")
    setup_case("saved-entry-set-fails", prep=unknown_saved_fail,
               extra={"files": "as all-done", "grubenv": "saved_entry=nope\n", "answers": {"grub-set-default": [1, "denied"]}})
    setup_case("no-running-entry", prep=lambda m: (all_done(m), m.w.grubenv.write_text("")), release="6.0.0-1-amd64",
               extra={"files": "as all-done", "grubenv": ""})

    def watchdog(m):
        all_done(m)
        m.w.watchdog_dev.parent.mkdir(parents=True, exist_ok=True)
        m.w.watchdog_dev.write_text("")
    setup_case("watchdog-new", prep=watchdog, extra={"files": "as all-done, and dev/watchdog0"})
    setup_case("watchdog-new-check", prep=watchdog, check=True, extra={"files": "as all-done, and dev/watchdog0"})

    def watchdog_done(m):
        watchdog(m)
        m.w.watchdog_dropin.parent.mkdir(parents=True, exist_ok=True)
        m.w.watchdog_dropin.write_text(rb.WATCHDOG_TEXT)
    setup_case("watchdog-done", prep=watchdog_done, extra={"files": "as all-done, dev/watchdog0, the watchdog drop-in"})

    def stale_dropin(m):
        all_done(m)
        m.w.watchdog_dropin.parent.mkdir(parents=True, exist_ok=True)
        m.w.watchdog_dropin.write_text(rb.WATCHDOG_TEXT)
    setup_case("watchdog-dropin-without-device", prep=stale_dropin, extra={"files": "as all-done, the watchdog drop-in"})
    setup_case("watchdog-dropin-without-device-check", prep=stale_dropin, check=True,
               extra={"files": "as all-done, the watchdog drop-in"})

    def sysctl_fails(m):
        all_done(m)
        m.w.sysctl_file.unlink()
        m.answers["sysctl"] = (255, "sysctl: permission denied on key kernel.panic")
    setup_case("sysctl-fails", prep=sysctl_fails,
               extra={"files": "as all-done without the sysctl file",
                      "answers": {"sysctl": [255, "sysctl: permission denied on key kernel.panic"]}})
    with mock.patch.object(rb, "load_settings", return_value=cfg.RebootConfig(False, "any", "04:00")):
        setup_case("auto-off-enabled", prep=all_done, extra={"files": "as all-done (units for auto on)",
                                                             "settings": {"auto": False}})

    # write_timer
    def wt(name, r, timer_text, enabled_rc):
        def p(m):
            if timer_text is not None:
                m.w.unit_dir.mkdir(parents=True, exist_ok=True)
                (m.w.unit_dir / "tinyguy-reboot.timer").write_text(timer_text)
            m.answers["systemctl"] = (enabled_rc, "")
        machine_case(R, f"write_timer/{name}", "write_timer", lambda m: rb.write_timer(m, r), prep=p,
                     record_args=["<machine>", r],
                     setup={"timer_file": "units(r)'s" if timer_text == rb.units(r)["tinyguy-reboot.timer"] else timer_text,
                            "answers": {"systemctl": [enabled_rc, ""]}})
    on, off = cfg.RebootConfig(), cfg.RebootConfig(auto=False)
    wt("new-on", on, None, 1)
    wt("same-on-enabled", on, rb.units(on)["tinyguy-reboot.timer"], 0)
    wt("same-on-disabled", on, rb.units(on)["tinyguy-reboot.timer"], 1)
    wt("changed-on-enabled", on, "old", 0)
    wt("same-off-enabled", off, rb.units(off)["tinyguy-reboot.timer"], 0)
    wt("same-off-disabled", off, rb.units(off)["tinyguy-reboot.timer"], 1)
    wt("changed-off-disabled", off, "old", 1)

    # tell_admins without mail set up (the real one)
    root = fresh("rb-tell")
    m = FakeMachine(root)
    from tinyguy import mail
    with mock.patch.object(mail, "read_env", return_value={}):
        R.case("tell_admins/no-mail", "tell_admins", lambda: rb.tell_admins(m, "s", "b"), record_args=["<machine>", "s", "b"],
               setup={"mail.env": None})

    # save_state on its own
    def save_prep(m):
        pass
    machine_case(R, "save_state/public-parts", "save_state", lambda m: rb.save_state(m, {
        "skip": "2026-12-08", "pending": {"at": 5, "kernel": NEW, "actor": "alice@example.com", "previous": OLD},
        "attempt": {"boot_id": "boot-1", "started": 4, "actor": "alice@example.com"}, "history": list(range(30))}),
                 record_args=["<machine>", {"skip": "2026-12-08", "pending": {"at": 5, "kernel": NEW,
                                                                              "actor": "alice@example.com", "previous": OLD},
                                            "attempt": {"boot_id": "boot-1", "started": 4, "actor": "alice@example.com"},
                                            "history": list(range(30))}])
    machine_case(R, "save_state/other-boot", "save_state", lambda m: rb.save_state(m, {"attempt": {"boot_id": "boot-0"}}),
                 record_args=["<machine>", {"attempt": {"boot_id": "boot-0"}}])

    # read_state with odd files
    for k, text in {"list": "[1,2]", "invalid": "{", "missing": None}.items():
        root = fresh(f"rb-rs-{k}")
        w = rb.Where.under(root)
        if text is not None:
            w.state.parent.mkdir(parents=True, exist_ok=True)
            w.state.write_text(text)
            w.notice.write_text(text)
        R.case(f"read_state/{k}", "read_state", lambda w=w: rb.read_state(w), record_args=["<where>"], setup={"reboot.json": text})
        R.case(f"read_notice_file/{k}", "read_notice_file", lambda w=w: rb.read_notice_file(w), record_args=["<where>"],
               setup={"reboot-notice.json": text})

    # main: the root refusal and status via argparse
    with mock.patch.object(rb.os, "geteuid", return_value=1000):
        for argv in (["setup"], ["scheduled"], ["now"], ["boot-check"]):
            R.case(f"main/not-root-{argv[0]}", "main", lambda argv=argv: capture(lambda: rb.main(argv)), [argv],
                   setup={"euid": 1000})
    R.case("main/bad-choice", "main", lambda: capture(lambda: rb.main(["bogus"])), [["bogus"]])

    return R.write("reboot.json",
                   "Machine's real methods (subprocess, /proc, sockets, systemctl, docker, apt) are not recorded: every "
                   "scenario uses the FakeMachine described in fakes. Real audit (logger) and email (mail.send) are "
                   "replaced. main() is recorded only for the not-root refusal and argparse errors; its root paths need "
                   "a real machine.")


# ================================================================== cleanup.py
def git(cwd: Path, *args: str) -> str:
    return subprocess.run(["git", *args], cwd=cwd, check=True, capture_output=True, text=True).stdout


def pushed_clone(root: Path, name: str, files: dict | None = None) -> Path:
    origin = root / f"{name}-origin.git"
    git(root, "init", "-q", "--bare", "-b", "main", str(origin))
    copy = root / "home" / "projects" / name
    copy.parent.mkdir(parents=True, exist_ok=True)
    git(root, "clone", "-q", str(origin), str(copy))
    git(copy, "checkout", "-q", "-b", "main")
    for p, t in (files or {"README.md": "hello\n", "app.py": "print('hi')\n"}).items():
        f = copy / p
        f.parent.mkdir(parents=True, exist_ok=True)
        f.write_bytes(t) if isinstance(t, bytes) else f.write_text(t)
    git(copy, "add", "-A")
    git(copy, "commit", "-q", "-m", "first")
    git(copy, "push", "-q", "-u", "origin", "main")
    return copy


def record_cleanup() -> int:
    R = Rec("tinyguy.cleanup", {
        "git": "real git repositories in a temporary folder; author/committer t <t@example.com>, dates "
               "2026-01-02T03:04:05Z (GIT_AUTHOR_DATE/GIT_COMMITTER_DATE), so hashes are stable; default branch main",
        "teardown": "cleanup._run replaced: records every command in after.commands and answers setup.run_answers "
                    "(by the first two words) or (0, '', ''); shutil.which('docker') answers setup.docker_on_path; "
                    "serve.started_here answers set()",
    })

    # settings
    for k, text in {"missing": None, "on": '{"on": true}', "off": '{"on": false, "grace_days": 30}',
                    "on-string": '{"on": "true"}', "grace-0": '{"on": true, "grace_days": 0}',
                    "grace-365": '{"grace_days": 365}', "grace-366": '{"grace_days": 366}',
                    "grace-bool": '{"grace_days": true}', "grace-float": '{"grace_days": 7.5}',
                    "grace-string": '{"grace_days": "10"}', "list": "[1]", "invalid": "{",
                    "changed": '{"on": true, "changed_by": "alice@example.com", "changed_at": 1765000000}',
                    "changed-bad": '{"changed_by": 5, "changed_at": -1}', "changed-at-bool": '{"changed_at": true}',
                    "changed-at-float": '{"changed_at": 1.5}', "changed-by-long": json.dumps({"changed_by": "x" * 300}),
                    "null": "null"}.items():
        root = fresh(f"cl-set-{k}")
        f = root / "cleanup.json"
        if text is not None:
            f.write_text(text)
        R.case(f"read_settings/{k}", "read_settings", lambda f=f: cleanup.read_settings(f), record_args=["<root>/cleanup.json"],
               setup={"cleanup.json": text})
    for s in [cleanup.Settings(), cleanup.Settings(True, 30, "alice@example.com", 5)]:
        root = fresh("cl-write")
        f = root / "cleanup.json"
        R.case(f"write_settings/{s.on}-{s.grace_days}", "write_settings", lambda s=s, f=f: cleanup.write_settings(s, f),
               record_args=[s, "<root>/cleanup.json"],
               after=lambda f=f: {"file": f.read_text(), "mode": oct(f.stat().st_mode & 0o777)})
    root = fresh("cl-fresh")
    f = root / "cleanup.json"
    with mock.patch.object(cleanup.time, "time", return_value=FIXED_NOW + 0.9):
        R.case("fresh_install/no-file", "fresh_install", lambda: cleanup.fresh_install(f), record_args=["<root>/cleanup.json"],
               setup={"time": FIXED_NOW + 0.9}, after=lambda: {"file": f.read_text()})
        R.case("fresh_install/file-exists", "fresh_install", lambda: cleanup.fresh_install(f),
               record_args=["<root>/cleanup.json"], setup={"cleanup.json": "the one written by the case before"},
               after=lambda: {"file": f.read_text()})

    # delete_on / day
    for ra, g in [(FIXED_NOW, 7), (FIXED_NOW, 1), (FIXED_NOW, 365), (0, 7), (dt.datetime(2026, 12, 31, 23, 59).timestamp(), 1),
                  (dt.datetime(2028, 2, 28, 0, 0).timestamp(), 1), (dt.datetime(2026, 3, 1, 0, 0).timestamp(), 7),
                  ("1765000000", 7)]:
        s = cleanup.Settings(True, g)
        R.case(f"delete_on/{ra!r}-{g}", "delete_on", lambda ra=ra, s=s: cleanup.delete_on(ra, s), [ra, s],
               setup={"TZ": "UTC"})
    for t in [0, FIXED_NOW, 1_767_225_599, 1_767_225_600, "86400", 1.9]:
        R.case(f"day/{t!r}", "day", lambda t=t: cleanup.day(t), [t], setup={"TZ": "UTC"})

    # read_last / write_last
    for k, text in {"missing": None, "ok": '{"removed": ["a"]}', "list": "[]", "invalid": "x"}.items():
        root = fresh(f"cl-last-{k}")
        f = root / "last.json"
        if text is not None:
            f.write_text(text)
        R.case(f"read_last/{k}", "read_last", lambda f=f: cleanup.read_last(f), record_args=["<root>/last.json"],
               setup={"cleanup-last.json": text})
    root = fresh("cl-wlast")
    f = root / "sub" / "last.json"
    R.case("write_last/new-folder", "write_last", lambda: cleanup.write_last({"b": 1, "a": [2]}, f),
           record_args=[{"b": 1, "a": [2]}, "<root>/sub/last.json"],
           after=lambda: {"file": f.read_text(), "mode": oct(f.stat().st_mode & 0o777)})

    # summary / session_name
    for k, rep in {"off": {"off": True}, "empty": {}, "full": {"removed": ["a", "b"], "kept": ["c"], "waiting": [1, 2, 3],
                                                              "leftovers": [], "catalog": ["x"], "errors": ["e"]},
                   "nulls": {"removed": None, "off": False}}.items():
        R.case(f"summary/{k}", "summary", lambda rep=rep: cleanup.summary(rep), [rep])
    for n in ["web", "web.main", "a:b.c", "plain-name_1", ""]:
        R.case(f"session_name/{n or 'empty'}", "session_name", lambda n=n: cleanup.session_name(n), [n])

    # names
    for n in ["", "../x", ".hidden", "-dash", "a" * 64, "a" * 63, "a/b", "a b", "ok.name_1-2", "é"]:
        root = fresh("cl-name")
        with substituting((root, "<home>")):
            R.case(f"u_blockers/name-{n[:10] or 'empty'}-{len(n)}", "u_blockers",
                   lambda n=n, root=root: cleanup.u_blockers(str(root), n), record_args=["<home>", n],
                   setup={"home": "an empty folder"})
            R.case(f"u_details/name-{n[:10] or 'empty'}-{len(n)}", "u_details",
                   lambda n=n, root=root: cleanup.u_details(str(root), n), record_args=["<home>", n])
            R.case(f"u_item_files/name-{n[:10] or 'empty'}-{len(n)}", "u_item_files",
                   lambda n=n, root=root: cleanup.u_item_files(str(root), n, "commit", "abcdef0"),
                   record_args=["<home>", n, "commit", "abcdef0"])

    # the git scenarios
    scenarios = {}

    def scenario(name, build, desc):
        root = fresh(f"cl-git-{name}")
        copy = build(root)
        scenarios[name] = (root, copy, desc)

    scenario("clean", lambda r: pushed_clone(r, "web"), "a clone with one commit pushed to its origin (main)")

    def modified(r):
        c = pushed_clone(r, "web", {"README.md": "hello\n", "app.py": "print('hi')\n", "gone.txt": "bye\n",
                                    "logo.bin": b"\0\1\2\3" * 10})
        (c / "README.md").write_text("hello\nworld\n")
        (c / "gone.txt").unlink()
        (c / "new.txt").write_text("one\ntwo\nthree")
        (c / "dir").mkdir()
        (c / "dir" / "nested.md").write_text("n\n")
        (c / "blob.bin").write_bytes(b"\0" * 20)
        (c / "added.txt").write_text("a\n")
        git(c, "add", "added.txt")
        (c / "logo.bin").write_bytes(b"\0\x09" * 10)
        (c / ".gitignore").write_text("ignored.log\n")
        (c / "ignored.log").write_text("x\n")
        (c / "empty.txt").write_text("")
        (c / "link").symlink_to("README.md")
        return c
    scenario("working", modified, "pushed clone (README.md, app.py, gone.txt, logo.bin binary); then README.md "
             "modified, gone.txt deleted, logo.bin changed (binary), added.txt staged, untracked: new.txt (no final "
             "newline), dir/nested.md, blob.bin (binary), .gitignore, empty.txt, link (symlink); ignored.log ignored")

    def unpushed(r):
        c = pushed_clone(r, "web")
        (c / "README.md").write_text("v2\n")
        git(c, "commit", "-qam", "second")
        (c / "README.md").write_text("v3\n")
        git(c, "commit", "-qam", "third\x1fwith unit separator")
        git(c, "checkout", "-q", "-b", "feature")
        (c / "f.txt").write_text("f\n")
        git(c, "add", "f.txt")
        git(c, "commit", "-qm", "feature work")
        git(c, "checkout", "-q", "main")
        git(c, "branch", "-q", "same-as-main-origin", "origin/main")
        return c
    scenario("unpushed", unpushed, "pushed clone; then 2 commits on main ('second', 'third\\x1fwith unit separator'), "
             "a never-pushed branch feature (1 more commit, f.txt), a branch same-as-main-origin at origin/main")

    def no_upstream_but_origin(r):
        c = pushed_clone(r, "web")
        git(c, "branch", "-q", "--unset-upstream", "main")
        (c / "x.txt").write_text("x\n")
        git(c, "add", "x.txt")
        git(c, "commit", "-qm", "x")
        return c
    scenario("no-upstream", no_upstream_but_origin, "pushed clone; main's upstream unset; one commit on main (x.txt)")

    def detached(r):
        c = pushed_clone(r, "web")
        git(c, "checkout", "-q", "--detach")
        (c / "d.txt").write_text("d\n")
        git(c, "add", "d.txt")
        git(c, "commit", "-qm", "on a detached head")
        return c
    scenario("detached", detached, "pushed clone; HEAD detached; one commit on it (d.txt)")

    def stash(r):
        c = pushed_clone(r, "web", {"README.md": "hello\n", "pic.bin": b"\0\1" * 5})
        (c / "README.md").write_text("stashed change\n")
        (c / "pic.bin").write_bytes(b"\0\2" * 5)
        (c / "untracked.txt").write_text("u\n")
        git(c, "stash", "push", "-q", "-u", "-m", "wip one")
        (c / "README.md").write_text("second stash\n")
        git(c, "stash", "push", "-q", "-m", "wip two")
        return c
    scenario("stash", stash, "pushed clone (README.md, pic.bin binary); stash@{1}: README.md and pic.bin changed, "
             "untracked.txt (with -u, message 'wip one'); stash@{0}: README.md changed ('wip two')")

    def empty_repo(r):
        c = r / "home" / "projects" / "web"
        c.mkdir(parents=True)
        git(c, "init", "-q", "-b", "main")
        (c / "first.txt").write_text("1\n2\n")
        return c
    scenario("no-commits", empty_repo, "git init, no commits; untracked first.txt")

    def empty_repo_staged(r):
        c = empty_repo(r)
        git(c, "add", "first.txt")
        return c
    scenario("no-commits-staged", empty_repo_staged, "git init, no commits; first.txt staged")

    def not_git(r):
        c = r / "home" / "projects" / "web"
        c.mkdir(parents=True)
        (c / "file").write_text("x")
        return c
    scenario("not-git", not_git, "a folder with a file, no .git")
    scenario("missing", lambda r: r / "home" / "projects" / "web", "no folder")

    for name, (root, copy, desc) in scenarios.items():
        home = root / "home"
        with substituting((root, "<root>")):
            R.case(f"blockers/{name}", "blockers", lambda copy=copy: cleanup.blockers(copy),
                   record_args=["<root>/home/projects/web"], setup={"copy": desc})
            R.case(f"details/{name}", "details", lambda copy=copy: cleanup.details(copy),
                   record_args=["<root>/home/projects/web"], setup={"copy": desc})
            R.case(f"u_blockers/{name}", "u_blockers", lambda home=home: cleanup.u_blockers(str(home), "web"),
                   record_args=["<root>/home", "web"], setup={"copy": desc})
            R.case(f"u_details/{name}", "u_details", lambda home=home: cleanup.u_details(str(home), "web"),
                   record_args=["<root>/home", "web"], setup={"copy": desc})

    # item_files / file_diff
    def commits(copy):
        """Every commit, newest first (topological: the commits share one date)."""
        return git(copy, "rev-list", "--all", "--topo-order").split()

    root, copy, desc = scenarios["unpushed"]
    with substituting((root, "<root>")):
        for h in commits(copy):
            R.case(f"item_files/unpushed/{h[:12]}", "item_files", lambda h=h: cleanup.item_files(copy, "commit", h),
                   record_args=["<root>/home/projects/web", "commit", h], setup={"copy": desc})
            R.case(f"item_files/unpushed/{h[:7]}-short", "item_files",
                   lambda h=h: cleanup.item_files(copy, "commit", h[:7]),
                   record_args=["<root>/home/projects/web", "commit", h[:7]], setup={"copy": desc})
        for ref in ["0000000", "abc", "ZZZZZZZ", "HEAD", "main", "a" * 65]:
            R.case(f"item_files/unpushed/bad-{ref[:8]}-{len(ref)}", "item_files",
                   lambda ref=ref: cleanup.item_files(copy, "commit", ref),
                   record_args=["<root>/home/projects/web", "commit", ref], setup={"copy": desc})
        R.case("item_files/bad-kind", "item_files", lambda: cleanup.item_files(copy, "branch", "main"),
               record_args=["<root>/home/projects/web", "branch", "main"], setup={"copy": desc})
        first = commits(copy)[-1]
        for path in ["README.md", "app.py", "nope.txt"]:
            R.case(f"file_diff/commit-first/{path}", "file_diff", lambda path=path: cleanup.file_diff(copy, "commit", first, path),
                   record_args=["<root>/home/projects/web", "commit", first, path], setup={"copy": desc})
        head = git(copy, "rev-parse", "HEAD").strip()
        R.case("file_diff/commit-head/README.md", "file_diff", lambda: cleanup.file_diff(copy, "commit", head, "README.md"),
               record_args=["<root>/home/projects/web", "commit", head, "README.md"], setup={"copy": desc})
        R.case("file_diff/commit-bad", "file_diff", lambda: cleanup.file_diff(copy, "commit", "0000000", "README.md"),
               record_args=["<root>/home/projects/web", "commit", "0000000", "README.md"], setup={"copy": desc})
        R.case("file_diff/bad-kind", "file_diff", lambda: cleanup.file_diff(copy, "tree", "x", "README.md"),
               record_args=["<root>/home/projects/web", "tree", "x", "README.md"], setup={"copy": desc})
        R.case("u_item_files/unpushed-head", "u_item_files",
               lambda: cleanup.u_item_files(str(root / "home"), "web", "commit", head),
               record_args=["<root>/home", "web", "commit", head], setup={"copy": desc})
        R.case("u_item_files/unpushed-bad", "u_item_files",
               lambda: cleanup.u_item_files(str(root / "home"), "web", "commit", "nothex!"),
               record_args=["<root>/home", "web", "commit", "nothex!"], setup={"copy": desc})
        R.case("u_file_diff/unpushed-head", "u_file_diff",
               lambda: cleanup.u_file_diff(str(root / "home"), "web", "commit", head, "README.md"),
               record_args=["<root>/home", "web", "commit", head, "README.md"], setup={"copy": desc})
        for k, p in {"empty": "", "nul": "a\0b", "long": "a" * 4097, "not-str": 5, "max-len": "a" * 4096}.items():
            R.case(f"u_file_diff/path-{k}", "u_file_diff",
                   lambda p=p: cleanup.u_file_diff(str(root / "home"), "web", "commit", head, p),
                   record_args=["<root>/home", "web", "commit", head, p if k not in ("long", "max-len") else f"'a' * {len(p)}"],
                   setup={"copy": desc})

    root, copy, desc = scenarios["working"]
    with substituting((root, "<root>")):
        for path in ["README.md", "gone.txt", "new.txt", "dir/nested.md", "blob.bin", "added.txt", "logo.bin", "empty.txt",
                     "link", ".gitignore", "app.py", "ignored.log", "missing"]:
            R.case(f"file_diff/working/{path}", "file_diff", lambda path=path: cleanup.file_diff(copy, "working", "", path),
                   record_args=["<root>/home/projects/web", "working", "", path], setup={"copy": desc})
        R.case("u_file_diff/working-README.md", "u_file_diff",
               lambda: cleanup.u_file_diff(str(root / "home"), "web", "working", "", "README.md"),
               record_args=["<root>/home", "web", "working", "", "README.md"], setup={"copy": desc})

    root, copy, desc = scenarios["no-commits"]
    with substituting((root, "<root>")):
        R.case("file_diff/no-commits/first.txt", "file_diff", lambda: cleanup.file_diff(copy, "working", "", "first.txt"),
               record_args=["<root>/home/projects/web", "working", "", "first.txt"], setup={"copy": desc})
    root, copy, desc = scenarios["no-commits-staged"]
    with substituting((root, "<root>")):
        R.case("file_diff/no-commits-staged/first.txt", "file_diff",
               lambda: cleanup.file_diff(copy, "working", "", "first.txt"),
               record_args=["<root>/home/projects/web", "working", "", "first.txt"], setup={"copy": desc})

    root, copy, desc = scenarios["stash"]
    with substituting((root, "<root>")):
        for ref in ["stash@{0}", "stash@{1}", "stash@{2}", "stash@{x}", "stash@{12345}", "refs/stash"]:
            R.case(f"item_files/stash/{ref}", "item_files", lambda ref=ref: cleanup.item_files(copy, "stash", ref),
                   record_args=["<root>/home/projects/web", "stash", ref], setup={"copy": desc})
        for ref, path in [("stash@{1}", "README.md"), ("stash@{1}", "untracked.txt"), ("stash@{1}", "pic.bin"),
                          ("stash@{0}", "README.md"), ("stash@{0}", "untracked.txt"), ("stash@{5}", "README.md")]:
            R.case(f"file_diff/stash/{ref}/{path}", "file_diff",
                   lambda ref=ref, path=path: cleanup.file_diff(copy, "stash", ref, path),
                   record_args=["<root>/home/projects/web", "stash", ref, path], setup={"copy": desc})

    root, copy, desc = scenarios["detached"]
    with substituting((root, "<root>")):
        head = git(copy, "rev-parse", "HEAD").strip()
        R.case("item_files/detached/head", "item_files", lambda: cleanup.item_files(copy, "commit", head),
               record_args=["<root>/home/projects/web", "commit", head], setup={"copy": desc})

    # deleted file in a commit, binary in a commit
    def commit_kinds(r):
        c = pushed_clone(r, "web", {"a.txt": "a\n", "b.bin": b"\0" * 8, "c.txt": "c\n"})
        (c / "a.txt").unlink()
        (c / "b.bin").write_bytes(b"\0\1" * 8)
        (c / "c.txt").write_text("c\nc2\n")
        os.chmod(c / "c.txt", 0o755)
        (c / "d.bin").write_bytes(b"\0\3")
        git(c, "add", "-A")
        git(c, "commit", "-qm", "kinds")
        return c
    root = fresh("cl-git-kinds")
    copy = commit_kinds(root)
    desc = ("pushed clone (a.txt, b.bin binary, c.txt); then one commit 'kinds': a.txt deleted, b.bin changed, c.txt "
            "changed and made executable, d.bin added (binary)")
    with substituting((root, "<root>")):
        head = git(copy, "rev-parse", "HEAD").strip()
        R.case("item_files/kinds", "item_files", lambda: cleanup.item_files(copy, "commit", head),
               record_args=["<root>/home/projects/web", "commit", head], setup={"copy": desc})
        for p in ["a.txt", "b.bin", "c.txt", "d.bin"]:
            R.case(f"file_diff/kinds/{p}", "file_diff", lambda p=p: cleanup.file_diff(copy, "commit", head, p),
                   record_args=["<root>/home/projects/web", "commit", head, p], setup={"copy": desc})
        R.case("details/kinds", "details", lambda: cleanup.details(copy), record_args=["<root>/home/projects/web"],
               setup={"copy": desc})

    # u_leftover_names / u_present
    root = fresh("cl-left")
    home = root / "home"
    sd = home / ".config" / "tinyguy" / "serve"
    for n in ["web", "api.v2", "-bad", "x" * 70]:
        (sd / n).mkdir(parents=True)
    (sd / "afile").write_text("")
    (sd / "linked").symlink_to(sd / "web")
    wants = home / ".config" / "systemd" / "user" / "default.target.wants"
    wants.mkdir(parents=True)
    for f in ["tinyguy-serve@web.service", "tinyguy-rc@web.service", "tinyguy-rc@gone.service",
              "tinyguy-serve@.service", "other.service", "tinyguy-serve@a b.service"]:
        (wants / f).write_text("")
    with substituting((root, "<root>")):
        R.case("u_leftover_names/mixed", "u_leftover_names", lambda: {"names": {k: sorted(v) for k, v in sorted(
            cleanup.u_leftover_names(str(home))["names"].items())}}, record_args=["<root>/home"],
            setup={"state_folders": ["web", "api.v2", "-bad", "x"*70, "afile (a file)", "linked (symlink to web)"],
                   "wants": ["tinyguy-serve@web.service", "tinyguy-rc@web.service", "tinyguy-rc@gone.service",
                             "tinyguy-serve@.service", "other.service", "tinyguy-serve@a b.service"],
                   "note": "names and each list sorted here: Python's order follows the directory listing"})
        R.case("u_leftover_names/nothing", "u_leftover_names", lambda: cleanup.u_leftover_names(str(root / "empty")),
               record_args=["<root>/empty"])
        pj = home / "projects"
        (pj / "here").mkdir(parents=True)
        (pj / ".cloning-coming").mkdir()
        (pj / "link").symlink_to(pj / "here")
        (pj / "dangling").symlink_to(pj / "nowhere")
        R.case("u_present/mixed", "u_present",
               lambda: cleanup.u_present(str(home), ["here", "coming", "link", "dangling", "absent"]),
               record_args=["<root>/home", ["here", "coming", "link", "dangling", "absent"]],
               setup={"projects": ["here/", ".cloning-coming/", "link -> here", "dangling -> nowhere"]})

    # teardown
    def teardown_case(name, build, *, desc, docker_on_path=False, answers=None, others=(), recheck=True, files=None,
                      via_u=False):
        root = fresh(f"cl-td-{name}")
        home = root / "home"
        (home / "projects").mkdir(parents=True)
        build(root, home)
        for rel, text in (files or {}).items():
            f = home / rel
            f.parent.mkdir(parents=True, exist_ok=True)
            f.write_text(text)
        cmds = []

        def fake_run(args, env, cwd=None, timeout=300):
            cmds.append({"args": list(args), "cwd": _sub(str(cwd)) if cwd else None, "timeout": timeout,
                         **({"COMPOSE_FILE": _sub(env["COMPOSE_FILE"])} if "COMPOSE_FILE" in env else {}),
                         **({"COMPOSE_PROFILES": env["COMPOSE_PROFILES"]} if "COMPOSE_PROFILES" in env else {})})
            a = (answers or {}).get(" ".join(args[:2]), (0, "", ""))
            return subprocess.CompletedProcess(args, a[0], a[1], a[2])

        real_which = shutil.which
        with substituting((root, "<root>")), \
                mock.patch.object(cleanup, "_run", side_effect=fake_run), \
                mock.patch.object(cleanup.shutil, "which",
                                  side_effect=lambda p, path=None: "/usr/bin/docker" if (p == "docker" and docker_on_path)
                                  else (None if p == "docker" else real_which(p, path=path))), \
                mock.patch.object(srv, "started_here", return_value=set()), \
                mock.patch.dict(os.environ, {"XDG_RUNTIME_DIR": str(root / "run"), "HOME": str(home)}):

            def after():
                left = sorted(str(p.relative_to(home)) for p in home.rglob("*"))
                return {"commands": cmds, "home_after": left}
            if via_u:
                R.case(f"u_teardown/{name}", "u_teardown",
                       lambda: cleanup.u_teardown(str(home), "web", list(others), recheck),
                       record_args=["<root>/home", "web", list(others), recheck],
                       setup={"home": desc, "docker_on_path": docker_on_path, "run_answers": answers or {},
                              "XDG_RUNTIME_DIR": "<root>/run"}, after=after)
            else:
                R.case(f"teardown/{name}", "teardown", lambda: cleanup.teardown(home, "web", list(others), recheck),
                       record_args=["<root>/home", "web", list(others), recheck],
                       setup={"home": desc, "docker_on_path": docker_on_path, "run_answers": answers or {},
                              "XDG_RUNTIME_DIR": "<root>/run"}, after=after)

    def clean_copy(root, home):
        origin = root / "o.git"
        git(root, "init", "-q", "--bare", "-b", "main", str(origin))
        c = home / "projects" / "web"
        git(root, "clone", "-q", str(origin), str(c))
        git(c, "checkout", "-q", "-b", "main")
        (c / "README.md").write_text("x\n")
        git(c, "add", "-A")
        git(c, "commit", "-qm", "c")
        git(c, "push", "-q", "-u", "origin", "main")

    def dirty_copy(root, home):
        clean_copy(root, home)
        (home / "projects" / "web" / "new.txt").write_text("work\n")

    def gone_copy(root, home):
        pass

    state = {".config/tinyguy/serve/web/ports": "7000\n", ".config/tinyguy/rc/web": "",
             ".config/systemd/user/default.target.wants/tinyguy-serve@web.service": "",
             "projects/.cloning-web.log": "log\n"}
    teardown_case("clean-no-docker", clean_copy, desc="a clean pushed copy ~/projects/web; state folder, rc mark, "
                  "site unit link and .cloning-web.log", files=state)
    teardown_case("dirty-blocked", dirty_copy, desc="a pushed copy with untracked new.txt", files=state)
    teardown_case("dirty-no-recheck", dirty_copy, desc="a pushed copy with untracked new.txt", files=state, recheck=False)
    teardown_case("folder-gone-no-docker", gone_copy, desc="no ~/projects/web; its state folder etc.", files=state)
    teardown_case("nothing-at-all", gone_copy, desc="nothing of the copy's")
    teardown_case("docker-not-answering", gone_copy, desc="no folder; state files; ~/.local/share/docker exists",
                  docker_on_path=True, answers={"docker info": (1, "", "Cannot connect")},
                  files={**state, ".local/share/docker/x": ""})
    teardown_case("docker-never-set-up", gone_copy, desc="no folder; state files; no rootless Docker set up",
                  docker_on_path=True, answers={"docker info": (1, "", "Cannot connect")}, files=state)
    teardown_case("docker-yes-folder-gone", gone_copy, desc="no folder; state files; Docker answers; nothing labeled",
                  docker_on_path=True, files=state)
    teardown_case("docker-yes-kept-project", gone_copy,
                  desc="no folder; state folder with compose.project 'shared-proj'; Docker answers; nothing labeled",
                  docker_on_path=True, files={**state, ".config/tinyguy/serve/web/compose.project": "shared-proj\n"})
    teardown_case("docker-yes-bad-kept-project", gone_copy,
                  desc="no folder; compose.project 'Bad Name!' (invalid: the copy's own name is used)",
                  docker_on_path=True, files={".config/tinyguy/serve/web/compose.project": "Bad Name!\n"})
    teardown_case("docker-leftovers", gone_copy,
                  desc="no folder; Docker answers; 'docker ps' and 'docker volume' list ids that stay",
                  docker_on_path=True, files=state,
                  answers={"docker ps": (0, "c1\nc2\n", ""), "docker volume": (0, "v1\n", "")})
    teardown_case("u-clean", clean_copy, desc="as clean-no-docker", files=state, via_u=True)
    root = fresh("cl-td-badname")
    with substituting((root, "<root>")):
        R.case("u_teardown/bad-name", "u_teardown", lambda: cleanup.u_teardown(str(root), "../x", []),
               record_args=["<root>", "../x", []])

    # main
    with mock.patch.object(cleanup, "SETTINGS", fresh("cl-main") / "cleanup.json"), \
            mock.patch.object(cleanup, "LAST", BASE / "cl-main" / "last.json"):
        R.case("main/status-none", "main", lambda: capture(lambda: cleanup.main(["status"])), [["status"]],
               setup={"cleanup.json": None, "cleanup-last.json": None})
        R.case("main/daily-off", "main", lambda: capture(lambda: cleanup.main(["daily"])), [["daily"]],
               setup={"cleanup.json": None})
        with mock.patch.object(cleanup.time, "time", return_value=FIXED_NOW):
            R.case("main/fresh", "main", lambda: capture(lambda: cleanup.main(["fresh"])), [["fresh"]],
                   setup={"cleanup.json": None, "time": FIXED_NOW})
            R.case("main/fresh-again", "main", lambda: capture(lambda: cleanup.main(["fresh"])), [["fresh"]],
                   setup={"cleanup.json": "written by main/fresh"})
        (BASE / "cl-main" / "last.json").write_text('{"removed": ["web"]}')
        R.case("main/status-on", "main", lambda: capture(lambda: cleanup.main(["status"])), [["status"]],
               setup={"cleanup.json": "written by main/fresh", "cleanup-last.json": '{"removed": ["web"]}'})
        from tinyguy import provision
        for k, resp in {"ok": {"ok": True, "report": {"removed": ["a"], "kept": []}}, "refused": {"ok": False, "error": "busy"},
                        "oserror": OSError("No such file or directory")}.items():
            side = resp if isinstance(resp, Exception) else None
            with mock.patch.object(provision, "request", side_effect=side, return_value=None if side else resp):
                R.case(f"main/daily-on-{k}", "main", lambda: capture(lambda: cleanup.main(["daily"])), [["daily"]],
                       setup={"cleanup.json": "on (main/fresh)", "provision.request": enc(resp) if not side else
                              {"raises": {"type": "OSError", "message": str(resp)}}})
    R.case("main/bad-choice", "main", lambda: capture(lambda: cleanup.main(["bogus"])), [["bogus"]])

    return R.write("cleanup.json",
                   "teardown's real Docker, systemctl --user, tmux and nsenter calls are faked (fakes.teardown); "
                   "_projects for a copy whose folder is a repository (serve.detect/project_name with real compose "
                   "files) and _shared_elsewhere are not reached with Docker answering. Diff text is git 2.50's.")


def main():
    total = record_upgrade() + record_reboot() + record_cleanup()
    shutil.rmtree(BASE, ignore_errors=True)
    print(f"{total} cases")


if __name__ == "__main__":
    main()
