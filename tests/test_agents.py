"""Coding agents: the [agents] table, the registry, the Agents tab's helper operations, and
the marked files plugins write for the agents (written and removed as the person).

Run: python3 -m unittest discover -s tests
"""

import io
import json
import os
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401  (every TINYGUY_* path: the template, or a temporary folder)

from tinyguy import agentjob  # noqa: E402
from tinyguy import agents as ag  # noqa: E402
from tinyguy import config as cfg  # noqa: E402
from tinyguy import lists  # noqa: E402
from tinyguy import provision  # noqa: E402
from tinyguy import users as usr  # noqa: E402

ADMIN = {"actor": "alice@example.com", "role": "admin"}
MEMBER = {"actor": "pat@example.com", "role": "member"}
BASE = ('domain = "example.com"\n\n[[project]]\nname = "web"\nrepo = "acme/web"\n\n'
        '[[project]]\nname = "api"\nrepo = "acme/api"\n\n[[project]]\nname = "docs"\nrepo = "acme/docs"\n\n'
        '[[workspace]]\nname = "shop"\nprojects = ["api", "docs"]\n')


def config(agents: str = "") -> cfg.Config:
    return cfg.parse(__import__("tomllib").loads(BASE + agents))


class AgentsConfigTests(unittest.TestCase):
    def test_defaults_off(self):
        a = config().agents
        self.assertEqual(a.as_dict(), {"claude": True, "codex": False, "grok": False, "agy": False, "auto_update": False})
        self.assertEqual(a.versions(), {"codex_version": "", "grok_version": "", "agy_version": ""})
        self.assertTrue(a.on("claude"))
        self.assertFalse(a.on("agy") or a.on("gemini") or a.on("messaging") or a.on("nope"))

    def test_messaging_key_is_ignored(self):
        """[agents] messaging (agent messaging is a plugin; migration 0001 removes the key) loads."""
        a = config("\n[agents]\nagy = true\nmessaging = true\n").agents
        self.assertEqual(a.as_dict(), {"claude": True, "codex": False, "grok": False, "agy": True, "auto_update": False})
        self.assertNotIn("messaging", cfg.agents_toml(a))

    def test_parsed(self):
        a = config("\n[agents]\nagy = true\ngrok = true\n").agents
        self.assertEqual(a.as_dict(), {"claude": True, "codex": False, "grok": True, "agy": True, "auto_update": False})
        self.assertEqual([x.id for x in ag.turned_on(config("\n[agents]\nagy = true\ngrok = true\ncodex = true\n"))],
                         ["claude", "codex", "grok", "agy"])

    def test_gemini_is_read_as_agy(self):
        """[agents] gemini (agy's earlier name) loads until install.sh renames it: gemini = true
        is agy on; gemini_version is ignored; gemini with agy is refused."""
        a = config('\n[agents]\ngemini = true\ngemini_version = "0.73.0"\ncodex = true\n').agents
        self.assertEqual(a.as_dict(), {"claude": True, "codex": True, "grok": False, "agy": True, "auto_update": False})
        self.assertEqual((a.versions()["agy_version"], a.legacy), ("", ("gemini", "gemini_version")))
        self.assertEqual(a, cfg.AgentsConfig(codex=True, agy=True))
        self.assertEqual([x.id for x in ag.turned_on(config("\n[agents]\ngemini = true\n"))], ["claude", "agy"])
        self.assertFalse(config("\n[agents]\ngemini = false\n").agents.agy)
        self.assertNotIn("gemini", cfg.agents_toml(a))
        for body in ("gemini = true\nagy = true\n", "gemini = false\nagy = true\n", 'gemini = "yes"\n',
                     "gemini_version = 1\n"):
            with self.subTest(body), self.assertRaises(cfg.ConfigError):
                config("\n[agents]\n" + body)

    def test_versions_and_auto_update(self):
        a = config('\n[agents]\nagy = true\nauto_update = true\nagy_version = "1.5.30"\n'
                   'grok_version = "1.2.3-beta.1"\n').agents
        self.assertTrue(a.auto_update)
        self.assertEqual((a.version("agy"), a.version("codex"), a.version("grok"), a.version("claude")),
                         ("1.5.30", "", "1.2.3-beta.1", ""))
        text = cfg.agents_toml(a)
        self.assertIn('agy_version = "1.5.30"\n', text)
        self.assertNotIn("codex_version", text)
        self.assertEqual(cfg.parse_agents(__import__("tomllib").loads(text)), a)

    def test_errors(self):
        for body in ('claude = "yes"\n', 'copilot = true\n', 'agy = "yes"\n', 'agy = 1\n',
                     'messaging = "true"\n', 'auto_update = "yes"\n', 'agy_version = 1\n',
                     'agy_version = "latest"\n', 'codex_version = "1.2"\n', 'grok_version = "1.2.3; rm -rf ~"\n',
                     'grok_version = "1.2.3 "\n', 'agy_version = "1.2.3+build"\n', 'claude_version = "1.2.3"\n',
                     'agy_version = ""\n'):
            with self.subTest(body), self.assertRaises(cfg.ConfigError):
                config("\n[agents]\n" + body)
        with self.assertRaises(cfg.ConfigError):
            cfg.parse_agents(["agy"])

    def test_table_written_back(self):
        want = cfg.AgentsConfig(agy=True)
        text = cfg.replace_table(BASE.split("\n\n[[project]]")[0] + "\n", "agents", cfg.agents_toml(want))
        self.assertIn("[agents]\ncodex = false\ngrok = false\nagy = true\nauto_update = false\n", text)
        self.assertEqual(cfg.parse_agents(__import__("tomllib").loads(text)["agents"]), want)

    def test_template_loads(self):
        self.assertFalse(cfg.load(ROOT / "config" / "TEMPLATE.toml.example").agents.agy)


