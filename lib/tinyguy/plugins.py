"""Plugins: what a plugin is (its manifest, plugin.toml, plugin API v1), the catalog of a
plugin source, versions, and the record of what this machine has installed.

A plugin source is a git repository laid out as treehousetim/tinyguy-plugins is: a
catalog.toml at the top that lists each plugin (id, name, description, path), and one
directory per plugin with its plugin.toml. A plugin's versions are the repository's tags
"<path>/vX.Y.Z" (messaging/v1.0.0). Tiny Guy installs the commit a tag points to, and
records that commit the first time it sees the tag; a tag that later points elsewhere is
refused (lib/tinyguy/pluginstore.py).

Only admins install plugins and turn them on, for the whole machine (the root helper's
plugins_* operations, lib/tinyguy/provision.py; the work runs in lib/tinyguy/pluginjob.py).
What a plugin may do is the extension points its manifest declares, and nothing else
(lib/tinyguy/pluginapply.py):

    commands      programs in its bin/, named tg-*, linked into /opt/tinyguy/bin (at the end
                  of people's PATH only; never on root's or the machine account's)
    agent_files   a skill or a slash command for each turned-on coding agent, written in
                  each person's home folder, as the person
    panels        static pages shown in a sandboxed frame on the dashboard
    handle        a program the dashboard calls for its panels, run as the person asking
    files         serve: files of the person's own copy, read by the handler's "file" action,
                  served at /plugins/<id>/<version>/files/<copy>/<path> for frames inside its
                  panels; google_fonts: its panels and those files may load Google Fonts
    settings      values an admin sets (bool, choice, text), passed to the plugin

user_services and hooks are reserved names for a later plugin API: a manifest that uses
them is refused.

Files (root's; mode 644, no secrets):
    /var/lib/tinyguy/plugins.json         installed plugins ({id, version, commit, source}),
                                          the previous version kept for rollback, settings,
                                          requested installs, the pins (the commit first seen
                                          for each source, id and version; each id's folder in
                                          its source), the commands and home-folder files each
                                          plugin has written. Unreadable: plugins are refused
                                          (read_state), never pinned again from scratch.
    /var/lib/tinyguy/plugins-index.json   the last look at every source: plugins, versions
    /opt/tinyguy/plugins/<id>/<version>/  an installed version (root:root, 755 / 644)
    /opt/tinyguy/plugins/<id>/current     a link to the version in use
"""
from __future__ import annotations

import contextlib
import fcntl
import json
import os
import re
import tomllib
from dataclasses import dataclass, field
from pathlib import Path, PurePosixPath

from . import config as cfg

