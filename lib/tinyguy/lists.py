"""Each person's list: the copies (and groups of copies) they work on.

A copy is a repository on a person's list under a name (~/projects/<name> in their
account); a group is several of their copies worked on together by one agent terminal.
Everything that asks "which copies does this person have, and which group is a copy in"
goes through a PersonalList: the account helper (provision.py `_list`), the dashboard's
/api/state (the helper's `my_list`), bin/claude-term, `render workspace` / `render groups`,
the clone job and plugin handlers (`load_mine`).

Where a list is kept: /var/lib/tinyguy/lists/<account>.json (LISTS_DIR), outside the
person's home, because the account helper trusts it: which repository's option values and
Doppler and GitHub token links a copy gets. The folder is root's (711); each file is
root:<the person's own group> 640, written at once (a file beside it, renamed) by the
account helper only, under lists/.lock. The person's own processes read it; other accounts
and the dashboard's account can't (the dashboard asks the helper). A person without a file
has an empty list.

The file (version 1):
    {"version": 1,
     "copies": [{"name": "web", "repo": "Org/web", "branch": "", "label": "Web app",
                 "origin": "catalog", "added": 1765000000, "rc_name": "fix-login"}],
     "groups": [{"name": "shop", "label": "Shop", "copies": ["web", "api"],
                 "catalog": "shop", "formerly": [], "rc_name": "shop"}],
     "repo_names": {"Org/web": "web"}}
Names (config.NAME_RE) are unique among copies and groups together (both are folders in
~/projects). A group holds one or more of the list's copies; a copy is in one group at most.
origin: catalog, github (added from the person's own GitHub), list (New copy of a
repository already on it), given:<login> (an admin gave it) or migrated (from earlier
releases' shared list, by migration 0003).
removed_at (only on a copy its person removed with Remove my copy): when, in Unix time. The
copy stays on the list with its site stopped until cleanup deletes it, once the grace period
has passed (lib/tinyguy/cleanup.py), or until its person selects Keep. Earlier releases read
the file and leave the key out when they write it, which keeps the copy.
rc_name (a copy's or group's) and repo_names (per repository, compared without regard to
case): the parts of Remote Control session names their person set (lib/tinyguy/remotecontrol.py),
each at most config.RC_PART_MAX characters (config.rc_part_ok); left out when they are the
default. Earlier releases read the file and leave them out when they write it.

The catalog (config.load(): catalog.d) is the repositories anyone may add. Earlier releases
kept one shared list; import_legacy() (migration 0003, and `python3 -m tinyguy.lists
import-legacy`, which install.sh runs at its end) copies it into the catalog and gives each
person the copies and groups they have folders for.
"""

from __future__ import annotations

import contextlib
import fcntl
import grp
import json
import os
import pwd
import subprocess
import sys
import tempfile
import time
from dataclasses import dataclass, replace
from pathlib import Path

from . import config as cfg

LISTS_DIR = Path(os.environ.get("TINYGUY_LISTS_DIR", "/var/lib/tinyguy/lists"))
VERSION = 1
# Which earlier-release entries import_legacy has looked at, per account (a person whose home
# couldn't be read isn't in it, and is looked at again next time).
MARKER = ".legacy-imported.json"
ORIGINS = ("catalog", "github", "list", "migrated")


class ListError(ValueError):
    """A list file that can't be read or written; the message says why."""


