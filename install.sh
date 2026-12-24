#!/bin/bash
# shellcheck disable=SC2088  # "~" in messages is for people, not expansion
# Tiny Guy's installer. Run it as the machine account (admin_account in the
# config, "tinyguy"); it uses sudo where needed:
#
#   ./install.sh            install or update everything; safe to run again
#   ./install.sh --check    only report what would change and whether things are healthy
#   ./install.sh --machine <name>
#                           use config/<name>.toml on this machine (saved in
#                           /etc/tinyguy/machine). Only for machines without
#                           /etc/tinyguy/config.toml; that file is copied there.
#                           Without it: /etc/tinyguy/config.toml, the saved machine,
#                           or config/projects.toml.
#
# What it does, in order (each step skips itself when already done):
#   1. builds bin/tinyguy (setup/build-tinyguy.sh) and checks prerequisites (Tailscale up,
#      Docker, Python 3.11+ for plugins, tmux, Claude Code while it's on)
#   2. installs ttyd (pinned version, SHA-256 verified) to /usr/local/bin
#   3. writes /etc/edge/edge.env (tailnet addresses, domain) and edge/.env (which Caddy
#      DNS module to build, which credentials file to pass), and checks the DNS
#      provider's credentials file, /etc/edge/dns.env (or /etc/edge/do.env on a
#      DigitalOcean machine); the credentials are never in this repository
#   4. installs the systemd units from systemd/, filling in your user and paths
#   5. links bin/dev as ~/.local/bin/dev and /usr/local/bin/dev, and bin/tg-run as
#      /usr/local/bin/tg-run (both for everyone), and
#      /opt/tinyguy/core to this checkout (where plugins find tinyguy.pluginapi, in lib/); makes
#      /opt/tinyguy/bin (plugins' commands) and puts it at the end of people's PATH
#      (/etc/profile.d/tinyguy-plugins.sh; never root's or the machine account's); removes
#      other links in /usr/local/bin to bin/tg-* or into /opt/tinyguy/plugins
#   6. `dev sync`: the dashboard's HTTPS route from this machine's config file
#   7. (re)starts the edge Caddy, the dashboard, the admin terminal and the account helper
#   8. checks the dashboard answers on the tailnet
set -euo pipefail

REPO=$(cd "$(dirname "$(readlink -f "$0")")" && pwd)
TTYD_VERSION=1.7.7
declare -A TTYD_SHA256=(
  [x86_64]=8a217c968aba172e0dbf3f34447218dc015bc4d5e59bf51db2f2cd12b7be4f55
  [aarch64]=b38acadd89d1d396a0f5649aa52c539edbad07f4bc7348b27b4f4b7219dd4165
)
CHECK=0; MACHINE=
while [ $# -gt 0 ]; do
  case "$1" in
    --check) CHECK=1 ;;
    --machine) MACHINE=${2:?--machine needs a name, e.g. --machine office}; shift ;;
    --machine=*) MACHINE=${1#--machine=} ;;
    *) printf 'usage: %s [--check] [--machine <name>]\n' "$0" >&2; exit 2 ;;
  esac
  shift
done
if [ -n "$MACHINE" ]; then
  [[ $MACHINE =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$ ]] && [ -f "$REPO/config/$MACHINE.toml" ] \
    || { printf 'No config/%s.toml in %s\n' "$MACHINE" "$REPO" >&2; exit 2; }
  # This run uses it straight away; step 3 saves it for everything else.
  export TINYGUY_CONFIG="$REPO/config/$MACHINE.toml"
fi

bold=$'\e[1m'; green=$'\e[32m'; yellow=$'\e[33m'; red=$'\e[31m'; off=$'\e[0m'
step() { printf '\n%s==> %s%s\n' "$bold" "$*" "$off"; }
ok()   { printf '  %s✓%s %s\n' "$green" "$off" "$*"; }
note() { printf '  %s•%s %s\n' "$yellow" "$off" "$*"; }
die()  { printf '  %s✗ %s%s\n' "$red" "$*" "$off" >&2; exit 1; }
doit() { if [ $CHECK = 1 ]; then note "would run: $*"; else "$@"; fi; }

[ "$(id -u)" != 0 ] || die "Run this as your normal user, not root (it uses sudo itself)."

# ------------------------------------------------------------------ 1
step "Prerequisites"
# Tiny Guy's program, built from this checkout (an upgrade has built it already: then
# this finds it up to date). --check changes nothing: it needs one built before.
TG=$REPO/bin/tinyguy
if [ $CHECK = 1 ]; then
  out=$("$REPO/setup/build-tinyguy.sh" --check 2>&1) || die "${out#NOT OK: }"
  case $out in ok\ *) ok "${out#ok }" ;; *) note "$out" ;; esac
  [ -x "$TG" ] || die "bin/tinyguy isn't built: run ./install.sh without --check (or setup/build-tinyguy.sh)"
