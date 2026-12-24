#!/bin/bash
# shellcheck disable=SC2088  # "~" in messages and in su -c '...' is meant literally
# Base setup for a tinyguy-style server (Debian 13 on a small PC). Run as root
# on the server; safe to run again (each step only changes what isn't already right):
#
#   setup/base.sh --admin <user> [--firmware] [--check]
#
#   --admin <user>  the machine's admin account (in sudo + docker; gets Claude Code while it's on;
#                   the only non-root SSH login besides people an admin lets in), e.g. tinyguy.
#   --exit-node     make it a Tailscale exit node (IPv4 + IPv6 forwarding, advertised).
#                   Stays on for later runs; approve it once in the Tailscale admin console.
#   --firmware      also install pending firmware updates (fwupd). They apply at the
#                   next cold boot: shut down + power on, not `reboot` (see below).
#   --check         report only; change nothing.
#
# What it does, in order:
#   1. packages: Debian basics (Go among them: Tiny Guy's program is built on the machine),
#      plus the Docker, GitHub CLI and Tailscale apt repos; bin/tinyguy built from this
#      checkout (setup/build-tinyguy.sh); the coding agents turned on in [agents] that are
#      installed for the whole machine
#   2. network: Wi-Fi power saving off (it caused 100-280 ms pings and dropouts);
#      every onboard Ethernet port set to DHCP (preferred over Wi-Fi when plugged in)
#   3. SSH: no RSA anywhere, keys only, MaxAuthTries 3, root + the admin user (with their own
#      ~/.ssh/authorized_keys). People with keys are let in by 30-tinyguy-people.conf, which
#      the account helper writes (internal/sshkeys) and this script leaves alone.
#   4. kernel/network hardening (sysctl), automatic security updates, disk health (smartd);
#      safe restarts into a new kernel (internal/reboot: GRUB's saved entry, a kernel
#      tried for one start, panic=10, the hardware watchdog when there is one, the units)
#   5. the admin user: sudo + docker groups, Claude Code at ~/.local/bin/claude (while it's on)
#   6. firmware: refresh, list or (--firmware) install updates
#   7. firewall (ufw): deny incoming except on tailscale0. Only once Tailscale is up,
#      so it can never lock you out of a machine you reach over the LAN.
#   8. exit node, with --exit-node (later runs keep it on)
#
# Not done here, on purpose: BIOS settings, the Tailscale login (install-tinyguy.sh does
# it), secrets (GitHub and DNS provider tokens; docs/NEW-SERVER.md), Claude login.
#
# Rules learned on earlier machines, kept here because they bite:
#   - Never run ifup/ifdown from a login shell: the Wi-Fi then belongs to that login
#     and dies when it logs out. Use `systemctl restart ifup@<iface>` (as this does).
#   - Some PCs pass a corrupt EFI table on a warm `reboot` (memory goes missing);
#     prefer shutdown + power on.
set -euo pipefail

HERE=$(cd "$(dirname "$(readlink -f "$0")")" && pwd)
FILES=$HERE/files
# Tiny Guy's program, when this script runs from a checkout (setup/build-tinyguy.sh builds it).
TG=$HERE/../bin/tinyguy
ADMIN=; FIRMWARE=0; CHECK=0; EXITNODE=0
while [ $# -gt 0 ]; do
  case "$1" in
    --admin) ADMIN=${2:?--admin needs a user name}; shift ;;
    --firmware) FIRMWARE=1 ;;
    --exit-node) EXITNODE=1 ;;
    --check) CHECK=1 ;;
    *) echo "usage: $0 --admin <user> [--exit-node] [--firmware] [--check]" >&2; exit 2 ;;
  esac
  shift
done

bold=$'\e[1m'; green=$'\e[32m'; yellow=$'\e[33m'; red=$'\e[31m'; off=$'\e[0m'
step() { printf '\n%s==> %s%s\n' "$bold" "$*" "$off"; }
ok()   { printf '  %s✓%s %s\n' "$green" "$off" "$*"; }
note() { printf '  %s•%s %s\n' "$yellow" "$off" "$*"; }
die()  { printf '  %s✗ %s%s\n' "$red" "$*" "$off" >&2; exit 1; }
CHANGED=0
did()  { CHANGED=1; ok "$*"; }

