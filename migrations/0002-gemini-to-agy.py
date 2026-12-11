"""Gemini CLI out, agy (Antigravity CLI) in its place: since June 18, 2026 Gemini CLI doesn't
serve personal Google accounts (Google AI Pro and Ultra); Antigravity CLI (`agy`) is Google's
tool for them
(https://developers.googleblog.com/an-important-update-transitioning-gemini-cli-to-antigravity-cli/).

This migration doesn't change /etc/tinyguy/config.toml. Until the upgrade has worked, the
config keeps `[agents] gemini` and `gemini_version`, which this release reads as agy (gemini
= true is agy on) and the release before it still loads, so a rollback to that release finds
a config it knows. install.sh's last step, once every other step has worked, renames them
(`tinyguy config migrate-agents`). What this migration does is safe if the
previous release comes back:

- The machine-wide npm package @google/gemini-cli (installed as root under /usr/local) is
  uninstalled. (A rollback's setup/base.sh installs it again; this release's base.sh removes
  it whenever it is there: the agents package's retired npm packages.)
- In each person's home folder, as the person: only what Tiny Guy wrote under ~/.gemini is
  removed. That is the update-settings record ~/.gemini/tinyguy-update-settings.json and
  the keys it lists in ~/.gemini/settings.json (when they still hold Tiny Guy's value,
  false), and the plugins' files under ~/.gemini/commands that carry a plugin's marker line.
  Everything else in ~/.gemini (Gemini CLI's sign-in, settings, history, GEMINI.md) stays.
- When the config has Gemini CLI on (agy, for this release), the agents job is requested
  (agentjob.request): setup/base.sh starts it at the end of the upgrade, and it installs
  agy for each person, as Save on the Agents tab does.

Safe to run twice; on a machine that never had Gemini CLI it changes nothing.
"""
# The work is Go: internal/migrations (migration 0002), run by this release's program
# (_program.py says why this file stays Python).
from __future__ import annotations


def run(ctx) -> str:
    import importlib.util
    from pathlib import Path
    spec = importlib.util.spec_from_file_location("tinyguy_migration_program", Path(__file__).resolve().with_name("_program.py"))
    program = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(program)
    return program.run("0002", ctx)
