#!/bin/sh
# Runs inside the newly installed system at the end of an automated install
# (preseed/late_command). Everything here is either harmless to redo or is what
# setup/base.sh expects to find; base.sh does the real setup afterwards.

# The SSH keys the stick was built with (build-usb.sh --key ...; none in a release's image),
# for root, so setup/new-machine.sh can log in straight after the first boot.
mkdir -p /root/.ssh && chmod 700 /root/.ssh
cat /root/authorized_keys.from-usb >> /root/.ssh/authorized_keys
rm -f /root/authorized_keys.from-usb
chmod 600 /root/.ssh/authorized_keys

# Wi-Fi power saving off (it caused ~110 ms pings and dropouts on tinyguy).
grep -q power_save /etc/network/interfaces || \
  sed -i '/wpa-ssid/i\	post-up /usr/sbin/iw dev $IFACE set power_save off' /etc/network/interfaces

# A random root password: the keyboard login for when the network is down. Nothing
# secret is on the stick. It is kept only in /root/ROOT-PASSWORD.txt (root, 600);
# setup/new-machine.sh shows it once, over SSH as root, to save in a password manager.
PW=$(tr -dc 'A-HJ-NP-Za-km-z2-9' </dev/urandom | head -c 20)
echo "root:$PW" | chpasswd
umask 077
echo "$PW" > /root/ROOT-PASSWORD.txt
umask 022

# The rest of the setup, offered at the first login: setup/install-tinyguy.sh, which removes
# these three files when it is done.
mkdir -p /etc/issue.d
cat > /etc/issue.d/tinyguy-setup.issue <<'EOF'
Tiny Guy isn't set up yet. To finish, log in here as tinyguy, with the password you
chose during the install. Or, to be able to copy and paste, from another computer on
the same network:   ssh tinyguy@\4

EOF

cat > /etc/profile.d/tinyguy-setup.sh <<'EOF'
# Offers Tiny Guy's setup at login until it is done (setup/usb/late.sh).
if [ -t 0 ] && [ -t 1 ] && [ "$(id -un)" = tinyguy ] && [ -x /usr/local/sbin/tinyguy-setup ]; then
  printf "Tiny Guy isn't set up yet. Set it up? [Y/n]: "
  read -r tg_answer
  case $tg_answer in
    [Nn]*) echo "To set it up later: sudo tinyguy-setup" ;;
    *) sudo /usr/local/sbin/tinyguy-setup ;;
  esac
  unset tg_answer
fi
EOF

cat > /usr/local/sbin/tinyguy-setup <<'EOF'
#!/bin/sh
# Downloads Tiny Guy's installer and runs it (setup/usb/late.sh). Safe to run again.
url=https://raw.githubusercontent.com/treehousetim/tinyguy/main/setup/install-tinyguy.sh
dir=$(mktemp -d) || exit 1
trap 'rm -rf "$dir"' EXIT
echo "Downloading the installer..."
if ! curl -fsSL --retry 3 --connect-timeout 15 -o "$dir/install-tinyguy.sh" "$url"; then
  echo "Couldn't download it. Check the network (ip -br addr shows this machine's address),"
  echo "then run: sudo tinyguy-setup"
  exit 1
fi
if ! bash "$dir/install-tinyguy.sh" "$@"; then
  echo "The setup isn't finished. To continue: sudo tinyguy-setup"
  exit 1
fi
EOF
chmod 755 /usr/local/sbin/tinyguy-setup
