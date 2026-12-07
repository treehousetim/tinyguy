"""Installing, turning on and off, updating and removing plugins, in the background (as root).

The System page's Plugins tab asks the root helper (plugins_* operations,
lib/tinyguy/provision.py), which checks the request and starts this job as its own
transient systemd unit (tinyguy-plugins-job). The daily timer runs `daily` (upgrade.py
auto, after the agents' step). Every kind holds the plugins lock (plugins.locked()), so two
never change plugins at once.

    check     fetch every source (lib/tinyguy/pluginstore.py), read its catalog and each
              version's manifest, record the commit of each tag seen for the first time,
              and write plugins-index.json (what the Plugins tab lists)
    install   one version of a plugin from a source: fetched, its tag's commit checked
              against the one recorded, copied to /opt/tinyguy/plugins/<id>/<version>/, and
              recorded in plugins.json. When the plugin is on, the new version is applied
              (extension points, everyone's files); when that fails, `current` goes back to
              the previous version, which is applied again. The previous version's folder is
              deleted only after the new one has been applied without a failure.
    update    install the newest compatible version from the plugin's own source
    on / off  apply or undo a plugin's extension points (lib/tinyguy/pluginapply.py), for
              the whole machine and each person; then [plugins] on in the config
    settings  write everyone's files of a plugin again (the root helper saved its settings)
    remove    turn it off when it is on, then delete its folder and its records
    daily     check; unlink a command whose name has become a program on root's PATH; for
              each requested plugin (plugins.json "pending", written by migration 0001 or
              `request`): with [upgrade] auto = true, install it (audited); otherwise leave it
              for an admin (System settings → Plugins offers it). A request expires after
              30 days. `requests` is the same step, run by an upgrade right after its
              migrations.

Its state is /var/lib/tinyguy/plugins-job.json (root's, mode 644): kind, id, running,
started, finished, error, and the last lines of its output.

    python3 -m tinyguy.pluginjob run --kind KIND [--id ID] [--source URL] [--version V] [--commit C] [--actor LOGIN]
    python3 -m tinyguy.pluginjob daily | requests | status | request ID [--source URL]
"""
from __future__ import annotations

import argparse
import dataclasses
import logging
import os
import sys
import time
from dataclasses import dataclass, field
from pathlib import Path

from . import config as cfg
from . import pluginapply as pa
from . import plugins as pl
from . import pluginstore as ps
from .upgrade import strip_ansi

JOB = Path(os.environ.get("TINYGUY_PLUGINS_JOB", "/var/lib/tinyguy/plugins-job.json"))
UNIT = "tinyguy-plugins-job"
OUTPUT_TAIL = 8000
KINDS = ("check", "install", "update", "on", "off", "settings", "remove")
log = logging.getLogger("tinyguy-plugins")


@dataclass
class Where:
    """The plugins' files (tests: temporary ones)."""
    root: Path = field(default_factory=lambda: pl.ROOT)
    state: Path = field(default_factory=lambda: pl.STATE)
    index: Path = field(default_factory=lambda: pl.INDEX)
    cache: Path = field(default_factory=lambda: pl.CACHE)
    bin: Path = field(default_factory=lambda: pl.BIN)
    job: Path = field(default_factory=lambda: JOB)


# ------------------------------------------------------------------ the job's state file
def read_job(path: Path | None = None) -> dict:
    return pl.read_json(path or JOB)


def write_job(d: dict, path: Path | None = None) -> None:
    pl.write_json(path or JOB, d)


def unit_active() -> bool:
    """Is a unit that runs this job active: its own, or the daily timer's?"""
    import subprocess
    return subprocess.run(["systemctl", "is-active", "--quiet", UNIT + ".service", "tinyguy-upgrade.service"],
                          check=False).returncode == 0


def running(path: Path | None = None, active=unit_active) -> bool:
    return bool(read_job(path).get("running")) and active()


# ------------------------------------------------------------------ helpers
def _with_on(c: cfg.Config, pid: str, on: bool) -> cfg.Config:
    """<c> with <pid> added to or taken out of [plugins] on (in memory)."""
    ids = [p for p in c.plugins.on if p != pid] + ([pid] if on else [])
    return dataclasses.replace(c, plugins=dataclasses.replace(c.plugins, on=tuple(ids)))


def _people(helper):
    from . import provision
    return [u for u in helper.registry().users if u.status == "active" and provision.account_exists(u.unix)]


