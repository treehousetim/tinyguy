"""Restarts into a new kernel (lib/tinyguy/reboot.py): GRUB's menu, the schedule, the checks
before a restart, the restart, the check after it, the state file, setup (base.sh), the
root helper's operations and the dashboard's routes.

Run: python3 -m unittest discover -s tests
"""

import datetime as dt
import json
import sys
import tempfile
import tomllib
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "lib"))
sys.path.insert(0, str(ROOT / "tests"))
import hermetic  # noqa: E402,F401

from tinyguy import config as cfg  # noqa: E402
from tinyguy import provision  # noqa: E402
from tinyguy import reboot as rb  # noqa: E402

SAMPLE = (ROOT / "tests" / "data" / "grub-debian13.cfg").read_text()
OLD, NEW = "6.12.118+deb13-amd64", "6.12.121+deb13-amd64"
UUID = "9b2e8f4a-1c3d-4e5f-8a6b-7c8d9e0f1a2b"
ADV = f"gnulinux-advanced-{UUID}"
OLD_ENTRY = f"{ADV}>gnulinux-{OLD}-advanced-{UUID}"
NEW_ENTRY = f"{ADV}>gnulinux-{NEW}-advanced-{UUID}"


def set_up(text: str = SAMPLE) -> str:
    """The sample as update-grub writes it once setup's GRUB_DEFAULT=saved and panic=10 apply."""
    return text.replace('set default="0"', 'set default="${saved_entry}"').replace(" quiet\n", " quiet panic=10\n")


ADMIN = {"actor": "alice@example.com", "role": "admin"}
MEMBER = {"actor": "pat@example.com", "role": "member"}


class FakeMachine(rb.Machine):
    """A machine in a temporary folder: commands are recorded and answered from `answers`;
    the clock, the kernel, the boot and the health checks are set by the test."""

    def __init__(self, root: Path, release: str = OLD, grub: str | None = None, **kw):
        super().__init__(rb.Where.under(root), out=self.say)
        self.said, self.ran = [], []
        self.answers: dict[str, tuple[int, str]] = {}
        self.clock = 1_765_000_000.0
        self.kernel = release
        self.bootid = "boot-1"
        self.sb = False
        self.free = 700 << 20
        self.fs = ("ext4", "/dev/nvme0n1p2")
        self.programs = {"grub-reboot", "grub-set-default", "grub-editenv", "update-grub"}
        self.down: list[str] = []          # health checks that fail ("tailscale", "edge", ...)
        self.ports: set[int] = set()       # ports with a listener
        w = self.w
        for k in (OLD, NEW):
            (w.boot / f"vmlinuz-{k}").parent.mkdir(parents=True, exist_ok=True)
            (w.boot / f"vmlinuz-{k}").write_bytes(b"k" * 100)
            (w.boot / f"initrd.img-{k}").write_bytes(b"i" * 1000)
        w.grub_cfg.parent.mkdir(parents=True, exist_ok=True)
        w.grub_cfg.write_text(set_up() if grub is None else grub)
        w.grubenv.write_text("# GRUB Environment Block\nsaved_entry=" + OLD_ENTRY + "\n" + "#" * 900)
        w.reboot_required.parent.mkdir(parents=True, exist_ok=True)
        w.reboot_required.write_text("*** System restart required ***\n")

    def say(self, line):
        self.said.append(line)

    def ask(self, args, timeout=30):
        self.ran.append(list(args))
        return self.answers.get(args[0], (0, ""))

    def act(self, args, timeout=120):
        if self.dry_run:
            self.out("would run: " + " ".join(args))
            return 0, ""
        self.ran.append(list(args))
        if args[0] == "update-grub":
            self.w.grub_cfg.write_text(set_up(self.w.grub_cfg.read_text()))
        if args[0] == "grub-set-default":
            self.w.grubenv.write_text(f"saved_entry={args[1]}\n")
        return self.answers.get(args[0], (0, ""))

    def has(self, program):
        return program in self.programs

    def now(self):
        return self.clock

    def local(self, t=None):
        return dt.datetime.fromtimestamp(self.clock if t is None else t)

    def sleep(self, seconds):
        self.clock += seconds

    def release(self):
        return self.kernel

    def boot_id(self):
        return self.bootid

    def secure_boot(self):
        return self.sb

    def boot_free(self):
        return self.free

    def boot_fs(self):
        return self.fs

    def timezone(self):
        return "Etc/UTC"

    def upgradable(self):
        return []

    def tailscale_up(self):
        return "Tailscale has no address" if "tailscale" in self.down else ""

    def dashboard_up(self):
        return "the dashboard doesn't answer on its socket" if "dashboard" in self.down else ""

    def unit_active(self, unit):
        return "helper" not in self.down

    def edge_up(self):
        return "the edge web server (Caddy) isn't running" if "edge" in self.down else ""

    def listeners(self, port):
        return [1001] if port in self.ports else []

    def commands(self, name):
        return [c for c in self.ran if c[0] == name]


