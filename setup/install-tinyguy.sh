#!/bin/bash
# Install Tiny Guy on a fresh Debian 13 machine. Run as root on the machine:
#
#   curl -fsSL https://raw.githubusercontent.com/treehousetim/tinyguy/main/setup/install-tinyguy.sh -o install-tinyguy.sh
#   less install-tinyguy.sh            # read it first
#   sudo bash install-tinyguy.sh
#
# What it does, in order (each step checks first, so running it again is safe):
#   1. checks this is Debian 13 and that it runs as root;
#   2. installs git, curl, sudo and Go, and creates the machine account (tinyguy);
#   3. clones the repository into /home/tinyguy/tinyguy, at its newest release, and builds
#      Tiny Guy's program there (setup/build-tinyguy.sh: bin/tinyguy);
#   4. writes this machine's config, /etc/tinyguy/config.toml, and the DNS provider's
#      credentials, /etc/edge/dns.env, from your answers (or the options below), and tries
#      the credentials against the domain's zone at the provider (providers that have a
#      records client: README, DNS providers); credentials that don't work stop it;
#      then which coding agents to install (none is required), and whether they may send
#      each other messages ([agents] in the config);
#   5. runs setup/base.sh: packages (Docker, Tailscale, GitHub CLI, Node), SSH and kernel
#      hardening, automatic security updates, the firewall once Tailscale is up;
#   6. connects the machine to your tailnet (prints a login link, or uses --tailscale-authkey);
#   7. creates the domain's DNS records, at this machine's tailnet addresses (or prints them,
#      for a provider where they are created by hand); a record that points somewhere else
#      is changed only when you say so;
#   8. runs install.sh as the machine account: the dashboard, terminals, account helper,
#      the edge web server and its HTTPS certificate;
#   9. prints what to do next: the dashboard's address, and your own account there.
#
# Options (each answers a question, for installing without prompts):
#   --domain <name>               the domain for the dev sites (*.<domain>), e.g. example.com
#   --dashboard-host <name>       the dashboard's name (default tinyguy.<domain>)
#   --dns-provider <name>         digitalocean (the default), cloudflare, route53, hetzner,
#                                 porkbun, namecheap or gandi (README, DNS providers)
#   --dns-credential KEY=VALUE    a credential for the provider; repeat for each. It shows in
#                                 the process list and shell history: on a shared machine,
#                                 write /etc/edge/dns.env yourself instead (root, 600)
#   --agents <list>               coding agents to install, separated by commas: claude,
#                                 codex, grok, agy; or none (default: claude)
#   --agent-messaging             let the agents send each other messages: requests the
#                                 messaging plugin, which an admin installs in System
#                                 settings → Plugins (it's offered there)
#   --tailscale-authkey <key>     join the tailnet without a login link (same caution; or set
#                                 TS_AUTHKEY in the environment)
#   --repo <url>                  default https://github.com/treehousetim/tinyguy.git
#   --ref <tag|branch>            default: the newest release
#   --yes                         use the defaults, ask nothing (the credentials are still
#                                 checked, and the installer stops when they don't work;
#                                 Claude Code only, no messaging between agents)
#   --check                       report what it would do; change nothing
#   --no-tailscale                stop after step 5 (for testing in a container)
#   --skip-dns-check              don't try the DNS credentials against the provider (for
#                                 testing offline, or with credentials made up for a test)
set -euo pipefail

REPO_URL=https://github.com/treehousetim/tinyguy.git
REF=; DOMAIN=; DASH=; DNS_PROVIDER=; AUTHKEY=${TS_AUTHKEY:-}; YES=0; CHECK=0; NO_TS=0; SKIP_DNS_CHECK=0
CREDS=()
AGENTS_CSV=; AGENTS_GIVEN=0; AGENT_MSG=; WROTE_CONFIG=0
ACCOUNT=tinyguy
while [ $# -gt 0 ]; do
  case $1 in
    --domain) DOMAIN=${2:?}; shift ;;
    --dashboard-host) DASH=${2:?}; shift ;;
    --dns-provider) DNS_PROVIDER=${2:?}; shift ;;
    --dns-credential) CREDS+=("${2:?}"); shift ;;
    --agents) AGENTS_CSV=${2?}; AGENTS_GIVEN=1; shift ;;
    --agent-messaging) AGENT_MSG=y ;;
    --tailscale-authkey) AUTHKEY=${2:?}; shift ;;
    --repo) REPO_URL=${2:?}; shift ;;
    --ref) REF=${2:?}; shift ;;
    --yes) YES=1 ;;
    --check) CHECK=1 ;;
    --no-tailscale) NO_TS=1 ;;
    --skip-dns-check) SKIP_DNS_CHECK=1 ;;
    -h|--help) sed -n '2,51p' "$0"; exit 0 ;;
    *) echo "unknown option: $1 (see --help)" >&2; exit 2 ;;
  esac
  shift
