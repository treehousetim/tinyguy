package usbdrive

// A USB drive's partitions: erasing the drive, giving it a partition table with file
// systems, and formatting one partition. The root helper asks for these (ops
// usb_disk_erase, usb_disk_partition, usb_volume_format) after it has checked that the
// drive is the one the admin saw. None of them touches the home drive, a drive with
// something mounted, or one a move is using.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// PartSpec is a partition to make.
type PartSpec struct {
	Size   int64  `json:"size"`   // bytes; 0 for the last one: the rest of the drive
	FSType string `json:"fstype"` // one of Formats, or "" for no file system
	Label  string `json:"label"`
}

const (
	// MaxParts is how many partitions Partition makes.
	MaxParts = 8
	// MinPart is the smallest partition.
	MinPart = 64 << 20
	// fat32Max is the largest FAT32 file system.
	fat32Max = 2 << 40
	mib      = 1 << 20
)

// formats are the file systems a partition can get, each with the program that makes it
// and its partition type in a GPT and in an MBR table.
var formats = []struct{ name, tool, gpt, mbr string }{
	{"ext4", "mkfs.ext4", "0FC63DAF-8483-4772-8E79-3D69D8477DE4", "83"},
	{"exfat", "mkfs.exfat", "EBD0A0A2-B9E5-4433-87C0-68B6B72699C7", "7"},
	{"fat32", "mkfs.vfat", "EBD0A0A2-B9E5-4433-87C0-68B6B72699C7", "c"},
}

