"""Migration 0002 (Gemini CLI out, Antigravity CLI in its place), migration 0001 with a
config that still has gemini, and the agents job an upgrade asks for (agentjob.request,
start_pending).

Run: python3 -m unittest discover -s tests
"""
import importlib.util
import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401

from tinyguy import agentjob  # noqa: E402
from tinyguy import agents as ag  # noqa: E402
from tinyguy import config as cfg  # noqa: E402
from tinyguy import pluginapply as pa  # noqa: E402
from tinyguy import plugins as pl  # noqa: E402
from tinyguy import provision  # noqa: E402
from tinyguy import users as usr  # noqa: E402


def load(name: str):
    spec = importlib.util.spec_from_file_location(name.split("-")[0], ROOT / "migrations" / f"{name}.py")
    m = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(m)
    return m


class Case(unittest.TestCase):
    def setUp(self):
        self.d = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.d, True)
        self.conf = self.d / "config.toml"
        self.state = self.d / "plugins.json"
        self.pending = self.d / "agents-apply.pending"
        self.npm = self.d / "npm"
        self.home = self.d / "home" / "pat"
        self.home.mkdir(parents=True)
        for target, attr, value in ((cfg, "MACHINE_CONFIG", self.conf), (pl, "STATE", self.state),
                                    (agentjob, "PENDING", self.pending), (ag, "NPM_PREFIX", self.npm)):
            p = mock.patch.object(target, attr, value)
            p.start()
            self.addCleanup(p.stop)
        reg = usr.Registry.load(self.d / "users.json")
        reg.users.append(usr.User(login="pat@example.com", unix="pat", role="member", status="active"))
        reg.save()
        p = mock.patch.object(usr.Registry, "load", classmethod(lambda cls, path=None: reg))
        p.start()
        self.addCleanup(p.stop)


