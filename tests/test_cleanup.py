"""Removing your own copy, and cleanup (lib/tinyguy/cleanup.py, the account helper's copy_* and
cleanup_* operations): the blocking check and the drill-down on real git repositories, the
mark and Keep, the cleanup run with a fake docker, the recheck, leftovers, port slots, removed
catalog entries, and the settings on fresh and upgraded machines.

Run: python3 -m unittest discover -s tests
"""

import json
import os
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "dashboard"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401

from tinyguy import cleanup  # noqa: E402
from tinyguy import config as cfg  # noqa: E402
from tinyguy import lists  # noqa: E402
from tinyguy import provision  # noqa: E402
from tinyguy import users as usr  # noqa: E402

GIT_ENV = {**os.environ, "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t",
           "GIT_COMMITTER_EMAIL": "t@example.com", "GIT_CONFIG_NOSYSTEM": "1"}


def git(cwd: Path, *args: str) -> str:
    return subprocess.run(["git", *args], cwd=cwd, env=GIT_ENV, check=True, capture_output=True, text=True).stdout


def pushed_clone(root: Path, name: str, files: dict | None = None) -> Path:
    """A bare origin and a clone of it at root/<name>, with one commit pushed (main)."""
    origin = root / ".origins" / f"{name}.git"
    origin.parent.mkdir(parents=True, exist_ok=True)
    root.mkdir(parents=True, exist_ok=True)
    git(root, "init", "-q", "--bare", "-b", "main", str(origin))
    copy = root / name
    git(root, "clone", "-q", str(origin), str(copy))
    git(copy, "checkout", "-q", "-B", "main")
    for rel, text in (files or {"README.md": "one\ntwo\n"}).items():
        (copy / rel).parent.mkdir(parents=True, exist_ok=True)
        (copy / rel).write_text(text)
    (copy / ".gitignore").write_text("ignored/\n")
    git(copy, "add", "-A")
    git(copy, "commit", "-qm", "first")
    git(copy, "push", "-q", "-u", "origin", "main")
    return copy


def inline_run_as(unix, fn, *args, timeout=120):
    provision._fn_ref(fn)
    return json.loads(json.dumps(fn(*json.loads(json.dumps(list(args))))))