// HasTool says whether a program is installed (tests replace it).
var HasTool = func(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// Exists says whether a device is there (tests replace it).
var Exists = func(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Formats is the file systems this machine can make: the ones whose program is installed.
func Formats() []string {
	out := []string{}
	for _, f := range formats {
		if HasTool(f.tool) {
			out = append(out, f.name)
		}
	}
	return out
}

var labelRE = regexp.MustCompile(`^[A-Za-z0-9_-]{0,11}$`)

// checkFormat is why a file system of size bytes can't be made as asked (nil when it can).
// fstype "" (no file system) passes when none is true.
func checkFormat(fstype, label string, size int64, none bool) error {
	if !labelRE.MatchString(label) {
		return errors.New("a label is up to 11 letters, digits, - and _")
	}
	if fstype == "" {
		if none {
			return nil
		}
		return errors.New("pick a file system")
	}
	for _, f := range formats {
		if f.name != fstype {
			continue
		}
		if !HasTool(f.tool) {
			return fmt.Errorf("%s isn't installed here, so %s can't be made", f.tool, fstype)
		}
		if fstype == "fat32" && size > fat32Max {
			return errors.New("FAT32 holds up to 2 TB: pick exFAT for a larger partition")
		}
		return nil
	}
	return fmt.Errorf("%q isn't a file system this machine makes", fstype)
}

// partType is fstype's partition type in a table of the kind given ("gpt" or "dos").
func partType(fstype, table string) string {
	for _, f := range formats {
		if f.name == fstype && table == "dos" {
			return f.mbr
		} else if f.name == fstype {
			return f.gpt
		}
	}
	if table == "dos" {
		return formats[0].mbr
	}
	return formats[0].gpt
}

// held says whether something is built on a device (an encrypted or LVM volume): its
// holders folder in SysBlock has an entry.
func held(dir string) bool {
	es, err := os.ReadDir(filepath.Join(dir, "holders"))
	return err == nil && len(es) > 0
}

// InUse is why the drive can't be erased, partitioned or formatted (nil when it can).
func InUse(dr *Drive) error {
	switch {
	case dr.Home:
		return errors.New("it is the home drive")
	case dr.Busy != "":
		return errors.New(dr.Busy + ": unmount it first")
	case homeDevice() == dr.Name:
		return errors.New("it is mounted as the home drive")
	}
	if held(filepath.Join(SysBlock, dr.Name)) {
		return fmt.Errorf("something on this machine is built on %s", dr.Name)
	}
	for _, v := range dr.Volumes {
		if v.Name != dr.Name && held(filepath.Join(SysBlock, dr.Name, v.Name)) {
			return fmt.Errorf("something on this machine is built on %s", v.Name)
		}
	}
	return nil
}

// settle waits for the kernel and udev to take in a change to a drive.
func settle() {
	_, _ = Cmd([]string{"udevadm", "settle", "--timeout=20"}, 30*time.Second)
}

// unpeek unmounts what Peek left mounted from the drive (a read that was cut off).
func unpeek(dr *Drive) {
	for _, v := range dr.Volumes {
		for _, m := range v.Mounts {
			if strings.HasPrefix(m, PeekDir+"/") {
				_, _ = run(time.Minute, "umount", m)
				_ = os.Remove(m)
			}
		}
	}
}

// Erase removes every file system and the partition table from the drive. What the drive
// held can't be read after it; the drive's whole surface isn't overwritten.
func Erase(dr *Drive) error {
	if err := InUse(dr); err != nil {
		return err
	}
	unpeek(dr)
	for _, v := range dr.Volumes {
		if v.Name == dr.Name {
			continue
		}
		if _, err := run(2*time.Minute, "wipefs", "--all", v.Path); err != nil {
			return err
		}
	}
	if _, err := run(2*time.Minute, "wipefs", "--all", dr.Path); err != nil {
		return err
	}
	settle()
	return nil
}

// partPath is the drive's partition number n: /dev/sdb1, /dev/mmcblk0p1.
func partPath(dr *Drive, n int) string {
	if c := dr.Path[len(dr.Path)-1]; c >= '0' && c <= '9' {
		return fmt.Sprintf("%sp%d", dr.Path, n)
	}
	return fmt.Sprintf("%s%d", dr.Path, n)
}

// CheckParts is why the drive can't be partitioned as asked (nil when it can). Only the
// last partition may have size 0, for the rest of the drive.
func CheckParts(dr *Drive, parts []PartSpec) error {
	if !HasTool("sfdisk") {
		return errors.New("sfdisk isn't installed here (the fdisk package), so a drive can't be partitioned")
	}
	if len(parts) == 0 || len(parts) > MaxParts {
		return fmt.Errorf("a drive gets 1 to %d partitions", MaxParts)
	}
	left := dr.Size - 2*mib // the partition table, at both ends
	for i, p := range parts {
		size := p.Size
		switch {
		case size == 0 && i < len(parts)-1:
			return errors.New("only the last partition can take the rest of the drive")
		case size == 0:
			size = left / mib * mib
		}
		if size < MinPart {
			if p.Size == 0 {
				return errors.New("the partitions before the last leave it less than 64 MB")
			}
			return fmt.Errorf("partition %d is smaller than 64 MB", i+1)
		}
		if size > left {
			return fmt.Errorf("partition %d doesn't fit on the drive", i+1)
		}
		if err := checkFormat(p.FSType, p.Label, size, true); err != nil {
			return fmt.Errorf("partition %d: %w", i+1, err)
		}
		left -= size
	}
	return nil
}

// Partition erases the drive, gives it a GPT partition table with the partitions asked
// for, in order, and makes each one's file system.
func Partition(dr *Drive, parts []PartSpec) error {
	if err := CheckParts(dr, parts); err != nil {
		return err
	}
	if err := Erase(dr); err != nil {
		return err
	}
	script := "label: gpt\n"
	for _, p := range parts {
		if p.Size > 0 {
			script += fmt.Sprintf("size=%dMiB, ", p.Size/mib)
		}
		script += "type=" + partType(p.FSType, "gpt") + "\n"
	}
	args := []string{"sfdisk", "--wipe", "always", "--wipe-partitions", "always", dr.Path}
	r, err := Script(args, script, 2*time.Minute)
	if err != nil {
		return fmt.Errorf("sfdisk didn't run: %w", err)
	}
	if r.Code != 0 {
		return fmt.Errorf("sfdisk failed: %s", lastLine(r))
	}
	settle()
	for i, p := range parts {
		path := partPath(dr, i+1)
		for waited := time.Duration(0); !Exists(path); waited += time.Second {
			if waited >= 20*time.Second {
				return fmt.Errorf("%s didn't show after the drive was partitioned", filepath.Base(path))
			}
			Sleep(time.Second)
		}
		if err := mkfs(path, p.FSType, p.Label); err != nil {
			return err
		}
	}
	settle()
	return nil
}

// Format makes a file system on one of the drive's partitions; what the partition held is
// erased. The partition's type in the table is set to match.
func Format(dr *Drive, volume, fstype, label string) error {
	if err := InUse(dr); err != nil {
		return err
	}
	var vol *Volume
	for i := range dr.Volumes {
		if dr.Volumes[i].Name == volume && volume != dr.Name {
			vol = &dr.Volumes[i]
		}
	}
	if vol == nil {
		return fmt.Errorf("%s has no partition called %s", dr.Name, volume)
	}
	if err := checkFormat(fstype, label, vol.Size, false); err != nil {
		return err
	}
	n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimPrefix(vol.Name, dr.Name), "p"))
	if err != nil || n < 1 {
		return fmt.Errorf("%s isn't a numbered partition of %s", vol.Name, dr.Name)
	}
	unpeek(dr)
	if dr.Table == "gpt" || dr.Table == "dos" {
		if _, err := run(time.Minute, "sfdisk", "--part-type", dr.Path, strconv.Itoa(n), partType(fstype, dr.Table)); err != nil {
			return err
		}
	}
	if _, err := run(2*time.Minute, "wipefs", "--all", vol.Path); err != nil {
		return err
	}
	if err := mkfs(vol.Path, fstype, label); err != nil {
		return err
	}
	settle()
	return nil
}

// mkfs makes the file system (none for fstype "").
func mkfs(path, fstype, label string) error {
	var args []string
	switch fstype {
	case "":
		return nil
	case "ext4":
		args = []string{"mkfs.ext4", "-F", "-q", "-m", "0"}
		if label != "" {
			args = append(args, "-L", label)
		}
	case "exfat":
		args = []string{"mkfs.exfat"}
		if label != "" {
			args = append(args, "-L", label)
		}
	case "fat32":
		args = []string{"mkfs.vfat", "-F", "32"}
		if label != "" {
			args = append(args, "-n", strings.ToUpper(label))
		}
	default:
		return fmt.Errorf("%q isn't a file system this machine makes", fstype)
	}
	_, err := run(30*time.Minute, append(args, path)...)
	return err
}
