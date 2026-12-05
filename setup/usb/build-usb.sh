#!/bin/bash
# Build the automated-install image for a new server, on a Mac (or Linux):
#
#   setup/usb/build-usb.sh --key ~/.ssh/<name>_ed25519.pub [--key ...] [--out <file.iso>]
#
# Downloads the current Debian netinst ISO, checks its SHA-512 against Debian's list,
# and adds preseed.cfg + late.sh + the SSH keys, with a first boot-menu entry
# "Automated install (tinyguy preseed) - ERASES the internal disk". The stock
# entries stay, so the stick still works as a normal installer and rescue disk.
#
# The stick holds no secrets: Wi-Fi and the user password are asked at install time,
# the root password is generated on the machine. The keys are public keys.
#
# Then write it to the stick yourself (macOS needs your password and Terminal's
# Full Disk Access; check the disk number first with `diskutil list external`):
#   diskutil unmountDisk /dev/diskN && sudo dd if=<file.iso> of=/dev/rdiskN bs=4m status=progress && sync && diskutil eject /dev/diskN
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
KEYS=(); OUT=
while [ $# -gt 0 ]; do
  case "$1" in
    --key) KEYS+=("${2:?--key needs a .pub file}"); shift ;;
    --out) OUT=${2:?--out needs a file name}; shift ;;
    *) echo "usage: $0 --key <file.pub> [--key ...] [--out file.iso]" >&2; exit 2 ;;
  esac
  shift
done
[ ${#KEYS[@]} -gt 0 ] || { echo "Give at least one --key (the public key setup/new-machine.sh will use)." >&2; exit 2; }
for k in "${KEYS[@]}"; do grep -qE '^ssh-(ed25519|ecdsa)' "$k" || { echo "$k isn't an Ed25519/ECDSA public key (no RSA: the servers refuse it)." >&2; exit 2; }; done
command -v xorriso >/dev/null || { echo "xorriso is needed (macOS: brew install xorriso)." >&2; exit 2; }

BASE=https://cdimage.debian.org/debian-cd/current/amd64/iso-cd
work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
ISO=$(curl -fsSL "$BASE/" | grep -oE 'debian-[0-9.]+-amd64-netinst\.iso' | sort -uV | tail -1)
[ -n "$ISO" ] || { echo "Couldn't find the netinst ISO at $BASE" >&2; exit 1; }
OUT=${OUT:-$PWD/${ISO%.iso}-tinyguy-preseed.iso}
echo "==> $ISO"
mkdir "$work/dl"
curl -fL --progress-bar -o "$work/dl/$ISO" "$BASE/$ISO"
curl -fsSL -o "$work/dl/SHA512SUMS" "$BASE/SHA512SUMS"
(cd "$work/dl" && grep " $ISO\$" SHA512SUMS | shasum -a 512 -c -) || { echo "Checksum mismatch: not using it." >&2; exit 1; }

mkdir "$work/preseed"
cp "$HERE/preseed.cfg" "$HERE/late.sh" "$work/preseed/"
cat "${KEYS[@]}" > "$work/preseed/authorized_keys"
xorriso -osirrox on -indev "$work/dl/$ISO" -extract /boot/grub/grub.cfg "$work/grub.cfg" -extract /isolinux/txt.cfg "$work/txt.cfg" 2>/dev/null
chmod u+w "$work/grub.cfg" "$work/txt.cfg"
entry="auto=true priority=high preseed/file=/cdrom/preseed/preseed.cfg vga=788"
awk -v e="$entry" '/^menuentry --hotkey=g .Graphical install/ && !done {
  print "menuentry --hotkey=a '"'"'Automated install (tinyguy preseed) - ERASES the internal disk'"'"' {"
  print "    set background_color=black"
  print "    linux    /install.amd/vmlinuz " e " --- quiet"
  print "    initrd   /install.amd/initrd.gz"
  print "}"; done=1 } { print }' "$work/grub.cfg" > "$work/grub.new" && mv "$work/grub.new" "$work/grub.cfg"
grep -q 'Automated install (tinyguy' "$work/grub.cfg" || { echo "Couldn't add the boot entry (grub.cfg layout changed?)." >&2; exit 1; }
{ printf 'label auto-tinyguy\n\tmenu label ^Automated install (tinyguy preseed) - ERASES disk\n\tkernel /install.amd/vmlinuz\n\tappend %s initrd=/install.amd/initrd.gz --- quiet\n' "$entry"; cat "$work/txt.cfg"; } > "$work/txt.new"
mv "$work/txt.new" "$work/txt.cfg"

rm -f "$OUT"
xorriso -indev "$work/dl/$ISO" -outdev "$OUT" \
  -map "$work/preseed" /preseed -map "$work/grub.cfg" /boot/grub/grub.cfg -map "$work/txt.cfg" /isolinux/txt.cfg \
  -boot_image any replay 2>&1 | grep -iE "^xorriso : (FAILURE|SORRY)" && exit 1 || true
xorriso -indev "$OUT" -report_el_torito plain 2>/dev/null | grep -q "UEFI" || { echo "The image lost its UEFI boot entry." >&2; exit 1; }
echo "==> $OUT ($(du -h "$OUT" | cut -f1)), keys: ${KEYS[*]}"
echo "Write it to the stick (check the disk number first: diskutil list external):"
echo "  diskutil unmountDisk /dev/diskN && sudo dd if=$OUT of=/dev/rdiskN bs=4m status=progress && sync && diskutil eject /dev/diskN"
