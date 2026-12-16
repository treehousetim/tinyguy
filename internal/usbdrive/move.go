package usbdrive

// The move: people's home folders onto the home drive (see the package comment).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/aptjob"
	"github.com/treehousetim/tinyguy/internal/config"
)

// More places (tests replace them).
var (
	// StatePath is the move running, or the last one.
	StatePath = "/var/lib/tinyguy/home-move.json"
	// FstabPath is the machine's table of file systems.
	FstabPath = "/etc/fstab"
	// UnitDir is where the finishing unit is written.
	UnitDir = "/etc/systemd/system"
)

const (
	// Unit is the copying part's transient systemd unit.
	Unit = "tinyguy-home-move"
	// FinishUnit is the unit that finishes a move at the next restart.
	FinishUnit = "tinyguy-home-finish.service"
	// OutputTail is how many characters of output the state keeps.
	OutputTail = 6000
	// DriveWait is how long a restart waits for the home drive before it gives the move up.
	DriveWait = 90 * time.Second
)

// A move's phases.
const (
	PhaseCopy   = "copy"   // copying, while the machine works
	PhaseReady  = "ready"  // copied; the next restart finishes it
	PhaseFinish = "finish" // a restart is finishing it
	PhaseDone   = "done"
	PhaseError  = "error"
)

// A person's states in a move.
const (
	Waiting = "waiting"
	Copying = "copying"
	Copied  = "copied" // on the drive; the restart compares and switches
	Moved   = "moved"
	Failed  = "failed"
)

// PersonMove is one person's home folder in a move.
type PersonMove struct {
	Unix  string `json:"unix"`
	Bytes int64  `json:"bytes"` // their home folder's size when the copy started
	Done  int64  `json:"done"`  // bytes rsync has gone through so far, while it copies
	Rate  string `json:"rate"`  // how fast, as rsync says it (12.34MB/s)
	State string `json:"state"`
	Error string `json:"error"`
}

// Move is a move's state.
type Move struct {
	Phase    string       `json:"phase"`
	Running  bool         `json:"running"`
	Actor    string       `json:"actor"`
	Started  int64        `json:"started"`
	Finished int64        `json:"finished"`
	Device   string       `json:"device"`
	Model    string       `json:"model"`
	UUID     string       `json:"uuid"`
	Erase    bool         `json:"erase"`
	Delete   bool         `json:"delete"` // delete each original once its copy has been compared
	People   []PersonMove `json:"people"`
	Error    string       `json:"error"`
	Output   string       `json:"output"`
}

// Seams (tests replace them).
var (
	Now = time.Now
	// Stream runs a command, each line of its output given to line, and returns its exit status.
	Stream = func(args []string, line func(string)) (int, error) {
		return aptjob.Exec(context.Background(), args, []string{"LC_ALL=C"}, line)
	}
	// UnitActive says whether the copying unit is active.
	UnitActive = func() bool {
		r, err := Cmd([]string{"systemctl", "is-active", "--quiet", Unit + ".service"}, 10*time.Second)
		return err == nil && r.Code == 0
	}
	// Sleep waits (the restart's wait for the drive).
	Sleep = time.Sleep
	// FreeBytes is the space left on the file system holding path.
	FreeBytes = func(path string) int64 {
		var st syscall.Statfs_t
		if err := syscall.Statfs(path, &st); err != nil {
			return 0
		}
		return int64(st.Bavail) * int64(st.Bsize)
	}
)

// ReadMove is the state file (an empty move when there is none).
func ReadMove() Move {
	var m Move
	if b, err := os.ReadFile(StatePath); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	if m.People == nil {
		m.People = []PersonMove{}
	}
	return m
}

// Busy says whether a move is under way: copying, or waiting for the restart that finishes it.
func Busy() bool {
	m := ReadMove()
	return (m.Phase == PhaseCopy && m.Running && UnitActive()) || m.Phase == PhaseReady || m.Phase == PhaseFinish
}

