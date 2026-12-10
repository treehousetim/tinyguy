"""API v1, the coding agents in a copy's agent terminal (dashboard/api_v1_agents.py) and the
account helper's ops behind it (agent_list, agent_start, agent_screen, agent_prompt in
lib/tinyguy/provision.py): each endpoint calls the helper, which runs tmux as the person.
The helper runs here against a fake tmux (and a fake clock for the prompt's wait); with
tmux installed, one test types into a real tmux window.

Run: python3 -m unittest tests.test_api_v1_agents
"""

import shutil
import subprocess
import sys
import unittest
import uuid
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib"), str(ROOT / "dashboard")]
import hermetic  # noqa: E402,F401
from tinyguy import provision  # noqa: E402
from test_agents import HelperCase  # noqa: E402

import api_v1  # noqa: E402
import api_v1_agents  # noqa: E402,F401  (registers the routes)

PAT = "pat@example.com"
ADMIN = "boss@example.com"


class ApiError(Exception):
    """An error answer, raised so the tests can look at it."""

    def __init__(self, status, body):
        super().__init__(body["error"]["message"])
        self.status, self.code, self.message, self.body = status, body["error"]["code"], body["error"]["message"], body


class Api:
    """/api/v1 through api_v1.dispatch, with the real account helper (provision.Helper) behind
    TestBackend: what the helper refuses comes back as it would over the socket."""

    def __init__(self, case, h):
        def helper(payload):
            try:
                return h.handle(payload)
            except provision.Refused as e:
                return {"ok": False, "error": str(e)}
        self.tb = api_v1.TestBackend(helper=helper).install()
        case.addCleanup(self.tb.uninstall)
        self.tb.person(PAT, unix="pat")
        self.tb.person(ADMIN, role="admin", unix="boss")
        self.tok = {PAT: self.tb.token(PAT), ADMIN: self.tb.token(ADMIN, role="admin")}

    def __call__(self, method, path, body=None, who=PAT, act_as=""):
        headers = {"Authorization": "Bearer " + self.tok[who], **({"Act-As": act_as} if act_as else {})}
        st, out = api_v1.dispatch(method, "/api/v1" + path, headers, body)
        if st >= 400:
            raise ApiError(st, out)
        return st, out

    @property
    def calls(self):
        return [c for c in self.tb.calls if c.get("op") != "api_token_check"]


class FakeTmux:
    """A person's tmux server: sessions of windows, each with a screen. A window given
    `work` changes its screen on each of that many looks after Enter, then stays the same."""

    def __init__(self):
        self.sessions: dict[str, dict[str, dict]] = {}
        self.calls, self.buffers, self.started = [], {}, []

    def window(self, session, name, screen="", activity=1_000_000, work=0, endless=False):
        self.sessions.setdefault(session, {})[name] = {"screen": screen, "activity": activity, "work": work,
                                                      "endless": endless, "left": 0, "typed": ""}

    @staticmethod
    def _target(t):
        s, _, w = t.partition(":")
        return s.lstrip("="), w.lstrip("=")

    def run(self, args, stdin=None):
        self.calls.append((args, stdin))
        ok = lambda out="": mock.Mock(returncode=0, stdout=out, stderr="")      # noqa: E731
        bad = mock.Mock(returncode=1, stdout="", stderr="can't find session")
        cmd = args[0]
        if cmd == "list-sessions":
            return ok("".join(f"{s}\n" for s in self.sessions)) if self.sessions else bad
        if cmd == "list-windows":
            s = args[args.index("-t") + 1].lstrip("=")
            if s not in self.sessions:
                return bad
            return ok("".join(f"{n}\t{w['activity']}\n" for n, w in self.sessions[s].items()))
        if cmd in ("capture-pane", "paste-buffer", "send-keys"):
            s, n = self._target(args[args.index("-t") + 1])
            w = self.sessions.get(s, {}).get(n)
            if w is None:
                return bad
            if cmd == "paste-buffer":
                w["typed"] += self.buffers.pop(args[args.index("-b") + 1])
                return ok()
            if cmd == "send-keys":
                w["screen"] += f"\n> {w['typed']}"
                w["typed"], w["left"] = "", w["work"]
                return ok()
            if w["left"] > 0 or w["endless"]:          # the agent at work: its screen changes each look
                w["left"] -= 1
                w["screen"] += "\n."
            if "-S" in args:
                return ok(w["screen"] + "\n\n\n")
            return ok(w["screen"])
        if cmd == "load-buffer":
            self.buffers[args[args.index("-b") + 1]] = stdin
            return ok()
        if cmd == "delete-buffer":
            self.buffers.pop(args[args.index("-b") + 1], None)
            return ok()
        raise AssertionError(f"unexpected tmux {args}")


