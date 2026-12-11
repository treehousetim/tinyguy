#!/bin/bash
# Build Tiny Guy's program into this checkout: bin/tinyguy, from cmd/tinyguy. Every part of
# Tiny Guy runs from it (the account helper, the dashboard, bin/dev, the terminals, the
# systemd units), so it is built before anything else of a checkout runs: by
# setup/install-tinyguy.sh after the clone, by setup/base.sh after its packages, by install.sh
# first, and by an upgrade after it switches the checkout, before the release's migrations.
#
#   setup/build-tinyguy.sh [--check]
#
#   --check   report whether it would build; change nothing
#
# Run it as the checkout's owner (the machine account), or as root: root builds as the owner,
# so the build cache and the downloads are in the owner's home and bin/tinyguy is the
# owner's, like the rest of the checkout; root also installs the Go toolchain when there is
# none.
#
# Up to date (nothing to do) when bin/tinyguy was built from the checkout's commit and the
# checkout has no local changes (what `go version -m` records: vcs.revision, vcs.modified).
#
# The Go toolchain: Debian's golang-go (apt, signed by Debian). When it is older than the
# version go.mod names, the go command downloads that version itself (GOTOOLCHAIN), checked
# against the Go checksum database (sum.golang.org), as it checks the modules go.sum names.
# The new program goes in next to the old one and replaces it in one rename, so a service
# that is running keeps the program it started with until it restarts.
#
# Output: one line, "ok ...", "would ..." or "built ...". Exit 1 when it can't build.
set -euo pipefail

REPO=$(cd "$(dirname "$(readlink -f "$0")")/.." && pwd)
CHECK=0
case "${1:-}" in
  "") ;;
  --check) CHECK=1 ;;
  *) echo "usage: $0 [--check]" >&2; exit 2 ;;
esac
BIN=$REPO/bin/tinyguy
die() { printf 'NOT OK: %s\n' "$*" >&2; exit 1; }

owner=$(stat -c %U "$REPO" 2>/dev/null || stat -f %Su "$REPO")
me=$(id -un)
if [ "$me" != "$owner" ] && [ "$(id -u)" != 0 ]; then
  die "the checkout $REPO is $owner's: run $0 as $owner or root"
fi
# git refuses a checkout another account owns (safe.directory) unless told this one is fine.
# --no-optional-locks: `git status` run as root doesn't rewrite the owner's .git/index (that
# would leave the index root's).
git_() { git --no-optional-locks -c safe.directory="$REPO" -C "$REPO" "$@"; }

# The commit bin/tinyguy was built from, and whether that build had local changes.
built_from() {
  [ -x "$BIN" ] || return 0
  (cd / && GOTOOLCHAIN=local go version -m "$BIN" 2>/dev/null) \
    | awk -F= '/^[[:space:]]*build[[:space:]]+vcs.revision=/ {r=$2} /^[[:space:]]*build[[:space:]]+vcs.modified=/ {m=$2} END {print r, m}'
}

head=$(git_ rev-parse HEAD 2>/dev/null || true)
dirty=$(git_ status --porcelain 2>/dev/null | head -1 || true)

GO=$(command -v go || true)
[ -n "$GO" ] || { [ -x /usr/local/go/bin/go ] && GO=/usr/local/go/bin/go; } || true
if [ -n "$GO" ] && [ -n "$head" ] && [ -z "$dirty" ]; then
  PATH="$(dirname "$GO"):$PATH"
  read -r rev modified <<<"$(built_from)" || true
  if [ "${rev:-}" = "$head" ] && [ "${modified:-}" = false ]; then
    echo "ok bin/tinyguy is built from ${head:0:12}"
    exit 0
  fi
fi

if [ -z "$GO" ]; then
  if [ $CHECK = 1 ]; then echo "would install golang-go and build bin/tinyguy"; exit 0; fi
  [ "$(id -u)" = 0 ] || die "no Go toolchain (go): sudo apt-get install golang-go (setup/base.sh installs it)"
  command -v apt-get >/dev/null || die "no Go toolchain (go), and no apt-get to install it with"
  DEBIAN_FRONTEND=noninteractive apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq golang-go >/dev/null || die "golang-go didn't install"
  GO=$(command -v go) || die "golang-go is installed but there is no go command"
fi
if [ $CHECK = 1 ]; then
  if [ -x "$BIN" ]; then echo "would build bin/tinyguy again (${head:0:12}${dirty:+, with local changes})"
  else echo "would build bin/tinyguy (${head:0:12})"; fi
  exit 0
fi

# The toolchain go.mod asks for: its toolchain line, else its go line (1.27 is go1.27.0).
want=$(awk '$1 == "toolchain" {print $2; exit}' "$REPO/go.mod")
if [ -z "$want" ]; then
  v=$(awk '$1 == "go" {print $2; exit}' "$REPO/go.mod")
  [[ $v =~ ^[0-9]+\.[0-9]+$ ]] && v=$v.0
  want=go$v
fi
have=$(cd / && GOTOOLCHAIN=local "$GO" env GOVERSION)
# A local toolchain at least as new builds it; an older one fetches the one go.mod names.
if [ "$(printf '%s\n%s\n' "${want#go}" "${have#go}" | sort -V | head -1)" = "${want#go}" ]; then tc=local; used=$have
else tc=$want; used=$want; fi

build=(env PATH="$(dirname "$GO"):/usr/local/bin:/usr/bin:/bin" GOTOOLCHAIN="$tc" CGO_ENABLED=0 GOFLAGS=-mod=readonly
       "$GO" build -trimpath -buildvcs=true -o "$REPO/bin/.tinyguy.new" ./cmd/tinyguy)
umask 022
if [ "$me" = "$owner" ]; then
  (cd "$REPO" && "${build[@]}") || die "bin/tinyguy didn't build (above)"
else
  # As the owner, with the owner's home: the build cache, the modules and a downloaded
  # toolchain live there, not in root's.
  sudo -u "$owner" -H bash -c 'cd "$1" && shift && umask 022 && "$@"' _ "$REPO" "${build[@]}" \
    || die "bin/tinyguy didn't build (above)"
fi
chmod 755 "$REPO/bin/.tinyguy.new"
mv -f "$REPO/bin/.tinyguy.new" "$BIN"
echo "built bin/tinyguy (${head:0:12}${dirty:+, with local changes}; Go ${used#go})"
