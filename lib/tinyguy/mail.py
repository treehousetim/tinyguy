"""E-mail from a machine: alerts to its admins, and invitations. Through Resend.

    dev mail setup [--alerts-to a@x,b@y] [--new-key]   once per machine (root)
    dev mail status                                     what's set up
    dev mail test [address]                             send one test message

How it fits together
  - The machine's config names the sending domain: `mail_domain = "example.com"`.
  - `setup` takes a Resend *full-access* key once (typed, hidden, never stored):
      it adds the domain to Resend (or finds it), puts Resend's DKIM/SPF records in
      DNS through the [dns] provider's API (same credentials as `dev dns`; with a
      provider tinyguy has no records client for, it prints them to create by hand),
      asks Resend to verify, and makes a
      *sending-only* key limited to that domain. That one is kept, in
      /etc/tinyguy/mail.env (root, 600), with MAIL_FROM and ALERTS_TO.
  - `apply` (run by setup/base.sh, so every machine and every `dev upgrade` gets it)
    writes the system side: msmtp as /usr/sbin/sendmail, relaying to
    smtp.resend.com with that key; /etc/aliases sending root's mail to ALERTS_TO
    (smartd's disk warnings, unattended-upgrades errors); and an OnFailure= hook on
    the services that matter, so a crash or a Wi-Fi interface going down e-mails the
    admins (tinyguy-alert@.service, at most one message per unit per hour).
  - `daily` (tinyguy-mail-daily.timer): certificate expiry and disk space.
  - Invitations: the Users page can e-mail one, through the root helper.

Only root can send: /etc/msmtprc and mail.env are root-only, so the people
working on the machine can't use it to send mail.
"""

from __future__ import annotations

import argparse
import getpass
import json
import os
import shutil
import socket
import ssl
import subprocess
import sys
import time
import urllib.error
import urllib.request
from email.message import EmailMessage
from email.utils import formataddr, formatdate, make_msgid
from pathlib import Path

from . import config as cfg

MAIL_ENV = Path("/etc/tinyguy/mail.env")
MSMTPRC = Path("/etc/msmtprc")
ALIASES = Path("/etc/aliases")
APT_CONF = Path("/etc/apt/apt.conf.d/52tinyguy-mail")
UNIT_DIR = Path("/etc/systemd/system")
ALERT_UNIT = "tinyguy-alert@.service"
DAILY_UNIT = "tinyguy-mail-daily"
STAMP_DIR = Path("/run/tinyguy-alert")
REPO = Path(__file__).resolve().parents[2]
SENDMAIL = "/usr/sbin/sendmail"
API = "https://api.resend.com"
UA = "tinyguy/1"
MARK = "# Written by Tiny Guy (lib/tinyguy/mail.py): edit that, not this file.\n"

# Services whose failure e-mails the admins. Templates cover every instance.
WATCHED = [
    "ifup@.service",                 # Wi-Fi / Ethernet
    "tailscaled.service", "ssh.service", "docker.service", "smartmontools.service",
    "tinyguy-dashboard.service", "tinyguy-term.service", "tinyguy-term@.service",
    "tinyguy-provision.service",
]
DROPIN_NAME = "50-tinyguy-alert.conf"
ALERT_EVERY = 3600                   # seconds between alerts for the same unit
CERT_WARN_DAYS = 14
DISK_WARN_PCT = 90


class MailError(RuntimeError):
    pass


# ------------------------------------------------------------------ settings

def read_env(path: Path = MAIL_ENV) -> dict[str, str]:
    try:
        text = path.read_text()
    except (FileNotFoundError, PermissionError):
        return {}
    out = {}
    for line in text.splitlines():
        if "=" in line and not line.lstrip().startswith("#"):
            k, v = line.split("=", 1)
            out[k.strip()] = v.strip().strip('"')
    return out


def configured(env: dict[str, str] | None = None) -> bool:
    env = read_env() if env is None else env
    return bool(env.get("RESEND_API_KEY") and env.get("MAIL_FROM") and env.get("ALERTS_TO"))


def write_env(env: dict[str, str], path: Path = MAIL_ENV) -> None:
    body = MARK + "".join(f"{k}={env[k]}\n" for k in ("RESEND_API_KEY", "MAIL_FROM", "MAIL_NAME", "ALERTS_TO") if env.get(k))
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(".tmp")
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as f:
        f.write(body)
    os.replace(tmp, path)