class Clock:
    def __init__(self):
        self.t = 100.0

    def now(self):
        return self.t

    def sleep(self, s):
        self.t += s


class AgentsCase(HelperCase):
    def setUp(self):
        super().setUp()
        self.conf.write_text(self.text + '\n[agents]\nagy = true\ncodex = true\n')
        self.give("pat", "web", "api")
        self.h.dry_run = False
        self.tmux = FakeTmux()
        self.runs = []
        self.clock = Clock()
        self.h._clock, self.h._sleep = self.clock.now, self.clock.sleep
        home = Path(self.d.name) / "home"

        def fake_as_user(unix, args, stdin=None, timeout=120, extra_env=None):
            self.assertEqual(unix, "pat")
            if args[0] == "tmux":
                return self.tmux.run(args[1:], stdin)
            self.runs.append((args, extra_env))
            aw = args[args.index("start") - 1:] if "start" in args else []
            if aw and aw[0].endswith("bin/agent-window"):
                self.tmux.window(aw[2], aw[5])
            return mock.Mock(returncode=0, stdout="", stderr="")
        for name, fake in (("as_user", fake_as_user),):
            p = mock.patch.object(provision, name, side_effect=fake)
            p.start()
            self.addCleanup(p.stop)
        self.h._home = lambda u: home
        self.h._copies_present = lambda u, names: [n for n in names if n in ("web", "api")]
        self.h._kinds = lambda u, paths: ["dir" for _ in paths]
        self.h._linger = lambda u: None
        self.h._agents_installed = lambda u, on: {a.id: a.id != "codex" for a in on}
        self.api = Api(self, self.h)
        p = mock.patch.object(provision.time, "time", return_value=1_000_030)
        p.start()
        self.addCleanup(p.stop)


class ListTests(AgentsCase):
    def test_turned_on_agents_with_running_and_quiet(self):
        self.tmux.window("claude-web", "claude", activity=1_000_000)
        self.tmux.window("claude-web", "shell-x")                   # not an agent's window
        st, out = self.api("GET", "/copies/web/agents")
        self.assertEqual(st, 200)
        self.assertEqual(out, {"items": [
            {"agent": "claude", "installed": True, "running": True, "quiet_for_seconds": 30},
            {"agent": "codex", "installed": False, "running": False, "quiet_for_seconds": None},
            {"agent": "agy", "installed": True, "running": False, "quiet_for_seconds": None}]})
        self.assertEqual(self.api.calls[-1], {"op": "agent_list", "name": "web", "login": PAT, "actor": PAT,
                                              "role": "member"})

    def test_terminal_not_running(self):
        st, out = self.api("GET", "/copies/web/agents")
        self.assertEqual([a["running"] for a in out["items"]], [False, False, False])

    def test_not_on_their_list(self):
        with self.assertRaises(ApiError) as e:
            self.api("GET", "/copies/nope/agents")
        self.assertEqual((e.exception.status, e.exception.code), (400, "refused"))


