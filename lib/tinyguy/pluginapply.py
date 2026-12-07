"""A plugin's extension points (plugin API v1), applied when it is turned on and undone when
it is turned off, and its handler, called for the dashboard (as root, through the root
helper and its job; nothing here runs a plugin's code as root).

commands     Each name in [commands] names (tg-*) is a program in the plugin's bin/. It is
             linked as /opt/tinyguy/bin/<name> -> /opt/tinyguy/plugins/<id>/current/bin/<name>,
             so it runs as whoever runs it. /opt/tinyguy/bin is at the end of people's PATH
             only (install.sh: /etc/profile.d, the terminals), never on root's, sudo's or the
             machine account's, so a plugin command can't stand in for a program root runs. A
             name is linked only when nothing is there yet or the link is this plugin's own; a
             name another plugin links, or a program of that name anywhere on root's PATH
             (plugins.ROOT_PATH), refuses the whole step. The daily check looks again
             (blocked_commands): a name that has since appeared on root's PATH is unlinked.
             Undone: exactly the links whose target is this plugin's, nothing else.
agent_files  A skill or a slash command, for each turned-on coding agent, written in each
             person's home folder, as the person (agents.u_sync_marked through run_as).
             Where each agent keeps them is agents.PLUGIN_FILES; the plugin gives a body (a
             template) and core writes the agent's own form around it, with a marker line
             (mark_lines: the whole line is compared, not a part of it). Undone: the files
             with a marker line, at the paths recorded for the plugin (plugins.json
             "agent_paths").
panels       Nothing to apply: the dashboard serves panel/ of a plugin that is on.
handle       call_handler(): the plugin's handle program, as the person who asks, in a
             transient scope in their user slice (memory, tasks and time limited) on a
             machine.

Template variables in a body: {{agents}} (the turned-on agents' ids, comma-separated),
{{person}} (the person's login), {{args}} (where the agent puts a command's arguments),
{{settings.<key>}} (a setting's value). Any other {{...}} refuses the plugin.
"""
from __future__ import annotations

import json
import os
import pwd
import re
import secrets
import selectors
import subprocess
import threading
import time
from pathlib import Path

from . import agents as ag
from . import config as cfg
from . import plugins as pl

MAX_ANSWER = 256 * 1024             # bytes of a handler's answer
MAX_REQUEST = 16 * 1024             # bytes of what a panel sends
HANDLER_TIMEOUT = 20.0
SYSTEM_DIRS = pl.ROOT_PATH
SCOPE_LIMITS = ("MemoryMax=512M", "TasksMax=64", "RuntimeMaxSec=25")
# The marker lines core's own messaging wrote before it was a plugin: the messaging plugin's
# files take their place.
LEGACY_MARKS = {"messaging": ["<!-- tinyguy:messaging: written by Tiny Guy while messaging between agents is on; "
                              "it is removed when messaging is turned off. -->",
                              "# tinyguy:messaging: written by Tiny Guy while messaging between agents is on; "
                              "it is removed when messaging is turned off."]}
VAR_RE = re.compile(r"\{\{\s*([A-Za-z0-9_.-]*)\s*\}\}")


def mark(pid: str) -> str:
    """The marker in every file written for plugin <pid>."""
    return f"tinyguy:{pid}"


def _note(pid: str) -> str:
    return f"{mark(pid)}: written by Tiny Guy while the {pid} plugin is on; it is removed when the plugin is turned off."


def mark_lines(pid: str) -> list[str]:
    """The exact lines that make a file in a home folder this plugin's (Markdown, TOML)."""
    return [f"<!-- {_note(pid)} -->", f"# {_note(pid)}", *LEGACY_MARKS.get(pid, [])]


# ------------------------------------------------------------------ commands
def link_target(pid: str, name: str, root: Path | None = None) -> str:
    return str(pl.plugin_dir(pid, "current", root) / "bin" / name)


def check_commands(m: pl.Manifest, others: dict[str, str], bin_dir: Path | None = None,
                   root: Path | None = None, system_dirs: tuple[str, ...] = SYSTEM_DIRS) -> None:
    """Refuse (PluginError) when one of <m>'s command names is taken: by another plugin
    (<others>: {name: plugin id}), by a file or someone else's link in /opt/tinyguy/bin, or
    by a program anywhere on root's PATH."""
    b = bin_dir or pl.BIN
    for name in m.commands:
        if not pl.command_name_ok(name):
            raise pl.PluginError(f"{name} isn't a plugin command's name (tg-*)")
        if others.get(name, m.id) != m.id:
            raise pl.PluginError(f"the command {name} belongs to the plugin {others[name]}")
        p = b / name
        if os.path.lexists(p):
            try:
                ours = os.readlink(p) == link_target(m.id, name, root)
            except OSError:
                ours = False
            if not ours:
                raise pl.PluginError(f"{p} is already there; the command {name} can't be added")
        on_path = blocked_commands([name], system_dirs)
        if on_path:
            raise pl.PluginError(f"{name} is a program on root's PATH ({on_path[name]}); a plugin can't use that name")


