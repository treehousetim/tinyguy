"""The coding agents' folder trust for the copies people have already: once, on upgrade.

This release records the answer to Claude Code's, Codex CLI's and Grok Build's "Do you
trust this folder?" question for the copies whose repository an admin chose (from the
catalog, given by an admin, or from earlier releases' shared list) and for the groups made
only of such copies (internal/foldertrust). Clones made from this release on get it
when they are cloned; this migration records it for the copies cloned before.

For each person on the user list whose account exists, and for the machine account: as
the person (the account helper's folder trust), in their own ~/.claude.json,
~/.codex/config.toml and ~/.grok/trusted_folders.toml, for the turned-on agents only
(nothing for Claude Code while `[agents] claude = false`). Every other key in those files
stays as it is. A person whose files can't be written is logged and skipped; the upgrade
goes on, and the agents job (Save on the Agents tab) records it later.

Nothing in /etc/tinyguy changes, so the release before this one runs as before if the
upgrade fails. Safe to run twice; a machine without a config (a fresh install) or without
people changes nothing.
"""
# The work is Go: internal/migrations (migration 0004), run by this release's program
# (_program.py says why this file stays Python).
from __future__ import annotations


def run(ctx) -> str:
    import importlib.util
    from pathlib import Path
    spec = importlib.util.spec_from_file_location("tinyguy_migration_program", Path(__file__).resolve().with_name("_program.py"))
    program = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(program)
    return program.run("0004", ctx)
