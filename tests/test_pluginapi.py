"""The plugin API for plugins' own code (lib/tinyguy/pluginapi.py, plugin API v1).

It stays Python after the Go port: plugin programs import it, and it reads the files Tiny Guy
writes (the config, plugins.json, an installed version's plugin.toml, the person's list). So
these tests lay those files out by hand, in the formats Tiny Guy writes, instead of installing
a plugin through the root helper (which is Go now): a change to one of those formats that the
API can't read fails here.

Run: python3 -m unittest tests.test_pluginapi
"""

import io
import json
import os
import pwd
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401  (every TINYGUY_* path: the template, or a temporary folder)

from tinyguy import lists  # noqa: E402
from tinyguy import pluginapi  # noqa: E402
from tinyguy import plugins as pl  # noqa: E402

ME = pwd.getpwuid(os.getuid()).pw_name

MANIFEST = """\
id = "hello"
name = "Hello"
version = "1.0.0"
description = "A plugin for the tests."
license = "MIT"
homepage = "https://example.com/hello"

[requires]
tinyguy = ">=0.18.0"
plugin_api = 1

[commands]
names = ["tg-hello", "tg-hi"]

[settings.greeting]
type = "text"
default = "hi"
label = "Greeting"

[settings.loud]
type = "bool"
default = false
label = "Shout"
"""

# The person's list (lists/<account>.json), as Tiny Guy writes it: one copy, web.
LIST = {"version": 1, "copies": [{"name": "web", "repo": "acme/web", "branch": "", "label": "web",
                                  "origin": "", "added": 0}], "groups": []}


class MachineCase(unittest.TestCase):
    """A machine with hello 1.0.0 installed and turned on, and this account's list."""

    def setUp(self):
        self.d = Path(tempfile.mkdtemp(prefix="tg-pluginapi-"))
        self.addCleanup(shutil.rmtree, self.d, True)
        self.conf = self.d / "config.toml"
        self.conf.write_text('domain = "example.com"\n\n[plugins]\non = ["hello"]\n')
        self.root = self.d / "plugins"
        v = self.root / "hello" / "1.0.0"
        v.mkdir(parents=True)
        (v / "plugin.toml").write_text(MANIFEST)
        os.symlink("1.0.0", self.root / "hello" / "current")
        self.state = self.d / "plugins.json"
        self.state.write_text(json.dumps({
            "installed": {"hello": {"version": "1.0.0", "commit": "0" * 40, "source": "https://example.com/plugins.git",
                                    "path": "hello", "installed": 1, "by": "alice@example.com"}},
            "settings": {}, "pending": {}, "pins": {}, "paths": {}, "agent_paths": {}, "commands": {}, "blocked": {}},
            indent=1, sort_keys=True))
        self.lists_dir = self.d / "lists"
        self.lists_dir.mkdir()
        (self.lists_dir / f"{ME}.json").write_text(json.dumps(LIST, indent=1) + "\n")
        self.env = {"TINYGUY_CONFIG": str(self.conf), "TINYGUY_PLUGINS_DIR": str(self.root),
                    "TINYGUY_PLUGINS_STATE": str(self.state), "TINYGUY_LISTS_DIR": str(self.lists_dir)}
        for p in (mock.patch.dict(os.environ, self.env), mock.patch.object(pl, "ROOT", self.root),
                  mock.patch.object(pl, "STATE", self.state), mock.patch.object(lists, "LISTS_DIR", self.lists_dir)):
            p.start()
            self.addCleanup(p.stop)