def blocked_commands(names: list[str], system_dirs: tuple[str, ...] = SYSTEM_DIRS) -> dict[str, str]:
    """{name: the program's path} for each name that is a program in a folder of root's PATH."""
    out = {}
    for name in names:
        for d in system_dirs:
            if os.path.lexists(os.path.join(d, name)):
                out[name] = os.path.join(d, name)
                break
    return out


def link_commands(m: pl.Manifest, others: dict[str, str], bin_dir: Path | None = None,
                  root: Path | None = None) -> list[str]:
    """Link each of <m>'s commands into /usr/local/bin (after check_commands); returns the names."""
    b = bin_dir or pl.BIN
    check_commands(m, others, b, root)
    b.mkdir(mode=0o755, parents=True, exist_ok=True)
    os.chmod(b, 0o755)
    for name in m.commands:
        target = link_target(m.id, name, root)
        if os.path.islink(b / name) and os.readlink(b / name) == target:
            continue
        tmp = b / f".tinyguy-{name}-{secrets.token_hex(4)}"
        os.symlink(target, tmp)
        os.replace(tmp, b / name)
    return list(m.commands)


def unlink_commands(pid: str, names: list[str], bin_dir: Path | None = None, root: Path | None = None) -> list[str]:
    """Remove /usr/local/bin/<name> for each name whose link is this plugin's; returns those removed."""
    b, out = bin_dir or pl.BIN, []
    for name in names:
        if not isinstance(name, str) or "/" in name or name in ("", ".", ".."):
            continue
        p = b / name
        try:
            if os.readlink(p) == link_target(pid, name, root):
                p.unlink()
                out.append(name)
        except OSError:
            pass
    return out


# ------------------------------------------------------------------ agent files
def agent_paths(m: pl.Manifest) -> list[str]:
    """Every path (under ~) the plugin's agent files may take, for every agent."""
    return sorted({ag.plugin_file_path(a, f.kind, f.name) for a in ag.PLUGIN_FILES for f in m.agent_files})


def own_dirs(m: pl.Manifest) -> list[str]:
    """The folders made for the plugin's files (a skill's, Grok Build's command's): removed when left empty."""
    return sorted({f.name for f in m.agent_files})


def fill(template: str, values: dict) -> str:
    """<template> with each {{name}} replaced by values[name]; PluginError for an unknown name."""
    def one(mo: re.Match) -> str:
        if mo[1] not in values:
            raise pl.PluginError(f"unknown template variable {{{{{mo[1]}}}}}")
        return values[mo[1]]
    return VAR_RE.sub(one, template)


def _q(text: str) -> str:
    """A YAML (and TOML) double-quoted string: JSON's escapes, characters outside ASCII as they are."""
    return json.dumps(text, ensure_ascii=False).replace("\x7f", "\\u007f")


def render_file(pid: str, agent: str, f: pl.AgentFile, body: str, values: dict) -> str:
    """One agent's file for <f>: its own form (Markdown with front matter, or Gemini CLI's
    TOML), the marker, and the body with the variables filled in."""
    text = fill(body, {**values, "args": "{{args}}" if agent == "gemini" else "$ARGUMENTS"})
    note = _note(pid)
    if agent == "gemini" and f.kind == "command":
        return f"# {note}\ndescription = {_q(f.description)}\nprompt = {_q(text)}\n"
    front = []
    if f.kind == "skill" or agent == "grok":
        front.append(f"name: {f.name}")
    front.append(f"description: {_q(f.description)}")
    if f.kind == "command":
        if f.argument_hint:
            front.append(f"argument-hint: {_q(f.argument_hint)}")
        if agent == "claude" and f.allowed_commands:
            front.append("allowed-tools: " + ", ".join(f"Bash({c}:*)" for c in f.allowed_commands))
        if agent == "grok":
            front += ["user-invocable: true", "disable-model-invocation: true"]
    return "---\n" + "\n".join(front) + f"\n---\n<!-- {note} -->\n\n{text}"


def template_values(agents: list[str], person: str, settings: dict) -> dict:
    """The variables a body may use (each value printable, on one line)."""
    def clean(v) -> str:
        v = ("true" if v else "false") if isinstance(v, bool) else str(v)
        return " ".join("".join(ch if ch.isprintable() else " " for ch in v).split())[:200]
    return {"agents": ", ".join(agents), "person": clean(person),
            **{f"settings.{k}": clean(v) for k, v in settings.items()}}