API = 1                                   # the plugin API this Tiny Guy provides
ID_RE = cfg.PLUGIN_ID_RE
VERSION_RE = re.compile(r"(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})")
PATH_RE = re.compile(r"[a-z0-9][a-z0-9-]{0,40}")                 # a plugin's directory in its source
ACTION_RE = re.compile(r"[a-z][a-z0-9_-]{0,40}")                 # a handler action
SETTING_RE = re.compile(r"[a-z][a-z0-9_]{0,30}")
AGENT_NAME_RE = re.compile(r"[a-z][a-z0-9-]{0,40}")             # a skill's or command's name
CHOICE_RE = re.compile(r"[A-Za-z0-9._ -]{1,40}")
LICENSE_RE = re.compile(r"[A-Za-z0-9.+-]{1,40}")
HOMEPAGE_RE = re.compile(r"https://[A-Za-z0-9.-]{1,253}(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~%+=&?#/-]*)?")
REQUIRES_RE = re.compile(r">=\s*(" + VERSION_RE.pattern + r")")
# A file inside a plugin: lower-case path parts, no hidden or parent parts.
REL_RE = re.compile(r"(?=.{1,120}$)[a-z0-9][a-z0-9._-]*(?:/[a-z0-9][a-z0-9._-]*)*")
LOCATIONS = ("agent-terminal", "card", "system-tab")
SETTING_TYPES = ("bool", "choice", "text")
TEMPLATE_VARS = ("agents", "person", "args")                     # and settings.<key>
RESERVED = ("user_services", "hooks")
MAX_MANIFEST = 64 * 1024
MAX_TEXT_SETTING = 200
# [files] serve: what the handler's "file" action may answer for the files route. A file's
# media type (the handler names it) is one of FILE_TYPES; the type served is the value there.
FILE_ACTION = "file"
MAX_FILE = 15 * 1024 * 1024                                     # bytes of one file
MAX_FILE_ANSWER = (MAX_FILE + 2) // 3 * 4 + 64 * 1024            # its answer: the file in base64, and JSON
MAX_FILE_PATH = 1024
FILE_TYPES = {
    "text/html": "text/html; charset=utf-8", "text/css": "text/css; charset=utf-8",
    "text/javascript": "text/javascript; charset=utf-8", "application/javascript": "text/javascript; charset=utf-8",
    "application/json": "application/json; charset=utf-8", "text/markdown": "text/markdown; charset=utf-8",
    "text/plain": "text/plain; charset=utf-8", "image/svg+xml": "image/svg+xml", "image/png": "image/png",
    "image/jpeg": "image/jpeg", "image/gif": "image/gif", "image/webp": "image/webp", "image/avif": "image/avif",
    "font/woff2": "font/woff2", "font/woff": "font/woff", "font/ttf": "font/ttf", "font/otf": "font/otf",
    "video/mp4": "video/mp4", "video/webm": "video/webm", "application/pdf": "application/pdf",
}

ROOT = Path(os.environ.get("TINYGUY_PLUGINS_DIR", "/opt/tinyguy/plugins"))
STATE = Path(os.environ.get("TINYGUY_PLUGINS_STATE", "/var/lib/tinyguy/plugins.json"))
INDEX = Path(os.environ.get("TINYGUY_PLUGINS_INDEX", "/var/lib/tinyguy/plugins-index.json"))
CACHE = Path(os.environ.get("TINYGUY_PLUGINS_CACHE", "/var/lib/tinyguy/plugin-sources"))
BIN = Path(os.environ.get("TINYGUY_PLUGINS_BIN", "/opt/tinyguy/bin"))
# Root's PATH (systemd's, sudo's secure_path), and the machine account's: a plugin command
# never takes a name that is, or later becomes, a program in one of these.
ROOT_PATH = ("/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin")
REQUEST_DAYS = 30            # a requested install expires after this many days


class PluginError(Exception):
    """Something about a plugin is refused or failed; the message says what, for an admin."""


# ------------------------------------------------------------------ versions
def version_tuple(v: str) -> tuple[int, int, int]:
    m = VERSION_RE.fullmatch(v or "")
    if not m:
        raise PluginError(f"{v!r} isn't a version (three numbers, such as 1.0.0)")
    return int(m[1]), int(m[2]), int(m[3])


def tag_for(path: str, version: str) -> str:
    """The git tag of a plugin's version: <path>/v<version>."""
    return f"{path}/v{version}"


def version_of_tag(path: str, tag: str) -> str:
    """The version a tag names for the plugin at <path> ("" when it names none)."""
    prefix = f"{path}/v"
    if not tag.startswith(prefix):
        return ""
    v = tag[len(prefix):]
    return v if VERSION_RE.fullmatch(v) else ""


def tinyguy_version() -> tuple[int, int, int]:
    """This Tiny Guy's release, from its newest release tag (0.0.0 when there is none)."""
    from . import version as ver
    tag = ver.current().get("tag", "")
    try:
        return version_tuple(tag[1:]) if tag.startswith("v") else (0, 0, 0)
    except PluginError:
        return (0, 0, 0)


