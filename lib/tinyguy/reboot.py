"""Restarting the machine into a newer kernel, safely.

Debian's unattended-upgrades installs new kernels; using one needs a restart. Tiny Guy
restarts the machine when an admin asks (System settings → Machine → Reboot now, or the
machine monitor's "reboot needed" chip) or on the [reboot] schedule, and keeps the new
kernel only when the machine works with it.

How a restart goes (restart(), one function for both)
  1. Checks first (checks()): the machine boots with GRUB, set up as below; the kernel's
     vmlinuz and initrd are in /boot, with a GRUB menu entry; /boot has room for another
     initramfs; with Secure Boot on, the kernel image is signed (sbverify --list; without
     sbverify, its package must come from Debian's signed kernel packages). Any failed
     check: no restart, and the reasons are recorded and shown.
  2. The sites that are running are recorded (their ports have a listener), with the
     kernel running now and the one to try.
  3. GRUB's saved default (the entry every boot uses) is set to the running kernel, and
     the new kernel is set for the next boot only (grub-reboot). A kernel that hangs or
     panics is restarted by the hardware watchdog or the panic setting, and that boot uses
     the saved default: the previous kernel.
  4. The admins are e-mailed (when mail is set up), the restart is in the audit log, and
     the machine restarts.

After the restart (tinyguy-boot-check.service, boot_check())
  The check waits up to 10 minutes for: a Tailscale address; the dashboard answering on its
  socket; the account helper; the edge web server; and every site recorded in step 2
  listening again. All of them: the booted kernel becomes the saved default (kept). Any one
  missing: the reasons are recorded and the machine restarts once more, into the saved
  default (reverted); that next boot records the result and restarts nothing (at most one
  automatic restart back per attempt). A boot that came up with the previous kernel instead
  of the new one is recorded as reverted, with that reason.

The machine's side (setup(), run by setup/base.sh as root on every install and upgrade)
  - /etc/default/grub.d/99-tinyguy.cfg: GRUB_DEFAULT=saved, GRUB_SAVEDEFAULT=false, and
    panic=10 on the kernel command line (for a panic before sysctl settings apply), then
    update-grub; the saved default set to the running kernel when none is set.
  - /etc/sysctl.d/90-tinyguy-panic.conf: kernel.panic = 10 (restart 10 s after a panic).
  - With a hardware watchdog (/dev/watchdog0): /etc/systemd/system.conf.d/
    50-tinyguy-watchdog.conf, RuntimeWatchdogSec=30s and RebootWatchdogSec=10min, so a hung
    machine restarts. Without one, only the panic setting and the check after a restart.
  - The units: tinyguy-boot-check.service, tinyguy-reboot.service and its timer (OnCalendar
    from [reboot]; rewritten when the setting changes), tinyguy-reboot-now (Reboot now's
    countdown, a transient unit).
  A machine without GRUB (a container, systemd-boot) gets the sysctl and watchdog settings
  and a note; its restarts are refused by the checks.

Files
  /var/lib/tinyguy/reboot.json         root, 600: the attempt in progress, the results,
                                       a cancelled night, a pending Reboot now
  /var/lib/tinyguy/reboot-notice.json  644: what the dashboard needs for everyone's notice
                                       (when a pending restart happens, a cancelled night)

    python3 -m tinyguy.reboot setup [--check]        base.sh
    python3 -m tinyguy.reboot scheduled [--dry-run]  tinyguy-reboot.service (the timer)
    python3 -m tinyguy.reboot now                    Reboot now's countdown unit
    python3 -m tinyguy.reboot boot-check [--dry-run] tinyguy-boot-check.service
    python3 -m tinyguy.reboot status                 what the Machine tab shows, as JSON
"""

from __future__ import annotations

import argparse
import datetime as dt
import http.client
import json
import os
import re
import shutil
import socket
import subprocess
import sys
import time
import uuid
from dataclasses import dataclass, field, replace
from pathlib import Path

from . import config as cfg

REPO = cfg.REPO_ROOT
SBIN = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
MARK = "# Written by Tiny Guy (lib/tinyguy/reboot.py): edit that, not this file.\n"
NOTICE_HOURS = 3              # everyone's dashboard says so this long before a scheduled restart
NOW_DELAY = 60                # Reboot now: the countdown, in seconds
CHECK_FOR = 600               # the check after a restart: how long it waits for everything
CHECK_EVERY = 15
HISTORY = 20                  # results kept in reboot.json
PANIC_SECONDS = 10
WATCHDOG_RUNTIME = "30s"
WATCHDOG_REBOOT = "10min"
NOW_UNIT = "tinyguy-reboot-now"
# File systems on which GRUB writes its environment file at boot (save_env): a plain
# partition with one of these. Not LVM, RAID, LUKS, btrfs, XFS or ZFS.
GRUB_WRITABLE = ("ext2", "ext3", "ext4", "vfat")
DASHBOARD_SOCKET = "/run/tinyguy-dashboard/dashboard.sock"
KERNEL_RE = re.compile(r"[0-9][A-Za-z0-9.+_~-]{0,100}")
DAY_NAMES = {"mon": "Mon", "tue": "Tue", "wed": "Wed", "thu": "Thu", "fri": "Fri", "sat": "Sat", "sun": "Sun"}


class RebootError(Exception):
    pass


# ------------------------------------------------------------------ paths
@dataclass(frozen=True)
class Where:
    """Every file this module reads or writes. Tests use under(<folder>)."""
    boot: Path = Path("/boot")
    grub_cfg: Path = Path("/boot/grub/grub.cfg")
    grubenv: Path = Path("/boot/grub/grubenv")
    grub_dropin: Path = Path("/etc/default/grub.d/99-tinyguy.cfg")
    sysctl_file: Path = Path("/etc/sysctl.d/90-tinyguy-panic.conf")
    panic_now: Path = Path("/proc/sys/kernel/panic")
    cmdline: Path = Path("/proc/cmdline")
    boot_id: Path = Path("/proc/sys/kernel/random/boot_id")
    watchdog_dev: Path = Path("/dev/watchdog0")
    watchdog_dropin: Path = Path("/etc/systemd/system.conf.d/50-tinyguy-watchdog.conf")
    unit_dir: Path = Path("/etc/systemd/system")
    reboot_required: Path = Path("/run/reboot-required")
    reboot_pkgs: Path = Path("/run/reboot-required.pkgs")
    efivars: Path = Path("/sys/firmware/efi/efivars")
    timezone: Path = Path("/etc/timezone")
    state: Path = Path(os.environ.get("TINYGUY_REBOOT_STATE", "/var/lib/tinyguy/reboot.json"))
    notice: Path = Path(os.environ.get("TINYGUY_REBOOT_NOTICE", "/var/lib/tinyguy/reboot-notice.json"))
    serve_db: Path = Path(os.environ.get("TINYGUY_SERVE_DB", "/var/lib/tinyguy/serve.json"))
    config: Path = cfg.MACHINE_CONFIG

    @classmethod
    def under(cls, root: Path) -> "Where":
        d = cls()
        return cls(**{k: Path(root) / str(getattr(d, k)).lstrip("/") for k in d.__dataclass_fields__})


