"""Each person's list: the copies (and groups of copies) they work on.

A copy is a repository on a person's list under a name (~/projects/<name> in their
account); a group is several of their copies worked on together by one agent terminal.
Everything that asks "which copies does this person have, and which group is a copy in"
goes through a PersonalList: the account helper (provision.py `_list`), the dashboard's
/api/state (the helper's `my_list`), bin/claude-term, `render workspace` / `render groups`,
the clone job and plugin handlers (`load_mine`).

Where a list comes from: the machine's shared list (config.load(): config.toml's
[[project]] / [[workspace]], projects.d and groups.d). Every person's list holds the same
copies and groups, and the catalog (`catalog_repos`) is its distinct repositories.
"""

from __future__ import annotations

import os
import pwd
from dataclasses import dataclass

from . import config as cfg


@dataclass(frozen=True)
class PersonalList:
    unix: str                                  # the account whose list it is
    copies: tuple[cfg.Project, ...] = ()
    groups: tuple[cfg.Workspace, ...] = ()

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
        seen: dict[str, str] = {}
        for p in self.copies:
            seen.setdefault(p.repo.lower(), p.repo)
        return list(seen.values())

    @property
    def names(self) -> set[str]:
        """Every name in use on the list: copies and groups (they share ~/projects)."""
        return {p.name for p in self.copies} | {w.name for w in self.groups}

    def copies_of(self, repo: str) -> list[cfg.Project]:
        """The copies of <repo> (compared without regard to case), in list order."""
        return [p for p in self.copies if p.repo.lower() == repo.lower()]

    # ------------------------------------------------------------ to and from JSON
    # The helper's `my_list` answer, which the dashboard reads (it runs as the machine
    # account and asks the helper for a person's list).
    def as_dict(self) -> dict:
        return {"account": self.unix,
                "copies": [{"name": p.name, "repo": p.repo, "label": p.label, "branch": p.branch,
                            "added_by": p.added_by, "source": p.source} for p in self.copies],
                "groups": [{"name": w.name, "label": w.label, "copies": [m.name for m in w.members],
                            "source": w.source, "added_by": w.added_by, "formerly": list(w.formerly)}
                           for w in self.groups]}

    @classmethod
    def from_dict(cls, d: dict) -> "PersonalList":
        """as_dict's answer read back. A copy or group whose name isn't one (config.NAME_RE),
        and a group member that isn't a copy on the list, are left out."""
        copies = []
        for x in d.get("copies") or []:
            if not isinstance(x, dict) or not cfg.NAME_RE.fullmatch(str(x.get("name", ""))):
                continue
            copies.append(cfg.Project(str(x["name"]), str(x.get("repo", "")), str(x.get("label") or x["name"]),
                                      str(x.get("added_by", "")), str(x.get("branch", "")), str(x.get("source", ""))))
        by_name = {p.name: p for p in copies}
        groups = []
        for x in d.get("groups") or []:
            if not isinstance(x, dict) or not cfg.NAME_RE.fullmatch(str(x.get("name", ""))):
                continue
            members = [by_name[n] for n in x.get("copies") or [] if n in by_name]
            groups.append(cfg.Workspace(str(x["name"]), str(x.get("label") or x["name"]), members,
                                        str(x.get("source", "")), str(x.get("added_by", "")),
                                        tuple(str(n) for n in x.get("formerly") or [])))
        return cls(str(d.get("account", "")), tuple(copies), tuple(groups))

    @classmethod
    def from_config(cls, unix: str, c: cfg.Config) -> "PersonalList":
        """<unix>'s list, from the machine's shared list in <c>."""
        return cls(unix, tuple(c.projects), tuple(c.workspaces))


def load(unix: str, c: cfg.Config | None = None) -> PersonalList:
    """<unix>'s list (<c>: the machine's config, already loaded)."""
    return PersonalList.from_config(unix, cfg.load() if c is None else c)


def me() -> str:
    """The account this process runs as."""
    try:
        return pwd.getpwuid(os.getuid()).pw_name
    except KeyError:
        return os.environ.get("USER", "")


def load_mine(c: cfg.Config | None = None) -> PersonalList:
    """The list of the account this process runs as (claude-term, render, the clone job,
    plugin handlers)."""
    return load(me(), c)


def catalog_repos(c: cfg.Config) -> list[str]:
    """The catalog: the repositories anyone can have a copy of, distinct (compared without
    regard to case; the first spelling is kept)."""
    return PersonalList.from_config("", c).repos
