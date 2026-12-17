package usbdrive

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// onTheDrive is sam on the home drive: the record, the /etc/fstab lines, the mounts, the
// drive's copy and the folder on the internal disk under it.
func onTheDrive(t *testing.T, f *fx) (home, copy string) {
	home, copy = filepath.Join(HomeRoot, "sam"), filepath.Join(MountPoint, "sam")
	os.MkdirAll(home, 0o750)
	os.MkdirAll(filepath.Join(copy, "projects"), 0o750)
	os.WriteFile(filepath.Join(copy, "notes.txt"), []byte("hello"), 0o600)
	WriteMarker(Marker{UUID: homeUUID, Model: "Elements", People: map[string]int64{"sam": 1}})
	if err := setFstab(home, bindLine("sam", false)); err != nil {
		t.Fatal(err)
	}
	f.mounted[MountPoint], f.mounted[home] = true, true
	return home, copy
}

// started is the machine after a restart: the mounts /etc/fstab leaves out aren't there.
func (f *fx) started() {
	for _, l := range strings.Split(read(f.t, FstabPath), "\n") {
		if x := strings.Fields(l); len(x) > 3 && strings.Contains(x[3], "noauto") {
			delete(f.mounted, x[1])
		}
	}
	f.cmds, f.streams = nil, nil
}

func TestRunBackCopiesAndLeavesTheMountOutOfTheNextStart(t *testing.T) {
	f := setup(t)
	home, copy := onTheDrive(t, f)
	st := RunBack("tim", false, []string{"sam"})
	if st.Phase != PhaseReady || !st.Back || st.People[0].State != Copied || st.UUID != homeUUID {
		t.Fatalf("%+v", st)
	}
	if !f.ran("rsync -aHAXxS --numeric-ids --delete --exclude=/lost+found --info=progress2 " + copy + "/ " + filepath.Join(UnderDir, "sam") + "/") {
		t.Fatal(f.streams)
	}
	if !f.ran("chattr -i " + filepath.Join(UnderDir, "sam")) {
		t.Fatal(f.cmds)
	}
	if fstab := read(t, FstabPath); !strings.Contains(fstab, copy+" "+home+" none bind,noauto,nofail") || strings.Count(fstab, home) != 1 {
		t.Fatal(fstab)
	}
	for _, u := range []string{HoldUnit, FinishUnit} {
		if _, err := os.Lstat(filepath.Join(UnitDir, u)); err != nil {
			t.Fatal(err)
		}
	}
	// what the copy put on the internal disk is listed, so it can be deleted after a cancel
	if m := ReadMarker(); !m.HasOriginal("sam") || len(m.People) != 1 {
		t.Fatalf("%+v", m)
	}
	if f.mounted[UnderDir] || !Busy() {
		t.Fatal("the second mount of /home is left, or the move isn't under way")
	}
}

func TestRunBackRefusesWhoIsNotOnTheDriveAndWhatDoesNotFit(t *testing.T) {
	f := setup(t)
	onTheDrive(t, f)
	f.home("pat")
	if st := RunBack("tim", false, []string{"pat"}); st.Phase != PhaseError || !strings.Contains(st.People[0].Error, "isn't on the home drive") {
		t.Fatalf("%+v", st)
	}
	f.free = InternalSpare // room for the files, none left for the system
	st := RunBack("tim", false, []string{"sam"})
	if st.Phase != PhaseError || !strings.Contains(st.People[0].Error, "the internal disk has") || len(f.streams) != 0 {
		t.Fatalf("%+v %v", st, f.streams)
	}
	if strings.Contains(read(t, FstabPath), "noauto") {
		t.Fatal("a mount was left out of the next start")
	}
	delete(f.mounted, MountPoint)
	if st := RunBack("tim", false, []string{"sam"}); st.Error != "the home drive isn't plugged in" {
		t.Fatalf("%+v", st)
	}
}

