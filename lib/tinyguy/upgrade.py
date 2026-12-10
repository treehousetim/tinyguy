"""Upgrades: find newer releases, and install one with its migrations.

A machine installs **releases** of the repository it was cloned from (git tags vX.Y.Z on
GitHub), or follows `main` when its config says so:

    [upgrade]
    channel = "release"   # or "main"
    auto = false          # true: the daily check installs a newer release by itself

`check` (daily, tinyguy-upgrade.timer, through `auto`) asks GitHub for the repository's releases and
writes /var/lib/tinyguy/upgrade.json: this machine's version, the newest release, and the
notes of every release between them. The dashboard shows admins a banner from that file.

`run` installs one (as root, from the account helper, the timer, or `dev upgrade`):
  1. note the commit the machine is on;
  2. fetch, and switch the checkout to the release (or fast-forward main);
  3. run every migration in migrations/ not yet done on this machine, in order
     (each is recorded in /var/lib/tinyguy/migrations.done); when one ran and a plugin is
     requested (migration 0001: agent messaging is a plugin), check the plugin sources and
     handle the requests (plugins_requests: offered in Settings → Plugins, or
     installed with [upgrade] auto = true), saying so in the output and upgrade.json;
  4. run setup/base.sh (as root) and install.sh (as the machine account).
If a step fails, the checkout goes back to the commit from step 1, install.sh runs again
there, and upgrade.json records the failure and its output. A machine several releases
behind goes straight to the newest: steps 3 and 4 bring it up to date, because migrations
run in order and every install step makes the machine match the release, whatever it was.

`auto` (the daily timer) runs `check`, installs a newer release when [upgrade] auto =
true, and then, after that step has ended, the coding agents' step (agentjob.daily): their
version check, and with [agents] auto_update = true, their newer versions; then the
plugins' step (pluginjob.daily): every plugin source fetched, newer plugin versions counted
for the dashboard, and a requested plugin installed once its source has a compatible
release. The steps never run at the same time.

    python3 -m tinyguy.upgrade check | status | run [--to vX.Y.Z] | auto
"""
from __future__ import annotations

import argparse
import importlib.util
import json
import os
import pwd
import re
import subprocess
import sys
import time
import tomllib
import urllib.error
import urllib.request
from pathlib import Path

from . import config as cfg
from . import version as ver

STATE = Path(os.environ.get("TINYGUY_UPGRADE_STATE", "/var/lib/tinyguy/upgrade.json"))
DONE = Path(os.environ.get("TINYGUY_MIGRATIONS_DONE", "/var/lib/tinyguy/migrations.done"))
MIGRATIONS = cfg.REPO_ROOT / "migrations"
TAG_RE = re.compile(r"^v(\d+)\.(\d+)\.(\d+)$")
# Terminal color and cursor codes (install.sh and setup/base.sh color their output): CSI
# sequences such as ESC[32m, OSC sequences, character-set choices such as ESC(B (tput
# sgr0 writes one), and two-character escapes.
ANSI_RE = re.compile(r"\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[()*+][0-9A-Za-z]|\x1b[@-Z\\-_]")


def strip_ansi(text: str) -> str:
    """<text> without terminal escape codes, for output that is stored and shown on a page."""
    return ANSI_RE.sub("", text)


class UpgradeError(Exception):
    pass


# ---------------------------------------------------------------- settings
def settings(path: Path | None = None) -> dict:
    """[upgrade] from the machine's config: channel ("release" or "main") and auto."""
    try:
        raw = tomllib.loads((path or cfg.config_path()).read_text()).get("upgrade") or {}
    except (OSError, tomllib.TOMLDecodeError, cfg.ConfigError):
        raw = {}
    channel = raw.get("channel", "release")
    return {"channel": channel if channel in ("release", "main") else "release", "auto": raw.get("auto") is True}


# ---------------------------------------------------------------- versions and releases
def parse_tag(tag: str) -> tuple[int, int, int] | None:
    m = TAG_RE.fullmatch(tag or "")
    return (int(m[1]), int(m[2]), int(m[3])) if m else None


