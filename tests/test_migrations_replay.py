"""Every migration, replayed in order with this release's code, against the oldest machine
state it can meet and against a fresh install, then again (AGENTS.md, Upgrade safety).

A machine several releases behind runs every migration it hasn't done, with the newest
release's code: a change to Tiny Guy's code that a migration uses must keep that migration
working on an old machine. These tests fail when it doesn't. Each migration needs an entry in
OLD_STATE (the machine before it) and CHECKS (what it must leave): a migration without them
fails test_every_migration_has_a_fixture.

People's home folders aren't touched here (that needs their accounts, as root): the users
file lists a person whose account doesn't exist, so each migration reads the users file and
skips them, as it does for anyone without an account.
"""
import json
import os
import sys
import tomllib
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401
from tinyguy import config as cfg  # noqa: E402
from tinyguy import upgrade  # noqa: E402

MIGRATIONS = ROOT / "migrations"
CONFIG = Path(os.environ["TINYGUY_MACHINE_CONFIG"])
USERS = Path(os.environ["TINYGUY_USERS_FILE"])
DONE = Path(os.environ["TINYGUY_MIGRATIONS_DONE"])
PENDING = Path(os.environ["TINYGUY_AGENTS_PENDING"])
PLUGINS_STATE = Path(os.environ["TINYGUY_PLUGINS_STATE"])

BASE = """domain = "example.com"
dashboard_host = "tinyguy.example.com"
admin_account = "tinyguy"
"""

# The machine before each migration: the [agents] table the release before it wrote.
OLD_STATE = {
    # v0.17.x: messaging was a switch in [agents]
    "0001-messaging-plugin": "[agents]\ncodex = false\ngemini = true\nmessaging = true\nauto_update = false\n",
    # v0.18.1: gemini was agy's name (gemini_version: a Gemini CLI version)
    "0002-gemini-to-agy": "[agents]\ncodex = true\ngemini = true\ngemini_version = \"0.9.0\"\nauto_update = false\n",
}


def check_0001(t, text):
    agents = tomllib.loads(text).get("agents", {})
    t.assertNotIn("messaging", agents)
    st = json.loads(PLUGINS_STATE.read_text()) if PLUGINS_STATE.exists() else {}
    t.assertIn("messaging", json.dumps(st), "the messaging plugin is requested")


def check_0002(t, text):
    # the config isn't changed (install.sh renames gemini at its end); this release reads it as agy
    t.assertTrue(cfg.parse_agents(tomllib.loads(text).get("agents")).agy)
    t.assertTrue(PENDING.exists(), "the agents job is requested, to install agy")


CHECKS = {"0001-messaging-plugin": check_0001, "0002-gemini-to-agy": check_0002}


def ids():
    return [f.stem for f in upgrade.migration_files(MIGRATIONS)]


class MigrationReplayTests(unittest.TestCase):
    def setUp(self):
        self.clean()
        USERS.write_text(json.dumps({"users": [
            {"login": "gone@example.com", "unix": "tg-no-such-account", "role": "member", "status": "active"}]}))

    def tearDown(self):
        self.clean()

    @staticmethod
    def clean():
        for p in (CONFIG, CONFIG.with_name(CONFIG.name + ".bak"), USERS, DONE, PENDING, PLUGINS_STATE):
            p.unlink(missing_ok=True)

    def replay(self) -> list[str]:
        return upgrade.run_migrations(MIGRATIONS, DONE, log=lambda line: None)

    def test_every_migration_has_a_fixture(self):
        for mid in ids():
            with self.subTest(mid):
                self.assertIn(mid, OLD_STATE, "add the machine state before this migration to OLD_STATE")
                self.assertIn(mid, CHECKS, "add what this migration must leave to CHECKS")

    def test_from_each_old_state(self):
        """A machine that last ran the release before each migration: every migration from
        there, in order; the config still loads; then all of them again change nothing."""
        for start, mid in enumerate(ids()):
            with self.subTest(mid):
                self.clean()
                USERS.write_text(json.dumps({"users": []}))
                CONFIG.write_text(BASE + "\n" + OLD_STATE[mid])
                DONE.write_text("".join(f"{x.split('-', 1)[0]} {x} 0\n" for x in ids()[:start]))   # the ones before it are done
                self.assertEqual(self.replay(), ids()[start:])
                text = CONFIG.read_text()
                cfg.load(CONFIG)                                              # this release reads it
                CHECKS[mid](self, text)
                DONE.unlink()                                                 # run twice: nothing changes
                self.replay()
                self.assertEqual(CONFIG.read_text(), text)

    def test_fresh_install(self):
        """A fresh install runs every migration: no config, nothing to change, no error."""
        self.assertEqual(self.replay(), ids())
        self.assertFalse(CONFIG.exists())
        DONE.unlink()
        self.assertEqual(self.replay(), ids())

    def test_fresh_config(self):
        """An installer-written config (no old keys): every migration leaves it as it is."""
        CONFIG.write_text(BASE + "\n[agents]\ncodex = false\ngrok = false\nagy = false\nauto_update = false\n")
        before = CONFIG.read_text()
        self.replay()
        self.assertEqual(CONFIG.read_text(), before)


if __name__ == "__main__":
    unittest.main()
