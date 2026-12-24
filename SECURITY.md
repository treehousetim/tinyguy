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
  The exception is AirPrint, which is off until an admin turns it on for a printer (see
  *AirPrint on the local network* below).
- **Only invited people get in.** Every request is identified by Tailscale (`tailscale
  whois` of the connecting address) and checked against `/etc/tinyguy/users.json`.
  Identity headers from the browser are replaced by the web server, never trusted.
  Tailnet devices whose login isn't invited get a refusal page.
- **People are separate Linux accounts.** Each person's files, GitHub tokens, Claude
  login, terminal and copies belong to their own account (home folders 700 or 711, tokens
  600). A person can't open another person's terminal unless they are invited to watch or
  help, and the person being watched sees it.
- **Shared GitHub tokens: admins only, readable by every account.** An admin can add a
  GitHub token as shared (Settings → GitHub tokens), or share one of their own tokens. The
  root helper keeps it outside every home folder: its value in
  `/etc/tinyguy/github/tokens/<id>` (root:dev, 640, in folders root:dev 750), so every
  account on the machine (each is in the `dev` group) can read it and only the root helper
  writes it; its name, owner, GitHub account, expiry and repositories in
  `/etc/tinyguy/github/shared.json` (root, 600). For each repository, a person's copies use
  their own token covering it, else the newest shared token covering it, through a link in
  their home folder that the helper makes as them. Adding, sharing, making private,
  rechecking and removing a shared token are refused for anyone who isn't an admin (on the
  user list, not only in the request), and recorded in the audit log. The GitHub tokens page
  shows a shared token's name, GitHub account, expiry and repositories, never its value.
- **Secrets: each person's own, and shared ones from admins.** A repository's `.tinyguy.toml`
  `[secrets]` names values its copies need; people set them in Settings → Secrets. The root
  helper keeps them outside every home folder. A person's own: in
  `/etc/tinyguy/secrets/people/<account>.json` (root, 600, in a folder root, 700), which no
  account reads directly, its person included. Shared ones, set by admins for everyone's
  copies of a repository: in `/etc/tinyguy/secrets/shared/<owner>__<repo>.json` (root:dev
  640, in folders root:dev 750), so every account can read them. Only the root helper writes
  either; the folders are made when first used. For each copy, the helper writes the values
  that person's copies use (their own, else the shared one) to
  `~/.config/tinyguy/serve/<copy>/secrets.env`, as that person (600), when the site starts and
  whenever a value changes; the copy's commands, terminal and coding agents read them from
  there into their environment, never onto a command line. Setting a shared value, sharing one
  and making one private again are refused for anyone who isn't an admin (on the user list,
  not only in the request). Every set, remove, share and unshare is recorded in the audit log
  with the repository and the name, never the value; the Settings page shows that a value is
  set and when, never the value.
- **SSH for people: keys only, written by the root helper, off until an admin turns it on.**
  A person logs in over SSH as their own account, with the public keys they add on Settings →
  Personal → SSH keys.
  - **Keys only.** For people, sshd takes a key and nothing else: `AuthenticationMethods
    publickey`, with password, keyboard-interactive and host-based logins off. The accepted
    types are Ed25519, ECDSA (P-256, P-384, P-521) and the security key types
    (`sk-ssh-ed25519@openssh.com`, `sk-ecdsa-sha2-nistp256@openssh.com`); RSA and DSA are
    refused, as they are for every login on the machine (`05-no-rsa.conf`). A key is refused
    when its data isn't a well-formed key of the type it names, when options stand in front
    of it (`command=`, `from=` and the like), and when it is already on anyone's list. A
    private key pasted by mistake is refused and not kept. A person has at most 20 keys.
  - **Who controls the keys.** A person's keys are in `/etc/tinyguy/ssh/<account>` (root:root
    644, in a folder root:root 755), written only by the root helper (`ssh_key_add`,
    `ssh_key_remove`, `ssh_remove`), each change recorded in its audit log. For people, sshd
    reads only that file (`AuthorizedKeysFile /etc/tinyguy/ssh/%u`, no `AuthorizedKeysCommand`,
    no principals file), so a key a person puts in their own `~/.ssh/authorized_keys` logs
    nobody in. A person adds and removes only their own keys; an admin can remove anyone's.
  - **Forwarding.** People get local forwarding (`ssh -L`) only: no remote forwarding, Unix
    socket forwarding or tunnels.
  - **The switch.** Settings → Machine → SSH for people, off by default:
    `/var/lib/tinyguy/ssh.json` (root, 644), no file meaning off. Only the root helper writes
    it (`ssh_settings`), for an admin (on the user list, not only in the request), recorded in
    its audit log. While it is on, the helper writes
    `/etc/ssh/sshd_config.d/30-tinyguy-people.conf`, which adds each active person with at least
    one key to sshd's `AllowUsers` and sets the rules above for them alone; while it is off, or
    nobody has a key, the file doesn't exist and sshd lets in only the accounts its own
    `AllowUsers` lists (the machine account and root). Each file it writes is checked with
    `sshd -t`, and with `sshd -T`, before sshd reloads: every account sshd let in without the file
    is still let in, and each person gets the rules above. sshd's own settings need an
    `AllowUsers` line, or a list of people would shut everyone else out. A failed check puts the
    previous file back.
  - **Revoking a person** (`dev users revoke`, the Users page) deletes their keys and takes
    them off sshd's `AllowUsers`; their running sessions end with the rest of their processes.
  - **The machine account and root** keep their own `~/.ssh/authorized_keys` and their place on
    `AllowUsers` (`20-hardening-extra.conf`, from setup/base.sh). SSH for people doesn't read
    or change their keys, and the switch doesn't affect them.