done

bold=$(printf '\033[1m'); green=$(printf '\033[32m'); yellow=$(printf '\033[33m'); red=$(printf '\033[31m'); off=$(printf '\033[0m')
step() { printf '\n%s==> %s%s\n' "$bold" "$*" "$off"; }
ok()   { printf '  %s✓%s %s\n' "$green" "$off" "$*"; }
note() { printf '  %s•%s %s\n' "$yellow" "$off" "$*"; }
die()  { printf '  %s✗ %s%s\n' "$red" "$*" "$off" >&2; exit 1; }
if [ "$AGENTS_CSV" = none ]; then AGENTS_CSV=; fi
for a in ${AGENTS_CSV//,/ }; do
  case $a in claude|codex|grok|agy) ;;
    gemini) die "--agents: Gemini CLI doesn't work with personal Google accounts; use agy (Antigravity CLI)" ;;
    *) die "--agents: $a isn't one of claude, codex, grok, agy (or none)" ;;
  esac
done
[ $AGENTS_GIVEN = 1 ] || AGENTS_CSV=claude
ask() {  # ask <var> <question> <default>: a value from the terminal, or the default
  local var=$1 q=$2 def=${3:-} ans=
  if [ -n "${!var}" ]; then return; fi
  if [ $YES = 1 ] || [ ! -r /dev/tty ]; then printf -v "$var" '%s' "$def"; return; fi
  read -r -p "  $q${def:+ [$def]}: " ans </dev/tty || true
  printf -v "$var" '%s' "${ans:-$def}"
}

# What to have at hand, before the questions of a first install.
if [ $YES = 0 ] && [ $CHECK = 0 ] && [ -r /dev/tty ] && [ ! -f /etc/tinyguy/config.toml ]; then
  cat <<'EOF'