def render_files(m: pl.Manifest, pdir: Path, agents: list[str], person: str, settings: dict) -> dict[str, str]:
    """{path under ~: text}: <m>'s agent files for each of these turned-on agents."""
    values = template_values(agents, person, settings)
    out: dict[str, str] = {}
    for f in m.agent_files:
        body = (pdir / f.body).read_text()
        for a in agents:
            if a in ag.PLUGIN_FILES:
                out[ag.plugin_file_path(a, f.kind, f.name)] = render_file(m.id, a, f, body, values)
    return out


def check_templates(m: pl.Manifest, pdir: Path) -> None:
    """Render every agent's files once with sample values: an unknown variable, or a Gemini
    CLI command that isn't valid TOML, refuses the plugin before it is used."""
    import tomllib
    files = render_files(m, pdir, list(ag.PLUGIN_FILES), "person@example.com", pl.effective_settings(m, {}))
    for path, text in files.items():
        if path.endswith(".toml"):
            try:
                tomllib.loads(text)
            except tomllib.TOMLDecodeError as e:
                raise pl.PluginError(f"{path} wouldn't be valid TOML: {e}") from None


def person_plan(c: cfg.Config, st: dict, login: str, root: Path | None = None,
                only: str = "") -> list[tuple[str, dict, list, list]]:
    """For one person: (plugin id, wanted files, candidate paths, folders) for each plugin that
    is on (its files) or has files recorded while off (none wanted: they are removed); with
    <only>, for that plugin alone."""
    agents = [a.id for a in ag.turned_on(c)]
    out = []
    on = pl.on_plugins(c, st)
    for pid in sorted(set(on) | set(st["agent_paths"])):
        if only and pid != only:
            continue
        recorded = list(st["agent_paths"].get(pid, []))
        want, dirs = {}, []
        if pid in on:
            m = pl.installed_manifest(pid, st["installed"][pid]["version"], root)
            pdir = pl.plugin_dir(pid, st["installed"][pid]["version"], root)
            want = render_files(m, pdir, agents, login, pl.effective_settings(m, st["settings"].get(pid)))
            dirs = own_dirs(m)
            recorded = sorted(set(recorded) | set(agent_paths(m)))
        dirs = sorted(set(dirs) | {Path(p).parent.name for p in recorded if p.endswith("SKILL.md")})
        out.append((pid, want, recorded, dirs))
    return out


def sync_person(unix: str, home: str, login: str, c: cfg.Config, st: dict, run_as, root: Path | None = None,
                only: str = "") -> list[str]:
    """Write and remove one person's plugin files (of every plugin, or <only>), as them
    (<run_as>: provision.run_as). Returns a line per plugin."""
    lines = []
    for pid, want, candidates, dirs in person_plan(c, st, login, root, only):
        if not want and not candidates:
            continue
        res = run_as(unix, ag.u_sync_marked, home, want, candidates, mark_lines(pid), dirs, timeout=30)
        said = {"written": "wrote", "removed": "removed", "kept": "left their own"}
        parts = [f"{said[k]} {', '.join('~/' + f for f in res[k])}" for k in said if res[k]]
        lines.append(f"{pid} files: " + ("; ".join(parts) if parts else "up to date"))
    return lines


# ------------------------------------------------------------------ the handler
def handler_env(pw: pwd.struct_passwd, pid: str, pdir: Path) -> dict:
    """The handler's whole environment: the person's own names, a system PATH, and where
    Tiny Guy's plugin API is. Nothing from the root helper's environment except the test
    paths of the config and plugins.json, when they are set."""
    env = {"HOME": pw.pw_dir, "USER": pw.pw_name, "LOGNAME": pw.pw_name, "LANG": "C.UTF-8",
           "PATH": "/usr/local/bin:/usr/bin:/bin", "XDG_RUNTIME_DIR": f"/run/user/{pw.pw_uid}",
           "TINYGUY_CORE": str(cfg.REPO_ROOT), "TINYGUY_PLUGIN": pid, "TINYGUY_PLUGIN_DIR": str(pdir)}
    for k in ("TINYGUY_CONFIG", "TINYGUY_PLUGINS_STATE", "TINYGUY_PLUGINS_DIR"):
        if os.environ.get(k):
            env[k] = os.environ[k]
    return env


def use_scope() -> bool:
    """Run handlers in a systemd scope: as root, on a machine systemd manages, with setpriv
    (util-linux) to take on the person's identity inside it."""
    import shutil
    return (os.geteuid() == 0 and os.path.isdir("/run/systemd/system") and bool(shutil.which("systemd-run"))
            and bool(shutil.which("setpriv")))