// accountRE is a Linux account's name, as Tiny Guy makes them.
var accountRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// StartCommand is the systemd-run command that starts the copying part as its own unit.
func StartCommand(actor, device string, erase, del bool, people []string) []string {
	args := []string{"systemd-run", "--quiet", "--collect", "--unit=" + Unit,
		filepath.Join(config.RepoRoot, "bin", "tinyguy"), "usbdrive", "run", "--actor", actor, "--device", device,
		"--people", strings.Join(people, ",")}
	if erase {
		args = append(args, "--erase")
	}
	if del {
		args = append(args, "--delete-originals")
	}
	return args
}

// Start starts a move as its own transient unit. It returns "" when it started, or why it
// didn't.
func Start(actor, device string, erase, del bool, people []string) string {
	st := Move{Phase: PhaseCopy, Running: true, Actor: actor, Started: Now().Unix(), Device: device, Erase: erase, Delete: del, People: []PersonMove{}}
	for _, p := range people {
		st.People = append(st.People, PersonMove{Unix: p, State: Waiting})
	}
	_ = writeJSON(StatePath, st)
	r, err := Cmd(StartCommand(actor, device, erase, del, people), 30*time.Second)
	if err == nil && r.Code == 0 {
		return ""
	}
	why := lastLine(r)
	if err != nil {
		why = err.Error()
	}
	st.Phase, st.Running, st.Finished, st.Error = PhaseError, false, Now().Unix(), "couldn't start: "+why
	_ = writeJSON(StatePath, st)
	return why
}

// job is a move being run: its state, written as it changes.
type job struct {
	mu    sync.Mutex
	st    Move
	lines []string
	wrote time.Time
}

// say adds a line of output and writes the state, so the page shows the step under way
// (rsync's progress lines, many a second, go through copyLine).
func (j *job) say(text string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.lines = append(j.lines, text)
	if len(j.lines) > 400 {
		j.lines = j.lines[len(j.lines)-200:]
	}
	j.saveLocked()
}

// progressRE is a line of rsync --info=progress2: bytes so far, percent, rate.
var progressRE = regexp.MustCompile(`^\s*([0-9,]+)\s+[0-9]+%\s+([0-9.]+[kKMGT]?B/s)`)

// copyLine takes a line of the copy of person i: rsync's progress goes in their state
// (written once a second at most), anything else in the output.
func (j *job) copyLine(i int, line string) {
	m := progressRE.FindStringSubmatch(line)
	if m == nil {
		j.say(line)
		return
	}
	done, _ := strconv.ParseInt(strings.ReplaceAll(m[1], ",", ""), 10, 64)
	j.mu.Lock()
	defer j.mu.Unlock()
	j.st.People[i].Done, j.st.People[i].Rate = done, m[2]
	if time.Since(j.wrote) >= time.Second {
		j.saveLocked()
	}
}

func (j *job) saveLocked() {
	out := strings.Join(j.lines, "\n")
	if len(out) > OutputTail {
		out = out[len(out)-OutputTail:]
	}
	j.st.Output = out
	_ = writeJSON(StatePath, j.st)
	j.wrote = time.Now()
}

func (j *job) save() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.saveLocked()
}

func (j *job) end(phase, errText string) Move {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.st.Phase, j.st.Running, j.st.Finished, j.st.Error = phase, false, Now().Unix(), errText
	if errText != "" {
		j.lines = append(j.lines, errText)
	}
	j.saveLocked()
	return j.st
}

func (j *job) person(i int, state, errText string) {
	j.mu.Lock()
	j.st.People[i].State, j.st.People[i].Error = state, errText
	j.saveLocked()
	j.mu.Unlock()
	if errText != "" {
		j.say(j.st.People[i].Unix + ": " + errText)
	}
}

// syncArgs is the rsync that makes dst the same as src: everything a home folder has (hard
// links, ACLs, extended attributes, sparse files, devices), ids as numbers, one file system.
func syncArgs(src, dst string, extra ...string) []string {
	args := []string{"rsync", "-aHAXxS", "--numeric-ids", "--delete", "--exclude=/lost+found"}
	args = append(args, extra...)
	return append(args, src+"/", dst+"/")
}

