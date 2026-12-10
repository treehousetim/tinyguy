"""Settings → Personal → SSH keys: the guide for making a key and logging in (sshguide.js, run in
node against a small stand-in for the browser's DOM).

Run: python3 -m unittest discover -s tests
"""

import json
import shutil
import subprocess
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
STATIC = ROOT / "dashboard" / "static"

# Enough of document for accounts.js's el() and sshguide.js: elements with attributes,
# children, text, listeners and cloneNode; text nodes for strings.
DOM = r"""
class Text { constructor(t) { this.data = String(t); } get textContent() { return this.data; }
  cloneNode() { return new Text(this.data); } }
class Element {
  constructor(tag) { this.tagName = tag.toUpperCase(); this.attrs = {}; this.childNodes = []; this.listeners = {}; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
  append(...kids) { for (const k of kids) this.childNodes.push(typeof k === "string" ? new Text(k) : k); }
  set textContent(t) { this.childNodes = [new Text(t)]; }
  get textContent() { return this.childNodes.map((c) => c.textContent).join(""); }
  cloneNode(deep) { const n = new Element(this.tagName); n.attrs = { ...this.attrs };
    if (deep) n.childNodes = this.childNodes.map((c) => c.cloneNode(true)); return n; }
  all(tag) { const out = []; for (const c of this.childNodes) if (c instanceof Element) {
    if (c.tagName === tag.toUpperCase()) out.push(c); out.push(...c.all(tag)); } return out; }
}
globalThis.document = { createElement: (tag) => new Element(tag), querySelector: () => null };
"""


def run_guide(script: str) -> dict:
    """accounts.js and sshguide.js, then <script>, in node."""
    node = shutil.which("node")
    if not node:
        raise unittest.SkipTest("node isn't installed")
    src = DOM + (STATIC / "accounts.js").read_text() + "\n" + (STATIC / "sshguide.js").read_text() + "\n" + script
    r = subprocess.run([node, "-e", src], capture_output=True, text=True, timeout=30)
    if r.returncode != 0:
        raise AssertionError(r.stderr)
    return json.loads(r.stdout)


class SshGuideTests(unittest.TestCase):
    def setUp(self):
        self.got = run_guide("""
const g = sshGuide({ account: "alice-smith", host: "tiny.tail1234.ts.net" });
console.log(JSON.stringify({
  cls: g.getAttribute("class"),
  text: g.textContent,
  headings: g.all("h3").map((h) => h.textContent),
  devices: g.all("summary").map((s) => s.textContent),
  blocks: g.all("pre").map((p) => p.textContent),
  copies: g.all("button").filter((b) => b.textContent === "Copy").length,
}));
""")

    def test_it_renders_both_parts_and_every_device(self):
        self.assertEqual(self.got["cls"], "ssh-guide")
        self.assertEqual(self.got["headings"], ["Make a key", "Log in"])
        self.assertEqual(self.got["devices"], ["Mac or Linux", "Windows", "iPhone or iPad", "Android"])
        self.assertIn("ssh-keygen -t ed25519-sk", self.got["text"])
        # every block of commands or config has its own Copy button
        self.assertEqual(self.got["copies"], len(self.got["blocks"]))

    def test_the_commands_for_each_device(self):
        blocks = self.got["blocks"]
        self.assertIn('ssh-keygen -t ed25519 -C "my laptop"', blocks)
        self.assertIn("pbcopy < ~/.ssh/id_ed25519.pub", blocks)
        self.assertIn("cat ~/.ssh/id_ed25519.pub", blocks)
        self.assertIn("ssh-keygen -t ed25519", blocks)
        self.assertIn("Get-Content $env:USERPROFILE\\.ssh\\id_ed25519.pub | Set-Clipboard", blocks)
        self.assertIn("pkg install openssh", blocks)

    def test_the_login_command_and_config_are_filled_in(self):
        blocks = self.got["blocks"]
        self.assertIn("ssh alice-smith@tiny.tail1234.ts.net", blocks)
        config = [b for b in blocks if b.startswith("Host ")]
        self.assertEqual(config, ["Host tiny\n  HostName tiny.tail1234.ts.net\n  User alice-smith\n"
                                  "  IdentityFile ~/.ssh/id_ed25519\n"])
        self.assertIn("ssh tiny", self.got["text"])
        self.assertIn("tailnet", self.got["text"])

    def test_a_host_without_a_domain(self):
        got = run_guide("""
const g = sshGuide({ account: "bob", host: "tinyguy" });
console.log(JSON.stringify(g.all("pre").map((p) => p.textContent).filter((t) => t.startsWith("Host "))));
""")
        self.assertEqual(got, ["Host tinyguy\n  HostName tinyguy\n  User bob\n  IdentityFile ~/.ssh/id_ed25519\n"])


if __name__ == "__main__":
    unittest.main()
