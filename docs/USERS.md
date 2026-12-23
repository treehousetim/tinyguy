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
tokens, SSH keys, the name and email for your commits, and whether Claude is logged in. They are in four
groups, shown one at a time: **Git and Claude**, **GitHub**, **Secrets** (Doppler tokens and secrets), **SSH keys and API tokens** and **MCP**.
The address names the group (`/settings#github`) or a section in it (`#doppler`, `#ssh-keys`, `#git`, `#claude`). A member sees only that, without the System tabs. Admins also get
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

## A copy's card

Each project on your list has a card, and each of your copies of it is a row on that card:

- **Its title** is its note, a short line (up to 80 characters) saying what the copy is for,
  with the copy's name under it. Without a note the title is the name. **Add a note…** in the
  row's ⋯ menu writes one; click a note to change it, and empty it to remove it.
- **Its branch** is shown when it isn't the repository's main one, and the day of its last
  commit is always shown.
- **"8 updates available"** means GitHub has 8 commits on the copy's branch that the copy
  doesn't. **Update** gets them. **Update all**, on the card's header, does it for every copy
  on the card that has updates. A copy is left alone, and its row says why, when it has
  changed files, commits of its own that GitHub doesn't have (merges git made of work that is
  all on GitHub don't count, and are dropped), or an agent at work in it,
  when its branch isn't on GitHub, or when GitHub's version adds a file where the copy has one
  that git ignores (a `.env`, say). The dashboard asks GitHub about your copies every 10
  minutes or so while it is open.
- **"8 updates available, 5 files not on GitHub"** means both sides have work the other doesn't.
  **Combine** adds GitHub's updates to the copy and keeps the copy's own work; changed files are
  committed first, with the message you write. Nothing is sent: **Send to GitHub** follows on
  the row. When GitHub and the copy changed the same lines, nothing is combined and the row names
  the files. **Resolve with Claude** then asks the copy's Claude to combine them, and opens its
  terminal: Claude asks you when both can't be kept, commits the result and doesn't send it.
- **"5 files not on GitHub"** counts the changed files in the copy, and the commits that are on
  no branch on GitHub. **Send to GitHub** asks what you changed, commits the changed files with that
  message, and pushes the branch. Click the text to see the changes first. A folder in the copy
  that is a repository of its own is left out: commit and send its files from there.
- **Open site** opens the copy's dev site; it is **Start site** while the site is off.
- **The ⋯ menu** has the rest: Terminal, Checks, the branch, the note and the name, Site
  options, Restart site, Stop site, Site logs, Site errors, Run migrations, Reset data and Remove my
  copy. The card's own ⋯ menu has Open on GitHub, Site settings and Full width.

### Changes

"5 files not on GitHub" on a row, or the branch in its ⋯ menu, opens the **Changes** page: the
copy's commits, each one's files and differences, and the changed files. There you can stage,
discard and commit changes by file, by block or by line, and **Pull** and **Push** the branch.
**Pull** combines, as **Combine** does, when the copy has commits of its own.
Only you can open it for your copies: an admin viewing the dashboard as you can update a copy,
but can't send it, or read its changes there.

## Your list and the catalog

Each person has **their own list**: the copies they work on, each `~/projects/<name>` in their
account. The dashboard shows only your list. Someone who hasn't added anything sees "Nothing on
your list" and **Add project**.

- **Add project** has three sources. **Catalog** (the default): the repositories an admin
  added for everyone here, each showing the names of your copies of it. **From GitHub**: the
  repositories your GitHub tokens can push to, or any repository your own GitHub access can
  read (type its address or `owner/name`); only you see a repository added from GitHub. Pick
  one, then a branch and a name if you want others than its default ones; **Add** puts the
  copy on your list and clones it. **New repository**: makes a repository in your own GitHub
  account (private unless you clear **Private**), with a README as its first commit, and
  adds your copy of it; only you see it here. Your GitHub token needs the Administration
  permission (read and write) on all repositories, or GitHub refuses.
- **New copy** on a repository's card adds another copy of it (a branch, say), with no
  GitHub check while the repository is in the catalog, and through your own GitHub access
  when it isn't.
