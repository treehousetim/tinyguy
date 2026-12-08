"""Declared secrets: [secrets] in .tinyguy.toml, their values on the box (Settings → Secrets),
and how they reach a copy (docs/REPO-CONFIG.md, [secrets])."""
import json
import os
import stat
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401
from tinyguy import config as cfg  # noqa: E402
from tinyguy import provision  # noqa: E402
from tinyguy import serve as srv  # noqa: E402
from tinyguy import users as usr  # noqa: E402


def inline_run_as(unix, fn, *args, timeout=120):
    """provision.run_as in this process: the arguments and the result go through JSON."""
    provision._fn_ref(fn)
    return json.loads(json.dumps(fn(*json.loads(json.dumps(list(args))))))


DECL = ('[serve]\ncommand = "make dev"\n\n[secrets]\nSTRIPE_SECRET_KEY = "Stripe test-mode secret key"\n'
        'MAIL_API_TOKEN = "Sending token for the mail sandbox"\n')


class ParseTests(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.copy = Path(self.d.name)

    def tearDown(self):
        self.d.cleanup()

    def detect(self, text):
        (self.copy / srv.RECIPE_FILE).write_text(text)
        return srv.detect(self.copy)

    def test_declared(self):
        r = self.detect(DECL)
        self.assertEqual(r.error, "")
        self.assertEqual(r.secrets, {"STRIPE_SECRET_KEY": "Stripe test-mode secret key",
                                     "MAIL_API_TOKEN": "Sending token for the mail sandbox"})
        self.assertIn('[secrets]\nSTRIPE_SECRET_KEY = "Stripe test-mode secret key"', r.to_toml())
        self.assertEqual(srv.describe(self.copy)["recipe"]["secrets"], r.secrets)    # the gear lists them
        self.assertNotIn("secrets", srv.SERVE_KEYS)

    def test_refused(self):
        for text, err in (
                ('[secrets]\nGIT_SSH_COMMAND = "x"\n', "secrets: GIT_SSH_COMMAND isn't allowed (UPPER_CASE, and not one the host sets itself)"),
                ('[secrets]\nDOPPLER_TOKEN = "x"\n', "secrets: DOPPLER_TOKEN isn't allowed"),
                ('[secrets]\nA = "x\\ty"\n', "secrets: A must have a one-line description"),
                ('[secrets]\nA = "  "\n', "secrets: A must have a one-line description"),
                ('[secrets]\nA = ["x"]\n', "secrets: A must have a one-line description"),
                ('[secrets.A]\nlabel = "x"\n', "secrets: A must have a one-line description")):
            with self.subTest(text):
                r = self.detect(text)
                self.assertEqual(r.kind, "none")
                self.assertIn(err, r.error)

    def test_secret_values(self):
        for bad in ("", "a\nb", "a\x00", "x" * 4097):
            self.assertFalse(srv.secret_value_ok(bad), repr(bad))
        self.assertTrue(srv.secret_value_ok("c2VjcmV0=="))


class CopyEnvTests(unittest.TestCase):
    def test_values_reach_the_copy_unset_when_missing(self):
        with tempfile.TemporaryDirectory() as d:
            home = Path(d)
            sd = srv.state_dir(home, "web")
            sd.mkdir(parents=True)
            (sd / "ports.env").write_text("PORT=20000\n")
            copy = home / "projects" / "web"
            copy.mkdir(parents=True)
            (copy / srv.RECIPE_FILE).write_text(DECL)
            # a value ending in =, one for a name this copy doesn't declare, a bad one
            (sd / srv.SECRETS_FILE).write_text("# x\nSTRIPE_SECRET_KEY=sk_test_YWJj=\nOTHER=nope\nNODE_OPTIONS=--require x\n")
            e = srv.copy_env(home, "web")
            self.assertEqual(e["STRIPE_SECRET_KEY"], "sk_test_YWJj=")
            self.assertNotIn("MAIL_API_TOKEN", e)          # missing: unset, not empty
            self.assertNotIn("OTHER", e)
            self.assertNotIn("NODE_OPTIONS", e)
            self.assertEqual(srv.secret_values(home, "web", {"MAIL_API_TOKEN": "x"}), {})
            (sd / srv.DOPPLER_NAMES_FILE).write_text('["MAIL_API_TOKEN"]\n')
            self.assertEqual(srv.doppler_names(home, "web"), ["MAIL_API_TOKEN"])

    def test_doppler_names_are_recorded_names_only(self):
        with tempfile.TemporaryDirectory() as d:
            home = Path(d)
            srv.state_dir(home, "web").mkdir(parents=True)
            r = srv.Recipe("scripts", srv.RECIPE_FILE, doppler=["web/dev"], secrets={"A": "a", "B": "b"})
            out = mock.Mock(returncode=0, stdout='["A", "OTHER"]')
            with mock.patch.object(srv.shutil, "which", return_value="/usr/bin/doppler"), \
                    mock.patch.object(srv.subprocess, "run", return_value=out) as run:
                srv.record_doppler_names(home, "web", r, {"DOPPLER_TOKEN": "dp.st.x"})
            self.assertIn("--only-names", run.call_args[0][0])
            self.assertEqual(srv.doppler_names(home, "web"), ["A"])
            with mock.patch.object(srv.subprocess, "run") as run:       # no token: Doppler isn't asked
                srv.record_doppler_names(home, "web", r, {})
            run.assert_not_called()


class HelperTests(unittest.TestCase):
    """Settings → Secrets through the account helper: who sets what, where it's kept, and the
    copies' secrets.env."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        root = self.root = Path(self.d.name)
        (root / "m.toml").write_text('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n')
        self.reg = root / "users.json"
        usr.Registry([usr.User("pat@example.com", "pat", "member", "active"),
                      usr.User("alice@example.com", "alice", "admin", "active")], self.reg).save()
        from tinyguy import lists
        self.lists_dir = root / "lists"
        for who in ("pat", "alice"):                 # each one's list: web and web-2, copies of O/web
            lists.save(lists.PersonalList(who, (cfg.Project("web", "O/web", "web"), cfg.Project("web-2", "O/web", "web-2"))),
                       self.lists_dir)
        self.sdir = root / "secrets"
        self.homes = {}
        for who in ("pat", "alice"):
            c = root / who / "projects" / "web"
            (c / ".git").mkdir(parents=True)
            (c / srv.RECIPE_FILE).write_text(DECL)
            self.homes[who] = root / who
        self.chowns = []

        def pw(name):
            x = mock.Mock()
            x.pw_dir, x.pw_uid = str(self.homes[name]), 1002
            return x
        self.audit = mock.Mock()
        self.patches = [mock.patch.object(provision, "SECRETS_DIR", self.sdir),
                        mock.patch.object(provision, "audit", self.audit),
                        mock.patch.object(provision, "account_exists", return_value=True),
                        mock.patch.object(provision, "run_as", side_effect=inline_run_as),
                        mock.patch.object(provision.grp, "getgrnam", return_value=mock.Mock(gr_gid=4242)),
                        mock.patch("pwd.getpwnam", side_effect=pw),
                        mock.patch("os.chown", side_effect=lambda p, u, g: self.chowns.append((Path(p).name, u, g)))]
        for x in self.patches:
            x.start()
        self.h = provision.Helper(load_config=lambda: cfg.load(root / "m.toml"), registry_path=self.reg, lists_dir=self.lists_dir)

    def tearDown(self):
        for x in self.patches:
            x.stop()
        self.d.cleanup()

    def call(self, who, op, role="member", **kw):
        return self.h.handle({"op": op, "login": f"{who}@example.com", "actor": f"{who}@example.com", "role": role,
                              "repo": "O/web", **kw})

    def env(self, who, copy="web"):
        f = srv.state_dir(self.homes[who], copy) / srv.SECRETS_FILE
        return f.read_text() if f.exists() else ""

    def test_own_values(self):
        self.call("pat", "secrets_set", name="STRIPE_SECRET_KEY", value="sk_test_pat=")
        mine = self.sdir / "people" / "pat.json"
        self.assertEqual(stat.S_IMODE(mine.stat().st_mode), 0o600)
        self.assertIn((".pat.json.tmp", 0, 0), self.chowns)             # root's (renamed into place)
        self.assertEqual(stat.S_IMODE((self.sdir / "people").stat().st_mode), 0o700)
        self.assertIn("STRIPE_SECRET_KEY=sk_test_pat=", self.env("pat"))
        self.assertEqual(self.env("alice"), "")                          # only pat's copies
        listed = self.call("pat", "secrets_list")
        item = listed["repos"][0]["secrets"][0]
        self.assertEqual((listed["repos"][0]["repo"], item["name"], item["using"]), ("O/web", "STRIPE_SECRET_KEY", "mine"))
        self.assertNotIn("sk_test_pat", json.dumps(listed))             # never shown again
        self.assertEqual(listed["repos"][0]["secrets"][1]["using"], "")  # MAIL_API_TOKEN: missing
        self.assertNotIn("sk_test_pat", str(self.audit.call_args_list))
        self.assertIn("set repo=O/web name=STRIPE_SECRET_KEY own", str(self.audit.call_args_list))
        self.call("pat", "secrets_remove", name="STRIPE_SECRET_KEY")
        self.assertNotIn("STRIPE_SECRET_KEY", self.env("pat"))
        self.assertFalse(mine.exists())

    def test_refusals(self):
        for kw, role in (({"name": "UNDECLARED", "value": "x"}, "member"),
                         ({"name": "NODE_OPTIONS", "value": "x"}, "member"),
                         ({"name": "STRIPE_SECRET_KEY", "value": "a\nb"}, "member"),
                         ({"name": "STRIPE_SECRET_KEY", "value": ""}, "member"),
                         ({"name": "STRIPE_SECRET_KEY", "value": "x", "repo": "O/nope"}, "member"),
                         ({"name": "STRIPE_SECRET_KEY", "value": "x", "shared": True}, "member"),
                         ({"name": "STRIPE_SECRET_KEY", "value": "x", "shared": True}, "admin")):   # pat isn't one
            with self.subTest(kw), self.assertRaises(provision.Refused):
                self.call("pat", "secrets_set", role=role, **kw)
        with self.assertRaises(provision.Refused):                   # an admin viewing as a member
            self.call("alice", "secrets_set", role="member", name="STRIPE_SECRET_KEY", value="x", shared=True)
        with self.assertRaises(provision.Refused):
            self.call("pat", "secrets_share", name="STRIPE_SECRET_KEY", shared=True)

    def test_shared_values(self):
        self.call("alice", "secrets_set", role="admin", name="STRIPE_SECRET_KEY", value="sk_test_shared", shared=True)
        f = self.sdir / "shared" / "O__web.json"
        self.assertEqual(stat.S_IMODE(f.stat().st_mode), 0o640)
        self.assertIn((".O__web.json.tmp", 0, 4242), self.chowns)       # root:dev (renamed into place)
        self.assertIn("STRIPE_SECRET_KEY=sk_test_shared", self.env("pat"))     # everyone's copies
        self.assertIn("STRIPE_SECRET_KEY=sk_test_shared", self.env("alice"))
        self.call("pat", "secrets_set", name="STRIPE_SECRET_KEY", value="sk_test_mine")
        self.assertIn("STRIPE_SECRET_KEY=sk_test_mine", self.env("pat"))       # your own comes first
        item = self.call("pat", "secrets_list")["repos"][0]["secrets"][0]
        self.assertEqual((item["using"], item["shared"]["by"]), ("mine", "alice@example.com"))
        self.call("pat", "secrets_remove", name="STRIPE_SECRET_KEY")
        self.assertIn("STRIPE_SECRET_KEY=sk_test_shared", self.env("pat"))     # then the shared one
        # an admin's own value becomes the shared one, and back
        self.call("alice", "secrets_set", role="admin", name="MAIL_API_TOKEN", value="mail-1")
        self.call("alice", "secrets_share", role="admin", name="MAIL_API_TOKEN", shared=True)
        self.assertIn("MAIL_API_TOKEN=mail-1", self.env("pat"))
        self.assertFalse((self.sdir / "people" / "alice.json").exists())    # her own moved to shared
        self.call("alice", "secrets_share", role="admin", name="MAIL_API_TOKEN", shared=False)
        self.assertNotIn("MAIL_API_TOKEN", self.env("pat"))
        self.assertIn("MAIL_API_TOKEN=mail-1", self.env("alice"))
        audits = str(self.audit.call_args_list)
        for word in ("share repo=O/web name=MAIL_API_TOKEN", "unshare repo=O/web name=MAIL_API_TOKEN",
                     "set repo=O/web name=STRIPE_SECRET_KEY shared"):
            self.assertIn(word, audits)
        for value in ("sk_test_shared", "sk_test_mine", "mail-1"):
            self.assertNotIn(value, audits)

    def test_missing_on_the_copy(self):
        self.call("pat", "secrets_set", name="STRIPE_SECRET_KEY", value="x")
        found = inline_run_as("pat", provision.u_copies, str(self.homes["pat"]), ["web"])
        self.assertEqual(found["web"]["recipe"]["secrets"], ["STRIPE_SECRET_KEY", "MAIL_API_TOKEN"])
        have = set(self.h.secret_values("pat", "O/web"))
        self.assertEqual(have, {"STRIPE_SECRET_KEY"})


if __name__ == "__main__":
    unittest.main()