class BlockerTests(unittest.TestCase):
    """What blocks removing a copy, on real repositories."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.root = Path(self.d.name)
        self.copy = pushed_clone(self.root, "web")

    def tearDown(self):
        self.d.cleanup()

    def b(self):
        return cleanup.blockers(self.copy)

    def test_clean(self):
        (self.copy / "ignored").mkdir()
        (self.copy / "ignored" / "cache.bin").write_text("x")       # git ignores it: it doesn't count
        b = self.b()
        self.assertFalse(b["blocked"])
        self.assertEqual((b["working"], b["branches"], b["stash"]), (0, {}, 0))

    def test_untracked(self):
        (self.copy / "notes.txt").write_text("mine\n")
        b = self.b()
        self.assertTrue(b["blocked"])
        self.assertEqual(b["working"], 1)

    def test_staged(self):
        (self.copy / "README.md").write_text("one\nthree\n")
        git(self.copy, "add", "README.md")
        self.assertEqual(self.b()["working"], 1)
        self.assertTrue(self.b()["blocked"])

    def test_unpushed_commit(self):
        (self.copy / "README.md").write_text("changed\n")
        git(self.copy, "commit", "-qam", "not pushed")
        b = self.b()
        self.assertTrue(b["blocked"])
        self.assertEqual(b["branches"], {"main": 1})
        self.assertEqual(b["working"], 0)

    def test_branch_never_pushed(self):
        git(self.copy, "checkout", "-q", "-b", "feature")
        (self.copy / "f.txt").write_text("f\n")
        git(self.copy, "add", "f.txt")
        git(self.copy, "commit", "-qm", "feature work")
        git(self.copy, "checkout", "-q", "main")
        self.assertEqual(self.b()["branches"], {"feature": 1})

    def test_branch_without_new_commits_doesnt_block(self):
        git(self.copy, "branch", "same-as-main")           # never pushed, but every commit is on origin
        self.assertFalse(self.b()["blocked"])

    def test_stash(self):
        (self.copy / "README.md").write_text("stashed\n")
        git(self.copy, "stash", "push", "-q")
        b = self.b()
        self.assertEqual((b["working"], b["stash"]), (0, 1))
        self.assertTrue(b["blocked"])

    def test_detached_head_commit(self):
        git(self.copy, "checkout", "-q", "--detach")
        (self.copy / "README.md").write_text("detached\n")
        git(self.copy, "commit", "-qam", "on no branch")
        self.assertEqual(self.b()["branches"], {"HEAD (detached)": 1})

    def test_not_a_repository_or_missing(self):
        plain = self.root / "plain"
        plain.mkdir()
        self.assertTrue(cleanup.blockers(plain)["blocked"])
        self.assertFalse(cleanup.blockers(self.root / "gone")["blocked"])


class DetailsTests(unittest.TestCase):
    """The dialog's drill-down: working folder, branches, stash; files; diffs."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.root = Path(self.d.name)
        c = self.copy = pushed_clone(self.root, "web", {"README.md": "one\ntwo\n", "gone.txt": "bye\n", "logo.png": "x"})
        git(c, "checkout", "-q", "-b", "topic")                      # a branch never pushed
        (c / "topic.txt").write_text("t\n")
        git(c, "add", "topic.txt")
        git(c, "commit", "-qm", "topic commit")
        git(c, "checkout", "-q", "main")
        (c / "later.txt").write_text("l\n")                         # main: one commit ahead of origin/main
        git(c, "add", "later.txt")
        git(c, "commit", "-qm", "later on main")
        (c / "new.txt").write_text("stashed\n")
        git(c, "stash", "push", "-q", "-u", "-m", "half done", "--", "new.txt")
        (c / "README.md").write_text("one\nTWO\nthree\n")             # modified: +2 -1
        (c / "gone.txt").unlink()                                    # deleted
        (c / "added.txt").write_text("a\n")
        git(c, "add", "added.txt")                                   # added (staged)
        (c / "new.txt").write_text("n1\nn2\n")                       # untracked
        (c / "blob.bin").write_bytes(b"\0\1\2binary")                # untracked, binary

    def tearDown(self):
        self.d.cleanup()

    def test_working_folder(self):
        d = cleanup.details(self.copy)
        files = {f["path"]: f for f in d["working"]["files"]}
        self.assertEqual(d["working"]["count"], len(files))
        self.assertEqual((files["README.md"]["status"], files["README.md"]["added"], files["README.md"]["removed"]),
                         ("modified", 2, 1))
        self.assertEqual(files["gone.txt"]["status"], "deleted")
        self.assertEqual(files["added.txt"]["status"], "added")
        self.assertEqual((files["new.txt"]["status"], files["new.txt"]["added"]), ("untracked", 2))
        self.assertTrue(files["blob.bin"]["binary"])

    def test_branches(self):
        d = cleanup.details(self.copy)
        by = {b["name"]: b for b in d["branches"]}
        self.assertEqual(by["topic"]["note"], "never pushed")
        self.assertEqual([c["subject"] for c in by["topic"]["commits"]], ["topic commit"])
        self.assertEqual(by["main"]["note"], "1 ahead of origin/main")
        self.assertEqual(by["main"]["count"], 1)
        c = by["topic"]["commits"][0]
        self.assertEqual(set(c), {"hash", "short", "date", "subject"})

    def test_stash_entry_and_its_files(self):
        d = cleanup.details(self.copy)
        self.assertEqual([(s["ref"], s["subject"]) for s in d["stash"]], [("stash@{0}", "On main: half done")])
        files = cleanup.item_files(self.copy, "stash", "stash@{0}")["files"]
        self.assertEqual([(f["path"], f["status"]) for f in files], [("new.txt", "untracked")])

    def test_commit_files_and_diff(self):
        h = next(b for b in cleanup.details(self.copy)["branches"] if b["name"] == "topic")["commits"][0]["hash"]
        files = cleanup.item_files(self.copy, "commit", h)["files"]
        self.assertEqual([(f["path"], f["status"], f["added"]) for f in files], [("topic.txt", "added", 1)])
        diff = cleanup.file_diff(self.copy, "commit", h, "topic.txt")
        self.assertIn("+t", diff["diff"])

    def test_diffs_of_the_working_folder(self):
        d = cleanup.file_diff(self.copy, "working", "", "README.md")
        self.assertIn("-two", d["diff"])
        self.assertIn("+three", d["diff"])
        self.assertFalse(d["truncated"])
        self.assertIn("+n2", cleanup.file_diff(self.copy, "working", "", "new.txt")["diff"])
        b = cleanup.file_diff(self.copy, "working", "", "blob.bin")
        self.assertEqual((b["binary"], b["size"]), (True, 9))
        self.assertNotIn("diff", b)

    def test_a_diff_is_capped(self):
        (self.copy / "README.md").write_text("x" * 50 + "\n" + "y\n" * 5000)
        with mock.patch.object(cleanup, "DIFF_LIMIT", 1000):
            d = cleanup.file_diff(self.copy, "working", "", "README.md")
        self.assertTrue(d["truncated"])
        self.assertEqual(len(d["diff"].encode()), 1000)

    def test_only_listed_files_and_real_refs(self):
        (self.root / "secret.txt").write_text("not in the copy\n")
        for args in (("working", "", "../secret.txt"), ("working", "", "later.txt"), ("commit", "nothex", "x"),
                     ("stash", "stash@{9}", "new.txt"), ("commit", "0" * 40, "topic.txt")):
            with self.assertRaises(cleanup.GitError, msg=args):
                cleanup.file_diff(self.copy, *args)
        self.assertIn("error", cleanup.u_file_diff(str(self.root / "home"), "../x", "working", "", "a"))


