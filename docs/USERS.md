# Users: several people on one machine

Every Tiny Guy is multi-user. The machine account (the dashboard, sudo, the Admin
terminal) is **`tinyguy`** on every machine; `admin_account` in `/etc/tinyguy/config.toml`
overrides it. A person's account is always named from their Tailscale login
(`alice.smith@example.com` → `alice-smith`). A `users` key in a config file is ignored.

## Model

| | Signs in with | Works as | Gets |
|---|---|---|---|
| **Member** | their Tailscale login | **their own Linux account** | dashboard, **My terminal**, their own GitHub token and Claude subscription, **Settings** (Personal), no sudo |
| **Admin** | their Tailscale login | **their own Linux account** | all of the above, plus **Admin terminal** (as `admin_account`, for managing the machine: sudo, Docker, `dev upgrade`), the **Users** page and the System tabs of **Settings** |
| Invited | their Tailscale login | (no account yet) | only the welcome wizard and the documentation |
| Anyone else on the tailnet | | | a refusal that names their login, so they can ask for an invite |

The **Settings** page is at `/settings`. Its **Personal** tab is everyone's: GitHub tokens, Doppler
tokens, the name and email for your commits, and whether Claude is logged in (`/settings#github`,
`#doppler`, `#git`, `#claude` go to each). A member sees only that, without tabs. Admins also get
the **Catalog** tab (the repositories anyone can add: below) and the System tabs: **Machine** (its
names and version), **DNS and certificates**, **Upgrades**,
**Email**, **Agents** (the coding agents besides Claude Code) and **Plugins** (docs/PLUGINS.md). Each
tab has its own address (`/settings#agents`); the addresses of the System page before it,
`/admin/system` and `/admin/system#<tab>`, go to the same tab (`/admin/system` alone to Machine).
`/welcome` goes to `/settings#personal` (and `/welcome#doppler` to `/settings#doppler`) for
anyone whose welcome steps are done. Open Settings from the ☰ menu (top left of every page) →
**Settings**: for an admin it opens on Upgrades when a newer release is available, on Agents or
Plugins when only their updates or requested plugins are waiting, and otherwise on Personal. The
profile menu (top right) has **Settings** (Personal) and **Doppler tokens**.

The ☰ menu lists the pages each person can use: Dashboard, Printers, Settings and
Documentation for everyone (Settings marked, for admins, when a newer release, an agent or
plugin update, or a requested plugin is waiting); for admins also **People** (each active
person, with **Watch** and **Impersonate**, then **Manage users**). While an admin impersonates someone, it lists that person's pages, with **Stop
impersonating** at the top.

No passwords: the identity is the Tailscale login of the connecting device
(`tailscale whois`). Reaching the machine at all needs the Tailscale network, which
the admins control.

**Bootstrap:** with no admin on the list, only the machine's Tailscale owner gets in
(as admin, working as `admin_account`). Their first job: invite themselves as admin,
so they get a personal account.

## Your list and the catalog

Each person has **their own list**: the copies they work on, each `~/projects/<name>` in their
account. The dashboard shows only your list. Someone who hasn't added anything sees "Nothing on
your list" and **Add repository**.

- **Add repository** has two sources. **Catalog** (the default): the repositories an admin
  added for everyone here, each showing the names of your copies of it. **From GitHub**: the
  repositories your GitHub tokens can push to, or any repository your own GitHub access can
  read (type its address or `owner/name`); only you see a repository added from GitHub. Pick
  one, then a branch and a name if you want others than its default ones; **Add** puts the
  copy on your list and clones it.
- **New copy** on a repository's card adds another copy of it (a branch, say), with no
  GitHub check while the repository is in the catalog, and through your own GitHub access
  when it isn't.
- **Remove from my list** is on a copy that isn't cloned yet (and isn't cloning or in a
  group). A cloned copy is removed with **Remove my copy** (below).