def sync_people(helper, w: Where, c: cfg.Config, st: dict, pid: str, say) -> int:
    """Everyone's files of plugin <pid> written (or removed), as each person. Returns the
    number of people for whom it failed."""
    from . import provision
    failed = done = 0
    for u in _people(helper):
        try:
            if not getattr(helper, "dry_run", False):
                for line in pa.sync_person(u.unix, str(helper._home(u)), u.login, c, st, provision.run_as, w.root,
                                           only=pid):
                    log.info("%s: %s", u.login, line)
            done += 1
        except Exception as e:  # noqa: BLE001  (one person's failure doesn't stop the others)
            failed += 1
            log.warning("%s: %s files failed: %s", u.login, pid, str(e)[:300])
    # The job's output (plugins-job.json, which the dashboard shows) counts people; who is in
    # the root helper's log (journalctl -u tinyguy-provision, or the job's unit).
    say(f"  {pid} files: written or checked for {done} person(s)" + (f"; NOT OK for {failed} (the journal says who)"
                                                                     if failed else ""))
    return failed


def _others(c: cfg.Config, st: dict, pid: str, key: str) -> dict[str, str]:
    """{name: plugin} of the other turned-on plugins' recorded commands or agent paths."""
    return {n: o for o in pl.on_plugins(c, st) if o != pid for n in st[key].get(o, [])}


# ------------------------------------------------------------------ on and off
def apply(helper, w: Where, pid: str, say) -> int:
    """Apply <pid>'s extension points (its installed `current` version) and record it as on.
    Refused (PluginError) before anything changes when a command name or an agent file is
    taken. Returns the number of people whose files failed."""
    c, st = helper.config(), pl.read_state(w.state)
    rec = st["installed"].get(pid)
    if rec is None:
        raise pl.PluginError(f"{pid} isn't installed")
    m = pl.installed_manifest(pid, rec["version"], w.root)
    if not pl.compatible(m):
        raise pl.PluginError(f"{m.name} {m.version} needs Tiny Guy {m.requires_tinyguy} or newer")
    pa.check_templates(m, pl.plugin_dir(pid, rec["version"], w.root))
    taken = sorted(set(pa.agent_paths(m)) & set(_others(c, st, pid, "agent_paths")))
    if taken:
        raise pl.PluginError(f"another plugin writes ~/{taken[0]}")
    ps.set_current(pid, rec["version"], w.root)
    old = st["commands"].get(pid, [])
    linked = pa.link_commands(m, _others(c, st, pid, "commands"), w.bin, w.root)
    gone = pa.unlink_commands(pid, [n for n in old if n not in linked], w.bin, w.root)
    st["commands"][pid] = linked
    st["agent_paths"][pid] = sorted(set(st["agent_paths"].get(pid, [])) | set(pa.agent_paths(m)))
    pl.write_state(st, w.state)
    say(f"commands: {', '.join(linked) or 'none'}" + (f" (removed {', '.join(gone)})" if gone else ""))
    c = _with_on(c, pid, True)
    failed = sync_people(helper, w, c, st, pid, say)
    helper.save_plugins_config(lambda p: dataclasses.replace(p, on=c.plugins.on), "on", pid)
    return failed


def undo(helper, w: Where, pid: str, say) -> int:
    """Undo <pid>'s extension points: its links, everyone's files with its marker; then take
    it out of [plugins] on. Returns the number of people whose files failed (their paths stay
    recorded, so the next run removes them)."""
    c, st = _with_on(helper.config(), pid, False), pl.read_state(w.state)
    gone = pa.unlink_commands(pid, st["commands"].get(pid, []), w.bin, w.root)
    st["commands"].pop(pid, None)
    pl.write_state(st, w.state)
    say(f"commands removed: {', '.join(gone) or 'none'}")
    helper.save_plugins_config(lambda p: dataclasses.replace(p, on=c.plugins.on), "off", pid)
    failed = sync_people(helper, w, c, st, pid, say)
    if not failed:
        st = pl.read_state(w.state)
        st["agent_paths"].pop(pid, None)
        pl.write_state(st, w.state)
    return failed


def set_on(helper, w: Where, pid: str, on: bool, say) -> int:
    """Turn <pid> on or off. Turning on removes a kept previous version once it applied
    without a failure."""
    if not on:
        return undo(helper, w, pid, say)
    failed = apply(helper, w, pid, say)
    if not failed:
        _drop_previous(w, pid, say)
    return failed