class Migration0002Tests(Case):
    def setUp(self):
        super().setUp()
        self.m = load("0002-gemini-to-agy")
        self.npm_calls = []

    def as_user(self, unix, args, **kw):
        """as_user, run here as this account (the script is the migration's fixed text)."""
        self.assertEqual(unix, "pat")
        r = subprocess.run(args, capture_output=True, text=True, timeout=30)
        return r

    def run_as(self, unix, fn, *args, timeout=0):
        return fn(*args)

    def fake_npm(self, cmd, **kw):
        self.npm_calls.append(cmd)
        shutil.rmtree(self.npm / "lib" / "node_modules" / "@google" / "gemini-cli", True)
        return subprocess.CompletedProcess(cmd, 0, "", "")

    def run_it(self):
        logged = []
        with mock.patch.object(provision, "account_exists", return_value=True), \
                mock.patch.object(provision.Helper, "_home", staticmethod(lambda u: self.home)), \
                mock.patch.object(provision, "as_user", side_effect=self.as_user), \
                mock.patch.object(provision, "run_as", side_effect=self.run_as), \
                mock.patch("shutil.which", return_value="/usr/bin/npm"), \
                mock.patch("subprocess.run", side_effect=lambda cmd, **kw: self.fake_npm(cmd, **kw) if cmd[0] == "npm"
                           else self.real_run(cmd, **kw)):
            note = self.m._work({"repo": ROOT, "log": logged.append})
        return note, logged

    real_run = staticmethod(subprocess.run)

    def gemini_home(self):
        """What earlier releases left in pat's ~/.gemini: Tiny Guy's update settings and record,
        a plugin's TOML command, and pat's own files."""
        g = self.home / ".gemini"
        (g / "commands").mkdir(parents=True)
        (g / "settings.json").write_text(json.dumps({"theme": "Default", "general": {
            "vimMode": True, "enableAutoUpdate": False, "enableAutoUpdateNotification": False}}, indent=2))
        os.chmod(g / "settings.json", 0o640)
        (g / "tinyguy-update-settings.json").write_text(json.dumps(
            {"set": ["enableAutoUpdate", "enableAutoUpdateNotification"], "created_general": False, "created_file": False}))
        (g / "commands" / "tell.toml").write_text(f"# {pa._note('messaging')}\ndescription = \"x\"\nprompt = \"y\"\n")
        (g / "commands" / "mine.toml").write_text('prompt = "my own"\n')
        (g / "oauth_creds.json").write_text("{}")
        (g / "GEMINI.md").write_text("my notes\n")
        st = pl.empty_state()
        st["agent_paths"]["messaging"] = [".claude/commands/tell.md", ".gemini/commands/tell.toml"]
        pl.write_state(st, self.state)
        f = self.npm / "lib" / "node_modules" / "@google" / "gemini-cli" / "package.json"
        f.parent.mkdir(parents=True)
        f.write_text('{"version": "0.72.0"}')

    def test_gemini_on(self):
        text = ('# mine\ndomain = "example.com"\n\n[agents]\n# which agents\ngemini = true\ncodex = true\n'
                'gemini_version = "0.73.0"\ngrok_version = "1.0.110"\n')
        self.conf.write_text(text)
        self.gemini_home()
        claude_cmd = self.home / ".claude" / "commands" / "tell.md"
        claude_cmd.parent.mkdir(parents=True)
        claude_cmd.write_text(f"<!-- {pa._note('messaging')} -->\n")
        before = self.conf.read_bytes()
        note, _ = self.run_it()
        # the config isn't touched (install.sh renames the keys once the upgrade has worked)
        self.assertEqual(self.conf.read_bytes(), before)
        self.assertFalse(self.conf.with_name("config.toml.bak").exists())
        self.assertIn("[agents] gemini = true is agy for this release", note)
        a = cfg.load(self.conf).agents
        self.assertEqual((a.agy, a.codex, a.grok, a.grok_version, a.agy_version, a.legacy),
                         (True, True, False, "1.0.110", "", ("gemini", "gemini_version")))
        # npm: the machine-wide package uninstalled
        self.assertEqual(self.npm_calls, [["npm", "uninstall", "--global", "--prefix", str(self.npm), "@google/gemini-cli"]])
        self.assertIn("uninstalled @google/gemini-cli", note)
        # pat's ~/.gemini: only Tiny Guy's parts gone
        g = self.home / ".gemini"
        self.assertEqual(json.loads((g / "settings.json").read_text()), {"theme": "Default", "general": {"vimMode": True}})
        self.assertEqual(stat.S_IMODE((g / "settings.json").stat().st_mode), 0o640)
        self.assertFalse((g / "tinyguy-update-settings.json").exists())
        self.assertFalse((g / "commands" / "tell.toml").exists())
        for kept in ("commands/mine.toml", "oauth_creds.json", "GEMINI.md"):
            self.assertTrue((g / kept).is_file(), kept)
        self.assertTrue(claude_cmd.is_file())          # Claude's file isn't under ~/.gemini/commands: the plugin's sync keeps it
        self.assertIn("for 1 person(s) and 1 plugin file(s)", note)
        # the agents job, at the end of the upgrade
        self.assertIn("agy (Antigravity CLI) in place of Gemini CLI", self.pending.read_text())
        # twice: nothing more
        self.pending.unlink()
        note, _ = self.run_it()
        self.assertEqual(self.conf.read_bytes(), before)
        self.assertIn("no @google/gemini-cli installed", note)
        self.assertIn("for 0 person(s) and 0 plugin file(s)", note)
        self.assertTrue(self.pending.exists())          # requested again: the job finds agy installed
        self.assertEqual(len(self.npm_calls), 1)

    def test_gemini_off_changes_no_config_and_asks_for_no_job(self):
        text = 'domain = "example.com"\n\n[agents]\ngemini = false\ngrok = true\n'
        self.conf.write_text(text)
        self.run_it()
        self.assertEqual(self.conf.read_text(), text)
        a = cfg.load(self.conf).agents
        self.assertEqual((a.agy, a.grok), (False, True))
        self.assertFalse(self.pending.exists())
        # agy already on by its own name: no request either (nothing changed for it)
        self.conf.write_text('domain = "example.com"\n\n[agents]\nagy = true\n')
        self.run_it()
        self.assertFalse(self.pending.exists())

    def test_a_settings_file_tiny_guy_made_is_removed(self):
        g = self.home / ".gemini"
        g.mkdir()
        (g / "settings.json").write_text('{"general": {"enableAutoUpdate": false, "enableAutoUpdateNotification": false}}')
        (g / "tinyguy-update-settings.json").write_text(json.dumps(
            {"set": ["enableAutoUpdate", "enableAutoUpdateNotification"], "created_general": True, "created_file": True}))
        self.run_it()
        self.assertEqual(sorted(os.listdir(g)), [])

    def test_their_own_values_and_odd_files_stay(self):
        g = self.home / ".gemini"
        g.mkdir()
        (g / "settings.json").write_text('{"general": {"enableAutoUpdate": true}}')
        (g / "tinyguy-update-settings.json").write_text('{"set": ["enableAutoUpdateNotification"]}')
        self.run_it()
        self.assertEqual(json.loads((g / "settings.json").read_text()), {"general": {"enableAutoUpdate": True}})
        self.assertFalse((g / "tinyguy-update-settings.json").exists())
        # a settings file that isn't JSON: left as it is, record too
        (g / "settings.json").write_text("{ // comment\n}")
        (g / "tinyguy-update-settings.json").write_text('{"set": ["enableAutoUpdate"]}')
        self.run_it()
        self.assertEqual((g / "settings.json").read_text(), "{ // comment\n}")
        # a link is never followed
        target = self.d / "elsewhere.json"
        target.write_text('{"general": {"enableAutoUpdate": false}}')
        (g / "settings.json").unlink()
        (g / "settings.json").symlink_to(target)
        self.run_it()
        self.assertEqual(target.read_text(), '{"general": {"enableAutoUpdate": false}}')

    def test_no_config(self):
        note, _ = self.run_it()
        self.assertIn("no @google/gemini-cli installed", note)
        self.assertFalse(self.conf.exists())


