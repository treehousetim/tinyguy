"""Plugins: the manifest and catalog (plugin API v1), sources and installed versions (a local
git source made here, with tags), the extension points applied and undone, plugin_call as
the person, the plugin API for plugins' own code, the panels' files, and migration 0001.

Run: python3 -m unittest discover -s tests
"""

import getpass
import io
import json
import os
import pwd
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import textwrap
import threading
import time
import unittest
from http.server import ThreadingHTTPServer
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib"), str(ROOT / "dashboard")]
import hermetic  # noqa: E402,F401  (every TINYGUY_* path: the template, or a temporary folder)

from tinyguy import agents as ag  # noqa: E402
from tinyguy import config as cfg  # noqa: E402
from tinyguy import lists  # noqa: E402
from tinyguy import pluginapi  # noqa: E402
from tinyguy import pluginapply as pa  # noqa: E402
from tinyguy import pluginjob  # noqa: E402
from tinyguy import plugins as pl  # noqa: E402
from tinyguy import pluginstore as ps  # noqa: E402
from tinyguy import provision  # noqa: E402
from tinyguy import users as usr  # noqa: E402

ADMIN = {"actor": "alice@example.com", "role": "admin"}
ME = getpass.getuser()
TG = (0, 18, 0)

MANIFEST = """\
id = "hello"
name = "Hello"
version = "{version}"
description = "A plugin for the tests."
license = "MIT"
homepage = "https://example.com/hello"

[requires]
tinyguy = ">=0.18.0"
plugin_api = 1

[commands]
names = [{commands}]

[[agent_files]]
kind = "skill"
name = "tinyguy-hello"
description = "Say hello to the other agents."
body = "agent/skill.md"

[[agent_files]]
kind = "command"
name = "hello"
description = "Say \\"hello\\" to an agent"
argument_hint = "<agent>"
allowed_commands = ["tg-hello"]
body = "agent/hello.md"

[[panels]]
location = "agent-terminal"
label = "Hello"
page = "panel/index.html"
badge_action = "badge"

[handle]
admin_actions = ["reset"]

[settings.greeting]
type = "text"
default = "hi"
label = "Greeting"

[settings.loud]
type = "bool"
default = false
label = "Shout"
"""


def manifest(version="1.0.0", commands='"tg-hello", "tg-hi"', **swap) -> str:
    text = MANIFEST.format(version=version, commands=commands)
    for old, new in swap.items():
        text = text.replace(old.replace("_", " ") if old.startswith("_") else old, new)
    return text


HANDLE = f"""#!{sys.executable}
import base64, json, os, sys, time
call = json.load(sys.stdin)
action = call["request"]["action"]
if action == "file":
    path = call["request"]["path"]
    if path == "big.png":
        print(json.dumps({{"ok": True, "type": "image/png", "data": base64.b64encode(b"x" * (15 * 1024 * 1024 + 3)).decode()}}))
    elif path == "page.xml":
        print(json.dumps({{"ok": True, "type": "text/xml", "data": ""}}))
    elif path == "nonsense.png":
        print(json.dumps({{"ok": True, "type": "image/png", "data": "not base64!"}}))
    else:
        f = os.path.join(call["context"]["copy"]["path"], path)
        if not os.path.isfile(f):
            print(json.dumps({{"error": "no such file"}}))
        else:
            with open(f, "rb") as fh:
                data = fh.read()
            kind = {{"html": "text/html", "png": "image/png", "css": "text/css"}}[f.rsplit(".", 1)[1]]
            print(json.dumps({{"ok": True, "type": kind, "data": base64.b64encode(data).decode()}}))
elif action == "badge":
    print(json.dumps({{"count": 3}}))
elif action == "env":
    print(json.dumps({{"env": sorted(os.environ), "cwd": os.getcwd(), "context": call["context"], "plugin": call["plugin"]}}))
elif action == "sleep":
    time.sleep(30)
elif action == "big":
    sys.stdout.write("x" * 300000)
elif action == "text":
    print("not json")
elif action == "fail":
    sys.exit(4)
elif action == "leave":
    import subprocess
    p = subprocess.Popen(["sleep", "60"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    print(json.dumps({{"pid": p.pid}}))
elif action == "refuse":
    print(json.dumps({{"error": "no, not now"}}))
else:
    print(json.dumps({{"ok": action}}))
"""


def git(repo: Path, *args: str) -> str:
    r = subprocess.run(["git", "-C", str(repo), "-c", "user.name=T", "-c", "user.email=t@example.com",
                        "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false", *args],
                       capture_output=True, text=True, check=True)
    return r.stdout.strip()


class Source:
    """A plugin source made in a temporary folder: catalog.toml and hello/, tagged."""

    def __init__(self, d: Path):
        self.dir = d / "src"
        self.dir.mkdir()
        git(self.dir, "init", "-q", "-b", "main")
        (self.dir / "catalog.toml").write_text('[[plugin]]\nid = "hello"\nname = "Hello"\n'
                                               'description = "A plugin for the tests."\npath = "hello"\n')
        self.url = "file://" + str(self.dir)

    def write(self, rel: str, text: str, mode: int = 0o644) -> None:
        p = self.dir / "hello" / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text)
        os.chmod(p, mode)

    def release(self, version: str, text: str | None = None, extra: dict | None = None) -> str:
        """Commit hello/ at <version> and tag it hello/v<version>; returns the commit."""
        self.write("plugin.toml", text or manifest(version))
        self.write("bin/tg-hello", "#!/bin/sh\necho hello\n", 0o755)
        self.write("bin/tg-hi", "#!/bin/sh\necho hi\n", 0o755)
        self.write("agent/skill.md", "Agents here: {{agents}}. Person: {{person}}. Greeting: {{settings.greeting}}.\n")
        self.write("agent/hello.md", "Run `hello {{args}}` and say what it printed.\n")
        self.write("panel/index.html", "<!doctype html><title>Hello</title><script src=panel.js></script>\n")
        self.write("panel/panel.js", "console.log('hello');\n")
        self.write("handle", HANDLE, 0o755)
        for rel, text in (extra or {}).items():
            self.write(rel, text)
        git(self.dir, "add", "-A")
        git(self.dir, "commit", "-q", "-m", f"hello {version}")
        git(self.dir, "tag", "-f", f"hello/v{version}")
        return git(self.dir, "rev-parse", "HEAD")


class PluginCase(unittest.TestCase):
    """A machine: its config, user list (pat is the account running the tests), the plugins'
    folders, a source, and the root helper running plugin jobs in place."""

    def setUp(self):
        self.d = Path(tempfile.mkdtemp(prefix="tg-plugins-"))
        self.addCleanup(shutil.rmtree, self.d, True)
        self.src = Source(self.d)
        self.home = self.d / "home"
        self.home.mkdir()
        self.conf = self.d / "config.toml"
        self.conf.write_text(f'domain = "example.com"\n\n[plugins]\nsources = ["{self.src.url}"]\non = []\n')
        # the person's list (this account's): one copy, web
        self.lists_dir = self.d / "lists"
        lists.save(lists.PersonalList(ME, (cfg.Project("web", "acme/web", "web"),)), self.lists_dir)
        for p in (mock.patch.object(lists, "LISTS_DIR", self.lists_dir),
                  mock.patch.dict(os.environ, {"TINYGUY_LISTS_DIR": str(self.lists_dir)})):
            p.start()
            self.addCleanup(p.stop)
        reg_path = self.d / "users.json"
        reg = usr.Registry.load(reg_path)
        reg.users += [usr.User(login="pat@example.com", unix=ME, role="member", status="active"),
                      usr.User(login="alice@example.com", unix="nobody-here-x", role="admin", status="active")]
        reg.save()
        self.w = pluginjob.Where(root=self.d / "opt", state=self.d / "plugins.json", index=self.d / "index.json",
                                 cache=self.d / "cache", bin=self.d / "bin", job=self.d / "job.json")
        self.w.bin.mkdir()
        files = {"config": self.conf, "env": self.d / "dns.env", "legacy": self.d / "do.env",
                 "state": self.d / "dns.json", "mail_env": self.d / "mail.env", "agents_state": self.d / "agents.json",
                 "agents_versions": self.d / "agents-versions.json"}
        self.h = provision.Helper(load_config=lambda: cfg.load(self.conf), registry_path=reg_path, dns_files=files,
                                  plugin_where=self.w, jobs_inline=True)
        for target, attr, value in ((pl, "tinyguy_version", lambda: TG), (provision, "audit", lambda *a: None),
                                    (provision.Helper, "_home", staticmethod(lambda u: self.home)),
                                    (provision, "account_exists", lambda unix: unix == ME),
                                    (pl, "STATE", self.w.state), (pl, "ROOT", self.w.root),
                                    (ps, "TRUSTED_OWNERS", {0, os.getuid()})):
            p = mock.patch.object(target, attr, value)
            p.start()
            self.addCleanup(p.stop)

    def op(self, op, **kw):
        return self.h.handle({"op": op, **ADMIN, **kw})

    def job(self):
        return pluginjob.read_job(self.w.job)

    def commit_of(self, version):
        """The commit the index shows for hello <version> (what an admin sees), after a check."""
        self.op("plugins_check")
        index = json.loads(self.w.index.read_text())
        return next(v["commit"] for v in index["sources"][0]["plugins"][0]["versions"] if v["version"] == version)

    def install(self, version="1.0.0", on=False):
        self.op("plugins_install", id="hello", source=self.src.url, version=version, commit=self.commit_of(version))
        self.assertEqual(self.job()["error"], "", self.job()["output"])
        if on:
            self.op("plugins_on", id="hello", on=True)
            self.assertEqual(self.job()["error"], "", self.job()["output"])

    def state(self):
        return pl.read_state(self.w.state)

    def home_files(self):
        return sorted(str(p.relative_to(self.home)) for p in self.home.rglob("*") if p.is_file())


