# New server checklist

The steps to set up a small x86-64 PC (e.g. a business mini PC) as a working development
machine: dashboard, web terminal, HTTPS, Claude Remote Control. Scripts do every step except
the firmware settings, account logins and secrets, which you do by hand. Every script can be
run again safely. The setup scripts run from a Mac (they use `diskutil`; on Linux, write
the stick with your own tools).

Names used below: `<machine>` is the machine's name (`ssh <machine>`), `tinyguy` the
machine account the installer creates.

## 1. Firmware settings (BIOS/UEFI setup at power-on)

The menu names differ between makers; these are the settings to look for.

| Setting | Value |
|---|---|
| Boot mode | **UEFI** (legacy/CSM boot and legacy option ROMs **off**) |
| SATA/storage mode | **AHCI** (not RAID) |
| USB boot | **on** |
| Onboard network card | **on** |
| SMART reporting | **on** |
| After a power loss (AC recovery) | **Power On** (comes back after a power cut; a machine that stops during a restart comes back when its power is switched off and on) |
| Deep sleep / ErP | **off** |
| Secure Boot | leave **on** (Debian 13 boots with it) |
| Setup (admin) password | set one; keep it in a password manager |

Leave an existing Windows boot entry alone; the installer replaces it. Save and exit.

## 2. Install stick (on the Mac)

```sh
ssh-keygen -t ed25519 -f ~/.ssh/<machine>_ed25519 -C "mac-><machine>"     # once per machine
setup/usb/build-usb.sh --key ~/.ssh/<machine>_ed25519.pub                  # needs: brew install xorriso
diskutil list external                                                     # find the stick: diskN
diskutil unmountDisk /dev/diskN && sudo dd if=<the .iso it printed> of=/dev/rdiskN bs=4m status=progress && sync && diskutil eject /dev/diskN
```

Run the `dd` in a normal Terminal window, not through Claude Code. Terminal needs **Full
Disk Access** (System Settings → Privacy & Security), and you have to quit it with ⌘Q and
reopen it after granting that. macOS saying the stick is unreadable afterwards is normal:
click **Ignore**.

One stick can carry several keys (`--key a.pub --key b.pub`) and serve several machines.

## 3. Install (at the machine)

The boot menu (a function key at power-on) → the USB stick under **UEFI** → **Automated install (tinyguy preseed)**. It asks:
- **network interface**: Ethernet (`enp…`) if a cable is in, else the Wi-Fi (`wlx…`) plus its
  name and password. Wi-Fi names are **case-sensitive** (`Office` is not `office`).
- **hostname** and **domain** (e.g. `tinyguy` / `example.com`)
- the **`tinyguy` user's password**

The rest is automatic: whole disk (LVM), SSH server and standard utilities only, updates,
your Mac's key for root. Root gets a random password, kept in `/root/ROOT-PASSWORD.txt`
(only root can read it); `setup/new-machine.sh` shows it at the end, to save in the
password manager. Log in at the keyboard as root and note the address: `ip -br addr`.
Keep that password: with a keyboard and screen at the machine, it is the last way in when
a machine doesn't come back on the network (README, Updates and reboots).

Without the preseed stick (manual install): guided LVM on the whole disk, no encryption
(a passphrase at every boot means no unattended restart), software: SSH server +
standard system utilities only (no desktop, no web server: Apache takes ports 80/443).

## 4. Install

Create the DNS provider's credentials first (next section). Then, on the machine as root:

```sh
curl -fsSL https://raw.githubusercontent.com/treehousetim/tinyguy/main/setup/install-tinyguy.sh -o install-tinyguy.sh
less install-tinyguy.sh            # read it first
bash install-tinyguy.sh
```

or from your Mac, over SSH (the same installer; it also adds `ssh <name>` to your Mac and
shows the root password from a USB install):

```sh
setup/new-machine.sh <LAN IP> [--key ~/.ssh/<key>] [--ssh-name <name>]
```