# ------------------------------------------------------------------ the manifest
@dataclass(frozen=True)
class Setting:
    key: str
    type: str
    default: object
    label: str
    choices: tuple[str, ...] = ()

    def check(self, value) -> object:
        """<value> when it fits this setting; PluginError otherwise."""
        if self.type == "bool" and isinstance(value, bool):
            return value
        if self.type == "choice" and isinstance(value, str) and value in self.choices:
            return value
        if self.type == "text" and isinstance(value, str) and _one_line(value, MAX_TEXT_SETTING, empty=True):
            return value
        raise PluginError(f"setting {self.key}: {value!r} isn't a valid {self.type}")


@dataclass(frozen=True)
class AgentFile:
    kind: str                       # "skill" or "command"
    name: str
    description: str
    body: str                       # a file in the plugin: the text, a template
    argument_hint: str = ""
    allowed_commands: tuple[str, ...] = ()


@dataclass(frozen=True)
class Panel:
    location: str
    label: str
    page: str                       # panel/....html
    badge_action: str = ""


@dataclass(frozen=True)
class Manifest:
    id: str
    name: str
    version: str
    description: str
    license: str
    homepage: str
    requires_tinyguy: str
    plugin_api: int
    commands: tuple[str, ...] = ()
    agent_files: tuple[AgentFile, ...] = ()
    panels: tuple[Panel, ...] = ()
    handle: bool = False
    admin_actions: tuple[str, ...] = ()
    settings: tuple[Setting, ...] = ()
    files_serve: bool = False       # [files] serve
    google_fonts: bool = False      # [files] google_fonts
    raw: dict = field(default_factory=dict, compare=False, repr=False)

    def files_needed(self) -> list[tuple[str, bool]]:
        """Every file the manifest names, inside the plugin's directory: (path, executable)."""
        out = [(f"bin/{n}", True) for n in self.commands]
        out += [(f.body, False) for f in self.agent_files]
        out += [(p.page, False) for p in self.panels]
        if self.handle:
            out.append(("handle", True))
        return out

    def extension_points(self) -> list[str]:
        """What turning it on does, one sentence each, starting with a verb: shown to the admin
        before installing (under "When it is on, it:")."""
        out = []
        if self.commands:
            out.append("Adds the commands " + ", ".join(self.commands) + " for everyone (in /opt/tinyguy/bin, at "
                       "the end of people's PATH). They run as the person who runs them.")
        skills = [f.name for f in self.agent_files if f.kind == "skill"]
        commands = ["/" + f.name for f in self.agent_files if f.kind != "skill"]
        if skills or commands:
            what = " and ".join(x for x in (
                ("the skill " if len(skills) == 1 else "the skills ") + ", ".join(skills) if skills else "",
                ("the command " if len(commands) == 1 else "the commands ") + ", ".join(commands) if commands else "") if x)
            out.append(f"Adds {what} to each turned-on coding agent, in each person's home folder, written as the person.")
        for pn in self.panels:
            where = {"agent-terminal": "beside each agent terminal", "card": "from a button on each copy's card",
                     "system-tab": "as a tab in Settings, for admins"}[pn.location]
            out.append(f"Shows the panel \"{pn.label}\" {where}: a page in a sandboxed frame.")
        if self.handle:
            extra = f" Actions for admins only: {', '.join(self.admin_actions)}." if self.admin_actions else ""
            out.append("Runs its handler (the program handle) as the person using a panel, with what the panel "
                       "sends, for at most 20 seconds." + extra)
        if self.files_serve:
            out.append("Reads files from people's copies: its handler, run as the person, reads a file of their own "
                       "copy (at most 15 MB) for a frame inside its panels.")
        if self.google_fonts:
            out.append("Loads fonts from Google Fonts (fonts.googleapis.com, fonts.gstatic.com) in its panels and the "
                       "files they show; Google receives those requests from the person's browser.")
        if self.settings:
            labels = ", ".join(f"\"{st.label}\"" for st in self.settings)
            out.append(("Has one setting for admins: " if len(self.settings) == 1 else "Has settings for admins: ") + labels + ".")
        return out or ["Does nothing: it declares no extension points."]

    def setting(self, key: str) -> Setting | None:
        return next((s for s in self.settings if s.key == key), None)

    def summary(self) -> dict:
        """What the dashboard shows of a manifest (JSON)."""
        return {"id": self.id, "name": self.name, "version": self.version, "description": self.description,
                "license": self.license, "homepage": self.homepage, "requires": self.requires_tinyguy,
                "plugin_api": self.plugin_api, "points": self.extension_points(),
                "commands": list(self.commands), "admin_actions": list(self.admin_actions),
                "panels": [{"location": p.location, "label": p.label, "page": p.page, "badge": p.badge_action}
                           for p in self.panels],
                "files": {"serve": self.files_serve, "google_fonts": self.google_fonts},
                "settings": [{"key": s.key, "type": s.type, "default": s.default, "label": s.label,
                              "choices": list(s.choices)} for s in self.settings]}