# ------------------------------------------------------------------ the manifest
class ManifestTests(unittest.TestCase):
    def test_a_valid_manifest(self):
        m = pl.parse_manifest(manifest())
        self.assertEqual((m.id, m.version, m.requires_tinyguy, m.plugin_api), ("hello", "1.0.0", "0.18.0", 1))
        self.assertEqual(m.commands, ("tg-hello", "tg-hi"))
        self.assertEqual([(f.kind, f.name) for f in m.agent_files], [("skill", "tinyguy-hello"), ("command", "hello")])
        self.assertEqual(m.admin_actions, ("reset",))
        self.assertEqual(pl.effective_settings(m, {"loud": "yes", "greeting": "hey"}), {"greeting": "hey", "loud": False})
        points = " ".join(m.extension_points())
        for words in ("Adds the commands tg-hello, tg-hi for everyone (in /opt/tinyguy/bin, at the end of people's PATH)",
                      "Adds the skill tinyguy-hello and the command /hello to each turned-on coding agent",
                      "Shows the panel \"Hello\" beside each agent terminal", "as the person using a panel",
                      "Actions for admins only: reset", "Has settings for admins: \"Greeting\", \"Shout\"."):
            self.assertIn(words, points)
        for line in m.extension_points():                     # each one a sentence starting with a verb
            self.assertRegex(line, r"^(Adds|Shows|Runs|Reads|Loads|Has|Does) ")
            self.assertTrue(line.endswith("."), line)
        self.assertEqual(m.files_needed(), [("bin/tg-hello", True), ("bin/tg-hi", True), ("agent/skill.md", False),
                                            ("agent/hello.md", False), ("panel/index.html", False), ("handle", True)])

    def test_refused(self):
        bad = {
            "unknown key": manifest() + "\nextra = 1\n",
            "reserved hooks": manifest() + "\n[hooks]\nagent-on = \"x\"\n",
            "reserved user_services": manifest() + "\n[user_services]\nx = 1\n",
            "id": manifest().replace('id = "hello"', 'id = "Hello"'),
            "id with ..": manifest().replace('id = "hello"', 'id = "../x"'),
            "version": manifest(version="1.0"),
            "version pre": manifest(version="1.0.0-beta"),
            "requires": manifest().replace('">=0.18.0"', '"0.18.0"'),
            "api too new": manifest().replace("plugin_api = 1", "plugin_api = 2"),
            "api bool": manifest().replace("plugin_api = 1", "plugin_api = true"),
            "homepage http": manifest().replace("https://example.com", "http://example.com"),
            "license": manifest().replace('"MIT"', '"MIT; rm"'),
            "command name": manifest(commands='"ls"'),
            "command other id": manifest(commands='"other-x"'),
            "command named by the id": manifest(commands='"hello"'),
            "command id-prefixed": manifest(commands='"hello-say"'),
            "command traversal": manifest(commands='"tg-../x"'),
            "command twice": manifest(commands='"tg-hello", "tg-hello"'),
            "deep nesting": "a = " + "[" * 5000 + "]" * 5000,
            "skill name": manifest().replace('name = "tinyguy-hello"', 'name = "other"'),
            "body traversal": manifest().replace('body = "agent/skill.md"', 'body = "../skill.md"'),
            "body absolute": manifest().replace('body = "agent/skill.md"', 'body = "/etc/passwd.md"'),
            "body not md": manifest().replace('body = "agent/skill.md"', 'body = "agent/skill.sh"'),
            "allowed command not its own": manifest().replace('allowed_commands = ["tg-hello"]', 'allowed_commands = ["rm"]'),
            "page outside panel": manifest().replace('page = "panel/index.html"', 'page = "index.html"'),
            "page traversal": manifest().replace('page = "panel/index.html"', 'page = "panel/../handle.html"'),
            "location": manifest().replace('"agent-terminal"', '"top-bar"'),
            "badge is admin-only": manifest().replace('badge_action = "badge"', 'badge_action = "reset"'),
            "badge without handle": manifest().replace('[handle]\nadmin_actions = ["reset"]\n', ''),
            "setting type": manifest().replace('type = "text"', 'type = "int"'),
            "setting default": manifest().replace('default = false', 'default = "no"'),
            "text default newline": manifest().replace('default = "hi"', 'default = "a\\nb"'),
            "label control char": manifest().replace('label = "Shout"', 'label = "Sh\\u0007out"'),
            "not toml": "id = ",
            "too large": manifest() + "#" * 70000,
        }
        for why, text in bad.items():
            with self.subTest(why), self.assertRaises(pl.PluginError):
                pl.parse_manifest(text)
        with self.assertRaisesRegex(pl.PluginError, "catalog says"):
            pl.parse_manifest(manifest(), expect_id="other")

    def test_files(self):
        m = pl.parse_manifest(manifest())
        self.assertEqual((m.files_serve, m.google_fonts), (False, False))
        self.assertEqual(m.summary()["files"], {"serve": False, "google_fonts": False})
        m = pl.parse_manifest(manifest() + "\n[files]\nserve = true\ngoogle_fonts = true\n")
        self.assertEqual((m.files_serve, m.google_fonts), (True, True))
        self.assertEqual(m.summary()["files"], {"serve": True, "google_fonts": True})
        points = " ".join(m.extension_points())
        self.assertIn("Reads files from people's copies: its handler, run as the person", points)
        self.assertIn("Loads fonts from Google Fonts (fonts.googleapis.com, fonts.gstatic.com)", points)
        for line in m.extension_points():
            self.assertRegex(line, r"^(Adds|Shows|Runs|Reads|Loads|Has|Does) ")
        self.assertTrue(pl.parse_manifest(manifest() + "\n[files]\ngoogle_fonts = true\n").google_fonts)
        no_handle = manifest().replace('[handle]\nadmin_actions = ["reset"]\n', '').replace('badge_action = "badge"\n', '')
        bad = {
            "not a bool": manifest() + '\n[files]\nserve = "yes"\n',
            "unknown key": manifest() + "\n[files]\nserve = true\nall = true\n",
            "not a table": manifest().replace('id = "hello"', 'id = "hello"\nfiles = true'),
            "serve without handle": no_handle + "\n[files]\nserve = true\n",
            "file admin-only": manifest().replace('admin_actions = ["reset"]', 'admin_actions = ["reset", "file"]')
                               + "\n[files]\nserve = true\n",
        }
        for why, text in bad.items():
            with self.subTest(why), self.assertRaises(pl.PluginError):
                pl.parse_manifest(text)

    def test_file_paths(self):
        for ok in ("a.html", "components/Cover/preview.html", "a b/c (1).png", "x/y/z.woff2", "README"):
            self.assertEqual(pl.file_rel(ok), ok)
        for bad in ("", "/etc/passwd", "../x", "a/../b", "a/./b", ".", "..", "a//b", "a/", ".git/config",
                    "a/.env", "a\\b", "a\x00b", "a\nb", "x" * 1025, "/".join(["a"] * 33), None, 3):
            with self.subTest(bad):
                self.assertIsNone(pl.file_rel(bad))
        self.assertEqual(pl.file_type("Text/HTML; charset=latin1"), "text/html; charset=utf-8")
        self.assertEqual(pl.file_type("application/javascript"), "text/javascript; charset=utf-8")
        self.assertEqual(pl.file_type("font/woff2"), "font/woff2")
        for bad in ("text/xml", "application/octet-stream", "image/svg", "", None, "x" * 200):
            self.assertIsNone(pl.file_type(bad))

    def test_choice_setting_and_settings_check(self):
        m = pl.parse_manifest(manifest() + '\n[settings.mode]\ntype = "choice"\ndefault = "a"\nlabel = "Mode"\n'
                                           'choices = ["a", "b"]\n')
        self.assertEqual(pl.check_settings(m, {"mode": "b", "loud": True}), {"mode": "b", "loud": True})
        for values in ({"mode": "c"}, {"loud": "true"}, {"nope": 1}, {"greeting": "x" * 201}, ["loud"]):
            with self.subTest(values), self.assertRaises(pl.PluginError):
                pl.check_settings(m, values)
        with self.assertRaises(pl.PluginError):
            pl.parse_manifest(manifest() + '\n[settings.mode]\ntype = "choice"\ndefault = "z"\nlabel = "M"\nchoices = ["a"]\n')

    def test_compatible(self):
        m = pl.parse_manifest(manifest())
        self.assertTrue(pl.compatible(m, (0, 18, 0)))
        self.assertTrue(pl.compatible(m, (1, 0, 0)))
        self.assertFalse(pl.compatible(m, (0, 17, 9)))

    def test_catalog(self):
        c = pl.parse_catalog('[[plugin]]\nid = "messaging"\nname = "Agent messaging"\ndescription = "x"\npath = "messaging"\n')
        self.assertEqual(c[0].path, "messaging")
        for text in ('[[plugin]]\nid = "a"\nname = "A"\ndescription = "x"\npath = "a"\n',          # id too short
                     '[[plugin]]\nid = "ab"\nname = "A"\ndescription = "x"\npath = "../ab"\n',
                     '[[plugin]]\nid = "ab"\nname = "A"\ndescription = "x"\npath = "a/b"\n',
                     '[[plugin]]\nid = "ab"\nname = "A"\ndescription = "x"\npath = "ab"\nextra = 1\n',
                     '[[plugin]]\nid = "ab"\nname = "A"\ndescription = "x"\npath = "ab"\n'
                     '[[plugin]]\nid = "ab"\nname = "B"\ndescription = "x"\npath = "cd"\n',
                     'other = 1\n'):
            with self.subTest(text), self.assertRaises(pl.PluginError):
                pl.parse_catalog(text)

    def test_tags_and_versions(self):
        self.assertEqual(pl.tag_for("messaging", "1.2.3"), "messaging/v1.2.3")
        self.assertEqual(pl.version_of_tag("messaging", "messaging/v1.2.3"), "1.2.3")
        for tag in ("messaging/v1.2", "messaging/1.2.3", "other/v1.2.3", "messaging/v01.2.3", "messaging/v1.2.3-rc1"):
            self.assertEqual(pl.version_of_tag("messaging", tag), "", tag)

    def test_config_table(self):
        p = cfg.parse_plugins(None)
        self.assertEqual((p.sources, p.on), ((cfg.BUILTIN_PLUGIN_SOURCE,), ()))
        p = cfg.parse_plugins({"sources": ["file:///srv/plugins", cfg.BUILTIN_PLUGIN_SOURCE], "on": ["messaging"]})
        self.assertEqual(cfg.parse_plugins(__import__("tomllib").loads(cfg.plugins_toml(p))), p)
        for raw in ({"sources": ["ssh://git@github.com/x/y"]}, {"sources": ["ext::sh -c x"]}, {"sources": ["--upload-pack=x"]},
                    {"sources": ["https://github.com/x/../y"]}, {"sources": ["file:///a/../b"]}, {"sources": "x"},
                    {"sources": ["https://a.com/x", "https://a.com/x"]}, {"on": ["Messaging"]}, {"on": "messaging"},
                    {"other": 1}, {"sources": ["https://a.com/x y"]}, {"sources": ["https://a.com/x\n"]}):
            with self.subTest(raw), self.assertRaises(cfg.ConfigError):
                cfg.parse_plugins(raw)


# ------------------------------------------------------------------ extraction
def tar_of(members: list[tuple]) -> io.BytesIO:
    """A tar: (name, kind, data or link target[, mode])."""
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w") as t:
        for name, kind, data, *mode in members:
            info = tarfile.TarInfo(name)
            if kind == "file":
                info.size, info.mode = len(data), (mode or [0o644])[0]
                t.addfile(info, io.BytesIO(data))
                continue
            info.type = {"dir": tarfile.DIRTYPE, "sym": tarfile.SYMTYPE, "link": tarfile.LNKTYPE,
                         "dev": tarfile.CHRTYPE, "fifo": tarfile.FIFOTYPE}[kind]
            if kind in ("sym", "link"):
                info.linkname = data
            t.addfile(info)
    buf.seek(0)
    return buf