It asks for the domain, the dashboard's name, the DNS provider and its credentials (typing
hidden). The provider question is a numbered menu of the built-in providers; Enter picks
DigitalOcean. Each entry says whether Tiny Guy creates the records through the provider's API
("certificates and records") or prints them for you to create ("certificates; records by
hand"). For a provider with records support, the installer then tries the credentials
against the domain's zone: when the provider refuses them, or they can't see the zone, it
shows why (for example "Token works, but it can't see example.com: give it Zone:Read and
DNS:Edit on that zone") and asks again, up to 3 times, then stops. With `--yes` (no
questions: `--dns-provider` and `--dns-credential` give the answers) the check runs too, and
the installer stops when it fails. An existing `/etc/edge/dns.env` is checked the same way.

Then it asks which coding agents to install besides Claude Code (a numbered list: Codex CLI,
Grok Build, Antigravity CLI; numbers separated by spaces, Enter for none) and whether they may
send each other messages (Enter for no). `--agents codex,grok,agy` and `--agent-messaging` give
the answers; with `--yes`, none and no. The agents can be changed later in System settings →
Agents. Messaging between them is the messaging plugin: a yes requests it, and the daily check
installs it and turns it on once tinyguy-plugins has a release of it (System settings → Plugins
shows the request until then; docs/PLUGINS.md).

Then it installs the packages, prints the **Tailscale login link** (approve it with the
right Tailscale account) and waits, turns the firewall on (tailnet only), and installs the
dashboard. The machine's config is `/etc/tinyguy/config.toml` (every key:
`config/TEMPLATE.toml.example`). Then create the DNS records: `dev dns --apply` as the
machine account, or **Create records** in the System page's DNS section (DigitalOcean,
Cloudflare, Hetzner, Porkbun and Gandi; for other providers it prints the records to create
by hand). The provider and its credentials can be changed later in that section
(README, DNS providers).

## 5. Secrets (you create them, and paste them without passing them through any chat)

**DNS provider** (the certificates' DNS challenge and `dev dns`). The credentials go in
`/etc/edge/dns.env` on the machine (root, 600).

- **DigitalOcean**: in the team that holds the domain, API → Generate New Token → name
  `<machine>-caddy-dns`, no expiry, **Custom Scopes: domain only** (create, read, update,
  delete). DigitalOcean can't limit a token to one domain: it can edit every domain in that
  team. The installer asks for it.
- **Cloudflare**: My Profile → API Tokens → Create Token → "Edit zone DNS" template; add
  the permission Zone → Zone → Read beside Zone → DNS → Edit; Zone Resources: the domain's
  zone only. The installer asks for it.

- **Hetzner**: Hetzner Console → the project that holds the zone → Security → API Tokens →
  Generate API token, **Read & Write**. The installer asks for it.
- **Porkbun**: Account → API Access → Create API Key (the key and the secret key); then
  Domain Management → the domain → Details → **API Access** on. The installer asks for them.
- **Gandi**: a personal access token (created in Gandi's account settings), limited to the
  domain, with the permission to manage the domain's technical configuration. The installer
  asks for it.
- **Another provider**: the variables in README, DNS providers. The installer asks for
  them, or put one `NAME=value` line each in `/etc/edge/dns.env`.

**GitHub and Claude** (per person): each person sets up their own GitHub token, git name
and e-mail, and Claude login in the dashboard's welcome wizard, from their invitation link.

**Tailscale**: admin console → the machine → **Disable key expiry** (otherwise its key expires
after about 180 days and it loses its tailnet connection).

## 6. Check

```sh
ssh <machine> poweroff        # a cold boot: some PCs mishandle a warm `reboot`
```
Press the power button. Within a minute: `ssh <machine>` works, `dev upgrade --check` on
the machine reports nothing to change, the dashboard opens at `https://<dashboard_host>`.

## Later

| | |
|---|---|
| Update a machine | the dashboard's upgrade banner, or `dev upgrade` (the newest release, its migrations, `setup/base.sh`, `install.sh`) |
| Another Wi-Fi network | on the machine, as root: `setup/add-wifi.sh "<SSID>"` (restores the previous settings if it can't reach the router) |
| Restart Wi-Fi | `systemctl restart ifup@<iface>`. **Never `ifup`/`ifdown` from a login shell**: the Wi-Fi then belongs to that login and stops at logout. |
| DNS | `dev dns` (report), `dev dns --apply` (DigitalOcean, Cloudflare, Hetzner, Porkbun, Gandi; other providers: the records to create by hand); `sudo PYTHONPATH=lib python3 -m tinyguy.dns check` tries the saved credentials. The System page's DNS section does the same and changes the provider or its credentials |
| Firmware | `setup/base.sh --admin tinyguy --firmware`, then a cold power cycle |
