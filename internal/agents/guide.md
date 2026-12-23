<!-- tinyguy:guide. Written by Tiny Guy on each upgrade: changes made here are overwritten.
     An admin turns it off in Settings, Agents. -->
# This machine runs Tiny Guy

Several people and several coding agents share this machine. A project's own instructions
and what the person asks for come before this page.

## Tests and builds

- Start test runs, builds and other heavy commands through `tg-run`, unless the project's
  own command already does: `tg-run make test`, or `tg-run --short -- <command>` for one that
  needs under 1G of memory and 5 minutes. It runs each account's commands in turn, with a
  memory and a time limit. `tg-run --help` lists the options.
- `tg-run` can wait a long time for its turn: run it in the background where you can.
- When `tg-run` says a command was stopped at a limit, don't run the same command again.
  Run fewer tests at a time, or find what uses the memory.
- Everything in this account shares one memory limit, the agents and containers included.
  At the limit everything in the account slows down or stops.
- When Tiny Guy stops one of your project's programs for memory, a message after your next
  command says so.

## A project's site

- `dev status` lists this account's copies of projects, with each one's site address and
  state. `dev help` lists the other commands.
- Tiny Guy runs each copy's site. Use `dev restart <copy>` and `dev sitelog <copy>`; don't
  start a second server for the same site.
- `dev env <copy>` prints the ports, addresses and settings the site gets. Use those and not
  fixed port numbers, as other copies run on the same machine.
- `.tinyguy.toml` in the repository says how the site and its checks run.

## Limits

- Ask the person before anything that needs `sudo` or changes the machine for others.
- Stop the containers and background programs you started when the work is finished.
