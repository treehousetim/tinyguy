# Migrations

One-time steps a release needs on machines that ran an earlier version, run by the
upgrader (`internal/upgrade`) after it switches the checkout to the new release and
before it runs `setup/base.sh` and `install.sh`.

- A migration's work is Go, in `internal/migrations`: a `Migration` registered with
  `Register` (its number, `ID`, four digits, in order; its `Name`, the rest of the file
  name; and `Run(ctx) (string, error)`, where `ctx` has `Repo`, the checkout's path, and
  `Log`, a function that prints a line). It returns a short note of what it did, or an
  error to stop the upgrade. `tinyguy migrate run NNNN` runs it (its log lines on stderr,
  its note as stdout's last line) and `tinyguy migrate list` lists them.
- Each one also has its file here, `NNNN-short-name.py`, a small Python file whose
  `run(ctx)` is `_program.run("NNNN", ctx)`: the release before the first Go one upgrades
  with Python and runs these files with python3, so they run the checkout's program
  (`bin/tinyguy migrate run NNNN`, after `setup/build-tinyguy.sh` builds it) and return its
  note. `_program.py` says more; its name doesn't start with four digits, so upgraders
  don't take it for a migration.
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
  `internal/migrations/replay_test.go` (`oldState` and `checks`), which replays every
  migration in order, from each old state and from a fresh install, then again; a
  migration without them fails the tests.
- When a migration fails, the upgrader switches the checkout back to the commit the
  machine was on and runs `install.sh` there.

Use a migration for a change the install steps can't check and correct by themselves:
moving data, renaming a folder, rewriting a file's format. Everything that can be
checked (packages, units, files Tiny Guy writes) belongs in `setup/base.sh` or
`install.sh`, which make the machine match the release every time they run.
