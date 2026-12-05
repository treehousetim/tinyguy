"""Who may use this machine, and as whom: /etc/tinyguy/users.json.

Every Tiny Guy uses it (all boxes are multi-user). Identity is the Tailscale
login (`tailscale whois` on the connecting address); no passwords. Each login maps
to a Linux account and a role:

  admin    their own account ("My terminal"), plus the machine's admin_account
           ("Admin terminal": for managing the box, not for development work)
  member   their own account only

Status: "active", "invited" (may only see the welcome wizard) or "revoked".

The file lives on the machine, not in git: it names people. It holds no secrets:
an invite is stored as the SHA-256 of its code. Root writes it (`dev users ...`,
the provisioning helper); the dashboard only reads it.

Bootstrap: with no file, or no active admin in it, the login that owns the machine
in Tailscale is the only one let in, as admin, so a new box can't lock its owner out.
"""

from __future__ import annotations

import hashlib
import json
import os
import re
import secrets
import tempfile
import time
from dataclasses import asdict, dataclass, field
from pathlib import Path

USERS_FILE = Path(os.environ.get("TINYGUY_USERS_FILE", "/etc/tinyguy/users.json"))
UNIX_RE = re.compile(r"^[a-z][a-z0-9-]{0,30}$")
LOGIN_RE = re.compile(r"^[^\s@]+@[^\s@]+$")   # Tailscale logins look like e-mail addresses (or user@github)
ROLES = ("admin", "member")
STATUSES = ("active", "invited", "revoked")
INVITE_TTL = 48 * 3600
# Accounts nobody may claim, whatever the login: system names and the admin account.
RESERVED = {"root", "daemon", "bin", "sys", "sync", "games", "man", "lp", "mail", "news", "uucp", "proxy",
            "www-data", "backup", "list", "irc", "nobody", "systemd-network", "systemd-resolve", "messagebus",
            "sshd", "docker", "admin", "sudo", "print", "tinyguy"}


class UsersError(ValueError):
    pass


@dataclass
class User:
    login: str                 # Tailscale login, lower-case
    unix: str                  # Linux account name
    role: str = "member"
    status: str = "invited"
    name: str = ""             # display name (from Tailscale), informational
    invite_hash: str = ""      # sha256 of the invite code, while status == "invited"
    invite_expires: int = 0
    created: int = field(default_factory=lambda: int(time.time()))

    @property
    def is_admin(self) -> bool:
        return self.role == "admin" and self.status == "active"


def suggest_unix(login: str) -> str:
    """alice.smith@example.com -> alice-smith; trimmed to a valid Linux name."""
    local = login.split("@", 1)[0].lower()
    name = re.sub(r"[^a-z0-9-]+", "-", local).strip("-")
    if not name or not name[0].isalpha():
        name = "u-" + name
    return name[:31].rstrip("-")


def validate(u: User, admin_account: str = "") -> None:
    if not LOGIN_RE.fullmatch(u.login) or u.login != u.login.lower():
        raise UsersError(f"{u.login!r} isn't a Tailscale login (lower-case, like name@example.com)")
    if not UNIX_RE.fullmatch(u.unix):
        raise UsersError(f"{u.unix!r} isn't a valid account name (a-z, 0-9, '-', starting with a letter)")
    if u.unix in RESERVED or (admin_account and u.unix == admin_account):
        raise UsersError(f"{u.unix!r} is reserved")
    if u.role not in ROLES:
        raise UsersError(f"role must be one of {', '.join(ROLES)}")
    if u.status not in STATUSES:
        raise UsersError(f"status must be one of {', '.join(STATUSES)}")