def _one_line(v, limit: int, empty: bool = False) -> bool:
    """Is <v> printable text on one line, at most <limit> characters (and not empty)?"""
    return (isinstance(v, str) and len(v) <= limit and (empty or bool(v.strip()))
            and all(ch.isprintable() for ch in v) and not any(0xD800 <= ord(ch) <= 0xDFFF for ch in v))


def _keys(where: str, d, allowed: tuple[str, ...], required: tuple[str, ...] = ()) -> dict:
    """<d> as a table holding only <allowed> keys and every <required> one."""
    if not isinstance(d, dict):
        raise PluginError(f"{where} must be a table")
    unknown = sorted(set(d) - set(allowed))
    if unknown:
        raise PluginError(f"{where}: unknown key(s) {', '.join(unknown)} (allowed: {', '.join(allowed)})")
    missing = [k for k in required if k not in d]
    if missing:
        raise PluginError(f"{where}: missing {', '.join(missing)}")
    return d


def _text(where: str, v, limit: int, empty: bool = False) -> str:
    if not _one_line(v, limit, empty):
        raise PluginError(f"{where} must be text on one line, at most {limit} characters")
    return v


def _list(where: str, v, item_re: re.Pattern, limit: int) -> tuple[str, ...]:
    if not isinstance(v, list) or len(v) > limit or not all(isinstance(x, str) and item_re.fullmatch(x) for x in v):
        raise PluginError(f"{where} must be a list of at most {limit} names matching {item_re.pattern}")
    if len(set(v)) != len(v):
        raise PluginError(f"{where} names something twice")
    return tuple(v)


def command_name_ok(name: str) -> bool:
    """A plugin's command is called tg-<something>."""
    return bool(re.fullmatch(r"tg-[a-z0-9][a-z0-9-]{0,30}", name))


def skill_name_ok(pid: str, name: str) -> bool:
    """A plugin's skill is called <id> or tinyguy-<id>, optionally followed by -<something>."""
    return any(name == p or name.startswith(p + "-") for p in (pid, f"tinyguy-{pid}"))


def _settings(raw) -> tuple[Setting, ...]:
    if not isinstance(raw, dict) or len(raw) > 20:
        raise PluginError("[settings] must hold at most 20 [settings.<key>] tables")
    out = []
    for key, d in raw.items():
        where = f"[settings.{key}]"
        if not SETTING_RE.fullmatch(key):
            raise PluginError(f"{where}: a setting's key is lower-case letters, digits and _")
        _keys(where, d, ("type", "default", "label", "choices"), ("type", "default", "label"))
        if d["type"] not in SETTING_TYPES:
            raise PluginError(f"{where}: type must be one of {', '.join(SETTING_TYPES)}")
        choices = ()
        if d["type"] == "choice":
            choices = _list(f"{where} choices", d.get("choices"), CHOICE_RE, 20)
            if not choices:
                raise PluginError(f"{where}: a choice needs choices")
        elif "choices" in d:
            raise PluginError(f"{where}: choices go only with type = \"choice\"")
        s = Setting(key, d["type"], None, _text(f"{where} label", d["label"], 100), choices)
        try:
            out.append(Setting(key, s.type, s.check(d["default"]), s.label, choices))
        except PluginError:
            raise PluginError(f"{where}: the default isn't a valid {s.type}") from None
    return tuple(out)


