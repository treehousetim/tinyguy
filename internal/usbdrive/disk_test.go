package usbdrive

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// diskSetup is setup with the seams of disk.go: every program installed, every device
// there, and what sfdisk was told recorded.
func diskSetup(t *testing.T) (*fx, *[]string) {
	f := setup(t)
	os_, oh, oe := Script, HasTool, Exists
	t.Cleanup(func() { Script, HasTool, Exists = os_, oh, oe })
	HasTool = func(string) bool { return true }
	Exists = func(string) bool { return true }
	var scripts []string
	Script = func(args []string, stdin string, _ time.Duration) (CmdResult, error) {
		f.cmds = append(f.cmds, strings.Join(args, " "))
		scripts = append(scripts, stdin)
		return CmdResult{}, nil
	}
	return f, &scripts
}

func drive(t *testing.T, name string) *Drive {
	t.Helper()
	dr, err := Find(name)
	if err != nil {
		t.Fatal(err)
	}
	return dr
}

func TestListHasThePartitionTableAndWhereEachPartitionStarts(t *testing.T) {
	f := setup(t)
	os.MkdirAll(filepath.Join(SysBlock, "sdb", "sdb1"), 0o755)
	os.WriteFile(filepath.Join(SysBlock, "sdb", "sdb1", "start"), []byte("2048\n"), 0o644)
	f.answer = func(args []string) (CmdResult, bool) {
		if args[0] == "blkid" && args[len(args)-1] == "/dev/sdb" {
			return CmdResult{Stdout: "DEVNAME=/dev/sdb\nPTUUID=x\nPTTYPE=gpt\n"}, true
		}
		return CmdResult{}, false
	}
	dr := drive(t, "sdb")
	if dr.Table != "gpt" || len(dr.Volumes) != 1 || dr.Volumes[0].Start != 2048*512 {
		t.Fatalf("%+v", dr)
	}
}

func TestEraseWipesEachPartitionThenTheDrive(t *testing.T) {
	f, _ := diskSetup(t)
	if err := Erase(drive(t, "sdb")); err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, c := range f.cmds {
		if strings.HasPrefix(c, "wipefs") {
			got = append(got, c)
		}
	}
	if strings.Join(got, "; ") != "wipefs --all /dev/sdb1; wipefs --all /dev/sdb" {
		t.Fatal(got)
	}
}

func TestNothingTouchesADriveInUse(t *testing.T) {
	f, scripts := diskSetup(t)
	WriteMarker(Marker{UUID: homeUUID, People: map[string]int64{}})
	home := drive(t, "sdc")
	one := []PartSpec{{FSType: "ext4"}}
	for _, err := range []error{Erase(home), Partition(home, one), Format(home, "sdc1", "ext4", "")} {
		if err == nil || !strings.Contains(err.Error(), "home drive") {
			t.Fatal(err)
		}
	}
	// something built on a partition (an encrypted volume)
	os.MkdirAll(filepath.Join(SysBlock, "sdb", "sdb1", "holders", "dm-0"), 0o755)
	if err := Erase(drive(t, "sdb")); err == nil || !strings.Contains(err.Error(), "built on sdb1") {
		t.Fatal(err)
	}
	if f.ran("wipefs") || f.ran("mkfs") || len(*scripts) != 0 {
		t.Fatal(f.cmds)
	}
}

func TestPartitionWritesAGPTTableAndMakesEachFileSystem(t *testing.T) {
	f, scripts := diskSetup(t)
	parts := []PartSpec{{Size: 20 << 30, FSType: "ext4", Label: "backup"}, {Size: 1 << 30, FSType: "fat32", Label: "boot"}, {Size: 2 << 30}, {FSType: "exfat", Label: "SHARED"}}
	if err := Partition(drive(t, "sdb"), parts); err != nil {
		t.Fatal(err)
	}
	want := "label: gpt\n" +
		"size=20480MiB, type=0FC63DAF-8483-4772-8E79-3D69D8477DE4\n" +
		"size=1024MiB, type=EBD0A0A2-B9E5-4433-87C0-68B6B72699C7\n" +
		"size=2048MiB, type=0FC63DAF-8483-4772-8E79-3D69D8477DE4\n" +
		"type=EBD0A0A2-B9E5-4433-87C0-68B6B72699C7\n"
	if len(*scripts) != 1 || (*scripts)[0] != want {
		t.Fatalf("%q", *scripts)
	}
	for _, c := range []string{"sfdisk --wipe always --wipe-partitions always /dev/sdb", "mkfs.ext4 -F -q -m 0 -L backup /dev/sdb1",
		"mkfs.vfat -F 32 -n BOOT /dev/sdb2", "mkfs.exfat -L SHARED /dev/sdb4"} {
		if !f.ran(c) {
			t.Fatal(c, f.cmds)
		}
	}
	if f.ran("/dev/sdb3") { // no file system asked for
		t.Fatal(f.cmds)
	}
	// the old file systems are wiped before the table is written
	wipe, table := -1, -1
	for i, c := range f.cmds {
		if c == "wipefs --all /dev/sdb" {
			wipe = i
		} else if strings.HasPrefix(c, "sfdisk") {
			table = i
		}
	}
	if wipe < 0 || table < wipe {
		t.Fatal(f.cmds)
	}
}