@dataclass(frozen=True)
class PersonalList:
    unix: str                                  # the account whose list it is
    copies: tuple[cfg.Project, ...] = ()
    groups: tuple[cfg.Workspace, ...] = ()
    # The repository prefixes of Remote Control session names: ((repo, prefix), ...).
    repo_names: tuple[tuple[str, str], ...] = ()

    def copy(self, name: str) -> cfg.Project:
        """The copy called <name>; KeyError when there is none."""
        for p in self.copies:
            if p.name == name:
                return p
        raise KeyError(name)

    def group(self, name: str) -> cfg.Workspace | None:
        """The group called <name>, or None."""
        return next((w for w in self.groups if w.name == name), None)

    def workspace_of(self, name: str) -> cfg.Workspace | None:
        """The group the copy <name> is in, or None."""
        for w in self.groups:
            if any(m.name == name for m in w.members):
                return w
        return None

    @property
    def sessions(self) -> list[cfg.Project | cfg.Workspace]:
        """One entry per agent terminal: each group (in place of its members, at the first
        member's position) and every copy outside one."""
        out: list[cfg.Project | cfg.Workspace] = []
        for p in self.copies:
            w = self.workspace_of(p.name)
            if w is None:
                out.append(p)
            elif w not in out:
                out.append(w)
        return out

    def session(self, name: str) -> cfg.Project | cfg.Workspace:
        """The agent terminal called <name>; a group member's name gives its group.
        KeyError when there is none."""
        for s in self.sessions:
            if s.name == name:
                return s
        w = self.workspace_of(name)
        if w is not None:
            return w
        raise KeyError(name)

    @property
    def repos(self) -> list[str]:
        """The distinct repositories of the copies, in list order (compared without regard
        to case; the first spelling is kept)."""
        return distinct(p.repo for p in self.copies)

    @property
    def names(self) -> set[str]:
        """Every name in use on the list: copies and groups (they share ~/projects)."""
        return {p.name for p in self.copies} | {w.name for w in self.groups}

    def copies_of(self, repo: str) -> list[cfg.Project]:
        """The copies of <repo> (compared without regard to case), in list order."""
        return [p for p in self.copies if p.repo.lower() == repo.lower()]

    # ------------------------------------------------------------ changes (new lists)
    def with_copy(self, p: cfg.Project) -> "PersonalList":
        if p.name in self.names:
            raise ListError(f"there is already a copy or group called {p.name}")
        return replace(self, copies=self.copies + (p,))

    def with_removed(self, name: str, at: int) -> "PersonalList":
        """The copy <name> marked removed at <at> (Unix time), or unmarked (at 0: Keep)."""
        self.copy(name)
        return replace(self, copies=tuple(replace(p, removed_at=int(at)) if p.name == name else p
                                          for p in self.copies))

    @property
    def removed(self) -> list[cfg.Project]:
        """The copies marked removed, waiting for cleanup."""
        return [p for p in self.copies if p.removed_at]

    def without_copy(self, name: str) -> "PersonalList":
        if self.workspace_of(name) is not None:
            raise ListError(f"{name} is in a group; take it out first")
        return replace(self, copies=tuple(p for p in self.copies if p.name != name))

    def with_group(self, w: cfg.Workspace, old_name: str = "") -> "PersonalList":
        """<w> added, or in place of the group called <old_name>. ListError when the list
        would break the rules."""
        groups = tuple(w if x.name == old_name else x for x in self.groups) if old_name else self.groups + (w,)
        out = replace(self, groups=groups)
        check(out)
        return out

    def without_group(self, name: str) -> "PersonalList":
        return replace(self, groups=tuple(w for w in self.groups if w.name != name))

    def repo_name(self, repo: str) -> str:
        """The repository prefix set for <repo> (compared without regard to case); "" for none."""
        return next((v for r, v in self.repo_names if r.lower() == repo.lower()), "")

    def with_repo_name(self, repo: str, value: str) -> "PersonalList":
        """<repo>'s prefix set to <value> (whitespace runs made one space); "" removes it.
        ListError when <repo> isn't a repository or <value> isn't a name part."""
        if not cfg.REPO_RE.fullmatch(repo):
            raise ListError(f"{repo!r} isn't a repository (owner/name)")
        value = _rc_part(value)
        kept = tuple((r, v) for r, v in self.repo_names if r.lower() != repo.lower())
        return replace(self, repo_names=kept + (((repo, value),) if value else ()))

    def with_rc_name(self, name: str, value: str) -> "PersonalList":
        """The copy's or group's <name> rc_name set to <value> (whitespace runs made one
        space; "" = the default). KeyError when there is no copy or group called <name>;
        ListError when <value> isn't a name part."""
        value = _rc_part(value)
        if self.group(name) is not None:
            return replace(self, groups=tuple(replace(w, rc_name=value) if w.name == name else w
                                              for w in self.groups))
        self.copy(name)
        copies = tuple(replace(p, rc_name=value) if p.name == name else p for p in self.copies)
        by_name = {p.name: p for p in copies}
        # A group's members are the copies themselves: keep them the same.
        groups = tuple(replace(w, members=[by_name[m.name] for m in w.members]) for w in self.groups)
        return replace(self, copies=copies, groups=groups)

    # ------------------------------------------------------------ to and from JSON
    def as_dict(self) -> dict:
        """The list file's content (and the helper's `my_list` answer, with "account")."""
        return {"version": VERSION, "account": self.unix,
                "copies": [{"name": p.name, "repo": p.repo, "branch": p.branch, "label": p.label,
                            "origin": p.origin, "added": int(p.added),
                            **({"removed_at": int(p.removed_at)} if p.removed_at else {}),
                            **({"rc_name": p.rc_name} if p.rc_name else {})} for p in self.copies],
                "groups": [{"name": w.name, "label": w.label, "copies": [m.name for m in w.members],
                            "catalog": w.catalog, "formerly": list(w.formerly),
                            **({"rc_name": w.rc_name} if w.rc_name else {})} for w in self.groups],
                **({"repo_names": dict(self.repo_names)} if self.repo_names else {})}

    @classmethod
    def from_dict(cls, d: dict, unix: str = "") -> "PersonalList":
        """as_dict's answer read back (the dashboard reads the helper's `my_list` with it). A
        copy or group whose name isn't one (config.NAME_RE), and a group member that isn't a
        copy on the list, are left out. parse() is the strict reader of the files."""
        copies = []
        for x in d.get("copies") or []:
            if not isinstance(x, dict) or not cfg.NAME_RE.fullmatch(str(x.get("name", ""))):
                continue
            copies.append(_copy(x))
        by_name = {p.name: p for p in copies}
        groups = []
        for x in d.get("groups") or []:
            if not isinstance(x, dict) or not cfg.NAME_RE.fullmatch(str(x.get("name", ""))):
                continue
            members = [by_name[n] for n in x.get("copies") or [] if n in by_name]
            groups.append(_group(x, members))
        rn = d.get("repo_names")
        repo_names = tuple((r, v) for r, v in rn.items() if isinstance(r, str) and cfg.REPO_RE.fullmatch(r)
                           and isinstance(v, str) and v and cfg.rc_part_ok(v)) if isinstance(rn, dict) else ()
        return cls(unix or str(d.get("account", "")), tuple(copies), tuple(groups), repo_names)


