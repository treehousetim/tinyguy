#!/bin/bash
# shellcheck disable=SC2088  # "~" in messages is for people, not expansion
# Set up a freshly installed Debian 13 machine from your Mac (or any computer with SSH):
# runs setup/install-tinyguy.sh on it as root, over SSH. Run it again after any stop or
# failure: every step checks what's already done.
#
#   setup/new-machine.sh <address> [--key <file>] [--ssh-name <name>] [-- <installer options>]
#
#   <address>          how to reach it now: its LAN IP (or its tailnet IP once it has one)
#   --key <file>       the private key root accepts (the USB stick's: build-usb.sh --key
#                      <file>.pub). Default: your SSH agent and ~/.ssh/config.
#   --ssh-name <name>  add `Host <name>` (its tailnet address, user root) to ~/.ssh/config
#   -- <options>       passed to the installer: --domain, --dns-provider, --repo, --ref, …
#                      (setup/install-tinyguy.sh --help). Without them it asks.
#
# The installer asks its questions here, prints the Tailscale login link and waits for
# you to approve it, and asks for the DNS provider's credentials without showing them.
# At the end this script shows the root password from a USB install, when there is one.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
ADDR=${1:-}
if [ -z "$ADDR" ]; then sed -n '3,18p' "$0"; exit 2; fi
shift
KEY=; SSHNAME=; PASS=()
while [ $# -gt 0 ]; do
  case "$1" in
    --key) KEY=${2:?}; shift ;;
    --ssh-name) SSHNAME=${2:?}; shift ;;
    --) shift; PASS=("$@"); break ;;
    *) echo "unknown option $1 (installer options go after --)" >&2; exit 2 ;;
  esac
  shift
done
[[ -z $SSHNAME || $SSHNAME =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$ ]] || { echo "Bad --ssh-name." >&2; exit 2; }

bold=$(printf '\033[1m'); green=$(printf '\033[32m'); yellow=$(printf '\033[33m'); off=$(printf '\033[0m')
step() { printf '\n%s==> %s%s\n' "$bold" "$*" "$off"; }
ok()   { printf '  %s✓%s %s\n' "$green" "$off" "$*"; }
todo() { printf '  %s•%s %s\n' "$yellow" "$off" "$*"; }
SSH=(ssh -o ConnectTimeout=10 -o StrictHostKeyChecking=accept-new)
[ -n "$KEY" ] && SSH+=(-i "$KEY" -o IdentitiesOnly=yes)
r() { "${SSH[@]}" -o BatchMode=yes "root@$ADDR" "$@"; }

step "1. Reach it"
r true || { echo "Can't log in as root@$ADDR${KEY:+ with $KEY}." >&2; exit 1; }
ok "root@$ADDR ($(r hostname))"

step "2. The installer (on the machine, as root)"
r 'cat > /root/install-tinyguy.sh' < "$HERE/install-tinyguy.sh"
"${SSH[@]}" -t "root@$ADDR" bash /root/install-tinyguy.sh "${PASS[@]+"${PASS[@]}"}"

step "3. Left for you"
TSIP=$(r 'tailscale ip -4 2>/dev/null | head -1' || true)
if [ -n "$SSHNAME" ] && [ -n "$TSIP" ]; then
  if grep -qE "^Host $SSHNAME\$" ~/.ssh/config 2>/dev/null; then
    ok "~/.ssh/config has Host $SSHNAME (not changed; check it points at $TSIP)"
  else
    {
      printf '\nHost %s\n    HostName %s\n    User root\n' "$SSHNAME" "$TSIP"
      [ -n "$KEY" ] && printf '    IdentityFile %s\n    IdentitiesOnly yes\n' "$KEY"
    } >> ~/.ssh/config
    ok "added Host $SSHNAME → $TSIP to ~/.ssh/config"
  fi
fi
[ -n "$TSIP" ] && todo "Tailscale admin console: turn off key expiry for this machine"
if pw=$(r 'cat /root/ROOT-PASSWORD.txt 2>/dev/null') && [ -n "$pw" ]; then
  todo "Root password (the keyboard login when the network is down): $pw"
  todo "  save it in your password manager, then: ssh root@${TSIP:-$ADDR} rm /root/ROOT-PASSWORD.txt"
fi
todo "Cold power-cycle test: ssh root@${TSIP:-$ADDR} poweroff, press the power button, check it comes back"