- **Remove from my list** is in the ⋯ menu of a copy that isn't cloned yet (and isn't cloning or in a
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
  each picked person's list (named like Add project names it, with "Given by" and the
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

**Rename a copy** by clicking its name on its card: the name becomes a field. **Enter**
renames it; **Escape**, or leaving the field, keeps the name. This is for a cloned copy of
yours that isn't in a group. What follows the name:

- its folder (`~/projects/<name>`), and its git worktrees' paths;
- its site's address (`<name>-<you>.<domain>`), on the same ports;
- its options, its seed marker and its other settings;
- Claude's conversations for the folder, and Claude's trust of it.

Its containers and volumes stay its own: the copy keeps the compose project name it had.
Its site, its Remote Control and its agent terminal stop for the rename, so whatever Claude
was in the middle of is cut off. The site and Remote Control start again when they were on.
Claude carries on with the same conversation: at once with Remote Control on, else the next
time you open it. A bookmark of the old address needs the new
one. Containers you started by hand with the old folder mounted keep pointing at the old
path: start them again.

**Remove my copy** is on each cloned copy of yours that isn't in a group (in
its ⋯ menu). Only you can remove your copy. Its dialog first checks the
copy, as you, for work that isn't on GitHub. Any of these blocks removing it:

- changes in its working folder: modified, added, deleted and untracked files (files git
  ignores don't count);
- commits on any local branch that aren't on a remote, branches you never pushed included,
  and commits on a detached HEAD;
- any stash entry;
- changed files in the copy's git worktrees, wherever their folders are, and commits made in
  one that are on no branch.

When something blocks it, the dialog shows what would be lost, and nothing is removed. There
is no way to remove it anyway. The dialog lists the **Working folder** (each changed file with
its status and lines added and removed), **each branch** (its commits that aren't on a remote,
with "never pushed" or "N ahead of origin/<branch>") and the **Stash**, each with a count, then each **Worktree** with its
changed files.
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
tab when it says you're signed in. Claude Code: type `/login` in Claude. The sign-in starts
in an empty folder Tiny Guy has recorded as trusted (`~/.config/tinyguy/signin`), so the agent
doesn't first ask whether to trust your home folder.

**On a phone.** The key button beside **Send** keeps the key bar (Esc, Tab, Ctrl, the arrows,
Enter) shown with the keyboard closed, above the text box.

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

A Remote Control session's name is `<machine prefix> · <repository prefix> · <copy name>`
(a group's: `<machine prefix> · <group prefix>`), at most 64 characters, an empty part left
out. The machine prefix defaults to the dashboard address without a leading `tinyguy` label
and its suffix (`tinyguy.example.com` gives `example`); an admin sets it in **Settings →
Machine** (`[remote_control] prefix` in `/etc/tinyguy/config.toml`). The repository prefix
(default: the repository's name) applies to every copy of that repository on your list; the
copy name defaults to the copy's checked-out branch. Set them from the card's Remote Control
**⋯** menu → **Name…**; an empty field is the default. **Name…** has two modes. **Prefixes**
makes the name from the parts above. **Whole name** is a name you type, exactly as typed (at
most 64 characters), in place of the parts; the machine prefix and the other sessions'
names don't change it, and two sessions can have the same one. To keep a name you gave a
session with `/rename` in the chat, open **Name…** and save: when the session's name isn't the
one its settings give, **Name…** opens in **Whole name** with the name the session has, and the
card shows "(renamed)" beside it. The session then starts under that name when it restarts;
**Prefixes** goes back to the name made from the parts. When two of your sessions would have
the same name, each gets its copy or group name added at the end. A session takes
its name when it starts, and a running session keeps it: saving a setting changes the name
of a session that starts after it. You can rename a running session with `/rename` in the
chat; the card shows the name the session has, the next time it refreshes. Tiny Guy never
types a name into a session.

If the Claude in a copy's window wasn't started with Remote Control (you left the start script
with Ctrl-C and ran `claude --resume` there, for one), the card says "Remote Control: on, not
connected in this Claude" and shows the name that Claude has. **Restart** starts it under Remote
Control again. To start a copy's Claude on a conversation you choose, an agent can call the MCP
tool `resume_chat` with the conversation's id (`import_chat_history` lists them): the next start
resumes it, once, and the start after continues the most recent conversation again.

**Plugins' panels.** A turned-on plugin can add a button to the agent tab row (its panel
opens beside the terminal, the whole screen on a phone; a number on the button counts what
waits for you, such as unanswered asks) or under a copy's agent buttons. **Messages between
agents** is the messaging plugin: its **Messages** panel lists the messages between the
agents in that terminal and pauses them there (docs/PLUGINS.md).

## SSH

Each person can log in to the machine over SSH as their own Linux account, from a terminal on
their computer or an SSH app on their phone, with the keys they add on Settings → Personal →
**SSH keys** (`/settings#ssh-keys`). Keys only: SSH refuses passwords. SSH logins are off
until an admin turns them on (below); keys added before that are kept.

- **Accepted keys:** Ed25519 (`ssh-ed25519`), ECDSA (`ecdsa-sha2-nistp256`, `-nistp384`,
  `-nistp521`) and the hardware security key types (`sk-ssh-ed25519@openssh.com`,
  `sk-ecdsa-sha2-nistp256@openssh.com`). Paste the public key: the one line from the `.pub`
  file. RSA and DSA keys are refused, and so is a line with options in front of the key
  (`command=`, `from=` and the like), more than one line, a key already on your list, and a
  key someone else on the machine added (the message doesn't say who). Each refusal says what
  to paste instead. A person has at most 20 keys.
- **A private key pasted by mistake** (text starting with `-----BEGIN`) is refused and not
  kept. It has been shown, so make a new key and add that one.
- **Your list** shows each key's type, its comment (the text after the key, such as
  `you@laptop`), its SHA256 fingerprint and when you added it.

### Making a key and logging in

The section's guide, under **Add a key**, has these steps with your account and the machine's
name filled in, and a **Copy** button on each command.

**Make a key**, one on each device you log in from:

- **Mac or Linux:** in Terminal, `ssh-keygen -t ed25519 -C "my laptop"` (put your email or the
  device's name in the quotes; your list shows it). Press Enter to keep the file it offers,
  `~/.ssh/id_ed25519`, and type a passphrase twice: someone who copies the key file off the
  device can't use it without the passphrase. Copy the public key with
  `pbcopy < ~/.ssh/id_ed25519.pub` (Mac), or show it with `cat ~/.ssh/id_ed25519.pub` (Linux)
  and copy the line it prints. Paste it in **Add a key** and select **Add**. The file to paste
  is always the one ending in `.pub`; the file without `.pub` is your private key, and it stays
  on the device.
- **Windows** (PowerShell; Windows 10 and 11 include OpenSSH): `ssh-keygen -t ed25519`, Enter
  for the file it offers, a passphrase, then
  `Get-Content $env:USERPROFILE\.ssh\id_ed25519.pub | Set-Clipboard` and paste it. If
  PowerShell doesn't find `ssh-keygen`, add OpenSSH Client in Settings, under Optional
  features.
- **iPhone or iPad:** an SSH app that makes keys, such as Termius or Blink Shell. Make a new
  Ed25519 key in the app, copy its public key and paste it. Log in from the same app.
- **Android:** Termius, the same way; or Termux: `pkg install openssh`, then the Linux steps.
- **A hardware security key** (YubiKey and similar): `ssh-keygen -t ed25519-sk`, and paste
  `~/.ssh/id_ed25519_sk.pub`. Each login then needs the security key plugged in and touched.

**Log in:**

- Your device has to be on the tailnet (Tailscale running and signed in), as for the
  dashboard.
- `ssh <account>@<machine>`, where `<machine>` is the dashboard's address without
  `https://`.
- The first time, ssh asks `Are you sure you want to continue connecting
  (yes/no/[fingerprint])?`: answer `yes`. ssh saves the machine's key in `~/.ssh/known_hosts`
  and doesn't ask again. If it later warns that the remote host identification has changed,
  don't connect, and ask an admin.
- To log in with a short name (`ssh tinyguy`), add this to `~/.ssh/config` (on Windows,
  `%USERPROFILE%\.ssh\config`):

  ```
  Host tinyguy
    HostName <machine>
    User <account>
    IdentityFile ~/.ssh/id_ed25519
  ```
- `Permission denied (publickey)` means the machine accepted none of the keys your device
  offered: the key isn't on your list, SSH logins are off, or `IdentityFile` names another
  file.

An SSH login is a shell as your account, the same as **My terminal** on the dashboard: your
home folder, your copies in `~/projects`, your tokens and your own rootless Docker. Local port
forwarding (`ssh -L 8080:127.0.0.1:<port> …`, to reach a copy's site on its loopback port) works;
remote forwarding (`-R`) and tunnels don't.

### Removing a key

**Remove** on a key's row (a second click confirms) takes it off your list, and that key logs
nobody in from then on. Remove a key when you lose the device it is on, or stop using it.

### Admins: SSH for people

Settings → Machine → **SSH for people**:

- **Let people log in over SSH with their keys** turns SSH logins for people on or off, for
  the whole machine; **Save** applies it. It is off on every machine until an admin turns it
  on. While it is off, people can add and remove keys, and none of them logs anyone in.
- **Everyone's keys** lists each person with keys: their login, their account, and each key's
  type, comment, fingerprint and date, with **Remove** on each key.
- Turning it on or off, and every key added or removed (by its person or an admin), are
  recorded in the account helper's audit log (`journalctl -t tinyguy-users`) with the key's
  fingerprint.
- **Revoking someone** (`dev users revoke`, or the Users page) deletes their keys and ends
  their SSH access with the rest of their access.

### Keys Tiny Guy doesn't use

For people's accounts, sshd reads only the keys on their list, which the account helper keeps
in `/etc/tinyguy/ssh/<account>` (root's; SECURITY.md has the details). A key placed in a person's own
`~/.ssh/authorized_keys` by hand isn't used: add it on Settings → Personal → SSH keys instead.
The machine account (`tinyguy`) and root keep their own `~/.ssh/authorized_keys`, as on any
Debian machine; SSH for people doesn't change them, on or off.

## API tokens

Scripts and coding agents on a tailnet device can work with your copies through Tiny Guy's
API and MCP server (docs/API.md), with a personal API token from Settings → Personal →
**API tokens** (`/settings#api-tokens`).

- **Make token** asks for a name, the scopes (`read`, `control`, `agents`) and an expiry (90
  days unless you pick another, at most a year), and shows the token once. Copy it then: Tiny
  Guy keeps only a hash of it.
- The list shows each token's name, scopes, expiry and when it was last used, with
  **Revoke**, which refuses it from then on.
- A token acts as you, with your copies. Revoking a person refuses their tokens.
- **When an admin acted as you** through the API (Act-As, docs/API.md), the section shows the
  last time, which admin, and what was done. Each such call is also in the audit log.

## MCP server

Settings → Personal → **MCP** (`/settings#mcp`) shows how to add this Tiny Guy's MCP server
(`https://<dashboard address>/mcp`) to a coding agent on your computer: the commands for
Claude Code, Codex CLI, Cursor and Claude Desktop, with the server's name and address
filled in. The name defaults to `tinyguy-` and the dashboard's address with its dots as dashes and
without a leading `tinyguy` label (`tinyguy.example.com` gives `tinyguy-example-com`); edit
it to any name of letters, digits and dashes. Give each Tiny Guy you add its own name: an
agent tells the servers apart by it. The commands have a placeholder where the token goes; make
the token under **API tokens**. The page never asks for one. Your computer must be on this
machine's tailnet.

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
   their own repositories with **Add project**. Creating a repository there (**New repository**)
   needs a token for their own account with All repositories access and one more permission,
   Administration read and write; the wizard and Settings → GitHub tokens say so. More tokens, one per owner: Settings → GitHub tokens.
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

## USB drives and the home drive

Admins: **Settings → Machine → USB drives** lists the USB drives plugged in to the machine,
a few seconds after one is plugged in. The System panel says so too, with a link there.

- **Show contents** on a file system lists its top folder and how full it is. The file
  system is mounted read-only while it is read, and unmounted after.
- Each drive has a **map**: one bar with every partition as wide as its share of the drive,
  and the stretches no partition uses. Under it are the partition table (GPT, MBR or none)
  and each partition's file system, size and label.
- **Partition…** erases the drive and gives it a GPT partition table with up to 8
  partitions. Each has a size, a file system (ext4, exFAT, FAT32 or none) and a label; the
  last takes the rest of the drive. exFAT is the one a Mac, Windows and Linux all read.
- **Format…** on a partition erases that partition and makes a file system on it. The
  drive's other partitions stay as they are.
- **Erase…** removes every file system and the partition table, which leaves the drive
  empty. The drive's whole surface isn't overwritten.
- Each of these asks you to check a box that names what is erased. None of them works on
  the home drive, on a drive with something mounted, or while a move is under way.
- A Mac-formatted (APFS) drive shows in the map, and can be erased, but this machine can't
  read what it holds.
- **Use for home folders…** on an ext4 partition makes that partition the machine's
  **home drive** as it is. Nothing is erased: the partition keeps what it holds, and each
  home folder goes in a folder of its own at the top of it. Home folders need ext4, which
  keeps each file's owner and permissions; exFAT, FAT32 and APFS don't, so a partition with
  one of those is formatted first (**Format…**).
- **Erase and use for home folders…** on a drive erases the whole drive and makes it the
  home drive: one ext4 file system.
- Either way the home drive is mounted at `/mnt/tinyguy-home`. You pick whose home folders
  move to it, then or later (**Move people to it…**), one person at a time if you like;
  adding people never erases anything. Everyone else stays on the internal disk, and so
  does the machine account that runs Tiny Guy.
- If the home drive was set up and the machine can't find it, the dashboard shows a large
  red notice to everyone, with who is affected, until the drive is back and the machine has
  restarted.

A move has two parts:

1. **Copying** starts right away and runs while people work. The page shows the step under
   way and, for the person being copied, how much has been copied and how fast.
2. **A restart finishes it.** The machine comes back up as usual, and everyone who isn't
   being moved can work. For each person being moved:
   - Their home folder is **held** from the moment the machine starts: an empty, read-only
     folder is in its place, so they can't reach it and nothing in it changes.
   - The machine **synchronizes** their copy with the original. Files added, changed or
     deleted during the copy, or after it and before the restart, are added, changed or
     deleted on the drive.
   - It **compares** the copy with the original.
   - A copy that is the same is mounted over `/home/<account>`, so every path stays the
     same, and their terminals and sites start again.
   - A copy that differs, or a drive that isn't there at the restart, gives that person
     their home folder back on the internal disk.

   The page shows the progress: who is waiting, how many files have been checked, and what
   is being done. The dashboard tells everyone who is waiting. **Cancel the move** before
   the restart gives it up; nothing is moved.

Each person's original home folder stays on the internal disk, hidden under the drive's
copy, as it was at the move, and keeps using space there. To free that space:

- with the move: check **Delete each original from the internal disk once its copy has been
  compared** (unchecked to start with). An original whose copy differs isn't deleted.
- later: **Delete the original**, beside the person under the home drive. Their home folder
  must be mounted from the drive at that time.

With the home drive unplugged, the people on it can't reach their home folder on it, and
the System panel says who. Someone whose original was kept sees that original again; work
done there doesn't reach the drive, and is hidden when the drive is back. Someone whose
original was deleted has an empty home folder that can't be written, so nothing fills the
internal disk in the drive's place. Plug the drive in and restart the machine. Everyone
else keeps working.

**Move people back to the internal disk…**, under the home drive, takes people off it. It
is the same two parts the other way round:

1. **Copying** starts right away, from the drive to the person's folder on the internal
   disk, while they keep working on the drive. A home folder that would leave less than
   2 GB free on the internal disk isn't copied. An original kept there from before they
   moved to the drive is replaced by the copy.
2. **A restart finishes it.** Their home folder is held, the internal disk's copy is
   synchronized with the drive's and compared with it, and a copy that is the same becomes
   their home folder. Nothing is mounted over it from then on, and every path stays the
   same. A copy that differs, or a drive that isn't there at the restart, leaves that person
   on the drive.

Their copy stays on the drive, where nothing uses it, unless you check **Delete each copy
from the drive once the internal disk's copy has been compared**. A move back that is
canceled, or whose copy fails, leaves what it copied on the internal disk; it is listed
under the home drive with the kept originals, with **Delete the original** beside it.

Limits: one home drive at a time; a drive with people on it can't be erased or replaced
from the page.

## Heavy commands: tg-run

Several agents in one account can each start a test run or a build at the same moment, and
together use all the memory the account may have. `tg-run` runs such commands in turn, each
with a memory limit and a time limit:

```
tg-run make test
tg-run --short -- node --test test/orders.test.js
tg-run --lock mysql --memory 2G --time 20m go test ./...
tg-run --list
```

- Each account has two slots, and each slot runs one command at a time, first come, first
  served. The **full** slot gives a command 3G of memory and 45 minutes; the **short** slot
  (`--short`) 1G and 5 minutes. `--memory` and `--time` change that for one command. The
  time counts from when the command starts.
- `--lock NAME`: of the commands that name the same lock, one runs at a time, in both slots
  (for example those that use the one test database).
- While it waits, `tg-run` says what is ahead of it and for how long that has run. `--wait
  30m` gives up after 30 minutes in line.
- A command that goes over its memory limit is stopped with everything it started, and so is
  one that reaches its time limit. `tg-run` says which limit it was, the peak memory and the
  command. The memory limit includes no swap. When the command ends, whatever it left running
  is stopped too.
- Exit status: the command's own; 75 when it never started; 124 when it was stopped at the
  time limit; 137 when it was stopped at the memory limit.
- `docker run`: the container gets the memory limit (unless the command has its own
  `--memory`) and a name, and is stopped with the job. `docker run --detach` is refused.
  `docker build` and `docker compose` wait their turn and have the time limit; the memory
  limit doesn't cover what they run in containers, and a container they started can keep
  running after the time limit.
- `tg-run` inside a `tg-run` job runs its command in that job.

Nothing goes through `tg-run` by itself. Claude Code is told about it on every machine
(README, Agents: the page an admin can turn off in Settings → Agents). To have every agent use
it, put it in the project's own commands (its Makefile or scripts) and name it in the
project's `AGENTS.md`. An agent should start it in the background, as it may wait.

## Other commands

| | |
|---|---|
| `dev users` / `dev users list --json` | who's on the list, account, role, status |
| `dev users role <login> admin\|member` | (the last admin can't be demoted) |
| `dev users revoke <login>` | locks the account, ends its processes and terminal, deletes their kept scans; files stay |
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
- Memory: each person's processes, their rootless Docker's containers included, share one
  limit (Settings → Machine → Memory per person; `[limits]` in the README's Machine config).
  Past the slow-down point their processes are slowed; at the hard limit the kernel stops
  processes of that person only. When everything in an account has been waiting for memory
  for about 2 minutes, Tiny Guy stops the program that uses the most, never a coding agent,
  a terminal or a database server, and the person's dashboard says which one it was. CPU and disk aren't limited per person. The dashboard's
  header shows each person their own use: CPU as a share of one core between two updates
  (above 100% when more than one core is busy), and memory against their slow-down point,
  in the warning color from 80% of it.
- Each person's copies are separate clones in their own `~/projects`; copies do not share
  git history.

## Groups

A **group** is a set of your copies worked on together by **one Claude**, with one Remote
Control name (`<machine prefix> · <group prefix>`; the group prefix is the group's name unless
you set one from the card's Remote Control menu → **Name…**). Groups are on each person's own list: making, renaming or
ungrouping one moves only your own copies.

- **Make one** on the dashboard: **New group** (beside Add project), then a name and two or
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