def recipients(env: dict[str, str]) -> list[str]:
    return [a.strip() for a in env.get("ALERTS_TO", "").split(",") if a.strip()]


# ------------------------------------------------------------------ sending

def build(env: dict[str, str], to: list[str], subject: str, body: str) -> EmailMessage:
    m = EmailMessage()
    m["From"] = formataddr((env.get("MAIL_NAME", "tinyguy"), env["MAIL_FROM"]))
    m["To"] = ", ".join(to)
    m["Subject"] = subject
    m["Date"] = formatdate(localtime=True)
    m["Message-ID"] = make_msgid(domain=env["MAIL_FROM"].split("@", 1)[1])
    m["Auto-Submitted"] = "auto-generated"
    m.set_content(body)
    return m


def send(to: list[str], subject: str, body: str, env: dict[str, str] | None = None) -> None:
    """Hand one message to msmtp (/usr/sbin/sendmail). Root only."""
    env = read_env() if env is None else env
    if not configured(env):
        raise MailError("mail isn't set up on this machine (dev mail setup)")
    if not to:
        raise MailError("no recipient")
    msg = build(env, to, subject, body)
    r = subprocess.run([SENDMAIL, "-i", "-f", env["MAIL_FROM"], "--", *to], input=msg.as_bytes(),
                       capture_output=True, timeout=60, check=False)
    if r.returncode != 0:
        raise MailError((r.stderr or r.stdout).decode(errors="replace").strip()[-300:] or f"sendmail exit {r.returncode}")


# ------------------------------------------------------------------ Resend API

class Resend:
    def __init__(self, key: str):
        self.key = key

    def call(self, method: str, path: str, body: dict | None = None) -> dict:
        req = urllib.request.Request(
            API + path, method=method, data=json.dumps(body).encode() if body is not None else None,
            headers={"Authorization": f"Bearer {self.key}", "Content-Type": "application/json", "User-Agent": UA})
        try:
            with urllib.request.urlopen(req, timeout=30) as r:
                return json.loads(r.read() or b"{}")
        except urllib.error.HTTPError as e:
            detail = e.read().decode(errors="replace")[:300]
            raise MailError(f"Resend {method} {path}: HTTP {e.code} {detail}") from None

    def domain(self, name: str) -> dict:
        """Find the domain in Resend, or add it. Returns it with its records."""
        for d in self.call("GET", "/domains").get("data", []):
            if d.get("name") == name:
                return self.call("GET", f"/domains/{d['id']}")
        return self.call("POST", "/domains", {"name": name})


def record_fqdn(name: str, domain: str) -> str:
    """Resend gives record names relative to the domain it sends for ("send",
    "resend._domainkey"); some come back fully qualified. Either way: a full name."""
    absolute = name.endswith(".")          # "x.example.com." is already a full name
    name = name.rstrip(".").lower()
    domain = domain.lower()
    if absolute:
        return name
    if name in ("", "@") or name == domain:
        return domain
    if name.endswith("." + domain):
        return name
    return f"{name}.{domain}"


def dns_wanted(records: list[dict], domain: str) -> list[dict]:
    """Resend's sending records (DKIM, SPF: TXT + MX) as full names. Tracking and
    receiving records are skipped: tinyguy only sends."""
    out = []
    for r in records:
        if r.get("record") not in ("DKIM", "SPF") or r.get("type") not in ("TXT", "MX", "CNAME"):
            continue
        fqdn = record_fqdn(r.get("name", ""), domain)
        if fqdn != domain and not fqdn.endswith("." + domain):
            raise MailError(f"Resend asked for a record outside {domain}: {fqdn}")
        value = str(r.get("value", "")).strip()
        if r["type"] == "TXT":
            value = value.strip('"')
        out.append({"type": r["type"], "fqdn": fqdn, "value": value, "priority": r.get("priority")})
    return out


def _norm(rtype: str, data: str) -> str:
    data = str(data).strip()
    return data.strip('"') if rtype == "TXT" else data.rstrip(".").lower()


