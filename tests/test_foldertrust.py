"""The coding agents' folder trust (lib/tinyguy/foldertrust.py): which copies qualify, and
the edits of ~/.claude.json, ~/.codex/config.toml and ~/.grok/trusted_folders.toml."""
import json
import os
import sys
import tempfile
import time
import tomllib
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401
from tinyguy import config as cfg  # noqa: E402
from tinyguy import foldertrust as ft  # noqa: E402
from tinyguy import lists  # noqa: E402
from tinyguy import provision  # noqa: E402

CATALOG = (cfg.CatalogEntry("Org/web", "Web"), cfg.CatalogEntry("Org/api", "API"),
           cfg.CatalogEntry("Org/gone", "Gone", removed_at=9, removed_by="admin@example.com"))


def config(**agents) -> cfg.Config:
    return cfg.Config(domain="example.com", catalog=CATALOG, agents=cfg.AgentsConfig(**agents))


def copy(name: str, repo: str, origin: str) -> cfg.Project:
    return cfg.Project(name, repo, name, origin=origin, added=1)


class QualifiesTests(unittest.TestCase):
    def test_origins(self):
        c = config()
        for origin, repo, want in [
                ("catalog", "Org/web", True),
                ("catalog", "Org/gone", True),           # the entry removed since: the copy came from the catalog
                ("given:admin@example.com", "Someone/else", True),
                ("migrated", "Someone/else", True),
                ("github", "Org/web", False),             # added from their own GitHub, whatever the address
                ("github", "Me/mine", False),
                ("list", "org/WEB", True),                # New copy: its repository is a catalog entry
                ("list", "Org/gone", False),              # ... removed from the catalog
                ("list", "Me/mine", False),               # ... not in the catalog
                ("", "Org/web", False)]:
            with self.subTest(origin=origin, repo=repo):
                self.assertEqual(ft.qualifies(copy("x", repo, origin), c), want)

    def test_new_copy_of_a_catalog_repository_is_list(self):
        """New copy (from: list) keeps origin "list"; its trust follows the catalog."""
        h = provision.Helper(dry_run=True, load_config=lambda: config(),
                             lists_dir=Path(tempfile.mkdtemp(dir=hermetic.TMP)))
        self.assertTrue(ft.qualifies(copy("web-2", "Org/web", "list"), h.config()))

    def test_agents_on(self):
        self.assertEqual(ft.agents_on(config()), ["claude"])
        self.assertEqual(ft.agents_on(config(claude=False)), [])
        self.assertEqual(ft.agents_on(config(claude=False, codex=True, grok=True, agy=True)), ["codex", "grok"])


class FoldersTests(unittest.TestCase):
    def setUp(self):
        web, api, mine, given = (copy("web", "Org/web", "catalog"), copy("api", "Org/api", "list"),
                                 copy("mine", "Me/mine", "github"), copy("tool", "X/tool", "given:a@b.c"))
        self.lst = (lists.PersonalList("pat", (web, api, mine, given))
                    .with_group(cfg.Workspace("shop", "Shop", [web, api]))
                    .with_group(cfg.Workspace("mixed", "Mixed", [mine, given])))

    def test_all(self):
        self.assertEqual(ft.folders(config(), self.lst),
                         ["projects/web", "projects/api", "projects/tool", "projects/shop"])

    def test_group_needs_every_copy(self):
        self.assertNotIn("projects/mixed", ft.folders(config(), self.lst))

    def test_names(self):
        c = config()
        self.assertEqual(ft.folders(c, self.lst, ["web"]), ["projects/web", "projects/shop"])
        self.assertEqual(ft.folders(c, self.lst, ["shop"]), ["projects/web", "projects/api", "projects/shop"])
        self.assertEqual(ft.folders(c, self.lst, ["mine"]), [])
        self.assertEqual(ft.folders(c, self.lst, ["mixed"]), ["projects/tool"])


class ClaudeJsonTests(unittest.TestCase):
    def test_new_file_holds_only_the_entry(self):
        text, n = ft.claude_trust(None, ["/home/pat/projects/web"])
        self.assertEqual(n, 1)
        self.assertEqual(json.loads(text), {"projects": {"/home/pat/projects/web": {"hasTrustDialogAccepted": True}}})

    def test_keeps_other_keys_and_projects(self):
        old = {"numStartups": 4, "oauthAccount": {"emailAddress": "pat@example.com"}, "theme": "dark",
               "projects": {"/home/pat/projects/other": {"allowedTools": ["Bash"], "hasTrustDialogAccepted": False},
                            "/home/pat/projects/web": {"lastCost": 1.5, "hasTrustDialogAccepted": False}},
               "zLast": "é"}
        text, n = ft.claude_trust(json.dumps(old), ["/home/pat/projects/web"])
        self.assertEqual(n, 1)
        new = json.loads(text)
        self.assertEqual(list(new), list(old))                          # order kept
        want = json.loads(json.dumps(old))
        want["projects"]["/home/pat/projects/web"]["hasTrustDialogAccepted"] = True
        self.assertEqual(new, want)

    def test_idempotent(self):
        text, _ = ft.claude_trust(None, ["/p/a"])
        again, n = ft.claude_trust(text, ["/p/a"])
        self.assertEqual((again, n), (text, 0))

    def test_not_an_object(self):
        for bad in ("not json", "[]", '{"projects": []}', ""):
            with self.subTest(bad=bad):
                self.assertEqual(ft.claude_trust(bad, ["/p/a"]), (None, 0))


