# Working on Tiny Guy

Rules for anyone changing this repository, people and coding agents alike.

## 1. How to work

- Features are Tiny Guy code. Nothing is done by running commands on a machine by hand: if a
  machine needs a step, the step is code (setup/base.sh, install.sh, a migration, the account
  helper).
- During the rapid iteration of initial development, work goes to `main`. Feature branches
  come later.
- Each finished change is released once its tests and CI pass, without waiting to be asked.
  Releases are point releases (v0.18.x).
- When a release needs a plugin release, the plugin is tagged first (`<plugin>/vX.Y.Z` in
  treehousetim/tinyguy-plugins), then core.

## 2. Tests

- While working, run only the tests for the area of the change (for example
  `python3 -m unittest tests.test_sshkeys`). CI runs the whole suite on every push; a
  release waits for CI, not for a full local run.
- No container runs, browser checks or other manual checks unless the person asks for them.
  Tim tests releases himself.
- The full commands, when asked for: unit tests `python3 -m unittest discover -s tests`; the
  installer in a throwaway Debian 13 container `tests/container/run.sh`, and with no coding
  agents `TG_AGENTS=none tests/container/run.sh`.

## 3. Upgrade safety

A machine can skip releases. Upgrading, it switches to the newest release, runs every
migration it hasn't done (`migrations/`, in number order), then runs setup once, from the
newest release.

- A migration can't count on a release in between having been installed: setup from those
  releases never ran on a machine that skipped them. It can rely only on the oldest state a
  machine might be in, and on what the migrations before it did.
- A migration runs with the newest release's code, in a process of its own, and may use
  Tiny Guy's code. Whatever it uses must keep working for it: every migration has an
  old-machine state in `tests/test_migrations_replay.py`, and the tests replay all of them,
  in order, on every change.
- That test replays every migration from each old state and from a fresh install, then runs
  them all again and checks that nothing changes. A migration without an old state there
  fails the tests.
- The machine's config must stay readable by the previous release, which an upgrade that
  fails goes back to. That release refuses keys it doesn't know:
  - a renamed key is changed at the end of `install.sh`, after every other step has worked;
  - a new key is written only when its value differs from its default.

## 4. Product rules

- Plugins always need an admin's click: nothing installs or updates one by itself.
- A core need isn't a plugin.
- No coding agent is required. Claude Code is on unless an admin turns it off.
- Names: "Tiny Guy" in prose, `tinyguy` in identifiers, "agy" for Antigravity CLI.

## 5. Wording

This applies to the interface, the documentation, release notes and commit messages.

- American English: behavior, color, catalog, canceled, email.
- State exact behavior.
- No change-talk: "now", "no longer", "new" (as in changed).
- No hyperbole, idioms, euphemisms or analogies.
- No "it's not A, it's B".

## 6. Commits

- No AI attribution lines: no Co-Authored-By, Claude-Session or "Generated with".
- Never commit secrets.

## 7. Security

- Work that needs root goes through the account helper (`lib/tinyguy/provision.py`) only.
- Work in a person's home folder runs as that person.
- Read `SECURITY.md` before changing anything that touches sign-in, accounts, the account
  helper or the edge web server.

## 8. User interface

Follow "LLM UI Smells & How to Avoid Them":
https://gist.github.com/birep/bb865b2799d3f86d55fde62d7911afbb (read it before changing a
page). In short:

- Every animation, color, border and badge shows a state or what matters most on the page.
  If it does neither, leave it out.
- No decorative labels above headings (small monospace, numbered or `//` tags).
- Badges and status dots only for states that aren't the normal one; animation only for
  work in progress.
- Text is about the person's task: not how Tiny Guy is built, and not the instructions the
  page was written from.
- Plain words. No marketing verbs, no slogans, no hint that repeats its button, no disabled
  button whose label is an instruction.
- Space and type size separate things before a box does; no cards inside cards without a
  reason.
- No emoji in controls or headings; icons from one consistent set, each with a meaning.
- One accent color on neutrals; no gradients where a flat color works.
