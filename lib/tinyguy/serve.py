"""Serving a project copy: its own dev site, https://<copy>-<person>.<domain>.

How a repository is served (the spec: docs/REPO-CONFIG.md): its own `.tinyguy.toml`
when it has one; otherwise the first of a short list of plain rules (RULES below, the
same list as the spec). Nothing repository-specific: a setup the rules don't cover gets
a .tinyguy.toml.

Ports: every copy gets a block of PORTS_PER_COPY ports. For Docker setups, a
generated override file (~/.config/tinyguy/serve/<copy>/compose.override.yml)
republishes every port the repository's compose files publish on 127.0.0.1:<one of
the copy's ports>, the file's `site_service` first ($PORT); COMPOSE_FILE points docker
compose (also when the repository's own scripts run it) at the repository's compose
files plus that override, so the repository is never changed. The override also resets
the compose files' container_name, and COMPOSE_PROJECT_NAME is the copy's own (see
"compose project names" below), so two copies of one repository run side by side on the
person's one Docker.

Runs as the person (systemd/user/tinyguy-serve@.service -> `python3 -m
tinyguy.serve start <copy>`), with their own rootless Docker. The account helper
gives out the ports and writes the edge web server's routes.
"""

from __future__ import annotations

import argparse
import fcntl
import hashlib
import json
import os
import re
import shlex
import shutil
import signal
import subprocess
import sys
import threading
import time
import tomllib
from dataclasses import asdict, dataclass, field
from datetime import datetime, timezone
from pathlib import Path

from tinyguy import errorlog

RECIPE_FILE = ".tinyguy.toml"
SPEC = 1                     # the newest spec version of the file this Tiny Guy reads (spec/schema.json)
PORTS_PER_COPY = 10
BASE_PORT = 20000            # the copies' port blocks start here
SLOTS_PER_ACCOUNT = 20       # copies served at once per person


KINDS = ("command", "compose", "scripts")
PREPARE_WHEN = ("always", "images", "never")      # or "missing:<path>"
NEEDS = ("docker", "doppler", "node")


@dataclass
class Recipe:
    """One repository's [serve] table (docs/REPO-CONFIG.md); `source` says where it came from."""
    kind: str                       # command | compose | scripts | none (not served)
    source: str                     # for people: the file, or why it isn't served
    dir: str = "."                  # where the commands run, inside the copy
    up: str = ""                    # compose/scripts: start, detached
    down: str = ""                  # compose/scripts: stop
    prepare: str = ""               # run first when prepare_when says so
    prepare_when: str = ""          # always | images | never | missing:<path>
    command: str = ""               # command: the dev server, in the foreground, on $PORT
    migrate: str = ""               # compose/scripts: run after up (and from the Migrate button)
    seed: str = ""                  # once per copy (no seed marker yet): after migrate, or before command
    reset: str = ""                 # on request only (Reset data): the data back to just after seed
    compose_files: list[str] = field(default_factory=list)   # relative to the copy
    project_name: str = ""          # rule 2: the name its up script hard-codes; in the file: accepted, not used
    site_service: str = ""          # compose/scripts: the service serving the site
    proxy_host: bool = False        # send Host: 127.0.0.1:<port> (dev servers that check Host)
    needs: list[str] = field(default_factory=list)            # docker, doppler, node
    doppler: list[str] = field(default_factory=list)          # "project/config" it reads
    notes: list[str] = field(default_factory=list)
    health: str = ""                # a path on the site that answers 2xx/3xx when it's working
    static: str = ""                # serve this folder (inside dir) as plain files, after prepare
    env: dict[str, str] = field(default_factory=dict)         # [env]: fixed settings, ${NAME} expanded
    secrets: dict[str, str] = field(default_factory=dict)     # [secrets]: NAME -> description (values: on the host)
    links: list[list[str]] = field(default_factory=list)      # [[path, description], ...] from [links]
    checks: list[dict] = field(default_factory=list)          # [checks.NAME], in the file's order (parse_checks)
    seed_files: list[list[str]] = field(default_factory=list)  # [[file name, description], ...] from [seed_files]
    errors: list[dict] = field(default_factory=list)          # [errors]: [{"file" | "service": name, "format": f}]
    implied: list[str] = field(default_factory=list)          # keys worked out, not written (left out of to_toml)
    ignored: list[str] = field(default_factory=list)          # x- names in the file (other hosts' settings), dotted
    error: str = ""                 # why the file is refused ("" when it isn't)

    def to_toml(self) -> str:
        """The .tinyguy.toml that pins this down: only what can't be worked out, plus a
        health path (standard: say which page answers when the site works)."""
        out = ["[serve]"]
        for k in ("dir", "static", "command", "up", "down", "prepare", "prepare_when", "migrate", "seed", "reset",
                  "compose_files", "site_service", "proxy_host", "doppler"):
            v = getattr(self, k)
            if v in ("", [], False) or k in self.implied or (k == "dir" and v == "."):
                continue
            out.append(f"{k} = {json.dumps(v)}")
        out.append(f'health = {json.dumps(self.health or "/")}' + ("" if self.health else
                   "                 # change to a page that answers 200 when the site works"))
        if self.env:
            out += ["", "[env]"] + [f"{k} = {json.dumps(v)}" for k, v in self.env.items()]
        if self.secrets:
            out += ["", "[secrets]"] + [f"{k} = {json.dumps(v, ensure_ascii=False)}" for k, v in self.secrets.items()]
        if self.links:
            out += ["", "[links]"] + [f"{json.dumps(p)} = {json.dumps(d)}" for p, d in self.links]
        else:
            out += ["", "[links]", '"/" = "Home"']
        for c in self.checks:
            out += ["", f"[checks.{c['name']}]", f"run = {json.dumps(c['run'])}"]
            out += ['needs = "site"'] if c["needs"] == "site" else []
            out += [f"report = {json.dumps(c['report'])}"] if c["report"] else []
            out += ["required = true"] if c["required"] else []
            out += [f"timeout = {c['timeout']}"] if c["timeout"] else []
        if self.seed_files:
            out += ["", "[seed_files]"] + [f"{json.dumps(n)} = {json.dumps(d)}" for n, d in self.seed_files]
        if self.errors:
            out += ["", "[errors]"]
            for key, kind, name in (("files", "file", "path"), ("services", "service", "service")):
                items = [f"{{ {name} = {json.dumps(s[kind])}, format = {json.dumps(s['format'])} }}"
                         for s in self.errors if kind in s]
                if items:
                    out.append(f"{key} = [{', '.join(items)}]")
        return "\n".join(out) + "\n"


# ------------------------------------------------------------------ the repository's file

# The keys the file may have (docs/REPO-CONFIG.md); tests/test_spec.py checks spec/schema.json has the same.
TOP_KEYS = ("spec", "serve", "links", "env", "options", "checks", "secrets", "seed_files", "errors")
SERVE_KEYS = tuple(f for f in Recipe.__dataclass_fields__
                   if f not in ("source", "links", "checks", "seed_files", "errors", "implied", "env", "secrets",
                                "ignored", "error"))
OPTION_KEYS = ("label", "type", "choices", "default", "restart", "help")
ERRORS_KEYS = ("files", "services", "format")


def drop_other_hosts(table: dict, at: str = "") -> tuple[dict, list[str]]:
    """The table without the names that start with x-, at every level (another host's
    settings: ignored, whatever their value), and those names, dotted (serve.x-toby-timeout;
    in a list's tables, errors.files[0].x-toby-tag)."""
    out, dropped = {}, []
    for k, v in table.items():
        name = f"{at}.{k}" if at else k
        if k.startswith("x-"):
            dropped.append(name)
        elif isinstance(v, dict):
            out[k], more = drop_other_hosts(v, name)
            dropped += more
        elif isinstance(v, list) and any(isinstance(x, dict) for x in v):
            out[k] = []
            for i, x in enumerate(v):
                if isinstance(x, dict):
                    x, more = drop_other_hosts(x, f"{name}[{i}]")
                    dropped += more
                out[k].append(x)
        else:
            out[k] = v
    return out, dropped


def load_file(text: str) -> tuple[dict, list[str]]:
    """A .tinyguy.toml's text -> (its tables, without x- names; the x- names it had), or
    ValueError: it doesn't parse, it's written for a newer spec, or it has an unknown
    top-level key. The tables themselves are checked by parse, parse_links, parse_env,
    parse_checks, parse_secrets and declared_options."""
    try:
        doc = tomllib.loads(text)
    except tomllib.TOMLDecodeError as e:
        raise ValueError(f"doesn't parse: {e}") from None
    doc, ignored = drop_other_hosts(doc)
    spec = doc.get("spec", 1)
    if isinstance(spec, bool) or not isinstance(spec, int) or spec < 1:
        raise ValueError("spec must be a whole number, 1 or higher")
    if spec > SPEC:
        raise ValueError(f"written for spec {spec}; this Tiny Guy reads up to spec {SPEC} (upgrade Tiny Guy)")
    unknown = sorted(set(doc) - set(TOP_KEYS))
    if unknown:
        raise ValueError(f"unknown key(s) at the top level: {', '.join(unknown)}")
    if "seed_files" in doc and not isinstance(doc["seed_files"], dict):
        raise ValueError('[seed_files] must be a table of "name" = "description"')
    for k in ("serve", "links", "env", "options", "checks", "errors"):
        if k in doc and not isinstance(doc[k], dict):
            raise ValueError(f"{k} must be a table ([{k}])")
    return doc, ignored


def _read(p: Path, limit: int = 200_000) -> str:
    try:
        return p.read_text(errors="replace")[:limit]
    except OSError:
        return ""


def _rel_ok(path: str) -> bool:
    return bool(path) and not path.startswith("/") and ".." not in Path(path).parts


def parse(raw: dict, copy: Path | None = None) -> Recipe:
    """A [serve] table -> Recipe, or ValueError saying what's wrong (strict: unknown
    keys and wrong types are errors, so a typo never silently changes behavior).
    What isn't written is worked out: kind from the keys (command -> a dev server,
    up/down -> the repository's scripts, else Docker Compose), the compose file from
    the folder, needs from the kind, and when prepare runs."""
    unknown = sorted(set(raw) - set(SERVE_KEYS))
    if unknown:
        raise ValueError(f"unknown key(s): {', '.join(unknown)}")
    implied = []
    kind = raw.get("kind")
    if kind is None:
        kind = ("command" if ("command" in raw or "static" in raw) else
                "scripts" if ("up" in raw or "down" in raw) else "compose")
        implied.append("kind")
    if kind not in KINDS:
        raise ValueError(f"kind must be one of {', '.join(KINDS)}")
    strs = ("dir", "up", "down", "prepare", "prepare_when", "command", "migrate", "seed", "reset", "project_name",
            "site_service", "health", "static")
    lists = ("compose_files", "needs", "doppler", "notes")
    for k in strs:
        if k in raw and not isinstance(raw[k], str):
            raise ValueError(f"{k} must be a string")
        if k in raw and "\n" in raw[k]:
            raise ValueError(f"{k} must be one line")
    for k in lists:
        if k in raw and not (isinstance(raw[k], list) and all(isinstance(x, str) for x in raw[k])):
            raise ValueError(f"{k} must be a list of strings")
    if "proxy_host" in raw and not isinstance(raw["proxy_host"], bool):
        raise ValueError("proxy_host must be true or false")
    r = Recipe(kind=kind, source=RECIPE_FILE, **{k: v for k, v in raw.items() if k != "kind"})
    r.implied = implied
    if not _rel_ok(r.dir):
        raise ValueError("dir must be a folder inside the repository")
    if r.health and not re.fullmatch(r"/[^\s]{0,200}", r.health):
        raise ValueError("health must be a path on the site, starting with /")
    if r.static:                    # plain files: Python's file server on the copy's port
        if r.command or r.kind != "command":
            raise ValueError("static can't be combined with command, up or down")
        if not _rel_ok(r.static):
            raise ValueError("static must be a folder inside the repository")
        r.command = f'python3 -m http.server "$PORT" --bind 127.0.0.1 --directory {json.dumps(r.static)}'
        r.implied.append("command")
    if r.kind == "command" and not r.command:
        raise ValueError("a dev server needs command")
    if r.kind in ("compose", "scripts"):
        if not r.compose_files and copy is not None:      # the compose file in its folder
            found = _compose_in(copy / r.dir) if (copy / r.dir).is_dir() else None
            if found:
                r.compose_files = [found.relative_to(copy).as_posix()]
                r.implied.append("compose_files")
        if not r.compose_files or not all(_rel_ok(f) for f in r.compose_files):
            raise ValueError("no compose file found in its folder: set compose_files (paths inside the repository)")
        if r.kind == "scripts" and not r.up:
            raise ValueError("scripts need up")
        r.up = r.up or "docker compose up -d"
        r.down = r.down or "docker compose down"
        if "docker" not in r.needs:
            r.needs.insert(0, "docker")
    if r.kind == "command" and copy is not None and (copy / r.dir / "package.json").is_file() and "node" not in r.needs:
        r.needs.append("node")
    if r.prepare_when and r.prepare_when not in PREPARE_WHEN and not (
            r.prepare_when.startswith("missing:") and _rel_ok(r.prepare_when[8:])):
        raise ValueError("prepare_when must be always, images, never or missing:<path>")
    if r.prepare and not r.prepare_when:
        # Docker: every start (the build cache makes an unchanged rebuild quick, and code
        # changes get in); a Node dev server: when node_modules is missing; else always.
        nm = (Path(r.dir) / "node_modules").as_posix()
        r.prepare_when = (f"missing:{nm}" if r.kind == "command" and "node" in r.needs else "always")
        r.implied.append("prepare_when")
    bad = [n for n in r.needs if n not in NEEDS]
    if bad:
        raise ValueError(f"needs: unknown {', '.join(bad)} (known: {', '.join(NEEDS)})")
    for ref in r.doppler:
        if not re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", ref):
            raise ValueError(f"doppler: {ref!r} isn't project/config")
    if r.doppler and "doppler" not in r.needs:
        r.needs.append("doppler")
    return r


