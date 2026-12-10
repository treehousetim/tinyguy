"""API v1, your copies and their git (dashboard/api_v1_copies.py): each endpoint sends the
helper op it should, with the person's copy name only, and removing a copy answers with
counts and never the work itself, also while an admin acts as the person.

Run: python3 -m unittest discover -s tests
"""

import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "dashboard"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401

import api_v1  # noqa: E402
import api_v1_copies  # noqa: E402,F401

LIST = {"ok": True, "copies": [
    {"name": "app", "repo": "o/app", "branch": "", "label": "App", "origin": "catalog", "added": 1},
    {"name": "old", "repo": "o/old", "branch": "", "label": "Old", "origin": "catalog", "added": 1, "removed_at": 5},
    {"name": "lib", "repo": "o/lib", "branch": "dev", "label": "Lib", "origin": "github", "added": 2}],
    "groups": [{"name": "g", "label": "G", "copies": ["lib"]}]}
LIVE = {"ok": True, "copies": {
    "app": {"exists": True, "ref": "main", "changed": 2, "commit": "abc x", "serve": "active", "site": "https://a.example"},
    "old": {"exists": False}, "lib": {"exists": True, "ref": "dev", "changed": 0, "serve": "inactive"}}}
GIT = {"ok": True, "copies": {"app": {"branch": "main", "ahead": 3, "unpushed": 3,
                                      "last_commit": {"hash": "abc", "subject": "x", "when": 9}}}}
BLOCK = {"ok": True, "exists": True, "git": True, "working": 2, "branches": {"main": 3}, "stash": 1, "blocked": True,
         "files": ["secret.txt"]}