class StartStopTests(AgentsCase):
    def test_start_with_a_tmux_server_running(self):
        self.tmux.window("claude-api", "claude")
        st, out = self.api("POST", "/copies/web/agents/agy", {"action": "start"})
        self.assertEqual((st, out), (200, {"agent": "agy", "running": True, "started": True}))
        args, env = self.runs[-1]
        self.assertTrue(args[0].endswith("bin/agent-window"))
        self.assertEqual(args[1:], ["start", "claude-web", str(Path(self.d.name) / "home" / "projects" / "web"),
                                    "web", "agy"])
        self.assertIn("agy", self.tmux.sessions["claude-web"])
        self.assertEqual(self.audit.call_args.args[:2], ("agents", "start agy session=claude-web"))

    def test_start_without_a_tmux_server_uses_their_systemd(self):
        self.api("POST", "/copies/web/agents/claude", {"action": "start"})
        args, _ = self.runs[-1]
        self.assertEqual(args[:3], ["bash", "-c", provision.Helper.AGENT_TMUX_SERVER])
        self.assertTrue(args[4].endswith("bin/agent-window"))
        self.assertIn("systemd-run --user", provision.Helper.AGENT_TMUX_SERVER)
        self.assertIn("RemainAfterExit=yes", provision.Helper.AGENT_TMUX_SERVER)

    def test_start_when_running_changes_nothing(self):
        self.tmux.window("claude-web", "claude")
        st, out = self.api("POST", "/copies/web/agents/claude", {"action": "start"})
        self.assertEqual(out["started"], False)
        self.assertEqual(self.runs, [])

    def test_stop_is_agents_close(self):
        self.tmux.window("claude-web", "codex")
        st, out = self.api("POST", "/copies/web/agents/codex", {"action": "stop"})
        self.assertEqual(out, {"agent": "codex", "running": False})
        self.assertEqual(self.api.calls[-1]["op"], "agents_close")
        self.assertEqual(self.runs[-1][0][1:], ["stop", "claude-web", "codex"])

    def test_needs_the_agents_scope(self):
        tok = self.api.tb.token(PAT, scopes=("read",), name="ro")
        st, out = api_v1.dispatch("POST", "/api/v1/copies/web/agents/claude", {"Authorization": "Bearer " + tok},
                                  {"action": "start"})
        self.assertEqual((st, out["error"]["code"]), (403, "forbidden"))
        self.assertEqual(self.runs, [])

    def test_refusals(self):
        for path, body, code in (("/copies/web/agents/bash", {"action": "start"}, "not_found"),
                                 ("/copies/web/agents/claude", {"action": "restart"}, "bad_request"),
                                 ("/copies/web/agents/claude", {}, "bad_request"),
                                 ("/copies/web/agents/claude", {"action": "start", "x": 1}, "bad_request"),
                                 ("/copies/web/agents/grok", {"action": "start"}, "refused"),   # off here
                                 ("/copies/nope/agents/claude", {"action": "start"}, "refused")):
            with self.subTest(path=path, body=body), self.assertRaises(ApiError) as e:
                self.api("POST", path, body)
            self.assertEqual(e.exception.code, code)
        self.assertEqual(self.runs, [])

    def test_a_copy_not_cloned(self):
        self.give("pat", "web", "fresh")
        with self.assertRaises(ApiError) as e:
            self.api("POST", "/copies/fresh/agents/claude", {"action": "start"})
        self.assertIn("no copy of fresh yet", e.exception.message)


class ScreenTests(AgentsCase):
    def test_last_lines_and_quiet(self):
        self.tmux.window("claude-web", "claude", screen="\n".join(f"row {i}  " for i in range(10)), activity=1_000_025)
        st, out = self.api("GET", "/copies/web/agents/claude/screen?lines=3")
        self.assertEqual(out, {"agent": "claude", "screen": "row 7\nrow 8\nrow 9", "quiet_for_seconds": 5})
        cap = [a for a, _ in self.tmux.calls if a[0] == "capture-pane"][-1]
        self.assertEqual(cap, ["capture-pane", "-p", "-J", "-t", "=claude-web:=claude", "-S", "-3"])
        self.assertFalse(any(a[0] in ("send-keys", "paste-buffer", "load-buffer") for a, _ in self.tmux.calls))

    def test_default_80_lines(self):
        self.tmux.window("claude-web", "claude", screen="\n".join(str(i) for i in range(100)))
        st, out = self.api("GET", "/copies/web/agents/claude/screen")
        self.assertEqual(out["screen"].split("\n"), [str(i) for i in range(20, 100)])

    def test_escape_sequences_are_left_out(self):
        self.tmux.window("claude-web", "claude", screen="\x1b[1;32mgreen\x1b[0m \x1b]0;title\x07done\r")
        st, out = self.api("GET", "/copies/web/agents/claude/screen")
        self.assertEqual(out["screen"], "green done")

    def test_refusals(self):
        with self.assertRaises(ApiError) as e:
            self.api("GET", "/copies/web/agents/claude/screen")
        self.assertEqual(e.exception.code, "refused")                # not running
        self.assertIn("start it first", e.exception.message)
        self.tmux.window("claude-web", "claude")
        for lines in ("0", "2001", "x", "-1"):
            with self.subTest(lines=lines), self.assertRaises(ApiError) as e:
                self.api("GET", f"/copies/web/agents/claude/screen?lines={lines}")
            self.assertEqual(e.exception.code, "bad_request")
        for lines in (0, 2001, "5", True, 2.0):                       # the helper checks too
            with self.subTest(helper_lines=lines), self.assertRaises(provision.Refused):
                self.h.handle({"op": "agent_screen", "login": PAT, "name": "web", "agent": "claude", "lines": lines})


