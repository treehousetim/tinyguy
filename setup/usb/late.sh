#!/bin/sh
# Runs inside the newly installed system at the end of an automated install
# (preseed/late_command). Everything here is either harmless to redo or is what
# setup/base.sh expects to find; base.sh does the real setup afterwards.

# The SSH keys the stick was built with (build-usb.sh --key ...), for root, so
# setup/new-machine.sh can log in straight after the first boot.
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