[ "$(id -u)" = 0 ] || die "Run as root."
[ -n "$ADMIN" ] || die "Say which account is the admin: --admin <user>"
id "$ADMIN" >/dev/null 2>&1 || die "No user $ADMIN on this machine."
. /etc/os-release
[ "${ID:-}" = debian ] || die "This is for Debian (found ${ID:-unknown})."
CODENAME=$VERSION_CODENAME
export DEBIAN_FRONTEND=noninteractive

# install_file <src> <dst> [mode]: copy when different; prints what happened.
install_file() {
  local src=$1 dst=$2 mode=${3:-644}
  if [ -f "$dst" ] && cmp -s "$src" "$dst"; then ok "$dst"; return 1; fi
  if [ $CHECK = 1 ]; then note "would install $dst"; return 1; fi
  install -D -m "$mode" "$src" "$dst"; did "installed $dst"; return 0
}
# install_text <dst> <mode> <<< text
install_text() {
  local dst=$1 mode=$2 tmp; tmp=$(mktemp)
  cat > "$tmp"
  local rc=0; install_file "$tmp" "$dst" "$mode" || rc=$?
  rm -f "$tmp"; return $rc
}
apt_repo() { # apt_repo <name> <key url> <keyring path> <list line> <key fingerprint>
  local name=$1 url=$2 keyring=$3 line=$4 fpr=$5 list=/etc/apt/sources.list.d/$1.list
  # The line may sit under a comment (Tailscale's own .list file has one).
  if [ -s "$keyring" ] && grep -qxF "$line" "$list" 2>/dev/null; then ok "apt repo: $name"; return; fi
  if [ $CHECK = 1 ]; then note "would add the $name apt repo"; return; fi
  install -d -m 755 "$(dirname "$keyring")"
  local tmp; tmp=$(mktemp)
  curl -fsSL "$url" -o "$tmp"
  # The key must be the one this script expects, not whatever the URL served.
  local got; got=$(gpg --show-keys --with-colons "$tmp" 2>/dev/null | awk -F: '/^fpr/{print $10; exit}')
  if [ "$got" != "$fpr" ]; then rm -f "$tmp"; die "the $name apt key's fingerprint is ${got:-unreadable}, expected $fpr"; fi
  install -m 644 "$tmp" "$keyring"; rm -f "$tmp"
  printf '%s\n' "$line" > "$list"; did "added the $name apt repo"
}

# ------------------------------------------------------------------ 1
step "Packages"
# uidmap + slirp4netns: rootless Docker, one per person; acl: letting
# a copy's containers write into it (internal/helper/sites, serve); sbsigntool: sbverify,
# a kernel's signature checked before a restart with Secure Boot on (internal/reboot);
# golang-go: builds bin/tinyguy (setup/build-tinyguy.sh); python3: plugins' programs (the
# plugin API, lib/tinyguy/pluginapi.py); jq: JSON from other programs in this script and
# install.sh (fwupdmgr, tailscale, Caddy's log)
PKGS=(sudo curl ca-certificates gpg git golang-go openssh-server tmux iw python3 jq rsync fdisk exfatprogs dosfstools unattended-upgrades smartmontools fwupd ufw msmtp-mta bsd-mailx dnsutils uidmap slirp4netns acl sbsigntool
      cups cups-client cups-ipp-utils cups-filters avahi-daemon avahi-utils sane-utils sane-airscan)   # printers and scanners (docs/PRINTERS.md)
