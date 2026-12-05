"""Printers and scanners on the box's local network (docs/PRINTERS.md).

Printing is CUPS: queues are driverless (IPP Everywhere / AirPrint, `-m everywhere`), so a
printer from the last decade needs no driver. Scanning is SANE with sane-airscan (eSCL /
WSD): driverless too. Reading (queues, jobs, what's on the network, scanners) works as
any account; changing queues needs root (the account helper, or `sudo dev printers`).

    python3 -m tinyguy.printers queues | jobs | discover | scanners
    python3 -m tinyguy.printers add <name> <uri> [--default] [--info TEXT] [--location TEXT]   (root)
    python3 -m tinyguy.printers remove|default|test <name>                                   (root)
    python3 -m tinyguy.printers cancel <job-id>                                              (root)
    python3 -m tinyguy.printers scan <device> [--mode Color|Gray] [--resolution 300] [--format pdf] > file
"""
from __future__ import annotations

import argparse
import json
import re
import shutil
import subprocess
import sys

QUEUE_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$")
URI_RE = re.compile(r"^(ipps?|dnssd)://[^\s'\"`;&|<>]{1,300}$")
JOB_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9_-]{0,62}-\d{1,9}$")
SCANNER_RE = re.compile(r"^[A-Za-z0-9][^\n\r\0`$;&|<>]{0,200}$")
MODES = ("Color", "Gray")
RESOLUTIONS = (75, 100, 150, 200, 300, 600)
FORMATS = {"pdf": "application/pdf", "jpeg": "image/jpeg", "png": "image/png"}
TESTPAGE = "/usr/share/cups/data/testprint"
SBIN = ("/usr/sbin", "/sbin")


class PrintError(Exception):
    pass


def _tool(name: str) -> str:
    path = shutil.which(name) or next((f"{d}/{name}" for d in SBIN if shutil.which(name, path=d)), "")
    if not path:
        raise PrintError(f"{name} isn't installed (dev upgrade installs it)")
    return path


def _run(args: list[str], timeout: float = 15, check: bool = True, binary: bool = False):
    try:
        r = subprocess.run([_tool(args[0]), *args[1:]], capture_output=True, timeout=timeout, check=False,
                           **({} if binary else {"text": True, "errors": "replace"}))
    except subprocess.TimeoutExpired:
        raise PrintError(f"{args[0]} took too long") from None
    if check and r.returncode:
        err = r.stderr.decode(errors="replace") if binary else r.stderr
        raise PrintError((err.strip().splitlines() or [f"{args[0]} failed"])[-1][:300])
    return r


# ---------------------------------------------------------------- reading (any account)
def parse_lpstat_v(text: str) -> dict[str, str]:
    """'device for NAME: URI' lines -> {name: uri}."""
    out = {}
    for line in text.splitlines():
        m = re.match(r"device for ([^:]+): (\S+)", line.strip())
        if m:
            out[m[1]] = m[2]
    return out


def parse_lpstat_p(text: str) -> dict[str, dict]:
    """`lpstat -l -p`: state, description and location per queue."""
    out, cur = {}, None
    for line in text.splitlines():
        m = re.match(r"printer (\S+) (is idle|now printing \S+|disabled since .*?)\.?(\s|$)", line)
        if m:
            state = "idle" if m[2] == "is idle" else "printing" if m[2].startswith("now printing") else "disabled"
            cur = out.setdefault(m[1], {"state": state, "info": "", "location": ""})
            continue
        if cur is not None:
            s = line.strip()
            if s.startswith("Description:"):
                cur["info"] = s.split(":", 1)[1].strip()
            elif s.startswith("Location:"):
                cur["location"] = s.split(":", 1)[1].strip()
    return out


def parse_jobs(text: str) -> list[dict]:
    """`lpstat -o` lines: 'QUEUE-ID  USER  SIZE  DATE' -> jobs."""
    jobs = []
    for line in text.splitlines():
        m = re.match(r"(\S+-\d+)\s+(\S+)\s+(\d+)\s+(.+)$", line.strip())
        if m:
            jobs.append({"id": m[1], "queue": m[1].rsplit("-", 1)[0], "user": m[2], "size": int(m[3]),
                         "when": m[4].strip()})
    return jobs