func TestPartitionRefusesALayoutThatDoesNotFit(t *testing.T) {
	f, scripts := diskSetup(t)
	dr := drive(t, "sdb") // 128 GB
	for want, parts := range map[string][]PartSpec{
		"1 to 8":             {},
		"only the last":      {{FSType: "ext4"}, {FSType: "ext4"}},
		"smaller than 64 MB": {{Size: 1 << 20, FSType: "ext4"}, {FSType: "ext4"}},
		"doesn't fit":        {{Size: 100 << 30, FSType: "ext4"}, {Size: 100 << 30, FSType: "ext4"}},
		"leave it less":      {{Size: 128000000000 - 3<<20, FSType: "ext4"}, {FSType: "ext4"}},
		"a label is":         {{FSType: "ext4", Label: "has a space"}},
		"isn't a file":       {{FSType: "ntfs"}},
	} {
		if err := Partition(dr, parts); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatal(want, err)
		}
	}
	HasTool = func(name string) bool { return name != "mkfs.exfat" }
	if err := Partition(dr, []PartSpec{{FSType: "exfat"}}); err == nil || !strings.Contains(err.Error(), "isn't installed") {
		t.Fatal(err)
	}
	if got := strings.Join(Formats(), ","); got != "ext4,fat32" {
		t.Fatal(got)
	}
	big := &Drive{Name: "sde", Path: "/dev/sde", Size: 4 << 40}
	if err := Partition(big, []PartSpec{{FSType: "fat32"}}); err == nil || !strings.Contains(err.Error(), "2 TB") {
		t.Fatal(err)
	}
	if f.ran("wipefs") || len(*scripts) != 0 {
		t.Fatal(f.cmds)
	}
}

func TestPartitionWaitsForEachPartitionToShow(t *testing.T) {
	_, _ = diskSetup(t)
	Exists = func(string) bool { return false }
	if err := Partition(drive(t, "sdb"), []PartSpec{{FSType: "ext4"}}); err == nil || !strings.Contains(err.Error(), "sdb1 didn't show") {
		t.Fatal(err)
	}
}

func TestFormatMakesOnePartitionsFileSystemAndSetsItsType(t *testing.T) {
	f, _ := diskSetup(t)
	f.answer = func(args []string) (CmdResult, bool) {
		if args[0] == "blkid" && args[len(args)-1] == "/dev/sdb" {
			return CmdResult{Stdout: "PTTYPE=dos\n"}, true
		}
		return CmdResult{}, false
	}
	dr := drive(t, "sdb")
	if err := Format(dr, "sdb1", "ext4", "work"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"sfdisk --part-type /dev/sdb 1 83", "wipefs --all /dev/sdb1", "mkfs.ext4 -F -q -m 0 -L work /dev/sdb1"} {
		if !f.ran(c) {
			t.Fatal(c, f.cmds)
		}
	}
	for want, a := range map[string][2]string{"no partition called": {"sdb9", "ext4"}, "pick a file system": {"sdb1", ""}, "has no partition called sdb": {"sdb", "ext4"}} {
		if err := Format(dr, a[0], a[1], ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatal(want, err)
		}
	}
}

