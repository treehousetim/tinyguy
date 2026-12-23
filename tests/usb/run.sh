#!/bin/bash
# Install from the USB image (setup/usb/build-usb.sh) in a virtual machine, then start the
# installed system and run Tiny Guy's setup in it.
#
#   tests/usb/run.sh <image.iso>
#
# Needs Linux with KVM, and: xorriso qemu-system-x86 ovmf sshpass. It uses the network (the
# Debian mirror, GitHub). The image is attached as a USB disk beside one NVMe disk, under UEFI.
#
#   1. The installer stops at its question before erasing, and the disk is still unchanged.
#   2. With that question answered, the install finishes.
#   3. The installed system starts, says at its login prompt how to go on, and offers the setup
#      at login; the setup runs as far as it can without a tailnet.
#
# The questions a person answers (country, keyboard, names, password) are given on the kernel
# command line. The rest of that line is the image's own boot entry.
set -euo pipefail
ISO=$(realpath "${1:?the image to test}")
PASS=a-test-password
work=$(mktemp -d)
VM=
trap '[ -z "$VM" ] || kill "$VM" 2>/dev/null || true; rm -rf "$work"' EXIT
fail() {
  echo "FAILED: $*" >&2
  for f in "$work"/*.log; do echo "--- ${f##*/} (its end)" >&2; tail -c 4000 "$f" >&2; done
  exit 1
}

xorriso -osirrox on -indev "$ISO" -extract /install.amd/vmlinuz "$work/vmlinuz" \
  -extract /install.amd/initrd.gz "$work/initrd.gz" -extract /boot/grub/grub.cfg "$work/grub.cfg" 2>/dev/null
entry=$(sed -n '/Install Tiny Guy/,/^}/s/^ *linux *[^ ]* \(.*\) --- quiet$/\1/p' "$work/grub.cfg")
[ -n "$entry" ] || fail "no Tiny Guy entry in the image's boot menu"
answers="debian-installer/country=US keyboard-configuration/xkb-keymap=us time/zone=America/Chicago"
answers+=" netcfg/get_hostname=tgtest netcfg/get_domain=example.com"
answers+=" passwd/user-password=$PASS passwd/user-password-again=$PASS"

DISK=$work/disk.img
truncate -s 24G "$DISK"          # a disk in use: one partition with a file system
echo 'type=linux, start=2048, size=2G' | sfdisk -q --label gpt "$DISK"
mkfs.ext4 -q -E offset=$((2048 * 512)) "$DISK" 2G
before=$(sha256sum "$DISK")
cp /usr/share/OVMF/OVMF_VARS_4M.fd "$work/vars.fd"
start() {  # start <log> <more qemu options>: the machine, in the background, its console in the log
  local log=$1; shift
  qemu-system-x86_64 -enable-kvm -cpu host -machine q35 -smp "$(nproc)" -m 4096 -display none -no-reboot \
    -drive if=pflash,format=raw,readonly=on,file=/usr/share/OVMF/OVMF_CODE_4M.fd \
    -drive if=pflash,format=raw,file="$work/vars.fd" \
    -drive if=none,id=disk,format=raw,cache=unsafe,file="$DISK" -device nvme,drive=disk,serial=tgtest \
    -nic user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:2222-:22 \
    -serial "file:$log" "$@" &
  VM=$!
}
install_vm() {  # install_vm <log> <more kernel options>
  start "$1" -device qemu-xhci -drive if=none,id=stick,format=raw,readonly=on,file="$ISO" \
    -device usb-storage,drive=stick -kernel "$work/vmlinuz" -initrd "$work/initrd.gz" \
    -append "$entry DEBIAN_FRONTEND=text $answers ${2:-} --- console=ttyS0"
}
wait_for() {  # wait_for <seconds> <what for> <command...>: until it succeeds; the machine must keep running
  local n=$1 what=$2; shift 2
  while ! "$@" >/dev/null 2>&1; do
    kill -0 "$VM" 2>/dev/null || fail "the machine stopped before: $what"
    n=$((n - 5)); [ $n -gt 0 ] || fail "no answer in time: $what"
    sleep 5
  done
}

echo "==> 1. the question before erasing"
install_vm "$work/ask.log"
wait_for 600 "the question before erasing the disk" grep -q "configure LVM?" "$work/ask.log"
sleep 5
kill "$VM"; wait "$VM" 2>/dev/null || true
grep -a -B14 "configure LVM?" "$work/ask.log" | tail -15
grep -q nvme "$work/ask.log" || fail "the question doesn't name the disk"
[ "$(sha256sum "$DISK")" = "$before" ] || fail "the disk was changed before the question was answered"

echo "==> 2. the install"
install_vm "$work/install.log" "partman-lvm/confirm=true partman-lvm/confirm_nooverwrite=true"
( sleep 2400; kill "$VM" 2>/dev/null ) & limit=$!
wait "$VM" || fail "the install didn't finish"
kill $limit 2>/dev/null || true
[ "$(du -m "$DISK" | cut -f1)" -gt 800 ] || fail "the install stopped early"

echo "==> 3. the installed system"
start "$work/system.log"
export SSHPASS=$PASS
on() { sshpass -e ssh -p 2222 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR tinyguy@127.0.0.1 "$@"; }
wait_for 300 "an SSH login with the chosen password" on true
wait_for 60 "the text at the login prompt" grep -q "Tiny Guy isn't set up yet" "$work/system.log"
grep -a -A4 "Tiny Guy isn't set up yet" "$work/system.log" | head -5
login=$( { sleep 5; echo n; sleep 2; echo exit; } | on -tt 2>&1 ) || true
grep -q "Set it up?" <<<"$login" || fail "the login doesn't offer the setup: $login"
sudo_on() { echo "$PASS" | on "sudo -S -p '' $*"; }
sudo_on 'test -s /root/ROOT-PASSWORD.txt' || fail "no root password file"
sudo_on 'test ! -e /root/late.sh -a ! -s /root/.ssh/authorized_keys' || fail "something was left in root's home"

echo "==> Tiny Guy's setup, without a tailnet"
sudo_on tinyguy-setup --yes --domain example.com --dns-provider cloudflare \
  --dns-credential CF_API_TOKEN=notarealtokenbutthecorrectlength00000000 --no-tailscale --skip-dns-check \
  || fail "the setup stopped"
echo "==> done"