- **The catalog** is Settings → **Catalog** (admins): **Add** a repository (owner/name or its
  GitHub address, which the admin's own GitHub access must be able to read), with a label and
  the branch copies start on; **Edit** them; **Remove** it: nobody can add it from the catalog,
  and the copies people have keep running, with their options, secrets and tokens.
  A removed entry is listed under Removed, with **Add again**.
- **Catalog groups** are on the same tab, under Groups: catalog entries worked on together.
  **New group** takes a label and two or more catalog entries; **Edit** changes the label and
  the repositories (an entry removed from the catalog is shown as removed, and left out when
  you save); **Remove** deletes the group (`/etc/tinyguy/catalog-groups.d/<name>.toml`).
- **Give to…** is on each catalog entry and each catalog group (admins). It lists the people
  with an active account, each with a checkbox; someone whose list has a copy of that
  repository already shows "already has it" and can't be picked. **Give** puts a copy on
  each picked person's list (named like Add repository names it, with "Given by" and the
  admin's login on its card until it is cloned) and starts its clone, with their own GitHub
  token or a shared one that covers it, or their `gh` login. A group gives a copy of each of
  its repositories they don't have yet, in a group of their own with the catalog group's
  label. The dialog then shows one line per person: what was added, what they already had,
  and a clone that couldn't start. Someone with no GitHub access for it keeps the copy on
  their list; its card shows the failed clone, and **Get my copy** tries again once they have
  access. What was given is theirs: editing or removing the catalog group later changes
  nobody's group. Each give is recorded in the account helper's audit log
  (`journalctl -t tinyguy-users`).
- **Earlier releases** had one list for everyone (`[[project]]` and `[[workspace]]` in
  `/etc/tinyguy/config.toml`, `/etc/tinyguy/projects.d/`, `/etc/tinyguy/groups.d/`). The upgrade
  to this release copies its repositories into the catalog and gives each person the copies
  and groups they have a folder for in `~/projects` (migration 0003); `install.sh` then removes
  `[[project]]` and `[[workspace]]` from config.toml (the previous file is
  `config.toml.lists.bak`). projects.d and groups.d stay as they were. A `[[project]]` added
  to config.toml afterwards is read as a catalog entry, and copied into the catalog by the
  next upgrade.
- **Folder trust.** Claude Code, Codex CLI and Grok Build ask "Do you trust the files in this
  folder?" the first time they start in a folder. Tiny Guy answers yes for you, in your own
  settings files, for these copies: one added from the catalog, one an admin gave you, one
  from the earlier shared list, and a New copy of a repository that is in the catalog (not
  removed). It does the same for a group's folder when every copy in the group is one of
  these. A copy you added from GitHub keeps the question, and so does a New copy of a
  repository that isn't in the catalog. The answer is recorded when the copy is cloned, when
  a group's folder is made or its copies move, when an admin saves the Agents tab, and once
  for the copies you had when the machine upgraded to this release. It goes in
  `~/.claude.json` (`projects["<folder>"].hasTrustDialogAccepted`), `~/.codex/config.toml`
  (`[projects."<folder>"] trust_level = "trusted"`) and `~/.grok/trusted_folders.toml`, for
  the agents that are turned on (nothing in `~/.claude.json` while Claude Code is off). Tiny
  Guy only adds these answers; it never removes one. Antigravity CLI (`agy`) keeps its own
  answer in a form Tiny Guy can't write, so it still asks.

### Removing your copy

**Remove my copy** is on each cloned copy of yours that isn't in a group (the trash button;
on a phone, the copy's ⋯ menu). Only you can remove your copy. Its dialog first checks the
copy, as you, for work that isn't on GitHub. Any of these blocks removing it:

- changes in its working folder: modified, added, deleted and untracked files (files git
  ignores don't count);
- commits on any local branch that aren't on a remote, branches you never pushed included,
  and commits on a detached HEAD;
- any stash entry.

When something blocks it, the dialog shows what would be lost, and nothing is removed. There
is no way to remove it anyway. The dialog lists the **Working folder** (each changed file with
its status and lines added and removed), **each branch** (its commits that aren't on a remote,
with "never pushed" or "N ahead of origin/<branch>") and the **Stash**, each with a count.
Open a commit or a stash entry to see its files, and a file to see its diff (a binary file
shows its size). **Open terminal** and **Open Claude** work in the copy; **Check again** reads
it again, and once nothing blocks, the dialog asks to remove it. What the dialog shows is read
from your copy when you open it and isn't kept anywhere; nobody else sees it, an admin viewing
the dashboard as you included.

When nothing blocks it, **Remove** stops the copy's site (its service, its route and its
containers) and marks it removed on your list. Its card then says **Removed, deleted on
<date>**, with **Keep**, which takes the mark off. Until cleanup deletes it, the folder, its
containers' data and its settings are all still there.

### Cleanup

Cleanup deletes removed copies. It is in Settings → Machine → **Cleanup** (admins):

- **Delete removed copies every day**, and the **grace period** (7 days unless an admin
  changes it, 1 to 365). A machine installed with this release or a later one has cleanup on;
  a machine upgraded from an earlier release has it off, so nothing is deleted after the
  upgrade until an admin turns it on. The setting is `/var/lib/tinyguy/cleanup.json`, written
  by the account helper.
- **The daily run** (tinyguy-cleanup.timer, about 04:40 machine time) takes each removed copy
  whose grace period has passed (the date its card shows) and:
  1. checks it again, as its person; work that appeared since takes the removed mark off and
     the copy stays;
  2. takes down its compose project with its data: `docker compose --project-name <the copy's
     project> down -v --remove-orphans`, then any container, volume or network still labeled
     with that project, in its person's own Docker;
  3. deletes `~/projects/<copy>`, its state folder (`~/.config/tinyguy/serve/<copy>`: ports,
     options and secrets files, the seed marker), its Remote Control and site units, its
     per-copy option values, and its port slot and route;
  4. takes it off its person's list;
  5. records it in the audit log (`journalctl -t tinyguy-users`).
- **Leftovers.** A copy whose folder was deleted by hand but still has a route, a port slot,
  a site or Remote Control unit, a state folder, or containers and volumes under its compose
  project, is cleaned the same way by the daily run, with no grace period. A copy still on its
  person's list stays there (it shows **Get my copy**), unless it was removed.
- **Removed catalog entries.** When no copy of a removed catalog entry is left on anyone's
  list, cleanup deletes its repository and branch option values, its shared secret values and
  everyone's own values for it, and its catalog entry. Doppler and GitHub tokens stay; the
  repository comes off their repositories. Seed files stay in Settings → Machine → Seed files.
- **Run cleanup now** does the same at once (also while the daily run is off) and lists what
  it did: copies deleted, kept (work appeared), still waiting, leftovers, catalog entries and
  problems. **Waiting** lists the removed copies and the date each is deleted.

A copy whose cleanup fails (its Docker not answering, files that can't be deleted) keeps its
mark and is tried again the next day.

## Coding agents: switching and signing in

Each copy (and each group) has one **agent terminal**. Under the copy's (or group's) name
on the dashboard is a small button for each agent an admin has turned on, Claude first,
each with its tool's mark: Claude Code, Codex CLI, Grok Build, Antigravity CLI. A button opens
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
`PORT` and addresses, its GitHub and Doppler tokens, its secrets), the same as Claude.