COMPOSE_NAMES = ("compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml")
RULES = (
    "1. .tinyguy.toml: as written",
    "2. a compose file and an up / up.sh script in the same folder (top level or docker/): those scripts"
    " (and install / install.sh there before up, migrate / migrate.sh after; a Composer project gets"
    " composer install when vendor/ is missing)",
    "3. a compose file (top level or docker/): docker compose up -d / down (and install / migrate there)",
    "4. a package.json with a \"dev\" script (top level or src/): install from its lockfile, then dev on $PORT",
    "5. otherwise: code only (no site)",
)


def _compose_in(d: Path) -> Path | None:
    return next((d / n for n in COMPOSE_NAMES if (d / n).is_file()), None)


def _script(d: Path, names: tuple[str, ...]) -> str:
    return next((n for n in names if (d / n).is_file()), "")


DOPPLER_REF = re.compile(r"(?:--project|-p)[ =]+([A-Za-z0-9_.-]+)\s+(?:--?[A-Za-z-]+(?:[ =][^\s-]\S*)?\s+)*?"
                         r"(?:--config|-c)[ =]+([A-Za-z0-9_.-]+)")


def doppler_refs(text: str) -> list[str]:
    """project/config pairs on `doppler ...` command lines (backslash-continued lines joined)."""
    refs: list[str] = []
    for line in re.sub(r"\\\n\s*", " ", text).splitlines():
        if re.search(r"\bdoppler\b", line):
            for m in DOPPLER_REF.finditer(line):
                if f"{m.group(1)}/{m.group(2)}" not in refs:
                    refs.append(f"{m.group(1)}/{m.group(2)}")
    return refs


# Global `docker compose` options that take a value (the rest are switches): they're
# skipped when looking for --project-name / -p, which only count before the subcommand
# (`docker compose run -p 8080:80` publishes a port).
COMPOSE_VALUE_FLAGS = {"-f", "--file", "--env-file", "--profile", "--project-directory", "--ansi", "--progress",
                       "--parallel", "-p", "--project-name"}
PROJECT_LITERAL = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]*")


def script_project(text: str) -> str:
    """The compose project name a script sets with a literal: `docker compose --project-name X`
    (or -p X, --project-name=X, -pX), `docker-compose -p X`, or COMPOSE_PROJECT_NAME=X. A
    value that uses a variable (${COMPOSE_PROJECT_NAME:-x}) isn't a fixed name. "" when none."""
    for line in re.sub(r"\\\n\s*", " ", text).splitlines():
        m = re.search(r"(?:^|[\s;&|(])(?:export\s+)?COMPOSE_PROJECT_NAME=([\"']?)([^\s\"';&|)]*)\1", line)
        if m and PROJECT_LITERAL.fullmatch(m.group(2)):
            return m.group(2)
        if "compose" not in line:
            continue
        try:
            t = shlex.split(line, comments=True)
        except ValueError:
            t = line.split()
        for i, tok in enumerate(t):
            if tok == "compose" and i and t[i - 1].rsplit("/", 1)[-1] == "docker":
                j = i + 1
            elif tok.rsplit("/", 1)[-1] == "docker-compose":
                j = i + 1
            else:
                continue
            while j < len(t) and t[j].startswith("-"):
                f, name = t[j], ""
                if f in ("-p", "--project-name"):
                    name = t[j + 1] if j + 1 < len(t) else ""
                elif f.startswith("--project-name="):
                    name = f.split("=", 1)[1]
                elif f.startswith("-p") and not f.startswith("--"):
                    name = f[2:].removeprefix("=")
                if name:
                    return name if PROJECT_LITERAL.fullmatch(name) else ""
                j += 2 if f in COMPOSE_VALUE_FLAGS else 1
    return ""


def fixed_project(copy: Path, r: Recipe) -> tuple[str, str]:
    """(name, where it's set) when every copy of the repository gets the same compose
    project name: a literal name in its up or down command (or the script that command
    runs), else the name rule 2 read from its up script. A .tinyguy.toml's project_name isn't
    used. ("", "") when each copy can have its own."""
    base = copy / r.dir
    for key, cmd in (("up", r.up), ("down", r.down)):
        name = script_project(cmd)
        if name:
            return name, f"the {key} command, {cmd}"
        try:
            words = shlex.split(cmd)
        except ValueError:
            words = cmd.split()
        for w in words:
            if not _rel_ok(w) or w.startswith("-"):
                continue
            f = base / w
            if f.is_file() and not f.is_symlink() and f.stat().st_size < 200_000:
                name = script_project(_read(f))
                if name:
                    return name, (Path(r.dir) / w).as_posix().removeprefix("./")
    if r.project_name and r.source != RECIPE_FILE:
        return r.project_name, r.source
    return "", ""


def _folder_scripts(d: Path, limit: int = 200) -> str:
    """The text of the scripts in a folder and one level below (what its up script may
    call). Symbolic links are skipped (a link to / isn't walked), and at most `limit`
    entries are looked at."""
    parts: list[str] = []
    seen = 0

    def scan(folder: Path, depth: int) -> None:
        nonlocal seen
        try:
            entries = sorted(os.scandir(folder), key=lambda e: e.name)
        except OSError:
            return
        for e in entries:
            seen += 1
            if seen > limit:
                return
            if e.is_symlink():
                continue
            if e.is_dir(follow_symlinks=False):
                if depth < 2:
                    scan(Path(e.path), depth + 1)
            elif e.is_file(follow_symlinks=False) and e.stat(follow_symlinks=False).st_size < 100_000 \
                    and (os.access(e.path, os.X_OK) or e.name.endswith(".sh")):
                parts.append(_read(Path(e.path)))

    scan(d, 1)
    return "\n".join(parts)


def _composer_prepare(copy: Path, d: Path) -> dict:
    """A Composer project (composer.json at the top level or in src/): `composer install`
    when its vendor/ is missing, through a `composer` script beside up if there is one,
    else Composer's official image (no PHP on the box)."""
    for folder in (".", "src"):
        if (copy / folder / "composer.json").is_file():
            vendor = "vendor" if folder == "." else "src/vendor"
            if (d / "composer").is_file():
                cmd = "./composer install --no-interaction"
            else:
                rel = os.path.relpath(copy / folder, d)
                cmd = f'docker run --rm -v "$PWD/{rel}":/app -w /app composer:2 install --no-interaction'
            return {"prepare": cmd, "prepare_when": f"missing:{vendor}"}
    return {}


def detect(copy: Path) -> Recipe:
    """How this copy is served: its .tinyguy.toml, else the first rule that matches (RULES)."""
    f = copy / RECIPE_FILE
    if f.is_file():
        ignored: list[str] = []

        def refused(e: ValueError) -> Recipe:
            return Recipe("none", f"{RECIPE_FILE}: {e}", ignored=ignored, error=str(e))

        try:
            doc, ignored = load_file(_read(f))
            links = parse_links(doc.get("links"))
            env = parse_env(doc.get("env"))
            checks = parse_checks(doc.get("checks"))
            secrets = parse_secrets(doc.get("secrets"), env, doc.get("options"))
            seed_files = parse_seed_files(doc.get("seed_files"))
            errors = parse_errors(doc.get("errors"))
        except ValueError as e:
            return refused(e)
        serve = doc.get("serve")
        extras = {"health", "notes", "seed", "reset"}
        if serve is not None and not set(serve) <= extras:
            try:
                r = parse(serve, copy)
            except ValueError as e:
                return refused(e)
        else:   # no [serve], or one that only adds health, notes, seed, reset: the rules decide how it runs
            r = _by_rules(copy)
            if serve:
                try:
                    extra = parse({"kind": "command", "command": "x", **serve})
                except ValueError as e:
                    return refused(e)
                if r.kind != "none":
                    r.health, r.notes, r.seed, r.reset = extra.health, extra.notes, extra.seed, extra.reset
        r.links, r.env, r.checks, r.secrets, r.seed_files, r.errors, r.ignored = (
            links, env, checks, secrets, seed_files, errors, ignored)
        return r
    return _by_rules(copy)


def parse_links(raw) -> list[list[str]]:
    """[links]: "path" = "description", in order. Paths are on the copy's own site."""
    if raw is None:
        return []
    if not isinstance(raw, dict):
        raise ValueError("[links] must be a table of \"/path\" = \"description\"")
    out = []
    for path, desc in raw.items():
        if not re.fullmatch(r"/[^\s]{0,200}", path):
            raise ValueError(f"links: {path!r} must be a path on the site, starting with /")
        if not isinstance(desc, str) or not desc.strip() or "\n" in desc:
            raise ValueError(f"links: {path!r} needs a one-line description")
        out.append([path, desc.strip()[:120]])
    return out


def parse_env(raw) -> dict[str, str]:
    """[env]: NAME = "value", fixed settings every command (and the copy's Claude) gets.
    A value may use ${NAME} for Tiny Guy's own (SITE_URL, PORT_1, COPY_<COPY>_URL, ...)."""
    if raw is None:
        return {}
    if not isinstance(raw, dict):
        raise ValueError("[env] must be a table of NAME = \"value\"")
    out = {}
    for k, v in raw.items():
        if not env_name_ok(k):
            raise ValueError(f"env: {k} isn't allowed (UPPER_CASE, and not one Tiny Guy sets itself)")
        if isinstance(v, bool):
            v = "true" if v else "false"
        if not isinstance(v, (str, int, float)) or "\n" in str(v):
            raise ValueError(f"env: {k} must be a one-line value")
        out[k] = str(v)
    return out


# [checks.NAME]: commands that say whether a copy's code works (docs/REPO-CONFIG.md).
CHECK_NAME_RE = re.compile(r"[a-z][a-z0-9_-]*")
CHECK_KEYS = ("run", "needs", "report", "required", "timeout")
CHECK_NEEDS = ("site", "none")


def parse_checks(raw) -> list[dict]:
    """[checks]: {name, run, needs, report, required, timeout (0: the host's default)} for
    each check, in the file's order, or ValueError. x- names are already gone (load_file)."""
    if raw is None:
        return []
    out = []
    for name, c in raw.items():
        if not CHECK_NAME_RE.fullmatch(name):
            raise ValueError(f"checks: {json.dumps(name, ensure_ascii=False)} isn't a valid check name "
                             "(lowercase letters, digits, - and _, starting with a letter)")
        at = f"checks.{name}"
        if not isinstance(c, dict):
            raise ValueError(f"{at} must be a table ([{at}])")
        unknown = sorted(set(c) - set(CHECK_KEYS))
        if unknown:
            raise ValueError(f"{at}: unknown key(s): {', '.join(unknown)}")
        if "run" not in c:
            raise ValueError(f"{at}: run is required")
        run = c["run"]
        if not isinstance(run, str):
            raise ValueError(f"{at}: run must be a string")
        if _BAD_VALUE_CHARS.search(run.replace("\t", " ")):
            raise ValueError(f"{at}: run must be one line")
        if not run.strip():
            raise ValueError(f"{at}: run is required")
        needs = c.get("needs", "none")
        if needs not in CHECK_NEEDS:
            raise ValueError(f"{at}: needs must be site or none")
        report = c.get("report", "")
        if "report" in c and not (isinstance(report, str) and _rel_ok(report) and not _BAD_VALUE_CHARS.search(report)):
            raise ValueError(f"{at}: report must be a path inside the repository")
        required = c.get("required", False)
        if not isinstance(required, bool):
            raise ValueError(f"{at}: required must be true or false")
        timeout = c.get("timeout", 0)
        if "timeout" in c and (isinstance(timeout, bool) or not isinstance(timeout, int) or timeout < 1):
            raise ValueError(f"{at}: timeout must be a whole number of seconds, 1 or higher")
        out.append({"name": name, "run": run, "needs": needs, "report": report, "required": required,
                    "timeout": timeout})
    return out


