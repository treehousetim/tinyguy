"""SSH for people, with keys only: the keys each person adds on Settings → Personal → SSH keys,
the machine-wide switch on Settings → Machine, and the sshd drop-in that lets people in.

Who may log in over SSH:
  - the machine account and root, always, with their own ~/.ssh/authorized_keys
    (setup/base.sh's 20-hardening-extra.conf: AllowUsers <admin> root; this module never
    changes it);
  - while an admin has turned "SSH for people" on: each active person with at least one key.

Files (each written only by the account helper, as root):
  KEYS_DIR/<account>   /etc/tinyguy/ssh/<account>: that person's keys, root:root 644, in a
                       folder root:root 755. One key a line, each after a "# added <epoch>"
                       line. sshd reads this file for them, and never their own
                       ~/.ssh/authorized_keys, so the dashboard is the only way a key gets in,
                       and removing a key (or revoking the person) takes it out.
  SETTINGS             /var/lib/tinyguy/ssh.json (root, 644): {"people": bool, changed_by,
                       changed_at}. No file is off. It isn't config.toml, so turning SSH for
                       people on never gives config.toml a key the release before doesn't know.
  PEOPLE_CONF          /etc/ssh/sshd_config.d/30-tinyguy-people.conf: written while someone is
                       let in, deleted when nobody is. setup/base.sh doesn't write it. It names
                       the people twice: AllowUsers (sshd adds every AllowUsers line together,
                       so the base file's admin and root stay listed), and a Match block for
                       them alone that sets their key file and refuses every login method but
                       a key. The machine account and root don't match it, so their settings
                       are the ones they had.

Key rules (parse): one line, "<type> <base64> [comment]", nothing in front of the type (no
options such as command= or from=). The types are the plain key types sshd accepts on this
machine (setup/files/ssh/05-no-rsa.conf, PubkeyAcceptedAlgorithms, without certificates):
ssh-ed25519, ecdsa-sha2-nistp256 / 384 / 521, sk-ssh-ed25519@openssh.com and
sk-ecdsa-sha2-nistp256@openssh.com. RSA and DSA are refused (the machine retired its RSA host
key; 05-no-rsa.conf). The base64 must decode to a well-formed key of the type the line names.
A key is the same key whatever its comment: the SHA-256 fingerprint of its key data decides.
"""

from __future__ import annotations

import base64
import binascii
import hashlib
import json
import os
import re
import struct
import subprocess
import tempfile
from dataclasses import asdict, dataclass
from pathlib import Path

KEYS_DIR = Path(os.environ.get("TINYGUY_SSH_KEYS", "/etc/tinyguy/ssh"))
SETTINGS = Path(os.environ.get("TINYGUY_SSH", "/var/lib/tinyguy/ssh.json"))
PEOPLE_CONF = Path(os.environ.get("TINYGUY_SSH_PEOPLE_CONF", "/etc/ssh/sshd_config.d/30-tinyguy-people.conf"))

MAX_KEYS = 20              # a person's keys
MAX_INPUT = 8192           # the pasted text
MAX_COMMENT = 100

# The plain key types, each with its curve (ecdsa) and whether it is a security key's (sk-).
TYPES = {
    "ssh-ed25519": ("", False),
    "ecdsa-sha2-nistp256": ("nistp256", False),
    "ecdsa-sha2-nistp384": ("nistp384", False),
    "ecdsa-sha2-nistp521": ("nistp521", False),
    "sk-ssh-ed25519@openssh.com": ("", True),
    "sk-ecdsa-sha2-nistp256@openssh.com": ("nistp256", True),
}
# An uncompressed EC point (0x04, X, Y) on each curve.
POINT_SIZE = {"nistp256": 65, "nistp384": 97, "nistp521": 133}

# The options an authorized_keys line can start with (sshd(8), AUTHORIZED_KEYS FILE FORMAT).
OPTIONS = {"agent-forwarding", "cert-authority", "command", "environment", "expiry-time", "from",
           "no-agent-forwarding", "no-port-forwarding", "no-pty", "no-user-rc", "no-x11-forwarding",
           "no-touch-required", "permitlisten", "permitopen", "port-forwarding", "principals", "pty",
           "restrict", "tunnel", "user-rc", "verify-required", "x11-forwarding"}