def _agent_files(pid: str, raw, commands: tuple[str, ...]) -> tuple[AgentFile, ...]:
    if not isinstance(raw, list) or len(raw) > 20:
        raise PluginError("[[agent_files]]: at most 20")
    out, seen = [], set()
    for i, d in enumerate(raw):
        where = f"[[agent_files]] #{i + 1}"
        _keys(where, d, ("kind", "name", "description", "body", "argument_hint", "allowed_commands"),
              ("kind", "name", "description", "body"))
        kind, name = d["kind"], d["name"]
        if kind not in ("skill", "command"):
            raise PluginError(f"{where}: kind must be \"skill\" or \"command\"")
        if not isinstance(name, str) or not AGENT_NAME_RE.fullmatch(name):
            raise PluginError(f"{where}: name must be lower-case letters, digits and -")
        if kind == "skill" and not skill_name_ok(pid, name):
            raise PluginError(f"{where}: a skill is called {pid} or tinyguy-{pid} (optionally followed by -<more>)")
        if (kind, name) in seen:
            raise PluginError(f"{where}: {kind} {name} is declared twice")
        seen.add((kind, name))
        body = d["body"]
        if not isinstance(body, str) or not REL_RE.fullmatch(body) or not body.endswith(".md"):
            raise PluginError(f"{where}: body must be a .md file in the plugin (lower-case path)")
        allowed = _list(f"{where} allowed_commands", d.get("allowed_commands", []), re.compile(r"[a-z0-9-]{1,45}"), 20)
        stray = [c for c in allowed if c not in commands]
        if stray:
            raise PluginError(f"{where}: allowed_commands may name only this plugin's commands, not {', '.join(stray)}")
        if kind == "skill" and ("argument_hint" in d or allowed):
            raise PluginError(f"{where}: argument_hint and allowed_commands go with commands")
        out.append(AgentFile(kind, name, _text(f"{where} description", d["description"], 500), body,
                             _text(f"{where} argument_hint", d.get("argument_hint", ""), 80, empty=True), allowed))
    return tuple(out)


def _panels(raw, handle: bool, actions_ok) -> tuple[Panel, ...]:
    if not isinstance(raw, list) or len(raw) > 5:
        raise PluginError("[[panels]]: at most 5")
    out = []
    for i, d in enumerate(raw):
        where = f"[[panels]] #{i + 1}"
        _keys(where, d, ("location", "label", "page", "badge_action"), ("location", "label", "page"))
        if d["location"] not in LOCATIONS:
            raise PluginError(f"{where}: location must be one of {', '.join(LOCATIONS)}")
        page = d["page"]
        if not isinstance(page, str) or not REL_RE.fullmatch(page) or not page.startswith("panel/") \
                or not page.endswith(".html"):
            raise PluginError(f"{where}: page must be an .html file in panel/")
        badge = d.get("badge_action", "")
        if badge:
            if not isinstance(badge, str) or not ACTION_RE.fullmatch(badge) or not handle:
                raise PluginError(f"{where}: badge_action names an action of the plugin's handler ([handle])")
            if d["location"] != "agent-terminal":
                raise PluginError(f"{where}: badge_action goes with location = \"agent-terminal\"")
            if not actions_ok(badge):
                raise PluginError(f"{where}: the badge action can't be an admin-only action")
        out.append(Panel(d["location"], _text(f"{where} label", d["label"], 30), page, badge))
    return tuple(out)


def _toml(name: str, text: str) -> dict:
    """<text> parsed; any failure (invalid TOML, nesting too deep for the parser) is a PluginError."""
    try:
        return tomllib.loads(text)
    except Exception as e:  # noqa: BLE001  (RecursionError and the like too: a refusal, never a crash)
        raise PluginError(f"{name} isn't valid TOML: {str(e)[:200] or type(e).__name__}") from None