def github_repo(root: Path = cfg.REPO_ROOT) -> str:
    """owner/name of the repository this checkout was cloned from."""
    url = subprocess.run(["git", "-c", f"safe.directory={root}", "-C", str(root), "remote", "get-url", "origin"], capture_output=True,
                         text=True, check=False).stdout.strip()
    m = re.search(r"github\.com[:/]([^/]+)/([^/]+?)(?:\.git)?$", url)
    if not m:
        raise UpgradeError(f"the checkout's origin isn't a GitHub repository: {url or '(none)'}")
    return f"{m[1]}/{m[2]}"


def fetch_releases(repo: str, opener=urllib.request.urlopen, cache: Path | None = None) -> list[dict]:
    """The repository's published releases, newest first: {tag, name, notes, url, date}.
    GitHub's answer is kept in <cache> (next to STATE) with its ETag and asked for again with
    If-None-Match: an unchanged list (304) isn't counted in GitHub's hourly limit, so the
    Upgrades page can check every 30 seconds."""
    cache = cache or STATE.with_name("upgrade-releases.json")
    try:
        kept = json.loads(cache.read_text())
        if kept.get("repo") != repo:
            kept = {}
    except (OSError, ValueError):
        kept = {}
    headers = {"Accept": "application/vnd.github+json", "User-Agent": "tinyguy-upgrade"}
    if kept.get("etag"):
        headers["If-None-Match"] = kept["etag"]
    req = urllib.request.Request(f"https://api.github.com/repos/{repo}/releases?per_page=100", headers=headers)
    try:
        with opener(req, timeout=30) as r:
            data = json.load(r)
            etag = (getattr(r, "headers", None) or {}).get("ETag", "")
    except urllib.error.HTTPError as e:
        if e.code == 304 and isinstance(kept.get("data"), list):
            data, etag = kept["data"], ""
        elif e.code == 404:
            raise UpgradeError(f"GitHub has no public repository {repo} (a private one needs no release check)") from None
        else:
            raise
    if etag:
        try:
            cache.parent.mkdir(parents=True, exist_ok=True)
            tmp = cache.with_suffix(".tmp")
            tmp.write_text(json.dumps({"repo": repo, "etag": etag, "data": data}))
            os.replace(tmp, cache)
        except OSError:
            pass
    out = []
    for x in data:
        if x.get("draft") or x.get("prerelease") or not parse_tag(x.get("tag_name", "")):
            continue
        out.append({"tag": x["tag_name"], "name": x.get("name") or x["tag_name"], "notes": x.get("body") or "",
                    "url": x.get("html_url", ""), "date": x.get("published_at", "")})
    out.sort(key=lambda r: parse_tag(r["tag"]), reverse=True)
    return out


def pending(releases: list[dict], current_tag: str) -> list[dict]:
    """The releases newer than this machine's, newest first."""
    cur = parse_tag(current_tag) or (0, 0, 0)
    return [r for r in releases if parse_tag(r["tag"]) > cur]


DURATIONS = 5     # how many recent upgrades' lengths are kept, for the estimate (progress())


def progress(st: dict | None = None) -> dict:
    """What everyone's page shows while an upgrade runs: running, when it started, the release
    it installs, and the estimate: the average length of the last DURATIONS upgrades that
    worked (0 when none is recorded; before durations were kept, the last one's length)."""
    st = read_state() if st is None else st
    took = [int(x) for x in st.get("durations", []) if isinstance(x, (int, float)) and x > 0]
    if not took and not st.get("error") and st.get("finished", 0) > st.get("started", 0) > 0 and not st.get("running"):
        took = [int(st["finished"]) - int(st["started"])]
    return {"running": bool(st.get("running")), "started": int(st.get("started") or 0),
            "finished": int(st.get("finished") or 0), "failed": bool(st.get("error")) and not st.get("running"),
            "target": str(st.get("target") or ""), "estimate": round(sum(took) / len(took)) if took else 0}