class ExtractTests(unittest.TestCase):
    def setUp(self):
        self.d = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.d, True)

    def test_plain_files_and_folders(self):
        buf = tar_of([("p/", "dir", None), ("p/bin/", "dir", None), ("p/bin/x", "file", b"#!/bin/sh\n", 0o775),
                      ("p/a.txt", "file", b"a", 0o666)])
        self.assertEqual(ps.extract(buf, "p", self.d / "out"), ["bin/x", "a.txt"])
        self.assertEqual((self.d / "out" / "a.txt").read_text(), "a")
        self.assertEqual(stat.S_IMODE((self.d / "out" / "a.txt").stat().st_mode), 0o644)
        self.assertEqual(stat.S_IMODE((self.d / "out" / "bin" / "x").stat().st_mode), 0o755)
        self.assertEqual(stat.S_IMODE((self.d / "out" / "bin").stat().st_mode), 0o755)

    def test_refused(self):
        outside = self.d / "outside"
        cases = {
            "parent": [("p/../evil", "file", b"x")],
            "deep parent": [("p/a/../../evil", "file", b"x")],
            "absolute": [("/etc/evil", "file", b"x")],
            "another folder": [("q/x", "file", b"x")],
            "symlink": [("p/link", "sym", "/etc/passwd")],
            "relative symlink": [("p/link", "sym", "../outside")],
            "hard link": [("p/a", "file", b"x"), ("p/b", "link", "p/a")],
            "device": [("p/dev", "dev", None)],
            "fifo": [("p/fifo", "fifo", None)],
            "dot part": [("p/./x", "file", b"x")],
            "file then folder": [("p/a", "file", b"x"), ("p/a/b", "file", b"y")],
        }
        for why, members in cases.items():
            with self.subTest(why):
                dest = self.d / f"out-{len(list(self.d.iterdir()))}"
                with self.assertRaises((pl.PluginError, OSError)):
                    ps.extract(tar_of(members), "p", dest)
        self.assertFalse(outside.exists())
        self.assertFalse(Path("/etc/evil").exists())

    def test_size_limits(self):
        with mock.patch.object(ps, "MAX_FILE", 10), self.assertRaisesRegex(pl.PluginError, "too many or too large"):
            ps.extract(tar_of([("p/big", "file", b"x" * 11)]), "p", self.d / "big")
        with mock.patch.object(ps, "MAX_FILES", 1), self.assertRaises(pl.PluginError):
            ps.extract(tar_of([("p/a", "file", b"x"), ("p/b", "file", b"y")]), "p", self.d / "many")


# ------------------------------------------------------------------ sources, install, update, remove
class StoreTests(PluginCase):
    def test_check_lists_versions(self):
        c1 = self.src.release("1.0.0")
        self.src.release("1.1.0", manifest("1.1.0").replace('">=0.18.0"', '">=0.99.0"'))
        self.op("plugins_check")
        index = json.loads(self.w.index.read_text())
        [source] = index["sources"]
        self.assertEqual(source["error"], "")
        [p] = source["plugins"]
        self.assertEqual([(v["version"], v["compatible"], v["moved"]) for v in p["versions"]],
                         [("1.1.0", False, False), ("1.0.0", True, False)])
        self.assertEqual(p["versions"][1]["commit"], c1)
        self.assertEqual(ps.newest(p)["version"], "1.0.0")
        self.assertEqual(self.state()["pins"][self.src.url]["hello@1.0.0"], c1)
        self.assertEqual(self.state()["paths"][self.src.url], {"hello": "hello"})
        r = self.op("plugins_list")
        self.assertEqual((r["sources"], r["installed"], r["index"]["checked"] > 0), ([self.src.url], {}, True))

    def test_install_copies_the_tags_commit(self):
        commit = self.src.release("1.0.0")
        self.src.write("bin/tg-hello", "#!/bin/sh\necho changed after the tag\n", 0o755)   # not committed: not installed
        self.install()
        d = self.w.root / "hello" / "1.0.0"
        self.assertEqual((d / "bin" / "tg-hello").read_text(), "#!/bin/sh\necho hello\n")
        self.assertEqual(os.readlink(self.w.root / "hello" / "current"), "1.0.0")
        for p in [d, *d.rglob("*")]:
            mode = stat.S_IMODE(p.lstat().st_mode)
            self.assertFalse(p.is_symlink(), p)
            want = 0o755 if p.is_dir() or p.name in ("tg-hello", "tg-hi", "handle") else 0o644
            self.assertEqual(mode, want, p)
        rec = self.state()["installed"]["hello"]
        self.assertEqual((rec["version"], rec["commit"], rec["source"]), ("1.0.0", commit, self.src.url))
        self.assertEqual(os.listdir(self.w.bin), [])                    # installed, not on: nothing applied
        self.assertNotIn("hello", cfg.load(self.conf).plugins.on)

    def test_a_moved_tag_is_refused(self):
        self.src.release("1.0.0")
        first = self.commit_of("1.0.0")                              # the commit is pinned here
        self.src.write("bin/tg-hello", "#!/bin/sh\necho moved\n", 0o755)
        git(self.src.dir, "commit", "-q", "-am", "moved")
        git(self.src.dir, "tag", "-f", "hello/v1.0.0")                 # the tag now points elsewhere
        moved = git(self.src.dir, "rev-parse", "HEAD")
        for commit in (first, moved):
            self.op("plugins_install", id="hello", source=self.src.url, version="1.0.0", commit=commit)
            self.assertIn("a moved tag is refused", self.job()["error"])
        self.assertFalse((self.w.root / "hello" / "1.0.0").exists())
        self.op("plugins_check")
        v = json.loads(self.w.index.read_text())["sources"][0]["plugins"][0]["versions"][0]
        self.assertTrue(v["moved"])

    def test_the_reviewed_commit_must_still_be_the_tags(self):
        """An install carries the commit the admin saw; any other commit is refused."""
        self.src.release("1.0.0")
        self.op("plugins_install", id="hello", source=self.src.url, version="1.0.0", commit="a" * 40)
        self.assertIn("not aaaaaaaaaaaa, the one shown", self.job()["error"])
        self.assertFalse((self.w.root / "hello").exists())
        with self.assertRaisesRegex(provision.Refused, "names the commit"):
            self.op("plugins_install", id="hello", source=self.src.url, version="1.0.0")

    def test_a_plugin_moved_to_another_folder_is_refused(self):
        """The catalog's folder for an id is pinned at first sight: tags under a new folder
        don't start new pins."""
        self.src.release("1.0.0")
        self.commit_of("1.0.0")
        (self.src.dir / "catalog.toml").write_text('[[plugin]]\nid = "hello"\nname = "Hello"\n'
                                                   'description = "x"\npath = "hello2"\n')
        shutil.copytree(self.src.dir / "hello", self.src.dir / "hello2")
        git(self.src.dir, "add", "-A")
        git(self.src.dir, "commit", "-q", "-m", "moved folder")
        git(self.src.dir, "tag", "hello2/v1.0.0")
        self.op("plugins_check")
        p = json.loads(self.w.index.read_text())["sources"][0]["plugins"][0]
        self.assertTrue(p["path_moved"])
        self.assertTrue(all(v["moved"] for v in p["versions"]))
        self.op("plugins_install", id="hello", source=self.src.url, version="1.0.0",
                commit=git(self.src.dir, "rev-parse", "HEAD"))
        self.assertIn("a moved plugin is refused", self.job()["error"])

    def test_an_unreadable_record_refuses_everything(self):
        """plugins.json that can't be read: refused, never pinned again from scratch."""
        self.src.release("1.0.0")
        commit = self.commit_of("1.0.0")
        self.w.state.write_text("{not json")
        self.op("plugins_install", id="hello", source=self.src.url, version="1.0.0", commit=commit)
        self.assertIn("isn't valid", self.job()["error"])
        with self.assertRaisesRegex(provision.Refused, "isn't valid"):
            self.op("plugins_list")
        self.assertEqual(self.w.state.read_text(), "{not json")
        self.assertEqual(pl.read_state_or_empty(self.w.state), pl.empty_state())

    def test_one_source_one_spelling(self):
        r = self.op("plugins_sources", sources=["https://GitHub.com/treehousetim/tinyguy-plugins.git",
                                                self.src.url + "/"])
        self.assertEqual(r["sources"], [cfg.BUILTIN_PLUGIN_SOURCE, self.src.url])
        with self.assertRaises(provision.Refused):
            self.op("plugins_sources", sources=[cfg.BUILTIN_PLUGIN_SOURCE, cfg.BUILTIN_PLUGIN_SOURCE + ".git"])

    def test_source_limits(self):
        self.src.release("1.0.0")
        with mock.patch.object(ps, "MAX_TAGS", 0):
            self.op("plugins_check")
        self.assertIn("more than 0 tags", json.loads(self.w.index.read_text())["sources"][0]["error"])
        with mock.patch.object(ps, "MAX_CACHE", 10):
            self.op("plugins_check")
        self.assertIn("larger than 0 MB", json.loads(self.w.index.read_text())["sources"][0]["error"])
        self.assertFalse(ps.cache_dir(self.src.url, self.w.cache).exists())
        self.op("plugins_check")
        self.assertEqual(stat.S_IMODE(self.w.cache.stat().st_mode), 0o700)

    def test_a_file_source_others_can_change_is_refused(self):
        os.chmod(self.src.dir, 0o777)
        self.op("plugins_check")
        self.assertIn("writable by no one else", json.loads(self.w.index.read_text())["sources"][0]["error"])
        os.chmod(self.src.dir, 0o755)
        with mock.patch.object(ps, "TRUSTED_OWNERS", {0}):
            with self.assertRaisesRegex(provision.Refused, "must belong to root"):
                self.op("plugins_sources", sources=[self.src.url])

    def test_a_manifest_too_deep_for_the_parser_is_reported(self):
        self.src.release("1.0.0", "a = " + "[" * 5000 + "]" * 5000 + "\n")
        self.op("plugins_check")
        self.assertEqual(self.job()["error"], "")
        self.assertFalse(self.job()["running"])
        v = json.loads(self.w.index.read_text())["sources"][0]["plugins"][0]["versions"][0]
        self.assertIn("isn't valid TOML", v["error"])

    def test_a_link_in_the_plugin_is_refused(self):
        self.src.release("1.0.0")
        os.symlink("/etc/passwd", self.src.dir / "hello" / "panel" / "passwd.html")
        self.src.write("plugin.toml", manifest("1.0.1"))
        git(self.src.dir, "add", "-A")
        git(self.src.dir, "commit", "-q", "-m", "a link")
        git(self.src.dir, "tag", "hello/v1.0.1")
        self.op("plugins_install", id="hello", source=self.src.url, version="1.0.1", commit=self.commit_of("1.0.1"))
        self.assertIn("only plain files and folders", self.job()["error"])
        self.assertFalse((self.w.root / "hello" / "1.0.1").exists())

    def test_refusals(self):
        self.src.release("1.0.0")
        for kw in ({"id": "hello", "source": "https://example.com/other.git", "version": "1.0.0"},
                   {"id": "hello", "source": self.src.url, "version": "1.0"},
                   {"id": "../hello", "source": self.src.url, "version": "1.0.0"},
                   {"id": ["hello"], "source": self.src.url, "version": "1.0.0"}):
            with self.subTest(kw), self.assertRaises(provision.Refused):
                self.op("plugins_install", **kw)
        for who in ({"actor": "pat@example.com", "role": "member"}, {"actor": "", "role": "admin"}):
            for op in ("plugins_list", "plugins_install", "plugins_check", "plugins_on", "plugins_remove",
                       "plugins_update", "plugins_settings", "plugins_sources"):
                with self.subTest(op=op, who=who), self.assertRaises(provision.Refused):
                    self.h.handle({"op": op, **who, "id": "hello", "source": self.src.url, "version": "1.0.0"})
        self.op("plugins_install", id="hello", source=self.src.url, version="2.0.0", commit="0" * 40)
        self.assertIn("no tag hello/v2.0.0", self.job()["error"])
        with self.assertRaisesRegex(provision.Refused, "isn't installed"):
            self.op("plugins_on", id="hello", on=True)

    def test_too_new_a_plugin_is_refused(self):
        self.src.release("1.0.0", manifest().replace('">=0.18.0"', '">=0.99.0"'))
        self.op("plugins_install", id="hello", source=self.src.url, version="1.0.0", commit=self.commit_of("1.0.0"))
        self.assertIn("needs Tiny Guy 0.99.0 or newer", self.job()["error"])

    def test_update_keeps_the_previous_until_it_applies(self):
        self.src.release("1.0.0")
        self.install(on=True)
        self.src.release("1.1.0")
        commit = self.commit_of("1.1.0")
        self.assertEqual(self.op("plugins_list")["updates"], [{"id": "hello", "name": "Hello", "installed": "1.0.0",
                                                              "newest": "1.1.0", "commit": commit}])
        with self.assertRaises(provision.Refused):
            self.op("plugins_update", id="hello")
        self.op("plugins_update", id="hello", version="1.1.0", commit="b" * 40)
        self.assertIn("review it again", self.job()["error"])
        self.op("plugins_update", id="hello", version="1.1.0", commit=commit)
        self.assertEqual(self.job()["error"], "", self.job()["output"])
        self.assertEqual(os.readlink(self.w.root / "hello" / "current"), "1.1.0")
        self.assertFalse((self.w.root / "hello" / "1.0.0").exists())     # applied: the previous one went
        self.assertNotIn("previous", self.state()["installed"]["hello"])

    def test_a_failed_update_rolls_back(self):
        self.src.release("1.0.0")
        self.install(on=True)
        self.src.release("1.1.0", manifest("1.1.0", commands='"tg-hello", "tg-hi", "tg-new"'),
                         extra={"bin/tg-new": "#!/bin/sh\n"})
        os.chmod(self.src.dir / "hello" / "bin" / "tg-new", 0o755)
        git(self.src.dir, "commit", "-q", "-am", "exec")
        git(self.src.dir, "tag", "-f", "hello/v1.1.0")
        (self.w.bin / "tg-new").write_text("someone else's\n")          # the new command's name is taken
        self.op("plugins_install", id="hello", source=self.src.url, version="1.1.0", commit=self.commit_of("1.1.0"))
        job = self.job()
        self.assertIn("1.0.0 is back in use", job["error"])
        self.assertIn("is already there", job["error"])
        self.assertEqual(os.readlink(self.w.root / "hello" / "current"), "1.0.0")
        self.assertEqual(self.state()["installed"]["hello"]["version"], "1.0.0")
        self.assertTrue((self.w.root / "hello" / "1.0.0").is_dir())
        self.assertEqual(os.readlink(self.w.bin / "tg-hello"), str(self.w.root / "hello" / "current" / "bin" / "tg-hello"))
        self.assertEqual((self.w.bin / "tg-new").read_text(), "someone else's\n")

    def test_installing_an_older_version_keeps_the_newer_until_applied(self):
        self.src.release("1.0.0")
        self.src.release("1.1.0")
        self.install("1.1.0")
        self.install("1.0.0")
        self.assertEqual(os.readlink(self.w.root / "hello" / "current"), "1.0.0")
        self.assertEqual(self.state()["installed"]["hello"]["previous"]["version"], "1.1.0")
        self.assertTrue((self.w.root / "hello" / "1.1.0").is_dir())        # off: kept until turned on
        self.op("plugins_on", id="hello", on=True)
        self.assertFalse((self.w.root / "hello" / "1.1.0").exists())

    def test_remove(self):
        self.src.release("1.0.0")
        self.install(on=True)
        self.op("plugins_remove", id="hello")
        self.assertEqual(self.job()["error"], "", self.job()["output"])
        self.assertFalse((self.w.root / "hello").exists())
        self.assertEqual(os.listdir(self.w.bin), [])
        self.assertEqual(self.home_files(), [])
        self.assertEqual((self.state()["installed"], self.state()["agent_paths"]), ({}, {}))
        self.assertNotIn("hello", cfg.load(self.conf).plugins.on)

    def test_sources(self):
        self.src.release("1.0.0")
        r = self.op("plugins_sources", sources=[self.src.url, cfg.BUILTIN_PLUGIN_SOURCE])
        self.assertTrue(r["changed"])
        self.assertEqual(cfg.load(self.conf).plugins.sources, (self.src.url, cfg.BUILTIN_PLUGIN_SOURCE))
        self.assertTrue(self.conf.with_name("config.toml.bak").is_file())
        for bad in (["ssh://x/y"], "x", [self.src.url] * 2):
            with self.subTest(bad), self.assertRaises(provision.Refused):
                self.op("plugins_sources", sources=bad)
        self.install()
        with self.assertRaisesRegex(provision.Refused, "remove that plugin first"):
            self.op("plugins_sources", sources=[cfg.BUILTIN_PLUGIN_SOURCE])


