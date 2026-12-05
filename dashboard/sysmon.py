"""System sampler for the dashboard's visualizer.

A background thread reads /proc and /sys every INTERVAL seconds and keeps
HISTORY samples, so the panel has five minutes of history the moment it opens.
Slower sources (top processes, Docker containers) refresh on their own cadence.
Linux only; standard library only.
"""

from __future__ import annotations

import json
import os
import re
import shutil
import socket
import subprocess
import threading
import time
from collections import deque
from pathlib import Path

INTERVAL = 2.0
HISTORY = 150            # 150 x 2 s = 5 minutes
PROCS_EVERY = 4.0
DOCKER_EVERY = 10.0
# Interfaces worth charting; virtual Docker veths and loopback are skipped.
SKIP_IFACES = ("lo", "veth", "br-", "docker")


def _read(path: str) -> str:
    try:
        return Path(path).read_text()
    except OSError:
        return ""


def cpu_times() -> list[tuple[int, int]]:
    """(busy, total) jiffies: index 0 = all CPUs, then one per core."""
    out = []
    for line in _read("/proc/stat").splitlines():
        if not line.startswith("cpu"):
            break
        f = [int(x) for x in line.split()[1:]]
        idle = f[3] + (f[4] if len(f) > 4 else 0)  # idle + iowait
        total = sum(f[:8])
        out.append((total - idle, total))
    return out


def net_bytes() -> dict[str, tuple[int, int]]:
    res = {}
    for line in _read("/proc/net/dev").splitlines()[2:]:
        name, _, rest = line.partition(":")
        name = name.strip()
        if not name or name.startswith(SKIP_IFACES):
            continue
        # Skip interfaces that are down (an unplugged Ethernet port).
        if _read(f"/sys/class/net/{name}/operstate").strip() == "down":
            continue
        f = rest.split()
        res[name] = (int(f[0]), int(f[8]))  # rx, tx
    return res


def disk_bytes() -> tuple[int, int]:
    """Sectors read/written on whole disks (not partitions), as bytes."""
    rd = wr = 0
    for line in _read("/proc/diskstats").splitlines():
        f = line.split()
        if len(f) < 10:
            continue
        name = f[2]
        if not Path(f"/sys/block/{name}").exists() or name.startswith(("loop", "ram", "dm-", "zram")):
            continue
        rd += int(f[5]) * 512
        wr += int(f[9]) * 512
    return rd, wr


def meminfo() -> dict[str, int]:
    m = {}
    for line in _read("/proc/meminfo").splitlines():
        k, _, v = line.partition(":")
        parts = v.split()
        if parts:
            m[k] = int(parts[0]) * 1024
    return m


def temperatures() -> list[dict]:
    """Named sensors from hwmon (coretemp, nvme, acpitz...), in °C."""
    out = []
    for h in sorted(Path("/sys/class/hwmon").glob("hwmon*")):
        chip = _read(str(h / "name")).strip()
        for inp in sorted(h.glob("temp*_input")):
            try:
                c = int(inp.read_text()) / 1000
            except (OSError, ValueError):
                continue
            label = _read(str(inp).replace("_input", "_label")).strip()
            crit = _read(str(inp).replace("_input", "_crit")).strip()
            name = {"coretemp": "CPU", "nvme": "SSD", "acpitz": "Board"}.get(chip, chip)
            out.append({
                "chip": chip,
                "name": f"{name} {label}".strip() if label else name,
                "c": round(c, 1),
                "crit": round(int(crit) / 1000) if crit.isdigit() else None,
            })
    return out


def top_processes(n: int = 8) -> list[dict]:
    try:
        out = subprocess.run(
            ["ps", "-eo", "pid=,user:20=,pcpu=,pmem=,rss=,comm=", "--sort=-pcpu"],
            capture_output=True, text=True, timeout=3, check=False,
        ).stdout
    except (OSError, subprocess.TimeoutExpired):
        return []
    rows = []
    for line in out.splitlines():
        f = line.split(None, 5)
        if len(f) < 6 or f[5] in ("ps",):
            continue
        name = f[5]
        # Claude Code's binary is named after its version (e.g. 2.1.332).
        if re.fullmatch(r"\d+\.\d+\.\d+", name):
            name = "claude"
        rows.append({"pid": int(f[0]), "user": f[1], "cpu": float(f[2]), "mem": float(f[3]),
                     "rss": int(f[4]) * 1024, "name": name})
        if len(rows) >= n:
            break
    return rows