class Fakes:
    """A home with copies, a fake docker / systemctl / tmux on PATH, and a Helper that runs
    as-the-person work in this process."""

    DOCKER = r'''#!/usr/bin/env python3
import json, os, sys
d = os.environ["FAKE_DOCKER"]
a = sys.argv[1:]
open(os.path.join(d, "log"), "a").write(" ".join(a) + "\n")
f = os.path.join(d, "state.json")
st = json.load(open(f)) if os.path.exists(f) else {"volumes": {}, "containers": {}}
def save():
    json.dump(st, open(f, "w"))
def proj():
    return a[a.index("--filter") + 1].split("=", 2)[2] if "--filter" in a else ""
if a[:1] == ["info"]:
    print("27.0")
elif a[:1] == ["compose"]:
    p = a[a.index("--project-name") + 1]
    if "down" in a:
        st["containers"].pop(p, None)
        save()
elif a[:2] == ["volume", "ls"]:
    print("\n".join(st["volumes"].get(proj(), [])))
elif a[:2] == ["volume", "rm"]:
    gone = set(a[2:])
    st["volumes"] = {p: [v for v in vs if v not in gone] for p, vs in st["volumes"].items()}
    save()
elif a[:1] == ["ps"]:
    if "--format" not in a:
        print("\n".join(st["containers"].get(proj(), [])))
elif a[:1] == ["rm"]:
    gone = set(a[1:])
    st["containers"] = {p: [c for c in cs if c not in gone] for p, cs in st["containers"].items()}
    save()
'''

    def make(self):
        self.d = tempfile.TemporaryDirectory()
        root = self.root = Path(self.d.name)
        self.bin = root / "bin"
        self.bin.mkdir()
        (self.bin / "docker").write_text(self.DOCKER)
        (self.bin / "systemctl").write_text('#!/bin/sh\necho "$@" >> "$FAKE_DOCKER/systemctl"\n'
                                            'case " $* " in *" is-active "*) exit 3 ;; esac\nexit 0\n')
        (self.bin / "tmux").write_text("#!/bin/sh\nexit 0\n")
        for f in self.bin.iterdir():
            f.chmod(0o755)
        self.fake = root / "fake"
        self.fake.mkdir()
        (root / "run").mkdir()
        (root / "m.toml").write_text('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n')
        self.cd, self.ld = root / "catalog.d", root / "lists"
        self.reg = root / "users.json"
        usr.Registry([usr.User("pat@example.com", "pat", "member", "active"),
                      usr.User("alice@example.com", "alice", "admin", "active")], self.reg).save()
        self.h = provision.Helper(load_config=lambda: cfg.load(root / "m.toml", catalog_d=self.cd),
                                  registry_path=self.reg, catalog_d=self.cd, lists_dir=self.ld)
        self.h.cleanup_settings, self.h.cleanup_last = root / "cleanup.json", root / "cleanup-last.json"
        self.serve_db, self.options_db = root / "serve.json", root / "options.json"
        self.audits = []
        self.patches = [
            mock.patch.dict(os.environ, {"PATH": f"{self.bin}:{os.environ['PATH']}", "FAKE_DOCKER": str(self.fake),
                                         "XDG_RUNTIME_DIR": str(root / "run")}),
            mock.patch.object(provision, "run_as", side_effect=inline_run_as),
            mock.patch.object(provision, "as_user", return_value=subprocess.CompletedProcess([], 0, "", "")),
            mock.patch.object(provision, "audit", side_effect=lambda *a: self.audits.append(a)),
            mock.patch.object(provision, "account_exists", return_value=True),
            mock.patch.object(provision, "SERVE_DB", self.serve_db),
            mock.patch.object(provision, "OPTIONS_DB", self.options_db),
            mock.patch.object(provision.Helper, "_home", staticmethod(lambda u: root / f"home-{u if isinstance(u, str) else u.unix}")),
            mock.patch.object(provision.Helper, "_linger"),
            mock.patch.object(provision.Helper, "write_routes"),
        ]
        for p in self.patches:
            p.start()

    def stop(self):
        for p in self.patches:
            p.stop()
        self.d.cleanup()

    def home(self, unix="pat") -> Path:
        return self.root / f"home-{unix}"

    def copy(self, name, unix="pat", removed_at=0, files=None) -> Path:
        c = pushed_clone(self.home(unix) / "projects", name, files)
        lst = lists.load(unix, self.ld)
        lst = lst.with_copy(cfg.Project(name, "O/web", name, origin="catalog"))
        if removed_at:
            lst = lst.with_removed(name, removed_at)
        lists.save(lst, self.ld)
        return c

    def state(self, name, unix="pat") -> Path:
        sd = self.home(unix) / ".config" / "tinyguy" / "serve" / name
        sd.mkdir(parents=True, exist_ok=True)
        (sd / "seeded").write_text("seed\n")
        (sd / "options.env").write_text("A=1\n")
        return sd

    def volumes(self, **by_project):
        (self.fake / "state.json").write_text(json.dumps({"volumes": by_project, "containers": {}}))

    def docker_state(self) -> dict:
        return json.loads((self.fake / "state.json").read_text())

    def docker_log(self) -> str:
        f = self.fake / "log"
        return f.read_text() if f.exists() else ""

    def settings(self, on=True, days=7):
        cleanup.write_settings(cleanup.Settings(on=on, grace_days=days), self.h.cleanup_settings)

    def serve(self, d):
        self.serve_db.write_text(json.dumps(d))

    def sweep(self, **kw):
        return self.h.handle({"op": "cleanup_run", "actor": "alice@example.com", "role": "admin", **kw})["report"]


