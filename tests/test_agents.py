"""Coding agents: the [agents] table, the registry, the Agents tab's helper operations, the
messaging files (written and removed as the person), and tg-tell / tg-ask / tg-reply /
tg-read.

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
from tinyguy import provision  # noqa: E402
from tinyguy import tell  # noqa: E402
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
        self.assertEqual(a.as_dict(), {"gemini": False, "codex": False, "grok": False, "messaging": False,
                                       "auto_update": False})
        self.assertEqual(a.versions(), {"gemini_version": "", "codex_version": "", "grok_version": ""})
        self.assertTrue(a.on("claude"))
        self.assertFalse(a.on("gemini") or a.on("messaging") or a.on("nope"))

    def test_parsed(self):
        a = config("\n[agents]\ngemini = true\ngrok = true\nmessaging = true\n").agents
        self.assertEqual(a.as_dict(), {"gemini": True, "codex": False, "grok": True, "messaging": True,
                                       "auto_update": False})
        self.assertEqual([x.id for x in ag.turned_on(config("\n[agents]\ngrok = true\ncodex = true\n"))],
                         ["claude", "codex", "grok"])

    def test_versions_and_auto_update(self):
        a = config('\n[agents]\ngemini = true\nauto_update = true\ngemini_version = "0.73.0"\n'
                   'grok_version = "1.2.3-beta.1"\n').agents
        self.assertTrue(a.auto_update)
        self.assertEqual((a.version("gemini"), a.version("codex"), a.version("grok"), a.version("claude")),
                         ("0.73.0", "", "1.2.3-beta.1", ""))
        text = cfg.agents_toml(a)
        self.assertIn('gemini_version = "0.73.0"\n', text)
        self.assertNotIn("codex_version", text)
        self.assertEqual(cfg.parse_agents(__import__("tomllib").loads(text)), a)

    def test_errors(self):
        for body in ('claude = true\n', 'copilot = true\n', 'gemini = "yes"\n', 'gemini = 1\n', 'messaging = "true"\n',
                     'auto_update = "yes"\n', 'gemini_version = 1\n', 'gemini_version = "latest"\n',
                     'codex_version = "1.2"\n', 'grok_version = "1.2.3; rm -rf ~"\n', 'grok_version = "1.2.3 "\n',
                     'gemini_version = "1.2.3+build"\n', 'claude_version = "1.2.3"\n', 'gemini_version = ""\n'):
            with self.subTest(body), self.assertRaises(cfg.ConfigError):
                config("\n[agents]\n" + body)
        with self.assertRaises(cfg.ConfigError):
            cfg.parse_agents(["gemini"])

    def test_table_written_back(self):
        want = cfg.AgentsConfig(gemini=True, messaging=True)
        text = cfg.replace_table(BASE.split("\n\n[[project]]")[0] + "\n", "agents", cfg.agents_toml(want))
        self.assertIn("[agents]\ngemini = true\ncodex = false\ngrok = false\nmessaging = true\n", text)
        self.assertEqual(cfg.parse_agents(__import__("tomllib").loads(text)["agents"]), want)

    def test_template_loads(self):
        self.assertFalse(cfg.load(ROOT / "config" / "TEMPLATE.toml.example").agents.messaging)


class RegistryTests(unittest.TestCase):
    def test_entries(self):
        self.assertEqual(ag.ORDER, ("claude", "gemini", "codex", "grok"))
        for a in ag.AGENTS.values():
            with self.subTest(a.id):
                self.assertRegex(a.id, ag.ID_RE)
                self.assertTrue(a.label and a.command and a.signin and a.needs and a.creds and a.instructions)
                self.assertIn(a.install, ("machine", "person"))
                if a.install == "machine":
                    self.assertRegex(a.version, r"^\d+\.\d+\.\d+$")         # pinned to one release
                    self.assertTrue(a.package.startswith("@"))
                self.assertEqual(a.remote_control, a.id == "claude")
                self.assertEqual(a.untested, a.id != "claude")
        self.assertRegex(ag.AGENTS["grok"].version, r"^\d+\.\d+\.\d+$")
        self.assertIn("bash -s " + ag.AGENTS["grok"].version, ag.grok_install_script(ag.AGENTS["grok"].version))

    def test_npm_commands(self):
        g = ag.AGENTS["gemini"]
        self.assertEqual(ag.npm_args(g, "install", Path("/usr/local")),
                         ["npm", "install", "--global", "--prefix", "/usr/local", "--no-fund", "--no-audit",
                          f"@google/gemini-cli@{g.version}"])
        self.assertEqual(ag.npm_args(g, "remove", Path("/usr/local"))[:2], ["npm", "uninstall"])

    def test_machine_plan(self):
        with tempfile.TemporaryDirectory() as d:
            prefix = Path(d)
            c = config("\n[agents]\ngemini = true\n")
            self.assertEqual({a.id: x for a, x in ag.machine_plan(c, prefix)}, {"gemini": "install", "codex": ""})
            for a, v in (("gemini", ag.AGENTS["gemini"].version), ("codex", "0.1.0")):
                f = prefix / "lib" / "node_modules" / ag.AGENTS[a].package / "package.json"
                f.parent.mkdir(parents=True)
                f.write_text(json.dumps({"version": v}))
            self.assertEqual({a.id: x for a, x in ag.machine_plan(c, prefix)}, {"gemini": "", "codex": "remove"})
            c = config("\n[agents]\ngemini = true\ncodex = true\n")
            self.assertEqual({a.id: x for a, x in ag.machine_plan(c, prefix)}, {"gemini": "", "codex": "install"})

    def test_signin_shell_is_fixed_text(self):
        for a in ag.AGENTS.values():
            sh = ag.signin_shell(a)
            self.assertIn(a.signin, sh)
            self.assertTrue(sh.endswith("exec bash -l"))
        self.assertIn("export NO_BROWSER=true;", ag.signin_shell(ag.AGENTS["gemini"]))

    def test_cli_refuses_agents_turned_off(self):
        out = io.StringIO()
        with mock.patch.object(cfg, "load", return_value=config()), mock.patch("sys.stdout", out):
            self.assertEqual(ag.main(["command", "gemini"]), 4)
            self.assertEqual(ag.main(["command", "nope"]), 3)
            self.assertEqual(ag.main(["command", "claude"]), 0)
        self.assertIn("System settings → Agents", out.getvalue())


class SignedInTests(unittest.TestCase):
    def test_files_and_keys(self):
        with tempfile.TemporaryDirectory() as home:
            ids = list(ag.ORDER)
            self.assertEqual(ag.u_signed_in(home, ids), {i: False for i in ids})
            (Path(home) / ".codex").mkdir()
            (Path(home) / ".codex" / "auth.json").write_text("{}")
            (Path(home) / ".gemini").mkdir()
            (Path(home) / ".gemini" / ".env").write_text("# GEMINI_API_KEY=\nOTHER=1\n")
            self.assertEqual(ag.u_signed_in(home, ids), {"claude": False, "gemini": False, "codex": True, "grok": False})
            (Path(home) / ".gemini" / ".env").write_text("export GEMINI_API_KEY=abc\n")
            self.assertTrue(ag.u_signed_in(home, ["gemini"])["gemini"])


class MessagingFilesTests(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.addCleanup(self.d.cleanup)
        self.home = Path(self.d.name)

    def sync(self, ids, messaging=True):
        return ag.u_sync_files(str(self.home), ag.messaging_files(ids, messaging), list(ag.ALL_FILES))

    def files(self) -> set[str]:
        return {str(p.relative_to(self.home)) for p in self.home.rglob("*") if p.is_file()}

    def test_off_means_none(self):
        self.assertEqual(ag.messaging_files(list(ag.ORDER), False), {})

    def test_each_agent_gets_its_files(self):
        want = ag.messaging_files(["claude", "gemini", "codex", "grok"], True)
        self.assertEqual(set(want), set(ag.ALL_FILES))
        for path, text in want.items():
            with self.subTest(path):
                self.assertIn(ag.MARK, text)
                self.assertIn("tg-ask" if "/ask" in path else "tg-tell", text)
                self.assertIn("claude, gemini, codex, grok", text)
                self.assertFalse(path.startswith(("/", "projects")))
        self.assertIn("$ARGUMENTS", want[".claude/commands/tell.md"])
        self.assertIn("$ARGUMENTS", want[".claude/commands/ask.md"])
        self.assertIn("allowed-tools: Bash(tg-ask:*)", want[".claude/commands/ask.md"])
        for toml in (".gemini/commands/tell.toml", ".gemini/commands/ask.toml"):
            self.assertIn("{{args}}", want[toml])
            __import__("tomllib").loads(want[toml])                             # valid TOML
        self.assertTrue(want[".grok/skills/ask/SKILL.md"].startswith("---\nname: ask\n"))
        for f in (".claude/commands/tell.md", ".gemini/commands/tell.toml", ".grok/skills/tell/SKILL.md"):
            self.assertIn("needs no answer", want[f])
        for f in (".claude/commands/ask.md", ".codex/prompts/ask.md", ".grok/skills/ask/SKILL.md"):
            self.assertIn("tg-ask <agent> '<question>'", want[f])
            self.assertIn("[answer from <agent>]", want[f])
        skill = want[ag.SHARED_SKILL]
        for words in ("[from <agent>", "tg-ask", "tg-tell", "tg-reply <id> '<answer>'", "tg-reply <id> - <<'EOF'",
                      "Don't send messages unless"):
            self.assertIn(words, skill)
        self.assertIn('"[from <agent>"', skill.split("\n")[2])                  # in the description line
        self.assertTrue(want[f".claude/skills/{ag.SKILL}/SKILL.md"].startswith(f"---\nname: {ag.SKILL}\ndescription: "))
        self.assertEqual(set(ag.messaging_files(["claude"], True)), set(ag.FILES["claude"]))

    def test_install_and_remove_leave_other_files(self):
        mine = {".claude/skills/mine/SKILL.md": "my skill", ".claude/commands/deploy.md": "deploy",
                ".gemini/commands/other.toml": "x = 1", ".agents/skills/other/SKILL.md": "theirs",
                ".claude/CLAUDE.md": "# my notes\n", ".codex/prompts/fix.md": "fix"}
        for rel, text in mine.items():
            (self.home / rel).parent.mkdir(parents=True, exist_ok=True)
            (self.home / rel).write_text(text)
        r = self.sync(["claude", "gemini", "codex", "grok"])
        self.assertEqual(sorted(r["written"]), sorted(ag.ALL_FILES))
        self.assertEqual(self.files(), set(mine) | set(ag.ALL_FILES))
        self.assertEqual(self.sync(["claude", "gemini", "codex", "grok"]), {"written": [], "removed": [], "kept": []})
        # Grok and Codex off: their own files go; the shared skill stays for Gemini.
        r = self.sync(["claude", "gemini"])
        self.assertEqual(sorted(r["removed"]), [".codex/prompts/ask.md", ".codex/prompts/tell.md",
                                                ".grok/skills/ask/SKILL.md", ".grok/skills/tell/SKILL.md"])
        self.assertTrue((self.home / ag.SHARED_SKILL).is_file())
        self.assertFalse((self.home / ".grok" / "skills" / "tell").exists())
        self.assertFalse((self.home / ".grok" / "skills" / "ask").exists())
        # Messaging off: every file of ours goes, nothing else.
        r = self.sync(["claude", "gemini"], messaging=False)
        self.assertEqual(self.files(), set(mine))
        for rel, text in mine.items():
            self.assertEqual((self.home / rel).read_text(), text)
        self.assertTrue((self.home / ".claude" / "skills" / "mine").is_dir())
        self.assertFalse((self.home / ".claude" / "skills" / ag.SKILL).exists())

    def test_a_persons_own_file_is_kept(self):
        own = self.home / ".claude" / "commands" / "tell.md"
        own.parent.mkdir(parents=True)
        own.write_text("my own /tell\n")
        r = self.sync(["claude"])
        self.assertEqual(r["kept"], [".claude/commands/tell.md"])
        self.assertEqual(own.read_text(), "my own /tell\n")
        self.sync(["claude"], messaging=False)
        self.assertEqual(own.read_text(), "my own /tell\n")

    def test_a_link_is_not_followed(self):
        target = self.home / "elsewhere.md"
        target.write_text(f"{ag.MARK}\n")
        link = self.home / ".codex" / "prompts" / "tell.md"
        link.parent.mkdir(parents=True)
        link.symlink_to(target)
        r = self.sync(["codex"])
        self.assertIn(".codex/prompts/tell.md", r["kept"])
        self.sync(["codex"], messaging=False)
        self.assertTrue(link.is_symlink())
        self.assertEqual(target.read_text(), f"{ag.MARK}\n")

    def test_written_as_the_person(self):
        """The helper writes them through run_as, as the person, in their home folder."""
        calls = []

        def fake_run_as(unix, fn, *args, timeout=120):
            calls.append((unix, fn.__name__, args[0]))
            return {"written": [], "removed": [], "kept": []}
        h = provision.Helper(load_config=lambda: config("\n[agents]\nmessaging = true\n"))
        u = usr.User(login="pat@example.com", unix="pat", role="member", status="active")
        with mock.patch.object(provision, "run_as", side_effect=fake_run_as), \
                mock.patch.object(provision.Helper, "_home", return_value=Path("/home/pat")):
            self.assertEqual(h.sync_messaging(u, h.config()), "messaging files: up to date")
        self.assertEqual(calls, [("pat", "u_sync_files", "/home/pat")])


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
        self.h = provision.Helper(load_config=lambda: cfg.load(self.conf), registry_path=self.reg_path,
                                  dry_run=True, dns_files=files)
        p = mock.patch.object(provision, "audit")
        self.audit = p.start()
        self.addCleanup(p.stop)


class AgentsOpsTests(HelperCase):
    SET = {"gemini": True, "codex": False, "grok": True, "messaging": True}

    def test_admins_only(self):
        for who in (MEMBER, {"actor": "", "role": "admin"}, {"actor": "x@example.com", "role": "invited"}):
            for op in ("agents_set", "agents_get"):
                with self.subTest(who=who, op=op), self.assertRaises(provision.Refused):
                    self.h.handle({"op": op, **who, **self.SET})
        self.assertEqual(self.conf.read_text(), self.text)

    def test_validation(self):
        for bad in ({**self.SET, "gemini": "yes"}, {**self.SET, "messaging": None}, {**self.SET, "codex": 1}):
            with self.subTest(bad), self.assertRaises(provision.Refused):
                self.h.handle({"op": "agents_set", **ADMIN, **bad})
        self.assertEqual(self.conf.read_text(), self.text)
        self.audit.assert_not_called()

    def test_writes_the_table_and_keeps_a_copy(self):
        r = self.h.handle({"op": "agents_set", **ADMIN, **self.SET})
        self.assertEqual(r, {"ok": True, **self.SET, "auto_update": False, "changed": True})
        self.assertEqual(self.conf.read_text(), self.text + "\n[agents]\ngemini = true\ncodex = false\ngrok = true\n"
                                                           "messaging = true\nauto_update = false\n")
        self.assertEqual(cfg.load(self.conf).agents.as_dict(), {**self.SET, "auto_update": False})
        bak = self.conf.with_name("config.toml.bak")
        self.assertEqual(bak.read_text(), self.text)
        self.assertEqual(stat.S_IMODE(bak.stat().st_mode), 0o600)
        self.assertIn("agents set gemini=true codex=false grok=true messaging=true", " ".join(
            " ".join(map(str, c.args)) for c in self.audit.call_args_list))
        g = self.h.handle({"op": "agents_get", **ADMIN})
        self.assertEqual([(a["id"], a["on"]) for a in g["agents"]],
                         [("claude", True), ("gemini", True), ("codex", False), ("grok", True)])
        self.assertTrue(g["messaging"])

    def test_refused_while_a_job_runs(self):
        agentjob.write_state({"running": True}, Path(self.d.name) / "agents.json")
        with self.assertRaises(provision.Refused):
            self.h.handle({"op": "agents_set", **ADMIN, **self.SET})

    def test_status_session_and_pause(self):
        self.conf.write_text(self.text + '\n[agents]\ncodex = true\n\n[[project]]\nname = "web"\nrepo = "acme/web"\n')
        r = self.h.handle({"op": "agents_status", "login": "pat@example.com"})
        self.assertEqual([a["id"] for a in r["agents"]], ["claude", "codex"])
        with self.assertRaises(provision.Refused):
            self.h.handle({"op": "agents_status", "login": "nobody@example.com"})
        self.assertEqual(self.h.handle({"op": "agents_session", "login": "pat@example.com", "name": "web"})["session"],
                         "claude-web")
        for name in ("nope", "../web", ""):
            with self.subTest(name), self.assertRaises(provision.Refused):
                self.h.handle({"op": "agents_session", "login": "pat@example.com", "name": name})
        with self.assertRaises(provision.Refused):
            self.h.handle({"op": "agents_pause", "login": "pat@example.com", "name": "web", "paused": "1"})
        self.assertEqual(self.h.handle({"op": "agents_pause", "login": "pat@example.com", "name": "web", "paused": True}),
                         {"ok": True, "paused": True})


class AgentJobTests(HelperCase):
    def test_runs_for_each_person(self):
        state = Path(self.d.name) / "job.json"
        with mock.patch.object(ag, "machine", side_effect=lambda c, say=print: say("ok Gemini CLI (off)") or 0), \
                mock.patch.object(provision, "account_exists", return_value=True):
            st = agentjob.run(self.h, cfg.load(self.conf), state)
        said = st["output"]
        self.assertFalse(st["running"])
        self.assertEqual(st["error"], "")
        self.assertIn("pat@example.com: Grok Build removed", said)
        self.assertIn("pat@example.com: messaging files: 0", said)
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
        g = ag.AGENTS["gemini"]
        self.assertEqual(ag.wanted(g, config()), g.version)                                   # nothing chosen
        self.assertEqual(ag.wanted(g, config('\n[agents]\ngemini_version = "99.0.0"\n')), "99.0.0")
        self.assertEqual(ag.wanted(g, config('\n[agents]\ngemini_version = "0.0.1"\n')), g.version)   # pin newer
        self.assertEqual(ag.wanted(ag.AGENTS["claude"], config()), "")

    def test_machine_installs_the_wanted_version(self):
        with tempfile.TemporaryDirectory() as d:
            prefix = Path(d)
            f = prefix / "lib" / "node_modules" / "@google/gemini-cli" / "package.json"
            f.parent.mkdir(parents=True)
            f.write_text(json.dumps({"version": ag.AGENTS["gemini"].version}))
            c = config('\n[agents]\ngemini = true\ngemini_version = "99.1.0"\n')
            self.assertEqual({a.id: x for a, x in ag.machine_plan(c, prefix)}, {"gemini": "install", "codex": ""})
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
        self.assertEqual(ag.fetch_latest(ag.AGENTS["gemini"], opener([b'{"name": "x", "version": "0.73.0"}'])), "0.73.0")
        self.assertEqual(seen[-1], "https://registry.npmjs.org/@google/gemini-cli/latest")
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
                return {"pat@example.com": {"claude": "2.0.1", "grok": "1.0.100"},
                        "al@example.com": {"claude": "2.0.3", "grok": ""}}
        latest = {"claude": "2.1.0", "gemini": "99.0.0", "codex": "0.0.1", "grok": "1.0.200"}

        def fetch(a):
            if a.id == "codex":
                raise ValueError("registry down")
            return latest[a.id]
        with tempfile.TemporaryDirectory() as d:
            path, prefix = Path(d) / "v.json", Path(d) / "npm"
            c = config("\n[agents]\ngemini = true\ncodex = true\ngrok = true\n")
            st = ag.check_versions(H(), c, fetch=fetch, path=path, prefix=prefix)
            self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o644)
            self.assertEqual(json.loads(path.read_text()), st)
        a = st["agents"]
        self.assertEqual(a["claude"]["people"], {"al@example.com": "2.0.3", "pat@example.com": "2.0.1"})
        self.assertFalse(a["claude"]["update"])                                     # it updates itself
        self.assertEqual((a["gemini"]["installed"], a["gemini"]["latest"], a["gemini"]["update"]), ("", "99.0.0", True))
        self.assertEqual((a["codex"]["error"], a["codex"]["update"]), ("registry down", False))
        self.assertEqual((a["grok"]["installed"], a["grok"]["update"]), ("1.0.100", True))
        self.assertEqual(ag.updates_available(st), ["gemini", "grok"])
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
        r = self.sync(["gemini", "codex", "grok"])
        self.assertEqual(sorted(r["written"]), [".codex/config.toml", ".gemini/settings.json", ".grok/config.toml"])
        toml = __import__("tomllib")
        self.assertIs(toml.loads(self.f(".codex/config.toml").read_text())["check_for_update_on_startup"], False)
        self.assertIs(toml.loads(self.f(".grok/config.toml").read_text())["cli"]["auto_update"], False)
        self.assertEqual(json.loads(self.f(".gemini/settings.json").read_text()),
                         {"general": {"enableAutoUpdate": False, "enableAutoUpdateNotification": False}})
        self.assertEqual(stat.S_IMODE(self.f(".gemini/settings.json").stat().st_mode), 0o600)
        self.assertEqual(self.sync(["gemini", "codex", "grok"]), {"written": [], "removed": [], "kept": []})
        r = self.sync([])
        self.assertEqual(sorted(r["removed"]), [".codex/config.toml", ".gemini/settings.json", ".grok/config.toml"])
        self.assertFalse(self.f(".gemini/settings.json").exists() or self.f(".gemini/tinyguy-update-settings.json").exists())
        self.assertEqual(self.f(".codex/config.toml").read_text().strip(), "")
        self.assertEqual(self.f(".grok/config.toml").read_text().strip(), "")

    def test_merged_into_their_files(self):
        codex = '# mine\nmodel = "gpt-5"\n\n# servers\n[mcp_servers.x]\ncommand = "x"\n'
        grok = 'api_key = "xai-secret"\n\n[cli]\nchannel = "stable"\n\n[ui]\ntheme = "dark"\n'
        gemini = {"theme": "Default", "general": {"vimMode": True}}
        for rel, text in ((".codex/config.toml", codex), (".grok/config.toml", grok),
                          (".gemini/settings.json", json.dumps(gemini))):
            self.f(rel).parent.mkdir(parents=True, exist_ok=True)
            self.f(rel).write_text(text)
        self.sync(["gemini", "codex", "grok"])
        toml = __import__("tomllib")
        c = toml.loads(self.f(".codex/config.toml").read_text())
        self.assertEqual((c["model"], c["check_for_update_on_startup"], c["mcp_servers"]["x"]["command"]), ("gpt-5", False, "x"))
        self.assertTrue(self.f(".codex/config.toml").read_text().startswith("# mine\nmodel"))
        g = toml.loads(self.f(".grok/config.toml").read_text())
        self.assertEqual((g["api_key"], g["cli"], g["ui"]), ("xai-secret", {"channel": "stable", "auto_update": False},
                                                             {"theme": "dark"}))
        s = json.loads(self.f(".gemini/settings.json").read_text())
        self.assertEqual(s, {"theme": "Default", "general": {"vimMode": True, "enableAutoUpdate": False,
                                                             "enableAutoUpdateNotification": False}})
        self.sync([])                                         # turned off: their files as they were
        self.assertEqual(self.f(".codex/config.toml").read_text(), codex)
        self.assertEqual(self.f(".grok/config.toml").read_text(), grok)
        self.assertEqual(json.loads(self.f(".gemini/settings.json").read_text()), gemini)

    def test_their_own_values_stay(self):
        self.f(".codex").mkdir()
        self.f(".codex/config.toml").write_text("check_for_update_on_startup = true\n")
        self.f(".gemini").mkdir()
        self.f(".gemini/settings.json").write_text('{"general": {"enableAutoUpdate": true}}')
        r = self.sync(["gemini", "codex"])
        self.assertIn(".codex/config.toml", r["kept"])
        self.assertEqual(self.f(".codex/config.toml").read_text(), "check_for_update_on_startup = true\n")
        s = json.loads(self.f(".gemini/settings.json").read_text())
        self.assertEqual(s["general"], {"enableAutoUpdate": True, "enableAutoUpdateNotification": False})
        self.sync([])
        self.assertEqual(self.f(".codex/config.toml").read_text(), "check_for_update_on_startup = true\n")
        self.assertEqual(json.loads(self.f(".gemini/settings.json").read_text()), {"general": {"enableAutoUpdate": True}})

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
        self.f(".gemini").mkdir()
        self.f(".gemini/settings.json").write_text("{ // a comment\n}")
        self.f(".grok").mkdir()
        target = self.home / "elsewhere.toml"
        target.write_text("")
        self.f(".grok/config.toml").symlink_to(target)
        r = self.sync(["gemini", "codex", "grok"])
        self.assertEqual(sorted(r["kept"]), [".codex/config.toml", ".gemini/settings.json", ".grok/config.toml"])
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
        self.conf.write_text(self.text + "\n[agents]\ngemini = true\ncodex = false\ngrok = true\nmessaging = true\n")
        self.h.fetch_latest = lambda a: {"gemini": "99.0.0", "codex": "99.1.0", "grok": "99.2.0"}[a.id]

    def update(self, **kw):
        return self.h.handle({"op": "agents_update", **ADMIN, **kw})

    def test_admins_only(self):
        before = self.conf.read_text()
        for who in (MEMBER, {"actor": "", "role": "admin"}):
            for op in ("agents_update", "agents_check"):
                with self.subTest(who=who, op=op), self.assertRaises(provision.Refused):
                    self.h.handle({"op": op, **who, "agent": "gemini"})
        self.assertEqual(self.conf.read_text(), before)

    def test_validation(self):
        before = self.conf.read_text()
        for kw in ({"agent": "claude"}, {"agent": "codex"}, {"agent": "nope"}, {"version": "1.2.3"},
                   {"agent": "gemini", "version": "latest"}, {"agent": "gemini", "version": "1.2.3 x"},
                   {"agent": "gemini", "version": "0.0.1"}, {"agent": ["gemini"]}, {"agent": "gemini", "version": 3}):
            with self.subTest(kw), self.assertRaises(provision.Refused):
                self.update(**kw)
        self.assertEqual(self.conf.read_text(), before)
        self.audit.assert_not_called()

    def test_one_agent_a_given_version(self):
        r = self.update(agent="gemini", version="99.5.0")
        self.assertEqual(r["versions"], {"gemini": "99.5.0"})
        a = cfg.load(self.conf).agents
        self.assertEqual((a.gemini_version, a.grok_version, a.gemini, a.grok, a.messaging), ("99.5.0", "", True, True, True))
        self.assertTrue(self.conf.with_name("config.toml.bak").is_file())
        self.assertIn("agents update", " ".join(" ".join(map(str, c.args)) for c in self.audit.call_args_list))

    def test_all_turned_on_agents_at_their_newest(self):
        r = self.update()
        self.assertEqual(r["versions"], {"gemini": "99.0.0", "grok": "99.2.0"})
        self.assertEqual(cfg.load(self.conf).agents.versions(),
                         {"gemini_version": "99.0.0", "codex_version": "", "grok_version": "99.2.0"})
        # Save keeps the chosen versions, and auto_update when the request leaves it out
        self.h.handle({"op": "agents_set", **ADMIN, "gemini": True, "codex": True, "grok": True, "messaging": False,
                       "auto_update": True})
        self.h.handle({"op": "agents_set", **ADMIN, "gemini": True, "codex": True, "grok": True, "messaging": False})
        a = cfg.load(self.conf).agents
        self.assertEqual((a.gemini_version, a.grok_version, a.auto_update, a.codex), ("99.0.0", "99.2.0", True, True))

    def test_newest_older_than_the_pin_is_skipped(self):
        self.h.fetch_latest = lambda a: "0.0.1"
        r = self.update()
        self.assertEqual(r["versions"], {})
        self.assertEqual(len(r["notes"]), 2)

    def test_refused_while_a_job_runs(self):
        agentjob.write_state({"running": True}, Path(self.d.name) / "agents.json")
        with self.assertRaises(provision.Refused):
            self.update(agent="gemini")

    def test_get_shows_versions(self):
        ag.write_versions({"checked": 1, "agents": {"gemini": {"latest": "99.0.0", "update": True}}},
                          self.h.agents_versions)
        g = self.h.handle({"op": "agents_get", **ADMIN})
        self.assertEqual(g["versions"]["agents"]["gemini"]["latest"], "99.0.0")
        self.assertFalse(g["auto_update"])
        gem = next(a for a in g["agents"] if a["id"] == "gemini")
        self.assertEqual(gem["wanted"], ag.AGENTS["gemini"].version)
        self.assertIn("enableAutoUpdate", gem["own_update_setting"])

    def test_auto_update(self):
        st = {"agents": {"gemini": {"latest": "99.0.0", "update": True}, "grok": {"latest": "99.2.0", "update": True},
                         "codex": {"latest": "1.2.3; x", "update": True}}}
        with mock.patch.object(agentjob, "run", return_value={"error": "", "installed": {}}) as run:
            self.h.auto_update_agents(st, say=lambda t: None)
        run.assert_called_once()
        self.assertEqual(run.call_args.kwargs["kind"], "auto")
        self.assertEqual(cfg.load(self.conf).agents.versions(),
                         {"gemini_version": "99.0.0", "codex_version": "", "grok_version": "99.2.0"})
        with mock.patch.object(agentjob, "run") as run:
            self.assertIsNone(self.h.auto_update_agents({"agents": {}}, say=lambda t: None))
        run.assert_not_called()


class DailyTests(HelperCase):
    def test_daily_installs_only_with_auto_update(self):
        st = {"agents": {"gemini": {"latest": "99.0.0", "update": True}}}
        for auto, calls in ((False, 0), (True, 1)):
            self.conf.write_text(self.text + f"\n[agents]\ngemini = true\nauto_update = {str(auto).lower()}\n")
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
        self.assertEqual(order, ["check", "run", ["-m", "tinyguy.agentjob", "daily"]])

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
let agentsInfo = { agents: [{ id: "claude", label: "Claude Code" }, { id: "gemini", label: "Gemini CLI" },
                            { id: "codex", label: "Codex CLI" }, { id: "grok", label: "Grok Build" }] };
let agentSignedIn = { claude: true, gemini: false };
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
        self.assertEqual(got["out"][1]["title"], "Gemini CLI in web (not signed in: opens its sign-in)")
        self.assertIn("signed-out", got["out"][1]["cls"])
        self.assertNotIn("signed-out", got["out"][2]["cls"])          # not known: no mark
        self.assertEqual(got["calls"], [["agent", "web", "claude"], ["signin", "gemini"]])


# ------------------------------------------------------------------ tg-tell / tg-read
class FakeTmux:
    """tmux for tests: one session, its windows, and the pause option."""

    def __init__(self, session="claude-web", me="claude", windows=("claude", "gemini"), paused=False):
        self.session, self.me, self.windows, self.paused = session, me, list(windows), paused
        self.calls: list[tuple[list[str], str | None]] = []

    def __call__(self, args, stdin=None):
        self.calls.append((args, stdin))
        out, rc = "", 0
        if args[0] == "display-message":
            out = f"{self.session}\t{self.me}\n"
        elif args[0] == "list-windows":
            out = "\n".join(self.windows) + "\n"
        elif args[0] == "show-options":
            out = "1\n" if self.paused else ""
        elif args[0] == "capture-pane":
            out = "".join(f"line {i}\n" for i in range(100))
        return subprocess.CompletedProcess(["tmux", *args], rc, out, "")


ENV = {"TMUX": "/tmp/tmux-1000/default,1,0", "TMUX_PANE": "%3"}
ON = "\n[agents]\ngemini = true\nmessaging = true\n"


class TellTests(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.addCleanup(self.d.cleanup)
        self.folder = Path(self.d.name)
        p = mock.patch.object(tell.time, "sleep")
        p.start()
        self.addCleanup(p.stop)

    def send(self, argv, c=None, env=ENV, t=None, stdin=None):
        t = t or FakeTmux()
        return tell.tell(argv, c or config(ON), env, t, stdin=stdin, folder=self.folder), t

    def test_sends_through_a_buffer(self):
        msg, t = self.send(["gemini", "please", "review", "web/app.py"])
        self.assertEqual(msg, "Sent to gemini.")
        loads = [(a, s) for a, s in t.calls if a[0] == "load-buffer"]
        self.assertEqual(len(loads), 1)
        self.assertEqual(loads[0][1], "[from claude: to answer, run  tg-tell claude '<answer>'] please review web/app.py")
        for args, _ in t.calls:                     # the message never appears in tmux's arguments
            self.assertNotIn("please", " ".join(args))
        paste = next(a for a, _ in t.calls if a[0] == "paste-buffer")
        self.assertEqual(paste[-2:], ["-t", "=claude-web:=gemini"])
        self.assertEqual(t.calls[-1][0], ["send-keys", "-t", "=claude-web:=gemini", "Enter"])

    def test_sender_is_the_window_never_an_argument(self):
        _, t = self.send(["claude", "--from", "codex", "hi"], t=FakeTmux(me="gemini"))
        self.assertEqual(next(s for a, s in t.calls if a[0] == "load-buffer"), "[from gemini: to answer, run  tg-tell gemini '<answer>'] --from codex hi")

    def test_one_line_and_stdin(self):
        _, t = self.send(["gemini"], stdin=io.StringIO("two\nlines\x1b[31m here\n"))
        self.assertEqual(next(s for a, s in t.calls if a[0] == "load-buffer"), tell.tell_envelope("claude", "two lines [31m here"))

    def test_refused_when_off(self):
        with self.assertRaisesRegex(tell.TellError, "System settings → Agents"):
            self.send(["gemini", "hi"], c=config("\n[agents]\ngemini = true\n"))
        with self.assertRaisesRegex(tell.TellError, "System settings → Agents"):
            tell.read(["gemini"], config("\n[agents]\ngemini = true\n"), ENV, FakeTmux())

    def test_refused_outside_an_agent_terminal(self):
        with self.assertRaisesRegex(tell.TellError, "only inside an agent terminal"):
            self.send(["gemini", "hi"], env={})
        with self.assertRaisesRegex(tell.TellError, "isn't a copy's or a group's"):
            self.send(["gemini", "hi"], t=FakeTmux(session="home"))
        with self.assertRaisesRegex(tell.TellError, "isn't an agent's window"):
            self.send(["gemini", "hi"], t=FakeTmux(me="bash"))
        with self.assertRaisesRegex(tell.TellError, "isn't an agent's window"):     # codex is off here
            self.send(["claude", "hi"], t=FakeTmux(me="codex", windows=("claude", "codex")))
        # A group's session counts; a member's own name doesn't.
        self.assertEqual(self.send(["gemini", "hi"], t=FakeTmux(session="claude-shop"))[0], "Sent to gemini.")
        with self.assertRaises(tell.TellError):
            self.send(["gemini", "hi"], t=FakeTmux(session="claude-api"))

    def test_refused_targets(self):
        for argv, why in ((["claude", "hi"], "own window"), (["codex", "hi"], "isn't turned on"),
                          (["copilot", "hi"], "isn't an agent"), (["gemini"], "No message")):
            with self.subTest(argv), self.assertRaisesRegex(tell.TellError, why):
                self.send(argv, stdin=io.StringIO(""))
        with self.assertRaisesRegex(tell.TellError, "isn't running in this terminal"):
            self.send(["gemini", "hi"], t=FakeTmux(windows=("claude",)))

    def test_paused(self):
        with self.assertRaisesRegex(tell.TellError, "paused"):
            self.send(["gemini", "hi"], t=FakeTmux(paused=True))
        self.assertEqual(list(self.folder.iterdir()), [])          # a refused message isn't counted

    def test_rate_limit(self):
        t0 = 1_000_000.0
        tell.take_turn(self.folder, "claude-web", t0)
        with self.assertRaisesRegex(tell.TellError, "every 3 seconds"):
            tell.take_turn(self.folder, "claude-web", t0 + 2)
        tell.take_turn(self.folder, "claude-other", t0 + 1)        # per session
        for i in range(1, 10):
            tell.take_turn(self.folder, "claude-web", t0 + 3 * i)
        with self.assertRaisesRegex(tell.TellError, "10 messages in the last minute"):
            tell.take_turn(self.folder, "claude-web", t0 + 30)
        tell.take_turn(self.folder, "claude-web", t0 + 61)          # the first one is a minute old
        f = next(self.folder.glob("tinyguy-tell-claude-web.json"))
        self.assertEqual(stat.S_IMODE(f.stat().st_mode), 0o600)

    def test_rate_limit_through_tell(self):
        self.send(["gemini", "one"])
        with self.assertRaisesRegex(tell.TellError, "Wait"):
            self.send(["gemini", "two"])

    def test_state_folder(self):
        with tempfile.TemporaryDirectory() as tmp:
            env = {"TINYGUY_TELL_TMP": tmp}
            d = tell.state_dir(env)
            self.assertEqual(d, Path(tmp) / f"tinyguy-tell-{os.getuid()}")
            self.assertEqual(stat.S_IMODE(d.stat().st_mode), 0o700)
            self.assertEqual(tell.state_dir({"XDG_RUNTIME_DIR": tmp}), Path(tmp))
            shutil.rmtree(d)
            d.symlink_to(tmp)                       # a link put there by someone else
            with self.assertRaises(tell.TellError):
                tell.state_dir(env)

    def test_read(self):
        out = tell.read(["gemini", "5"], config(ON), ENV, t := FakeTmux())
        self.assertEqual(out.split("\n"), [f"line {i}" for i in range(95, 100)])
        self.assertIn(["capture-pane", "-p", "-J", "-t", "=claude-web:=gemini", "-S", "-5"], [a for a, _ in t.calls])
        for bad in (["gemini", "0"], ["gemini", "x"], ["gemini", "99999"], []):
            with self.subTest(bad), self.assertRaises(tell.TellError):
                tell.read(bad, config(ON), ENV, FakeTmux())

    def test_command_exit_codes(self):
        err = io.StringIO()
        with mock.patch.object(cfg, "load", return_value=config()), mock.patch("sys.stderr", err):
            self.assertEqual(tell.main(["tell", "gemini", "hi"]), 1)
        self.assertIn("tg-tell: Messaging between agents is off", err.getvalue())


class AskTests(unittest.TestCase):
    """tg-ask and tg-reply with FakeTmux: the asker in one window, the agent asked in another,
    sharing one state folder."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.addCleanup(self.d.cleanup)
        self.folder = Path(self.d.name)
        for name, value in (("PASTE_DELAY", 0), ("MIN_GAP", 0.05)):
            p = mock.patch.object(tell, name, value)
            p.start()
            self.addCleanup(p.stop)

    def asks(self) -> Path:
        return self.folder / tell.ASKS

    def ask(self, argv, t=None, stdin=None):
        t = t or FakeTmux()
        return tell.ask(argv, config(ON), ENV, t, stdin=stdin, folder=self.folder, poll=0.02), t

    def reply(self, argv, t=None, stdin=None, sleep=None):
        t = t or FakeTmux(me="gemini")
        return tell.reply(argv, config(ON), ENV, t, stdin=stdin, folder=self.folder, sleep=sleep), t

    def ask_in_thread(self, argv):
        """Start tg-ask in a thread; returns (the thread, its result list, its FakeTmux, the id)."""
        import threading
        out, t = [], FakeTmux()
        th = threading.Thread(target=lambda: out.append(tell.ask(argv, config(ON), ENV, t, folder=self.folder,
                                                                 poll=0.02)))
        th.start()
        self.addCleanup(th.join, 5)
        for _ in range(200):
            ids = [p.stem for p in self.asks().glob("*.json")] if self.asks().exists() else []
            if ids:
                return th, out, t, ids[0]
            time.sleep(0.01)
        self.fail("tg-ask wrote no record")

    def test_envelopes(self):
        self.assertEqual(tell.tell_envelope("claude", "hi"), "[from claude: to answer, run  tg-tell claude '<answer>'] hi")
        self.assertEqual(tell.ask_envelope("codex", "k3x9a2", "which port?"),
                         "[from codex, ask k3x9a2: answer with  tg-reply k3x9a2 '<answer>'  "
                         "(or  tg-reply k3x9a2 -  with the answer on stdin)] which port?")
        self.assertEqual(tell.late_envelope("gemini", "k3x9a2", "line one\nline two"),
                         "[late answer from gemini to ask k3x9a2] line one line two")
        self.assertEqual(len(tell.late_envelope("gemini", "a", "x" * 5000)), len("[late answer from gemini to ask a] ") + 2000)

    def test_ask_reply_and_receive(self):
        th, out, t, ask_id = self.ask_in_thread(["gemini", "which", "port", "does", "web", "use?"])
        self.assertRegex(ask_id, r"^[a-z0-9]{6}$")
        rec = json.loads((self.asks() / f"{ask_id}.json").read_text())
        self.assertEqual({k: rec[k] for k in ("from", "to", "session")},
                         {"from": "claude", "to": "gemini", "session": "claude-web"})
        self.assertAlmostEqual(rec["deadline"] - rec["created"], tell.DEFAULT_WAIT)
        self.assertEqual(stat.S_IMODE((self.asks() / f"{ask_id}.json").stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(self.asks().stat().st_mode), 0o700)
        for _ in range(200):                                # the paste comes after the record
            if any(a[0] == "send-keys" for a, _ in t.calls):
                break
            time.sleep(0.01)
        line = next(s for a, s in t.calls if a[0] == "load-buffer")
        self.assertEqual(line, tell.ask_envelope("claude", ask_id, "which port does web use?"))
        for args, _ in t.calls:
            self.assertNotIn("port", " ".join(args))
        msg, rt = self.reply([ask_id, "8080,", "from", "docker/.env"])
        self.assertIn("was waiting", msg)
        self.assertFalse([a for a, _ in rt.calls if a[0] in ("load-buffer", "paste-buffer")])   # nothing typed
        th.join(5)
        self.assertEqual(out, [("[answer from gemini]\n8080, from docker/.env", 0)])
        self.assertEqual([p.name for p in self.asks().iterdir() if p.name != ".lock"], [])

    def test_timeout_then_a_late_reply(self):
        msg, t = self.ask(["gemini", "--wait", "1", "still", "there?"])
        self.assertEqual(msg[1], 3)
        ask_id = re.search(r"ask ([a-z0-9]+)", msg[0])[1]
        self.assertIn("hasn't answered", msg[0])
        self.assertIn(f"[late answer from gemini to ask {ask_id}]", msg[0])
        self.assertTrue(json.loads((self.asks() / f"{ask_id}.json").read_text())["expired"])
        out, rt = self.reply([ask_id, "yes,\nhere"])
        self.assertIn("typed into its window", out)
        self.assertEqual(next(s for a, s in rt.calls if a[0] == "load-buffer"),
                         f"[late answer from gemini to ask {ask_id}] yes, here")
        self.assertEqual(next(a for a, _ in rt.calls if a[0] == "paste-buffer")[-2:], ["-t", "=claude-web:=claude"])
        self.assertFalse((self.asks() / f"{ask_id}.json").exists())
        with self.assertRaisesRegex(tell.TellError, "no ask"):
            self.reply([ask_id, "again"])

    def test_interrupted_is_a_timeout(self):
        def sleep(seconds):
            if seconds == 0.02:                     # the wait for the answer: Ctrl-C
                raise KeyboardInterrupt
        with mock.patch.object(tell.time, "sleep", side_effect=sleep):
            (out, code), _ = self.ask(["gemini", "hi"])
        self.assertEqual(code, 3)
        self.assertIn("hasn't answered", out)

    def test_an_asker_that_is_gone_gets_a_late_answer(self):
        a = tell.Asks(self.folder)
        ask_id = a.create({"from": "claude", "to": "gemini", "session": "claude-web", "created": time.time(),
                           "deadline": time.time() + 600, "pid": 2 ** 22 + 12345, "expired": False})
        out, rt = self.reply([ask_id, "done"])
        self.assertIn("typed into its window", out)

    def test_refused_replies(self):
        a = tell.Asks(self.folder)
        rec = {"from": "claude", "to": "gemini", "session": "claude-web", "created": time.time(),
               "deadline": time.time() + 600, "pid": os.getpid(), "expired": False}
        ask_id = a.create(rec)
        for argv, t, why in (([ask_id, "hi"], FakeTmux(me="claude"), "no ask"),      # meant for gemini
                             (["zzzzzz", "hi"], None, "no ask"),                     # unknown
                             (["../x", "hi"], None, "isn't an ask id"),
                             ([ask_id], None, "usage"),
                             ([ask_id, "hi"], FakeTmux(me="gemini", session="claude-shop"), "no ask"),
                             ([ask_id, "hi"], FakeTmux(me="gemini", paused=True), "paused")):
            with self.subTest(argv=argv, why=why), self.assertRaisesRegex(tell.TellError, why):
                self.reply(argv, t=t)
        with self.assertRaisesRegex(tell.TellError, "System settings → Agents"):
            tell.reply([ask_id, "hi"], config("\n[agents]\ngemini = true\n"), ENV, FakeTmux(me="gemini"),
                       folder=self.folder)
        self.assertFalse(a.answer(ask_id).exists())
        self.reply([ask_id, "one"])
        with self.assertRaisesRegex(tell.TellError, "already answered"):
            self.reply([ask_id, "two"])

    def test_stdin_answer_and_the_cap(self):
        a = tell.Asks(self.folder)
        rec = {"from": "claude", "to": "gemini", "session": "claude-web", "created": time.time(),
               "deadline": time.time() + 600, "pid": os.getpid(), "expired": False}
        ask_id = a.create(rec)
        out, _ = self.reply([ask_id, "-"], stdin=io.StringIO("line one\n  'quoted' line\x1b[0m\n"))
        self.assertNotIn("KB", out)
        self.assertEqual(a.answer(ask_id).read_text(), "line one\n  'quoted' line [0m")
        self.assertEqual(stat.S_IMODE(a.answer(ask_id).stat().st_mode), 0o600)
        ask_id = a.create(rec)
        out, _ = self.reply([ask_id, "-"], stdin=io.StringIO("é" * 40000))
        self.assertIn("longer than 64 KB", out)
        got = a.answer(ask_id).read_bytes()
        self.assertLessEqual(len(got), 64 * 1024)
        self.assertEqual(got.decode(), "é" * 32768)
        with self.assertRaisesRegex(tell.TellError, "No answer"):
            self.reply([a.create(rec), "-"], stdin=io.StringIO("\n"))

    def test_reply_rate_limit(self):
        t0 = 1_000_000.0
        slept = []
        with mock.patch.object(tell, "MIN_GAP", 3):
            tell.take_turn(self.folder, "claude-web", t0)
            tell.take_turn(self.folder, "claude-web", t0 + 1, queue=True, sleep=slept.append)   # waits its turn
            self.assertEqual(slept, [2.0])
            with self.assertRaisesRegex(tell.TellError, "every 3 seconds"):                     # tg-tell doesn't
                tell.take_turn(self.folder, "claude-web", t0 + 4)
            for i in range(2, 10):
                tell.take_turn(self.folder, "claude-web", t0 + 3 * i)
            with self.assertRaisesRegex(tell.TellError, "10 messages"):                         # the minute's limit
                tell.take_turn(self.folder, "claude-web", t0 + 30, queue=True, sleep=slept.append)

    def test_reply_waits_for_its_turn(self):
        a = tell.Asks(self.folder)
        ask_id = a.create({"from": "claude", "to": "gemini", "session": "claude-web", "created": time.time(),
                           "deadline": time.time() + 600, "pid": os.getpid(), "expired": False})
        tell.take_turn(self.folder, "claude-web")
        slept = []
        with mock.patch.object(tell, "MIN_GAP", 0.3):
            self.reply([ask_id, "ok"], sleep=lambda s: (slept.append(s), time.sleep(s)))
        self.assertTrue(slept and 0 < slept[0] <= 0.3)
        self.assertEqual(a.answer(ask_id).read_text(), "ok")

    def test_ask_refusals(self):
        for argv, t, why in ((["gemini", "--wait", "0", "hi"], None, "--wait"),
                             (["gemini", "--wait", "1801", "hi"], None, "--wait"),
                             (["gemini", "--wait=x", "hi"], None, "--wait"),
                             (["claude", "hi"], None, "own window"),
                             (["gemini", "hi"], FakeTmux(paused=True), "paused")):
            with self.subTest(argv), self.assertRaisesRegex(tell.TellError, why):
                self.ask(argv, t=t)
        with self.assertRaisesRegex(tell.TellError, "only inside an agent terminal"):
            tell.ask(["gemini", "hi"], config(ON), {}, FakeTmux(), folder=self.folder)
        tell.take_turn(self.folder, "claude-web")
        with mock.patch.object(tell, "MIN_GAP", 3), self.assertRaisesRegex(tell.TellError, "Wait"):
            self.ask(["gemini", "hi"])
        self.assertEqual(list(self.asks().glob("*.json")), [])

    def test_old_asks_are_removed(self):
        a = tell.Asks(self.folder)
        old = a.create({"from": "claude", "to": "gemini", "session": "claude-web"})
        a.write(a.answer(old), "x")
        day_ago = time.time() - tell.ASK_TTL - 10
        for p in (a.record(old), a.answer(old)):
            os.utime(p, (day_ago, day_ago))
        new = a.create({"from": "claude", "to": "gemini", "session": "claude-web", "created": time.time(),
                        "deadline": time.time() + 600, "pid": os.getpid(), "expired": False})
        self.reply([new, "ok"])
        self.assertFalse(a.record(old).exists() or a.answer(old).exists())
        self.assertTrue(a.record(new).exists())

    def test_command_exit_codes(self):
        err = io.StringIO()
        with mock.patch.object(cfg, "load", return_value=config()), mock.patch("sys.stderr", err):
            self.assertEqual(tell.main(["ask", "gemini", "hi"]), 1)
            self.assertEqual(tell.main(["reply", "abc123", "hi"]), 1)
        self.assertIn("tg-ask: Messaging between agents is off", err.getvalue())
        self.assertIn("tg-reply: Messaging between agents is off", err.getvalue())


@unittest.skipUnless(shutil.which("tmux"), "tmux isn't installed here")
class AgentWindowTmuxTests(unittest.TestCase):
    """bin/agent-window and tg-tell with a real tmux server (a private socket)."""

    def test_windows_and_messages(self):
        with tempfile.TemporaryDirectory() as d:
            env = {**os.environ, "TMUX_TMPDIR": d}
            env.pop("TMUX", None)
            run = lambda *a: subprocess.run(["tmux", *a], env=env, capture_output=True, text=True)  # noqa: E731
            run("new-session", "-d", "-s", "claude-web", "-n", "claude", "cat")
            run("new-window", "-d", "-t", "=claude-web:", "-n", "gemini", "cat")
            self.addCleanup(run, "kill-server")
            pane = run("display-message", "-p", "-t", "=claude-web:=claude", "#{pane_id}").stdout.strip()
            sock = run("display-message", "-p", "#{socket_path}").stdout.strip()

            def t(args, stdin=None):
                return subprocess.run(["tmux", *args], input=stdin, env=env, capture_output=True, text=True)
            msg = tell.tell(["gemini", "hello", "there"], config(ON), {"TMUX": f"{sock},1,0", "TMUX_PANE": pane}, t,
                            folder=Path(d))
            self.assertEqual(msg, "Sent to gemini.")
            time.sleep(0.3)
            self.assertIn(tell.tell_envelope("claude", "hello there"), tell.read(["gemini"], config(ON),
                                                                 {"TMUX": f"{sock},1,0", "TMUX_PANE": pane}, t))


    def test_ask_and_reply_end_to_end(self):
        """Window claude runs tg-ask; window gemini runs a shell loop that reads each line
        typed into it, takes the ask id from it and answers with tg-reply."""
        with tempfile.TemporaryDirectory() as d:
            conf = Path(d) / "config.toml"
            conf.write_text(BASE + ON)
            env = {**os.environ, "TMUX_TMPDIR": d, "TINYGUY_CONFIG": str(conf), "TINYGUY_TELL_TMP": d,
                   "PYTHONPATH": str(ROOT / "lib")}
            for k in ("TMUX", "TMUX_PANE", "XDG_RUNTIME_DIR"):
                env.pop(k, None)
            run = lambda *a: subprocess.run(["tmux", *a], env=env, capture_output=True, text=True)  # noqa: E731
            out = Path(d) / "out"
            loop = ("while IFS= read -r line; do "
                    "id=$(printf '%s\\n' \"$line\" | sed -n 's/^\\[from claude, ask \\([a-z0-9]*\\):.*/\\1/p'); "
                    f"[ -n \"$id\" ] && {ROOT}/bin/tg-reply \"$id\" 'forty-two'; done")
            run("new-session", "-d", "-s", "claude-web", "-n", "gemini", "bash", "--norc", "-c", loop)
            self.addCleanup(run, "kill-server")
            time.sleep(0.3)
            run("new-window", "-d", "-t", "=claude-web:", "-n", "claude", "bash", "--norc", "-c",
                f"{ROOT}/bin/tg-ask gemini --wait 20 'what is six times seven?' > {out} 2>&1; "
                f"echo \"exit $?\" >> {out}; sleep 30")
            deadline = time.time() + 15
            while time.time() < deadline and "exit" not in (out.read_text() if out.exists() else ""):
                time.sleep(0.1)
            self.assertEqual(out.read_text(), "[answer from gemini]\nforty-two\nexit 0\n")
            self.assertEqual([p.name for p in (Path(d) / f"tinyguy-tell-{os.getuid()}" / tell.ASKS).iterdir()
                              if p.name != ".lock"], [])

if __name__ == "__main__":
    unittest.main()
