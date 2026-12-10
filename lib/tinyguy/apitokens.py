"""Personal API tokens for the API (/api/v1) and MCP (/mcp): the token file and its rules.

A token is "tg_" and 43 characters of randomness (secrets.token_urlsafe(32)). It is shown
once, when it is made; the file keeps only its SHA-256.

File (written only by the account helper, as root):
  STORE   /var/lib/tinyguy/api/tokens.json (root:root 600, in a folder root:root 700):
          {"tokens": [{id, hash, login, account, name, scopes, created, expires, last_used}],
           "acted": {<account>: [{by, at, what, token}, ...]}}
          "acted" is the last ACTED_KEEP calls an admin made as that person (Act-As), newest
          first, for the person's Settings → Personal.

Rules (check): the token is in the file, not expired, and its person is active on the user
list; their role is read from the user list at that moment, never kept with the token. A
token that names Act-As must be an admin's (on the user list); the person acted as must be
active, not an admin, and have an account. Each scope is separate: a route needs its own.
"""

from __future__ import annotations

import hashlib
import json
import os
import re
import secrets
import tempfile
import threading
import time
from pathlib import Path

STORE = Path(os.environ.get("TINYGUY_API_TOKENS", "/var/lib/tinyguy/api/tokens.json"))

PREFIX = "tg_"
SCOPES = ("read", "control", "agents", "admin")
ADMIN_SCOPES = {"admin"}        # only an admin's token may have these
DEFAULT_DAYS = 90
MAX_DAYS = 365
MAX_TOKENS = 20                 # a person's tokens
ACTED_KEEP = 10
LAST_USED_EVERY = 60            # last_used is written at most once a minute per token
NAME_RE = re.compile(r"^[^\x00-\x1f<>]{1,60}$")
TOKEN_RE = re.compile(r"^tg_[A-Za-z0-9_-]{43}$")
ID_RE = re.compile(r"^[0-9a-f]{12}$")

LOCK = threading.Lock()         # the helper's threads: one change to the file at a time


class Refusal(Exception):
    """A token or Act-As refused: code (unauthorized / forbidden / bad_request / not_found) and
    the message the caller is shown."""

    def __init__(self, code: str, message: str):
        super().__init__(message)
        self.code = code
        self.message = message


def hash_token(token: str) -> str:
    return hashlib.sha256(token.encode()).hexdigest()


def new_token() -> str:
    return PREFIX + secrets.token_urlsafe(32)


# ------------------------------------------------------------------ the file
def empty() -> dict:
    return {"tokens": [], "acted": {}}


def load(path: Path | None = None) -> dict:
    p = STORE if path is None else path
    try:
        d = json.loads(p.read_text())
    except FileNotFoundError:
        return empty()
    except (OSError, ValueError) as e:
        raise Refusal("unavailable", f"the API token file can't be read: {e}") from None
    if not isinstance(d, dict):
        return empty()
    d.setdefault("tokens", [])
    d.setdefault("acted", {})
    return d


def save(data: dict, path: Path | None = None) -> None:
    """The file replaced in one step (root:root 600, in a folder root:root 700)."""
    p = STORE if path is None else path
    p.parent.mkdir(parents=True, exist_ok=True)
    if os.geteuid() == 0:
        os.chown(p.parent, 0, 0)
    os.chmod(p.parent, 0o700)
    fd, tmp = tempfile.mkstemp(dir=p.parent, prefix=f".{p.name}.")
    try:
        os.fchmod(fd, 0o600)
        if os.geteuid() == 0:
            os.fchown(fd, 0, 0)
        with os.fdopen(fd, "w") as fh:
            json.dump(data, fh, indent=1, sort_keys=True)
        os.replace(tmp, p)
    except BaseException:
        Path(tmp).unlink(missing_ok=True)
        raise


# ------------------------------------------------------------------ what people see
def public(t: dict) -> dict:
    """A token as its person sees it: never its hash."""
    return {"id": t["id"], "name": t["name"], "scopes": list(t["scopes"]), "created": t["created"],
            "expires": t["expires"], "last_used": t.get("last_used", 0)}


def mine(data: dict, account: str, now: float | None = None) -> list[dict]:
    """Their tokens, newest first, expired ones included (marked by their expiry)."""
    return [public(t) for t in sorted((t for t in data["tokens"] if t["account"] == account),
                                      key=lambda t: -t["created"])]


def acted(data: dict, account: str) -> list[dict]:
    return list(data["acted"].get(account) or [])


# ------------------------------------------------------------------ changes
def clean_scopes(scopes, is_admin: bool) -> list[str]:
    if not isinstance(scopes, list) or not scopes or not all(isinstance(s, str) for s in scopes):
        raise Refusal("bad_request", "Choose at least one scope: read, control or agents.")
    unknown = sorted(set(scopes) - set(SCOPES))
    if unknown:
        raise Refusal("bad_request", f"Unknown scope {unknown[0]!r}: the scopes are {', '.join(SCOPES)}.")
    if set(scopes) & ADMIN_SCOPES and not is_admin:
        raise Refusal("forbidden", "Only an admin's token can have the admin scope.")
    return [s for s in SCOPES if s in scopes]