class MarkAndKeepTests(unittest.TestCase, Fakes):
    """Remove my copy marks the copy (only when nothing would be lost); Keep unmarks it."""

    def setUp(self):
        self.make()

    def tearDown(self):
        self.stop()

    def ask(self, op, name="web", login="pat@example.com", **kw):
        return self.h.handle({"op": op, "login": login, "name": name, **kw})

    def test_remove_marks_and_stops_the_site(self):
        self.copy("web")
        self.serve({"slots": {"pat": {"web": 0, "api": 1}},
                    "sites": {"web-pat": {"unix": "pat", "copy": "web", "port": 20000},
                              "api-pat": {"unix": "pat", "copy": "api", "port": 20010}}})
        self.settings(on=True, days=7)
        before = int(time.time())
        r = self.ask("copy_remove")
        self.assertTrue(r["ok"])
        p = lists.load("pat", self.ld).copy("web")
        self.assertGreaterEqual(p.removed_at, before)
        self.assertEqual(r["cleanup"]["delete_on"], cleanup.delete_on(p.removed_at, cleanup.read_settings(self.h.cleanup_settings)))
        self.assertGreaterEqual(r["cleanup"]["delete_on"] - p.removed_at, 7 * 86400)
        db = json.loads(self.serve_db.read_text())
        self.assertEqual(sorted(db["sites"]), ["api-pat"])            # its route is off
        self.assertEqual(db["slots"]["pat"], {"web": 0, "api": 1})    # its slot stays until cleanup
        switched = [c.args[1] for c in provision.as_user.call_args_list]
        self.assertIn(["bash", "-c", provision.Helper.SERVE_SWITCH, "serve", "web", "off"], switched)
        self.assertTrue((self.home() / "projects" / "web").is_dir())   # nothing deleted yet
        self.assertEqual(self.audits[-1][0], "copy-remove")
        # the list file carries the mark; a copy without one has no key (earlier releases read it unchanged)
        raw = json.loads((self.ld / "pat.json").read_text())
        self.assertIn("removed_at", raw["copies"][0])

    def test_remove_is_refused_while_work_would_be_lost(self):
        c = self.copy("web")
        (c / "draft.txt").write_text("unsaved\n")
        r = self.ask("copy_remove")
        self.assertFalse(r["ok"])
        self.assertTrue(r["blocked"])
        self.assertEqual(lists.load("pat", self.ld).copy("web").removed_at, 0)
        d = self.ask("copy_check")
        self.assertTrue(d["blocked"])
        self.assertEqual(d["copies"][0]["working"]["files"][0]["path"], "draft.txt")
        diff = self.ask("copy_diff", kind="working", ref="", path="draft.txt")
        self.assertIn("+unsaved", diff["diff"])

    def test_check_files_and_diffs_are_the_owners_only(self):
        self.copy("web")
        with self.assertRaises(provision.Refused):        # bob isn't on the user list; no copy of pat's for anyone else
            self.ask("copy_check", login="alice@example.com")
        with self.assertRaises(provision.Refused):
            self.ask("copy_files", kind="commit", ref="--all")

    def test_a_copy_in_a_group_or_not_cloned(self):
        self.copy("web")
        self.copy("api")
        lst = lists.load("pat", self.ld)
        lists.save(lst.with_group(cfg.Workspace("shop", "Shop", [lst.copy("web"), lst.copy("api")])), self.ld)
        with self.assertRaisesRegex(provision.Refused, "group"):
            self.ask("copy_remove")
        lists.save(lists.load("pat", self.ld).with_copy(cfg.Project("later", "O/web", "later")), self.ld)
        with self.assertRaisesRegex(provision.Refused, "Remove from my list"):
            self.ask("copy_remove", name="later")

    def test_keep_unmarks(self):
        self.copy("web", removed_at=1000)
        with self.assertRaisesRegex(provision.Refused, "Keep"):
            self.ask("serve", on="on")
        self.assertTrue(self.ask("copy_keep")["ok"])
        self.assertEqual(lists.load("pat", self.ld).copy("web").removed_at, 0)
        raw = json.loads((self.ld / "pat.json").read_text())
        self.assertNotIn("removed_at", raw["copies"][0])

    def test_dashboard_state_shows_the_date(self):
        import server
        self.copy("web", removed_at=1_800_000_000)
        lst = lists.load("pat", self.ld)
        with mock.patch.object(cleanup, "SETTINGS", self.h.cleanup_settings):
            self.settings(on=True, days=7)
            on = server.build_state(cfg.load(self.root / "m.toml"), lst)["projects"][0]
            self.settings(on=False)
            off = server.build_state(cfg.load(self.root / "m.toml"), lst)["projects"][0]
        due = cleanup.delete_on(1_800_000_000, cleanup.Settings(on=True))
        self.assertEqual((on["removed_at"], on["delete_on"], on["delete_day"]), (1_800_000_000, due, cleanup.day(due)))
        self.assertEqual((off["delete_on"], off["delete_day"]), (0, ""))
        # from_dict (the dashboard's read of my_list) keeps the mark
        self.assertEqual(lists.PersonalList.from_dict(lst.as_dict()).copy("web").removed_at, 1_800_000_000)