class TomlTests(unittest.TestCase):
    ITEMS = [("trust_level", "trusted")]

    def test_added_at_the_end(self):
        old = 'model = "x"\n\n[projects."/p/other"]\ntrust_level = "untrusted"\n'
        new = ft.toml_trust(old, "projects", "/p/a", self.ITEMS)
        self.assertTrue(new.startswith(old))
        d = tomllib.loads(new)
        self.assertEqual(d["projects"]["/p/a"], {"trust_level": "trusted"})
        self.assertEqual(d["projects"]["/p/other"], {"trust_level": "untrusted"})
        self.assertEqual(d["model"], "x")

    def test_an_answer_recorded_stays(self):
        old = '[projects."/p/a"]\ntrust_level = "untrusted"\n'
        self.assertEqual(ft.toml_trust(old, "projects", "/p/a", self.ITEMS), old)

    def test_unsafe(self):
        self.assertIsNone(ft.toml_trust("x = = 1", "projects", "/p/a", self.ITEMS))
        self.assertIsNone(ft.toml_trust('projects = "no"\n', "projects", "/p/a", self.ITEMS))
        self.assertIsNone(ft.toml_trust('[projects."/p/a"]\nother = 1\n', "projects", "/p/a", self.ITEMS))

    def test_no_final_newline(self):
        new = ft.toml_trust('a = 1', "folders", "/p/a", [("trusted", True), ("decided_at", 5)])
        self.assertEqual(tomllib.loads(new), {"a": 1, "folders": {"/p/a": {"trusted": True, "decided_at": 5}}})