# ------------------------------------------------------------------ extension points
class ApplyTests(PluginCase):
    def test_on_and_off(self):
        self.src.release("1.0.0")
        self.conf.write_text(self.conf.read_text() + "\n[agents]\nagy = true\ngrok = true\n")
        self.install(on=True)
        for name in ("tg-hello", "tg-hi"):
            self.assertEqual(os.readlink(self.w.bin / name), str(self.w.root / "hello" / "current" / "bin" / name))
        self.assertEqual(cfg.load(self.conf).plugins.on, ("hello",))
        files = self.home_files()
        self.assertEqual(files, [".agents/skills/tinyguy-hello/SKILL.md", ".claude/commands/hello.md",
                                 ".claude/skills/tinyguy-hello/SKILL.md", ".gemini/antigravity-cli/skills/hello/SKILL.md",
                                 ".gemini/config/skills/tinyguy-hello/SKILL.md", ".grok/skills/hello/SKILL.md"])
        skill = (self.home / ".claude/skills/tinyguy-hello/SKILL.md").read_text()
        self.assertTrue(skill.startswith('---\nname: tinyguy-hello\ndescription: "Say hello to the other agents."\n---\n'))
        self.assertIn("tinyguy:hello", skill)
        self.assertIn("Agents here: claude, grok, agy. Person: pat@example.com. Greeting: hi.", skill)
        self.assertEqual((self.home / ".gemini/config/skills/tinyguy-hello/SKILL.md").read_text(), skill)
        cmd = (self.home / ".claude/commands/hello.md").read_text()
        self.assertIn('argument-hint: "<agent>"', cmd)
        self.assertIn("allowed-tools: Bash(tg-hello:*)", cmd)
        self.assertIn("Run `hello $ARGUMENTS`", cmd)
        # Antigravity CLI: the command is a skill in the CLI's own folder (its /hello)
        agy = (self.home / ".gemini/antigravity-cli/skills/hello/SKILL.md").read_text()
        self.assertTrue(agy.startswith('---\nname: hello\ndescription: "Say \\"hello\\" to an agent"\n'), agy)
        self.assertIn("<!-- tinyguy:hello: ", agy)
        self.assertIn(f"Run `hello {pa.ARGS_TEXT}`", agy)
        self.assertNotIn("allowed-tools", agy)
        mine = self.home / ".claude/commands/deploy.md"
        mine.write_text("mine\n")
        # settings: saved, and everyone's files written again
        r = self.op("plugins_settings", id="hello", values={"greeting": "good morning"})
        self.assertEqual(r["settings"], {"greeting": "good morning", "loud": False})
        self.assertIn("Greeting: good morning.", (self.home / ".claude/skills/tinyguy-hello/SKILL.md").read_text())
        for bad in ({"greeting": "a\nb"}, {"nope": 1}, {"loud": "yes"}, "x"):
            with self.subTest(bad), self.assertRaises(provision.Refused):
                self.op("plugins_settings", id="hello", values=bad)
        # off: the links and the marked files go; the person's own file stays
        self.op("plugins_on", id="hello", on=False)
        self.assertEqual(self.job()["error"], "", self.job()["output"])
        self.assertEqual(os.listdir(self.w.bin), [])
        self.assertEqual(self.home_files(), [".claude/commands/deploy.md"])
        self.assertFalse((self.home / ".claude/skills/tinyguy-hello").exists())
        self.assertFalse((self.home / ".gemini/antigravity-cli/skills/hello").exists())
        self.assertEqual(cfg.load(self.conf).plugins.on, ())

    def test_an_agent_turned_off_loses_its_files(self):
        self.src.release("1.0.0")
        self.conf.write_text(self.conf.read_text() + "\n[agents]\nagy = true\ngrok = true\n")
        self.install(on=True)
        self.conf.write_text(self.conf.read_text().replace("agy = true\ngrok = true", "agy = false\ngrok = false"))
        self.h.sync_plugins(self.h.registry().by_login("pat@example.com"), self.h.config())
        files = self.home_files()
        for gone in (".gemini/antigravity-cli/skills/hello/SKILL.md", ".gemini/config/skills/tinyguy-hello/SKILL.md",
                     ".agents/skills/tinyguy-hello/SKILL.md", ".grok/skills/hello/SKILL.md"):
            self.assertNotIn(gone, files)

    def test_gemini_cli_files_of_earlier_releases_are_removed(self):
        """A TOML command file an earlier release wrote for Gemini CLI (recorded in plugins.json)
        is still the plugin's: the next sync removes it; a person's own file there stays."""
        self.src.release("1.0.0")
        self.install(on=True)
        old = self.home / ".gemini/commands/hello.toml"
        old.parent.mkdir(parents=True)
        old.write_text(f"# {pa._note('hello')}\ndescription = \"x\"\nprompt = \"y\"\n")
        own = self.home / ".gemini/commands/mine.toml"
        own.write_text('prompt = "mine"\n')
        st = pl.read_state(self.w.state)
        st["agent_paths"]["hello"] = sorted({*st["agent_paths"]["hello"], ".gemini/commands/hello.toml",
                                             ".gemini/commands/mine.toml"})
        pl.write_state(st, self.w.state)
        self.h.sync_plugins(self.h.registry().by_login("pat@example.com"), self.h.config())
        self.assertFalse(old.exists())
        self.assertTrue(own.is_file())

    def test_command_collisions(self):
        m = pl.parse_manifest(manifest())
        (self.w.bin / "tg-hello").write_text("a file\n")
        with self.assertRaisesRegex(pl.PluginError, "already there"):
            pa.check_commands(m, {}, self.w.bin, self.w.root, system_dirs=())
        (self.w.bin / "tg-hello").unlink()
        os.symlink("/somewhere/else", self.w.bin / "tg-hello")
        with self.assertRaisesRegex(pl.PluginError, "already there"):
            pa.check_commands(m, {}, self.w.bin, self.w.root, system_dirs=())
        (self.w.bin / "tg-hello").unlink()
        with self.assertRaisesRegex(pl.PluginError, "belongs to the plugin other"):
            pa.check_commands(m, {"tg-hi": "other"}, self.w.bin, self.w.root, system_dirs=())
        sysdir = self.d / "sys"
        sysdir.mkdir()
        (sysdir / "tg-hi").write_text("")
        with self.assertRaisesRegex(pl.PluginError, "a program on root's PATH"):
            pa.check_commands(m, {}, self.w.bin, self.w.root, system_dirs=(str(sysdir),))
        self.assertEqual(os.listdir(self.w.bin), [])
        self.assertEqual(pl.ROOT_PATH, ("/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"))
        self.assertEqual(pa.SYSTEM_DIRS, pl.ROOT_PATH)

    def test_a_name_that_appears_on_roots_path_later_is_unlinked(self):
        self.src.release("1.0.0")
        self.install(on=True)
        said = []
        with mock.patch.object(pa, "blocked_commands", lambda names: {n: "/usr/sbin/" + n for n in names if n == "tg-hi"}), \
                mock.patch.object(provision, "audit") as audit:
            self.assertEqual(pluginjob.recheck_commands(self.w, said.append), ["tg-hi"])
        self.assertFalse(os.path.lexists(self.w.bin / "tg-hi"))
        self.assertTrue((self.w.bin / "tg-hello").is_symlink())
        self.assertEqual(self.state()["blocked"], {"hello": ["tg-hi"]})
        self.assertEqual(self.state()["commands"]["hello"], ["tg-hello"])
        self.assertIn("a program on root's PATH", said[0])
        self.assertIn("unlinked id=hello command=tg-hi", audit.call_args[0][1])

    def test_unlink_removes_only_its_own_links(self):
        os.symlink("/elsewhere/tg-hi", self.w.bin / "tg-hi")
        (self.w.bin / "tg-hello").write_text("x")
        self.assertEqual(pa.unlink_commands("hello", ["tg-hi", "tg-hello", "../etc", ""], self.w.bin, self.w.root), [])
        self.assertTrue((self.w.bin / "tg-hi").is_symlink() and (self.w.bin / "tg-hello").is_file())

    def test_an_agent_file_another_plugin_writes_is_refused(self):
        self.src.release("1.0.0")
        self.install()
        st = self.state()
        st["agent_paths"]["other"] = [".claude/commands/hello.md"]
        st["installed"]["other"] = {"version": "1.0.0"}
        pl.write_state(st, self.w.state)
        self.conf.write_text(self.conf.read_text().replace("on = []", 'on = ["other"]'))
        self.op("plugins_on", id="hello", on=True)
        self.assertIn("another plugin writes ~/.claude/commands/hello.md", self.job()["error"])
        self.assertEqual(os.listdir(self.w.bin), [])

    def test_templates(self):
        self.assertEqual(pa.fill("a {{agents}} {{ person }}", {"agents": "x", "person": "y"}), "a x y")
        with self.assertRaisesRegex(pl.PluginError, "unknown template variable"):
            pa.fill("{{secret}}", {})
        v = pa.template_values(["claude"], "pat\n@x", {"t": "a\x1b[31mb", "b": True})
        self.assertEqual((v["person"], v["settings.t"], v["settings.b"]), ("pat @x", "a [31mb", "true"))

    def test_a_request_waits_for_an_admin(self):
        """A requested plugin is offered (version and commit), never installed by the daily
        check."""
        pluginjob.request(self.w, "hello", self.src.url, True, "migration 0001")
        said = []
        pluginjob.daily(self.h, self.w, said.append)
        self.assertIn("has no release of it that this Tiny Guy can run yet", " ".join(said))
        commit = self.src.release("1.0.0")
        said = []
        pluginjob.daily(self.h, self.w, said.append)
        self.assertIn(f"install it in Settings → Plugins (1.0.0, commit {commit[:12]})", " ".join(said))
        self.assertEqual(self.state()["installed"], {})
        [r] = self.op("plugins_list")["requests"]
        self.assertEqual((r["id"], r["version"], r["commit"], r["on"], r["expired"]), ("hello", "1.0.0", commit, True, False))
        self.op("plugins_install", id="hello", source=self.src.url, version="1.0.0", commit=commit)
        self.assertEqual(self.job()["error"], "", self.job()["output"])
        self.assertEqual((self.state()["pending"], cfg.load(self.conf).plugins.on), ({}, ("hello",)))

    def test_automatic_upgrades_dont_install_plugins(self):
        """Plugins are installed only by an admin's click: with [upgrade] auto = true, the
        daily check still only offers a requested plugin (Tim: "plugins should always need an
        admin click")."""
        pluginjob.request(self.w, "hello", self.src.url, True, "migration 0001")
        commit = self.src.release("1.0.0")
        said = []
        with mock.patch.object(provision, "audit") as audit, \
                mock.patch("tinyguy.upgrade.settings", return_value={"channel": "release", "auto": True}):
            pluginjob.daily(self.h, self.w, said.append)
        self.assertIn(f"install it in Settings → Plugins (1.0.0, commit {commit[:12]})", " ".join(said))
        self.assertEqual(self.state()["installed"], {})
        self.assertNotIn("install", " ".join(str(c.args) for c in audit.call_args_list))
        self.assertFalse((self.w.bin / "tg-hello").exists())

    def test_a_request_expires(self):
        pluginjob.request(self.w, "hello", self.src.url, True, "installer")
        st = self.state()
        st["pending"]["hello"]["since"] = int(time.time()) - 31 * 86400
        pl.write_state(st, self.w.state)
        self.src.release("1.0.0")
        said = []
        pluginjob.daily(self.h, self.w, said.append)
        self.assertIn("the request has expired", " ".join(said))
        self.assertEqual(self.state()["installed"], {})
        self.assertTrue(self.op("plugins_list")["requests"][0]["expired"])

    def test_the_jobs_output_names_no_one(self):
        self.src.release("1.0.0")
        self.install(on=True)
        out = self.job()["output"]
        self.assertIn("hello files: written or checked for 1 person(s)", out)
        self.assertNotIn("pat@example.com", out)

    def test_config_writes_hold_the_config_lock(self):
        held = []
        real = cfg.config_lock

        def spy(path=None):
            held.append(path)
            return real(path)
        with mock.patch.object(cfg, "config_lock", spy):
            self.op("plugins_sources", sources=[self.src.url])
        self.assertIn(self.conf, held)