func TestPeekSaysAMacDriveCannotBeRead(t *testing.T) {
	f := setup(t)
	f.lsblk = strings.Replace(lsblkOut, `"fstype":"exfat"`, `"fstype":"apfs"`, 1)
	if _, err := Peek("sdb1"); err == nil || !strings.Contains(err.Error(), "Mac-formatted (APFS)") || f.ran("mount") {
		t.Fatal(err, f.cmds)
	}
}

// an ext4 partition with something on it already
const partUUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

func ext4Part(f *fx) {
	f.lsblk = strings.Replace(lsblkOut, `"fstype":"exfat","label":"PHOTOS","uuid":"AAAA-BBBB"`, `"fstype":"ext4","label":"data","uuid":"`+partUUID+`"`, 1)
}

func TestRunUsesAnExt4PartitionAsItIs(t *testing.T) {
	f := setup(t)
	ext4Part(f)
	f.home("sam")
	f.home("pat")
	// the partition already holds a folder called pat
	os.MkdirAll(filepath.Join(MountPoint, "pat"), 0o755)
	st := Run("alice@example.com", "sdb1", false, false, []string{"sam", "pat"})
	if st.Phase != PhaseReady || st.UUID != partUUID {
		t.Fatalf("%+v", st)
	}
	if f.ran("wipefs") || f.ran("mkfs") {
		t.Fatalf("nothing is erased: %v", f.cmds)
	}
	if !strings.Contains(read(t, FstabPath), "UUID="+partUUID+" "+MountPoint+" ext4 ") || !f.ran("mount "+MountPoint) {
		t.Fatal(read(t, FstabPath), f.cmds)
	}
	if m := ReadMarker(); m.UUID != partUUID || !m.Adopted || m.Size != 127000000000 || len(m.People) != 0 {
		t.Fatalf("%+v", m)
	}
	if st.People[0].State != Copied || st.People[1].State != Failed || !strings.Contains(st.People[1].Error, "already has a folder called pat") {
		t.Fatalf("%+v", st.People)
	}
	if len(f.streams) != 1 || !strings.Contains(f.streams[0], filepath.Join(MountPoint, "sam")+"/") {
		t.Fatal(f.streams)
	}
	// sam's folder is Tiny Guy's own: a second copy (after a failed one) goes ahead
	os.MkdirAll(filepath.Join(MountPoint, "sam"), 0o755)
	os.Remove(StatePath)
	if st := Run("a", "sdb", false, false, []string{"sam"}); st.People[0].State != Copied {
		t.Fatalf("%+v", st)
	}
}

func TestRunDoesNotAdoptWhatCannotHoldHomeFolders(t *testing.T) {
	f := setup(t)
	if st := Run("a", "sdb1", false, false, nil); st.Phase != PhaseError || !strings.Contains(st.Error, "isn't ext4") {
		t.Fatalf("an exFAT partition: %+v", st)
	}
	ext4Part(f)
	WriteMarker(Marker{UUID: homeUUID, People: map[string]int64{"sam": 1}})
	if st := Run("a", "sdb1", false, false, nil); st.Phase != PhaseError || !strings.Contains(st.Error, "people on it") {
		t.Fatalf("%+v", st)
	}
	if strings.Contains(read(t, FstabPath), partUUID) {
		t.Fatal(read(t, FstabPath))
	}
}

func TestTheCopySaysHowMuchItHasCopied(t *testing.T) {
	f := setup(t)
	WriteMarker(Marker{UUID: homeUUID, People: map[string]int64{}})
	f.mounted[MountPoint] = true
	f.home("sam")
	f.stream = func(args []string, line func(string)) (int, error) {
		line("sending incremental file list")
		line("    524,288,000   3%  104.86MB/s    0:00:04 (xfr#12, ir-chk=1021/2043)")
		line("  1,234,567,890  45%   98.10MB/s    0:00:12 (xfr#40, to-chk=20/2043)")
		return 0, nil
	}
	st := Run("a", "sdc", false, false, []string{"sam"})
	if p := st.People[0]; p.State != Copied || p.Done != 1234567890 || p.Rate != "98.10MB/s" {
		t.Fatalf("%+v", p)
	}
	if strings.Contains(st.Output, "xfr#") || !strings.Contains(st.Output, "sending incremental file list") {
		t.Fatalf("progress lines stay out of the output: %q", st.Output)
	}
}