def read_state() -> dict:
    try:
        return json.loads(STATE.read_text())
    except (OSError, ValueError):
        return {}


def write_state(d: dict) -> None:
    STATE.parent.mkdir(parents=True, exist_ok=True)
    tmp = STATE.with_suffix(".tmp")
    tmp.write_text(json.dumps(d, indent=1))
    os.chmod(tmp, 0o644)
    os.replace(tmp, STATE)


def check(releases_for=fetch_releases) -> dict:
    """Compare this machine with the repository's releases; keep the answer for the dashboard."""
    v = ver.current()
    s = settings()
    st = read_state()
    try:
        repo = github_repo()
        rel = releases_for(repo)
    except (UpgradeError, OSError, ValueError) as e:
        st.update(checked=int(time.time()), check_error=str(e)[:300])
        write_state(st)
        return st
    newer = pending(rel, v.get("tag", ""))
    st.update(checked=int(time.time()), check_error="", repo=repo, channel=s["channel"], auto=s["auto"],
              current=v.get("version", ""), current_tag=v.get("tag", ""),
              latest=rel[0]["tag"] if rel else "", available=[{k: r[k] for k in ("tag", "name", "notes", "url", "date")}
                                                                for r in newer])
    write_state(st)
    return st


# ---------------------------------------------------------------- migrations
def migration_files(folder: Path = MIGRATIONS) -> list[Path]:
    """migrations/NNNN-name.py, in order."""
    return sorted(p for p in folder.glob("[0-9][0-9][0-9][0-9]-*.py")) if folder.is_dir() else []


def done_ids(path: Path = DONE) -> set[str]:
    try:
        return {line.split()[0] for line in path.read_text().splitlines() if line.strip()}
    except OSError:
        return set()


def _run_migration(f: Path, log) -> str:
    """One migration, in a new Python process with the checkout's code: this process may have
    the previous release's tinyguy modules loaded (the upgrader runs as the release it
    upgrades from), and a migration must see the release it belongs to."""
    child = ("import importlib.util, sys\n"
             "spec = importlib.util.spec_from_file_location('tinyguy_migration', sys.argv[1])\n"
             "mod = importlib.util.module_from_spec(spec); spec.loader.exec_module(mod)\n"
             "try:\n"
             "    note = mod.run({'repo': sys.argv[2], 'log': lambda line: print(line, file=sys.stderr)})\n"
             "except Exception as e:\n"
             "    print(str(e) or type(e).__name__, file=sys.stderr); sys.exit(1)\n"
             "print(note or '')\n")
    env = {**os.environ, "PYTHONPATH": str(cfg.REPO_ROOT / "lib")}
    r = subprocess.run([sys.executable, "-c", child, str(f), str(cfg.REPO_ROOT)], env=env,
                       capture_output=True, text=True, timeout=1800, check=False)
    for line in r.stderr.splitlines():
        log(line)
    if r.returncode:
        raise RuntimeError((r.stderr.strip().splitlines() or [f"exit status {r.returncode}"])[-1])
    return (r.stdout.strip().splitlines() or [""])[-1]


def run_migrations(folder: Path = MIGRATIONS, done_path: Path = DONE, log=print) -> list[str]:
    """Every migration not yet done here, in order. Each module defines run(ctx) -> str and is
    safe to run twice. Stops at the first failure (UpgradeError)."""
    done = done_ids(done_path)
    ran = []
    for f in migration_files(folder):
        mid = f.stem.split("-", 1)[0]
        if mid in done:
            continue
        try:
            note = _run_migration(f, log)
        except Exception as e:                       # a migration's own failure stops the upgrade
            raise UpgradeError(f"migration {f.name} failed: {e}") from None
        done_path.parent.mkdir(parents=True, exist_ok=True)
        with open(done_path, "a") as fh:
            fh.write(f"{mid} {f.stem} {int(time.time())}\n")
        log(f"migration {f.name}: {note or 'done'}")
        ran.append(f.stem)
    return ran


