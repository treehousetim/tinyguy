"""Migrations run with the release's own code, even when the upgrader's process has the
previous release's tinyguy modules loaded (the upgrade from 0.17.3 to 0.18.0 failed on
that: migration 0001 got 0.17.3's tinyguy.config)."""
import sys
import tempfile
import types
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT / "tests"), str(ROOT / "lib")]
import hermetic  # noqa: E402,F401
import tinyguy  # noqa: E402
from tinyguy import upgrade  # noqa: E402

STALE = types.ModuleType("tinyguy.config")   # what an older release's config module looks like: no PLUGIN_ID_RE


def stale_config():
    """This process as the previous release's upgrader has it: its tinyguy.config loaded, both
    in sys.modules and as the package's attribute (what `from tinyguy import config` reads)."""
    import contextlib
    stack = contextlib.ExitStack()
    stack.enter_context(mock.patch.dict(sys.modules, {"tinyguy.config": STALE}))
    stack.enter_context(mock.patch.object(tinyguy, "config", STALE, create=True))
    return stack


class FreshProcessTests(unittest.TestCase):
    def test_a_migration_sees_this_releases_modules(self):
        with tempfile.TemporaryDirectory() as d:
            folder, done = Path(d) / "migrations", Path(d) / "done"
            folder.mkdir()
            (folder / "0001-needs-new.py").write_text(
                "def run(ctx):\n"
                "    from tinyguy import config as cfg\n"
                "    assert hasattr(cfg, 'PLUGIN_ID_RE'), 'an old tinyguy.config'\n"
                "    return 'saw the new config'\n")
            with stale_config():
                ran = upgrade.run_migrations(folder, done, log=lambda line: None)
            self.assertEqual(ran, ["0001-needs-new"])

    def test_0001_run_itself_uses_a_fresh_process(self):
        """The 0.17.3 upgrader loads migrations in its own process and calls run(): 0001
        must do its work in a new one."""
        import importlib.util
        f = ROOT / "migrations" / "0001-messaging-plugin.py"
        spec = importlib.util.spec_from_file_location("m0001", f)
        m = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(m)
        with stale_config():
            note = m.run({"repo": str(ROOT), "log": lambda line: None})
        self.assertIn("nothing to move", note)      # the hermetic machine config doesn't exist

    def test_0002_run_itself_uses_a_fresh_process(self):
        """0.18.1's upgrader (and older ones) call run() in their own process: 0002 does its
        work in a new one, with this release's tinyguy.config (which reads gemini as agy)."""
        import importlib.util
        f = ROOT / "migrations" / "0002-gemini-to-agy.py"
        spec = importlib.util.spec_from_file_location("m0002", f)
        m = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(m)
        with stale_config():
            note = m.run({"repo": str(ROOT), "log": lambda line: None})
        self.assertIn("no ", note)                  # the hermetic machine config doesn't exist
        self.assertIn("no @google/gemini-cli installed", note)

    def test_a_failure_is_reported_by_its_message(self):
        with tempfile.TemporaryDirectory() as d:
            folder = Path(d) / "migrations"
            folder.mkdir()
            (folder / "0001-broken.py").write_text("def run(ctx):\n    raise RuntimeError('disk full')\n")
            with self.assertRaises(upgrade.UpgradeError) as e:
                upgrade.run_migrations(folder, Path(d) / "done", log=lambda line: None)
            self.assertEqual(str(e.exception), "migration 0001-broken.py failed: disk full")


if __name__ == "__main__":
    unittest.main()


class UpgradeEstimateTests(unittest.TestCase):
    """The estimate every page shows while an upgrade runs (upgrade.progress)."""

    def test_estimate(self):
        from tinyguy import upgrade as up
        self.assertEqual(up.progress({})["estimate"], 0)
        self.assertEqual(up.progress({"durations": [100, 200, 300]})["estimate"], 200)
        # before lengths were kept: the last upgrade, when it worked
        self.assertEqual(up.progress({"started": 10, "finished": 130})["estimate"], 120)
        self.assertEqual(up.progress({"started": 10, "finished": 130, "error": "x"})["estimate"], 0)
        self.assertEqual(up.progress({"running": True, "started": 500, "finished": 130, "durations": [90], "target": "v1"}),
                         {"running": True, "started": 500, "finished": 130, "failed": False, "target": "v1", "estimate": 90})