else
  out=$("$REPO/setup/build-tinyguy.sh" 2>&1) || die "${out//$'\n'/; }"
  ok "${out#ok }"
fi
command -v tailscale >/dev/null || die "Tailscale isn't installed."
IP4=$(tailscale ip -4 2>/dev/null | head -1); IP6=$(tailscale ip -6 2>/dev/null | head -1)
[ -n "$IP4" ] && [ -n "$IP6" ] || die "Tailscale isn't up (no tailnet address)."
# jq reads the JSON the scripts get from other programs (tailscale, the plugins' state,
# Caddy's log); setup/base.sh installs it.
command -v jq >/dev/null || die "jq is needed: sudo apt install jq"
FQDN=$(tailscale status --json --peers=false | jq -r '.Self.DNSName | rtrimstr(".")')
ok "tailnet: $IP4  $IP6  $FQDN"
command -v docker >/dev/null && docker compose version >/dev/null 2>&1 || die "Docker with the compose plugin is needed."
id -nG | tr ' ' '\n' | grep -qx docker || note "you're not in the docker group; using sudo for docker"
# Plugins' programs use the Python plugin API (lib/tinyguy/pluginapi.py), which reads the
# config with tomllib.
python3 -c 'import sys; sys.exit(sys.version_info < (3, 11))' || die "Python 3.11+ is needed (tomllib, for plugins)."
command -v tmux >/dev/null || die "tmux is needed: sudo apt install tmux"
CONFIG=$("$TG" render path) || die "this machine's config doesn't load."
# Claude Code only while it's turned on ([agents] claude; none of the agents is required).
if "$TG" __agent-on claude; then
  [ -x "$HOME/.local/bin/claude" ] || die "Claude Code isn't installed at ~/.local/bin/claude (setup/base.sh installs it; or turn it off: [agents] claude = false)."
  HAVE_CLAUDE=", claude"
else
  HAVE_CLAUDE=""
fi
DOMAIN=$("$TG" render domain) || die "$CONFIG doesn't load."
DASH_HOST=$("$TG" render dashboard-host)
read -r _ ADMIN_ACCOUNT < <("$TG" render users)
# Where the dashboard and the web terminals listen: Unix sockets in folders only their
# own account (and root, so the edge Caddy) can open; other accounts on the machine
# must not reach them.
LISTEN_ENV=$(printf 'TINYGUY_DASHBOARD_LISTEN=unix:/run/tinyguy-dashboard/dashboard.sock\nTTYD_BIND=-i /run/tinyguy-term/%s/ttyd.sock\n' "$USER")
UPSTREAMS=$(printf 'DASH_UPSTREAM=unix//run/tinyguy-dashboard/dashboard.sock\nADMIN_TERM_UPSTREAM=unix//run/tinyguy-term/%s/ttyd.sock\nTERM_UPSTREAM=unix//run/tinyguy-term/{http.request.header.X-Tinyguy-User}/ttyd.sock' "$USER")
ok "docker, python3, tmux${HAVE_CLAUDE}; $(basename "$CONFIG") ok (domain $DOMAIN, dashboard $DASH_HOST)"
# The edge stack reads the DNS credentials file (root, 600) as an env_file, which the docker
# CLI opens itself: always through sudo, even for members of the docker group.
DOCKER=(sudo docker)

# ------------------------------------------------------------------ 2
step "ttyd $TTYD_VERSION"
arch=$(uname -m)
want=${TTYD_SHA256[$arch]:-}; [ -n "$want" ] || die "No pinned ttyd build for $arch."
if [ -x /usr/local/bin/ttyd ] && [ "$(sha256sum /usr/local/bin/ttyd | cut -d' ' -f1)" = "$want" ]; then
  ok "already installed"
elif [ $CHECK = 1 ]; then
  note "would download ttyd $TTYD_VERSION ($arch) and verify SHA-256 $want"
else
  tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
  curl -fsSL -o "$tmp/ttyd" "https://github.com/tsl0922/ttyd/releases/download/$TTYD_VERSION/ttyd.$arch"
  got=$(sha256sum "$tmp/ttyd" | cut -d' ' -f1)
  [ "$got" = "$want" ] || die "ttyd checksum mismatch (got $got). Not installing."
  sudo install -m 755 "$tmp/ttyd" /usr/local/bin/ttyd
  ok "installed /usr/local/bin/ttyd (checksum verified)"