class RegistryTests(unittest.TestCase):
    def test_entries(self):
        self.assertEqual(ag.ORDER, ("claude", "codex", "grok", "agy"))
        for a in ag.AGENTS.values():
            with self.subTest(a.id):
                self.assertRegex(a.id, ag.ID_RE)
                self.assertTrue(a.label and a.command and a.signin and a.needs and a.creds and a.instructions)
                self.assertNotIn("gemini", (a.id, a.package, *a.command))
                self.assertIn(a.install, ("machine", "person"))
                if a.install == "machine":
                    self.assertRegex(a.version, r"^\d+\.\d+\.\d+$")         # pinned to one release
                    self.assertTrue(a.package.startswith("@"))
                self.assertEqual(a.remote_control, a.id == "claude")
                self.assertEqual(a.untested, a.id in ("codex", "agy"))     # Claude and Grok: used with real accounts
        self.assertRegex(ag.AGENTS["grok"].version, r"^\d+\.\d+\.\d+$")
        self.assertIn("bash -s " + ag.AGENTS["grok"].version, ag.grok_install_script(ag.AGENTS["grok"].version))

    def test_agy(self):
        """Antigravity CLI: `agy`, installed per person with Google's script (newest only),
        its own updater off and its sign-in kept in a file, in its windows' environment."""
        a = ag.AGENTS["agy"]
        self.assertEqual((a.label, a.command, a.install, a.package, a.signin), ("agy", ("agy",), "person", "", "agy"))
        self.assertEqual(a.full_label, "agy (Antigravity CLI)")
        self.assertRegex(a.version, r"^\d+\.\d+\.\d+$")
        self.assertFalse(a.exact)
        self.assertTrue(all(x.exact for x in ag.AGENTS.values() if x.id != "agy"))
        self.assertEqual(dict(a.env), {"AGY_CLI_DISABLE_AUTO_UPDATE": "true", "AGY_CLI_FORCE_FILE_TOKEN_STORAGE": "true"})
        self.assertEqual(a.creds, (".gemini/antigravity-cli/antigravity-oauth-token",))
        self.assertEqual(a.instructions, ".gemini/AGENTS.md")
        self.assertEqual(ag.agy_install_script(), "curl -fsSL https://antigravity.google/cli/install.sh | bash")
        self.assertIn("agy", ag.UPDATE_SETTINGS)
        self.assertNotIn("agy", ag.TOML_SETTINGS)                     # nothing written in a file for it

    def test_agy_remove_takes_out_only_the_installers_lines(self):
        bash = shutil.which("bash")
        if not bash or not shutil.which("perl"):
            self.skipTest("needs bash and perl")
        with tempfile.TemporaryDirectory() as home:
            h = Path(home)
            (h / ".local" / "bin").mkdir(parents=True)
            (h / ".local" / "bin" / "agy").write_text("x")
            (h / ".local" / "bin" / "claude").write_text("x")
            mine = '# mine\nexport PATH="$HOME/.local/bin:$PATH"\n'
            added = f'\n\n# Added by Antigravity CLI installer\nexport PATH="{home}/.local/bin:$PATH"\n'
            (h / ".bashrc").write_text(mine + added)
            (h / ".profile").write_text("# profile\n")
            r = subprocess.run([bash, "-c", ag.AGY_REMOVE], env={**os.environ, "HOME": home}, capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertFalse((h / ".local" / "bin" / "agy").exists())
            self.assertTrue((h / ".local" / "bin" / "claude").exists())
            self.assertEqual((h / ".bashrc").read_text(), mine)
            self.assertEqual((h / ".profile").read_text(), "# profile\n")

    def test_npm_commands(self):
        g = ag.AGENTS["codex"]
        self.assertEqual(ag.npm_args(g, "install", Path("/usr/local")),
                         ["npm", "install", "--global", "--prefix", "/usr/local", "--no-fund", "--no-audit",
                          f"@openai/codex@{g.version}"])
        self.assertEqual(ag.npm_args(g, "remove", Path("/usr/local"))[:2], ["npm", "uninstall"])

    def test_machine_plan(self):
        with tempfile.TemporaryDirectory() as d:
            prefix = Path(d)
            c = config("\n[agents]\ncodex = true\nagy = true\n")
            self.assertEqual({a.id: x for a, x in ag.machine_plan(c, prefix)}, {"codex": "install"})
            f = prefix / "lib" / "node_modules" / ag.AGENTS["codex"].package / "package.json"
            f.parent.mkdir(parents=True)
            f.write_text(json.dumps({"version": ag.AGENTS["codex"].version}))
            self.assertEqual({a.id: x for a, x in ag.machine_plan(c, prefix)}, {"codex": ""})
            self.assertEqual({a.id: x for a, x in ag.machine_plan(config(), prefix)}, {"codex": "remove"})

    def test_signin_shell_is_fixed_text(self):
        for a in ag.AGENTS.values():
            sh = ag.signin_shell(a)
            self.assertIn(a.signin, sh)
            self.assertTrue(sh.endswith("exec bash -l"))
        self.assertIn("export AGY_CLI_DISABLE_AUTO_UPDATE=true; export AGY_CLI_FORCE_FILE_TOKEN_STORAGE=true;",
                      ag.signin_shell(ag.AGENTS["agy"]))

    def test_cli_refuses_agents_turned_off(self):
        out = io.StringIO()
        with mock.patch.object(cfg, "load", return_value=config()), mock.patch("sys.stdout", out):
            self.assertEqual(ag.main(["command", "agy"]), 4)
            self.assertEqual(ag.main(["command", "gemini"]), 3)
            self.assertEqual(ag.main(["command", "nope"]), 3)
            self.assertEqual(ag.main(["command", "claude"]), 0)
        self.assertIn("Settings → Agents", out.getvalue())


class SignedInTests(unittest.TestCase):
    def test_files_and_keys(self):
        with tempfile.TemporaryDirectory() as home:
            ids = list(ag.ORDER)
            self.assertEqual(ag.u_signed_in(home, ids), {i: False for i in ids})
            (Path(home) / ".codex").mkdir()
            (Path(home) / ".codex" / "auth.json").write_text("{}")
            (Path(home) / ".grok").mkdir()
            (Path(home) / ".grok" / "config.toml").write_text("# api_key = \n[cli]\n")
            self.assertEqual(ag.u_signed_in(home, ids), {"claude": False, "codex": True, "grok": False, "agy": False})
            (Path(home) / ".grok" / "config.toml").write_text('api_key = "xai-1"\n')
            self.assertTrue(ag.u_signed_in(home, ["grok"])["grok"])
            (Path(home) / ".gemini" / "antigravity-cli").mkdir(parents=True)
            (Path(home) / ".gemini" / "oauth_creds.json").write_text("{}")         # Gemini CLI's: not Antigravity's
            self.assertFalse(ag.u_signed_in(home, ["agy"])["agy"])
            (Path(home) / ".gemini" / "antigravity-cli" / "antigravity-oauth-token").write_text("x")
            self.assertEqual(ag.u_signed_in(home, ["agy", "gemini"]), {"agy": True})


class MarkedFilesTests(unittest.TestCase):
    """agents.u_sync_marked: the files a plugin writes for the agents, in a person's home."""
    MARK = "tinyguy:example"
    WANT = {".claude/commands/hello.md": "tinyguy:example\nhello\n", ".agents/skills/example/SKILL.md": "tinyguy:example\n"}

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.addCleanup(self.d.cleanup)
        self.home = Path(self.d.name)

    def sync(self, want):
        return ag.u_sync_marked(str(self.home), want, sorted(self.WANT), [self.MARK], ["example"])

    def files(self) -> set[str]:
        return {str(p.relative_to(self.home)) for p in self.home.rglob("*") if p.is_file()}

    def test_paths(self):
        self.assertEqual(ag.plugin_file_path("claude", "skill", "x"), ".claude/skills/x/SKILL.md")
        self.assertEqual(ag.plugin_file_path("agy", "skill", "x"), ".gemini/config/skills/x/SKILL.md")
        self.assertEqual(ag.plugin_file_path("agy", "command", "tell"), ".gemini/antigravity-cli/skills/tell/SKILL.md")
        self.assertEqual(ag.plugin_file_path("grok", "command", "ask"), ".grok/skills/ask/SKILL.md")
        self.assertEqual(ag.plugin_file_path("codex", "skill", "x"), ".agents/skills/x/SKILL.md")
        self.assertEqual(set(ag.PLUGIN_FILES), set(ag.ORDER))

    def test_written_and_removed_leaving_other_files(self):
        mine = {".claude/commands/deploy.md": "deploy", ".agents/skills/other/SKILL.md": "theirs"}
        for rel, text in mine.items():
            (self.home / rel).parent.mkdir(parents=True, exist_ok=True)
            (self.home / rel).write_text(text)
        self.assertEqual(sorted(self.sync(self.WANT)["written"]), sorted(self.WANT))
        self.assertEqual(self.files(), set(mine) | set(self.WANT))
        self.assertEqual(stat.S_IMODE((self.home / ".claude/commands/hello.md").stat().st_mode), 0o644)
        self.assertEqual(self.sync(self.WANT), {"written": [], "removed": [], "kept": []})
        self.assertEqual(sorted(self.sync({})["removed"]), sorted(self.WANT))
        self.assertEqual(self.files(), set(mine))
        self.assertFalse((self.home / ".agents/skills/example").exists())     # its own folder, left empty
        self.assertTrue((self.home / ".agents/skills/other").is_dir())

    def test_a_persons_own_file_is_kept(self):
        own = self.home / ".claude/commands/hello.md"
        own.parent.mkdir(parents=True)
        own.write_text("my own /hello\n")
        self.assertEqual(self.sync(self.WANT)["kept"], [".claude/commands/hello.md"])
        self.sync({})
        self.assertEqual(own.read_text(), "my own /hello\n")

    def test_a_link_is_not_followed(self):
        target = self.home / "elsewhere.md"
        target.write_text(f"{self.MARK}\n")
        link = self.home / ".claude/commands/hello.md"
        link.parent.mkdir(parents=True)
        link.symlink_to(target)
        self.assertIn(".claude/commands/hello.md", self.sync(self.WANT)["kept"])
        self.sync({})
        self.assertTrue(link.is_symlink())
        self.assertEqual(target.read_text(), f"{self.MARK}\n")

    def test_paths_outside_home_are_ignored(self):
        r = ag.u_sync_marked(str(self.home), {"../x.md": "tinyguy:example", "/tmp/x.md": "tinyguy:example"},
                             ["../y.md"], [self.MARK], [])
        self.assertEqual(r, {"written": [], "removed": [], "kept": []})
        for marks in ([], [""], ["short"], "tinyguy:example", ["tinyguy:example\nx"]):
            with self.subTest(marks), self.assertRaises(ValueError):
                ag.u_sync_marked(str(self.home), {}, [], marks, [])

    def test_the_marker_is_a_whole_line(self):
        """A file of the person's that mentions the marker inside a line isn't ours."""
        own = self.home / ".claude/commands/hello.md"
        own.parent.mkdir(parents=True)
        own.write_text("my notes: Tiny Guy writes tinyguy:example in its files\n")
        self.assertEqual(self.sync(self.WANT)["kept"], [".claude/commands/hello.md"])
        self.sync({})
        self.assertTrue(own.is_file())
        own.write_text("mine\ntinyguy:example   \n")               # the whole line (trailing spaces aside)
        self.assertEqual(self.sync({})["removed"], [".claude/commands/hello.md"])


class HelperCase(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.addCleanup(self.d.cleanup)
        root = Path(self.d.name)
        self.conf = root / "config.toml"
        self.text = '# This machine\ndomain = "example.com"\n\n[dns]\nprovider = "digitalocean"\n'
        self.conf.write_text(self.text)
        self.reg_path = root / "users.json"
        reg = usr.Registry.load(self.reg_path)
        reg.users.append(usr.User(login="pat@example.com", unix="pat", role="member", status="active"))
        reg.save()
        files = {"config": self.conf, "env": root / "dns.env", "legacy": root / "do.env",
                 "state": root / "dns-apply.json", "mail_env": root / "mail.env", "agents_state": root / "agents.json",
                 "agents_versions": root / "agents-versions.json"}
        self.lists_dir = root / "lists"
        self.h = provision.Helper(load_config=lambda: cfg.load(self.conf), registry_path=self.reg_path,
                                  dry_run=True, dns_files=files, lists_dir=self.lists_dir)
        p = mock.patch.object(provision, "audit")
        self.audit = p.start()
        self.addCleanup(p.stop)

    def give(self, unix: str, *names: str) -> None:
        """<unix>'s list: a copy of acme/<name> for each name."""
        lists.save(lists.PersonalList(unix, tuple(cfg.Project(n, f"acme/{n}", n) for n in names)), self.lists_dir)


class AgentsOpsTests(HelperCase):
    SET = {"claude": True, "codex": False, "grok": True, "agy": True}

    def test_admins_only(self):
        for who in (MEMBER, {"actor": "", "role": "admin"}, {"actor": "x@example.com", "role": "invited"}):
            for op in ("agents_set", "agents_get"):
                with self.subTest(who=who, op=op), self.assertRaises(provision.Refused):
                    self.h.handle({"op": op, **who, **self.SET})
        self.assertEqual(self.conf.read_text(), self.text)

    def test_validation(self):
        for bad in ({**self.SET, "agy": "yes"}, {**self.SET, "grok": None}, {**self.SET, "codex": 1}):
            with self.subTest(bad), self.assertRaises(provision.Refused):
                self.h.handle({"op": "agents_set", **ADMIN, **bad})
        self.assertEqual(self.conf.read_text(), self.text)
        self.audit.assert_not_called()

    def test_writes_the_table_and_keeps_a_copy(self):
        r = self.h.handle({"op": "agents_set", **ADMIN, **self.SET})
        self.assertEqual(r, {"ok": True, **self.SET, "auto_update": False, "changed": True})
        self.assertEqual(self.conf.read_text(), self.text + "\n[agents]\ncodex = false\ngrok = true\nagy = true\n"
                                                           "auto_update = false\n")
        self.assertEqual(cfg.load(self.conf).agents.as_dict(), {**self.SET, "auto_update": False})
        bak = self.conf.with_name("config.toml.bak")
        self.assertEqual(bak.read_text(), self.text)
        self.assertEqual(stat.S_IMODE(bak.stat().st_mode), 0o600)
        self.assertIn("agents set claude=true codex=false grok=true agy=true auto_update=false", " ".join(
            " ".join(map(str, c.args)) for c in self.audit.call_args_list))
        g = self.h.handle({"op": "agents_get", **ADMIN})
        self.assertEqual([(a["id"], a["on"]) for a in g["agents"]],
                         [("claude", True), ("codex", False), ("grok", True), ("agy", True)])
        self.assertNotIn("messaging", g)

    def test_refused_while_a_job_runs(self):
        agentjob.write_state({"running": True}, Path(self.d.name) / "agents.json")
        with self.assertRaises(provision.Refused):
            self.h.handle({"op": "agents_set", **ADMIN, **self.SET})

    def test_the_earlier_name_is_shown_until_renamed(self):
        """The Agents tab and `render check` say the config still uses gemini (read as agy)."""
        self.conf.write_text(self.text + "\n[agents]\ngemini = true\n")
        g = self.h.handle({"op": "agents_get", **ADMIN})
        self.assertEqual(g["legacy_keys"], ["gemini"])
        self.assertTrue(next(a for a in g["agents"] if a["id"] == "agy")["on"])
        r = subprocess.run([sys.executable, "-m", "tinyguy.render", "check"], capture_output=True, text=True, timeout=30,
                           env={**os.environ, "PYTHONPATH": str(ROOT / "lib"), "TINYGUY_CONFIG": str(self.conf)})
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("note: [agents] still uses gemini", r.stdout)
        # Save writes the table in this release's names
        self.h.handle({"op": "agents_set", **ADMIN, "codex": False, "grok": False, "agy": True})
        self.assertNotIn("gemini", self.conf.read_text())
        self.assertEqual(self.h.handle({"op": "agents_get", **ADMIN})["legacy_keys"], [])

    def test_status_and_session(self):
        self.conf.write_text(self.text + '\n[agents]\ncodex = true\n')
        self.give("pat", "web")
        r = self.h.handle({"op": "agents_status", "login": "pat@example.com"})
        self.assertEqual([a["id"] for a in r["agents"]], ["claude", "codex"])
        with self.assertRaises(provision.Refused):
            self.h.handle({"op": "agents_status", "login": "nobody@example.com"})
        self.assertEqual(self.h.handle({"op": "agents_session", "login": "pat@example.com", "name": "web"})["session"],
                         "claude-web")

    def test_status_says_what_is_installed(self):
        """Each agent installed for them or not (per-person ones: their program under ~, checked
        as them; Codex CLI: npm's program), and whether the agents job is running."""
        self.conf.write_text(self.text + "\n[agents]\ncodex = true\ngrok = true\nagy = true\n")
        r = self.h.handle({"op": "agents_status", "login": "pat@example.com"})   # dry run: all installed
        self.assertIs(r["installing"], False)
        self.assertEqual({a["id"]: a["installed"] for a in r["agents"]},
                         {"claude": True, "codex": True, "grok": True, "agy": True})
        self.h.dry_run = False
        home = Path(self.d.name) / "home"
        prefix = Path(self.d.name) / "npm"
        (prefix / "bin").mkdir(parents=True)
        asked = []

        def run_as(unix, fn, *args, timeout=0):
            asked.append((unix, fn, args))
            if fn is provision.u_kinds:
                return ["file", "", ""]   # claude there; grok and agy not yet
            return {"claude": True}

        with mock.patch.object(provision, "run_as", run_as), \
             mock.patch.object(provision.Helper, "_home", staticmethod(lambda u: home)), \
             mock.patch.object(ag, "NPM_PREFIX", prefix), \
             mock.patch.object(agentjob, "running", lambda path=None: True):
            r = self.h.handle({"op": "agents_status", "login": "pat@example.com"})
            self.assertIs(r["installing"], True)
            self.assertEqual({a["id"]: (a["installed"], a["signed_in"]) for a in r["agents"]},
                             {"claude": (True, True), "codex": (False, False), "grok": (False, False),
                              "agy": (False, False)})
            kinds = next(a for u, fn, a in asked if fn is provision.u_kinds)
            self.assertEqual(kinds, ([str(home / ".local/bin/claude"), str(home / ".grok/bin/grok"),
                                      str(home / ".local/bin/agy")],))
            self.assertTrue(all(u == "pat" for u, _, _ in asked))
            (prefix / "bin" / "codex").write_text("")
            r = self.h.handle({"op": "agents_status", "login": "pat@example.com"})
            self.assertTrue(next(a for a in r["agents"] if a["id"] == "codex")["installed"])
        for name in ("nope", "../web", ""):
            with self.subTest(name), self.assertRaises(provision.Refused):
                self.h.handle({"op": "agents_session", "login": "pat@example.com", "name": name})
        with self.assertRaises(provision.Refused):         # the pause switch is the messaging plugin's
            self.h.handle({"op": "agents_pause", "login": "pat@example.com", "name": "web", "paused": True})


class AgentJobTests(HelperCase):
    def test_runs_for_each_person(self):
        state = Path(self.d.name) / "job.json"
        with mock.patch.object(ag, "machine", side_effect=lambda c, say=print: say("ok Codex CLI (off)") or 0), \
                mock.patch.object(provision, "account_exists", return_value=True):
            st = agentjob.run(self.h, cfg.load(self.conf), state)
        said = st["output"]
        self.assertFalse(st["running"])
        self.assertEqual(st["error"], "")
        self.assertIn("pat@example.com: Grok Build removed", said)
        self.assertIn("pat@example.com: agy removed", said)
        self.assertIn("pat@example.com: plugin files: 0 plugin(s)", said)
        self.assertEqual(json.loads(state.read_text())["output"], said)

    def test_a_failure_is_reported(self):
        state = Path(self.d.name) / "job.json"
        with mock.patch.object(ag, "machine", return_value=0), \
                mock.patch.object(provision, "account_exists", return_value=True), \
                mock.patch.object(self.h, "ensure_person_agents", side_effect=provision.AsUserError("\x1b[31mboom\x1b[0m")):
            st = agentjob.run(self.h, cfg.load(self.conf), state)
        self.assertIn("1 step(s)", st["error"])
        self.assertIn("pat@example.com: NOT OK: boom", st["output"])
        self.assertNotIn("\x1b", st["output"])


# ------------------------------------------------------------------ versions and updates
class FakeResponse(io.BytesIO):
    def __enter__(self):
        return self

    def __exit__(self, *a):
        return False


class VersionTests(unittest.TestCase):
    def test_order(self):
        for a, b in (("1.0.10", "1.0.9"), ("0.73.0", "0.72.0"), ("1.0.0", "1.0.0-beta.2"),
                     ("1.0.0-beta.10", "1.0.0-beta.9"), ("1.0.0-beta", "1.0.0-alpha"), ("2.0.0", "nonsense")):
            with self.subTest((a, b)):
                self.assertTrue(ag.newer(a, b))
                self.assertFalse(ag.newer(b, a))
        self.assertFalse(ag.newer("1.2.3", "1.2.3"))

    def test_wanted_is_the_newer_of_pin_and_choice(self):
        for i in ("codex", "agy"):
            g = ag.AGENTS[i]
            with self.subTest(i):
                self.assertEqual(ag.wanted(g, config()), g.version)                               # nothing chosen
                self.assertEqual(ag.wanted(g, config(f'\n[agents]\n{i}_version = "99.0.0"\n')), "99.0.0")
                self.assertEqual(ag.wanted(g, config(f'\n[agents]\n{i}_version = "0.0.1"\n')), g.version)   # pin newer
        self.assertEqual(ag.wanted(ag.AGENTS["claude"], config()), "")

    def test_machine_installs_the_wanted_version(self):
        with tempfile.TemporaryDirectory() as d:
            prefix = Path(d)
            f = prefix / "lib" / "node_modules" / "@openai/codex" / "package.json"
            f.parent.mkdir(parents=True)
            f.write_text(json.dumps({"version": ag.AGENTS["codex"].version}))
            c = config('\n[agents]\ncodex = true\ncodex_version = "99.1.0"\n')
            self.assertEqual({a.id: x for a, x in ag.machine_plan(c, prefix)}, {"codex": "install"})
        self.assertEqual(ag.npm_args(ag.AGENTS["codex"], "install", Path("/usr/local"), "0.200.0")[-1],
                         "@openai/codex@0.200.0")
        for bad in ("latest", "1.2.3 --registry=http://x", "1.2"):
            with self.subTest(bad), self.assertRaises(ValueError):
                ag.npm_args(ag.AGENTS["codex"], "install", Path("/usr/local"), bad)
            with self.subTest(bad), self.assertRaises(ValueError):
                ag.grok_install_script(bad)

    def test_find_version(self):
        self.assertEqual(ag.find_version("2.0.14 (Claude Code)\n"), "2.0.14")
        self.assertEqual(ag.find_version("grok 1.0.104-beta.1 (abc)"), "1.0.104-beta.1")
        self.assertEqual(ag.find_version("command not found"), "")

    def test_fetch_latest(self):
        seen = []

        def opener(bodies):
            def op(req, timeout=0):
                seen.append(req.full_url)
                body = bodies.pop(0)
                if isinstance(body, Exception):
                    raise body
                return FakeResponse(body)
            return op
        # Antigravity CLI: the release manifest its installer reads (JSON)
        manifest = b'{"version": "1.5.25", "url": "https://storage.googleapis.com/x.tar.gz", "sha512": "ab"}'
        self.assertEqual(ag.fetch_latest(ag.AGENTS["agy"], opener([manifest])), "1.5.25")
        self.assertEqual(seen[-1], ag.AGY_MANIFEST)
        self.assertTrue(ag.AGY_MANIFEST.endswith("/manifests/linux_amd64.json"))
        self.assertEqual(ag.fetch_latest(ag.AGENTS["codex"], opener([b'{"version": "0.175.0"}'])), "0.175.0")
        self.assertEqual(seen[-1], "https://registry.npmjs.org/@openai/codex/latest")
        self.assertEqual(ag.fetch_latest(ag.AGENTS["claude"], opener([b"2.1.0\n"])), "2.1.0")
        self.assertEqual(seen[-1], "https://downloads.claude.ai/claude-code-releases/latest")
        # Grok Build: the installer's channel file, then its fallback host
        self.assertEqual(ag.fetch_latest(ag.AGENTS["grok"], opener([OSError("down"), b"1.0.120\r\n"])), "1.0.120")
        self.assertEqual(seen[-2:], ["https://x.ai/cli/stable",
                                     "https://storage.googleapis.com/grok-build-public-artifacts/cli/stable"])
        for body in (b"<html>", b'{"version": "1.2.3; x"}', b"not json"):
            with self.subTest(body), self.assertRaises(ValueError):
                ag.fetch_latest(ag.AGENTS["codex"], opener([body]))

    def test_check_versions(self):
        class H:
            def agents_people_versions(self, c):
                return {"pat@example.com": {"claude": "2.0.1", "grok": "1.0.100", "agy": "1.5.25"},
                        "al@example.com": {"claude": "2.0.3", "grok": "", "agy": "1.5.26"}}
        latest = {"claude": "2.1.0", "agy": "99.0.0", "codex": "0.0.1", "grok": "1.0.200"}

        def fetch(a):
            if a.id == "codex":
                raise ValueError("registry down")
            return latest[a.id]
        with tempfile.TemporaryDirectory() as d:
            path, prefix = Path(d) / "v.json", Path(d) / "npm"
            c = config("\n[agents]\nagy = true\ncodex = true\ngrok = true\n")
            st = ag.check_versions(H(), c, fetch=fetch, path=path, prefix=prefix)
            self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o644)
            self.assertEqual(json.loads(path.read_text()), st)
        a = st["agents"]
        self.assertEqual(a["claude"]["people"], {"al@example.com": "2.0.3", "pat@example.com": "2.0.1"})
        self.assertFalse(a["claude"]["update"])                                     # it updates itself
        self.assertEqual(a["agy"]["people"], {"al@example.com": "1.5.26", "pat@example.com": "1.5.25"})
        self.assertEqual((a["agy"]["installed"], a["agy"]["latest"], a["agy"]["update"]),
                         ("1.5.25", "99.0.0", True))
        self.assertEqual((a["codex"]["error"], a["codex"]["update"]), ("registry down", False))
        self.assertEqual((a["grok"]["installed"], a["grok"]["update"]), ("1.0.100", True))
        self.assertEqual(ag.updates_available(st), ["grok", "agy"])
        st = ag.check_versions(H(), config(), fetch=fetch, path=Path(tempfile.mkdtemp()) / "v.json")
        self.assertEqual(ag.updates_available(st), [])                              # turned off: no updates
        self.assertEqual(st["agents"]["grok"]["people"], {})


class UpdateSettingsTests(unittest.TestCase):
    """Each agent's own update check, turned off in the person's files and removed exactly."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.addCleanup(self.d.cleanup)
        self.home = Path(self.d.name)

    def f(self, rel):
        return self.home / rel

    def sync(self, on):
        return ag.u_update_settings(str(self.home), on)

    def test_new_files_written_and_removed(self):
        r = self.sync(["codex", "grok", "agy"])
        self.assertEqual(sorted(r["written"]), [".codex/config.toml", ".grok/config.toml"])
        toml = __import__("tomllib")
        self.assertIs(toml.loads(self.f(".codex/config.toml").read_text())["check_for_update_on_startup"], False)
        self.assertIs(toml.loads(self.f(".grok/config.toml").read_text())["cli"]["auto_update"], False)
        self.assertEqual(stat.S_IMODE(self.f(".grok/config.toml").stat().st_mode), 0o600)
        self.assertFalse(self.f(".gemini").exists())                  # Antigravity CLI's is in its environment
        self.assertEqual(self.sync(["codex", "grok", "agy"]), {"written": [], "removed": [], "kept": []})
        r = self.sync([])
        self.assertEqual(sorted(r["removed"]), [".codex/config.toml", ".grok/config.toml"])
        self.assertEqual(self.f(".codex/config.toml").read_text().strip(), "")
        self.assertEqual(self.f(".grok/config.toml").read_text().strip(), "")

    def test_merged_into_their_files(self):
        codex = '# mine\nmodel = "gpt-5"\n\n# servers\n[mcp_servers.x]\ncommand = "x"\n'
        grok = 'api_key = "xai-secret"\n\n[cli]\nchannel = "stable"\n\n[ui]\ntheme = "dark"\n'
        for rel, text in ((".codex/config.toml", codex), (".grok/config.toml", grok)):
            self.f(rel).parent.mkdir(parents=True, exist_ok=True)
            self.f(rel).write_text(text)
        self.sync(["codex", "grok"])
        toml = __import__("tomllib")
        c = toml.loads(self.f(".codex/config.toml").read_text())
        self.assertEqual((c["model"], c["check_for_update_on_startup"], c["mcp_servers"]["x"]["command"]), ("gpt-5", False, "x"))
        self.assertTrue(self.f(".codex/config.toml").read_text().startswith("# mine\nmodel"))
        g = toml.loads(self.f(".grok/config.toml").read_text())
        self.assertEqual((g["api_key"], g["cli"], g["ui"]), ("xai-secret", {"channel": "stable", "auto_update": False},
                                                             {"theme": "dark"}))
        self.sync([])                                         # turned off: their files as they were
        self.assertEqual(self.f(".codex/config.toml").read_text(), codex)
        self.assertEqual(self.f(".grok/config.toml").read_text(), grok)

    def test_their_own_values_stay(self):
        self.f(".codex").mkdir()
        self.f(".codex/config.toml").write_text("check_for_update_on_startup = true\n")
        r = self.sync(["codex"])
        self.assertIn(".codex/config.toml", r["kept"])
        self.assertEqual(self.f(".codex/config.toml").read_text(), "check_for_update_on_startup = true\n")
        self.sync([])
        self.assertEqual(self.f(".codex/config.toml").read_text(), "check_for_update_on_startup = true\n")

    def test_their_keys_under_our_table_keep_it(self):
        self.sync(["grok"])
        p = self.f(".grok/config.toml")
        p.write_text(p.read_text() + 'channel = "alpha"\n')
        self.sync([])
        self.assertEqual(__import__("tomllib").loads(p.read_text()), {"cli": {"channel": "alpha"}})
        self.assertNotIn("tinyguy", p.read_text())

    def test_broken_files_and_links_are_left(self):
        self.f(".codex").mkdir()
        self.f(".codex/config.toml").write_text("this is = = not toml\n")
        self.f(".grok").mkdir()
        target = self.home / "elsewhere.toml"
        target.write_text("")
        self.f(".grok/config.toml").symlink_to(target)
        r = self.sync(["codex", "grok"])
        self.assertEqual(sorted(r["kept"]), [".codex/config.toml", ".grok/config.toml"])
        self.assertEqual(target.read_text(), "")
        self.assertEqual(self.f(".codex/config.toml").read_text(), "this is = = not toml\n")

    def test_written_as_the_person(self):
        h = provision.Helper(load_config=lambda: config("\n[agents]\ncodex = true\n"), dry_run=False)
        u = usr.User(login="pat@example.com", unix="pat", role="member", status="active")
        calls = []

        def fake_run_as(unix, fn, *args, timeout=0):
            calls.append((unix, fn.__name__, args))
            return {"written": [".codex/config.toml"], "removed": [], "kept": []}
        with mock.patch.object(provision, "run_as", side_effect=fake_run_as), \
                mock.patch.object(provision.Helper, "_home", return_value=Path("/home/pat")):
            self.assertIn("turned off in ~/.codex/config.toml", h.sync_update_settings(u, h.config()))
        self.assertEqual(calls, [("pat", "u_update_settings", ("/home/pat", ["codex"]))])


class AgentsUpdateOpsTests(HelperCase):
    def setUp(self):
        super().setUp()
        self.conf.write_text(self.text + "\n[agents]\nagy = true\ncodex = false\ngrok = true\n")
        self.h.fetch_latest = lambda a: {"agy": "99.0.0", "codex": "99.1.0", "grok": "99.2.0"}[a.id]

    def update(self, **kw):
        return self.h.handle({"op": "agents_update", **ADMIN, **kw})

    def test_admins_only(self):
        before = self.conf.read_text()
        for who in (MEMBER, {"actor": "", "role": "admin"}):
            for op in ("agents_update", "agents_check"):
                with self.subTest(who=who, op=op), self.assertRaises(provision.Refused):
                    self.h.handle({"op": op, **who, "agent": "grok"})
        self.assertEqual(self.conf.read_text(), before)

    def test_validation(self):
        before = self.conf.read_text()
        for kw in ({"agent": "claude"}, {"agent": "codex"}, {"agent": "nope"}, {"agent": "gemini"}, {"version": "1.2.3"},
                   {"agent": "grok", "version": "latest"}, {"agent": "grok", "version": "1.2.3 x"},
                   {"agent": "grok", "version": "0.0.1"}, {"agent": ["grok"]}, {"agent": "grok", "version": 3},
                   {"agent": "agy", "version": "99.5.0"}):     # its installer takes no version
            with self.subTest(kw), self.assertRaises(provision.Refused):
                self.update(**kw)
        self.assertEqual(self.conf.read_text(), before)
        self.audit.assert_not_called()

    def test_one_agent_a_given_version(self):
        r = self.update(agent="grok", version="99.5.0")
        self.assertEqual(r["versions"], {"grok": "99.5.0"})
        a = cfg.load(self.conf).agents
        self.assertEqual((a.grok_version, a.agy_version, a.agy, a.grok), ("99.5.0", "", True, True))
        r = self.update(agent="agy")                                    # the newest: allowed
        self.assertEqual(r["versions"], {"agy": "99.0.0"})
        self.assertTrue(self.conf.with_name("config.toml.bak").is_file())
        self.assertIn("agents update", " ".join(" ".join(map(str, c.args)) for c in self.audit.call_args_list))

    def test_all_turned_on_agents_at_their_newest(self):
        r = self.update()
        self.assertEqual(r["versions"], {"grok": "99.2.0", "agy": "99.0.0"})
        self.assertEqual(cfg.load(self.conf).agents.versions(),
                         {"codex_version": "", "grok_version": "99.2.0", "agy_version": "99.0.0"})
        # Save keeps the chosen versions, and auto_update when the request leaves it out
        self.h.handle({"op": "agents_set", **ADMIN, "agy": True, "codex": True, "grok": True,
                       "auto_update": True})
        self.h.handle({"op": "agents_set", **ADMIN, "agy": True, "codex": True, "grok": True})
        a = cfg.load(self.conf).agents
        self.assertEqual((a.agy_version, a.grok_version, a.auto_update, a.codex), ("99.0.0", "99.2.0", True, True))

    def test_newest_older_than_the_pin_is_skipped(self):
        self.h.fetch_latest = lambda a: "0.0.1"
        r = self.update()
        self.assertEqual(r["versions"], {})
        self.assertEqual(len(r["notes"]), 2)

    def test_refused_while_a_job_runs(self):
        agentjob.write_state({"running": True}, Path(self.d.name) / "agents.json")
        with self.assertRaises(provision.Refused):
            self.update(agent="grok")

    def test_get_shows_versions(self):
        ag.write_versions({"checked": 1, "agents": {"agy": {"latest": "99.0.0", "update": True}}},
                          self.h.agents_versions)
        g = self.h.handle({"op": "agents_get", **ADMIN})
        self.assertEqual(g["versions"]["agents"]["agy"]["latest"], "99.0.0")
        self.assertFalse(g["auto_update"])
        agy = next(a for a in g["agents"] if a["id"] == "agy")
        self.assertEqual((agy["wanted"], agy["exact"], agy["install"]), (ag.AGENTS["agy"].version, False, "person"))
        self.assertEqual((agy["label"], agy["full_label"]), ("agy", "agy (Antigravity CLI)"))
        self.assertIn("AGY_CLI_DISABLE_AUTO_UPDATE", agy["own_update_setting"])
        self.assertNotIn("gemini", [a["id"] for a in g["agents"]])

    def test_auto_update(self):
        st = {"agents": {"agy": {"latest": "99.0.0", "update": True}, "grok": {"latest": "99.2.0", "update": True},
                         "codex": {"latest": "1.2.3; x", "update": True}}}
        with mock.patch.object(agentjob, "run", return_value={"error": "", "installed": {}}) as run:
            self.h.auto_update_agents(st, say=lambda t: None)
        run.assert_called_once()
        self.assertEqual(run.call_args.kwargs["kind"], "auto")
        self.assertEqual(cfg.load(self.conf).agents.versions(),
                         {"codex_version": "", "grok_version": "99.2.0", "agy_version": "99.0.0"})
        with mock.patch.object(agentjob, "run") as run:
            self.assertIsNone(self.h.auto_update_agents({"agents": {}}, say=lambda t: None))
        run.assert_not_called()


class DailyTests(HelperCase):
    def test_daily_installs_only_with_auto_update(self):
        st = {"agents": {"agy": {"latest": "99.0.0", "update": True}}}
        for auto, calls in ((False, 0), (True, 1)):
            self.conf.write_text(self.text + f"\n[agents]\nagy = true\nauto_update = {str(auto).lower()}\n")
            with self.subTest(auto=auto), mock.patch.object(ag, "check_versions", return_value=st), \
                    mock.patch.object(self.h, "auto_update_agents", return_value=None) as upd:
                agentjob.daily(self.h, cfg.load(self.conf), say=lambda t: None)
                self.assertEqual(upd.call_count, calls)

    def test_upgrade_auto_runs_the_agents_step_after_the_upgrade(self):
        from tinyguy import upgrade as up
        order = []
        with mock.patch.object(up, "check", side_effect=lambda: order.append("check") or {"available": [1]}), \
                mock.patch.object(up, "settings", return_value={"auto": True, "channel": "release"}), \
                mock.patch.object(up, "run", side_effect=lambda: order.append("run") or (_ for _ in ()).throw(
                    up.UpgradeError("failed"))), \
                mock.patch.object(up.subprocess, "run", side_effect=lambda cmd, **kw: order.append(cmd[1:]) or
                                  subprocess.CompletedProcess(cmd, 0, "agents: up to date\n")), \
                mock.patch("sys.stderr", io.StringIO()), mock.patch("sys.stdout", io.StringIO()):
            self.assertEqual(up.main(["auto"]), 1)
        self.assertEqual(order, ["check", "run", ["-m", "tinyguy.agentjob", "daily"], ["-m", "tinyguy.pluginjob", "daily"]])

    def test_job_records_what_it_installed(self):
        self.conf.write_text(self.text + '\n[agents]\ngrok = true\ngrok_version = "99.2.0"\n')
        with mock.patch.object(ag, "machine", return_value=0), \
                mock.patch.object(provision, "account_exists", return_value=True):
            st = agentjob.run(self.h, cfg.load(self.conf), Path(self.d.name) / "job.json", kind="update")
        self.assertEqual((st["kind"], st["installed"]), ("update", {"grok": "99.2.0"}))
        self.assertIn("pat@example.com: Grok Build 99.2.0 ready", st["output"])
        self.assertIn("pat@example.com: agents' own update checks: turned off for grok", st["output"])


class AgentButtonsTests(unittest.TestCase):
    """The dashboard's agent buttons (app.js agentButtons), run in node with a small DOM stand-in."""

    STUB = r"""
const made = [];
function el(tag, props = {}, ...kids) {
  const n = { tag, props, kids: kids.filter((k) => k != null), on: {}, append(...k) { this.kids.push(...k); },
              addEventListener(ev, fn) { this.on[ev] = fn; } };
  made.push(n);
  return n;
}
const calls = [];
function openSignin(id) { calls.push(["signin", id]); }
function openAgent(name, label, id) { calls.push(["agent", name, id]); }
let agentsInfo = { agents: [{ id: "claude", label: "Claude Code" }, { id: "agy", label: "agy" },
                            { id: "codex", label: "Codex CLI" }, { id: "grok", label: "Grok Build" }] };
let agentSignedIn = { claude: true, agy: false };
let agentInstalled = { claude: true, agy: true };
let agentsInstalling = false;
function openCardPanel(p, name, label, b) { calls.push(["panel", p.plugin, name]); }
let pluginPanels = [];
"""
    RUN = r"""
const box = agentButtons("web", "web");
const out = box.kids.map((b) => ({ cls: b.props.class, title: b.props.title, aria: b.props["aria-label"],
                                   mark: b.kids[0].props.text, icon: b.kids[0].innerHTML || "" }));
box.kids[0].on.click(); box.kids[1].on.click();
console.log(JSON.stringify({ label: box.props["aria-label"], out, calls }));
"""

    def test_one_button_per_turned_on_agent(self):
        node = shutil.which("node")
        if not node:
            self.skipTest("node isn't installed")
        src = (ROOT / "dashboard" / "static" / "app.js").read_text()
        m = re.search(r"^const AGENT_ICON = .*?^}\n", src, re.M | re.S)
        self.assertIsNotNone(m, "agentButtons in app.js")
        r = subprocess.run([node, "-e", self.STUB + m[0] + self.RUN], capture_output=True, text=True, timeout=30)
        self.assertEqual(r.returncode, 0, r.stderr)
        got = json.loads(r.stdout)
        self.assertEqual(got["label"], "Agents in web")
        self.assertEqual([b["mark"] for b in got["out"]], ["", "", "", ""])     # each shows its logo
        for b in got["out"]:
            self.assertTrue(b["icon"].startswith("<svg") and 'aria-hidden="true"' in b["icon"], b)
        self.assertEqual(len({b["icon"] for b in got["out"]}), 4)                 # a different one each
        self.assertEqual(got["out"][0]["title"], "Claude Code in web")
        self.assertEqual(got["out"][0]["aria"], got["out"][0]["title"])
        self.assertEqual(got["out"][1]["title"], "agy in web (not signed in: opens its sign-in)")
        self.assertIn("signed-out", got["out"][1]["cls"])
        self.assertNotIn("signed-out", got["out"][2]["cls"])          # not known: no mark
        self.assertEqual(got["calls"], [["agent", "web", "claude"], ["signin", "agy"]])

    def test_a_card_panel_gets_a_button(self):
        """A turned-on plugin's card panel: a button after the agents' buttons, opening the panel."""
        node = shutil.which("node")
        if not node:
            self.skipTest("node isn't installed")
        src = (ROOT / "dashboard" / "static" / "app.js").read_text()
        m = re.search(r"^const AGENT_ICON = .*?^}\n", src, re.M | re.S)
        panels = ('pluginPanels = [{ plugin: "notes", name: "Notes", label: "Notes", location: "card" },'
                  ' { plugin: "messaging", name: "Agent messaging", label: "Messages", location: "agent-terminal" }];\n')
        run = ('const box = agentButtons("web", "web"); const b = box.kids[4]; b.on.click();'
               'console.log(JSON.stringify({ n: box.kids.length, text: b.props.text, title: b.props.title, calls }));')
        r = subprocess.run([node, "-e", self.STUB + panels + m[0] + run], capture_output=True, text=True, timeout=30)
        self.assertEqual(r.returncode, 0, r.stderr)
        got = json.loads(r.stdout)
        self.assertEqual((got["n"], got["text"], got["calls"]), (5, "Notes", [["panel", "notes", "web"]]))
        self.assertEqual(got["title"], "Notes for web (the Notes plugin)")

    def test_an_agent_being_installed(self):
        """An agent not installed for you: its button says so and does nothing; while the agents
        job runs it is marked busy (its border turns)."""
        node = shutil.which("node")
        if not node:
            self.skipTest("node isn't installed")
        src = (ROOT / "dashboard" / "static" / "app.js").read_text()
        m = re.search(r"^const AGENT_ICON = .*?^}\n", src, re.M | re.S)
        run = ('const box = agentButtons("web", "web"); box.kids[1].on.click(); box.kids[3].on.click();'
               'console.log(JSON.stringify({ out: box.kids.map((b) => [b.props.class, b.props.title, b.props["aria-disabled"]]), calls }));')
        for busy, title in ((True, "agy: being installed for you"),
                            (False, "agy: not installed for you (an admin's Save on Settings → Agents installs it)")):
            with self.subTest(busy=busy):
                state = f"agentInstalled = {{ agy: false }}; agentsInstalling = {str(busy).lower()};\n"
                r = subprocess.run([node, "-e", self.STUB + state + m[0] + run], capture_output=True, text=True, timeout=30)
                self.assertEqual(r.returncode, 0, r.stderr)
                got = json.loads(r.stdout)
                cls, t, disabled = got["out"][1]
                self.assertEqual((t, disabled), (title, "true"))
                self.assertIn("installing", cls)
                self.assertNotIn("signed-out", cls)
                self.assertEqual("busy" in cls.split(), busy)
                self.assertIsNone(got["out"][0][2])
                self.assertEqual(got["calls"], [["agent", "web", "grok"]])   # agy's click: nothing


if __name__ == "__main__":
    unittest.main()


class ClaudeSwitchTests(unittest.TestCase):
    def test_on_by_default_and_off(self):
        self.assertTrue(cfg.parse_agents(None).on("claude"))
        self.assertTrue(cfg.parse_agents({}).on("claude"))
        a = cfg.parse_agents({"claude": False})
        self.assertFalse(a.on("claude"))
        self.assertEqual([x.id for x in ag.turned_on(type("C", (), {"agents": a})())], [])

    def test_written_only_when_off(self):
        """A release from before the key refuses it: true (the default) isn't written."""
        self.assertNotIn("claude", cfg.agents_toml(cfg.AgentsConfig()))
        self.assertIn("claude = false\n", cfg.agents_toml(cfg.AgentsConfig(claude=False)))
