"""Each person's list (lib/tinyguy/lists.py), the helper's `_list`, `_known_repos` and
`my_list`, and the dashboard's /api/state, built per person.

Run: python3 -m unittest discover -s tests
"""

import http.client
import json
import os
import pwd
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

CONF = {
    "domain": "example.com",
    "admin_account": "tinyguy",
    "project": [
        {"name": "web", "repo": "Org/web", "label": "Web"},
        {"name": "api", "repo": "Org/api"},
        {"name": "web-2", "repo": "org/WEB", "branch": "next"},      # the same repository, spelled otherwise
        {"name": "solo", "repo": "Other/solo"},
    ],
    "workspace": [{"name": "shop", "label": "Shop", "projects": ["api", "web-2"]}],
}


def shared() -> cfg.Config:
    return cfg.parse(json.loads(json.dumps(CONF)))


class PersonalListTests(unittest.TestCase):
    def setUp(self):
        self.lst = lists.PersonalList.from_config("alice", shared())

    def test_accessors(self):
        lst = self.lst
        self.assertEqual(lst.unix, "alice")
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

    def test_the_same_as_the_shared_list(self):
        # Every person's list is the machine's shared list: the same sessions as the config's.
        c = shared()
        for unix in ("alice", "bob"):
            lst = lists.load(unix, c)
            self.assertEqual(lst.sessions, c.sessions)
            self.assertEqual(lst.copies, tuple(c.projects))
        self.assertEqual(lists.catalog_repos(c), ["Org/web", "Org/api", "Other/solo"])

    def test_load_mine_is_the_running_account(self):
        lst = lists.load_mine(shared())
        self.assertEqual(lst.unix, pwd.getpwuid(os.getuid()).pw_name)
        self.assertEqual([s.name for s in lst.sessions], ["web", "shop", "solo"])

    def test_load_reads_the_machine_config(self):
        with tempfile.TemporaryDirectory() as d:
            f = Path(d) / "m.toml"
            f.write_text('domain = "example.com"\n[[project]]\nname = "x"\nrepo = "O/x"\n')
            with mock.patch.dict(os.environ, {"TINYGUY_CONFIG": str(f)}):
                self.assertEqual([p.name for p in lists.load_mine().copies], ["x"])

    def test_dict_round_trip(self):
        back = lists.PersonalList.from_dict(json.loads(json.dumps(self.lst.as_dict())))
        self.assertEqual(back.unix, "alice")
        self.assertEqual(back.copies, self.lst.copies)
        self.assertEqual([(s.name, s.label) for s in back.sessions], [(s.name, s.label) for s in self.lst.sessions])
        self.assertEqual([m.name for m in back.group("shop").members], ["api", "web-2"])
        self.assertEqual(back.copy("web-2").branch, "next")

    def test_from_dict_leaves_out_what_isnt_a_name(self):
        lst = lists.PersonalList.from_dict({"account": "bob", "copies": [
            {"name": "../x", "repo": "O/x"}, {"name": "ok", "repo": "O/ok"}, "junk"],
            "groups": [{"name": "g", "copies": ["ok", "gone"]}, {"name": "", "copies": ["ok"]}]})
        self.assertEqual([p.name for p in lst.copies], ["ok"])
        self.assertEqual([g.name for g in lst.groups], ["g"])
        self.assertEqual([m.name for m in lst.group("g").members], ["ok"])