# ------------------------------------------------------------------ kernels
def version_key(release: str) -> tuple:
    """A kernel release in version order: 6.12.99+deb13-amd64 before 6.12.118+deb13-amd64.
    Each part is a number or a word; numbers sort before words at the same place."""
    return tuple((0, int(x), "") if x.isdigit() else (1, 0, x) for x in re.split(r"[.+~_-]", release))


def installed_kernels(w: Where) -> list[str]:
    """The kernels in /boot (vmlinuz-<release>), oldest first."""
    try:
        names = [p.name[len("vmlinuz-"):] for p in w.boot.glob("vmlinuz-*")]
    except OSError:
        return []
    return sorted((n for n in names if KERNEL_RE.fullmatch(n)), key=version_key)


def waiting_kernel(running: str, kernels: list[str]) -> str:
    """The newest installed kernel when it is newer than the running one, else ""."""
    if kernels and version_key(kernels[-1]) > version_key(running):
        return kernels[-1]
    return ""


# ------------------------------------------------------------------ GRUB's menu
@dataclass(frozen=True)
class Entry:
    path: str          # what grub-reboot and grub-set-default take: "<submenu id>><entry id>"
    title: str
    kernel: str        # the release its linux line boots ("" when none)
    recovery: bool


_MENU_RE = re.compile(r"""^\s*(menuentry|submenu)\s+(?:'([^']*)'|"([^"]*)")""")
_ID_RE = re.compile(r"""\$menuentry_id_option\s+(?:'([^']*)'|"([^"]*)")""")
_LINUX_RE = re.compile(r"^\s*linux(?:efi|16)?\s+(\S+)")


_UPGRADABLE = re.compile(r"^(?P<name>[^/\s]+)/(?P<suites>\S+) (?P<version>\S+) \S+ \[upgradable from: (?P<current>[^\]]+)\]")


def parse_upgradable(text: str) -> list[dict]:
    """apt list --upgradable's lines: name, the new and the installed version, and whether it
    comes from Debian's security archive."""
    out = []
    for line in text.splitlines():
        mt = _UPGRADABLE.match(line.strip())
        if mt:
            out.append({"name": mt["name"], "version": mt["version"], "current": mt["current"],
                        "security": "-security" in mt["suites"]})
    return sorted(out, key=lambda u: (not u["security"], u["name"]))

def parse_grub_cfg(text: str) -> list[Entry]:
    """The menu entries of a grub.cfg (as update-grub writes it), each with the id path
    GRUB's commands take (submenu ids, then the entry's, joined by ">") and the kernel its
    linux line boots."""
    out: list[Entry] = []
    stack: list[dict] = []          # open blocks: {"kind", "id", "title", "kernel"}
    for line in text.splitlines():
        bare = line.strip()
        if not bare or bare.startswith("#"):
            continue
        m = _MENU_RE.match(line)
        if m and bare.endswith("{"):
            ident = _ID_RE.search(line)
            stack.append({"kind": m.group(1), "title": m.group(2) if m.group(2) is not None else m.group(3),
                          "id": (ident.group(1) if ident.group(1) is not None else ident.group(2)) if ident else "",
                          "kernel": ""})
            continue
        if bare.endswith("{"):                       # if / function blocks
            stack.append({"kind": "block"})
            continue
        if bare == "}" or bare.startswith("}"):
            if not stack:
                continue
            b = stack.pop()
            if b["kind"] == "menuentry":
                subs = [x for x in stack if x["kind"] == "submenu"]
                ids = [x["id"] or x["title"] for x in subs] + [b["id"] or b["title"]]
                out.append(Entry(">".join(ids), b["title"], b["kernel"],
                                 "recovery" in b["id"] or "(recovery mode)" in b["title"]))
            continue
        lm = _LINUX_RE.match(line)
        if lm:
            for b in reversed(stack):
                if b["kind"] == "menuentry":
                    name = lm.group(1).rsplit("/", 1)[-1]
                    if name.startswith("vmlinuz-"):
                        b["kernel"] = name[len("vmlinuz-"):]
                    break
    return out


def entry_for(entries: list[Entry], kernel: str) -> str:
    """The id path of <kernel>'s normal (not recovery) entry: its own entry (in Advanced
    options, or the menu's top level without a submenu) before the menu's first "simple"
    entry, which always boots whichever kernel is newest. "" when there is none."""
    mine = [e for e in entries if e.kernel == kernel and not e.recovery]
    own = [e for e in mine if "-simple-" not in e.path.rsplit(">", 1)[-1]]
    return (own or mine or [Entry("", "", "", False)])[0].path


def read_grubenv(path: Path) -> dict[str, str]:
    try:
        text = path.read_text(errors="replace")
    except OSError:
        return {}
    return dict(line.split("=", 1) for line in text.splitlines() if "=" in line and not line.startswith("#"))


def grub_problems(w: Where, text: str | None = None) -> list[str]:
    """What keeps GRUB from trying a kernel once: no grub.cfg, a grub.cfg not written with
    the saved default and one-time entries (setup's GRUB_DEFAULT=saved), no grubenv."""
    if text is None:
        try:
            text = w.grub_cfg.read_text(errors="replace")
        except OSError:
            return [f"this machine doesn't start with GRUB ({w.grub_cfg} isn't there), so a new kernel can't be tried once"]
    out = []
    if 'set default="${saved_entry}"' not in text:
        out.append("GRUB doesn't boot the saved default (GRUB_DEFAULT=saved isn't in effect: run dev upgrade)")
    if "next_entry" not in text:
        out.append("GRUB can't boot an entry once (its configuration has no next_entry)")
    if re.search(r"^\s*savedefault\s*$", text, re.M):
        out.append("GRUB saves whichever entry boots (GRUB_SAVEDEFAULT=true), so a failed kernel would stay")
    if not w.grubenv.is_file():
        out.append(f"GRUB has no environment file ({w.grubenv}) to keep the saved default")
    return out


# ------------------------------------------------------------------ settings and the schedule
def load_settings(w: Where) -> cfg.RebootConfig:
    """[reboot] from the machine's config (defaults when there is no table, or no config)."""
    try:
        return (cfg.load(w.config) if w.config.is_file() else cfg.load()).reboot
    except (OSError, cfg.ConfigError):
        return cfg.RebootConfig()


def on_calendar(r: cfg.RebootConfig) -> str:
    """systemd's OnCalendar= for the schedule: every day, or one day a week, at the time."""
    when = f"*-*-* {r.time}:00"
    return when if r.day == "any" else f"{DAY_NAMES[r.day]} {when}"


