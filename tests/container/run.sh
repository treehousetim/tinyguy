#!/bin/bash
# Install Tiny Guy in a throwaway Debian 13 container (systemd inside), from this checkout.
#
#   tests/container/run.sh [--keep]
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

echo "==> the installer, all steps"
docker exec "$NAME" bash /src/setup/install-tinyguy.sh --repo /src --ref main --yes --skip-dns-check