def _drop_previous(w: Where, pid: str, say) -> None:
    st = pl.read_state(w.state)
    rec = st["installed"].get(pid) or {}
    prev = rec.pop("previous", None)
    if prev:
        ps.remove_version(pid, prev.get("version", ""), w.root)
        pl.write_state(st, w.state)
        say(f"removed the previous version, {prev.get('version')}")


# ------------------------------------------------------------------ install, update, remove
def _entry(repo: Path, pid: str) -> pl.CatalogEntry:
    catalog = pl.parse_catalog(ps.read_file(repo, ps.head(repo), "catalog.toml"))
    entry = next((e for e in catalog if e.id == pid), None)
    if entry is None:
        raise pl.PluginError(f"the source's catalog has no plugin {pid}")
    return entry


def resolve(w: Where, st: dict, source: str, pid: str, version: str,
            reviewed: str = "") -> tuple[Path, pl.CatalogEntry, str]:
    """Fetch <source>; the catalog entry and the commit of <pid>'s <version>. Refused: a
    folder other than the one first pinned for <pid>, a commit other than the one first
    pinned for that version, or one other than <reviewed> (the commit the admin saw)."""
    repo = ps.fetch(source, w.cache)
    entry = _entry(repo, pid)
    first_path = ps.pinned_path(st, source, pid, entry.path)
    if first_path != entry.path:
        raise pl.PluginError(f"the catalog moved {pid} from {first_path}/ to {entry.path}/; a moved plugin is refused")
    tag = pl.tag_for(entry.path, version)
    commit = ps.tags(repo).get(tag)
    if not commit:
        raise pl.PluginError(f"the source has no tag {tag}")
    first = ps.pin(st, source, pid, version, commit)
    if first != commit:
        raise pl.PluginError(f"the tag {tag} points to {commit[:12]}, but it pointed to {first[:12]} when Tiny Guy "
                             "first saw it; a moved tag is refused (publish a new version instead)")
    if reviewed and reviewed != commit:
        raise pl.PluginError(f"{pid} {version} is commit {commit[:12]} now, not {reviewed[:12]}, the one shown "
                             "when it was chosen; check again and review it")
    return repo, entry, commit


def install(helper, w: Where, source: str, pid: str, version: str, actor: str, say, turn_on: bool = False,
            reviewed: str = "") -> int:
    """Install <pid> <version> from <source> (at <reviewed>, the commit the admin saw), and
    apply it when it is on (or <turn_on>). Returns the number of people whose files failed.
    PluginError when it is refused, or when applying it failed and the previous version was
    put back."""
    c, st = helper.config(), pl.read_state(w.state)
    if source not in c.plugins.sources:
        raise pl.PluginError(f"{source} isn't one of this machine's plugin sources")
    prev = st["installed"].get(pid)
    if prev and prev.get("source") != source:
        raise pl.PluginError(f"{pid} is installed from {prev.get('source')}; remove it first")
    try:
        repo, entry, commit = resolve(w, st, source, pid, version, reviewed)
    finally:
        pl.write_state(st, w.state)                 # pins recorded from their first sight, refused or not
    m = pl.parse_manifest(ps.read_file(repo, commit, f"{entry.path}/plugin.toml"), pid)
    if not pl.compatible(m):
        raise pl.PluginError(f"{m.name} {version} needs Tiny Guy {m.requires_tinyguy} or newer (plugin API {m.plugin_api})")
    m, d = ps.install_version(repo, entry, version, commit, w.root)
    pa.check_templates(m, d)
    say(f"installed {m.name} {version} (commit {commit[:12]}) in {d}")
    keep = prev if prev and prev.get("version") != version else (prev or {}).get("previous")
    rec = {"version": version, "commit": commit, "source": source, "path": entry.path,
           "installed": int(time.time()), "by": actor}
    if keep:
        rec["previous"] = {"version": keep["version"], "commit": keep["commit"]}
    older = (prev or {}).get("previous")                 # one previous version is kept, never two
    if older and older.get("version") not in (version, (keep or {}).get("version")):
        ps.remove_version(pid, older["version"], w.root)
    st = pl.read_state(w.state)
    st["installed"][pid] = rec
    st["pending"].pop(pid, None)
    pl.write_state(st, w.state)
    if pid not in c.plugins.on and not turn_on:
        ps.set_current(pid, version, w.root)
        return 0
    return _apply_or_roll_back(helper, w, pid, rec, prev, say)