def next_run(r: cfg.RebootConfig, now: dt.datetime) -> dt.datetime:
    """When the timer next runs, after <now> (local, naive)."""
    hh, mm = (int(x) for x in r.time.split(":"))
    for i in range(8):
        d = (now + dt.timedelta(days=i)).replace(hour=hh, minute=mm, second=0, microsecond=0)
        if d > now and (r.day == "any" or list(DAY_NAMES)[d.weekday()] == r.day):
            return d
    raise AssertionError("unreachable")


def units(r: cfg.RebootConfig) -> dict[str, str]:
    """The unit files (name -> text): the check after a restart, the scheduled restart and
    its timer."""
    return {
        "tinyguy-boot-check.service": MARK + f"""[Unit]
Description=tinyguy: check the machine after a restart; keep the new kernel or go back to the previous one
Wants=network-online.target
After=network-online.target tailscaled.service docker.service tinyguy-provision.service tinyguy-dashboard.service

[Service]
# simple, not oneshot: the boot doesn't wait for the check (up to {CHECK_FOR // 60} minutes)
Type=simple
Environment=PYTHONPATH={REPO}/lib
ExecStart=/usr/bin/python3 -m tinyguy.reboot boot-check

[Install]
WantedBy=multi-user.target
""",
        "tinyguy-reboot.service": MARK + f"""[Unit]
Description=tinyguy: restart into a newer kernel when one is waiting ([reboot] in the config)

[Service]
Type=oneshot
Environment=PYTHONPATH={REPO}/lib
ExecStart=/usr/bin/python3 -m tinyguy.reboot scheduled
""",
        "tinyguy-reboot.timer": MARK + f"""[Unit]
Description=tinyguy: the restart schedule ([reboot] in the config; the System page's Machine tab)

[Timer]
OnCalendar={on_calendar(r)}
AccuracySec=1min
# A time missed while the machine was off is not made up at the next start.
Persistent=false

[Install]
WantedBy=timers.target
""",
    }


# ------------------------------------------------------------------ the machine (commands, clock)
class Machine:
    """What restart() and boot_check() use of the machine. dry_run: commands that change
    something are printed, not run (questions still run)."""

    def __init__(self, where: Where | None = None, dry_run: bool = False, out=print):
        self.w = where or Where()
        self.dry_run = dry_run
        self.out = out

    def ask(self, args: list[str], timeout: float = 30) -> tuple[int, str]:
        """Run a command that changes nothing; (exit status, its output)."""
        try:
            r = subprocess.run(args, capture_output=True, text=True, timeout=timeout, check=False,
                               env={**os.environ, "PATH": SBIN})
        except (OSError, subprocess.TimeoutExpired) as e:
            return 127, str(e)
        return r.returncode, (r.stdout + r.stderr).strip()

    def act(self, args: list[str], timeout: float = 120) -> tuple[int, str]:
        """Run a command that changes something (printed instead in a dry run)."""
        if self.dry_run:
            self.out("would run: " + " ".join(args))
            return 0, ""
        return self.ask(args, timeout)

    def has(self, program: str) -> bool:
        return shutil.which(program, path=SBIN) is not None

    def now(self) -> float:
        return time.time()

    def local(self, t: float | None = None) -> dt.datetime:
        return dt.datetime.fromtimestamp(self.now() if t is None else t)

    def sleep(self, seconds: float) -> None:
        time.sleep(seconds)

    def release(self) -> str:
        return os.uname().release

    def boot_id(self) -> str:
        try:
            return self.w.boot_id.read_text().strip()
        except OSError:
            return ""

    def secure_boot(self) -> bool:
        try:
            for p in self.w.efivars.glob("SecureBoot-*"):
                return p.read_bytes()[-1:] == b"\x01"
        except OSError:
            pass
        return False

    def boot_free(self) -> int:
        try:
            return shutil.disk_usage(self.w.boot).free
        except OSError:
            return 0

    def boot_fs(self) -> tuple[str, str]:
        """(file system type, device) of the folder holding GRUB's environment file."""
        rc, out = self.ask(["findmnt", "-n", "-o", "FSTYPE,SOURCE", "-T", str(self.w.grubenv.parent)])
        parts = out.split() if rc == 0 else []
        return (parts[0], parts[1]) if len(parts) >= 2 else ("", "")

    def grub_text(self) -> str | None:
        try:
            return self.w.grub_cfg.read_text(errors="replace")
        except OSError:
            return None

    def upgradable(self) -> list[dict]:
        """Packages with a newer version in Debian's lists (apt list --upgradable: what the next
        apt upgrade or unattended-upgrades installs). [] when apt can't tell."""
        try:
            out = subprocess.run(["apt", "list", "--upgradable"], capture_output=True, text=True,
                                 timeout=30, env={**os.environ, "LC_ALL": "C"}).stdout
        except (OSError, subprocess.SubprocessError):
            return []
        return parse_upgradable(out)

    def timezone(self) -> str:
        try:
            return self.w.timezone.read_text().strip()
        except OSError:
            pass
        try:
            return os.readlink("/etc/localtime").split("zoneinfo/", 1)[-1]
        except OSError:
            return time.strftime("%Z")

    def write(self, path: Path, text: str, mode: int = 0o644) -> None:
        """<path> replaced in one step, root's."""
        if self.dry_run:
            self.out(f"would write {path}")
            return
        path.parent.mkdir(parents=True, exist_ok=True)
        tmp = path.with_name(f".{path.name}.tinyguy-new")
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, mode)
        with os.fdopen(fd, "w") as f:
            f.write(text)
        os.chmod(tmp, mode)
        os.replace(tmp, path)

    def remove(self, path: Path) -> None:
        if self.dry_run:
            self.out(f"would remove {path}")
            return
        path.unlink(missing_ok=True)

    # The health checks after a restart (each "" when it passes, else why not).
    def tailscale_up(self) -> str:
        rc, out = self.ask(["tailscale", "ip", "-4"], timeout=10)
        return "" if rc == 0 and out.strip() else "Tailscale has no address"

    def dashboard_up(self) -> str:
        class Conn(http.client.HTTPConnection):
            def connect(self):
                self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                self.sock.settimeout(5)
                self.sock.connect(DASHBOARD_SOCKET)
        try:
            c = Conn("dashboard", timeout=5)
            c.request("GET", "/api/state")
            status = c.getresponse().status
            c.close()
        except (OSError, http.client.HTTPException):
            return "the dashboard doesn't answer on its socket"
        return "" if status < 500 else f"the dashboard answers {status}"

    def unit_active(self, unit: str) -> bool:
        return self.ask(["systemctl", "is-active", "-q", unit], timeout=10)[0] == 0

    def edge_up(self) -> str:
        rc, out = self.ask(["docker", "ps", "-q", "--filter", "label=com.docker.compose.project=edge",
                            "--filter", "label=com.docker.compose.service=caddy", "--filter", "status=running"])
        return "" if rc == 0 and out.strip() else "the edge web server (Caddy) isn't running"

    def listeners(self, port: int) -> list[int]:
        from .provision import port_listeners
        return port_listeners(port)


