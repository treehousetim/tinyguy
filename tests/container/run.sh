#!/bin/bash
# Install Tiny Guy in a throwaway Debian 13 container (systemd inside), from this checkout.
#
#   tests/container/run.sh [--keep]
#   TG_AGENTS=none tests/container/run.sh     the installer's --agents (default: its default, Claude Code)
#
# The installer runs as on a new machine (setup/install-tinyguy.sh, cloning this checkout's
# main), then install.sh. Tailscale can't join a real tailnet here, so a stand-in `tailscale`
# command reports two tailnet addresses, which are added to the loopback interface. The DNS
# credential is fake (in the right format, so Caddy starts), so the certificate checks fail:
# the run passes when every other step and check succeeds. --keep leaves the container (tg-test) running for a look inside.
set -euo pipefail
HERE=$(cd "$(dirname "$0")/../.." && pwd)
NAME=tg-test
docker build -q -t tg-installer-test -f - "$HERE/tests/container" >/dev/null <<'DOCKER'
FROM debian:trixie
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq systemd systemd-sysv dbus iproute2 >/dev/null && apt-get clean
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
DOCKER
docker rm -f "$NAME" >/dev/null 2>&1 || true
docker run -d --name "$NAME" --privileged --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw \
  -v "$HERE:/src:ro" -v /var/lib/docker -v /var/lib/containerd tg-installer-test >/dev/null   # Docker inside needs its own volumes
trap '[ "${1:-}" = --keep ] || docker rm -f "$NAME" >/dev/null' EXIT
until docker exec "$NAME" systemctl is-system-running 2>/dev/null | grep -qE "running|degraded"; do sleep 1; done

echo "==> the installer (without Tailscale)"
docker exec "$NAME" bash /src/setup/install-tinyguy.sh --repo /src --ref main --domain example.com \
  --dns-provider cloudflare --dns-credential CF_API_TOKEN=notarealtokenbutthecorrectlength00000000 --yes --no-tailscale --skip-dns-check \
  ${TG_AGENTS:+--agents "$TG_AGENTS"}
if [ "${TG_AGENTS:-}" = none ]; then
  echo "==> no coding agents: claude = false in the config, and no Claude Code for the machine account"
  docker exec "$NAME" grep -qx "claude = false" /etc/tinyguy/config.toml || { echo "FAILED: claude = false isn't in the config"; exit 1; }
  if docker exec "$NAME" test -e /home/tinyguy/.local/bin/claude; then echo "FAILED: Claude Code was installed"; exit 1; fi
fi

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

echo "==> the installer, all steps"
# It ends in NOT OK for the certificate checks (the DNS credential is fake); any other NOT OK fails the run.
out=$(docker exec "$NAME" bash /src/setup/install-tinyguy.sh --repo /src --ref main --yes --skip-dns-check 2>&1) || true
printf '%s\n' "$out"
if grep "NOT OK" <<<"$out" | grep -qv "certificate is valid"; then echo "FAILED: the installer said NOT OK (above)"; exit 1; fi

echo "==> restarts (internal/reboot): base.sh from the installed checkout, twice"
# A container has no GRUB and no hardware watchdog: base.sh says so, writes the panic setting
# and the units, and turns on the check after a restart and the schedule. The second run
# changes nothing in that step. (The installed checkout: its bin/tinyguy is built for the
# container; /src's is this machine's.)
section() { sed -n '/==> Restarts into a new kernel/,/==> Mail/p'; }
first=$(docker exec "$NAME" bash /home/tinyguy/tinyguy/setup/base.sh --admin tinyguy 2>&1 | section)
printf '%s\n' "$first"
second=$(docker exec "$NAME" bash /home/tinyguy/tinyguy/setup/base.sh --admin tinyguy 2>&1 | section)
printf '%s\n' "$second"
! grep -q "NOT OK" <<<"$first$second" || { echo "FAILED: base.sh's restart step said NOT OK"; exit 1; }
grep -q "no GRUB on this machine" <<<"$first" || { echo "FAILED: no note about GRUB"; exit 1; }
! grep -qE "installed|enabled|wrote" <<<"$second" || { echo "FAILED: the second run changed something"; exit 1; }
docker exec "$NAME" systemctl is-enabled tinyguy-boot-check.service tinyguy-reboot.timer
docker exec "$NAME" systemctl list-timers tinyguy-reboot.timer --no-pager
docker exec "$NAME" cat /etc/sysctl.d/90-tinyguy-panic.conf

echo "==> restarts: what the timer's service and the check after a restart would do (dry runs)"
TG=/home/tinyguy/tinyguy/bin/tinyguy
docker exec "$NAME" "$TG" reboot scheduled --dry-run
docker exec "$NAME" "$TG" reboot boot-check --dry-run
status=$(docker exec "$NAME" "$TG" reboot status)
jq -r '"running \(.running) | checks: \(.checks | join("; ") | if . == "" then "all pass" else . end) | schedule: \(.on_calendar)"' <<<"$status"
jq -e '.checks | length > 0' <<<"$status" >/dev/null || { echo "FAILED: a machine without GRUB must refuse restarts"; exit 1; }
echo "==> done"