def handler_command(pw: pwd.struct_passwd, exe: Path, unit: str, scope: bool) -> list[str]:
    """The handler's command line: in a transient scope (unit <unit>) in the person's user
    slice, with SCOPE_LIMITS; inside it, setpriv takes on their uid, gid and supplementary
    groups (--init-groups) and drops every capability before running the handler. (systemd-run
    --scope --uid= keeps root's supplementary groups, so it isn't used for that.) Without a
    scope (tests, not root): the program alone."""
    if not scope:
        return [str(exe)]
    return ["systemd-run", "--scope", "--quiet", f"--unit={unit}", f"--slice=user-{pw.pw_uid}.slice",
            *(f"--property={p}" for p in SCOPE_LIMITS), "--",
            "setpriv", f"--reuid={pw.pw_uid}", f"--regid={pw.pw_gid}", "--init-groups", "--inh-caps=-all",
            "--bounding-set=-all", "--no-new-privs", "--", str(exe)]


def call_handler(unix: str, pid: str, pdir: Path, payload: dict, timeout: float = HANDLER_TIMEOUT,
                 cap: int = MAX_ANSWER, scope: bool | None = None) -> dict:
    """Run <pdir>/handle as <unix>, with <payload> as JSON on stdin: their uid, gid and
    groups; cwd /; umask 077; a new session; handler_env(); on a machine, in a scope of their
    user slice (use_scope). Its answer: one JSON object on stdout, at most <cap> bytes,
    within <timeout> seconds; otherwise PluginError. Afterwards, whatever is left of it is
    killed (its process group, and its scope). Its stderr is discarded (it may hold the
    person's data)."""
    pw = pwd.getpwnam(unix)
    scope = use_scope() if scope is None else scope
    ids: dict = {}
    if os.geteuid() == 0 and not scope:
        ids = {"user": pw.pw_uid, "group": pw.pw_gid, "extra_groups": os.getgrouplist(unix, pw.pw_gid)}
    elif os.geteuid() not in (0, pw.pw_uid):
        raise pl.PluginError(f"only root can run a handler as {unix}")
    unit = f"tinyguy-plugin-{pid}-{secrets.token_hex(6)}"
    proc = subprocess.Popen(handler_command(pw, pdir / "handle", unit, scope), stdin=subprocess.PIPE,
                            stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, cwd="/", env=handler_env(pw, pid, pdir),
                            umask=0o077, start_new_session=True, close_fds=True, **ids)
    data = json.dumps(payload).encode()
    threading.Thread(target=_feed, args=(proc, data), daemon=True).start()
    try:
        out, why = _read_capped(proc, time.monotonic() + timeout, cap)
    finally:
        _kill(proc, unit if scope else "")         # before it is reaped: its pid stays its group's
    rc = proc.returncode
    if why:
        raise pl.PluginError(f"the {pid} plugin's handler {why}")
    if rc != 0:
        raise pl.PluginError(f"the {pid} plugin's handler failed (exit {rc})")
    try:
        answer = json.loads(out)
    except ValueError:
        raise pl.PluginError(f"the {pid} plugin's handler didn't answer with JSON") from None
    if not isinstance(answer, dict):
        raise pl.PluginError(f"the {pid} plugin's handler didn't answer with an object")
    return answer


def _feed(proc: subprocess.Popen, data: bytes) -> None:
    try:
        proc.stdin.write(data)
        proc.stdin.close()
    except OSError:
        pass


def _read_capped(proc: subprocess.Popen, deadline: float, cap: int) -> tuple[bytes, str]:
    """stdout until it ends: (what was read, "" or why it was cut off)."""
    buf = bytearray()
    sel = selectors.DefaultSelector()
    sel.register(proc.stdout, selectors.EVENT_READ)
    try:
        while True:
            left = deadline - time.monotonic()
            if left <= 0:
                return bytes(buf), f"took longer than {HANDLER_TIMEOUT:g} seconds"
            if not sel.select(left):
                continue
            chunk = os.read(proc.stdout.fileno(), 65536)
            if not chunk:
                break
            buf += chunk
            if len(buf) > cap:
                return bytes(buf), f"answered with more than {cap // 1024} KB"
        while not _exited(proc):              # stdout closed; give it until the deadline to exit
            if time.monotonic() > deadline:
                return bytes(buf), f"took longer than {HANDLER_TIMEOUT:g} seconds"
            time.sleep(0.02)
        return bytes(buf), ""
    finally:
        sel.close()
        proc.stdout.close()


def _exited(proc: subprocess.Popen) -> bool:
    """Has it exited? Without reaping it (WNOWAIT), so its pid can't be reused before _kill."""
    try:
        return os.waitid(os.P_PID, proc.pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None
    except ChildProcessError:
        return True


def _kill(proc: subprocess.Popen, unit: str = "") -> None:
    """Kill the handler's process group (whatever it started and left running), and stop
    its scope (what left the group), then reap it."""
    import signal
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except OSError:
        pass
    if unit:
        subprocess.run(["systemctl", "stop", "--quiet", f"{unit}.scope"], capture_output=True, timeout=10, check=False)
    proc.wait()
