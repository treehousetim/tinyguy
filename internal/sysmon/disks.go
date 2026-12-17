package sysmon

import (
	"os"
	"sort"
	"strings"

	"github.com/treehousetim/tinyguy/internal/usbdrive"
)

// Disk is one mounted disk in the answer: how full its file system is.
type Disk struct {
	Name  string `json:"name"`  // "Internal disk", "Home drive", or where it is mounted
	Mount string `json:"mount"` // /
	Total int64  `json:"total"`
	Used  int64  `json:"used"`
	Free  int64  `json:"free"`
}

// MountsFile is the kernel's list of what is mounted (tests replace it).
var MountsFile = "/proc/mounts"

// diskFS are the file systems that are a disk's (not the kernel's own, not a network's).
var diskFS = map[string]bool{"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true, "f2fs": true, "exfat": true,
	"vfat": true, "ntfs": true, "ntfs3": true, "fuseblk": true}

// Disks is the disks with a file system mounted, each once (a file system mounted in
// several places counts where its path is shortest): the one / is on first, then by path.
// The boot partitions, and a USB drive mounted only while its contents are read, are left out.
func Disks() []Disk {
	b, err := os.ReadFile(MountsFile)
	if err != nil {
		return []Disk{}
	}
	at := map[string]string{} // device -> its shortest mount point
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || !strings.HasPrefix(f[0], "/dev/") || !diskFS[f[2]] {
			continue
		}
		m := strings.ReplaceAll(f[1], `\040`, " ")
		if m == "/boot" || strings.HasPrefix(m, "/boot/") || strings.HasPrefix(m, usbdrive.PeekDir+"/") || strings.HasPrefix(m, "/snap/") {
			continue
		}
		if cur, ok := at[f[0]]; !ok || len(m) < len(cur) {
			at[f[0]] = m
		}
	}
	out := []Disk{}
	for _, m := range at {
		u, ok := DiskUsageOK(m)
		if !ok || u.Total == 0 {
			continue
		}
		name := m
		switch m {
		case "/":
			name = "Internal disk"
		case usbdrive.MountPoint:
			name = "Home drive"
		}
		out = append(out, Disk{Name: name, Mount: m, Total: u.Total, Used: u.Used, Free: u.Free})
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Mount == "/") != (out[j].Mount == "/") {
			return out[i].Mount == "/"
		}
		return out[i].Mount < out[j].Mount
	})
	return out
}