missing=(); for p in "${PKGS[@]}"; do dpkg -s "$p" >/dev/null 2>&1 || missing+=("$p"); done
if [ ${#missing[@]} = 0 ]; then ok "base packages"
elif [ $CHECK = 1 ]; then note "would install: ${missing[*]}"
else apt-get update -qq; apt-get -y -qq install "${missing[@]}" >/dev/null; did "installed ${missing[*]}"; fi

ARCH=$(dpkg --print-architecture)
apt_repo docker https://download.docker.com/linux/debian/gpg /etc/apt/keyrings/docker.asc \
  "deb [arch=$ARCH signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/debian $CODENAME stable" \
  9DC858229FC7DD38854AE2D88D81803C0EBFCD88
apt_repo github-cli https://cli.github.com/packages/githubcli-archive-keyring.gpg /etc/apt/keyrings/githubcli-archive-keyring.gpg \
  "deb [arch=$ARCH signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" \
  2C6106201985B60E6C7AC87323F3D4EA75716059
apt_repo tailscale "https://pkgs.tailscale.com/stable/debian/$CODENAME.noarmor.gpg" /usr/share/keyrings/tailscale-archive-keyring.gpg \
  "deb [signed-by=/usr/share/keyrings/tailscale-archive-keyring.gpg] https://pkgs.tailscale.com/stable/debian $CODENAME main" \
  2596A99EAAB33821893C0A79458CA832957F5868
# Node.js 24 (the current LTS) from NodeSource: Debian's own is 20, too old for current
# projects (some pin 24). Everyone gets it; pnpm/yarn come through corepack.
NODE_MAJOR=24
apt_repo nodesource https://deb.nodesource.com/gpgkey/nodesource-repo.gpg.key /etc/apt/keyrings/nodesource.asc \
  "deb [signed-by=/etc/apt/keyrings/nodesource.asc] https://deb.nodesource.com/node_${NODE_MAJOR}.x nodistro main" \
  6F71F525282841EEDAF851B42F59B5F99B1BE0B4
# The Doppler CLI: repositories that keep their dev settings in Doppler fetch them
# with it; each person logs in once (`doppler login`).
apt_repo doppler https://packages.doppler.com/public/cli/gpg.DE2A7741A397C129.key /etc/apt/keyrings/doppler.asc \
  "deb [signed-by=/etc/apt/keyrings/doppler.asc] https://packages.doppler.com/public/cli/deb/debian any-version main" \
  BD8F51EC1320748CED4E6E3BDE2A7741A397C129
PKGS2=(docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin docker-ce-rootless-extras gh tailscale nodejs doppler)
missing=(); for p in "${PKGS2[@]}"; do dpkg -s "$p" >/dev/null 2>&1 || missing+=("$p"); done
if [ ${#missing[@]} = 0 ]; then ok "docker (+ rootless), gh, tailscale, node $(node --version 2>/dev/null), doppler"
elif [ $CHECK = 1 ]; then note "would install: ${missing[*]}"
else
  apt-get update -qq
  apt-get -y -qq install "${missing[@]}" >/dev/null; did "installed ${missing[*]}"
fi
# A newer Node major (the repo line above changed): move to it.
if command -v node >/dev/null && ! node --version | grep -q "^v${NODE_MAJOR}\."; then
  if [ $CHECK = 1 ]; then note "would upgrade Node $(node --version) to ${NODE_MAJOR}"
  else apt-get update -qq; apt-get -y -qq install nodejs >/dev/null; did "upgraded Node to $(node --version)"; fi
fi
if node --version 2>/dev/null | grep -q '^v2[2-9]'; then
  if command -v pnpm >/dev/null; then ok "pnpm (corepack)"
  elif [ $CHECK = 1 ]; then note "would enable corepack (pnpm, yarn)"
  else corepack enable && did "corepack enabled: pnpm, yarn"; fi
fi
# Tiny Guy's program, built from this checkout before the steps below use it. An upgrade
# from a release before it reaches here with none built.
if [ -f "$HERE/../go.mod" ] && [ -d "$HERE/../cmd/tinyguy" ]; then
  build_args=(); [ $CHECK = 1 ] && build_args=(--check)
  if out=$(bash "$HERE/build-tinyguy.sh" "${build_args[@]}" 2>&1); then
    case $out in ok\ *) ok "${out#ok }" ;; would\ *) note "$out" ;; *) did "$out" ;; esac
  else
    note "NOT OK: ${out//$'\n'/; }"
  fi
fi

# Coding agents for the whole machine ([agents] in /etc/tinyguy/config.toml): Codex CLI
# from npm, at the version pinned in internal/agents or the one an admin chose with
# the Agents tab's Update ([agents] codex_version), whichever is newer; removed when it is
# turned off. (Grok Build and Antigravity CLI are installed per person, by the agents job
# the account helper starts.) When an upgrade asked for that job (migration 0002, when the
# config has Gemini CLI on, read as agy), it starts here, after the machine-wide ones. The
# npm package of Gemini CLI, which earlier releases installed, is removed here whenever it is
# there (agents.RETIRED_NPM).
if [ -f /etc/tinyguy/config.toml ] && [ -x "$TG" ] && command -v npm >/dev/null; then
  agent_args=(); [ $CHECK = 1 ] && agent_args=(--check)
  if out=$(TINYGUY_CONFIG=/etc/tinyguy/config.toml "$TG" agents machine "${agent_args[@]}" 2>&1); then
    while IFS= read -r line; do
      case $line in ok\ *) ok "${line#ok }" ;; would\ *) note "$line" ;; *) did "$line" ;; esac
    done <<<"$out"
  else
    note "NOT OK: coding agents: ${out//$'\n'/; }"
  fi