// Run is the copying part (as root): set the drive up when erase says so, then copy each
// person's home folder to it and leave the rest to the next restart.
func Run(actor, device string, erase, del bool, people []string) Move {
	j := &job{st: Move{Phase: PhaseCopy, Running: true, Actor: actor, Started: Now().Unix(), Device: device, Erase: erase, Delete: del, People: []PersonMove{}}}
	for _, p := range people {
		j.st.People = append(j.st.People, PersonMove{Unix: p, State: Waiting})
	}
	j.save()
	dr, vol, err := locate(device)
	if err != nil {
		return j.end(PhaseError, err.Error())
	}
	j.mu.Lock()
	j.st.Model = dr.Model
	j.mu.Unlock()
	marker := ReadMarker()
	switch {
	case erase:
		if len(marker.People) > 0 && !dr.Home {
			return j.end(PhaseError, "another drive is the home drive and has people on it")
		}
		if len(marker.People) > 0 {
			return j.end(PhaseError, "this is the home drive and has people on it: it can't be erased")
		}
		if dr.Busy != "" {
			return j.end(PhaseError, dr.Busy+": unmount it first")
		}
		if marker, err = setUp(j, dr, actor); err != nil {
			return j.end(PhaseError, err.Error())
		}
	case !dr.Home && vol != nil:
		if marker, err = adopt(j, dr, vol, actor, marker); err != nil {
			return j.end(PhaseError, err.Error())
		}
	case !dr.Home:
		return j.end(PhaseError, dr.Name+" isn't the home drive")
	}
	j.mu.Lock()
	j.st.UUID = marker.UUID
	j.mu.Unlock()
	if err := mountDrive(); err != nil {
		return j.end(PhaseError, err.Error())
	}
	copied := 0
	for i, unix := range people {
		if err := copyHome(j, i, unix, marker); err != nil {
			j.person(i, Failed, err.Error())
			continue
		}
		j.person(i, Copied, "")
		copied++
	}
	if copied == 0 {
		if len(people) == 0 {
			return j.end(PhaseDone, "")
		}
		return j.end(PhaseError, "nobody's home folder was copied")
	}
	if err := writeFinishUnit(); err != nil {
		return j.end(PhaseError, "the copy is on the drive, but the restart step couldn't be set: "+err.Error())
	}
	j.say("Copied. The next restart finishes the move.")
	return j.end(PhaseReady, "")
}

// setUp erases the drive and makes it the home drive: one ext4 file system over the whole
// drive, in /etc/fstab by its UUID, mounted at MountPoint.
func setUp(j *job, dr *Drive, actor string) (Marker, error) {
	j.say(fmt.Sprintf("Erasing %s (%s)", dr.Name, dr.Model))
	if _, err := run(2*time.Minute, "wipefs", "--all", dr.Path); err != nil {
		return Marker{}, err
	}
	if _, err := run(30*time.Minute, "mkfs.ext4", "-F", "-q", "-L", Label, "-m", "0", dr.Path); err != nil {
		return Marker{}, err
	}
	_, _ = run(time.Minute, "udevadm", "settle")
	r, err := run(30*time.Second, "blkid", "-s", "UUID", "-o", "value", dr.Path)
	if err != nil {
		return Marker{}, err
	}
	uuid := strings.TrimSpace(r.Stdout)
	if !uuidRE.MatchString(uuid) {
		return Marker{}, errors.New("the new file system has no UUID")
	}
	return record(j, Marker{UUID: uuid, Model: dr.Model, Serial: dr.Serial, Size: dr.Size, Set: Now().Unix(), By: actor, People: map[string]int64{}})
}