**Signing in.** Each agent uses your own account with its maker (README, Agents, says what
each needs). The profile menu (your initial, top right) → **Agents** shows each one as
*signed in* or *not signed in*. **Sign in** opens a tab on the dashboard with that agent's
sign-in command, in your home folder's terminal: follow the link it prints, and close the
tab when it says you're signed in. Claude Code: type `/login` in Claude.

**Antigravity CLI** (`agy`, Google's): its sign-in asks for a login method (choose Google
OAuth), prints a link, and waits for the code the page shows after you sign in; paste it
back. Then it asks a few first-run questions (colors, workspace trust). Its settings,
conversations and sign-in are in `~/.gemini/antigravity-cli/` and `~/.gemini/config/`.
Gemini CLI isn't one of Tiny Guy's agents (it doesn't serve personal Google accounts since
June 18, 2026). If you used it here before, its data is still yours in `~/.gemini`
(`oauth_creds.json`, `settings.json`, `GEMINI.md`, its history): Tiny Guy removed only the
files it had written there. Keep or delete them as you like; Antigravity CLI reads
`~/.gemini/GEMINI.md` as well as `~/.gemini/AGENTS.md`.

**Remote Control** (the Claude app, claude.ai/code) is Claude's only; switching it on or
off restarts only the Claude window.

**Plugins' panels.** A turned-on plugin can add a button to the agent tab row (its panel
opens beside the terminal, the whole screen on a phone; a number on the button counts what
waits for you, such as unanswered asks) or under a copy's agent buttons. **Messages between
agents** is the messaging plugin: its **Messages** panel lists the messages between the
agents in that terminal and pauses them there (docs/PLUGINS.md).

## Inviting someone

☰ menu → **Manage users** → enter their Tailscale login → **Create invitation**. With mail set up
(`dev mail setup`) and **Email it to them** ticked, it's sent to that login; it's shown to
**Copy** either way. Or on the machine: `dev users invite alice@example.com [--admin]`.