class CleanupRunTests(unittest.TestCase, Fakes):
    """The cleanup run, with a fake docker."""

    def setUp(self):
        self.make()

    def tearDown(self):
        self.stop()

    def test_a_marked_copy_past_its_grace_period_is_deleted(self):
        self.settings(on=True, days=7)
        self.copy("web", removed_at=int(time.time()) - 9 * 86400,
                  files={"compose.yml": "services:\n  app:\n    image: busybox\n"})
        self.copy("api")
        sd = self.state("web")
        self.volumes(web=["web_db", "web_cache"], api=["api_db"])
        self.serve({"slots": {"pat": {"web": 0, "api": 1}}, "sites": {"api-pat": {"unix": "pat", "copy": "api", "port": 1}}})
        self.options_db.write_text(json.dumps({"repo": {"O/web": {"A": "1"}}, "branch": {},
                                               "copy": {"pat": {"web": {"X": "1"}, "api": {"Y": "2"}}}}))
        r = self.sweep()
        self.assertEqual([(x["account"], x["copy"]) for x in r["removed"]], [("pat", "web")])
        self.assertFalse((self.home() / "projects" / "web").exists())
        self.assertFalse(sd.exists())                                   # the seed marker and options.env with it
        self.assertTrue((self.home() / "projects" / "api").is_dir())
        self.assertEqual([p.name for p in lists.load("pat", self.ld).copies], ["api"])
        log = self.docker_log()
        self.assertIn("compose --project-name web down -v --remove-orphans", log)
        self.assertNotIn("--project-name api", log)
        self.assertEqual(self.docker_state()["volumes"], {"web": [], "api": ["api_db"]})
        db = json.loads(self.serve_db.read_text())
        self.assertEqual(db["slots"], {"pat": {"api": 1}})              # web's slot released
        o = json.loads(self.options_db.read_text())
        self.assertEqual(o["copy"], {"pat": {"api": {"Y": "2"}}})
        self.assertEqual(o["repo"], {"O/web": {"A": "1"}})               # the repository's values stay
        self.assertIn("cleanup", [a[0] for a in self.audits])
        self.assertEqual(cleanup.read_last(self.h.cleanup_last)["removed"][0]["copy"], "web")
        self.assertIn("disable --now tinyguy-serve@web.service", (self.fake / "systemctl").read_text())

    def test_not_yet_due_waits(self):
        self.settings(on=True, days=7)
        self.copy("web", removed_at=int(time.time()) - 2 * 86400)
        r = self.sweep()
        self.assertEqual(r["removed"], [])
        self.assertEqual(r["waiting"][0]["copy"], "web")
        self.assertTrue((self.home() / "projects" / "web").is_dir())
        self.assertEqual(self.docker_log(), "")

    def test_work_that_appeared_unmarks_the_copy(self):
        self.settings(on=True, days=1)
        c = self.copy("web", removed_at=int(time.time()) - 5 * 86400)
        (c / "README.md").write_text("edited after removing\n")
        git(c, "commit", "-qam", "late commit")
        self.volumes(web=["web_db"])
        r = self.sweep()
        self.assertEqual([x["copy"] for x in r["kept"]], ["web"])
        self.assertIn("1 commits on main", r["kept"][0]["reason"])
        self.assertEqual(lists.load("pat", self.ld).copy("web").removed_at, 0)
        self.assertTrue(c.is_dir())
        self.assertEqual(self.docker_state()["volumes"], {"web": ["web_db"]})
        self.assertIn("cleanup-keep", [a[0] for a in self.audits])

    def test_scheduled_runs_only_from_root_and_while_on(self):
        self.copy("web", removed_at=1)
        with self.assertRaises(provision.Refused):
            self.h.handle({"op": "cleanup_run", "scheduled": True, "_peer_uid": 1001})
        self.settings(on=False)
        r = self.h.handle({"op": "cleanup_run", "scheduled": True, "_peer_uid": 0})["report"]
        self.assertTrue(r["off"])
        self.assertTrue((self.home() / "projects" / "web").is_dir())
        with self.assertRaises(provision.Refused):
            self.h.handle({"op": "cleanup_run", "actor": "pat@example.com", "role": "member"})
        # Run cleanup now (an admin) runs while it is off too
        self.assertEqual([x["copy"] for x in self.sweep()["removed"]], ["web"])

    def test_leftovers(self):
        self.settings(on=True, days=7)
        self.copy("web")                                          # a copy that's there: left alone
        self.state("web")
        old = self.state("old")                                   # its folder deleted by hand
        self.state("gone")                                        # on the list, not marked: stays on it
        self.state("dropped")                                     # on the list, marked: taken off it
        lst = lists.load("pat", self.ld).with_copy(cfg.Project("gone", "O/web", "gone"))
        lst = lst.with_copy(cfg.Project("dropped", "O/web", "dropped")).with_removed("dropped", int(time.time()))
        lists.save(lst, self.ld)
        self.volumes(old=["old_db"], web=["web_db"])
        self.serve({"slots": {"pat": {"web": 0, "old": 1, "gone": 2}, "nobody": {"x": 0}},
                    "sites": {"old-pat": {"unix": "pat", "copy": "old", "port": 1}}})
        with mock.patch.object(provision, "account_exists", side_effect=lambda u: u != "nobody"):
            r = self.sweep()
        cleaned = {(x["account"], x["copy"]) for x in r["leftovers"]}
        self.assertEqual(cleaned, {("pat", "old"), ("pat", "gone"), ("pat", "dropped"), ("nobody", "x")})
        self.assertFalse(old.exists())
        self.assertTrue((self.home() / ".config" / "tinyguy" / "serve" / "web").is_dir())
        self.assertEqual(self.docker_state()["volumes"], {"old": [], "web": ["web_db"]})
        self.assertEqual(json.loads(self.serve_db.read_text()), {"slots": {"pat": {"web": 0}}, "sites": {}})
        self.assertEqual(sorted(p.name for p in lists.load("pat", self.ld).copies), ["gone", "web"])

    def test_slot_release_frees_the_slot_for_the_next_copy(self):
        self.serve({"slots": {"pat": {"web": 0, "api": 1, "docs": 2}}, "sites": {}})
        self.assertEqual(self.h._release("pat", "api"), ["port slot released"])
        d = self.h._serve_db()
        self.assertEqual(d["slots"]["pat"], {"web": 0, "docs": 2})
        self.assertEqual(self.h._slot(d, "pat", "new"), 1)
        self.assertEqual(self.h._release("pat", "missing"), [])


