"""The account helper's Remote Control name operations (lib/tinyguy/provision.py): rc_names,
rc_names_get and rc_prefix; the machine prefix in system_get; the names in copies and
rc_status; a group's rc_name kept by group_update. remotecontrol.u_sync, which runs as the
person, is a fake here.

Run: python3 -m unittest tests.test_rcnames_ops
"""

import json
import sys
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401
from tinyguy import lists, provision  # noqa: E402
from tinyguy import config as cfg  # noqa: E402
from tinyguy import remotecontrol as rcs  # noqa: E402
from test_agents import ADMIN, MEMBER, HelperCase  # noqa: E402

NOW = 1_000_000
PAT = {"login": "pat@example.com"}


class Case(HelperCase):
    """pat's list: web and web-2 (acme/web), api (acme/api), and the group g (label "Shop")
    holding lib. u_sync's fake: each copy's branch is "main"; `running` holds the titles of
    the running sessions; `on` the names with Remote Control on."""

    def setUp(self):
        super().setUp()
        lst = lists.PersonalList("pat", (cfg.Project("web", "acme/web", "web"), cfg.Project("web-2", "acme/web", "web"),
                                         cfg.Project("api", "acme/api", "api"), cfg.Project("lib", "acme/lib", "lib")))
        lists.save(lst.with_group(cfg.Workspace("g", "Shop", [lst.copy("lib")])), self.lists_dir)
        self.h.dry_run = False
        self.h._home = lambda u: Path("/home/" + (u if isinstance(u, str) else u.unix))
        self.on, self.running, self.calls, self.broken = {"web", "g"}, {}, [], set()

        def run_as(unix, fn, *args, timeout=120):
            if fn is rcs.u_facts:
                home, names = args
                return {n: {"on": n in self.on} for n in names}
            self.assertIs(fn, rcs.u_sync)
            home, sp, rename = args
            json.dumps(sp)                       # what run_as sends goes through JSON
            self.assertEqual(home, f"/home/{unix}")
            if unix in self.broken:
                raise provision.AsUserError("no tmux")
            self.calls.append((unix, sp, rename))
            out = {}
            for n, e in sp.items():
                parts = list(e["parts"])
                if e["kind"] == "copy" and not parts[2]:
                    parts[2] = "main"
                out[n] = {"want": rcs.SEP.join(x for x in parts if x), "on": n in self.on}
                if e["kind"] == "copy":          # the branch, for copy_default, with a copy name set too
                    out[n]["branch"] = "main"
                if n in self.running:
                    if rename:
                        self.running[n] = out[n]["want"]
                    out[n]["now"] = self.running[n]
                    if out[n]["now"] != out[n]["want"]:
                        out[n]["pending"] = True
            return out
        for target, name, fake in ((provision, "run_as", run_as), (provision.time, "time", lambda: NOW),
                                   (provision, "account_exists", lambda unix: True)):
            p = mock.patch.object(target, name, side_effect=fake)
            p.start()
            self.addCleanup(p.stop)

    def mine(self) -> lists.PersonalList:
        return lists.load("pat", self.lists_dir)


class NamesGet(Case):
    def test_copy(self):
        r = self.h.handle({"op": "rc_names_get", **PAT, "name": "web"})
        self.assertEqual(r, {"ok": True, "name": "web", "kind": "copy", "machine": "example", "repo": "acme/web",
                             "prefix": "", "prefix_default": "web", "copy_name": "", "copy_default": "main",
                             "title": "example · web · main", "on": True})
        self.assertEqual([c[2] for c in self.calls], [False])
        self.assertIn("rc_names_get", provision.Helper.READ_ONLY_OPS)
        self.assertNotIn("rc_names", provision.Helper.READ_ONLY_OPS)

    def test_group_and_running(self):
        self.running["g"] = "tg-pat-g"
        r = self.h.handle({"op": "rc_names_get", **PAT, "name": "g"})
        self.assertEqual(r, {"ok": True, "name": "g", "kind": "group", "machine": "example", "prefix": "",
                             "prefix_default": "Shop", "title": "example · Shop", "now": "tg-pat-g",
                             "pending": True, "on": True})
        self.assertEqual(self.running["g"], "tg-pat-g")          # nothing renamed

    def test_refused(self):
        for name, says in (("lib", "is in the group Shop"), ("nope", "no copy or group called nope"),
                           ("", "no copy or group called")):
            with self.subTest(name), self.assertRaises(provision.Refused) as e:
                self.h.handle({"op": "rc_names_get", **PAT, "name": name})
            self.assertIn(says, str(e.exception))
        with self.assertRaises(provision.Refused):
            self.h.handle({"op": "rc_names_get", "login": "nobody@example.com", "name": "web"})


