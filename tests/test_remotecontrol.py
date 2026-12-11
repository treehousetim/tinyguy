"""Remote Control's state (lib/tinyguy/remotecontrol.py), the account helper's rc_status and
the API's GET /copies/{name}/rc, GET /remote-control and the copies' remote_control: what is
read as the person (the mark, the Claude window, the Remote Control process, Claude Code's
bridge pointer) and how it is described; and bin/claude-shell's session name.

Run: python3 -m unittest tests.test_remotecontrol
"""

import json
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib"), str(ROOT / "dashboard")]
import hermetic  # noqa: E402,F401
from tinyguy import lists, provision  # noqa: E402
from tinyguy import config as cfg  # noqa: E402
from tinyguy import remotecontrol as rcs  # noqa: E402
from test_api_v1_agents import PAT, Api, ApiError  # noqa: E402
from test_agents import HelperCase  # noqa: E402

import api_v1_copies  # noqa: E402,F401  (registers the routes)
import api_v1_sites  # noqa: E402,F401

NOW = 1_000_000


class Names(unittest.TestCase):
    def test_claude_shell_falls_back_to_its_own_name(self):
        # Without tinyguy.remotecontrol's title (no $here/lib here): tg-<account>-<name>.
        text = (ROOT / "bin" / "claude-shell").read_text()
        fn = re.search(r"^rc_args\(\) \{\n.*?^\}\n", text, re.S | re.M).group(0)
        account = subprocess.run(["id", "-un"], capture_output=True, text=True, check=True).stdout.strip()
        with tempfile.TemporaryDirectory() as home:
            for name in ("shop", "web.v2", "n" * 80):
                (Path(home) / ".config" / "tinyguy" / "rc").mkdir(parents=True, exist_ok=True)
                (Path(home) / ".config" / "tinyguy" / "rc" / name).touch()
                out = subprocess.run(["bash", "-c", fn + 'rc_args | tr "\\0" "\\n"'], capture_output=True, text=True,
                                     env={"HOME": home, "name": name, "PATH": "/usr/bin:/bin"}, check=True).stdout
                self.assertEqual(out.splitlines(), ["--remote-control", f"tg-{account}-{name}"[:rcs.NAME_MAX]])
            out = subprocess.run(["bash", "-c", fn + "rc_args"], capture_output=True, text=True,
                                 env={"HOME": home, "name": "off", "PATH": "/usr/bin:/bin"}, check=True).stdout
            self.assertEqual(out, "")                      # no mark: no option

    def test_folder_key_and_url(self):
        self.assertEqual(rcs.folder_key("/home/tim/projects/web.v2"), "-home-tim-projects-web-v2")
        self.assertEqual(rcs.folder_key("/" + "x" * 300), "")
        self.assertEqual(rcs.session_url("cse_01Abc"), "https://claude.ai/code/session_01Abc")
        self.assertEqual(rcs.session_url("session_01Abc"), "https://claude.ai/code/session_01Abc")
        for bad in ("", "a/b", "x y", None, 5):
            self.assertEqual(rcs.session_url(bad), "")

    def test_rc_arg(self):
        self.assertEqual(rcs.rc_arg(["--continue", "--remote-control", "tg-a-b", "--x"]), "tg-a-b")
        self.assertEqual(rcs.rc_arg(["--rc=tg-a-b"]), "tg-a-b")
        self.assertEqual(rcs.rc_arg(["--remote-control"]), "")
        self.assertEqual(rcs.rc_arg(["--remote-control", "--continue"]), "")
        self.assertIsNone(rcs.rc_arg(["--continue"]))


