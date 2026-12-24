# Tiny Guy

Tiny Guy sets up a small Debian machine as a development machine that several people
share over Tailscale. Each person signs in with their Tailscale login, works in their own
Linux account, and gets their own copies of the team's GitHub repositories, a coding-agent
terminal for each copy (Claude Code, Codex CLI, Grok Build or agy, as the admin turns them
on), and an HTTPS dev site for each copy. A web dashboard with terminals
shows all of it and works on a phone. Every Tiny Guy provides:

- **People sign in with their Tailscale login** and each works in **their own Linux
  account**, with their own GitHub token and their own agent subscriptions (docs/USERS.md). The
  **machine account** (`tinyguy`, `admin_account` in the config) runs the dashboard;
  admins get a shell as it for managing the machine.
- **Each person has their own list** of copies: repositories from the machine's
  **catalog** (admins keep it: Settings → Catalog) or from their own GitHub. Each copy is
  `~/projects/<copy>` in their account, any number per repository (one per branch, say).
- **Coding agents per copy**, each in its own window of the copy's terminal: Claude Code
  (on unless an admin turns it off), Codex CLI, Grok Build and agy (Antigravity CLI)
  (Agents, below). None is required. With Claude Code, **Remote Control**: the same
  conversation in the dashboard's terminal, the Claude app and claude.ai/code.
  Copies worked on together can share one agent terminal as a **group**
  (docs/USERS.md#groups).
- **An HTTPS dev site per copy**, at `https://<copy>-<person>.<domain>`, served the way the
  repository says (its `.tinyguy.toml`, or worked out from it: docs/REPO-CONFIG.md). One
  wildcard certificate covers them, and only the tailnet can reach them.
- **A dashboard with web terminals** at `https://<dashboard_host>` (also `http://tinyguy`
  and `:8800`): your copies, their sites and agents, **Agents** in the browser.
  It has an on-screen key bar for phones.
- **SSH as your own account**, with the keys you add on Settings → Personal (keys only, no
  passwords), once an admin turns it on (docs/USERS.md#ssh).
- **An API and an MCP server** for scripts and coding agents on tailnet devices: your copies,
  branches, sites, checks, errors and agents, with a personal API token (docs/API.md).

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
  token for the repositories they work on, or an admin adds a shared token, which a
  person's copies use for the repositories it covers when they have no token of their own
  for them (docs/USERS.md, "Shared GitHub tokens").
Optional:

- **Coding agents.** Claude Code (on by default), Codex CLI, Grok Build, agy: each person
  signs in with their own account for each one turned on.

- **Doppler**, for repositories that keep their development settings there (each person
  adds their own token).
- **Resend**, for email from the machine: alerts to the admins and invitations
  (`dev mail setup`; it puts the sending domain's records in DNS through the provider's
  API for DigitalOcean, Cloudflare, Hetzner, Porkbun and Gandi, and prints them to create by
  hand for the others).
- **A network printer or scanner** that supports AirPrint / IPP Everywhere or eSCL
  (docs/PRINTERS.md).

## Set up a machine

**With a USB stick:** each [release](https://github.com/treehousetim/tinyguy/releases/latest)
has an image, `tinyguy-<version>-usb-amd64.iso`, that installs Debian and then Tiny Guy on a
PC. It erases the PC's disk, and asks first. [docs/NEW-SERVER.md](docs/NEW-SERVER.md) goes
through it step by step.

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
again when the provider refuses them (3 tries). It also asks which coding agents to install
(Claude Code, Codex CLI, Grok Build, agy (Antigravity CLI); none is required;
[Agents](#agents)) and, with more than one, whether they may send each other messages,
which requests the messaging plugin ([Plugins](#plugins)) (`--agents claude,codex,grok,agy`
or `--agents none`, and `--agent-messaging`, answer in advance; `--yes` means Claude Code
only, and no messaging). Then it:

1. creates the machine account (`tinyguy`) and clones this repository into
   `/home/tinyguy/tinyguy`, at the newest release;
2. writes `/etc/tinyguy/config.toml` (every key: `config/TEMPLATE.toml.example`) and
   `/etc/edge/dns.env` (root, 600);
3. installs the packages (Docker, Tailscale, GitHub CLI, Node) and sets up SSH
   and kernel hardening and automatic security updates;
4. prints the Tailscale login link and waits until you approve the machine, then turns the
   firewall on (only the tailnet gets in);
5. creates the DNS records: a wildcard `*.<domain>` and the dashboard's name, at the
   tailnet addresses (for a provider without a records client it prints the records to
   create). A name that points somewhere else is changed only after you say so;
6. installs the dashboard, the web terminals, the account helper and the edge web server
   with its HTTPS certificate.

`--help` lists options to answer the questions in advance. From a Mac,
`setup/new-machine.sh <address>` runs the same installer over SSH. docs/NEW-SERVER.md is
the full checklist: firmware settings, the USB stick and every step after it.

Then (the dashboard's front page lists what is left, for admins):

- In the Tailscale admin console, turn off key expiry for the machine.
- Open `https://<dashboard_host>` from a device on the tailnet. While no admin is listed,
  only the machine's Tailscale owner gets in. Invite yourself as an admin (the Users page,
  or `dev users invite <your login> --admin`) and follow the welcome wizard: your account,
  git, GitHub token, and Claude when it is on.

**Updating a machine:** admins see a banner on the dashboard when a newer release is
available, with its notes and an **Upgrade** button; or `dev upgrade` as the machine
account (`--check` to preview). An upgrade runs the release's migrations, `setup/base.sh`
and `install.sh`, and goes back to the previous version if a step fails. With
`[upgrade] auto = true` in the config, the daily check installs new releases itself;
`channel = "main"` follows the main branch instead of releases.

**The Settings page** (`/settings`, the ☰ menu at the top left → **Settings**, or the profile
menu → **Settings**) has a menu in two groups, each entry a page with its own address; on a
phone the menu comes first and each page has a link back to it. **Personal** is for everyone:
Git and Claude, GitHub (tokens), Secrets (Doppler tokens and the values repositories ask for),
SSH keys and API tokens, and MCP. Members see only that. Admins also see **Machine**
(`/admin/system#<page>` goes to `/settings#<page>`); an entry says when something is waiting
there, such as a newer release:
- **Overview**: the domain for dev sites, the dashboard's name, the machine's tailnet name,
  the Tiny Guy version and the config file. They are read here, not edited: to change the
  domain or the dashboard's name, edit `/etc/tinyguy/config.toml`, run `dev upgrade`, then
  create the DNS records (`dev dns --apply`, or **Create records**).
- **Catalog**: the repositories anyone can add, their groups, and seed files.
- **Memory and disk**: memory per person, USB drives and the home drive, cleanup.
- **Updates and restarts**: Debian's pending updates, the kernel, Reboot now and automatic
  restarts.
- **DNS and certificates** ([below](#dns-providers)).
- **Tiny Guy upgrades**: this machine's version, the newest release and when it was last checked
  (the page checks when it is opened, then every 30 seconds while it is shown and the page is
  visible); **Upgrade to vX.Y.Z** when a newer release is available; the `[upgrade]`
  settings (**Install new releases automatically** is `auto`, **Follow** is `channel`),
  saved to the config file with the previous file kept as `config.toml.bak` (root, 600);
  the last upgrade: when it finished, and on failure its error and output; and the release
  notes of the last three versions installed on this machine.
- **Email**: whether alert mail is set up, the sending address and the recipients (never
  the key), and **Send a test**. Setting it up stays in the terminal: `dev mail setup`.
- **SSH logins**: whether people can log in over SSH, and their keys.
- **Agents**: which coding agents are on, their versions, and the machine prefix of Remote
  Control names.
- **Plugins** ([docs/PLUGINS.md](docs/PLUGINS.md)).

**Email:** `dev mail setup` once per machine (needs `mail_domain` in its config): alerts
to the admins when a service fails, a disk or the certificate is in trouble, or an update
fails; invitations from the Users page. `dev mail status`, `dev mail test`. See
`lib/tinyguy/mail.py`.

## Layout

| Path | What |
|---|---|
| `config/TEMPLATE.toml.example` | The starting point for a machine's config, `/etc/tinyguy/config.toml`. |
| `bin/dev` | The terminal command: your copies' sites as yourself; upgrades, people, mail, DNS, printers as the machine account. |
| `bin/tg-run` | Runs heavy commands (tests, builds) one at a time in each account, with a memory and a time limit ([docs/USERS.md](docs/USERS.md#heavy-commands-tg-run)). |
| `bin/claude-term`, `bin/claude-shell`, `bin/agent-window` | What the web terminals run: tmux, with a window per coding agent (Claude and the others turned on) in your copy. |
| `dashboard/` | Dashboard and access check. Python standard library only, no build step. |
| `edge/` | The front Caddy: Dockerfile (Caddy + the DNS provider's module), compose file, Caddyfile. |
| `lib/tinyguy/` | Config, users, the root helper (`provision`), serving copies (`serve`), mail, DNS, printers, plugins (`plugins`, `pluginstore`, `pluginapply`, `pluginjob`; `pluginapi` for plugins' own code). |
| `systemd/` | Unit templates (`systemd/user/`: each person's own). `install.sh` fills in user and paths. |
| `tests/` | Unit tests (`make test`). |
| `setup/base.sh` | The machine's base setup (root): packages, SSH and kernel hardening, Wi-Fi/Ethernet, updates, Docker, Tailscale, firewall. Safe to run again. |
| `setup/install-tinyguy.sh` | Run as root on a fresh Debian 13 machine: installs Tiny Guy (docs/NEW-SERVER.md). |
| `setup/new-machine.sh` | Run from a Mac: runs the installer on a machine over SSH. |
| `setup/add-wifi.sh` | Add a Wi-Fi network on a machine (hashed password, automatic rollback). |
| `setup/usb/` | The automated-install stick: `preseed.cfg`, `late.sh`, `build-usb.sh`. |
| `docs/NEW-SERVER.md` | **The checklist for a new server**, firmware settings included. |
| `docs/USERS.md` | **People on the machine**: roles, invitations, the welcome wizard, groups, the security model. |
| `docs/REPO-CONFIG.md` | How a repository says how its copies are served (`.tinyguy.toml`): the specification, which Tiny Guy implements. |
| `spec/` | The same specification as files a program can check: `schema.json` (JSON Schema) and `examples/` with their expected results. |
| `docs/PRINTERS.md` | Printers and scanners on the machine's network. |

### Machine config

Each machine's settings are in **`/etc/tinyguy/config.toml`** on that machine: its domain,
dashboard name and the rest below. The repository holds only code, so every machine runs the
same version. Repositories aren't in it: admins add them to the catalog (Settings → Catalog,
kept in `/etc/tinyguy/catalog.d/`), and each person's list is in
`/var/lib/tinyguy/lists/<account>.json`. `$TINYGUY_CONFIG` (a path) overrides the file, for
testing. `[remote_control]` has one key, `prefix`: the machine prefix of Remote Control
session names (empty or left out: the default, the dashboard address without a leading
`tinyguy` label and its suffix). Settings → Agents writes it.

`[limits]` sets how much memory each person's processes may use together: everything in
their account (terminal, coding agents, sites, their rootless Docker's containers) runs in
one systemd slice, `user-<uid>.slice`. Settings → Machine → Memory per person writes it.

| Key | Default | Effect |
|---|---|---|
| `memory_high` | `"50%"` | Past it, that person's processes are slowed while the kernel reclaims their memory (`MemoryHigh`). |
| `memory_max` | `"65%"` | At it, the kernel stops processes of that person only (`MemoryMax`). |
| `memory_swap_max` | `"25%"` | The most swap that person's processes may use (`MemorySwapMax`). |

Each value is a percentage of the machine's memory from 10% to 95%, or a size of at least
512M and no more than the machine's memory (`"8G"`, `"1.5G"`, `"512M"`; K, M, G and T are
powers of 1024). An empty value or a missing key is the default. `memory_high` may not be
above `memory_max`. The account helper writes the limits in bytes to
`/etc/systemd/system/user-<uid>.slice.d/50-tinyguy-limits.conf` for each person with an
account (never root or the machine account) and applies them to the running slice with
`systemctl set-property --runtime`, so nobody has to log out. Their web terminal
(`tinyguy-term@<account>.service`) gets
`/etc/systemd/system/tinyguy-term@<account>.service.d/50-tinyguy-limits.conf`, which puts
it in the slice, and their clone and check jobs start in it. The helper writes these files
when a person is welcomed, removes them when they are revoked, and writes everyone's when
the setting is saved and each time the helper starts (after every install and upgrade). A
running terminal whose file is written is restarted; a tmux server it started before stays
outside the limits until it exits or the machine restarts. A size above the machine's
memory is lowered to it, and `memory_high` to `memory_max` when it is above it.

An account can get stuck at `memory_high`: a program keeps asking for memory, the person's
swap is full, and everything in the account waits for memory while use stays under
`memory_max`, so the kernel stops nothing. The helper looks at each person's slice every 15
seconds. When use has been within 5% of `memory_high` and everything in the slice has been
waiting for memory at least 80% of the time (`memory.pressure`, full, 60 seconds) for 2
minutes, it stops the program that holds the most memory: SIGTERM, then SIGKILL after 10
seconds. It never stops a coding agent, a shell, tmux, the web terminal, the Docker daemon
or a database server (MySQL, MariaDB, PostgreSQL, MongoDB), and it stops nothing that holds less than a tenth of `memory_high`. The person's
dashboard says what was stopped, in which project folder and how much memory it used, for a
day or until they close the notice. `journalctl -t tinyguy-users` has it as
`memory_stopped`, or `memory_stuck` when nothing could be stopped.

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
(`sudo python3 -m tinyguy.dns check`, the installer, the Settings page). Porkbun's records get a
TTL of at least 600 seconds (its minimum). "By hand": `dev dns` and `dev mail setup` print
each record (name, type, value, TTL) to create in the provider's control panel,
`dev dns --apply` changes nothing, and the credentials are first tried when Caddy requests
the certificate.

**On the Settings page.** The Settings page (`/settings#dns`) has a **DNS and certificates** page (admins only).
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
save the new provider on the Settings page, and **Create records**. A Caddy module that isn't
built in (below) is set by editing `[dns]` in the config file; the Settings page sets the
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
| `/etc/edge/dns.env.bak`, `/etc/tinyguy/config.toml.bak` | The files as they were before the Settings page last saved a DNS change or the `[upgrade]` settings (root, 600). |
| `/var/lib/tinyguy/dns-apply.json` | The last DNS change applied from the Settings page: running, finished, error, the end of `install.sh`'s output (credential values replaced by `[hidden]`). |
| `/etc/edge/edge.env` | Tailnet addresses, domain, where the dashboard and terminals listen (written by `install.sh`). |
| `/etc/tinyguy/listen.env` | The dashboard's and the admin terminal's Unix sockets (written by `install.sh`). |
| `/var/lib/edge-caddy/` | Certificates and Caddy state. |
| `/etc/tinyguy/users.json` | Who may use the machine: login → account, role, status (docs/USERS.md). |
| `/etc/tinyguy/github/` | Shared GitHub tokens: `tokens/<id>` (root:dev, 640: every account reads them) and `shared.json` (name, owner, GitHub account, repositories, expiry; root, 600). Written by the account helper only. |
| `/etc/tinyguy/catalog.d/`, `catalog-groups.d/` | The catalog: the repositories anyone here can add to their list, one file each (a removed one stays, marked removed). Written by the account helper only. |
| `/var/lib/tinyguy/lists/<account>.json` | Each person's list: their copies and groups (root:<their group>, 640: they read it, other accounts don't). Written by the account helper only. |
| `/etc/tinyguy/projects.d/`, `groups.d/` | Earlier releases' shared list, read once into the catalog and people's lists (migration 0003); kept as it was. |
| `~tinyguy/.local/state/tinyguy/copies.caddy` | Routes for people's served copies, written by the account helper. |
| `~tinyguy/.local/state/tinyguy/dashboard.caddy` | The dashboard's own site block when needed (see Machine config), generated by `dev sync`. |
| `~tinyguy/.local/state/tinyguy/tls-dns.caddy` | The `dns …` line of the DNS provider, imported in the certificate's `tls` blocks, generated by `dev sync`. |
| `/etc/tinyguy/mail.env` | Resend **sending-only** key, from address, alert addresses (root, 600). Written by `dev mail setup`; the full-access key it asks for is used once and not stored. |
| `/etc/tinyguy/config.toml` | This machine's config: domain, dashboard name, DNS, agents, plugins, upgrades, restarts. |
| `/etc/tinyguy/workspaces/<group>/` | Hand-written files for a group's folder (its `CLAUDE.md`). |
| `edge/.env` | `EDGE_HOME=<the machine account's home>` (for the paths the edge container mounts), `DNS_MODULE` (the Caddy DNS module) and `DNS_ENV_FILE` (the credentials file). Written by `install.sh`, gitignored. |
| `~<person>/projects/<copy>/` | Each person's copies. |

## Daily use

| | |
|---|---|
| Dashboard | **`https://<dashboard_host>`** (trusted wildcard certificate; best for phones and Safari). Also `https://<machine>.<tailnet>.ts.net`, `http://tinyguy` and `http://tinyguy:8800`. Tailnet only. |
| A copy | **Add project** puts one on your list (from the catalog, From GitHub, or a New repository made in your GitHub account) and clones it; **New copy** on a repository's card adds another (a branch, say); **Get my copy** clones one that isn't cloned yet. An admin can put one on people's lists with **Give to…** (Settings → Catalog), on a repository or a catalog group. |
| Agents in a copy | the agent buttons under the copy's name (**C**, **G**, **Cx**, **Gk**), or `ssh` in as yourself and `tmux attach -t claude-<copy>` |
| Its dev site | **Start site** on the card (once); then `dev up\|down\|restart <copy>`, `dev sitelog <copy>` as yourself |
| Everything at a glance | `dev status` (your copies; as the machine account: everyone's served copies) |

The terminal's tmux session keeps running after you close the tab, so a long task
in Claude carries on. The same session is shared between the browser and SSH.
Claude restarts itself in the same conversation when it exits; Ctrl-C during the
pause gives a shell instead.

## Updates and reboots

Debian's security updates install by themselves every day (unattended-upgrades). The other
updates, from Debian and from the other apt sources (Docker, Tailscale, NodeSource, GitHub),
install when an admin clicks **Install updates…**: beside the machine monitor's updates chip,
or in Settings → Updates and restarts under Pending updates. The dialog lists the packages (the security
ones marked) and what installing them restarts, then runs `apt-get update` and
`apt-get upgrade` (keeping changed config files, 30 minutes at most) as its own systemd unit
(`tinyguy-apt-upgrade`), so it finishes when Tailscale, the dashboard or the account helper
restarts during it. While it runs, the dialog shows its output; after, the result, and the
packages Debian names when it asks for a restart. It doesn't start while a Tiny Guy upgrade
runs, and a Tiny Guy upgrade doesn't start while it runs. Each run is in the audit log.

- A Docker package (`docker-*`, `containerd.io`) restarts the system Docker: sites are
  unavailable for a few seconds. People's own Docker keeps running.
- `tailscale` restarts Tailscale: the tailnet reconnects for a few seconds, and the dashboard
  reconnects by itself.
- A kernel (`linux-image-*`) is used only after a restart.

Tiny Guy restarts the machine in two ways, both admins only:

- **Reboot now**: Settings → Updates and restarts → **Reboot now…**, or **Reboot…** beside the
  machine monitor's "reboot needed" chip. The dialog shows the kernel the machine will
  start, any check that stops it, and who is working (an attached terminal, or the dashboard
  open in the last 5 minutes). The machine restarts one minute later; every dashboard shows
  the time meanwhile, and an admin can cancel it until then.
- **On a schedule** (`[reboot]` in the config; Settings → Machine → Automatic
  restarts): `auto = true`, `day = "any"` (or `"mon"` … `"sun"`), `time = "04:00"` (24-hour,
  the machine's time zone) unless set. At that time, the machine restarts when Debian says a
  restart is needed (`/run/reboot-required`) and a kernel newer than the running one is
  installed. Every dashboard says so from three hours before. **Cancel the restart on
  <date>** skips that one night.

Each restart is safe to leave unattended:

1. **Checks first.** GRUB is set up as below and can write its environment file (a plain
   ext2/3/4 or FAT `/boot`, not LVM, RAID, btrfs or ZFS); the new kernel's `vmlinuz` and
   `initrd.img` are in `/boot` and have a menu entry; `/boot` has room for another initramfs;
   with Secure Boot on, the kernel image is signed (`sbverify --list`, or a package from
   Debian's `linux-signed-*`); no Tiny Guy upgrade is running. A failed check: no restart,
   and the reasons are shown and recorded.
2. **The new kernel is tried once.** GRUB starts its saved entry; Tiny Guy sets that to the
   running kernel and sets the new one for the next start only (`grub-reboot`). A kernel
   that panics restarts after 10 seconds (`kernel.panic = 10`, and `panic=10` on the kernel
   command line for a panic early in a start); a machine that hangs is restarted by the
   hardware watchdog (systemd's `RuntimeWatchdogSec=30s`), when the machine has one. Either
   way the next start uses the saved entry: the previous kernel.
3. **The check after the restart** (`tinyguy-boot-check.service`) waits up to 10 minutes for
   a Tailscale address, the dashboard, the account helper and the edge web server (which
   runs in Docker, so a kernel that breaks Docker shows here). When they are all back, the
   new kernel becomes the saved entry (kept). When one isn't, the machine restarts once
   more, into the previous kernel (reverted), and stays there. Sites that were running
   before the restart and aren't running again are named in the result and the email; a
   site can fail for its own reasons, so it isn't a reason to go back. The schedule doesn't
   try a kernel again after going back from it (Reboot now can); a newer kernel is tried
   when it arrives.
4. **The record.** Settings → Updates and restarts shows the running and the waiting kernel,
   whether a restart is needed, the watchdog and panic settings, the result of the recent
   restarts (kept or reverted, why, when, who), and the schedule. Each restart, refusal,
   result, cancel and settings change is in the audit log (`journalctl -t tinyguy-users`).
   The admins get an email before and after each restart, when mail is set up.

People's sites and Remote Control are their own systemd services (enabled, with lingering
on), and the edge web server restarts with Docker, so they come back by themselves.

`setup/base.sh` (every install and `dev upgrade`) sets this up: `/etc/default/grub.d/99-tinyguy.cfg`
(`GRUB_DEFAULT=saved`, `GRUB_SAVEDEFAULT=false`, `panic=10`) and `update-grub`, the saved
entry set to the running kernel when none is, `/etc/sysctl.d/90-tinyguy-panic.conf`,
`/etc/systemd/system.conf.d/50-tinyguy-watchdog.conf` when `/dev/watchdog0` exists, and the
units (`tinyguy-boot-check.service`, `tinyguy-reboot.service` and `.timer`). A machine that
doesn't start with GRUB gets a note, and its restarts are refused. The state is in
`/var/lib/tinyguy/reboot.json` (root, 600). `python3 -m tinyguy.reboot scheduled --dry-run`
(and `boot-check --dry-run`), with `PYTHONPATH=lib`, print what the timer's service (or the
check) would do, changing nothing.

If a machine doesn't come back at all, it needs a person at the keyboard: the GRUB menu's
**Advanced options** lists every installed kernel (choose the previous one), and root's
password is in the password manager (docs/NEW-SERVER.md).

## USB drives and the home drive

A USB drive plugged in to the machine shows in Settings → Machine → USB drives (admins), with
what it holds and a map of its partitions. An admin can erase a drive, partition it (GPT;
ext4, exFAT or FAT32) and format one partition. An admin can also make one drive the
**home drive** and pick whose home folders live on it; everyone else, and the machine account, stay on the internal disk. Copying runs
while people work (`tinyguy-home-move`), and the next restart finishes the move with the
machine up: the home folders being moved are held (`tinyguy-home-hold`), then each copy is
synchronized and compared with the original (`tinyguy-home-finish`), and one that is the same
takes its place. The page shows the progress. The System panel has a meter for each mounted disk. The original stays on the internal disk, under the mount, unless the admin
has it deleted: with the move, or later. The same page moves people back onto the internal disk, the same way. Details: [docs/USERS.md](docs/USERS.md#usb-drives-and-the-home-drive).

## Dashboard panels

- **System** (`#system`): a live display of CPU, cores, memory, network, disk I/O, temperatures (°F), processes and containers. It also shows the OS, kernel, firmware, CPU mitigations and a health strip. All of it comes from `internal/sysmon`, which needs no root. The Utilization card's rings open a full-screen view with tabs for CPU, memory and disk: CPU, the machine's CPU by owner (each person, Docker container and system service) and the 20 busiest processes; memory, the machine's memory by owner and the 20 largest processes, both read again every 2 seconds while shown; disk, the file system's used and free space, a treemap of the largest folders, and the 20 largest folders and files in your home folder (admins: the whole root file system, read through the account helper and kept for ten minutes).
- **Filtered view:** `?<project>=1` (e.g. `?web=1`) is the same dashboard, listing only that project (or group).
- **On a phone:** a terminal opens over the whole screen; ← (or the phone's back gesture)
  returns to the projects, and its tab stays open. While the on-screen keyboard is open, a key
  bar above it has Esc, Tab, Ctrl (for the next key, from the bar or the keyboard), the arrow
  keys, Enter, `|` `~` `/` `-`, Ctrl-C, and A− / A+ for the terminal's text size (kept in that
  browser). The keyboard button beside **Send** keeps the key bar shown with the keyboard
  closed. Dragging a finger up or down the terminal scrolls its history. Everything a
  card has no button for is in its ⋯ menu.

## Agents

> **Codex CLI is untested on real accounts** until people use it. Claude Code, Grok Build and
> agy (Antigravity CLI) are used with real accounts.

> **Gemini CLI isn't one of Tiny Guy's agents.** Since June 18, 2026 it doesn't serve
> personal Google accounts (Google AI Pro and Ultra, and the no-cost Gemini Code Assist for
> individuals); Google's tool for them is Antigravity CLI ([An important update:
> Transitioning Gemini CLI to Antigravity CLI](https://developers.googleblog.com/an-important-update-transitioning-gemini-cli-to-antigravity-cli/)).
> On a machine that had Gemini CLI on, the upgrade to 0.18.2 turns agy on in its place:
> - This release reads `[agents] gemini = true` as agy turned on, and ignores
>   `gemini_version`; `gemini` together with `agy` is an error. The Agents tab and
>   `render check` say when the config still uses the old name.
> - Migration 0002 doesn't change `/etc/tinyguy/config.toml`, so that an upgrade that fails
>   later rolls back to a release that still loads it. It uninstalls the npm package
>   `@google/gemini-cli` (setup/base.sh removes it too, whenever it is there), removes only
>   what Tiny Guy wrote under each person's `~/.gemini` (the update settings,
>   `~/.gemini/tinyguy-update-settings.json` and the keys it lists in
>   `~/.gemini/settings.json`, and the plugins' files in `~/.gemini/commands`), and asks for
>   the agents job, which setup/base.sh starts at the end of the upgrade to install agy for
>   each person.
> - install.sh's last step, after every other step has worked, renames the keys:
>   `gemini` becomes `agy` and `gemini_version` goes, under the config lock, with the
>   previous file kept as `/etc/tinyguy/config.toml.bak`
>   (`python3 -m tinyguy.config migrate-agents`; run again, it changes nothing). Saving the
>   Agents tab writes the new names too.
>
> Each person's own Gemini CLI data stays in their `~/.gemini` (its sign-in
> `oauth_creds.json`, `settings.json`, `GEMINI.md`, history), for them to keep or delete. Antigravity CLI reads
> `~/.gemini/GEMINI.md` too, and `agy plugin import gemini` brings Gemini CLI's extensions
> over as Antigravity plugins.

The agent buttons show each tool's mark: the OpenAI logo for Codex (from Bootstrap Icons,
MIT), the Grok mark (from grok.com) and the Antigravity mark (the arch from
antigravity.google's icon, `https://antigravity.google/favicon.svg`, in one color: Simple
Icons and Bootstrap Icons have no Antigravity logo, and Google publishes no openly licensed
one). These are trademarks of OpenAI, xAI and Google, shown only to identify each company's
tool; Tiny Guy isn't affiliated with them.

No coding agent is required. Claude Code is on unless an admin turns it off; the others are
off until an admin turns them on. Both are in **Settings → Agents** (or `[agents]`
in `/etc/tinyguy/config.toml`: `claude = false`, `codex = true`, ..., then `dev upgrade`;
the installer asks too). An agent turned off is removed from each person's home folder
(its programs; their settings and conversations stay). Turning Claude Code off also turns
Remote Control off for every copy. With no agent on, a copy's card has its plain terminal
only.

| Agent | Installed | Version | Signs in with |
|---|---|---|---|
| Claude Code | in each person's home (`~/.local/bin/claude`) | its own updater | `/login` in Claude |
| Codex CLI | for the whole machine, npm `@openai/codex` | pinned in `lib/tinyguy/agents.py`, or chosen (below) | `codex login --device-auth`, or an OpenAI API key |
| Grok Build | in each person's home (`~/.grok`), with xAI's installer | pinned, or chosen | `grok login --device-auth`, or `XAI_API_KEY` |
| agy (Antigravity CLI) | in each person's home (`~/.local/bin/agy`), with Google's installer (`curl -fsSL https://antigravity.google/cli/install.sh \| bash`) | the newest published: the installer takes no version; the pin is the lowest accepted | `agy`: choose Google OAuth, open the link it prints, paste the code the page shows back |

Antigravity CLI keeps its settings, conversations and sign-in in `~/.gemini/antigravity-cli/`
and `~/.gemini/config/`. Its windows (and its sign-in window) get
`AGY_CLI_FORCE_FILE_TOKEN_STORAGE=true`, so the sign-in is the file
`~/.gemini/antigravity-cli/antigravity-oauth-token` rather than a desktop keyring a
server doesn't have, and the profile menu's Agents list can tell that a person is signed in.
A Gemini API key (`modelProvider = "gemini"` in `~/.gemini/antigravity-cli/settings.json` and
`GEMINI_API_KEY` in the environment) works too, but Tiny Guy doesn't detect it: the Agents
list shows such a person as not signed in. Its global instructions are `~/.gemini/AGENTS.md`
(it also reads `~/.gemini/GEMINI.md`).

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
  | Codex CLI | `https://registry.npmjs.org/@openai/codex/latest` | the package under `/usr/local/lib/node_modules` |
  | Grok Build | `https://x.ai/cli/stable`, then `https://storage.googleapis.com/grok-build-public-artifacts/cli/stable` (what `x.ai/cli/install.sh` reads) | `~/.grok/bin/grok --version`, run as each person; shown per person |
  | agy (Antigravity CLI) | `https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json`, its `version` (the release manifest `antigravity.google/cli/install.sh` reads) | `~/.local/bin/agy --version`, run as each person; shown per person |

- **Update.** When an agent's newest published version is newer than the installed one,
  the Agents tab shows **Update to <version>**; a version field beside it installs a
  version you type (three numbers, such as `0.175.0`, and an optional `-beta.1`). Either
  one records the version in the config, as `[agents] codex_version = "0.175.0"` (also
  `grok_version`, `agy_version`), and starts the same background job as Save: npm
  installs Codex CLI for the whole machine (`npm install --global --prefix /usr/local
  <package>@<version>`), and Grok Build's installer runs as each person with that version.
  Antigravity CLI has **Update** and no version field: its installer installs only the
  newest release, so for it the recorded version is the lowest one accepted, and a person
  whose `agy` is older gets `agy update` (the newest) run as them. Claude Code has no
  Update button: it updates itself, for each person.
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
- **Tell Claude Code how to work on this machine** (`[agents] guide`, on by default). Tiny
  Guy writes one page to `/etc/claude-code/CLAUDE.md`, which Claude Code reads when it starts,
  for every person and in every project, together with their own and the project's
  instructions. It says to run tests and builds through `tg-run`, how a copy's site is
  restarted and where its log is, and what to ask the person first. Nothing is written in a
  repository or a home folder. The Agents tab shows the text; each upgrade writes that
  release's version. An `/etc/claude-code/CLAUDE.md` that Tiny Guy didn't write is left as it
  is. The other agents have no documented file for a whole machine: name `tg-run` in a
  project's own `AGENTS.md` for them.

  With the same switch, a project's Claude is told when Tiny Guy stops one of its programs
  because the account was stuck at its memory slow-down point: what was stopped, how much
  memory it used, and to use `tg-run`. Each session is told once, within the hour. Tiny Guy
  writes `/etc/claude-code/managed-settings.d/50-tinyguy.json` for this. It holds three
  hooks, which run beside each person's own, and no other setting. Where an organization
  manages Claude Code's settings from its own server, Claude Code may ignore this file.
- **The agents' own update checks.** Tiny Guy installs these agents' versions, so while
  an agent is on, its own update check is turned off for each person: written as the
  person, merged into their settings file (other settings stay), and removed again when
  the agent is turned off. A value a person set themselves is left as it is.

  | Agent | Setting | Recorded by |
  |---|---|---|
  | Codex CLI | `check_for_update_on_startup = false` in `~/.codex/config.toml` | a `# tinyguy:agent-updates` line above it |
  | Grok Build | `[cli] auto_update = false` in `~/.grok/config.toml` | a `# tinyguy:agent-updates` line above it (and above `[cli]` when Tiny Guy added the table) |
  | agy (Antigravity CLI) | `AGY_CLI_DISABLE_AUTO_UPDATE=true` in the environment of its windows and its sign-in window (it has no settings key for this); `agy` run in a terminal of the person's own keeps its updater | nothing written |
  | Claude Code | not changed: it updates itself | |

  A settings file that isn't valid TOML, or is a link, is left as it is; the job's output
  says so.
- **Switching agents.** Under each copy's (and group's) name is a small button per
  turned-on agent, Claude first, each with its tool's mark (above): Claude Code, Codex CLI,
  Grok Build, agy. Each opens the copy's agent
  terminal, one tmux session, `claude-<copy>` with a window per agent, on that agent's
  window, and becomes the agent remembered for that copy in that browser. A dimmed button
  with a dot is an agent you aren't signed in to; it opens that agent's sign-in instead.
  The row of tabs above the terminal (Claude, then each turned-on agent) switches between
  them; an agent's window starts the first time it is chosen and keeps running.
- **Signing in.** The profile menu's **Agents** lists each turned-on agent as signed in
  or not. **Sign in** opens that agent's sign-in command in a window of your home
  folder's terminal (My terminal), so it doesn't need a copy. Each agent runs as you,
  with the copy's environment and tokens, the same as Claude.
- **Messaging between agents** is the messaging plugin ([Plugins](#plugins)): `tg-ask`,
  `tg-reply`, `tg-tell` and `tg-read`, the agents' `/ask` and `/tell`, and a **Messages**
  panel beside the agent terminal. Its documentation is in
  [tinyguy-plugins/messaging](https://github.com/treehousetim/tinyguy-plugins/tree/main/messaging).
- **Remote Control is Claude's only.** The card's Remote Control switch restarts only the
  Claude window; the other agents keep running.
- **Remote Control session names** are `<machine prefix> · <repository prefix> · <copy name>`
  for a copy, and `<machine prefix> · <group prefix>` for a group (at most 64 characters;
  an empty part is left out). Defaults: the machine prefix is the dashboard address without
  a leading `tinyguy` label and without its suffix (`tinyguy.example.com` gives `example`;
  `tinyguy.dev.example.com` gives `dev`); the repository prefix is the repository's name
  (`Org/web` gives `web`); the copy name is the copy's checked-out branch; the group
  prefix is the group's name. An admin sets the machine prefix in **Settings → Agents**
  (`prefix` under `[remote_control]` in `/etc/tinyguy/config.toml`). Each person sets the
  repository prefix (for every copy of that repository on their list), the copy name and
  the group prefix from the card's Remote Control **⋯** menu → **Name…**; an empty field
  is the default. **Name…** can instead take a whole name, typed as it is to be, in place
  of the parts (it holds the name a session has, such as one given with `/rename` in the
  chat). When two of one person's sessions would have the same name, each gets its
  copy or group name added at the end. A session takes its name when it
  starts. A running session keeps its name: its person can rename it with `/rename` in the
  chat, and the card shows the name it has. Tiny Guy never types a name into a session.

### Groups: several copies, one Claude

When two repositories belong to one product (for example a web app and its API), drag
one's card onto the other's on the dashboard, or use **New group**: a **group** of your
copies (docs/USERS.md#groups). Your `~/projects/<group>/` holds those copies, with one
Claude working on all of them. A group made from a catalog group links its hand-written
files from `/etc/tinyguy/workspaces/<catalog group>/` (a `CLAUDE.md` that says how the
repositories fit together, e.g. `/etc/tinyguy/workspaces/shop/CLAUDE.md`).

## Plugins

Plugins add commands, the agents' skills and slash commands, and panels on the dashboard,
for everyone on the machine. They come from plugin sources: git repositories laid out as
[treehousetim/tinyguy-plugins](https://github.com/treehousetim/tinyguy-plugins), the
built-in source (one folder per plugin, a `catalog.toml`, versions as tags
`<plugin>/vX.Y.Z`). Only admins install them and turn them on, in **Settings →
Plugins**; the list of sources and the plugins turned on are `[plugins]` in
`/etc/tinyguy/config.toml`.

- **Installing** copies the plugin's folder at its tag's commit into
  `/opt/tinyguy/plugins/<id>/<version>/` (root's) and records `{id, version, commit, source}`
  in `/var/lib/tinyguy/plugins.json`. The commit a tag points to is recorded the first time
  this machine sees the tag; a tag that later points elsewhere is refused.
- **Turning on** applies the plugin's extension points: its commands linked into
  `/opt/tinyguy/bin` (at the end of people's PATH only), its skills and commands written for each turned-on agent in each
  person's home folder (as the person), its panels shown, its handler callable from them
  (run as the person using the panel). **Turning off** undoes each of them.
- **Updating** installs the newest version this Tiny Guy can run. The previous version is
  kept until the new one is turned on without a failure; when applying it fails, the
  previous one is put back.
- The daily check (`tinyguy-upgrade.timer`) fetches every source; plugin updates, and
  requested plugins to install, show in the ☰ menu's dot with Tiny Guy's and the agents'.
- **Requested** plugins (agent messaging, on a machine that had it on before it was a
  plugin, or with the installer's `--agent-messaging`) are offered in Settings →
  Plugins with the version and commit to install. Plugins are installed and updated only when
  an admin clicks Install or Update, whatever `[upgrade] auto` says. A request expires after
  30 days.

How to use them: [docs/PLUGINS.md](docs/PLUGINS.md). How to write one (the manifest, the
plugin API, the panel messages): the
[tinyguy-plugins README](https://github.com/treehousetim/tinyguy-plugins#writing-a-plugin).
What a plugin can and can't do: [SECURITY.md](SECURITY.md).

## Security model

- **Tailnet only.**
  - Caddy binds only to the machine's tailnet IPv4/IPv6 addresses.
  - ufw admits only `tailscale0`, and port 8631 from private addresses while an admin has
    AirPrint on for a printer ([docs/PRINTERS.md](docs/PRINTERS.md)).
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
- **Plugins** are installed and turned on by admins only, at the commit their tag pointed
  to when the machine first saw it. Their code runs as the people using it, never as root;
  their panels run in a sandboxed frame with no network. SECURITY.md has the details.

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
