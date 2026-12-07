"""Agent messaging (tg-tell, tg-ask, tg-reply, tg-read, the agents' /tell and /ask commands
and skill) moves out of Tiny Guy into the messaging plugin, in treehousetim/tinyguy-plugins.

- With `[agents] messaging = true`: request the messaging plugin from the built-in source,
  turned on (plugins.json "pending"). Right after the migrations, the upgrade checks the
  plugin sources (upgrade.py plugins_requests): System settings → Plugins offers the newest
  messaging/v* release this Tiny Guy can run, with its commit, for an admin to install. Without
  a release yet, the upgrade's
  output and the Plugins tab say so.
- In every case: take `messaging` out of [agents] in /etc/tinyguy/config.toml (the previous
  file is kept as config.toml.bak, mode 600), and remove the files Tiny Guy wrote for
  messaging in each person's home folder, as the person: only files that carry the line
  `tinyguy:messaging` (the plugin writes the same files, with the same line, when it is
  turned on), and the old /usr/local/bin/tg-* links into the checkout's bin/ (install.sh
  removes them too).

Safe to run twice; on a machine that never had messaging it changes nothing.
"""
from __future__ import annotations

import os
import sys
import tomllib
from pathlib import Path

# The exact marker lines core's messaging wrote (Markdown files, Gemini CLI's TOML files).
MARKS = ["<!-- tinyguy:messaging: written by Tiny Guy while messaging between agents is on; it is removed when "
         "messaging is turned off. -->",
         "# tinyguy:messaging: written by Tiny Guy while messaging between agents is on; it is removed when "
         "messaging is turned off."]
# Every file core's messaging wrote (lib/tinyguy/agents.py before this release), under ~.
OLD_FILES = [".agents/skills/tinyguy-messaging/SKILL.md", ".claude/commands/ask.md", ".claude/commands/tell.md",
             ".claude/skills/tinyguy-messaging/SKILL.md", ".codex/prompts/ask.md", ".codex/prompts/tell.md",
             ".gemini/commands/ask.toml", ".gemini/commands/tell.toml", ".grok/skills/ask/SKILL.md",
             ".grok/skills/tell/SKILL.md"]
OLD_DIRS = ["tinyguy-messaging", "tell", "ask"]
LEGACY_BIN = Path("/usr/local/bin")


def _write(path: Path, text: str, mode: int) -> None:
    tmp = path.with_name(f".{path.name}.migrating")
    tmp.write_text(text)
    os.chmod(tmp, mode)
    os.replace(tmp, path)


def run(ctx) -> str:
    """Runs the work in a new Python process with this release's code. The upgrader that calls
    this is the previous release's, and its process has that release's tinyguy modules
    loaded already; importing them here would give the old ones."""
    import subprocess
    repo = Path(ctx["repo"])
    env = {**os.environ, "PYTHONPATH": str(repo / "lib")}
    r = subprocess.run([sys.executable, str(Path(__file__).resolve()), "--child", str(repo)],
                       env=env, capture_output=True, text=True, timeout=900, check=False)
    for line in r.stderr.splitlines():
        ctx["log"](line)
    if r.returncode:
        raise RuntimeError((r.stderr.strip().splitlines() or [f"exit status {r.returncode}"])[-1])
    return (r.stdout.strip().splitlines() or [""])[-1]


def _work(ctx) -> str:
    sys.path.insert(0, str(Path(ctx["repo"]) / "lib"))
    from tinyguy import agents as ag
    from tinyguy import config as cfg
    from tinyguy import pluginjob
    from tinyguy import provision
    from tinyguy import users as usr

    path = cfg.MACHINE_CONFIG
    if not path.is_file():
        return f"no {path}: nothing to move"
    with cfg.config_lock(path):
        notes = _config(path, cfg, pluginjob)
    if notes is None:
        return "[agents] has no messaging key: nothing to move"
    notes.append(_unlink_legacy(Path(ctx["repo"])))
    notes.append(_remove_files(ctx, ag, provision, usr))
    return "; ".join(notes)


def _unlink_legacy(repo: Path) -> str:
    """/usr/local/bin/tg-* links into the checkout's bin/ (core's, before the plugin)."""
    gone = []
    for t in ("tg-tell", "tg-ask", "tg-reply", "tg-read"):
        p = LEGACY_BIN / t
        try:
            if os.readlink(p) == str(repo / "bin" / t):
                p.unlink()
                gone.append(t)
        except OSError:
            pass
    return f"removed the links {', '.join(gone)}" if gone else "no old tg-* links"


def _config(path: Path, cfg, pluginjob) -> list[str] | None:
    """The config's part, under the config lock; None when there is nothing to move."""
    text = path.read_text()
    agents = tomllib.loads(text).get("agents")
    if not isinstance(agents, dict) or "messaging" not in agents:
        return None
    notes = []
    if agents.get("messaging") is True:
        pluginjob.request(pluginjob.Where(), "messaging", cfg.BUILTIN_PLUGIN_SOURCE, True,
                          "migration 0001 ([agents] messaging = true)")
        notes.append("requested the messaging plugin from the built-in source (System settings → Plugins)")
        plugins = cfg.parse_plugins(tomllib.loads(text).get("plugins"))
        if cfg.BUILTIN_PLUGIN_SOURCE not in plugins.sources:
            text = cfg.replace_table(text, "plugins", cfg.plugins_toml(
                cfg.PluginsConfig((*plugins.sources, cfg.BUILTIN_PLUGIN_SOURCE), plugins.on)))
            notes.append("added the built-in plugin source")
    # The other keys as they are (true/false, "x.y.z"), and no key added: the release before
    # this one, which an upgrade that fails later rolls back to, loads the result too.
    import json
    cfg.parse_agents(agents)
    new = cfg.replace_table(text, "agents", "".join(f"{k} = {json.dumps(v)}\n" for k, v in agents.items()
                                                    if k != "messaging"))
    _write(path.with_name(path.name + ".bak"), path.read_text(), 0o600)
    _write(path, new, 0o644)
    notes.append(f"removed messaging from [agents] (the previous file is {path.name}.bak)")
    return notes


def _remove_files(ctx, ag, provision, usr) -> str:
    """Core's old messaging files in each person's home folder, removed as the person."""
    removed = 0
    for u in usr.Registry.load().users:
        if u.status != "active" or not provision.account_exists(u.unix):
            continue
        home = provision.Helper._home(u)
        try:
            res = provision.run_as(u.unix, ag.u_sync_marked, str(home), {}, OLD_FILES, MARKS, OLD_DIRS, timeout=30)
            removed += len(res["removed"])
        except (provision.AsUserError, provision.Refused) as e:
            ctx["log"](f"  {u.login}: the old messaging files weren't removed: {e}")
    return f"removed {removed} old messaging file(s) from people's home folders"


if __name__ == "__main__" and sys.argv[1:2] == ["--child"]:      # run(): the work, in its own process
    try:
        print(_work({"repo": sys.argv[2], "log": lambda line: print(line, file=sys.stderr)}))
    except Exception as e:  # noqa: BLE001  (its message is the error run() reports)
        print(str(e) or type(e).__name__, file=sys.stderr)
        sys.exit(1)