def _size(s: str) -> int:
    s = s.strip()
    units = {"B": 1, "KiB": 1024, "MiB": 1024**2, "GiB": 1024**3, "kB": 1000, "MB": 1000**2, "GB": 1000**3}
    for u in sorted(units, key=len, reverse=True):
        if s.endswith(u):
            try:
                return int(float(s[: -len(u)]) * units[u])
            except ValueError:
                return 0
    return 0


def containers() -> list[dict]:
    if not shutil.which("docker"):
        return []
    try:
        out = subprocess.run(
            ["docker", "stats", "--no-stream", "--format", "{{json .}}"],
            capture_output=True, text=True, timeout=8, check=False,
        ).stdout
    except (OSError, subprocess.TimeoutExpired):
        return []
    # Containers started with `docker run` get random names; show their image too.
    try:
        ps = subprocess.run(["docker", "ps", "--format", "{{.Names}}\t{{.Image}}"],
                            capture_output=True, text=True, timeout=5, check=False).stdout
        images = dict(line.split("\t", 1) for line in ps.splitlines() if "\t" in line)
    except (OSError, subprocess.TimeoutExpired):
        images = {}
    rows = []
    for line in out.splitlines():
        try:
            d = json.loads(line)
        except ValueError:
            continue
        used = d.get("MemUsage", "").split("/")[0]
        name = d.get("Name", "")
        image = images.get(name, "")
        if image and re.fullmatch(r"[a-z]+_[a-z]+", name):  # Docker's random adjective_name
            name = f"{name} ({image})"
        rows.append({
            "name": name,
            "cpu": float(d.get("CPUPerc", "0%").rstrip("%") or 0),
            "mem": _size(used),
            "mem_pct": float(d.get("MemPerc", "0%").rstrip("%") or 0),
        })
    rows.sort(key=lambda r: (-r["cpu"], -r["mem"]))
    return rows


class Sampler(threading.Thread):
    def __init__(self):
        super().__init__(daemon=True, name="sysmon")
        self.lock = threading.Lock()
        self.hist: dict[str, deque] = {k: deque(maxlen=HISTORY) for k in
                                       ("t", "cpu", "cores", "mem", "rx", "tx", "read", "write", "temp", "ssd", "load")}
        self.ifaces: dict[str, dict] = {}
        self.procs: list[dict] = []
        self.docker: list[dict] = []
        self.temps: list[dict] = []
        self._last_procs = self._last_docker = 0.0

    def run(self):
        prev_cpu, prev_net, prev_disk, prev_t = cpu_times(), net_bytes(), disk_bytes(), time.monotonic()
        while True:
            time.sleep(INTERVAL)
            try:
                now = time.monotonic()
                dt = max(now - prev_t, 0.001)
                cpu, net, disk = cpu_times(), net_bytes(), disk_bytes()
                pct = []
                for (b1, t1), (b0, t0) in zip(cpu, prev_cpu):
                    pct.append(round(100 * (b1 - b0) / (t1 - t0), 1) if t1 > t0 else 0.0)
                ifaces = {}
                for name, (rx, tx) in net.items():
                    if name in prev_net:
                        ifaces[name] = {"rx": max(rx - prev_net[name][0], 0) / dt,
                                        "tx": max(tx - prev_net[name][1], 0) / dt}
                rx_all = sum(v["rx"] for k, v in ifaces.items() if k != "tailscale0")
                tx_all = sum(v["tx"] for k, v in ifaces.items() if k != "tailscale0")
                m = meminfo()
                temps = temperatures()
                cpu_temp = max((t["c"] for t in temps if t["chip"] == "coretemp"), default=None)
                ssd_temp = max((t["c"] for t in temps if t["chip"] == "nvme"), default=None)
                with self.lock:
                    h = self.hist
                    h["t"].append(int(time.time()))
                    h["cpu"].append(pct[0] if pct else 0)
                    h["cores"].append(pct[1:])
                    h["mem"].append(m.get("MemTotal", 0) - m.get("MemAvailable", 0))
                    h["rx"].append(round(rx_all))
                    h["tx"].append(round(tx_all))
                    h["read"].append(round(max(disk[0] - prev_disk[0], 0) / dt))
                    h["write"].append(round(max(disk[1] - prev_disk[1], 0) / dt))
                    h["temp"].append(cpu_temp)
                    h["ssd"].append(ssd_temp)
                    h["load"].append(round(os.getloadavg()[0], 2))
                    self.ifaces = {k: {"rx": round(v["rx"]), "tx": round(v["tx"])} for k, v in ifaces.items()}
                    self.temps = temps
                prev_cpu, prev_net, prev_disk, prev_t = cpu, net, disk, now
                if now - self._last_procs >= PROCS_EVERY:
                    p = top_processes()
                    with self.lock:
                        self.procs = p
                    self._last_procs = now
                if now - self._last_docker >= DOCKER_EVERY:
                    d = containers()
                    with self.lock:
                        self.docker = d
                    self._last_docker = now
            except Exception:  # never let the sampler die; the next tick retries
                time.sleep(INTERVAL)

    def snapshot(self) -> dict:
        m = meminfo()
        du = shutil.disk_usage("/")
        load = os.getloadavg()
        with self.lock:
            hist = {k: list(v) for k, v in self.hist.items()}
            data = {
                "interval": INTERVAL,
                "history": hist,
                "ifaces": dict(self.ifaces),
                "temps": list(self.temps),
                "procs": list(self.procs),
                "containers": list(self.docker),
            }
        total, avail = m.get("MemTotal", 0), m.get("MemAvailable", 0)
        cache = m.get("Cached", 0) + m.get("Buffers", 0) + m.get("SReclaimable", 0) - m.get("Shmem", 0)
        data.update({
            "hostname": socket.gethostname(),
            "cpus": os.cpu_count(),
            "load": [round(x, 2) for x in load],
            "uptime": int(float(_read("/proc/uptime").split()[0] or 0)) if _read("/proc/uptime") else 0,
            "mem": {
                "total": total,
                "used": max(total - avail, 0),
                "cache": max(min(cache, avail), 0),
                "free": m.get("MemFree", 0),
                "swap_total": m.get("SwapTotal", 0),
                "swap_used": m.get("SwapTotal", 0) - m.get("SwapFree", 0),
            },
            "disk": {"total": du.total, "used": du.used, "free": du.free},
            "info": host_facts(),
        })
        return data


