"""SSH for people, with keys only (lib/tinyguy/sshkeys.py and the account helper's ssh_*
operations): the key rules and their refusals, the key files, the sshd drop-in and its checks
(with a stand-in sshd), the switch, a key two people can't share, revoking, and the dashboard's
endpoints. tests/container/ssh.sh runs it with a real sshd.

Run: python3 -m unittest discover -s tests
"""

import base64
import json
import os
import shutil
import struct
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "dashboard"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401

from tinyguy import config as cfg  # noqa: E402
from tinyguy import provision  # noqa: E402
from tinyguy import sshkeys  # noqa: E402
from tinyguy import users as usr  # noqa: E402


def s(b: bytes) -> bytes:
    return struct.pack(">I", len(b)) + b


def blob(ktype: str, seed: int = 1) -> bytes:
    """A well-formed key of <ktype> (made-up key material)."""
    curve, sk = sshkeys.TYPES.get(ktype, ("", False))
    if ktype == "ssh-rsa":
        return s(b"ssh-rsa") + s(b"\x01\x00\x01") + s(bytes([0]) + bytes([seed]) * 256)
    parts = [s(ktype.encode())]
    if curve:
        parts += [s(curve.encode()), s(b"\x04" + bytes([seed]) * (sshkeys.POINT_SIZE[curve] - 1))]
    else:
        parts.append(s(bytes([seed]) * 32))
    if sk:
        parts.append(s(b"ssh:"))
    return b"".join(parts)


def line(ktype: str = "ssh-ed25519", seed: int = 1, comment: str = "pat@laptop") -> str:
    return f"{ktype} {base64.b64encode(blob(ktype, seed)).decode()}" + (f" {comment}" if comment else "")


