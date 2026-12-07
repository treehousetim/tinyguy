# Tiny Guy

Tiny Guy sets up a small Debian machine as a development machine that several people
share over Tailscale. Each person signs in with their Tailscale login, works in their own
Linux account, and gets their own copies of the team's GitHub repositories, a Claude Code
session for each copy, and an HTTPS dev site for each copy. A web dashboard with terminals
shows all of it and works on a phone. Every Tiny Guy provides:

- **People sign in with their Tailscale login** and each works in **their own Linux
  account**, with their own GitHub token and Claude subscription (docs/USERS.md). The
  **machine account** (`tinyguy`, `admin_account` in the config) runs the dashboard;
  admins get a shell as it for managing the machine.
- **Projects** are repositories on the machine's list. Everyone gets **their own copy**
  (`~/projects/<copy>` in their account), any number of them (one per branch, say).
- **Claude per copy**, with **Remote Control**: the same conversation in the dashboard's
  terminal, the Claude app and claude.ai/code. Repositories worked on together can share
  one Claude as a **group** (docs/USERS.md#groups).
- **Other coding agents** beside Claude in the same terminal, when an admin turns them on:
  Gemini CLI, Codex CLI and Grok Build (Agents, below).
- **An HTTPS dev site per copy**, at `https://<copy>-<person>.<domain>`, served the way the
  repository says (its `.tinyguy.toml`, or worked out from it: docs/REPO-CONFIG.md). One
  wildcard certificate covers them, and only the tailnet can reach them.
- **A dashboard with web terminals** at `https://<dashboard_host>` (also `http://tinyguy`
  and `:8800`): your copies, their sites and agents, **Agents** in the browser.
  It has an on-screen key bar for phones.

```
browser / Claude app (tailnet devices only)
        │
        ▼
 edge Caddy  (Docker, host network, binds the tailnet IPs only)
   ├─ https://<copy>-<person>.<domain>  ──►  127.0.0.1:<port>  (tinyguy-serve@<copy>, as that person)
   └─ dashboard ── forward_auth ──► dashboard /auth (tailscale whois + the user list)
          ├─ /term/*        ──►  that person's ttyd (tinyguy-term@<account>, Unix socket)
          │                       ──► bin/claude-term ──► tmux ──► bin/claude-shell ──► claude
          ├─ /term-admin/*  ──►  the machine account's ttyd (admins only)
          └─ /*             ──►  dashboard (Unix socket; status page + JSON)
                                   └─► tinyguy-provision (root helper: accounts, copies, sites)
```

## Requirements

- **A machine running Debian 13** (x86-64 or ARM64), e.g. a small PC. It needs no public
  address: everything goes through Tailscale.
- **Tailscale.** All access and identity rely on it: the machine and every person's
  devices are on one tailnet, and a person's Tailscale login is who they are on the machine.
- **A domain whose DNS provider has a Caddy DNS module.** The dev sites and the dashboard
  get one wildcard HTTPS certificate from Let's Encrypt through the DNS challenge, with an
  API credential for the provider. Built in: DigitalOcean (the default), Cloudflare,
  Amazon Route 53, Hetzner, Porkbun, Namecheap and Gandi; any other provider with a
  [caddy-dns](https://github.com/caddy-dns) module works through `caddy_module` and
  `caddy_dns` (see [DNS providers](#dns-providers)). The DNS records point at the
  machine's tailnet addresses, so only tailnet devices can connect. `dev dns --apply`
  creates them through the API for DigitalOcean, Cloudflare, Hetzner, Porkbun and Gandi;
  for the others it prints them, and you create them in the provider's control panel.
- **GitHub.** People's copies come from GitHub. Each person adds their own fine-grained
  token for the repositories they work on.
- **Claude Code.** Each person signs in with their own Claude subscription.

Optional:

- **Doppler**, for repositories that keep their development settings there (each person
  adds their own token).
- **Resend**, for e-mail from the machine: alerts to the admins and invitations
  (`dev mail setup`; it puts the sending domain's records in DNS through the provider's
  API for DigitalOcean, Cloudflare, Hetzner, Porkbun and Gandi, and prints them to create by
  hand for the others).
- **A network printer or scanner** that supports AirPrint / IPP Everywhere or eSCL
  (docs/PRINTERS.md).

## Set up a machine

On a machine with a fresh Debian 13 install (SSH server and standard utilities only), as
root:

```sh
curl -fsSL https://raw.githubusercontent.com/treehousetim/tinyguy/main/setup/install-tinyguy.sh -o install-tinyguy.sh
less install-tinyguy.sh            # read it first
bash install-tinyguy.sh
```

It asks for the domain for the dev sites, the dashboard's name, the DNS provider (a
numbered menu) and its credentials ([DNS providers](#dns-providers); typing hidden). For a
provider with a records client it tries the credentials against the domain's zone and asks
again when the provider refuses them (3 tries). It also asks which other coding agents to
install besides Claude Code (Gemini CLI, Codex CLI, Grok Build; [Agents](#agents)) and
whether they may send each other messages (`--agents gemini,codex,grok` and
`--agent-messaging` answer in advance; `--yes` means none, and no messaging). Then it:

1. creates the machine account (`tinyguy`) and clones this repository into
   `/home/tinyguy/tinyguy`, at the newest release;
2. writes `/etc/tinyguy/config.toml` (every key: `config/TEMPLATE.toml.example`) and
   `/etc/edge/dns.env` (root, 600);
3. installs the packages (Docker, Tailscale, GitHub CLI, Node, Claude Code) and sets up SSH
   and kernel hardening and automatic security updates;
4. prints the Tailscale login link and waits until you approve the machine, then turns the
   firewall on (only the tailnet gets in);
5. installs the dashboard, the web terminals, the account helper and the edge web server
   with its HTTPS certificate.

`--help` lists options to answer the questions in advance. From a Mac,
`setup/new-machine.sh <address>` runs the same installer over SSH. docs/NEW-SERVER.md is
the full checklist: firmware settings and an automated-install USB stick.

Then:

- In the Tailscale admin console, turn off key expiry for the machine.
- Create the DNS records, as `tinyguy`: `dev dns --apply` (a wildcard `*.<domain>` and the
  dashboard's name, at the tailnet addresses; for providers without a records client it
  prints the records to create), or **Create records** in the System page's DNS section.
- Open `https://<dashboard_host>` from a device on the tailnet. While no admin is listed,
  only the machine's Tailscale owner gets in. Invite yourself as an admin (the Users page,
  or `dev users invite <your login> --admin`) and follow the welcome wizard: your account,
  git, GitHub token, Claude.

**Updating a machine:** admins see a banner on the dashboard when a newer release is
available, with its notes and an **Upgrade** button; or `dev upgrade` as the machine
account (`--check` to preview). An upgrade runs the release's migrations, `setup/base.sh`
and `install.sh`, and goes back to the previous version if a step fails. With
`[upgrade] auto = true` in the config, the daily check installs new releases itself;
`channel = "main"` follows the main branch instead of releases.

**The System page** (admins: the ☰ menu at the top left → **System settings**, or
`/admin/system`; the Users page and the System page link to each other) shows:
- **Machine**: the domain for dev sites, the dashboard's name, the machine's tailnet name,
  the Tiny Guy version and the config file. They are read here, not edited: to change the
  domain or the dashboard's name, edit `/etc/tinyguy/config.toml`, run `dev upgrade`, then
  create the DNS records (`dev dns --apply`, or **Create records**).
- **DNS and certificates** ([below](#dns-providers)).
- **Upgrades**: this machine's version, the newest release and when it was last checked;
  **Check now**; **Upgrade to vX.Y.Z** when a newer release is available; the `[upgrade]`
  settings (**Install new releases automatically** is `auto`, **Follow** is `channel`),
  saved to the config file with the previous file kept as `config.toml.bak` (root, 600);
  and the last upgrade: when it finished, and on failure its error and output.
- **E-mail**: whether alert mail is set up, the sending address and the recipients (never
  the key), and **Send a test**. Setting it up stays in the terminal: `dev mail setup`.

**E-mail:** `dev mail setup` once per machine (needs `mail_domain` in its config): alerts
to the admins when a service fails, a disk or the certificate is in trouble, or an update
fails; invitations from the Users page. `dev mail status`, `dev mail test`. See
`lib/tinyguy/mail.py`.

## Layout

| Path | What |
|---|---|
| `config/TEMPLATE.toml.example` | The starting point for a machine's config, `/etc/tinyguy/config.toml`. |
| `bin/dev` | The terminal command: your copies' sites as yourself; upgrades, people, mail, DNS, printers as the machine account. |
| `bin/claude-term`, `bin/claude-shell`, `bin/agent-window` | What the web terminals run: tmux, with a window per coding agent (Claude and the others turned on) in your copy. |
| `bin/tg-tell`, `bin/tg-ask`, `bin/tg-reply`, `bin/tg-read` | Messages between the agents in one agent terminal (when messaging is on). |
| `dashboard/` | Dashboard and access check. Python standard library only, no build step. |
| `edge/` | The front Caddy: Dockerfile (Caddy + the DNS provider's module), compose file, Caddyfile. |
| `lib/tinyguy/` | Config, users, the root helper (`provision`), serving copies (`serve`), mail, DNS, printers. |
| `systemd/` | Unit templates (`systemd/user/`: each person's own). `install.sh` fills in user and paths. |
| `tests/` | Unit tests (`make test`). |
| `setup/base.sh` | The machine's base setup (root): packages, SSH and kernel hardening, Wi-Fi/Ethernet, updates, Docker, Tailscale, firewall. Safe to run again. |
| `setup/install-tinyguy.sh` | Run as root on a fresh Debian 13 machine: installs Tiny Guy (docs/NEW-SERVER.md). |
| `setup/new-machine.sh` | Run from a Mac: runs the installer on a machine over SSH. |
| `setup/add-wifi.sh` | Add a Wi-Fi network on a machine (hashed password, automatic rollback). |
| `setup/usb/` | The automated-install stick: `preseed.cfg`, `late.sh`, `build-usb.sh`. |
| `docs/NEW-SERVER.md` | **The checklist for a new server**, firmware settings included. |
| `docs/USERS.md` | **People on the machine**: roles, invitations, the welcome wizard, groups, the security model. |
| `docs/REPO-CONFIG.md` | How a repository says how its copies are served (`.tinyguy.toml`). |
| `docs/PRINTERS.md` | Printers and scanners on the machine's network. |

### Machine config

Each machine's settings are in **`/etc/tinyguy/config.toml`** on that machine: its domain,
dashboard name and fixed projects. The repository holds only code, so every machine runs the
same version. Projects and groups added on the dashboard are in `/etc/tinyguy/projects.d/`
and `groups.d/`. `$TINYGUY_CONFIG` (a path) overrides the file, for testing.

When the dashboard's name isn't under the dev sites' wildcard (for example dev sites at
`*.tinyguy.example.com` and the dashboard at `tinyguy.example.com`), `dev sync` writes it its
own HTTPS site block in `~/.local/state/tinyguy/dashboard.caddy`. Otherwise that file is
only a comment.

### DNS providers

> **Untested on real accounts:** only DigitalOcean is in use on real machines. The other
> providers (Cloudflare, Route 53, Hetzner, Porkbun, Namecheap, Gandi) are written from
> their API documentation and tested against recorded answers, not against real accounts,
> and stay that way until people use them. If you use one, please report what works and
> what doesn't in a [GitHub issue](https://github.com/treehousetim/tinyguy/issues).

The optional `[dns]` table in the machine's config names the domain's DNS provider. Without
it the provider is `digitalocean`.

```toml
[dns]
provider = "cloudflare"
```

The provider decides three things: the Caddy module the edge image is built with
(`install.sh` writes it to `edge/.env` as `DNS_MODULE`, and `docker compose up --build`
rebuilds the image when it differs), the `dns …` line in the certificate's `tls` blocks
(`dev sync` writes it to `~/.local/state/tinyguy/tls-dns.caddy`), and whether `dev dns` and
`dev mail setup` create records through the provider's API or print them to create by hand.

The credentials are in `/etc/edge/dns.env` (root, 600), one `NAME=value` line per variable.
Caddy reads them as environment variables, and so do `dev dns` and `dev mail setup`. On a
DigitalOcean machine without `dns.env`, `/etc/edge/do.env` is used. `install.sh` stops and
names any variable the file is missing.

| `provider` | Caddy module | Variables in `/etc/edge/dns.env` | Records |
|---|---|---|---|
| `digitalocean` | `github.com/caddy-dns/digitalocean` | `DO_AUTH_TOKEN`: API token, **domain** scope | API |
| `cloudflare` | `github.com/caddy-dns/cloudflare` | `CF_API_TOKEN`: API token with Zone:Read and DNS:Edit on the zone | API |
| `route53` | `github.com/caddy-dns/route53` | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`: an IAM key allowed to change the hosted zone's records (`AWS_REGION` optional, default `us-east-1`) | by hand |
| `hetzner` | `github.com/caddy-dns/hetzner/v2` | `HETZNER_API_TOKEN`: API token (read and write) of the Hetzner Console project that holds the zone. The module and the records client both use the Hetzner Cloud API (`api.hetzner.cloud`), so zones in the older DNS Console (`dns.hetzner.com`) don't work | API |
| `porkbun` | `github.com/caddy-dns/porkbun` | `PORKBUN_API_KEY`, `PORKBUN_API_SECRET_KEY`, with API access turned on for the domain | API |
| `namecheap` | `github.com/caddy-dns/namecheap` | `NAMECHEAP_API_KEY`, `NAMECHEAP_API_USER`, `NAMECHEAP_CLIENT_IP` (the machine's public IPv4 address, on Namecheap's API allow-list) | by hand |
| `gandi` | `github.com/caddy-dns/gandi` | `GANDI_BEARER_TOKEN`: personal access token with the domain's technical configuration | API |

"API": `dev dns --apply` and `dev mail setup` create and correct the records through the
provider's API, and the credentials can be checked before they are saved
(`sudo python3 -m tinyguy.dns check`, the installer, the System page). Porkbun's records get a
TTL of at least 600 seconds (its minimum). "By hand": `dev dns` and `dev mail setup` print
each record (name, type, value, TTL) to create in the provider's control panel,
`dev dns --apply` changes nothing, and the credentials are first tried when Caddy requests
the certificate.

**On the System page.** The System page (`/admin/system`) has a **DNS and certificates** section (admins only).
It shows the provider, which of its variables are set (names only: a saved value is never
shown again) and when the certificate expires. **Change provider or credentials** picks a
built-in provider and takes its credentials in password fields; **Check** tries them against
the domain's zone without saving them. **Save and apply** writes `[dns]` in
`/etc/tinyguy/config.toml` (only that table; the rest of the file stays as it is) and
`/etc/edge/dns.env`, keeping the previous files as `config.toml.bak` and `dns.env.bak`
(root, 600), then runs `install.sh` in the background: it rebuilds the edge web server with
the provider's Caddy module and checks the certificates. HTTPS stops for every site,
the dashboard included, for about a minute while the image is rebuilt; the page keeps
asking until the job has finished. A field left empty keeps the saved value when the
provider stays the same. **Create records** does what `dev dns --apply` does, or lists the
records to create by hand.

To switch providers: add the domain at the new provider and move the domain's nameservers
to it (at the registrar) first, and wait until the new nameservers answer for the domain;
the certificate's DNS challenge and the records go to the new provider from then on. Then
save the new provider on the System page, and **Create records**. A Caddy module that isn't
built in (below) is set by editing `[dns]` in the config file; the System page sets the
built-in providers only.

Any other provider with a Caddy DNS module: give the module and the text that follows `dns`
inside a `tls` block (the module's README shows it). Every `{env.NAME}` and `{$NAME}` in
`caddy_dns` is a variable `/etc/edge/dns.env` must set. Use `{env.NAME}` for secrets when the
module supports it: Caddy writes a `{$NAME}` value into its stored configuration
(`/var/lib/edge-caddy/config`, root only), and `{env.NAME}` keeps it out. Records are
created by hand. Give the module with an exact version (`…@v1.2.3`), so every build uses
the same code.

```toml
[dns]
provider = "manual"                         # may be left out when caddy_module is set
caddy_module = "github.com/caddy-dns/desec@v1.1.0"
caddy_dns = """desec {
  token {env.DESEC_TOKEN}
}"""
```

A one-line form, when the module has one, fits in a plain string:
`caddy_dns = "gandi {env.GANDI_BEARER_TOKEN}"`.

After changing `[dns]` by hand: `dev upgrade` (or `./install.sh`), then `dev dns`.

### On the machine but never in this repository

| Path | What |
|---|---|
| `/etc/edge/dns.env` | The DNS provider's credentials ([DNS providers](#dns-providers)), used for the DNS challenge and by `dev dns`. Mode 600, root. A DigitalOcean machine without it uses `/etc/edge/do.env` (`DO_AUTH_TOKEN=…`). |
| `/etc/edge/dns.env.bak`, `/etc/tinyguy/config.toml.bak` | The files as they were before the System page last saved a DNS change or the `[upgrade]` settings (root, 600). |
| `/var/lib/tinyguy/dns-apply.json` | The last DNS change applied from the System page: running, finished, error, the end of `install.sh`'s output (credential values replaced by `[hidden]`). |
| `/etc/edge/edge.env` | Tailnet addresses, domain, where the dashboard and terminals listen (written by `install.sh`). |
| `/etc/tinyguy/listen.env` | The dashboard's and the admin terminal's Unix sockets (written by `install.sh`). |
| `/var/lib/edge-caddy/` | Certificates and Caddy state. |
| `/etc/tinyguy/users.json` | Who may use the machine: login → account, role, status (docs/USERS.md). |
| `/etc/tinyguy/projects.d/`, `groups.d/` | Projects and groups added on the dashboard. |
| `~tinyguy/.local/state/tinyguy/copies.caddy` | Routes for people's served copies, written by the account helper. |
| `~tinyguy/.local/state/tinyguy/dashboard.caddy` | The dashboard's own site block when needed (see Machine config), generated by `dev sync`. |
| `~tinyguy/.local/state/tinyguy/tls-dns.caddy` | The `dns …` line of the DNS provider, imported in the certificate's `tls` blocks, generated by `dev sync`. |
| `/etc/tinyguy/mail.env` | Resend **sending-only** key, from address, alert addresses (root, 600). Written by `dev mail setup`; the full-access key it asks for is used once and not stored. |
| `/etc/tinyguy/config.toml` | This machine's config: domain, dashboard name, fixed projects, groups. |
| `/etc/tinyguy/workspaces/<group>/` | Hand-written files for a group's folder (its `CLAUDE.md`). |
| `edge/.env` | `EDGE_HOME=<the machine account's home>` (for the paths the edge container mounts), `DNS_MODULE` (the Caddy DNS module) and `DNS_ENV_FILE` (the credentials file). Written by `install.sh`, gitignored. |
| `~<person>/projects/<copy>/` | Each person's copies. |

## Daily use

| | |
|---|---|
| Dashboard | **`https://<dashboard_host>`** (trusted wildcard certificate; best for phones and Safari). Also `https://<machine>.<tailnet>.ts.net`, `http://tinyguy` and `http://tinyguy:8800`. Tailnet only. |
| A project | **Get my copy** on its card; **New copy** for another (a branch, say). Or **Add repository** for one that isn't on the list. |
| Agents in a copy | the agent buttons under the copy's name (**C**, **G**, **Cx**, **Gk**), or `ssh` in as yourself and `tmux attach -t claude-<copy>` |
| Its dev site | **Start** on the card (once); then `dev up\|down\|restart <copy>`, `dev sitelog <copy>` as yourself |
| Everything at a glance | `dev status` (your copies; as the machine account: everyone's served copies) |

The terminal's tmux session keeps running after you close the tab, so a long task
in Claude carries on. The same session is shared between the browser and SSH.
Claude restarts itself in the same conversation when it exits; Ctrl-C during the
pause gives a shell instead.

## Dashboard panels

- **System** (`#system`): a live display of CPU, cores, memory, network, disk I/O, temperatures (°F), processes and containers. It also shows the OS, kernel, firmware, CPU mitigations and a health strip. All of it comes from `dashboard/sysmon.py`, which needs no root.
- **Filtered view:** `?<project>=1` (e.g. `?web=1`) is the same dashboard, listing only that project (or group).
- **On a phone:** a terminal opens over the whole screen; ← (or the phone's back gesture)
  returns to the projects, and its tab stays open. While the on-screen keyboard is open, a key
  bar above it has Esc, Tab, Ctrl (for the next key, from the bar or the keyboard), the arrow
  keys, Enter, `|` `~` `/` `-`, Ctrl-C, and A− / A+ for the terminal's text size (kept in that
  browser). The keyboard button beside **Send** keeps the key bar shown with the keyboard
  closed. Dragging a finger up or down the terminal scrolls its history. A card's less used
  buttons are in its ⋯ menu.

## Agents

> **Gemini CLI and Codex CLI are untested on real accounts** until people use them. **Grok
> Build** has been installed and signed in to a real account (with `grok login
> --device-auth`); its use beyond that is untested. Claude Code is the agent Tiny Guy is
> built and tested with.

The agent buttons show each tool's mark: the Gemini logo (from Simple Icons, CC0), the OpenAI
logo for Codex (from Bootstrap Icons, MIT) and the Grok mark (from grok.com). These are
trademarks of Google, OpenAI and xAI, shown only to identify each company's tool; Tiny Guy
isn't affiliated with them.

Claude Code is always installed. An admin turns on the others in **System settings →
Agents** (or `[agents]` in `/etc/tinyguy/config.toml`, then `dev upgrade`; the installer
asks too):

| Agent | Installed | Version | Signs in with |
|---|---|---|---|
| Claude Code | in each person's home (`~/.local/bin/claude`) | its own updater | `/login` in Claude |
| Gemini CLI | for the whole machine, npm `@google/gemini-cli` | pinned in `lib/tinyguy/agents.py`, or chosen (below) | `gemini` (Sign in with Google; a link to open, a code to paste back), or `GEMINI_API_KEY` in `~/.gemini/.env` |
| Codex CLI | for the whole machine, npm `@openai/codex` | pinned, or chosen | `codex login --device-auth`, or an OpenAI API key |
| Grok Build | in each person's home (`~/.grok`), with xAI's installer | pinned, or chosen | `grok login --device-auth`, or `XAI_API_KEY` |

Saving the Agents tab installs the agents turned on and removes the ones turned off, in
the background, and the page shows its progress. People added later get them when their
account is made. `dev upgrade` installs the machine-wide ones at their versions (below).

- **Versions.** The daily check (`tinyguy-upgrade.timer`, after Tiny Guy's own release
  check) reads each turned-on agent's installed version and its newest published one, and
  keeps them in `/var/lib/tinyguy/agents-versions.json` (readable by all, no secrets).
  **Check now** on the Agents tab does the same at once. The newest published version
  comes from the place each agent's own installer reads it:

  | Agent | Newest published version | Installed version |
  |---|---|---|
  | Claude Code | `https://downloads.claude.ai/claude-code-releases/latest` (what `claude.ai/install.sh` reads) | `claude --version`, run as each person; shown per person |
  | Gemini CLI | `https://registry.npmjs.org/@google/gemini-cli/latest` | the package under `/usr/local/lib/node_modules` |
  | Codex CLI | `https://registry.npmjs.org/@openai/codex/latest` | the package under `/usr/local/lib/node_modules` |
  | Grok Build | `https://x.ai/cli/stable`, then `https://storage.googleapis.com/grok-build-public-artifacts/cli/stable` (what `x.ai/cli/install.sh` reads) | `~/.grok/bin/grok --version`, run as each person; shown per person |

- **Update.** When an agent's newest published version is newer than the installed one,
  the Agents tab shows **Update to <version>**; a version field beside it installs a
  version you type (three numbers, such as `0.73.0`, and an optional `-beta.1`). Either
  one records the version in the config, as `[agents] gemini_version = "0.73.0"` (also
  `codex_version`, `grok_version`), and starts the same background job as Save: npm
  installs Gemini CLI and Codex CLI for the whole machine (`npm install --global --prefix
  /usr/local <package>@<version>`), and Grok Build's installer runs as each person with
  that version. Claude Code has no Update button: it updates itself, for each person.
- **Which version is installed.** The newer of the two: the version pinned in
  `lib/tinyguy/agents.py` and the version recorded in `[agents]`. A later Tiny Guy
  release with an older pin leaves the machine on the version you chose; one with a newer
  pin installs its pin. A version older than the pin is refused (it wouldn't be
  installed).
- **Keep agents up to date automatically** (`[agents] auto_update`, off by default). The
  daily check then installs the newest published version of each turned-on agent that
  has a newer one, through the same job, after Tiny Guy's own upgrade step (never at the
  same time as an upgrade, a DNS change or another agents job). These updates install
  without anyone reviewing them first (SECURITY.md). What the job installed is in
  `/var/lib/tinyguy/agents-apply.json` (`installed`) and on the Agents tab.
- **The agents' own update checks.** Tiny Guy installs these agents' versions, so while
  an agent is on, its own update check is turned off for each person: written as the
  person, merged into their settings file (other settings stay), and removed again when
  the agent is turned off. A value a person set themselves is left as it is.

  | Agent | Setting | Recorded by |
  |---|---|---|
  | Gemini CLI | `general.enableAutoUpdate = false` and `general.enableAutoUpdateNotification = false` in `~/.gemini/settings.json` | `~/.gemini/tinyguy-update-settings.json` (the keys Tiny Guy set) |
  | Codex CLI | `check_for_update_on_startup = false` in `~/.codex/config.toml` | a `# tinyguy:agent-updates` line above it |
  | Grok Build | `[cli] auto_update = false` in `~/.grok/config.toml` | a `# tinyguy:agent-updates` line above it (and above `[cli]` when Tiny Guy added the table) |
  | Claude Code | not changed: it updates itself | |

  A settings file that isn't valid JSON or TOML (Gemini CLI's `settings.json` with
  comments, for example), or is a link, is left as it is; the job's output says so.
- **Switching agents.** Under each copy's (and group's) name is a small button per
  turned-on agent, Claude first: **C** Claude Code, **G** Gemini CLI, **Cx** Codex CLI,
  **Gk** Grok Build (letters, not the makers' logos). Each opens the copy's agent
  terminal, one tmux session, `claude-<copy>` with a window per agent, on that agent's
  window, and becomes the agent remembered for that copy in that browser. A dimmed button
  with a dot is an agent you aren't signed in to; it opens that agent's sign-in instead.
  The row of tabs above the terminal (Claude, then each turned-on agent) switches between
  them; an agent's window starts the first time it is chosen and keeps running.
- **Signing in.** The profile menu's **Agents** lists each turned-on agent as signed in
  or not. **Sign in** opens that agent's sign-in command in a window of your home
  folder's terminal (My terminal), so it doesn't need a copy. Each agent runs as you,
  with the copy's environment and tokens, the same as Claude.
- **Messaging between agents** (off by default; **System settings → Agents**). The
  agents in one agent terminal can type into each other's windows. Each message carries
  the command that answers it:
  - `tg-ask <agent> [--wait SECONDS] <question>` types
    `[from <me>, ask <id>: answer with  tg-reply <id> '<answer>'  (or  tg-reply <id> -  with the answer on stdin)] <question>`
    and Enter into that agent's window, then waits for the answer and prints it after a
    line `[answer from <agent>]`. It waits 600 seconds unless `--wait` says otherwise (at
    most 1800). With no answer in time, or when interrupted (Ctrl-C), it says so and exits with status 3;
    a later answer is typed into the asker's window as
    `[late answer from <agent> to ask <id>] <answer>` (one line, at most 2000 characters).
  - `tg-reply <id> <answer>` (or `tg-reply <id> -` with the answer on stdin, up to 64 KB)
    answers an ask. Only the agent that was asked, in the same terminal, can answer it.
  - `tg-tell <agent> <message>` types
    `[from <me>: to answer, run  tg-tell <me> '<answer>'] <message>` and returns at once;
    for messages that need no answer. An answer, if any, arrives as a new message.
  - `tg-read <agent> [lines]` prints the end of an agent's window.

  `<me>` is the sending agent's window name. Each turned-on agent gets `/ask` and `/tell`
  commands and a skill that describes this (below), in your home folder. Pending asks are
  kept in `$XDG_RUNTIME_DIR/tinyguy-asks/` (or `/tmp/tinyguy-tell-<uid>/tinyguy-asks/`;
  folder 700, files 600) and removed when answered, or after a day. Messages stay inside
  one person's agent terminal, and you see each one. At most one message every 3 seconds
  and 10 a minute per terminal (an answer from tg-reply waits for its turn); the switch
  in the tab row pauses messaging there. While messaging is off, these commands refuse to
  run, and the files below are removed.

  | Agent | `/ask` | `/tell` | Skill |
  |---|---|---|---|
  | Claude Code | `/ask <agent> <question>` (`~/.claude/commands/ask.md`) | `/tell <agent> <message>` (`~/.claude/commands/tell.md`) | `~/.claude/skills/tinyguy-messaging/` |
  | Codex CLI | `/prompts:ask <agent> <question>` (`~/.codex/prompts/ask.md`) | `/prompts:tell <agent> <message>` (`~/.codex/prompts/tell.md`) | `~/.agents/skills/tinyguy-messaging/` (`$tinyguy-messaging`) |
  | Gemini CLI | `/ask <agent> <question>` (`~/.gemini/commands/ask.toml`) | `/tell <agent> <message>` (`~/.gemini/commands/tell.toml`) | `~/.agents/skills/tinyguy-messaging/` |
  | Grok Build | `/ask <agent> <question>` (`~/.grok/skills/ask/`) | `/tell <agent> <message>` (`~/.grok/skills/tell/`) | `~/.agents/skills/tinyguy-messaging/` |

  Each of these files carries the line `tinyguy:messaging`; only files with it are
  changed or removed, so an `/ask` or `/tell` of your own stays as it is. Nothing is
  written into a repository.
- **Remote Control is Claude's only.** The card's Remote Control switch restarts only the
  Claude window; the other agents keep running.

### Groups: several projects, one Claude

When two repositories belong to one product (for example a web app and its API), drag
one's card onto the other's on the dashboard: a **group** (docs/USERS.md#groups). Each
person's `~/projects/<group>/` holds their copies of its members, with one Claude
working on all of them and links to hand-written files in
`/etc/tinyguy/workspaces/<name>/` (a `CLAUDE.md` that says how the repositories fit
together, e.g. `/etc/tinyguy/workspaces/shop/CLAUDE.md`). A config file can also define
fixed ones as `[[workspace]]` (name, label, projects).

## Security model

- **Tailnet only.**
  - Caddy binds only to the machine's tailnet IPv4/IPv6 addresses.
  - ufw admits only `tailscale0`.
  - Every site also refuses any client outside Tailscale's address ranges
    (`100.64.0.0/10` and `fd7a:115c:a1e0::/48`).
  - A copy's containers publish only on `127.0.0.1` (its own ports; docs/REPO-CONFIG.md).
    Docker-published ports bypass ufw.
- **Identity check.** Every dashboard and terminal request goes through
  Caddy `forward_auth` to `/auth`, which asks `tailscaled` who owns the connecting
  address (`tailscale whois`), then looks the login up in the user list
  (docs/USERS.md). Anyone else on the tailnet gets a 403 that names their login.
- **No cross-site use of the terminal.** A request carrying an `Origin` header must
  come from the dashboard's own host. ttyd also runs with `-O`. Together these
  stop a page on another site from opening the terminal's WebSocket.
- **No DNS rebinding.** Port 8800 answers only to `tinyguy`, the MagicDNS name and
  the tailnet IPs.
- **Each terminal is a full shell** as that person's own account (no sudo for
  members); the Admin terminal is the machine account, with sudo. See docs/USERS.md
  for the rest (Unix sockets only, identity headers only from `/auth`).
- **No secrets in git.** Tokens live in `/etc/edge/*.env`, mode 600, root-owned.
  `.gitignore` excludes `*.env` and key files, so they are not committed by mistake.

## Development

```sh
make test        # unit tests
make check       # config validation + shell syntax + tests
make dashboard   # run the dashboard on 127.0.0.1:18801 (loopback TCP, for development only)
```

### Versions and releases

Releases are git tags on `main`, numbered one step per release from zero: `v0.1.0`,
`v0.2.0`, … `v0.99.0`, then `v1.0.0` (the 100th release). A release with only fixes moves
the last number (`v0.4.0` -> `v0.4.1`). When a release needs something done by hand on a
machine, its release notes say so at the top. The foot of the ☰ menu and `dev version`
show what a machine runs:

| Shown | Means |
|---|---|
| `v0.4.0` | exactly the v0.4.0 release |
| `v0.4.0+3` | three commits after v0.4.0 (not released yet) |
| `…-modified` | files changed on that machine (not from git) |
| `unreleased` | no release tag yet |

To release: on `main`, with CI green,

```sh
git tag -a v0.4.0 -m "v0.4.0"
git push origin v0.4.0
gh release create v0.4.0 --generate-notes
```

Then `dev upgrade` on each machine.