# ------------------------------------------------------------------ plugin_call
class CallTests(PluginCase):
    def setUp(self):
        super().setUp()
        self.src.release("1.0.0")
        self.install(on=True)

    def call(self, action, login="pat@example.com", **kw):
        return self.h.handle({"op": "plugin_call", "login": login, "id": "hello", "request": {"action": action}, **kw})

    def test_runs_as_the_person_with_a_clean_environment(self):
        with mock.patch.dict(os.environ, {"SECRET_TOKEN": "x", "GH_TOKEN": "y"}):
            r = self.call("env", name="web", role="admin")
        a = r["answer"]
        self.assertEqual(a["cwd"], "/")
        self.assertNotIn("SECRET_TOKEN", a["env"])
        self.assertNotIn("GH_TOKEN", a["env"])
        self.assertTrue({"HOME", "USER", "PATH", "TINYGUY_CORE", "TINYGUY_PLUGIN"} <= set(a["env"]))
        ctx = a["context"]
        self.assertEqual((ctx["login"], ctx["unix"], ctx["role"]), ("pat@example.com", ME, "member"))   # not the request's role
        self.assertEqual(ctx["session"], {"name": "web", "label": "web", "tmux": "claude-web"})
        self.assertEqual(ctx["settings"], {"greeting": "hi", "loud": False})
        self.assertEqual(a["plugin"], {"id": "hello", "version": "1.0.0"})

    def test_admin_actions(self):
        with self.assertRaisesRegex(provision.Refused, "admins only"):
            self.call("reset", role="admin")                       # the request's role isn't trusted
        reg = self.h.registry()
        reg.users[0] = usr.User(login="pat@example.com", unix=ME, role="admin", status="active")
        reg.save()
        self.assertEqual(self.call("reset")["answer"], {"ok": "reset"})

    def test_refusals(self):
        for req in ({"action": "Bad"}, {"x": 1}, "text", {"action": "a" * 50}, {"action": "ok", "pad": "x" * 20000}):
            with self.subTest(req), self.assertRaises(provision.Refused):
                self.h.handle({"op": "plugin_call", "login": "pat@example.com", "id": "hello", "request": req})
        with self.assertRaises(provision.Refused):
            self.call("ok", login="stranger@example.com")
        with self.assertRaisesRegex(provision.Refused, "no such project"):
            self.call("ok", name="../web")
        self.assertEqual(self.call("refuse"), {"ok": False, "error": "no, not now"})
        for action, why in (("text", "didn't answer with JSON"), ("fail", "failed \\(exit 4\\)")):
            with self.subTest(action), self.assertRaisesRegex(provision.Refused, why):
                self.call(action)
        self.op("plugins_on", id="hello", on=False)
        with self.assertRaisesRegex(provision.Refused, "isn't on"):
            self.call("ok")

    def test_time_and_size_limits(self):
        pdir = self.w.root / "hello" / "1.0.0"
        payload = {"request": {"action": "sleep"}, "context": {}, "plugin": {}}
        t = time.monotonic()
        with self.assertRaisesRegex(pl.PluginError, "took longer than"):
            pa.call_handler(ME, "hello", pdir, payload, timeout=1)
        self.assertLess(time.monotonic() - t, 10)
        with self.assertRaisesRegex(pl.PluginError, "more than 256 KB"):
            pa.call_handler(ME, "hello", pdir, {**payload, "request": {"action": "big"}})

    def test_what_a_handler_leaves_running_is_killed(self):
        pid = self.call("leave")["answer"]["pid"]
        time.sleep(0.2)
        try:
            os.kill(pid, 0)
            alive = True
        except ProcessLookupError:
            alive = False
        except PermissionError:
            alive = True
        if alive:                                    # a zombie of the killed child counts as gone
            r = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True)
            alive = r.stdout.strip() not in ("", "Z", "Z+")
        self.assertFalse(alive)

    def test_two_calls_at_once_per_person(self):
        h = self.h
        with h._call_slot("pat@example.com"), h._call_slot("pat@example.com"):
            with self.assertRaisesRegex(provision.Refused, "calls of yours"):
                with h._call_slot("pat@example.com"):
                    pass
            with h._call_slot("alice@example.com"):          # another person still may
                pass
        self.assertEqual(h._calls_by_login, {})
        with h._call_slot("pat@example.com"):
            pass

    def test_on_a_machine_handlers_run_in_a_scope(self):
        pw = pwd.getpwnam(ME)
        cmd = pa.handler_command(pw, Path("/opt/tinyguy/plugins/hello/1.0.0/handle"), "tinyguy-plugin-hello-x", True)
        self.assertEqual(cmd[:4], ["systemd-run", "--scope", "--quiet", "--unit=tinyguy-plugin-hello-x"])
        for arg in (f"--slice=user-{pw.pw_uid}.slice", "--property=MemoryMax=512M", "--property=TasksMax=64",
                    "--property=RuntimeMaxSec=25", f"--reuid={pw.pw_uid}", f"--regid={pw.pw_gid}", "--init-groups",
                    "--inh-caps=-all", "--no-new-privs"):
            self.assertIn(arg, cmd)
        self.assertFalse(any(a.startswith("--uid") for a in cmd))     # it keeps root's groups: setpriv does it
        self.assertLess(cmd.index("systemd-run"), cmd.index("setpriv"))
        self.assertEqual(cmd[-2:], ["--", "/opt/tinyguy/plugins/hello/1.0.0/handle"])
        self.assertEqual(pa.handler_command(pw, Path("/x/handle"), "u", False), ["/x/handle"])
        self.assertFalse(pa.use_scope())                         # not root here: run directly

    def test_the_copy_a_call_is_about(self):
        copy = {"name": "web", "label": "web", "path": str(self.home / "projects" / "web")}
        self.assertEqual(self.call("env", name="web")["answer"]["context"]["copy"], copy)
        self.assertIsNone(self.call("env")["answer"]["context"]["copy"])
        r = self.h.handle({"op": "plugin_call", "login": "pat@example.com", "id": "hello",
                           "request": {"action": "env", "copy": "web"}})
        self.assertEqual(r["answer"]["context"]["copy"], copy)
        with self.assertRaisesRegex(provision.Refused, "no copy called"):
            self.h.handle({"op": "plugin_call", "login": "pat@example.com", "id": "hello",
                           "request": {"action": "env", "copy": "someone-elses"}})

    def test_badge_calls_are_not_audited(self):
        with mock.patch.object(provision, "audit") as audit:
            self.assertEqual(self.call("badge", name="web")["answer"], {"count": 3})
            audit.assert_not_called()
            self.call("ok")
            self.assertIn("call id=hello action=ok", audit.call_args[0][1])