def dns_plan(wanted: list[dict], zone: str, existing: list[dict]) -> list[tuple]:
    """(action, record, existing_id) — action: ok, create, update, conflict.
    TXT records are matched by their kind (DKIM key / SPF) so an unrelated TXT on the
    same name (a site verification, say) is never touched."""
    from .dns import relative
    out = []
    for w in wanted:
        rel = relative(w["fqdn"], zone)
        same = [e for e in existing if e["type"] == w["type"] and e["name"] == rel]
        if w["type"] == "TXT":
            kind = "v=spf1" if w["value"].startswith("v=spf1") else "p="
            same = [e for e in same if (e["data"].strip('"').startswith("v=spf1")) == (kind == "v=spf1")]
        match = [e for e in same if _norm(w["type"], e["data"]) == _norm(w["type"], w["value"])]
        if match:
            out.append(("ok", w, match[0]["id"]))
        elif not same:
            out.append(("create", w, None))
        elif len(same) == 1 and w["type"] != "MX":
            out.append(("update", w, same[0]["id"]))
        else:
            out.append(("conflict", w, None))
    return out


def apply_dns(wanted: list[dict], apply: bool, out=print, dns_cfg=None) -> bool:
    """Put the records in DNS through the [dns] provider's records client; with a
    provider that has none, print them to create by hand (and return False)."""
    from . import dns, dnsprovider
    if dns_cfg is None:
        dns_cfg = cfg.load().dns
    client = dnsprovider.records_client(dns_cfg)
    if client is None:
        out(f"  Records at {dnsprovider.label(dns_cfg)} are created by hand. Create these:")
        for line in dnsprovider.manual_lines(
                [(w["fqdn"], w["type"], w["value"], dns.TTL, int(w.get("priority") or 10) if w["type"] == "MX" else None)
                 for w in wanted]):
            out(line)
        return False
    try:
        zones = client.zones()
        ok = True
        for zone in sorted({dns.zone_for(w["fqdn"], zones) or "" for w in wanted}):
            mine = [w for w in wanted if dns.zone_for(w["fqdn"], zones) == (zone or None)]
            if not zone:
                for w in mine:
                    out(f"✗ {w['fqdn']}: no {client.label} zone holds it")
                ok = False
                continue
            for action, w, rid in dns_plan(mine, zone, client.records(zone)):
                label = f"{w['type']:5} {w['fqdn']} -> {w['value'][:60]}{'…' if len(w['value']) > 60 else ''}"
                if action == "ok":
                    out(f"✓ {label}")
                elif action == "conflict":
                    out(f"• {label}: a different {w['type']} record is there; fix by hand in {client.label}")
                    ok = False
                elif not apply:
                    out(f"• would {action}: {label}")
                else:
                    prio = int(w.get("priority") or 10) if w["type"] == "MX" else None
                    name = dns.relative(w["fqdn"], zone)
                    if action == "create":
                        client.create(zone, w["type"], name, w["value"], dns.TTL, prio)
                    else:
                        client.update(zone, rid, w["type"], name, w["value"], dns.TTL, prio)
                    out(f"✓ {action}d: {label}")
    except dnsprovider.DnsApiError as e:
        out(f"✗ {e}")
        return False
    return ok


# ------------------------------------------------------------------ system side

def msmtprc(env: dict[str, str]) -> str:
    return MARK + f"""# Every program's mail (sendmail, mail, smartd, unattended-upgrades, the alerts)
# goes out through Resend. The key is read from {MAIL_ENV} at send time.
defaults
auth on
tls on
tls_trust_file /etc/ssl/certs/ca-certificates.crt
syslog LOG_MAIL
aliases {ALIASES}

account resend
host smtp.resend.com
port 465
tls_starttls off
user resend
passwordeval sed -n 's/^RESEND_API_KEY=//p' {MAIL_ENV}
from {env["MAIL_FROM"]}
set_from_header on

account default : resend
"""


def aliases(env: dict[str, str]) -> str:
    to = ", ".join(recipients(env))
    return MARK + f"# Mail for local accounts (root, cron, smartd) goes to the machine's admins.\nroot: {to}\ndefault: {to}\n"


def apt_conf(env: dict[str, str]) -> str:
    return MARK.replace("# ", "// ") + f"""Unattended-Upgrade::Mail "root";
Unattended-Upgrade::MailReport "only-on-error";
Unattended-Upgrade::Sender "{env['MAIL_FROM']}";
"""