def _apply_or_roll_back(helper, w: Where, pid: str, rec: dict, prev: dict | None, say) -> int:
    """Apply the version just installed; on any failure put the previous one back."""
    try:
        failed = apply(helper, w, pid, say)
        if failed:
            raise pl.PluginError(f"{failed} person(s)' files failed")
    except Exception as e:
        if not prev:
            raise
        say(f"NOT OK: {rec['version']} didn't apply ({str(e)[:300]}); going back to {prev['version']}")
        st = pl.read_state(w.state)
        st["installed"][pid] = prev
        pl.write_state(st, w.state)
        apply(helper, w, pid, say)
        ps.remove_version(pid, rec["version"], w.root)
        raise pl.PluginError(f"{rec['version']} didn't apply; {prev['version']} is back in use: {str(e)[:300]}") from None
    _drop_previous(w, pid, say)
    return 0


def update(helper, w: Where, pid: str, actor: str, say, version: str = "", reviewed: str = "") -> int:
    """Install the newest compatible version of <pid> from its own source; with <reviewed>,
    only when that is still <version> at that commit (what the admin saw)."""
    st = pl.read_state(w.state)
    rec = st["installed"].get(pid)
    if rec is None:
        raise pl.PluginError(f"{pid} isn't installed")
    index = check(helper, w, say)
    best = newest_in(index, rec["source"], pid)
    if best is None or pl.version_tuple(best["version"]) <= pl.version_tuple(rec["version"]):
        say(f"{pid}: {rec['version']} is the newest compatible version")
        return 0
    if reviewed and (best["commit"] != reviewed or best["version"] != version):
        raise pl.PluginError(f"the newest version of {pid} is {best['version']} (commit {best['commit'][:12]}), not the "
                             "one shown when Update was chosen; review it again")
    return install(helper, w, rec["source"], pid, best["version"], actor, say, reviewed=best["commit"])


def remove(helper, w: Where, pid: str, say) -> int:
    """Turn <pid> off when it is on, then delete its folder and records."""
    failed = 0
    if pid in helper.config().plugins.on:
        failed = undo(helper, w, pid, say)
    ps.remove_all(pid, w.root)
    st = pl.read_state(w.state)
    for k in ("installed", "settings", "pending", "commands"):
        st[k].pop(pid, None)
    pl.write_state(st, w.state)
    say(f"removed {pid}")
    return failed


def save_settings(w: Where, pid: str, values: dict) -> dict:
    """Save <pid>'s settings, checked against its installed manifest (PluginError when one
    isn't valid). Returns them all. The caller holds the plugins lock."""
    st = pl.read_state(w.state)
    rec = st["installed"].get(pid)
    if rec is None:
        raise pl.PluginError(f"{pid} isn't installed")
    m = pl.installed_manifest(pid, rec["version"], w.root)
    st["settings"][pid] = {**pl.effective_settings(m, st["settings"].get(pid)), **pl.check_settings(m, values)}
    pl.write_state(st, w.state)
    return st["settings"][pid]


def resync(helper, w: Where, pid: str, say) -> int:
    """Write everyone's files of <pid> again (after its settings changed), when it is on."""
    c, st = helper.config(), pl.read_state(w.state)
    if pid not in pl.on_plugins(c, st):
        say(f"{pid} is off: no files to write")
        return 0
    return sync_people(helper, w, c, st, pid, say)


# ------------------------------------------------------------------ check, daily
def newest_in(index: dict, source: str, pid: str) -> dict | None:
    for s in index.get("sources", []):
        if s.get("url") == source:
            for p in s.get("plugins", []):
                if p.get("id") == pid:
                    return ps.newest(p)
    return None


def check(helper, w: Where, say) -> dict:
    """Fetch each source and write the index; record the pins seen for the first time. One
    source's failure, whatever it is, is reported in the index and doesn't stop the others."""
    c, st = helper.config(), pl.read_state(w.state)
    tg = pl.tinyguy_version()
    index = {"checked": int(time.time()), "tinyguy": ".".join(map(str, tg)), "sources": []}
    for url in c.plugins.sources:
        try:
            info = ps.scan(url, ps.fetch(url, w.cache), st, tg)
        except Exception as e:  # noqa: BLE001  (a source's failure is shown, never a crash)
            info = {"url": url, "error": str(e)[:300] or type(e).__name__, "plugins": []}
        say(f"{url}: " + (info["error"] or f"{len(info['plugins'])} plugin(s)"))
        index["sources"].append(info)
    pl.write_state(st, w.state)
    index["updates"] = updates(index, st)
    index["requests"] = requests(index, st)
    pl.write_json(w.index, index)
    return index