class TombstoneTests(unittest.TestCase, Fakes):
    """A removed catalog entry no copy is left of loses its machine-level settings."""

    def setUp(self):
        self.make()
        alice = {"op": "catalog_add", "actor": "alice@example.com", "role": "admin", "label": "Old"}
        with mock.patch.object(provision.Helper, "gh_read", side_effect=lambda u, r: r), \
                mock.patch.object(provision.Helper, "gh_cover_new_repo"):
            for repo in ("O/old", "O/kept"):
                self.h.handle({**alice, "repo": repo})
                self.h.handle({"op": "catalog_remove", "actor": "alice@example.com", "role": "admin", "repo": repo})
        lists.save(lists.PersonalList("pat", (cfg.Project("kept", "O/kept", "kept"),)), self.ld)
        self.options_db.write_text(json.dumps({"repo": {"o/OLD": {"A": "1"}, "O/kept": {"B": "2"}},
                                               "branch": {"O/old": {"main": {"C": "3"}}}, "copy": {}}))
        self.sdir = self.root / "secrets"
        (self.sdir / "shared").mkdir(parents=True)
        (self.sdir / "people").mkdir()
        (self.sdir / "shared" / "O__old.json").write_text('{"K": {"value": "v"}}')
        (self.sdir / "people" / "pat.json").write_text(json.dumps({"O/old": {"K": {"value": "p"}},
                                                                   "O/kept": {"K": {"value": "q"}}}))
        self.dop = self.root / "doppler"
        self.gh = self.root / "github"
        self.gh.mkdir()
        (self.gh / "shared.json").write_text(json.dumps({"aaaaaaaaaaaa": {"name": "t", "repos": ["O/old", "O/kept"]}}))
        self.more = [mock.patch.object(provision, "SECRETS_DIR", self.sdir),
                     mock.patch.object(provision, "GITHUB_DIR", self.gh),
                     mock.patch.object(provision.srv, "DOPPLER_DIR", self.dop),
                     mock.patch.object(provision.grp, "getgrnam", return_value=mock.Mock(gr_gid=4242)),
                     mock.patch("os.chown"),
                     mock.patch.object(provision.Helper, "_gh_meta", return_value={}),
                     mock.patch.object(provision.Helper, "_gh_prepare_dirs", return_value=0)]
        for p in self.more:
            p.start()
        self.dop.mkdir()
        (self.dop / "tokens.json").write_text(json.dumps({"t1": {"id": "t1", "repos": ["o/old", "O/kept"]}}))

    def tearDown(self):
        for p in self.more:
            p.stop()
        self.stop()

    def test_forgotten_settings(self):
        r = self.sweep()
        self.assertEqual([x["repo"] for x in r["catalog"]], ["O/old"])
        self.assertFalse(cfg.catalog_file("O/old", self.cd).exists())          # the tombstone
        self.assertTrue(cfg.catalog_file("O/kept", self.cd).exists())          # pat still has a copy
        o = json.loads(self.options_db.read_text())
        self.assertEqual((o["repo"], o["branch"]), ({"O/kept": {"B": "2"}}, {}))
        self.assertEqual(json.loads((self.dop / "tokens.json").read_text())["t1"]["repos"], ["O/kept"])
        self.assertEqual(json.loads((self.gh / "shared.json").read_text())["aaaaaaaaaaaa"]["repos"], ["O/kept"])
        self.assertFalse((self.sdir / "shared" / "O__old.json").exists())
        self.assertEqual(list(json.loads((self.sdir / "people" / "pat.json").read_text())), ["O/kept"])
        self.assertEqual(self.sweep()["catalog"], [])                            # done once

    def test_a_list_that_cant_be_read_stops_it(self):
        (self.ld / "bob.json").write_text("{not json")
        r = self.sweep()
        self.assertEqual(r["catalog"], [])
        self.assertTrue(cfg.catalog_file("O/old", self.cd).exists())
        self.assertIn("not cleaned", r["errors"][0]["error"])