func TestFinishPutsThePeopleOfAMoveBackOnTheInternalDisk(t *testing.T) {
	f := setup(t)
	home, copy := onTheDrive(t, f)
	if st := RunBack("tim", true, []string{"sam"}); st.Phase != PhaseReady {
		t.Fatalf("%+v", st)
	}
	f.started()
	if st := Hold(); st.People[0].State != Held || !heldHome("sam") {
		t.Fatalf("%+v", st)
	}
	// cut off from here, the next start mounts the drive's copy again
	if fstab := read(t, FstabPath); strings.Contains(fstab, "noauto") || !strings.Contains(fstab, copy+" "+home+" none bind,nofail") {
		t.Fatal(fstab)
	}
	if got := Moving(); len(got) != 1 || got[0] != "sam" {
		t.Fatal(got)
	}
	st := Finish()
	if st.Phase != PhaseDone || st.People[0].State != Moved {
		t.Fatalf("%+v", st)
	}
	under := filepath.Join(UnderDir, "sam")
	if !f.ran("--info=progress2 "+copy+"/ "+under+"/") || !f.ran("--dry-run --itemize-changes "+copy+"/ "+under+"/") {
		t.Fatal(f.streams)
	}
	if strings.Contains(read(t, FstabPath), home) {
		t.Fatal("their mount is still in /etc/fstab")
	}
	if m := ReadMarker(); len(m.People) != 0 || m.HasOriginal("sam") || m.UUID != homeUUID {
		t.Fatalf("%+v", m)
	}
	if f.mounted[home] || heldHome("sam") || f.ran("mount --bind "+copy) {
		t.Fatal("something is still mounted on their home folder")
	}
	if _, err := os.Lstat(copy); !os.IsNotExist(err) {
		t.Fatal("the drive's copy wasn't deleted")
	}
	if !f.ran("systemctl try-restart --no-block tinyguy-term@sam.service") || Busy() {
		t.Fatal(f.cmds)
	}
}

func TestFinishLeavesSomeoneOnTheDriveWhenTheCopyBackDiffers(t *testing.T) {
	f := setup(t)
	home, copy := onTheDrive(t, f)
	RunBack("tim", true, []string{"sam"})
	f.started()
	f.stream = func(args []string, line func(string)) (int, error) {
		if strings.Contains(strings.Join(args, " "), "--dry-run") {
			line(">f.st...... notes.txt")
		}
		return 0, nil
	}
	st := restart()
	if st.Phase != PhaseError || st.People[0].State != Failed || !strings.Contains(st.People[0].Error, "they keep using their home folder on the home drive") {
		t.Fatalf("%+v", st)
	}
	if !f.ran("mount --bind "+copy+" "+home) || !f.mounted[home] || heldHome("sam") {
		t.Fatal(f.cmds)
	}
	if fstab := read(t, FstabPath); strings.Contains(fstab, "noauto") || !strings.Contains(fstab, copy+" "+home+" none bind,nofail") {
		t.Fatal(fstab)
	}
	if _, on := ReadMarker().People["sam"]; !on {
		t.Fatal("the record lost them")
	}
	if _, err := os.Lstat(filepath.Join(copy, "notes.txt")); err != nil {
		t.Fatal("the drive's copy was deleted")
	}
}

func TestFinishLeavesEveryoneOnTheDriveWithoutIt(t *testing.T) {
	f := setup(t)
	_, copy := onTheDrive(t, f)
	RunBack("tim", false, []string{"sam"})
	f.started()
	delete(f.mounted, MountPoint)
	f.answer = func(args []string) (CmdResult, bool) { // the drive never comes
		return CmdResult{Code: 32}, args[0] == "mount" && (args[len(args)-1] == MountPoint || args[len(args)-2] == copy)
	}
	st := restart()
	if st.Phase != PhaseError || st.People[0].State != Failed || len(f.streams) != 0 || !strings.Contains(st.People[0].Error, "which they can't reach until it is plugged in") {
		t.Fatalf("%+v", st)
	}
	if _, on := ReadMarker().People["sam"]; !on || strings.Contains(read(t, FstabPath), "noauto") || heldHome("sam") {
		t.Fatal("the record, /etc/fstab or the hold")
	}
	if !f.ran("mount --bind " + copy) {
		t.Fatal(f.cmds)
	}
}

