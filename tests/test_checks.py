"""[checks] in .tinyguy.toml: the parser, the runner (python3 -m tinyguy.serve check), the
results the dashboard reads, what the copy's Claude is told, and the helper's checks op."""
import contextlib
import io
import json
import os
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401
from tinyguy import config as cfg  # noqa: E402
from tinyguy import serve as srv  # noqa: E402
from tinyguy import users as usr  # noqa: E402

JUNIT = ('<testsuites><testsuite name="s"><testcase name="adds" classname="Math"/>'
         '<testcase name="divides" classname="Math"><failure message="expected 2, got 3">at line 4</failure></testcase>'
         '<testcase name="boots" classname="App"><error message="no db"/></testcase></testsuite></testsuites>')


class ParseTests(unittest.TestCase):
    def detect(self, text: str):
        with tempfile.TemporaryDirectory() as d:
            (Path(d) / srv.RECIPE_FILE).write_text(text)
            return srv.detect(Path(d))

    def test_keys_and_defaults(self):
        r = self.detect('[checks.test]\nrun = "./test"\nneeds = "site"\nreport = "build/j.xml"\nrequired = true\n'
                        'timeout = 900\n\n[checks.lint]\nrun = "npm run lint"\n')
        self.assertEqual(r.error, "")
        self.assertEqual(r.kind, "none")                 # checks alone: code only, and checked
        self.assertEqual(r.checks, [
            {"name": "test", "run": "./test", "needs": "site", "report": "build/j.xml", "required": True, "timeout": 900},
            {"name": "lint", "run": "npm run lint", "needs": "none", "report": "", "required": False, "timeout": 0}])
        self.assertEqual(srv.checks_summary(r.checks), "test (required, needs the site): ./test; lint: npm run lint")

    def test_a_bad_check_refuses_the_file(self):
        r = self.detect('[serve]\ncommand = "x"\n[checks.test]\nrun = "x"\ntimeout = true\n')
        self.assertEqual((r.kind, r.error), ("none", "checks.test: timeout must be a whole number of seconds, 1 or higher"))

    def test_toml_shows_the_checks(self):
        r = self.detect('[serve]\ncommand = "x"\n[checks.test]\nrun = "./t"\nrequired = true\n[checks.lint]\nrun = "l"\n')
        self.assertIn('[checks.test]\nrun = "./t"\nrequired = true\n\n[checks.lint]\nrun = "l"\n', r.to_toml())

    def test_timeout_default_and_ceiling(self):
        self.assertEqual(srv.check_timeout({"timeout": 0}), srv.CHECK_TIMEOUT)
        self.assertEqual(srv.check_timeout({"timeout": 60}), 60)
        self.assertEqual(srv.check_timeout({"timeout": 99999}), srv.CHECK_TIMEOUT_MAX)


