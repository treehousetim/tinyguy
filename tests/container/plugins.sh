#!/bin/bash
# Plugins end to end, in a throwaway Debian 13 container (systemd inside): install Tiny Guy
# from this working tree, add a working tree of tinyguy-plugins as a plugin source, install
# the messaging plugin, turn it on, and run an ask and its reply in tmux.
#
#   tests/container/plugins.sh [--keep] [<tinyguy-plugins folder>]
#
# The plugins folder defaults to ../tinyguy-plugins beside this checkout. Both working trees
# are copied into a temporary folder and committed there (this checkout as release v0.18.0,
# the plugins with the tag messaging/v1.0.0), so uncommitted changes are what gets tested and
# neither repository is touched. Tiny Guy is installed as tests/container/run.sh does it (a
# stand-in tailnet, a made-up DNS credential), then, as root in the container (in-process:
# the tests/container/tgtest program, built for the container):
#   1. the plugins' copy as a root-owned source, file:///srv/plugins-src; messaging requested
#      (as migration 0001 does), offered by the daily check (no [upgrade] auto) with its
#      commit, and installed from the request (which turns it on) through the root helper;
#   2. a person (pat, an account and a user-list entry) has the agent files, with the marker;
#      /opt/tinyguy/bin/tg-ask links into /opt/tinyguy/plugins/messaging/current/bin; tg-ask
#      is on pat's PATH and on neither root's nor the machine account's; a handler runs in a
#      scope of pat's user slice, with pat's groups and only the environment Tiny Guy sets;
#   3. in pat's tmux session claude-web, window agy answers each ask with tg-reply, and
#      window claude runs tg-ask; the answer comes back;
#   4. the plugin's handler, called as pat (plugin_call), lists the ask and its answer;
#   5. turned off: the links and pat's files are gone.
# --keep leaves the container (tg-plugins-test) running for a look inside.
set -euo pipefail
HERE=$(cd "$(dirname "$0")/../.." && pwd)
KEEP=0; PLUGINS=$(cd "$HERE/.." && pwd)/tinyguy-plugins
for a in "$@"; do
  case $a in
    --keep) KEEP=1 ;;
    *) PLUGINS=$(cd "$a" && pwd) ;;
  esac
done
[ -f "$PLUGINS/catalog.toml" ] || { echo "no tinyguy-plugins working tree at $PLUGINS" >&2; exit 2; }
NAME=tg-plugins-test
WORK=$(mktemp -d)

# A copy of a working tree (tracked and untracked files, not ignored ones), committed.
snapshot() {   # <working tree> <copy> <tag>
  local src=$1 dst=$2 tag=$3
  mkdir -p "$dst"
  (cd "$src" && git ls-files -z --cached --others --exclude-standard) \
    | (cd "$src" && xargs -0 -I{} sh -c '[ -e "$1" ] && printf "%s\0" "$1" || true' _ {}) \
    | (cd "$src" && tar --null -T - -cf -) | tar -xf - -C "$dst"
  git -C "$dst" init -q -b main
  git -C "$dst" add -A
  git -C "$dst" -c user.name=test -c user.email=test@example.com -c commit.gpgsign=false commit -q -m "$tag"
  git -C "$dst" tag "$tag"
}
snapshot "$HERE" "$WORK/core" v0.18.0
snapshot "$PLUGINS" "$WORK/plugins" messaging/v1.0.0
# Tiny Guy's code in-process, as root (tgtest), built here for the container's Linux; it sits
# in /src, next to the committed tree.
GOOS=linux GOARCH=$(docker version -f '{{.Server.Arch}}') CGO_ENABLED=0 \
  go -C "$HERE" build -tags containertest -o "$WORK/core/tgtest" ./tests/container/tgtest
echo "==> core $(git -C "$WORK/core" describe --tags), plugins $(git -C "$WORK/plugins" describe --tags)"

docker build -q -t tg-installer-test -f - "$HERE/tests/container" >/dev/null <<'DOCKER'
FROM debian:trixie
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq systemd systemd-sysv dbus iproute2 >/dev/null && apt-get clean
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
DOCKER
docker rm -f "$NAME" >/dev/null 2>&1 || true
docker run -d --name "$NAME" --privileged --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw \
  -v "$WORK/core:/src:ro" -v "$WORK/plugins:/plugins-src:ro" -v /var/lib/docker -v /var/lib/containerd \
  tg-installer-test >/dev/null
cleanup() { [ "$KEEP" = 1 ] || docker rm -f "$NAME" >/dev/null; rm -rf "$WORK"; }
trap cleanup EXIT
until docker exec "$NAME" systemctl is-system-running 2>/dev/null | grep -qE "running|degraded"; do sleep 1; done

echo "==> the installer (without Tailscale)"
docker exec "$NAME" bash /src/setup/install-tinyguy.sh --repo /src --ref v0.18.0 --domain example.com \
  --dns-provider cloudflare --dns-credential CF_API_TOKEN=notarealtokenbutthecorrectlength00000000 --yes --no-tailscale --skip-dns-check