def updates(index: dict, st: dict) -> list[dict]:
    """The installed plugins with a newer compatible version in their source."""
    out = []
    for pid, rec in sorted(st["installed"].items()):
        best = newest_in(index, rec.get("source", ""), pid)
        if best and pl.version_tuple(best["version"]) > pl.version_tuple(rec["version"]):
            out.append({"id": pid, "name": (best.get("manifest") or {}).get("name", pid),
                        "installed": rec["version"], "newest": best["version"], "commit": best["commit"]})
    return out


def expired(want: dict, now: float | None = None) -> bool:
    """Is this request older than REQUEST_DAYS?"""
    since = want.get("since") if isinstance(want.get("since"), (int, float)) else 0
    return (now or time.time()) - since > pl.REQUEST_DAYS * 86400


def requests(index: dict, st: dict) -> list[dict]:
    """Each requested plugin: {id, source, on, by, since, expired, version, commit, name}; the
    version and commit an admin would install (the newest compatible one), or "" while its
    source has none."""
    out = []
    for pid, want in sorted(st["pending"].items()):
        best = newest_in(index, want.get("source", ""), pid) or {}
        out.append({"id": pid, "source": want.get("source", ""), "on": bool(want.get("on")), "by": want.get("by", ""),
                    "since": want.get("since", 0), "expired": expired(want), "version": best.get("version", ""),
                    "commit": best.get("commit", ""), "name": (best.get("manifest") or {}).get("name", pid)})
    return out


def request(w: Where, pid: str, source: str, on: bool, by: str) -> None:
    """Record that <pid> should be installed from <source> (and turned on): shown to admins
    in System settings → Plugins, with the version and commit they would install; installed
    by the daily check only on a machine with [upgrade] auto = true. Expires after
    REQUEST_DAYS days."""
    if not pl.ID_RE.fullmatch(pid):
        raise pl.PluginError("bad plugin id")
    source = cfg.normalize_source(source)
    with pl.locked(w.state):
        st = pl.read_state(w.state)
        if pid not in st["installed"]:
            st["pending"][pid] = {"source": source, "on": on, "since": int(time.time()), "by": by}
            pl.write_state(st, w.state)


def recheck_commands(w: Where, say) -> list[str]:
    """Unlink each plugin command whose name has become a program on root's PATH since it
    was linked (recorded as blocked, and audited). Returns the names unlinked."""
    from . import provision
    st, gone = pl.read_state(w.state), []
    for pid, names in sorted(st["commands"].items()):
        for name, where in pa.blocked_commands(list(names)).items():
            pa.unlink_commands(pid, [name], w.bin, w.root)
            names.remove(name)
            st["blocked"].setdefault(pid, []).append(name)
            gone.append(name)
            say(f"NOT OK: {pid}'s command {name} was unlinked: {where} is a program on root's PATH")
            provision.audit("plugins", f"unlinked id={pid} command={name} (on root's PATH: {where})", "daily check")
    if gone:
        pl.write_state(st, w.state)
    return gone


def handle_requests(helper, w: Where, index: dict, say, auto: bool) -> list[str]:
    """Each requested plugin: with <auto> ([upgrade] auto = true), installed (and turned on)
    at the newest compatible version, audited; otherwise left for an admin, and said so.
    Expired requests are only reported. Returns a line per request, for the upgrade's output."""
    from . import provision
    lines = []
    for r in requests(index, pl.read_state(w.state)):
        pid = r["id"]
        if r["expired"]:
            lines.append(f"{pid}: the request has expired ({pl.REQUEST_DAYS} days); install it in System settings → Plugins")
        elif not r["version"]:
            lines.append(f"{pid} is a plugin: {r['source']} has no release of it that this Tiny Guy can run yet; "
                         "System settings → Plugins shows it when one exists")
        elif not auto:
            lines.append(f"{pid} is a plugin: install it in System settings → Plugins ({r['version']}, commit "
                         f"{r['commit'][:12]})")
        else:
            try:
                provision.audit("plugins", f"auto install id={pid} version={r['version']} commit={r['commit'][:12]} "
                                           f"source={r['source']}", "daily check ([upgrade] auto)")
                install(helper, w, r["source"], pid, r["version"], f"daily check ({r['by']})", say,
                        turn_on=r["on"], reviewed=r["commit"])
                lines.append(f"{pid} {r['version']} installed" + (" and turned on" if r["on"] else ""))
            except Exception as e:  # noqa: BLE001  (reported; the request stays)
                lines.append(f"{pid}: NOT OK: {str(e)[:300]}")
    for line in lines:
        say(line)
    return lines