- **API tokens: hashed, written by the root helper, with scopes and an expiry.** A person makes
  a token on Settings → Personal → API tokens (`tg_` and 43 random characters). It is shown
  once; the helper keeps only its SHA-256, with the name, the scopes (`read`, `control`,
  `agents`; `admin` only on an admin's token, and no endpoint uses it yet), the expiry (90
  days unless set, at most a year) and the last time it was used, in
  `/var/lib/tinyguy/api/tokens.json` (root:root 600, in a folder root:root 700). The
  dashboard never writes it. Each call checks that the token is in the file, isn't expired,
  has the scope its endpoint needs, and that its person is active on the user list; the role
  is read from the user list at that moment, so removing an admin's role takes effect at
  once, and revoking a person refuses their tokens. A person has at most 20 tokens.
- **API access: a tailnet device, and the token decides whom.** `/api/v1/` and `/mcp` are on
  the dashboard's address, which only the tailnet reaches. Caddy sends them to `/auth` like
  every other request, with the browser's identity headers dropped first. For these two paths
  (judged on the same decoded, lower-case, cleaned path Caddy routes on) `/auth` checks only the
  device: a tailnet address that `tailscale whois` knows, not the machine's own addresses, and
  no request from another origin. It doesn't require the device's login to be invited, and it
  passes no person's identity: its answer names the role `api` and no login or account. The
  dashboard then takes the caller from the `Authorization: Bearer` token alone, through the
  helper, on every call; with no valid token it answers `401`. A request `/auth` let through
  with the role `api` gets nothing but the API and MCP from the dashboard (any other path:
  `403`). The browser's View as never applies to these paths. A call acts as the token's
  person, with that person's account and copies, never with more.
