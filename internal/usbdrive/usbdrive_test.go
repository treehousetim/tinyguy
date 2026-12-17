package usbdrive

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const lsblkOut = `{"blockdevices": [
 {"name":"nvme0n1","path":"/dev/nvme0n1","size":256000000000,"type":"disk","tran":"nvme","model":"Internal","vendor":null,"serial":"N1","fstype":null,"label":null,"uuid":null,"mountpoints":[null],
  "children":[{"name":"nvme0n1p2","path":"/dev/nvme0n1p2","size":255000000000,"type":"part","tran":null,"fstype":"ext4","label":null,"uuid":"root-uuid","mountpoints":["/"]}]},
 {"name":"sdb","path":"/dev/sdb","size":128000000000,"type":"disk","tran":"usb","model":"Ultra ","vendor":"SanDisk ","serial":"S123","fstype":null,"label":null,"uuid":null,"mountpoints":[null],
  "children":[{"name":"sdb1","path":"/dev/sdb1","size":127000000000,"type":"part","tran":null,"fstype":"exfat","label":"PHOTOS","uuid":"AAAA-BBBB","mountpoints":[null]}]},
 {"name":"sdc","path":"/dev/sdc","size":500000000000,"type":"disk","tran":"usb","model":"Elements","vendor":"WD","serial":"W9","fstype":"ext4","label":"tinyguy-home","uuid":"11111111-2222-3333-4444-555555555555","mountpoints":["/mnt/tinyguy-home"]},
 {"name":"sdd","path":"/dev/sdd","size":0,"type":"disk","tran":"usb","model":"Card Reader","vendor":null,"serial":null,"fstype":null,"label":null,"uuid":null,"mountpoints":[null]}
]}`

const homeUUID = "11111111-2222-3333-4444-555555555555"

// fx is the package on a temporary folder: every place, and every command recorded.
type fx struct {
	t       *testing.T
	root    string
	cmds    []string
	streams []string
	mounted map[string]bool
	free    int64
	lsblk   string
	answer  func(args []string) (CmdResult, bool) // a command's answer, when it has one of its own
	stream  func(args []string, line func(string)) (int, error)
}

func setup(t *testing.T) *fx {
	f := &fx{t: t, root: t.TempDir(), mounted: map[string]bool{}, free: 1 << 40, lsblk: lsblkOut}
	old := []any{MountPoint, HomeRoot, PeekDir, SysBlock, MarkerPath, StatePath, FstabPath, UnitDir, MountsFile}
	oldUnder := UnderDir
	UnderDir = filepath.Join(f.root, "under")
	t.Cleanup(func() { UnderDir = oldUnder })
	oc, om, os_, ou, osl, of, osd, on := Cmd, Mounted, Stream, UnitActive, Sleep, FreeBytes, sameDevice, Now
	ob := BootID
	BootID = func() string { return "boot-1" }
	t.Cleanup(func() {
		BootID = ob
		MountPoint, HomeRoot, PeekDir, SysBlock, MarkerPath = old[0].(string), old[1].(string), old[2].(string), old[3].(string), old[4].(string)
		StatePath, FstabPath, UnitDir, MountsFile = old[5].(string), old[6].(string), old[7].(string), old[8].(string)
		Cmd, Mounted, Stream, UnitActive, Sleep, FreeBytes, sameDevice, Now = oc, om, os_, ou, osl, of, osd, on
	})
	p := func(name string) string { return filepath.Join(f.root, name) }
	MountPoint, HomeRoot, PeekDir, SysBlock, MarkerPath = p("mnt"), p("home"), p("peek"), p("sys"), p("etc/home-drive.json")
	StatePath, FstabPath, UnitDir, MountsFile = p("var/home-move.json"), p("etc/fstab"), p("units"), p("mounts")
	for _, d := range []string{MountPoint, HomeRoot, p("etc"), UnitDir} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(FstabPath, []byte("UUID=root-uuid / ext4 errors=remount-ro 0 1\n"), 0o644)
	Now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	Sleep = func(time.Duration) {}
	UnitActive = func() bool { return false }
	FreeBytes = func(string) int64 { return f.free }
	Mounted = func(path string) bool { return f.mounted[path] }
	sameDevice = func(a, b string) (bool, error) { return false, nil }
	Cmd = func(args []string, _ time.Duration) (CmdResult, error) {
		f.cmds = append(f.cmds, strings.Join(args, " "))
		if f.answer != nil {
			if r, ok := f.answer(args); ok {
				return r, nil
			}
		}
		switch args[0] {
		case "lsblk":
			return CmdResult{Stdout: f.lsblk}, nil
		case "blkid":
			return CmdResult{Stdout: homeUUID + "\n"}, nil
		case "findmnt":
			return CmdResult{Stdout: homeUUID + "\n"}, nil
		case "mount":
			at := args[len(args)-1]
			f.mounted[at] = true
			switch {
			case at == UnderDir: // /home a second time: the same folders
				os.RemoveAll(at)
				os.Symlink(args[len(args)-2], at)
			case len(args) > 2:
				b, _ := os.ReadFile(MountsFile)
				os.WriteFile(MountsFile, append(b, []byte(args[len(args)-2]+" "+at+" x x 0 0\n")...), 0o644)
			}
		case "umount":
			at := args[len(args)-1]
			delete(f.mounted, at)
			if at == UnderDir {
				os.Remove(at)
			}
			b, _ := os.ReadFile(MountsFile)
			ls := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
			for i := len(ls) - 1; i >= 0; i-- {
				if x := strings.Fields(ls[i]); len(x) > 1 && x[1] == at {
					ls = append(ls[:i], ls[i+1:]...)
					break
				}
			}
			os.WriteFile(MountsFile, []byte(strings.Join(ls, "\n")+"\n"), 0o644)
		case "nice": // du
			return CmdResult{Stdout: "5000\t" + args[len(args)-1] + "\n"}, nil
		}
		return CmdResult{}, nil
	}
	Stream = func(args []string, line func(string)) (int, error) {
		f.streams = append(f.streams, strings.Join(args, " "))
		if f.stream != nil {
			return f.stream(args, line)
		}
		return 0, nil
	}
	return f
}