class RunnerTests(unittest.TestCase):
    """The runner, in a temporary home (HOME), with a copy that has checks."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.home = Path(self.d.name)
        self.copy = self.home / "projects" / "web"
        (self.copy / ".git").mkdir(parents=True)
        self.env = mock.patch.dict(os.environ, {"HOME": str(self.home)})
        self.env.start()
        self.sd = srv.state_dir(self.home, "web")

    def tearDown(self):
        self.env.stop()
        self.d.cleanup()

    def write(self, text: str):
        (self.copy / srv.RECIPE_FILE).write_text(text)

    def run_checks(self, *names):
        with contextlib.redirect_stdout(io.StringIO()):
            return srv.check("web", list(names), echo=False)

    def state(self):
        return srv.checks_state(self.home, "web")

    def result(self, name):
        return next(c["result"] for c in self.state()["checks"] if c["name"] == name)

    def test_results_in_order_and_the_failed_required_one(self):
        (self.copy / "build").mkdir()
        (self.copy / "build" / "junit.xml").write_text("<old/>")
        self.write('[checks.test]\nrun = "echo $PROBE > out.txt; cp j.xml build/junit.xml; echo ran; exit 3"\n'
                   'report = "build/junit.xml"\nrequired = true\n\n[checks.lint]\nrun = "echo ok"\n\n'
                   '[env]\nPROBE = "from-env"\n')
        (self.copy / "j.xml").write_text(JUNIT)
        self.assertEqual(self.run_checks(), 1)
        self.assertEqual((self.copy / "out.txt").read_text().strip(), "from-env")      # the copy's environment
        test, lint = self.result("test"), self.result("lint")
        self.assertEqual((test["status"], test["exit"]), ("failed", 3))
        self.assertIn("ran", test["tail"])
        self.assertEqual((test["report"]["total"], test["report"]["failed"]), (3, 2))
        self.assertEqual([(c["classname"], c["name"], c["kind"], c["message"]) for c in test["report"]["cases"]],
                         [("Math", "divides", "failure", "expected 2, got 3"), ("App", "boots", "error", "no db")])
        self.assertEqual(lint["status"], "passed")
        self.assertLess(test["finished"], lint["started"] + 1)
        st = self.state()
        self.assertEqual((st["failed_required"], st["running"]), (["test"], False))
        self.assertTrue((self.sd / "checks" / "test.log").is_file())
        brief = srv.checks_state(self.home, "web", brief=True)
        self.assertEqual(brief["checks"][0], {"name": "test", "required": True, "needs": "none",
                                              "result": {"status": "failed", "finished": test["finished"]}})

    def test_one_check_keeps_the_others_results(self):
        self.write('[checks.test]\nrun = "exit 1"\nrequired = true\n[checks.lint]\nrun = "true"\n')
        self.run_checks()
        self.write('[checks.test]\nrun = "true"\nrequired = true\n[checks.lint]\nrun = "exit 1"\n')
        self.assertEqual(self.run_checks("test"), 0)
        self.assertEqual((self.result("test")["status"], self.result("lint")["status"]), ("passed", "passed"))
        self.assertEqual(self.state()["failed_required"], [])
        with self.assertRaises(SystemExit) as e:
            self.run_checks("nope")
        self.assertIn("No check called nope", str(e.exception))

    def test_an_old_report_is_removed_and_a_missing_one_noted(self):
        (self.copy / "junit.xml").write_text(JUNIT)
        self.write('[checks.test]\nrun = "true"\nreport = "junit.xml"\n')
        self.run_checks()
        self.assertFalse((self.copy / "junit.xml").exists())
        res = self.result("test")
        self.assertEqual((res["status"], res["report"]["note"]), ("passed", "the check didn't write its report"))
        self.write('[checks.test]\nrun = "echo not xml > junit.xml; false"\nreport = "junit.xml"\n')
        self.run_checks()
        res = self.result("test")
        self.assertEqual(res["status"], "failed")                  # the exit code decides
        self.assertIn("isn't JUnit XML", res["report"]["note"])

    def test_report_is_relative_to_dir(self):
        (self.copy / "app").mkdir()
        (self.copy / "app" / "compose.yaml").write_text("services: {}\n")
        self.write('[serve]\ndir = "app"\nup = "./up"\n[checks.test]\nrun = "pwd > where; cp ../j.xml out.xml"\nreport = "out.xml"\n')
        (self.copy / "j.xml").write_text(JUNIT)
        with mock.patch.object(srv, "project_name", return_value=("web", "")):
            self.run_checks()
        self.assertEqual(Path((self.copy / "app" / "where").read_text().strip()).resolve(), (self.copy / "app").resolve())
        self.assertEqual(self.result("test")["report"]["total"], 3)

    def test_timeout_stops_the_whole_group(self):
        self.write('[checks.slow]\nrun = "sleep 60 & echo $! > child; sleep 60"\ntimeout = 1\n')
        t = time.monotonic()
        self.assertEqual(self.run_checks(), 1)
        self.assertLess(time.monotonic() - t, 30)
        res = self.result("slow")
        self.assertEqual((res["status"], res["exit"]), ("timed out", None))
        self.assertIn("timed out after 1 s", res["note"])
        child = int((self.copy / "child").read_text())
        time.sleep(0.2)
        with self.assertRaises(ProcessLookupError):
            os.kill(child, 0)

    def test_a_second_run_is_refused_while_one_runs(self):
        self.write('[checks.test]\nrun = "true"\n')
        self.sd.mkdir(parents=True)
        import fcntl
        fd = os.open(self.sd / srv.CHECKS_LOCK, os.O_RDWR | os.O_CREAT)
        fcntl.flock(fd, fcntl.LOCK_EX)
        try:
            self.assertTrue(srv.checks_running(self.sd))
            with self.assertRaises(SystemExit) as e:
                self.run_checks()
            self.assertIn("already running", str(e.exception))
        finally:
            os.close(fd)
        self.assertFalse(srv.checks_running(self.sd))

    def test_a_stopped_run_keeps_the_earlier_results(self):
        self.write('[checks.test]\nrun = "true"\n[checks.slow]\nrun = "exit 1"\n')
        self.run_checks()
        self.write('[checks.test]\nrun = "true"\n[checks.slow]\nrun = "sleep 30"\n')
        timer = threading.Timer(1.0, lambda: os.kill(os.getpid(), signal.SIGTERM))
        old = signal.getsignal(signal.SIGTERM)
        try:
            timer.start()
            self.assertEqual(self.run_checks(), 130)
        finally:
            timer.cancel()
            signal.signal(signal.SIGTERM, old)
        st = self.state()
        self.assertEqual(self.result("test")["status"], "passed")
        self.assertEqual(self.result("slow")["status"], "failed")          # its result from before
        self.assertEqual((st["run"]["stopped"], st["run"]["stopped_at"]), (True, "slow"))

    def test_a_result_left_running_shows_as_stopped(self):
        self.write('[checks.test]\nrun = "true"\n')
        self.sd.mkdir(parents=True)
        (self.sd / srv.CHECKS_FILE).write_text(json.dumps({"results": {"test": {"status": "running"}}}))
        self.assertEqual(self.result("test")["status"], "stopped")

    def test_site_check_not_run(self):
        self.write('[checks.e2e]\nrun = "true"\nneeds = "site"\nrequired = true\n')
        self.run_checks()
        res = self.result("e2e")
        self.assertEqual(res["status"], "not run")
        self.assertIn("isn't served", res["note"])
        self.assertEqual(self.state()["failed_required"], ["e2e"])        # not run counts as failed

    def test_site_check_waits_for_health(self):
        (self.copy / "compose.yaml").write_text("services: {}\n")
        self.write('[serve]\nhealth = "/up"\n[checks.e2e]\nrun = "echo $PORT > port"\nneeds = "site"\n')
        self.sd.mkdir(parents=True)
        (self.sd / "ports.env").write_text("PORT=20000\n")
        answers = iter([False, True])
        with mock.patch.object(srv, "site_answers", side_effect=lambda p, h: next(answers)) as ans, \
                mock.patch.object(srv, "_unit_state", return_value="active"), \
                mock.patch.object(srv, "project_name", return_value=("web", "")), \
                mock.patch.object(srv.time, "sleep"):
            self.run_checks()
        self.assertEqual(ans.call_args.args, (20000, "/up"))
        self.assertEqual(self.result("e2e")["status"], "passed")
        self.assertEqual((self.copy / "port").read_text().strip(), "20000")


class ClaudeTests(unittest.TestCase):
    def test_prompt_and_env(self):
        with tempfile.TemporaryDirectory() as d:
            home = Path(d)
            copy = home / "projects" / "web"
            copy.mkdir(parents=True)
            (copy / srv.RECIPE_FILE).write_text('[checks.test]\nrun = "./test"\nrequired = true\n[checks.lint]\nrun = "./lint"\n')
            text = srv.checks_prompt("web", srv.detect(copy))
            self.assertIn("- test (required): ./test", text)
            self.assertIn("- lint: ./lint", text)
            self.assertIn("`dev check web`", text)
            self.assertIn("every required check passes (test)", text)
            out = io.StringIO()
            with mock.patch.dict(os.environ, {"HOME": d}), contextlib.redirect_stdout(out):
                srv.main(["env", "web"])
            self.assertIn("TINYGUY_CHECKS=test (required): ./test; lint: ./lint\n", out.getvalue())
            (copy / srv.RECIPE_FILE).write_text('[serve]\ncommand = "x"\n')
            self.assertEqual(srv.checks_prompt("web", srv.detect(copy)), "")

    def test_claude_shell_appends_the_prompt(self):
        text = (ROOT / "bin" / "claude-shell").read_text()
        self.assertIn('python3 -m tinyguy.serve prompt "$name"', text)
        self.assertIn('sp=(--append-system-prompt "$prompt")', text)
        self.assertIn('claude --continue "${rc[@]}" "${sp[@]}"', text)


class HelperTests(unittest.TestCase):
    """provision's checks op: as the person, a background job, the site first for needs = site."""

    def setUp(self):
        from tinyguy import provision
        self.p = provision
        self.d = tempfile.TemporaryDirectory()
        root = Path(self.d.name)
        (root / "m.toml").write_text('domain = "example.com"\nusers = true\nadmin_account = "tinyguy"\n')
        reg = root / "users.json"
        usr.Registry([usr.User("pat@example.com", "pat", "member", "active")], reg).save()
        from tinyguy import lists
        lists.save(lists.PersonalList("pat", (cfg.Project("web", "O/web", "web"),)), root / "lists")   # pat's list
        self.h = provision.Helper(load_config=lambda: cfg.load(root / "m.toml"), registry_path=reg, lists_dir=root / "lists")
        self.state = {"checks": [{"name": "test", "needs": "site", "timeout": 900, "required": True},
                                 {"name": "lint", "needs": "none", "timeout": 1800, "required": False}],
                      "running": False, "error": ""}
        self.runs, self.cmds = [], []

        def run_as(unix, fn, *args, timeout=120):
            self.runs.append((unix, fn.__name__, args))
            return {"u_kinds": lambda: ["dir"] * len(args[0]), "u_checks": lambda: self.state}[fn.__name__]()

        def sysrun(cmd, **kw):
            self.cmds.append(cmd)
            return subprocess.CompletedProcess(cmd, 3 if cmd[:2] == ["systemctl", "is-active"] else 0, "", "")
        pw = mock.Mock(pw_dir="/home/pat", pw_uid=1002, pw_gid=1002)
        self.patches = [mock.patch.object(provision, "run_as", side_effect=run_as),
                        mock.patch.object(provision, "as_user",
                                          return_value=subprocess.CompletedProcess([], 0, "inactive\n", "")),
                        mock.patch.object(provision, "audit"), mock.patch("pwd.getpwnam", return_value=pw),
                        mock.patch.object(provision.Helper, "op_serve", return_value={"ok": True}),
                        mock.patch.object(provision.subprocess, "run", side_effect=sysrun)]
        for x in self.patches:
            x.start()

    def tearDown(self):
        for x in self.patches:
            x.stop()
        self.d.cleanup()

    def req(self, **kw):
        return {"op": "checks_run", "login": "pat@example.com", "name": "web", **kw}

    def test_get_reads_as_the_person(self):
        self.assertIn("checks", self.p.Helper.READ_ONLY_OPS)
        r = self.h.handle({"op": "checks", "login": "pat@example.com", "name": "web"})
        self.assertEqual(r["checks"], self.state["checks"])
        self.assertEqual(self.runs[-1], ("pat", "u_checks", ("/home/pat", "web")))

    def test_run_starts_the_site_then_a_job_as_the_person(self):
        r = self.h.handle(self.req(action="run"))
        self.assertTrue(r["ok"], r)
        self.p.Helper.op_serve.assert_called_once()
        self.assertEqual(self.p.Helper.op_serve.call_args.args[0]["on"], "on")
        job = next(c for c in self.cmds if c[0] == "systemd-run")
        self.assertIn("--unit=tinyguy-checks-pat_web.service", job)
        self.assertIn("--uid=1002", job)
        self.assertIn(f"--property=RuntimeMaxSec={900 + 1800 + srv.SITE_WAIT + 600}", job)
        self.assertEqual(job[job.index("/bin/bash"):], ["/bin/bash", "-c", 'exec python3 -m tinyguy.serve check "$@" --quiet',
                                                        "check", "web"])

    def test_run_one_check_without_the_site(self):
        self.h.handle(self.req(action="run", check="lint"))
        self.p.Helper.op_serve.assert_not_called()
        job = next(c for c in self.cmds if c[0] == "systemd-run")
        self.assertEqual(job[-2:], ["web", "lint"])
        self.assertIn(f"--property=RuntimeMaxSec={1800 + srv.SITE_WAIT + 600}", job)

    def test_refusals(self):
        for kw, err in (({"action": "run", "check": "nope"}, "no check called nope"),
                        ({"action": "run", "check": "Bad Name"}, "no check called Bad Name"),
                        ({"action": "explode"}, "action must be get, run or stop")):
            with self.subTest(kw), self.assertRaisesRegex(self.p.Refused, err):
                self.h.handle(self.req(**kw))
        self.state["running"] = True
        with self.assertRaisesRegex(self.p.Refused, "already running"):
            self.h.handle(self.req(action="run"))
        self.state.update(running=False, checks=[])
        with self.assertRaisesRegex(self.p.Refused, "has no checks"):
            self.h.handle(self.req(action="run"))
        self.assertEqual([c for c in self.cmds if c[0] == "systemd-run"], [])

    def test_stop(self):
        self.assertTrue(self.h.handle(self.req(action="stop"))["ok"])
        self.assertIn(["systemctl", "stop", "tinyguy-checks-pat_web.service"], self.cmds)


if __name__ == "__main__":
    unittest.main()
