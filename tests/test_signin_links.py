"""Sign-in links read back from an agent's sign-in window, joined where they were wrapped."""
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401
from tinyguy.agents import signin_links  # noqa: E402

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


if __name__ == "__main__":
    unittest.main()
