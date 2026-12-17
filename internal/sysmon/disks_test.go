package sysmon

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDisksListsEachMountedDiskOnce(t *testing.T) {
	dir := t.TempDir()
	old := MountsFile
	t.Cleanup(func() { MountsFile = old })
	MountsFile = filepath.Join(dir, "mounts")
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "a", "deep")
	os.MkdirAll(b, 0o755)
	os.WriteFile(MountsFile, []byte("proc /proc proc rw 0 0\n"+
		"/dev/sda "+b+" ext4 rw 0 0\n"+ // the same file system, mounted deeper (a bind mount)
		"/dev/sda "+a+" ext4 rw 0 0\n"+
		"/dev/nvme0n1p1 /boot/efi vfat rw 0 0\n"+
		"tmpfs /run tmpfs rw 0 0\n"+
		"/dev/sdz1 "+filepath.Join(dir, "missing")+" ext4 rw 0 0\n"), 0o644)
	ds := Disks()
	if len(ds) != 1 || ds[0].Mount != a || ds[0].Name != a || ds[0].Total <= 0 || ds[0].Used > ds[0].Total {
		t.Fatalf("%+v", ds)
	}
}