# ------------------------------------------------------------------ the files route
class FileTests(PluginCase):
    """[files] serve = true: plugin_file (the helper) and GET /plugins/<id>/<version>/files/<copy>/<path>."""

    def setUp(self):
        super().setUp()
        self.src.release("1.0.0", text=manifest() + "\n[files]\nserve = true\n")
        self.install(on=True)
        self.copy = self.home / "projects" / "web"
        (self.copy / "components" / "Cover").mkdir(parents=True)
        (self.copy / "components" / "Cover" / "preview.html").write_text("<!doctype html><p>Cover</p>")
        import server
        self.server = server

    def file(self, path, copy="web", login="pat@example.com", version="1.0.0"):
        return self.h.handle({"op": "plugin_file", "login": login, "id": "hello", "version": version,
                              "copy": copy, "path": path})

    def test_a_file_of_the_persons_own_copy(self):
        import base64
        r = self.file("components/Cover/preview.html")
        self.assertEqual((r["ok"], r["type"]), (True, "text/html; charset=utf-8"))
        self.assertEqual(base64.b64decode(r["data"]), b"<!doctype html><p>Cover</p>")
        self.assertEqual(self.file("missing.html"), {"ok": False, "error": "no such file"})

    def test_refusals(self):
        for path in ("../x", "/etc/passwd", ".git/config", "a/../../b", "a\\b", "", "a//b"):
            with self.subTest(path), self.assertRaisesRegex(provision.Refused, "isn't a file's path"):
                self.file(path)
        with self.assertRaisesRegex(provision.Refused, "no copy called"):
            self.file("components/Cover/preview.html", copy="someone-elses")      # not on their list
        with self.assertRaisesRegex(provision.Refused, "isn't a copy's name"):
            self.file("x.html", copy="../web")
        with self.assertRaises(provision.Refused):
            self.file("components/Cover/preview.html", login="stranger@example.com")
        with self.assertRaisesRegex(provision.Refused, "isn't the installed version"):
            self.file("components/Cover/preview.html", version="0.9.0")
        with self.assertRaisesRegex(provision.Refused, "larger than 15 MB"):
            self.file("big.png")
        with self.assertRaisesRegex(provision.Refused, "no file of an allowed type"):
            self.file("page.xml")
        with self.assertRaisesRegex(provision.Refused, "isn't base64"):
            self.file("nonsense.png")
        self.op("plugins_on", id="hello", on=False)
        with self.assertRaisesRegex(provision.Refused, "isn't on"):
            self.file("components/Cover/preview.html")

    def test_a_plugin_that_doesnt_declare_files(self):
        self.src.release("1.1.0")
        self.op("plugins_update", id="hello", version="1.1.0", commit=self.commit_of("1.1.0"))
        self.assertEqual(self.job()["error"], "", self.job()["output"])
        with self.assertRaisesRegex(provision.Refused, "serves no files"):
            self.file("components/Cover/preview.html", version="1.1.0")

    def test_a_person_waits_for_a_slot(self):
        h = self.h
        with mock.patch.object(provision.Helper, "FILE_WAIT", 0.2):
            with h._file_slot("pat@example.com"), h._file_slot("pat@example.com"), \
                    h._file_slot("pat@example.com"), h._file_slot("pat@example.com"):
                with self.assertRaisesRegex(provision.Refused, "files of yours"):
                    with h._file_slot("pat@example.com"):
                        pass
                with h._file_slot("alice@example.com"):
                    pass
        self.assertEqual(h._files_by_login, {})

    def test_route_paths(self):
        fr = self.server.files_request
        self.assertEqual(fr("/plugins/hello/1.0.0/files/web/components/Cover/preview.html"),
                         {"id": "hello", "version": "1.0.0", "copy": "web", "path": "components/Cover/preview.html"})
        self.assertEqual(fr("/plugins/hello/1.0.0/files/web/a%20b/c.png")["path"], "a b/c.png")
        for path in ("/plugins/hello/1.0.0/files/web/..%2fsecret", "/plugins/hello/1.0.0/files/web/%2e%2e/x",
                     "/plugins/hello/1.0.0/files/web/.git/config", "/plugins/hello/1.0.0/files/web//etc/passwd",
                     "/plugins/hello/1.0.0/files/web/a%5cb", "/plugins/hello/1.0.0/files/web/a%00b",
                     "/plugins/hello/1.0.0/files/web/%ff.png", "/plugins/hello/1.0.0/files/.web/x.html",
                     "/plugins/hello/1.0.0/files/web/", "/plugins/hello/current/files/web/x.html"):
            with self.subTest(path):
                self.assertIsNone(fr(path))
        self.assertFalse(self.server.path_allowed("invited", "/plugins/hello/1.0.0/files/web/x.html"))
        self.assertTrue(self.server.path_allowed("member", "/plugins/hello/1.0.0/files/web/x.html"))
        self.assertTrue(self.server.path_allowed("member", "/plugins/view/hello"))

    def test_csps(self):
        srv = self.server
        self.assertEqual(srv.panel_csp(False, False), srv.PANEL_CSP)      # other plugins' panels: unchanged
        self.assertEqual(srv.PANEL_CSP, "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; "
                         "img-src 'self' data:; connect-src 'none'; frame-ancestors 'self'; base-uri 'none'; "
                         "form-action 'none'; sandbox allow-scripts")
        files = srv.panel_csp(True, False)
        self.assertIn("frame-src 'self'", files)
        self.assertIn("img-src 'self' data:;", files)
        self.assertNotIn("fonts.g", files)
        self.assertIn("sandbox allow-scripts", files)
        fonts = srv.panel_csp(True, True)
        self.assertIn("style-src 'self' 'unsafe-inline' https://fonts.googleapis.com;", fonts)
        self.assertIn("font-src 'self' data: https://fonts.gstatic.com;", fonts)
        self.assertEqual(srv.FILES_CSP, "default-src 'none'; script-src 'self' 'unsafe-inline'; "
                         "style-src 'self' 'unsafe-inline'; font-src 'self' data:; img-src 'self' data: blob:; "
                         "media-src 'self'; connect-src 'none'; frame-src 'self'; frame-ancestors 'self'; "
                         "base-uri 'self'; form-action 'none'; sandbox allow-scripts")
        g = srv.files_csp(True)
        self.assertIn("style-src 'self' 'unsafe-inline' https://fonts.googleapis.com;", g)
        self.assertIn("font-src 'self' data: https://fonts.gstatic.com;", g)
        for csp in (files, fonts, srv.FILES_CSP, g):
            self.assertNotIn("allow-same-origin", csp)
            self.assertIn("connect-src 'none'", csp)

    def http(self, path, login="pat@example.com"):
        handler = type("H", (self.server.Handler,), {})
        srv = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.server_close)
        self.addCleanup(srv.shutdown)
        import http.client
        conf = self.h.config()

        def helper(payload, timeout=0):
            try:
                return self.h.handle(payload)
            except provision.Refused as e:
                return {"ok": False, "error": str(e)}
        with mock.patch.object(self.server.cfg, "load", lambda *a, **k: conf), \
                mock.patch.object(self.server.provision, "request", helper):
            conn = http.client.HTTPConnection("127.0.0.1", srv.server_address[1], timeout=30)
            conn.request("GET", path, headers={"X-Tailnet-User": login, "X-Tinyguy-Role": "member"})
            r = conn.getresponse()
            body = r.read()
            conn.close()
        return r, body

    def test_http(self):
        r, body = self.http("/plugins/hello/1.0.0/files/web/components/Cover/preview.html")
        self.assertEqual((r.status, body), (200, b"<!doctype html><p>Cover</p>"))
        self.assertEqual(r.getheader("Content-Type"), "text/html; charset=utf-8")
        self.assertEqual(r.getheader("Content-Security-Policy"), self.server.FILES_CSP)
        self.assertEqual(r.getheader("X-Content-Type-Options"), "nosniff")
        self.assertEqual(r.getheader("Cache-Control"), "private, max-age=10")
        self.assertIsNone(r.getheader("Cross-Origin-Resource-Policy"))
        r, _ = self.http("/plugins/hello/1.0.0/panel/index.html")          # its panel may frame them
        self.assertEqual(r.getheader("Content-Security-Policy"), self.server.panel_csp(True, False))
        for path in ("/plugins/hello/1.0.0/files/web/missing.html", "/plugins/hello/1.0.0/files/web/..%2f..%2fx",
                     "/plugins/hello/1.0.0/files/other/x.html", "/plugins/hello/1.0.0/files/web/big.png"):
            with self.subTest(path):
                self.assertEqual(self.http(path)[0].status, 404)
        r, _ = self.http("/plugins/hello/1.0.0/files/web/components/Cover/preview.html", login="stranger@example.com")
        self.assertEqual(r.status, 404)
        r, body = self.http("/plugins/view/hello")
        self.assertEqual(r.status, 200)
        self.assertIn(b"plugin-view.js", body)