class PluginApiTests(MachineCase):
    def test_machine(self):
        self.assertTrue(pluginapi.is_on("hello"))
        self.assertFalse(pluginapi.is_on("other"))
        self.assertEqual(pluginapi.settings("hello"), {"greeting": "hi", "loud": False})
        self.assertEqual(pluginapi.settings("other"), {})
        self.assertEqual(pluginapi.agents(), [{"id": "claude", "label": "Claude Code"}])
        self.assertEqual(pluginapi.sessions(), [{"name": "web", "label": "web", "tmux": "claude-web"}])

    def test_saved_settings_and_turned_off(self):
        st = json.loads(self.state.read_text())
        st["settings"]["hello"] = {"loud": True}
        self.state.write_text(json.dumps(st))
        self.assertEqual(pluginapi.settings("hello"), {"greeting": "hi", "loud": True})
        self.conf.write_text('domain = "example.com"\n\n[plugins]\non = []\n')
        self.assertFalse(pluginapi.is_on("hello"))
        self.state.write_text("not json")                   # plugins.json that isn't valid: nothing is on
        self.conf.write_text('domain = "example.com"\n\n[plugins]\non = ["hello"]\n')
        self.assertFalse(pluginapi.is_on("hello"))

    def test_a_config_that_doesnt_load(self):
        self.conf.write_text("domain = \n")
        with self.assertRaises(pluginapi.Refused):
            pluginapi.agents()

    def test_terminal(self):
        calls = []

        def run(args, stdin=None):
            calls.append((args, stdin))
            out = {"display-message": "claude-web\tclaude\n", "list-windows": "claude\nbash\n"}.get(args[0], "")
            return subprocess.CompletedProcess(args, 0, out, "")
        t = pluginapi.Terminal.current({"TMUX": "/tmp/x,1,0", "TMUX_PANE": "%1"}, run)
        self.assertEqual((t.session, t.window, t.agents_running()), ("claude-web", "claude", ["claude"]))
        with mock.patch.object(pluginapi, "PASTE_DELAY", 0):
            t.type_into("claude", "line one\nline two\x1b[2J")
        load = next((a, s) for a, s in calls if a[0] == "load-buffer")
        self.assertEqual(load[1], "line one line two [2J")
        self.assertNotIn("line", " ".join(" ".join(a) for a, _ in calls))
        for bad in ({}, {"TMUX": "x"}):
            with self.assertRaises(pluginapi.Refused):
                pluginapi.Terminal.current(bad, run)
        with self.assertRaises(pluginapi.Refused):
            pluginapi.Terminal.of("claude-other", run)
        with self.assertRaises(pluginapi.Refused):
            t.target("agy")                                 # not turned on
        with self.assertRaises(pluginapi.Refused):
            t.option("@x; rm")

    def test_folders(self):
        d = self.d / "state"
        env = {"HOME": str(self.d), "XDG_STATE_HOME": str(d)}
        p = pluginapi.state_dir("hello", env)
        self.assertEqual(p, d / "tinyguy" / "plugins" / "hello")
        self.assertEqual(stat.S_IMODE(p.stat().st_mode), 0o700)
        os.chmod(p, 0o755)
        with self.assertRaises(pluginapi.Refused):
            pluginapi.state_dir("hello", env)
        link = self.d / "link"
        os.symlink(self.d, link)
        with self.assertRaises(pluginapi.Refused):
            pluginapi.private_dir(link)
        with self.assertRaises(pluginapi.Refused):
            pluginapi.state_dir("../x", env)

    def test_handler(self):
        out = io.StringIO()
        acts = {"hi": lambda req, ctx: {"to": ctx["login"]},
                "no": lambda req, ctx: (_ for _ in ()).throw(pluginapi.Refused("not today"))}
        call = json.dumps({"request": {"action": "hi"}, "context": {"login": "pat"}})
        self.assertEqual(pluginapi.handler(acts, io.StringIO(call), out), 0)
        self.assertEqual(json.loads(out.getvalue()), {"to": "pat"})
        out = io.StringIO()
        pluginapi.handler(acts, io.StringIO(call.replace('"hi"', '"no"')), out)
        self.assertEqual(json.loads(out.getvalue()), {"error": "not today"})
        self.assertEqual(pluginapi.handler(acts, io.StringIO("{}"), io.StringIO()), 2)

    def test_surface_is_small(self):
        self.assertEqual(sorted(pluginapi.__all__), sorted(["API", "Refused", "agents", "sessions", "is_on", "settings",
                                                            "tmux", "Terminal", "private_dir", "runtime_dir",
                                                            "state_dir", "handler"]))
        self.assertEqual(pluginapi.API, 1)

    def test_as_a_plugin_runs_it(self):
        """A plugin's handler: its own python3 process, finding the API by $TINYGUY_CORE and
        the machine's files by the TINYGUY_* paths, answering a call on stdin."""
        prog = ("import os, sys; sys.path.insert(0, os.environ['TINYGUY_CORE'] + '/lib')\n"
                "from tinyguy import pluginapi\n"
                "sys.exit(pluginapi.handler({'look': lambda req, ctx: {'on': pluginapi.is_on('hello'),"
                " 'settings': pluginapi.settings('hello'), 'agents': pluginapi.agents(),"
                " 'sessions': pluginapi.sessions()}}))\n")
        call = json.dumps({"api": 1, "plugin": {"id": "hello", "version": "1.0.0"}, "request": {"action": "look"},
                           "context": {"login": "pat@example.com", "unix": ME, "role": "member", "session": None,
                                       "settings": {}, "agents": []}})
        r = subprocess.run([sys.executable, "-I", "-c", prog], input=call, capture_output=True, text=True, timeout=30,
                           env={**os.environ, **self.env, "TINYGUY_CORE": str(ROOT)})
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(json.loads(r.stdout), {"on": True, "settings": {"greeting": "hi", "loud": False},
                                                "agents": [{"id": "claude", "label": "Claude Code"}],
                                                "sessions": [{"name": "web", "label": "web", "tmux": "claude-web"}]})


if __name__ == "__main__":
    unittest.main()