fi
if [ -f /etc/tinyguy/config.toml ] && [ -x "$TG" ]; then
  agent_args=(); [ $CHECK = 1 ] && agent_args=(--check)
  if out=$(TINYGUY_CONFIG=/etc/tinyguy/config.toml "$TG" agentjob start-pending "${agent_args[@]}" 2>&1); then
    while IFS= read -r line; do
      case $line in '') ;; would\ *) note "$line" ;; *) did "$line" ;; esac
    done <<<"$out"
  else
    note "NOT OK: coding agents: ${out//$'\n'/; }"
  fi
fi
if [ $CHECK = 0 ]; then
  for s in docker tailscaled; do
    systemctl is-enabled -q "$s" 2>/dev/null || { systemctl enable "$s" >/dev/null 2>&1; did "enabled $s"; }
    systemctl is-active -q "$s" || { systemctl start "$s" && did "started $s"; }
  done
fi

# ------------------------------------------------------------------ 2
step "Network"
IFACES=/etc/network/interfaces
for path in /sys/class/net/wl*; do
  [ -e "$path" ] || continue; w=${path##*/}
  if grep -q "power_save off" "$IFACES" 2>/dev/null; then ok "$w: power saving off at boot"
  elif ! grep -qE "^iface $w " "$IFACES"; then note "$w isn't configured in $IFACES (Wi-Fi set up some other way?): skipped"
  elif [ $CHECK = 1 ]; then note "would turn Wi-Fi power saving off for $w"
  else
    cp -p "$IFACES" "$IFACES.before-powersave"
    sed -i "/^iface $w /a\\	post-up /usr/sbin/iw dev \$IFACE set power_save off" "$IFACES"
    did "$w: power saving off at boot (backup: $IFACES.before-powersave)"
  fi
  if [ $CHECK = 0 ] && /usr/sbin/iw dev "$w" get power_save 2>/dev/null | grep -q ': on'; then
    /usr/sbin/iw dev "$w" set power_save off && did "$w: power saving turned off"
  fi
done
# Keep our own hostname: some networks (an office network, for one) hand one out over DHCP, and
# dhcpcd's hostname hook applied it (the box became "90de801edba6", and sudo then
# complained it couldn't resolve its own name).
DHCPCD=/etc/dhcpcd.conf
if [ -f "$DHCPCD" ]; then
  if grep -qx "nohook hostname" "$DHCPCD"; then ok "dhcpcd: keeps this machine's hostname"
  elif [ $CHECK = 1 ]; then note "would stop dhcpcd taking a hostname from the network"
  else
    printf '\n# Tiny Guy setup/base.sh: never take a hostname from the network.\nnohook hostname\n' >> "$DHCPCD"
    did "dhcpcd: keeps this machine's hostname"
  fi
fi
want_host=$(cat /etc/hostname 2>/dev/null || true)
if [ -n "$want_host" ] && [ "$(hostname)" != "$want_host" ]; then
  if [ $CHECK = 1 ]; then note "hostname is $(hostname), would set it back to $want_host"
  else hostname "$want_host"; did "hostname set back to $want_host"; fi
fi
for path in /sys/class/net/en* /sys/class/net/eth*; do
  [ -e "$path" ] || continue; e=${path##*/}
  [ -e "/sys/class/net/$e/device" ] || continue      # physical ports only
  if grep -rqsE "^iface $e " "$IFACES" /etc/network/interfaces.d/; then ok "$e: configured"
  elif [ $CHECK = 1 ]; then note "would set $e to DHCP (allow-hotplug)"
  else
    printf '\n# Onboard Ethernet. dhcpcd gives wired a lower route metric, so it wins over Wi-Fi.\nallow-hotplug %s\niface %s inet dhcp\n' "$e" "$e" >> "$IFACES"
    systemctl start --no-block "ifup@$e" || true     # a system job, never this login (see top)
    did "$e: DHCP when a cable is plugged in"
  fi
done

# ------------------------------------------------------------------ 3
step "SSH"
ssh_changed=0; backup=$(mktemp -d)
cp -a /etc/ssh/sshd_config.d/. "$backup/" 2>/dev/null || true
install_file "$FILES/ssh/05-no-rsa.conf" /etc/ssh/sshd_config.d/05-no-rsa.conf && ssh_changed=1 || true
install_file "$FILES/ssh/10-hardening.conf" /etc/ssh/sshd_config.d/10-hardening.conf && ssh_changed=1 || true
# AllowUsers here names the admin and root. sshd adds every AllowUsers line together, so the
# account helper's 30-tinyguy-people.conf adds people to this list without this file changing,
# and running this again never takes them off. On a failed sshd -t, below, every file in
# sshd_config.d (that one included) goes back to what it was.
extra=/etc/ssh/sshd_config.d/20-hardening-extra.conf
if [ -f "$extra" ] && ! grep -qE "managed by (Tiny Guy|tinyguy-management)" "$extra"; then
  note "$extra was written by hand: left alone (tinyguy has extra rules there)"
else
  install_text "$extra" 644 <<EOF && ssh_changed=1 || true
# Extra SSH hardening. managed by Tiny Guy setup/base.sh (--admin $ADMIN)
PermitRootLogin prohibit-password
AllowUsers $ADMIN root
MaxAuthTries 3
LoginGraceTime 30
X11Forwarding no
AllowAgentForwarding no
PermitUserEnvironment no
EOF
fi
for k in /etc/ssh/ssh_host_rsa_key /etc/ssh/ssh_host_rsa_key.pub; do
  [ -e "$k" ] || continue
  if [ $CHECK = 1 ]; then note "would retire $k to /root/retired-rsa/"; continue; fi
  install -d -m 700 /root/retired-rsa; mv "$k" /root/retired-rsa/; ssh_changed=1; did "retired $k"
done
if [ $CHECK = 0 ] && [ $ssh_changed = 1 ]; then
  if sshd -t; then systemctl reload-or-restart ssh; did "sshd reloaded"
  else
    rm -f /etc/ssh/sshd_config.d/*; cp -a "$backup/." /etc/ssh/sshd_config.d/
    die "sshd -t failed: put the previous SSH settings back, nothing reloaded."
  fi
fi
rm -rf "$backup"
if ! systemctl is-active --quiet ssh; then
  if [ $CHECK = 1 ]; then note "would start sshd"; else systemctl enable --now ssh >/dev/null 2>&1 && did "started sshd"; fi
fi

# ------------------------------------------------------------------ 4
step "Hardening, updates, disk health"
# Machines from older USB installs showed the root password in /etc/issue, which every
# account can read: put the original back.
if grep -q 'ROOT PASSWORD' /etc/issue 2>/dev/null; then
  if [ $CHECK = 1 ]; then note "would remove the root password from /etc/issue"
  elif [ -f /etc/issue.orig ]; then mv /etc/issue.orig /etc/issue && did "removed the root password from /etc/issue"
  else sed -i '/ROOT PASSWORD\|clear-root-pw-notice/d' /etc/issue && did "removed the root password from /etc/issue"; fi
  rm -f /usr/local/sbin/clear-root-pw-notice
fi
install_file "$FILES/sysctl/90-hardening.conf" /etc/sysctl.d/90-hardening.conf && sysctl --system >/dev/null || true
install_file "$FILES/apt/20auto-upgrades" /etc/apt/apt.conf.d/20auto-upgrades || true
if [ $CHECK = 0 ]; then
  for s in unattended-upgrades smartmontools; do
    systemctl is-active -q "$s" || { systemctl enable --now "$s" >/dev/null 2>&1; did "enabled $s"; }
  done
fi
for d in /dev/nvme?n1 /dev/sd?; do
  [ -b "$d" ] || continue
  h=$(smartctl -H "$d" 2>/dev/null | grep -iE "overall|health status" | sed 's/.*: *//') || true
  [ -n "$h" ] && ok "disk $d: $h"
done

step "Restarts into a new kernel"
# GRUB boots a saved entry and tries a new kernel for one start; panic=10; the hardware
# watchdog when the machine has one; the check after a restart and the [reboot] schedule
# (internal/reboot). A machine without GRUB (a container) gets a note.
if [ -x "$TG" ]; then
  rbargs=(setup); [ $CHECK = 1 ] && rbargs+=(--check)
  if out=$("$TG" reboot "${rbargs[@]}" 2>&1); then
    while IFS= read -r line; do
      case $line in
        '') ;;
        ok\ *) ok "${line#ok }" ;;
        note\ *) note "${line#note }" ;;
        would\ *|NOT\ OK*) note "$line" ;;
        *) did "$line" ;;
      esac
    done <<<"$out"
  else
    note "NOT OK: restarts: ${out//$'\n'/; }"
  fi
