"""Each person's own list, and the catalog, in place of the machine's one shared list.

Earlier releases had one list for everyone: config.toml's [[project]] and [[workspace]],
/etc/tinyguy/projects.d and /etc/tinyguy/groups.d. This release keeps a catalog (the
repositories anyone may add: /etc/tinyguy/catalog.d, catalog-groups.d) and a list per person
(/var/lib/tinyguy/lists/<account>.json). This migration (lib/tinyguy/lists.py import_legacy):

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
  run (install.sh's catch-up, `python3 -m tinyguy.lists import-legacy`) tries again.

Nothing is deleted or moved, in anyone's home or in /etc/tinyguy. config.toml, projects.d
and groups.d stay as they are, so the release before this one still reads them if the
upgrade fails. install.sh's last step, once every other step has worked, removes [[project]]
and [[workspace]] from config.toml (they are in the catalog by then); projects.d and groups.d
stay. Safe to run twice; a machine without a shared list (a fresh install) gets nothing.
"""
from __future__ import annotations

import os
import sys
from pathlib import Path


def run(ctx) -> str:
    """Runs the work in a new Python process with this release's code. The upgrader that calls
    this is the previous release's, and its process has that release's tinyguy modules
    loaded already; importing them here would give the old ones."""
    import subprocess
    repo = Path(ctx["repo"])
    env = {**os.environ, "PYTHONPATH": str(repo / "lib")}
    r = subprocess.run([sys.executable, str(Path(__file__).resolve()), "--child", str(repo)],
                       env=env, capture_output=True, text=True, timeout=1500, check=False)
    for line in r.stderr.splitlines():
        ctx["log"](line)
    if r.returncode:
        raise RuntimeError((r.stderr.strip().splitlines() or [f"exit status {r.returncode}"])[-1])
    return (r.stdout.strip().splitlines() or [""])[-1]


def _work(ctx) -> str:
    sys.path.insert(0, str(Path(ctx["repo"]) / "lib"))
    from tinyguy import lists
    return lists.import_legacy(log=ctx["log"])


if __name__ == "__main__" and sys.argv[1:2] == ["--child"]:      # run(): the work, in its own process
    try:
        print(_work({"repo": sys.argv[2], "log": lambda line: print(line, file=sys.stderr)}))
    except Exception as e:  # noqa: BLE001  (its message is the error run() reports)
        print(str(e) or type(e).__name__, file=sys.stderr)
        sys.exit(1)