def parse_manifest(text: str, expect_id: str = "") -> Manifest:
    """plugin.toml's text, validated as plugin API v1: every key known, every value checked
    against an allow-list. PluginError says what is wrong."""
    if len(text.encode()) > MAX_MANIFEST:
        raise PluginError("plugin.toml is larger than 64 KB")
    raw = _toml("plugin.toml", text)
    for r in RESERVED:
        if r in raw:
            raise PluginError(f"plugin.toml: {r} is reserved for a later plugin API; this Tiny Guy provides API {API}")
    _keys("plugin.toml", raw, ("id", "name", "version", "description", "license", "homepage", "requires",
                               "commands", "agent_files", "panels", "handle", "files", "settings"),
          ("id", "name", "version", "description", "license", "homepage", "requires"))
    pid = raw["id"]
    if not isinstance(pid, str) or not ID_RE.fullmatch(pid):
        raise PluginError("plugin.toml: id must be lower-case letters, digits and - (2 to 41 characters, a letter first)")
    if expect_id and pid != expect_id:
        raise PluginError(f"plugin.toml says id = {pid!r}; the catalog says {expect_id!r}")
    version = raw["version"]
    if not isinstance(version, str):
        raise PluginError("plugin.toml: version must be text such as \"1.0.0\"")
    version_tuple(version)
    req = _keys("[requires]", raw["requires"], ("tinyguy", "plugin_api"), ("tinyguy", "plugin_api"))
    m = REQUIRES_RE.fullmatch(req["tinyguy"]) if isinstance(req["tinyguy"], str) else None
    if not m:
        raise PluginError("[requires] tinyguy must be \">=X.Y.Z\"")
    api = req["plugin_api"]
    if not isinstance(api, int) or isinstance(api, bool) or api < 1:
        raise PluginError("[requires] plugin_api must be a number (1)")
    if api > API:
        raise PluginError(f"it needs plugin API {api}; this Tiny Guy provides API {API}")
    homepage = raw["homepage"]
    if not isinstance(homepage, str) or len(homepage) > 300 or not HOMEPAGE_RE.fullmatch(homepage):
        raise PluginError("plugin.toml: homepage must be an https:// address")
    lic = raw["license"]
    if not isinstance(lic, str) or not LICENSE_RE.fullmatch(lic):
        raise PluginError("plugin.toml: license must be an SPDX identifier such as MIT")
    commands = ()
    if "commands" in raw:
        names = _keys("[commands]", raw["commands"], ("names",), ("names",))["names"]
        commands = _list("[commands] names", names, re.compile(r"[a-z0-9-]{1,45}"), 20)
        bad = [n for n in commands if not command_name_ok(n)]
        if bad:
            raise PluginError(f"[commands]: {', '.join(bad)}: a plugin's command is called tg-<name>")
    handle, admin_actions = False, ()
    if "handle" in raw:
        h = _keys("[handle]", raw["handle"], ("admin_actions",))
        admin_actions = _list("[handle] admin_actions", h.get("admin_actions", []), ACTION_RE, 50)
        handle = True
    files_serve, google_fonts = False, False
    if "files" in raw:
        f = _keys("[files]", raw["files"], ("serve", "google_fonts"))
        if not all(isinstance(v, bool) for v in f.values()):
            raise PluginError("[files]: serve and google_fonts are true or false")
        files_serve, google_fonts = f.get("serve", False), f.get("google_fonts", False)
        if files_serve and not handle:
            raise PluginError("[files] serve = true needs [handle]: its \"file\" action reads the files")
        if files_serve and FILE_ACTION in admin_actions:
            raise PluginError("[files] serve = true: the \"file\" action can't be an admin-only action")
    agent_files = _agent_files(pid, raw.get("agent_files", []), commands)
    panels = _panels(raw.get("panels", []), handle, lambda a: a not in admin_actions)
    settings = _settings(raw.get("settings", {}))
    return Manifest(pid, _text("plugin.toml name", raw["name"], 60), version,
                    _text("plugin.toml description", raw["description"], 300), lic, homepage,
                    m.group(1), api, commands, agent_files, panels, handle, admin_actions, settings,
                    files_serve, google_fonts, raw)


