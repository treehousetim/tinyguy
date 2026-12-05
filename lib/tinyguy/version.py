"""This checkout's version, from git: release tags on main, one step per release from zero
(v0.1.0, v0.2.0, ... v0.99.0, then v1.0.0; fixes move the last number). Exactly on a tag:
"v0.3.0". Commits after it: "v0.3.0+3" (three commits past v0.3.0), plus "-modified" when
files are changed locally. The commit is reported separately. `python3 -m tinyguy.version`
prints it (`dev version`)."""
from __future__ import annotations

import re
import subprocess
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]


def _git(*args: str) -> str:
    try:
        return subprocess.run(["git", "-c", f"safe.directory={ROOT}", "-C", str(ROOT), *args], capture_output=True, text=True,
                              timeout=5, check=False).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        return ""


def parse_describe(out: str) -> dict:
    """`git describe --tags --long --dirty --match v*` -> {version, commit, exact, modified}."""
    m = re.fullmatch(r"(v\d+\.\d+\.\d+)-(\d+)-g([0-9a-f]+)(-dirty)?", out)
    if not m:
        return {}
    tag, ahead, commit, dirty = m[1], int(m[2]), m[3], bool(m[4])
    version = tag + (f"+{ahead}" if ahead else "") + ("-modified" if dirty else "")
    return {"version": version, "tag": tag, "ahead": ahead, "commit": commit, "modified": dirty}


def current() -> dict:
    info = parse_describe(_git("describe", "--tags", "--long", "--dirty", "--match", "v[0-9]*"))
    if not info:                         # no release tag reachable (a fresh clone without tags)
        commit = _git("rev-parse", "--short", "HEAD")
        info = {"version": "unreleased", "tag": "", "ahead": 0, "commit": commit, "modified": False}
    info["date"] = _git("log", "-1", "--format=%cs")
    return info


if __name__ == "__main__":
    v = current()
    print(f"tinyguy {v['version']} ({v['commit'] or 'no git'}, {v['date'] or '?'})")