else note "no bin/tinyguy next to setup/: restarts are set up by the next run of base.sh from a checkout"; fi

step "Mail"
# The system side (msmtp to Resend, root's mail to the admins, failure alerts) once
# `dev mail setup` has stored the sending key; see internal/mail.
if [ -x "$TG" ]; then
  mailargs=(apply); [ $CHECK = 1 ] && mailargs+=(--check)
  out=$("$TG" mail "${mailargs[@]}" 2>&1) || true
  printf '%s\n' "$out"
  grep -q "wrote\|enabled" <<<"$out" && CHANGED=1
else note "no bin/tinyguy next to setup/: mail is set up by install.sh"; fi

step "Printing"
# CUPS and SANE come with the packages above (docs/PRINTERS.md). Printers are added on the
# dashboard (Printers) or with `sudo dev printers add`. The iPhone print command, for boxes
# that have a "print" account (docs/PRINTERS.md, printing from a phone):
if id print >/dev/null 2>&1 && [ -f "$HERE/ssh-print" ]; then
  if cmp -s "$HERE/ssh-print" /usr/local/bin/ssh-print; then ok "/usr/local/bin/ssh-print up to date"
  elif [ $CHECK = 1 ]; then note "would install /usr/local/bin/ssh-print"
  else install -m 755 "$HERE/ssh-print" /usr/local/bin/ssh-print; ok "installed /usr/local/bin/ssh-print"; CHANGED=1; fi
