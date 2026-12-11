"""Each person's own list, and the catalog, in place of the machine's one shared list.

Earlier releases had one list for everyone: config.toml's [[project]] and [[workspace]],
/etc/tinyguy/projects.d and /etc/tinyguy/groups.d. This release keeps a catalog (the
repositories anyone may add: /etc/tinyguy/catalog.d, catalog-groups.d) and a list per person
(/var/lib/tinyguy/lists/<account>.json). This migration (lists.ImportLegacy):

- The catalog: one catalog.d file per repository on the shared list (compared without
  regard to case; the first spelling kept), unless the repository has one; one
  catalog-groups.d file per group, with its members' repositories, unless it has one.
- Each person's list: for everyone on the user list whose account exists (whatever their
  status), and for the machine account (the owner works as it before any admin is listed).
  Looked at as the person: each entry of the shared list whose ~/projects/<name> they have
  (a folder, links followed) becomes a copy on their list, with its name, repository,
  branch and label; each group becomes theirs with the members they have folders for. A
  name already on their list is left as it is.
- lists/.legacy-imported.json records which entries were looked at for whom, so they
  aren't looked at again; a person whose home couldn't be read isn't in it, and the next
  run (install.sh's catch-up, `tinyguy lists import-legacy`) tries again.

Nothing is deleted or moved, in anyone's home or in /etc/tinyguy. config.toml, projects.d
and groups.d stay as they are, so the release before this one still reads them if the
upgrade fails. install.sh's last step, once every other step has worked, removes [[project]]
and [[workspace]] from config.toml (they are in the catalog by then); projects.d and groups.d
stay. Safe to run twice; a machine without a shared list (a fresh install) gets nothing.
"""
# The work is Go: internal/migrations (migration 0003), run by this release's program
# (_program.py says why this file stays Python).
from __future__ import annotations


def run(ctx) -> str:
    import importlib.util
    from pathlib import Path
    spec = importlib.util.spec_from_file_location("tinyguy_migration_program", Path(__file__).resolve().with_name("_program.py"))
    program = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(program)
    return program.run("0003", ctx)
