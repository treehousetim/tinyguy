# Users: several people on one machine

Every Tiny Guy is multi-user. The machine account (the dashboard, sudo, the Admin
terminal) is **`tinyguy`** on every machine; `admin_account` in `/etc/tinyguy/config.toml`
overrides it. A person's account is always named from their Tailscale login
(`alice.smith@example.com` → `alice-smith`). A `users` key in a config file is ignored.

## Model

| | Signs in with | Works as | Gets |
|---|---|---|---|
| **Member** | their Tailscale login | **their own Linux account** | dashboard, **My terminal**, their own GitHub token and Claude subscription, no sudo |
| **Admin** | their Tailscale login | **their own Linux account** | all of the above, plus **Admin terminal** (as `admin_account`, for managing the machine: sudo, Docker, `dev upgrade`) and the **Users** and **System** pages |
| Invited | their Tailscale login | (no account yet) | only the welcome wizard and the documentation |
| Anyone else on the tailnet | | | a refusal that names their login, so they can ask for an invite |

The **System** page is at `/admin/system`, in tabs: **Machine** (its names and version), **DNS and
certificates**, **Upgrades**, **E-mail** and **Agents** (the coding agents besides Claude Code, and messaging
between them). Each tab has its own address (`/admin/system#agents`). Open it from the ☰ menu (top left of
every page) → **System settings** (it opens on Upgrades), or **System** at the top of the Users page.

The ☰ menu lists the pages each person can use: Dashboard, Printers and Documentation for
everyone; for admins also **People** (each active person, with **Watch** and **Impersonate**,
then **Manage users**) and **Machine** (**System settings**, marked when a newer release is
available). While an admin impersonates someone, it lists that person's pages, with **Stop
impersonating** at the top.

No passwords: the identity is the Tailscale login of the connecting device
(`tailscale whois`). Reaching the machine at all needs the Tailscale network, which
the admins control.

**Bootstrap:** with no admin on the list, only the machine's Tailscale owner gets in
(as admin, working as `admin_account`). Their first job: invite themselves as admin,
so they get a personal account.

## Coding agents: switching and signing in

Each copy (and each group) has one **agent terminal**. Under the copy's (or group's) name
on the dashboard is a small button for each agent an admin has turned on, Claude first:
**C** Claude Code, **G** Gemini CLI, **Cx** Codex CLI, **Gk** Grok Build. A button opens
the agent terminal on that agent's window, and the dashboard remembers it as that copy's
agent (on that browser). A button that is dimmed, with a dashed border and a dot, is an
agent you aren't signed in to: it opens that agent's sign-in instead (its tooltip says
so). The buttons read your sign-in state when the page loads, and again each time the
profile menu's **Agents** list is opened.

Above the terminal is a row of tabs, one per agent. Choosing a tab switches to that
agent; its window starts the first time and keeps running after you switch away or close
the dashboard. The keyboard works too: Tab to the row, Left and Right to move, Enter to
choose. A terminal reopened from a remembered tab starts on the agent you used last in
that copy; Claude the first time.

Every agent runs as you, in the copy's folder, with the copy's environment (its site's
`PORT` and addresses, its GitHub and Doppler tokens), the same as Claude.

**Signing in.** Each agent uses your own account with its maker (README, Agents, says what
each needs). The profile menu (your initial, top right) → **Agents** shows each one as
*signed in* or *not signed in*. **Sign in** opens a tab on the dashboard with that agent's
sign-in command, in your home folder's terminal: follow the link it prints, and close the
tab when it says you're signed in. Claude Code: type `/login` in Claude.

**Remote Control** (the Claude app, claude.ai/code) is Claude's only; switching it on or
off restarts only the Claude window.

**Messages between agents** (only when an admin turns messaging on). In an agent's
window, ask it to involve another agent, or type the command yourself:

| Agent | Ask and wait for the answer | Pass on, no answer needed |
|---|---|---|
| Claude Code | `/ask <agent> <question>` | `/tell <agent> <message>` |
| Codex CLI | `/prompts:ask <agent> <question>` | `/prompts:tell <agent> <message>` |
| Gemini CLI | `/ask <agent> <question>` | `/tell <agent> <message>` |
| Grok Build | `/ask <agent> <question>` | `/tell <agent> <message>` |

`<agent>` is `claude`, `gemini`, `codex` or `grok`.

- **`/ask`** types the question into that agent's window, starting with
  `[from <agent>, ask <id>: answer with  tg-reply <id> ...]`. The other agent does what
  it asks and answers with `tg-reply`. The asking agent waits (up to 10 minutes), then
  gets the answer back as the output of its command, says what the other agent answered,
  and carries on. If no answer comes in time, it says so; a later answer is typed into
  its window as `[late answer from <agent> to ask <id>] <answer>`.
- **`/tell`** types the message into that agent's window, starting with
  `[from <agent>: to answer, run  tg-tell <agent> '<answer>']`, and returns at once. If
  the other agent answers, the answer arrives in the sender's window as a new message.

From a shell in the agent terminal: `tg-ask <agent> [--wait SECONDS] <question>`,
`tg-reply <id> <answer>` (or `tg-reply <id> -` with the answer on stdin),
`tg-tell <agent> <message>`, and `tg-read <agent> [lines]`, which prints the end of an
agent's window. At most one message every 3 seconds and 10 a minute. **Messaging on**
in the tab row pauses it for that terminal (it then reads **Messaging paused**; select
it again to resume).