OPTION_RE = re.compile(r"^([A-Za-z-]+)(=|,|$)")


class KeyError_(ValueError):
    """A pasted text that isn't a key this machine accepts; the message says what to paste."""


HOW = "Paste one public key: the contents of the file that ends in .pub, one line that starts with ssh-ed25519, ecdsa-sha2- or sk-."


@dataclass(frozen=True)
class Key:
    type: str
    data: str                  # the base64 key data, as sshd reads it
    comment: str = ""
    added: int = 0

    @property
    def fingerprint(self) -> str:
        return fingerprint(self.data)

    @property
    def id(self) -> str:
        """The fingerprint without "SHA256:": the key's id on the page and in requests."""
        return self.fingerprint.split(":", 1)[1]

    @property
    def line(self) -> str:
        return f"{self.type} {self.data}" + (f" {self.comment}" if self.comment else "")

    def public(self) -> dict:
        return {"id": self.id, "type": self.type, "comment": self.comment, "fingerprint": self.fingerprint,
                "added": self.added}


def fingerprint(data: str) -> str:
    """ssh-keygen -l's SHA256 fingerprint of a key's base64 data."""
    digest = hashlib.sha256(base64.b64decode(data)).digest()
    return "SHA256:" + base64.b64encode(digest).decode().rstrip("=")


def clean_comment(text: str) -> str:
    """A key's comment: printable characters, runs of spaces made one, at most MAX_COMMENT."""
    kept = "".join(ch if ch.isprintable() and not 0xD800 <= ord(ch) <= 0xDFFF else " " for ch in text)
    return " ".join(kept.split())[:MAX_COMMENT].strip()


def _strings(blob: bytes) -> list[bytes]:
    """The SSH wire format's strings (a 4-byte length, then that many bytes), all of the blob."""
    out, i = [], 0
    while i < len(blob):
        if i + 4 > len(blob):
            raise ValueError("short")
        (n,) = struct.unpack(">I", blob[i:i + 4])
        i += 4
        if n > len(blob) - i:
            raise ValueError("short")
        out.append(blob[i:i + n])
        i += n
    return out


def _check_blob(ktype: str, blob: bytes) -> None:
    """The key data is a well-formed key of <ktype>; else ValueError."""
    parts = _strings(blob)
    curve, sk = TYPES[ktype]
    if not parts or parts[0] != ktype.encode():
        raise ValueError("its data is of another type")
    want = 2 + bool(curve) + sk
    if len(parts) != want:
        raise ValueError("wrong number of fields")
    if curve:
        if parts[1] != curve.encode() or len(parts[2]) != POINT_SIZE[curve] or parts[2][0] != 4:
            raise ValueError("bad point")
    elif len(parts[1]) != 32:
        raise ValueError("bad ed25519 key")
    if sk:
        app = parts[-1]
        if not 1 <= len(app) <= 256 or not all(0x20 < b < 0x7f for b in app):
            raise ValueError("bad application")


