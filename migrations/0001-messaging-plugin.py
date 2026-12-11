"""Agent messaging (tg-tell, tg-ask, tg-reply, tg-read, the agents' /tell and /ask commands
and skill) moves out of Tiny Guy into the messaging plugin, in treehousetim/tinyguy-plugins.

- With `[agents] messaging = true`: request the messaging plugin from the built-in source,
  turned on (plugins.json "pending"). Right after the migrations, the upgrade checks the
  plugin sources (the upgrader's plugins requests): Settings → Plugins offers the newest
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
# The work is Go: internal/migrations (migration 0001), run by this release's program
# (_program.py says why this file stays Python).
from __future__ import annotations


def run(ctx) -> str:
    import importlib.util
    from pathlib import Path
    spec = importlib.util.spec_from_file_location("tinyguy_migration_program", Path(__file__).resolve().with_name("_program.py"))
    program = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(program)
    return program.run("0001", ctx)