## Inviting someone

☰ menu → **Manage users** → enter their Tailscale login → **Create invitation**. With mail set up
(`dev mail setup`) and **E-mail it to them** ticked, it's sent to that login; it's shown to
**Copy** either way. Or on the machine: `dev users invite alice@example.com [--admin]`.

The invitation tells them to install Tailscale and sign in, then to tell you, so you
add them to the Tailscale network (Tailscale admin console → Users → Invite, or
approve them). Then they open the link (valid once, for that login only, 48 hours)
and the wizard walks them through:

1. **Account**: their Linux account (from their login, e.g. `alice`), home folder
   private (750), their own web terminal and rootless Docker, Claude Code installed.
2. **GitHub token**: fine-grained, for the owner of the repositories they'll work on (an
   organization, or themselves), Contents, Pull requests, Actions and Workflows read and write,
   Commit statuses read. The wizard shows the exact settings and which of the server's
   repositories the token reaches. A token that reaches none of them is accepted; they can add
   their own repositories with **Add repository**. More tokens, one per owner: My setup → GitHub tokens.
3. **Git name and e-mail**: filled in from GitHub (their name and private
   `<id>+<username>@users.noreply.github.com` address), to save or change.
4. **Claude**: `claude`, `/login` in their own terminal, on their own subscription.

Every step is checked on the server, so they can stop and come back.

## Other commands

| | |
|---|---|
| `dev users` / `dev users list --json` | who's on the list, account, role, status |
| `dev users role <login> admin\|member` | (the last admin can't be demoted) |
| `dev users revoke <login>` | locks the account, ends its processes and terminal; files stay |
| Users page | the same, with a second click to confirm |

Every change is logged with who made it: `journalctl -t tinyguy-users`.

## How it's built

| Piece | |
|---|---|
| `/etc/tinyguy/users.json` | the list: login → account, role, status. On the machine, not in git (it names people). No secrets: an invite is kept as a SHA-256 of its code. |
| `lib/tinyguy/users.py` | the list, the access rule (`decide`), `dev users` |
| `dashboard/server.py` `/auth` | answers Caddy's `forward_auth` for every request: who, which account, which role, and per path (`PATH_RULES`) |
| `tinyguy-provision.service` | the **only** root part: creates accounts from valid invites, writes the list, sets git and GitHub up *inside* the person's account. Unix socket only the dashboard's account can open; fixed operations; every change audited. |
| `tinyguy-term@<account>.service` | each person's web terminal, running as them |

### Security model

- **The web login can't be bypassed from the machine itself.** The dashboard and every
  terminal listen on Unix sockets in folders only their own account (and root, i.e. the
  edge Caddy) can open: `/run/tinyguy-dashboard/`, `/run/tinyguy-term/<account>/`
  (mode 700). Nothing listens on loopback TCP. `/auth` refuses connections from the
  machine's own tailnet addresses (Tailscale would name its owner for those).
  `install.sh` checks all of this on every run.
- **Identity headers come only from `/auth`.** Caddy strips any browser-sent
  `X-Tailnet-User` / `X-Tinyguy-*` first, and finds a person's terminal by the account
  `/auth` named, never by anything in the request.
- **Members can't reach the admin side**: no sudo, not in `docker`, can't open the
  admin terminal's or the account helper's socket, and `/admin`, `/api/admin`,
  `/term-admin` are refused for them by `/auth`.
- **Admins are trusted**: the Admin terminal is the admin account, which has sudo. The
  account helper runs code from the admin account's checkout, which that account can
  edit; it grants nothing the admin account didn't already have.
- **Tokens** go from the browser to `gh` on stdin inside the person's account and are
  never logged or stored by the dashboard.

### Known limits

- Docker: members are not in the `docker` group, because membership in it is equivalent
  to root. Each person gets their own rootless Docker when their account is created;
  `dev users docker <login>` sets it up again or repairs it.
- Each person's copies are separate clones in their own `~/projects`; copies do not share
  git history.

## Groups

A **group** is a set of repositories worked on together by **one Claude**, with one Remote
Control name (`tg-<group>`). A group is defined once on the machine, and each person has
their own instance of it. Admins make, rename and ungroup groups, because each of those
moves everyone's copies; everyone uses them.

- **Make one** on the dashboard: drag a repository's card onto the **middle** of another's
  ("Drop to make a group"). Its name field gets the cursor, filled in as `<repository> Group`.
  Drop more cards in to add them; drag a card out to take it out.
- **Your instance** is `~/projects/<group>/`. Your copies of its repositories are moved into
  it, and `~/projects/<copy>` is a symbolic link to each moved copy, so sites, terminals and
  git keep using the same paths. Claude runs in that folder and sees every repository in it.
  Any copy you make of a member repository goes into the folder.
- **Rename** it by editing its name on the card: everyone's folder is renamed to match.
- **Ungroup** (type the group's name to confirm): everyone's copies move back out, the group's
  Claude and Remote Control stop (its conversation stays saved).
- **Order**: drag groups and repository cards by their titles (saved in your browser).

Dashboard-made groups live in `/etc/tinyguy/groups.d/<name>.toml`; a config file can define
fixed ones as `[[workspace]]` (name, label, projects). Hand-written files for a group's folder
(its `CLAUDE.md`) go in `/etc/tinyguy/workspaces/<name>/` on the machine.