def parse_secrets(raw, env: dict | None = None, options=None) -> dict[str, str]:
    """[secrets]: NAME = "description", the values a copy needs and the repository doesn't
    hold. Names follow the options' rules, and aren't also in [env] or [options]."""
    if raw is None:
        return {}
    if not isinstance(raw, dict):
        raise ValueError('[secrets] must be a table of NAME = "description"')
    out = {}
    for k, v in raw.items():
        if not option_allowed(k) or not env_name_ok(k):
            raise ValueError(f"secrets: {k} isn't allowed (UPPER_CASE, and not one the host sets itself)")
        if not isinstance(v, str) or not v.strip() or _BAD_VALUE_CHARS.search(v):
            raise ValueError(f"secrets: {k} must have a one-line description")
        if k in (env or {}):
            raise ValueError(f"secrets: {k} is also in [env]")
        if isinstance(options, dict) and k in options:
            raise ValueError(f"secrets: {k} is also in [options]")
        out[k] = v.strip()[:300]
    return out


SEED_NAME_RE = re.compile(r"[A-Za-z0-9_-][A-Za-z0-9._-]{0,254}")     # spec/schema.json: seed_files


def seed_name_ok(name: str) -> bool:
    """A seed file's name: letters, digits, . - and _, not starting with . (no folders), no .."""
    return bool(SEED_NAME_RE.fullmatch(name)) and ".." not in name


def parse_seed_files(raw) -> list[list[str]]:
    """[seed_files]: "file name" = "description", in order. Files the host supplies in
    $SEED_DIR, for data that isn't committed (a large or private database dump)."""
    if raw is None:
        return []
    out = []
    for name, desc in raw.items():
        if not seed_name_ok(name):
            raise ValueError(f"seed_files: {json.dumps(name)} isn't a valid file name")
        if not isinstance(desc, str) or not desc.strip() or "\n" in desc:
            raise ValueError(f"seed_files: {json.dumps(name)} must have a one-line description")
        out.append([name, desc.strip()[:200]])
    return out


SERVICE_NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,63}")


def parse_errors(raw) -> list[dict]:
    """[errors]: where a copy's errors appear. `files` (paths inside the repository) and
    `services` (compose services whose output is read), each entry a name or a table with
    its own format ({path = "...", format = "json-lines"}, {service = "nginx", format =
    "nginx"}); `format` is the others' (default plain). -> [{"file" | "service": name, "format": f}]."""
    if raw is None:
        return []
    unknown = sorted(set(raw) - set(ERRORS_KEYS))
    if unknown:
        raise ValueError(f"errors: unknown key(s): {', '.join(unknown)}")
    known = ", ".join(errorlog.FORMATS)
    default = raw.get("format", "plain")
    if default not in errorlog.FORMATS:
        raise ValueError(f"errors: format must be one of {known}")
    out = []
    for key, kind, name_key in (("files", "file", "path"), ("services", "service", "service")):
        items = raw.get(key, [])
        if not isinstance(items, list):
            raise ValueError(f"errors: {key} must be a list")
        for item in items:
            name, fmt = item, default
            if isinstance(item, dict):
                bad = sorted(set(item) - {name_key, "format"})
                if bad:
                    raise ValueError(f"errors: {key}: unknown key(s) {', '.join(bad)} (an entry has {name_key} and format)")
                name, fmt = item.get(name_key), item.get("format", default)
            if not isinstance(name, str) or not name:
                raise ValueError(f"errors: each of {key} is a {kind} name, or {{ {name_key} = \"…\", format = \"…\" }}")
            if fmt not in errorlog.FORMATS:
                raise ValueError(f"errors: {name}: format must be one of {known}")
            if kind == "file" and (not _rel_ok(name) or "\n" in name):
                raise ValueError(f"errors: {name!r} must be a path inside the repository")
            if kind == "service" and not SERVICE_NAME.fullmatch(name):
                raise ValueError(f"errors: {name!r} isn't a compose service name")
            out.append({kind: name, "format": fmt})
    if not out:
        raise ValueError("errors: needs files or services")
    return out


def _by_rules(copy: Path) -> Recipe:
    """The built-in rules (docs/REPO-CONFIG.md), when the file doesn't say how it's served."""

    for folder in (".", "docker"):                      # rules 2 and 3
        d = copy / folder
        comp = _compose_in(d) if d.is_dir() else None
        if not comp:
            continue
        rel = comp.relative_to(copy).as_posix()
        up = _script(d, ("up", "up.sh"))
        mig = _script(d, ("migrate", "migrate.sh"))
        inst = _script(d, ("install", "install.sh"))
        prep = {"prepare": f"./{inst}", "prepare_when": "always"} if inst else _composer_prepare(copy, d)
        if up:
            down = _script(d, ("down", "down.sh"))
            text = _folder_scripts(d) if folder != "." else "\n".join(_read(d / n) for n in (up, down) if n)
            refs = doppler_refs(text)
            return Recipe("scripts", f"rule 2: {folder}/{up} and {rel}".replace("./", ""), dir=folder,
                          up=f"./{up}", down=f"./{down}" if down else "docker compose down", compose_files=[rel],
                          project_name=script_project(_read(d / up)), needs=["docker"] + (["doppler"] if refs else []),
                          doppler=refs, migrate=f"./{mig}" if mig else "", **prep)
        return Recipe("compose", f"rule 3: {rel}", dir=folder, up="docker compose up -d", down="docker compose down",
                      compose_files=[rel], needs=["docker"], migrate=f"./{mig}" if mig else "", **prep)

    for folder in (".", "src"):                         # rule 4
        d = copy / folder
        try:
            pkg = json.loads(_read(d / "package.json"))
        except ValueError:
            continue
        if not isinstance(pkg, dict) or not (pkg.get("scripts") or {}).get("dev"):
            continue
        pm = "pnpm" if (d / "pnpm-lock.yaml").is_file() else "yarn" if (d / "yarn.lock").is_file() else "npm"
        install = {"pnpm": "pnpm install --frozen-lockfile", "yarn": "yarn install --frozen-lockfile",
                   "npm": "npm ci" if (d / "package-lock.json").is_file() else "npm install"}[pm]
        deps = {**(pkg.get("dependencies") or {}), **(pkg.get("devDependencies") or {})}
        flags = "-p $PORT -H 127.0.0.1" if "next" in deps else "--port $PORT --host 127.0.0.1"
        rel = "src/package.json" if folder == "src" else "package.json"
        return Recipe("command", f"rule 4: {rel}", dir=folder, prepare=install,
                      prepare_when=f"missing:{folder}/node_modules".replace("./", ""),
                      command=f"{pm} run dev{' --' if pm == 'npm' else ''} {flags}", proxy_host=True, needs=["node"])

    return Recipe("none", "rule 5: no .tinyguy.toml, compose file or dev script, so it isn't served")


def from_file(copy: Path) -> Recipe | None:
    r = detect(copy)
    return None if r.kind == "none" and r.source.startswith("no ") else r


# ------------------------------------------------------------------ compose details (as the person)

def compose_services(copy: Path, r: Recipe) -> dict:
    """{service: {"container": name, "targets": [container ports it publishes]}} from
    `docker compose config` (Docker reads the file; no YAML parsing here)."""
    if not r.compose_files:
        return {}
    files = [str(copy / f) for f in r.compose_files]
    cmd = ["docker", "compose", *sum((["-f", f] for f in files), []), "config", "--no-interpolate", "--format", "json"]
    try:
        out = subprocess.run(cmd, capture_output=True, text=True, timeout=60, cwd=copy / r.dir).stdout
        data = json.loads(out or "{}")
    except (OSError, subprocess.SubprocessError, ValueError):
        return {}
    services = {}
    for name, s in (data.get("services") or {}).items():
        targets = []
        for p in s.get("ports") or []:
            if isinstance(p, dict):
                targets.append(int(p.get("target")))
            else:
                m = re.search(r"(\d+)(?:/\w+)?$", str(p))
                if m:
                    targets.append(int(m.group(1)))
        services[name] = {"container": s.get("container_name", ""), "targets": targets}
    nets = [n.get("name") or k for k, n in (data.get("networks") or {}).items() if n and n.get("external")]
    return {"services": services, "external_networks": nets}


def site_service(services: dict, pinned: str = "") -> str:
    """The file's site_service; without one, the service publishing 80 or 443, else the
    first (by name) that publishes a port."""
    if pinned:
        return pinned if pinned in services else ""
    with_ports = sorted(n for n, x in services.items() if x["targets"])
    return next((n for n in with_ports if {80, 443} & set(services[n]["targets"])), with_ports[0] if with_ports else "")


def port_plan(services: dict, site: str, base: int) -> list[tuple[str, int, int]]:
    """[(service, container port, host port)]: the site's first, on $PORT."""
    order = ([site] if site in services else []) + [n for n in sorted(services) if n != site]
    plan, i = [], 0
    for n in order:
        for t in services[n]["targets"]:
            if i < PORTS_PER_COPY:
                plan.append((n, t, base + i))
                i += 1
    return plan


def override_yaml(plan: list[tuple[str, int, int]], services: dict | None = None, reset_names: bool = True) -> str:
    """The copy's override: every published port on its own ports, and (reset_names)
    `container_name: !reset null` for every service that sets one, so Docker names those
    containers by the copy's project. Services that publish no port are listed for that too."""
    by: dict[str, list[str]] = {}
    for svc, target, host in plan:
        by.setdefault(svc, []).append(f'"127.0.0.1:{host}:{target}"')
    named = sorted(n for n, x in (services or {}).items() if x.get("container")) if reset_names else []
    lines = ["# Written by tinyguy (lib/tinyguy/serve.py) for this copy: every published port on",
             "# 127.0.0.1, on the copy's own ports, and no fixed container names, so copies don't collide.",
             "services:"]
    for svc in list(by) + [n for n in named if n not in by]:
        lines.append(f"  {svc}:")
        if svc in named:
            lines.append("    container_name: !reset null")
        if svc in by:
            lines += ["    ports: !override", *[f"      - {p}" for p in by[svc]]]
    return "\n".join(lines) + "\n"


# ------------------------------------------------------------------ compose project names
# Each copy's compose project is its own: COMPOSE_PROJECT_NAME is the copy's name (as
# compose writes a project name), for every command Tiny Guy runs for it, so two copies of
# one repository don't share containers, networks or volumes. A script that sets a literal
# name (fixed_project) wins over the variable: Tiny Guy uses that name to find the
# containers, and says that every copy shares it.
# A copy started by an earlier release has its containers under the name compose chose
# then (the file's project_name, a compose file's `name:`, or its folder's name). The
# first time this release starts or stops it, it keeps that name (PROJECT_FILE), found
# from the containers that the copy's own override file started, so Stop and Restart stop
# them and its volumes stay.

PROJECT_FILE = "compose.project"


def copy_project(copy_name: str) -> str:
    """The copy's own compose project name, as compose normalizes one: web-PROJ-116 -> web-proj-116."""
    return re.sub(r"[^a-z0-9_-]+", "", copy_name.lower()).lstrip("_-") or "copy"


def started_here(home: Path, copy_name: str, env: dict) -> set[str]:
    """Compose projects that have containers (running or not) started with this copy's
    override file: those are the copy's, whatever their project name."""
    ov = state_dir(home, copy_name) / "compose.override.yml"
    mine = {str(ov), str(ov.resolve())}
    try:
        out = subprocess.run(["docker", "ps", "-a", "--filter", "label=com.docker.compose.project", "--format",
                              '{{.Label "com.docker.compose.project"}}\t{{.Label "com.docker.compose.project.config_files"}}'],
                             capture_output=True, text=True, timeout=30, env=env).stdout
    except (OSError, subprocess.SubprocessError):
        return set()
    found = set()
    for line in out.splitlines():
        proj, _, files = line.partition("\t")
        if proj and mine & set(files.split(",")):
            found.add(proj)
    return found