# ------------------------------------------------------------------ the dashboard's side
class PanelTests(PluginCase):
    def setUp(self):
        super().setUp()
        self.src.release("1.0.0", extra={"panel/.hidden.js": "x", "panel/x.py": "x"})
        self.install(on=True)
        import server
        self.server = server

    def found(self, path):
        return self.server.panel_file(path, cfg.load(self.conf), self.state(), self.w.root)

    def test_files_served(self):
        f, ctype = self.found("/plugins/hello/1.0.0/panel/index.html")
        self.assertEqual((f.name, ctype), ("index.html", "text/html; charset=utf-8"))
        self.assertEqual(self.found("/plugins/hello/1.0.0/panel/panel.js")[1], "text/javascript; charset=utf-8")
        for path in ("/plugins/hello/1.0.1/panel/index.html", "/plugins/hello/1.0.0/handle",
                     "/plugins/hello/1.0.0/panel/../plugin.toml", "/plugins/hello/1.0.0/panel/../../../etc/passwd",
                     "/plugins/hello/1.0.0/panel/.hidden.js", "/plugins/hello/1.0.0/panel/x.py",
                     "/plugins/hello/1.0.0/panel/missing.js", "/plugins/other/1.0.0/panel/index.html",
                     "/plugins/hello/current/panel/index.html", "/plugins/hello/1.0.0/panel/"):
            with self.subTest(path):
                self.assertIsNone(self.found(path))
        os.symlink("/etc/hosts", self.w.root / "hello" / "1.0.0" / "panel" / "hosts.html")
        self.assertIsNone(self.found("/plugins/hello/1.0.0/panel/hosts.html"))
        self.op("plugins_on", id="hello", on=False)
        self.assertIsNone(self.found("/plugins/hello/1.0.0/panel/index.html"))

    def test_csp(self):
        csp = self.server.PANEL_CSP
        for d in ("default-src 'none'", "script-src 'self'", "style-src 'self' 'unsafe-inline'", "img-src 'self' data:",
                  "connect-src 'none'", "frame-ancestors 'self'", "sandbox allow-scripts"):
            self.assertIn(d, csp)
        self.assertNotIn("allow-same-origin", csp)
        self.assertNotIn("unsafe-inline", csp.split("script-src")[1].split(";")[0])

    def test_http(self):
        handler = type("H", (self.server.Handler,), {})
        srv = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.server_close)
        self.addCleanup(srv.shutdown)
        import http.client
        conf = self.h.config()
        with mock.patch.object(self.server.cfg, "load", lambda *a, **k: conf), \
                mock.patch.object(pl, "INDEX", self.w.index):
            conn = http.client.HTTPConnection("127.0.0.1", srv.server_address[1], timeout=5)
            conn.request("GET", "/plugins/hello/1.0.0/panel/index.html")
            r = conn.getresponse()
            body = r.read()
            self.assertEqual(r.status, 200)
            self.assertEqual(r.getheader("Content-Security-Policy"), self.server.PANEL_CSP)
            self.assertEqual(r.getheader("X-Content-Type-Options"), "nosniff")
            self.assertIsNone(r.getheader("Cross-Origin-Resource-Policy"))      # it would stop the sandboxed page loading its files
            self.assertIn(b"<title>Hello</title>", body)
            conn.request("GET", "/plugins/hello/1.0.0/panel/..%2fplugin.toml")
            r = conn.getresponse()
            r.read()
            self.assertEqual(r.status, 404)
            conn.request("GET", "/api/plugins/panels", headers={"X-Tinyguy-Role": "member"})
            r = conn.getresponse()
            got = json.loads(r.read())
            self.assertEqual(got["panels"], [{"plugin": "hello", "name": "Hello", "version": "1.0.0",
                                              "location": "agent-terminal", "label": "Hello",
                                              "src": "/plugins/hello/1.0.0/panel/index.html", "badge": "badge",
                                              "index": 0}])
            conn.close()

    def test_system_tab_pages_are_for_admins(self):
        m = pl.installed_manifest("hello", "1.0.0", self.w.root)
        sys_tab = pl.Panel("system-tab", "Hello", "panel/index.html")
        with mock.patch.object(pl, "installed_manifest", lambda *a, **k: __import__("dataclasses").replace(m, panels=(sys_tab,))):
            for path in ("/plugins/hello/1.0.0/panel/index.html", "/plugins/hello/1.0.0/panel/panel.js"):
                self.assertIsNone(self.server.panel_file(path, cfg.load(self.conf), self.state(), self.w.root))
                self.assertIsNotNone(self.server.panel_file(path, cfg.load(self.conf), self.state(), self.w.root, admin=True))
        both = (pl.Panel("agent-terminal", "Hello", "panel/index.html"), pl.Panel("system-tab", "Admin", "panel/admin.html"))
        (self.w.root / "hello" / "1.0.0" / "panel" / "admin.html").write_text("x")
        with mock.patch.object(pl, "installed_manifest", lambda *a, **k: __import__("dataclasses").replace(m, panels=both)):
            self.assertIsNone(self.found("/plugins/hello/1.0.0/panel/admin.html"))
            self.assertIsNotNone(self.found("/plugins/hello/1.0.0/panel/panel.js"))

    def test_paths_need_a_signed_in_member(self):
        self.assertFalse(self.server.path_allowed("invited", "/plugins/hello/1.0.0/panel/panel.js"))
        self.assertTrue(self.server.path_allowed("member", "/plugins/hello/1.0.0/panel/panel.js"))


@unittest.skipUnless(shutil.which("node"), "node isn't installed")
class PanelHostTests(unittest.TestCase):
    """dashboard/static/plugins.js in node: the tg.v1 messages a panel may send, and the host
    answering only its own frame."""

    STUB = r"""
const posted = [], fetched = [], listeners = [];
let frameWin = { postMessage(m, o) { posted.push([m, o]); } };
const frame = { attrs: {}, classList: { add() {} }, style: {}, contentWindow: frameWin, on: {},
  setAttribute(k, v) { this.attrs[k] = v; }, addEventListener(e, f) { this.on[e] = f; }, remove() { this.removed = true; } };
const document = { createElement: () => frame };
const window = { addEventListener(e, f) { listeners.push(f); }, matchMedia: () => ({ matches: true, addEventListener() {} }) };
async function fetch(url, opts) { fetched.push([url, JSON.parse(opts.body)]); return { json: async () => ({ ok: true, answer: { n: 1 } }) }; }
"""

    def run_js(self, script):
        src = (ROOT / "dashboard" / "static" / "plugins.js").read_text()
        r = subprocess.run(["node", "-e", self.STUB + src + "\n(async () => {\n" + script + "\n})();"],
                           capture_output=True, text=True, timeout=30)
        self.assertEqual(r.returncode, 0, r.stderr)
        return json.loads(r.stdout)

    def test_message_shapes(self):
        got = self.run_js(r"""
const cases = {
  call: { tg: "tg.v1", id: 1, type: "call", request: { action: "thread", since: 2 } },
  context: { tg: "tg.v1", id: 2, type: "context", extra: "dropped" },
  open: { tg: "tg.v1", id: 3, type: "openAgent", agent: "agy" },
  notify: { tg: "tg.v1", id: 4, type: "notify", text: " hi\u0007 " },
  resize: { tg: "tg.v1", id: 5, type: "resize", height: 99999 },
  wrongProtocol: { tg: "tg.v2", id: 1, type: "context" },
  unknownType: { tg: "tg.v1", id: 1, type: "navigate", url: "https://evil" },
  noId: { tg: "tg.v1", type: "context" },
  floatId: { tg: "tg.v1", id: 1.5, type: "context" },
  badAction: { tg: "tg.v1", id: 1, type: "call", request: { action: "../x" } },
  arrayRequest: { tg: "tg.v1", id: 1, type: "call", request: ["x"] },
  badAgent: { tg: "tg.v1", id: 1, type: "openAgent", agent: "claude; rm" },
  longNotify: { tg: "tg.v1", id: 1, type: "notify", text: "x".repeat(201) },
  hugeCall: { tg: "tg.v1", id: 1, type: "call", request: { action: "x", pad: "y".repeat(20000) } },
  nanResize: { tg: "tg.v1", id: 1, type: "resize", height: NaN },
  string: "tg.v1",
  array: [1, 2],
};
const out = {};
for (const [k, v] of Object.entries(cases)) out[k] = tgPanelMessage(v);
console.log(JSON.stringify(out));
""")
        self.assertEqual(got["call"], {"type": "call", "id": 1, "request": {"action": "thread", "since": 2}})
        self.assertEqual(got["context"], {"type": "context", "id": 2})
        self.assertEqual(got["open"], {"type": "openAgent", "id": 3, "agent": "agy"})
        self.assertEqual(got["notify"], {"type": "notify", "id": 4, "text": "hi"})
        self.assertEqual(got["resize"], {"type": "resize", "id": 5, "height": 2000})
        for k in ("wrongProtocol", "unknownType", "noId", "floatId", "badAction", "arrayRequest", "badAgent",
                  "longNotify", "hugeCall", "nanResize", "string", "array"):
            self.assertIsNone(got[k], k)

    def test_host_answers_only_its_frame(self):
        got = self.run_js(r"""
const opened = [];
const host = tgMountPanel({ append() {} }, { plugin: "messaging", name: "Agent messaging", version: "1.0.0", label: "Messages",
  src: "/plugins/messaging/1.0.0/panel/index.html" },
  { session: "web", context: () => ({ login: "pat@example.com", role: "member", session: { name: "web", label: "web" }, agents: [] }),
    openAgent: (id) => { opened.push(id); return id === "agy"; } });
const send = (data, source = frameWin, origin = "null") => listeners[0]({ data, source, origin });
send({ tg: "tg.v1", id: 1, type: "context" }, {}, "null");                         // another window
send({ tg: "tg.v1", id: 2, type: "context" }, frameWin, "https://tinyguy.example.com");   // not sandboxed
send({ tg: "tg.v1", id: 3, type: "context" });
send({ tg: "tg.v1", id: 4, type: "openAgent", agent: "agy" });
send({ tg: "tg.v1", id: 5, type: "openAgent", agent: "codex" });
send({ tg: "tg.v1", id: 6, type: "call", request: { action: "thread" } });
await new Promise((r) => setTimeout(r, 20));
frame.on.load(); frame.on.load();                                                  // it navigated away
send({ tg: "tg.v1", id: 7, type: "context" });
console.log(JSON.stringify({ posted, fetched, opened, attrs: frame.attrs, removed: !!frame.removed }));
""")
        self.assertEqual(got["attrs"]["sandbox"], "allow-scripts")
        self.assertEqual(got["attrs"]["referrerpolicy"], "no-referrer")
        ids = [m["id"] for m, _ in got["posted"]]
        self.assertEqual(ids, [3, 4, 5, 6])
        ctx = got["posted"][0][0]["value"]
        self.assertEqual((ctx["login"], ctx["theme"], ctx["plugin"]), ("pat@example.com", "dark",
                                                                        {"id": "messaging", "version": "1.0.0"}))
        self.assertEqual([m["ok"] for m, _ in got["posted"]], [True, True, False, True])
        self.assertEqual(got["posted"][3][0]["value"], {"n": 1})
        self.assertEqual(got["fetched"], [["/api/plugins/call", {"plugin": "messaging", "name": "web",
                                                                 "request": {"action": "thread"}}]])
        self.assertEqual(got["opened"], ["agy", "codex"])
        self.assertTrue(got["removed"])
        self.assertEqual(got["attrs"]["allow"], "clipboard-write")

    def test_fullscreen_and_context(self):
        got = self.run_js(r"""
const shapes = {
  bare: tgPanelMessage({ tg: "tg.v1", id: 1, type: "fullscreen" }),
  state: tgPanelMessage({ tg: "tg.v1", id: 2, type: "fullscreen", state: "card:Button" }),
  long: tgPanelMessage({ tg: "tg.v1", id: 3, type: "fullscreen", state: "x".repeat(201) }),
  control: tgPanelMessage({ tg: "tg.v1", id: 4, type: "fullscreen", state: "a\nb" }),
  number: tgPanelMessage({ tg: "tg.v1", id: 5, type: "fullscreen", state: 7 }),
};
const full = [];
const panel = { plugin: "design-system", name: "Design system", version: "1.0.0", label: "Design", index: 1,
  src: "/plugins/design-system/1.0.0/panel/index.html" };
const first = tgMountPanel({ append() {} }, panel, { session: "web", copy: "web", view: "card", state: "colors",
  context: () => ({ login: "pat@example.com", location: "card" }), fullscreen: (st) => full.push(st) });
const src = frame.src;
const send = (data) => listeners[0]({ data, source: frameWin, origin: "null" });
send({ tg: "tg.v1", id: 1, type: "context" });
send({ tg: "tg.v1", id: 2, type: "fullscreen", state: "card:Cover" });
const ctx1 = posted[0][0].value;
posted.length = 0;
first.close();                                         // the stub's frames are one object
tgMountPanel({ append() {} }, panel, { session: "", context: () => ({ location: "system-tab" }) });
listeners[0]({ data: { tg: "tg.v1", id: 3, type: "fullscreen" }, source: frameWin, origin: "null" });
console.log(JSON.stringify({ shapes, full, src, ctx1, last: posted.map(([m]) => m),
  view: tgViewUrl(panel, "web", "card:Cover #2"), hash: tgStateHash("") }));
""")
        self.assertEqual(got["shapes"]["bare"], {"type": "fullscreen", "id": 1, "state": ""})
        self.assertEqual(got["shapes"]["state"], {"type": "fullscreen", "id": 2, "state": "card:Button"})
        for k in ("long", "control", "number"):
            self.assertIsNone(got["shapes"][k], k)
        self.assertEqual(got["full"], ["card:Cover"])
        self.assertEqual(got["src"], "/plugins/design-system/1.0.0/panel/index.html#colors")
        self.assertEqual((got["ctx1"]["copy"], got["ctx1"]["view"]), ("web", "card"))
        ctx2 = next(m for m in got["last"] if m.get("id") == 3)
        self.assertEqual((ctx2["ok"], ctx2["error"]), (False, "this panel is already full screen"))
        self.assertEqual(got["view"], "/plugins/view/design-system?copy=web&panel=1#card:Cover%20%232")
        self.assertEqual(got["hash"], "")

    def test_rate_limits_and_notes(self):
        got = self.run_js(r"""
let t = 0;
const b = tgBucket(10, 2, () => t);
const first = Array.from({ length: 12 }, () => b.take());
t += 1000;
const later = Array.from({ length: 3 }, () => b.take());
const notes = [];
tgMountPanel({ append() {} }, { plugin: "x", name: "Example", version: "1.0.0", label: "X", src: "/p" },
  { session: "", now: () => t, context: () => ({}), notify: (text) => notes.push(text) });
const send = (data) => listeners[0]({ data, source: frameWin, origin: "null" });
for (let i = 1; i <= 15; i++) send({ tg: "tg.v1", id: i, type: "call", request: { action: "a" } });
send({ tg: "tg.v1", id: 20, type: "notify", text: "one" });
send({ tg: "tg.v1", id: 21, type: "notify", text: "two" });
t += 5000;
send({ tg: "tg.v1", id: 22, type: "notify", text: "three" });
await new Promise((r) => setTimeout(r, 20));
console.log(JSON.stringify({ first, later, replies: posted.map(([m]) => [m.id, m.ok, m.error || null]), notes }));
""")
        self.assertEqual(got["first"], [True] * 10 + [False] * 2)
        self.assertEqual(got["later"], [True, True, False])
        whys = {i: why for i, ok, why in got["replies"] if not ok}
        self.assertTrue(all(whys.get(i) in ("too many calls at once", "too many calls; slow down") for i in range(5, 16)))
        self.assertEqual(got["notes"], ["Example: one", "Example: three"])
        self.assertEqual(whys[21], "one note every 5 seconds")