class DashboardTests(unittest.TestCase):
    """The dashboard passes Remove my copy's reads to the helper for the person, and refuses
    them while an admin views the dashboard as that person."""

    def test_only_the_person_reads_what_their_copy_holds(self):
        import http.client
        import threading
        from http.server import ThreadingHTTPServer
        import server
        handler = type("H", (server.Handler,), {"hub": None, "state": None})
        srv = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        asked = []
        try:
            with mock.patch.object(server.provision, "request", side_effect=lambda p, timeout=0: asked.append(p) or {"ok": True}):
                for actor in ("", "alice@example.com"):
                    c = http.client.HTTPConnection("127.0.0.1", srv.server_address[1], timeout=10)
                    headers = {"X-Tailnet-User": "pat@example.com", "X-Tinyguy-User": "pat", "X-Tinyguy-Role": "member"}
                    if actor:
                        headers["X-Tinyguy-Actor"] = actor
                    c.request("GET", "/api/projects/remove-diff?name=web&kind=working&path=a.txt", headers=headers)
                    r = c.getresponse()
                    r.read()
                    self.assertEqual(r.status, 403 if actor else 200)
                    c.close()
        finally:
            srv.shutdown()
            srv.server_close()
        self.assertEqual(asked, [{"op": "copy_diff", "login": "pat@example.com", "name": "web", "kind": "working", "ref": "",
                                  "path": "a.txt"}])