def project_name(home: Path, copy_name: str, copy: Path, r: Recipe, env: dict | None = None) -> tuple[str, str]:
    """(the copy's compose project name, where a shared name is set: "" when it's the
    copy's own). With env, an earlier release's running stack is looked for and kept."""
    name, where = fixed_project(copy, r)
    if name:
        return name, where
    rec = state_dir(home, copy_name) / PROJECT_FILE
    kept = _read(rec).strip()
    if re.fullmatch(r"[a-z0-9][a-z0-9_-]*", kept):
        return kept, ""
    mine = copy_project(copy_name)
    if env is not None:
        found = started_here(home, copy_name, env)
        if found and mine not in found:
            kept = sorted(found)[0]
            try:
                rec.write_text(kept + "\n")
            except OSError:
                pass
            return kept, ""
    return mine, ""


def shared_project_warning(name: str, where: str) -> str:
    return (f"Every copy of this repository uses the compose project name {name} (set in {where}), so starting "
            f"one copy replaces the containers of any other copy of it running on your Docker. Without a name "
            f"set there, Tiny Guy gives each copy its own (COMPOSE_PROJECT_NAME).")


def _down_others(home: Path, copy_name: str, keep: str, env: dict, cwd: Path) -> None:
    """Remove the copy's containers under any other project name (an earlier release's), so
    none hold its ports."""
    for p in sorted(started_here(home, copy_name, env) - {keep}):
        _say(f"removing this copy's containers under the compose project name {p}")
        subprocess.run(["docker", "compose", "--project-name", p, "--profile", "*", "down"], cwd=cwd, env=env)


# ------------------------------------------------------------------ names

def host_label(copy_name: str, account: str) -> str:
    """The copy's site name, a DNS label (<= 63): web-alice, web-proj-116-remove-…-1a2b-alice."""
    slug = re.sub(r"[^a-z0-9-]+", "-", copy_name.lower()).strip("-") or "copy"
    label = f"{slug}-{account}"
    if len(label) > 63:
        h = hashlib.sha1(copy_name.encode()).hexdigest()[:4]
        label = f"{slug[:63 - len(account) - 6].rstrip('-')}-{h}-{account}"
    return label


def repo_of(copy: Path) -> str:
    """owner/name from the copy's origin (read from .git/config; no git call)."""
    m = re.search(r'\[remote "origin"\][^\[]*?url\s*=\s*(\S+)', _read(copy / ".git" / "config"))
    if not m:
        return ""
    m2 = re.search(r"[:/]([^/:]+)/([^/]+?)(?:\.git)?/?$", m.group(1))
    return f"{m2.group(1)}/{m2.group(2)}" if m2 else ""


DOPPLER_DIR = Path(os.environ.get("TINYGUY_DOPPLER_DIR", "/etc/tinyguy/doppler"))


def doppler_token_file(home: Path, repo: str) -> Path:
    """The token this person's copies of a repository use: a link the account helper keeps
    pointing at the right one (their own token for it, else a shared one; see provision)."""
    return home / ".config" / "tinyguy" / "doppler" / (repo.replace("/", "__") + ".token")


def doppler_token(home: Path, repo: str) -> str:
    try:
        return doppler_token_file(home, repo).read_text().strip()
    except OSError:
        return ""


# ------------------------------------------------------------------ seed data
# A repository's seed files ([seed_files]) are machine-wide, one folder per repository:
# SEED_ROOT/<owner>__<repo> (lower case), $SEED_DIR for its copies. The account helper
# writes them (an admin's upload, Settings → Machine → Seed files); the dev group reads
# them (SEED_ROOT is root:dev 750, the folders and files inside readable by all, so a
# database image's own user can read them through a bind mount).
# Whether a copy is seeded is the copy's own state, never in the repository: the marker
# file SEED_MARKER in its state_dir. `seed` runs when it's missing and writes it; Reset
# data runs `reset` and writes it.
SEED_ROOT = Path(os.environ.get("TINYGUY_SEED_DIR", "/var/lib/tinyguy/seed"))
SEED_MARKER = "seeded"


def seed_dir(repo: str) -> Path:
    """owner/name -> SEED_ROOT/owner__name (lower case)."""
    return SEED_ROOT / repo.lower().replace("/", "__")


def seeded(home: Path, copy_name: str) -> bool:
    return (state_dir(home, copy_name) / SEED_MARKER).is_file()


def mark_seeded(home: Path, copy_name: str, how: str) -> None:
    sd = state_dir(home, copy_name)
    sd.mkdir(parents=True, exist_ok=True)
    (sd / SEED_MARKER).write_text(f"{how} {time.strftime('%Y-%m-%dT%H:%M:%S%z')}\n")


def missing_seed_files(r: Recipe, env: dict) -> list[str]:
    """The declared seed files that aren't in $SEED_DIR (all of them when there's no $SEED_DIR)."""
    d = env.get("SEED_DIR", "")
    return [n for n, _ in r.seed_files if not d or not (Path(d) / n).is_file()]


def missing_seed_message(r: Recipe, missing: list[str]) -> str:
    desc = dict(r.seed_files)
    return ("seed files missing: " + ", ".join(f"{n} ({desc[n]})" for n in missing)
            + ". An admin uploads them on the Settings page (Machine, Seed files).")


# ------------------------------------------------------------------ containers writing into the copy
# The users container images commonly run their services as (Debian and Alpine
# www-data, nginx, the usual database user, node). Under rootless Docker each maps to one
# of the person's subordinate IDs, which can't read or write the copy (e.g. a .env a
# script wrote with mode 600, or a log folder). Those IDs, and the person, get access to
# the copy through ACLs, with an explicit mask so a file's own mode can't cancel it. The
# IDs belong to that person's own containers only.
CONTAINER_UIDS = (33, 82, 101, 999, 1000)


def subuid_start(user: str) -> int | None:
    for line in _read(Path("/etc/subuid")).splitlines():
        name, _, rest = line.partition(":")
        if name == user:
            return int(rest.split(":")[0])
    return None


def acl_spec(uid: int, start: int) -> str:
    # The usual service users, plus the person's own uid as seen inside a container
    # (tools that run containers "as me", `docker run --user $(id -u)`, e.g. npm.sh).
    inside = sorted(set(CONTAINER_UIDS) | {uid})
    return ",".join([f"u:{start + n - 1}:rwX" for n in inside] + [f"u:{uid}:rwX", "m::rwX"])


def grant_containers(copy: Path, user: str, uid: int) -> bool:
    """Apply the access (now, and as the default for new files). Runs as the person (the
    runner, and the account helper through run_as), so it changes the files they own;
    files their containers made, owned by their subordinate IDs, keep their permissions."""
    start = subuid_start(user)
    if start is None or not shutil.which("setfacl"):
        return False
    spec = acl_spec(uid, start)
    for args in (["-R", "-m", spec], ["-R", "-d", "-m", spec]):
        subprocess.run(["setfacl", *args, str(copy.resolve())], capture_output=True, timeout=600, check=False)   # a group member's real folder
    return True


# ------------------------------------------------------------------ options
# Named settings a copy's site starts with, as environment variables. A repository may
# declare them in its .tinyguy.toml ([options.NAME]: label, type bool | choice | text,
# choices, default, restart); values are set on the box per repository, branch or copy
# (lib/tinyguy/provision.py) and never written into the repository. Undeclared names
# work too (free-form variables) on a person's own copy; repository and branch values
# (everyone's copies) are only for declared names (lib/tinyguy/provision.py).
OPTION_NAME_RE = re.compile(r"^[A-Z][A-Z0-9_]{0,63}$")
# What Tiny Guy itself sets, or what would change how commands run: not options.
RESERVED_OPTIONS = {"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "PWD", "PORT", "SITE_HOST", "SITE_URL",
                    "SEED_DIR", "DOPPLER_TOKEN", "DOCKER_HOST", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "LD_PRELOAD",
                    "LD_LIBRARY_PATH", "PYTHONPATH", "BASH_ENV", "ENV",
                    # a host may set these for an app to post its errors to (Tiny Guy doesn't)
                    "ERRORS_URL", "ERRORS_TOKEN"}
RESERVED_PREFIXES = ("PORT_", "COMPOSE_", "TINYGUY_")
# The one COMPOSE_ name a copy may set: which of the compose files' profiles start (up,
# migrate, the logs). Stop stops every profile's containers (COMPOSE_PROFILES=* for down).
# An option only: [env] and [secrets] refuse it (env_name_ok).
UNRESERVED = {"COMPOSE_PROFILES"}


def option_name_ok(name: str) -> bool:
    return bool(OPTION_NAME_RE.fullmatch(name)) and name not in RESERVED_OPTIONS and (
        name in UNRESERVED or not name.startswith(RESERVED_PREFIXES))


def env_name_ok(name: str) -> bool:
    """A name in [env] or [secrets]: an option's name, except the UNRESERVED ones, which are
    options only (an option, or a person's own variable on their copy)."""
    return option_name_ok(name) and name not in UNRESERVED


# Variables that make a shell, an interpreter, a loader or a tool run other code or read
# other settings (NODE_OPTIONS=--require, PYTHONSTARTUP, PROMPT_COMMAND, GIT_CONFIG_*,
# LD_PRELOAD, ...). An option's value reaches other people's sites and Claude sessions, so
# these are never options (a repository's own [env] may still set them).
DENIED_OPTIONS = {"PATH", "HOME", "SHELL", "USER", "LOGNAME", "ENV", "BASH_ENV", "PROMPT_COMMAND", "PS0", "PS1",
                  "PS2", "PS4", "IFS", "CDPATH", "GLOBIGNORE", "SHELLOPTS", "BASHOPTS", "EDITOR", "VISUAL", "PAGER",
                  "MANPAGER", "BROWSER", "LESSOPEN", "LESSCLOSE", "TMPDIR", "TERM", "TERMINFO", "GCONV_PATH",
                  "LOCPATH", "NLSPATH", "HOSTALIASES", "RESOLV_HOST_CONF", "GLIBC_TUNABLES", "KUBECONFIG",
                  "PHPRC", "PHP_INI_SCAN_DIR", "RUSTC_WRAPPER", "GOFLAGS", "CC", "CXX", "LDFLAGS", "CFLAGS",
                  "CPPFLAGS", "MAKEFLAGS"}
DENIED_PREFIXES = ("NODE_", "NPM_CONFIG_", "YARN_", "PNPM_", "GIT_", "PYTHON", "PERL", "RUBY", "GEM_", "BUNDLE_",
                   "LD_", "DYLD_", "SSH_", "GH_", "GITHUB_", "DOCKER_", "BASH_", "XDG_", "CLAUDE_", "ANTHROPIC_",
                   "DOPPLER_", "COMPOSER_", "CARGO_", "JAVA_", "JDK_", "MAVEN_", "GRADLE_", "MALLOC_", "SUDO_",
                   "LC_", "LANG")
DENIED_SUFFIXES = ("_OPTIONS", "_OPTS", "_PRELOAD", "_PATH", "_HOOK", "_HOOKS",
                   # where a program fetches code or trusts certificates: a value pointing
                   # these elsewhere intercepts tokens or loads other code
                   "_PROXY", "_CA_BUNDLE", "_INDEX_URL", "_REGISTRY")
DENIED_PREFIXES += ("SSL_", "OPENSSL_", "CURL_", "REQUESTS_", "PIP_", "UV_", "COPY_", "HTTP_", "HTTPS_",
                    "ALL_", "NO_PROXY", "FTP_", "GODEBUG")
DENIED_OPTIONS |= {"GOPROXY", "GOTOOLCHAIN", "GOPATH", "GOROOT", "GOPRIVATE", "GONOSUMDB", "GOSUMDB",
                   "GOINSECURE", "GOENV", "GONOPROXY", "GOEXPERIMENT", "SSLKEYLOGFILE"}
ALLOWED_OPTIONS = {"NODE_ENV"}      # a NODE_ name that only selects a mode

# A value is one line of printable text: no control characters and no Unicode line or
# paragraph separators (str.splitlines() splits on those, which would add a name).
_BAD_VALUE_CHARS = re.compile(r"[\x00-\x1f\x7f\x85\u2028\u2029]")