# ---------------------------------------------------------------- installing a release
def _git(*args: str, as_user: str | None = None) -> str:
    cmd = ["git", "-c", f"safe.directory={cfg.REPO_ROOT}", "-C", str(cfg.REPO_ROOT), *args]
    if as_user:
        cmd = ["sudo", "-u", as_user, "-H", *cmd]
    r = subprocess.run(cmd, capture_output=True, text=True, check=False)
    if r.returncode:
        raise UpgradeError(f"git {' '.join(args)}: {(r.stderr or r.stdout).strip()[:300]}")
    return r.stdout.strip()


def _run_setup(owner: str, log) -> None:
    for cmd in (["bash", str(cfg.REPO_ROOT / "setup" / "base.sh"), "--admin", owner],
                ["sudo", "-u", owner, "-H", "bash", "-lc", f"cd {cfg.REPO_ROOT} && ./install.sh"]):
        r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, check=False)
        out = strip_ansi(r.stdout).strip()
        log(out)                                  # all of it; the state file keeps the last 8000 characters
        if r.returncode:
            tail = "\n".join(out.splitlines()[-15:])
            raise UpgradeError(f"{' '.join(cmd[:3])} failed:\n{tail}")


def run(to: str = "", log=print) -> dict:
    """Install a release (the newest, or `to`), or the newest main on the main channel."""
    if os.geteuid() != 0:
        raise UpgradeError("upgrades run as root (dev upgrade uses sudo)")
    owner = pwd.getpwuid(cfg.REPO_ROOT.stat().st_uid).pw_name      # the machine account owns the checkout
    s = settings()
    st = read_state()
    before = _git("rev-parse", "HEAD")
    if not st.get("durations"):               # from before lengths were kept: the last one that worked
        last = progress(st)["estimate"]
        if last:
            st["durations"] = [last]
    st.update(running=True, started=int(time.time()), error="", output="", target="")
    write_state(st)
    lines: list[str] = []
    say = lambda m: (lines.append(strip_ansi(m)), log(m))             # noqa: E731
    try:
        _git("fetch", "--tags", "--prune", "--quiet", "origin", as_user=owner)
        if s["channel"] == "main" and not to:
            _git("checkout", "--quiet", "main", as_user=owner)
            _git("merge", "--ff-only", "--quiet", "origin/main", as_user=owner)
            target = "main"
        else:
            # Only a release GitHub lists as published (not a draft or prerelease, not just
            # any tag someone pushed), whose commit is on main.
            published = [r["tag"] for r in fetch_releases(github_repo())]
            tags = set(_git("tag", "--list", "v*").split())
            if not published:
                raise UpgradeError("this repository has no published releases yet")
            target = to or published[0]
            if target not in published:
                raise UpgradeError(f"{target} isn't a published release")
            if target not in tags:
                raise UpgradeError(f"the release {target} has no tag in the repository")
            try:
                _git("merge-base", "--is-ancestor", f"refs/tags/{target}^{{commit}}", "origin/main")
            except UpgradeError:
                raise UpgradeError(f"the release {target} isn't on main") from None
            _git("checkout", "--quiet", f"refs/tags/{target}", as_user=owner)
        say(f"switched to {target}")
        st["target"] = target
        write_state(st)
        if run_migrations(log=say):
            st["plugin_notes"] = plugins_requests(say)
            write_state(st)
        _run_setup(owner, say)
    except (UpgradeError, OSError, ValueError) as e:      # OSError/ValueError: GitHub didn't answer properly
        e = e if isinstance(e, UpgradeError) else UpgradeError(f"couldn't read the releases: {e}")
        say(f"failed: {e}")
        try:                                                           # back where it was
            _git("checkout", "--quiet", before, as_user=owner)
            _run_setup(owner, say)
            say(f"went back to {before[:7]}")
        except UpgradeError as e2:
            say(f"going back failed too: {e2}")
        st.update(running=False, error=str(e)[:2000], output="\n".join(lines)[-8000:], finished=int(time.time()))
        write_state(st)
        raise
    now = int(time.time())
    took = now - int(st.get("started") or now)
    st.update(running=False, error="", output="\n".join(lines)[-8000:], finished=now,
              durations=([*st.get("durations", []), took] if took > 0 else st.get("durations", []))[-DURATIONS:])
    write_state(st)
    check()                                                            # the banner reflects the new version
    return read_state()