def compatible(m: Manifest, tinyguy: tuple[int, int, int] | None = None) -> bool:
    """Does this Tiny Guy meet the manifest's [requires]?"""
    return (tinyguy or tinyguy_version()) >= version_tuple(m.requires_tinyguy) and m.plugin_api <= API


def effective_settings(m: Manifest, saved: dict | None) -> dict:
    """Each of the manifest's settings: the saved value when it is still valid, else its default."""
    out = {}
    for s in m.settings:
        try:
            out[s.key] = s.check((saved or {}).get(s.key, s.default))
        except PluginError:
            out[s.key] = s.default
    return out


def check_settings(m: Manifest, values) -> dict:
    """An admin's new settings: every key known, every value valid (PluginError otherwise)."""
    if not isinstance(values, dict):
        raise PluginError("settings must be an object")
    unknown = sorted(k for k in values if m.setting(str(k)) is None)
    if unknown:
        raise PluginError(f"{m.name} has no setting {', '.join(map(str, unknown))}")
    return {k: m.setting(k).check(v) for k, v in values.items()}


# ------------------------------------------------------------------ the catalog
@dataclass(frozen=True)
class CatalogEntry:
    id: str
    name: str
    description: str
    path: str


def parse_catalog(text: str) -> list[CatalogEntry]:
    """catalog.toml: one [[plugin]] table per plugin (id, name, description, path)."""
    if len(text.encode()) > 256 * 1024:
        raise PluginError("catalog.toml is larger than 256 KB")
    raw = _toml("catalog.toml", text)
    _keys("catalog.toml", raw, ("plugin",))
    items = raw.get("plugin", [])
    if not isinstance(items, list) or len(items) > 200:
        raise PluginError("catalog.toml: [[plugin]] tables, at most 200")
    out, ids, paths = [], set(), set()
    for i, d in enumerate(items):
        where = f"catalog.toml [[plugin]] #{i + 1}"
        _keys(where, d, ("id", "name", "description", "path"), ("id", "name", "description", "path"))
        if not isinstance(d["id"], str) or not ID_RE.fullmatch(d["id"]):
            raise PluginError(f"{where}: id isn't a plugin id")
        if not isinstance(d["path"], str) or not PATH_RE.fullmatch(d["path"]):
            raise PluginError(f"{where}: path must be one directory name (lower-case letters, digits, -)")
        if d["id"] in ids or d["path"] in paths:
            raise PluginError(f"{where}: id or path listed twice")
        ids.add(d["id"])
        paths.add(d["path"])
        out.append(CatalogEntry(d["id"], _text(f"{where} name", d["name"], 60),
                                _text(f"{where} description", d["description"], 300), d["path"]))
    return out


# ------------------------------------------------------------------ the state file
def empty_state() -> dict:
    return {"installed": {}, "settings": {}, "pending": {}, "pins": {}, "paths": {}, "agent_paths": {},
            "commands": {}, "blocked": {}}


def read_state(path: Path | None = None) -> dict:
    """plugins.json, every part present; empty when there is no file yet. A file that is
    there but can't be read, isn't JSON or has a part of the wrong shape is a PluginError:
    the pins in it must never be started again from scratch."""
    st = empty_state()
    f = path or STATE
    try:
        text = f.read_text()
    except FileNotFoundError:
        return st
    except OSError as e:
        raise PluginError(f"{f} can't be read ({e.strerror}); plugins can't be changed until it is fixed") from None
    try:
        d = json.loads(text)
    except ValueError:
        d = None
    if not isinstance(d, dict) or any(k in d and not isinstance(d[k], dict) for k in st):
        raise PluginError(f"{f} isn't valid; plugins can't be changed until it is fixed (or restored)")
    st.update({k: v for k, v in d.items() if k in st})
    return st