class HomeTests(unittest.TestCase):
    """u_trust in a home folder (the tests' own account stands in for the person)."""

    def setUp(self):
        self.home = Path(tempfile.mkdtemp(dir=hermetic.TMP))
        self.real = Path(os.path.realpath(self.home))
        for d in ("projects/web/.git", "projects/shop/api/.git", "projects/mine/.git"):
            (self.home / d).mkdir(parents=True)
        (self.home / "projects" / "api").symlink_to("shop/api")
        self.p = lambda *parts: str(self.real.joinpath("projects", *parts))

    def claude(self) -> dict:
        return json.loads((self.home / ".claude.json").read_text())

    def test_creates_the_file_with_real_paths(self):
        res = ft.u_trust(str(self.home), ["projects/web", "projects/api", "projects/shop", "projects/gone"], ["claude"])
        self.assertEqual(res["written"], {"claude": 3})
        self.assertEqual(self.claude(), {"projects": {
            self.p("web"): {"hasTrustDialogAccepted": True},
            self.p("shop", "api"): {"hasTrustDialogAccepted": True},     # the link's real path
            self.p("shop"): {"hasTrustDialogAccepted": True}}})
        self.assertEqual((self.home / ".claude.json").stat().st_mode & 0o777, 0o600)
        self.assertFalse((self.home / ".claude.json.lock").exists())

    def test_never_a_parent_folder(self):
        (self.home / "projects" / "up").symlink_to("..")
        (self.home / "projects" / "out").symlink_to(self.home.parent)
        res = ft.u_trust(str(self.home), ["projects", "projects/.", "projects/up", "projects/out", ".", "projects/web/.."],
                         ["claude"])
        self.assertEqual(res["folders"], [])
        self.assertFalse((self.home / ".claude.json").exists())

    def test_edits_in_place_keeping_the_rest(self):
        f = self.home / ".claude.json"
        old = {"hasCompletedOnboarding": True, "projects": {self.p("mine"): {"allowedTools": []}}}
        f.write_text(json.dumps(old))
        os.chmod(f, 0o640)
        ino = f.stat().st_ino
        ft.u_trust(str(self.home), ["projects/web"], ["claude"])
        d = self.claude()
        self.assertEqual(d["hasCompletedOnboarding"], True)
        self.assertEqual(d["projects"][self.p("mine")], {"allowedTools": []})
        self.assertEqual(d["projects"][self.p("web")], {"hasTrustDialogAccepted": True})
        self.assertNotEqual(f.stat().st_ino, ino)                 # a new file renamed over it
        self.assertEqual(f.stat().st_mode & 0o777, 0o640)
        self.assertEqual(sorted(x.name for x in self.home.iterdir() if x.name.startswith(".claude")), [".claude.json"])

    def test_idempotent(self):
        ft.u_trust(str(self.home), ["projects/web"], ["claude", "codex", "grok"])
        before = {n: (self.home / n).read_text() for n in (".claude.json", ft.CODEX_FILE, ft.GROK_FILE)}
        res = ft.u_trust(str(self.home), ["projects/web"], ["claude", "codex", "grok"])
        self.assertEqual(res["written"], {"claude": 0, "codex": 0, "grok": 0})
        self.assertEqual({n: (self.home / n).read_text() for n in before}, before)

    def test_a_failed_write_leaves_the_file(self):
        f = self.home / ".claude.json"
        f.write_text('{"keep": 1}')
        with mock.patch.object(ft.os, "replace", side_effect=OSError("disk full")):
            res = ft.u_trust(str(self.home), ["projects/web"], ["claude"])
        self.assertEqual(f.read_text(), '{"keep": 1}')
        self.assertIn("disk full", res["kept"][0])
        self.assertEqual(sorted(x.name for x in self.home.iterdir() if x.name.startswith(".claude")), [".claude.json"])

    def test_invalid_or_linked_file_is_left(self):
        f = self.home / ".claude.json"
        f.write_text("{oops")
        res = ft.u_trust(str(self.home), ["projects/web"], ["claude"])
        self.assertEqual(f.read_text(), "{oops")
        self.assertEqual(res["written"], {"claude": 0})
        self.assertTrue(res["kept"])
        f.unlink()
        target = self.home / "dotfiles.json"
        target.write_text("{}")
        f.symlink_to(target)
        ft.u_trust(str(self.home), ["projects/web"], ["claude"])
        self.assertEqual(target.read_text(), "{}")

    def test_waits_for_claudes_lock(self):
        lock = self.home / ".claude.json.lock"
        lock.mkdir()                                               # Claude Code holds it
        with mock.patch.object(ft, "LOCK_WAIT", 0.3):
            res = ft.u_trust(str(self.home), ["projects/web"], ["claude"])
        self.assertEqual(res["written"], {"claude": 0})
        self.assertFalse((self.home / ".claude.json").exists())
        self.assertTrue(lock.is_dir())                             # theirs: left alone
        old = time.time() - 60                                     # a lock left by a process that died
        os.utime(lock, (old, old))
        res = ft.u_trust(str(self.home), ["projects/web"], ["claude"])
        self.assertEqual(res["written"], {"claude": 1})
        self.assertFalse(lock.exists())

    def test_codex_and_grok(self):
        codex = self.home / ft.CODEX_FILE
        codex.parent.mkdir()
        codex.write_text('check_for_update_on_startup = false\n')
        res = ft.u_trust(str(self.home), ["projects/web", "projects/shop"], ["codex", "grok"])
        self.assertEqual(res["written"], {"codex": 2, "grok": 2})
        d = tomllib.loads(codex.read_text())
        self.assertFalse(d["check_for_update_on_startup"])
        self.assertEqual(d["projects"], {self.p("web"): {"trust_level": "trusted"},
                                         self.p("shop"): {"trust_level": "trusted"}})
        g = tomllib.loads((self.home / ft.GROK_FILE).read_text())["folders"]
        self.assertEqual(set(g), {self.p("web"), self.p("shop")})
        self.assertTrue(all(v["trusted"] is True and isinstance(v["decided_at"], int) for v in g.values()))
        self.assertFalse((self.home / ".claude.json").exists())   # Claude Code not asked for

    def test_mine_with_claude_off(self):
        lst = lists.PersonalList("pat", (copy("web", "Org/web", "catalog"),))
        with mock.patch.object(Path, "home", return_value=self.home):
            self.assertEqual(ft.mine(config(claude=False), lst)["written"], {})
            self.assertFalse((self.home / ".claude.json").exists())
            self.assertEqual(ft.mine(config(), lst)["written"], {"claude": 1})
        self.assertIn(self.p("web"), self.claude()["projects"])


class HelperTests(unittest.TestCase):
    def setUp(self):
        self.lists_dir = Path(tempfile.mkdtemp(dir=hermetic.TMP))
        lists.save(lists.PersonalList("pat", (copy("web", "Org/web", "catalog"), copy("m", "Me/m", "github"))),
                   self.lists_dir)

    def helper(self, c):
        return provision.Helper(dry_run=True, load_config=lambda: c, lists_dir=self.lists_dir)

    def test_claude_off(self):
        c = config(claude=False)
        self.assertEqual(self.helper(c).folder_trust("pat", c), "folder trust: no turned-on agent keeps one")

    def test_in_the_agents_step(self):
        c = config()
        h = self.helper(c)
        self.assertEqual(h.folder_trust("pat", c), "folder trust: 1 folder(s) for Claude Code")
        u = mock.Mock(unix="pat")
        with mock.patch.object(h, "sync_plugins", return_value=[]):
            self.assertIn("folder trust: 1 folder(s) for Claude Code", h.ensure_person_agents(u, c))


if __name__ == "__main__":
    unittest.main()