def create(data: dict, login: str, account: str, is_admin: bool, name, scopes, days,
           now: float | None = None) -> tuple[str, dict]:
    """A token for this person: (the token, shown once; its record). Checked first."""
    now = int(time.time() if now is None else now)
    name = (name or "").strip() if isinstance(name, str) else ""
    if not NAME_RE.fullmatch(name):
        raise Refusal("bad_request", "Give the token a name of 1 to 60 characters (where it is used, for example).")
    if any(t["account"] == account and t["name"].lower() == name.lower() for t in data["tokens"]):
        raise Refusal("conflict", f"You have a token named {name!r} already. Choose another name.")
    scopes = clean_scopes(scopes, is_admin)
    if days is None:
        days = DEFAULT_DAYS
    if isinstance(days, bool) or not isinstance(days, int) or not 1 <= days <= MAX_DAYS:
        raise Refusal("bad_request", f"The expiry is 1 to {MAX_DAYS} days.")
    if sum(1 for t in data["tokens"] if t["account"] == account) >= MAX_TOKENS:
        raise Refusal("conflict", f"You have {MAX_TOKENS} tokens, the most one person can have. "
                                  "Revoke one you don't use, then make this one.")
    token = new_token()
    rec = {"id": secrets.token_hex(6), "hash": hash_token(token), "login": login, "account": account,
           "name": name, "scopes": scopes, "created": now, "expires": now + days * 86400, "last_used": 0}
    data["tokens"].append(rec)
    return token, rec


def revoke(data: dict, account: str, tid) -> dict:
    """One of their tokens out of the file: its record."""
    for t in data["tokens"]:
        if t["account"] == account and t["id"] == tid:
            data["tokens"].remove(t)
            return t
    raise Refusal("not_found", "That token isn't there: it was revoked already.")


def forget_person(data: dict, account: str) -> list[dict]:
    """A revoked person: every token of theirs out of the file."""
    gone = [t for t in data["tokens"] if t["account"] == account]
    data["tokens"] = [t for t in data["tokens"] if t["account"] != account]
    return gone


def note_acted(data: dict, account: str, by: str, what: str, token: str, now: float | None = None) -> None:
    entry = {"by": by, "at": int(time.time() if now is None else now), "what": what[:200], "token": token}
    data["acted"][account] = [entry, *(data["acted"].get(account) or [])][:ACTED_KEEP]


# ------------------------------------------------------------------ the check
def _person(people, key: str):
    """An entry of the user list by login or account name (users.User or a dict with the same
    names), or None."""
    key = (key or "").strip().lower()
    for u in people:
        g = (lambda k: u.get(k, "")) if isinstance(u, dict) else (lambda k: getattr(u, k, ""))
        if key and key in (str(g("login")).lower(), str(g("unix"))):
            return {"login": g("login"), "unix": g("unix"), "role": g("role") or "member",
                    "status": g("status") or "invited"}
    return None


def check(data: dict, token, people, act_as: str = "", now: float | None = None,
          account_exists=lambda unix: True) -> tuple[dict, dict]:
    """Whose token this is, and who the call runs as: ({login, account, role, token: {id, name,
    scopes, expires}, acting_as?: {login, account, role}}, the token's record). Refusal when
    the token or Act-As is refused."""
    now = time.time() if now is None else now
    if not isinstance(token, str) or not TOKEN_RE.fullmatch(token):
        raise Refusal("unauthorized", "That isn't a Tiny Guy API token (they start with tg_). "
                                      "Make one in Settings → Personal → API tokens.")
    h = hash_token(token)
    rec = next((t for t in data["tokens"] if secrets.compare_digest(t["hash"], h)), None)
    if rec is None:
        raise Refusal("unauthorized", "This API token isn't valid: it was revoked, or never made here.")
    if rec["expires"] <= now:
        raise Refusal("unauthorized", f"This API token ({rec['name']}) expired. Make a new one in "
                                      "Settings → Personal → API tokens.")
    owner = _person(people, rec["login"])
    if owner is None or owner["status"] != "active" or owner["unix"] != rec["account"]:
        raise Refusal("unauthorized", "This API token's person isn't active on this machine.")
    out = {"login": owner["login"], "account": owner["unix"], "role": owner["role"],
           "token": {"id": rec["id"], "name": rec["name"], "scopes": list(rec["scopes"]), "expires": rec["expires"]}}
    act_as = (act_as or "").strip()
    if act_as:
        if owner["role"] != "admin":
            raise Refusal("forbidden", "Only an admin's token can act as someone (Act-As).")
        t = _person(people, act_as)
        if t is None:
            raise Refusal("forbidden", f"Nobody on this machine's user list is {act_as!r}.")
        if t["login"].lower() != owner["login"].lower():
            if t["role"] == "admin":
                raise Refusal("forbidden", f"{t['login']} is an admin. Admins can't act as another admin.")
            if t["status"] == "revoked":
                raise Refusal("forbidden", f"{t['login']} is revoked.")
            if t["status"] != "active" or not account_exists(t["unix"]):
                raise Refusal("forbidden", f"{t['login']} has no account here yet (invited, not set up).")
            out["acting_as"] = {"login": t["login"], "account": t["unix"], "role": t["role"]}
    return out, rec


def touch(rec: dict, now: float | None = None) -> bool:
    """last_used = now, when the one kept is older than LAST_USED_EVERY: True when it changed."""
    now = int(time.time() if now is None else now)
    if now - int(rec.get("last_used") or 0) < LAST_USED_EVERY:
        return False
    rec["last_used"] = now
    return True