def option_value_ok(value: str) -> bool:
    return len(value) <= 500 and not _BAD_VALUE_CHARS.search(value)


def secret_value_ok(value: str) -> bool:
    """A secret's value: one line of printable text, 1 to 4096 characters (no line breaks:
    encode a multi-line value, e.g. base64)."""
    return 0 < len(value) <= 4096 and not _BAD_VALUE_CHARS.search(value)


def option_allowed(name: str) -> bool:
    """May this name be an option (declared, or set at any level)?"""
    if not option_name_ok(name):
        return False
    if name in ALLOWED_OPTIONS:
        return True
    return name not in DENIED_OPTIONS and not name.startswith(DENIED_PREFIXES) and not name.endswith(DENIED_SUFFIXES)


def declared_options(copy: Path) -> tuple[dict, str]:
    """{NAME: {label, type, choices, default, restart}} from the repository's file, and an
    error message ('' when fine). A mistake in one option leaves the rest usable."""
    f = copy / RECIPE_FILE
    if not f.is_file():
        return {}, ""
    try:
        raw = load_file(_read(f))[0].get("options") or {}
    except ValueError as e:
        return {}, f"{RECIPE_FILE}: {e}"
    out, errs = {}, []
    for name, o in raw.items():
        if not option_name_ok(name) or not isinstance(o, dict):
            errs.append(f"options.{name}: names are UPPER_CASE and not reserved")
            continue
        if not option_allowed(name):
            errs.append(f"options.{name}: changes how programs start (a loader, hook or tool setting): "
                        "not an option (set it in [env])")
            continue
        unknown = set(o) - set(OPTION_KEYS)
        # type: as written, else worked out (choices -> a dropdown, true/false -> on/off, else text)
        typ = o.get("type") or ("choice" if "choices" in o else "bool" if isinstance(o.get("default"), bool) else "text")
        choices = o.get("choices", ["true", "false"] if typ == "bool" else [])
        default = o.get("default", "")
        if isinstance(default, bool):
            default = "true" if default else "false"
        if unknown:
            errs.append(f"options.{name}: unknown key(s) {', '.join(sorted(unknown))}")
            continue
        if typ not in ("bool", "choice", "text"):
            errs.append(f"options.{name}: type must be bool, choice or text")
            continue
        wrong = [k for k in ("label", "help", "restart") if k in o and not isinstance(o[k], str)]
        if wrong:
            errs.append(f"options.{name}: {', '.join(wrong)} must be text")
            continue
        if "choices" in o and not (isinstance(choices, list) and all(isinstance(c, str) for c in choices)):
            errs.append(f"options.{name}: choices must be a list of text")
            continue
        if typ == "choice" and not (isinstance(choices, list) and choices and all(isinstance(c, str) for c in choices)):
            errs.append(f"options.{name}: a choice needs choices")
            continue
        if not isinstance(default, (str, int, float)):
            errs.append(f"options.{name}: default must be a value")
            continue
        default = str(default)
        if typ in ("bool", "choice") and default and default not in choices:
            errs.append(f"options.{name}: default {default!r} isn't one of its choices")
            continue
        restart = o.get("restart", "")
        if restart and not re.fullmatch(r"[A-Za-z0-9_.-]{1,64}", str(restart)):
            errs.append(f"options.{name}: restart must be a compose service name")
            continue
        out[name] = {"label": str(o.get("label", name))[:120], "help": str(o.get("help", ""))[:300], "type": typ,
                     "choices": [str(c) for c in choices], "default": default, "restart": str(restart)}
    return out, "; ".join(errs)


def effective_options(declared: dict, levels: list[tuple[str, dict]]) -> dict:
    """{NAME: {value, source}}: the declared default, then each level in order (repository,
    branch, copy), the last one that sets a name wins. Undeclared names are included."""
    out = {n: {"value": d["default"], "source": "default"} for n, d in declared.items()}
    for level, values in levels:
        for n, v in (values or {}).items():
            out[n] = {"value": v, "source": level}
    return out


def read_branch(copy: Path) -> str:
    head = _read(copy / ".git" / "HEAD").strip()
    return head[16:] if head.startswith("ref: refs/heads/") else ""


def state_dir(home: Path, copy_name: str) -> Path:
    return home / ".config" / "tinyguy" / "serve" / copy_name


# ------------------------------------------------------------------ secrets
# A repository's [secrets] names the values its copies need; the values are kept on the box
# (lib/tinyguy/provision.py: yours, else a shared one), never in the repository. The account
# helper writes the ones for the copy's repository to SECRETS_FILE in the copy's state folder
# (the person's, mode 600) when the site starts and whenever a value changes; copy_env reads
# it, so every command, the terminal and Claude get them in their environment (never on a
# command line). DOPPLER_NAMES_FILE: the declared names the copy's Doppler token supplies
# (names only, recorded at Start), which aren't shown as missing.
SECRETS_FILE = "secrets.env"
DOPPLER_NAMES_FILE = "secrets.doppler"


def secret_values(home: Path, copy_name: str, declared: dict) -> dict:
    """The values of the copy's declared secrets that the box has: {NAME: value}."""
    out = {}
    for k, v in _kv(_read(state_dir(home, copy_name) / SECRETS_FILE, 1_000_000)).items():
        if k in declared and option_allowed(k) and secret_value_ok(v):
            out[k] = v
    return out


def doppler_names(home: Path, copy_name: str) -> list[str]:
    try:
        names = json.loads(_read(state_dir(home, copy_name) / DOPPLER_NAMES_FILE) or "[]")
    except ValueError:
        return []
    return [n for n in names if isinstance(n, str)] if isinstance(names, list) else []


def record_doppler_names(home: Path, copy_name: str, r: Recipe, env: dict) -> None:
    """Which of the copy's declared secrets its Doppler token supplies, in the configs the
    repository reads: `doppler secrets --only-names` (names, never values). Kept when Doppler
    can't be asked."""
    if not (r.secrets and r.doppler and env.get("DOPPLER_TOKEN") and shutil.which("doppler")):
        return
    have: set[str] = set()
    for ref in r.doppler:
        proj, conf = ref.split("/", 1)
        try:
            out = subprocess.run(["doppler", "secrets", "--project", proj, "--config", conf, "--only-names", "--json",
                                  "--no-check-version"], capture_output=True, text=True, timeout=30, env=env)
            names = json.loads(out.stdout) if out.returncode == 0 else None
        except (OSError, subprocess.SubprocessError, ValueError):
            names = None
        if names is None:
            return
        have |= set(names if isinstance(names, list) else names.keys() if isinstance(names, dict) else [])
    f = state_dir(home, copy_name) / DOPPLER_NAMES_FILE
    try:
        f.write_text(json.dumps(sorted(n for n in r.secrets if n in have)) + "\n")
    except OSError:
        pass


# ------------------------------------------------------------------ the runner (as the person)

def copy_key(name: str) -> str:
    """web-PROJ-116 -> WEB_PROJ_116, for COPY_<KEY>_URL / _PORT."""
    return re.sub(r"[^A-Z0-9]+", "_", name.upper()).strip("_")


def _kv(text: str) -> dict:
    out = {}
    for line in text.split("\n"):
        if "=" in line and not line.startswith("#"):
            k, v = line.split("=", 1)
            out[k.strip()] = v.strip()
    return out


def expand(value: str, env: dict) -> str:
    """${NAME} -> env[NAME] (empty when unset); nothing else is interpreted."""
    return re.sub(r"\$\{([A-Za-z_][A-Za-z0-9_]*)\}", lambda m: env.get(m[1], ""), value)


def copy_env(home: Path, copy_name: str) -> dict:
    """What a copy's commands, its terminal and its Claude get, on top of the person's own
    environment: its ports and address (ports.env), every served copy's address and port
    (COPY_<COPY>_URL / _PORT, so linked repositories find each other: yours, not
    someone else's), its repository's seed files' folder (SEED_DIR, when the file has
    [seed_files]), the repository's [env] (with ${...} expanded), then the person's
    options for it, which win, then the values of its [secrets] (a secret without a value
    stays unset)."""
    env: dict[str, str] = {}
    root = state_dir(home, "")
    for f in sorted(root.glob("*/ports.env")) if root.is_dir() else []:
        p = _kv(_read(f))
        if p.get("PORT"):
            env[f"COPY_{copy_key(f.parent.name)}_PORT"] = p["PORT"]
        if p.get("SITE_URL"):
            env[f"COPY_{copy_key(f.parent.name)}_URL"] = p["SITE_URL"]
    env.update(_kv(_read(state_dir(home, copy_name) / "ports.env")))
    copy = home / "projects" / copy_name
    r = detect(copy) if (copy / RECIPE_FILE).is_file() else None
    repo = repo_of(copy)
    if r and r.seed_files and repo:
        env["SEED_DIR"] = str(seed_dir(repo))
    for k, v in (r.env if r else {}).items():
        env[k] = expand(v, {**env, "HOME": str(home)})
    for k, v in _kv(_read(state_dir(home, copy_name) / "options.env")).items():
        if option_allowed(k) and option_value_ok(v):
            env[k] = v
    if r and r.secrets:
        env.update(secret_values(home, copy_name, r.secrets))
    return env


def _env_for(home: Path, copy_name: str) -> dict:
    env = {**os.environ, **copy_env(home, copy_name)}
    if "PORT" not in env:
        raise SystemExit(f"{copy_name} has no ports: press Start on its card on the dashboard.")
    return env


def _say(msg: str) -> None:
    print(f"tinyguy: {msg}", flush=True)


def _check_needs(r: Recipe, env: dict) -> None:
    if "docker" in r.needs and subprocess.run(["docker", "info"], capture_output=True, env=env).returncode:
        raise SystemExit("Your Docker isn't running. An admin can set it up: dev users docker <your login>.")
    if "node" in r.needs and not shutil.which("node"):
        raise SystemExit("Node isn't installed on this machine.")
    if "doppler" in r.needs:
        if not shutil.which("doppler"):
            raise SystemExit("This repository gets its settings from Doppler, and the Doppler CLI isn't installed here.")
        if not env.get("DOPPLER_TOKEN") and \
                subprocess.run(["doppler", "me", "--json"], capture_output=True, env=env).returncode:
            raise SystemExit("This repository gets its settings from Doppler: add a Doppler token for it "
                             "(its card's ⚙ → Doppler).")


# Where the copy's current start is (state_dir/START_STATE): "starting", "ready" (up, migrated,
# seeded; following its logs or running its command) or "failed <why>". Reset data waits for
# "ready" when it has to start the copy first.
START_STATE = "start.state"


def _start_state(home: Path, copy_name: str, state: str) -> None:
    try:
        sd = state_dir(home, copy_name)
        sd.mkdir(parents=True, exist_ok=True)
        (sd / START_STATE).write_text(state[:500] + "\n")
    except OSError:
        pass


def start(copy_name: str) -> int:
    home = Path.home()
    _start_state(home, copy_name, "starting")
    try:
        return _start(home, copy_name)
    except SystemExit as e:
        _start_state(home, copy_name, f"failed {e.code}")
        raise
    except subprocess.CalledProcessError as e:
        _start_state(home, copy_name, f"failed `{e.cmd[-1]}` (exit {e.returncode})")
        raise


def _seed(r: Recipe, home: Path, copy_name: str, work: Path, env: dict, copy: Path, me: str) -> None:
    """A copy's first start (no seed marker): `seed`, then the marker. Without `seed`, the
    marker alone: the start got this far, so the copy is seeded (e.g. a database image
    that loaded $SEED_DIR itself)."""
    if r.seed:
        _say(f"seeding: {r.seed}")
        rc = subprocess.run(["bash", "-lc", r.seed], cwd=work, env=env).returncode
        grant_containers(copy, me, os.getuid())
        if rc:
            raise SystemExit(f"`{r.seed}` failed (exit {rc}); see the lines above. The next start runs it again.")
    mark_seeded(home, copy_name, "seed" if r.seed else "start")
    _say("seeded (the copy's seed marker is set)")