class Api(unittest.TestCase):
    def setUp(self):
        self.blocked = False
        self.tb = api_v1.TestBackend(helper=self.fake).install()
        self.tok = self.tb.token("a@x.com")
        self.admin = self.tb.token("root@x.com", role="admin", name="adm")

    def tearDown(self):
        self.tb.uninstall()

    def fake(self, p):
        op = p["op"]
        if op == "my_list":
            return LIST
        if op == "copies":
            return LIVE
        if op == "copies_git":
            return GIT
        if op == "copy_blockers":
            return BLOCK if self.blocked else {"ok": True, "exists": True, "git": True, "working": 0, "branches": {},
                                               "stash": 0, "blocked": False}
        if op == "copy_remove":
            return {"ok": True, "removed_at": 100, "cleanup": {"delete_on": 200}}
        if op == "project_add":
            return {"ok": True, "name": "app-2", "repo": "o/app", "branch": p.get("branch", "")}
        if op == "clone":
            return {"ok": True, "started": True}
        if op == "git_status":
            return {"ok": True, "branch": "main", "detached": False, "upstream": "origin/main", "ahead": 3, "behind": 0,
                    "files": [{"path": "a", "status": "modified"}], "changed": 1, "truncated": False,
                    "unpushed": {"main": 3}, "stash": 0}
        if op == "branches":
            return {"ok": True, "repo": p["repo"], "default": "main", "branches": [{"name": "main"}]}
        if op in ("git_branch", "git_checkout"):
            return {"ok": True, "branch": p["branch"]}
        if op == "git_pull":
            return {"ok": True, "branch": "main", "changed": True, "output": "Fast-forward"}
        return {"ok": True}

    def call(self, method, path, body=None, tok=None, act_as=None):
        h = {"Authorization": "Bearer " + (tok or self.tok)}
        if act_as:
            h["Act-As"] = act_as
        return api_v1.dispatch(method, "/api/v1" + path, h, body or {})

    def ops(self):
        return [c["op"] for c in self.tb.calls if c["op"] != "api_token_check"]

    def test_list(self):
        st, out = self.call("GET", "/copies")
        self.assertEqual(st, 200)
        by = {c["name"]: c for c in out["copies"]}
        self.assertEqual(by["app"]["dirty"], 2)
        self.assertEqual(by["app"]["ahead"], 3)
        self.assertEqual(by["app"]["last_commit"]["subject"], "x")
        self.assertEqual(by["app"]["site"], {"state": "active", "url": "https://a.example"})
        self.assertEqual(by["lib"]["group"], "g")
        self.assertEqual(by["old"]["removed_at"], 5)
        self.assertFalse(by["old"]["cloned"])

    def test_get_one(self):
        st, out = self.call("GET", "/copies/app")
        self.assertEqual(st, 200)
        self.assertEqual(out["status"]["ahead"], 3)
        self.assertEqual(self.call("GET", "/copies/nope")[0], 404)
        st, out = self.call("GET", "/copies/old")       # not cloned: no git ask
        self.assertNotIn("status", out)

    def test_create_runs_a_job(self):
        st, out = self.call("POST", "/copies", {"from": "catalog", "repo": "o/app", "branch": "dev"})
        self.assertEqual(st, 202, out)
        self.assertEqual(out["name"], "app-2")
        self.assertIn("job", out)
        add = next(c for c in self.tb.calls if c["op"] == "project_add")
        self.assertEqual((add["from"], add["repo"], add["branch"]), ("catalog", "o/app", "dev"))
        self.assertEqual(self.call("POST", "/copies", {"from": "x", "repo": "o/app"})[0], 400)
        self.assertEqual(self.call("POST", "/copies", {"from": "list"})[0], 400)

    def test_scopes(self):
        ro = self.tb.token("a@x.com", scopes=("read",), name="ro")
        self.assertEqual(self.call("GET", "/copies", tok=ro)[0], 200)
        for m, p in (("POST", "/copies/app/pull"), ("DELETE", "/copies/app"), ("POST", "/copies/app/checkout")):
            self.assertEqual(self.call(m, p, {"branch": "x"} if "checkout" in p else {}, tok=ro)[0], 403, p)

    def test_delete(self):
        st, out = self.call("DELETE", "/copies/app")
        self.assertEqual((st, out), (200, {"removed": True, "removed_at": 100, "delete_on": 200}))
        self.assertEqual(self.ops(), ["copy_blockers", "copy_remove"])

    def test_delete_blocked_is_counts_only(self):
        self.blocked = True
        st, out = self.call("DELETE", "/copies/app")
        self.assertEqual(st, 409)
        self.assertEqual(out["error"]["code"], "blocked")
        self.assertEqual(out["blockers"], {"git": True, "working": 2, "unpushed": {"main": 3}, "stash": 1})
        self.assertNotIn("secret.txt", str(out))
        self.assertNotIn("copy_remove", self.ops())

    def test_delete_acting_as_asks_nothing_person_only(self):
        self.tb.person("a@x.com")
        self.blocked = True
        st, out = self.call("DELETE", "/copies/app", tok=self.admin, act_as="a@x.com")
        self.assertEqual(st, 409, out)
        self.assertEqual(out["blockers"]["working"], 2)
        self.assertNotIn("copy_check", self.ops())

    def test_status_branches_checkout_pull(self):
        st, out = self.call("GET", "/copies/app/status")
        self.assertEqual((st, out["files"], out["unpushed"]), (200, [{"path": "a", "status": "modified"}], {"main": 3}))
        st, out = self.call("GET", "/copies/app/branches")
        self.assertEqual((st, out["current"], out["default"]), (200, "main", "main"))
        self.assertEqual(next(c for c in self.tb.calls if c["op"] == "branches")["repo"], "o/app")
        self.assertEqual(self.call("GET", "/copies/nope/branches")[0], 404)
        st, out = self.call("POST", "/copies/app/branches", {"branch": "feat", "from": "main"})
        self.assertEqual((st, out), (201, {"branch": "feat"}))
        made = next(c for c in self.tb.calls if c["op"] == "git_branch")
        self.assertEqual((made["name"], made["branch"], made["from"]), ("app", "feat", "main"))
        self.assertEqual(self.call("POST", "/copies/app/branches", {})[0], 400)
        self.assertEqual(self.call("POST", "/copies/app/checkout", {"branch": "dev"}), (200, {"branch": "dev"}))
        self.assertEqual(self.call("POST", "/copies/app/checkout", {})[0], 400)
        st, out = self.call("POST", "/copies/app/pull")
        self.assertEqual((st, out["changed"], out["output"]), (200, True, "Fast-forward"))

    def test_helper_refusal(self):
        self.fake = lambda p: {"ok": False, "error": "this copy has uncommitted changes"}
        self.tb.fake = self.fake
        st, out = self.call("POST", "/copies/app/branches", {"branch": "x"})
        self.assertEqual((st, out["error"]["code"]), (400, "refused"))
        self.assertIn("uncommitted", out["error"]["message"])