This sets up Tiny Guy on this machine. Have these ready:

  1. A domain you own. Sites get names under it, such as shop.example.com. A subdomain
     works too (dev.example.com), so an existing website can stay where it is.
  2. The sign-in for the company that runs the domain's DNS. You create an API token
     there; this installer says where.
  3. A Tailscale account (https://tailscale.com). Only devices on your Tailscale network
     can reach this machine once it is set up.

The questions come first, then the packages install, then you approve the machine in
Tailscale. If something stops it, run it again: it continues where it left off.
EOF
fi

step "1. This machine"
[ "$(id -u)" = 0 ] || die "run it as root: sudo bash $0"
. /etc/os-release 2>/dev/null || die "can't read /etc/os-release"
[ "${ID:-}" = debian ] && [ "${VERSION_ID:-}" = 13 ] || die "Tiny Guy needs Debian 13 (this is ${PRETTY_NAME:-unknown})"
ok "$PRETTY_NAME, as root"

valid_domain() { [[ $1 =~ ^[a-z0-9.-]+\.[a-z]{2,}$ ]]; }
choose_domain() {  # the domain: --domain, or a question without a default (3 tries)
  local try
  if [ -z "$DOMAIN" ] && [ $CHECK = 1 ]; then DOMAIN=example.com; fi
  if [ -n "$DOMAIN" ]; then valid_domain "$DOMAIN" || die "$DOMAIN isn't a domain name"; return; fi
  if [ $YES = 1 ] || [ ! -r /dev/tty ]; then die "give the domain: --domain <name>"; fi
  for try in 1 2 3; do
    read -r -p "  Your domain (sites get names under it): " DOMAIN </dev/tty || true
    DOMAIN=$(tr 'A-Z' 'a-z' <<<"${DOMAIN// /}")
    if valid_domain "$DOMAIN"; then return; fi
    [ "$try" = 3 ] || echo "  Enter a domain name, for example dev.yourcompany.com, without https:// or a slash."
  done
  die "no domain name given"
}

step "2. Basics and the machine account ($ACCOUNT)"
# golang-go: Tiny Guy's program is built on the machine, from the clone (step 3).
need=(); for p in git curl ca-certificates sudo golang-go; do dpkg -s "$p" >/dev/null 2>&1 || need+=("$p"); done
if [ ${#need[@]} = 0 ]; then ok "git, curl, sudo, go"
elif [ $CHECK = 1 ]; then note "would install: ${need[*]}"
else DEBIAN_FRONTEND=noninteractive apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq "${need[@]}" >/dev/null; ok "installed ${need[*]}"; fi
if id "$ACCOUNT" >/dev/null 2>&1; then ok "account $ACCOUNT exists"
elif [ $CHECK = 1 ]; then note "would create the account $ACCOUNT (sudo without a password)"
else
  useradd --create-home --shell /bin/bash --comment "Tiny Guy machine account" "$ACCOUNT"
  ok "created the account $ACCOUNT"
fi
if [ $CHECK = 0 ] && [ ! -f /etc/sudoers.d/$ACCOUNT ]; then
  echo "$ACCOUNT ALL=(ALL) NOPASSWD:ALL" > /etc/sudoers.d/$ACCOUNT && chmod 440 /etc/sudoers.d/$ACCOUNT
  visudo -cf /etc/sudoers.d/$ACCOUNT >/dev/null || { rm -f /etc/sudoers.d/$ACCOUNT; die "sudoers entry didn't check out"; }
  ok "$ACCOUNT may use sudo without a password (it manages the machine)"
fi

step "3. The code"
HOME_DIR=$(getent passwd "$ACCOUNT" | cut -d: -f6); HOME_DIR=${HOME_DIR:-/home/$ACCOUNT}
DEST=$HOME_DIR/tinyguy
as_acct() { sudo -u "$ACCOUNT" -H "$@"; }
if [ -d "$DEST/.git" ]; then ok "$DEST is there ($(as_acct git -C "$DEST" describe --tags --always 2>/dev/null))"
elif [ $CHECK = 1 ]; then note "would clone $REPO_URL into $DEST"
else
  as_acct git clone --quiet "$REPO_URL" "$DEST"
  if [ -z "$REF" ] && [[ $REPO_URL =~ github\.com[:/]([^/]+)/([^/.]+) ]]; then
    # The newest published release (GitHub's list: not drafts, prereleases or other tags).
    REF=$(curl -fsSL "https://api.github.com/repos/${BASH_REMATCH[1]}/${BASH_REMATCH[2]}/releases/latest" 2>/dev/null \
          | sed -n 's/^[[:space:]]*"tag_name":[[:space:]]*"\([^"]*\)".*/\1/p' | head -1 || true)
  elif [ -z "$REF" ]; then                  # a local or other repository: its newest version tag
    REF=$(as_acct git -C "$DEST" tag --list 'v*' --sort=-v:refname | head -1)
  fi
  if [ -n "$REF" ] && [ "$REF" != main ] && ! as_acct git -C "$DEST" merge-base --is-ancestor "refs/tags/$REF^{commit}" origin/main 2>/dev/null; then
    [ -n "$(as_acct git -C "$DEST" tag --list "$REF")" ] && die "the release $REF isn't on main"
  fi
  if [ -n "$REF" ]; then as_acct git -C "$DEST" checkout --quiet "$REF" || die "no $REF in $REPO_URL"; ok "cloned $REPO_URL at $REF"
  else ok "cloned $REPO_URL (no release yet: main)"; fi
fi
# Tiny Guy's program (bin/tinyguy), built from the clone as the machine account; every
# step below uses it.
TG=$DEST/bin/tinyguy
if [ -f "$DEST/setup/build-tinyguy.sh" ]; then
  build_args=(); [ $CHECK = 1 ] && build_args=(--check)
  out=$(bash "$DEST/setup/build-tinyguy.sh" "${build_args[@]}" 2>&1) || die "${out//$'\n'/; }"
  case $out in ok\ *) ok "${out#ok }" ;; would\ *) note "$out" ;; *) ok "$out" ;; esac
fi