def _start(home: Path, copy_name: str) -> int:
    copy = home / "projects" / copy_name
    if not copy.is_dir():
        raise SystemExit(f"No copy at {copy}.")
    r = detect(copy)
    env = _env_for(home, copy_name)
    tok = doppler_token(home, repo_of(copy))           # theirs, else the shared one
    if tok:
        env["DOPPLER_TOKEN"] = tok
    record_doppler_names(home, copy_name, r, env)
    have = set(secret_values(home, copy_name, r.secrets)) | set(doppler_names(home, copy_name))
    missing = [n for n in r.secrets if n not in have]
    if missing:
        _say(f"missing secrets (unset; set them in Settings → Secrets): {', '.join(missing)}")
    port = int(env["PORT"])
    _say(f"{copy_name}: {r.kind} ({r.source}); site port {port}")
    if r.kind == "none":
        raise SystemExit("Nothing to serve: " + r.source)
    first = not seeded(home, copy_name)        # this start seeds (seed, then the marker)
    if first and r.seed_files:
        missing = missing_seed_files(r, env)
        if missing:                            # before anything runs
            raise SystemExit(missing_seed_message(r, missing))
    _check_needs(r, env)
    work = copy / r.dir
    sd = state_dir(home, copy_name)
    sd.mkdir(parents=True, exist_ok=True)
    if r.errors:                        # the copy's error count is of errors from here on
        mark_errors_start(copy, r, sd)

    if r.kind in ("compose", "scripts"):
        info = compose_services(copy, r)
        services = info.get("services", {})
        site = site_service(services, r.site_service)
        if not site or not services[site]["targets"]:
            raise SystemExit(f"No site service: {r.site_service or 'no service'} publishing a port"
                             f" (services: {', '.join(sorted(services)) or 'none found'}). Set site_service in {RECIPE_FILE}.")
        plan = port_plan(services, site, port)
        ov = sd / "compose.override.yml"
        # Before the override is rewritten: an earlier release's stack is found by it.
        project, shared = project_name(home, copy_name, copy, r, env)
        # A shared project name: the copies collide anyway, and its scripts may use the names.
        ov.write_text(override_yaml(plan, services, reset_names=not shared))
        env["COMPOSE_FILE"] = ":".join([str(copy / f) for f in r.compose_files] + [str(ov)])
        env["COMPOSE_PROJECT_NAME"] = project
        if shared:
            _say("warning: " + shared_project_warning(project, shared))
        else:
            _say(f"compose project {project} (this copy's own)")
        for svc, target, host in plan:
            _say(f"  {svc}:{target} -> 127.0.0.1:{host}" + ("   (the site)" if svc == site else ""))
        named = sorted(n for n, x in services.items() if x.get("container"))
        if named and not shared:
            _say("container_name reset (Docker names them by the project): "
                 + ", ".join(f"{n} ({services[n]['container']})" for n in named))
        _down_others(home, copy_name, project, env, work)
        for net in info.get("external_networks", []):
            subprocess.run(["docker", "network", "create", net], capture_output=True, env=env)
        me = os.environ.get("USER") or os.getlogin()
        if grant_containers(copy, me, os.getuid()):
            _say("containers may read and write this copy")
        if r.prepare and (r.prepare_when == "always"
                          or (r.prepare_when == "images" and _images_missing(copy, r, env))
                          or (r.prepare_when.startswith("missing:") and not (copy / r.prepare_when[8:]).exists())):
            _say(f"preparing: {r.prepare}")
            subprocess.run(["bash", "-lc", r.prepare], cwd=work, env=env, check=True)
        _say(f"starting: {r.up}")
        rc = subprocess.run(["bash", "-lc", r.up], cwd=work, env=env).returncode
        grant_containers(copy, me, os.getuid())      # files `up` just wrote (e.g. a 600 .env)
        if rc:
            raise SystemExit(f"`{r.up}` failed (exit {rc}); see the lines above.")
        if r.migrate:
            _say(f"migrating: {r.migrate}")
            rc = subprocess.run(["bash", "-lc", r.migrate], cwd=work, env=env).returncode
            grant_containers(copy, me, os.getuid())
            if rc:
                raise SystemExit(f"`{r.migrate}` failed (exit {rc}); see the lines above.")
        if first:
            _seed(r, home, copy_name, work, env, copy, me)
        _start_state(home, copy_name, "ready")
        _say("up; following its logs")
        os.chdir(work)
        os.execvpe("docker", ["docker", "compose", "logs", "-f", "--no-color", "--tail", "20"], env)
    else:  # command
        # Dev servers whose scripts run containers too (e.g. Node in Docker): the same access.
        me = os.environ.get("USER") or os.getlogin()
        grant_containers(copy, me, os.getuid())
        if r.prepare and (r.prepare_when == "always" or
                          (r.prepare_when.startswith("missing:") and not (copy / r.prepare_when[8:]).exists())):
            _say(f"preparing: {r.prepare}")
            subprocess.run(["bash", "-lc", r.prepare], cwd=work, env=env, check=True)
            grant_containers(copy, me, os.getuid())
        if first:                              # a dev server: before its command starts
            _seed(r, home, copy_name, work, env, copy, me)
        _start_state(home, copy_name, "ready")
        _say(f"running: {r.command}")
        os.chdir(work)
        os.execvpe("bash", ["bash", "-lc", r.command], env)
    return 0


def _images_missing(copy: Path, r: Recipe, env: dict) -> bool:
    files = sum((["-f", str(copy / f)] for f in r.compose_files), [])
    out = subprocess.run(["docker", "compose", *files, "config", "--images"], capture_output=True, text=True,
                         cwd=copy / r.dir, env=env).stdout.split()
    for img in out:
        if subprocess.run(["docker", "image", "inspect", img], capture_output=True, env=env).returncode:
            return True
    return False


def compose_env(home: Path, copy_name: str, copy: Path, r: Recipe, need_ports: bool = True) -> dict:
    """The environment the copy's Docker commands run with (its override, project, Doppler).
    need_ports=False (checks): also for a copy whose site was never started (no PORT)."""
    env = _env_for(home, copy_name) if need_ports else {**os.environ, **copy_env(home, copy_name)}
    tok = doppler_token(home, repo_of(copy))
    if tok:
        env["DOPPLER_TOKEN"] = tok
    ov = state_dir(home, copy_name) / "compose.override.yml"
    env["COMPOSE_FILE"] = ":".join([str(copy / f) for f in r.compose_files] + ([str(ov)] if ov.exists() else []))
    env["COMPOSE_PROJECT_NAME"] = project_name(home, copy_name, copy, r, env)[0]
    return env


def migrate(copy_name: str) -> int:
    """The Migrate button: the copy's migrate script, with its site's environment."""
    home = Path.home()
    copy = home / "projects" / copy_name
    r = detect(copy)
    if not r.migrate:
        raise SystemExit("This repository has no migrate script (migrate / migrate.sh beside up, or migrate in .tinyguy.toml).")
    _say(f"migrating: {r.migrate}")
    return subprocess.run(["bash", "-lc", r.migrate], cwd=copy / r.dir, env=compose_env(home, copy_name, copy, r)).returncode


# ------------------------------------------------------------------ checks (as the person)
# `python3 -m tinyguy.serve check <copy> [name ...]`: the dashboard's Run checks (a
# background job the account helper starts as the person: provision.op_checks), and
# `dev check` in a terminal or from the copy's Claude. Each check runs in the copy's `dir`
# with the environment migrate gets, as `bash -lc <run>`, in a process group of its own;
# at its timeout the whole group is stopped. The last result of each check is kept in
# the copy's state folder (CHECKS_FILE), its whole output beside it (checks/<name>.log).

CHECK_TIMEOUT = 1800         # seconds, when the file gives none
CHECK_TIMEOUT_MAX = 3600     # Tiny Guy's ceiling: a longer timeout is lowered to this
SITE_WAIT = 600              # how long a needs = "site" check waits for health
CHECKS_FILE = "checks.json"
CHECKS_LOCK = "checks.lock"
FAILED = ("failed", "timed out", "not run")          # the results that count as failed
TAIL_LINES, TAIL_CHARS = 80, 12_000
REPORT_MAX = 20_000_000      # bytes of JUnit XML read
CASES_MAX = 100              # test cases kept per result


def check_timeout(c: dict) -> int:
    return min(c.get("timeout") or CHECK_TIMEOUT, CHECK_TIMEOUT_MAX)


def checks_summary(checks: list[dict]) -> str:
    """One line: "test (required): ./test; lint: npm run lint" (TINYGUY_CHECKS)."""
    parts = []
    for c in checks:
        tags = [t for t in ("required" if c["required"] else "", "needs the site" if c["needs"] == "site" else "") if t]
        parts.append(f"{c['name']}{' (' + ', '.join(tags) + ')' if tags else ''}: {c['run']}")
    return "; ".join(parts)


def checks_prompt(copy_name: str, r: Recipe) -> str:
    """What the copy's Claude is told about its checks (bin/claude-shell: --append-system-prompt)."""
    if not r.checks:
        return ""
    lines = [f"Tiny Guy: this copy ({copy_name}) has checks, from the [checks] tables of its .tinyguy.toml. "
             f"Each runs in {'the top-level folder' if r.dir == '.' else r.dir + '/'} with the copy's environment; "
             "exit 0 passes."]
    for c in r.checks:
        extra = []
        if c["required"]:
            extra.append("required")
        if c["needs"] == "site":
            extra.append("needs the copy's site: it is started first")
        if c["report"]:
            extra.append(f"JUnit report: {c['report']}")
        lines.append(f"- {c['name']}{' (' + '; '.join(extra) + ')' if extra else ''}: {c['run']}")
    required = [c["name"] for c in r.checks if c["required"]]
    lines.append(f"Run them with `dev check {copy_name}` (every check, in order) or `dev check {copy_name} <name>`: "
                 "the result is recorded and shown on the Tiny Guy dashboard. "
                 + (f"Work in this copy counts as done only when every required check passes ({', '.join(required)})."
                    if required else "No check is required."))
    return "\n".join(lines)


def check_env(home: Path, copy_name: str, copy: Path, r: Recipe) -> dict:
    """The environment migrate gets (compose_env), without needing the site's ports."""
    if r.kind in ("compose", "scripts"):
        return compose_env(home, copy_name, copy, r, need_ports=False)
    env = {**os.environ, **copy_env(home, copy_name)}
    tok = doppler_token(home, repo_of(copy))
    if tok:
        env["DOPPLER_TOKEN"] = tok
    return env


def read_checks(sd: Path) -> dict:
    """The copy's last results: {"run": {...}, "results": {name: {...}}}."""
    try:
        d = json.loads(_read(sd / CHECKS_FILE, 2_000_000) or "{}")
    except ValueError:
        d = {}
    if not isinstance(d, dict):
        d = {}
    if not isinstance(d.get("results"), dict):
        d["results"] = {}
    if not isinstance(d.get("run"), dict):
        d["run"] = {}
    return d


def _write_checks(sd: Path, d: dict) -> None:
    tmp = sd / (CHECKS_FILE + ".tmp")
    tmp.write_text(json.dumps(d))
    os.replace(tmp, sd / CHECKS_FILE)


def checks_running(sd: Path) -> bool:
    """Is a run holding the copy's checks lock (the dashboard's job or `dev check`)?"""
    try:
        fd = os.open(sd / CHECKS_LOCK, os.O_RDONLY | os.O_NOFOLLOW)
    except OSError:
        return False
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        return False
    except BlockingIOError:
        return True
    finally:
        os.close(fd)


def checks_state(home: Path, copy_name: str, r: Recipe | None = None, brief: bool = False) -> dict:
    """The copy's checks with their last results, for the dashboard. brief (the copy list):
    names, which are required, which required ones failed, and what's running."""
    copy = home / "projects" / copy_name
    r = r or detect(copy)
    sd = state_dir(home, copy_name)
    d = read_checks(sd)
    running = checks_running(sd)
    out_checks, failed_required = [], []
    for c in r.checks:
        res = d["results"].get(c["name"])
        if isinstance(res, dict) and res.get("status") in ("running", "waiting") and not running:
            res = {**res, "status": "stopped"}      # its run ended without finishing it
        if c["required"] and isinstance(res, dict) and res.get("status") in FAILED:
            failed_required.append(c["name"])
        x = {**c, "timeout": check_timeout(c), "timeout_lowered": bool(c["timeout"] and c["timeout"] > CHECK_TIMEOUT_MAX)}
        if brief:
            x = {"name": c["name"], "required": c["required"], "needs": c["needs"]}
            res = {k: res.get(k) for k in ("status", "finished")} if isinstance(res, dict) else None
        out_checks.append({**x, "result": res})
    run = d["run"] if running else {**d["run"], "current": ""}
    return {"checks": out_checks, "running": running, "current": run.get("current", "") if running else "",
            "run": run, "failed_required": failed_required, "error": r.error}