# ------------------------------------------------------------------ host facts
# Slow-changing facts about the OS, kernel and hardware, refreshed every few
# minutes. Everything here is readable without root.

INFO_EVERY = 300.0
_info_cache: tuple[float, dict] | None = None
_info_lock = threading.Lock()
SBIN = "/usr/local/sbin:/usr/sbin:/sbin:/usr/local/bin:/usr/bin:/bin"


def _run(args: list[str], timeout: float = 5) -> str:
    try:
        r = subprocess.run(args, capture_output=True, text=True, timeout=timeout, check=False,
                           env={**os.environ, "PATH": SBIN + ":" + os.environ.get("PATH", "")})
        return r.stdout.strip()
    except (OSError, subprocess.TimeoutExpired):
        return ""


def _kv_file(path: str) -> dict[str, str]:
    out = {}
    for line in _read(path).splitlines():
        k, _, v = line.partition("=")
        if k:
            out[k.strip()] = v.strip().strip('"')
    return out


def _dmi(name: str) -> str:
    return _read(f"/sys/class/dmi/id/{name}").strip()


CHASSIS = {"3": "Desktop", "4": "Low-profile desktop", "6": "Mini tower", "7": "Tower", "8": "Portable",
           "9": "Laptop", "10": "Notebook", "13": "All-in-one", "35": "Mini PC", "36": "Stick PC"}
TAINT = ["proprietary module", "forced module load", "SMP unsafe", "forced unload", "machine check",
         "bad page", "user request", "kernel died", "ACPI override", "kernel warning", "staging driver",
         "firmware workaround", "out-of-tree module", "unsigned module", "soft lockup", "live patched",
         "auxiliary", "randstruct", "test module"]