func TestCancelOfAMoveBackKeepsTheMountAtEveryStart(t *testing.T) {
	f := setup(t)
	home, copy := onTheDrive(t, f)
	RunBack("tim", false, []string{"sam"})
	if err := Cancel(); err != nil {
		t.Fatal(err)
	}
	if fstab := read(t, FstabPath); strings.Contains(fstab, "noauto") || !strings.Contains(fstab, copy+" "+home+" none bind,nofail") {
		t.Fatal(fstab)
	}
	if _, err := os.Lstat(filepath.Join(UnitDir, HoldUnit)); !os.IsNotExist(err) {
		t.Fatal("the unit is still there")
	}
}

func TestReleaseOfAMoveBackCutOff(t *testing.T) {
	f := setup(t)
	home, copy := onTheDrive(t, f)
	RunBack("tim", false, []string{"sam"})
	f.started()
	Hold()
	st := Release()
	if st.People[0].State != Failed || !strings.Contains(st.People[0].Error, "on the home drive") || heldHome("sam") || !f.ran("mount --bind "+copy+" "+home) {
		t.Fatalf("%+v %v", st, f.cmds)
	}
	// cut off after their part recorded the internal disk's copy as theirs: they are on it
	cut := ReadMove()
	cut.Phase, cut.People[0].State, cut.People[0].Error = PhaseFinish, Comparing, ""
	writeJSON(StatePath, cut)
	WriteMarker(Marker{UUID: homeUUID, People: map[string]int64{}})
	if st := Release(); st.People[0].State != Moved {
		t.Fatalf("%+v", st)
	}
}

// A program started during the hold sits in it (the person's web terminal): the hold comes
// off all the same, in both directions.
func TestTheHoldComesOffWhenSomethingSitsInIt(t *testing.T) {
	busy := func(f *fx) {
		f.answer = func(args []string) (CmdResult, bool) {
			return CmdResult{Code: 32, Stderr: "umount: target is busy."}, args[0] == "umount" && len(args) == 2 && strings.HasPrefix(args[1], HomeRoot)
		}
	}
	f := setup(t)
	home, _ := onTheDrive(t, f)
	RunBack("tim", false, []string{"sam"})
	f.started()
	busy(f)
	if st := restart(); st.Phase != PhaseDone || st.People[0].State != Moved || !f.ran("umount -l "+home) || heldHome("sam") {
		t.Fatalf("%+v %v", st, f.cmds)
	}

	f = setup(t)
	ready(t, f, "sam")
	f.mounted[MountPoint] = true
	busy(f)
	home = filepath.Join(HomeRoot, "sam")
	if st := restart(); st.Phase != PhaseDone || st.People[0].State != Moved || !f.ran("umount -l "+home) || !f.ran("mount --bind "+filepath.Join(MountPoint, "sam")+" "+home) {
		t.Fatalf("%+v %v", st, f.cmds)
	}
}

// A part that failed at its last step is shown as moved once a later start of the machine
// has put the home folder in place.
func TestSettledShowsWhoALaterStartPutInPlace(t *testing.T) {
	f := setup(t)
	home, _ := onTheDrive(t, f)
	RunBack("tim", false, []string{"sam"})
	f.started()
	f.answer = func(args []string) (CmdResult, bool) { // the hold never comes off
		return CmdResult{Code: 32}, args[0] == "umount" && strings.HasPrefix(args[len(args)-1], HomeRoot)
	}
	st := restart()
	if st.Phase != PhaseError || st.People[0].State != Failed || !strings.Contains(st.People[0].Error, "on the internal disk all the same") {
		t.Fatalf("%+v", st)
	}
	if got := Settled(ReadMove()); got.Phase != PhaseError {
		t.Fatalf("the same start of the machine: %+v", got)
	}
	// the next start: no hold, no mount
	BootID = func() string { return "boot-2" }
	os.WriteFile(MountsFile, nil, 0o644)
	delete(f.mounted, home)
	if got := Settled(ReadMove()); got.Phase != PhaseDone || got.People[0].State != Moved || got.People[0].Error != "" || got.Error != "" {
		t.Fatalf("%+v", got)
	}
	// someone a move back left on the drive stays failed
	WriteMarker(Marker{UUID: homeUUID, People: map[string]int64{"sam": 1}})
	f.mounted[home] = true
	if got := Settled(ReadMove()); got.Phase != PhaseError || got.People[0].State != Failed {
		t.Fatalf("%+v", got)
	}
}