def site_answers(port: int, path: str, timeout: float = 3) -> bool:
    """Does the site answer: 200-399 on its health path; without one, anything below 500."""
    import http.client
    try:
        conn = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
        conn.request("GET", path or "/", headers={"Host": f"127.0.0.1:{port}", "User-Agent": "tinyguy-check"})
        status = conn.getresponse().status
        conn.close()
    except (OSError, http.client.HTTPException):
        return False
    return status < 400 if path else status < 500


def _unit_state(unit: str, env: dict) -> str:
    try:
        return subprocess.run(["systemctl", "--user", "is-active", unit], capture_output=True, text=True,
                              timeout=20, env=env).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        return ""


def wait_for_site(copy_name: str, r: Recipe, env: dict, wait: int = SITE_WAIT) -> str:
    """Start the copy's site if it isn't running, and wait for its health path: "" once it
    answers, else why not."""
    if r.kind == "none":
        return "it needs the site, and this repository isn't served"
    port = env.get("PORT", "")
    if not port.isdigit():
        return "it needs the site, and the site has never been started: Start it once on the dashboard"
    unit = f"tinyguy-serve@{copy_name}.service"
    if _unit_state(unit, env) not in ("active", "activating", "reloading"):
        _say(f"starting the site ({unit})")
        subprocess.run(["systemctl", "--user", "reset-failed", unit], capture_output=True, env=env, timeout=20)
        subprocess.run(["systemctl", "--user", "start", "--no-block", unit], capture_output=True, env=env, timeout=20)
    _say(f"waiting for the site to answer {r.health or '/'}")
    deadline = time.monotonic() + wait
    while time.monotonic() < deadline:
        if site_answers(int(port), r.health):
            return ""
        if _unit_state(unit, env) == "failed":
            return "the site failed to start (see its log)"
        time.sleep(2)
    return f"the site didn't answer {r.health or '/'} within {wait // 60} minutes"


def junit_cases(path: Path) -> dict:
    """A JUnit XML file -> {"total", "failed", "cases": [the failed ones, at most CASES_MAX]},
    or {"note": why it couldn't be read}. Every <testcase> counts; one with a <failure> or
    <error> failed."""
    import xml.etree.ElementTree as ET
    try:
        if path.stat().st_size > REPORT_MAX:
            return {"note": f"the report is larger than {REPORT_MAX // 1_000_000} MB"}
        root = ET.parse(path).getroot()
    except FileNotFoundError:
        return {"note": "the check didn't write its report"}
    except (OSError, ET.ParseError) as e:
        return {"note": f"the report isn't JUnit XML ({str(e)[:200]})"}
    tag = lambda el: el.tag.rsplit("}", 1)[-1]
    if tag(root) not in ("testsuites", "testsuite", "testcase"):
        return {"note": f"the report isn't JUnit XML (its top element is <{tag(root)}>)"}
    total, cases = 0, []
    failed = 0
    for tc in root.iter():
        if tag(tc) != "testcase":
            continue
        total += 1
        bad = next((x for x in tc if tag(x) in ("failure", "error")), None)
        if bad is None:
            continue
        failed += 1
        if len(cases) < CASES_MAX:
            cases.append({"name": (tc.get("name") or "")[:300], "classname": (tc.get("classname") or "")[:300],
                          "kind": tag(bad), "message": (bad.get("message") or "").strip()[:500],
                          "text": (bad.text or "").strip()[:2000]})
    return {"total": total, "failed": failed, "cases": cases}


def _tail(log: Path) -> str:
    try:
        with open(log, "rb") as f:
            f.seek(max(0, os.fstat(f.fileno()).st_size - TAIL_CHARS))
            text = f.read().decode(errors="replace")
    except OSError:
        return ""
    return "\n".join(text.replace("\r\n", "\n").split("\n")[-TAIL_LINES:])


def _end_group(proc: subprocess.Popen, grace: float = 10) -> None:
    """Stop the check's process group: SIGTERM, then SIGKILL for what's left after `grace`."""
    try:
        os.killpg(proc.pid, signal.SIGTERM)
    except (ProcessLookupError, PermissionError):
        pass
    try:
        proc.wait(timeout=grace)
    except subprocess.TimeoutExpired:
        pass
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except (ProcessLookupError, PermissionError):
        pass
    proc.wait()


class _Stopped(Exception):
    """The run was stopped (SIGTERM: the dashboard's Stop; Ctrl-C in a terminal)."""


def _follow(log: Path, done: threading.Event) -> None:
    """Copy the log to stdout as it grows (dev check in a terminal)."""
    with open(log, "rb") as f:
        while True:
            chunk = f.read(65536)
            if chunk:
                sys.stdout.buffer.write(chunk)
                sys.stdout.flush()
            elif done.is_set():
                return
            else:
                time.sleep(0.2)


def run_check(c: dict, copy_name: str, copy: Path, r: Recipe, env: dict, sd: Path, echo: bool,
              save) -> dict:
    """Run one check -> its result: {status, exit, duration, started, finished, tail, ...}."""
    started = time.time()
    res = {"status": "running", "run": c["run"], "needs": c["needs"], "started": started}
    if c["needs"] == "site":
        save({**res, "status": "waiting", "note": "waiting for the site"})
        why = wait_for_site(copy_name, r, env)
        if why:
            _say(f"{c['name']}: not run: {why}")
            return {**res, "status": "not run", "note": why, "finished": time.time(), "duration": 0}
        started = res["started"] = time.time()
    save(res)
    work = copy / r.dir
    report = work / c["report"] if c["report"] else None
    if report is not None and (report.is_file() or report.is_symlink()):
        report.unlink()                   # an earlier run's report is never shown
    timeout = check_timeout(c)
    logs = sd / "checks"
    logs.mkdir(exist_ok=True)
    log = logs / f"{c['name'][:100]}.log"
    _say(f"{c['name']}: {c['run']}   (in {r.dir}, at most {timeout} s)")
    timed_out = False
    with open(log, "wb") as out:
        proc = subprocess.Popen(["bash", "-lc", c["run"]], cwd=work, env=env, stdin=subprocess.DEVNULL, stdout=out,
                                stderr=subprocess.STDOUT, start_new_session=True)
        done = threading.Event()
        follower = threading.Thread(target=_follow, args=(log, done), daemon=True) if echo else None
        if follower:
            follower.start()
        try:
            proc.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            timed_out = True
        finally:
            # the timeout, a stop, or what the check left running in its group
            _end_group(proc, grace=10 if proc.returncode is None else 0)
            done.set()
            if follower:
                follower.join(timeout=5)
    finished = time.time()
    status = "timed out" if timed_out else "passed" if proc.returncode == 0 else "failed"
    out = {**res, "status": status, "exit": None if timed_out else proc.returncode, "finished": finished,
           "duration": round(finished - started, 1), "timeout": timeout, "tail": _tail(log)}
    if timed_out:
        out["note"] = f"timed out after {timeout} s: Tiny Guy stopped it and everything it started"
    if report is not None:
        out["report"] = {"path": c["report"], **junit_cases(report)}
    _say(f"{c['name']}: {status}" + (f" (exit {proc.returncode})" if status == "failed" else "")
         + f", {out['duration']} s")
    return out