def cpu_facts() -> dict:
    lscpu = {}
    for line in _run(["lscpu"]).splitlines():
        k, _, v = line.partition(":")
        lscpu[k.strip()] = v.strip()
    caches = []
    for idx in sorted(Path("/sys/devices/system/cpu/cpu0/cache").glob("index*")):
        lvl, typ, size = (_read(str(idx / f)).strip() for f in ("level", "type", "size"))
        if size:
            name = f"L{lvl}" + ({"Data": "d", "Instruction": "i"}.get(typ, ""))
            caches.append(f"{name} {size}")
    freqs = [int(_read(f"/sys/devices/system/cpu/cpu{i}/cpufreq/scaling_cur_freq") or 0)
             for i in range(os.cpu_count() or 1)]
    flags = set(lscpu.get("Flags", "").split())
    isa = [f for f in ("sse4_2", "avx", "avx2", "avx512f", "aes", "sha_ni", "fma", "bmi2", "rdrand", "vmx", "svm") if f in flags]
    vulns = []
    for p in sorted(Path("/sys/devices/system/cpu/vulnerabilities").glob("*")):
        status = _read(str(p)).strip()
        state = "ok" if status.startswith("Not affected") else "bad" if status.startswith("Vulnerable") else "mitigated"
        vulns.append({"name": p.name.replace("_", " "), "status": status, "state": state})
    cpufreq = "/sys/devices/system/cpu/cpu0/cpufreq"
    return {
        "model": lscpu.get("Model name", ""),
        "vendor": lscpu.get("Vendor ID", ""),
        "arch": lscpu.get("Architecture", ""),
        "sockets": lscpu.get("Socket(s)", ""),
        "cores": lscpu.get("Core(s) per socket", ""),
        "threads_per_core": lscpu.get("Thread(s) per core", ""),
        "logical": os.cpu_count(),
        "family_model_stepping": f"{lscpu.get('CPU family', '?')} / {lscpu.get('Model', '?')} / {lscpu.get('Stepping', '?')}",
        "microcode": next((l.split(":")[1].strip() for l in _read("/proc/cpuinfo").splitlines() if l.startswith("microcode")), ""),
        "mhz_now": round(sum(freqs) / len(freqs) / 1000) if any(freqs) else None,
        "mhz_min": round(int(_read(f"{cpufreq}/cpuinfo_min_freq") or 0) / 1000) or None,
        "mhz_max": round(int(_read(f"{cpufreq}/cpuinfo_max_freq") or 0) / 1000) or None,
        "governor": _read(f"{cpufreq}/scaling_governor").strip(),
        "driver": _read(f"{cpufreq}/scaling_driver").strip(),
        "epp": _read(f"{cpufreq}/energy_performance_preference").strip(),
        "caches": caches,
        "virtualization": lscpu.get("Virtualization", ""),
        "address_sizes": lscpu.get("Address sizes", ""),
        "bogomips": lscpu.get("BogoMIPS", ""),
        "isa": isa,
        "vulnerabilities": vulns,
    }


def storage_facts() -> dict:
    disks = []
    for line in _run(["lsblk", "-dno", "NAME,MODEL,SIZE,ROTA,TRAN,TYPE"]).splitlines():
        f = line.split()
        if len(f) < 4 or f[-1] != "disk":
            continue
        name, size, rota, tran = f[0], f[-4], f[-3], f[-2]
        model = " ".join(f[1:-4])
        disks.append({
            "name": name, "model": model, "size": size, "tran": tran,
            "kind": "HDD" if rota == "1" else "SSD",
            "scheduler": next((s.strip("[]") for s in _read(f"/sys/block/{name}/queue/scheduler").split() if s.startswith("[")), ""),
        })
    mounts = []
    for line in _run(["findmnt", "-rno", "TARGET,SOURCE,FSTYPE,OPTIONS", "-t", "ext4,xfs,btrfs,vfat,zfs,f2fs"]).splitlines():
        f = line.split()
        if len(f) < 4:
            continue
        target = f[0].replace("\\x20", " ")
        # Bind mounts (source "dev[/path]") are views of a filesystem already
        # listed, e.g. the dashboard service's own sandbox; skip them.
        if "[" in f[1]:
            continue
        try:
            du = shutil.disk_usage(target)
        except OSError:
            continue
        mounts.append({"target": target, "source": f[1], "fstype": f[2],
                       "options": ",".join(o for o in f[3].split(",") if o in ("ro", "rw", "relatime", "noatime", "discard") or o.startswith("errors=")),
                       "total": du.total, "used": du.used, "free": du.free})
    swaps = [l.split()[0] + " " + l.split()[1] for l in _read("/proc/swaps").splitlines()[1:] if l.strip()]
    lvm = _run(["lsblk", "-rno", "NAME,TYPE"])
    return {"disks": disks, "mounts": mounts, "swap": swaps,
            "lvm": sorted({l.split()[0] for l in lvm.splitlines() if l.endswith(" lvm")})}