class HelperListTests(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.reg_path = Path(self.d.name) / "users.json"
        self.people = [usr.User("alice@example.com", "alice", "admin", "active"),
                       usr.User("bob@example.com", "bob", "member", "active"),
                       usr.User("new@example.com", "new", "member", "invited")]
        usr.Registry(self.people, self.reg_path).save()
        self.h = provision.Helper(load_config=shared, registry_path=self.reg_path, dry_run=True)

    def tearDown(self):
        self.d.cleanup()

    def test_list_and_known_repos(self):
        alice = self.people[0]
        self.assertEqual(self.h._list(alice).unix, "alice")
        self.assertEqual(self.h._list("bob").unix, "bob")
        self.assertEqual(self.h._list(alice).sessions, shared().sessions)
        self.assertEqual(self.h._known_repos(alice), ["Org/api", "Org/web", "Other/solo"])
        self.assertEqual(self.h._known_repos(None), ["Org/api", "Org/web", "Other/solo"])

    def test_my_list(self):
        self.assertIn("my_list", provision.Helper.READ_ONLY_OPS)
        a = self.h.handle({"op": "my_list", "login": "alice@example.com"})
        b = self.h.handle({"op": "my_list", "login": "BOB@example.com"})
        self.assertEqual((a["ok"], a["account"], b["account"]), (True, "alice", "bob"))
        self.assertEqual(a["copies"], b["copies"], "both lists are the shared list")
        self.assertEqual([x["name"] for x in a["copies"]], ["web", "api", "web-2", "solo"])
        self.assertEqual(a["groups"][0]["copies"], ["api", "web-2"])
        for login in ("new@example.com", "nobody@example.com"):
            with self.subTest(login), self.assertRaises(provision.Refused):
                self.h.handle({"op": "my_list", "login": login})

    def test_my_list_before_any_admin(self):
        # The machine's owner gets in as the machine account until an admin is listed.
        usr.Registry([usr.User("new@example.com", "new", "member", "invited")], self.reg_path).save()
        r = self.h.handle({"op": "my_list", "login": "owner@example.com"})
        self.assertEqual(r["account"], "tinyguy")
        self.assertEqual([x["name"] for x in r["copies"]], ["web", "api", "web-2", "solo"])

    def test_names_go_through_the_list(self):
        with mock.patch.object(provision, "audit"):
            seen = []
            real = self.h._list

            def spy(u, c=None):
                seen.append(u if isinstance(u, str) else u.unix)
                return real(u, c)
            with mock.patch.object(self.h, "_list", spy):
                self.assertEqual(self.h.handle({"op": "agents_session", "login": "bob@example.com", "name": "api"})["session"],
                                 "claude-shop")
                with self.assertRaises(provision.Refused):
                    self.h.handle({"op": "agents_session", "login": "bob@example.com", "name": "nope"})
                self.assertTrue(self.h.handle({"op": "rc", "login": "bob@example.com", "name": "shop", "on": "off"})["ok"])
                self.assertEqual(self.h.handle({"op": "options_get", "login": "bob@example.com", "name": "web"})["repo"],
                                 "Org/web")
            self.assertEqual(set(seen), {"bob"})


class StateTests(unittest.TestCase):
    """/api/state: each person's own, from their list, kept STATE_TTL per person."""

    def setUp(self):
        self.asked = []
        mine = {"alice@example.com": lists.PersonalList.from_config("alice", shared()),
                "bob@example.com": lists.PersonalList("bob", (cfg.Project("solo", "Other/solo", "Solo"),))}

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

    def test_a_refusal_is_the_pages_error(self):
        st = self.state.get("new", "new@example.com")
        self.assertEqual((st["error"], st["projects"], st["sessions"]), ("finish the account step first", [], []))

    def test_today_both_see_the_shared_list(self):
        # Wired to the helper's my_list: everyone's list is the shared one.
        d = tempfile.TemporaryDirectory()
        self.addCleanup(d.cleanup)
        reg = Path(d.name) / "users.json"
        usr.Registry([usr.User("alice@example.com", "alice", "admin", "active"),
                      usr.User("bob@example.com", "bob", "member", "active")], reg).save()
        h = provision.Helper(load_config=shared, registry_path=reg, dry_run=True)
        with mock.patch.object(server.provision, "request", lambda payload, timeout=None: h.handle(payload)), \
                mock.patch.object(server.cfg, "load", shared):
            st = server.State()
            a, b = st.get("alice", "alice@example.com"), st.get("bob", "bob@example.com")
        self.assertEqual(a["sessions"], b["sessions"])
        self.assertEqual(a["sessions"], server.build_state(shared())["sessions"])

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
            login.split("@")[0], (cfg.Project(login.split("@")[0] + "-web", "Org/web", "Web"),)))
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