def alert_unit() -> str:
    return MARK + f"""[Unit]
Description=tinyguy: e-mail the admins that %i failed
# OnFailure= of the watched services points here (see {DROPIN_NAME} drop-ins).

[Service]
Type=oneshot
Environment=PYTHONPATH={REPO}/lib
ExecStart=/usr/bin/python3 -m tinyguy.mail alert %i
"""


def daily_units() -> dict[str, str]:
    return {
        f"{DAILY_UNIT}.service": MARK + f"""[Unit]
Description=tinyguy: daily check (certificate expiry, disk space); e-mails the admins

[Service]
Type=oneshot
Environment=PYTHONPATH={REPO}/lib
ExecStart=/usr/bin/python3 -m tinyguy.mail daily
""",
        f"{DAILY_UNIT}.timer": MARK + """[Unit]
Description=tinyguy: daily check

[Timer]
OnCalendar=*-*-* 08:00
RandomizedDelaySec=15m
Persistent=true

[Install]
WantedBy=timers.target
""",
    }


DROPIN = MARK + "[Unit]\nOnFailure=tinyguy-alert@%n.service\n"


def system_files(env: dict[str, str]) -> dict[Path, tuple[str, int]]:
    files = {MSMTPRC: (msmtprc(env), 0o600), ALIASES: (aliases(env), 0o644), APT_CONF: (apt_conf(env), 0o644),
             UNIT_DIR / ALERT_UNIT: (alert_unit(), 0o644)}
    for name, text in daily_units().items():
        files[UNIT_DIR / name] = (text, 0o644)
    for unit in WATCHED:
        files[UNIT_DIR / f"{unit}.d" / DROPIN_NAME] = (DROPIN, 0o644)
    return files


def apply_system(check: bool, out=print) -> bool:
    """Bring the system side in line with mail.env. Returns True if it changed something."""
    env = read_env()
    if not configured(env):
        out("  • mail not set up (dev mail setup): no alerts are e-mailed")
        return False
    changed = units_changed = False
    for path, (text, mode) in system_files(env).items():
        try:
            same = path.read_text() == text and (path.stat().st_mode & 0o777) == mode
        except OSError:
            same = False
        if same:
            continue
        if check:
            out(f"  • would write {path}")
            continue
        path.parent.mkdir(parents=True, exist_ok=True)
        tmp = path.with_name(path.name + ".tinyguy-tmp")
        tmp.write_text(text)
        os.chmod(tmp, mode)
        os.replace(tmp, path)
        out(f"  ✓ wrote {path}")
        changed = True
        units_changed |= str(path).startswith(str(UNIT_DIR))
    if units_changed:
        subprocess.run(["systemctl", "daemon-reload"], check=False)
    if not check:
        r = subprocess.run(["systemctl", "is-enabled", "-q", f"{DAILY_UNIT}.timer"], check=False)
        if r.returncode != 0:
            subprocess.run(["systemctl", "enable", "--now", "-q", f"{DAILY_UNIT}.timer"], check=False)
            out(f"  ✓ enabled {DAILY_UNIT}.timer")
            changed = True
    if not changed and not check:
        out(f"  ✓ mail: {env['MAIL_FROM']} → {env['ALERTS_TO']} (msmtp, aliases, alerts on {len(WATCHED)} services)")
    return changed


# ------------------------------------------------------------------ alerts

def alert(unit: str, now: float | None = None) -> int:
    now = time.time() if now is None else now
    STAMP_DIR.mkdir(parents=True, exist_ok=True)
    stamp = STAMP_DIR / unit.replace("/", "_")
    try:
        if now - stamp.stat().st_mtime < ALERT_EVERY:
            return 0           # already told them about this one within the hour
    except FileNotFoundError:
        pass
    stamp.touch()
    host = socket.getfqdn()
    status = subprocess.run(["systemctl", "status", "--no-pager", "-l", "-n", "0", unit],
                            capture_output=True, text=True, check=False).stdout
    log = subprocess.run(["journalctl", "-u", unit, "-n", "40", "--no-pager", "-o", "short-iso"],
                         capture_output=True, text=True, check=False).stdout
    body = (f"{unit} failed on {host} at {time.strftime('%Y-%m-%d %H:%M:%S %Z', time.localtime(now))}.\n"
            f"systemd restarts it if its unit says so; this is a heads-up, sent at most once an hour per service.\n\n"
            f"{status}\nLast log lines:\n{log}")
    env = read_env()
    send(recipients(env), f"[{host}] {unit} failed", body, env)
    return 0


