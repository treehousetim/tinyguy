"""Public DNS for this machine's names: `dev dns [--apply]`.

The dev sites (*.<domain>) and the dashboard (dashboard_host) point at this
machine's tailnet addresses, so only tailnet devices can connect, while every
device can look the names up (phones whose Tailscale DNS lags still work).

The provider is the config's [dns] table (lib/tinyguy/dnsprovider.py). With a
provider that has a records client (DigitalOcean, Cloudflare, Hetzner, Porkbun, Gandi)
it works through the provider's API: it runs as root
(via `dev dns`) and reads the credentials Caddy uses for certificates
(/etc/edge/dns.env, or /etc/edge/do.env). Without --apply it only reports.
It creates missing A/AAAA records and corrects ones with the wrong address; it
never deletes a record, and leaves names it doesn't own alone. With any other
provider it prints the records to create by hand.

`python3 -m tinyguy.dns check [--env-file PATH]`: try the configured provider's
credentials (the credentials file, or PATH) against the domain's zone, and print the
answer. Exit 0: they work; 1: they don't; 3: this provider's can't be checked here.
"""

from __future__ import annotations

import argparse
import subprocess
import sys
from pathlib import Path

from . import config as cfg
from . import dnsprovider

TTL = 300


def wanted_names(c: cfg.Config) -> list[str]:
    names = [f"*.{c.domain}"]
    if not c.dashboard_in_wildcard:
        names.append(c.dashboard_fqdn)
    return names


def zone_for(name: str, zones: list[str]) -> str | None:
    """The longest zone (a domain at the DNS provider) that <name> is in."""
    bare = name[2:] if name.startswith("*.") else name
    best = None
    for z in zones:
        if (bare == z or bare.endswith("." + z)) and (best is None or len(z) > len(best)):
            best = z
    return best


def relative(name: str, zone: str) -> str:
    """Record names relative to the zone ("@" for the zone itself), as records clients use them."""
    return "@" if name == zone else name[: -(len(zone) + 1)]


def plan(wanted: dict[tuple[str, str], str], existing: list[dict]) -> list[tuple]:
    """(action, type, name, data, record_id) for each wanted (type, name) -> data.
    action: "ok", "create", "update", or "conflict" (several records: left alone)."""
    out = []
    for (rtype, name), data in sorted(wanted.items()):
        have = [r for r in existing if r["type"] == rtype and r["name"] == name]
        if not have:
            out.append(("create", rtype, name, data, None))
        elif len(have) > 1:
            out.append(("conflict", rtype, name, data, None))
        elif have[0]["data"] == data:
            out.append(("ok", rtype, name, data, have[0]["id"]))
        else:
            out.append(("update", rtype, name, data, have[0]["id"]))
    return out


def tailnet_ips() -> dict[str, str]:
    ips = {}
    for rtype, flag in (("A", "-4"), ("AAAA", "-6")):
        out = subprocess.run(["tailscale", "ip", flag], capture_output=True, text=True).stdout.split()
        if out:
            ips[rtype] = out[0]
    if not ips:
        raise SystemExit("Tailscale isn't up: no tailnet address to point the names at.")
    return ips


def check(c: cfg.Config, path=None) -> dict:
    """dnsprovider.check for this machine's provider, with its credentials file (or <path>)."""
    p = dnsprovider.provider(c.dns)
    if p is None or p.records is None or c.dns.caddy_dns:
        return {"ok": None, "message": dnsprovider.UNCHECKED}
    path = dnsprovider.env_file(c.dns) if path is None else Path(path)
    try:
        env = dnsprovider.read_env(path)
    except OSError as e:
        return {"ok": False, "message": f"can't read {path} ({e.strerror})"}
    return dnsprovider.check(p.name, env, c.domain)


def run(c: cfg.Config, apply: bool, out=print, ips: dict[str, str] | None = None, path=None) -> int:
    """Report on (or, with apply, create and correct) the machine's records; or, for a
    provider without a records client, print the records to create by hand."""
    ips = tailnet_ips() if ips is None else ips
    client = dnsprovider.records_client(c.dns, None if path is None else Path(path))
    if client is None:
        who = dnsprovider.label(c.dns)
        out(f"Records at {who} are created by hand (tinyguy has no records client for it). Create these:")
        for line in dnsprovider.manual_lines([(n, t, ip, TTL, None) for n in wanted_names(c) for t, ip in ips.items()]):
            out(line)
        if apply:
            out("(--apply changes nothing here: create the records above in the provider's control panel)")
        return 0
    try:
        return report_or_apply(c, client, ips, apply, out)
    except dnsprovider.DnsApiError as e:
        out(f"✗ {e}")
        return 1


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="dev dns", description=__doc__.split("\n\n")[0])
    ap.add_argument("what", nargs="?", choices=["check"], help="check: try the credentials (changes nothing)")
    ap.add_argument("--apply", action="store_true", help="make the changes (default: report only)")
    ap.add_argument("--env-file", default=None, help="check: the credentials file to try")
    a = ap.parse_args(argv)
    c = cfg.load()
    if a.what == "check":
        r = check(c, a.env_file)
        mark = {True: "✓", False: "✗", None: "•"}[r["ok"]]
        print(f"{mark} {dnsprovider.label(c.dns)}: {r['message']}")
        return {True: 0, False: 1, None: 3}[r["ok"]]
    return run(c, a.apply)


def report_or_apply(c: cfg.Config, client, ips: dict[str, str], apply: bool, out=print) -> int:
    zones = client.zones()
    rc = 0
    for name in wanted_names(c):
        zone = zone_for(name, zones)
        if zone is None:
            out(f"✗ {name}: no {client.label} zone holds it (zones: {', '.join(zones)})")
            rc = 1
            continue
        rel = relative(name, zone)
        wanted = {(t, rel): ip for t, ip in ips.items()}
        for action, rtype, rname, data, rid in plan(wanted, client.records(zone)):
            label = f"{rtype:4} {name} -> {data}"
            if action == "ok":
                out(f"✓ {label}")
            elif action == "conflict":
                out(f"• {label}: several {rtype} records exist; fix by hand in {client.label}")
                rc = 1
            elif not apply:
                out(f"• would {action}: {label}")
            else:
                if action == "create":
                    client.create(zone, rtype, rname, data, TTL)
                else:
                    client.update(zone, rid, rtype, rname, data, TTL)
                out(f"✓ {action}d: {label}")
    if not apply:
        out("(report only; `dev dns --apply` makes the changes)")
    return rc


if __name__ == "__main__":
    sys.exit(main())
