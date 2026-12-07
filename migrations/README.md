# Migrations

One-time steps a release needs on machines that ran an earlier version, run by the
upgrader (`lib/tinyguy/upgrade.py`) after it switches the checkout to the new release and
before it runs `setup/base.sh` and `install.sh`.

- A migration is `NNNN-short-name.py` (four digits, in order). It defines
  `run(ctx) -> str`, where `ctx` has `repo` (the checkout's path) and `log` (a function
  that prints a line). It returns a short note of what it did, or raises to stop the
  upgrade.
- It runs as root, once per machine. Each one that finishes is recorded in
  `/var/lib/tinyguy/migrations.done`, and the upgrader skips it from then on.
- It must be safe to run twice, and on a machine that never had the old state (a fresh
  install runs every migration).
- A machine several releases behind runs every migration it hasn't done, in number order,
  then the install.
- It can't count on a release in between having been installed: a machine that skipped
  releases never ran their setup. It can rely only on the oldest state a machine might be
  in, and on what the migrations before it did.
- It runs with the newest release's code (in a process of its own) and may use Tiny Guy's
  code. Add its old-machine state and what it must leave to
  `tests/test_migrations_replay.py`, which replays every migration in order, from each old
  state and from a fresh install, then again; a migration without them fails the tests.
- When a migration fails, the upgrader switches the checkout back to the commit the
  machine was on and runs `install.sh` there.

Use a migration for a change the install steps can't check and correct by themselves:
moving data, renaming a folder, rewriting a file's format. Everything that can be
checked (packages, units, files Tiny Guy writes) belongs in `setup/base.sh` or
`install.sh`, which make the machine match the release every time they run.
