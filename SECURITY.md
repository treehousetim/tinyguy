# Security

## Reporting a problem

Please report security problems privately, through GitHub: this repository's
**Security** tab → **Report a vulnerability**. Include what you found, how to reproduce
it, and which release (shown at the foot of the dashboard's ☰ menu, or `dev version`). Please don't
open a public issue for a security problem.

You'll get an answer within a week. Fixes are released as a patch release (vX.Y.Z+1), and
machines see it in the dashboard's upgrade banner the same day (the daily release check).

Only the newest release receives fixes.

## What Tiny Guy is built to protect against

Tiny Guy is a development server for a small group of people who know each other. Its
protections assume that, and are these:

- **Only the tailnet reaches it.** The web server listens only on the machine's Tailscale
  addresses, refuses connections from any other address, and the firewall (ufw) lets in
  nothing except Tailscale. The dev site names point at tailnet addresses.
- **Only invited people get in.** Every request is identified by Tailscale (`tailscale
  whois` of the connecting address) and checked against `/etc/tinyguy/users.json`.
  Identity headers from the browser are replaced by the web server, never trusted.
  Tailnet devices whose login isn't invited get a refusal page.
- **People are separate Linux accounts.** Each person's files, GitHub tokens, Claude
  login, terminal and copies belong to their own account (home folders 700 or 711, tokens
  600). A person can't open another person's terminal unless they are invited to watch or
  help, and the person being watched sees it.
- **Admins and users.** Users add repositories their GitHub token can reach, and manage
  their own copies, tokens and options. Inviting people, groups, printers, upgrades, and
  option values that reach everyone's copies of a repository are for admins.
- **Root work goes through one helper.** The dashboard runs as the machine account. Work
  that needs root (creating accounts, cloning into a person's home, storing tokens) is
  done by `tinyguy-provision`, which accepts a fixed list of operations, checks every
  argument, and records each change in its audit log.
- **Sign-in for everything.** The dashboard, the terminals and every copy's site ask
  Tiny Guy who is connecting; the route each request takes is set by the web server, never
  by the browser.
- **Work in people's home folders runs as that person.** The root helper doesn't open,
  create or change files inside a home folder as root, so a link placed there can't
  point it at system files.
- **DNS credentials stay with root.** The DNS provider's credentials are entered by admins,
  in the System page's DNS section (or in the installer), and stored in `/etc/edge/dns.env`
  (root, 600) through the root helper. They are never shown again: the page shows only
  which variables are set. Neither the dashboard's log nor the helper's audit log records
  them (the audit log names the provider), and the output the page shows while a change is
  applied has every credential value replaced by `[hidden]`. The previous file is kept as
  `/etc/edge/dns.env.bak` (root, 600).
- **Caddy's admin interface** is a Unix socket only root can open.
- **Coding agents run as the person.** Claude Code and the other agents an admin turns on
  (System settings → Agents) run in the person's own account, with the copy's environment
  and tokens (its GitHub and Doppler tokens, its `[env]`), the same as Claude. Each person
  signs in to each agent with their own account; the credentials stay in their home
  folder.
- **Messages between agents stay with one person.** With messaging on, `tg-tell` and
  `tg-ask` type a message into another agent's window only in the same tmux session: one
  person's agent terminal for one copy or group, which only that person (and an admin
  watching, who is shown) can open. It reaches nobody else's agents. The message goes to
  tmux on standard input, not in a command's arguments, and the person sees it in both
  windows. An answer from `tg-reply` goes to the waiting `tg-ask` through a file in the
  person's runtime folder (`tinyguy-asks/`, mode 700, files 600); tg-reply accepts only
  an ask made in the same terminal for its own window's agent. At most one message every
  3 seconds and 10 a minute per terminal, and the person can pause it there.
- **Upgrades install published releases only**: a release GitHub lists as published (not
  a draft or prerelease), whose commit is on `main`. Downloads are pinned: the Caddy
  images by digest, each DNS module and ttyd at an exact version (ttyd by checksum), and
  the apt repositories' keys by fingerprint.
- **Agent downloads.** Gemini CLI and Codex CLI are installed from npm at exact versions
  (`lib/tinyguy/agents.py`). Claude Code's installer (`https://claude.ai/install.sh`) and
  Grok Build's (`https://x.ai/cli/install.sh`) are fetched when they run and can't be
  pinned to a version of the script. Grok Build's installer is given an exact Grok
  version, but it doesn't check a checksum or signature of what it downloads; Claude
  Code's installs its newest release. Both run as the person, never as root. A version
  an admin installs with the Agents tab's **Update** is recorded in `[agents]` and
  installed the same way (an exact version, checked against a strict pattern).

What it doesn't protect against:

- **An admin.** Admins can add people and repositories, and the machine account has
  password-less sudo.
- **The code people run.** A person's copies run their repository's code as that person,
  with that person's tokens. Copy only repositories you trust.
- **Someone with your Tailscale login, or a device on your tailnet** signed in as an
  invited person.
- **Other ports on the tailnet.** The firewall admits everything that arrives over
  Tailscale (Tailscale's own connections use changing ports). So any tailnet device
  reaches whatever listens on the machine's tailnet address: SSH (keys only), the
  printers (CUPS, port 631), and any program a person starts on `0.0.0.0`. Use
  Tailscale's access rules (ACLs) to decide which devices may reach the machine.
- **What people on the machine can see of each other.** Everyone with an account has a
  shell: process names, print jobs, and the list of invited logins
  (`/etc/tinyguy/users.json`) are visible to all of them, as on any shared Linux machine.
- **Copy sites on the machine itself.** A copy's site listens on a loopback port. Other
  accounts on the machine (and containers) can connect to it directly, and while a site is
  stopped another account can start a program on its port, which its address then shows
  (the dashboard marks the site as taken). Don't run anything on a copy you wouldn't show
  the others.
- **A repository's own settings in its Claude session.** A repository's `.tinyguy.toml`
  `[env]` reaches that person's site and Claude session as written. It affects only the
  person who copied the repository.
- **A compromised GitHub account.** Upgrades trust what the repository's GitHub account
  publishes as a release (on `main`); release tags aren't signed. Machines with
  `[upgrade] auto = true` (the System page's **Install new releases automatically**) install a
  new release without anyone looking at it first.
- **Automatic agent updates.** With `[agents] auto_update = true` (System settings →
  Agents → **Keep agents up to date automatically**, off by default), the daily check
  installs each turned-on agent's newest published version (npm's registry for Gemini
  CLI and Codex CLI, xAI's release channel for Grok Build) without anyone reviewing it
  first. A compromised npm package or xAI release reaches the machine (Gemini CLI, Codex
  CLI, as root through npm) and everyone's accounts (Grok Build) the next morning. Claude
  Code updates itself for each person whether or not this is on.
