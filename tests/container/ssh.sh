#!/bin/bash
# SSH for people with a real sshd, in a throwaway Debian 13 container (systemd inside): install
# Tiny Guy from this working tree, then, through the account helper (in-process, as root):
#   1. the machine account and root log in with their own ~/.ssh/authorized_keys;
#   2. pat adds a key; while SSH for people is off, pat can't log in;
#   3. on: pat logs in with that key; sam (an active person without a key) can't; a key in pat's
#      or sam's own ~/.ssh/authorized_keys doesn't work; a password login is refused (sshd
#      offers only publickey); pat may forward with -L and not with -R;
#   4. setup/base.sh runs again: the admin, root and pat still log in, and the people file is
#      as it was; the helper restarted writes nothing;
#   5. pat is revoked: the key file is gone, pat is off sshd's list and can't log in; the admin
#      and root still can;
#   6. off: the people file is deleted.
#
#   tests/container/ssh.sh [--keep]
#
# The working tree (tracked and untracked files, not ignored ones) is copied into a temporary
# folder and committed there, so uncommitted changes are what gets tested. --keep leaves the
# container (tg-ssh-test) running for a look inside.
set -euo pipefail
HERE=$(cd "$(dirname "$0")/../.." && pwd)
KEEP=0; [ "${1:-}" = --keep ] && KEEP=1
NAME=tg-ssh-test
WORK=$(mktemp -d)
mkdir -p "$WORK/core"
(cd "$HERE" && git ls-files -z --cached --others --exclude-standard) \
  | (cd "$HERE" && xargs -0 -I{} sh -c '[ -e "$1" ] && printf "%s\0" "$1" || true' _ {}) \
  | (cd "$HERE" && tar --null -T - -cf -) | tar -xf - -C "$WORK/core"
git -C "$WORK/core" init -q -b main
git -C "$WORK/core" add -A
git -C "$WORK/core" -c user.name=test -c user.email=test@example.com -c commit.gpgsign=false commit -q -m "ssh test"
git -C "$WORK/core" tag v0.18.0

docker build -q -t tg-installer-test -f - "$HERE/tests/container" >/dev/null <<'DOCKER'
FROM debian:trixie
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq systemd systemd-sysv dbus iproute2 >/dev/null && apt-get clean
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
DOCKER
docker rm -f "$NAME" >/dev/null 2>&1 || true
docker run -d --name "$NAME" --privileged --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw \
  -v "$WORK/core:/src:ro" -v /var/lib/docker -v /var/lib/containerd tg-installer-test >/dev/null
cleanup() { [ "$KEEP" = 1 ] || docker rm -f "$NAME" >/dev/null; rm -rf "$WORK"; }
trap cleanup EXIT
until docker exec "$NAME" systemctl is-system-running 2>/dev/null | grep -qE "running|degraded"; do sleep 1; done
x() { docker exec "$NAME" bash -c "$1"; }

echo "==> the installer (without Tailscale)"
x 'bash /src/setup/install-tinyguy.sh --repo /src --ref v0.18.0 --domain example.com \
  --dns-provider cloudflare --dns-credential CF_API_TOKEN=notarealtokenbutthecorrectlength00000000 --yes --no-tailscale --skip-dns-check' | tail -3

echo "==> a stand-in tailnet, the installer's other steps"
x 'ip addr add 100.64.0.1/32 dev lo; ip addr add fd7a:115c:a1e0::1/128 dev lo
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
x 'bash /src/setup/install-tinyguy.sh --repo /src --ref v0.18.0 --yes --skip-dns-check >/tmp/install.log 2>&1 || true; tail -2 /tmp/install.log'