class NamesSet(Case):
    def test_copy_parts(self):
        self.running["web"] = "tg-pat-web"
        r = self.h.handle({"op": "rc_names", **PAT, "name": "web", "repo_prefix": "  Shop   front ", "copy_name": "fix"})
        lst = self.mine()
        self.assertEqual(lst.repo_name("ACME/web"), "Shop front")
        self.assertEqual((lst.copy("web").rc_name, lst.copy("web-2").rc_name), ("fix", ""))
        self.assertEqual((r["prefix"], r["copy_name"], r["copy_default"]), ("Shop front", "fix", "main"))
        self.assertEqual((r["title"], r["now"], r["on"]), ("example · Shop front · fix", "example · Shop front · fix", True))
        self.assertNotIn("pending", r)
        unix, sp, rename = self.calls[-1]
        self.assertTrue(rename)
        self.assertEqual(sp["web-2"]["parts"], ["example", "Shop front", ""])    # every copy of the repository
        self.assertNotIn("lib", sp)                                               # a group member has none
        self.assertIn("names web repo_prefix='Shop front' copy_name='fix' account=pat",
                      " ".join(map(str, self.audit.call_args.args)))

    def test_default_and_left_out(self):
        self.h.handle({"op": "rc_names", **PAT, "name": "web", "repo_prefix": "front", "copy_name": "fix"})
        self.h.handle({"op": "rc_names", **PAT, "name": "web", "copy_name": None})
        lst = self.mine()
        self.assertEqual((lst.repo_name("acme/web"), lst.copy("web").rc_name), ("front", ""))
        r = self.h.handle({"op": "rc_names", **PAT, "name": "web", "repo_prefix": ""})
        self.assertEqual((self.mine().repo_names, r["title"]), ((), "example · web · main"))

    def test_group(self):
        r = self.h.handle({"op": "rc_names", **PAT, "name": "g", "group_prefix": "Store"})
        self.assertEqual(self.mine().group("g").rc_name, "Store")
        self.assertEqual((r["prefix"], r["prefix_default"], r["title"]), ("Store", "Shop", "example · Store"))

    def test_refused(self):
        bad = ({"name": "web", "copy_name": "x" * (cfg.RC_PART_MAX + 1)}, {"name": "web", "copy_name": "a\nb"},
               {"name": "web", "copy_name": 5}, {"name": "web", "repo_prefix": ["x"]},
               {"name": "web", "copy_name": "a\x1b[2Jb"}, {"name": "web", "copy_name": "a\ud800"},
               {"name": "web", "group_prefix": "x"}, {"name": "g", "copy_name": "x"},
               {"name": "g", "repo_prefix": "x"}, {"name": "lib", "copy_name": "x"}, {"name": "nope", "copy_name": "x"})
        before = (self.lists_dir / "pat.json").read_text()
        for b in bad:
            with self.subTest(b), self.assertRaises(provision.Refused):
                self.h.handle({"op": "rc_names", **PAT, **b})
        self.assertEqual((self.lists_dir / "pat.json").read_text(), before)
        self.assertEqual(self.calls, [])

    def test_saved_when_the_rename_fails(self):
        self.broken.add("pat")
        r = self.h.handle({"op": "rc_names", **PAT, "name": "web", "copy_name": "fix"})
        self.assertEqual(self.mine().copy("web").rc_name, "fix")
        self.assertEqual((r["ok"], r["copy_name"], r["title"], r["on"]), (True, "fix", "", False))

    def test_dry_run(self):
        self.h.dry_run = True
        r = self.h.handle({"op": "rc_names", **PAT, "name": "web", "copy_name": "fix"})
        self.assertEqual((r["copy_name"], r["copy_default"], r["title"]), ("fix", "web", ""))
        self.assertEqual(self.calls, [])