# ------------------------------------------------------------------ state
def read_state(w: Where) -> dict:
    try:
        d = json.loads(w.state.read_text())
        return d if isinstance(d, dict) else {}
    except (OSError, ValueError):
        return {}


def read_notice_file(w: Where) -> dict:
    try:
        d = json.loads(w.notice.read_text())
        return d if isinstance(d, dict) else {}
    except (OSError, ValueError):
        return {}


def save_state(m: Machine, st: dict) -> None:
    """reboot.json (root, 600), and reboot-notice.json (644): the parts everyone's notice
    needs, without names."""
    if m.dry_run:
        return
    st["history"] = st.get("history", [])[-HISTORY:]
    pub = {"skip": st.get("skip", "")}
    if st.get("pending"):
        pub["pending"] = {k: st["pending"].get(k) for k in ("at", "kernel")}
    a = st.get("attempt")
    if a and a.get("boot_id") == m.boot_id():
        pub["restarting"] = a.get("started")
        pub["boot_id"] = a.get("boot_id")         # the boot being left: the notice ends with it
    m.write(m.w.state, json.dumps(st, indent=1, sort_keys=True), 0o600)
    m.write(m.w.notice, json.dumps(pub, sort_keys=True), 0o644)


def audit(action: str, detail: str, actor: str, m: Machine | None = None) -> None:
    """In the helper's audit log (journal tag tinyguy-users), as its other changes."""
    if m is not None and m.dry_run:
        m.out(f"would record: reboot {action} {detail} by={actor or '?'}")
        return
    subprocess.run(["logger", "-t", "tinyguy-users", "--", f"reboot {action} {detail} by={actor or '?'}"],
                   check=False, timeout=5)


def tell_admins(m: Machine, subject: str, body: str) -> str:
    """E-mail the admins (mail.py's recipients), when mail is set up. Returns a note."""
    from . import mail
    env = mail.read_env()
    if not mail.configured(env):
        return "mail isn't set up: no e-mail sent"
    if m.dry_run:
        m.out(f"would e-mail {', '.join(mail.recipients(env))}: {subject}")
        return ""
    try:
        mail.send(mail.recipients(env), f"{socket.gethostname()}: {subject}", body, env)
    except (mail.MailError, OSError, subprocess.SubprocessError) as e:
        return f"the e-mail wasn't sent: {e}"
    return ""


# ------------------------------------------------------------------ before a restart
def checks(m: Machine, target: str, running: str, entries: list[Entry] | None = None) -> list[str]:
    """Why the machine shouldn't restart into <target> now ([] when it can)."""
    from . import upgrade as up
    w = m.w
    text = m.grub_text()
    problems = grub_problems(w, text)
    if up.read_state().get("running"):
        problems.append("an upgrade of Tiny Guy is running")
    if text is None:
        return problems
    for p in ("grub-reboot", "grub-set-default", "grub-editenv"):
        if not m.has(p):
            problems.append(f"{p} isn't installed")
    fstype, device = m.boot_fs()
    if fstype not in GRUB_WRITABLE or device.startswith("/dev/mapper/") or device.startswith("/dev/md"):
        # GRUB clears a one-time entry by writing its environment file while it starts; on
        # these it can't, and the new kernel would start every time.
        problems.append(f"GRUB can't write its environment file on {device or '?'} ({fstype or 'unknown'}), "
                        f"so a kernel can't be tried for one boot only")
    entries = parse_grub_cfg(text) if entries is None else entries
    if not entry_for(entries, running):
        problems.append(f"GRUB's menu has no entry for the running kernel {running} (update-grub)")
    if target != running and not entry_for(entries, target):
        problems.append(f"GRUB's menu has no entry for kernel {target} (update-grub)")
    vmlinuz, initrd = w.boot / f"vmlinuz-{target}", w.boot / f"initrd.img-{target}"
    for f, what in ((vmlinuz, "kernel image"), (initrd, "initramfs")):
        try:
            if f.stat().st_size == 0:
                problems.append(f"the {what} {f} is empty")
        except OSError:
            problems.append(f"the {what} {f} isn't there")
    sizes = []
    for f in w.boot.glob("initrd.img-*"):
        try:
            sizes.append(f.stat().st_size)
        except OSError:
            pass
    need = int(max(sizes, default=64 << 20) * 1.2)
    free = m.boot_free()
    if free < need:
        problems.append(f"/boot has {free >> 20} MB free; another initramfs needs about {need >> 20} MB")
    if m.secure_boot() and vmlinuz.exists():
        why = signed(m, vmlinuz)
        if why:
            problems.append(why)
    return problems


def signed(m: Machine, vmlinuz: Path) -> str:
    """"" when the kernel image is signed (Secure Boot would refuse an unsigned one)."""
    if m.has("sbverify"):
        rc, out = m.ask(["sbverify", "--list", str(vmlinuz)])
        if rc == 0 and re.search(r"^signature \d+", out, re.M):
            return ""
        return f"Secure Boot is on and {vmlinuz} isn't signed (sbverify --list)"
    rc, out = m.ask(["dpkg-query", "-S", str(vmlinuz)])
    pkg = out.split(":", 1)[0].strip() if rc == 0 else ""
    if not pkg:
        return f"Secure Boot is on and {vmlinuz} isn't from a package (sbverify isn't installed to check its signature)"
    rc, source = m.ask(["dpkg-query", "-W", "-f", "${source:Package}", pkg])
    if rc == 0 and source.strip().startswith("linux-signed") and not pkg.endswith("-unsigned"):
        return ""
    return f"Secure Boot is on and {pkg} isn't one of Debian's signed kernel packages"


def needed(m: Machine) -> tuple[bool, str]:
    """(a scheduled restart is due, the kernel it would use): Debian says a restart is needed
    and a newer kernel than the running one is installed."""
    kernel = waiting_kernel(m.release(), installed_kernels(m.w))
    return m.w.reboot_required.exists() and bool(kernel), kernel


def running_sites(m: Machine) -> list[dict]:
    """The sites whose port has a listener now (each with its person's uid)."""
    try:
        sites = json.loads(m.w.serve_db.read_text()).get("sites", {})
    except (OSError, ValueError, AttributeError):
        return []
    out = []
    for label, s in sorted(sites.items()):
        try:
            port = int(s.get("port"))
        except (TypeError, ValueError):
            continue
        if m.listeners(port):
            out.append({"site": label, "port": port})
    return out