fi

# ------------------------------------------------------------------ 3
step "Settings outside the repository (/etc/edge, /etc/tinyguy, edge/.env)"
if [ -n "$MACHINE" ]; then
  if [ "$(cat /etc/tinyguy/machine 2>/dev/null)" = "$MACHINE" ]; then ok "/etc/tinyguy/machine: $MACHINE"
  elif [ $CHECK = 1 ]; then note "would save the machine name ($MACHINE) in /etc/tinyguy/machine"
  else
    sudo install -d -m 755 /etc/tinyguy
    printf '%s\n' "$MACHINE" | sudo tee /etc/tinyguy/machine >/dev/null
    ok "saved /etc/tinyguy/machine: $MACHINE (config/$MACHINE.toml)"
  fi
fi
# This machine's config lives in /etc/tinyguy/config.toml (outside the repository). A
# machine set up with a file in config/ gets that file copied there, and its groups'
# hand-written files (workspaces/<name>/) copied to /etc/tinyguy/workspaces/.
if [ -f /etc/tinyguy/config.toml ]; then ok "/etc/tinyguy/config.toml (this machine's config)"
elif [ $CHECK = 1 ]; then note "would copy $CONFIG to /etc/tinyguy/config.toml"
else
  sudo install -d -m 755 /etc/tinyguy
  sudo install -m 644 "$CONFIG" /etc/tinyguy/config.toml
  ok "copied ${CONFIG#"$REPO"/} to /etc/tinyguy/config.toml (this machine's config; edit it there)"
  # A new machine: cleanup is on (Settings → Machine → Cleanup). A machine upgraded from a
  # release before it has no /var/lib/tinyguy/cleanup.json, which is off (internal/cleanup).
  if out=$(sudo "$TG" cleanup fresh 2>&1); then ok "$out"
  else note "NOT OK: $out"; fi
  if [ -d "$REPO/workspaces" ] && [ ! -d /etc/tinyguy/workspaces ]; then
    sudo cp -a "$REPO/workspaces" /etc/tinyguy/workspaces && sudo chown -R root:root /etc/tinyguy/workspaces
    ok "copied workspaces/ to /etc/tinyguy/workspaces"
  fi
  CONFIG=/etc/tinyguy/config.toml
fi
doit sudo install -d -m 755 /etc/edge
if ! sudo test -f /etc/edge/do.env && sudo test -f /etc/caddy/do.env; then
  if [ $CHECK = 1 ]; then note "would move /etc/caddy/do.env to /etc/edge/do.env"
  else
    sudo install -m 600 /etc/caddy/do.env /etc/edge/do.env && sudo rm -f /etc/caddy/do.env
    sudo rmdir /etc/caddy 2>/dev/null || true
    ok "moved the DigitalOcean token to /etc/edge/do.env"
  fi
fi
# The DNS provider ([dns] in the config; DigitalOcean without it): the Caddy module the
# edge image is built with, and the credentials file Caddy gets (/etc/edge/dns.env, or
# /etc/edge/do.env on a DigitalOcean machine without dns.env).
render() { "$TG" render "$@"; }
DNS_PROVIDER=$(render dns-provider) || die "$CONFIG: [dns] doesn't load."
DNS_MODULE=$(render dns-module)
DNS_ENV_FILE=$(render dns-env-file)
read -ra DNS_VARS < <(render dns-env-vars)
if [ $CHECK = 1 ] && [ "$DNS_PROVIDER" = digitalocean ] && ! sudo test -f /etc/edge/dns.env \
   && ! sudo test -f /etc/edge/do.env && sudo test -f /etc/caddy/do.env; then
  DNS_ENV_FILE=/etc/edge/do.env   # where a real run moves it (above)
elif ! sudo test -f "$DNS_ENV_FILE"; then
  die "No DNS credentials for $DNS_PROVIDER. Create $DNS_ENV_FILE (root, 600) with: ${DNS_VARS[*]/%/=...} (see README, DNS providers)."
