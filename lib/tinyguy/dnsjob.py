"""Applying a DNS provider change: install.sh as the machine account, in the background.

The Settings page's DNS section saves the provider ([dns] in /etc/tinyguy/config.toml) and
its credentials (/etc/edge/dns.env), then starts this job through the account helper
(op dns_apply), as its own transient systemd unit (tinyguy-dns-apply), because
install.sh restarts the helper and the dashboard while it runs. install.sh rebuilds the
edge web server's image with the provider's Caddy module, restarts it, and checks the
certificates. While the image is rebuilt, HTTPS stops for every site, the dashboard's
included.

The job's state is /var/lib/tinyguy/dns-apply.json (root's, mode 644: the dashboard
reads it): running, started, finished, error, and the last lines of install.sh's output.
Every credential value in the credentials file is replaced by "[hidden]" in that output,
and terminal colour codes are removed, before it is written.

    python3 -m tinyguy.dnsjob run | status
"""
from __future__ import annotations

import argparse
import json
import os
import pwd
import subprocess
import sys
import time
from pathlib import Path

from . import config as cfg
from . import dnsprovider
from .upgrade import strip_ansi

STATE = Path(os.environ.get("TINYGUY_DNS_APPLY_STATE", "/var/lib/tinyguy/dns-apply.json"))
UNIT = "tinyguy-dns-apply"
OUTPUT_TAIL = 8000          # characters of output the state file keeps


def read_state(path: Path | None = None) -> dict:
    try:
        return json.loads((path or STATE).read_text())
    except (OSError, ValueError):
        return {}


def write_state(d: dict, path: Path | None = None) -> None:
    path = path or STATE
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(d, indent=1))
    os.chmod(tmp, 0o644)
    os.replace(tmp, path)


def unit_active() -> bool:
    r = subprocess.run(["systemctl", "is-active", "--quiet", UNIT + ".service"], check=False)
    return r.returncode == 0


def running(path: Path | None = None, active=unit_active) -> bool:
    """Is a job running? The state says so and its unit is still there (a job that died
    without writing its end doesn't count)."""
    return bool(read_state(path).get("running")) and active()


def secrets(path: Path | None = None) -> list[str]:
    """The credential values to keep out of the output: every value in the credentials
    file (and the older DigitalOcean file)."""
    out = []
    for f in ([path] if path else [dnsprovider.DNS_ENV, dnsprovider.LEGACY_DO_ENV]):
        try:
            out += [v for v in dnsprovider.read_env(f).values() if len(v) >= 4]
        except OSError:
            pass
    return sorted(set(out), key=len, reverse=True)


def scrub(text: str, values: list[str]) -> str:
    for v in values:
        text = text.replace(v, "[hidden]")
    return text


def run(state: Path | None = None, cmd: list[str] | None = None, hidden: list[str] | None = None) -> dict:
    """Run install.sh as the machine account (the owner of the checkout), keeping the
    state file up to date as it goes."""
    if cmd is None:
        owner = pwd.getpwuid(cfg.REPO_ROOT.stat().st_uid).pw_name
        cmd = ["sudo", "-u", owner, "-H", "bash", "-lc", f"cd {cfg.REPO_ROOT} && ./install.sh"]
    hidden = secrets() if hidden is None else hidden
    st = {"running": True, "started": int(time.time()), "finished": 0, "error": "", "output": ""}
    write_state(st, state)
    lines: list[str] = []
    last = 0.0
    try:
        with subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                              errors="replace") as proc:
            for line in proc.stdout:
                lines.append(scrub(strip_ansi(line.rstrip("\n")), hidden))
                if time.time() - last > 2:
                    st["output"] = "\n".join(lines)[-OUTPUT_TAIL:]
                    write_state(st, state)
                    last = time.time()
            rc = proc.wait()
    except OSError as e:
        rc, lines = -1, lines + [f"couldn't run install.sh: {e}"]
    st.update(running=False, finished=int(time.time()), output="\n".join(lines)[-OUTPUT_TAIL:],
              error="" if rc == 0 else
              f"install.sh reported a problem (exit {rc}); the output's NOT OK lines say what")
    write_state(st, state)
    return st


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="tinyguy-dnsjob")
    ap.add_argument("what", choices=["run", "status"])
    a = ap.parse_args(argv)
    if a.what == "status":
        print(json.dumps(read_state(), indent=1))
        return 0
    if os.geteuid() != 0:
        print("dnsjob run is for root (the account helper starts it)", file=sys.stderr)
        return 2
    return 0 if not run()["error"] else 1


if __name__ == "__main__":
    sys.exit(main())