def queues() -> list[dict]:
    if not shutil.which("lpstat"):
        return []
    devices = parse_lpstat_v(_run(["lpstat", "-v"], check=False).stdout)
    states = parse_lpstat_p(_run(["lpstat", "-l", "-p"], check=False).stdout)
    d = _run(["lpstat", "-d"], check=False).stdout
    default = d.split(":", 1)[1].strip() if ":" in d else ""
    out = []
    for name in sorted(set(devices) | set(states)):
        opts = _run(["lpoptions", "-p", name], check=False).stdout
        shared = "printer-is-shared=true" in opts or "printer-is-shared=1" in opts
        out.append({"name": name, "device": devices.get(name, ""), "default": name == default, "shared": shared,
                    **states.get(name, {"state": "unknown", "info": "", "location": ""})})
    return out


def jobs(recent: int = 8) -> dict:
    if not shutil.which("lpstat"):
        return {"active": [], "recent": []}
    active = parse_jobs(_run(["lpstat", "-W", "not-completed", "-o"], check=False).stdout)
    done = parse_jobs(_run(["lpstat", "-W", "completed", "-o"], check=False).stdout)
    return {"active": active, "recent": done[:recent]}          # lpstat lists newest first


def parse_ippfind(text: str) -> list[dict]:
    """'URI<TAB>model<TAB>hostname' lines -> printers found on the network."""
    out, seen = [], set()
    for line in text.splitlines():
        parts = line.split("\t")
        if len(parts) >= 2 and URI_RE.fullmatch(parts[0]) and parts[0] not in seen:
            seen.add(parts[0])
            out.append({"uri": parts[0], "model": parts[1].strip() or "Printer",
                        "host": (parts[2].strip().rstrip(".") if len(parts) > 2 else "")})
    return out


def _resolve(host: str) -> str:
    if not host or not shutil.which("avahi-resolve-host-name") or not host.endswith(".local"):
        return ""
    r = subprocess.run(["avahi-resolve-host-name", "-4", host], capture_output=True, text=True, timeout=5, check=False)
    return r.stdout.split()[1] if len(r.stdout.split()) == 2 else ""


def discover(seconds: int = 5) -> list[dict]:
    """Printers announcing themselves on the local network (IPP / AirPrint), each with the
    queue it's already set up as, if any (matched by address)."""
    r = _run(["ippfind", "-T", str(seconds), "_ipp._tcp", "-x", "printf", "%s\t%s\t%s\n",
              "{}", "{txt_ty}", "{service_hostname}", ";"], timeout=seconds + 10, check=False)
    found = parse_ippfind(r.stdout)
    have = {q["name"]: q["device"] for q in queues()}
    for p in found:
        p["address"] = _resolve(p["host"])
        p["queue"] = next((n for n, dev in have.items()
                           if (p["host"] and p["host"] in dev) or (p["address"] and f"//{p['address']}" in dev)), "")
        p["suggested_name"] = re.sub(r"[^A-Za-z0-9]+", "_", re.sub(r"\s+series$", "", p["model"], flags=re.I)).strip("_")[:40] or "Printer"
    return found


def parse_scanners(text: str) -> list[dict]:
    """`scanimage -L`: "device `airscan:e0:Name' is a eSCL Name ip=..." -> scanners."""
    out = []
    for line in text.splitlines():
        m = re.match(r"device [`'](.+?)' is a (.+)$", line.strip())
        if m and SCANNER_RE.fullmatch(m[1]):
            out.append({"device": m[1], "description": m[2].strip()})
    return out


_SCANNERS: tuple[float, list[dict]] = (0.0, [])


def scanners(fresh: bool = False) -> list[dict]:
    """Scanners on the network. Network discovery is slow and can briefly come back empty, so
    the last non-empty list is kept for five minutes."""
    global _SCANNERS
    import time
    if not fresh and _SCANNERS[1] and time.monotonic() - _SCANNERS[0] < 300:
        return _SCANNERS[1]
    if not shutil.which("scanimage"):
        return []
    found = parse_scanners(_run(["scanimage", "-L"], timeout=45, check=False).stdout)
    if found:
        _SCANNERS = (time.monotonic(), found)
    return found or _SCANNERS[1]