# ------------------------------------------------------------------ the plugin API
class PluginApiTests(PluginCase):
    def setUp(self):
        super().setUp()
        self.src.release("1.0.0")
        self.install(on=True)
        for k, v in (("TINYGUY_CONFIG", str(self.conf)), ("TINYGUY_PLUGINS_STATE", str(self.w.state))):
            p = mock.patch.dict(os.environ, {k: v})
            p.start()
            self.addCleanup(p.stop)

    def test_machine(self):
        self.assertTrue(pluginapi.is_on("hello"))
        self.assertFalse(pluginapi.is_on("other"))
        self.assertEqual(pluginapi.settings("hello"), {"greeting": "hi", "loud": False})
        self.assertEqual(pluginapi.settings("other"), {})
        self.assertEqual(pluginapi.agents(), [{"id": "claude", "label": "Claude Code"}])
        self.assertEqual(pluginapi.sessions(), [{"name": "web", "label": "web", "tmux": "claude-web"}])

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
        acts = {"hi": lambda req, ctx: {"to": ctx["login"]}, "no": lambda req, ctx: (_ for _ in ()).throw(pluginapi.Refused("not today"))}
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


# ------------------------------------------------------------------ migration 0001
class MigrationTests(unittest.TestCase):
    def setUp(self):
        self.d = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.d, True)
        self.conf = self.d / "config.toml"
        self.state = self.d / "plugins.json"
        import importlib.util
        spec = importlib.util.spec_from_file_location("m0001", ROOT / "migrations" / "0001-messaging-plugin.py")
        self.m = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.m)
        for target, attr, value in ((cfg, "MACHINE_CONFIG", self.conf), (pl, "STATE", self.state)):
            p = mock.patch.object(target, attr, value)
            p.start()
            self.addCleanup(p.stop)
        reg = usr.Registry.load(self.d / "users.json")
        reg.users.append(usr.User(login="pat@example.com", unix="pat", role="member", status="active"))
        reg.save()
        p = mock.patch.object(usr.Registry, "load", classmethod(lambda cls, path=None: reg))
        p.start()
        self.addCleanup(p.stop)

    def run_it(self):
        calls = []
        with mock.patch.object(provision, "account_exists", return_value=True), \
                mock.patch.object(provision.Helper, "_home", staticmethod(lambda u: Path("/home/pat"))), \
                mock.patch.object(provision, "run_as", side_effect=lambda unix, fn, *a, timeout=0: calls.append(
                    (unix, fn.__name__, a)) or {"removed": [".claude/commands/tell.md"]}):
            note = self.m._work({"repo": ROOT, "log": lambda t: None})
        return note, calls

    def test_messaging_on(self):
        text = '# mine\ndomain = "example.com"\n\n[agents]\ngemini = true\nmessaging = true\n'
        self.conf.write_text(text)
        note, calls = self.run_it()
        self.assertIn("requested the messaging plugin", note)
        conf = self.conf.read_text()
        self.assertNotIn("messaging", conf)
        self.assertIn("# mine\n", conf)
        # gemini stays for migration 0002, which runs next
        agents = __import__("tomllib").loads(conf)["agents"]
        self.assertIs(agents["gemini"], True)
        self.assertEqual(cfg.parse_agents({k: v for k, v in agents.items() if k != "gemini"}), cfg.AgentsConfig())
        self.assertEqual(self.conf.with_name("config.toml.bak").read_text(), text)
        self.assertEqual(stat.S_IMODE(self.conf.with_name("config.toml.bak").stat().st_mode), 0o600)
        pending = pl.read_state(self.state)["pending"]["messaging"]
        self.assertEqual((pending["source"], pending["on"]), (cfg.BUILTIN_PLUGIN_SOURCE, True))
        [(unix, fn, args)] = calls
        self.assertEqual((unix, fn, args[0], args[1], args[3]), ("pat", "u_sync_marked", "/home/pat", {}, self.m.MARKS))
        self.assertIn(".claude/commands/tell.md", args[2])
        # twice: nothing more
        note, calls = self.run_it()
        self.assertEqual((note, calls), ("[agents] has no messaging key: nothing to move", []))

    def test_core_tg_links_are_removed(self):
        bindir = self.d / "bin"
        bindir.mkdir()
        os.symlink(str(ROOT / "bin" / "tg-tell"), bindir / "tg-tell")
        os.symlink("/somewhere/else", bindir / "tg-ask")
        self.conf.write_text('domain = "example.com"\n\n[agents]\nmessaging = true\n')
        with mock.patch.object(self.m, "LEGACY_BIN", bindir):
            note, _ = self.run_it()
        self.assertIn("removed the links tg-tell", note)
        self.assertFalse(os.path.lexists(bindir / "tg-tell"))
        self.assertTrue((bindir / "tg-ask").is_symlink())

    def test_messaging_off_and_no_config(self):
        note, _ = self.run_it()
        self.assertIn("nothing to move", note)
        self.conf.write_text('domain = "example.com"\n\n[agents]\nmessaging = false\n')
        note, calls = self.run_it()
        self.assertNotIn("requested", note)
        self.assertEqual(pl.read_state(self.state)["pending"], {})
        self.assertNotIn("messaging", self.conf.read_text())
        self.assertEqual(len(calls), 1)

    def test_a_source_list_without_the_builtin_gains_it(self):
        self.conf.write_text('domain = "example.com"\n\n[plugins]\nsources = ["file:///srv/p"]\non = []\n\n'
                             '[agents]\nmessaging = true\n')
        self.run_it()
        self.assertEqual(cfg.load(self.conf).plugins.sources, ("file:///srv/p", cfg.BUILTIN_PLUGIN_SOURCE))


if __name__ == "__main__":
    unittest.main()


class UpgradeStepTests(unittest.TestCase):
    """upgrade.plugins_requests: after an upgrade's migrations, a requested plugin is put in
    front of the admin (or installed with [upgrade] auto), and said so."""

    def test_runs_only_with_a_request(self):
        from tinyguy import upgrade as up
        with mock.patch.object(pl, "read_state_or_empty", return_value=pl.empty_state()), \
                mock.patch.object(up.subprocess, "run") as run:
            self.assertEqual(up.plugins_requests(lambda t: None), [])
        run.assert_not_called()
        st = pl.empty_state()
        st["pending"]["messaging"] = {"source": cfg.BUILTIN_PLUGIN_SOURCE, "on": True, "since": 0}
        out = ("https://github.com/treehousetim/tinyguy-plugins: 1 plugin(s)\n"
               "messaging is a plugin: install it in Settings → Plugins (1.0.0, commit 0123456789ab)\n"
               "plugins: up to date\n")
        said = []
        with mock.patch.object(pl, "read_state_or_empty", return_value=st), \
                mock.patch.object(up.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, out)) as run:
            lines = up.plugins_requests(said.append)
        self.assertEqual(run.call_args[0][0][1:], ["-m", "tinyguy.pluginjob", "requests"])
        self.assertEqual(lines, ["messaging is a plugin: install it in Settings → Plugins (1.0.0, commit 0123456789ab)"])
        self.assertIn("plugins: up to date", said[0])


class PluginRouteTests(unittest.TestCase):
    """The dashboard passes on what the account helper requires: an install or an update
    names the version and the commit the admin was shown (without them it is refused:
    'an install names the commit shown for it')."""

    def test_install_and_update_pass_the_commit(self):
        sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "dashboard"))
        import server
        h = server.Handler.__new__(server.Handler)
        h._actor = lambda: {"actor": "a@example.com", "role": "admin"}
        commit = "3165a8c863d2324757ff052b6b3599b802d6d6dd"
        body = {"id": "messaging", "source": "https://github.com/treehousetim/tinyguy-plugins",
                "version": "1.0.0", "commit": commit}
        for path in ("/api/admin/plugins/install", "/api/admin/plugins/update"):
            with self.subTest(path):
                req = server.Handler.POSTS[path](h, body)
                self.assertEqual((req["version"], req["commit"]), ("1.0.0", commit))
