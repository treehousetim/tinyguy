# New server checklist

The steps to set up a small x86-64 PC (e.g. a business mini PC) as a working development
machine: dashboard, web terminal, HTTPS, Claude Remote Control. Scripts do every step except
the firmware settings, account logins and secrets, which you do by hand. Every script can be
run again safely.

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

## 2. Install stick

You need a USB stick of 2 GB or more. **Writing the image erases the stick.**

Download `tinyguy-<version>-usb-amd64.iso` from the
[newest release](https://github.com/treehousetim/tinyguy/releases/latest) (it is added about
half an hour after the release itself). It is Debian's own installer with Tiny Guy's answers
added. Then write it to the stick:

- **Windows**: with [Rufus](https://rufus.ie). Choose the stick, choose the file, Start;
  when it asks, write in **DD Image** mode.
- **Mac or Windows**: with [balenaEtcher](https://etcher.balena.io). Choose the file, choose
  the stick, Flash. A message afterwards that the stick can't be read is normal: click
  **Ignore** or cancel. Don't format it.
- **Mac, in Terminal**: `diskutil list external` shows the stick as `diskN`; then
  `diskutil unmountDisk /dev/diskN && sudo dd if=<the .iso> of=/dev/rdiskN bs=4m status=progress && sync && diskutil eject /dev/diskN`.
  Terminal needs **Full Disk Access** (System Settings → Privacy & Security); quit it with
  ⌘Q and open it again after granting that.
- **Linux**: `lsblk` shows the stick as `sdX`; then
  `sudo dd if=<the .iso> of=/dev/sdX bs=4M status=progress conv=fsync`.

To check the download first, compare `shasum -a 512 <the .iso>` (Mac), `sha512sum <the .iso>`
(Linux) or `certutil -hashfile <the .iso> SHA512` (Windows) with the `.sha512` file beside it.

**A stick with your SSH key** (optional, for several machines or for `setup/new-machine.sh`):
build the image yourself, on a Mac (`brew install xorriso`) or Linux. `--key` can be given
more than once.

```sh
ssh-keygen -t ed25519 -f ~/.ssh/<machine>_ed25519 -C "mac-><machine>"
setup/usb/build-usb.sh --key ~/.ssh/<machine>_ed25519.pub
```

## 3. Install Debian (at the machine)

Connect a screen and a keyboard, and a network cable if you can. Put the stick in, switch the
machine on and open its boot menu (often F12, F10, F9 or Esc, pressed right after power-on).
Choose the USB stick, under **UEFI**, then **Install Tiny Guy (erases the disk; asks first)**.
It asks for:

- your **country** and **keyboard**, and the time zone where the country has several
- the **network**: Ethernet (`en…`) if a cable is in, else the Wi-Fi (`wl…`) with its name and
  password. Wi-Fi names are **case-sensitive** (`Office` is not `office`).
- a **hostname** (a name for the machine, such as `tinyguy`) and a **domain** (yours, or empty)
- a **password** for the user `tinyguy`. You need it in the next step.
- the **disk**: with several internal disks, which one (choose "Guided - use entire disk and
  set up LVM"). Then it names the disk and asks before writing to it. **Yes erases
  everything on that disk**; until then nothing on it has changed.

The rest is automatic: SSH server and standard utilities only, and updates. The machine
restarts by itself; take the stick out then.

Root gets a random password, kept in `/root/ROOT-PASSWORD.txt` (only root can read it). Save it
in a password manager at the end: with a keyboard and screen at the machine, it is the last
way in when a machine doesn't come back on the network (README, Updates and reboots).

Without the stick (Debian's own installer): guided LVM on the whole disk, no encryption
(a passphrase at every boot means no unattended restart), software: SSH server +
standard system utilities only (no desktop, no web server: Apache takes ports 80/443).

## 4. Install Tiny Guy

Have these ready: a domain you own, the sign-in for the company that runs its DNS (the next
section says how to create the credentials there), and a Tailscale account.

**After the USB install**, log in as `tinyguy` with the password you chose. The machine
offers to set up Tiny Guy; press Enter. Its login screen also shows an address such as
`ssh tinyguy@192.0.2.10`: from another computer on the same network, that gives you a
terminal where you can paste the DNS credentials and open the Tailscale link. Password logins
over SSH are turned off during the setup. The session you are in stays open; if it is cut off,
log in at the machine's own keyboard and run `sudo tinyguy-setup`, which continues.

**On another Debian 13 machine**, as root:

```sh
curl -fsSL https://raw.githubusercontent.com/treehousetim/tinyguy/main/setup/install-tinyguy.sh -o install-tinyguy.sh
less install-tinyguy.sh            # read it first
bash install-tinyguy.sh
```

**From a Mac**, over SSH as root, for a stick built with your key (the same installer; it also
adds `ssh <name>` to your Mac and shows the root password):

```sh
setup/new-machine.sh <LAN IP> [--key ~/.ssh/<key>] [--ssh-name <name>]
```

It asks for the domain, the dashboard's name, the DNS provider and its credentials (typing
hidden). The provider question is a numbered menu of the built-in providers; Enter picks
DigitalOcean. Each entry says whether Tiny Guy creates the records through the provider's API
or prints them for you to create. For a provider with records support, the installer then tries the credentials
against the domain's zone: when the provider refuses them, or they can't see the zone, it
shows why (for example "Token works, but it can't see example.com: give it Zone:Read and
DNS:Edit on that zone") and asks again, up to 3 times, then stops. With `--yes` (no
questions: `--dns-provider` and `--dns-credential` give the answers) the check runs too, and
the installer stops when it fails. An existing `/etc/edge/dns.env` is checked the same way.

Then it asks which coding agents to install (a numbered list: Claude Code, Codex CLI, Grok
Build, Antigravity CLI; numbers separated by spaces, Enter for Claude Code, 0 for none) and,
with more than one, whether they may
send each other messages (Enter for no). `--agents claude,codex` (or `none`) and
`--agent-messaging` give the answers; with `--yes`, Claude Code only and no. The agents can be changed later in Settings →
Agents. Messaging between them is the messaging plugin: a yes requests it, and the daily check
installs it and turns it on once tinyguy-plugins has a release of it (Settings → Plugins
shows the request until then; docs/PLUGINS.md).

Then it installs the packages, prints the **Tailscale login link** (approve it with the
right Tailscale account) and waits, turns the firewall on (tailnet only), and installs the
dashboard. The machine's config is `/etc/tinyguy/config.toml` (every key:
`config/TEMPLATE.toml.example`). It creates the DNS records too (DigitalOcean,
Cloudflare, Hetzner, Porkbun and Gandi; for other providers it prints the records to create
by hand). A name that points somewhere else is changed only after you say so; with `--yes`
it is left alone. Later: `dev dns --apply` as the machine account, or **Create records** in
the Settings page's DNS section. The provider and its credentials can be changed later in that section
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

**Your own account**: open the dashboard, then Users, invite yourself as an admin, and open the
invitation's link.

**GitHub and Claude** (per person): each person sets up their own GitHub token, git name
and email, and Claude login in the dashboard's welcome wizard, from their invitation link.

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
| DNS | `dev dns` (report), `dev dns --apply` (DigitalOcean, Cloudflare, Hetzner, Porkbun, Gandi; other providers: the records to create by hand); `sudo PYTHONPATH=lib python3 -m tinyguy.dns check` tries the saved credentials. The Settings page's DNS section does the same and changes the provider or its credentials |
| Firmware | `setup/base.sh --admin tinyguy --firmware`, then a cold power cycle |