class Case(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.addCleanup(self.d.cleanup)
        self.root = Path(self.d.name)
        p = mock.patch.object(rb, "audit")
        self.audit = p.start()
        self.addCleanup(p.stop)

    def machine(self, **kw) -> FakeMachine:
        return FakeMachine(self.root, **kw)

    def logged(self) -> str:
        return " | ".join(" ".join(map(str, c.args)) for c in self.audit.call_args_list)


# ------------------------------------------------------------------ GRUB's menu
class GrubMenuTests(unittest.TestCase):
    def test_debian_sample(self):
        entries = rb.parse_grub_cfg(SAMPLE)
        self.assertEqual([e.path for e in entries], [
            f"gnulinux-simple-{UUID}", NEW_ENTRY, f"{ADV}>gnulinux-{NEW}-recovery-{UUID}",
            OLD_ENTRY, f"{ADV}>gnulinux-{OLD}-recovery-{UUID}", "uefi-firmware"])
        self.assertEqual([e.kernel for e in entries], [NEW, NEW, NEW, OLD, OLD, ""])
        self.assertEqual([e.recovery for e in entries], [False, False, True, False, True, False])
        self.assertEqual(entries[1].title, f"Debian GNU/Linux, with Linux {NEW}")

    def test_entry_for_takes_the_kernels_own_entry(self):
        entries = rb.parse_grub_cfg(SAMPLE)
        self.assertEqual(rb.entry_for(entries, NEW), NEW_ENTRY)      # not the "simple" one (always the newest)
        self.assertEqual(rb.entry_for(entries, OLD), OLD_ENTRY)      # not recovery mode
        self.assertEqual(rb.entry_for(entries, "6.1.0-9-amd64"), "")

    def test_without_a_submenu_and_with_boot_in_the_path(self):
        # GRUB_DISABLE_SUBMENU=y, and / and /boot on one file system (/boot/vmlinuz-...)
        text = ("menuentry 'Debian GNU/Linux' --class debian $menuentry_id_option 'gnulinux-simple-X' {\n"
                f"\tlinux\t/boot/vmlinuz-{NEW} root=UUID=X ro quiet\n}}\n"
                f"menuentry 'Debian GNU/Linux, with Linux {NEW}' $menuentry_id_option 'gnulinux-{NEW}-advanced-X' {{\n"
                f"\tlinux\t/boot/vmlinuz-{NEW} root=UUID=X ro quiet\n}}\n"
                f"menuentry 'Debian GNU/Linux, with Linux {OLD}' $menuentry_id_option 'gnulinux-{OLD}-advanced-X' {{\n"
                f"\tif [ x$grub_platform = xxen ]; then insmod xzio; fi\n"
                f"\tlinux\t/boot/vmlinuz-{OLD} root=UUID=X ro quiet\n}}\n")
        entries = rb.parse_grub_cfg(text)
        self.assertEqual(rb.entry_for(entries, NEW), f"gnulinux-{NEW}-advanced-X")
        self.assertEqual(rb.entry_for(entries, OLD), f"gnulinux-{OLD}-advanced-X")

    def test_grub_problems(self):
        with tempfile.TemporaryDirectory() as d:
            w = rb.Where.under(Path(d))
            self.assertIn("doesn't start with GRUB", rb.grub_problems(w)[0])
            w.grubenv.parent.mkdir(parents=True)
            w.grubenv.write_text("")
            self.assertEqual(len(rb.grub_problems(w, SAMPLE)), 1)          # GRUB_DEFAULT=0
            self.assertIn("GRUB_DEFAULT=saved", rb.grub_problems(w, SAMPLE)[0])
            self.assertEqual(rb.grub_problems(w, set_up()), [])
            saving = set_up().replace("\tload_video\n", "\tsavedefault\n\tload_video\n", 1)
            self.assertIn("GRUB_SAVEDEFAULT", rb.grub_problems(w, saving)[0])

    def test_grubenv(self):
        with tempfile.TemporaryDirectory() as d:
            f = Path(d) / "grubenv"
            f.write_text(f"# GRUB Environment Block\nsaved_entry={OLD_ENTRY}\nnext_entry=\n" + "#" * 1000)
            self.assertEqual(rb.read_grubenv(f), {"saved_entry": OLD_ENTRY, "next_entry": ""})
            self.assertEqual(rb.read_grubenv(Path(d) / "none"), {})


class KernelTests(unittest.TestCase):
    def test_version_order(self):
        ks = ["6.12.99+deb13-amd64", "6.12.118+deb13-amd64", "6.1.0-18-amd64", "6.12.118+deb13-rt-amd64",
              "6.12.121+deb13-amd64"]
        self.assertEqual(sorted(ks, key=rb.version_key), ["6.1.0-18-amd64", "6.12.99+deb13-amd64",
                         "6.12.118+deb13-amd64", "6.12.118+deb13-rt-amd64", "6.12.121+deb13-amd64"])

    def test_waiting(self):
        self.assertEqual(rb.waiting_kernel(OLD, [OLD, NEW]), NEW)
        self.assertEqual(rb.waiting_kernel(NEW, [OLD, NEW]), "")
        self.assertEqual(rb.waiting_kernel(NEW, []), "")

    def test_installed(self):
        with tempfile.TemporaryDirectory() as d:
            w = rb.Where.under(Path(d))
            w.boot.mkdir(parents=True)
            for n in (f"vmlinuz-{NEW}", f"vmlinuz-{OLD}", "vmlinuz-;rm -rf", "initrd.img-x", "config-x"):
                (w.boot / n).write_text("")
            self.assertEqual(rb.installed_kernels(w), [OLD, NEW])


# ------------------------------------------------------------------ [reboot] and the schedule
class SettingsTests(unittest.TestCase):
    def test_defaults_without_a_table(self):
        self.assertEqual(cfg.parse_reboot(None), cfg.RebootConfig(True, "any", "04:00"))
        c = cfg.load(hermetic.TEMPLATE)
        self.assertEqual(c.reboot, cfg.RebootConfig())

    def test_values(self):
        self.assertEqual(cfg.parse_reboot({"auto": False, "day": "sun", "time": "23:30"}),
                         cfg.RebootConfig(False, "sun", "23:30"))
        for bad in ({"auto": "yes"}, {"day": "sunday"}, {"time": "4:00"}, {"time": "24:00"}, {"time": 400},
                    {"when": "now"}):
            with self.subTest(bad), self.assertRaises(cfg.ConfigError):
                cfg.parse_reboot(bad)

    def test_toml_round_trip(self):
        r = cfg.RebootConfig(False, "wed", "02:15")
        self.assertEqual(cfg.parse_reboot(tomllib.loads(cfg.reboot_toml(r))), r)

    def test_on_calendar(self):
        self.assertEqual(rb.on_calendar(cfg.RebootConfig()), "*-*-* 04:00:00")
        self.assertEqual(rb.on_calendar(cfg.RebootConfig(True, "sat", "23:05")), "Sat *-*-* 23:05:00")

    def test_next_run(self):
        mon_noon = dt.datetime(2026, 12, 7, 12, 0)                  # a Monday
        self.assertEqual(rb.next_run(cfg.RebootConfig(), mon_noon), dt.datetime(2026, 12, 8, 4, 0))
        self.assertEqual(rb.next_run(cfg.RebootConfig(True, "any", "13:00"), mon_noon), dt.datetime(2026, 12, 7, 13, 0))
        self.assertEqual(rb.next_run(cfg.RebootConfig(True, "mon", "04:00"), mon_noon), dt.datetime(2026, 12, 14, 4, 0))
        self.assertEqual(rb.next_run(cfg.RebootConfig(True, "sun", "04:00"), mon_noon), dt.datetime(2026, 12, 13, 4, 0))

    def test_units(self):
        u = rb.units(cfg.RebootConfig(True, "tue", "03:00"))
        self.assertIn("OnCalendar=Tue *-*-* 03:00:00\n", u["tinyguy-reboot.timer"])
        self.assertIn("Persistent=false\n", u["tinyguy-reboot.timer"])       # a missed time isn't made up at boot
        self.assertIn("-m tinyguy.reboot scheduled\n", u["tinyguy-reboot.service"])
        bc = u["tinyguy-boot-check.service"]
        self.assertIn("After=network-online.target tailscaled.service", bc)
        self.assertIn("Type=simple\n", bc)
        self.assertIn("WantedBy=multi-user.target\n", bc)

    def test_a_config_with_the_table_still_loads_everything_else(self):
        with tempfile.TemporaryDirectory() as d:
            f = Path(d) / "c.toml"
            f.write_text('domain = "example.com"\n\n[reboot]\nauto = false\nday = "fri"\ntime = "01:00"\n')
            c = cfg.load(f)
            self.assertEqual((c.domain, c.reboot), ("example.com", cfg.RebootConfig(False, "fri", "01:00")))


# ------------------------------------------------------------------ the checks before a restart
class ChecksTests(Case):
    def test_all_pass(self):
        m = self.machine()
        self.assertEqual(rb.checks(m, NEW, OLD), [])

    def test_grub_not_set_up(self):
        m = self.machine(grub=SAMPLE)
        self.assertIn("GRUB_DEFAULT=saved", " ".join(rb.checks(m, NEW, OLD)))

    def test_no_grub(self):
        m = self.machine()
        m.w.grub_cfg.unlink()
        self.assertIn("doesn't start with GRUB", rb.checks(m, NEW, OLD)[0])

    def test_missing_files_entry_and_space(self):
        m = self.machine()
        (m.w.boot / f"initrd.img-{NEW}").unlink()
        with open(m.w.boot / f"initrd.img-{OLD}", "r+b") as f:
            f.truncate(60 << 20)                                          # a real initramfs's size (sparse)
        m.free = 10 << 20
        m.w.grub_cfg.write_text(set_up().replace(f"gnulinux-{NEW}-advanced", "gnulinux-other-advanced")
                                .replace(f"vmlinuz-{NEW}", "vmlinuz-other"))
        got = " | ".join(rb.checks(m, NEW, OLD))
        self.assertIn(f"initrd.img-{NEW} isn't there", got)
        self.assertIn("/boot has 10 MB free; another initramfs needs about 72 MB", got)
        self.assertIn(f"no entry for kernel {NEW}", got)

    def test_grub_cant_write_its_environment(self):
        for fs in (("ext4", "/dev/mapper/vg-boot"), ("btrfs", "/dev/sda2"), ("ext4", "/dev/md0")):
            m = self.machine()
            m.fs = fs
            with self.subTest(fs):
                self.assertIn("can't write its environment file", " ".join(rb.checks(m, NEW, OLD)))

    def test_secure_boot_with_sbverify(self):
        m = self.machine()
        m.sb = True
        m.programs.add("sbverify")
        m.answers["sbverify"] = (0, "image signature issuers:\n - /CN=Debian Secure Boot CA\nsignature 1\n")
        self.assertEqual(rb.checks(m, NEW, OLD), [])
        m.answers["sbverify"] = (1, "No signature table present")
        self.assertIn("isn't signed", " ".join(rb.checks(m, NEW, OLD)))

    def test_secure_boot_by_package(self):
        m = self.machine()
        m.sb = True
        answers = {("dpkg-query", "-S"): (0, f"linux-image-{NEW}: /boot/vmlinuz-{NEW}"),
                   ("dpkg-query", "-W"): (0, "linux-signed-amd64")}
        m.ask = lambda args, timeout=30: answers.get(tuple(args[:2]), (1, ""))
        self.assertEqual(rb.checks(m, NEW, OLD), [])
        answers[("dpkg-query", "-W")] = (0, "linux")
        self.assertIn("isn't one of Debian's signed kernel packages", " ".join(rb.checks(m, NEW, OLD)))
        answers[("dpkg-query", "-S")] = (1, "no path found")
        self.assertIn("isn't from a package", " ".join(rb.checks(m, NEW, OLD)))

    def test_an_upgrade_running(self):
        m = self.machine()
        with mock.patch("tinyguy.upgrade.read_state", return_value={"running": True}):
            self.assertIn("an upgrade of Tiny Guy is running", rb.checks(m, NEW, OLD))


# ------------------------------------------------------------------ the restart
class RestartTests(Case):
    def test_restart_into_the_new_kernel(self):
        m = self.machine()
        m.w.serve_db.parent.mkdir(parents=True, exist_ok=True)
        m.w.serve_db.write_text(json.dumps({"sites": {"web-bob": {"port": 7000, "unix": "bob"},
                                                      "api-bob": {"port": 7010, "unix": "bob"}}}))
        m.ports = {7000}
        res = rb.restart(m, "alice@example.com", "now")
        self.assertEqual(res, {"ok": True, "kernel": NEW, "problems": []})
        self.assertEqual(m.commands("grub-set-default"), [["grub-set-default", OLD_ENTRY]])   # every boot: this one
        self.assertEqual(m.commands("grub-reboot"), [["grub-reboot", NEW_ENTRY]])            # the next boot only
        self.assertEqual(m.ran[-1], ["systemctl", "reboot"])
        st = rb.read_state(m.w)
        a = st["attempt"]
        self.assertEqual((a["kernel"], a["previous"], a["stage"], a["boot_id"], a["actor"]),
                         (NEW, OLD, "trying", "boot-1", "alice@example.com"))
        self.assertEqual(a["sites"], [{"site": "web-bob", "port": 7000}])     # only the running one
        self.assertIn("reboot start", "reboot " + self.logged().replace("start ", "start ", 1))
        self.assertIn(f"kernel={NEW}", self.logged())
        self.assertEqual(oct(m.w.state.stat().st_mode & 0o777), "0o600")
        pub = json.loads(m.w.notice.read_text())
        self.assertNotIn("alice", json.dumps(pub))                             # no names in the public file
        self.assertIn("restarting", pub)

    def test_same_kernel_restart(self):
        m = self.machine(release=NEW)
        res = rb.restart(m, "alice@example.com", "now")
        self.assertTrue(res["ok"])
        self.assertEqual(m.commands("grub-reboot"), [])
        self.assertEqual(m.commands("grub-set-default"), [["grub-set-default", NEW_ENTRY]])

    def test_refused_changes_nothing_but_the_record(self):
        m = self.machine()
        (m.w.boot / f"vmlinuz-{NEW}").unlink()
        (m.w.boot / f"initrd.img-{NEW}").unlink()
        (m.w.boot / f"vmlinuz-{OLD}").unlink()
        res = rb.restart(m, "schedule", "schedule")
        self.assertFalse(res["ok"])
        self.assertEqual(m.ran, [])
        h = rb.read_state(m.w)["history"][-1]
        self.assertEqual(h["result"], "not started")
        self.assertIn("refused", self.logged())

    def test_one_at_a_time(self):
        m = self.machine()
        self.assertTrue(rb.restart(m, "alice@example.com", "now")["ok"])
        m.ran.clear()
        res = rb.restart(m, "bob@example.com", "now")
        self.assertEqual(res["problems"], ["a restart is already in progress"])
        self.assertEqual(m.ran, [])
        self.assertEqual(rb.read_state(m.w)["attempt"]["actor"], "alice@example.com")    # still there

    def test_a_stale_attempt_doesnt_block(self):
        m = self.machine()
        rb.restart(m, "alice@example.com", "now")
        m.bootid, m.clock = "boot-2", m.clock + 7200
        self.assertTrue(rb.restart(m, "alice@example.com", "now")["ok"])
        self.assertEqual(rb.read_state(m.w)["history"][-1]["result"], "unknown")

    def test_grub_failure_undoes_the_attempt(self):
        m = self.machine()
        m.answers["grub-reboot"] = (1, "error: environment block too small")
        res = rb.restart(m, "alice@example.com", "now")
        self.assertFalse(res["ok"])
        self.assertNotIn(["systemctl", "reboot"], m.ran)
        self.assertNotIn("attempt", rb.read_state(m.w))

    def test_dry_run(self):
        m = self.machine()
        m.dry_run = True
        res = rb.restart(m, "schedule", "schedule")
        self.assertTrue(res["ok"])
        self.assertEqual(m.ran, [])
        self.assertIn(f"would run: grub-reboot {NEW_ENTRY}", m.said)
        self.assertIn("would run: systemctl reboot", m.said)
        self.assertFalse(m.w.state.exists())


# ------------------------------------------------------------------ after the restart
class BootCheckTests(Case):
    def restarted(self, **kw) -> FakeMachine:
        m = self.machine(**kw)
        m.w.serve_db.parent.mkdir(parents=True, exist_ok=True)
        m.w.serve_db.write_text(json.dumps({"sites": {"web-bob": {"port": 7000}}}))
        m.ports = {7000}
        self.assertTrue(rb.restart(m, "alice@example.com", "now")["ok"])
        m.ran.clear()
        m.bootid = "boot-2"
        m.kernel = NEW
        m.clock += 120
        return m

    def test_nothing_to_check(self):
        self.assertEqual(rb.boot_check(self.machine()), "no restart to check")

    def test_kept(self):
        m = self.restarted()
        self.assertTrue(rb.boot_check(m).startswith("kept"))
        self.assertEqual(m.commands("grub-set-default"), [["grub-set-default", NEW_ENTRY]])
        self.assertNotIn(["systemctl", "reboot"], m.ran)
        st = rb.read_state(m.w)
        self.assertNotIn("attempt", st)
        self.assertEqual((st["history"][-1]["result"], st["history"][-1]["kernel"]), ("kept", NEW))
        self.assertIn("result kept", self.logged())

    def test_waits_for_things_to_come_back(self):
        m = self.restarted()
        m.down = ["edge"]
        sleeps = []

        def sleep(s):
            sleeps.append(s)
            m.clock += s
            if len(sleeps) == 3:
                m.down = []
        m.sleep = sleep
        self.assertTrue(rb.boot_check(m).startswith("kept"))
        self.assertEqual(len(sleeps), 3)

    def test_a_site_that_didnt_come_back_is_reported_not_reverted(self):
        """A site can fail for its own reasons: the kernel is kept, and the site is named."""
        m = self.restarted()
        m.ports = set()                                      # the site didn't come back
        self.assertTrue(rb.boot_check(m).startswith("kept"))
        self.assertNotIn(["systemctl", "reboot"], m.ran)
        h = rb.read_state(m.w)["history"][-1]
        self.assertEqual(h["result"], "kept")
        self.assertTrue(any("site(s) not running again after 10 minutes: web-bob" in r for r in h["reasons"]))

    def test_a_slow_site_isnt_reported(self):
        """Sites start after the machine's own services: one that is up within the 10 minutes is fine."""
        m = self.restarted()
        m.ports = set()
        real_sleep = m.sleep
        def sleep(s):
            real_sleep(s)
            m.ports = {7000}                                 # up by the next look
        m.sleep = sleep
        self.assertTrue(rb.boot_check(m).startswith("kept"))
        h = rb.read_state(m.w)["history"][-1]
        self.assertEqual((h["result"], h["reasons"]), ("kept", []))

    def test_reverts_once(self):
        m = self.restarted()
        m.down = {"helper"}                                  # the account helper didn't come back
        out = rb.boot_check(m)
        self.assertIn(f"going back to {OLD}", out)
        self.assertEqual(m.commands("grub-set-default"), [["grub-set-default", OLD_ENTRY]])
        self.assertEqual(m.ran[-1], ["systemctl", "reboot"])
        a = rb.read_state(m.w)["attempt"]
        self.assertEqual(a["stage"], "reverting")
        self.assertIn("the account helper (tinyguy-provision) isn't running", a["reasons"])
        self.assertLessEqual(m.clock - 1_765_000_120, rb.CHECK_FOR + rb.CHECK_EVERY)
        # The next boot (the previous kernel): recorded, and no further restart.
        m.ran.clear()
        m.bootid, m.kernel = "boot-3", OLD
        self.assertTrue(rb.boot_check(m).startswith("reverted"))
        self.assertNotIn(["systemctl", "reboot"], m.ran)
        h = rb.read_state(m.w)["history"][-1]
        self.assertEqual((h["result"], h["kernel"], h["running"]), ("reverted", NEW, OLD))
        self.assertIn("the account helper (tinyguy-provision) isn't running", h["reasons"])
        m.down = set()
        # and a later boot has nothing to do
        m.bootid = "boot-4"
        self.assertEqual(rb.boot_check(m), "no restart to check")

    def test_the_new_kernel_never_came_up(self):
        m = self.restarted()
        m.kernel = OLD                                       # GRUB's saved entry started after a panic or hang
        out = rb.boot_check(m)
        self.assertTrue(out.startswith("reverted"))
        self.assertIn("didn't finish starting", rb.read_state(m.w)["history"][-1]["reasons"][0])
        self.assertEqual(m.commands("grub-set-default"), [])
        self.assertNotIn(["systemctl", "reboot"], m.ran)

    def test_same_kernel_failure_doesnt_restart(self):
        m = self.machine(release=NEW)
        rb.restart(m, "alice@example.com", "now")
        m.ran.clear()
        m.bootid = "boot-2"
        m.down = ["tailscale"]
        self.assertTrue(rb.boot_check(m).startswith("failed"))
        self.assertNotIn(["systemctl", "reboot"], m.ran)

    def test_before_the_restart(self):
        m = self.machine()
        rb.restart(m, "alice@example.com", "now")
        self.assertEqual(rb.boot_check(m), "the restart hasn't happened yet")
        m.clock += 4000
        self.assertEqual(rb.boot_check(m), "the restart didn't happen; recorded")
        self.assertEqual(rb.read_state(m.w)["history"][-1]["result"], "not started")

    def test_a_one_time_entry_left_behind_is_cleared(self):
        m = self.restarted()
        m.w.grubenv.write_text(f"saved_entry={OLD_ENTRY}\nnext_entry={NEW_ENTRY}\n")
        rb.boot_check(m)
        self.assertIn(["grub-editenv", str(m.w.grubenv), "unset", "next_entry"], m.ran)

    def test_dry_run_changes_nothing(self):
        m = self.restarted()
        before = m.w.state.read_text()
        m.dry_run = True
        rb.boot_check(m)
        self.assertEqual(m.w.state.read_text(), before)
        self.assertIn(f"would run: grub-set-default {NEW_ENTRY}", m.said)


# ------------------------------------------------------------------ the schedule, Reboot now, cancel
class ScheduleTests(Case):
    def test_off(self):
        m = self.machine()
        with mock.patch.object(rb, "load_settings", return_value=cfg.RebootConfig(auto=False)):
            self.assertIn("off", rb.scheduled(m))
        self.assertEqual(m.ran, [])

    def test_not_needed(self):
        m = self.machine(release=NEW)
        self.assertEqual(rb.scheduled(m), "no restart needed")
        m = self.machine()
        m.w.reboot_required.unlink()
        self.assertIn("Debian doesn't ask for a restart", rb.scheduled(m))
        self.assertEqual(m.ran, [])

    def test_due(self):
        m = self.machine()
        self.assertEqual(rb.scheduled(m), f"restarting into {NEW}")
        self.assertEqual(rb.read_state(m.w)["attempt"]["actor"], "schedule")

    def test_a_kernel_that_went_back_isnt_tried_again(self):
        """A kernel the machine went back from is not tried every night (twice-a-night restarts
        for nothing); Reboot now still tries it."""
        m = self.machine()
        st = rb.read_state(m.w)
        st["history"] = [{"kernel": NEW, "previous": OLD, "result": "reverted", "reasons": ["x"]}]
        rb.save_state(m, st)
        self.assertIn("the schedule doesn't try it again", rb.scheduled(m))
        self.assertEqual(m.ran, [])
        self.assertTrue(rb.restart(m, "alice@example.com", "now")["ok"])

    def test_dry_run(self):
        m = self.machine()
        m.dry_run = True
        self.assertEqual(rb.scheduled(m), f"dry run: would restart into {NEW}")
        self.assertFalse(m.w.state.exists())

    def test_a_refusal_is_mailed_once(self):
        m = self.machine()
        (m.w.boot / f"initrd.img-{NEW}").unlink()
        with mock.patch.object(rb, "tell_admins", return_value="") as t:
            self.assertIn("not restarting", rb.scheduled(m))
            rb.scheduled(m)
        self.assertEqual(t.call_count, 1)
        self.assertIn(f"not restarting into kernel {NEW}", t.call_args.args[1])
        self.assertEqual(m.ran, [])

    def test_cancelled_tonight(self):
        m = self.machine()
        m.clock = dt.datetime(2026, 12, 7, 12, 0).timestamp()
        self.assertEqual(rb.cancel(m, "alice@example.com"), "the scheduled restart on 2026-12-08 won't happen")
        self.assertEqual(json.loads(m.w.notice.read_text())["skip"], "2026-12-08")
        m.clock = dt.datetime(2026, 12, 8, 4, 0).timestamp()
        self.assertIn("was cancelled", rb.scheduled(m))
        self.assertEqual(m.ran, [])
        self.assertEqual(rb.read_state(m.w)["skip"], "")              # the next night restarts again
        self.assertEqual(rb.scheduled(m), f"restarting into {NEW}")

    def test_undo(self):
        m = self.machine()
        rb.cancel(m, "alice@example.com")
        rb.cancel(m, "alice@example.com", undo=True)
        self.assertEqual(rb.read_state(m.w)["skip"], "")

    def test_reboot_now(self):
        m = self.machine()
        got = rb.start_now(m, "alice@example.com")
        self.assertEqual((got["kernel"], got["previous"], got["at"]), (NEW, OLD, int(m.clock) + 60))
        run = m.commands("systemd-run")[0]
        self.assertIn("--on-active=60", run)
        self.assertEqual(run[-3:], ["-m", "tinyguy.reboot", "now"])
        self.assertEqual(json.loads(m.w.notice.read_text())["pending"], {"at": got["at"], "kernel": NEW})
        with self.assertRaises(rb.RebootError):
            rb.start_now(m, "bob@example.com")                         # already counting down
        # The countdown ends: the restart, by whoever started it.
        self.assertEqual(rb.reboot_now_due(m), f"restarting into {NEW}")
        st = rb.read_state(m.w)
        self.assertNotIn("pending", st)
        self.assertEqual((st["attempt"]["actor"], st["attempt"]["kind"]), ("alice@example.com", "now"))

    def test_reboot_now_cancelled(self):
        m = self.machine()
        rb.start_now(m, "alice@example.com")
        self.assertEqual(rb.cancel(m, "bob@example.com"), "the restart was cancelled")
        self.assertIn(["systemctl", "stop", "tinyguy-reboot-now.timer", "tinyguy-reboot-now.service"], m.ran)
        self.assertEqual(rb.reboot_now_due(m), "no restart pending (cancelled)")
        self.assertNotIn(["systemctl", "reboot"], m.ran)

    def test_reboot_now_refused(self):
        m = self.machine(grub=SAMPLE)
        with self.assertRaises(rb.RebootError) as e:
            rb.start_now(m, "alice@example.com")
        self.assertIn("GRUB_DEFAULT=saved", str(e.exception))
        self.assertEqual(m.commands("systemd-run"), [])


class NoticeTests(Case):
    def test_schedule_within_three_hours(self):
        m = self.machine()
        r = cfg.RebootConfig()
        at = dt.datetime(2026, 12, 8, 4, 0).timestamp()
        self.assertEqual(rb.notice(m.w, r, OLD, at - 4 * 3600), {})
        self.assertEqual(rb.notice(m.w, r, OLD, at - 2 * 3600),
                         {"kind": "schedule", "at": int(at), "kernel": NEW, "running": OLD})
        self.assertEqual(rb.notice(m.w, cfg.RebootConfig(auto=False), OLD, at - 3600), {})
        self.assertEqual(rb.notice(m.w, r, NEW, at - 3600), {})        # nothing newer

    def test_cancelled_night(self):
        m = self.machine()
        m.clock = dt.datetime(2026, 12, 8, 2, 0).timestamp()
        rb.cancel(m, "alice@example.com")
        self.assertEqual(rb.notice(m.w, cfg.RebootConfig(), OLD, m.clock), {})

    def test_restarting_ends_with_the_boot(self):
        m = self.machine()
        m.w.boot_id.parent.mkdir(parents=True, exist_ok=True)
        m.w.boot_id.write_text("boot-1\n")
        rb.restart(m, "alice@example.com", "now")
        self.assertEqual(rb.notice(m.w, cfg.RebootConfig(), OLD, m.clock + 5)["kind"], "restarting")
        m.w.boot_id.write_text("boot-2\n")                           # up again
        self.assertNotEqual(rb.notice(m.w, cfg.RebootConfig(), NEW, m.clock + 60).get("kind"), "restarting")

    def test_reboot_now(self):
        m = self.machine()
        got = rb.start_now(m, "alice@example.com")
        self.assertEqual(rb.notice(m.w, cfg.RebootConfig(auto=False), OLD, m.clock),
                         {"kind": "now", "at": got["at"], "kernel": NEW, "running": OLD})


# ------------------------------------------------------------------ setup (base.sh)
class SetupTests(Case):
    def test_first_run_then_nothing(self):
        m = self.machine(grub=SAMPLE)
        m.w.grubenv.write_text("# GRUB Environment Block\n")
        m.w.watchdog_dev.parent.mkdir(parents=True, exist_ok=True)
        m.w.watchdog_dev.write_text("")
        m.answers["systemctl"] = (1, "")                                  # nothing enabled yet
        out = rb.setup(m)
        self.assertEqual(m.w.grub_dropin.read_text(), rb.GRUB_DROPIN_TEXT)
        self.assertIn(["update-grub"], m.ran)
        self.assertIn(["grub-set-default", OLD_ENTRY], m.ran)              # keeps booting the running kernel
        self.assertEqual(m.w.sysctl_file.read_text(), rb.SYSCTL_TEXT)
        self.assertIn("RuntimeWatchdogSec=30s\n", m.w.watchdog_dropin.read_text())
        self.assertIn(["systemctl", "daemon-reexec"], m.ran)
        for u in ("tinyguy-boot-check.service", "tinyguy-reboot.service", "tinyguy-reboot.timer"):
            self.assertTrue((m.w.unit_dir / u).is_file(), u)
        self.assertIn(["systemctl", "enable", "-q", "tinyguy-reboot.timer"], m.ran)
        self.assertIn(["systemctl", "enable", "-q", "tinyguy-boot-check.service"], m.ran)
        self.assertFalse([x for x in out if x.startswith("NOT OK")], out)
        # Run again: the files match and the saved entry is known.
        m.ran.clear()
        m.answers["systemctl"] = (0, "")
        out = rb.setup(m)
        self.assertEqual([c for c in m.ran if c[0] != "systemctl" or c[1] != "is-enabled"], [], out)
        self.assertTrue(all(x.startswith("ok ") for x in out), out)

    def test_dropin_sets_panic_only_once(self):
        import subprocess
        for before, after in (('"quiet"', "quiet panic=10"), ('""', "panic=10"), ('"quiet panic=5"', "quiet panic=5")):
            sh = f"GRUB_CMDLINE_LINUX_DEFAULT={before}\n" + rb.GRUB_DROPIN_TEXT + 'printf %s "$GRUB_CMDLINE_LINUX_DEFAULT|$GRUB_DEFAULT"'
            got = subprocess.run(["sh", "-c", sh], capture_output=True, text=True, check=True).stdout
            self.assertEqual(got, f"{after}|saved")

    def test_check_changes_nothing(self):
        m = self.machine(grub=SAMPLE)
        out = rb.setup(m, check=True)
        self.assertEqual([c for c in m.ran if c[0] != "systemctl"], [])
        self.assertFalse(m.w.grub_dropin.exists())
        self.assertTrue(any(x.startswith("would write") for x in out))

    def test_no_grub_no_watchdog(self):
        m = self.machine()
        m.w.grub_cfg.unlink()
        out = rb.setup(m)
        self.assertTrue(any("no GRUB" in x for x in out))
        self.assertTrue(any("no hardware watchdog" in x for x in out))
        self.assertFalse(m.w.watchdog_dropin.exists())
        self.assertNotIn(["update-grub"], m.ran)

    def test_update_grub_fails(self):
        m = self.machine(grub=SAMPLE)
        m.answers["update-grub"] = (1, "grub-mkconfig: error")
        out = rb.setup(m)
        self.assertTrue(any(x.startswith("NOT OK: update-grub failed") for x in out))
        self.assertFalse(m.w.grub_dropin.exists())

    def test_timer_off(self):
        m = self.machine()
        m.answers["systemctl"] = (0, "")
        done = rb.write_timer(m, cfg.RebootConfig(auto=False))
        self.assertIn(["systemctl", "disable", "--now", "-q", "tinyguy-reboot.timer"], m.ran)
        self.assertIn("automatic restarts off", done)


# ------------------------------------------------------------------ the root helper and the dashboard
CONF = '# This machine\ndomain = "example.com"\n\n[upgrade]\nchannel = "release"\n'


class HelperTests(Case):
    def setUp(self):
        super().setUp()
        self.conf = self.root / "config.toml"
        self.conf.write_text(CONF)
        self.m = self.machine()
        files = {"config": self.conf, "env": self.root / "dns.env", "legacy": self.root / "do.env",
                 "state": self.root / "dns-apply.json", "mail_env": self.root / "mail.env"}
        self.h = provision.Helper(load_config=lambda: cfg.load(self.conf), registry_path=self.root / "users.json",
                                  dry_run=True, dns_files=files, reboot_machine=self.m)
        p = mock.patch.object(provision, "audit")
        self.paudit = p.start()
        self.addCleanup(p.stop)

    def test_admins_only(self):
        for op in ("reboot_get", "reboot_settings", "reboot_now", "reboot_cancel"):
            for who in (MEMBER, {"actor": "", "role": "admin"}):
                with self.subTest(op=op, who=who), self.assertRaises(provision.Refused):
                    self.h.handle({"op": op, **who, "auto": True, "day": "any", "time": "04:00"})
        self.assertEqual(self.m.ran, [])
        self.assertEqual(self.conf.read_text(), CONF)

    def test_get(self):
        r = self.h.handle({"op": "reboot_get", **ADMIN})
        self.assertEqual((r["running"], r["waiting"], r["needed"], r["checks"]), (OLD, NEW, True, []))
        self.assertEqual(r["settings"], {"auto": True, "day": "any", "time": "04:00"})
        self.assertEqual(r["grub"]["saved_kernel"], OLD)
        self.assertIn("reboot_get", provision.Helper.READ_ONLY_OPS)

    def test_settings(self):
        r = self.h.handle({"op": "reboot_settings", **ADMIN, "auto": False, "day": "sun", "time": "03:30"})
        self.assertEqual((r["auto"], r["day"], r["time"], r["on_calendar"]), (False, "sun", "03:30", "Sun *-*-* 03:30:00"))
        text = self.conf.read_text()
        self.assertTrue(text.startswith(CONF))                          # comments and other tables stay
        self.assertEqual(cfg.load(self.conf).reboot, cfg.RebootConfig(False, "sun", "03:30"))
        self.assertEqual((self.root / "config.toml.bak").read_text(), CONF)
        self.assertIn("settings auto=false day=sun time=03:30 (was auto=true day=any time=04:00)",
                      " ".join(map(str, self.paudit.call_args.args)))
        for bad in ({"auto": "on", "day": "any", "time": "04:00"}, {"auto": True, "day": "x", "time": "04:00"},
                    {"auto": True, "day": "any", "time": "4"}):
            with self.subTest(bad), self.assertRaises(provision.Refused):
                self.h.handle({"op": "reboot_settings", **ADMIN, **bad})

    def test_now_and_cancel(self):
        r = self.h.handle({"op": "reboot_now", **ADMIN})
        self.assertEqual(r["kernel"], NEW)
        r = self.h.handle({"op": "reboot_cancel", **ADMIN})
        self.assertEqual(r["note"], "the restart was cancelled")

    def test_now_refused(self):
        (self.m.w.boot / f"initrd.img-{NEW}").unlink()
        with self.assertRaises(provision.Refused) as e:
            self.h.handle({"op": "reboot_now", **ADMIN})
        self.assertIn("not restarting:", str(e.exception))
        self.assertIn(f"initrd.img-{NEW} isn't there", str(e.exception))


class RouteTests(unittest.TestCase):
    def test_posts(self):
        sys.path.insert(0, str(ROOT / "dashboard"))
        import server
        h = mock.Mock()
        h._actor.return_value = dict(ADMIN)
        self.assertEqual(server.Handler.POSTS["/api/admin/reboot/settings"](h, {"auto": False, "day": "mon", "time": "05:00"}),
                         {"op": "reboot_settings", **ADMIN, "auto": False, "day": "mon", "time": "05:00"})
        self.assertEqual(server.Handler.POSTS["/api/admin/reboot/now"](h, {}), {"op": "reboot_now", **ADMIN})
        self.assertEqual(server.Handler.POSTS["/api/admin/reboot/cancel"](h, {"undo": 1}),
                         {"op": "reboot_cancel", **ADMIN, "undo": True})
        self.assertFalse(server.path_allowed("member", "/api/admin/reboot"))
        self.assertTrue(server.path_allowed("member", "/api/reboot"))

    def test_recent_dashboard_activity(self):
        sys.path.insert(0, str(ROOT / "dashboard"))
        import server
        t = [1000.0]
        hub = server.Hub(clock=lambda: t[0])
        hub.saw("Bob@example.com")
        t[0] += 100
        hub.saw("carol@example.com")
        t[0] += 250
        self.assertEqual(hub.recent(300), [{"login": "carol@example.com", "ago": 250}])
        self.assertEqual([x["login"] for x in hub.recent(400)], ["carol@example.com", "bob@example.com"])


if __name__ == "__main__":
    unittest.main()


class UpgradableTests(unittest.TestCase):
    def test_parse(self):
        text = """Listing... Done
openssl/stable-security 3.5.4-1~deb13u2 amd64 [upgradable from: 3.5.4-1~deb13u1]
curl/stable 8.14.1-2+deb13u2 amd64 [upgradable from: 8.14.1-2+deb13u1]
linux-image-amd64/stable-security,stable 6.12.122-1 amd64 [upgradable from: 6.12.121-1]
"""
        u = rb.parse_upgradable(text)
        self.assertEqual([x["name"] for x in u], ["linux-image-amd64", "openssl", "curl"])
        self.assertEqual(u[2], {"name": "curl", "version": "8.14.1-2+deb13u2", "current": "8.14.1-2+deb13u1",
                                "security": False})
        self.assertTrue(u[0]["security"])
        self.assertEqual(rb.parse_upgradable(""), [])