else
  missing=()
  for v in "${DNS_VARS[@]}"; do sudo grep -qE "^[[:space:]]*$v=.+" "$DNS_ENV_FILE" || missing+=("$v"); done
  [ ${#missing[@]} = 0 ] || die "$DNS_ENV_FILE doesn't set ${missing[*]} ($DNS_PROVIDER; see README, DNS providers)."
  ok "$DNS_ENV_FILE has the $DNS_PROVIDER credentials (${DNS_VARS[*]:-no variables named in caddy_dns})"
fi
# docker compose reads edge/.env for the paths it mounts (your home), the DNS module it
# builds Caddy with (a changed module rebuilds the image: `up -d --build` in step 7) and
# the credentials file it passes to Caddy.
edge_dotenv=$(printf 'EDGE_HOME=%s\nDNS_MODULE=%s\nDNS_ENV_FILE=%s' "$HOME" "$DNS_MODULE" "$DNS_ENV_FILE")
if [ "$(cat "$REPO/edge/.env" 2>/dev/null)" = "$edge_dotenv" ]; then ok "edge/.env up to date"
elif [ $CHECK = 1 ]; then note "would write edge/.env (EDGE_HOME=$HOME, DNS_MODULE=$DNS_MODULE, DNS_ENV_FILE=$DNS_ENV_FILE)"
else printf '%s\n' "$edge_dotenv" > "$REPO/edge/.env"; ok "wrote edge/.env (DNS_MODULE=$DNS_MODULE, DNS_ENV_FILE=$DNS_ENV_FILE)"; fi
edge_env=$(printf 'TAILNET_IP4=%s\nTAILNET_IP6=%s\nTAILNET_FQDN=%s\nSITE_DOMAIN=%s\n%s\n' "$IP4" "$IP6" "$FQDN" "$DOMAIN" "$UPSTREAMS")
if [ "$(cat /etc/tinyguy/listen.env 2>/dev/null)" = "$LISTEN_ENV" ]; then ok "/etc/tinyguy/listen.env up to date"
elif [ $CHECK = 1 ]; then note "would write /etc/tinyguy/listen.env (where the dashboard and terminals listen)"
else sudo install -d -m 755 /etc/tinyguy; printf '%s\n' "$LISTEN_ENV" | sudo tee /etc/tinyguy/listen.env >/dev/null; ok "wrote /etc/tinyguy/listen.env"; fi
# The edge container mounts these; make sure they exist before it starts.
[ $CHECK = 1 ] || sudo install -d -m 755 /run/tinyguy-dashboard /run/tinyguy-term
if [ "$(sudo cat /etc/edge/edge.env 2>/dev/null)" = "$edge_env" ]; then ok "/etc/edge/edge.env up to date"
else [ $CHECK = 1 ] && note "would write /etc/edge/edge.env" || { printf '%s\n' "$edge_env" | sudo tee /etc/edge/edge.env >/dev/null; ok "wrote /etc/edge/edge.env"; }; fi
if [ -d /opt/edge/data ] && [ ! -d /var/lib/edge-caddy/data ]; then
  if [ $CHECK = 1 ]; then note "would copy the existing certificate from /opt/edge to /var/lib/edge-caddy"
  else
    sudo install -d -m 700 /var/lib/edge-caddy
    sudo cp -a /opt/edge/data /opt/edge/config /var/lib/edge-caddy/
    ok "kept the existing certificate (copied from /opt/edge)"
  fi
else
  doit sudo install -d -m 700 /var/lib/edge-caddy/data /var/lib/edge-caddy/config
fi

# ------------------------------------------------------------------ 4
step "systemd units"
changed=0
for f in "$REPO"/systemd/*.service "$REPO"/systemd/*.timer; do
  dst=/etc/systemd/system/$(basename "$f")
  text=$(sed -e "s#@USER@#$USER#g" -e "s#@HOME@#$HOME#g" -e "s#@REPO@#$REPO#g" "$f")
  if [ "$(cat "$dst" 2>/dev/null)" = "$text" ]; then ok "$(basename "$f") up to date"; continue; fi
  if [ $CHECK = 1 ]; then note "would install $dst"; else printf '%s\n' "$text" | sudo tee "$dst" >/dev/null; ok "installed $dst"; changed=1; fi
done
# Per-person units (systemd --user; every account gets them): Remote Control per copy.
for f in "$REPO"/systemd/user/*.service; do
  dst=/etc/systemd/user/$(basename "$f")
  text=$(sed -e "s#@REPO@#$REPO#g" "$f")
  if [ "$(cat "$dst" 2>/dev/null)" = "$text" ]; then ok "user unit $(basename "$f") up to date"; continue; fi
  if [ $CHECK = 1 ]; then note "would install $dst"; else sudo install -d -m 755 /etc/systemd/user; printf '%s\n' "$text" | sudo tee "$dst" >/dev/null; ok "installed $dst"; user_units_changed=1; fi
done
# Everyone whose own systemd is running picks the change up now.
if [ "${user_units_changed:-0}" = 1 ]; then
  for u in $(loginctl list-users --no-legend 2>/dev/null | awk '{print $2}'); do
    [ "$u" = root ] || sudo systemctl --user -M "$u@" daemon-reload 2>/dev/null || true
  done
  ok "reloaded everyone's user units"
fi
[ $changed = 1 ] && sudo systemctl daemon-reload
# The machine's own sites and Claude sessions (tinyguy-site@, claude-rc@) were for
# single-user boxes, gone since every box is multi-user: people's copies have their own
# (tinyguy-serve@, tinyguy-rc@). Stop any left running and remove the units.
old_units=()
for u in tinyguy-site@.service claude-rc@.service; do [ -f "/etc/systemd/system/$u" ] && old_units+=("$u"); done
if [ ${#old_units[@]} -gt 0 ]; then
  if [ $CHECK = 1 ]; then note "would stop and remove ${old_units[*]} (per-machine site units, which tinyguy doesn't use)"
  else
    mapfile -t running < <(systemctl list-units --all --plain --no-legend 'tinyguy-site@*' 'claude-rc@*' | awk '{print $1}')
    [ ${#running[@]} = 0 ] || sudo systemctl disable --now "${running[@]}" >/dev/null 2>&1 || true
    # (with the email alert drop-in internal/mail gave each)
    for u in "${old_units[@]}"; do sudo rm -rf "/etc/systemd/system/$u" "/etc/systemd/system/$u.d"; done
    rm -f "$HOME/.local/state/tinyguy/sites.caddy"
    sudo systemctl daemon-reload
    ok "removed ${old_units[*]} (per-machine site units, which tinyguy doesn't use)"
  fi
fi

# ------------------------------------------------------------------ 5
step "dev command"
mkdir -p "$HOME/.local/bin"
if [ "$(readlink -f "$HOME/.local/bin/dev" 2>/dev/null)" = "$REPO/bin/dev" ]; then ok "~/.local/bin/dev → bin/dev"
elif [ $CHECK = 1 ]; then note "would link ~/.local/bin/dev → bin/dev"
else ln -sfn "$REPO/bin/dev" "$HOME/.local/bin/dev"; ok "linked ~/.local/bin/dev → bin/dev"; fi
# Everyone gets dev (for their own copies: dev status, dev up <copy>, ...).
if [ "$(readlink -f /usr/local/bin/dev 2>/dev/null)" = "$REPO/bin/dev" ]; then ok "/usr/local/bin/dev → bin/dev (for everyone)"
elif [ $CHECK = 1 ]; then note "would link /usr/local/bin/dev → bin/dev"
else sudo ln -sfn "$REPO/bin/dev" /usr/local/bin/dev; ok "linked /usr/local/bin/dev → bin/dev (for everyone)"; fi
if [ "$(readlink -f /usr/local/bin/tg-run 2>/dev/null)" = "$REPO/bin/tg-run" ]; then ok "/usr/local/bin/tg-run → bin/tg-run (for everyone)"
elif [ $CHECK = 1 ]; then note "would link /usr/local/bin/tg-run → bin/tg-run"
else sudo ln -sfn "$REPO/bin/tg-run" /usr/local/bin/tg-run; ok "linked /usr/local/bin/tg-run → bin/tg-run (for everyone)"; fi
# Plugins (internal/plugins): installed in /opt/tinyguy/plugins (root's); their programs
# find Tiny Guy's plugin API (lib/tinyguy/pluginapi.py) through /opt/tinyguy/core -> this checkout.
if [ "$(readlink /opt/tinyguy/core 2>/dev/null)" = "$REPO" ]; then ok "/opt/tinyguy/core → $REPO"
elif [ $CHECK = 1 ]; then note "would link /opt/tinyguy/core → $REPO"
else
  sudo install -d -m 755 -o root -g root /opt/tinyguy /opt/tinyguy/plugins
  sudo ln -sfn "$REPO" /opt/tinyguy/core; ok "linked /opt/tinyguy/core → $REPO (plugins use its lib/)"
fi
# Plugins' commands (tg-*) are links in /opt/tinyguy/bin, which is last on people's PATH
# only: never on root's, sudo's or this account's, so a plugin can't stand in for a program
# they run. (The terminals add it too: systemd/tinyguy-term@.service, bin/claude-shell.)
if [ $CHECK = 1 ]; then note "would make /opt/tinyguy/bin and /etc/profile.d/tinyguy-plugins.sh"
else
  sudo install -d -m 755 -o root -g root /opt/tinyguy/bin
  # shellcheck disable=SC2016  # $PATH and $(id -un) are for the profile script, written as they are
  profile=$(printf '%s\n' \
    "# Tiny Guy (install.sh): plugins' commands, last on PATH, for people only (not root, not $USER)." \
    "case \"\$(id -un 2>/dev/null)\" in" \
    "  root|$USER) ;;" \
    '  *) case ":$PATH:" in *:/opt/tinyguy/bin:*) ;; *) PATH="$PATH:/opt/tinyguy/bin"; export PATH ;; esac ;;' \
    "esac")
  if [ "$(cat /etc/profile.d/tinyguy-plugins.sh 2>/dev/null)" = "$profile" ]; then ok "/etc/profile.d/tinyguy-plugins.sh"
  else printf '%s\n' "$profile" | sudo tee /etc/profile.d/tinyguy-plugins.sh >/dev/null
    sudo chmod 644 /etc/profile.d/tinyguy-plugins.sh; ok "wrote /etc/profile.d/tinyguy-plugins.sh"; fi
fi
# Links in /usr/local/bin that a plugin's command must never be: the tg-* links into bin/
# from before agent messaging was a plugin, and any link into /opt/tinyguy/plugins.
for l in /usr/local/bin/*; do
  [ -L "$l" ] || continue
  target=$(readlink "$l")
  case $target in
    "$REPO/bin/tg-run") ;;  # Tiny Guy's own (above)
    "$REPO/bin/tg-"*|/opt/tinyguy/plugins/*)
      if [ $CHECK = 1 ]; then note "would remove $l (→ $target)"
      else sudo rm -f "$l"; ok "removed $l (→ $target): plugins' commands are in /opt/tinyguy/bin"; fi ;;
  esac
done
# A plugin someone asked for (migration 0001, the installer's --agent-messaging) is offered to
# an admin in Settings → Plugins once its source has been checked: check now, so the
# offer is there straight after an install or an upgrade, including one run by an older
# release's upgrader (which doesn't do this itself). With [upgrade] auto = true it is installed.
if [ $CHECK = 0 ] && sudo jq -e '.pending | . != null and . != false and . != [] and . != {} and . != ""' /var/lib/tinyguy/plugins.json >/dev/null 2>&1; then
  if sudo "$TG" pluginjob requests 2>&1 | sed 's/^/  /'; then :
  else note "couldn't check the plugin sources for the requested plugins: Settings → Plugins → Check now"; fi
fi
# The old shell hook (shell/dev-env.sh: a machine site's settings inside its folder) is gone.
if grep -qF 'shell/dev-env.sh" ]' "$HOME/.bashrc" 2>/dev/null; then
  if [ $CHECK = 1 ]; then note "would remove the unused dev-env hook from ~/.bashrc"
  else
    rc=$(grep -vF 'shell/dev-env.sh" ]' "$HOME/.bashrc"); printf '%s\n' "$rc" > "$HOME/.bashrc"
    ok "removed the unused dev-env hook from ~/.bashrc"
  fi
fi

# ------------------------------------------------------------------ 6
step "dev sync"
if [ $CHECK = 1 ]; then note "would run: dev sync"
else "$TG" render sync | sed 's/^/  /'; fi

# ------------------------------------------------------------------ 7
step "Services"
if [ $CHECK = 0 ]; then
  "${DOCKER[@]}" compose -f "$REPO/edge/compose.yml" up -d --build --quiet-pull 2>&1 | grep -vE '^\s*$' | tail -3 | sed 's/^/  /'
  # Caddy stops when its config doesn't load (e.g. a DNS credential it rejects); Docker then
  # restarts it over and over. A reload answers only when it's up with a config.
  # A Caddy started with an older Caddyfile may listen for reloads elsewhere (its admin
  # address is in the file): when reloading fails, restart it once.
  edge_ok=0
  for i in 1 2 3 4 5 6 7 8 9 10; do
    "${DOCKER[@]}" compose -f "$REPO/edge/compose.yml" exec -T caddy caddy reload --config /etc/caddy/Caddyfile >/dev/null 2>&1 && { edge_ok=1; break; }
    [ $i = 2 ] && "${DOCKER[@]}" compose -f "$REPO/edge/compose.yml" restart caddy >/dev/null 2>&1
    sleep 2
  done
  if [ $edge_ok = 1 ]; then ok "edge Caddy running"
  else
    note "NOT OK: the edge Caddy isn't running. Its last error:"
    "${DOCKER[@]}" compose -f "$REPO/edge/compose.yml" logs --no-log-prefix caddy 2>&1 | grep '"level":"error"' | tail -1 \
      | jq -r '"    " + ((.error // .msg // "") | .[-400:])' 2>/dev/null || true
  fi
  sudo systemctl enable --now tinyguy-dashboard.service tinyguy-term.service >/dev/null 2>&1
  sudo systemctl enable --now tinyguy-github-recheck.timer >/dev/null 2>&1 && ok "daily GitHub token recheck scheduled"
  # Daily; it does nothing while cleanup is off (Settings → Machine → Cleanup).
  sudo systemctl enable --now tinyguy-cleanup.timer >/dev/null 2>&1 && ok "daily cleanup scheduled (it runs while cleanup is on)"
  # The copy sites' routes, in this release's form (sign-in, header rules), then Caddy reloads.
  if sudo "$TG" provision routes; then ok "copy site routes written"
  else note "NOT OK: couldn't write the copy site routes"; fi
  sudo systemctl enable --now tinyguy-upgrade.timer >/dev/null 2>&1 && ok "daily release check scheduled"
  sudo systemctl restart tinyguy-dashboard.service tinyguy-term.service
  # An inbox watcher (bridge-inbox) was part of tinyguy until v1.2.0: remove it from machines that have it.
  if [ -f /etc/systemd/system/bridge-inbox.service ]; then
    sudo systemctl disable --now bridge-inbox.service >/dev/null 2>&1 || true
    sudo rm -f /etc/systemd/system/bridge-inbox.service && sudo systemctl daemon-reload
    ok "removed bridge-inbox (not part of tinyguy)"
  fi
  ok "tinyguy-dashboard and tinyguy-term running"
  # Runs only while AirPrint is on for a printer (docs/PRINTERS.md).
  sudo systemctl try-restart tinyguy-airprint.service >/dev/null 2>&1 || true
  [ "$USER" = "$ADMIN_ACCOUNT" ] || note "admin_account is $ADMIN_ACCOUNT but you're $USER: run install.sh as $ADMIN_ACCOUNT"
  sudo groupadd -f dev
  # People's terminals run bin/claude-term from this repository: let them pass
  # through this home folder (711: no listing; private files stay private).
  [ "$(stat -c %a "$HOME")" = 711 ] || { chmod 711 "$HOME"; ok "home folder 711 (others may reach $REPO, not list $HOME)"; }
  # People's terminals pick up a changed unit file (where they listen) too.
  mapfile -t terms < <(systemctl list-units --plain --no-legend 'tinyguy-term@*.service' | awk '{print $1}')
  [ ${#terms[@]} = 0 ] || { sudo systemctl restart "${terms[@]}"; ok "restarted ${#terms[@]} personal terminal(s)"; }
  sudo systemctl enable --now tinyguy-provision.service >/dev/null 2>&1
  sudo systemctl restart tinyguy-provision.service
  ok "account helper running (tinyguy-provision)"
else
  note "would (re)start the edge Caddy, tinyguy-dashboard, tinyguy-term and tinyguy-provision"
fi

# ------------------------------------------------------------------ 8
step "Health"
fails=0
check() { # services may still be starting: retry for ~10 s
  local _; for _ in 1 2 3 4 5 6 7 8 9 10; do "$@" >/dev/null 2>&1 && { ok "$label"; return; }; sleep 1; done
  note "NOT OK: $label"; fails=1; }
label="dashboard answers on its socket"; check sudo curl -fsS -m 3 -o /dev/null --unix-socket /run/tinyguy-dashboard/dashboard.sock http://dashboard/api/state
label="admin terminal answers on its socket"; check sudo curl -fsS -m 3 -o /dev/null --unix-socket "/run/tinyguy-term/$USER/ttyd.sock" http://term/term/
# Old loopback ports (8801, 7681, 7700-7999): nothing may listen there any more.
label="no dashboard or terminal on loopback TCP"; check bash -c "! ss -ltnH | grep -qE '127\.0\.0\.1:(8801|7681|7[7-9][0-9][0-9])\b'"
label="other accounts can't open the dashboard's socket folder"; check bash -c "[ \"\$(stat -c %a /run/tinyguy-dashboard)\" = 700 ]"
# From the machine itself the answer must be a refusal: local accounts don't count as its owner.
label="http://tinyguy:8800 answers, and refuses this machine itself"; check bash -c "[ \"\$(curl -s -m 5 -o /dev/null -w '%{http_code}' --resolve 'tinyguy:8800:$IP4' http://tinyguy:8800/)\" = 403 ]"
label="other host names on 8800 are refused"; check bash -c "! curl -fsS -m 3 -o /dev/null --resolve 'rebind.example:8800:$IP4' http://rebind.example:8800/"
# curl verifies the certificate itself: it exits non-zero when there is none, or an invalid one.
label="https://*.$DOMAIN certificate is valid"; check curl -s -m 5 -o /dev/null --resolve "tinyguy-health.$DOMAIN:443:$IP4" "https://tinyguy-health.$DOMAIN/"
label="https://$DASH_HOST certificate is valid"; check curl -s -m 5 -o /dev/null --resolve "$DASH_HOST:443:$IP4" "https://$DASH_HOST/"
for p in 8800 443; do
  if ss -ltnH "sport = :$p" | awk '{print $4}' | grep -vqE "^(${IP4//./\\.}|\[${IP6}\]):$p$"; then note "port $p is also open on a non-tailnet address"; fails=1; fi
done
[ $fails = 0 ] && ok "only tailnet addresses listen on 443 and 8800"
if [ $CHECK = 0 ] && [ $fails = 1 ]; then   # most failures trace back to the certificate: show Caddy's last word on it
  last=$("${DOCKER[@]}" compose -f "$REPO/edge/compose.yml" logs --no-log-prefix caddy 2>&1 | grep -E '"level":"error"' | tail -1 \
    | jq -r '(.error // .msg // "") | .[-400:]' 2>/dev/null || true)
  [ -n "$last" ] && note "the edge Caddy's last error: $last"
fi

# The last step, once every step above has worked: [agents] in this release's names
# (gemini, agy's earlier name, becomes agy; gemini_version goes), with config.toml.bak. An
# upgrade's migrations leave the old names, so that a rollback to the release before finds a
# config it loads; after this step nothing rolls back. Run again, it changes nothing.
if [ -f /etc/tinyguy/config.toml ]; then
  if [ $CHECK = 1 ]; then
    out=$(TINYGUY_MACHINE_CONFIG=/etc/tinyguy/config.toml "$TG" config migrate-agents --check 2>&1) || true
    [ -n "$out" ] && note "$out"
  elif [ $fails = 0 ]; then
    if out=$(sudo env TINYGUY_MACHINE_CONFIG=/etc/tinyguy/config.toml "$TG" config migrate-agents 2>&1); then
      [ -n "$out" ] && ok "$out"
    else
      note "NOT OK: [agents] wasn't renamed: ${out//$'\n'/; }"; fails=1
    fi
  elif TINYGUY_MACHINE_CONFIG=/etc/tinyguy/config.toml "$TG" config migrate-agents --check 2>/dev/null | grep -q .; then
    note "[agents] keeps gemini (agy's earlier name) until install.sh runs without a NOT OK"
  fi
fi

# The catalog and each person's list (internal/lists). First the catch-up: anything on
# the earlier shared list (config.toml's [[project]] / [[workspace]], projects.d, groups.d)
# that migration 0003 hasn't copied yet (added after an upgrade that failed and went back to
# the release before) goes into the catalog and the lists of the people with folders for it.
# Then, once every step above has worked, config.toml's [[project]] and [[workspace]] are
# removed (they are in the catalog; the previous file is config.toml.lists.bak). projects.d
# and groups.d stay. Run again, both change nothing.
if [ -f /etc/tinyguy/config.toml ]; then
  lists_env=(TINYGUY_MACHINE_CONFIG=/etc/tinyguy/config.toml TINYGUY_CONFIG=/etc/tinyguy/config.toml)
  if [ $CHECK = 1 ]; then
    out=$(env "${lists_env[@]}" "$TG" lists import-legacy --check 2>&1) || true
    case $out in "nothing to import"*|"no repositories"*|"") ;; *) note "$out" ;; esac
    out=$(env "${lists_env[@]}" "$TG" config migrate-catalog --check 2>&1) || true
    [ -n "$out" ] && note "$out"
  else
    if out=$(sudo env "${lists_env[@]}" "$TG" lists import-legacy 2>&1); then
      case $out in "nothing to import"*|"no repositories"*|"") ;; *) ok "earlier shared list: ${out//$'\n'/; }" ;; esac
      if [ $fails = 0 ]; then
        if out=$(sudo env "${lists_env[@]}" "$TG" config migrate-catalog 2>&1); then
          [ -n "$out" ] && ok "$out"
        else
          note "NOT OK: ${out//$'\n'/; }"; fails=1
        fi
      fi
    else
      note "NOT OK: the earlier shared list wasn't copied into the catalog and people's lists: ${out//$'\n'/; }"; fails=1
    fi
  fi
fi

printf '\n%sDashboard:%s https://%s   (also http://tinyguy:8800; tailnet devices only)\n' "$bold" "$off" "$DASH_HOST"
[ $CHECK = 1 ] && printf '(check only: nothing was changed)\n'
exit $fails