def cert_days_left(host: str, port: int = 443) -> float:
    ctx = ssl.create_default_context()
    with socket.create_connection((host, port), timeout=10) as s, ctx.wrap_socket(s, server_hostname=host) as t:
        not_after = t.getpeercert()["notAfter"]
    return (ssl.cert_time_to_seconds(not_after) - time.time()) / 86400


def daily_problems(c: cfg.Config) -> list[str]:
    problems = []
    try:
        days = cert_days_left(c.dashboard_fqdn)
        if days < CERT_WARN_DAYS:
            problems.append(f"The HTTPS certificate for {c.dashboard_fqdn} expires in {days:.0f} days. "
                            "Caddy renews at 30 days left, so renewal is failing: "
                            f"sudo docker compose -f {cfg.REPO_ROOT}/edge/compose.yml logs caddy | grep -i error")
    except (OSError, ssl.SSLError, KeyError, ValueError) as e:
        problems.append(f"Couldn't check the certificate for {c.dashboard_fqdn}: {e}")
    for mount in ("/", "/home", "/var/lib/docker"):
        if not os.path.ismount(mount) and mount != "/":
            continue
        u = shutil.disk_usage(mount)
        pct = 100 * u.used / u.total
        if pct >= DISK_WARN_PCT:
            problems.append(f"{mount} is {pct:.0f}% full ({u.free / 2**30:.1f} GB free). "
                            "Try: docker system prune, and du -xh --max-depth=2 / | sort -h | tail")
    failed = subprocess.run(["systemctl", "list-units", "--failed", "--plain", "--no-legend", "--no-pager"],
                            capture_output=True, text=True, check=False).stdout.strip()
    if failed:
        problems.append("Failed services:\n" + "\n".join("  " + l.split()[0] for l in failed.splitlines() if l.strip()))
    return problems


# ------------------------------------------------------------------ setup

def default_alerts_to(c: cfg.Config) -> str:
    """The active admins' logins (those that are e-mail addresses)."""
    from . import users as usr
    try:
        admins = [u.login for u in usr.Registry.load().users if u.role == "admin" and u.status == "active"]
    except (OSError, ValueError):
        admins = []
    return ",".join(a for a in admins if "@" in a)


def setup(c: cfg.Config, alerts_to: str, new_key: bool) -> int:
    if not c.mail_domain:
        print(f"No mail_domain in {cfg.config_path().name}. Add e.g. mail_domain = \"{c.domain}\" first.")
        return 2
    env = read_env()
    print(f"Sending domain: {c.mail_domain}   (from tinyguy@{c.mail_domain})\n")
    print("Paste a Resend API key with FULL access (resend.com → API Keys → Create, Full access).")
    print("It's used once, to add the domain and make a sending-only key. It isn't stored;")
    print("you can delete it in Resend afterwards.")
    full = getpass.getpass("Resend full-access key: ").strip()
    if not full.startswith("re_"):
        print("That doesn't look like a Resend key (re_…).")
        return 2
    rs = Resend(full)
    d = rs.domain(c.mail_domain)
    print(f"\n✓ Resend domain {d['name']} ({d.get('status', '?')}, region {d.get('region', '?')})")

    from . import dnsprovider
    print(f"\nDNS ({dnsprovider.label(c.dns)}):")
    if not apply_dns(dns_wanted(d.get("records", []), c.mail_domain), apply=True, dns_cfg=c.dns):
        print("Some records need fixing by hand (above); run setup again after.")
    rs.call("POST", f"/domains/{d['id']}/verify")
    for _ in range(12):
        time.sleep(5)
        st = rs.call("GET", f"/domains/{d['id']}").get("status")
        if st == "verified":
            break
    print(f"✓ Resend verification: {st}" if st == "verified"
          else f"• Resend verification: {st} (DNS can take a few minutes; `dev mail status` shows it later)")

    if env.get("RESEND_API_KEY") and not new_key:
        print("✓ keeping the sending key already in mail.env (--new-key to replace it)")
    else:
        k = rs.call("POST", "/api-keys", {"name": f"tinyguy {socket.gethostname()} sending"[:50],
                                          "permission": "sending_access", "domain_id": d["id"]})
        env["RESEND_API_KEY"] = k["token"]
        print("✓ made a sending-only key for this domain")
    env["MAIL_FROM"] = f"tinyguy@{c.mail_domain}"
    env["MAIL_NAME"] = f"tinyguy ({c.dashboard_fqdn})"
    to = alerts_to or env.get("ALERTS_TO") or default_alerts_to(c)
    if not to:
        to = input("Send alerts to (comma-separated addresses): ").strip()
    env["ALERTS_TO"] = to
    if not all("@" in a for a in recipients(env)):
        print(f"Not an address list: {to!r}")
        return 2
    write_env(env)
    print(f"✓ wrote {MAIL_ENV} (root, 600): alerts go to {to}")
    print("\nSystem side:")
    apply_system(check=False)
    print(f"\nNext: dev mail test   (sends one message to {to})")
    return 0