def restart(m: Machine, actor: str, kind: str) -> dict:
    """The one restart: checks, record, GRUB (saved default = this kernel, the new one once),
    e-mail, audit, then `systemctl reboot`. kind: "now" (an admin) or "schedule". Returns
    {"ok", "kernel", "problems"}; with problems, nothing was changed but the record."""
    w = m.w
    running = m.release()
    target = waiting_kernel(running, installed_kernels(w)) or running
    st = read_state(w)
    entries = parse_grub_cfg(m.grub_text() or "")
    problems = checks(m, target, running, entries)
    why = busy(m, {**st, "pending": None})
    if why:
        problems.append(why)
    elif st.get("attempt"):       # its check never recorded a result (the hour in busy() has passed)
        old = st.pop("attempt")
        st.setdefault("history", []).append({**_result(old, "unknown", ["the check after the restart didn't finish"]),
                                             "finished": int(m.now())})
    started = int(m.now())
    if problems:
        hist = st.setdefault("history", [])
        last = hist[-1] if hist else {}
        hist.append({"kernel": target, "previous": running, "result": "not started", "reasons": problems,
                     "actor": actor, "kind": kind, "started": started, "finished": started})
        save_state(m, st)
        audit("refused", f"kernel={target} reasons={'; '.join(problems)}", actor, m)
        if kind == "schedule" and (last.get("result"), last.get("kernel"), last.get("reasons")) != \
                ("not started", target, problems):        # once, not every night
            note = tell_admins(m, f"not restarting into kernel {target}",
                               f"The scheduled restart into kernel {target} didn't start:\n"
                               + "".join(f"  - {p}\n" for p in problems)
                               + "It tries again at the next scheduled time.\n")
            if note:
                m.out(note)
        return {"ok": False, "kernel": target, "problems": problems}
    sites = running_sites(m)
    attempt = {"id": uuid.uuid4().hex[:12], "kernel": target, "previous": running, "actor": actor, "kind": kind,
               "started": started, "boot_id": m.boot_id(), "stage": "trying", "sites": sites}
    st["attempt"] = attempt
    st.pop("pending", None)
    save_state(m, st)
    rc, out = m.act(["grub-set-default", entry_for(entries, running)])
    if rc == 0 and target != running:
        rc, out = m.act(["grub-reboot", entry_for(entries, target)])
    if rc:
        st.pop("attempt", None)
        why = [f"GRUB's boot entries couldn't be set: {out[-300:]}"]
        st.setdefault("history", []).append({**_result(attempt, "not started", why), "finished": int(m.now())})
        save_state(m, st)
        audit("refused", f"kernel={target} reasons={why[0]}", actor, m)
        return {"ok": False, "kernel": target, "problems": why}
    who = "the schedule" if kind == "schedule" else actor
    change = f"to use kernel {target} (running {running})" if target != running else f"with the same kernel {running}"
    note = tell_admins(m, f"restarting {change}",
                       f"This machine is restarting now {change}.\nStarted by: {who}.\n"
                       + (f"The new kernel is used for this boot only. After the restart, Tiny Guy checks Tailscale, "
                          f"the dashboard, the account helper and the web server, keeps the new kernel when they all "
                          f"come back, and restarts into {running} when they don't. It also reports which of the "
                          f"{len(sites)} running site(s) don't come back.\n"
                          if target != running else ""))
    audit("start", f"kernel={target} previous={running} sites={len(sites)} kind={kind}", actor, m)
    if note:
        m.out(note)
    m.act(["systemctl", "reboot"])
    return {"ok": True, "kernel": target, "problems": []}


def busy(m: Machine, st: dict) -> str:
    """Why another restart can't start now ("" when it can): a restart this boot started, or
    one whose check after the restart is still running (within the last hour)."""
    a = st.get("attempt")
    if a and (a.get("boot_id") == m.boot_id() or m.now() - a.get("started", 0) < 3600):
        return "a restart is already in progress"
    if st.get("pending"):
        return "a restart is already counting down"
    return ""


def _result(a: dict, result: str, reasons: list[str]) -> dict:
    return {"kernel": a.get("kernel", ""), "previous": a.get("previous", ""), "result": result, "reasons": reasons,
            "actor": a.get("actor", ""), "kind": a.get("kind", ""), "started": a.get("started", 0)}


# ------------------------------------------------------------------ after a restart
def health(m: Machine, sites: list[dict]) -> list[str]:
    """What of the machine's own services isn't back yet ([] when all are): Tailscale, the
    dashboard, the account helper, the edge web server (which runs in Docker, so a kernel
    that breaks Docker shows here). These decide whether a new kernel is kept. Sites are
    reported by sites_down(), never a reason to go back: a site can fail for its own reasons."""
    out = [x for x in (m.tailscale_up(), m.dashboard_up()) if x]
    if not m.unit_active("tinyguy-provision.service"):
        out.append("the account helper (tinyguy-provision) isn't running")
    edge = m.edge_up()
    if edge:
        out.append(edge)
    return out


def sites_down(m: Machine, sites: list[dict]) -> list[str]:
    """Sites that were running before the restart and aren't running again."""
    return [s["site"] for s in sites if not m.listeners(int(s["port"]))]


def boot_check(m: Machine) -> str:
    """tinyguy-boot-check.service: the result of the restart this boot follows (see the
    module's docstring). Returns what it did, in a line."""
    w = m.w
    st = read_state(w)
    a = st.get("attempt")
    if not a:
        return "no restart to check"
    if a.get("boot_id") == m.boot_id():
        if m.now() - a.get("started", 0) > 3600:      # the restart never happened
            st.pop("attempt")
            st.setdefault("history", []).append({**_result(a, "not started", ["the machine didn't restart"]),
                                                 "finished": int(m.now())})
            save_state(m, st)
            return "the restart didn't happen; recorded"
        return "the restart hasn't happened yet"
    running = m.release()
    entries = parse_grub_cfg(m.grub_text() or "")
    notes = []
    if read_grubenv(w.grubenv).get("next_entry"):
        # GRUB didn't clear the one-time entry: clear it, so the next start uses the saved one.
        m.act(["grub-editenv", str(w.grubenv), "unset", "next_entry"])
        notes.append("GRUB hadn't cleared its one-time entry (cleared now)")
    if a.get("stage") == "reverting":
        reasons = list(a.get("reasons", [])) + notes
        if running != a.get("previous"):
            reasons.append(f"after going back, the machine runs {running}, not {a.get('previous')}")
        return _finish(m, st, a, "reverted", reasons)
    if a["kernel"] != a["previous"] and running == a["previous"]:
        return _finish(m, st, a, "reverted", [f"kernel {a['kernel']} didn't finish starting: the machine started again "
                                              f"with {running} (the watchdog or the panic setting restarted it)"]
                       + notes)
    end = m.now() + CHECK_FOR
    missing = health(m, a.get("sites", []))
    while missing and m.now() < end:
        m.sleep(CHECK_EVERY)
        missing = health(m, a.get("sites", []))
    if not missing:
        result_notes = []
        if running != a["previous"]:      # kept first: waiting for the sites below doesn't hold it up
            mine = entry_for(entries, running)
            rc, out = m.act(["grub-set-default", mine]) if mine else (1, "no menu entry for it")
            if rc:
                result_notes.append(f"everything came back, but GRUB's saved default couldn't be set to "
                                    f"{running} ({out[-200:]}): the next start uses {a['previous']}")
        # People's sites start after the machine's own services (their user managers, Docker):
        # they get the rest of the 10 minutes before one is reported as not running again.
        down = sites_down(m, a.get("sites", []))
        while down and m.now() < end:
            m.sleep(CHECK_EVERY)
            down = sites_down(m, a.get("sites", []))
        if down:          # reported (the result and the admins' e-mail), not a reason to go back
            notes.append(f"site(s) not running again after 10 minutes: {', '.join(down)} (see each site's Logs)")
        return _finish(m, st, a, "kept", result_notes + notes)
    if running == a["previous"]:                      # the same kernel: nothing to go back to
        return _finish(m, st, a, "failed", missing + notes)
    a.update(stage="reverting", reasons=missing + notes)
    st["attempt"] = a
    save_state(m, st)
    prev = entry_for(entries, a["previous"])
    if prev:                  # (set before the restart already; never entry 0, the newest kernel)
        m.act(["grub-set-default", prev])
    audit("revert", f"kernel={running} back-to={a['previous']} reasons={'; '.join(missing)}", a.get("actor", ""), m)
    m.act(["systemctl", "reboot"])
    return f"going back to {a['previous']}: {'; '.join(missing)}"