def network_facts() -> dict:
    ifaces = []
    for d in json.loads(_run(["ip", "-j", "addr"]) or "[]"):
        name = d.get("ifname", "")
        if name.startswith(("veth", "lo")):
            continue
        addrs = [f"{a['local']}/{a['prefixlen']}" for a in d.get("addr_info", []) if a.get("scope") != "link"]
        ifaces.append({"name": name, "state": d.get("operstate", ""), "mac": d.get("address", ""),
                       "mtu": d.get("mtu"), "addrs": addrs})
    route = _run(["ip", "-j", "route", "show", "default"])
    gw = next(iter(json.loads(route or "[]")), {})
    dns = [l.split()[1] for l in _read("/etc/resolv.conf").splitlines() if l.startswith("nameserver")]
    wifi = {}
    for line in _read("/proc/net/wireless").splitlines()[2:]:
        name, _, rest = line.partition(":")
        f = rest.split()
        if len(f) >= 3:
            wifi = {"iface": name.strip(), "quality": f[1].rstrip("."), "signal_dbm": f[2].rstrip(".")}
    link = _run(["iw", "dev", wifi.get("iface", ""), "link"]) if wifi else ""
    for line in link.splitlines():
        line = line.strip()
        if line.startswith("SSID:"):
            wifi["ssid"] = line[5:].strip()
        elif line.startswith("tx bitrate:"):
            wifi["bitrate"] = line.split(":", 1)[1].strip().split(" MBit/s")[0] + " Mbit/s"
        elif line.startswith("freq:"):
            wifi["freq"] = line.split(":", 1)[1].strip() + " MHz"
    ts = {}
    try:
        st = json.loads(_run(["tailscale", "status", "--json", "--peers=false"]) or "{}")
        s = st.get("Self", {})
        ts = {"ips": s.get("TailscaleIPs", []), "name": s.get("DNSName", "").rstrip("."),
              "version": st.get("Version", "").split("-")[0], "online": s.get("Online"),
              "relay": s.get("Relay", "")}
    except ValueError:
        pass
    return {"interfaces": ifaces, "gateway": gw.get("gateway", ""), "gateway_dev": gw.get("dev", ""),
            "dns": dns, "wifi": wifi, "tailscale": ts}


def software_facts() -> dict:
    claude = Path.home() / ".local/bin/claude"
    v = lambda args, pick=lambda s: s: pick(_run(args).splitlines()[0]) if _run(args) else ""  # noqa: E731
    upgradable = [l for l in _run(["apt", "list", "--upgradable"], timeout=20).splitlines() if "/" in l]
    security = [l for l in upgradable if "-security" in l]
    kernels = sorted((p.name.removeprefix("vmlinuz-") for p in Path("/boot").glob("vmlinuz-*")), key=_version_key)
    return {
        "systemd": v(["systemctl", "--version"], lambda s: s.split("(")[1].rstrip(")") if "(" in s else s),
        "docker": v(["docker", "--version"], lambda s: s.replace("Docker version ", "").split(",")[0]),
        "compose": v(["docker", "compose", "version", "--short"]),
        "tailscale": v(["tailscale", "version"]),
        "python": sys_version(),
        "git": v(["git", "--version"], lambda s: s.replace("git version ", "")),
        "tmux": v(["tmux", "-V"], lambda s: s.replace("tmux ", "")),
        "ttyd": v(["ttyd", "--version"], lambda s: s.replace("ttyd version ", "").split("-")[0]),
        "claude": v([str(claude), "--version"], lambda s: s.split()[0]) if claude.exists() else "",
        "packages": len(_run(["dpkg-query", "-f", ".\n", "-W"]).splitlines()),
        "upgradable": len(upgradable),
        "security_updates": len(security),
        "upgradable_names": [l.split("/")[0] for l in upgradable][:12],
        "kernels_installed": kernels,
    }


def sys_version() -> str:
    import platform
    return platform.python_version()


def health_facts(kernel_release: str, kernels: list[str], ntp: bool) -> dict:
    failed = [l.split()[0] for l in _run(["systemctl", "list-units", "--failed", "--no-legend", "--plain"]).splitlines() if l.strip()]
    newest = kernels[-1] if kernels else kernel_release
    newer = newest if _version_key(newest) > _version_key(kernel_release) else ""
    return {
        "failed_units": failed,
        "reboot_required": Path("/run/reboot-required").exists() or bool(newer),
        "reboot_pkgs": [p for p in _read("/run/reboot-required.pkgs").split()],
        "newer_kernel": newer,
        "ntp_synced": ntp,
    }