class PromptTests(AgentsCase):
    def prompt(self, body, **kw):
        return self.api("POST", "/copies/web/agents/claude/prompt", body, **kw)

    def test_types_through_a_buffer_then_enter(self):
        self.tmux.window("claude-web", "claude")
        st, out = self.prompt({"text": "fix the\ntests\tplease"})
        self.assertEqual((st, out), (200, {"sent": True, "quiet": False}))
        calls = [(a, i) for a, i in self.tmux.calls if a[0] in ("load-buffer", "paste-buffer", "send-keys")]
        (load, text), (paste, _), (enter, _) = calls
        buf = load[load.index("-b") + 1]
        self.assertEqual(load, ["load-buffer", "-b", buf, "-"])
        self.assertEqual(text, "fix the tests please")              # on stdin, newlines as spaces
        self.assertEqual(paste, ["paste-buffer", "-d", "-p", "-b", buf, "-t", "=claude-web:=claude"])
        self.assertEqual(enter, ["send-keys", "-t", "=claude-web:=claude", "Enter"])
        self.assertTrue(all("fix the" not in " ".join(a) for a, _ in self.tmux.calls))   # never in arguments
        self.assertEqual(self.clock.t, 100.3)                       # the paste settles before Enter

    def test_wait_until_quiet(self):
        self.tmux.window("claude-web", "claude", screen="Claude", work=6)
        st, out = self.prompt({"text": "hello", "wait": 120, "lines": 7})
        self.assertEqual(out, {"sent": True, "quiet": True, "screen": "> hello" + "\n." * 6})
        # the first look right after Enter, five more changes half a second apart, then three
        # seconds of the same screen
        self.assertAlmostEqual(self.clock.t, 100.3 + 5 * 0.5 + 3.0)

    def test_wait_runs_out(self):
        self.tmux.window("claude-web", "claude", screen="Claude", endless=True)
        st, out = self.prompt({"text": "hello", "wait": 10})
        self.assertEqual(out["quiet"], False)
        self.assertAlmostEqual(self.clock.t, 100.3 + 10)
        self.assertIn("> hello", out["screen"])

    def test_window_ends_while_waiting(self):
        self.tmux.window("claude-web", "claude", screen="Claude", endless=True)
        orig = self.tmux.run

        def ending(args, stdin=None):
            if args[0] == "capture-pane" and self.clock.t > 102:
                self.tmux.sessions.clear()
            return orig(args, stdin)
        self.tmux.run = ending
        st, out = self.prompt({"text": "hello", "wait": 60})
        self.assertEqual(out, {"sent": True, "quiet": False, "screen": ""})
        self.assertLess(self.clock.t, 104)

    def test_acting_as_the_person(self):
        self.tmux.window("claude-web", "claude")
        st, out = self.prompt({"text": "the secret is hunter2"}, who=ADMIN, act_as=PAT)
        self.assertEqual(out, {"sent": True, "quiet": False, "acting_as": PAT})
        self.assertEqual(self.api.calls[-1]["login"], PAT)
        self.assertTrue(any(a.startswith(f"as={PAT} op=agent_prompt name=web by={ADMIN}") for a in self.api.tb.audits))
        action, detail, by = self.audit.call_args.args
        self.assertEqual((action, detail, by), ("agents", "prompt claude session=claude-web chars=21 wait=0", PAT))
        self.assertNotIn("hunter2", str(self.audit.call_args_list) + str(self.api.tb.audits))

    def test_refusals(self):
        for body in ({}, {"text": ""}, {"text": "  "}, {"text": 5}, {"text": "x" * 16001},
                     {"text": "hi", "wait": 601}, {"text": "hi", "wait": -1}, {"text": "hi", "wait": True},
                     {"text": "hi", "wait": 1.5}, {"text": "hi", "lines": 0}, {"text": "hi", "enter": False}):
            with self.subTest(body=body), self.assertRaises(ApiError) as e:
                self.prompt(body)
            self.assertEqual(e.exception.code, "bad_request")
        with self.assertRaises(ApiError) as e:                       # not running: nothing typed
            self.prompt({"text": "hi"})
        self.assertEqual(e.exception.code, "refused")
        self.assertEqual(self.tmux.calls[-1][0][0], "list-windows")
        with self.assertRaises(ApiError) as e:
            self.api("POST", "/copies/web/agents/gemini/prompt", {"text": "hi"})
        self.assertEqual(e.exception.code, "not_found")

    def test_waiting_prompts_per_person(self):
        self.tmux.window("claude-web", "claude")
        self.h._agent_waits[PAT] = provision.Helper.AGENT_WAITS_PER_LOGIN
        self.addCleanup(self.h._agent_waits.clear)
        with self.assertRaises(ApiError) as e:
            self.prompt({"text": "hi", "wait": 5})
        self.assertIn("waiting already", e.exception.message)
        self.h._agent_waits.clear()
        self.prompt({"text": "hi", "wait": 5})
        self.assertEqual(self.h._agent_waits, {})                    # the slot is given back

    def test_helper_lock(self):
        self.assertIn("agent_prompt", provision.Helper.UNLOCKED_OPS)  # a wait doesn't hold up other changes
        self.assertIn("agent_screen", provision.Helper.READ_ONLY_OPS)
        self.assertIn("agent_list", provision.Helper.READ_ONLY_OPS)
        self.assertGreater(api_v1.HELPER_TIMEOUTS.get("agent_prompt", 900), provision.Helper.AGENT_WAIT_MAX)