- **Act-As: admins only, never as another admin, one call at a time.** An admin's token may
  send `Act-As: <login>` (the `act_as` argument in MCP). Refused: a token whose person isn't
  an admin, acting as another admin, as a revoked person, or as a login without an account.
  Nothing is remembered between calls. The same things stay the person's own as under the
  browser's Impersonate: SSH keys, API tokens, GitHub tokens, setting secret values and what
  Remove my copy's dialog shows (the files, commits and diffs). Every such call is written to the audit log (`as=<person>
  op=<what> by=<admin> via token <name>`, and each helper operation it makes), and the person
  sees the last ten on Settings → Personal → API tokens. The browser's Impersonate also refuses another admin.
- **MCP: the same authentication.** `/mcp` takes the same bearer token and runs each tool
  through the same code as its REST endpoint, with the same scopes and Act-As rules. The tool
  list holds only the tools the token's scopes allow; a call to any other is refused.
  Claude.ai's and the mobile app's connectors call from Anthropic's servers, which aren't on
  the tailnet, so they can't reach it.
- **Admins and users.** Each person keeps their own list of copies: they add repositories
  from the catalog or from their own GitHub, and manage their own copies, groups, tokens and
  options. The catalog, inviting people, printers, upgrades, and option values that reach
  everyone's copies of a repository are for admins.
- **The catalog and people's lists: written by the root helper only.** The catalog (the
  repositories anyone may add) is `/etc/tinyguy/catalog.d/<owner>__<name>.toml` (644, in a
  folder 755) and `/etc/tinyguy/catalog-groups.d/`; only the root helper writes them, for an
  admin (on the user list, not only in the request): `catalog_add` reads the repository with
  that admin's own GitHub access first. Removing an entry leaves its file, marked removed.
  Each person's list is `/var/lib/tinyguy/lists/<account>.json`, outside their home folder,
  because the helper decides from it which repository's option values, secrets and token
  links a copy gets: the folder is root's (711), each file root:<the person's own group> 640
  (a person without a group of their own gets root:root 640 and an ACL entry for them), so
  their own processes read it and other accounts, the dashboard's included, can't. Only the
  root helper writes a list, under `lists/.lock`, at once (a file beside it, renamed), after
  checking its rules: names unique, repositories owner/name, branches git branch names, a
  group of the person's own copies. The dashboard gets a person's list from the helper
  (`my_list`). A repository added from GitHub must be one the person's own GitHub access can
  read (their gh login or one of their own tokens, asked as them); a copy added from the
  catalog must be of an entry that isn't removed. **Give to…** (`give`) writes other people's
  lists: it is refused for anyone who isn't an admin (on the user list), gives only catalog
  entries that aren't removed, never changes or removes a copy or group a person has, and is
  recorded in the audit log, one line per person. The given copy is cloned as its person, with
  the token their link for that repository points at (their own, else a shared one) or their
  gh login; with none of them the clone fails on its card, and nothing else is tried.
- **Repository and branch option values reach only clones of the repository.** An admin's
  option value for a repository, or for one of its branches, is written into a copy's
  `options.env` only when the copy's own repository file declares the option and the copy's
  folder is a clone of that repository: its `origin` names it (compared without regard to
  case). A list entry for one repository over a clone of another gets none of the first
  one's values; values a person sets on their own copy still apply.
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
- **Removing a copy: read and deleted as its person.** Remove my copy's dialog shows what the
  copy holds that isn't on GitHub: its changed files, the commits on its branches that aren't
  on a remote, its stash entries and, when one is opened, a file's diff. The root helper reads
  them with git, as the copy's person, when the dialog asks (`copy_check`, `copy_files`,
  `copy_diff`), and keeps nothing. Only the person's own requests get them: the dashboard
  refuses them while an admin views it as that person. A diff is only of a file git lists as
  changed in that working folder, commit or stash entry, and at most 200 KB; a binary file
  gives only its size. Cleanup deletes a copy as its person too (their Docker, their folders);
  the helper changes only its own records (serve.json, options.json, the lists). A copy is
  deleted only after its person removed it, its grace period has passed, and a check as them
  just before finds nothing that isn't on a remote. Cleanup is off on a machine upgraded from
  an earlier release until an admin turns it on; its setting is
  `/var/lib/tinyguy/cleanup.json` (root, 644), written by the helper for admins only. The
  daily run is a root timer (`tinyguy-cleanup.timer`); the helper accepts a scheduled run only
  from a connection made as root, and every deletion is recorded in its audit log.
- **DNS credentials stay with root.** The DNS provider's credentials are entered by admins,
  in the Settings page's DNS section (or in the installer), and stored in `/etc/edge/dns.env`
  (root, 600) through the root helper. They are never shown again: the page shows only
  which variables are set. Neither the dashboard's log nor the helper's audit log records
  them (the audit log names the provider), and the output the page shows while a change is
  applied has every credential value replaced by `[hidden]`. The previous file is kept as
  `/etc/edge/dns.env.bak` (root, 600).
- **Seed files: admins upload, every account reads.** The files a repository's
  `.tinyguy.toml` lists under `[seed_files]` (a database dump) are uploaded by admins on
  the Settings page (Machine → Seed files) and written only by the root helper (its
  `seed_put` and `seed_remove` operations, refused for anyone who isn't an admin, checked
  against the repositories on the list and the names their files declare, and recorded in
  its audit log). They are in `/var/lib/tinyguy/seed/<owner>__<repo>/`, under
  `/var/lib/tinyguy/seed` (root:dev, 750): every account on the machine and its containers
  can read them, other system accounts can't reach them. An upload is at most 5 GB and must
  leave 1 GB of the disk free; the dashboard passes it to the helper as it arrives (nothing
  is kept in the dashboard), and the helper writes it to a new file in that folder and
  renames it over the old one only when all of it has arrived. One upload runs at a time.
- **Caddy's admin interface** is a Unix socket only root can open.
- **Memory per person.** Each person's account runs in its own systemd slice with a memory
  limit, a slow-down point and a swap limit (`[limits]`; README, Machine config), so one
  person's processes can't take the memory and swap the rest of the machine needs. The
  limits are set by the root helper only (`limits_settings`, refused for anyone who isn't an
  admin, recorded in its audit log), written as root-owned drop-ins (644) through a
  temporary file and a rename, never through a symbolic link. When an account is stuck at its
  slow-down point for 2 minutes, the helper stops the largest program in that person's slice
  (never one that runs as root). It signals the process through a handle (pidfd) taken before
  its start time is checked, so another process that gets the same number is never signaled.
  What it stopped is in its audit log and in `/run/tinyguy/memory/<uid>.json` (folder
  root:machine account, 750), which the dashboard shows to that person only: the program's
  name, its project folder and its size, never its arguments, which can hold passwords. The
  same record is in `/run/tinyguy/notes/<uid>.json`, which only that person can read, for
  their Claude Code: root-owned settings in `/etc/claude-code/managed-settings.d` have it run
  `tinyguy agentnote` as the person, which prints the record as a sentence.
- **Disk detail: a person's own home, or the whole machine for admins.** The machine
  monitor's Disk ring lists the largest folders and files (the root helper's `disk_top`).
  For a member it scans their home folder as them. For an admin it scans the root file
  system as root, in a process of its own: it lists names and sizes only, opens folders
  only (each one relative to its parent's open descriptor, with `O_NOFOLLOW`), never opens a
  file, never follows a symbolic link and stays on that one file system. The helper refuses
  the whole-machine scan for anyone who isn't an admin, and the dashboard decides the scope
  from the person's role, never from the request. A scan runs at the lowest CPU priority
  and the idle I/O class, stops after 2,000,000 entries or 60 seconds, and its answer is
  kept for ten minutes.
- **Restarts: admins only.** Reboot now, canceling a restart and the `[reboot]` schedule are
  the root helper's `reboot_*` operations, refused for anyone who isn't an admin, run one at
  a time, and recorded in its audit log, as is every restart the schedule starts and every
  result. The restart itself runs as root in its own units (`tinyguy-reboot.service`, the
  countdown `tinyguy-reboot-now`, `tinyguy-boot-check.service`), which take no input from the
  dashboard: the countdown reads the admin's name from the state file the helper wrote.
  `/var/lib/tinyguy/reboot.json` (who started each restart) is root's, mode 600; the
  dashboard's notice for everyone reads `/var/lib/tinyguy/reboot-notice.json` (644), which
  holds only times and a kernel version. A restart is refused when the kernel image isn't
  signed and Secure Boot is on.
- **Coding agents run as the person.** Claude Code and the other agents an admin turns on
  (Settings → Agents) run in the person's own account, with the copy's environment
  and tokens (its GitHub and Doppler tokens, its `[env]`, its secrets' values), the same as Claude. Each person
  signs in to each agent with their own account; the credentials stay in their home
  folder.
- **Plugins: admins only, pinned, never root.** Only admins install plugins and turn them
  on, for the whole machine (Settings → Plugins; the root helper's `plugins_*`
  operations, each checked, run one at a time and recorded in its audit log). A plugin comes
  from a plugin source, a git repository an admin listed: https://, or file:// when every
  folder of its path is root's and writable by no one else. Each source is kept under one
  spelling (scheme and host in lower case, no trailing `.git` or `/`).
  - **Fetching.** The root helper fetches each source as root into a bare clone in a folder
    only root can open (700), never checked out, with limits: 120 seconds a fetch, at most
    2000 tags, at most 100 MB (a larger clone is deleted). It reads each version's manifest
    with `git cat-file`; git runs with no hooks, no system or global config and only the
    https and file transports.
  - **Pinning.** The first time the machine sees a source's plugin version, it records the
    commit of its tag, by source, plugin id and version, and the folder the catalog gives
    for that id. A tag that later points elsewhere, or a plugin whose folder changed, is
    refused (and shown as moved). An install or update carries the commit the admin was
    shown, and is refused when the tag points to another one by the time it runs. When
    `/var/lib/tinyguy/plugins.json` can't be read, installs and updates are refused; the
    pins are never started again from scratch.
  - **Installing** copies the plugin's folder at that commit (`git archive`) into
    `/opt/tinyguy/plugins/<id>/<version>/`, root's (folders 755, files 644 or 755). Only
    plain files and folders are copied: a link, a special file or a name with a `.` or `..`
    part refuses the whole plugin. The manifest (`plugin.toml`, plugin API 1) is checked
    against allow-lists, key by key; a manifest the parser can't read is a refusal, never a
    crash. The admin sees what the plugin will do (its extension points) before installing.
  - **Requests.** A plugin can be requested (migration 0001 for agent messaging, the
    installer's `--agent-messaging`). A request is shown to admins in Settings →
    Plugins with the version and commit it would install, and in the ☰ menu's dot and the
    upgrade banner; it is installed when an admin selects Install. Only on a machine with
    `[upgrade] auto = true` does the daily check (or the upgrade that made the request)
    install it by itself, recorded in the audit log. A request expires after 30 days.

  What a plugin can do is its extension points, and nothing else:
  - **commands**: links in `/opt/tinyguy/bin` (root's, 755) to programs in its folder, named
    `tg-*`. That folder is at the end of people's PATH only (`/etc/profile.d`, the
    terminals), never on root's, sudo's or the machine account's, and never in a system
    unit's: a plugin command can't stand in for a program root or the machine account runs.
    A name that is a program in any folder of root's PATH (`/usr/local/sbin`,
    `/usr/local/bin`, `/usr/sbin`, `/usr/bin`, `/sbin`, `/bin`), or another plugin's, refuses
    turning it on; the daily check looks again and unlinks a name that has since become a
    program there (recorded and shown).
  - **agent files**: skills and slash commands written in each person's home folder by
    Tiny Guy, as the person (run_as), at the fixed paths each agent reads, each with a marker
    line (`tinyguy:<id>: written by Tiny Guy ...`; the whole line is compared); turning the
    plugin off removes exactly the files with that line. A person's own file at the same
    path, or a link there, is left as it is.
  - **panels**: static pages served by the dashboard at `/plugins/<id>/<version>/panel/...`
    (only while the plugin is on; a system-tab panel's pages only to admins), in an iframe
    with `sandbox="allow-scripts"` (no `allow-same-origin`; `allow="clipboard-write"` for
    its Copy), and with their own Content-Security-Policy: `default-src 'none'; script-src
    'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'none';
    frame-ancestors 'self'; base-uri 'none'; form-action 'none'; sandbox allow-scripts`. The
    `sandbox` directive gives the page an opaque origin even when it is opened on its own, so
    it can't read the dashboard, its cookies or its API, and it has no network. It talks to
    the dashboard only with a fixed set of postMessage messages (tg.v1: call, context,
    openAgent, notify, resize, fullscreen); the dashboard reads a message only from that panel's own
    frame, with the opaque origin, in one of those shapes, at most a burst of 10 calls and 2
    a second, 4 waiting, and one note every 5 seconds, shown as the plugin's; it closes a
    panel that navigates its frame elsewhere. A full-screen panel (fullscreen) is the same
    sandboxed frame over the page, or on a page of its own (`/plugins/view/<id>`).
  - **files** (`[files] serve = true`): `GET /plugins/<id>/<version>/files/<copy>/<path>`
    (members and admins) goes to the root helper's `plugin_file`, which answers only for a
    plugin that is on, at its installed version, declaring it, and only for a copy on the
    asking person's own list; the path is relative, with no `..`, `.` or empty part, no part
    starting with a dot, no backslash and no control characters. The plugin's handler reads
    the file as the person (the handle rules below; its answer may be up to about 20 MB, the
    file in base64), and Tiny Guy checks the answer: a media type from a fixed list (no
    `application/octet-stream`, no XML) and at most 15 MB. At most 4 reads for one person
    and 8 on the machine run at once. The file is sent as a sandboxed document with an opaque
    origin: `default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'self'
    'unsafe-inline'; font-src 'self' data:; img-src 'self' data: blob:; media-src 'self';
    connect-src 'none'; frame-src 'self'; base-uri 'self'; form-action 'none';
    sandbox allow-scripts`, with `nosniff`. It has no `frame-ancestors`: its parent is the
    plugin's sandboxed panel, whose opaque origin never matches `'self'`. That plugin's panels may
    frame these (`frame-src 'self'`). With `google_fonts = true`, its panels and files may
    also load stylesheets from fonts.googleapis.com and fonts from fonts.gstatic.com (Google
    receives those requests, with the person's address); the admin sees both before
    installing. Every other plugin's panels keep the CSP above.
  - **handle**: a program the dashboard calls for a panel, through the root helper's
    `plugin_call`. It runs as the person using the panel (their uid, gid and groups; cwd
    `/`; umask 077; an environment of their own names, a system PATH and where Tiny Guy is,
    nothing from the root helper's), in a transient scope of their user slice (at most 512 MB
    of memory, 64 tasks, 25 seconds), with the request on stdin; it answers within 20 seconds
    with at most 256 KB of JSON. Whatever it leaves running is killed when it ends; its stderr
    is discarded. The person, the session and the role are set by Tiny Guy, never by the
    panel; actions the manifest marks admin-only are refused for anyone whose role on the
    user list isn't admin. At most 8 run at once, and 2 for one person.
  - **settings**: values an admin sets, kept in `/var/lib/tinyguy/plugins.json`, which
    everyone on the machine can read. They are not for secrets (the settings form says so).

  `user_services` and `hooks` are reserved for a later plugin API and refused. Removing a
  plugin turns it off first, then deletes its folder. Every change to
  `/etc/tinyguy/config.toml` (the root helper's, the plugins job's, migrations') holds one
  lock, `/etc/tinyguy/.config.lock`. The plugins job's output, which the dashboard shows,
  counts people and doesn't name them. The built-in source is treehousetim/tinyguy-plugins;
  agent messaging is its messaging plugin (`tg-tell`, `tg-ask`, `tg-reply`, `tg-read`),
  whose messages stay inside one person's agent terminal (its README says how).
- **Upgrades install published releases only**: a release GitHub lists as published (not
  a draft or prerelease), whose commit is on `main`. Downloads are pinned: the Caddy
  images by digest, each DNS module and ttyd at an exact version (ttyd by checksum), and
  the apt repositories' keys by fingerprint.
- **Package updates**: **Install updates** is for an admin on the user list (not only in the
  request). The root helper starts `apt-get update` and `apt-get upgrade` from the apt
  sources setup configured; the request names nothing else, and each run is in the audit log.
- **Agent downloads.** Codex CLI is installed from npm at an exact version
  (`lib/tinyguy/agents.py`). Claude Code's installer (`https://claude.ai/install.sh`),
  Grok Build's (`https://x.ai/cli/install.sh`) and Antigravity CLI's
  (`https://antigravity.google/cli/install.sh`) are vendor scripts, fetched when they run
  and piped to bash; none can be pinned to a version of the script. Grok Build's installer
  is given an exact Grok version, but it doesn't check a checksum or signature of what it
  downloads; Claude Code's installs its newest release. Antigravity CLI's installer takes
  no version: it reads Google's release manifest
  (`antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/<platform>.json`),
  downloads the newest release it names from `storage.googleapis.com`, and checks it
  against the SHA-512 in that same manifest, so the checksum guards against a damaged
  download, not against whoever controls the manifest. It puts `agy` in `~/.local/bin` and
  adds a PATH line to `~/.bashrc` and `~/.profile`. `agy update` (Tiny Guy runs it, as the
  person, when someone's `agy` is older than the recorded version) installs the newest
  release the same way. All three run as the person, never as root. Antigravity CLI's own
  updater is turned off only in the windows Tiny Guy starts for it
  (`AGY_CLI_DISABLE_AUTO_UPDATE=true`); `agy` started from a person's own shell updates
  itself. A version an admin installs with the Agents tab's **Update** is recorded in
  `[agents]` and installed the same way (an exact version, checked against a strict
  pattern; for Antigravity CLI, the newest).

What it doesn't protect against:

- **An admin.** Admins can add people and repositories, and the machine account has
  password-less sudo.
- **The code people run.** A person's copies run their repository's code as that person,
  with that person's tokens and the values of the secrets the repository declares. Copy
  only repositories you trust.
- **Someone with your Tailscale login, or a device on your tailnet** signed in as an
  invited person.
- **Other ports on the tailnet.** The firewall admits everything that arrives over
  Tailscale (Tailscale's own connections use changing ports). So any tailnet device
  reaches whatever listens on the machine's tailnet address: SSH (keys only), the
  printers (CUPS, port 631), and any program a person starts on `0.0.0.0`. Use
  Tailscale's access rules (ACLs) to decide which devices may reach the machine.
- **AirPrint on the local network.** While an admin has AirPrint on for a printer, anyone
  on the machine's local network can find that printer, print to it and see its name,
  model and location, without signing in. The firewall then accepts port 8631 from private
  addresses. The service on that port (`tinyguy-airprint`) runs without root, closes
  connections from outside the machine's local networks, and passes on only print requests
  for the printers AirPrint is on for, as PDF, JPEG or the AirPrint raster formats. CUPS
  itself stays closed to the local network. The connection isn't encrypted, so someone who
  can watch the local network's traffic can read what is printed. A device says itself who
  it is: another device that gives the same name can cancel its jobs. The Printers page
  shows everyone which printers AirPrint is on for.
- **What people on the machine can see of each other.** Everyone with an account has a
  shell: process names, print jobs, and the list of invited logins
  (`/etc/tinyguy/users.json`) are visible to all of them, as on any shared Linux machine.
  So is the value of every shared GitHub or Doppler token, and of every shared secret.
- **Who pushed with a shared GitHub token.** GitHub records every push and pull request made
  with a shared token as that token's GitHub account, whoever made it. Use an account made
  for the machine, with access to only the repositories everyone may push to.
- **Copy sites on the machine itself.** A copy's site listens on a loopback port. Other
  accounts on the machine (and containers) can connect to it directly, and while a site is
  stopped another account can start a program on its port, which its address then shows
  (the dashboard marks the site as taken). Don't run anything on a copy you wouldn't show
  the others.
- **A repository's own settings in its Claude session.** A repository's `.tinyguy.toml`
  `[env]` reaches that person's site and Claude session as written. It affects only the
  person who copied the repository.
- **Folder trust for the catalog's repositories.** Tiny Guy records the coding agents' "Do
  you trust the files in this folder?" answer as yes for a person's copy of a catalog
  repository (added from the catalog, or a New copy while the repository is a catalog entry),
  a copy an admin gave them, and a copy from the earlier shared list, and for a group's folder
  whose copies are all of these (Claude Code's `~/.claude.json`, Codex CLI's
  `~/.codex/config.toml`, Grok Build's `~/.grok/trusted_folders.toml`, written as the person;
  lib/tinyguy/foldertrust.py). So in that person's copy, the repository's own `.claude`
  settings, hooks and MCP servers (and Codex CLI's and Grok Build's project configuration,
  hooks and MCP servers) load and run when the agent starts, with no prompt. An admin who adds
  a repository to the catalog or gives it to someone decides this for everyone who copies it.
  A repository a person adds from GitHub keeps the prompt. Tiny Guy never removes an answer it
  recorded, so a copy stays trusted after its entry is removed from the catalog.
- **Resolve with Claude.** The button types one fixed request into the person's Claude session
  in the copy, and starts the session first when none runs. The request holds the copy's name
  and nothing from the repository (no branch, file or commit names). It is typed only while
  Claude Code has recorded that it is idle, so it can't answer a question Claude asks, such as
  whether to trust the folder. Only the person can use it for their copies.
- **A compromised GitHub account.** Upgrades trust what the repository's GitHub account
  publishes as a release (on `main`); release tags aren't signed. Machines with
  `[upgrade] auto = true` (the Settings page's **Install new releases automatically**) install a
  new release without anyone looking at it first.
- **A plugin's code.** A plugin's commands and handler run as the people who use them, with
  everything those people can read and do, network included. Tiny Guy confines what a
  plugin installs and when its code runs, not what that code does as a person. Admins
  install only plugins they trust, from sources they trust; a compromised plugin source
  (or its GitHub account) can publish a new version, which a machine installs when an admin
  updates the plugin. Plugins are installed and updated only when an admin clicks Install or
  Update; the daily check and upgrades only report new versions and requested plugins,
  whatever `[upgrade] auto` says.
- **Automatic agent updates.** With `[agents] auto_update = true` (Settings →
  Agents → **Keep agents up to date automatically**, off by default), the daily check
  installs each turned-on agent's newest published version (npm's registry for Codex CLI,
  xAI's release channel for Grok Build, Google's release manifest for Antigravity CLI)
  without anyone reviewing it first. A compromised npm package, xAI release or Google
  release reaches the machine (Codex CLI, as root through npm) and everyone's accounts
  (Grok Build, Antigravity CLI) the next morning. Claude
  Code updates itself for each person whether or not this is on.