step "4. This machine's config"
# The built-in DNS providers, from the registry (internal/dnsprovider): one
# "name<TAB>label<TAB>api|manual" line each. Empty in --check mode before the clone.
PROVIDERS=(); PROVIDER_NAMES=()
if [ -x "$TG" ]; then
  mapfile -t PROVIDERS < <("$TG" render dns-providers)
  for line in "${PROVIDERS[@]}"; do PROVIDER_NAMES+=("${line%%$'\t'*}"); done
fi
known_provider() { local n; for n in "${PROVIDER_NAMES[@]}"; do [ "$n" = "$1" ] && return 0; done; return 1; }
if [ -n "$DNS_PROVIDER" ] && [ ${#PROVIDER_NAMES[@]} -gt 0 ] && ! known_provider "$DNS_PROVIDER"; then
  die "--dns-provider $DNS_PROVIDER isn't a built-in provider (${PROVIDER_NAMES[*]}); another Caddy DNS module goes in [dns] by hand (README, DNS providers)"
fi
choose_provider() {  # the provider question: a numbered menu, digitalocean the default
  local i=0 def=1 n l r ans
  if [ -n "$DNS_PROVIDER" ]; then return; fi
  if [ $YES = 1 ] || [ ! -r /dev/tty ] || [ ${#PROVIDERS[@]} = 0 ]; then DNS_PROVIDER=digitalocean; return; fi
  echo "  Which company runs the DNS for $DOMAIN? (Often the one the domain was bought from.)"
  for line in "${PROVIDERS[@]}"; do
    i=$((i + 1)); IFS=$'\t' read -r n l r <<<"$line"
    [ "$n" = digitalocean ] && def=$i
    if [ "$r" = api ]; then r="the DNS records are created for you"; else r="you create the DNS records by hand"; fi
    printf '    %d) %s: %s\n' "$i" "$l" "$r"
  done
  while :; do
    read -r -p "  Number [$def]: " ans </dev/tty || true
    ans=${ans:-$def}
    if [[ $ans =~ ^[0-9]+$ ]] && [ "$ans" -ge 1 ] && [ "$ans" -le $i ]; then DNS_PROVIDER=${PROVIDER_NAMES[$((ans - 1))]}; return; fi
    if known_provider "$ans"; then DNS_PROVIDER=$ans; return; fi
    echo "  Enter a number from 1 to $i."
  done
}
if [ -f /etc/tinyguy/config.toml ]; then ok "/etc/tinyguy/config.toml (kept as it is)"
else
  choose_domain
  ask DASH "Address for the dashboard" "tinyguy.$DOMAIN"
  choose_provider
  if [ $CHECK = 1 ]; then note "would write /etc/tinyguy/config.toml (domain $DOMAIN, dashboard $DASH, DNS $DNS_PROVIDER)"
  else
    install -d -m 755 /etc/tinyguy
    {
      echo "# This machine's Tiny Guy config (written by setup/install-tinyguy.sh; edit as needed)."
      echo "# Every key: $DEST/config/TEMPLATE.toml.example"
      echo "domain = \"$DOMAIN\""
      [ "$DASH" = "tinyguy.$DOMAIN" ] || echo "dashboard_host = \"$DASH\""
      echo
      echo "[dns]"
      echo "provider = \"$DNS_PROVIDER\""
    } > /etc/tinyguy/config.toml
    chmod 644 /etc/tinyguy/config.toml
    WROTE_CONFIG=1
    ok "wrote /etc/tinyguy/config.toml"
  fi
fi
# Where each provider's credentials are created (docs/NEW-SERVER.md, Secrets).
token_help() {
  case $1 in
    digitalocean) echo "  DigitalOcean: in the team that has the domain, API > Generate New Token, no expiry, Custom"
                  echo "  Scopes: domain (create, read, update, delete)." ;;
    cloudflare)   echo "  Cloudflare: My Profile > API Tokens > Create Token > the \"Edit zone DNS\" template. Add the"
                  echo "  permission Zone > Zone > Read, and choose only this domain's zone." ;;
    hetzner)      echo "  Hetzner Console: the project that has the zone > Security > API Tokens > Generate API token,"
                  echo "  Read & Write." ;;
    porkbun)      echo "  Porkbun: Account > API Access > Create API Key. Then Domain Management > the domain > Details:"
                  echo "  turn API Access on." ;;
    gandi)        echo "  Gandi: in your account settings, create a personal access token for this domain, with the"
                  echo "  permission to manage its technical configuration." ;;
    *)            echo "  What each value is: https://github.com/treehousetim/tinyguy#dns-providers" ;;
  esac
}
# The credentials didn't work out: without the config this run wrote, the next run asks
# everything again (a wrong domain or provider can be the cause).
forget_answers() { if [ $WROTE_CONFIG = 1 ]; then rm -f /etc/tinyguy/config.toml; fi; }
# Try the credentials in a file against the domain's zone (tinyguy dns check).
# Sets DNS_CHECK_MSG to its answer; fails when the provider refuses them. Providers without
# a records client can't be tried before the certificate is requested: those pass.
DNS_CHECK_MSG=
dns_check() {
  local rc=0
  if [ $SKIP_DNS_CHECK = 1 ]; then DNS_CHECK_MSG="DNS credentials not checked (--skip-dns-check)"; return 0; fi
  DNS_CHECK_MSG=$(TINYGUY_CONFIG=/etc/tinyguy/config.toml "$TG" dns check --env-file "$1" 2>&1) || rc=$?
  [ $rc = 0 ] || [ $rc = 3 ]
}
if [ -f /etc/edge/dns.env ]; then
  ok "/etc/edge/dns.env (kept as it is)"
  if [ $CHECK = 0 ] && [ -f /etc/tinyguy/config.toml ]; then
    dns_check /etc/edge/dns.env || die "the DNS credentials in /etc/edge/dns.env don't work: ${DNS_CHECK_MSG#* } (fix the file, or remove it to be asked)"
    ok "$DNS_CHECK_MSG"
  fi