class SettingsTests(unittest.TestCase):
    """On for a fresh install, off for an upgraded machine; the admins' switch."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.f = Path(self.d.name) / "cleanup.json"

    def tearDown(self):
        self.d.cleanup()

    def test_an_upgraded_machine_is_off(self):
        s = cleanup.read_settings(self.f)              # no file: a machine from before this release
        self.assertEqual((s.on, s.grace_days), (False, 7))

    def test_a_fresh_install_is_on(self):
        self.assertTrue(cleanup.fresh_install(self.f))
        s = cleanup.read_settings(self.f)
        self.assertEqual((s.on, s.grace_days), (True, 7))
        self.assertEqual(self.f.stat().st_mode & 0o777, 0o644)
        cleanup.write_settings(cleanup.Settings(on=False, grace_days=3), self.f)
        self.assertFalse(cleanup.fresh_install(self.f))          # an admin's choice stays
        self.assertFalse(cleanup.read_settings(self.f).on)

    def test_a_bad_file_is_off(self):
        self.f.write_text('{"on": "yes", "grace_days": 0}')
        self.assertEqual(cleanup.read_settings(self.f), cleanup.Settings())
        self.f.write_text("not json")
        self.assertFalse(cleanup.read_settings(self.f).on)

    def test_the_settings_op(self):
        root = Path(self.d.name)
        (root / "m.toml").write_text('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n')
        h = provision.Helper(load_config=lambda: cfg.load(root / "m.toml"), dry_run=True, lists_dir=root / "lists")
        h.cleanup_settings, h.cleanup_last = self.f, root / "last.json"
        admin = {"op": "cleanup_settings", "actor": "alice@example.com", "role": "admin"}
        with mock.patch.object(provision, "audit"):
            with self.assertRaises(provision.Refused):
                h.handle({**admin, "role": "member", "on": True})
            for bad in ({"grace_days": 0}, {"grace_days": 366}, {"grace_days": "7"}, {"on": "true"}):
                with self.assertRaises(provision.Refused, msg=bad):
                    h.handle({**admin, **bad})
            self.assertFalse(self.f.exists())
            h.handle({**admin, "on": True, "grace_days": 14})
            g = h.handle({"op": "cleanup_get", "actor": "alice@example.com", "role": "admin"})
        self.assertEqual((g["on"], g["grace_days"], g["changed_by"], g["waiting"]), (True, 14, "alice@example.com", []))

    def test_delete_on_is_a_day_start_after_the_grace_period(self):
        s = cleanup.Settings(on=True, grace_days=7)
        at = int(time.mktime((2026, 12, 1, 15, 0, 0, 0, 0, -1)))
        due = cleanup.delete_on(at, s)
        self.assertEqual(cleanup.day(due), "2026-12-09")
        self.assertEqual(time.localtime(due)[3:6], (0, 0, 0))
        self.assertGreaterEqual(due - at, 7 * 86400)


if __name__ == "__main__":
    unittest.main()
