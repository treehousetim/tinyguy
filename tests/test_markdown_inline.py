"""Bold, italic and links around inline code in the docs renderer."""
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401
from tinyguy import markdown as md  # noqa: E402


class InlineTests(unittest.TestCase):
    def test_markup_around_code(self):
        self.assertEqual(md._inline("**`.tinyguy.toml`**: x"), "<strong><code>.tinyguy.toml</code></strong>: x")
        self.assertEqual(md._inline("*a `b` c*"), "<em>a <code>b</code> c</em>")
        self.assertEqual(md._inline("[`x`](/docs)"), '<a href="/docs"><code>x</code></a>')

    def test_code_stays_literal_and_escaped(self):
        self.assertEqual(md._inline("`**not bold** <b>`"), "<code>**not bold** &lt;b&gt;</code>")
        self.assertEqual(md._inline("[bad](javascript:x)"), "[bad](javascript:x)")
        self.assertEqual(md._inline("a\x00 0\x00 b"), "a 0 b")        # a stray placeholder byte isn't a code span

    def test_heading_ids_match_the_links(self):
        """Every #anchor link in docs/REPO-CONFIG.md names a heading the docs page has."""
        import re
        text = (ROOT / "docs" / "REPO-CONFIG.md").read_text()
        ids = set(re.findall(r'<h\d id="([^"]+)"', md.render(text)))
        self.assertEqual(md.slug(md._inline("`[secrets]`: values the repository needs and doesn't hold")),
                         "secrets-values-the-repository-needs-and-doesnt-hold")
        for anchor in re.findall(r"\]\(#([^)]+)\)", text):
            self.assertIn(anchor, ids)

    def test_repo_config_has_no_stray_bold_marks(self):
        import re
        html = md.render((ROOT / "docs" / "REPO-CONFIG.md").read_text())
        self.assertEqual(re.findall(r"\*\*", re.sub(r"<code>.*?</code>", "", html)), [])


if __name__ == "__main__":
    unittest.main()