def check(copy_name: str, only: list[str] | None = None, echo: bool = True) -> int:
    """Run the copy's checks (or only those named), one at a time, in the file's order.
    Exit 0 when all of them passed."""
    home = Path.home()
    copy = home / "projects" / copy_name
    if not (copy / ".git").is_dir():
        raise SystemExit(f"No copy at {copy}.")
    r = detect(copy)
    if r.error:
        raise SystemExit(f"{RECIPE_FILE}: {r.error}")
    if not r.checks:
        raise SystemExit(f"This repository has no checks ([checks] in {RECIPE_FILE}).")
    names = [c["name"] for c in r.checks]
    unknown = [n for n in only or [] if n not in names]
    if unknown:
        raise SystemExit(f"No check called {', '.join(unknown)} (its checks: {', '.join(names)}).")
    sel = [c for c in r.checks if not only or c["name"] in only]
    sd = state_dir(home, copy_name)
    sd.mkdir(parents=True, exist_ok=True)
    lock = os.open(sd / CHECKS_LOCK, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        raise SystemExit("Checks are already running for this copy.") from None
    env = check_env(home, copy_name, copy, r)
    state = read_checks(sd)
    before = {c["name"]: state["results"].get(c["name"]) for c in sel}
    state["run"] = {"started": time.time(), "names": [c["name"] for c in sel], "current": "", "finished": None,
                    "stopped": False}
    for c in sel:
        state["results"][c["name"]] = {"status": "waiting", "run": c["run"]}
    _write_checks(sd, state)

    def on_term(signum, frame):
        raise _Stopped()
    signal.signal(signal.SIGTERM, on_term)
    failed, current = [], ""
    try:
        for c in sel:
            current = state["run"]["current"] = c["name"]

            def save(res, name=c["name"]):
                state["results"][name] = res
                _write_checks(sd, state)
            res = run_check(c, copy_name, copy, r, env, sd, echo, save)
            save(res)
            if res["status"] != "passed":
                failed.append(c["name"])
        current = ""
    except (_Stopped, KeyboardInterrupt):
        # A stopped run leaves the checks it didn't finish as they were before it.
        _say(f"stopped at {current}" if current else "stopped")
        for name, prev in before.items():
            if state["results"].get(name, {}).get("status") in ("waiting", "running"):
                if prev is None:
                    state["results"].pop(name, None)
                else:
                    state["results"][name] = prev
        state["run"]["stopped"] = True
        state["run"]["stopped_at"] = current
    finally:
        state["run"]["current"] = ""
        state["run"]["finished"] = time.time()
        _write_checks(sd, state)
        os.close(lock)
    if state["run"]["stopped"]:
        return 130
    _say("all passed" if not failed else f"failed: {', '.join(failed)}")
    return 1 if failed else 0


def reset(copy_name: str, wait: bool = False) -> int:
    """Reset data: the copy's `reset`, then its seed marker. wait: the copy was just started
    (it wasn't running), so its start finishes first."""
    home = Path.home()
    copy = home / "projects" / copy_name
    r = detect(copy)
    if not r.reset:
        raise SystemExit("This repository's .tinyguy.toml has no reset command.")
    if wait:
        _say("starting the copy first")
        f = state_dir(home, copy_name) / START_STATE
        deadline = time.monotonic() + 3600
        while True:
            state = _read(f).strip()
            if state == "ready":
                break
            if state.startswith("failed"):
                raise SystemExit(f"The copy didn't start: {state[7:]}")
            if time.monotonic() > deadline:
                raise SystemExit("The copy didn't start within an hour; see its site log.")
            time.sleep(2)
    if r.kind in ("compose", "scripts"):
        env = compose_env(home, copy_name, copy, r)
    else:
        env = _env_for(home, copy_name)
        tok = doppler_token(home, repo_of(copy))
        if tok:
            env["DOPPLER_TOKEN"] = tok
    missing = missing_seed_files(r, env)
    if missing:
        raise SystemExit(missing_seed_message(r, missing))
    _say(f"resetting: {r.reset}")
    rc = subprocess.run(["bash", "-lc", r.reset], cwd=copy / r.dir, env=env).returncode
    if rc:
        raise SystemExit(f"`{r.reset}` failed (exit {rc}); see the lines above.")
    mark_seeded(home, copy_name, "reset")
    _say("reset; the copy's data is as it was just after seed")
    return 0


def stop(copy_name: str) -> int:
    home = Path.home()
    copy = home / "projects" / copy_name
    (state_dir(home, copy_name) / START_STATE).unlink(missing_ok=True)
    r = detect(copy)
    if r.kind not in ("compose", "scripts"):
        return 0
    try:
        env = _env_for(home, copy_name)
    except SystemExit:
        env = dict(os.environ)
    tok = doppler_token(home, repo_of(copy))
    if tok:
        env["DOPPLER_TOKEN"] = tok
    ov = state_dir(home, copy_name) / "compose.override.yml"
    env["COMPOSE_FILE"] = ":".join([str(copy / f) for f in r.compose_files] + ([str(ov)] if ov.exists() else []))
    # A copy an earlier release started: its stack's name is found and kept (project_name).
    project = env["COMPOSE_PROJECT_NAME"] = project_name(home, copy_name, copy, r, env)[0]
    # Every profile: a service the copy's COMPOSE_PROFILES started stops too, also when the
    # option has changed since (`down` with no profile leaves a profile's containers running).
    env["COMPOSE_PROFILES"] = "*"
    _say(f"stopping: {r.down} (compose project {project})")
    rc = subprocess.run(["bash", "-lc", r.down], cwd=copy / r.dir, env=env).returncode
    _down_others(home, copy_name, project, env, copy / r.dir)
    return rc


# ------------------------------------------------------------------ errors ([errors])
# Read on demand, as the person: the last ERRORS_READ_BYTES of each declared file, and of
# each declared service's `docker compose logs`; error entries picked out by format, and
# repeats grouped (lib/tinyguy/errorlog.py). Nothing reads them in the background. Each
# start keeps the time and each declared file's size (ERRORS_START), so the copy's count is
# of the errors since it last started.

ERRORS_READ_BYTES = 2 * 1024 * 1024
ERRORS_TAIL_LINES = 20_000
ERRORS_START = "errors.start"
ERRORS_COUNT = "errors.count"           # the count since the start, kept ERRORS_COUNT_TTL seconds
ERRORS_COUNT_TTL = 30


def _inside(copy: Path, rel: str) -> Path | None:
    """The file, links resolved, when it is inside the copy."""
    try:
        real = (copy / rel).resolve()
        real.relative_to(copy.resolve())
    except (OSError, ValueError):
        return None
    return real


def mark_errors_start(copy: Path, r: Recipe, sd: Path) -> None:
    files = {}
    for s in r.errors:
        if "file" in s:
            f = _inside(copy, s["file"])
            try:
                st = f.stat() if f and f.is_file() else None
            except OSError:
                st = None
            files[s["file"]] = [st.st_ino, st.st_size] if st else [0, 0]
    (sd / ERRORS_START).write_text(json.dumps({"started": time.time(), "files": files}) + "\n")


def _errors_mark(sd: Path) -> dict | None:
    try:
        mark = json.loads(_read(sd / ERRORS_START))
    except ValueError:
        return None
    return mark if isinstance(mark, dict) and isinstance(mark.get("started"), (int, float)) else None


def _file_tail(f: Path, start: int = 0) -> str:
    """The file from byte `start`, at most its last ERRORS_READ_BYTES (from a whole line)."""
    with open(f, "rb") as fh:
        size = os.fstat(fh.fileno()).st_size
        at = max(start, size - ERRORS_READ_BYTES, 0)
        fh.seek(at)
        text = fh.read(ERRORS_READ_BYTES).decode(errors="replace")
    return text.partition("\n")[2] if at > start else text


def _service_logs(copy: Path, r: Recipe, env: dict, service: str, since: float | None) -> str:
    """A service's output (`docker compose logs`, each line with Docker's time), at most its
    last ERRORS_READ_BYTES."""
    cmd = ["docker", "compose", "logs", "--no-color", "--timestamps", "--no-log-prefix", "--tail", str(ERRORS_TAIL_LINES)]
    if since:
        cmd += ["--since", datetime.fromtimestamp(since, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")]
    p = subprocess.run([*cmd, service], cwd=copy / r.dir, env=env, capture_output=True, timeout=15)
    if p.returncode:
        raise OSError((p.stderr.decode(errors="replace").strip().splitlines() or [f"exit {p.returncode}"])[-1][:200])
    text = p.stdout[-ERRORS_READ_BYTES:].decode(errors="replace")
    return text.partition("\n")[2] if len(p.stdout) > ERRORS_READ_BYTES else text


def read_errors(home: Path, copy_name: str, since_start: bool = False) -> dict:
    """The copy's errors, grouped, newest first (errorlog.group), with the number of error
    entries (count) and what couldn't be read (notes). since_start: only those since the
    copy last started (none when it hasn't started since [errors] was read at a start)."""
    copy = home / "projects" / copy_name
    r = detect(copy)
    sd = state_dir(home, copy_name)
    out = {"copy": copy_name, "declared": bool(r.errors), "read_bytes": ERRORS_READ_BYTES, "since": None,
           "sources": [s.get("file") or f"service {s.get('service')}" for s in r.errors],
           "count": 0, "groups": [], "notes": [r.source] if r.error else []}
    mark = _errors_mark(sd)
    if not r.errors or (since_start and not mark):
        return out
    if since_start:
        out["since"] = mark["started"]
    env: dict | None = None
    parsed = []
    for s, label in zip(r.errors, out["sources"]):
        try:
            if "file" in s:
                f = _inside(copy, s["file"])
                if f is None or not f.is_file():
                    out["notes"].append(f"{label}: no such file in the copy")
                    continue
                start = 0
                if since_start:
                    ino, size = ((mark.get("files") or {}).get(s["file"]) or [0, 0])[:2]
                    st = f.stat()
                    same = st.st_ino == ino and st.st_size >= size          # else replaced or emptied: all of it
                    start = size if same else 0
                parsed.append((label, s["format"], errorlog.parse(_file_tail(f, start), s["format"])))
            else:
                if not r.compose_files:
                    out["notes"].append(f"{label}: services are read with docker compose, and the copy has no compose file")
                    continue
                if env is None:
                    try:
                        env = compose_env(home, copy_name, copy, r)
                    except SystemExit:
                        out["notes"].append(f"{label}: the site hasn't been started yet")
                        env = {}
                if not env:
                    continue
                text = _service_logs(copy, r, env, s["service"], out["since"])
                parsed.append((label, s["format"], errorlog.parse(text, s["format"], stamped=True)))
        except (OSError, subprocess.SubprocessError) as e:
            out["notes"].append(f"{label}: couldn't be read ({e})")
    out["groups"] = errorlog.group(parsed)
    out["count"] = sum(len(entries) for _, _, entries in parsed)
    return out


def error_count(home: Path, copy_name: str) -> int:
    """How many errors the copy has had since it last started (read_errors), kept for
    ERRORS_COUNT_TTL seconds."""
    sd = state_dir(home, copy_name)
    mark = _errors_mark(sd)
    if not mark:
        return 0
    try:
        kept = json.loads(_read(sd / ERRORS_COUNT))
        if kept["started"] == mark["started"] and 0 <= time.time() - kept["at"] < ERRORS_COUNT_TTL:
            return int(kept["count"])
    except (ValueError, KeyError, TypeError):
        pass
    n = read_errors(home, copy_name, since_start=True)["count"]
    try:
        (sd / ERRORS_COUNT).write_text(json.dumps({"started": mark["started"], "at": time.time(), "count": n}) + "\n")
    except OSError:
        pass
    return n


def errors_prompt(copy_name: str, r: Recipe) -> str:
    """What the copy's Claude is told about its errors (bin/claude-shell: --append-system-prompt)."""
    if not r.errors:
        return ""
    where = ", ".join(f"{s['file']} ({s['format']})" if "file" in s else f"the {s['service']} service's output ({s['format']})"
                      for s in r.errors)
    return (f"Tiny Guy: this copy's errors are written to {where}, from the [errors] table of its .tinyguy.toml. "
            f"`dev errors {copy_name}` lists them, grouped by message, newest first, with when each was last seen, "
            f"how many times, and its stack trace; `dev errors {copy_name} --since-start` lists only those since the "
            "site last started.")


def errors_text(res: dict) -> str:
    """read_errors as text, for a terminal and the copy's Claude (`dev errors <copy>`)."""
    name = res["copy"]
    if not res["declared"]:
        return "\n".join([f"{name}: its {RECIPE_FILE} has no [errors] table, so Tiny Guy doesn't know where its errors "
                          "appear (docs/REPO-CONFIG.md, [errors])."] + res["notes"]) + "\n"
    since = (f" since it started at {time.strftime('%Y-%m-%d %H:%M:%S UTC', time.gmtime(res['since']))}"
             if res["since"] else "")
    mb = res["read_bytes"] // (1024 * 1024)
    n, g = res["count"], len(res["groups"])
    out = [f"{name}: {n} error{'' if n == 1 else 's'}{since} ({g} different), newest first; "
           f"read from the last {mb} MB of {', '.join(res['sources'])}"]
    for x in res["groups"]:
        seen = time.strftime("%Y-%m-%d %H:%M:%S UTC", time.gmtime(x["last_seen"])) if x["last_seen"] else "no time in the log"
        out += ["", f"{x['count']}x {x['level']}, last {seen}, {x['source']}", f"  {x['message']}"]
        out += [f"    {d}" for d in x["detail"]]
    out += [f"note: {x}" for x in res["notes"]]
    return "\n".join(out) + "\n"


def describe(copy: Path) -> dict:
    """What the dashboard shows: the recipe, and for Docker setups the services and the port plan."""
    r = detect(copy)
    out = {"recipe": asdict(r), "toml": r.to_toml() if r.kind != "none" else "",
           "configured": r.kind != "none", "from_file": r.source == RECIPE_FILE, "rules": list(RULES),
           "ignored": r.ignored, "project_name_unused": r.source == RECIPE_FILE and bool(r.project_name),
           "checks": [{**c, "timeout": check_timeout(c), "timeout_written": c["timeout"]} for c in r.checks],
           "check_timeout": {"default": CHECK_TIMEOUT, "max": CHECK_TIMEOUT_MAX}}
    if r.seed or r.reset or r.seed_files:
        repo = repo_of(copy)
        out["seed"] = {"dir": str(seed_dir(repo)) if repo and r.seed_files else "",
                       "seeded": seeded(Path.home(), copy.name)}
    if r.kind in ("compose", "scripts"):
        info = compose_services(copy, r)
        services = info.get("services", {})
        site = site_service(services, r.site_service)
        name, shared = project_name(Path.home(), copy.name, copy, r)
        out.update(services=services, site_service=site, external_networks=info.get("external_networks", []),
                   ports=[{"service": s, "target": t, "offset": h} for s, t, h in port_plan(services, site, 0)],
                   compose_project={"name": name, "shared": shared,
                                    "warning": shared_project_warning(name, shared) if shared else ""},
                   container_names={} if shared else
                   {n: x["container"] for n, x in sorted(services.items()) if x.get("container")})
    return out


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="tinyguy-serve")
    ap.add_argument("what", choices=["start", "stop", "migrate", "reset", "describe", "env", "check", "prompt",
                                     "errors", "error-counts"])
    ap.add_argument("copy")
    ap.add_argument("names", nargs="*", help="check: only these checks; error-counts: more copies")
    ap.add_argument("--quiet", action="store_true", help="check: don't print the checks' output")
    ap.add_argument("--wait", action="store_true", help="reset: the copy was just started; wait for its start")
    ap.add_argument("--json", action="store_true", help="errors: as JSON")
    ap.add_argument("--since-start", action="store_true", help="errors: only those since the copy last started")
    a = ap.parse_args(argv)
    if a.names and a.what not in ("check", "error-counts"):
        ap.error("only check takes check names")
    if a.what == "error-counts":        # for the dashboard: {copy: errors since it last started}
        names = [n for n in (a.copy, *a.names) if re.fullmatch(r"[A-Za-z0-9._-]+", n)]
        print(json.dumps({n: error_count(Path.home(), n) for n in names}))
        return 0
    if a.what == "errors":              # `dev errors <copy>`: the copy's errors, for people and its Claude
        res = read_errors(Path.home(), a.copy, a.since_start)
        print(json.dumps(res) if a.json else errors_text(res), end="\n" if a.json else "")
        return 0
    if a.what == "reset":
        return reset(a.copy, a.wait)
    if a.what == "start":
        return start(a.copy)
    if a.what == "stop":
        return stop(a.copy)
    if a.what == "migrate":
        return migrate(a.copy)
    if a.what == "check":
        return check(a.copy, a.names, echo=not a.quiet)
    if a.what == "prompt":  # for claude-shell: what the copy's Claude is told about its checks and errors
        copy = Path.home() / "projects" / a.copy
        r = detect(copy) if (copy / RECIPE_FILE).is_file() else None
        text = "\n\n".join(t for t in (checks_prompt(a.copy, r), errors_prompt(a.copy, r)) if t) if r else ""
        if text:
            print(text)
        return 0
    if a.what == "env":     # for claude-shell and `dev env`: NAME=value lines
        env = copy_env(Path.home(), a.copy)
        copy = Path.home() / "projects" / a.copy
        if (copy / RECIPE_FILE).is_file():     # the agents' list of the copy's checks
            checks = detect(copy).checks
            if checks:
                env["TINYGUY_CHECKS"] = checks_summary(checks)
        for k, v in sorted(env.items()):
            print(f"{k}={v}")
        return 0
    print(json.dumps(describe(Path(a.copy) if "/" in a.copy else Path.home() / "projects" / a.copy)))
    return 0


if __name__ == "__main__":
    sys.exit(main())
