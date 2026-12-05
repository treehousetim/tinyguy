"""Load and validate this machine's config file.

Every Tiny Guy is multi-user: people sign in with their Tailscale login and work in
their own Linux account; the machine account (admin_account, "tinyguy") runs the
dashboard. A project is a repository on the machine's list: each person gets their
own copy of it (~/projects/<name> in their account), its own Claude and dev site.
Everything that names a path or a session goes through here, so the validation
rules live in one place.

Which file: /etc/tinyguy/config.toml, this machine's own config (outside the repository,
so every machine runs the same code); a new machine starts from
config/TEMPLATE.toml.example. $TINYGUY_CONFIG (a path) is used first, for tests and
checks. Machines set up before that file existed name a file in the repository's config/
folder in /etc/tinyguy/machine ("<name>" means config/<name>.toml), or use
config/projects.toml; install.sh copies that file to /etc/tinyguy/config.toml on the
next upgrade.
"""

from __future__ import annotations

import os
import re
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
# Projects added on the machine (the dashboard's "Add project", through the root
# helper): one TOML file each, same keys as a [[project]] in the config file.
# Not in git: the machine's deploy key is read-only. `dev projects export` prints them.
PROJECTS_D = Path(os.environ.get("TINYGUY_PROJECTS_D", "/etc/tinyguy/projects.d"))
# Groups made on the dashboard (meta-repositories), beside the config's [[workspace]] ones.
GROUPS_D = Path(os.environ.get("TINYGUY_GROUPS_D", "/etc/tinyguy/groups.d"))
PROJECTS_DIR = Path(os.environ.get("TINYGUY_PROJECTS", Path.home() / "projects"))

