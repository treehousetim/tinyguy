#!/bin/bash
# Add (or replace) a Wi-Fi network on a tinyguy-style server, so it joins whichever
# known network is in range. Run as root, at the console or over SSH:
#
#   setup/add-wifi.sh "<SSID>" [<interface>]
#
# The SSID is case-sensitive ("AgAu" is not "agau"): copy it exactly. The password is
# read from the keyboard and stored only as a hash (wpa_passphrase), never as text.
#
# The Debian installer writes a single network into /etc/network/interfaces
# (wpa-ssid/wpa-psk). The first time, this moves that network into
# /etc/wpa_supplicant/wpa_supplicant-<iface>.conf and points the interface at it
# (wpa-conf), then restarts the Wi-Fi as a systemd job with a safety net: if the
# router can't be reached within 90 s, the old /etc/network/interfaces comes back
# by itself. After that, adding a network only reloads wpa_supplicant.
set -euo pipefail
die() { echo "✗ $*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || die "Run as root."
SSID=${1:?usage: $0 \"<SSID>\" [<interface>]}
IF=${2:-}
if [ -z "$IF" ]; then for path in /sys/class/net/wl*; do [ -e "$path" ] && { IF=${path##*/}; break; }; done; fi
[ -n "$IF" ] && [ -e "/sys/class/net/$IF" ] || die "No Wi-Fi interface found (give one: $0 \"$SSID\" wlan0)."
[ ${#SSID} -le 32 ] || die "An SSID is at most 32 bytes."
case $SSID in *'"'*|*$'\n'*) die "SSIDs with quotes or newlines aren't supported here." ;; esac
IFACES=/etc/network/interfaces
CONF=/etc/wpa_supplicant/wpa_supplicant-$IF.conf

# Remove any existing block for this SSID (exact, case-sensitive).
drop_ssid() {
  awk -v want="ssid=\"$SSID\"" '
    /^network=\{/ { buf=$0; inblk=1; hit=0; next }
    inblk { buf=buf "\n" $0; if (index($0, want)) hit=1
            if ($0 ~ /^}/) { if (!hit) print buf; inblk=0 }; next }
    { print }' "$1"
}

# 1. Make sure the multi-network file exists (first run: convert the installer's setup).
convert=0
if ! grep -qE "^[[:space:]]*wpa-conf[[:space:]]+$CONF" "$IFACES"; then
  grep -qE "^iface $IF " "$IFACES" || die "$IF has no stanza in $IFACES."
  convert=1
  old_ssid=$(awk -v i="$IF" '$1=="iface"{x=($2==i)} x && $1=="wpa-ssid"{sub(/^[ \t]*wpa-ssid[ \t]+/,""); print}' "$IFACES")
  old_psk=$(awk -v i="$IF" '$1=="iface"{x=($2==i)} x && $1=="wpa-psk"{print $2}' "$IFACES")
  umask 077
  {
    printf 'ctrl_interface=DIR=/run/wpa_supplicant GROUP=netdev\nupdate_config=0\ncountry=US\n'
    if [ -n "$old_ssid" ]; then
      if [[ $old_psk =~ ^[0-9a-fA-F]{64}$ ]]; then pl="psk=$old_psk"; else pl="psk=\"$old_psk\""; fi
      printf '\n# From the installer\nnetwork={\n\tssid="%s"\n\t%s\n\tpriority=5\n}\n' "$old_ssid" "$pl"
    fi
  } > "$CONF.new"
fi

# 2. The new network, from the password typed now (only the hash is kept).
src=$CONF; [ $convert = 1 ] && src=$CONF.new
echo "Wi-Fi password for \"$SSID\" (not shown):"
block=$(wpa_passphrase "$SSID" | grep -v '#psk') || die "wpa_passphrase refused that (8-63 characters)."
umask 077
{ drop_ssid "$src"; printf '\n# Added %s by setup/add-wifi.sh\n%s\n' "$(date +%F)" "$block"; } > "$CONF.tmp"
mv "$CONF.tmp" "$CONF"; rm -f "$CONF.new"; chmod 600 "$CONF"
echo "✓ saved \"$SSID\" in $CONF (hashed)"

if [ $convert = 0 ]; then
  wpa_cli -i "$IF" reconfigure >/dev/null && echo "✓ wpa_supplicant reloaded: $(grep -c '^network=' "$CONF") networks configured"
  exit 0
fi

# 3. First time: point the interface at the file, restart Wi-Fi with automatic rollback.
backup=/root/interfaces.before-multiwifi.$(date +%Y%m%d%H%M%S)
cp -p "$IFACES" "$backup"
awk -v IF="$IF" -v CONF="$CONF" '
  $1=="iface" && $2==IF { print; inif=1; print "\twpa-conf " CONF; next }
  inif && $1 ~ /^wpa-(ssid|psk)$/ { next }
  /^[^[:space:]]/ { inif=0 }
  { print }' "$backup" > "$IFACES.new"
chmod 600 "$IFACES.new"; mv "$IFACES.new" "$IFACES"
gw=$(ip -4 route show default dev "$IF" | awk '{print $3; exit}')
cat > /root/switch-wifi.sh <<EOS
#!/bin/sh
systemctl restart ifup@$IF
for i in \$(seq 1 90); do ping -c1 -W1 ${gw:-1.1.1.1} >/dev/null 2>&1 && { echo OK > /root/switch-wifi.result; exit 0; }; sleep 1; done
cp -p $backup $IFACES
systemctl restart ifup@$IF
echo ROLLED-BACK > /root/switch-wifi.result
EOS
chmod 700 /root/switch-wifi.sh; rm -f /root/switch-wifi.result
systemd-run --unit="switch-wifi-$(date +%s)" --collect /root/switch-wifi.sh >/dev/null
echo "✓ switching $IF to the multi-network file (old settings: $backup)."
echo "  The Wi-Fi restarts now; SSH over it drops for a few seconds. Result in /root/switch-wifi.result"
echo "  (OK, or ROLLED-BACK if the router at ${gw:-?} couldn't be reached within 90 s)."
