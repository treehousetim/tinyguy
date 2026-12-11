"""Load and validate this machine's config file, and the catalog.

Every Tiny Guy is multi-user: people sign in with their Tailscale login and work in
their own Linux account; the machine account (admin_account, "tinyguy") runs the
dashboard. The catalog is the repositories anyone on the machine can add to their own
list (admins keep it: Settings → Catalog); each person's list (lib/tinyguy/lists.py) holds
their copies (~/projects/<name> in their account), each with its own agent terminal and
dev site. Everything that names a path or a session goes through here, so the validation
rules live in one place.

Which file: /etc/tinyguy/config.toml, this machine's own config (outside the repository,
so every machine runs the same code); a new machine starts from
config/TEMPLATE.toml.example. $TINYGUY_CONFIG (a path) is used first, for tests and
checks. Machines set up before that file existed name a file in the repository's config/
folder in /etc/tinyguy/machine ("<name>" means config/<name>.toml), or use
config/projects.toml; install.sh copies that file to /etc/tinyguy/config.toml on the
next upgrade.

The catalog: /etc/tinyguy/catalog.d/<owner>__<name>.toml, one file per repository, and
/etc/tinyguy/catalog-groups.d/<name>.toml, one per group of repositories; the account
helper writes them. Earlier releases kept one shared list instead: [[project]] and
[[workspace]] in config.toml, /etc/tinyguy/projects.d and /etc/tinyguy/groups.d.
load_legacy() reads that list; migration 0003 (`python3 -m tinyguy.lists import-legacy`)
copies it into the catalog and each person's list. [[project]] and [[workspace]] in
config.toml are still accepted, read as catalog entries, until install.sh's last step
removes them (migrate_catalog).
"""

from __future__ import annotations

import contextlib
import fcntl
import json
import os
import re
import tempfile
import tomllib
from dataclasses import dataclass, field
from pathlib import Path

from . import dnsprovider

REPO_ROOT = Path(__file__).resolve().parents[2]
CONFIG_DIR = REPO_ROOT / "config"
# Machines set up before /etc/tinyguy/config.toml existed, with no /etc/tinyguy/machine.
DEFAULT_CONFIG = CONFIG_DIR / "projects.toml"
TEMPLATE_CONFIG = CONFIG_DIR / "TEMPLATE.toml.example"
MACHINE_FILE = Path(os.environ.get("TINYGUY_MACHINE_FILE", "/etc/tinyguy/machine"))
# This machine's own config, outside the repository.
MACHINE_CONFIG = Path(os.environ.get("TINYGUY_MACHINE_CONFIG", "/etc/tinyguy/config.toml"))
# Earlier releases' shared list, read only by load_legacy(): the projects added on the
# dashboard (one TOML file each, the keys of a [[project]]) and the groups made there.
PROJECTS_D = Path(os.environ.get("TINYGUY_PROJECTS_D", "/etc/tinyguy/projects.d"))
GROUPS_D = Path(os.environ.get("TINYGUY_GROUPS_D", "/etc/tinyguy/groups.d"))
# The catalog (the account helper writes it): one file per repository, one per group.
CATALOG_D = Path(os.environ.get("TINYGUY_CATALOG_D", "/etc/tinyguy/catalog.d"))
CATALOG_GROUPS_D = Path(os.environ.get("TINYGUY_CATALOG_GROUPS_D", "/etc/tinyguy/catalog-groups.d"))
PROJECTS_DIR = Path(os.environ.get("TINYGUY_PROJECTS", Path.home() / "projects"))