class Git(unittest.TestCase):
    """lib/tinyguy/copygit.py on real repositories."""

    def setUp(self):
        import subprocess
        import tempfile
        from tinyguy import copygit
        self.cg = copygit
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.home = self.tmp.name
        env = {"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@e.x", "GIT_COMMITTER_NAME": "t",
               "GIT_COMMITTER_EMAIL": "t@e.x", "GIT_CONFIG_NOSYSTEM": "1", "PATH": "/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin"}

        def git(cwd, *a):
            subprocess.run(["git", *a], cwd=cwd, env=env, check=True, capture_output=True)
        self.git = lambda *a: git(self.copy, *a)
        origin = Path(self.home) / "o.git"
        git(self.home, "init", "-q", "--bare", "-b", "main", str(origin))
        (Path(self.home) / "projects").mkdir()
        self.copy = Path(self.home) / "projects" / "app"
        git(self.home, "clone", "-q", str(origin), str(self.copy))
        git(self.copy, "checkout", "-q", "-B", "main")
        (self.copy / "a").write_text("1\n")
        git(self.copy, "add", "-A")
        git(self.copy, "commit", "-qm", "first")
        git(self.copy, "push", "-q", "-u", "origin", "main")

    def test_status_and_branches(self):
        s = self.cg.u_status(self.home, "app")
        self.assertEqual((s["branch"], s["changed"], s["unpushed"], s["stash"]), ("main", 0, {}, 0))
        (self.copy / "a").write_text("2\n")
        (self.copy / "b").write_text("x\n")
        s = self.cg.u_status(self.home, "app")
        self.assertEqual(sorted((f["path"], f["status"]) for f in s["files"]), [("a", "modified"), ("b", "untracked")])
        self.assertIn("error", self.cg.u_branch_create(self.home, "app", "feat", ""))      # uncommitted changes
        self.git("checkout", "--", "a")
        (self.copy / "b").unlink()
        self.assertEqual(self.cg.u_branch_create(self.home, "app", "feat", ""), {"branch": "feat"})
        self.assertIn("error", self.cg.u_branch_create(self.home, "app", "feat", ""))      # exists
        self.assertEqual(self.cg.u_checkout(self.home, "app", "main"), {"branch": "main"})
        self.assertIn("error", self.cg.u_checkout(self.home, "app", "nope"))

    def test_names_are_checked(self):
        for bad in ("-x", "a b", "--detach", "a..b", "x.lock", ""):
            self.assertIn("error", self.cg.u_branch_create(self.home, "app", bad, ""), bad)
        self.assertIn("error", self.cg.u_status(self.home, "../app"))
        self.assertIn("error", self.cg.u_status(self.home, "missing"))

    def test_overview_counts_ahead(self):
        (self.copy / "a").write_text("3\n")
        self.git("commit", "-qam", "second")
        o = self.cg.u_overview(self.home, ["app", "missing"])
        self.assertEqual(list(o), ["app"])
        self.assertEqual((o["app"]["ahead"], o["app"]["last_commit"]["subject"]), (1, "second"))


if __name__ == "__main__":
    unittest.main()