def parse(text: str, added: int = 0) -> Key:
    """The key in a pasted text, or KeyError_ with what was wrong and what to paste instead."""
    if not isinstance(text, str):
        raise KeyError_(HOW)
    if len(text) > MAX_INPUT:
        raise KeyError_(f"That is too long for a public key. {HOW}")
    s = text.strip()
    if not s:
        raise KeyError_(HOW)
    if "PRIVATE KEY" in s or s.startswith("-----BEGIN") or "PuTTY-User-Key-File" in s:
        raise KeyError_("That is a private key. It must stay on your device, and it was shown here, so "
                        "don't use it: make a new key (Make a key, below) and paste its public key, the file "
                        "that ends in .pub.")
    if s.startswith("---- BEGIN SSH2 PUBLIC KEY"):
        raise KeyError_("That is a public key in PuTTY's format. In PuTTYgen, copy the text in the box \"Public key "
                        "for pasting into OpenSSH authorized_keys file\" instead: one line that starts with "
                        "ssh-ed25519.")
    lines = [x for x in s.splitlines() if x.strip()]
    if len(lines) > 1:
        raise KeyError_("That is more than one line. Paste one key at a time: one line from the .pub file, "
                        "starting with its type (ssh-ed25519 …). If the line was split when you copied it, "
                        "copy it again from the file.")
    words = s.split(None, 2)
    first = words[0]
    if first in TYPES:
        if len(words) < 2:
            raise KeyError_(f"That is only the key's type, without the key. {HOW}")
        data, comment = words[1], words[2] if len(words) > 2 else ""
        try:
            blob = base64.b64decode(data, validate=True)
            _check_blob(first, blob)
        except (binascii.Error, ValueError):
            raise KeyError_("That key is incomplete or was changed. Copy the whole line from the .pub file "
                            "again.") from None
        return Key(first, base64.b64encode(blob).decode(), clean_comment(comment), added)
    if first in ("ssh-rsa", "rsa-sha2-256", "rsa-sha2-512") or first.startswith("ssh-rsa-cert"):
        raise KeyError_("RSA keys aren't accepted on this machine. Make an Ed25519 key (Make a key, below) "
                        "and paste its .pub file.")
    if first == "ssh-dss" or first.startswith("ssh-dss-cert"):
        raise KeyError_("DSA keys aren't accepted on this machine. Make an Ed25519 key (Make a key, below) "
                        "and paste its .pub file.")
    if "-cert-v01@openssh.com" in first:
        raise KeyError_("That is an SSH certificate. Paste the public key itself: the .pub file without "
                        "-cert in its name.")
    m = OPTION_RE.match(first)
    if m and m[1].lower() in OPTIONS:
        raise KeyError_("Paste the key alone, starting with its type (ssh-ed25519 …). Options in front of "
                        "the key, such as command= or from=, aren't accepted.")
    raise KeyError_(f"That isn't an SSH public key. {HOW}")


# ---------------------------------------------------------------- a person's key file
HEADER = ("# SSH keys for {account}: written by Tiny Guy's account helper from Settings → Personal → SSH keys.\n"
          "# sshd reads this file for {account} (30-tinyguy-people.conf). Changes made here are overwritten.\n")
ADDED_RE = re.compile(r"^#\s*added\s+(\d{1,12})\s*$")


def keys_file(account: str, base: Path | None = None) -> Path:
    return (KEYS_DIR if base is None else base) / account


def read_keys(account: str, base: Path | None = None) -> list[Key]:
    """A person's keys, in the order added; [] when they have none. A line that isn't a key
    this machine accepts is skipped."""
    try:
        text = keys_file(account, base).read_text()
    except (FileNotFoundError, NotADirectoryError):
        return []
    out, added = [], 0
    for raw in text.splitlines():
        line = raw.strip()
        m = ADDED_RE.match(line)
        if m:
            added = int(m[1])
            continue
        if not line or line.startswith("#"):
            continue
        try:
            out.append(parse(line, added))
        except KeyError_:
            pass
        added = 0
    return out


def render_keys(account: str, keys: list[Key]) -> str:
    return HEADER.format(account=account) + "".join(f"# added {k.added}\n{k.line}\n" for k in keys)


def _replace(path: Path, text: str, mode: int) -> None:
    """<path> replaced in one step (a temporary file beside it, renamed), root's when run as root."""
    fd, tmp = tempfile.mkstemp(dir=path.parent, prefix=f".{path.name}.")
    try:
        os.fchmod(fd, mode)
        if os.geteuid() == 0:
            os.fchown(fd, 0, 0)
        with os.fdopen(fd, "w") as fh:
            fh.write(text)
        os.replace(tmp, path)
    except BaseException:
        Path(tmp).unlink(missing_ok=True)
        raise


def prepare_dir(base: Path | None = None) -> Path:
    """The keys folder: root:root 755 (sshd refuses a key file in a folder others can write)."""
    d = KEYS_DIR if base is None else base
    d.mkdir(parents=True, exist_ok=True)
    if os.geteuid() == 0:
        os.chown(d, 0, 0)
    os.chmod(d, 0o755)
    return d


def write_keys(account: str, keys: list[Key], base: Path | None = None) -> None:
    """Their key file (root:root 644), or none when they have no keys."""
    f = keys_file(account, base)
    if not keys:
        f.unlink(missing_ok=True)
        return
    prepare_dir(base)
    _replace(f, render_keys(account, keys), 0o644)