# Project names become directory names, systemd instance names and tmux session
# names, so they are held to a strict set of characters.
NAME_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$")
# A GitHub repository, owner/name (the config's [[project]] repo key has always taken this).
REPO_RE = re.compile(r"^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$")
HOST_RE = re.compile(r"^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
# A git branch name, held to what git allows (git check-ref-format) and no more.
BRANCH_RE = re.compile(r"^(?!-)(?!.*\.\.)(?!.*//)(?!.*@\{)(?!.*\.lock$)(?!.*/$)(?!.*\.$)[A-Za-z0-9._/-]{1,200}$")


class ConfigError(ValueError):
    pass


@dataclass(frozen=True)
class Project:
    """A copy: a repository on a person's list under a name (~/projects/<name> in their
    account). load_legacy() gives earlier releases' shared-list entries in the same shape."""
    name: str
    repo: str
    label: str
    added_by: str = ""         # the shared list (load_legacy): the Tailscale login that added it
    branch: str = ""           # where a new copy starts ("" = default branch); switch freely after
    source: str = ""           # the shared list (load_legacy): config file or projects.d/<name>.toml
    origin: str = ""           # on a person's list: catalog, github, list, given:<login> or migrated
    added: int = 0             # on a person's list: when it was added (Unix time)
    removed_at: int = 0        # on a person's list: when its person removed it (Remove my copy); cleanup
                               # deletes it once the grace period has passed (lib/tinyguy/cleanup.py)
    rc_name: str = ""          # on a person's list: the last part of its Remote Control session's name
                               # ("" = the checked-out branch; lib/tinyguy/remotecontrol.py)

    @property
    def path(self) -> Path:
        """This account's copy (each person's is in their own home)."""
        return PROJECTS_DIR / self.name

    @property
    def github(self) -> str:
        return f"https://github.com/{self.repo}"

    @property
    def tmux_session(self) -> str:
        # tmux treats '.' and ':' specially in target names.
        return "claude-" + re.sub(r"[.:]", "_", self.name)


@dataclass(frozen=True)
class Workspace:
    """Several projects worked on together by one Claude session.

    The session runs in ~/projects/<name> (a plain folder, not a clone) with the
    member copies moved inside it (each ~/projects/<copy> left as a link) and added
    as extra working directories. The members keep their own git history, sites
    and releases; they just don't get a Claude session of their own.
    """
    name: str
    label: str
    members: list[Project]
    source: str = ""                # the shared list (load_legacy): the config file, or groups.d/<name>.toml
    added_by: str = ""              # the shared list (load_legacy): the Tailscale login that made it
    formerly: tuple[str, ...] = ()  # earlier names (the folder is renamed on the person's next sync)
    catalog: str = ""               # the catalog group it came from ("" = none): its hand-written files
    rc_name: str = ""               # its Remote Control session's name after the machine prefix ("" = the label)

    @property
    def path(self) -> Path:
        return PROJECTS_DIR / self.name

    @property
    def tmux_session(self) -> str:
        return "claude-" + re.sub(r"[.:]", "_", self.name)


@dataclass(frozen=True)
class CatalogEntry:
    """A repository in the catalog: anyone may add a copy of it to their list. `branch` is
    where a copy added from the catalog starts ("" = the repository's default branch). A
    removed entry (removed_at set: its file stays, as a tombstone) can't be added from the
    catalog; copies people have keep working."""
    repo: str
    label: str
    branch: str = ""
    added_by: str = ""
    source: str = ""           # catalog.d/<file>, or the config file ([[project]]: read-only)
    removed_at: int = 0
    removed_by: str = ""
    added: int = 0

    @property
    def removed(self) -> bool:
        return bool(self.removed_at)

    @property
    def read_only(self) -> bool:
        """From config.toml's [[project]]: the dashboard doesn't change it."""
        return not self.source.startswith("catalog.d/")


@dataclass(frozen=True)
class CatalogGroup:
    """Several catalog repositories worked on together: where a person's group starts."""
    name: str
    label: str
    repos: tuple[str, ...]
    added_by: str = ""
    source: str = ""           # catalog-groups.d/<file>, or the config file ([[workspace]])


@dataclass(frozen=True)
class DnsConfig:
    """The [dns] table: who serves the domain's DNS (lib/tinyguy/dnsprovider.py).
    caddy_module and caddy_dns name any other Caddy DNS module; its records are
    then created by hand (provider "manual")."""
    provider: str = dnsprovider.DEFAULT_PROVIDER
    caddy_module: str = ""
    caddy_dns: str = ""


@dataclass(frozen=True)
class AgentsConfig:
    """The [agents] table: which coding agents are turned on (Claude Code by default, the
    others not; none is required), whether the daily check installs their newer releases
    (auto_update), and the version an admin chose for each (<agent>_version, "" = none
    chosen: the version pinned in lib/tinyguy/agents.py; Claude Code updates itself)."""
    claude: bool = True
    codex: bool = False
    grok: bool = False
    agy: bool = False
    auto_update: bool = False
    codex_version: str = ""
    grok_version: str = ""
    agy_version: str = ""
    # The old keys the table still has (LEGACY_AGENT_KEYS, `gemini` read as agy): install.sh
    # renames them at the end of an upgrade (migrate_agents). Not part of the settings.
    legacy: tuple = field(default=(), compare=False)

    def on(self, agent_id: str) -> bool:
        """Is this agent turned on?"""
        return agent_id in AGENT_SWITCHES and bool(getattr(self, agent_id))

    def version(self, agent_id: str) -> str:
        """The version an admin chose for this agent on this machine ("" when none)."""
        return getattr(self, f"{agent_id}_version", "") if agent_id in AGENT_IDS else ""

    def as_dict(self) -> dict:
        """The switches (what the Agents tab's Save sends)."""
        return {k: getattr(self, k) for k in AGENTS_ORDER}

    def versions(self) -> dict:
        """The chosen versions, by key (codex_version ...), "" where none is chosen."""
        return {k: getattr(self, k) for k in AGENTS_VERSION_KEYS}


# The plugin source everyone starts with: one plugin per directory (lib/tinyguy/plugins.py).
BUILTIN_PLUGIN_SOURCE = "https://github.com/treehousetim/tinyguy-plugins"
# A plugin's id: its directory in /opt/tinyguy/plugins, its marker, its commands' prefix.
PLUGIN_ID_RE = re.compile(r"[a-z][a-z0-9-]{1,40}")
# A plugin source: a git repository over https, or a local one (file://, for testing and
# for machines that keep their own copy). Nothing that git or a shell would read as an
# option, another transport (ext::, ssh) or a path outside the folder named.
PLUGIN_SOURCE_RE = re.compile(
    r"(?=.{1,300}$)(?!.*/\.\.?(?:/|$))"
    r"(?:https://[A-Za-z0-9](?:[A-Za-z0-9.-]{0,252})(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~+-]+)+/?"
    r"|file:///[A-Za-z0-9._+-]+(?:/[A-Za-z0-9._+-]+)*/?)")


def normalize_source(url: str) -> str:
    """A plugin source's one spelling (PLUGIN_SOURCE_RE first): the scheme and host in
    lower case; for https, no trailing ".git" or "/"; for file://, no trailing "/". So
    one repository can't be listed (or pinned) twice under two spellings."""
    if not isinstance(url, str) or not PLUGIN_SOURCE_RE.fullmatch(url):
        raise ConfigError(f"{url!r} isn't a plugin source (https://... or file:///...)")
    if url.startswith("file://"):
        return url.rstrip("/") or "file:///"
    head, _, path = url[len("https://"):].partition("/")
    path = path.rstrip("/")
    if path.endswith(".git"):
        path = path[:-4]
    path = path.rstrip("/")
    if not path:
        raise ConfigError(f"{url!r} names no repository")
    return f"https://{head.lower()}/{path}"


@dataclass(frozen=True)
class PluginsConfig:
    """The [plugins] table: the git repositories plugins are installed from (sources, in
    order; default: the built-in one) and the plugins turned on for the whole machine (on).
    An id in `on` takes effect only for an installed plugin; the root helper writes it
    once the plugin's extension points are applied (lib/tinyguy/pluginjob.py)."""
    sources: tuple[str, ...] = (BUILTIN_PLUGIN_SOURCE,)
    on: tuple[str, ...] = ()


@dataclass(frozen=True)
class Config:
    domain: str
    # The catalog (catalog.d, then config.toml's [[project]] not already there) and its groups
    # (catalog-groups.d, [[workspace]]). Removed entries are in it too (tombstones).
    catalog: tuple[CatalogEntry, ...] = ()
    catalog_groups: tuple[CatalogGroup, ...] = ()
    # The dashboard's HTTPS name. Default tinyguy.<domain>, inside the dev sites'
    # wildcard; a machine whose sites live one level down (domain =
    # "tinyguy.example.com") sets it to that name itself, which then gets its own
    # site block (render.dashboard_caddy).
    dashboard_host: str = ""
    # The machine account (lib/tinyguy/users.py): it runs the dashboard and the edge
    # web server's routes, and admins get a shell as it ("Admin terminal"). Who gets
    # in is the user list; each person works in their own account.
    admin_account: str = "tinyguy"
    # Email (lib/tinyguy/mail.py): the domain alerts and invitations are sent from,
    # through Resend. Empty: this machine sends no mail.
    mail_domain: str = ""
    # Certificates' DNS challenge and `dev dns` / `dev mail setup` records.
    dns: DnsConfig = field(default_factory=DnsConfig)
    # [agents]: the coding agents besides Claude Code (lib/tinyguy/agents.py).
    agents: AgentsConfig = field(default_factory=lambda: AgentsConfig())
    # [plugins]: where plugins come from, and which are turned on (lib/tinyguy/plugins.py).
    plugins: PluginsConfig = field(default_factory=lambda: PluginsConfig())
    # [reboot]: when the machine restarts by itself into a newer kernel (lib/tinyguy/reboot.py).
    reboot: "RebootConfig" = field(default_factory=lambda: RebootConfig())
    # [remote_control]: how Remote Control sessions are named (lib/tinyguy/remotecontrol.py).
    remote_control: "RemoteControlConfig" = field(default_factory=lambda: RemoteControlConfig())

    @property
    def dashboard_fqdn(self) -> str:
        return self.dashboard_host or f"tinyguy.{self.domain}"

    @property
    def dashboard_in_wildcard(self) -> bool:
        """True when *.<domain> already covers the dashboard's name."""
        head, _, rest = self.dashboard_fqdn.partition(".")
        return rest == self.domain and bool(HOST_RE.fullmatch(head))

    def catalog_entry(self, repo: str, include_removed: bool = False) -> CatalogEntry | None:
        """The catalog's entry for <repo> (compared without regard to case), or None. A
        removed one only with include_removed (admin views)."""
        for e in self.catalog:
            if e.repo.lower() == repo.lower() and (include_removed or not e.removed):
                return e
        return None

    @property
    def catalog_repos(self) -> list[str]:
        """The catalog's repositories that aren't removed, in catalog order."""
        return [e.repo for e in self.catalog if not e.removed]

    def catalog_group(self, name: str) -> CatalogGroup | None:
        return next((g for g in self.catalog_groups if g.name == name), None)


def config_path(machine_file: Path | None = None, machine_config: Path | None = None) -> Path:
    """This machine's config file (see the module docstring)."""
    if os.environ.get("TINYGUY_CONFIG"):
        return Path(os.environ["TINYGUY_CONFIG"])
    mc = MACHINE_CONFIG if machine_config is None else machine_config
    if mc.is_file():
        return mc
    mf = MACHINE_FILE if machine_file is None else machine_file
    try:
        machine = mf.read_text().strip()
    except OSError:
        machine = ""
    if not machine:
        if DEFAULT_CONFIG.is_file():
            return DEFAULT_CONFIG
        raise ConfigError(f"no config file: copy {TEMPLATE_CONFIG} to {mc} and edit it")
    if not NAME_RE.fullmatch(machine):
        raise ConfigError(f"{mf}: {machine!r} isn't a machine name")
    path = CONFIG_DIR / f"{machine}.toml"
    if not path.is_file():
        raise ConfigError(f"{mf} says {machine!r}, but {path} doesn't exist")
    return path


def _read_toml(path: Path) -> dict:
    try:
        with open(path, "rb") as fh:
            return tomllib.load(fh)
    except (OSError, tomllib.TOMLDecodeError) as e:
        raise ConfigError(f"{path}: {e}") from None


def _read_dir(folder: Path | None, label: str) -> list[dict]:
    """Every *.toml in <folder> (sorted by name), each with _source = <label>/<file>."""
    out = []
    if folder is not None and folder.is_dir():
        for f in sorted(folder.glob("*.toml")):
            d = _read_toml(f)
            d["_source"] = f"{label}/{f.name}"
            out.append(d)
    return out


def load(path: Path | str | None = None, catalog_d: Path | None = None,
         catalog_groups_d: Path | None = None) -> Config:
    """This machine's config and the catalog. With no path, the catalog is CATALOG_D and
    CATALOG_GROUPS_D; an explicit path (tests, `render check`) reads only that file, unless
    catalog_d is given (its groups: catalog_groups_d, else the catalog-groups.d beside it)."""
    dirs = path is None or catalog_d is not None
    path = Path(path) if path else config_path()
    raw = _read_toml(path)
    for key in ("project", "workspace"):
        for x in raw.get(key, []) if isinstance(raw.get(key), list) else []:
            if isinstance(x, dict):
                x.setdefault("_source", path.name)
    entries: list[dict] = []
    groups: list[dict] = []
    if dirs:
        cd = CATALOG_D if catalog_d is None else catalog_d
        cgd = catalog_groups_d or (CATALOG_GROUPS_D if catalog_d is None else cd.parent / "catalog-groups.d")
        entries, groups = _read_dir(cd, "catalog.d"), _read_dir(cgd, "catalog-groups.d")
    return parse(raw, entries, groups)


def load_legacy(path: Path | str | None = None, projects_d: Path | None = None,
                groups_d: Path | None = None, strict: bool = True) -> tuple[list[Project], list[Workspace]]:
    """Earlier releases' shared list, read the way they read it: config.toml's [[project]]
    and [[workspace]], then projects.d and groups.d (PROJECTS_D and GROUPS_D, or the ones
    given). Every name unique, every group of two or more of the list's projects; anything
    else is a ConfigError, as it was. Not strict (`lists import-legacy`): a group member that
    isn't on the list is left out (a groups.d group of [[project]] entries install.sh has since
    removed from config.toml), and a group left with none is too."""
    path = Path(path) if path else config_path()
    raw = _read_toml(path)
    parse(raw)                                     # the rest of the file is as valid as it was
    projects = [x for x in raw.get("project", []) if isinstance(x, dict)]
    for p in projects:
        p.setdefault("_source", path.name)
    workspaces = [x for x in raw.get("workspace", []) if isinstance(x, dict)]
    for w in workspaces:
        w.setdefault("_source", path.name)
    projects += _read_dir(PROJECTS_D if projects_d is None else projects_d, "projects.d")
    gd = groups_d if groups_d is not None else (projects_d.parent / "groups.d" if projects_d is not None else GROUPS_D)
    workspaces += _read_dir(gd, "groups.d")
    ps = _parse_projects(projects)
    return ps, _parse_workspaces(workspaces, ps, strict=strict)


@contextlib.contextmanager
def config_lock(config: Path | None = None):
    """Hold the lock beside the machine's config (.config.lock): every read-modify-write of
    config.toml (the root helper's DNS, Upgrades, Agents and Plugins changes, the plugins
    job, migrations) holds it, so two writers never lose each other's change."""
    lock = (config or MACHINE_CONFIG).with_name(".config.lock")
    lock.parent.mkdir(parents=True, exist_ok=True)
    fd = os.open(lock, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        yield
    finally:
        os.close(fd)


# ------------------------------------------------------------------ the catalog's files
def catalog_file(repo: str, catalog_d: Path | None = None) -> Path:
    """catalog.d/<owner>__<name>.toml, in lower case (one file per repository, however its
    name is spelled)."""
    return (CATALOG_D if catalog_d is None else catalog_d) / f"{repo.replace('/', '__').lower()}.toml"


def catalog_group_file(name: str, catalog_groups_d: Path | None = None) -> Path:
    return (CATALOG_GROUPS_D if catalog_groups_d is None else catalog_groups_d) / f"{name}.toml"


def toml_string(value: str) -> str:
    """A TOML basic string (json.dumps writes the escapes TOML reads; characters outside the
    BMP as themselves, since TOML refuses surrogate pairs)."""
    return json.dumps(str(value), ensure_ascii=False)


def catalog_toml(e: CatalogEntry) -> str:
    """A catalog.d file's text."""
    out = ("# Tiny Guy's catalog: one repository anyone here can add to their list (Settings → Catalog).\n"
           f"repo = {toml_string(e.repo)}\nlabel = {toml_string(e.label)}\n")
    if e.branch:
        out += f"branch = {toml_string(e.branch)}\n"
    out += f"added_by = {toml_string(e.added_by)}\nadded = {int(e.added)}\n"
    if e.removed_at:
        out += f"removed_at = {int(e.removed_at)}\nremoved_by = {toml_string(e.removed_by)}\n"
    return out


def catalog_group_toml(g: CatalogGroup) -> str:
    """A catalog-groups.d file's text."""
    return ("# Tiny Guy's catalog: a group of repositories worked on together.\n"
            f"name = {toml_string(g.name)}\nlabel = {toml_string(g.label)}\n"
            f"repos = [{', '.join(toml_string(r) for r in g.repos)}]\nadded_by = {toml_string(g.added_by)}\n")


def write_file(path: Path, text: str, mode: int = 0o644) -> None:
    """Write a file in place at once (a file beside it, renamed), making its folder (755)."""
    path.parent.mkdir(mode=0o755, parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=path.parent, prefix=f".{path.name}.")
    try:
        with os.fdopen(fd, "w") as fh:
            fh.write(text)
        os.chmod(tmp, mode)
        os.replace(tmp, path)
    except BaseException:
        os.unlink(tmp)
        raise


def catalog_from_projects(projects: list[Project], source: str = "") -> list[CatalogEntry]:
    """One catalog entry per repository among <projects> (compared without regard to case;
    the first spelling is kept). Its label: the first project on the default branch (one
    named after the repository first), else the repository's own name. Its branch: "" when
    any project is on the default branch, the branch they all name when they name the same
    one, else ""."""
    by_repo: dict[str, list[Project]] = {}
    for p in projects:
        by_repo.setdefault(p.repo.lower(), []).append(p)
    out = []
    for ps in by_repo.values():
        repo, short = ps[0].repo, ps[0].repo.split("/")[1]
        plain = [p for p in ps if not p.branch]
        named = next((p for p in plain if p.name.lower() == short.lower()), None)
        label = (named or plain[0]).label if plain else short
        branches = {p.branch for p in ps}
        branch = "" if plain or len(branches) != 1 else branches.pop()
        out.append(CatalogEntry(repo, label, branch, ps[0].added_by, source or ps[0].source))
    return out


DNS_KEYS = {"provider", "caddy_module", "caddy_dns"}


def parse_dns(raw) -> DnsConfig:
    if raw is None:
        return DnsConfig()
    if not isinstance(raw, dict):
        raise ConfigError("dns must be a table: [dns]")
    unknown = sorted(set(raw) - DNS_KEYS)
    if unknown:
        raise ConfigError(f"[dns]: unknown key(s) {', '.join(unknown)} (known: {', '.join(sorted(DNS_KEYS))})")
    module, line = raw.get("caddy_module", ""), raw.get("caddy_dns", "")
    if not isinstance(module, str) or not isinstance(line, str):
        raise ConfigError("[dns]: caddy_module and caddy_dns must be strings")
    line = line.strip()
    custom = bool(module or line)
    provider = raw.get("provider", dnsprovider.MANUAL if custom else dnsprovider.DEFAULT_PROVIDER)
    if provider not in dnsprovider.NAMES:
        raise ConfigError(f"[dns]: provider must be one of {', '.join(dnsprovider.NAMES)}")
    if custom:
        if provider != dnsprovider.MANUAL:
            raise ConfigError(f"[dns]: caddy_module and caddy_dns go with provider = \"manual\" "
                              f"(or no provider), not {provider!r}")
        if not module or not line:
            raise ConfigError("[dns]: caddy_module and caddy_dns go together")
        if not dnsprovider.MODULE_RE.fullmatch(module):
            raise ConfigError(f"[dns]: caddy_module {module!r} isn't a Go module path "
                              "such as github.com/caddy-dns/porkbun")
        why = dnsprovider.check_caddy_dns(line)
        if why:
            raise ConfigError(f"[dns]: {why}")
    elif provider == dnsprovider.MANUAL:
        raise ConfigError("[dns]: provider = \"manual\" needs caddy_module and caddy_dns "
                          "(the certificate still comes through a Caddy DNS module)")
    return DnsConfig(provider, module, line)


AGENT_IDS = ("codex", "grok", "agy")          # the agents with a chosen version (<id>_version)
AGENT_SWITCHES = ("claude", *AGENT_IDS)       # every agent's on/off key
AGENTS_ORDER = (*AGENT_SWITCHES, "auto_update")
AGENTS_VERSION_KEYS = tuple(f"{i}_version" for i in AGENT_IDS)
# Read only by migrations/0001-messaging-plugin.py (agent messaging is a plugin): accepted
# here and ignored, so the release that moves it loads a config the migration hasn't
# rewritten yet.
AGENTS_RETIRED = ("messaging",)
# Earlier releases' names, read until install.sh renames them (migrate_agents), the last step
# of an upgrade: `gemini = true` is agy turned on; `gemini_version` (a Gemini CLI version) is
# ignored. The config keeps them through the upgrade so that a release it rolls back to,
# which knows only these names, still loads it.
LEGACY_AGENT_KEYS = ("gemini", "gemini_version")
AGENTS_KEYS = set(AGENTS_ORDER) | set(AGENTS_VERSION_KEYS) | set(AGENTS_RETIRED) | set(LEGACY_AGENT_KEYS)
# An agent's version: three numbers, and an optional pre-release part (1.2.3-beta.1). The
# same shape Grok Build's installer accepts; nothing a shell or npm would read as more.
AGENT_VERSION_RE = re.compile(r"[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(?:-[0-9A-Za-z][0-9A-Za-z._]{0,39})?")


def parse_agents(raw) -> AgentsConfig:
    """[agents]: claude (default true), codex, grok, agy and auto_update (default false),
    each true or false; codex_version, grok_version and agy_version, each a version such as
    "1.5.25" (the Agents tab's Update writes them). `messaging` (AGENTS_RETIRED) is accepted and ignored. `gemini` (LEGACY_AGENT_KEYS)
    is read as agy, and `gemini_version` is ignored, until install.sh renames them; `gemini`
    together with `agy` is refused."""
    if raw is None:
        return AgentsConfig()
    if not isinstance(raw, dict):
        raise ConfigError("agents must be a table: [agents]")
    unknown = sorted(set(raw) - AGENTS_KEYS)
    if "gemini" in raw and "agy" in raw:
        raise ConfigError("[agents]: gemini and agy are both set; gemini is agy's earlier name: keep agy = ... "
                          "and remove gemini and gemini_version")
    if unknown:
        raise ConfigError(f"[agents]: unknown key(s) {', '.join(unknown)} "
                          f"(known: {', '.join(AGENTS_ORDER + AGENTS_VERSION_KEYS)})")
    for k, v in raw.items():
        if k == "gemini_version":
            if not isinstance(v, str):
                raise ConfigError("[agents] gemini_version must be a version such as \"1.2.3\"")
        elif k in AGENTS_VERSION_KEYS:
            if not isinstance(v, str) or not AGENT_VERSION_RE.fullmatch(v):
                raise ConfigError(f"[agents] {k} must be a version such as \"1.2.3\"")
        elif not isinstance(v, bool):
            raise ConfigError(f"[agents] {k} must be true or false")
    vals = {k: v for k, v in raw.items() if k not in AGENTS_RETIRED and k not in LEGACY_AGENT_KEYS}
    if "gemini" in raw:
        vals["agy"] = raw["gemini"]
    return AgentsConfig(**vals, legacy=tuple(k for k in LEGACY_AGENT_KEYS if k in raw))


def agents_toml(a: AgentsConfig) -> str:
    """The [agents] table's lines for <a>: every switch, and the chosen versions. `claude`
    only when it is off (true is its default), so a release from before the key, which
    refuses keys it doesn't know, still reads the file after a rollback."""
    return ("".join(f"{k} = {'true' if getattr(a, k) else 'false'}\n" for k in AGENTS_ORDER
                    if k != "claude" or not a.claude)
            + "".join(f'{k} = "{getattr(a, k)}"\n' for k in AGENTS_VERSION_KEYS if getattr(a, k)))


PLUGINS_KEYS = ("sources", "on")


def parse_plugins(raw) -> PluginsConfig:
    """[plugins]: sources (a list of git repository addresses, PLUGIN_SOURCE_RE; default:
    the built-in source) and on (a list of plugin ids, PLUGIN_ID_RE). Nothing else."""
    if raw is None:
        return PluginsConfig()
    if not isinstance(raw, dict):
        raise ConfigError("plugins must be a table: [plugins]")
    unknown = sorted(set(raw) - set(PLUGINS_KEYS))
    if unknown:
        raise ConfigError(f"[plugins]: unknown key(s) {', '.join(unknown)} (known: sources, on)")
    sources = raw.get("sources", [BUILTIN_PLUGIN_SOURCE])
    on = raw.get("on", [])
    if not isinstance(sources, list) or not all(isinstance(x, str) and PLUGIN_SOURCE_RE.fullmatch(x) for x in sources):
        raise ConfigError("[plugins] sources must be a list of git addresses (https://... or file:///...)")
    sources = [normalize_source(x) for x in sources]
    if len(set(sources)) != len(sources) or len(sources) > 20:
        raise ConfigError("[plugins] sources: each repository once (however it is spelled), at most 20")
    if not isinstance(on, list) or not all(isinstance(x, str) and PLUGIN_ID_RE.fullmatch(x) for x in on):
        raise ConfigError("[plugins] on must be a list of plugin ids (lower-case letters, digits and -)")
    return PluginsConfig(tuple(sources), tuple(dict.fromkeys(on)))


def plugins_toml(p: PluginsConfig) -> str:
    """The [plugins] table's lines for <p>."""
    def arr(xs) -> str:
        return "[" + ", ".join(f'"{x}"' for x in xs) + "]"   # every value matched a strict pattern
    return f"sources = {arr(p.sources)}\non = {arr(p.on)}\n"


@dataclass(frozen=True)
class RebootConfig:
    """The [reboot] table: whether the machine restarts by itself when a newer kernel is
    installed (auto, default true), on which day (day: "any", or "mon" ... "sun"; default
    "any") and at what time (time: "HH:MM", 24-hour, the machine's own time zone; default
    "04:00"). A machine without the table uses these defaults; only the Settings page's
    Machine tab writes it (the root helper's reboot_settings), never an upgrade, so a
    release that doesn't know the table never meets it during an upgrade."""
    auto: bool = True
    day: str = "any"
    time: str = "04:00"


REBOOT_DAYS = ("any", "mon", "tue", "wed", "thu", "fri", "sat", "sun")
REBOOT_TIME_RE = re.compile(r"([01][0-9]|2[0-3]):[0-5][0-9]")
REBOOT_KEYS = ("auto", "day", "time")


def parse_reboot(raw) -> RebootConfig:
    """[reboot]: auto (true or false), day ("any", "mon" ... "sun") and time ("HH:MM")."""
    if raw is None:
        return RebootConfig()
    if not isinstance(raw, dict):
        raise ConfigError("reboot must be a table: [reboot]")
    unknown = sorted(set(raw) - set(REBOOT_KEYS))
    if unknown:
        raise ConfigError(f"[reboot]: unknown key(s) {', '.join(unknown)} (known: {', '.join(REBOOT_KEYS)})")
    auto, day, time_ = raw.get("auto", True), raw.get("day", "any"), raw.get("time", "04:00")
    if not isinstance(auto, bool):
        raise ConfigError("[reboot] auto must be true or false")
    if day not in REBOOT_DAYS:
        raise ConfigError(f"[reboot] day must be one of {', '.join(REBOOT_DAYS)}")
    if not isinstance(time_, str) or not REBOOT_TIME_RE.fullmatch(time_):
        raise ConfigError("[reboot] time must be a 24-hour time such as \"04:00\"")
    return RebootConfig(auto, day, time_)


def reboot_toml(r: RebootConfig) -> str:
    """The [reboot] table's lines for <r>."""
    return f'auto = {"true" if r.auto else "false"}\nday = "{r.day}"\ntime = "{r.time}"\n'


@dataclass(frozen=True)
class RemoteControlConfig:
    """The [remote_control] table: prefix, the first part of every Remote Control session's
    name on this machine ("" = the default, remotecontrol.default_prefix: the part of the
    dashboard's address that tells this machine apart, such as "example" for
    tinyguy.example.com). Only the Settings page's Machine tab writes it (the root helper's
    rc_prefix)."""
    prefix: str = ""


RC_PART_MAX = 40        # the longest part of a Remote Control session's name that may be set


def rc_part_ok(value) -> bool:
    """A part of a Remote Control session's name: one line of up to RC_PART_MAX characters,
    no control characters ("" = the default)."""
    return (isinstance(value, str) and len(value) <= RC_PART_MAX
            and not any(ord(ch) < 32 or 127 <= ord(ch) < 160 for ch in value))


def parse_remote_control(raw) -> RemoteControlConfig:
    """[remote_control]: prefix (a string of up to RC_PART_MAX characters)."""
    if raw is None:
        return RemoteControlConfig()
    if not isinstance(raw, dict):
        raise ConfigError("remote_control must be a table: [remote_control]")
    unknown = sorted(set(raw) - {"prefix"})
    if unknown:
        raise ConfigError(f"[remote_control]: unknown key(s) {', '.join(unknown)} (known: prefix)")
    prefix = raw.get("prefix", "")
    if not rc_part_ok(prefix):
        raise ConfigError(f"[remote_control] prefix must be one line of up to {RC_PART_MAX} characters")
    return RemoteControlConfig(" ".join(prefix.split()))


def remote_control_toml(r: RemoteControlConfig) -> str:
    """The [remote_control] table's lines for <r>."""
    return f"prefix = {toml_string(r.prefix)}\n"


def parse_upgrade(up) -> dict:
    """[upgrade]: channel ("release" or "main") and auto (true or false)."""
    if not isinstance(up, dict) or set(up) - {"channel", "auto"}:
        raise ConfigError("[upgrade] takes channel (\"release\" or \"main\") and auto (true or false)")
    if up.get("channel", "release") not in ("release", "main"):
        raise ConfigError("[upgrade] channel must be \"release\" or \"main\"")
    if not isinstance(up.get("auto", False), bool):
        raise ConfigError("[upgrade] auto must be true or false")
    return {"channel": up.get("channel", "release"), "auto": up.get("auto", False)}


def _parse_projects(items) -> list[Project]:
    """[[project]] entries (and earlier releases' projects.d files): each name unique, repo
    owner/name, branch a git branch name. Machine-site keys from before (host, upstream,
    static, env, build, built, run, proxy_host) are ignored: older files still have them."""
    if not isinstance(items, list):
        raise ConfigError("project must be a list of tables: [[project]]")
    projects: list[Project] = []
    seen_names: set[str] = set()
    for i, p in enumerate(items):
        if not isinstance(p, dict):
            raise ConfigError(f"project #{i + 1} must be a table: [[project]]")
        name = p.get("name", "")
        where = f"project #{i + 1} ({name or '?'})"
        if not isinstance(name, str) or not NAME_RE.fullmatch(name):
            raise ConfigError(f"{where}: name may only use letters, digits, '.', '_' and '-'")
        if name in seen_names:
            raise ConfigError(f"{where}: duplicate name")
        seen_names.add(name)
        repo = p.get("repo", "")
        if not isinstance(repo, str) or not REPO_RE.fullmatch(repo):
            raise ConfigError(f"{where}: repo must be owner/name")
        branch = p.get("branch", "")
        if branch and (not isinstance(branch, str) or not BRANCH_RE.fullmatch(branch)):
            raise ConfigError(f"{where}: branch {branch!r} isn't a git branch name")
        projects.append(Project(name, repo, str(p.get("label") or name), str(p.get("added_by", "")), branch,
                                str(p.get("_source", ""))))
    return projects


def _parse_workspaces(items, projects: list[Project], strict: bool = True) -> list[Workspace]:
    """[[workspace]] entries (and earlier releases' groups.d files): each name unique and not
    a project's, two or more of <projects>, each in one group. Not strict (config.toml's own,
    read as catalog groups): a member that isn't one of <projects> (it was in projects.d) is
    left out, and a group left with none is too."""
    if not isinstance(items, list):
        raise ConfigError("workspace must be a list of tables: [[workspace]]")
    by_name = {p.name: p for p in projects}
    workspaces: list[Workspace] = []
    taken: dict[str, str] = {}
    for i, w in enumerate(items):
        if not isinstance(w, dict):
            raise ConfigError(f"workspace #{i + 1} must be a table: [[workspace]]")
        name = w.get("name", "")
        where = f"workspace #{i + 1} ({name or '?'})"
        if not isinstance(name, str) or not NAME_RE.fullmatch(name):
            raise ConfigError(f"{where}: name may only use letters, digits, '.', '_' and '-'")
        if name in by_name or any(x.name == name for x in workspaces):
            raise ConfigError(f"{where}: name is already used by a project or workspace")
        members = w.get("projects", [])
        if not isinstance(members, list) or len(members) < 2:
            raise ConfigError(f"{where}: projects must list at least two project names")
        found = []
        for m in members:
            if m not in by_name:
                if strict:
                    raise ConfigError(f"{where}: {m!r} is not a project")
                continue
            if m in taken:
                raise ConfigError(f"{where}: {m!r} is already in workspace {taken[m]}")
            taken[m] = name
            found.append(by_name[m])
        if not found:
            continue
        formerly = tuple(x for x in w.get("formerly", []) if isinstance(x, str) and NAME_RE.fullmatch(x))
        workspaces.append(Workspace(name, str(w.get("label") or name), found,
                                    str(w.get("_source", "")), str(w.get("added_by", "")), formerly))
    return workspaces


def _int(v, where: str, key: str) -> int:
    if isinstance(v, bool) or not isinstance(v, int) or v < 0:
        raise ConfigError(f"{where}: {key} must be a whole number of seconds")
    return v


def parse_catalog_entry(d: dict) -> CatalogEntry:
    """A catalog.d file's table. Keys it doesn't know are left alone (a later release's)."""
    where = d.get("_source") or "catalog entry"
    repo = d.get("repo", "")
    if not isinstance(repo, str) or not REPO_RE.fullmatch(repo):
        raise ConfigError(f"{where}: repo must be owner/name")
    branch = d.get("branch", "")
    if branch and (not isinstance(branch, str) or not BRANCH_RE.fullmatch(branch)):
        raise ConfigError(f"{where}: branch {branch!r} isn't a git branch name")
    for k in ("label", "added_by", "removed_by"):
        if not isinstance(d.get(k, ""), str):
            raise ConfigError(f"{where}: {k} must be a string")
    return CatalogEntry(repo, d.get("label") or repo.split("/")[1], branch, d.get("added_by", ""),
                        str(d.get("_source", "")), _int(d.get("removed_at", 0), where, "removed_at"),
                        d.get("removed_by", ""), _int(d.get("added", 0), where, "added"))


def parse_catalog_group(d: dict) -> CatalogGroup:
    """A catalog-groups.d file's table."""
    where = d.get("_source") or "catalog group"
    name = d.get("name", "")
    if not isinstance(name, str) or not NAME_RE.fullmatch(name):
        raise ConfigError(f"{where}: name may only use letters, digits, '.', '_' and '-'")
    repos = d.get("repos", [])
    if not isinstance(repos, list) or not repos or not all(isinstance(r, str) and REPO_RE.fullmatch(r) for r in repos):
        raise ConfigError(f"{where}: repos must list one or more repositories (owner/name)")
    for k in ("label", "added_by"):
        if not isinstance(d.get(k, ""), str):
            raise ConfigError(f"{where}: {k} must be a string")
    return CatalogGroup(name, d.get("label") or name, tuple(dict.fromkeys(repos)), d.get("added_by", ""),
                        str(d.get("_source", "")))


def parse(raw: dict, catalog: list[dict] | None = None, catalog_groups: list[dict] | None = None) -> Config:
    """The config file's tables (<raw>), and the catalog's files (catalog.d's and
    catalog-groups.d's tables, each with _source). [[project]] / [[workspace]] in <raw> are
    catalog entries and groups too, after the files' (a repository or group name that has a
    file is read from its file)."""
    domain = raw.get("domain")
    parse_upgrade(raw.get("upgrade", {}))
    if not isinstance(domain, str) or not re.fullmatch(r"[a-z0-9.-]+\.[a-z]{2,}", domain):
        raise ConfigError("domain must be a domain name such as example.com")
    dashboard_host = raw.get("dashboard_host", "")
    if dashboard_host and (not isinstance(dashboard_host, str)
                           or not re.fullmatch(r"[a-z0-9.-]+\.[a-z]{2,}", dashboard_host)):
        raise ConfigError("dashboard_host must be a domain name such as tinyguy.example.com")
    # `users = true` is what older files say; every box is multi-user now, so it's ignored.
    # The machine account (dashboard, sudo, Admin terminal): "tinyguy" on every box unless set.
    admin_account = raw.get("admin_account", "tinyguy")
    if not isinstance(admin_account, str) or not re.fullmatch(r"[a-z_][a-z0-9_-]{0,31}", admin_account):
        raise ConfigError("admin_account must be a Linux account name")
    mail_domain = raw.get("mail_domain", "")
    if mail_domain and (not isinstance(mail_domain, str)
                        or not re.fullmatch(r"[a-z0-9.-]+\.[a-z]{2,}", mail_domain)):
        raise ConfigError("mail_domain must be a domain name such as example.com")

    # The catalog: its files first, then config.toml's [[project]] / [[workspace]] (accepted
    # until install.sh removes them; migration 0003 copied them into files).
    projects = _parse_projects(raw.get("project", []))
    workspaces = _parse_workspaces(raw.get("workspace", []), projects, strict=False)
    entries: dict[str, CatalogEntry] = {}
    for d in catalog or []:
        e = parse_catalog_entry(d)
        entries.setdefault(e.repo.lower(), e)
    for e in catalog_from_projects(projects):
        entries.setdefault(e.repo.lower(), e)
    groups: dict[str, CatalogGroup] = {}
    for d in catalog_groups or []:
        g = parse_catalog_group(d)
        groups.setdefault(g.name, g)
    for w in workspaces:
        groups.setdefault(w.name, CatalogGroup(w.name, w.label, tuple({m.repo.lower(): m.repo for m in reversed(w.members)}.values())[::-1],
                                               w.added_by, w.source))
    return Config(domain, tuple(entries.values()), tuple(groups.values()), dashboard_host, admin_account,
                  mail_domain, parse_dns(raw.get("dns")), parse_agents(raw.get("agents")),
                  parse_plugins(raw.get("plugins")), parse_reboot(raw.get("reboot")),
                  parse_remote_control(raw.get("remote_control")))


# ------------------------------------------------------------------ rewriting one table
# The root helper changes [dns], [upgrade], [agents], [plugins], [reboot] and [remote_control] in
# /etc/tinyguy/config.toml (the Settings page's DNS, Upgrades, Agents, Plugins and Machine tabs). Everything else in the file stays as it was written, comments included.

_HEADER_RE = re.compile(r"^\s*\[\s*([A-Za-z0-9_.\"' -]+?)\s*\]\s*(#.*)?$")
_ARRAY_HEADER_RE = re.compile(r"^\s*\[\[")


def _toml_lines(text: str) -> list[tuple[str, str]]:
    """Each line with its kind: "header:<name>", "array", "blank", "comment", "key", or
    "more" (a line inside a multi-line string or array that started on an earlier line)."""
    out: list[tuple[str, str]] = []
    in_ml = ""          # the open multi-line string's quotes, if any
    depth = 0           # open [ ] / { } of a value continuing across lines
    for line in text.splitlines(keepends=True):
        if in_ml or depth:
            kind = "more"
        else:
            bare = line.strip()
            m = _HEADER_RE.match(line)
            if not bare:
                kind = "blank"
            elif bare.startswith("#"):
                kind = "comment"
            elif _ARRAY_HEADER_RE.match(line):
                kind = "array"
            elif m:
                kind = "header:" + m.group(1).replace('"', "").replace("'", "").replace(" ", "")
            else:
                kind = "key"
        # Follow strings, comments and brackets to the end of the line.
        i, n = 0, len(line)
        if kind == "array" or kind.startswith("header:"):
            i = n
        while i < n:
            if in_ml:
                j = line.find(in_ml, i)
                if j < 0:
                    break
                i, in_ml = j + 3, ""
                continue
            ch = line[i]
            if ch == "#":
                break
            if line.startswith('"""', i) or line.startswith("'''", i):
                in_ml, i = line[i:i + 3], i + 3
                continue
            if ch in "\"'":
                j = i + 1
                while j < n and line[j] != ch:
                    j += 2 if ch == '"' and line[j] == "\\" else 1
                i = j + 1
                continue
            if ch in "[{":
                depth += 1
            elif ch in "]}":
                depth = max(0, depth - 1)
            i += 1
        out.append((line, kind))
    return out


def replace_table(text: str, name: str, body: str) -> str:
    """<text> (a TOML file) with table [<name>]'s keys replaced by <body> (lines of
    `key = value`). Every other line stays: other tables, root keys, and the comments and
    blank lines inside [<name>] too. Without the table, it is added at the end. A file
    that sets <name> some other way (a dotted key, an inline table) is refused, as is a
    result that isn't valid TOML."""
    body = body if body.endswith("\n") else body + "\n"
    lines = _toml_lines(text)
    current = ""                 # the table the line is in ("" = root)
    start = None
    for i, (line, kind) in enumerate(lines):
        if kind.startswith("header:"):
            current = kind[7:]
            if current == name:
                if start is not None:
                    raise ConfigError(f"[{name}] appears twice")
                start = i
        elif kind == "array":
            current = "[[]]"
        elif kind == "key" and current == "" and re.match(rf"^\s*{re.escape(name)}\s*[.=]", line):
            raise ConfigError(f"{name} is set outside a [{name}] table; change it by hand")
    if start is None:
        out = text
        if out and not out.endswith("\n"):
            out += "\n"
        if out and not out.endswith("\n\n"):
            out += "\n"
        out += f"[{name}]\n" + body
    else:
        end = len(lines)
        for j in range(start + 1, len(lines)):
            if lines[j][1].startswith("header:") or lines[j][1] == "array":
                end = j
                break
        kept = [lines[start][0]]
        placed = False
        for line, kind in lines[start + 1:end]:
            if kind in ("key", "more"):
                if not placed:
                    kept.append(body)
                    placed = True
                continue
            kept.append(line)
        if not placed:
            # No keys yet: right after the header (before trailing comments, which
            # usually belong to the next table).
            kept.insert(1, body)
        if not kept[0].endswith("\n"):
            kept[0] += "\n"
        out = "".join(line for line, _ in lines[:start]) + "".join(kept) + "".join(line for line, _ in lines[end:])
    try:
        tomllib.loads(out)
    except tomllib.TOMLDecodeError as e:
        raise ConfigError(f"the changed file wouldn't load ({e}); change [{name}] by hand") from None
    return out


# ------------------------------------------------------------------ [agents]: earlier names
def migrate_agents_text(text: str) -> str | None:
    """<text> (the machine's config) with [agents] written in this release's names (gemini ->
    agy, gemini_version dropped; comments and other tables stay). None when there is nothing
    to rename. ConfigError when the table doesn't load."""
    agents = tomllib.loads(text).get("agents")
    if not isinstance(agents, dict) or not any(k in agents for k in LEGACY_AGENT_KEYS):
        return None
    return replace_table(text, "agents", agents_toml(parse_agents(agents)))


def migrate_agents(path: Path | None = None, check: bool = False) -> str:
    """install.sh's last step, once every other step has worked: the machine's config's
    [agents] in this release's names, under the config lock, the previous file kept as
    config.toml.bak (mode 600). Safe to run again: the second time it changes nothing."""
    path = path or MACHINE_CONFIG
    if not path.is_file():
        return ""
    if check:                      # read only: no lock (it is root's)
        return f"would rename [agents] gemini to agy in {path}" if migrate_agents_text(path.read_text()) else ""
    with config_lock(path):
        text = path.read_text()
        new = migrate_agents_text(text)
        if new is None:
            return ""
        for target, body, mode in ((path.with_name(path.name + ".bak"), text, 0o600), (path, new, 0o644)):
            tmp = target.with_name(f".{target.name}.tinyguy-new")
            tmp.write_text(body)
            os.chmod(tmp, mode)
            os.replace(tmp, target)
    return f"renamed [agents] gemini to agy in {path} (the previous file is {path.name}.bak)"


# ------------------------------------------------------------------ [[project]] / [[workspace]]: the catalog
LEGACY_LIST_KEYS = ("project", "workspace")
_ARRAY_NAME_RE = re.compile(r"^\s*\[\[\s*([A-Za-z0-9_.\"' -]+?)\s*\]\]")


def strip_legacy_list_text(text: str) -> str | None:
    """<text> (the machine's config) without its [[project]] and [[workspace]] tables (their
    header lines and their keys, sub-tables such as [project.env] included). Comments, blank
    lines and everything else stay as they are, byte for byte. None when it has none.
    ConfigError when the result wouldn't load as the same file without those two keys."""
    before = tomllib.loads(text)
    if not any(k in before for k in LEGACY_LIST_KEYS):
        return None
    out = []
    inside = False
    for line, kind in _toml_lines(text):
        if kind == "array" or kind.startswith("header:"):
            m = _ARRAY_NAME_RE.match(line)
            name = (m.group(1).replace('"', "").replace("'", "").replace(" ", "") if m else kind[7:]) if kind == "array" \
                else kind[7:]
            inside = name.split(".")[0] in LEGACY_LIST_KEYS
            if inside:
                continue
        elif inside and kind in ("key", "more"):
            continue
        out.append(line)
    new = "".join(out)
    try:
        after = tomllib.loads(new)
    except tomllib.TOMLDecodeError as e:
        raise ConfigError(f"without [[project]] and [[workspace]] the file wouldn't load ({e}); remove them by hand") from None
    if after != {k: v for k, v in before.items() if k not in LEGACY_LIST_KEYS}:
        raise ConfigError("without [[project]] and [[workspace]] the file would read differently; remove them by hand")
    return new


def legacy_list_missing(text: str, catalog_d: Path | None = None, catalog_groups_d: Path | None = None) -> list[str]:
    """config.toml's [[project]] repositories without a catalog.d file, and its [[workspace]]
    names without a catalog-groups.d file (what removing them would lose)."""
    raw = tomllib.loads(text)
    missing = []
    for p in raw.get("project", []) if isinstance(raw.get("project"), list) else []:
        repo = p.get("repo", "") if isinstance(p, dict) else ""
        if isinstance(repo, str) and REPO_RE.fullmatch(repo) and not catalog_file(repo, catalog_d).is_file():
            missing.append(repo)
        elif not (isinstance(repo, str) and REPO_RE.fullmatch(repo)):
            missing.append(f"project {p.get('name', '?') if isinstance(p, dict) else '?'}")
    for w in raw.get("workspace", []) if isinstance(raw.get("workspace"), list) else []:
        name = w.get("name", "") if isinstance(w, dict) else ""
        if not (isinstance(name, str) and NAME_RE.fullmatch(name) and catalog_group_file(name, catalog_groups_d).is_file()):
            missing.append(f"group {name or '?'}")
    return list(dict.fromkeys(missing))


def migrate_catalog(path: Path | None = None, check: bool = False, catalog_d: Path | None = None,
                    catalog_groups_d: Path | None = None) -> str:
    """install.sh's last step, once every other step has worked: config.toml's [[project]]
    and [[workspace]] tables removed (the catalog has them: catalog.d, catalog-groups.d),
    under the config lock, the previous file kept as config.toml.lists.bak (mode 600).
    Refused while one of them isn't in the catalog yet. Safe to run again."""
    path = path or MACHINE_CONFIG
    if not path.is_file():
        return ""
    if check:                      # read only: no lock (it is root's)
        text = path.read_text()
        if strip_legacy_list_text(text) is None:
            return ""
        missing = legacy_list_missing(text, catalog_d, catalog_groups_d)
        return (f"would remove [[project]] and [[workspace]] from {path} (the catalog has them)" if not missing
                else f"[[project]] / [[workspace]] in {path} stay: not in the catalog yet: {', '.join(missing)}")
    with config_lock(path):
        text = path.read_text()
        new = strip_legacy_list_text(text)
        if new is None:
            return ""
        missing = legacy_list_missing(text, catalog_d, catalog_groups_d)
        if missing:
            raise ConfigError(f"[[project]] / [[workspace]] stay in {path}: not in the catalog yet: {', '.join(missing)} "
                              "(python3 -m tinyguy.lists import-legacy copies them)")
        for target, body, mode in ((path.with_name(path.name + ".lists.bak"), text, 0o600), (path, new, 0o644)):
            tmp = target.with_name(f".{target.name}.tinyguy-new")
            tmp.write_text(body)
            os.chmod(tmp, mode)
            os.replace(tmp, target)
    return (f"removed [[project]] and [[workspace]] from {path}: they are in the catalog (Settings → Catalog); "
            f"the previous file is {path.name}.lists.bak")


def main(argv: list[str] | None = None) -> int:
    import argparse
    import sys
    ap = argparse.ArgumentParser(prog="tinyguy-config")
    ap.add_argument("what", choices=["migrate-agents", "migrate-catalog"])
    ap.add_argument("--check", action="store_true")
    a = ap.parse_args(argv)
    try:
        note = migrate_agents(check=a.check) if a.what == "migrate-agents" else migrate_catalog(check=a.check)
    except ConfigError as e:
        print(f"NOT OK: {e}", file=sys.stderr)
        return 1
    if note:
        print(note)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