def agents_daily(log=print) -> None:
    """The daily timer's second step: the coding agents' version check and, when [agents]
    auto_update = true, their updates (`python3 -m tinyguy.agentjob daily`). It starts
    after Tiny Guy's own upgrade step has ended, so the two never overlap, and in a new
    process, so it runs the code an upgrade just installed. A failure here is logged; it
    doesn't change the upgrade's result."""
    r = subprocess.run([sys.executable, "-m", "tinyguy.agentjob", "daily"], stdout=subprocess.PIPE,
                       stderr=subprocess.STDOUT, text=True, check=False, cwd="/",
                       env={**os.environ, "PYTHONPATH": str(cfg.REPO_ROOT / "lib")})
    out = strip_ansi(r.stdout).strip()
    if out:
        log(out)
    if r.returncode:
        log(f"agents: the daily check failed (exit {r.returncode})")


def plugins_requests(log=print) -> list[str]:
    """Right after an upgrade's migrations: when a plugin is requested (plugins.json
    "pending"), `python3 -m tinyguy.pluginjob requests` (the plugin sources checked; each
    request offered to admins, who install it with a click), in a new process
    running the release just checked out. Returns its lines about requests, which the
    upgrade banner shows. A failure here is logged; it doesn't stop the upgrade."""
    from . import plugins as pl
    if not pl.read_state_or_empty()["pending"]:
        return []
    r = subprocess.run([sys.executable, "-m", "tinyguy.pluginjob", "requests"], stdout=subprocess.PIPE,
                       stderr=subprocess.STDOUT, text=True, check=False, cwd="/",
                       env={**os.environ, "PYTHONPATH": str(cfg.REPO_ROOT / "lib")})
    out = strip_ansi(r.stdout).strip()
    if out:
        log(out)
    if r.returncode:
        log(f"plugins: the check after the migrations failed (exit {r.returncode})")
    return [line for line in out.splitlines() if "Settings → Plugins" in line or " installed" in line][:10]


def plugins_daily(log=print) -> None:
    """The daily timer's third step: `python3 -m tinyguy.pluginjob daily`, in a new process,
    after the agents' step. A failure here is logged; it doesn't change the upgrade's result."""
    r = subprocess.run([sys.executable, "-m", "tinyguy.pluginjob", "daily"], stdout=subprocess.PIPE,
                       stderr=subprocess.STDOUT, text=True, check=False, cwd="/",
                       env={**os.environ, "PYTHONPATH": str(cfg.REPO_ROOT / "lib")})
    out = strip_ansi(r.stdout).strip()
    if out:
        log(out)
    if r.returncode:
        log(f"plugins: the daily check failed (exit {r.returncode})")


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="tinyguy-upgrade")
    ap.add_argument("what", choices=["check", "status", "run", "auto"])
    ap.add_argument("--to", default="")
    a = ap.parse_args(argv)
    try:
        if a.what == "check":
            st = check()
            print(f"{st.get('current', '?')}; newest release {st.get('latest') or '?'}; "
                  f"{len(st.get('available', []))} newer" + (f"; check failed: {st['check_error']}" if st.get("check_error") else ""))
        elif a.what == "status":
            print(json.dumps(read_state(), indent=1))
        elif a.what == "auto":           # the daily timer: check, and install when [upgrade] auto = true
            try:
                st = check()
                if settings()["auto"] and st.get("available"):
                    run()
            finally:
                agents_daily()
                plugins_daily()
        else:
            run(a.to)
    except UpgradeError as e:
        print(f"upgrade: {e}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
