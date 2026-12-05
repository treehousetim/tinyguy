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
| After a power loss (AC recovery) | **Power On** (comes back after a power cut) |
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
hidden), installs the packages, prints the **Tailscale login link** (approve it with the
right Tailscale account) and waits, turns the firewall on (tailnet only), and installs the
dashboard. The machine's config is `/etc/tinyguy/config.toml` (every key:
`config/TEMPLATE.toml.example`). Then create the DNS records: `dev dns --apply` as the
machine account (DigitalOcean and Cloudflare; for other providers `dev dns` prints the
records to create by hand).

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

- **Another provider**: the variables in README, DNS providers, one `NAME=value` line each
  in `/etc/edge/dns.env`.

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
| DNS | `dev dns` (report), `dev dns --apply` (DigitalOcean and Cloudflare; other providers: the records to create by hand) |
| Firmware | `setup/base.sh --admin tinyguy --firmware`, then a cold power cycle |