def _finish(m: Machine, st: dict, a: dict, result: str, reasons: list[str]) -> str:
    st.pop("attempt", None)
    rec = {**_result(a, result, reasons), "finished": int(m.now()), "running": m.release()}
    st.setdefault("history", []).append(rec)
    save_state(m, st)
    audit("result", f"{result} kernel={a.get('kernel')} running={m.release()}"
                    + (f" reasons={'; '.join(reasons)}" if reasons else ""), a.get("actor", ""), m)
    words = {"kept": f"kept kernel {m.release()}", "reverted": f"went back to kernel {m.release()}",
             "failed": f"restarted with kernel {m.release()}, and something didn't come back"}[result]
    body = f"After the restart, this machine {words}.\n"
    if reasons:
        body += "Why:\n" + "".join(f"  - {r}\n" for r in reasons)
    body += f"Started by: {'the schedule' if a.get('kind') == 'schedule' else a.get('actor', '?')}.\n"
    note = tell_admins(m, words, body)
    if note:
        m.out(note)
    return f"{result}: {words}" + (f" ({'; '.join(reasons)})" if reasons else "")


# ------------------------------------------------------------------ the schedule, Reboot now
def scheduled(m: Machine) -> str:
    """tinyguy-reboot.service: restart when [reboot] auto is on, tonight isn't cancelled, and
    a newer kernel waits."""
    r = load_settings(m.w)
    if not r.auto:
        return "automatic restarts are off ([reboot] auto = false)"
    st = read_state(m.w)
    today = m.local().date().isoformat()
    if st.get("skip") == today:
        st["skip"] = ""
        save_state(m, st)
        audit("skipped", f"date={today} (cancelled by an admin)", "schedule", m)
        return f"tonight's restart was cancelled ({today})"
    due, kernel = needed(m)
    if not due:
        return "no restart needed" + (f" (kernel {kernel} is installed, but Debian doesn't ask for a restart)"
                                      if kernel else "")
    target = waiting_kernel(m.release(), installed_kernels(m.w))
    if target and any(h.get("kernel") == target and h.get("result") == "reverted" for h in st.get("history", [])):
        # it failed once: trying it every night would restart the machine twice a night for nothing
        return (f"kernel {target} didn't work here before (the machine went back): the schedule doesn't try it "
                "again; an admin can with Reboot now, or a newer kernel is tried when it arrives")
    res = restart(m, "schedule", "schedule")
    return (f"{'dry run: would restart' if m.dry_run else 'restarting'} into {res['kernel']}" if res["ok"]
            else f"not restarting into {res['kernel']}: {'; '.join(res['problems'])}")


def reboot_now_due(m: Machine) -> str:
    """Reboot now's countdown unit, when it ends: the restart, unless it was cancelled."""
    st = read_state(m.w)
    p = st.get("pending")
    if not p:
        return "no restart pending (cancelled)"
    res = restart(m, str(p.get("actor", "")), "now")
    if not res["ok"]:
        st = read_state(m.w)
        st.pop("pending", None)
        save_state(m, st)
    return (f"restarting into {res['kernel']}" if res["ok"]
            else f"not restarting: {'; '.join(res['problems'])}")


def start_now(m: Machine, actor: str, delay: int = NOW_DELAY) -> dict:
    """Reboot now: the checks, then a countdown (a transient unit) after which the machine
    restarts; everyone's dashboard shows the time meanwhile. Raises RebootError with the
    reasons when it can't."""
    running = m.release()
    target = waiting_kernel(running, installed_kernels(m.w)) or running
    st = read_state(m.w)
    why = busy(m, st)
    if why:
        raise RebootError(why)
    problems = checks(m, target, running)
    if problems:
        audit("refused", f"kernel={target} reasons={'; '.join(problems)}", actor, m)
        raise RebootError("; ".join(problems))
    at = int(m.now()) + delay
    st["pending"] = {"at": at, "actor": actor, "kernel": target, "previous": running}
    save_state(m, st)
    rc, out = m.act(["systemd-run", "--quiet", "--collect", f"--unit={NOW_UNIT}", f"--on-active={delay}",
                     f"--setenv=PYTHONPATH={REPO / 'lib'}", "/usr/bin/python3", "-m", "tinyguy.reboot", "now"])
    if rc:
        st.pop("pending", None)
        save_state(m, st)
        raise RebootError("the countdown didn't start: " + out[-200:])
    audit("now", f"kernel={target} previous={running} at={at}", actor, m)
    return {"at": at, "kernel": target, "previous": running}


def cancel(m: Machine, actor: str, undo: bool = False) -> str:
    """Cancel: a counting-down Reboot now stops; otherwise the next scheduled run is
    skipped (undo: no longer skipped)."""
    st = read_state(m.w)
    if undo:
        st["skip"] = ""
        save_state(m, st)
        audit("uncancel", "", actor, m)
        return "the next scheduled restart will happen"
    if st.get("pending"):
        m.act(["systemctl", "stop", f"{NOW_UNIT}.timer", f"{NOW_UNIT}.service"])
        st.pop("pending")
        save_state(m, st)
        audit("cancel", "reboot-now", actor, m)
        return "the restart was cancelled"
    r = load_settings(m.w)
    day = next_run(r, m.local()).date().isoformat()
    st["skip"] = day
    save_state(m, st)
    audit("cancel", f"scheduled date={day}", actor, m)
    return f"the scheduled restart on {day} won't happen"