else ok "no print account (phone printing not set up; see docs/PRINTERS.md)"; fi

# ------------------------------------------------------------------ 5
step "Admin user: $ADMIN"
for g in sudo docker; do
  if id -nG "$ADMIN" | tr ' ' '\n' | grep -qx "$g"; then ok "in group $g"
  elif [ $CHECK = 1 ]; then note "would add $ADMIN to $g"
  else usermod -aG "$g" "$ADMIN"; did "added $ADMIN to $g"; fi
done
AH=$(getent passwd "$ADMIN" | cut -d: -f6)
# Claude Code for the machine account while it's turned on ([agents] claude, on unless
# `claude = false`; a config that doesn't load yet counts as on). Turned off, a copy already
# there is left as it is.
claude_on=on; rc=0
TINYGUY_CONFIG=/etc/tinyguy/config.toml "$TG" __agent-on claude 2>/dev/null || rc=$?
if [ $rc = 1 ]; then claude_on=off; fi
if [ "$claude_on" = off ]; then ok "Claude Code is turned off ([agents] claude = false): not installed for $ADMIN"
elif [ -x "$AH/.local/bin/claude" ]; then ok "Claude Code $(su - "$ADMIN" -c '~/.local/bin/claude --version' 2>/dev/null | head -1)"
elif [ $CHECK = 1 ]; then note "would install Claude Code for $ADMIN"
else su - "$ADMIN" -c 'curl -fsSL https://claude.ai/install.sh | bash' >/dev/null 2>&1; did "installed Claude Code for $ADMIN"; fi
if grep -qs '.local/bin' "$AH/.bashrc"; then ok "~/.local/bin on PATH"
elif [ $CHECK = 0 ]; then echo 'export PATH="$HOME/.local/bin:$PATH"' >> "$AH/.bashrc"; did "added ~/.local/bin to PATH"; fi