def accounts_with_keys(base: Path | None = None) -> list[str]:
    d = KEYS_DIR if base is None else base
    try:
        names = sorted(p.name for p in d.iterdir() if p.is_file() and not p.name.startswith("."))
    except FileNotFoundError:
        return []
    return [n for n in names if read_keys(n, base)]


def owner_of(key: Key, base: Path | None = None) -> str:
    """The account that has this key already, or ""."""
    for account in accounts_with_keys(base):
        if any(k.data == key.data for k in read_keys(account, base)):
            return account
    return ""


# ---------------------------------------------------------------- the switch
@dataclass(frozen=True)
class Settings:
    people: bool = False
    changed_by: str = ""
    changed_at: int = 0


def read_settings(path: Path | None = None) -> Settings:
    """SSH for people: off when there is no file or it can't be read."""
    try:
        d = json.loads((SETTINGS if path is None else path).read_text())
    except (OSError, ValueError):
        return Settings()
    if not isinstance(d, dict):
        return Settings()
    at = d.get("changed_at", 0)
    return Settings(people=d.get("people") is True, changed_by=str(d.get("changed_by", ""))[:200],
                    changed_at=at if isinstance(at, int) and not isinstance(at, bool) and at >= 0 else 0)


def write_settings(s: Settings, path: Path | None = None) -> None:
    f = SETTINGS if path is None else path
    f.parent.mkdir(parents=True, exist_ok=True)
    _replace(f, json.dumps({"version": 1, **asdict(s)}, indent=1, sort_keys=True) + "\n", 0o644)


# ---------------------------------------------------------------- sshd
def people_conf(accounts: list[str], base: Path | None = None) -> str:
    """30-tinyguy-people.conf for these accounts (at least one)."""
    names = ",".join(accounts)
    d = KEYS_DIR if base is None else base
    return ("# SSH for people (Settings → Machine): written by Tiny Guy's account helper; setup/base.sh doesn't\n"
            "# change it. Changes made here are overwritten. The people listed log in only with the keys in\n"
            f"# {d}/<account>, written from Settings → Personal → SSH keys.\n"
            f"AllowUsers {' '.join(accounts)}\n"
            f"Match User {names}\n"
            f"  AuthorizedKeysFile {d}/%u\n"
            "  AuthorizedKeysCommand none\n"
            "  AuthorizedPrincipalsFile none\n"
            "  AuthenticationMethods publickey\n"
            "  PubkeyAuthentication yes\n"
            "  PasswordAuthentication no\n"
            "  KbdInteractiveAuthentication no\n"
            "  HostbasedAuthentication no\n"
            # -L only: -R would let them open ports on the machine's own addresses, and Unix
            # socket forwarding and tunnels give nothing their terminal needs.
            "  AllowTcpForwarding local\n"
            "  AllowStreamLocalForwarding no\n"
            "  PermitTunnel no\n"
            "Match all\n")


# sshd's settings for a person (sshd -T -C user=<them>) that 30-tinyguy-people.conf sets, as
# sshd -T prints them ({d}: the keys folder).
PERSON_SETTINGS = {"authorizedkeysfile": "{d}/%u", "authorizedkeyscommand": "none",
                   "authorizedprincipalsfile": "none", "authenticationmethods": "publickey",
                   "pubkeyauthentication": "yes", "passwordauthentication": "no",
                   "kbdinteractiveauthentication": "no", "hostbasedauthentication": "no",
                   "trustedusercakeys": "none", "allowtcpforwarding": "local",
                   "allowstreamlocalforwarding": "no", "permittunnel": "no"}


def person_problems(eff: dict[str, list[str]], base: Path | None = None) -> list[str]:
    """What, in sshd's settings for a person (sshd -T -C user=<them>), differs from what
    30-tinyguy-people.conf sets: anything that would let them in other than with a key from
    their key file, or forward more than -L."""
    d = KEYS_DIR if base is None else base
    want = {k: v.format(d=d) for k, v in PERSON_SETTINGS.items()}
    return [f"{k} is {' '.join(eff.get(k, ['(unset)']))}" for k, v in want.items() if eff.get(k) != [v]]