def write_timer(m: Machine, r: cfg.RebootConfig) -> list[str]:
    """The timer file for <r>, and the timer on (auto) or off. Returns what changed."""
    done = []
    path = m.w.unit_dir / "tinyguy-reboot.timer"
    text = units(r)["tinyguy-reboot.timer"]
    try:
        same = path.read_text() == text
    except OSError:
        same = False
    if not same:
        m.write(path, text)
        m.act(["systemctl", "daemon-reload"])
        done.append(f"wrote {path} ({on_calendar(r)})")
    rc, _ = m.ask(["systemctl", "is-enabled", "-q", "tinyguy-reboot.timer"])
    if r.auto and (rc or not same):
        m.act(["systemctl", "enable", "-q", "tinyguy-reboot.timer"])
        m.act(["systemctl", "restart", "tinyguy-reboot.timer"])
        done.append("automatic restarts on")
    elif not r.auto and rc == 0:
        m.act(["systemctl", "disable", "--now", "-q", "tinyguy-reboot.timer"])
        done.append("automatic restarts off")
    return done


# ------------------------------------------------------------------ what the pages show
def notice(w: Where, r: cfg.RebootConfig, release: str, now: float) -> dict:
    """Everyone's dashboard notice ({} when none): a Reboot now counting down, a restart in
    progress, or a scheduled restart within NOTICE_HOURS. Read by the dashboard (the
    machine account): the notice file, the config, /boot and /run only."""
    pub = read_notice_file(w)
    p = pub.get("pending")
    if isinstance(p, dict) and isinstance(p.get("at"), (int, float)) and p["at"] > now - 600:
        return {"kind": "now", "at": int(p["at"]), "kernel": str(p.get("kernel") or ""), "running": release}
    try:
        boot_id = w.boot_id.read_text().strip()
    except OSError:
        boot_id = ""
    if isinstance(pub.get("restarting"), (int, float)) and now - pub["restarting"] < 600 \
            and pub.get("boot_id") == boot_id:
        return {"kind": "restarting", "at": int(pub["restarting"]), "kernel": "", "running": release}
    kernel = waiting_kernel(release, installed_kernels(w))
    if not r.auto or not kernel or not w.reboot_required.exists():
        return {}
    at = next_run(r, dt.datetime.fromtimestamp(now))
    if pub.get("skip") == at.date().isoformat() or at.timestamp() - now > NOTICE_HOURS * 3600:
        return {}
    return {"kind": "schedule", "at": int(at.timestamp()), "kernel": kernel, "running": release}


def watchdog_facts(m: Machine) -> dict:
    rc, out = m.ask(["systemctl", "show", "-p", "RuntimeWatchdogUSec", "-p", "RebootWatchdogUSec"], timeout=10)
    vals = dict(line.split("=", 1) for line in out.splitlines() if "=" in line) if rc == 0 else {}
    return {"device": m.w.watchdog_dev.exists(), "runtime": vals.get("RuntimeWatchdogUSec", ""),
            "reboot": vals.get("RebootWatchdogUSec", ""), "ours": m.w.watchdog_dropin.is_file()}


def status(m: Machine, r: cfg.RebootConfig | None = None) -> dict:
    """What System settings → Machine shows (the root helper's reboot_get)."""
    w = m.w
    r = r or load_settings(w)
    running = m.release()
    kernels = installed_kernels(w)
    waiting = waiting_kernel(running, kernels)
    st = read_state(w)
    text = m.grub_text()
    env = read_grubenv(w.grubenv)
    entries = parse_grub_cfg(text or "")
    saved = env.get("saved_entry", "")
    saved_kernel = next((e.kernel for e in entries if saved and (e.path == saved or e.path.endswith(">" + saved)
                                                                 or e.title == saved)), "")
    try:
        panic = w.panic_now.read_text().strip()
    except OSError:
        panic = ""
    try:
        cmdline = w.cmdline.read_text()
    except OSError:
        cmdline = ""
    pkgs = []
    try:
        pkgs = w.reboot_pkgs.read_text().split()
    except OSError:
        pass
    a = st.get("attempt")
    nxt = next_run(r, m.local())
    return {
        "running": running, "kernels": kernels, "waiting": waiting,
        "reboot_required": w.reboot_required.exists(), "reboot_pkgs": pkgs[:20],
        "needed": w.reboot_required.exists() or bool(waiting),
        "settings": {"auto": r.auto, "day": r.day, "time": r.time}, "on_calendar": on_calendar(r),
        "next_run": int(nxt.timestamp()) if r.auto else None, "next_date": nxt.date().isoformat(),
        "skip": st.get("skip", "") if st.get("skip", "") >= m.local().date().isoformat() else "",
        "timezone": m.timezone(),
        "pending": st.get("pending"),
        "attempt": {k: a.get(k) for k in ("kernel", "previous", "actor", "kind", "started", "stage")} if a else None,
        "history": list(reversed(st.get("history", [])))[:10],
        "watchdog": watchdog_facts(m),
        "panic": {"sysctl": panic, "cmdline": bool(re.search(r"(^|\s)panic=\d+", cmdline)),
                  "ours": w.sysctl_file.is_file()},
        "grub": {"problems": grub_problems(w, text), "saved_entry": saved, "saved_kernel": saved_kernel,
                 "secure_boot": m.secure_boot()},
        "checks": checks(m, waiting or running, running, entries),
        "updates": m.upgradable(),
    }


# ------------------------------------------------------------------ setup (base.sh)
GRUB_DROPIN_TEXT = MARK + f"""# The saved entry is the one every boot uses (grub-set-default); a new kernel is tried for one
# boot (grub-reboot) and becomes the saved entry only once the check after the restart passes.
GRUB_DEFAULT=saved
GRUB_SAVEDEFAULT=false
# Restart {PANIC_SECONDS} seconds after a kernel panic, also one before sysctl settings apply.
case " $GRUB_CMDLINE_LINUX_DEFAULT " in
  *" panic="*) ;;
  *) GRUB_CMDLINE_LINUX_DEFAULT="${{GRUB_CMDLINE_LINUX_DEFAULT:+$GRUB_CMDLINE_LINUX_DEFAULT }}panic={PANIC_SECONDS}" ;;
esac
"""
SYSCTL_TEXT = MARK + f"# Restart {PANIC_SECONDS} seconds after a kernel panic.\nkernel.panic = {PANIC_SECONDS}\n"
WATCHDOG_TEXT = MARK + f"""# The hardware watchdog: a machine that hangs for {WATCHDOG_RUNTIME} restarts by itself, and a
# restart that hangs is forced after {WATCHDOG_REBOOT}.
[Manager]
RuntimeWatchdogSec={WATCHDOG_RUNTIME}
RebootWatchdogSec={WATCHDOG_REBOOT}
"""


def _same(path: Path, text: str) -> bool:
    try:
        return path.read_text() == text
    except OSError:
        return False