def _when(v) -> int:
    """A Unix time from a list file (0 when it isn't one)."""
    return v if isinstance(v, int) and not isinstance(v, bool) and v >= 0 else 0


def _rc_part(value) -> str:
    """A part of a Remote Control session's name, whitespace runs made one space and the
    ends trimmed. ListError unless config.rc_part_ok."""
    if not cfg.rc_part_ok(value):
        raise ListError(f"a Remote Control name part is one line of up to {cfg.RC_PART_MAX} characters")
    return " ".join(value.split())


def _rc_name(x: dict) -> str:
    v = x.get("rc_name", "")
    return v if isinstance(v, str) and cfg.rc_part_ok(v) else ""


def _copy(x: dict) -> cfg.Project:
    return cfg.Project(str(x["name"]), str(x.get("repo", "")), str(x.get("label") or x["name"]),
                       branch=str(x.get("branch", "") or ""), origin=str(x.get("origin", "")),
                       added=_when(x.get("added", 0)), removed_at=_when(x.get("removed_at", 0)),
                       rc_name=_rc_name(x))


def _group(x: dict, members: list[cfg.Project]) -> cfg.Workspace:
    return cfg.Workspace(str(x["name"]), str(x.get("label") or x["name"]), members,
                         formerly=tuple(str(n) for n in x.get("formerly") or [] if cfg.NAME_RE.fullmatch(str(n))),
                         catalog=str(x.get("catalog", "") or ""), rc_name=_rc_name(x))


def distinct(repos) -> list[str]:
    """Each repository once, compared without regard to case (the first spelling kept)."""
    seen: dict[str, str] = {}
    for r in repos:
        seen.setdefault(r.lower(), r)
    return list(seen.values())