# Project names become directory names, systemd instance names and tmux session
# names, so they are held to a strict set of characters.
NAME_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$")
HOST_RE = re.compile(r"^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
# A git branch name, held to what git allows (git check-ref-format) and no more.
BRANCH_RE = re.compile(r"^(?!-)(?!.*\.\.)(?!.*//)(?!.*@\{)(?!.*\.lock$)(?!.*/$)(?!.*\.$)[A-Za-z0-9._/-]{1,200}$")


class ConfigError(ValueError):
    pass


@dataclass(frozen=True)
class Project:
    name: str
    repo: str
    label: str
    added_by: str = ""         # projects.d: the Tailscale login that added it
    branch: str = ""           # where a new copy starts ("" = default branch); switch freely after
    source: str = ""           # the file it came from (config file or projects.d/<name>.toml)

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
    source: str = ""                # the config file, or groups.d/<name>.toml (made on the dashboard)
    added_by: str = ""              # groups.d: the Tailscale login that made it
    formerly: tuple[str, ...] = ()  # earlier names (folders renamed on each person's next sync)

    @property
    def path(self) -> Path:
        return PROJECTS_DIR / self.name

    @property
    def tmux_session(self) -> str:
        return "claude-" + re.sub(r"[.:]", "_", self.name)


@dataclass(frozen=True)
class DnsConfig:
    """The [dns] table: who serves the domain's DNS (lib/tinyguy/dnsprovider.py).
    caddy_module and caddy_dns name any other Caddy DNS module; its records are
    then created by hand (provider "manual")."""
    provider: str = dnsprovider.DEFAULT_PROVIDER
    caddy_module: str = ""
    caddy_dns: str = ""


@dataclass(frozen=True)
class Config:
    domain: str
    projects: list[Project]
    workspaces: list[Workspace] = field(default_factory=list)
    # The dashboard's HTTPS name. Default tinyguy.<domain>, inside the dev sites'
    # wildcard; a machine whose sites live one level down (domain =
    # "tinyguy.example.com") sets it to that name itself, which then gets its own
    # site block (render.dashboard_caddy).
    dashboard_host: str = ""
    # The machine account (lib/tinyguy/users.py): it runs the dashboard and the edge
    # web server's routes, and admins get a shell as it ("Admin terminal"). Who gets
    # in is the user list; each person works in their own account.
    admin_account: str = "tinyguy"
    # E-mail (lib/tinyguy/mail.py): the domain alerts and invitations are sent from,
    # through Resend. Empty: this machine sends no mail.
    mail_domain: str = ""
    # Certificates' DNS challenge and `dev dns` / `dev mail setup` records.
    dns: DnsConfig = field(default_factory=DnsConfig)

    @property
    def dashboard_fqdn(self) -> str:
        return self.dashboard_host or f"tinyguy.{self.domain}"

    @property
    def dashboard_in_wildcard(self) -> bool:
        """True when *.<domain> already covers the dashboard's name."""
        head, _, rest = self.dashboard_fqdn.partition(".")
        return rest == self.domain and bool(HOST_RE.fullmatch(head))

    def project(self, name: str) -> Project:
        for p in self.projects:
            if p.name == name:
                return p
        raise KeyError(name)

    def workspace_of(self, project: str) -> Workspace | None:
        for w in self.workspaces:
            if any(m.name == project for m in w.members):
                return w
        return None

    @property
    def sessions(self) -> list[Project | Workspace]:
        """One entry per Claude session: each workspace (in place of its
        members, at the first member's position) and every project outside one."""
        out: list[Project | Workspace] = []
        for p in self.projects:
            w = self.workspace_of(p.name)
            if w is None:
                out.append(p)
            elif w not in out:
                out.append(w)
        return out

    def session(self, name: str) -> Project | Workspace:
        """The session called <name>; a workspace member's name gives its workspace."""
        for s in self.sessions:
            if s.name == name:
                return s
        w = self.workspace_of(name)
        if w is not None:
            return w
        raise KeyError(name)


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


def load(path: Path | str | None = None, projects_d: Path | None = None) -> Config:
    """This machine's config. With no path, also the projects in PROJECTS_D (an
    explicit path, as in tests and `render check`, reads only that file)."""
    extra_dir = projects_d if projects_d is not None else (None if path else PROJECTS_D)
    path = Path(path) if path else config_path()
    with open(path, "rb") as fh:
        raw = tomllib.load(fh)
    for p in raw.get("project", []):
        p.setdefault("_source", path.name)
    if extra_dir is not None and extra_dir.is_dir():
        extra = []
        for f in sorted(extra_dir.glob("*.toml")):
            try:
                with open(f, "rb") as fh:
                    p = tomllib.load(fh)
            except (OSError, tomllib.TOMLDecodeError) as e:
                raise ConfigError(f"{f}: {e}") from None
            p["_source"] = f"projects.d/{f.name}"
            extra.append(p)
        raw = {**raw, "project": list(raw.get("project", [])) + extra}
    for w in raw.get("workspace", []):
        w.setdefault("_source", path.name)
    groups_d = GROUPS_D if extra_dir is not None and projects_d is None else (
        projects_d.parent / "groups.d" if projects_d is not None else None)
    if groups_d is not None and groups_d.is_dir():
        extra = []
        for f in sorted(groups_d.glob("*.toml")):
            try:
                with open(f, "rb") as fh:
                    g = tomllib.load(fh)
            except (OSError, tomllib.TOMLDecodeError) as e:
                raise ConfigError(f"{f}: {e}") from None
            g["_source"] = f"groups.d/{f.name}"
            extra.append(g)
        raw = {**raw, "workspace": list(raw.get("workspace", [])) + extra}
    return parse(raw)


def group_file(name: str, groups_d: Path | None = None) -> Path:
    return (groups_d or GROUPS_D) / f"{name}.toml"


def project_file(name: str, projects_d: Path | None = None) -> Path:
    return (projects_d or PROJECTS_D) / f"{name}.toml"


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


def parse(raw: dict) -> Config:
    domain = raw.get("domain")
    up = raw.get("upgrade", {})
    if not isinstance(up, dict) or set(up) - {"channel", "auto"}:
        raise ConfigError("[upgrade] takes channel (\"release\" or \"main\") and auto (true or false)")
    if up.get("channel", "release") not in ("release", "main"):
        raise ConfigError("[upgrade] channel must be \"release\" or \"main\"")
    if not isinstance(up.get("auto", False), bool):
        raise ConfigError("[upgrade] auto must be true or false")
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

    # A project's machine-site keys from before (host, upstream, static, env, build, built,
    # run, proxy_host) are ignored: older files and projects.d entries still have them.
    projects: list[Project] = []
    seen_names: set[str] = set()
    for i, p in enumerate(raw.get("project", [])):
        name = p.get("name", "")
        where = f"project #{i + 1} ({name or '?'})"
        if not NAME_RE.fullmatch(name):
            raise ConfigError(f"{where}: name may only use letters, digits, '.', '_' and '-'")
        if name in seen_names:
            raise ConfigError(f"{where}: duplicate name")
        seen_names.add(name)
        repo = p.get("repo", "")
        if not re.fullmatch(r"[A-Za-z0-9-]+/[A-Za-z0-9._-]+", repo):
            raise ConfigError(f"{where}: repo must be owner/name")
        branch = p.get("branch", "")
        if branch and (not isinstance(branch, str) or not BRANCH_RE.fullmatch(branch)):
            raise ConfigError(f"{where}: branch {branch!r} isn't a git branch name")
        projects.append(Project(name, repo, p.get("label") or name, str(p.get("added_by", "")), branch,
                                str(p.get("_source", ""))))
    by_name = {p.name: p for p in projects}
    workspaces: list[Workspace] = []
    taken: dict[str, str] = {}
    for i, w in enumerate(raw.get("workspace", [])):
        name = w.get("name", "")
        where = f"workspace #{i + 1} ({name or '?'})"
        if not NAME_RE.fullmatch(name):
            raise ConfigError(f"{where}: name may only use letters, digits, '.', '_' and '-'")
        if name in by_name or any(x.name == name for x in workspaces):
            raise ConfigError(f"{where}: name is already used by a project or workspace")
        members = w.get("projects", [])
        if not isinstance(members, list) or len(members) < 2:
            raise ConfigError(f"{where}: projects must list at least two project names")
        for m in members:
            if m not in by_name:
                raise ConfigError(f"{where}: {m!r} is not a project")
            if m in taken:
                raise ConfigError(f"{where}: {m!r} is already in workspace {taken[m]}")
            taken[m] = name
        formerly = tuple(x for x in w.get("formerly", []) if isinstance(x, str) and NAME_RE.fullmatch(x))
        workspaces.append(Workspace(name, w.get("label") or name, [by_name[m] for m in members],
                                    str(w.get("_source", "")), str(w.get("added_by", "")), formerly))
    return Config(domain, projects, workspaces, dashboard_host, admin_account, mail_domain,
                  parse_dns(raw.get("dns")))