def daily(helper, w: Where, say, auto: bool | None = None) -> dict:
    """The daily timer's plugins step: check every source, unlink commands that have become
    programs on root's PATH, and handle requested plugins (handle_requests; <auto>: [upgrade]
    auto). Returns the index."""
    from . import upgrade as up
    auto = up.settings()["auto"] if auto is None else auto
    with pl.locked(w.state):
        index = check(helper, w, say)
        recheck_commands(w, say)
        handle_requests(helper, w, index, say, auto)
        st = pl.read_state(w.state)
        index["updates"], index["requests"] = updates(index, st), requests(index, st)
        pl.write_json(w.index, index)
    say("plugins: " + (", ".join(f"{u['name']} {u['newest']} available" for u in index["updates"]) or "up to date"))
    return index


# ------------------------------------------------------------------ the job
def run(helper=None, w: Where | None = None, kind: str = "check", pid: str = "", source: str = "",
        version: str = "", actor: str = "", commit: str = "") -> dict:
    """One job (as root): its state file is written as it goes; returns the final state."""
    from . import provision
    helper = helper or provision.Helper()
    w = w or Where()
    st = {"running": True, "kind": kind, "id": pid, "started": int(time.time()), "finished": 0, "error": "",
          "output": ""}
    write_job(st, w.job)
    lines: list[str] = []

    def say(text: str) -> None:
        lines.append(strip_ansi(text))
        st["output"] = "\n".join(lines)[-OUTPUT_TAIL:]
        write_job(st, w.job)

    failed = 0
    try:
        with pl.locked(w.state):
            if kind == "check":
                check(helper, w, say)
            elif kind == "install":
                want = pl.read_state(w.state)["pending"].get(pid) or {}
                failed = install(helper, w, source, pid, version, actor, say, turn_on=bool(want.get("on")),
                                 reviewed=commit)
            elif kind == "update":
                failed = update(helper, w, pid, actor, say, version, commit)
            elif kind in ("on", "off"):
                failed = set_on(helper, w, pid, kind == "on", say)
            elif kind == "settings":
                failed = resync(helper, w, pid, say)
            elif kind == "remove":
                failed = remove(helper, w, pid, say)
            else:
                raise pl.PluginError(f"unknown kind {kind}")
        st["error"] = f"{failed} step(s) didn't work; the NOT OK lines say which" if failed else ""
    except Exception as e:  # noqa: BLE001  (every failure ends the job with its reason)
        say(f"NOT OK: {str(e)[:1000] or type(e).__name__}")
        st["error"] = str(e)[:1000] or type(e).__name__
    finally:
        st.update(running=False, finished=int(time.time()), output="\n".join(lines)[-OUTPUT_TAIL:])
        write_job(st, w.job)
    return st


def main(argv: list[str] | None = None) -> int:
    import json
    ap = argparse.ArgumentParser(prog="tinyguy-pluginjob")
    ap.add_argument("what", choices=["run", "daily", "requests", "status", "request"])
    ap.add_argument("plugin", nargs="?", default="")
    ap.add_argument("--kind", choices=KINDS, default="check")
    ap.add_argument("--id", default="")
    ap.add_argument("--source", default="")
    ap.add_argument("--version", default="")
    ap.add_argument("--actor", default="")
    ap.add_argument("--commit", default="")
    a = ap.parse_args(argv)
    if a.what == "status":
        print(json.dumps(read_job(), indent=1))
        return 0
    if os.geteuid() != 0:
        print(f"pluginjob {a.what} is for root (the root helper and the daily timer start it)", file=sys.stderr)
        return 2
    if a.what == "request":
        request(Where(), a.plugin, a.source or cfg.BUILTIN_PLUGIN_SOURCE, True, a.actor or "installer")
        print(f"requested {a.plugin}: System settings → Plugins offers it to install once its source has a "
              "release this Tiny Guy can run")
        return 0
    if a.what in ("daily", "requests"):
        from . import provision
        daily(provision.Helper(), Where(), print)       # requests: right after an upgrade's migrations
        return 0
    st = run(kind=a.kind, pid=a.id, source=a.source, version=a.version, actor=a.actor, commit=a.commit)
    return 0 if not st["error"] else 1


if __name__ == "__main__":
    sys.exit(main())