def check(lst: PersonalList) -> None:
    """ListError unless <lst> keeps the rules (the module docstring)."""
    seen: set[str] = set()
    for p in lst.copies:
        if not cfg.NAME_RE.fullmatch(p.name):
            raise ListError(f"{p.name!r} isn't a name (letters, digits, '.', '_' and '-')")
        if not cfg.REPO_RE.fullmatch(p.repo):
            raise ListError(f"{p.name}: {p.repo!r} isn't a repository (owner/name)")
        if p.branch and not cfg.BRANCH_RE.fullmatch(p.branch):
            raise ListError(f"{p.name}: {p.branch!r} isn't a git branch name")
        if p.name in seen:
            raise ListError(f"two copies are called {p.name}")
        seen.add(p.name)
    copies = {p.name for p in lst.copies}
    taken: dict[str, str] = {}
    for w in lst.groups:
        if not cfg.NAME_RE.fullmatch(w.name):
            raise ListError(f"{w.name!r} isn't a name (letters, digits, '.', '_' and '-')")
        if w.name in seen:
            raise ListError(f"a copy or another group is called {w.name} too")
        seen.add(w.name)
        if not w.members:
            raise ListError(f"group {w.name} has no copies")
        for m in w.members:
            if m.name not in copies:
                raise ListError(f"group {w.name}: {m.name} isn't a copy on the list")
            if m.name in taken:
                raise ListError(f"{m.name} is in two groups ({taken[m.name]} and {w.name})")
            taken[m.name] = w.name


def parse(text: str, unix: str) -> PersonalList:
    """A list file's text: ListError when it isn't a list file this release reads (a newer
    version, a copy or group that breaks the rules)."""
    try:
        d = json.loads(text)
    except ValueError as e:
        raise ListError(f"not JSON ({e})") from None
    if not isinstance(d, dict) or d.get("version") != VERSION:
        raise ListError(f"not a version {VERSION} list (version {d.get('version') if isinstance(d, dict) else '?'})")
    raw_copies, raw_groups = d.get("copies", []), d.get("groups", [])
    if not isinstance(raw_copies, list) or not isinstance(raw_groups, list) \
            or not all(isinstance(x, dict) and isinstance(x.get("name"), str) for x in raw_copies + raw_groups):
        raise ListError("copies and groups must be lists of {name, ...}")
    for x in raw_copies + raw_groups:
        if "rc_name" in x and not cfg.rc_part_ok(x["rc_name"]):
            raise ListError(f"{x['name']}: rc_name must be one line of up to {cfg.RC_PART_MAX} characters")
    raw_names = d.get("repo_names", {})
    if not isinstance(raw_names, dict):
        raise ListError("repo_names must be a table of repository: name part")
    for r, v in raw_names.items():
        if not cfg.REPO_RE.fullmatch(r):
            raise ListError(f"repo_names: {r!r} isn't a repository (owner/name)")
        if not cfg.rc_part_ok(v):
            raise ListError(f"repo_names: {r}: must be one line of up to {cfg.RC_PART_MAX} characters")
    copies = [_copy(x) for x in raw_copies]
    by_name = {p.name: p for p in copies}
    groups = []
    for x in raw_groups:
        names = x.get("copies")
        if not isinstance(names, list) or not all(isinstance(n, str) for n in names):
            raise ListError(f"group {x['name']}: copies must be a list of names")
        missing = [n for n in names if n not in by_name]
        if missing:
            raise ListError(f"group {x['name']}: {', '.join(missing)} isn't a copy on the list")
        groups.append(_group(x, [by_name[n] for n in names]))
    lst = PersonalList(unix, tuple(copies), tuple(groups), tuple((r, v) for r, v in raw_names.items() if v))
    check(lst)
    return lst


def dumps(lst: PersonalList) -> str:
    d = lst.as_dict()
    del d["account"]
    return json.dumps(d, indent=1, ensure_ascii=False) + "\n"


def list_file(unix: str, lists_dir: Path | None = None) -> Path:
    if not unix or "/" in unix or unix.startswith("."):
        raise ListError(f"{unix!r} isn't an account name")
    return (LISTS_DIR if lists_dir is None else lists_dir) / f"{unix}.json"


def load(unix: str, lists_dir: Path | None = None) -> PersonalList:
    """<unix>'s list; an empty one when they have no file. ListError when the file can't be
    read (another account's, as anyone but root and them) or isn't a list."""
    f = list_file(unix, lists_dir)
    try:
        text = f.read_text()
    except FileNotFoundError:
        return PersonalList(unix)
    except OSError as e:
        raise ListError(f"{f}: {e.strerror or e}") from None
    try:
        return parse(text, unix)
    except ListError as e:
        raise ListError(f"{f}: {e}") from None


def me() -> str:
    """The account this process runs as."""
    try:
        return pwd.getpwuid(os.getuid()).pw_name
    except KeyError:
        return os.environ.get("USER", "")


def load_mine(lists_dir: Path | None = None) -> PersonalList:
    """The list of the account this process runs as (claude-term, render, the clone job,
    plugin handlers)."""
    return load(me(), lists_dir)


