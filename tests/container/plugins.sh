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
# stand-in tailnet, a made-up DNS credential), then, as root in the container:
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
docker exec "$NAME" bash -c 'cd /home/tinyguy/tinyguy && PYTHONPATH=lib python3 - <<"PY"
from pathlib import Path
from tinyguy import config as cfg, users as usr
p = Path("/etc/tinyguy/config.toml")
text = cfg.replace_table(p.read_text(), "agents", "agy = true\ngrok = true\n")
p.write_text(text + "\n[[project]]\nname = \"web\"\nrepo = \"acme/web\"\n")
cfg.load()
reg = usr.Registry.load()
if not reg.by_login("pat@example.com"):
    reg.users.append(usr.User(login="pat@example.com", unix="pat", role="member", status="active"))
    reg.save()
PY'

echo "==> messaging requested, offered with its commit, installed from the request"
docker exec "$NAME" bash -c 'cp -a /plugins-src /srv/plugins-src && chown -R root:root /srv/plugins-src && chmod -R go-w /srv/plugins-src'
docker exec "$NAME" bash -c 'cd /home/tinyguy/tinyguy && PYTHONPATH=lib python3 - <<"PY"
from tinyguy import pluginjob, provision
h = provision.Helper(jobs_inline=True)
A = {"actor": "container-test@example.com", "role": "admin"}
src = "file:///srv/plugins-src"
r = h.handle({**A, "op": "plugins_sources", "sources": [src]})
assert r["ok"], r
pluginjob.request(pluginjob.Where(), "messaging", src, True, "container test")
said = []
pluginjob.daily(h, pluginjob.Where(), said.append, auto=False)
print("\n".join(said))
assert any("install it in System settings" in line for line in said), said
[req] = h.handle({**A, "op": "plugins_list"})["requests"]
print("request:", req)
assert req["version"] == "1.0.0" and len(req["commit"]) == 40 and req["on"], req
assert h.handle({**A, "op": "plugins_list"})["installed"] == {}
r = h.handle({**A, "op": "plugins_install", "id": "messaging", "source": src, "version": "1.0.0", "commit": req["commit"]})
job = pluginjob.read_job()
print(r, "\n" + job.get("output", ""))
assert r.get("ok") and not job.get("error"), job.get("error")
assert "pat@example.com" not in job["output"]
PY'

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
docker exec "$NAME" bash -c 'loginctl enable-linger pat && sleep 2 && cd /home/tinyguy/tinyguy && SECRET_TOKEN=x PYTHONPATH=lib python3 - <<"PY"
import grp, json, os, tempfile
from pathlib import Path
from tinyguy import pluginapply as pa
d = Path(tempfile.mkdtemp(dir="/opt/tinyguy"))
os.chmod(d, 0o755)
(d / "handle").write_text("""#!/usr/bin/python3
import json, os, sys
sys.stdin.read()
print(json.dumps({"groups": sorted(os.getgroups()), "uid": os.getuid(), "cgroup": open("/proc/self/cgroup").read().strip(),
                  "env": sorted(os.environ)}))
""")
os.chmod(d / "handle", 0o755)
assert pa.use_scope()
a = pa.call_handler("pat", "probe", d, {"request": {}})
print(a)
pw = __import__("pwd").getpwnam("pat")
assert a["uid"] == pw.pw_uid
assert a["groups"] == sorted(set(os.getgrouplist("pat", pw.pw_gid))), a["groups"]
assert "user-%d.slice" % pw.pw_uid in a["cgroup"] and "tinyguy-plugin-probe-" in a["cgroup"], a["cgroup"]
assert "SECRET_TOKEN" not in a["env"] and "TINYGUY_PLUGIN" in a["env"], a["env"]
import shutil; shutil.rmtree(d)
PY'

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
docker exec "$NAME" bash -c 'cd /home/tinyguy/tinyguy && PYTHONPATH=lib python3 - <<"PY"
from tinyguy import provision
h = provision.Helper()
r = h.handle({"op": "plugin_call", "login": "pat@example.com", "id": "messaging", "name": "web",
              "request": {"action": "thread"}})
kinds = [(m["kind"], m["from"], m["to"]) for m in r["answer"]["messages"]]
print(kinds)
assert ("ask", "claude", "agy") in kinds and ("reply", "agy", "claude") in kinds, r
assert r["answer"]["pending"] == 0
PY'

echo "==> turned off"
docker exec "$NAME" bash -c 'cd /home/tinyguy/tinyguy && PYTHONPATH=lib python3 - <<"PY"
from tinyguy import pluginjob, provision
h = provision.Helper(jobs_inline=True)
r = h.handle({"op": "plugins_on", "actor": "container-test@example.com", "role": "admin", "id": "messaging", "on": False})
assert r["ok"] and not pluginjob.read_job()["error"], pluginjob.read_job()
PY
  set -e
  for t in tg-tell tg-ask tg-reply tg-read; do [ ! -e /opt/tinyguy/bin/$t ]; done
  ! grep -rqs "tinyguy:messaging" /home/pat/.claude /home/pat/.agents /home/pat/.gemini
  echo ok'

echo "==> passed"
