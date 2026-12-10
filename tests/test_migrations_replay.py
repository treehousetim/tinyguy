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
import shutil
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
TMP = Path(hermetic.TMP)
# Folders a migration reads or writes, emptied between the tests: the earlier shared list's
# (projects.d, groups.d), the catalog's and the people's lists.
FOLDERS = [Path(os.environ[k]) for k in ("TINYGUY_PROJECTS_D", "TINYGUY_GROUPS_D", "TINYGUY_CATALOG_D",
                                         "TINYGUY_CATALOG_GROUPS_D", "TINYGUY_LISTS_DIR")]

BASE = """domain = "example.com"
dashboard_host = "tinyguy.example.com"
admin_account = "tinyguy"
"""

# The machine before each migration: what the release before it wrote in the config (after
# BASE), or {"config": ..., "files": {path under the tests' folder: text}} with other files too.
OLD_STATE = {
    # v0.17.x: messaging was a switch in [agents]
    "0001-messaging-plugin": "[agents]\ncodex = false\ngemini = true\nmessaging = true\nauto_update = false\n",
    # v0.18.1: gemini was agy's name (gemini_version: a Gemini CLI version)
    "0002-gemini-to-agy": "[agents]\ncodex = true\ngemini = true\ngemini_version = \"0.9.0\"\nauto_update = false\n",
    # v0.18.20: one shared list: [[project]] / [[workspace]] in the config, projects.d, groups.d
    "0003-personal-lists": {
        "config": ("[agents]\nagy = false\n\n# the repositories\n[[project]]\nname = \"kawmeetup-app\"\n"
                   "repo = \"Tim/kawmeetup-app\"\nlabel = \"KAW meetup app\"\n\n[[project]]\nname = \"site\"\n"
                   "repo = \"Tim/kawmeetup-site\"\nbranch = \"main\"\n\n[[workspace]]\nname = \"both\"\n"
                   "projects = [\"kawmeetup-app\", \"site\"]\n"),
        "files": {
            "projects.d/kawmeetup-app-2.toml": 'name = "kawmeetup-app-2"\nrepo = "tim/KAWMEETUP-APP"\nbranch = "next"\n'
                                              'added_by = "tim@example.com"\n',
            "projects.d/web.toml": 'name = "web"\nrepo = "Org/web"\nlabel = "Web"\nadded_by = "pat@example.com"\n',
            "projects.d/web-OMTL-116.toml": 'name = "web-OMTL-116"\nrepo = "Org/web"\nbranch = "OMTL-116"\n',
            "groups.d/kaw.toml": 'name = "kaw"\nlabel = "KAW"\nprojects = ["kawmeetup-app-2", "web"]\n',
        },
    },
    # v0.18.30: the catalog and each person's list; no folder trust recorded for anyone
    "0004-folder-trust": {
        "config": "[agents]\nagy = false\n",
        "files": {
            "catalog.d/org__web.toml": 'repo = "Org/web"\nlabel = "Web"\n',
            "lists/tg-no-such-account.json": json.dumps({"version": 1, "copies": [
                {"name": "web", "repo": "Org/web", "branch": "", "label": "Web", "origin": "catalog",
                 "added": 1765000000}], "groups": []}),
        },
    },
}


def old_state(mid: str) -> tuple[str, dict]:
    st = OLD_STATE[mid]
    return (st, {}) if isinstance(st, str) else (st["config"], st.get("files", {}))


def check_0001(t, text):
    agents = tomllib.loads(text).get("agents", {})
    t.assertNotIn("messaging", agents)
    st = json.loads(PLUGINS_STATE.read_text()) if PLUGINS_STATE.exists() else {}
    t.assertIn("messaging", json.dumps(st), "the messaging plugin is requested")


def check_0002(t, text):
    # the config isn't changed (install.sh renames gemini at its end); this release reads it as agy
    t.assertTrue(cfg.parse_agents(tomllib.loads(text).get("agents")).agy)
    t.assertTrue(PENDING.exists(), "the agents job is requested, to install agy")


def check_0003(t, text):
    # one catalog file per repository, one catalog group per group; the shared list itself
    # (the config, projects.d, groups.d) byte for byte as it was, and read the same
    catalog_d = Path(os.environ["TINYGUY_CATALOG_D"])
    t.assertEqual(sorted(f.name for f in catalog_d.glob("*.toml")),
                  ["org__web.toml", "tim__kawmeetup-app.toml", "tim__kawmeetup-site.toml"])
    groups_d = Path(os.environ["TINYGUY_CATALOG_GROUPS_D"])
    t.assertEqual(sorted(f.name for f in groups_d.glob("*.toml")), ["both.toml", "kaw.toml"])
    config, files = old_state("0003-personal-lists")
    t.assertEqual(text, BASE + "\n" + config)
    for rel, body in files.items():
        t.assertEqual((TMP / rel).read_text(), body)
    projects, workspaces = cfg.load_legacy(CONFIG)
    t.assertEqual([p.name for p in projects], ["kawmeetup-app", "site", "kawmeetup-app-2", "web-OMTL-116", "web"])
    t.assertEqual([w.name for w in workspaces], ["both", "kaw"])
    c = cfg.load(CONFIG, catalog_d=catalog_d)
    t.assertEqual(c.catalog_entry("TIM/kawmeetup-app").label, "KAW meetup app")
    t.assertEqual(c.catalog_entry("Tim/kawmeetup-site").branch, "main")
    t.assertEqual(c.catalog_entry("org/web").label, "Web")
    t.assertEqual(c.catalog_group("kaw").repos, ("tim/KAWMEETUP-APP", "Org/web"))


def check_0004(t, text):
    # nothing outside people's home folders changes; a person without an account is skipped
    config, files = old_state("0004-folder-trust")
    t.assertEqual(text, BASE + "\n" + config)
    for rel, body in files.items():
        t.assertEqual((TMP / rel).read_text(), body)


CHECKS = {"0001-messaging-plugin": check_0001, "0002-gemini-to-agy": check_0002, "0003-personal-lists": check_0003,
          "0004-folder-trust": check_0004}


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
        for d in FOLDERS:
            shutil.rmtree(d, ignore_errors=True)
            if d.name in ("projects.d", "groups.d"):
                d.mkdir()

    @staticmethod
    def write_state(mid: str) -> None:
        config, files = old_state(mid)
        CONFIG.write_text(BASE + "\n" + config)
        for rel, body in files.items():
            (TMP / rel).parent.mkdir(parents=True, exist_ok=True)
            (TMP / rel).write_text(body)

    @staticmethod
    def snapshot() -> dict:
        """Every file the migrations may touch: the config and the folders."""
        out = {"config": CONFIG.read_text() if CONFIG.exists() else None}
        for d in FOLDERS:
            for f in sorted(d.rglob("*")) if d.is_dir() else []:
                if f.is_file():
                    out[str(f)] = f.read_bytes()
        return out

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
                self.write_state(mid)
                DONE.write_text("".join(f"{x.split('-', 1)[0]} {x} 0\n" for x in ids()[:start]))   # the ones before it are done
                self.assertEqual(self.replay(), ids()[start:])
                text = CONFIG.read_text()
                cfg.load(CONFIG)                                              # this release reads it
                CHECKS[mid](self, text)
                before = self.snapshot()
                DONE.unlink()                                                 # run twice: nothing changes
                self.replay()
                self.assertEqual(self.snapshot(), before)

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
