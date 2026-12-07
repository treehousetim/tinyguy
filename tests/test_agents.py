"""Coding agents: the [agents] table, the registry, the Agents tab's helper operations, the
messaging files (written and removed as the person), and tg-tell / tg-read.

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
os.environ.setdefault("TINYGUY_CONFIG", str(ROOT / "config" / "TEMPLATE.toml.example"))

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
        self.assertEqual(a.as_dict(), {"gemini": False, "codex": False, "grok": False, "messaging": False})
        self.assertTrue(a.on("claude"))
        self.assertFalse(a.on("gemini") or a.on("messaging") or a.on("nope"))

    def test_parsed(self):
        a = config("\n[agents]\ngemini = true\ngrok = true\nmessaging = true\n").agents
        self.assertEqual(a.as_dict(), {"gemini": True, "codex": False, "grok": True, "messaging": True})
        self.assertEqual([x.id for x in ag.turned_on(config("\n[agents]\ngrok = true\ncodex = true\n"))],
                         ["claude", "codex", "grok"])

    def test_errors(self):
        for body in ('claude = true\n', 'copilot = true\n', 'gemini = "yes"\n', 'gemini = 1\n', 'messaging = "true"\n'):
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
                self.assertIn("tg-tell", text)
                self.assertIn("claude, gemini, codex, grok", text)
                self.assertFalse(path.startswith(("/", "projects")))
        self.assertIn("$ARGUMENTS", want[".claude/commands/tell.md"])
        self.assertIn("{{args}}", want[".gemini/commands/tell.toml"])
        __import__("tomllib").loads(want[".gemini/commands/tell.toml"])         # valid TOML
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
        self.assertEqual(sorted(r["removed"]), [".codex/prompts/tell.md", ".grok/skills/tell/SKILL.md"])
        self.assertTrue((self.home / ag.SHARED_SKILL).is_file())
        self.assertFalse((self.home / ".grok" / "skills" / "tell").exists())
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
                 "state": root / "dns-apply.json", "mail_env": root / "mail.env", "agents_state": root / "agents.json"}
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
        self.assertEqual(r, {"ok": True, **self.SET, "changed": True})
        self.assertEqual(self.conf.read_text(), self.text + "\n[agents]\ngemini = true\ncodex = false\ngrok = true\n"
                                                           "messaging = true\n")
        self.assertEqual(cfg.load(self.conf).agents.as_dict(), self.SET)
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
        self.assertEqual(loads[0][1], "[from claude] please review web/app.py")
        for args, _ in t.calls:                     # the message never appears in tmux's arguments
            self.assertNotIn("please", " ".join(args))
        paste = next(a for a, _ in t.calls if a[0] == "paste-buffer")
        self.assertEqual(paste[-2:], ["-t", "=claude-web:=gemini"])
        self.assertEqual(t.calls[-1][0], ["send-keys", "-t", "=claude-web:=gemini", "Enter"])

    def test_sender_is_the_window_never_an_argument(self):
        _, t = self.send(["claude", "--from", "codex", "hi"], t=FakeTmux(me="gemini"))
        self.assertEqual(next(s for a, s in t.calls if a[0] == "load-buffer"), "[from gemini] --from codex hi")

    def test_one_line_and_stdin(self):
        _, t = self.send(["gemini"], stdin=io.StringIO("two\nlines\x1b[31m here\n"))
        self.assertEqual(next(s for a, s in t.calls if a[0] == "load-buffer"), "[from claude] two lines [31m here")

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
            self.assertIn("[from claude] hello there", tell.read(["gemini"], config(ON),
                                                                 {"TMUX": f"{sock},1,0", "TMUX_PANE": pane}, t))


if __name__ == "__main__":
    unittest.main()