func TestTheRestartHoldsThenFinishesWithTheMachineUp(t *testing.T) {
	f := setup(t)
	ready(t, f, "sam")
	sam := filepath.Join(HomeRoot, "sam")
	st := Hold()
	// held: an empty read-only file system over the home folder, and the move says whose
	if st.Phase != PhaseFinish || st.Boot != "boot-1" || st.People[0].State != Held || !heldHome("sam") || !Busy() {
		t.Fatalf("%+v", st)
	}
	if !f.ran("mount -t tmpfs -o ro,nosuid,nodev,noexec,size=64k,mode=0555 " + HoldSource + " " + sam) {
		t.Fatal(f.cmds)
	}
	if _, err := os.Lstat(filepath.Join(UnitDir, HoldUnit)); !os.IsNotExist(err) {
		t.Fatal("the hold's unit is still there")
	}
	if len(f.streams) != 0 {
		t.Fatal("the hold copies nothing")
	}
	// the finish reads the original through the second mount of /home, and says how far it is
	f.stream = func(args []string, line func(string)) (int, error) {
		c := strings.Join(args, " ")
		if !strings.Contains(c, filepath.Join(UnderDir, "sam")+"/ "+filepath.Join(MountPoint, "sam")+"/") {
			t.Errorf("not from under the hold: %s", c)
		}
		if strings.Contains(c, "--info=progress2") {
			line("     12,345,678   0%   10.00MB/s    0:00:01 (xfr#3, to-chk=1000/4000)")
		}
		return 0, nil
	}
	st = Finish()
	p := st.People[0]
	if st.Phase != PhaseDone || p.State != Moved || p.Files != 3000 || p.FilesTotal != 4000 || p.Done != 12345678 {
		t.Fatalf("%+v", st)
	}
	if heldHome("sam") || !f.ran("umount "+sam) || !f.ran("mount --bind "+filepath.Join(MountPoint, "sam")+" "+sam) || !f.ran("systemctl try-restart --no-block tinyguy-term@sam.service") {
		t.Fatal(f.cmds)
	}
	if f.mounted[UnderDir] {
		t.Fatal("the second mount of /home is still there")
	}
}

func TestARestartPartThatWasCutOffLeavesPeopleOnTheirOriginal(t *testing.T) {
	f := setup(t)
	ready(t, f, "sam", "pat")
	Hold()
	// pat's part got as far as the record; then the machine went down
	m := ReadMarker()
	m.People["pat"] = 5
	WriteMarker(m)
	st := Release()
	if st.Phase != PhaseError || st.People[0].State != Failed || !strings.Contains(st.People[0].Error, "cut off") || st.People[1].State != Moved {
		t.Fatalf("%+v", st)
	}
	if heldHome("sam") || heldHome("pat") || !f.ran("mount --bind "+filepath.Join(MountPoint, "pat")+" "+filepath.Join(HomeRoot, "pat")) {
		t.Fatal(f.cmds)
	}
	// a finish that ended needs nothing
	n := len(f.cmds)
	if Release(); len(f.cmds) != n {
		t.Fatal(f.cmds[n:])
	}
	// one from an earlier start of the machine isn't under way, and doesn't run
	ready(t, f, "sam")
	Hold()
	BootID = func() string { return "boot-2" }
	if Busy() || len(Finish().People) != 1 || f.ran("rsync") {
		t.Fatal("a finish from before this start ran")
	}
}

func TestRunUsesAFileSystemOverTheWholeDriveAsItIs(t *testing.T) {
	f := setup(t)
	// sdc: ext4 over the whole drive, not mounted, and no home drive recorded
	f.lsblk = strings.Replace(lsblkOut, `"mountpoints":["/mnt/tinyguy-home"]`, `"mountpoints":[null]`, 1)
	f.home("sam")
	st := Run("a", "sdc", false, false, []string{"sam"})
	if st.Phase != PhaseReady || f.ran("wipefs") || f.ran("mkfs") {
		t.Fatalf("%+v %v", st, f.cmds)
	}
	if m := ReadMarker(); m.UUID != homeUUID || !m.Adopted {
		t.Fatalf("%+v", m)
	}
}

func TestFinishHoldsFirstWhenTheHoldDidNotRun(t *testing.T) {
	f := setup(t)
	ready(t, f, "sam")
	if st := Finish(); st.Phase != PhaseDone || st.People[0].State != Moved || !f.ran("mount -t tmpfs") {
		t.Fatalf("%+v %v", st, f.cmds)
	}
}
