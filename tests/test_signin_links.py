"""Sign-in links read back from an agent's sign-in window, joined where they were wrapped."""
import sys
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401
from tinyguy import provision  # noqa: E402
from tinyguy.agents import signin_links  # noqa: E402
from test_agents import HelperCase  # noqa: E402

LINK = ("https://accounts.google.com/o/oauth2/auth?access_type=offline&client_id=1071-x.apps.googleusercontent.com"
        "&code_challenge=CK0uerJb96nKkH1uqrME7OJ5&scope=https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fcloud-platform+openid"
        "&state=ip6H-uIxOXFivWLQAHWARA")


def wrapped(link, width, indent=""):
    return "\n".join(indent + link[i:i + width] for i in range(0, len(link), width))


class SigninLinkTests(unittest.TestCase):
    def test_agys_screen_one_space_indent_narrower_than_the_terminal(self):
        screen = "Your browser should open automatically. If not:\n\n" + wrapped(LINK, 60, " ") + \
                 "\n\nIf you aren't automatically redirected, paste the authorization code below:\n\nauthorization code..."
        self.assertEqual(signin_links(screen), [LINK])

    def test_wrapped_by_the_terminal_at_its_width(self):
        self.assertEqual(signin_links("Open:\n" + wrapped(LINK, 80) + "\n"), [LINK])

    def test_text_after_a_link_isnt_joined(self):
        self.assertEqual(signin_links("go to https://a.example/x now\nhttps://b.example/y\nnext line"),
                         ["https://a.example/x", "https://b.example/y"])

    def test_a_line_with_spaces_or_a_deep_indent_ends_the_link(self):
        self.assertEqual(signin_links("https://a.example/abc\nand more text"), ["https://a.example/abc"])
        self.assertEqual(signin_links("https://a.example/abc\n        def"), ["https://a.example/abc"])

    def test_no_link(self):
        self.assertEqual(signin_links("nothing here\n"), [])


AGY_SCREEN = ("Your browser should open automatically. If not:\n\n" + wrapped(LINK, 60, " ")
              + "\n\nauthorization code...")


class SigninLinkOpTests(HelperCase):
    """op agents_signin_link: the sign-in tab names its agent; My terminal (no agent) gets the
    link of the sign-in window the home session shows."""

    def run_op(self, agent, windows="0 bash\n1 signin-agy\n", screen=AGY_SCREEN, capture_rc=0):
        calls = []

        def fake_as_user(unix, args, **kw):
            calls.append(args)
            if args[1] == "list-windows":
                return mock.Mock(returncode=0, stdout=windows, stderr="")
            return mock.Mock(returncode=capture_rc, stdout=screen, stderr="")
        self.h.dry_run = False
        with mock.patch.object(provision, "as_user", side_effect=fake_as_user):
            r = self.h.handle({"op": "agents_signin_link", "login": "pat@example.com", "agent": agent})
        return r, calls

    def test_named_agent(self):
        r, calls = self.run_op("agy")
        self.assertEqual(r, {"ok": True, "agent": "agy", "link": LINK})
        self.assertEqual(calls, [["tmux", "capture-pane", "-p", "-S", "-300", "-t", "=home:=signin-agy"]])

    def test_my_terminal_showing_a_sign_in_window(self):
        r, calls = self.run_op("", windows="0 bash\n1 signin-agy\n")
        self.assertEqual(r, {"ok": True, "agent": "agy", "link": LINK})
        self.assertEqual(calls[-1][-1], "=home:=signin-agy")

    def test_my_terminal_showing_another_window(self):
        for windows in ("1 bash\n0 signin-agy\n", "1 signin-../x\n", "1 signin-agy x\n", ""):
            with self.subTest(windows=windows):
                r, calls = self.run_op("", windows=windows)
                self.assertEqual(r, {"ok": True, "agent": "", "link": ""})
                self.assertEqual(len(calls), 1)                 # no screen read

    def test_no_window_or_no_link(self):
        self.assertEqual(self.run_op("codex", capture_rc=1)[0], {"ok": True, "agent": "codex", "link": ""})
        self.assertEqual(self.run_op("agy", screen="Signing in to agy.\n")[0], {"ok": True, "agent": "agy", "link": ""})

    def test_refusals(self):
        for agent in ("../x", "Agy", "a b", "x" * 21):
            with self.subTest(agent=agent), self.assertRaises(provision.Refused):
                self.run_op(agent)
        with self.assertRaises(provision.Refused):
            self.h.handle({"op": "agents_signin_link", "login": "stranger@example.com", "agent": "agy"})


if __name__ == "__main__":
    unittest.main()