// record makes the file system with m's UUID the home drive: in /etc/fstab, mounted at
// MountPoint (a home drive nobody is on, mounted there before it, is unmounted first).
func record(j *job, m Marker) (Marker, error) {
	if err := os.MkdirAll(MountPoint, 0o755); err != nil {
		return Marker{}, err
	}
	if Mounted(MountPoint) {
		if _, err := run(2*time.Minute, "umount", MountPoint); err != nil {
			return Marker{}, fmt.Errorf("the home drive before this one didn't unmount: %w", err)
		}
	}
	line := fmt.Sprintf("UUID=%s %s ext4 defaults,nofail,x-systemd.device-timeout=30s 0 2", m.UUID, MountPoint)
	if err := setFstab(MountPoint, line); err != nil {
		return Marker{}, err
	}
	_, _ = run(time.Minute, "systemctl", "daemon-reload")
	if err := WriteMarker(m); err != nil {
		return Marker{}, err
	}
	j.say("The drive is the home drive, mounted at " + MountPoint)
	return m, nil
}

// locate is the USB drive called name, or the drive that has a partition called name (and
// that partition).
func locate(name string) (*Drive, *Volume, error) {
	ds, err := List()
	if err != nil {
		return nil, nil, err
	}
	for i := range ds {
		if ds[i].Name == name {
			return &ds[i], nil, nil
		}
	}
	for i := range ds {
		for k := range ds[i].Volumes {
			if ds[i].Volumes[k].Name == name {
				return &ds[i], &ds[i].Volumes[k], nil
			}
		}
	}
	return nil, nil, fmt.Errorf("no USB drive called %s is plugged in", name)
}

// CanAdopt is why a file system can't become the home drive as it is (nil when it can).
// Home folders need a file system that keeps each file's owner and permissions: ext4.
func CanAdopt(dr *Drive, vol *Volume, marker Marker) error {
	switch {
	case len(marker.People) > 0:
		return errors.New("the home drive has people on it: another one can't take its place")
	case vol.FSType != "ext4":
		return fmt.Errorf("%s isn't ext4: home folders need a Linux file system, which keeps each file's owner and permissions", vol.Name)
	case !uuidRE.MatchString(vol.UUID):
		return fmt.Errorf("%s has no UUID", vol.Name)
	case dr.Busy != "":
		return errors.New(dr.Busy + ": unmount it first")
	}
	return nil
}

// adopt makes an ext4 file system that is on the drive already the home drive. Nothing on
// it is erased: home folders go in folders at its top, beside what it holds.
func adopt(j *job, dr *Drive, vol *Volume, actor string, marker Marker) (Marker, error) {
	if err := CanAdopt(dr, vol, marker); err != nil {
		return Marker{}, err
	}
	j.say(fmt.Sprintf("Using %s on %s as it is: nothing on it is erased", vol.Name, dr.Model))
	return record(j, Marker{UUID: vol.UUID, Model: dr.Model, Serial: dr.Serial, Size: vol.Size, Set: Now().Unix(), By: actor,
		People: map[string]int64{}, Adopted: true})
}

// ownedFile, at the top of an adopted home drive, lists the folders there that Tiny Guy made.
const ownedFile = ".tinyguy-home.json"