echo "==> keys: the admin's and root's own, and the people's"
x 'set -e
DEBIAN_FRONTEND=noninteractive apt-get install -y -qq openssh-client sshpass >/dev/null
systemctl is-active ssh
mkdir -p /keys && cd /keys
for k in admin root pat pat-own sam-own dee; do ssh-keygen -q -t ed25519 -N "" -C "$k@test" -f "$k"; done
install -d -m 700 -o tinyguy -g tinyguy /home/tinyguy/.ssh
cat admin.pub >> /home/tinyguy/.ssh/authorized_keys; chown tinyguy:tinyguy /home/tinyguy/.ssh/authorized_keys
install -d -m 700 /root/.ssh; cat root.pub >> /root/.ssh/authorized_keys
for p in pat sam dee; do id "$p" >/dev/null 2>&1 || useradd -m -s /bin/bash "$p"; done
echo "pat:a-password-1234" | chpasswd
for p in pat sam; do install -d -m 700 -o "$p" -g "$p" "/home/$p/.ssh"; done
cat pat-own.pub > /home/pat/.ssh/authorized_keys; chown pat:pat /home/pat/.ssh/authorized_keys
cat sam-own.pub > /home/sam/.ssh/authorized_keys; chown sam:sam /home/sam/.ssh/authorized_keys
cd /home/tinyguy/tinyguy && PYTHONPATH=lib python3 - <<"PY"
from tinyguy import users as usr
reg = usr.Registry.load()
for login, unix, role in (("admin@example.com", "admin1", "admin"), ("pat@example.com", "pat", "member"),
                          ("sam@example.com", "sam", "member"), ("dee@example.com", "dee", "member")):
    if not reg.by_login(login):
        reg.users.append(usr.User(login=login, unix=unix, role=role, status="active"))
reg.save()
PY'

# The helper's operations, as the dashboard asks for them (in-process, as root).
cat > "$WORK/core/helper.py" <<'PY'
import json, sys
sys.path.insert(0, "/home/tinyguy/tinyguy/lib")
from tinyguy import provision
op, who, *rest = sys.argv[1:]
req = {"op": op, **json.loads(rest[0] if rest else "{}")}
if who.startswith("admin:"):
    req.update(actor=who[6:], role="admin")
else:
    req["login"] = who
try:
    r = provision.Helper().handle(req)
except provision.Refused as e:
    r = {"ok": False, "error": str(e)}