class RouteTests(unittest.TestCase):
    def test_registered(self):
        mine = {(r.method, r.path): (r.scope, r.mcp) for r in api_v1.routes() if "/agents" in r.path}
        self.assertEqual(mine, {
            ("GET", "/copies/{name}/agents"): ("read", "list_agents"),
            ("POST", "/copies/{name}/agents/{agent}"): ("agents", "start_stop_agent"),
            ("POST", "/copies/{name}/agents/{agent}/prompt"): ("agents", "prompt_agent"),
            ("GET", "/copies/{name}/agents/{agent}/screen"): ("read", "read_agent_screen")})


@unittest.skipUnless(shutil.which("tmux"), "tmux isn't installed")
class RealTmuxTests(HelperCase):
    """agent_prompt against a real tmux server of its own (-L), a window running cat."""

    def setUp(self):
        super().setUp()
        self.give("pat", "web")
        self.h.dry_run = False
        self.sock = f"tg-test-{uuid.uuid4().hex[:8]}"
        tmux = ["tmux", "-L", self.sock, "-f", "/dev/null"]
        subprocess.run([*tmux, "new-session", "-d", "-s", "claude-web", "-n", "claude", "-x", "80", "-y", "24", "cat"],
                       check=True, timeout=10)
        self.addCleanup(subprocess.run, [*tmux, "kill-server"], check=False, timeout=10)

        def fake_as_user(unix, args, stdin=None, timeout=120, extra_env=None):
            return subprocess.run([*tmux, *args[1:]], input=stdin, capture_output=True, text=True, timeout=timeout)
        p = mock.patch.object(provision, "as_user", side_effect=fake_as_user)
        p.start()
        self.addCleanup(p.stop)

    def test_prompt_and_wait(self):
        r = self.h.handle({"op": "agent_prompt", "login": PAT, "name": "web", "agent": "claude",
                           "text": "hello from the api", "wait": 20, "lines": 5})
        self.assertTrue(r["quiet"])
        self.assertIn("hello from the api", r["screen"])
        s = self.h.handle({"op": "agent_screen", "login": PAT, "name": "web", "agent": "claude", "lines": 5})
        self.assertIn("hello from the api", s["screen"])


if __name__ == "__main__":
    unittest.main()