func (f *fx) home(unix string) string {
	d := filepath.Join(HomeRoot, unix)
	os.MkdirAll(filepath.Join(d, "projects"), 0o750)
	os.WriteFile(filepath.Join(d, "notes.txt"), []byte("hello"), 0o600)
	return d
}

func (f *fx) ran(part string) bool {
	for _, c := range append(append([]string{}, f.cmds...), f.streams...) {
		if strings.Contains(c, part) {
			return true
		}
	}
	return false
}

func read(t *testing.T, path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestListIsTheUSBDisksWithTheirFileSystems(t *testing.T) {
	setup(t)
	WriteMarker(Marker{UUID: homeUUID, People: map[string]int64{}})
	ds, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 2 || ds[0].Name != "sdb" || ds[1].Name != "sdc" {
		t.Fatalf("the internal disk and the empty card reader aren't listed: %+v", ds)
	}
	b := ds[0]
	if b.Model != "SanDisk Ultra" || b.Serial != "S123" || b.Home || b.Busy != "" || len(b.Volumes) != 1 ||
		b.Volumes[0].Label != "PHOTOS" || b.Volumes[0].FSType != "exfat" || len(b.Volumes[0].Mounts) != 0 {
		t.Fatalf("%+v", b)
	}
	c := ds[1] // a file system over the whole drive; it is the marker's
	if !c.Home || len(c.Volumes) != 1 || c.Volumes[0].Name != "sdc" || !strings.Contains(c.Busy, "mounted at /mnt/tinyguy-home") {
		t.Fatalf("%+v", c)
	}
}

func TestListAsksTheDriveWhenLsblkHasNoFileSystemYet(t *testing.T) {
	f := setup(t)
	WriteMarker(Marker{UUID: homeUUID, People: map[string]int64{}})
	// udev hasn't recorded the file system: lsblk has the mounts and nothing else
	f.lsblk = `{"blockdevices": [{"name":"sdc","path":"/dev/sdc","size":500,"type":"disk","tran":"usb","model":"Elements","vendor":"WD","serial":"W9","fstype":null,"label":null,"uuid":null,"mountpoints":["/mnt/tinyguy-home"]}]}`
	f.answer = func(args []string) (CmdResult, bool) {
		return CmdResult{Stdout: "DEVNAME=/dev/sdc\nLABEL=tinyguy-home\nUUID=" + homeUUID + "\nTYPE=ext4\n"}, args[0] == "blkid"
	}
	ds, err := List()
	if err != nil || len(ds) != 1 {
		t.Fatal(ds, err)
	}
	if d := ds[0]; !d.Home || d.Busy == "" || len(d.Volumes) != 1 || d.Volumes[0].FSType != "ext4" || d.Volumes[0].Label != "tinyguy-home" {
		t.Fatalf("%+v", d)
	}
	// and a mounted drive with nothing blkid knows is still in use
	f.answer = func(args []string) (CmdResult, bool) { return CmdResult{Code: 2}, args[0] == "blkid" }
	if ds, _ = List(); ds[0].Busy == "" {
		t.Fatalf("a mounted drive can be erased: %+v", ds[0])
	}
}

func TestPluggedInReadsTheKernelsList(t *testing.T) {
	f := setup(t)
	real := filepath.Join(f.root, "devices")
	mk := func(name, bus, size, vendor, model string) {
		d := filepath.Join(real, bus, name)
		os.MkdirAll(filepath.Join(d, "device"), 0o755)
		os.WriteFile(filepath.Join(d, "size"), []byte(size+"\n"), 0o644)
		os.WriteFile(filepath.Join(d, "device", "vendor"), []byte(vendor+"\n"), 0o644)
		os.WriteFile(filepath.Join(d, "device", "model"), []byte(model+"\n"), 0o644)
		os.MkdirAll(SysBlock, 0o755)
		os.Symlink(d, filepath.Join(SysBlock, name))
	}
	mk("nvme0n1", "pci0000/nvme", "500000", "", "Internal")
	mk("sdb", "pci0000/usb2/2-1", "250000000", "SanDisk ", "Ultra")
	mk("sdc", "pci0000/usb2/2-2", "1000", "WD", "Elements")
	mk("sdd", "pci0000/usb2/2-3", "0", "", "Card Reader")
	os.WriteFile(MountsFile, []byte("/dev/nvme0n1p2 / ext4 rw 0 0\n/dev/sdc "+MountPoint+" ext4 rw 0 0\n"), 0o644)
	got := PluggedIn()
	want := []Plugged{{Name: "sdb", Model: "SanDisk Ultra", Size: 250000000 * 512}, {Name: "sdc", Model: "WD Elements", Size: 512000, Home: true}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%+v", got)
	}
}

func TestFstabKeepsOneLinePerMountPoint(t *testing.T) {
	setup(t)
	if err := setFstab("/mnt/x", "UUID=a /mnt/x ext4 defaults 0 2"); err != nil {
		t.Fatal(err)
	}
	if err := setFstab("/mnt/x", "UUID=b /mnt/x ext4 defaults 0 2"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, FstabPath); got != "UUID=root-uuid / ext4 errors=remount-ro 0 1\nUUID=b /mnt/x ext4 defaults 0 2\n" {
		t.Fatalf("%q", got)
	}
	if got := read(t, FstabPath+".before-tinyguy"); got != "UUID=root-uuid / ext4 errors=remount-ro 0 1\n" {
		t.Fatalf("the file as it was isn't kept: %q", got)
	}
}

func TestRunSetsTheDriveUpAndCopies(t *testing.T) {
	f := setup(t)
	f.home("sam")
	st := Run("alice@example.com", "sdb", true, false, []string{"sam", "ghost"})
	if st.Phase != PhaseReady || st.Error != "" || st.UUID != homeUUID {
		t.Fatalf("%+v", st)
	}
	for _, want := range []string{"wipefs --all /dev/sdb", "mkfs.ext4 -F -q -L tinyguy-home -m 0 /dev/sdb", "mount " + MountPoint} {
		if !f.ran(want) {
			t.Fatalf("%q didn't run: %v", want, f.cmds)
		}
	}
	if !strings.Contains(read(t, FstabPath), "UUID="+homeUUID+" "+MountPoint+" ext4 defaults,nofail,x-systemd.device-timeout=30s 0 2") {
		t.Fatal(read(t, FstabPath))
	}
	if m := ReadMarker(); m.UUID != homeUUID || m.Model != "SanDisk Ultra" || len(m.People) != 0 {
		t.Fatalf("nobody is on the drive before the restart: %+v", m)
	}
	// sam copied (at the lowest priority, everything a home folder has); ghost has no home folder
	if len(f.streams) != 1 || !strings.HasPrefix(f.streams[0], "nice -n 19 ionice -c 3 rsync -aHAXxS --numeric-ids --delete --exclude=/lost+found --info=progress2 "+
		filepath.Join(HomeRoot, "sam")+"/ "+filepath.Join(MountPoint, "sam")+"/") {
		t.Fatal(f.streams)
	}
	if st.People[0].State != Copied || st.People[0].Bytes != 5000 || st.People[1].State != Failed {
		t.Fatalf("%+v", st.People)
	}
	// the original is untouched, and the restart's unit is in place
	if read(t, filepath.Join(HomeRoot, "sam", "notes.txt")) != "hello" {
		t.Fatal("the copy changed the original")
	}
	// the hold goes on before anything uses /home; the finish runs with the machine up
	unit := read(t, filepath.Join(UnitDir, HoldUnit))
	for _, want := range []string{"Before=local-fs.target", "usbdrive hold", "DefaultDependencies=no"} {
		if !strings.Contains(unit, want) {
			t.Fatalf("%q isn't in the unit", want)
		}
	}
	unit = read(t, filepath.Join(UnitDir, FinishUnit))
	for _, want := range []string{"After=local-fs.target " + HoldUnit, "Type=exec", "usbdrive finish", "ExecStopPost=", "usbdrive release"} {
		if !strings.Contains(unit, want) || strings.Contains(unit, "DefaultDependencies=no") {
			t.Fatalf("%q isn't in the unit", want)
		}
	}
	if _, err := os.Lstat(filepath.Join(UnitDir, "multi-user.target.wants", FinishUnit)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(UnitDir, "local-fs.target.wants", HoldUnit)); err != nil {
		t.Fatal(err)
	}
	if !Busy() {
		t.Fatal("a move that waits for its restart is under way")
	}
}

func TestRunRefusesWhatItMustNotErase(t *testing.T) {
	f := setup(t)
	f.home("sam")
	// not the home drive, and not told to erase it
	if st := Run("a", "sdb", false, false, []string{"sam"}); st.Phase != PhaseError || !strings.Contains(st.Error, "isn't the home drive") {
		t.Fatalf("%+v", st)
	}
	// a drive that isn't plugged in
	if st := Run("a", "sdq", true, false, nil); st.Phase != PhaseError || !strings.Contains(st.Error, "no USB drive called sdq") {
		t.Fatalf("%+v", st)
	}
	// the home drive with people on it, and another drive in its place
	WriteMarker(Marker{UUID: homeUUID, People: map[string]int64{"pat": 1}})
	for _, dev := range []string{"sdc", "sdb"} {
		if st := Run("a", dev, true, false, nil); st.Phase != PhaseError || !strings.Contains(st.Error, "people on it") {
			t.Fatalf("%s: %+v", dev, st)
		}
	}
	if f.ran("wipefs") || f.ran("mkfs") {
		t.Fatal("something was erased")
	}
	// a home folder larger than the drive's free space isn't copied
	f.free = 100
	f.mounted[MountPoint] = true
	if st := Run("a", "sdc", false, false, []string{"sam"}); st.Phase != PhaseError || !strings.Contains(st.People[0].Error, "free") || len(f.streams) != 0 {
		t.Fatalf("%+v", st)
	}
}

// restart is the restart's two parts, one after the other.
func restart() Move {
	Hold()
	return Finish()
}

func ready(t *testing.T, f *fx, people ...string) {
	st := Move{Phase: PhaseReady, UUID: homeUUID, Device: "sdc", People: []PersonMove{}}
	for _, p := range people {
		f.home(p)
		os.MkdirAll(filepath.Join(MountPoint, p), 0o750)
		st.People = append(st.People, PersonMove{Unix: p, State: Copied})
	}
	writeJSON(StatePath, st)
	WriteMarker(Marker{UUID: homeUUID, People: map[string]int64{}})
	if err := writeFinishUnit(); err != nil {
		t.Fatal(err)
	}
	f.cmds = nil
}

func TestFinishSwitchesThePeopleWhoseCopyIsTheSame(t *testing.T) {
	f := setup(t)
	ready(t, f, "sam", "pat")
	// pat's copy differs from the original
	f.stream = func(args []string, line func(string)) (int, error) {
		if strings.Contains(strings.Join(args, " "), "--dry-run") && strings.Contains(strings.Join(args, " "), "/pat/") {
			line(">f.st...... projects/new.txt")
		}
		return 0, nil
	}
	st := restart()
	if st.Phase != PhaseDone || st.Running {
		t.Fatalf("%+v", st)
	}
	if st.People[0].State != Moved || st.People[1].State != Failed || !strings.Contains(st.People[1].Error, "differs from the original in 1 places") {
		t.Fatalf("%+v", st.People)
	}
	sam, pat := filepath.Join(HomeRoot, "sam"), filepath.Join(HomeRoot, "pat")
	// sam: the drive's copy is mounted over the original, which is kept as it was
	if read(t, filepath.Join(sam, "notes.txt")) != "hello" {
		t.Fatal("sam's original was changed")
	}
	fstab := read(t, FstabPath)
	if !strings.Contains(fstab, filepath.Join(MountPoint, "sam")+" "+sam+" none bind,nofail,x-systemd.requires-mounts-for="+MountPoint+" 0 0") {
		t.Fatal(fstab)
	}
	if !f.ran("mount --bind "+filepath.Join(MountPoint, "sam")+" "+sam) || f.ran("chattr") {
		t.Fatal(f.cmds)
	}
	if m := ReadMarker(); m.People["sam"] == 0 || len(m.People) != 1 || !m.HasOriginal("sam") {
		t.Fatalf("%+v", m)
	}
	// pat: as it was
	if read(t, filepath.Join(pat, "notes.txt")) != "hello" || strings.Contains(fstab, pat) {
		t.Fatal("pat's home folder changed")
	}
	// one try: the unit is gone
	if _, err := os.Lstat(filepath.Join(UnitDir, FinishUnit)); !os.IsNotExist(err) {
		t.Fatal("the unit is still there")
	}
	if Busy() {
		t.Fatal("still under way")
	}
	// nothing is waiting any more: a second run changes nothing
	n := len(f.streams)
	restart()
	if len(f.streams) != n {
		t.Fatal("it ran again")
	}
}

func TestFinishSwitchesNobodyWithoutTheDriveOrAGoodCopy(t *testing.T) {
	f := setup(t)
	ready(t, f, "sam")
	sam := filepath.Join(HomeRoot, "sam")
	// the drive isn't there at the restart
	f.answer = func(args []string) (CmdResult, bool) {
		return CmdResult{Code: 32, Stderr: "can't find UUID"}, args[0] == "mount"
	}
	if st := restart(); st.Phase != PhaseError || !strings.Contains(st.Error, "wasn't there at the restart; nothing was moved") {
		t.Fatalf("%+v", st)
	}
	// another drive is mounted there
	ready(t, f, "sam")
	f.answer = func(args []string) (CmdResult, bool) { return CmdResult{Stdout: "other-uuid\n"}, args[0] == "findmnt" }
	if st := restart(); st.Phase != PhaseError || !strings.Contains(st.Error, "another drive") {
		t.Fatalf("%+v", st)
	}
	// the last copy fails
	ready(t, f, "sam")
	f.answer = nil
	f.stream = func([]string, func(string)) (int, error) { return 23, nil }
	if st := restart(); st.Phase != PhaseError || st.People[0].State != Failed {
		t.Fatalf("%+v", st)
	}
	// the copy isn't on another file system than the original
	ready(t, f, "sam")
	f.stream = nil
	sameDevice = func(a, b string) (bool, error) { return true, nil }
	if st := restart(); st.Phase != PhaseError || !strings.Contains(st.People[0].Error, "isn't on another drive") {
		t.Fatalf("%+v", st)
	}
	if read(t, filepath.Join(sam, "notes.txt")) != "hello" || strings.Contains(read(t, FstabPath), sam) || len(ReadMarker().People) != 0 {
		t.Fatal("sam's home folder changed")
	}
}

func TestCancelGivesUpAMoveThatWaits(t *testing.T) {
	f := setup(t)
	if err := Cancel(); err == nil {
		t.Fatal("nothing waits")
	}
	ready(t, f, "sam")
	if err := Cancel(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(UnitDir, FinishUnit)); !os.IsNotExist(err) {
		t.Fatal("the unit is still there")
	}
	if st := restart(); st.Phase != PhaseError || len(f.streams) != 0 {
		t.Fatalf("%+v", st)
	}
	if Busy() {
		t.Fatal("still under way")
	}
}

func TestCheckSaysWhoseHomeFolderIsMissing(t *testing.T) {
	f := setup(t)
	if h := Check(); h.Drive || h.Mounted || len(h.Missing) != 0 {
		t.Fatalf("%+v", h)
	}
	WriteMarker(Marker{UUID: homeUUID, People: map[string]int64{"sam": 1, "pat": 2}})
	f.mounted[filepath.Join(HomeRoot, "sam")] = true
	if h := Check(); !h.Drive || h.Mounted || fmt.Sprint(h.Missing) != "[pat]" {
		t.Fatalf("%+v", h)
	}
}

func TestFinishDeletesTheOriginalsWhenTheMoveSaysSo(t *testing.T) {
	f := setup(t)
	ready(t, f, "sam", "pat")
	st := ReadMove()
	st.Delete = true
	writeJSON(StatePath, st)
	// pat's copy differs: nothing of pat's is deleted
	order := []string{}
	f.stream = func(args []string, line func(string)) (int, error) {
		c := strings.Join(args, " ")
		if strings.Contains(c, "--dry-run") {
			order = append(order, "compared")
			if strings.Contains(c, "/pat/") {
				line(">f.st...... projects/new.txt")
			}
		}
		return 0, nil
	}
	f.answer = func(args []string) (CmdResult, bool) {
		if args[0] == "chattr" {
			es, _ := os.ReadDir(args[2])
			order = append(order, fmt.Sprintf("emptied:%d", len(es)))
		}
		return CmdResult{}, false
	}
	if st := restart(); st.Phase != PhaseDone || st.People[0].State != Moved || st.People[1].State != Failed {
		t.Fatalf("%+v", st)
	}
	sam, pat := filepath.Join(HomeRoot, "sam"), filepath.Join(HomeRoot, "pat")
	if es, _ := os.ReadDir(sam); len(es) != 0 {
		t.Fatalf("sam's original is still there: %v", es)
	}
	if _, err := os.Stat(sam); err != nil {
		t.Fatal("the folder itself stays, for the mount")
	}
	// compared first, then deleted and made unwritable, then mounted
	if fmt.Sprint(order[:2]) != "[compared emptied:0]" || !f.ran("chattr +i "+filepath.Join(UnderDir, "sam")) || !f.ran("mount --bind "+filepath.Join(MountPoint, "sam")+" "+sam) {
		t.Fatal(order, f.cmds)
	}
	if m := ReadMarker(); m.People["sam"] == 0 || m.HasOriginal("sam") {
		t.Fatalf("%+v", m)
	}
	if read(t, filepath.Join(pat, "notes.txt")) != "hello" || f.ran("chattr +i "+pat) {
		t.Fatal("pat's home folder changed")
	}
}

func TestDeleteOriginalLater(t *testing.T) {
	f := setup(t)
	sam := f.home("sam")
	WriteMarker(Marker{UUID: homeUUID, People: map[string]int64{"sam": 1, "pat": 2}, Originals: []string{"sam"}})
	// the bind mount of HomeRoot is the folder itself here: the original is under UnderDir/sam
	f.answer = func(args []string) (CmdResult, bool) {
		if args[0] == "mount" && args[1] == "--bind" {
			os.Remove(UnderDir)
			os.Symlink(HomeRoot, UnderDir)
		}
		return CmdResult{}, false
	}
	refuses := func(unix, want string) {
		t.Helper()
		if err := DeleteOriginal(unix); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("want %q, got %v", want, err)
		}
	}
	refuses("pat", "no original kept")   // deleted with the move
	refuses("ghost", "no original kept") // not on the drive
	refuses("sam", "isn't mounted from the home drive")
	f.mounted[MountPoint], f.mounted[sam] = true, true
	// the folder reached isn't another one than the drive's copy
	sameDevice = func(a, b string) (bool, error) { return true, nil }
	refuses("sam", "can't be told apart")
	if read(t, filepath.Join(sam, "notes.txt")) != "hello" {
		t.Fatal("something was deleted")
	}
	sameDevice = func(a, b string) (bool, error) { return false, nil }
	if err := DeleteOriginal("sam"); err != nil {
		t.Fatal(err)
	}
	if es, _ := os.ReadDir(sam); len(es) != 0 {
		t.Fatalf("still there: %v", es)
	}
	if m := ReadMarker(); m.HasOriginal("sam") || m.People["sam"] != 1 {
		t.Fatalf("%+v", m)
	}
	if !f.ran("mount --bind "+HomeRoot+" "+UnderDir) || !f.ran("umount "+UnderDir) || !f.ran("chattr +i "+filepath.Join(UnderDir, "sam")) {
		t.Fatal(f.cmds)
	}
	refuses("sam", "no original kept")
}
