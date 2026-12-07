"""Closing one agent's window in a copy's agent terminal (op agents_close), and the
terminal settings that make the mouse wheel scroll a window's history."""
import sys
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401
from tinyguy import provision  # noqa: E402
from test_agents import HelperCase  # noqa: E402

PAT = {"login": "pat@example.com"}


class AgentCloseTests(HelperCase):
    def setUp(self):
        super().setUp()
        self.conf.write_text(self.text + '\n[agents]\nagy = true\ncodex = true\n\n[[project]]\nname = "web"\nrepo = "acme/web"\n')

    def run_close(self, agent, rc_active=False, stop_rc=0):
        calls = []

        def fake_as_user(unix, args, **kw):
            calls.append(args)
            if args[:2] == ["systemctl", "--user"]:
                return mock.Mock(returncode=0 if rc_active else 3, stdout="", stderr="")
            return mock.Mock(returncode=stop_rc, stdout="", stderr="no such window")
        self.h.dry_run = False
        with mock.patch.object(provision, "as_user", side_effect=fake_as_user):
            r = self.h.handle({"op": "agents_close", **PAT, "name": "web", "agent": agent})
        return r, calls

    def test_closes_that_agents_window_only(self):
        r, calls = self.run_close("agy")
        self.assertEqual(r, {"ok": True})
        stop = calls[-1]
        self.assertTrue(stop[0].endswith("bin/agent-window"))
        self.assertEqual(stop[1:], ["stop", stop[2], "agy"])
        self.assertFalse(any(c[:2] == ["systemctl", "--user"] for c in calls))   # only Claude checks Remote Control

    def test_claude_with_remote_control_on_is_kept(self):
        with self.assertRaises(provision.Refused) as e:
            self.run_close("claude", rc_active=True)
        self.assertIn("Remote Control", str(e.exception))
        r, calls = self.run_close("claude", rc_active=False)
        self.assertEqual(r, {"ok": True})

    def test_refusals(self):
        for agent in ("", "bash", "../x", "Antigravity", "gemini"):
            with self.subTest(agent=agent), self.assertRaises(provision.Refused):
                self.h.handle({"op": "agents_close", **PAT, "name": "web", "agent": agent})
        with self.assertRaises(provision.Refused):
            self.h.handle({"op": "agents_close", **PAT, "name": "no-such-copy", "agent": "agy"})
        with self.assertRaises(provision.Refused):            # not a person on the list
            self.h.handle({"op": "agents_close", "login": "stranger@example.com", "name": "web", "agent": "agy"})
        with self.assertRaises(provision.Refused):            # agent-window failed
            self.run_close("codex", stop_rc=1)


class TerminalSettingsTests(unittest.TestCase):
    def test_every_attach_sets_mouse_and_history(self):
        src = (ROOT / "bin" / "claude-term").read_text()
        self.assertIn("set-option -g mouse on", src)
        self.assertIn("history-limit 50000", src)
        attaches = [l for l in src.splitlines() if l.strip().startswith("exec tmux attach-session") and "read-only" not in l]
        self.assertGreaterEqual(len(attaches), 4)
        lines = src.splitlines()
        for i, l in enumerate(lines):
            if l in attaches:
                self.assertIn("tg_tmux_settings", lines[i - 1], f"settings before: {l}")
        self.assertNotIn("new-session -A", src)

    def test_option_drag_selects(self):
        for f in ("tinyguy-term.service", "tinyguy-term@.service"):
            self.assertIn("macOptionClickForcesSelection=true", (ROOT / "systemd" / f).read_text())


if __name__ == "__main__":
    unittest.main()