def status(c: cfg.Config) -> int:
    env = read_env()
    print(f"mail_domain:  {c.mail_domain or '(not set in config)'}")
    if not configured(env):
        print("mail.env:     not set up (dev mail setup)")
        return 1
    print(f"from:         {env['MAIL_NAME'] if 'MAIL_NAME' in env else ''} <{env['MAIL_FROM']}>")
    print(f"alerts to:    {env['ALERTS_TO']}")
    print(f"sending key:  {env['RESEND_API_KEY'][:6]}… (sending only)")
    files = system_files(env)
    stale = [str(p) for p, (t, _) in files.items() if not p.exists() or p.read_text() != t]
    print(f"system files: {'all in place' if not stale else 'out of date: ' + ', '.join(stale) + ' (dev upgrade)'}")
    if c.mail_domain:
        try:
            dkim = subprocess.run(["dig", "+short", "TXT", f"resend._domainkey.{c.mail_domain}"],
                                  capture_output=True, text=True, check=False, timeout=10).stdout.strip()
            print(f"DKIM in DNS:  {'yes' if dkim else 'not visible yet'}")
        except (OSError, subprocess.TimeoutExpired):
            pass
    log = subprocess.run(["journalctl", "-t", "msmtp", "-n", "5", "--no-pager", "-o", "short-iso"],
                         capture_output=True, text=True, check=False).stdout.strip()
    print("last sends:\n" + (log or "  (none)"))
    return 0


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="dev mail", description=__doc__.split("\n\n")[0])
    sub = ap.add_subparsers(dest="cmd", required=True)
    s = sub.add_parser("setup", help="once per machine: Resend domain, DNS, sending key, system side")
    s.add_argument("--alerts-to", default="", help="comma-separated addresses (default: the active admins)")
    s.add_argument("--new-key", action="store_true", help="replace the stored sending key")
    sub.add_parser("status")
    t = sub.add_parser("test")
    t.add_argument("to", nargs="?", default="")
    a_ = sub.add_parser("apply", help="(setup/base.sh) write the system side")
    a_.add_argument("--check", action="store_true")
    al = sub.add_parser("alert", help="(tinyguy-alert@.service) e-mail that a unit failed")
    al.add_argument("unit")
    sub.add_parser("daily", help="(tinyguy-mail-daily.timer) certificate + disk check")
    a = ap.parse_args(sys.argv[1:] if argv is None else argv)

    if os.geteuid() != 0:
        print("dev mail runs as root (it reads /etc/tinyguy/mail.env).", file=sys.stderr)
        return 2
    try:
        if a.cmd == "apply":
            apply_system(a.check)
            return 0
        if a.cmd == "alert":
            return alert(a.unit)
        c = cfg.load()
        if a.cmd == "setup":
            return setup(c, a.alerts_to, a.new_key)
        if a.cmd == "status":
            return status(c)
        if a.cmd == "test":
            env = read_env()
            to = [a.to] if a.to else recipients(env)
            send(to, f"[{socket.getfqdn()}] test message",
                 f"This is a test from {c.dashboard_fqdn}, sent with `dev mail test`.\n"
                 f"Alerts (failed services, disk, certificate) and invitations come from this address.\n", env)
            print(f"✓ sent to {', '.join(to)}")
            return 0
        if a.cmd == "daily":
            problems = daily_problems(c)
            if problems:
                env = read_env()
                send(recipients(env), f"[{socket.getfqdn()}] daily check: {len(problems)} problem(s)",
                     "\n\n".join(problems) + "\n", env)
            print(f"{len(problems)} problem(s)")
            return 0
    except MailError as e:
        print(f"✗ {e}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