def parse_effective(text: str) -> dict[str, list[str]]:
    """sshd -T's output: each keyword (lower case) with its value; a keyword listed on several
    lines (allowusers) gets their words together."""
    out: dict[str, list[str]] = {}
    for line in text.splitlines():
        k, _, v = line.strip().partition(" ")
        if not k:
            continue
        if k in ("allowusers", "allowgroups", "denyusers", "denygroups"):
            out.setdefault(k, []).extend(v.split())
        else:
            out[k] = [v]
    return out


class Sshd:
    """The machine's sshd, as the account helper uses it (tests: a fake one)."""

    def test(self) -> str:
        """"" when sshd -t accepts the settings; else what it said."""
        r = subprocess.run(["sshd", "-t"], capture_output=True, text=True, timeout=30, check=False)
        return "" if r.returncode == 0 else (r.stderr or r.stdout).strip()[-500:] or f"sshd -t exited {r.returncode}"

    def effective(self, user: str) -> dict[str, list[str]]:
        r = subprocess.run(["sshd", "-T", "-C", f"user={user}"], capture_output=True, text=True, timeout=30,
                           check=False)
        if r.returncode != 0:
            raise OSError((r.stderr or r.stdout).strip()[-500:] or f"sshd -T exited {r.returncode}")
        return parse_effective(r.stdout)

    def reload(self) -> None:
        subprocess.run(["systemctl", "reload-or-restart", "ssh"], capture_output=True, timeout=60, check=False)


class SshdError(Exception):
    """The sshd settings written failed a check; the previous ones were put back."""


def apply(accounts: list[str], admin: str, sshd: Sshd, conf: Path | None = None,
          base: Path | None = None) -> bool:
    """30-tinyguy-people.conf for <accounts> (none: the file deleted), checked, then sshd
    reloaded. Checked: sshd -t; with people listed, every account sshd's own AllowUsers lets in
    is still let in (sshd needs one: an AllowUsers line with only people would shut everyone
    else out), and each person's settings let them in with a key from their key file only. A failed check puts
    the previous file back and raises SshdError. Returns whether the file changed."""
    f = PEOPLE_CONF if conf is None else conf
    want = people_conf(accounts, base) if accounts else None
    try:
        before = f.read_text()
    except FileNotFoundError:
        before = None
    if want == before:
        return False
    # Who sshd lets in without this file: AllowUsers lines add up, so each of them must still be
    # let in afterwards. (The machine account may not be one of them on a machine whose SSH
    # settings were written by hand; it couldn't log in before, and it isn't shut out now.)
    people_before = set(current(f))
    others = [u for u in sshd.effective("root").get("allowusers", []) if u not in people_before] if accounts else []
    if want is None:
        f.unlink()
    else:
        f.parent.mkdir(parents=True, exist_ok=True)
        _replace(f, want, 0o644)
    try:
        said = sshd.test()
        if said:
            raise SshdError(f"sshd -t refused the settings: {said}")
        if accounts:
            if not others:
                raise SshdError("sshd has no AllowUsers line of its own, so a list of people would shut out "
                                f"everyone else ({admin}, root): setup/base.sh writes one in 20-hardening-extra.conf")
            allowed = sshd.effective("root").get("allowusers", [])
            lost = [u for u in others if u not in allowed]
            if lost:
                raise SshdError(f"sshd would stop letting in {', '.join(lost)}")
            for a in accounts:
                bad = person_problems(sshd.effective(a), base)
                if bad:
                    raise SshdError(f"sshd's settings for {a} aren't the ones 30-tinyguy-people.conf sets ({'; '.join(bad)}); "
                                    "another file in /etc/ssh/sshd_config.d sets them first")
    except (SshdError, OSError, subprocess.SubprocessError) as e:
        if before is None:
            f.unlink(missing_ok=True)
        else:
            _replace(f, before, 0o644)
        raise SshdError(str(e)) from None
    sshd.reload()
    return True


def current(conf: Path | None = None) -> list[str]:
    """The accounts 30-tinyguy-people.conf lets in."""
    try:
        text = (PEOPLE_CONF if conf is None else conf).read_text()
    except FileNotFoundError:
        return []
    for line in text.splitlines():
        if line.startswith("AllowUsers "):
            return line.split()[1:]
    return []