def read_state_or_empty(path: Path | None = None) -> dict:
    """read_state() for what only shows plugins (the dashboard, the plugin API): empty when
    plugins.json isn't valid, so nothing is served or on."""
    try:
        return read_state(path)
    except PluginError:
        return empty_state()


def write_state(st: dict, path: Path | None = None) -> None:
    """plugins.json, whole: a temporary file beside it, then renamed (mode 644)."""
    write_json(path or STATE, st)


def write_json(path: Path, d: dict) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_name(f".{path.name}.tmp")
    tmp.write_text(json.dumps(d, indent=1, sort_keys=True))
    os.chmod(tmp, 0o644)
    os.replace(tmp, path)


def read_json(path: Path) -> dict:
    try:
        d = json.loads(path.read_text())
        return d if isinstance(d, dict) else {}
    except (OSError, ValueError):
        return {}


@contextlib.contextmanager
def locked(path: Path | None = None, wait: bool = True):
    """Hold the plugins lock (beside plugins.json): one change to plugins at a time, from
    the helper's job and the daily check alike. Without <wait>, PluginError when someone
    else holds it."""
    lock = (path or STATE).with_name(".plugins.lock")
    lock.parent.mkdir(parents=True, exist_ok=True)
    fd = os.open(lock, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    try:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | (0 if wait else fcntl.LOCK_NB))
        except BlockingIOError:
            raise PluginError("plugins are being changed (a job or the daily check); try again when it has finished") from None
        yield
    finally:
        os.close(fd)


# ------------------------------------------------------------------ installed plugins
def plugin_dir(pid: str, version: str = "current", root: Path | None = None) -> Path:
    """An installed version's directory (or the `current` link)."""
    if not ID_RE.fullmatch(pid) or (version != "current" and not VERSION_RE.fullmatch(version)):
        raise PluginError("no such plugin version")
    return (root or ROOT) / pid / version


def installed_manifest(pid: str, version: str = "current", root: Path | None = None) -> Manifest:
    """The manifest of an installed version, read from its directory and validated again."""
    d = plugin_dir(pid, version, root)
    try:
        text = (d / "plugin.toml").read_text()
    except OSError:
        raise PluginError(f"{pid} isn't installed") from None
    return parse_manifest(text, pid)


def on_plugins(c: cfg.Config, st: dict) -> list[str]:
    """The plugins turned on in the config that are installed (in the config's order)."""
    return [p for p in c.plugins.on if p in st["installed"]]


def safe_rel(rel: str) -> PurePosixPath | None:
    """A relative path inside a plugin's folder, or None: no absolute path, no empty, . or ..
    part (checked on the text as written, before any normalizing)."""
    parts = rel.split("/") if isinstance(rel, str) else []
    if not parts or any(x in ("", ".", "..") or "\x00" in x for x in parts):
        return None
    return PurePosixPath(*parts)


def file_rel(path) -> str | None:
    """A file path in a copy, as the files route takes it (already %-decoded), or None: relative
    (no leading /), no backslash, no empty, . or .. part, no part starting with a dot, no
    control characters; at most MAX_FILE_PATH characters and 32 parts."""
    if not isinstance(path, str) or not 0 < len(path) <= MAX_FILE_PATH or "\\" in path:
        return None
    if any(ord(ch) < 32 or ord(ch) == 127 or 0xD800 <= ord(ch) <= 0xDFFF for ch in path):
        return None
    parts = path.split("/")
    if len(parts) > 32 or any(not x or x.startswith(".") or len(x) > 255 for x in parts):
        return None
    return path


def file_type(ctype) -> str | None:
    """The type the files route serves for a handler's media type (FILE_TYPES), or None."""
    if not isinstance(ctype, str) or len(ctype) > 100:
        return None
    return FILE_TYPES.get(ctype.split(";", 1)[0].strip().lower())
