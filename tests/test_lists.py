"""Each person's list (lib/tinyguy/lists.py): the file and its rules, saving, names,
repositories in use, the import of earlier releases' shared list; the helper's `_list`,
`_known_repos` and `my_list`, and the dashboard's /api/state, built per person.

Run: python3 -m unittest discover -s tests
"""

import http.client
import json
import os
import stat
import sys
import tempfile
import threading
import unittest
from http.server import ThreadingHTTPServer
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "dashboard"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401

from tinyguy import config as cfg  # noqa: E402
from tinyguy import lists  # noqa: E402
from tinyguy import provision  # noqa: E402
from tinyguy import users as usr  # noqa: E402
import server  # noqa: E402

P = cfg.Project


def sample(unix="alice") -> lists.PersonalList:
    copies = (P("web", "Org/web", "Web", origin="catalog", added=1), P("api", "Org/api", "api", origin="catalog"),
              P("web-2", "org/WEB", "web (next)", branch="next", origin="list"), P("solo", "Other/solo", "solo", origin="github"))
    return lists.PersonalList(unix, copies, (cfg.Workspace("shop", "Shop", [copies[1], copies[2]], catalog="shop"),))


class PersonalListTests(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.dir = Path(self.d.name) / "lists"
        self.lst = sample()

    def tearDown(self):
        self.d.cleanup()

    def test_accessors(self):
        lst = self.lst
        self.assertEqual(lst.copy("api").repo, "Org/api")
        with self.assertRaises(KeyError):
            lst.copy("shop")                    # a group isn't a copy
        self.assertEqual(lst.group("shop").label, "Shop")
        self.assertIsNone(lst.group("web"))
        self.assertEqual(lst.workspace_of("web-2").name, "shop")
        self.assertIsNone(lst.workspace_of("web"))
        self.assertEqual([s.name for s in lst.sessions], ["web", "shop", "solo"])
        self.assertIs(lst.session("api"), lst.group("shop"), "a member's name gives its group")
        self.assertEqual(lst.session("solo").tmux_session, "claude-solo")
        with self.assertRaises(KeyError):
            lst.session("nope")
        self.assertEqual(lst.repos, ["Org/web", "Org/api", "Other/solo"], "each once, the first spelling")
        self.assertEqual(lst.names, {"web", "api", "web-2", "solo", "shop"})
        self.assertEqual([p.name for p in lst.copies_of("ORG/web")], ["web", "web-2"])

    def test_save_and_load(self):
        f = lists.save(self.lst, self.dir)
        self.assertEqual(f, self.dir / "alice.json")
        self.assertEqual(stat.S_IMODE(f.stat().st_mode), 0o640)
        d = json.loads(f.read_text())
        self.assertEqual(d["version"], 1)
        self.assertNotIn("account", d)
        self.assertEqual(d["copies"][2], {"name": "web-2", "repo": "org/WEB", "branch": "next", "label": "web (next)",
                                          "origin": "list", "added": 0})
        self.assertEqual(d["groups"], [{"name": "shop", "label": "Shop", "copies": ["api", "web-2"], "catalog": "shop",
                                        "formerly": []}])
        back = lists.load("alice", self.dir)
        self.assertEqual(back, self.lst)
        self.assertEqual(lists.load("nobody", self.dir), lists.PersonalList("nobody"), "no file: an empty list")
        self.assertEqual(sorted(x.name for x in self.dir.iterdir()), ["alice.json"], "written at once: nothing left over")
        for bad in ("../x", "", ".hidden"):
            with self.assertRaises(lists.ListError):
                lists.list_file(bad, self.dir)

    def test_the_rules(self):
        lst = self.lst
        broken = {
            "a name used twice": lists.PersonalList("a", lst.copies + (P("web", "O/x", "x"),)),
            "a group named as a copy": lists.PersonalList("a", lst.copies, (cfg.Workspace("web", "W", [lst.copies[0]]),)),
            "a copy in two groups": lists.PersonalList("a", lst.copies, lst.groups + (cfg.Workspace("g2", "G", [lst.copies[1]]),)),
            "an empty group": lists.PersonalList("a", lst.copies, (cfg.Workspace("g", "G", []),)),
            "a member not on the list": lists.PersonalList("a", lst.copies[:1], (cfg.Workspace("g", "G", [P("x", "O/x", "x")]),)),
            "a bad name": lists.PersonalList("a", (P("../x", "O/x", "x"),)),
            "a bad repository": lists.PersonalList("a", (P("x", "nope", "x"),)),
            "a bad branch": lists.PersonalList("a", (P("x", "O/x", "x", branch="a..b"),)),
        }
        for why, bad in broken.items():
            with self.subTest(why), self.assertRaises(lists.ListError):
                lists.save(bad, self.dir)
        one = lists.PersonalList("a", lst.copies[:1], (cfg.Workspace("g", "G", [lst.copies[0]]),))
        lists.save(one, self.dir)                                   # a group of one copy is fine
        with self.assertRaises(lists.ListError):
            one.without_copy("web")                                 # in a group: take it out first
        self.assertEqual(lists.load("a", self.dir).group("g").label, "G")

    def test_parse_refuses_what_it_doesnt_read(self):
        for text in ("not json", "[]", '{"version": 2, "copies": []}', '{"version": 1, "copies": "x"}',
                     '{"version": 1, "copies": [{"name": "a", "repo": "O/a"}], "groups": [{"name": "g", "copies": ["b"]}]}'):
            with self.subTest(text), self.assertRaises(lists.ListError):
                lists.parse(text, "a")
        lst = lists.parse('{"version": 1, "copies": [{"name": "a", "repo": "O/a"}]}', "a")
        self.assertEqual((lst.copy("a").label, lst.copy("a").branch, lst.groups), ("a", "", ()))
        self.dir.mkdir()
        (self.dir / "bob.json").write_text("garbage")
        with self.assertRaisesRegex(lists.ListError, "bob.json"):
            lists.load("bob", self.dir)

    def test_free_name(self):
        self.assertEqual(lists.free_name(self.lst, "web"), "web-3", "web-2 is a copy too")
        self.assertEqual(lists.free_name(self.lst, "shop"), "shop-2", "a group's name is taken too")
        self.assertEqual(lists.free_name(self.lst, "new"), "new")
        self.assertEqual(lists.free_name(self.lst, "new", on_disk={"new", "new-2"}), "new-3", "a folder already there")

    def test_dict_round_trip(self):
        back = lists.PersonalList.from_dict(json.loads(json.dumps(self.lst.as_dict())))
        self.assertEqual(back, self.lst)

    def test_from_dict_leaves_out_what_isnt_a_name(self):
        lst = lists.PersonalList.from_dict({"account": "bob", "copies": [
            {"name": "../x", "repo": "O/x"}, {"name": "ok", "repo": "O/ok"}, "junk"],
            "groups": [{"name": "g", "copies": ["ok", "gone"]}, {"name": "", "copies": ["ok"]}]})
        self.assertEqual([p.name for p in lst.copies], ["ok"])
        self.assertEqual([g.name for g in lst.groups], ["g"])
        self.assertEqual([m.name for m in lst.group("g").members], ["ok"])

    def test_load_mine_is_the_running_account(self):
        lists.save(sample(lists.me()), self.dir)
        lst = lists.load_mine(self.dir)
        self.assertEqual(lst.unix, lists.me())
        self.assertEqual([s.name for s in lst.sessions], ["web", "shop", "solo"])

    def test_repos_in_use(self):
        lists.save(sample("alice"), self.dir)
        lists.save(lists.PersonalList("bob", (P("x", "Bob/thing", "x"),)), self.dir)
        (self.dir / "broken.json").write_text("{}")             # left out
        c = cfg.parse({"domain": "example.com", "project": [{"name": "w", "repo": "ORG/WEB"}, {"name": "c", "repo": "Cat/only"}]})
        self.assertEqual(lists.repos_in_use(c, self.dir), ["Bob/thing", "Cat/only", "Org/api", "ORG/WEB", "Other/solo"])


class ImportTests(unittest.TestCase):
    """Earlier releases' shared list into the catalog and each person's list (migration 0003,
    install.sh's catch-up), with the look into each person's ~/projects faked."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        root = self.root = Path(self.d.name)
        self.conf = root / "config.toml"
        self.conf.write_text('domain = "example.com"\nadmin_account = "tinyguy"\n\n[[project]]\nname = "kawmeetup-app"\n'
                             'repo = "Tim/kawmeetup-app"\nlabel = "KAW app"\n\n[[project]]\nname = "bot-bridge"\n'
                             'repo = "Tim/bot-bridge"\n')
        self.pd, self.gd = root / "projects.d", root / "groups.d"
        self.pd.mkdir()
        self.gd.mkdir()
        (self.pd / "kawmeetup-app-2.toml").write_text('name = "kawmeetup-app-2"\nrepo = "Tim/kawmeetup-app"\nbranch = "next"\n')
        (self.pd / "clarity.toml").write_text('name = "clarity-crm"\nrepo = "Tim/clarity-crm"\n')
        (self.gd / "kaw.toml").write_text('name = "kaw-meetup"\nlabel = "KAW"\nprojects = ["kawmeetup-app", "kawmeetup-app-2"]\n')
        self.cd, self.cgd, self.ld = root / "catalog.d", root / "catalog-groups.d", root / "lists"
        self.reg = root / "users.json"
        usr.Registry([usr.User("tim@example.com", "tim", "admin", "active"),
                      usr.User("pat@example.com", "pat", "member", "invited"),
                      usr.User("gone@example.com", "gone", "member", "revoked")], self.reg).save()
        self.homes = {"tim": {"kawmeetup-app", "kawmeetup-app-2", "kaw-meetup", "bot-bridge"},
                      "pat": {"clarity-crm"}, "tinyguy": {"bot-bridge"}}
        self.looked = []
        for p in (mock.patch.object(cfg, "PROJECTS_D", self.pd), mock.patch.object(cfg, "GROUPS_D", self.gd),
                  mock.patch.object(usr, "USERS_FILE", self.reg) if hasattr(usr, "USERS_FILE") else mock.patch.dict(os.environ, {}),
                  mock.patch.dict(os.environ, {"TINYGUY_USERS_FILE": str(self.reg)}),
                  mock.patch.object(lists, "_people", lambda c: [u for u in ("tim", "pat", "gone", "tinyguy") if u != "gone"])):
            p.start()
            self.addCleanup(p.stop)

    def tearDown(self):
        self.d.cleanup()

    def folders(self, unix, names):
        self.looked.append(unix)
        if unix == "broken":
            raise provision.AsUserError("no answer")
        return self.homes.get(unix, set()) & set(names)

    def run_import(self, **kw):
        return lists.import_legacy(self.conf, lists_dir=self.ld, catalog_d=self.cd, catalog_groups_d=self.cgd,
                                   folders=self.folders, log=lambda line: None, **kw)

    def snapshot(self):
        return {str(f): f.read_bytes() for d in (self.root,) for f in sorted(d.rglob("*")) if f.is_file()}

    def test_the_catalog_and_the_lists(self):
        before = {f: (self.root / f).read_bytes() for f in ("config.toml", "projects.d/clarity.toml", "groups.d/kaw.toml")}
        legacy = cfg.load_legacy(self.conf)
        note = self.run_import()
        self.assertIn("catalog: added 3 repositories and 1 groups", note)
        self.assertEqual(sorted(f.name for f in self.cd.iterdir()),
                         ["tim__bot-bridge.toml", "tim__clarity-crm.toml", "tim__kawmeetup-app.toml"])
        c = cfg.load(self.conf, catalog_d=self.cd, catalog_groups_d=self.cgd)
        self.assertEqual(c.catalog_entry("tim/kawmeetup-app").label, "KAW app")
        self.assertFalse(c.catalog_entry("tim/kawmeetup-app").read_only)
        self.assertEqual(c.catalog_group("kaw-meetup").repos, ("Tim/kawmeetup-app",))
        tim = lists.load("tim", self.ld)
        self.assertEqual([(p.name, p.branch, p.origin) for p in tim.copies],
                         [("kawmeetup-app", "", "migrated"), ("bot-bridge", "", "migrated"), ("kawmeetup-app-2", "next", "migrated")])
        g = tim.group("kaw-meetup")
        self.assertEqual(([m.name for m in g.members], g.catalog, g.label), (["kawmeetup-app", "kawmeetup-app-2"], "kaw-meetup", "KAW"))
        self.assertEqual([p.name for p in lists.load("pat", self.ld).copies], ["clarity-crm"], "an invited person too")
        self.assertEqual([p.name for p in lists.load("tinyguy", self.ld).copies], ["bot-bridge"], "the machine account")
        marker = json.loads((self.ld / lists.MARKER).read_text())
        self.assertEqual(sorted(marker), ["pat", "tim", "tinyguy"])
        self.assertIn("group:kaw-meetup", marker["tim"])
        # the shared list itself stays as it was, and reads the same
        for f, body in before.items():
            self.assertEqual((self.root / f).read_bytes(), body)
        self.assertEqual(cfg.load_legacy(self.conf), legacy)
        # again: nothing changes, and nobody's home is looked at
        snap, self.looked = self.snapshot(), []
        self.assertEqual(self.run_import(), "nothing to import (done before)")
        self.assertEqual(self.snapshot(), snap)
        self.assertEqual(self.looked, [])

    def test_after_install_removes_them_from_the_config(self):
        # groups.d's kaw-meetup names config.toml's kawmeetup-app; once install.sh has removed
        # [[project]] from config.toml, the catch-up still reads the rest, and changes nothing
        self.run_import()
        self.assertIn("removed", cfg.migrate_catalog(self.conf, catalog_d=self.cd, catalog_groups_d=self.cgd))
        with self.assertRaises(cfg.ConfigError):
            cfg.load_legacy(self.conf)                         # the earlier releases' reading refuses it
        snap = {k: v for k, v in self.snapshot().items() if "config.toml" not in k}
        self.assertEqual(self.run_import(), "nothing to import (done before)")
        self.assertEqual({k: v for k, v in self.snapshot().items() if "config.toml" not in k}, snap)

    def test_partial_groups_and_names_taken(self):
        self.homes["tim"] = {"kawmeetup-app-2", "kaw-meetup"}            # one member of the group
        lists.save(lists.PersonalList("tim", (P("bot-bridge", "Else/bot", "mine"),)), self.ld)
        self.run_import()
        tim = lists.load("tim", self.ld)
        self.assertEqual([p.name for p in tim.copies], ["bot-bridge", "kawmeetup-app-2"])
        self.assertEqual(tim.copy("bot-bridge").repo, "Else/bot", "a name already on the list stays as it is")
        self.assertEqual([m.name for m in tim.group("kaw-meetup").members], ["kawmeetup-app-2"])

    def test_catch_up_after_a_rollback(self):
        self.run_import()
        # the release before (after a failed upgrade) added a project; tim cloned it
        (self.pd / "late.toml").write_text('name = "late"\nrepo = "Tim/late"\n')
        self.homes["tim"].add("late")
        self.run_import()
        self.assertIn("late", [p.name for p in lists.load("tim", self.ld).copies])
        self.assertTrue((self.cd / "tim__late.toml").is_file())
        # a tombstone isn't written again; an entry looked at isn't added again
        e = cfg.parse_catalog_entry(__import__("tomllib").loads((self.cd / "tim__late.toml").read_text()))
        cfg.write_file(self.cd / "tim__late.toml", cfg.catalog_toml(e.__class__(**{**e.__dict__, "removed_at": 5})))
        snap = self.snapshot()
        self.run_import()
        self.assertEqual(self.snapshot(), snap)

    def test_a_home_that_cant_be_read_is_tried_again(self):
        self.homes["pat"] = set()
        with mock.patch.object(lists, "_people", lambda c: ["tim", "broken"]):
            self.run_import()
            self.assertNotIn("broken", json.loads((self.ld / lists.MARKER).read_text()))
            self.looked = []
            self.run_import()
            self.assertEqual(self.looked, ["broken"])

    def test_check_only_changes_nothing(self):
        snap = self.snapshot()
        note = self.run_import(check_only=True)
        self.assertIn("would add 3 repositories and 1 groups to the catalog", note)
        self.assertIn("to tim's list", note)
        self.assertEqual(self.snapshot(), snap)

    def test_no_shared_list(self):
        self.conf.write_text('domain = "example.com"\n')
        for f in (*self.pd.iterdir(), *self.gd.iterdir()):
            f.unlink()
        self.assertEqual(self.run_import(), "no repositories on the earlier shared list")
        self.assertFalse(self.cd.exists() or self.ld.exists())


class RemoveFromConfigTests(unittest.TestCase):
    """install.sh's last step: config.toml's [[project]] / [[workspace]] out, once the catalog
    has them; everything else byte for byte."""

    TEXT = ('# My machine\ndomain = "example.com"\nadmin_account = "tinyguy"\n\n[agents]\ncodex = true # on\n\n'
            '# the repositories\n[[project]]\nname = "web"   # the web\nrepo = "Org/web"\nlabel = """Web\napp"""\n\n'
            '[project.env]\nOLD = "1"\n\n[[project]]\nname = "api"\nrepo = "Org/api"\nenv = { A = "1" }\n\n'
            '[reboot]\nauto = false\n\n[[workspace]]\nname = "shop"\nprojects = ["web",\n  "api"]\n# trailing note\n')

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        root = Path(self.d.name)
        self.conf = root / "config.toml"
        self.conf.write_text(self.TEXT)
        self.cd, self.cgd = root / "catalog.d", root / "catalog-groups.d"

    def tearDown(self):
        self.d.cleanup()

    def migrate(self, check=False):
        return cfg.migrate_catalog(self.conf, check=check, catalog_d=self.cd, catalog_groups_d=self.cgd)

    def test_refused_until_the_catalog_has_them(self):
        self.assertIn("not in the catalog yet: Org/web, Org/api, group shop", self.migrate(check=True))
        with self.assertRaisesRegex(cfg.ConfigError, "not in the catalog yet"):
            self.migrate()
        self.assertEqual(self.conf.read_text(), self.TEXT)

    def test_removed_and_the_rest_kept(self):
        for repo in ("org/WEB", "Org/api"):
            cfg.write_file(cfg.catalog_file(repo, self.cd), cfg.catalog_toml(cfg.CatalogEntry(repo, "x")))
        cfg.write_file(cfg.catalog_group_file("shop", self.cgd),
                       cfg.catalog_group_toml(cfg.CatalogGroup("shop", "Shop", ("Org/web",))))
        self.assertIn("would remove", self.migrate(check=True))
        self.assertEqual(self.conf.read_text(), self.TEXT)
        self.assertIn("removed [[project]] and [[workspace]]", self.migrate())
        self.assertEqual(self.conf.read_text(),
                         '# My machine\ndomain = "example.com"\nadmin_account = "tinyguy"\n\n[agents]\ncodex = true # on\n\n'
                         '# the repositories\n\n\n\n[reboot]\nauto = false\n\n# trailing note\n')
        bak = self.conf.with_name("config.toml.lists.bak")
        self.assertEqual((bak.read_text(), stat.S_IMODE(bak.stat().st_mode)), (self.TEXT, 0o600))
        self.assertEqual(self.migrate(), "", "again: nothing to do")
        c = cfg.load(self.conf, catalog_d=self.cd, catalog_groups_d=self.cgd)
        self.assertEqual(sorted(e.repo for e in c.catalog), ["Org/api", "org/WEB"])

    def test_a_file_without_them(self):
        self.conf.write_text('domain = "example.com"\n')
        self.assertEqual((self.migrate(check=True), self.migrate()), ("", ""))


class HelperListTests(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        root = Path(self.d.name)
        self.reg_path = root / "users.json"
        self.ld = root / "lists"
        self.people = [usr.User("alice@example.com", "alice", "admin", "active"),
                       usr.User("bob@example.com", "bob", "member", "active"),
                       usr.User("new@example.com", "new", "member", "invited")]
        usr.Registry(self.people, self.reg_path).save()
        lists.save(sample("alice"), self.ld)
        lists.save(lists.PersonalList("bob", (P("solo", "Other/solo", "Solo"),)), self.ld)
        lists.save(lists.PersonalList("tinyguy", (P("machine", "Org/machine", "machine"),)), self.ld)
        self.conf = cfg.parse({"domain": "example.com", "admin_account": "tinyguy",
                               "project": [{"name": "c", "repo": "Cat/one"}]})
        self.h = provision.Helper(load_config=lambda: self.conf, registry_path=self.reg_path, dry_run=True, lists_dir=self.ld)

    def tearDown(self):
        self.d.cleanup()

    def test_list_and_known_repos(self):
        alice = self.people[0]
        self.assertEqual(self.h._list(alice), sample("alice"))
        self.assertEqual(self.h._list("bob").copies[0].name, "solo")
        self.assertEqual(self.h._known_repos(alice), ["Cat/one", "Org/api", "Org/web", "Other/solo"])
        self.assertEqual(self.h._known_repos("bob"), ["Cat/one", "Other/solo"])
        self.assertEqual(self.h._known_repos(None), ["Cat/one"], "the catalog only")
        self.assertEqual(self.h._repos_in_use(), ["Cat/one", "Org/api", "Org/machine", "Org/web", "Other/solo"])

    def test_my_list(self):
        self.assertIn("my_list", provision.Helper.READ_ONLY_OPS)
        a = self.h.handle({"op": "my_list", "login": "alice@example.com"})
        b = self.h.handle({"op": "my_list", "login": "BOB@example.com"})
        self.assertEqual((a["ok"], a["account"], b["account"]), (True, "alice", "bob"))
        self.assertEqual([x["name"] for x in a["copies"]], ["web", "api", "web-2", "solo"])
        self.assertEqual([x["name"] for x in b["copies"]], ["solo"])
        self.assertEqual(a["groups"][0]["copies"], ["api", "web-2"])
        self.assertEqual(a["copies"][0]["origin"], "catalog")
        for login in ("new@example.com", "nobody@example.com"):
            with self.subTest(login), self.assertRaises(provision.Refused):
                self.h.handle({"op": "my_list", "login": login})

    def test_my_list_before_any_admin(self):
        # The machine's owner gets in as the machine account until an admin is listed.
        usr.Registry([usr.User("new@example.com", "new", "member", "invited")], self.reg_path).save()
        r = self.h.handle({"op": "my_list", "login": "owner@example.com"})
        self.assertEqual((r["account"], [x["name"] for x in r["copies"]]), ("tinyguy", ["machine"]))

    def test_a_broken_list_is_a_refusal(self):
        (self.ld / "bob.json").write_text("{")
        with self.assertRaisesRegex(provision.Refused, "your list doesn't load"):
            self.h.handle({"op": "my_list", "login": "bob@example.com"})

    def test_names_go_through_the_list(self):
        with mock.patch.object(provision, "audit"):
            seen = []
            real = self.h._list

            def spy(u, c=None):
                seen.append(u if isinstance(u, str) else u.unix)
                return real(u, c)
            with mock.patch.object(self.h, "_list", spy):
                self.assertEqual(self.h.handle({"op": "agents_session", "login": "alice@example.com", "name": "api"})["session"],
                                 "claude-shop")
                with self.assertRaises(provision.Refused):        # bob has no web
                    self.h.handle({"op": "agents_session", "login": "bob@example.com", "name": "web"})
                self.assertTrue(self.h.handle({"op": "rc", "login": "alice@example.com", "name": "shop", "on": "off"})["ok"])
                self.assertEqual(self.h.handle({"op": "options_get", "login": "alice@example.com", "name": "web"})["repo"],
                                 "Org/web")
            self.assertEqual(set(seen), {"alice", "bob"})


class StateTests(unittest.TestCase):
    """/api/state: each person's own, from their list, kept STATE_TTL per person."""

    def setUp(self):
        self.asked = []
        mine = {"alice@example.com": sample("alice"),
                "bob@example.com": lists.PersonalList("bob", (P("solo", "Other/solo", "Solo"),))}

        def load_list(login):
            self.asked.append(login)
            if login not in mine:
                raise server.ListError("finish the account step first")
            return mine[login]
        self.state = server.State(load_list=load_list)

    def test_two_people_get_their_own(self):
        a = self.state.get("alice", "alice@example.com")
        b = self.state.get("bob", "bob@example.com")
        self.assertEqual([s["name"] for s in a["sessions"]], ["web", "shop", "solo"])
        self.assertEqual([s["name"] for s in b["sessions"]], ["solo"])
        self.assertEqual([p["name"] for p in b["projects"]], ["solo"])
        self.assertEqual({p["name"]: p["session"] for p in a["projects"]}["web-2"], "shop")
        self.assertEqual({p["name"]: p["origin"] for p in a["projects"]}["solo"], "github")
        self.assertEqual([s["catalog"] for s in a["sessions"]], ["", "shop", ""])
        self.assertNotIn("error", a)

    def test_kept_per_person(self):
        self.state.get("alice", "alice@example.com")
        self.state.get("alice", "alice@example.com")
        self.state.get("bob", "bob@example.com")
        self.assertEqual(self.asked, ["alice@example.com", "bob@example.com"])
        with mock.patch.object(server, "STATE_TTL", -1):
            self.state.get("alice", "alice@example.com")
        self.assertEqual(self.asked[-1], "alice@example.com")
        self.assertEqual(len(self.asked), 3)

    def test_a_change_to_the_list_is_shown_at_once(self):
        self.state.get("alice", "alice@example.com")
        self.state.get("bob", "bob@example.com")
        self.state.forget("ALICE@example.com")              # alice added a copy
        self.state.get("alice", "alice@example.com")
        self.state.get("bob", "bob@example.com")
        self.assertEqual(self.asked, ["alice@example.com", "bob@example.com", "alice@example.com"])
        self.assertTrue({"project_add", "project_remove", "group_create", "group_update", "group_remove"}
                        <= server.Handler.LIST_OPS)

    def test_a_refusal_is_the_pages_error(self):
        st = self.state.get("new", "new@example.com")
        self.assertEqual((st["error"], st["projects"], st["sessions"]), ("finish the account step first", [], []))

    def test_wired_to_the_helper(self):
        d = tempfile.TemporaryDirectory()
        self.addCleanup(d.cleanup)
        reg, ld = Path(d.name) / "users.json", Path(d.name) / "lists"
        usr.Registry([usr.User("alice@example.com", "alice", "admin", "active"),
                      usr.User("bob@example.com", "bob", "member", "active")], reg).save()
        lists.save(sample("alice"), ld)
        conf = cfg.parse({"domain": "example.com"})
        h = provision.Helper(load_config=lambda: conf, registry_path=reg, dry_run=True, lists_dir=ld)
        with mock.patch.object(server.provision, "request", lambda payload, timeout=None: h.handle(payload)), \
                mock.patch.object(server.cfg, "load", lambda: conf):
            st = server.State()
            a, b = st.get("alice", "alice@example.com"), st.get("bob", "bob@example.com")
        self.assertEqual([s["name"] for s in a["sessions"]], ["web", "shop", "solo"])
        self.assertEqual(b["sessions"], [], "bob hasn't added anything: an empty list")

    def test_the_helper_not_answering(self):
        def gone(payload, timeout=None):
            raise FileNotFoundError("/run/tinyguy/provision.sock")
        with mock.patch.object(server.provision, "request", gone):
            st = server.State().get("alice", "alice@example.com")
        self.assertIn("tinyguy-provision", st["error"])


class StateHttpTests(unittest.TestCase):
    """GET /api/state answers with the list of the person Caddy names (X-Tinyguy-User,
    X-Tailnet-User)."""

    @classmethod
    def setUpClass(cls):
        handler = type("H", (server.Handler,), {})
        handler.state = server.State(load_list=lambda login: lists.PersonalList(
            login.split("@")[0], (P(login.split("@")[0] + "-web", "Org/web", "Web"),)))
        cls.srv = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()
        cls.srv.server_close()

    def names(self, login, unix):
        conn = http.client.HTTPConnection("127.0.0.1", self.srv.server_address[1], timeout=5)
        conn.request("GET", "/api/state", headers={"X-Tailnet-User": login, "X-Tinyguy-User": unix})
        body = json.loads(conn.getresponse().read())
        conn.close()
        return [p["name"] for p in body["projects"]]

    def test_each_person_their_own(self):
        self.assertEqual(self.names("alice@example.com", "alice"), ["alice-web"])
        self.assertEqual(self.names("bob@example.com", "bob"), ["bob-web"])


if __name__ == "__main__":
    unittest.main()