The invitation tells them to install Tailscale and sign in, then to tell you, so you
add them to the Tailscale network (Tailscale admin console → Users → Invite, or
approve them). Then they open the link (valid once, for that login only, 48 hours)
and the wizard walks them through:

1. **Account**: their Linux account (from their login, e.g. `alice`), home folder
   private (750), their own web terminal and rootless Docker, Claude Code installed.
2. **GitHub token**: fine-grained, for the owner of the repositories they'll work on (an
   organization, or themselves), Contents, Pull requests, Issues, Actions and Workflows read and write,
   Commit statuses read. The wizard shows the exact settings and which of the server's
   repositories the token reaches. A token that reaches none of them is accepted; they can add
   their own repositories with **Add repository**. More tokens, one per owner: Settings → GitHub tokens.
   A person with no token of their own for a repository uses a shared token (below) that covers it.
   The step is done once they are signed in to GitHub with a token of their own, or when every
   repository in the catalog and on their list has a token their copies use (shared tokens included); the step
   names the shared token in use and the repositories it covers. Name and email (step 3) are then
   not filled in from GitHub.
3. **Git name and email**: filled in from GitHub (their name and private
   `<id>+<username>@users.noreply.github.com` address), to save or change.
4. **Claude**: `claude`, `/login` in their own terminal, on their own subscription.

Every step is checked on the server, so they can stop and come back. Once every step is done,
`/welcome` goes to Settings.

### Shared GitHub tokens

An admin can add a GitHub token for everyone: Settings → GitHub tokens → Add a token, with
**Share with everyone on this server** checked (the box is shown to admins only). An admin
can also share a token of their own (**Share**), and make a shared token they added theirs
only again (**Make private**). A shared token gets the same checks as a person's own: the
repositories in use here (the catalog's and everyone's lists') it can push to, and its expiry;
the daily recheck covers it.

- **Which token a copy uses.** For each repository, a person's copies use their own newest
  token covering it; when none of theirs covers it, the newest shared token covering it;
  otherwise none. That token is used for cloning, `git push` and `git pull` over https, and
  `gh` in the copy's terminal and Claude. Their **Your copies use** list on the page names
  the token for each repository and says whether it is shared.
- **Who sees what.** Everyone sees the shared tokens in their own section of the page: name,
  GitHub account, expiry and the repositories each covers, never the value. Admins get
  **Recheck** and **Remove** on them. Every account on the machine can read a shared token's
  value (`/etc/tinyguy/github/tokens/<id>`, root:dev 640).
- **Removing one.** Everyone's copies go back to their own token for those repositories, or
  to none; the links are made again for everyone at once.
- **Its GitHub account.** Pushes and pull requests made with a shared token show on GitHub
  as the token's account. Make the token on a GitHub account made for the machine.
- Adding, sharing, making private and removing a shared token are recorded in the account
  helper's audit log (`journalctl -t tinyguy-users`).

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
  never logged or stored by the dashboard. A shared GitHub token is stored by the account
  helper in `/etc/tinyguy/github/tokens/<id>` (root:dev, 640).

### Known limits

- Docker: members are not in the `docker` group, because membership in it is equivalent
  to root. Each person gets their own rootless Docker when their account is created;
  `dev users docker <login>` sets it up again or repairs it.
- Each person's copies are separate clones in their own `~/projects`; copies do not share
  git history.

## Groups

A **group** is a set of your copies worked on together by **one Claude**, with one Remote
Control name (`tg-<group>`). Groups are on each person's own list: making, renaming or
ungrouping one moves only your own copies.

- **Make one** on the dashboard: **New group** (beside Add repository), then a name and two or
  more of your copies. Or drag a repository's card by its title onto the **middle** of
  another's ("Drop to make a group"). Drop more cards in to add them; drag a card out to take
  it out. A group keeps at least one copy.
- **Its folder** is `~/projects/<group>/`. Your copies in it are moved into it, and
  `~/projects/<copy>` is a symbolic link to each moved copy, so sites, terminals and git keep
  using the same paths. Claude runs in that folder and sees every copy in it.
- **Rename** it by editing its name on the card: its folder is renamed to match.
- **Ungroup** (type the group's name to confirm): your copies move back out, the group's
  Claude and Remote Control stop (its conversation stays saved).
- **Order**: drag groups and repository cards by their titles (saved in your browser).

A group made from a catalog group (Give to… on one; the upgrade from the shared list makes them
from earlier groups) links the hand-written files in `/etc/tinyguy/workspaces/<catalog group>/` (its
`CLAUDE.md`) into its folder.