class Prefix(Case):
    def test_admins_only(self):
        for who in (MEMBER, {"actor": "", "role": "admin"}):
            with self.subTest(who), self.assertRaises(provision.Refused):
                self.h.handle({"op": "rc_prefix", **who, "prefix": "x"})
        self.assertEqual(self.conf.read_text(), self.text)

    def test_set_and_back_to_default(self):
        self.running["web"] = "example · web · main"
        r = self.h.handle({"op": "rc_prefix", **ADMIN, "prefix": " home  lab "})
        self.assertEqual(r, {"ok": True, "prefix": "home lab", "default": "example", "effective": "home lab",
                             "renamed": 1, "pending": 0, "failed": 0})
        self.assertTrue(self.conf.read_text().startswith(self.text))             # the rest of the file stays
        self.assertEqual(cfg.load(self.conf).remote_control.prefix, "home lab")
        self.assertEqual((self.conf.parent / "config.toml.bak").read_text(), self.text)
        self.assertEqual(self.running["web"], "home lab · web · main")
        self.assertEqual([(c[0], c[2]) for c in self.calls], [("pat", True)])
        self.assertIn("prefix 'home lab' (was '')", " ".join(map(str, self.audit.call_args.args)))
        r = self.h.handle({"op": "rc_prefix", **ADMIN, "prefix": ""})
        self.assertEqual((r["prefix"], r["effective"]), ("", "example"))
        self.assertEqual(cfg.load(self.conf).remote_control.prefix, "")

    def test_default_writes_nothing(self):
        r = self.h.handle({"op": "rc_prefix", **ADMIN, "prefix": None})
        self.assertEqual((r["prefix"], r["renamed"]), ("", 0))
        self.assertEqual(self.conf.read_text(), self.text)
        self.assertFalse((self.conf.parent / "config.toml.bak").exists())
        self.assertEqual(self.calls, [])

    def test_one_failure_is_counted(self):
        reg = provision.usr.Registry.load(self.reg_path)
        reg.users.append(provision.usr.User(login="sam@example.com", unix="sam", role="member", status="active"))
        reg.save()
        lists.save(lists.PersonalList("sam", (cfg.Project("web", "acme/web", "web"),)), self.lists_dir)
        self.broken.add("pat")
        r = self.h.handle({"op": "rc_prefix", **ADMIN, "prefix": "lab"})
        self.assertEqual((r["failed"], [c[0] for c in self.calls]), (1, ["sam"]))

    def test_refused(self):
        for bad in ("x" * (cfg.RC_PART_MAX + 1), "a\tb", 3):
            with self.subTest(bad), self.assertRaises(provision.Refused):
                self.h.handle({"op": "rc_prefix", **ADMIN, "prefix": bad})
        self.assertEqual(self.conf.read_text(), self.text)

    def test_system_get(self):
        self.h.dry_run = True
        r = self.h.handle({"op": "system_get", **ADMIN})
        self.assertEqual(r["remote_control"], {"prefix": "", "default": "example"})
        self.h.handle({"op": "rc_prefix", **ADMIN, "prefix": "lab"})
        self.assertEqual(self.h.handle({"op": "system_get", **ADMIN})["remote_control"],
                         {"prefix": "lab", "default": "example"})


class Shown(Case):
    def test_copies_entries(self):
        self.running.update(web="tg-pat-web", g="example · Shop")
        out = {"web": {"rc": "active"}, "web-2": {"rc": "off"}, "api": {"rc": "off"}, "lib": {"exists": False},
               "g": {"rc": "active"}}
        self.h._rc_names_into(self.h._active(PAT), self.mine(), self.h.config(), out)
        self.assertEqual(out["web"], {"rc": "active", "rc_name": "example · web · main"})     # renamed
        self.assertEqual(out["g"], {"rc": "active", "rc_name": "example · Shop"})
        self.assertEqual((out["web-2"], out["api"]), ({"rc": "off"}, {"rc": "off"}))

    def test_copies_entries_pending(self):
        self.running["web"] = "tg-pat-web"
        with mock.patch.object(self.h, "_rc_sync", return_value={
                "web": {"want": "example · web · main", "now": "tg-pat-web", "pending": True, "on": True}}):
            out = {"web": {"rc": "active"}}
            self.h._rc_names_into(self.h._active(PAT), self.mine(), self.h.config(), out)
        self.assertEqual(out["web"], {"rc": "active", "rc_name": "tg-pat-web", "rc_name_next": "example · web · main"})

    def test_copies_entries_failure(self):
        self.broken.add("pat")
        out = {"web": {"rc": "active"}}
        self.h._rc_names_into(self.h._active(PAT), self.mine(), self.h.config(), out)
        self.assertEqual(out, {"web": {"rc": "active"}})

    def test_rc_status(self):
        r = self.h.handle({"op": "rc_status", **PAT})
        s = r["sessions"]
        self.assertEqual(s["web"]["session_name"], "example · web · main")
        self.assertEqual((s["lib"]["session_name"], s["lib"]["group"]), ("example · Shop", "g"))   # the group's
        self.assertEqual(s["g"]["session_name"], "example · Shop")
        self.assertEqual([c[2] for c in self.calls], [False])

    def test_rc_status_failure(self):
        self.broken.add("pat")
        r = self.h.handle({"op": "rc_status", **PAT, "name": "web"})
        self.assertEqual(r["sessions"]["web"]["state"], "offline")


class GroupUpdate(Case):
    def test_keeps_rc_name(self):
        self.h.dry_run = True
        self.h.handle({"op": "rc_names", **PAT, "name": "g", "group_prefix": "Store"})
        with mock.patch.object(self.h, "_on_disk", return_value=[]), \
                mock.patch.object(self.h, "_sync_group", return_value=[]):
            self.h.handle({"op": "group_update", **PAT, "name": "g", "label": "Shop 2", "add": "api"})
        w = self.mine().groups[0]
        self.assertEqual((w.label, w.rc_name, [m.name for m in w.members]), ("Shop 2", "Store", ["lib", "api"]))


if __name__ == "__main__":
    unittest.main()