elif [ ${#CREDS[@]} -gt 0 ]; then
  if [ $CHECK = 1 ]; then note "would write /etc/edge/dns.env (${#CREDS[@]} value(s)) and check them"
  else
    install -d -m 755 /etc/edge
    ( umask 077; printf '%s\n' "${CREDS[@]}" > /etc/edge/dns.env.new )
    dns_check /etc/edge/dns.env.new || { rm -f /etc/edge/dns.env.new; die "the DNS credentials don't work: ${DNS_CHECK_MSG#* }"; }
    mv /etc/edge/dns.env.new /etc/edge/dns.env
    ok "wrote /etc/edge/dns.env (root only)"
    ok "$DNS_CHECK_MSG"
  fi
elif [ $CHECK = 0 ] && [ $YES = 0 ] && [ -r /dev/tty ] && [ -f /etc/tinyguy/config.toml ]; then
  # Ask for each variable the provider needs; typing isn't shown, and nothing is put on
  # a command line. Credentials that don't work are asked for again, up to 3 times.
  read -ra need_vars < <(TINYGUY_CONFIG=/etc/tinyguy/config.toml "$TG" render dns-env-vars)
  install -d -m 755 /etc/edge
  echo "  Tiny Guy needs access to the domain's DNS, for the HTTPS certificate."
  token_help "$(TINYGUY_CONFIG=/etc/tinyguy/config.toml "$TG" render dns-provider)"
  echo "  Paste each value and press Enter. Nothing shows while you paste or type."
  for try in 1 2 3; do
    ( umask 077; : > /etc/edge/dns.env.new )
    for v in "${need_vars[@]}"; do
      read -rsp "  $v: " val </dev/tty; echo
      [ -n "$val" ] || { rm -f /etc/edge/dns.env.new; forget_answers; die "$v is needed; run the installer again when you have it"; }
      printf '%s=%s\n' "$v" "$val" >> /etc/edge/dns.env.new
    done
    unset val
    if dns_check /etc/edge/dns.env.new; then
      mv /etc/edge/dns.env.new /etc/edge/dns.env
      ok "wrote /etc/edge/dns.env (root only): ${need_vars[*]}"
      ok "$DNS_CHECK_MSG"
      break
    fi
    rm -f /etc/edge/dns.env.new
    [ "$try" = 3 ] && { forget_answers; die "the DNS credentials don't work: ${DNS_CHECK_MSG#* }"; }
    note "those don't work: ${DNS_CHECK_MSG#* }"
    note "enter them again (try $((try + 1)) of 3)"
  done
else
  note "no DNS credentials yet: put the provider's KEY=value lines in /etc/edge/dns.env (root, 600)"
  note "  (the README lists each provider's keys); install.sh checks them"
fi

# Coding agents ([agents]): asked when this run wrote the config. None is required. They
# are installed by setup/base.sh (Codex CLI) and by the account helper (Claude Code, Grok
# Build and Antigravity CLI, in each person's home folder).
AGENT_NAMES=(claude codex grok agy)
AGENT_LABELS=("Claude Code" "Codex CLI" "Grok Build" "agy (Antigravity CLI)")
agents_from_numbers() {  # "1 3" -> "claude,grok"; "" -> claude; "0" -> none; fails on anything else
  local n out=()
  case $1 in "") AGENTS_CSV=claude; return 0 ;; 0) AGENTS_CSV=; return 0 ;; esac
  for n in $1; do
    [[ $n =~ ^[1-4]$ ]] || return 1
    out+=("${AGENT_NAMES[$((n - 1))]}")
  done
  AGENTS_CSV=$(IFS=,; echo "${out[*]}")
}
choose_agents() {
  local ans i
  if [ $AGENTS_GIVEN = 0 ] && [ $YES = 0 ] && [ -r /dev/tty ]; then
    printf '  Coding agents (none is required):'
    for i in 0 1 2 3; do printf ' %d) %s' $((i + 1)) "${AGENT_LABELS[$i]}"; done; echo
    while :; do
      read -r -p "  Install which? (numbers separated by spaces; Enter for 1, Claude Code; 0 for none): " ans </dev/tty || true
      agents_from_numbers "$(echo ${ans//,/ })" && break
      echo "  Enter numbers from 1 to 4 separated by spaces, 0 for none, or press Enter for Claude Code."
    done
  fi
  if [ -z "$AGENT_MSG" ] && [ $YES = 0 ] && [ -r /dev/tty ] && [[ $AGENTS_CSV == *,* ]]; then
    read -r -p "  Let the agents send each other messages? [y/N]: " ans </dev/tty || true
    [[ $ans =~ ^[Yy] ]] && AGENT_MSG=y
  fi
}
agent_on() { [[ ,$AGENTS_CSV, == *",$1,"* ]] && echo true || echo false; }
if [ $WROTE_CONFIG = 1 ] || { [ $CHECK = 1 ] && [ ! -f /etc/tinyguy/config.toml ]; }; then
  choose_agents
  if [ $CHECK = 1 ]; then note "would add [agents] to /etc/tinyguy/config.toml (${AGENTS_CSV:-none}; messaging plugin ${AGENT_MSG:-n})"
  else
    {
      echo
      echo "# Coding agents (none is required): Settings → Agents. Claude Code is on"
      echo "# unless claude = false."
      echo "[agents]"
      for a in "${AGENT_NAMES[@]}"; do
        if [ "$a" = claude ] && [ "$(agent_on claude)" = true ]; then continue; fi
        echo "$a = $(agent_on "$a")"
      done
    } >> /etc/tinyguy/config.toml
    ok "coding agents: ${AGENTS_CSV:-none}"
    if [ "$AGENT_MSG" = y ]; then
      "$TG" pluginjob request messaging --actor installer | sed 's/^/  /'
    fi
  fi