def host_facts() -> dict:
    global _info_cache
    with _info_lock:
        if _info_cache and time.monotonic() - _info_cache[0] < INFO_EVERY:
            return _info_cache[1]
    osr = _kv_file("/etc/os-release")
    un = os.uname()
    td = _kv_file_text(_run(["timedatectl", "show"]))
    up = float((_read("/proc/uptime").split() or ["0"])[0])
    taint = int(_read("/proc/sys/kernel/tainted").strip() or 0)
    procs = (_read("/proc/loadavg").split() or ["", "", "", "0/0"])[3]
    file_nr = _read("/proc/sys/fs/file-nr").split()
    lockdown = next((s.strip("[]") for s in _read("/sys/kernel/security/lockdown").split() if s.startswith("[")), "")
    cmdline = _read("/proc/cmdline").strip()
    sw = software_facts()
    facts = {
        "os": {
            "name": osr.get("PRETTY_NAME", ""),
            "version": osr.get("DEBIAN_VERSION_FULL") or osr.get("VERSION_ID", ""),
            "codename": osr.get("VERSION_CODENAME", ""),
            "id": osr.get("ID", ""),
            "hostname": un.nodename,
            "timezone": td.get("Timezone", ""),
            "ntp": td.get("NTPSynchronized") == "yes",
            "boot_time": int(time.time() - up),
            "users": len(_run(["who"]).splitlines()),
            "lsm": _read("/sys/kernel/security/lsm").strip().split(","),
        },
        "machine": {
            "vendor": _dmi("sys_vendor"), "product": _dmi("product_name"), "family": _dmi("product_family"),
            "board": f"{_dmi('board_vendor')} {_dmi('board_name')}".strip(),
            "chassis": CHASSIS.get(_dmi("chassis_type"), _dmi("chassis_type")),
            "bios": f"{_dmi('bios_vendor')} {_dmi('bios_version')} ({_dmi('bios_date')})".strip(),
            "firmware": "UEFI" if Path("/sys/firmware/efi").exists() else "BIOS (legacy)",
            "secure_boot": _secure_boot(),
        },
        "kernel": {
            "release": un.release,
            "build": un.version,
            "arch": un.machine,
            "cmdline": cmdline,
            "modules": len(_read("/proc/modules").splitlines()),
            "tainted": [TAINT[i] for i in range(len(TAINT)) if taint >> i & 1],
            "lockdown": lockdown,
            "processes": _count_processes(),
            "threads": procs.split("/")[1] if "/" in procs else "",
            "open_files": file_nr[0] if file_nr else "",
            "file_max": file_nr[2] if len(file_nr) > 2 else "",
            "pid_max": _read("/proc/sys/kernel/pid_max").strip(),
            "swappiness": _read("/proc/sys/vm/swappiness").strip(),
            "entropy": _read("/proc/sys/kernel/random/entropy_avail").strip(),
            "preempt": "PREEMPT_DYNAMIC" if "PREEMPT_DYNAMIC" in un.version else ("PREEMPT" if "PREEMPT" in un.version else "none"),
            "hz": _kernel_hz(un.release),
        },
        "cpu": cpu_facts(),
        "storage": storage_facts(),
        "network": network_facts(),
        "software": sw,
    }
    facts["health"] = health_facts(un.release, sw["kernels_installed"], facts["os"]["ntp"])
    with _info_lock:
        _info_cache = (time.monotonic(), facts)
    return facts


def _kv_file_text(text: str) -> dict[str, str]:
    return dict(l.split("=", 1) for l in text.splitlines() if "=" in l)


def _secure_boot() -> str:
    for p in Path("/sys/firmware/efi/efivars").glob("SecureBoot-*"):
        try:
            return "on" if p.read_bytes()[-1] == 1 else "off"
        except OSError:
            return "unknown"
    return "off" if Path("/sys/firmware/efi").exists() else "n/a"


def _count_processes() -> int:
    return sum(1 for d in Path("/proc").iterdir() if d.name.isdigit())


def _version_key(release: str) -> list:
    """6.12.118+deb13-amd64 -> [6, 12, 118, ...] so 6.12.99 sorts before 6.12.118."""
    return [int(x) if x.isdigit() else x for x in re.split(r"[.+-]", release)]


def _kernel_hz(release: str) -> str:
    for line in _read(f"/boot/config-{release}").splitlines():
        if line.startswith("CONFIG_HZ="):
            return line.split("=")[1] + " Hz"
    return ""
