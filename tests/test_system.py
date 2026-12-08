"""The System page's helper operations: [upgrade] settings, the machine's names, alert
mail's status and test message; and terminal colour codes removed from stored output.

Run: python3 -m unittest discover -s tests
"""

import json
import os
import stat
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401  (every TINYGUY_* path: the template, or a temporary folder)

from tinyguy import config as cfg  # noqa: E402
from tinyguy import dnsjob  # noqa: E402
from tinyguy import provision  # noqa: E402
from tinyguy import upgrade as up  # noqa: E402
from tinyguy import users as usr  # noqa: E402

ADMIN = {"actor": "alice@example.com", "role": "admin"}
MEMBER = {"actor": "pat@example.com", "role": "member"}
CONF = ('# This machine\ndomain = "example.com"\nmail_domain = "example.com"\n\n'
        '[upgrade]\n# which line to follow\nchannel = "release"\n\n'
        '[dns]\nprovider = "digitalocean"\n')


class HelperCase(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.addCleanup(self.d.cleanup)
        root = Path(self.d.name)
        self.conf = root / "config.toml"
        self.conf.write_text(CONF)
        self.mail_env = root / "mail.env"
        self.reg_path = root / "users.json"
        files = {"config": self.conf, "env": root / "dns.env", "legacy": root / "do.env",
                 "state": root / "dns-apply.json", "mail_env": self.mail_env}
        self.h = provision.Helper(load_config=lambda: cfg.load(self.conf), registry_path=self.reg_path,
                                  dry_run=True, dns_files=files)
        p = mock.patch.object(provision, "audit")
        self.audit = p.start()
        self.addCleanup(p.stop)

    def logged(self) -> str:
        return " ".join(" ".join(map(str, c.args)) for c in self.audit.call_args_list)


class UpgradeSettingsTests(HelperCase):
    def test_admins_only(self):
        for who in (MEMBER, {"actor": "", "role": "admin"}, {"actor": "x@example.com", "role": "invited"}):
            with self.subTest(who), self.assertRaises(provision.Refused):
                self.h.handle({"op": "upgrade_settings", **who, "channel": "main", "auto": True})
        self.assertEqual(self.conf.read_text(), CONF)
        self.assertFalse(self.conf.with_name("config.toml.bak").exists())

    def test_validation(self):
        for channel, auto in (("releases", False), ("", False), (None, False), ("main", "yes"), ("main", 1),
                              ("main", None), (["main"], True), ("release", "false")):
            with self.subTest(channel=channel, auto=auto), self.assertRaises(provision.Refused):
                self.h.handle({"op": "upgrade_settings", **ADMIN, "channel": channel, "auto": auto})
        self.assertEqual(self.conf.read_text(), CONF)
        self.audit.assert_not_called()

    def test_rewrites_the_table_and_keeps_the_rest(self):
        r = self.h.handle({"op": "upgrade_settings", **ADMIN, "channel": "main", "auto": True})
        self.assertEqual(r, {"ok": True, "channel": "main", "auto": True, "changed": True})
        self.assertEqual(self.conf.read_text(), CONF.replace('channel = "release"\n', 'channel = "main"\nauto = true\n'))
        c = cfg.load(self.conf)
        self.assertEqual((c.domain, c.mail_domain, c.dns.provider), ("example.com", "example.com", "digitalocean"))
        self.assertEqual(up.settings(self.conf), {"channel": "main", "auto": True})
        bak = self.conf.with_name("config.toml.bak")
        self.assertEqual(bak.read_text(), CONF)
        self.assertEqual(stat.S_IMODE(bak.stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(self.conf.stat().st_mode), 0o644)
        self.assertIn("settings channel=main auto=true (was channel=release auto=false)", self.logged())
        self.assertEqual(self.audit.call_args.args[2], "alice@example.com")
        # Back again; the same values twice change nothing.
        self.h.handle({"op": "upgrade_settings", **ADMIN, "channel": "release", "auto": False})
        self.assertEqual(up.settings(self.conf), {"channel": "release", "auto": False})
        before = self.conf.read_text()
        r = self.h.handle({"op": "upgrade_settings", **ADMIN, "channel": "release", "auto": False})
        self.assertFalse(r["changed"])
        self.assertEqual(self.conf.read_text(), before)

    def test_adds_the_table_when_missing(self):
        self.conf.write_text('domain = "example.com"\n')
        self.h.handle({"op": "upgrade_settings", **ADMIN, "channel": "release", "auto": True})
        self.assertEqual(self.conf.read_text(), 'domain = "example.com"\n\n[upgrade]\nchannel = "release"\nauto = true\n')

    def test_refuses_a_file_that_sets_it_another_way(self):
        self.conf.write_text('domain = "example.com"\nupgrade = { channel = "main" }\n')
        with self.assertRaises(provision.Refused):
            self.h.handle({"op": "upgrade_settings", **ADMIN, "channel": "release", "auto": False})
        self.assertEqual(self.conf.read_text(), 'domain = "example.com"\nupgrade = { channel = "main" }\n')

    def test_runs_under_the_change_lock(self):
        self.assertNotIn("upgrade_settings", provision.Helper.READ_ONLY_OPS)
        self.assertNotIn("mail_test", provision.Helper.READ_ONLY_OPS)


class SystemAndMailTests(HelperCase):
    def test_admins_only(self):
        for op in ("system_get", "mail_status", "mail_test"):
            with self.subTest(op), self.assertRaises(provision.Refused):
                self.h.handle({"op": op, **MEMBER})

    def test_system_get(self):
        r = self.h.handle({"op": "system_get", **ADMIN})
        self.assertEqual((r["domain"], r["dashboard"], r["config"]), ("example.com", "tinyguy.example.com", str(self.conf)))

    def test_mail_not_set_up(self):
        usr.Registry([usr.User("alice@example.com", "alice", role="admin", status="active"),
                      usr.User("carol@example.com", "carol", role="admin"),
                      usr.User("bob@example.com", "bob", role="member", status="active")], self.reg_path).save()
        r = self.h.handle({"op": "mail_status", **ADMIN})
        self.assertEqual((r["configured"], r["recipients"], r["recipients_from"]), (False, ["alice@example.com"], "admins"))
        with self.assertRaises(provision.Refused):
            self.h.handle({"op": "mail_test", **ADMIN})

    def test_mail_set_up_never_shows_the_key(self):
        self.mail_env.write_text("RESEND_API_KEY=re_secret_123456\nMAIL_FROM=tinyguy@example.com\n"
                                 "MAIL_NAME=tinyguy (tinyguy.example.com)\nALERTS_TO=a@example.com,b@example.com\n")
        r = self.h.handle({"op": "mail_status", **ADMIN})
        self.assertEqual((r["configured"], r["from"], r["recipients"], r["recipients_from"]),
                         (True, "tinyguy@example.com", ["a@example.com", "b@example.com"], "ALERTS_TO"))
        self.assertNotIn("re_secret", json.dumps(r))
        t = self.h.handle({"op": "mail_test", **ADMIN})
        self.assertEqual(t, {"ok": True, "to": ["a@example.com", "b@example.com"]})
        self.assertIn("test to=a@example.com,b@example.com", self.logged())
        self.assertNotIn("re_secret", self.logged())


class RouteTests(unittest.TestCase):
    def test_posts_map_to_helper_ops(self):
        sys.path.insert(0, str(ROOT / "dashboard"))
        import server
        fake = type("H", (), {"_actor": lambda self: dict(ADMIN)})()
        got = server.Handler.POSTS["/api/admin/upgrade/settings"](fake, {"channel": "main", "auto": True, "role": "admin"})
        self.assertEqual(got, {"op": "upgrade_settings", **ADMIN, "channel": "main", "auto": True})
        self.assertEqual(server.Handler.POSTS["/api/admin/mail/test"](fake, {})["op"], "mail_test")
        # The System tabs' calls are admins' only (members load Settings without the tabs' scripts).
        for path in ("/admin/system", "/admin/system/", "/api/admin/system", "/api/admin/mail",
                     "/api/admin/upgrade/settings", "/ADMIN/System", "/%61dmin/system", "/api/admin/dns",
                     "/api/admin/agents", "/api/admin/plugins", "/api/admin/reboot", "/api/admin/upgrade/check"):
            with self.subTest(path):
                self.assertTrue(server.path_allowed("admin", path))
                self.assertFalse(server.path_allowed("member", path))
                self.assertFalse(server.path_allowed("invited", path))
        # Settings itself: admins and members
        for path in ("/settings", "/settings/"):
            self.assertTrue(server.path_allowed("admin", path))
            self.assertTrue(server.path_allowed("member", path))
            self.assertFalse(server.path_allowed("invited", path))


class StripAnsiTests(unittest.TestCase):
    COLOURED = "\x1b[1mInstalling\x1b[0m\n  \x1b[32m✓\x1b[0m edge up\n  \x1b[31mNOT OK\x1b(B\x1b[m certificate\x1b]0;title\x07"

    def test_strip(self):
        self.assertEqual(up.strip_ansi(self.COLOURED), "Installing\n  ✓ edge up\n  NOT OK certificate")
        self.assertEqual(up.strip_ansi("[32m stays: no escape character"), "[32m stays: no escape character")

    def test_dns_job_output(self):
        with tempfile.TemporaryDirectory() as d:
            state = Path(d) / "dns-apply.json"
            st = dnsjob.run(state, ["printf", r"\033[32m✓\033[0m built\n\033[31mNOT OK\033[0m tok-abcdef123\n"],
                            ["tok-abcdef123"])
            self.assertEqual(st["output"], "✓ built\nNOT OK [hidden]")
            self.assertNotIn("\x1b", dnsjob.read_state(state)["output"])

    def test_upgrade_setup_output(self):
        logged = []
        done = mock.Mock(returncode=0, stdout="\x1b[32m✓\x1b[0m base\n")
        failed = mock.Mock(returncode=1, stdout="\x1b[1mInstalling\x1b[0m\n\x1b[31mNOT OK\x1b[0m edge\n")
        with mock.patch.object(up.subprocess, "run", side_effect=[done, failed]):
            with self.assertRaises(up.UpgradeError) as e:
                up._run_setup("tinyguy", logged.append)
        self.assertEqual(logged, ["✓ base", "Installing\nNOT OK edge"])
        self.assertNotIn("\x1b", str(e.exception))
        self.assertIn("NOT OK edge", str(e.exception))

    def test_upgrade_run_stores_plain_output(self):
        def setup(owner, log):
            log("\x1b[32m✓\x1b[0m installed")
        with tempfile.TemporaryDirectory() as d, \
                mock.patch.object(up, "STATE", Path(d) / "upgrade.json"), \
                mock.patch.object(up.os, "geteuid", return_value=0), \
                mock.patch.object(up.pwd, "getpwuid", return_value=mock.Mock(pw_name="tinyguy")), \
                mock.patch.object(up, "settings", return_value={"channel": "main", "auto": False}), \
                mock.patch.object(up, "_git", return_value="abc1234"), \
                mock.patch.object(up, "run_migrations", return_value=[]), \
                mock.patch.object(up, "_run_setup", side_effect=setup), \
                mock.patch.object(up, "check", return_value={}):
            up.run(log=lambda m: None)
            self.assertEqual(up.read_state()["output"], "switched to main\n✓ installed")


if __name__ == "__main__":
    unittest.main()