elif [ $AGENTS_GIVEN = 1 ] || [ -n "$AGENT_MSG" ]; then
  note "/etc/tinyguy/config.toml was already there: set the agents in Settings → Agents instead"
fi

step "5. System setup (setup/base.sh)"
if [ $CHECK = 1 ]; then bash "$DEST/setup/base.sh" --admin "$ACCOUNT" --check 2>&1 | sed 's/^/  /' || true
else bash "$DEST/setup/base.sh" --admin "$ACCOUNT"; fi
# A new machine (this run wrote its config.toml): cleanup is on (Settings → Machine → Cleanup).
# A machine upgraded from a release before it has no /var/lib/tinyguy/cleanup.json, which is off
# (internal/cleanup).
if [ $WROTE_CONFIG = 1 ] && [ -x "$TG" ]; then
  if cleanup_out=$("$TG" cleanup fresh 2>&1); then ok "$cleanup_out"
  else note "NOT OK: $cleanup_out"; fi
fi

if [ $NO_TS = 1 ]; then
  note "--no-tailscale: stopping before the tailnet and install.sh"
  exit 0
fi

step "6. Tailscale"
if tailscale status >/dev/null 2>&1; then ok "on the tailnet: $(tailscale ip -4 2>/dev/null | head -1)"
elif [ $CHECK = 1 ]; then note "would connect to the tailnet (tailscale up)"
else
  if [ -n "$AUTHKEY" ]; then                # from a root-only file, so it isn't in the process list
    kf=$(umask 077; mktemp); printf '%s' "$AUTHKEY" > "$kf"
    tailscale up --auth-key "file:$kf" || { rm -f "$kf"; die "tailscale up failed"; }; rm -f "$kf"
  else
    echo "  Open the link below on any device and sign in to Tailscale, to add this machine to your"
    echo "  network. Sign in with the account you will use Tiny Guy with. This waits until you have."
    tailscale up
  fi
  ok "on the tailnet: $(tailscale ip -4 | head -1)"
  bash "$DEST/setup/base.sh" --admin "$ACCOUNT" >/dev/null 2>&1 || true    # the firewall step needs Tailscale up