class ParseTests(unittest.TestCase):
    def test_the_accepted_types(self):
        for t in sshkeys.TYPES:
            k = sshkeys.parse(line(t, 3, "a key"))
            self.assertEqual((k.type, k.comment), (t, "a key"))
            self.assertTrue(k.fingerprint.startswith("SHA256:"))
            self.assertEqual(k.id, k.fingerprint[7:])
            self.assertEqual(k.line, line(t, 3, "a key"))

    def test_spaces_line_ends_and_comments(self):
        k = sshkeys.parse("  " + line(comment="") + "\r\n")
        self.assertEqual(k.comment, "")
        k = sshkeys.parse(line(comment="pat  on\tthe\x07 laptop ") + "\n")
        self.assertEqual(k.comment, "pat on the laptop")
        self.assertEqual(len(sshkeys.parse(line(comment="x" * 500)).comment), sshkeys.MAX_COMMENT)

    def test_the_fingerprint_is_ssh_keygens(self):
        keygen = shutil.which("ssh-keygen")
        if not keygen:
            self.skipTest("no ssh-keygen")
        with tempfile.TemporaryDirectory() as d:
            f = Path(d) / "k"
            subprocess.run([keygen, "-q", "-t", "ed25519", "-N", "", "-C", "me@phone", "-f", str(f)], check=True)
            want = subprocess.run([keygen, "-lf", f"{f}.pub"], capture_output=True, text=True, check=True).stdout.split()[1]
            k = sshkeys.parse(Path(f"{f}.pub").read_text())
            self.assertEqual(k.fingerprint, want)
            self.assertEqual(k.comment, "me@phone")
            # what ssh-keygen makes from a private key is refused, with what to do
            with self.assertRaises(sshkeys.KeyError_) as e:
                sshkeys.parse(f.read_text())
            self.assertIn("make a new key", str(e.exception))

    def refused(self, text: str, *words: str) -> str:
        with self.assertRaises(sshkeys.KeyError_) as e:
            sshkeys.parse(text)
        msg = str(e.exception)
        for w in words:
            self.assertIn(w, msg)
        return msg

    def test_refusals_say_what_was_wrong_and_what_to_paste(self):
        self.refused(line("ssh-rsa"), "RSA", "Ed25519", ".pub")
        self.refused("ssh-dss AAAAB3NzaC1kc3MAAACBAP1 x", "DSA")
        self.refused(f"ssh-ed25519-cert-v01@openssh.com {base64.b64encode(b'x' * 40).decode()}", "certificate")
        for opts in ('command="/bin/date"', 'from="10.0.0.1"', "restrict", "no-pty,no-port-forwarding",
                     'environment="A=b"', "cert-authority"):
            self.refused(f"{opts} {line()}", "Options in front of the key", "ssh-ed25519")
        self.refused('command="echo hi" ' + line(), "Options")
        self.refused(line(seed=1) + "\n" + line(seed=2), "more than one line", "one key at a time")
        self.refused("-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----\n",
                     "private key", "make a new key", ".pub")
        self.refused("-----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY-----", "private key")
        self.refused("PuTTY-User-Key-File-3: ssh-ed25519\nEncryption: none", "private key")
        self.refused('---- BEGIN SSH2 PUBLIC KEY ----\nComment: "x"\nAAAAC3Nza\n---- END SSH2 PUBLIC KEY ----',
                     "PuTTY", "authorized_keys")
        for junk in ("hello", "hello world ssh-ed25519", "github_pat_11ABCDEFG", "{}", "AAAAC3NzaC1lZDI1NTE5AAAAI"):
            self.refused(junk, "isn't an SSH public key", ".pub")
        self.refused("", "Paste one public key")
        self.refused("   \n ", "Paste one public key")
        self.refused("ssh-ed25519", "only the key's type")
        self.refused("x" * (sshkeys.MAX_INPUT + 1), "too long")

    def test_damaged_key_data_is_refused(self):
        good = blob("ssh-ed25519")
        b64 = lambda b: base64.b64encode(b).decode()  # noqa: E731
        sk = "sk-ssh-ed25519@openssh.com"
        bad = [
            ("ssh-ed25519", "!!notbase64!!"),
            ("ssh-ed25519", b64(good[:-3])),                                   # cut short
            ("ssh-ed25519", b64(good + s(b"extra"))),                          # a field too many
            ("ssh-ed25519", b64(blob("ecdsa-sha2-nistp256"))),                 # another type's data
            ("ssh-ed25519", b64(s(b"ssh-ed25519") + s(b"\x01" * 31))),
            ("ecdsa-sha2-nistp256", b64(s(b"ecdsa-sha2-nistp256") + s(b"nistp384") + s(b"\x04" + b"\x01" * 64))),
            ("ecdsa-sha2-nistp256", b64(s(b"ecdsa-sha2-nistp256") + s(b"nistp256") + s(b"\x02" + b"\x01" * 64))),
            (sk, b64(s(sk.encode()) + s(b"\x01" * 32) + s(b""))),               # no application
            (sk, b64(s(sk.encode()) + s(b"\x01" * 32))),
        ]
        for ktype, data in bad:
            with self.subTest(ktype=ktype, data=data[:24]):
                with self.assertRaises(sshkeys.KeyError_) as e:
                    sshkeys.parse(f"{ktype} {data} x")
                self.assertIn("incomplete or was changed", str(e.exception))

    def test_a_key_is_the_same_whatever_its_comment(self):
        a, b = sshkeys.parse(line(comment="one")), sshkeys.parse(line(comment="two"))
        self.assertEqual(a.id, b.id)
        self.assertNotEqual(a.id, sshkeys.parse(line(seed=2)).id)