class Registry:
    def __init__(self, users: list[User] | None = None, path: Path = USERS_FILE):
        self.users = users or []
        self.path = path

    @classmethod
    def load(cls, path: Path | None = None) -> "Registry":
        path = USERS_FILE if path is None else path
        try:
            raw = json.loads(path.read_text())
        except FileNotFoundError:
            return cls([], path)
        except (OSError, ValueError) as e:
            raise UsersError(f"{path}: {e}") from e
        users = []
        for d in raw.get("users", []):
            known = {k: v for k, v in d.items() if k in User.__dataclass_fields__}
            users.append(User(**known))
        return cls(users, path)

    def save(self) -> None:
        self.path.parent.mkdir(parents=True, exist_ok=True)
        text = json.dumps({"users": [asdict(u) for u in self.users]}, indent=2) + "\n"
        fd, tmp = tempfile.mkstemp(dir=self.path.parent, prefix=".users.")
        try:
            with os.fdopen(fd, "w") as fh:
                fh.write(text)
            os.chmod(tmp, 0o644)     # readable by the dashboard; nothing secret in it
            os.replace(tmp, self.path)
        except BaseException:
            os.unlink(tmp)
            raise

    def by_login(self, login: str) -> User | None:
        login = login.lower()
        return next((u for u in self.users if u.login == login), None)

    def by_unix(self, unix: str) -> User | None:
        return next((u for u in self.users if u.unix == unix), None)

    def has_active_admin(self) -> bool:
        return any(u.is_admin for u in self.users)

    def add(self, u: User, admin_account: str = "") -> User:
        validate(u, admin_account)
        if self.by_login(u.login):
            raise UsersError(f"{u.login} is already listed")
        if self.by_unix(u.unix):
            raise UsersError(f"account {u.unix} is already taken")
        self.users.append(u)
        return u

    def invite(self, login: str, unix: str = "", role: str = "member", admin_account: str = "",
               now: float | None = None) -> tuple[User, str]:
        """A new invite (or a fresh code for an existing one). Returns (user, code);
        only the code's hash is kept, so the code is shown once."""
        now = time.time() if now is None else now
        login = login.strip().lower()
        code = secrets.token_urlsafe(24)
        u = self.by_login(login)
        if u is None:
            u = self.add(User(login=login, unix=unix or suggest_unix(login), role=role), admin_account)
        elif u.status == "active":
            raise UsersError(f"{login} is already set up ({u.unix})")
        u.status = "invited"
        u.invite_hash = hashlib.sha256(code.encode()).hexdigest()
        u.invite_expires = int(now + INVITE_TTL)
        return u, code

    def redeem(self, login: str, code: str, now: float | None = None) -> User:
        """Check an invite code for the login that is using it (the wizard's first step)."""
        now = time.time() if now is None else now
        u = self.by_login(login)
        if u is None or u.status != "invited" or not u.invite_hash:
            raise UsersError("there's no open invite for this login")
        if now > u.invite_expires:
            raise UsersError("this invite has expired; ask an admin for a new one")
        if not secrets.compare_digest(u.invite_hash, hashlib.sha256(code.encode()).hexdigest()):
            raise UsersError("that invite code isn't right")
        return u

    def activate(self, login: str) -> User:
        u = self.by_login(login)
        if u is None:
            raise UsersError(f"{login} isn't listed")
        u.status, u.invite_hash, u.invite_expires = "active", "", 0
        return u

    def set_role(self, login: str, role: str) -> User:
        u = self.by_login(login)
        if u is None:
            raise UsersError(f"{login} isn't listed")
        if role not in ROLES:
            raise UsersError(f"role must be one of {', '.join(ROLES)}")
        if u.is_admin and role != "admin" and sum(x.is_admin for x in self.users) == 1:
            raise UsersError("that's the last admin; make someone else admin first")
        u.role = role
        return u

    def revoke(self, login: str) -> User:
        u = self.by_login(login)
        if u is None:
            raise UsersError(f"{login} isn't listed")
        if u.is_admin and sum(x.is_admin for x in self.users) == 1:
            raise UsersError("that's the last admin; make someone else admin first")
        u.status, u.invite_hash, u.invite_expires = "revoked", "", 0
        return u


@dataclass(frozen=True)
class Access:
    """What one visitor may do, decided from their Tailscale login."""
    allowed: bool
    login: str = ""
    unix: str = ""            # their own account ("My terminal")
    role: str = ""            # "admin", "member", or "invited"
    reason: str = ""

    @property
    def is_admin(self) -> bool:
        return self.allowed and self.role == "admin"


def invitation_text(dashboard_host: str, login: str, code: str, team: str = "", expires: int = 0) -> str:
    """What an admin copies and sends (chat or e-mail). Step 2 is the admin's part:
    nobody reaches this machine before they are on its Tailscale network."""
    team = team or dashboard_host
    when = time.strftime("%a %b %-d, %H:%M %Z", time.localtime(expires)) if expires else "48 hours"
    url = f"https://{dashboard_host}/welcome?code={code}"
    return f"""You're invited to the {team} development server ({dashboard_host}).

1. Install Tailscale (it's what connects you to the server; free):
     Mac:      https://tailscale.com/download/mac   (or the Mac App Store)
     Windows:  https://tailscale.com/download/windows
     iPhone:   App Store, "Tailscale"   ·   Android: Play Store, "Tailscale"
     Linux:    https://tailscale.com/download/linux
   Open it and sign in. Use this login: {login}

2. Tell your administrator you've signed in, so they can add you to the
   {team} Tailscale network. You'll see the network in the Tailscale app once
   they have. (Until then the link below won't open.)

3. On that device, open:
     {url}
   It sets up your account step by step: your name and e-mail for commits,
   your own GitHub token (it shows you exactly which settings), and your own
   Claude login. About 10 minutes.

This invitation works once, only for {login}, until {when}.
"""