def scan(device: str, mode: str = "Color", resolution: int = 300, fmt: str = "pdf") -> bytes:
    if not SCANNER_RE.fullmatch(device) or (device not in {s["device"] for s in scanners()}
                                        and device not in {s["device"] for s in scanners(fresh=True)}):
        raise PrintError("no such scanner (is it on?)")
    if mode not in MODES or resolution not in RESOLUTIONS or fmt not in FORMATS:
        raise PrintError("unsupported scan settings")
    r = _run(["scanimage", "-d", device, "--mode", mode, "--resolution", str(resolution), f"--format={fmt}"],
             timeout=180, binary=True)
    if not r.stdout:
        raise PrintError("the scanner sent nothing back")
    return r.stdout


# ---------------------------------------------------------------- changing (root)
def _queue(name: str) -> str:
    if not QUEUE_RE.fullmatch(name or ""):
        raise PrintError("a queue name is letters, digits, _ and -")
    return name


def add(name: str, uri: str, default: bool = False, info: str = "", location: str = "") -> None:
    """A driverless queue, shared (CUPS lets the tailnet print to it; the firewall keeps
    everything else out)."""
    _queue(name)
    if not URI_RE.fullmatch(uri or ""):
        raise PrintError("that isn't a printer address (ipp://, ipps:// or dnssd://)")
    args = ["lpadmin", "-p", name, "-E", "-v", uri, "-m", "everywhere", "-o", "printer-is-shared=true"]
    if info:
        args += ["-D", info[:120]]
    if location:
        args += ["-L", location[:120]]
    _run(args, timeout=60)
    _run(["cupsenable", name], check=False)
    _run(["cupsaccept", name], check=False)
    if default:
        set_default(name)


def remove(name: str) -> None:
    _run(["lpadmin", "-x", _queue(name)])


def set_default(name: str) -> None:
    _run(["lpadmin", "-d", _queue(name)])


def test_page(name: str) -> str:
    r = _run(["lp", "-d", _queue(name), "-t", "Tiny Guy test page", TESTPAGE])
    return r.stdout.strip()


def cancel(job: str) -> None:
    if not JOB_RE.fullmatch(job or ""):
        raise PrintError("no such job")
    _run(["cancel", job])


def job_owner(job: str) -> str:
    return next((j["user"] for j in jobs(recent=0)["active"] if j["id"] == job), "")


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="tinyguy-printers")
    ap.add_argument("what", choices=["queues", "jobs", "discover", "scanners", "add", "remove", "default", "test",
                                     "cancel", "scan"])
    ap.add_argument("args", nargs="*")
    ap.add_argument("--default", action="store_true")
    ap.add_argument("--info", default="")
    ap.add_argument("--location", default="")
    ap.add_argument("--mode", default="Color")
    ap.add_argument("--resolution", type=int, default=300)
    ap.add_argument("--format", default="pdf")
    a = ap.parse_args(argv)
    try:
        if a.what in ("queues", "jobs", "discover", "scanners"):
            print(json.dumps({"queues": queues, "jobs": jobs, "discover": discover, "scanners": scanners}[a.what](),
                             indent=1))
        elif a.what == "add":
            add(a.args[0], a.args[1], a.default, a.info, a.location)
            print(f"added {a.args[0]}")
        elif a.what == "remove":
            remove(a.args[0]); print(f"removed {a.args[0]}")
        elif a.what == "default":
            set_default(a.args[0]); print(f"{a.args[0]} is the default")
        elif a.what == "test":
            print(test_page(a.args[0]))
        elif a.what == "cancel":
            cancel(a.args[0]); print(f"cancelled {a.args[0]}")
        else:
            sys.stdout.buffer.write(scan(a.args[0], a.mode, a.resolution, a.format))
    except (PrintError, IndexError) as e:
        print(f"printers: {e or 'missing argument'}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