class Migration0001KeepsGeminiTests(Case):
    def test_gemini_is_kept_for_0002(self):
        m = load("0001-messaging-plugin")
        self.conf.write_text('domain = "example.com"\n\n[agents]\ngemini = true\nmessaging = true\n'
                             'gemini_version = "0.73.0"\ncodex = true\n')
        with mock.patch.object(provision, "account_exists", return_value=False):
            note = m._work({"repo": ROOT, "log": lambda t: None})
        self.assertIn("removed messaging", note)
        # only messaging goes; no key is added (0.17.x, which a failed upgrade rolls back to, loads it)
        agents = tomllib.loads(self.conf.read_text())["agents"]
        self.assertEqual(agents, {"gemini": True, "gemini_version": "0.73.0", "codex": True})
        # 0002 leaves it; this release reads gemini as agy; install.sh's last step renames it
        m2 = load("0002-gemini-to-agy")
        before = self.conf.read_bytes()
        with mock.patch.object(provision, "account_exists", return_value=False):
            m2._work({"repo": ROOT, "log": lambda t: None})
        self.assertEqual(self.conf.read_bytes(), before)
        a = cfg.load(self.conf).agents
        self.assertEqual((a.agy, a.codex), (True, True))
        cfg.migrate_agents(self.conf)
        self.assertEqual(tomllib.loads(self.conf.read_text())["agents"],
                         {"codex": True, "grok": False, "agy": True, "auto_update": False})