func owned() []string {
	var names []string
	if b, err := os.ReadFile(filepath.Join(MountPoint, ownedFile)); err == nil {
		_ = json.Unmarshal(b, &names)
	}
	return names
}

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F-]{8,40}$`)

// mountDrive mounts the home drive at MountPoint (its /etc/fstab line) when it isn't.
func mountDrive() error {
	if Mounted(MountPoint) {
		return nil
	}
	if _, err := run(2*time.Minute, "mount", MountPoint); err != nil {
		return fmt.Errorf("the home drive didn't mount: %w", err)
	}
	if !Mounted(MountPoint) {
		return errors.New("the home drive didn't mount")
	}
	return nil
}

// copyHome copies one person's home folder to the drive, while they may be using it.
func copyHome(j *job, i int, unix string, marker Marker) error {
	if !accountRE.MatchString(unix) {
		return errors.New("not an account's name")
	}
	home, dst := filepath.Join(HomeRoot, unix), filepath.Join(MountPoint, unix)
	if _, on := marker.People[unix]; on || Mounted(home) {
		return errors.New("their home folder is on the home drive already")
	}
	if info, err := os.Lstat(home); err != nil || !info.IsDir() {
		return fmt.Errorf("%s isn't a folder", home)
	}
	// a drive used as it was may hold a folder with this name already: the copy would replace it
	if marker.Adopted && !slices.Contains(owned(), unix) {
		if _, err := os.Lstat(dst); err == nil {
			return fmt.Errorf("the drive already has a folder called %s, which Tiny Guy didn't put there: rename it on the drive", unix)
		}
		if err := writeJSON(filepath.Join(MountPoint, ownedFile), append(owned(), unix)); err != nil {
			return err
		}
	}
	j.person(i, Copying, "")
	j.say(fmt.Sprintf("Measuring %s", home))
	need := int64(0)
	if r, err := run(2*time.Hour, "nice", "-n", "19", "du", "-sxB1", home); err == nil {
		need, _ = strconv.ParseInt(strings.Fields(r.Stdout + " 0")[0], 10, 64)
	}
	j.mu.Lock()
	j.st.People[i].Bytes = need
	j.mu.Unlock()
	// what an earlier, unfinished copy already put there counts as free
	have := int64(0)
	if r, err := run(2*time.Hour, "nice", "-n", "19", "du", "-sxB1", dst); err == nil {
		have, _ = strconv.ParseInt(strings.Fields(r.Stdout + " 0")[0], 10, 64)
	}
	if free := FreeBytes(MountPoint) + have; need+need/50+256<<20 > free {
		return fmt.Errorf("their home folder is %s and the drive has %s free", human(need), human(free))
	}
	j.say(fmt.Sprintf("Copying %s (%s)", home, human(need)))
	args := append([]string{"nice", "-n", "19", "ionice", "-c", "3"}, syncArgs(home, dst, "--info=progress2")...)
	code, err := Stream(args, func(line string) { j.copyLine(i, line) })
	if err != nil {
		return fmt.Errorf("rsync didn't run: %w", err)
	}
	// 24: files vanished while it read them (the person is working); the restart copies again
	if code != 0 && code != 24 {
		return fmt.Errorf("rsync ended with exit status %d; the output says why", code)
	}
	return nil
}

func human(n int64) string {
	u := []string{"bytes", "KB", "MB", "GB", "TB"}
	f, i := float64(n), 0
	for f >= 1024 && i < len(u)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d bytes", n)
	}
	return fmt.Sprintf("%.1f %s", f, u[i])
}

// ------------------------------------------------------------------ the restart's part

// finishUnitText is the unit that finishes a move at a restart, before anything uses /home.
func finishUnitText() string {
	return `# Written by Tiny Guy (internal/usbdrive); removed when it has run.
[Unit]
Description=Tiny Guy: finish moving home folders to the home drive
DefaultDependencies=no
RequiresMountsFor=` + HomeRoot + `
After=systemd-remount-fs.service systemd-udev-trigger.service
Before=local-fs.target shutdown.target
Conflicts=shutdown.target
ConditionPathExists=` + StatePath + `

[Service]
Type=oneshot
ExecStart=` + filepath.Join(config.RepoRoot, "bin", "tinyguy") + ` usbdrive finish
TimeoutStartSec=6h
StandardOutput=journal+console

