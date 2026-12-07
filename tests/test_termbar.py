"""The dashboard on a phone: the terminal key bar's keys (termbar.js, run in node), and the
dashboard page loading it.

Run: python3 -m unittest discover -s tests
"""

import json
import re
import shutil
import subprocess
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
STATIC = ROOT / "dashboard" / "static"


def run_keys(script: str) -> dict:
    """termbar.js's key functions (everything before the page part), then <script>, in node."""
    node = shutil.which("node")
    if not node:
        raise unittest.SkipTest("node isn't installed")
    src = (STATIC / "termbar.js").read_text()
    head = src.split("\n// ------------------------------------------------------------------ the page\n")[0]
    r = subprocess.run([node, "-e", head + "\n" + script], capture_output=True, text=True, timeout=30)
    if r.returncode != 0:
        raise AssertionError(r.stderr)
    return json.loads(r.stdout)


class KeyBarTests(unittest.TestCase):
    def test_each_key(self):
        got = run_keys("""
const keys = ["esc", "tab", "enter", "ctrlc", "pipe", "tilde", "slash", "dash", "up", "down", "right", "left"];
const out = {};
for (const k of keys) out[k] = [termKeyData(k), termKeyData(k, { ctrl: true }), termKeyData(k, { appCursor: true })];
out.unknown = termKeyData("nope");
console.log(JSON.stringify(out));
""")
        self.assertEqual(got["esc"], ["\x1b", "\x1b", "\x1b"])
        self.assertEqual(got["tab"], ["\t", "\t", "\t"])
        self.assertEqual(got["enter"], ["\r", "\r", "\r"])
        self.assertEqual(got["ctrlc"][0], "\x03")
        self.assertEqual(got["pipe"][0], "|")
        self.assertEqual(got["tilde"], ["~", "\x1e", "~"])         # Ctrl-~ is Ctrl-^
        self.assertEqual(got["slash"], ["/", "\x1f", "/"])         # Ctrl-/ is Ctrl-_ (undo in many programs)
        self.assertEqual(got["dash"], ["-", "\x1f", "-"])
        # arrows: normal mode, with Ctrl (xterm's modifier 5), application cursor mode (DECCKM)
        self.assertEqual(got["up"], ["\x1b[A", "\x1b[1;5A", "\x1bOA"])
        self.assertEqual(got["down"], ["\x1b[B", "\x1b[1;5B", "\x1bOB"])
        self.assertEqual(got["right"], ["\x1b[C", "\x1b[1;5C", "\x1bOC"])
        self.assertEqual(got["left"], ["\x1b[D", "\x1b[1;5D", "\x1bOD"])
        self.assertEqual(got["unknown"], "")

    def test_ctrl_with_a_typed_character(self):
        got = run_keys("""
console.log(JSON.stringify(["a", "c", "C", "z", "[", "\\\\", "]", "@", " ", "?", "1", "é", "ab", "\\t"].map(ctrlChar)));
""")
        self.assertEqual(got, ["\x01", "\x03", "\x03", "\x1a", "\x1b", "\x1c", "\x1d", "\x00", "\x00", "\x7f", "1", "é", "ab", "\t"])

    def test_every_key_on_the_bar_types_something(self):
        page = (STATIC / "index.html").read_text()
        bar = re.search(r'<div class="keys" id="keys".*?</div>', page, re.S)[0]
        keys = re.findall(r'data-key="([a-z]+)"', bar)
        self.assertEqual(keys[:3], ["esc", "tab", "ctrl"])
        for k in ("left", "up", "down", "right", "pipe", "tilde", "slash", "dash"):
            self.assertIn(k, keys)
        self.assertEqual(re.findall(r'data-font="(-?1)"', bar), ["-1", "1"])     # A− and A+
        typed = run_keys(f"console.log(JSON.stringify({json.dumps(keys)}.map((k) => termKeyData(k))));")
        for k, data in zip(keys, typed):
            with self.subTest(k):
                self.assertTrue(data or k in ("ctrl", "hide"), k)          # Ctrl and Hide act on the bar itself
        # every button has a name a screen reader can say
        for b in re.findall(r"<button[^>]*>.*?</button>", bar, re.S):
            self.assertTrue(re.search(r'aria-label="[^"]+"', b) or re.search(r">\s*[A-Za-z^]+\s*<", b), b)


class PageTests(unittest.TestCase):
    def test_the_dashboard_loads_its_scripts_and_styles(self):
        page = (STATIC / "index.html").read_text()
        refs = re.findall(r'(?:src|href)="([^"#:]+\.(?:js|css|svg|png|webmanifest))"', page)
        self.assertIn("termbar.js", refs)
        self.assertLess(refs.index("app.js"), refs.index("termbar.js"))      # it uses app.js's functions
        for ref in refs:
            with self.subTest(ref):
                self.assertTrue((STATIC / ref.lstrip("/")).is_file(), ref)

    def test_no_inline_styles_or_scripts(self):
        # The pages' Content-Security-Policy allows neither (dashboard/server.py SECURITY_HEADERS).
        for f in STATIC.glob("*.html"):
            with self.subTest(f.name):
                text = f.read_text()
                self.assertNotRegex(text, r"<script(?![^>]*\bsrc=)")
                self.assertNotRegex(text, r"\sstyle=")
                self.assertNotIn("<style", text)


if __name__ == "__main__":
    unittest.main()