class MigrateAgentsTests(Case):
    """install.sh's last step: `python3 -m tinyguy.config migrate-agents`."""

    TEXT = ('# mine\ndomain = "example.com"\n\n[agents]\n# which agents\ngemini = true\ncodex = false\n'
            'gemini_version = "0.73.0"\ngrok_version = "1.0.110"\n\n[upgrade]\nauto = true\n')

    def test_renames_once_with_a_copy(self):
        self.conf.write_text(self.TEXT)
        self.assertEqual(cfg.migrate_agents(self.conf, check=True), f"would rename [agents] gemini to agy in {self.conf}")
        self.assertEqual(self.conf.read_text(), self.TEXT)
        note = cfg.migrate_agents(self.conf)
        self.assertIn("renamed [agents] gemini to agy", note)
        conf = self.conf.read_text()
        self.assertNotIn("gemini", conf)
        self.assertTrue(conf.startswith("# mine\n"))
        self.assertIn("# which agents\n", conf)
        self.assertIn("agy = true\n", conf)
        self.assertIn("[upgrade]\nauto = true\n", conf)
        a = cfg.load(self.conf).agents
        self.assertEqual((a.agy, a.codex, a.grok_version, a.legacy), (True, False, "1.0.110", ()))
        bak = self.conf.with_name("config.toml.bak")
        self.assertEqual(bak.read_text(), self.TEXT)
        self.assertEqual(stat.S_IMODE(bak.stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(self.conf.stat().st_mode), 0o644)
        # again: nothing changes, and the copy stays the first one
        after = self.conf.read_bytes()
        self.assertEqual(cfg.migrate_agents(self.conf), "")
        self.assertEqual(cfg.migrate_agents(self.conf, check=True), "")
        self.assertEqual(self.conf.read_bytes(), after)
        self.assertEqual(bak.read_text(), self.TEXT)

    def test_holds_the_config_lock(self):
        self.conf.write_text(self.TEXT)
        with mock.patch.object(cfg, "config_lock", wraps=cfg.config_lock) as lock:
            cfg.migrate_agents(self.conf)
        lock.assert_called_once_with(self.conf)

    def test_gemini_with_agy_is_refused(self):
        self.conf.write_text('domain = "example.com"\n\n[agents]\ngemini = true\nagy = false\n')
        with self.assertRaises(cfg.ConfigError):
            cfg.load(self.conf)
        with self.assertRaises(cfg.ConfigError):
            cfg.migrate_agents(self.conf)
        self.assertFalse(self.conf.with_name("config.toml.bak").exists())

    def test_the_command(self):
        """`python3 -m tinyguy.config migrate-agents`, as install.sh runs it (TINYGUY_MACHINE_CONFIG)."""
        self.conf.write_text(self.TEXT)
        env = {**os.environ, "PYTHONPATH": str(ROOT / "lib"), "TINYGUY_MACHINE_CONFIG": str(self.conf)}
        run = lambda *a: subprocess.run([sys.executable, "-m", "tinyguy.config", "migrate-agents", *a],  # noqa: E731
                                        env=env, capture_output=True, text=True, timeout=30)
        r = run("--check")
        self.assertEqual((r.returncode, r.stdout.strip()), (0, f"would rename [agents] gemini to agy in {self.conf}"))
        self.assertEqual(self.conf.read_text(), self.TEXT)
        r = run()
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("renamed", r.stdout)
        self.assertEqual((run().returncode, run().stdout), (0, ""))

    def test_install_sh_runs_it_last(self):
        """After the health checks, only when none failed, as root (sudo)."""
        text = (ROOT / "install.sh").read_text()
        at = text.index("python3 -m tinyguy.config migrate-agents 2>&1")
        self.assertGreater(at, text.index('step "Health"'))
        self.assertLess(at, text.index("Dashboard:%s"))
        block = text[text.rindex("if [ -f /etc/tinyguy/config.toml ]; then", 0, at):at]
        self.assertIn("elif [ $fails = 0 ]; then", block)
        self.assertIn("sudo env", text[at - 200:at])


class StartPendingTests(Case):
    def test_request_and_start(self):
        said = []
        self.assertEqual(agentjob.start_pending(say=said.append), 0)      # nothing asked for
        self.assertEqual(said, [])
        agentjob.request("migration 0002: Antigravity CLI in place of Gemini CLI")
        self.assertEqual(stat.S_IMODE(self.pending.stat().st_mode), 0o644)
        agentjob.start_pending(check=True, say=said.append)
        self.assertIn("would install the turned-on agents", said[-1])
        self.assertTrue(self.pending.exists())
        cmds = []
        state = self.d / "job.json"
        run = lambda cmd, **kw: cmds.append(cmd) or subprocess.CompletedProcess(cmd, 0, "", "")   # noqa: E731
        self.assertEqual(agentjob.start_pending(state=state, active=lambda: False, runner=run, say=said.append), 0)
        self.assertEqual(cmds[0][:4], ["systemd-run", "--quiet", "--collect", "--unit=tinyguy-agents-apply"])
        self.assertEqual(cmds[0][-3:], ["run", "--kind", "apply"])
        self.assertIn("tinyguy.agentjob", cmds[0])
        self.assertTrue(agentjob.read_state(state)["running"])
        self.assertFalse(self.pending.exists())
        self.assertIn("started installing the turned-on agents", said[-1])

    def test_a_failed_start_keeps_the_request(self):
        agentjob.request("x")
        run = lambda cmd, **kw: subprocess.CompletedProcess(cmd, 1, "", "Failed to start\n")   # noqa: E731
        said = []
        self.assertEqual(agentjob.start_pending(state=self.d / "job.json", active=lambda: False, runner=run,
                                                say=said.append), 1)
        self.assertTrue(self.pending.exists())
        self.assertIn("NOT OK", said[-1])
        self.assertEqual(agentjob.read_state(self.d / "job.json")["error"], "couldn't start: Failed to start")

    def test_a_running_job_covers_it(self):
        agentjob.request("x")
        state = self.d / "job.json"
        agentjob.write_state({"running": True}, state)
        said = []
        self.assertEqual(agentjob.start_pending(state=state, active=lambda: True, runner=None, say=said.append), 0)
        self.assertFalse(self.pending.exists())


class EnsureAntigravityTests(unittest.TestCase):
    """provision.Helper.ensure_agy, with the person's commands faked."""

    def setUp(self):
        self.h = provision.Helper(load_config=lambda: None, dry_run=False)
        self.calls = []
        self.files = {}
        self.versions = []

    def fake_as_user(self, unix, args, timeout=0, extra_env=None, **kw):
        self.calls.append((args, dict(extra_env or {})))
        if args[-1] == "--version":
            return subprocess.CompletedProcess(args, 0, self.versions.pop(0) + "\n", "")
        if args[-1] == "update" or (args[0] == "bash" and "install.sh" in args[-1]):
            self.files["agy"] = True
            return subprocess.CompletedProcess(args, 0, "done\n", "")
        if args[0] == "bash":                   # AGY_REMOVE
            self.files.pop("agy", None)
            return subprocess.CompletedProcess(args, 0, "", "")
        raise AssertionError(args)

    def go(self, on, version=""):
        with mock.patch.object(provision, "as_user", side_effect=self.fake_as_user), \
                mock.patch.object(provision, "run_as", side_effect=lambda unix, fn, paths, timeout=0:
                                  ["file" if self.files.get("agy") else ""]), \
                mock.patch.object(provision.Helper, "_home", staticmethod(lambda u: Path("/home/pat"))):
            return self.h.ensure_agy("pat", on, version)

    def test_installed_with_googles_script_as_the_person(self):
        self.versions = ["1.5.30"]
        self.assertEqual(self.go(True), "installed agy 1.5.30")
        args, env = self.calls[0]
        self.assertEqual(args, ["bash", "-c", "curl -fsSL https://antigravity.google/cli/install.sh | bash"])
        self.assertEqual(env["AGY_CLI_DISABLE_AUTO_UPDATE"], "true")

    def test_already_new_enough(self):
        self.files["agy"] = True
        self.versions = ["1.5.30"]
        self.assertEqual(self.go(True, "1.5.25"), "agy 1.5.30 already installed")
        self.assertEqual(len(self.calls), 1)

    def test_older_is_updated_with_agy_update(self):
        self.files["agy"] = True
        self.versions = ["1.5.20", "1.5.31"]
        self.assertEqual(self.go(True, "1.5.31"), "updated agy 1.5.31")
        self.assertEqual(self.calls[1][0], ["/home/pat/.local/bin/agy", "update"])

    def test_still_too_old_is_reported(self):
        self.files["agy"] = True
        self.versions = ["1.5.20", "1.5.20"]
        self.assertEqual(self.go(True, "1.5.31"), "NOT OK: agy is at 1.5.20, older than 1.5.31")

    def test_removed_when_off(self):
        self.files["agy"] = True
        self.versions = ["1.5.30"]
        self.assertEqual(self.go(False), "removed agy")
        self.assertEqual(self.calls[-1][0], ["bash", "-c", ag.AGY_REMOVE])
        self.calls.clear()
        self.assertEqual(self.go(False), "agy not installed")
        self.assertEqual(self.calls, [])

    def test_a_bad_version_is_refused(self):
        with self.assertRaises(provision.Refused):
            self.go(True, "latest; rm -rf ~")


if __name__ == "__main__":
    unittest.main()