[Install]
WantedBy=local-fs.target
`
}

func finishUnitPaths() (unit, link string) {
	return filepath.Join(UnitDir, FinishUnit), filepath.Join(UnitDir, "local-fs.target.wants", FinishUnit)
}

func writeFinishUnit() error {
	unit, link := finishUnitPaths()
	if err := os.WriteFile(unit, []byte(finishUnitText()), 0o644); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	_ = os.Remove(link)
	if err := os.Symlink(unit, link); err != nil {
		return err
	}
	_, _ = run(time.Minute, "systemctl", "daemon-reload")
	return nil
}

func removeFinishUnit() {
	unit, link := finishUnitPaths()
	_ = os.Remove(link)
	_ = os.Remove(unit)
}

// Cancel gives up a move that waits for its restart: the restart does nothing. What was
// copied stays on the drive (a later move of the same person copies only what changed).
func Cancel() error {
	m := ReadMove()
	if m.Phase != PhaseReady {
		return errors.New("no move is waiting for a restart")
	}
	removeFinishUnit()
	_, _ = run(time.Minute, "systemctl", "daemon-reload")
	m.Phase, m.Finished, m.Error = PhaseError, Now().Unix(), "canceled before the restart; nothing was moved"
	return writeJSON(StatePath, m)
}

// Finish is the restart's part (as root, before local-fs.target: nothing uses /home yet).
// For each person whose home folder was copied: copy what changed since, compare, and when
// the two are the same, put the drive's copy in place. The original stays under it, unless
// the move was started with its originals to be deleted.
func Finish() Move {
	prev := ReadMove()
	if prev.Phase != PhaseReady {
		return prev
	}
	removeFinishUnit() // one try: a move that fails here is started again from the page
	j := &job{st: prev}
	j.st.Phase, j.st.Running = PhaseFinish, true
	j.lines = strings.Split(prev.Output, "\n")
	j.save()
	if err := waitForDrive(j.st.UUID); err != nil {
		return j.end(PhaseError, err.Error()+"; nothing was moved")
	}
	marker := ReadMarker()
	moved, failed := 0, 0
	for i := range j.st.People {
		if j.st.People[i].State != Copied {
			continue
		}
		unix := j.st.People[i].Unix
		if err := switchHome(j, unix, &marker, j.st.Delete); err != nil {
			j.person(i, Failed, err.Error()+"; they keep using their home folder on the internal disk")
			failed++
			continue
		}
		j.person(i, Moved, "")
		moved++
	}
	if moved == 0 && failed > 0 {
		return j.end(PhaseError, "nobody's home folder was moved")
	}
	return j.end(PhaseDone, "")
}

// waitForDrive waits until the home drive is mounted at MountPoint, mounting it (its
// /etc/fstab line) as soon as the kernel has it.
func waitForDrive(uuid string) error {
	const every = 3 * time.Second
	for waited := time.Duration(0); ; waited += every {
		if !Mounted(MountPoint) {
			_, _ = Cmd([]string{"mount", MountPoint}, time.Minute)
		}
		if Mounted(MountPoint) {
			break
		}
		if waited >= DriveWait {
			return errors.New("the home drive wasn't there at the restart")
		}
		Sleep(every)
	}
	r, err := run(30*time.Second, "findmnt", "-n", "-o", "UUID", "--mountpoint", MountPoint)
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(r.Stdout); got != uuid || uuid == "" {
		return fmt.Errorf("%s holds another drive than the one copied to", MountPoint)
	}
	return nil
}

// switchHome finishes one person: the last copy, the comparison, the bind mount's
// /etc/fstab line, the original deleted when del says so, and the drive's copy mounted
// over the folder.
func switchHome(j *job, unix string, marker *Marker, del bool) error {
	if !accountRE.MatchString(unix) {
		return errors.New("not an account's name")
	}
	home, dst := filepath.Join(HomeRoot, unix), filepath.Join(MountPoint, unix)
	if Mounted(home) {
		return errors.New("something is mounted on their home folder")
	}
	if same, err := sameDevice(home, dst); err != nil || same {
		return errors.New("the copy isn't on another drive than the original")
	}
	j.say("Copying what changed in " + home)
	if code, err := Stream(syncArgs(home, dst), j.say); err != nil || code != 0 {
		return fmt.Errorf("the last copy failed (rsync exit status %d)", code)
	}
	// the same again, changing nothing and listing what it would change: nothing, when the
	// copy is the same as the original
	differ := 0
	code, err := Stream(syncArgs(home, dst, "--dry-run", "--itemize-changes"), func(line string) {
		if strings.TrimSpace(line) != "" {
			differ++
			if differ <= 5 {
				j.say("differs: " + line)
			}
		}
	})
	if err != nil || code != 0 {
		return fmt.Errorf("the copy couldn't be compared (rsync exit status %d)", code)
	}
	if differ > 0 {
		return fmt.Errorf("the copy differs from the original in %d places", differ)
	}
	// from here the drive's copy is theirs: recorded first, so a restart cut short still
	// mounts it
	line := fmt.Sprintf("%s %s none bind,nofail,x-systemd.requires-mounts-for=%s 0 0", dst, home, MountPoint)
	if err := setFstab(home, line); err != nil {
		return err
	}
	marker.People[unix] = Now().Unix()
	marker.setOriginal(unix, true)
	if err := WriteMarker(*marker); err != nil {
		return err
	}
	kept := "; the original is kept under it on the internal disk"
	if del {
		// nothing is mounted on it yet: the folder is the original itself
		j.say("Deleting the original " + home)
		if err := emptyOriginal(home); err != nil {
			j.say("some of the original couldn't be deleted (it stays under the drive's copy): " + err.Error())
		} else {
			marker.setOriginal(unix, false)
			_ = WriteMarker(*marker)
			kept = "; the original is deleted"
		}
	}
	if _, err := run(time.Minute, "mount", "--bind", dst, home); err != nil {
		return fmt.Errorf("the copy is on the drive, but it didn't mount: %w", err)
	}
	j.say(home + " is on the home drive" + kept)
	return nil
}

// emptyOriginal deletes what an original home folder holds, keeps the folder (the mount
// goes over it) and makes it unwritable: with the drive unplugged, nothing fills the
// internal disk in its place.
func emptyOriginal(dir string) error {
	es, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var first error
	for _, e := range es {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil && first == nil {
			first = err
		}
	}
	if first == nil {
		_, _ = Cmd([]string{"chattr", "+i", dir}, time.Minute)
	}
	return first
}

// UnderDir is where HomeRoot is mounted a second time, without what is mounted in it, to
// reach an original under a person's mount.
var UnderDir = "/run/tinyguy/home-under"

// DeleteOriginal deletes the original home folder of someone on the home drive, kept on the
// internal disk under their mount. Their home folder must be mounted from the drive: the
// original is what nobody uses.
func DeleteOriginal(unix string) error {
	if !accountRE.MatchString(unix) {
		return errors.New("not an account's name")
	}
	marker := ReadMarker()
	if _, on := marker.People[unix]; !on || !marker.HasOriginal(unix) {
		return fmt.Errorf("%s has no original kept on the internal disk", unix)
	}
	home := filepath.Join(HomeRoot, unix)
	if !Mounted(MountPoint) || !Mounted(home) {
		return fmt.Errorf("%s's home folder isn't mounted from the home drive: the original is what they use now", unix)
	}
	if err := os.MkdirAll(UnderDir, 0o700); err != nil {
		return err
	}
	// HomeRoot again, without the mounts in it: the folder there is the original
	if _, err := run(time.Minute, "mount", "--bind", HomeRoot, UnderDir); err != nil {
		return err
	}
	defer func() {
		_, _ = run(time.Minute, "umount", UnderDir)
		_ = os.Remove(UnderDir)
	}()
	under := filepath.Join(UnderDir, unix)
	if same, err := sameDevice(under, home); err != nil || same {
		return errors.New("the original can't be told apart from the drive's copy; nothing was deleted")
	}
	if err := emptyOriginal(under); err != nil {
		return fmt.Errorf("some of the original couldn't be deleted: %w", err)
	}
	marker.setOriginal(unix, false)
	return WriteMarker(marker)
}

// ------------------------------------------------------------------ /etc/fstab

// setFstab makes line the one /etc/fstab line for the mount point (added, or in place of
// the one there). The file as it was before Tiny Guy's first change is kept beside it.
func setFstab(mountPoint, line string) error {
	b, err := os.ReadFile(FstabPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if bak := FstabPath + ".before-tinyguy"; err == nil {
		if _, statErr := os.Stat(bak); os.IsNotExist(statErr) {
			_ = os.WriteFile(bak, b, 0o644)
		}
	}
	var out []string
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if l == "" && len(b) == 0 {
			continue
		}
		f := strings.Fields(l)
		if len(f) >= 2 && !strings.HasPrefix(f[0], "#") && f[1] == mountPoint {
			continue
		}
		out = append(out, l)
	}
	out = append(out, line)
	tmp := FstabPath + ".tinyguy-tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(out, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, FstabPath)
}