class Describe(unittest.TestCase):
    def test_off(self):
        self.assertEqual(rcs.describe("web", {"on": False}, NOW, "example · web · main"),
                         {"on": False, "state": "off", "session_name": "example · web · main", "agent": "claude"})

    def test_offline(self):
        self.assertEqual(rcs.describe("web", {"on": True}, NOW)["state"], "offline")
        out = rcs.describe("web", {"on": True, "activity": NOW - 5}, NOW)     # the window, no Claude in it
        self.assertEqual((out["state"], out["last_activity"]), ("offline", NOW - 5))
        self.assertNotIn("started_at", out)

    def test_connected_and_idle(self):
        proc = {"pid": 42, "session_name": "tg-OWNx-main", "started": NOW - 900}
        out = rcs.describe("web", {"on": True, "activity": NOW - 10, "process": proc,
                                          "pointer": {"session_id": "cse_01X", "pid": 42}}, NOW)
        self.assertEqual(out, {"on": True, "state": "connected", "session_name": "tg-OWNx-main", "agent": "claude",
                               "started_at": NOW - 900, "last_activity": NOW - 10,
                               "url": "https://claude.ai/code/session_01X"})
        out = rcs.describe("web", {"on": True, "activity": NOW - rcs.IDLE_AFTER, "process": proc}, NOW)
        self.assertEqual(out["state"], "idle")
        self.assertNotIn("url", out)

    def test_a_pointer_from_another_claude_gives_no_address(self):
        proc = {"pid": 42, "session_name": "tg-tim-web", "started": NOW}
        out = rcs.describe("web", {"on": True, "activity": NOW, "process": proc,
                                          "pointer": {"session_id": "cse_01X", "pid": 7}}, NOW)
        self.assertNotIn("url", out)
        out = rcs.describe("web", {"on": True, "activity": NOW, "process": proc,
                                          "pointer": {"session_id": "cse_01X", "pid": None}}, NOW)
        self.assertEqual(out["url"], "https://claude.ai/code/session_01X")