print(json.dumps(r))
PY
helper() { docker exec "$NAME" python3 /src/helper.py "$@"; }
# can <user> <key>: 0 when that key logs in as that user and runs `id -un`
can() { x "ssh -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
  -o LogLevel=ERROR -o ConnectTimeout=5 -i /keys/$2 $1@127.0.0.1 id -un 2>/dev/null" | grep -qx "$1"; }
pass() { echo "  ok: $*"; }
fail() { echo "FAILED: $*"; exit 1; }
yes_() { if can "$1" "$2"; then pass "$1 logs in with $2's key ($3)"; else fail "$1 can't log in with $2's key ($3)"; fi; }
no_() { if can "$1" "$2"; then fail "$1 logged in with $2's key ($3)"; else pass "$1 can't log in with $2's key ($3)"; fi; }

echo "==> 1. the admin and root, before anything"
yes_ tinyguy admin "their own ~/.ssh/authorized_keys"
yes_ root root "root's own ~/.ssh/authorized_keys"

echo "==> 2. pat adds a key; the switch is off"
helper ssh_key_add pat@example.com "{\"key\": \"$(x 'cat /keys/pat.pub')\"}" | grep -q '"ok": true' || fail "pat's key wasn't added"
helper ssh_key_add dee@example.com "{\"key\": \"$(x 'cat /keys/dee.pub')\"}" | grep -q '"ok": true' || fail "dee's key wasn't added"
x 'stat -c "%U:%G %a" /etc/tinyguy/ssh /etc/tinyguy/ssh/pat' | tr '\n' ' '; echo
[ "$(x 'stat -c "%U:%G %a" /etc/tinyguy/ssh/pat')" = "root:root 644" ] || fail "pat's key file isn't root:root 644"
x 'test ! -e /etc/ssh/sshd_config.d/30-tinyguy-people.conf' && pass "no people file while the switch is off"
no_ pat pat "SSH for people is off"
r=$(helper ssh_key_add sam@example.com "{\"key\": \"$(x 'cat /keys/pat.pub')\"}")
grep -q "another person's account" <<<"$r" && pass "sam can't add pat's key: $(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["error"])' "$r")" \
  || fail "sam added pat's key: $r"
r=$(helper ssh_key_add sam@example.com "{\"key\": \"command=\\\"/bin/sh\\\" $(x 'cat /keys/sam-own.pub')\"}")
grep -q "Options in front of the key" <<<"$r" && pass "options refused" || fail "options: $r"

echo "==> 3. on"
helper ssh_settings admin:admin@example.com '{"enabled": true}'
x 'cat /etc/ssh/sshd_config.d/30-tinyguy-people.conf'
x 'sshd -T -C user=pat | grep -E "^(allowusers|authorizedkeysfile|authenticationmethods|passwordauthentication|kbdinteractiveauthentication|allowtcpforwarding|allowstreamlocalforwarding|permittunnel) "' | tr '\n' ';'; echo
x 'sshd -T -C user=tinyguy | grep -E "^(authorizedkeysfile|authenticationmethods|allowtcpforwarding) "' | tr '\n' ';'; echo
yes_ pat pat "the key from Settings"
no_ pat pat-own "a key in pat's own ~/.ssh/authorized_keys"
no_ sam sam-own "sam has no key in Settings; a key in sam's own ~/.ssh/authorized_keys"
yes_ tinyguy admin "the admin, with the switch on"
yes_ root root "root, with the switch on"
methods=$(x 'ssh -v -o BatchMode=yes -o PreferredAuthentications=none -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null pat@127.0.0.1 true 2>&1 | grep -m1 "Authentications that can continue"' | tr -d "\r" || true)
[ "${methods##*: }" = publickey ] && pass "sshd offers pat only publickey ($methods)" || fail "sshd offers: $methods"
if x 'sshpass -p a-password-1234 ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o PubkeyAuthentication=no \
    -o PreferredAuthentications=password,keyboard-interactive -o ConnectTimeout=5 pat@127.0.0.1 true 2>/dev/null'; then
  fail "pat logged in with a password"
else pass "pat's password login is refused"; fi
ssh_pat() { x "ssh -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
  -o LogLevel=ERROR -o ExitOnForwardFailure=yes -i /keys/pat $1 pat@127.0.0.1 true 2>&1"; }
ssh_pat "-L 127.0.0.1:18022:127.0.0.1:22" && pass "pat forwards with -L" || fail "pat can't forward with -L"
if out=$(ssh_pat "-R 127.0.0.1:18023:127.0.0.1:22"); then fail "pat forwarded with -R"; else pass "pat can't forward with -R ($out)"; fi

echo "==> 4. setup/base.sh again; the helper restarted"
before=$(x 'cat /etc/ssh/sshd_config.d/30-tinyguy-people.conf')
x 'bash /home/tinyguy/tinyguy/setup/base.sh --admin tinyguy 2>&1 | sed -n "/==> SSH/,/==> Hardening/p"'
x 'systemctl restart tinyguy-provision && sleep 2'
[ "$(x 'cat /etc/ssh/sshd_config.d/30-tinyguy-people.conf')" = "$before" ] && pass "the people file is as it was" || fail "the people file changed"
x 'journalctl -u tinyguy-provision -b --no-pager | grep -c "SSH for people" || true' | grep -qx 0 && pass "the helper's start found nothing to change" \
  || fail "the helper's start reported a problem"
yes_ tinyguy admin "after setup ran again"
yes_ root root "after setup ran again"
yes_ pat pat "after setup ran again"

echo "==> 5. pat revoked"
helper revoke admin:admin@example.com '{"login": "pat@example.com"}'
x 'test ! -e /etc/tinyguy/ssh/pat' && pass "pat's key file is deleted" || fail "pat's key file is there"
x 'grep "^AllowUsers" /etc/ssh/sshd_config.d/30-tinyguy-people.conf'
x 'grep -q "^AllowUsers dee$" /etc/ssh/sshd_config.d/30-tinyguy-people.conf' && pass "pat is off sshd's list" || fail "pat is on sshd's list"
no_ pat pat "revoked"
yes_ dee dee "another person, after pat's revoke"
yes_ tinyguy admin "after the revoke"
yes_ root root "after the revoke"
x 'journalctl -t tinyguy-users --no-pager | grep -E "ssh-(key|settings|allow)" | sed "s/^.*tinyguy-users\[[0-9]*\]: /  audit: /"'

echo "==> 6. off"
helper ssh_settings admin:admin@example.com '{"enabled": false}'
x 'test ! -e /etc/ssh/sshd_config.d/30-tinyguy-people.conf' && pass "the people file is deleted" || fail "the people file is there"
no_ dee dee "SSH for people is off"
yes_ tinyguy admin "with the switch off"
yes_ root root "with the switch off"
echo "==> done: every check passed"