def decide(login: str, reg: Registry, owner: str, admin_account: str) -> Access:
    """The access rule: the user list, or the machine's owner until an admin is listed."""
    login = (login or "").lower()
    if not login:
        return Access(False, reason="no Tailscale login")
    if not reg.has_active_admin():
        # Bootstrap: only the machine's owner, as admin, until an admin is listed.
        if owner and login == owner.lower():
            return Access(True, login, admin_account, "admin", "owner (no admin listed yet)")
        return Access(False, login, reason="no users are set up yet; only the machine's owner can get in")
    u = reg.by_login(login)
    if u is None:
        return Access(False, login, reason="not on this machine's user list")
    if u.status == "revoked":
        return Access(False, login, reason="access revoked")
    if u.status == "invited":
        return Access(True, login, u.unix, "invited", "invited")
    return Access(True, login, u.unix, u.role, "ok")


# ------------------------------------------------------------------- CLI ---
# `dev users ...` (bin/dev runs the changing commands through sudo: root owns the file).

def _audit(action: str, detail: str) -> None:
    """One line per change in the system journal: what, to whom, and by whom."""
    actor = os.environ.get("TINYGUY_ACTOR") or os.environ.get("SUDO_USER") or os.environ.get("USER") or "?"
    msg = f"{action} {detail} by={actor}"
    try:
        import subprocess
        subprocess.run(["logger", "-t", "tinyguy-users", "--", msg], check=False, timeout=5)
    except OSError:
        pass


def main(argv: list[str] | None = None) -> int:
    import argparse
    import sys
    from . import config as cfg

    ap = argparse.ArgumentParser(prog="dev users", description="People who may use this machine.")
    sub = ap.add_subparsers(dest="cmd", required=True)
    p = sub.add_parser("list", help="everyone on the list (default)")
    p.add_argument("--json", action="store_true")
    p = sub.add_parser("invite", help="invite a Tailscale login; prints the invitation to send")
    p.add_argument("login")
    p.add_argument("--admin", action="store_true", help="make them an admin")
    p.add_argument("--json", action="store_true")
    p = sub.add_parser("role", help="make someone admin or member")
    p.add_argument("login")
    p.add_argument("role", choices=ROLES)
    p = sub.add_parser("revoke", help="take someone's access away (their files stay)")
    p.add_argument("login")
    p = sub.add_parser("docker", help="set up (or repair) someone's own rootless Docker")
    p.add_argument("login")
    args = sys.argv[1:] if argv is None else argv
    a = ap.parse_args(args or ["list"])

    try:
        c = cfg.load()
    except (cfg.ConfigError, OSError) as e:
        print(f"config: {e}", file=sys.stderr)
        return 2
    try:
        reg = Registry.load()
        if a.cmd == "list":
            if a.json:
                print(json.dumps([{k: v for k, v in asdict(u).items() if k != "invite_hash"} for u in reg.users], indent=2))
            elif not reg.users:
                print("The list is empty. While no admin is listed, only the machine's Tailscale owner gets in (as admin).")
            else:
                print(f"{'LOGIN':32} {'ACCOUNT':16} {'ROLE':7} STATUS")
                for u in sorted(reg.users, key=lambda x: (x.status != "active", x.login)):
                    extra = ""
                    if u.status == "invited":
                        extra = " (expired)" if time.time() > u.invite_expires else \
                            time.strftime(" until %b %-d %H:%M", time.localtime(u.invite_expires))
                    print(f"{u.login:32} {u.unix:16} {u.role:7} {u.status}{extra}")
            return 0
        if os.geteuid() != 0:
            print("Changing the user list needs root (dev users runs it through sudo).", file=sys.stderr)
            return 2
        if a.cmd == "invite":
            u, code = reg.invite(a.login, "", "admin" if a.admin else "member", c.admin_account)
            reg.save()
            _audit("invite", f"login={u.login} account={u.unix} role={u.role}")
            text = invitation_text(c.dashboard_fqdn, u.login, code, expires=u.invite_expires)
            if a.json:
                print(json.dumps({"login": u.login, "account": u.unix, "role": u.role,
                                  "expires": u.invite_expires, "code": code, "invitation": text}))
            else:
                print(text)
        elif a.cmd == "role":
            u = reg.set_role(a.login, a.role)
            reg.save()
            _audit("role", f"login={u.login} role={u.role}")
            print(f"{u.login} ({u.unix}): role set to {u.role}.")
        elif a.cmd == "docker":
            from . import provision            # the same steps the account helper runs
            r = provision.Helper().op_docker({"login": a.login.lower()})
            print(("✓ " if r["ok"] else "✗ ") + r["note"])
            return 0 if r["ok"] else 1
        elif a.cmd == "revoke":
            u = reg.revoke(a.login)
            reg.save()
            _audit("revoke", f"login={u.login} account={u.unix}")
            if os.geteuid() == 0:
                from . import provision            # the same steps the dashboard's Revoke runs
                for line in provision.Helper().stop_person(u):
                    print(f"  {line}")
                print(f"{u.login} ({u.unix}) is revoked and can't get in. Their files stay.")
            else:
                print(f"{u.login} ({u.unix}) is revoked and can't get in. Their files stay; their sessions end at "
                      "the next check. Their account, sites and services keep running: run this with sudo to stop them.")
        return 0
    except UsersError as e:
        print(f"✗ {e}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