# ------------------------------------------------------------------ 6
step "Firmware"
fwupdmgr refresh --force >/dev/null 2>&1 || true
# Nothing (or not JSON) from fwupdmgr means nothing pending.
pending=$(fwupdmgr get-updates --no-unreported-check --json 2>/dev/null \
  | jq -r '.Devices[]? | "\(.Name) \(.Version) -> \([.Releases[]?.Version][0] // "?")"' 2>/dev/null || true)
if [ -z "$pending" ]; then ok "no firmware updates pending"
elif [ $FIRMWARE = 1 ] && [ $CHECK = 0 ]; then
  fwupdmgr update -y --no-reboot-check --no-unreported-check >/dev/null 2>&1 && did "installed firmware updates (apply at next cold boot):" && printf '      %s\n' "$pending"
else note "firmware updates available (run with --firmware):"; printf '      %s\n' "$pending"; fi

# ------------------------------------------------------------------ 7
step "Firewall"
if ! tailscale ip -4 >/dev/null 2>&1; then
  note "Tailscale isn't up yet: firewall NOT enabled (it would only leave Tailscale in). Run again after tailscale up."
else
  want="tailscale0 41641/udp"
  st=$(ufw status verbose 2>/dev/null || true)
  if grep -q "Status: active" <<<"$st" && grep -q "deny (incoming)" <<<"$st" && grep -q "on tailscale0" <<<"$st" && grep -q "41641/udp" <<<"$st"; then
    if grep -q "8631/tcp" <<<"$st"; then
      ok "ufw: only tailscale0 (+41641/udp) gets in, and AirPrint (8631/tcp) from private addresses (docs/PRINTERS.md)"
    else ok "ufw: only tailscale0 (+41641/udp) gets in"; fi
  elif [ $CHECK = 1 ]; then note "would enable ufw: deny incoming, allow $want"
  else
    ufw default deny incoming >/dev/null; ufw default allow outgoing >/dev/null
    ufw allow in on tailscale0 comment "tailnet only" >/dev/null
    ufw allow 41641/udp comment "tailscale direct" >/dev/null
    ufw --force enable >/dev/null; systemctl enable -q ufw
    did "ufw enabled: only tailscale0 (+41641/udp) gets in"
  fi
fi

# ------------------------------------------------------------------ 8
# Exit node: tailnet devices can send their internet traffic out through this
# machine. IPv6 forwarding makes the kernel ignore router advertisements unless
# accept_ra=2, which would cost this machine its own IPv6 address: set that first.
EXIT_SYSCTL=/etc/sysctl.d/95-tinyguy-exit-node.conf
[ -f "$EXIT_SYSCTL" ] && EXITNODE=1
if [ $EXITNODE = 1 ]; then
  step "Exit node"
  ra=""
  for path in /sys/class/net/*; do
    i=${path##*/}; [ -e "$path/device" ] || continue          # physical interfaces only
    ra+="net.ipv6.conf.$i.accept_ra = 2"$'\n'
  done
  install_text "$EXIT_SYSCTL" 644 <<EOF && sysctl -q -p "$EXIT_SYSCTL" || true
# Tiny Guy setup/base.sh --exit-node: forward for Tailscale exit-node use.
# accept_ra = 2 first: with forwarding on, the kernel otherwise drops the router's
# advertisements and this machine loses its own IPv6 address and route.
net.ipv6.conf.all.accept_ra = 2
net.ipv6.conf.default.accept_ra = 2
${ra}net.ipv4.ip_forward = 1
net.ipv6.conf.all.forwarding = 1
EOF
  if tailscale debug prefs 2>/dev/null | grep -q '"::/0"'; then ok "advertised as a Tailscale exit node"
  elif [ $CHECK = 1 ]; then note "would advertise this machine as an exit node"
  elif tailscale ip -4 >/dev/null 2>&1; then
    tailscale set --advertise-exit-node && did "advertised as an exit node: approve it in the Tailscale admin console (Machines, this machine, Edit route settings, Use as exit node)"
  else note "Tailscale isn't up yet: run again after tailscale up"; fi
fi

printf '\n%s\n' "$([ $CHECK = 1 ] && echo '(check only: nothing was changed)' || { [ $CHANGED = 1 ] && echo 'Done: changes made (above).' || echo 'Done: everything was already in place.'; })"