def setup(m: Machine, check: bool = False) -> list[str]:
    """The machine's side (module docstring). Lines for base.sh: "ok ...", "would ...",
    "note ...", "NOT OK: ..." or what was done."""
    w = m.w
    out: list[str] = []
    m.dry_run = m.dry_run or check

    # GRUB: the saved default, one-time entries, panic= on the command line.
    text = m.grub_text()
    if text is None:
        out.append(f"note no GRUB on this machine ({w.grub_cfg} isn't there): restarts into a new kernel are refused")
    elif not m.has("update-grub"):
        out.append("NOT OK: update-grub isn't installed: restarts into a new kernel are refused")
    else:
        old = w.grub_dropin.read_text() if w.grub_dropin.is_file() else None
        fresh = old != GRUB_DROPIN_TEXT
        stale = bool(grub_problems(w, text)) or not re.search(r"^\s*linux\s.*\spanic=\d+", text, re.M)
        if fresh or stale:
            if check:
                out.append(f"would write {w.grub_dropin} and run update-grub (saved default, panic={PANIC_SECONDS})")
            else:
                m.write(w.grub_dropin, GRUB_DROPIN_TEXT)
                rc, msg = m.act(["update-grub"], timeout=300)
                if rc:
                    if old is None:
                        m.remove(w.grub_dropin)
                    else:
                        m.write(w.grub_dropin, old)
                    m.act(["update-grub"], timeout=300)
                    out.append(f"NOT OK: update-grub failed, {w.grub_dropin} put back: {msg[-300:]}")
                else:
                    out.append(f"GRUB: boots the saved entry; panic={PANIC_SECONDS} on the kernel command line "
                               f"({w.grub_dropin}, update-grub)")
                text = m.grub_text() or ""
        else:
            out.append(f"ok GRUB boots the saved entry, panic={PANIC_SECONDS} ({w.grub_dropin})")
        entries = parse_grub_cfg(text)
        saved = read_grubenv(w.grubenv).get("saved_entry", "")
        known = saved and any(e.path == saved or e.path.endswith(">" + saved) or e.title == saved for e in entries)
        mine = entry_for(entries, m.release())
        if known:
            out.append(f"ok GRUB's saved entry: {saved}")
        elif not mine:
            out.append(f"NOT OK: GRUB's menu has no entry for the running kernel {m.release()}")
        elif check:
            out.append(f"would set GRUB's saved entry to the running kernel {m.release()}")
        else:
            rc, msg = m.act(["grub-set-default", mine])
            out.append(f"GRUB's saved entry: the running kernel {m.release()}" if rc == 0
                       else f"NOT OK: grub-set-default failed: {msg[-200:]}")

    # The panic setting.
    if _same(w.sysctl_file, SYSCTL_TEXT):
        out.append(f"ok kernel.panic = {PANIC_SECONDS} ({w.sysctl_file})")
    elif check:
        out.append(f"would write {w.sysctl_file} (kernel.panic = {PANIC_SECONDS})")
    else:
        m.write(w.sysctl_file, SYSCTL_TEXT)
        rc, msg = m.act(["sysctl", "-q", "-p", str(w.sysctl_file)])
        out.append(f"kernel.panic = {PANIC_SECONDS} ({w.sysctl_file})" if rc == 0
                   else f"note wrote {w.sysctl_file}; it applies at the next start (sysctl: {msg[-120:]})")

    # The hardware watchdog.
    if w.watchdog_dev.exists():
        if _same(w.watchdog_dropin, WATCHDOG_TEXT):
            out.append(f"ok hardware watchdog: RuntimeWatchdogSec={WATCHDOG_RUNTIME} ({w.watchdog_dropin})")
        elif check:
            out.append(f"would write {w.watchdog_dropin} (RuntimeWatchdogSec={WATCHDOG_RUNTIME})")
        else:
            m.write(w.watchdog_dropin, WATCHDOG_TEXT)
            m.act(["systemctl", "daemon-reexec"])
            out.append(f"hardware watchdog: RuntimeWatchdogSec={WATCHDOG_RUNTIME}, RebootWatchdogSec={WATCHDOG_REBOOT} "
                       f"({w.watchdog_dropin})")
    else:
        if w.watchdog_dropin.is_file():
            if check:
                out.append(f"would remove {w.watchdog_dropin} (no {w.watchdog_dev})")
            else:
                m.remove(w.watchdog_dropin)
                m.act(["systemctl", "daemon-reexec"])
                out.append(f"removed {w.watchdog_dropin} (no {w.watchdog_dev})")
        out.append(f"note no hardware watchdog ({w.watchdog_dev}): a hung machine needs a person; "
                   f"a panic restarts it, and a new kernel is checked after each restart")

    # The units.
    r = load_settings(w)
    changed = False
    for name, text_ in units(r).items():
        if name == "tinyguy-reboot.timer":            # write_timer, below: it also turns it on or off
            continue
        path = w.unit_dir / name
        if _same(path, text_):
            continue
        if check:
            out.append(f"would install {path}")
            continue
        m.write(path, text_)
        changed = True
        out.append(f"installed {path}")
    if changed:
        m.act(["systemctl", "daemon-reload"])
    if check:
        if not _same(w.unit_dir / "tinyguy-reboot.timer", units(r)["tinyguy-reboot.timer"]):
            out.append(f"would install {w.unit_dir / 'tinyguy-reboot.timer'}")
    else:
        if m.ask(["systemctl", "is-enabled", "-q", "tinyguy-boot-check.service"])[0]:
            m.act(["systemctl", "enable", "-q", "tinyguy-boot-check.service"])
            out.append("enabled tinyguy-boot-check.service (the check after a restart)")
        done = write_timer(m, r)
        out += done
        if not done:
            out.append(f"ok restart schedule: {'on, ' + on_calendar(r) if r.auto else 'off'}")
    return out


# ------------------------------------------------------------------ command line
def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="tinyguy-reboot")
    ap.add_argument("what", choices=["setup", "scheduled", "now", "boot-check", "status"])
    ap.add_argument("--check", action="store_true", help="setup: report only")
    ap.add_argument("--dry-run", action="store_true", help="print what would be done; change nothing")
    a = ap.parse_args(argv)
    if os.geteuid() != 0 and a.what != "status" and not (a.dry_run or a.check):
        print("tinyguy.reboot runs as root (its units, the root helper, setup/base.sh).", file=sys.stderr)
        return 2
    m = Machine(dry_run=a.dry_run)
    if a.what == "setup":
        for line in setup(m, check=a.check):
            print(line)
        return 0
    if a.what == "status":
        print(json.dumps(status(m), indent=1))
        return 0
    if a.what == "scheduled":
        print(scheduled(m))
        return 0
    if a.what == "now":
        print(reboot_now_due(m))
        return 0
    print(boot_check(m))
    return 0


if __name__ == "__main__":
    sys.exit(main())