@contextlib.contextmanager
def locked(lists_dir: Path | None = None):
    """lists/.lock, held while a list is read, changed and written (the account helper)."""
    d = LISTS_DIR if lists_dir is None else lists_dir
    prepare(d)
    fd = os.open(d / ".lock", os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        yield
    finally:
        os.close(fd)


def prepare(d: Path) -> None:
    """The lists folder: made when missing; root's, 711, when this is root."""
    d.mkdir(mode=0o711, parents=True, exist_ok=True)
    if os.geteuid() == 0:
        st = d.lstat()
        if st.st_uid != 0 or st.st_mode & 0o7777 != 0o711:
            os.chown(d, 0, 0)
            os.chmod(d, 0o711)


def own_group(unix: str) -> int | None:
    """The gid of <unix>'s own group: their primary group, named after them, with no other
    member and no other account's primary group. None when they have none."""
    try:
        pw = pwd.getpwnam(unix)
        g = grp.getgrgid(pw.pw_gid)
    except KeyError:
        return None
    if g.gr_name != unix or any(m != unix for m in g.gr_mem):
        return None
    if any(x.pw_gid == pw.pw_gid and x.pw_name != unix for x in pwd.getpwall()):
        return None
    return pw.pw_gid


def save(lst: PersonalList, lists_dir: Path | None = None) -> Path:
    """Write <lst> to its file, at once. As root (the account helper, migrations): the file
    is root:<the person's own group> 640; a person without a group of their own gets
    root:root 640 and an ACL entry that lets them read it (setfacl). Run by anyone else
    (tests), it is that account's, 640. The caller holds locked()."""
    check(lst)
    d = LISTS_DIR if lists_dir is None else lists_dir
    prepare(d)
    f = list_file(lst.unix, d)
    root = os.geteuid() == 0
    gid = own_group(lst.unix) if root else None
    fd, tmp = tempfile.mkstemp(dir=d, prefix=f".{f.name}.")
    try:
        with os.fdopen(fd, "w") as fh:
            fh.write(dumps(lst))
        if root:
            os.chown(tmp, 0, gid if gid is not None else 0)
        os.chmod(tmp, 0o640)
        if root and gid is None:
            r = subprocess.run(["setfacl", "-m", f"u:{lst.unix}:r", tmp], capture_output=True, text=True,
                               check=False, timeout=30)
            if r.returncode:
                raise ListError(f"{lst.unix} has no group of their own, and setfacl didn't let them read "
                                f"their list: {(r.stderr.strip() or 'failed')[:200]}")
        os.replace(tmp, f)
    except BaseException:
        with contextlib.suppress(OSError):
            os.unlink(tmp)
        raise
    return f


def free_name(lst: PersonalList, base: str, on_disk=()) -> str:
    """<base>, else <base>-2, -3 ...: the first name not on <lst> (a copy's or a group's) and
    not in <on_disk> (folders already in their ~/projects)."""
    used = lst.names | set(on_disk)
    base = (base or "copy")[:60].rstrip("-.") or "copy"
    name, n = base, 2
    while name in used:
        name, n = f"{base}-{n}", n + 1
    return name


def every_list(lists_dir: Path | None = None, strict: bool = False) -> list[PersonalList]:
    """Every list file's list (root: the account helper). A file that isn't a list is left
    out (the helper reports it to its person when they ask for theirs); strict: ListError
    instead (cleanup decides from every list that no copy of a repository is left)."""
    d = LISTS_DIR if lists_dir is None else lists_dir
    out = []
    for f in sorted(d.glob("*.json")) if d.is_dir() else []:
        try:
            out.append(parse(f.read_text(), f.stem))
        except OSError as e:
            if strict:
                raise ListError(f"{f}: {e.strerror or e}") from None
        except ListError as e:
            if strict:
                raise ListError(f"{f}: {e}") from None
    return out


def repos_in_use(c: cfg.Config | None = None, lists_dir: Path | None = None, strict: bool = False) -> list[str]:
    """Every repository something on this machine is for: the catalog's (not removed) and
    every person's list's; sorted, each once (compared without regard to case). strict: a
    list file that can't be read is a ListError (every_list)."""
    c = cfg.load() if c is None else c
    repos = list(c.catalog_repos)
    for lst in every_list(lists_dir, strict):
        repos += lst.repos
    return sorted(distinct(repos), key=str.lower)


# ---------------------------------------------------------------- earlier releases' shared list
def legacy_id(x: cfg.Project | cfg.Workspace) -> str:
    """How the marker names an entry of the shared list."""
    if isinstance(x, cfg.Workspace):
        return f"group:{x.name}"
    return f"copy:{x.name}:{x.repo.lower()}"


def plan_import(projects: list[cfg.Project], workspaces: list[cfg.Workspace], lst: PersonalList,
                folders: set[str], done: set[str], now: int = 0) -> tuple[PersonalList, set[str]]:
    """One person's list after the shared list's entries not in <done> are looked at:
    each entry whose ~/projects/<name> they have (<folders>) becomes a copy (origin migrated)
    unless its name is taken on <lst>; each group becomes one of theirs with the members
    they have folders for (one is enough), unless its name is taken. Returns the list and
    the entries looked at (to add to the marker). Changes nothing else on <lst>."""
    seen = set()
    for p in projects:
        i = legacy_id(p)
        if i in done:
            continue
        seen.add(i)
        if p.name in folders and p.name not in lst.names:
            lst = replace(lst, copies=lst.copies + (cfg.Project(p.name, p.repo, p.label, branch=p.branch,
                                                                 origin="migrated", added=now),))
    for w in workspaces:
        i = legacy_id(w)
        if i in done:
            continue
        seen.add(i)
        if w.name in lst.names:
            continue
        mine = {p.name: p for p in lst.copies}
        members = [mine[m.name] for m in w.members
                   if m.name in folders and m.name in mine and mine[m.name].repo.lower() == m.repo.lower()
                   and lst.workspace_of(m.name) is None]
        if members:
            lst = replace(lst, groups=lst.groups + (cfg.Workspace(w.name, w.label, members, formerly=w.formerly,
                                                                  catalog=w.name),))
    check(lst)
    return lst, seen


def plan_catalog(projects: list[cfg.Project], workspaces: list[cfg.Workspace], have_files: set[str],
                 have_groups: set[str], now: int = 0) -> tuple[list[cfg.CatalogEntry], list[cfg.CatalogGroup]]:
    """The catalog.d and catalog-groups.d files to write for the shared list: one per
    repository (catalog_from_projects) whose file (lower case, in <have_files>) isn't there
    yet, one per group whose name isn't in <have_groups>."""
    entries = [replace(e, source="", added=now) for e in cfg.catalog_from_projects(projects)
               if cfg.catalog_file(e.repo, Path(".")).name not in have_files]
    groups = [cfg.CatalogGroup(w.name, w.label, tuple(distinct(m.repo for m in w.members)), w.added_by)
              for w in workspaces if w.name not in have_groups]
    return entries, groups


def _people(c: cfg.Config) -> list[str]:
    """The accounts to make lists for: everyone on the user list whose account exists, and
    the machine account (the owner works as it before any admin is listed)."""
    from . import users as usr
    out = []
    for u in usr.Registry.load().users:
        if u.unix not in out:
            out.append(u.unix)
    if c.admin_account not in out:
        out.append(c.admin_account)
    exists = []
    for unix in out:
        try:
            pwd.getpwnam(unix)
            exists.append(unix)
        except KeyError:
            continue
    return exists


def _folders(unix: str, names: list[str]) -> set[str]:
    """Which ~/projects/<name> are folders, as <unix> sees them (following links)."""
    from . import provision
    home = pwd.getpwnam(unix).pw_dir
    kinds = provision.run_as(unix, provision.u_kinds, [f"{home}/projects/{n}" for n in names], timeout=60)
    return {n for n, k in zip(names, kinds) if k == "dir"}


def read_marker(lists_dir: Path | None = None) -> dict[str, list[str]]:
    f = (LISTS_DIR if lists_dir is None else lists_dir) / MARKER
    try:
        d = json.loads(f.read_text())
    except (OSError, ValueError):
        return {}
    return {k: [str(x) for x in v] for k, v in d.items() if isinstance(v, list)} if isinstance(d, dict) else {}


def import_legacy(config: Path | None = None, check_only: bool = False, log=print,
                  lists_dir: Path | None = None, catalog_d: Path | None = None,
                  catalog_groups_d: Path | None = None, folders=None) -> str:
    """Earlier releases' shared list into the catalog and each person's list (migration
    0003; install.sh's catch-up). Nothing is deleted or moved, in anyone's home or in
    /etc/tinyguy; config.toml, projects.d and groups.d stay as they are. Safe to run again:
    what it did before, it doesn't do again. folders(unix, names): tests' stand-in for
    looking in a person's ~/projects as them."""
    path = config or (cfg.MACHINE_CONFIG if cfg.MACHINE_CONFIG.is_file() else None)
    if path is None:
        try:
            path = cfg.config_path()
        except cfg.ConfigError:
            return "no config file: nothing to import"
    # Not strict: once install.sh has removed [[project]] from config.toml, a groups.d group
    # may name projects that were there (the catalog and the marker have them already).
    projects, workspaces = cfg.load_legacy(path, strict=False)
    if not projects and not workspaces:
        return "no repositories on the earlier shared list"
    cd = cfg.CATALOG_D if catalog_d is None else catalog_d
    cgd = cfg.CATALOG_GROUPS_D if catalog_groups_d is None else catalog_groups_d
    c = cfg.load(path, catalog_d=cd, catalog_groups_d=cgd)
    now = int(time.time())
    have = {f.name for f in cd.glob("*.toml")} if cd.is_dir() else set()
    have_groups = {f.stem for f in cgd.glob("*.toml")} if cgd.is_dir() else set()
    entries, groups = plan_catalog(projects, workspaces, have, have_groups, now)
    notes = []
    if check_only:
        if entries or groups:
            notes.append(f"would add {len(entries)} repositories and {len(groups)} groups to the catalog")
    else:
        for e in entries:
            cfg.write_file(cfg.catalog_file(e.repo, cd), cfg.catalog_toml(e))
        for g in groups:
            cfg.write_file(cfg.catalog_group_file(g.name, cgd), cfg.catalog_group_toml(g))
        if entries or groups:
            notes.append(f"catalog: added {len(entries)} repositories and {len(groups)} groups")
    if check_only and folders is None and os.geteuid() != 0:
        notes.append("people's lists: looked at when this runs as root")
        return "; ".join(notes)
    folders = folders or _folders
    names = list(dict.fromkeys([p.name for p in projects] + [w.name for w in workspaces]))
    lists_done = 0
    with (contextlib.nullcontext() if check_only else locked(lists_dir)):
        marker = read_marker(lists_dir)
        changed_marker = False
        for unix in _people(c):
            done = set(marker.get(unix, []))
            if all(legacy_id(x) in done for x in [*projects, *workspaces]):
                continue
            try:
                have_folders = folders(unix, names)
                lst = load(unix, lists_dir)
            except Exception as e:  # noqa: BLE001  (their home or list unreadable: looked at again next time)
                log(f"  {unix}: not imported ({e}); the next upgrade tries again")
                continue
            new, seen = plan_import(projects, workspaces, lst, have_folders, done, now)
            if check_only:
                if new != lst:
                    notes.append(f"would add {len(new.copies) - len(lst.copies)} copies and "
                                 f"{len(new.groups) - len(lst.groups)} groups to {unix}'s list")
                continue
            if new != lst:
                save(new, lists_dir)
                lists_done += 1
                log(f"  {unix}: {len(new.copies) - len(lst.copies)} copies, {len(new.groups) - len(lst.groups)} groups")
            marker[unix] = sorted(done | seen)
            changed_marker = True
        if changed_marker:
            d = LISTS_DIR if lists_dir is None else lists_dir
            cfg.write_file(d / MARKER, json.dumps(marker, indent=1, sort_keys=True) + "\n", 0o600)
    if lists_done:
        notes.append(f"lists: {lists_done} people's lists")
    return "; ".join(notes) or "nothing to import (done before)"


def main(argv: list[str] | None = None) -> int:
    import argparse
    ap = argparse.ArgumentParser(prog="tinyguy-lists")
    ap.add_argument("what", choices=["import-legacy"])
    ap.add_argument("--check", action="store_true")
    a = ap.parse_args(argv)
    if not a.check and os.geteuid() != 0:
        print("NOT OK: import-legacy writes the catalog and people's lists: run it as root", file=sys.stderr)
        return 1
    try:
        print(import_legacy(check_only=a.check, log=lambda line: print(line, file=sys.stderr)))
    except (cfg.ConfigError, ListError, OSError) as e:
        print(f"NOT OK: {e}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