echo "==> a stand-in tailnet"
docker exec "$NAME" bash -c '
  ip addr add 100.64.0.1/32 dev lo; ip addr add fd7a:115c:a1e0::1/128 dev lo
  mv /usr/bin/tailscale /usr/bin/tailscale.real
  cat > /usr/bin/tailscale <<"TS"
#!/bin/bash
case "$1 $2" in
  "ip -4") echo 100.64.0.1 ;;
  "ip -6") echo fd7a:115c:a1e0::1 ;;
  "status --json") echo "{\"Self\": {\"DNSName\": \"tinyguy.example.ts.net.\", \"TailscaleIPs\": [\"100.64.0.1\", \"fd7a:115c:a1e0::1\"]}}" ;;
  "status "*|"status") echo "100.64.0.1 tinyguy test linux -" ;;
  *) exit 0 ;;
esac
TS
  chmod 755 /usr/bin/tailscale'

echo "==> the installer, all steps (some certificate checks fail: the DNS credential is made up)"
docker exec "$NAME" bash /src/setup/install-tinyguy.sh --repo /src --ref v0.18.0 --yes --skip-dns-check || true
docker exec "$NAME" test -L /opt/tinyguy/core

echo "==> a person, a project and a second agent"
docker exec "$NAME" bash -c 'apt-get install -y -qq tmux >/dev/null && { id pat >/dev/null 2>&1 || useradd -m -s /bin/bash pat; }'
# [agents] agy and grok on; [[project]] web (acme/web); pat an active member
docker exec "$NAME" /src/tgtest agents-and-project

echo "==> messaging requested, offered with its commit, installed from the request"
docker exec "$NAME" bash -c 'cp -a /plugins-src /srv/plugins-src && chown -R root:root /srv/plugins-src && chmod -R go-w /srv/plugins-src'
docker exec "$NAME" /src/tgtest plugins-request file:///srv/plugins-src

echo "==> the links and pat's files"
docker exec "$NAME" bash -c '
  set -e
  for t in tg-tell tg-ask tg-reply tg-read; do
    [ "$(readlink /opt/tinyguy/bin/$t)" = "/opt/tinyguy/plugins/messaging/current/bin/$t" ]
    [ ! -e /usr/local/bin/$t ]
  done
  [ "$(su - pat -c "command -v tg-ask")" = /opt/tinyguy/bin/tg-ask ]
  ! bash -lc "command -v tg-ask"
  ! su - tinyguy -c "command -v tg-ask"
  for f in .claude/skills/tinyguy-messaging/SKILL.md .claude/commands/ask.md .claude/commands/tell.md \
           .agents/skills/tinyguy-messaging/SKILL.md .gemini/config/skills/tinyguy-messaging/SKILL.md \
           .gemini/antigravity-cli/skills/ask/SKILL.md .gemini/antigravity-cli/skills/tell/SKILL.md; do
    grep -q "tinyguy:messaging" "/home/pat/$f"
    [ "$(stat -c %U "/home/pat/$f")" = pat ]
  done
  [ "$(stat -c %U:%a /opt/tinyguy/plugins/messaging/1.0.0/handle)" = root:755 ]
  echo ok'

echo "==> a handler in a scope of pat's user slice"
docker exec "$NAME" bash -c 'loginctl enable-linger pat && sleep 2 && /src/tgtest handler-probe'

echo "==> an ask and its reply in pat's agent terminal"
docker exec -u pat -w /home/pat "$NAME" bash -lc '
  set -e
  out=$(mktemp)
  loop="while IFS= read -r line; do id=\$(printf \"%s\n\" \"\$line\" | sed -n \"s/^\[from claude, ask \([a-z0-9]*\):.*/\1/p\"); [ -n \"\$id\" ] && tg-reply \"\$id\" forty-two; done"
  tmux new-session -d -s claude-web -n agy bash --norc -c "$loop"
  sleep 0.5
  tmux new-window -d -t =claude-web: -n claude bash --norc -c "tg-ask agy --wait 30 \"what is six times seven?\" > $out 2>&1; echo \"exit \$?\" >> $out; sleep 60"
  for _ in $(seq 1 100); do grep -q "^exit" "$out" 2>/dev/null && break; sleep 0.2; done
  cat "$out"
  [ "$(cat "$out")" = "$(printf "[answer from agy]\nforty-two\nexit 0")" ]'

echo "==> the Messages panel's handler, as pat"
docker exec "$NAME" /src/tgtest plugin-call

echo "==> turned off"
docker exec "$NAME" /src/tgtest plugins-off
docker exec "$NAME" bash -c '
  set -e
  for t in tg-tell tg-ask tg-reply tg-read; do [ ! -e /opt/tinyguy/bin/$t ]; done
  ! grep -rqs "tinyguy:messaging" /home/pat/.claude /home/pat/.agents /home/pat/.gemini
  echo ok'

echo "==> passed"