fi

step "7. DNS records"
# Before install.sh, so the names have an address by the time it is done. (The certificate
# doesn't need these; opening the dashboard does.)
dns_later="later, as $ACCOUNT: dev dns --apply"
dns_records() {
  local plan ans=
  if ! plan=$("$TG" dns 2>&1); then
    sed 's/^/  /' <<<"$plan"; note "the DNS records aren't done; $dns_later"; return
  fi
  if ! grep -q '^• would ' <<<"$plan"; then sed '/^(report only/d; s/^/  /' <<<"$plan"; return; fi
  if grep '^• would update' <<<"$plan" | sed 's/^/  /' | grep .; then
    if [ $YES = 0 ] && [ -r /dev/tty ]; then
      echo "  These names point somewhere else at the moment. If something uses them, answer n."
      read -r -p "  Point them at this machine? [y/N]: " ans </dev/tty || true
    fi
    [[ $ans =~ ^[Yy] ]] || { note "DNS records not changed; $dns_later"; return; }
  fi
  "$TG" dns --apply 2>&1 | sed 's/^/  /' || note "the DNS records aren't done; $dns_later"
}
if [ $SKIP_DNS_CHECK = 1 ]; then note "DNS records left alone (--skip-dns-check); $dns_later"
elif [ ! -f /etc/edge/dns.env ]; then note "no DNS credentials yet, so no DNS records; $dns_later"
elif [ $CHECK = 1 ]; then { "$TG" dns 2>&1 || true; } | sed 's/^/  /'
else dns_records; fi

step "8. Tiny Guy (install.sh, as $ACCOUNT)"
loginctl enable-linger "$ACCOUNT" 2>/dev/null || true
if [ $CHECK = 1 ]; then as_acct bash -lc "cd '$DEST' && ./install.sh --check" || true
else as_acct bash -lc "cd '$DEST' && ./install.sh"; fi

step "9. Next"
# A machine installed from the USB image offers this installer at login until it is done
# (setup/usb/late.sh).
if [ $CHECK = 0 ]; then
  rm -f /etc/profile.d/tinyguy-setup.sh /etc/issue.d/tinyguy-setup.issue /usr/local/sbin/tinyguy-setup
fi
DASH=${DASH:-$("$TG" render dashboard-host 2>/dev/null || echo "the dashboard")}
CLAUDE_ON=$("$TG" __agent-on claude 2>/dev/null && echo y || true)
cat <<EOF
  1. On your computer or phone, install Tailscale (https://tailscale.com/download) and sign in
     with the account you added this machine with.
  2. There, open https://$DASH
     If it doesn't open, wait a few minutes: DNS records take a while to spread.
  3. Open Users, invite yourself as an admin, and open the invitation's link. It sets up your
     own account and GitHub token${CLAUDE_ON:+, and Claude}.
  4. In https://login.tailscale.com/admin/machines, open this machine's menu and choose
     Disable key expiry. Otherwise it leaves your network after about 180 days.
EOF
if [ -f /root/ROOT-PASSWORD.txt ]; then
  echo "  5. Save root's password in a password manager: with a screen and keyboard, it is the way in"
  echo "     when the network fails. Show it: sudo cat /root/ROOT-PASSWORD.txt   Then delete that file."
fi