class FileTests(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.base = Path(self.d.name) / "ssh"

    def tearDown(self):
        self.d.cleanup()

    def test_a_key_file(self):
        keys = [sshkeys.parse(line(seed=1, comment="laptop"), 1_800_000_000),
                sshkeys.parse(line("sk-ssh-ed25519@openssh.com", 2, comment="yubikey"), 1_800_000_100)]
        sshkeys.write_keys("pat", keys, self.base)
        f = self.base / "pat"
        self.assertEqual(f.stat().st_mode & 0o777, 0o644)
        self.assertEqual(self.base.stat().st_mode & 0o777, 0o755)
        text = f.read_text()
        self.assertTrue(text.startswith("# SSH keys for pat: written by Tiny Guy's account helper"))
        self.assertIn(f"# added 1800000000\n{keys[0].line}\n# added 1800000100\n{keys[1].line}\n", text)
        self.assertEqual(sshkeys.read_keys("pat", self.base), keys)
        self.assertEqual(sshkeys.accounts_with_keys(self.base), ["pat"])
        self.assertEqual(sshkeys.owner_of(sshkeys.parse(line(seed=1, comment="")), self.base), "pat")
        self.assertEqual(sshkeys.owner_of(sshkeys.parse(line(seed=9)), self.base), "")
        # a line sshd would read with options, or that isn't a key, isn't one of theirs
        f.write_text(text + 'command="x" ' + line(seed=7) + "\nnonsense\n")
        self.assertEqual(len(sshkeys.read_keys("pat", self.base)), 2)
        sshkeys.write_keys("pat", [], self.base)
        self.assertFalse(f.exists())
        self.assertEqual(sshkeys.read_keys("pat", self.base), [])
        self.assertEqual(sshkeys.accounts_with_keys(self.base), [])

    def test_the_switch(self):
        f = Path(self.d.name) / "ssh.json"
        self.assertFalse(sshkeys.read_settings(f).people)          # no file: off (an upgraded machine)
        sshkeys.write_settings(sshkeys.Settings(people=True, changed_by="alice@example.com", changed_at=5), f)
        self.assertEqual(sshkeys.read_settings(f), sshkeys.Settings(True, "alice@example.com", 5))
        self.assertEqual(f.stat().st_mode & 0o777, 0o644)
        f.write_text('{"people": "yes"}')
        self.assertFalse(sshkeys.read_settings(f).people)
        f.write_text("not json")
        self.assertFalse(sshkeys.read_settings(f).people)


class FakeSshd:
    """sshd -t and sshd -T -C user=<x> as a real sshd would answer them for the files given:
    the base file's AllowUsers (admin, root) and, when the people file is there, its lines."""

    def __init__(self, conf: Path, base: Path, admin: str = "tinyguy"):
        self.conf, self.base, self.admin = conf, base, admin
        self.refuse, self.base_allow, self.override = "", [admin, "root"], {}
        self.reloads, self.tested = 0, []

    def test(self) -> str:
        self.tested.append(self.conf.read_text() if self.conf.exists() else None)
        return self.refuse

    def effective(self, user: str) -> dict:
        allow = list(self.base_allow)
        eff = {"authorizedkeysfile": [".ssh/authorized_keys .ssh/authorized_keys2"], "passwordauthentication": ["no"],
               "kbdinteractiveauthentication": ["no"], "authorizedkeyscommand": ["none"],
               "authorizedprincipalsfile": ["none"], "hostbasedauthentication": ["no"], "pubkeyauthentication": ["yes"],
               "authenticationmethods": ["any"], "trustedusercakeys": ["none"], "allowtcpforwarding": ["yes"],
               "allowstreamlocalforwarding": ["yes"], "permittunnel": ["no"]}
        people = sshkeys.current(self.conf)
        allow += people
        if user in people:
            eff.update({k: [v.format(d=self.base)] for k, v in sshkeys.PERSON_SETTINGS.items()})
            eff.update(self.override)
        eff["allowusers"] = allow
        return eff

    def reload(self):
        self.reloads += 1


class ApplyTests(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        root = Path(self.d.name)
        self.conf, self.base = root / "sshd_config.d" / "30-tinyguy-people.conf", root / "keys"
        self.sshd = FakeSshd(self.conf, self.base)

    def tearDown(self):
        self.d.cleanup()

    def apply(self, accounts):
        return sshkeys.apply(accounts, "tinyguy", self.sshd, self.conf, self.base)

    def test_the_file(self):
        self.assertEqual(sshkeys.people_conf(["alice", "pat"], Path("/etc/tinyguy/ssh")), (
            "# SSH for people (Settings → Machine): written by Tiny Guy's account helper; setup/base.sh doesn't\n"
            "# change it. Changes made here are overwritten. The people listed log in only with the keys in\n"
            "# /etc/tinyguy/ssh/<account>, written from Settings → Personal → SSH keys.\n"
            "AllowUsers alice pat\n"
            "Match User alice,pat\n"
            "  AuthorizedKeysFile /etc/tinyguy/ssh/%u\n"
            "  AuthorizedKeysCommand none\n"
            "  AuthorizedPrincipalsFile none\n"
            "  AuthenticationMethods publickey\n"
            "  PubkeyAuthentication yes\n"
            "  PasswordAuthentication no\n"
            "  KbdInteractiveAuthentication no\n"
            "  HostbasedAuthentication no\n"
            "  AllowTcpForwarding local\n"
            "  AllowStreamLocalForwarding no\n"
            "  PermitTunnel no\n"
            "Match all\n"))

    def test_written_checked_reloaded_and_deleted(self):
        self.assertFalse(self.apply([]))                     # nobody, and no file: nothing to do
        self.assertEqual((self.sshd.reloads, self.sshd.tested), (0, []))
        self.assertTrue(self.apply(["pat"]))
        self.assertEqual(sshkeys.current(self.conf), ["pat"])
        self.assertEqual(self.conf.stat().st_mode & 0o777, 0o644)
        self.assertEqual(self.sshd.reloads, 1)
        self.assertFalse(self.apply(["pat"]))                # the same: sshd isn't reloaded
        self.assertEqual(self.sshd.reloads, 1)
        self.assertTrue(self.apply(["alice", "pat"]))
        self.assertEqual(sshkeys.current(self.conf), ["alice", "pat"])
        self.assertTrue(self.apply([]))                      # nobody: the file is deleted
        self.assertFalse(self.conf.exists())
        self.assertEqual(self.sshd.reloads, 3)

    def test_sshd_t_refusing_puts_the_previous_file_back(self):
        self.apply(["pat"])
        before = self.conf.read_text()
        self.sshd.refuse = "line 4: Bad configuration option"
        with self.assertRaises(sshkeys.SshdError) as e:
            self.apply(["alice", "pat"])
        self.assertIn("Bad configuration option", str(e.exception))
        self.assertEqual(self.conf.read_text(), before)
        with self.assertRaises(sshkeys.SshdError):
            self.apply([])
        self.assertEqual(self.conf.read_text(), before)      # not deleted either
        self.assertEqual(self.sshd.reloads, 1)

    def test_a_failed_first_file_leaves_none(self):
        self.sshd.refuse = "no"
        with self.assertRaises(sshkeys.SshdError):
            self.apply(["pat"])
        self.assertFalse(self.conf.exists())
        self.assertEqual(self.sshd.reloads, 0)

    def test_people_are_never_let_in_when_the_admin_or_root_would_be_shut_out(self):
        # a hand-written 20-hardening-extra.conf without AllowUsers: a people-only list would shut them out
        self.sshd.base_allow = []
        with self.assertRaises(sshkeys.SshdError) as e:
            self.apply(["pat"])
        self.assertIn("no AllowUsers line of its own", str(e.exception))
        self.assertFalse(self.conf.exists())
        self.assertEqual(self.sshd.reloads, 0)

    def test_a_hand_written_allow_list_without_the_machine_account(self):
        # the personal box: AllowUsers timgallagher root print (written by hand, no tinyguy); the
        # machine account couldn't log in before, so people are let in and nobody is shut out
        self.sshd.base_allow = ["timgallagher", "root", "print"]
        self.assertTrue(self.apply(["pat"]))
        self.assertEqual(sshkeys.current(self.conf), ["pat"])
        self.assertEqual(self.sshd.reloads, 1)

    def test_people_are_never_let_in_when_someone_would_lose_access(self):
        class Shrinks(FakeSshd):          # a file that would drop an account the base lets in
            def effective(self, user):
                eff = super().effective(user)
                if self.conf.exists():
                    eff["allowusers"] = [u for u in eff["allowusers"] if u != "root"]
                return eff
        self.sshd = Shrinks(self.conf, self.base)
        with self.assertRaises(sshkeys.SshdError) as e:
            self.apply(["pat"])
        self.assertIn("stop letting in root", str(e.exception))
        self.assertFalse(self.conf.exists())

    def test_people_are_let_in_only_with_the_settings_this_file_sets(self):
        for k, v in (("authorizedkeysfile", ".ssh/authorized_keys"), ("passwordauthentication", "yes"),
                     ("authenticationmethods", "any"), ("allowtcpforwarding", "yes"),
                     ("allowstreamlocalforwarding", "all"), ("permittunnel", "yes"), ("trustedusercakeys", "/etc/ca")):
            self.sshd.override = {k: [v]}
            with self.subTest(k=k), self.assertRaises(sshkeys.SshdError) as e:
                self.apply(["pat"])
            self.assertIn(f"{k} is {v}", str(e.exception))
            self.assertFalse(self.conf.exists())

    def test_parse_effective(self):
        eff = sshkeys.parse_effective("port 22\nallowusers tinyguy\nallowusers root\nallowusers pat\n"
                                      "authorizedkeysfile .ssh/authorized_keys .ssh/authorized_keys2\n")
        self.assertEqual(eff["allowusers"], ["tinyguy", "root", "pat"])
        self.assertEqual(eff["authorizedkeysfile"], [".ssh/authorized_keys .ssh/authorized_keys2"])


class HelperTests(unittest.TestCase):
    """The account helper's ssh_* operations, revoke, with a stand-in sshd."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        root = self.root = Path(self.d.name)
        (root / "m.toml").write_text('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n')
        self.reg = root / "users.json"
        usr.Registry([usr.User("pat@example.com", "pat", "member", "active"),
                      usr.User("alice@example.com", "alice", "admin", "active"),
                      usr.User("bob@example.com", "bob", "member", "revoked")], self.reg).save()
        self.h = provision.Helper(load_config=lambda: cfg.load(root / "m.toml", catalog_d=root / "catalog.d"),
                                  registry_path=self.reg, catalog_d=root / "catalog.d", lists_dir=root / "lists",
                                  dry_run=True)
        self.h.ssh_keys_dir, self.h.ssh_settings = root / "keys", root / "ssh.json"
        self.h.ssh_conf = root / "sshd_config.d" / "30-tinyguy-people.conf"
        self.h.sshd = self.sshd = FakeSshd(self.h.ssh_conf, self.h.ssh_keys_dir)
        self.audits = []
        self.patch = mock.patch.object(provision, "audit", side_effect=lambda *a: self.audits.append(a))
        self.patch.start()

    def tearDown(self):
        self.patch.stop()
        self.d.cleanup()

    def ask(self, op, login="pat@example.com", **kw):
        try:
            return self.h.handle({"op": op, "login": login, **kw})
        except provision.Refused as e:
            return {"ok": False, "error": str(e)}

    def admin(self, op, role="admin", **kw):
        try:
            return self.h.handle({"op": op, "actor": "alice@example.com", "role": role, **kw})
        except provision.Refused as e:
            return {"ok": False, "error": str(e)}

    def allowed(self):
        return sshkeys.current(self.h.ssh_conf)

    def test_a_person_adds_and_removes_keys(self):
        r = self.ask("ssh_keys")
        self.assertEqual(r, {"ok": True, "enabled": False, "login": {"account": "pat", "host": "tinyguy.example.com"},
                             "keys": []})
        r = self.ask("ssh_key_add", key=line(comment="pat@laptop") + "\n")
        self.assertTrue(r["ok"], r)
        self.assertEqual(set(r["key"]), {"id", "type", "comment", "fingerprint", "added"})
        self.assertEqual((r["key"]["type"], r["key"]["comment"]), ("ssh-ed25519", "pat@laptop"))
        self.assertFalse(r["key"]["fingerprint"].startswith("SHA256:SHA256"))
        self.assertEqual(r["key"]["id"], r["key"]["fingerprint"].removeprefix("SHA256:"))
        f = self.h.ssh_keys_dir / "pat"
        self.assertIn(line(comment="pat@laptop") + "\n", f.read_text())
        self.assertEqual(self.allowed(), [])                  # the switch is off: sshd's list is unchanged
        self.assertFalse(self.h.ssh_conf.exists())
        self.assertEqual(self.audits[-1][0], "ssh-key")
        self.assertIn(f"add account=pat {r['key']['fingerprint']} type=ssh-ed25519", self.audits[-1][1])
        self.assertEqual(self.ask("ssh_keys")["keys"], [r["key"]])
        # the same key again, with another comment
        again = self.ask("ssh_key_add", key=line(comment="other"))
        self.assertFalse(again["ok"])
        self.assertIn("You added this key already", again["error"])
        # someone else's: refused without saying whose
        theirs = self.ask("ssh_key_add", login="alice@example.com", key=line(comment="alice"))
        self.assertFalse(theirs["ok"])
        self.assertIn("another person's account", theirs["error"])
        self.assertNotIn("pat", theirs["error"])
        # a refusal from the rules comes back as it is
        rsa = self.ask("ssh_key_add", key=line("ssh-rsa"))
        self.assertIn("RSA keys aren't accepted", rsa["error"])
        r2 = self.ask("ssh_key_add", key=line("ecdsa-sha2-nistp256", 5, "phone"))
        self.assertEqual([k["comment"] for k in self.ask("ssh_keys")["keys"]], ["pat@laptop", "phone"])
        self.assertTrue(self.ask("ssh_key_remove", id=r["key"]["id"])["ok"])
        self.assertEqual([k["id"] for k in self.ask("ssh_keys")["keys"]], [r2["key"]["id"]])
        self.assertIn("isn't there", self.ask("ssh_key_remove", id=r["key"]["id"])["error"])
        self.assertTrue(self.ask("ssh_key_remove", id=r2["key"]["id"])["ok"])
        self.assertFalse(f.exists())

    def test_the_most_keys(self):
        for i in range(sshkeys.MAX_KEYS):
            self.assertTrue(self.ask("ssh_key_add", key=line(seed=i + 1))["ok"])
        self.assertIn("the most one person can have", self.ask("ssh_key_add", key=line(seed=99))["error"])

    def test_only_active_people(self):
        self.assertFalse(self.ask("ssh_keys", login="bob@example.com")["ok"])
        self.assertFalse(self.ask("ssh_key_add", login="bob@example.com", key=line())["ok"])
        self.assertFalse(self.ask("ssh_keys", login="nobody@example.com")["ok"])

    def test_the_switch_lets_in_active_people_with_a_key(self):
        self.ask("ssh_key_add", key=line(seed=1))
        self.assertIn("admins only", self.admin("ssh_settings", role="member", enabled=True)["error"])
        # "admin" in the request isn't enough: the user list says pat is a member
        for op, kw in (("ssh_settings", {"enabled": True}), ("ssh_get", {}), ("ssh_remove", {"account": "pat", "id": "x"})):
            with self.assertRaises(provision.Refused):
                self.h.handle({"op": op, "actor": "pat@example.com", "role": "admin", **kw})
        self.assertIn("true or false", self.admin("ssh_settings", enabled="yes")["error"])
        r = self.admin("ssh_settings", enabled=True)
        self.assertEqual(r, {"ok": True, "enabled": True, "allowed": ["pat"]})
        self.assertEqual(self.sshd.reloads, 1)
        self.assertEqual(self.audits[-1][:2], ("ssh-settings", "people=True"))
        self.assertTrue(any(a[0] == "ssh-allow" and "accounts=pat before=-" in a[1] for a in self.audits))
        self.assertTrue(self.ask("ssh_keys")["enabled"])
        # alice's first key lets her in; her second changes nothing
        a1 = self.ask("ssh_key_add", login="alice@example.com", key=line(seed=2))["key"]
        self.assertEqual(self.allowed(), ["alice", "pat"])
        self.ask("ssh_key_add", login="alice@example.com", key=line(seed=3))
        self.assertEqual(self.sshd.reloads, 2)
        # a revoked person's key file (from before) doesn't let them in
        sshkeys.write_keys("bob", [sshkeys.parse(line(seed=4))], self.h.ssh_keys_dir)
        self.h.ssh_sync("test")
        self.assertEqual(self.allowed(), ["alice", "pat"])
        # an admin sees everyone's keys, and removes one
        g = self.admin("ssh_get")
        self.assertTrue(g["enabled"])
        self.assertEqual(g["allowed"], ["alice", "pat"])
        self.assertNotIn("problem", g)
        self.assertEqual([(p["account"], p["status"], p["allowed"], len(p["keys"])) for p in g["people"]],
                         [("alice", "active", True, 2), ("bob", "revoked", False, 1), ("pat", "active", True, 1)])
        self.assertIn("admins only", self.admin("ssh_get", role="member")["error"])
        self.assertTrue(self.admin("ssh_remove", account="alice", id=a1["id"])["ok"])
        self.assertEqual(self.audits[-1][0], "ssh-key")
        self.assertIn(f"remove account=alice {a1['fingerprint']}", self.audits[-1][1])
        self.assertEqual(self.audits[-1][2], "alice@example.com")
        self.assertIn("admins only", self.admin("ssh_remove", role="member", account="pat", id="x")["error"])
        self.assertIn("no such account", self.admin("ssh_remove", account="../etc", id="x")["error"])
        # pat's last key out: pat is off sshd's list
        pid = self.ask("ssh_keys")["keys"][0]["id"]
        self.admin("ssh_remove", account="pat", id=pid)
        self.assertEqual(self.allowed(), ["alice"])
        # off: nobody, and the file is gone
        self.assertEqual(self.admin("ssh_settings", enabled=False)["allowed"], [])
        self.assertFalse(self.h.ssh_conf.exists())
        self.assertEqual(self.audits[-1][:2], ("ssh-settings", "people=False"))

    def test_turning_it_on_is_refused_when_sshd_says_no(self):
        self.ask("ssh_key_add", key=line(seed=1))
        self.sshd.base_allow = []                       # a hand-written base file with no AllowUsers
        r = self.admin("ssh_settings", enabled=True)
        self.assertFalse(r["ok"])
        self.assertIn("SSH for people stays off", r["error"])
        self.assertIn("no AllowUsers line of its own", r["error"])
        self.assertFalse(sshkeys.read_settings(self.h.ssh_settings).people)
        self.assertFalse(self.h.ssh_conf.exists())
        self.assertEqual(self.sshd.reloads, 0)
        self.assertIn("refused", self.audits[-1][1])

    def test_a_problem_shows_to_admins(self):
        self.ask("ssh_key_add", key=line(seed=1))
        sshkeys.write_settings(sshkeys.Settings(people=True), self.h.ssh_settings)   # sshd's file not written yet
        g = self.admin("ssh_get")
        self.assertIn("sshd lets in none of the people; it should let in pat", g["problem"])

    def test_revoke_deletes_their_keys_and_takes_them_off(self):
        self.ask("ssh_key_add", key=line(seed=1))
        self.ask("ssh_key_add", key=line(seed=2))
        self.admin("ssh_settings", enabled=True)
        self.ask("ssh_key_add", login="alice@example.com", key=line(seed=3))
        self.assertEqual(self.allowed(), ["alice", "pat"])
        with mock.patch.object(provision.Helper, "_serve_db", return_value={"sites": {}, "slots": {}}), \
                mock.patch.object(provision.Helper, "_tokens", return_value={}):
            r = self.admin("revoke", login="pat@example.com")
        self.assertTrue(r["ok"])
        self.assertIn("SSH keys deleted: 2", r["done"])
        self.assertFalse((self.h.ssh_keys_dir / "pat").exists())
        self.assertEqual(self.allowed(), ["alice"])
        self.assertTrue(any(a[0] == "ssh-key" and "remove account=pat" in a[1] and "(revoked)" in a[1]
                            for a in self.audits))
        # their key is free again: the same key isn't anyone's
        self.assertEqual(sshkeys.owner_of(sshkeys.parse(line(seed=1)), self.h.ssh_keys_dir), "")


class DashboardTests(unittest.TestCase):
    """The dashboard's SSH endpoints pass each request to the helper as the contract says; a
    person's own changes are refused while an admin views the dashboard as them."""

    def test_endpoints(self):
        import http.client
        import threading
        from http.server import ThreadingHTTPServer
        import server
        handler = type("H", (server.Handler,), {"hub": None, "state": None})
        srv = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        asked = []

        def call(method, path, body=None, actor="", role="member"):
            c = http.client.HTTPConnection("127.0.0.1", srv.server_address[1], timeout=10)
            headers = {"X-Tailnet-User": "pat@example.com", "X-Tinyguy-User": "pat", "X-Tinyguy-Role": role,
                       "Content-Type": "application/json"}
            if actor:
                headers["X-Tinyguy-Actor"] = actor
            c.request(method, path, body=json.dumps(body) if body is not None else None, headers=headers)
            r = c.getresponse()
            data = json.loads(r.read() or b"{}")
            c.close()
            return r.status, data
        try:
            with mock.patch.object(server.provision, "request", side_effect=lambda p, timeout=0: asked.append(p) or {"ok": True}):
                self.assertEqual(call("GET", "/api/ssh/keys")[0], 200)
                self.assertEqual(call("POST", "/api/ssh/keys/add", {"key": "ssh-ed25519 AAAA x"})[0], 200)
                self.assertEqual(call("POST", "/api/ssh/keys/remove", {"id": "abc+/d"})[0], 200)
                for path in ("/api/ssh/keys/add", "/api/ssh/keys/remove"):
                    st, data = call("POST", path, {"key": "k", "id": "i"}, actor="alice@example.com")
                    self.assertEqual(st, 403)
                    self.assertFalse(data["ok"])
                self.assertEqual(call("GET", "/api/admin/ssh", role="admin")[0], 200)
                self.assertEqual(call("POST", "/api/admin/ssh/settings", {"enabled": True}, role="admin")[0], 200)
                self.assertEqual(call("POST", "/api/admin/ssh/remove", {"account": "bob", "id": "x"}, role="admin")[0], 200)
        finally:
            srv.shutdown()
            srv.server_close()
        self.assertEqual(asked, [
            {"op": "ssh_keys", "login": "pat@example.com"},
            {"op": "ssh_key_add", "login": "pat@example.com", "key": "ssh-ed25519 AAAA x"},
            {"op": "ssh_key_remove", "login": "pat@example.com", "id": "abc+/d"},
            {"op": "ssh_get", "actor": "pat@example.com", "role": "admin"},
            {"op": "ssh_settings", "actor": "pat@example.com", "role": "admin", "enabled": True},
            {"op": "ssh_remove", "actor": "pat@example.com", "role": "admin", "account": "bob", "id": "x"},
        ])


if __name__ == "__main__":
    unittest.main()