class Facts(unittest.TestCase):
    """u_facts, with a home folder, a fake tmux and a fake /proc."""

    def setUp(self):
        d = tempfile.TemporaryDirectory()
        self.addCleanup(d.cleanup)
        self.home = Path(d.name)
        rc = self.home / ".config" / "tinyguy" / "rc"
        rc.mkdir(parents=True)
        for n in ("web", "api", "g"):
            (rc / n).touch()
        (self.home / "projects" / "web").mkdir(parents=True)
        key = rcs.folder_key(str((self.home / "projects" / "web").resolve()))
        ptr = self.home / ".claude" / "projects" / key
        ptr.mkdir(parents=True)
        (ptr / "bridge-pointer.json").write_text(json.dumps({"sessionId": "cse_01W", "environmentId": "e",
                                                             "source": "repl", "pid": 300}))
        windows = "claude-web\tclaude\t990\t100\nclaude-web\tcodex\t991\t101\nclaude-api\tclaude\t500\t200\n"
        self.run_ = mock.patch.object(rcs.subprocess, "run",
                                      return_value=mock.Mock(returncode=0, stdout=windows, stderr=""))
        self.run_.start()
        self.addCleanup(self.run_.stop)
        # web: bash (100) -> claude --remote-control (300); api: bash (200) running no Claude
        procs = {100: (1, 0), 300: (100, 5000), 200: (1, 0), 301: (200, 10)}
        argv = {100: ["bash", "claude-shell", "web"], 300: ["claude", "--continue", "--remote-control", "tg-x-web"],
                200: ["bash", "claude-shell", "api"], 301: ["sleep", "3"]}
        for name, value in (("_procs", lambda: procs), ("_argv", lambda pid: argv.get(pid, [])),
                            ("_boot_time", lambda: 900_000)):
            p = mock.patch.object(rcs, name, side_effect=value)
            p.start()
            self.addCleanup(p.stop)

    def test_facts(self):
        out = rcs.u_facts(str(self.home), ["web", "api", "g", "off"])
        tick = __import__("os").sysconf("SC_CLK_TCK")
        self.assertEqual(out["web"], {"on": True, "activity": 990,
                                      "process": {"pid": 300, "session_name": "tg-x-web", "started": 900_000 + 5000 // tick},
                                      "pointer": {"session_id": "cse_01W", "pid": 300}})
        self.assertEqual(out["api"], {"on": True, "activity": 500})
        self.assertEqual(out["g"], {"on": True})             # no tmux session
        self.assertEqual(out["off"], {"on": False})

    def test_nothing_on_reads_nothing(self):
        self.run_.stop()
        with mock.patch.object(rcs.subprocess, "run") as run:
            out = rcs.u_facts(str(self.home), ["off"])
        self.assertEqual(out, {"off": {"on": False}})
        run.assert_not_called()


class Endpoints(HelperCase):
    """The helper's rc_status behind the API, with u_facts' answer given."""

    def setUp(self):
        super().setUp()
        lst = lists.PersonalList("pat", (cfg.Project("web", "acme/web", "web"), cfg.Project("api", "acme/api", "api"),
                                         cfg.Project("lib", "acme/lib", "lib")))
        lists.save(lst.with_group(cfg.Workspace("g", "G", [lst.copy("lib")])), self.lists_dir)
        self.h.dry_run = False
        self.h._home = lambda u: Path("/home/pat")
        self.facts = {"web": {"on": True, "activity": NOW - 10,
                              "process": {"pid": 3, "session_name": "tg-pat-web", "started": NOW - 60},
                              "pointer": {"session_id": "cse_01W", "pid": 3}},
                      "api": {"on": False}, "lib": {"on": False}, "g": {"on": True}}
        self.asked = []

        def run_as(unix, fn, home, *args, timeout=120):
            self.assertEqual((unix, home), ("pat", "/home/pat"))
            if fn is rcs.u_sync:              # the titles: "want-<name>" stands for each one
                sp, rename = args
                self.assertFalse(rename)
                return {n: {"want": f"want-{n}", "on": self.facts[n]["on"]} for n in sp}
            self.assertIs(fn, rcs.u_facts)
            self.asked.append(args[0])
            return {n: self.facts[n] for n in args[0]}
        for target, name, fake in ((provision, "run_as", run_as),
                                   (provision.time, "time", lambda: NOW)):
            p = mock.patch.object(target, name, side_effect=fake)
            p.start()
            self.addCleanup(p.stop)
        self.api = Api(self, self.h)

    def test_one(self):
        st, out = self.api("GET", "/copies/web/rc")
        self.assertEqual(st, 200)
        self.assertEqual(out, {"on": True, "state": "connected", "session_name": "tg-pat-web", "agent": "claude",
                               "started_at": NOW - 60, "last_activity": NOW - 10,
                               "url": "https://claude.ai/code/session_01W"})
        self.assertEqual(self.asked, [["web"]])
        self.assertEqual(self.api("GET", "/copies/g/rc")[1]["state"], "offline")
        self.assertEqual(self.api("GET", "/copies/lib/rc")[1],     # a group member: its group's name
                         {"on": False, "state": "off", "session_name": "want-g", "agent": "claude", "group": "g"})
        self.assertEqual(self.api("GET", "/copies/api/rc")[1]["session_name"], "want-api")

    def test_unknown_name(self):
        with self.assertRaises(ApiError) as e:
            self.api("GET", "/copies/nope/rc")
        self.assertEqual((e.exception.status, e.exception.code), (404, "not_found"))

    def test_list_holds_those_on(self):
        st, out = self.api("GET", "/remote-control")
        self.assertEqual(st, 200)
        self.assertEqual([(s["name"], s["kind"], s["state"]) for s in out["sessions"]],
                         [("web", "copy", "connected"), ("g", "group", "offline")])
        self.assertEqual(self.asked, [["web", "api", "lib", "g"]])

    def test_copies_carry_it(self):
        real = self.api.tb.fake

        def other(p):
            if p["op"] in ("copies", "copies_git"):
                return {"ok": True, "copies": {}}
            return real(p)
        self.api.tb.fake = other
        st, out = self.api("GET", "/copies")
        by = {c["name"]: c for c in out["copies"]}
        self.assertEqual(by["web"]["remote_control"]["state"], "connected")
        self.assertEqual(by["lib"]["remote_control"], {"on": False, "state": "off", "session_name": "want-g",
                                                       "agent": "claude"})

    def test_read_only_op(self):
        self.assertIn("rc_status", provision.Helper.READ_ONLY_OPS)


if __name__ == "__main__":
    unittest.main()
