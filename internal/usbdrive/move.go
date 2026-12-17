package usbdrive

// The move: people's home folders onto the home drive, or back onto the internal disk (see
// the package comment).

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
	// HoldUnit and FinishUnit are the units that finish a move at the next restart.
	HoldUnit   = "tinyguy-home-hold.service"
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
	// the restart's part
	Held      = "held"      // their home folder is held; their turn hasn't come
	Syncing   = "syncing"   // the copy is being synchronized with the original
	Comparing = "comparing" // the two are being compared
	Deleting  = "deleting"  // the original is being deleted
	Moved     = "moved"
	Failed    = "failed"
)

// PersonMove is one person's home folder in a move.
type PersonMove struct {
	Unix  string `json:"unix"`
	Bytes int64  `json:"bytes"` // their home folder's size when the copy started
	Done  int64  `json:"done"`  // bytes rsync has gone through so far, while it copies
	Rate  string `json:"rate"`  // how fast, as rsync says it (12.34MB/s)
	// Files and FilesTotal: how many files rsync has looked at, of how many it has found so far.
	Files      int64  `json:"files"`
	FilesTotal int64  `json:"files_total"`
	State      string `json:"state"`
	Error      string `json:"error"`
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
	Back     bool         `json:"back"`   // off the home drive, back onto the internal disk
	Boot     string       `json:"boot"`   // the start of the machine whose restart's part this is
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
	return (m.Phase == PhaseCopy && m.Running && UnitActive()) || m.Phase == PhaseReady || (m.Phase == PhaseFinish && m.Boot == BootID())
}

// Stale says whether m is a restart's part that an earlier start of the machine left unfinished.
func Stale(m Move) bool { return m.Phase == PhaseFinish && m.Boot != BootID() }

// Moving is the accounts whose home folder the restart's part holds right now: they can't
// reach it until their part ends. Reading it runs no command.
func Moving() []string {
	out := []string{}
	m := ReadMove()
	if m.Phase != PhaseFinish || Stale(m) {
		return out
	}
	for _, p := range m.People {
		switch p.State {
		case Held, Syncing, Comparing, Deleting:
			out = append(out, p.Unix)
		}
	}
	return out
}

// Settled is m as the page shows it after a later start of the machine: someone whose part
// failed after it recorded their home folder in its new place (the hold didn't come off, the
// copy didn't mount) and whom that start put there has moved.
func Settled(m Move) Move {
	if m.Phase != PhaseError || m.Boot == "" || m.Boot == BootID() {
		return m
	}
	marker := ReadMarker()
	people, moved := append([]PersonMove{}, m.People...), 0
	for i, p := range people {
		home := filepath.Join(HomeRoot, p.Unix)
		_, on := marker.People[p.Unix]
		if p.State == Failed && accountRE.MatchString(p.Unix) && on != m.Back && !heldHome(p.Unix) && Mounted(home) == on {
			people[i].State, people[i].Error = Moved, ""
			moved++
		}
	}
	if moved > 0 {
		m.People, m.Phase, m.Error = people, PhaseDone, ""
	}
	return m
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
	return launch(st, StartCommand(actor, device, erase, del, people), people)
}

// BackCommand is the systemd-run command that starts the copying part of a move back.
func BackCommand(actor string, del bool, people []string) []string {
	args := []string{"systemd-run", "--quiet", "--collect", "--unit=" + Unit,
		filepath.Join(config.RepoRoot, "bin", "tinyguy"), "usbdrive", "run", "--back", "--actor", actor,
		"--people", strings.Join(people, ",")}
	if del {
		args = append(args, "--delete-originals")
	}
	return args
}

// StartBack starts a move back onto the internal disk, as Start does a move onto the drive.
func StartBack(actor string, del bool, people []string) string {
	st := Move{Phase: PhaseCopy, Running: true, Back: true, Actor: actor, Started: Now().Unix(), Delete: del, People: []PersonMove{}}
	return launch(st, BackCommand(actor, del, people), people)
}

func launch(st Move, command, people []string) string {
	for _, p := range people {
		st.People = append(st.People, PersonMove{Unix: p, State: Waiting})
	}
	_ = writeJSON(StatePath, st)
	r, err := Cmd(command, 30*time.Second)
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
var progressRE = regexp.MustCompile(`^\s*([0-9,]+)\s+[0-9]+%\s+([0-9.]+[kKMGT]?B/s)(?:.*-chk=([0-9]+)/([0-9]+))?`)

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
	if m[4] != "" {
		left, _ := strconv.ParseInt(m[3], 10, 64)
		total, _ := strconv.ParseInt(m[4], 10, 64)
		j.st.People[i].Files, j.st.People[i].FilesTotal = total-left, total
	}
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
			// a file system over the whole drive has the drive's name
			for k := range ds[i].Volumes {
				if ds[i].Volumes[k].Name == name {
					return &ds[i], &ds[i].Volumes[k], nil
				}
			}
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

// The restart's part is two units, written by the copying part and each removed when it runs:
//
//	HoldUnit    before local-fs.target, so before anything uses /home: over the home folder of
//	            each person being moved goes an empty, read-only file system (the hold). From
//	            then on nothing reaches their original: no login, no service, not the dashboard.
//	            It takes a moment, and the restart carries on.
//	FinishUnit  with the machine up (network, dashboard): synchronize each copy with its
//	            original, compare, switch. It reads the originals through UnderDir, a second
//	            mount of /home that doesn't have the holds. The page shows its progress.
//
// Everyone else works through it. The people being moved get their home folder back when
// their part ends: from the drive, or (when it failed) the original as it was.

// HoldSource is the name of a hold's file system in the kernel's list of mounts.
const HoldSource = "tinyguy-home-hold"

// BootID names this start of the machine (tests replace it): a finish that belongs to an
// earlier one was cut off.
var BootID = func() string { return readTrim("/proc/sys/kernel/random/boot_id") }

func unitText(what, deps, service, wanted string) string {
	return `# Written by Tiny Guy (internal/usbdrive); removed when it has run.
[Unit]
Description=Tiny Guy: ` + what + `
` + deps + `
ConditionPathExists=` + StatePath + `

[Service]
` + service + `

[Install]
WantedBy=` + wanted + `
`
}

func holdUnitText() string {
	return unitText("hold the home folders that are moving",
		"DefaultDependencies=no\nRequiresMountsFor="+HomeRoot+"\nAfter=systemd-remount-fs.service\nBefore=local-fs.target shutdown.target\nConflicts=shutdown.target",
		"Type=oneshot\nExecStart="+filepath.Join(config.RepoRoot, "bin", "tinyguy")+" usbdrive hold\nStandardOutput=journal+console",
		"local-fs.target")
}

// finishUnitText: Type=exec, so the restart doesn't wait for it; when it stops, however it
// stops, release lifts the holds that are left.
func finishUnitText() string {
	bin := filepath.Join(config.RepoRoot, "bin", "tinyguy")
	return unitText("finish moving home folders",
		"After=local-fs.target "+HoldUnit,
		"Type=exec\nExecStart="+bin+" usbdrive finish\nExecStopPost="+bin+" usbdrive release\nTimeoutStopSec=2min",
		"multi-user.target")
}

// restartUnits are the two units: name, text, and the target that wants it.
func restartUnits() [][3]string {
	return [][3]string{{HoldUnit, holdUnitText(), "local-fs.target"}, {FinishUnit, finishUnitText(), "multi-user.target"}}
}

func writeFinishUnit() error {
	for _, u := range restartUnits() {
		unit, link := filepath.Join(UnitDir, u[0]), filepath.Join(UnitDir, u[2]+".wants", u[0])
		if err := os.WriteFile(unit, []byte(u[1]), 0o644); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			return err
		}
		_ = os.Remove(link)
		if err := os.Symlink(unit, link); err != nil {
			return err
		}
	}
	_, _ = run(time.Minute, "systemctl", "daemon-reload")
	return nil
}

func removeUnit(name string) {
	for _, u := range restartUnits() {
		if u[0] == name {
			_ = os.Remove(filepath.Join(UnitDir, u[2]+".wants", u[0]))
			_ = os.Remove(filepath.Join(UnitDir, u[0]))
		}
	}
}

func removeFinishUnit() {
	removeUnit(HoldUnit)
	removeUnit(FinishUnit)
}

// Cancel gives up a move that waits for its restart: the restart does nothing. What was
// copied stays on the drive (a later move of the same person copies only what changed).
func Cancel() error {
	m := ReadMove()
	if m.Phase != PhaseReady {
		return errors.New("no move is waiting for a restart")
	}
	removeFinishUnit()
	if m.Back { // their mounts from the drive come back at every start of the machine
		for _, p := range m.People {
			if p.State == Copied && accountRE.MatchString(p.Unix) {
				_ = setFstab(filepath.Join(HomeRoot, p.Unix), bindLine(p.Unix, false))
			}
		}
	}
	_, _ = run(time.Minute, "systemctl", "daemon-reload")
	m.Phase, m.Finished, m.Error = PhaseError, Now().Unix(), "canceled before the restart; nothing was moved"
	return writeJSON(StatePath, m)
}

// held says whether unix's home folder has a hold on it (the kernel's list of mounts).
func heldHome(unix string) bool {
	b, _ := os.ReadFile(MountsFile)
	home := filepath.Join(HomeRoot, unix)
	on := false
	for _, l := range strings.Split(string(b), "\n") { // the last mount on a folder is the one in use
		if f := strings.Fields(l); len(f) >= 2 && f[1] == home {
			on = f[0] == HoldSource
		}
	}
	return on
}

// Hold is the restart's first part (as root, before local-fs.target: nothing uses /home
// yet): a hold on the home folder of each person whose copy is on the drive.
func Hold() Move {
	prev := ReadMove()
	if prev.Phase != PhaseReady {
		return prev
	}
	removeUnit(HoldUnit) // one try: a move that fails here is started again from the page
	j := &job{st: prev}
	j.st.Phase, j.st.Running, j.st.Boot = PhaseFinish, true, BootID()
	j.lines = strings.Split(prev.Output, "\n")
	for i := range j.st.People {
		p := &j.st.People[i]
		if p.State != Copied {
			continue
		}
		p.Done, p.Rate, p.Files, p.FilesTotal = 0, "", 0, 0
		home := filepath.Join(HomeRoot, p.Unix)
		if j.st.Back && accountRE.MatchString(p.Unix) {
			// this start left their mount from the drive out (RunBack). A later start has it
			// again, unless their part ends and takes the line away: cut off, they are on the drive
			_ = setFstab(home, bindLine(p.Unix, false))
		}
		switch {
		case !accountRE.MatchString(p.Unix):
			p.State, p.Error = Failed, "not an account's name"
		case Mounted(home):
			p.State, p.Error = Failed, "something is mounted on their home folder; they keep using it"
		default:
			if _, err := run(time.Minute, "mount", "-t", "tmpfs", "-o", "ro,nosuid,nodev,noexec,size=64k,mode=0555", HoldSource, home); err != nil {
				p.State, p.Error = Failed, "their home folder couldn't be held: "+err.Error()+"; they keep using it"
				continue
			}
			p.State = Held
		}
	}
	j.lines = append(j.lines, "The restart: the home folders that are moving are held until each one's part ends")
	j.save()
	return j.st
}

// liftHold takes the hold off home. A program started during the hold may sit in it (the
// person's web terminal, started with the machine, has it as its folder), which keeps a plain
// unmount from working: then the hold is detached all the same (umount -l), and that program
// is one of the units restartUserUnits starts again.
func liftHold(home string) error {
	if _, err := run(time.Minute, "umount", home); err == nil {
		return nil
	}
	_, err := run(time.Minute, "umount", "-l", home)
	return err
}

// userUnits are the units that run as unix, which start again once their home folder is back.
func restartUserUnits(unix string) {
	units := []string{"tinyguy-term@" + unix + ".service"}
	if r, err := Cmd([]string{"id", "-u", unix}, 10*time.Second); err == nil && r.Code == 0 {
		if uid := strings.TrimSpace(r.Stdout); uid != "" {
			units = append(units, "user@"+uid+".service")
		}
	}
	_, _ = Cmd(append([]string{"systemctl", "try-restart", "--no-block"}, units...), time.Minute)
}

// Finish is the restart's second part (as root, with the machine up). For each person
// held: synchronize the copy with the original, compare, and when the two are the same,
// put the drive's copy in place. The original stays under it, unless the move was started
// with its originals to be deleted.
func Finish() Move {
	prev := ReadMove()
	if prev.Phase == PhaseReady { // a move made ready by a release that had one unit: this is that unit
		prev = Hold()
	}
	if prev.Phase != PhaseFinish || prev.Boot != BootID() {
		return prev
	}
	removeUnit(FinishUnit)
	j := &job{st: prev}
	j.lines = strings.Split(prev.Output, "\n")
	lift := func(i int, why string) { // the hold comes off and the person is back where the record has them
		unix := j.st.People[i].Unix
		home := filepath.Join(HomeRoot, unix)
		if heldHome(unix) {
			_ = liftHold(home)
		}
		_, on := ReadMarker().People[unix]
		if on {
			onDrive(unix)
		}
		after := "; they keep using their home folder on " + j.st.from()
		switch {
		case on != j.st.Back: // their part failed after it recorded them where the move was taking them
			after = "; their home folder is on " + j.st.to() + " all the same, and a restart of the machine puts the rest in place"
		case on && !Mounted(home):
			after = "; their home folder stays on the home drive, which they can't reach until it is plugged in and the machine has restarted"
		}
		restartUserUnits(unix)
		j.person(i, Failed, why+after)
	}
	held := []int{}
	for i := range j.st.People {
		if j.st.People[i].State == Held {
			held = append(held, i)
		}
	}
	fail := func(why string) Move {
		for _, i := range held {
			lift(i, why)
		}
		return j.end(PhaseError, why+"; nothing was moved")
	}
	if err := waitForDrive(j.st.UUID); err != nil {
		return fail(err.Error())
	}
	if j.st.Back { // someone the hold didn't cover is on the drive, as the record has them
		for _, p := range j.st.People {
			if p.State == Failed && accountRE.MatchString(p.Unix) {
				onDrive(p.Unix)
			}
		}
	}
	// HomeRoot again, without the mounts in it: the originals, which the holds cover
	if err := os.MkdirAll(UnderDir, 0o700); err != nil {
		return fail(err.Error())
	}
	if _, err := run(time.Minute, "mount", "--bind", HomeRoot, UnderDir); err != nil {
		return fail(err.Error())
	}
	defer func() {
		_, _ = run(time.Minute, "umount", UnderDir)
		_ = os.Remove(UnderDir)
	}()
	marker := ReadMarker()
	moved := 0
	for _, i := range held {
		step := switchHome
		if j.st.Back {
			step = switchBack
		}
		if err := step(j, i, &marker, j.st.Delete); err != nil {
			lift(i, err.Error())
			continue
		}
		restartUserUnits(j.st.People[i].Unix)
		j.person(i, Moved, "")
		moved++
	}
	if moved == 0 && len(held) > 0 {
		return j.end(PhaseError, "nobody's home folder was moved")
	}
	return j.end(PhaseDone, "")
}

// Release is what runs when the finishing unit stops, however it stopped (as root). After
// a finish that ended, there is nothing to do. After one that was cut off: a person the
// record has on the drive gets the drive's copy, anyone else their original, and the move
// says so.
func Release() Move {
	m := ReadMove()
	if m.Phase != PhaseFinish {
		return m
	}
	removeFinishUnit()
	marker := ReadMarker()
	const why = "the move was cut off before their part ended"
	for i := range m.People {
		p := &m.People[i]
		home, dst := filepath.Join(HomeRoot, p.Unix), filepath.Join(MountPoint, p.Unix)
		if !accountRE.MatchString(p.Unix) || p.State == Moved || p.State == Failed {
			continue
		}
		if heldHome(p.Unix) {
			_ = liftHold(home)
		}
		_, on := marker.People[p.Unix]
		if on && !Mounted(home) {
			_, _ = run(time.Minute, "mount", "--bind", dst, home)
		}
		if on != m.Back { // where the move was taking them
			p.State = Moved
		} else {
			p.State, p.Error = Failed, why+"; they keep using their home folder on "+m.from()
		}
		restartUserUnits(p.Unix)
	}
	_, _ = Cmd([]string{"umount", UnderDir}, time.Minute)
	m.Phase, m.Running, m.Finished, m.Error = PhaseError, false, Now().Unix(), "the restart's part was cut off before it ended"
	_ = writeJSON(StatePath, m)
	return m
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

// switchHome finishes person i, whose home folder is held: the synchronizing copy, the
// comparison, the bind mount's /etc/fstab line, the original deleted when del says so, and
// the drive's copy mounted in the hold's place. The original is read (and deleted) through
// UnderDir.
func switchHome(j *job, i int, marker *Marker, del bool) error {
	unix := j.st.People[i].Unix
	if !accountRE.MatchString(unix) {
		return errors.New("not an account's name")
	}
	home, src, dst := filepath.Join(HomeRoot, unix), filepath.Join(UnderDir, unix), filepath.Join(MountPoint, unix)
	if !heldHome(unix) {
		return errors.New("their home folder isn't held any more")
	}
	if same, err := sameDevice(src, dst); err != nil || same {
		return errors.New("the copy isn't on another drive than the original")
	}
	j.person(i, Syncing, "")
	j.say("Synchronizing " + home + ": what changed during the copy and after it goes onto the drive")
	if code, err := Stream(syncArgs(src, dst, "--info=progress2"), func(line string) { j.copyLine(i, line) }); err != nil || code != 0 {
		return fmt.Errorf("the synchronizing copy failed (rsync exit status %d)", code)
	}
	// the same again, changing nothing and listing what it would change: nothing, when the
	// copy is the same as the original
	j.person(i, Comparing, "")
	j.say("Comparing " + home + " with the drive's copy")
	differ := 0
	code, err := Stream(syncArgs(src, dst, "--dry-run", "--itemize-changes"), func(line string) {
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
	if err := setFstab(home, bindLine(unix, false)); err != nil {
		return err
	}
	marker.People[unix] = Now().Unix()
	marker.setOriginal(unix, true)
	if err := WriteMarker(*marker); err != nil {
		return err
	}
	kept := "; the original is kept under it on the internal disk"
	if del {
		j.person(i, Deleting, "")
		j.say("Deleting the original " + home + " from the internal disk")
		if err := emptyOriginal(src); err != nil {
			j.say("some of the original couldn't be deleted (it stays under the drive's copy): " + err.Error())
		} else {
			marker.setOriginal(unix, false)
			_ = WriteMarker(*marker)
			kept = "; the original is deleted"
		}
	}
	if err := liftHold(home); err != nil {
		return fmt.Errorf("the copy is on the drive, but the hold didn't come off (a restart puts the copy in place): %w", err)
	}
	if _, err := run(time.Minute, "mount", "--bind", dst, home); err != nil {
		return fmt.Errorf("the copy is on the drive, but it didn't mount (a restart mounts it): %w", err)
	}
	j.say(home + " is on the home drive" + kept)
	return nil
}

// ------------------------------------------------------------------ the move back
//
// A move back is the same two parts the other way round. The copying part copies the
// drive's copy onto the person's folder on the internal disk (the one under their mount,
// reached through UnderDir), while they work on the drive. Then it leaves their mount out of
// the next start of the machine (noauto on its /etc/fstab line), so the hold goes over the
// internal disk's copy before anything uses it. The restart's part synchronizes, compares,
// and takes the hold off: the person is on the internal disk, with no mount.

// from is where the people of a move work until their part ends, and to is where it takes them.
func (m Move) from() string {
	if m.Back {
		return "the home drive"
	}
	return "the internal disk"
}

func (m Move) to() string {
	if m.Back {
		return "the internal disk"
	}
	return "the home drive"
}

// bindLine is the /etc/fstab line that mounts unix's home folder from the home drive (with
// noauto: not at the start of the machine).
func bindLine(unix string, noauto bool) string {
	opts := "bind,nofail"
	if noauto {
		opts = "bind,noauto,nofail"
	}
	return fmt.Sprintf("%s %s none %s,x-systemd.requires-mounts-for=%s 0 0", filepath.Join(MountPoint, unix), filepath.Join(HomeRoot, unix), opts, MountPoint)
}

// onDrive puts unix's home folder back as the record has it: mounted from the home drive,
// at this start of the machine and the ones after.
func onDrive(unix string) {
	home := filepath.Join(HomeRoot, unix)
	if _, on := ReadMarker().People[unix]; !on {
		return
	}
	_ = setFstab(home, bindLine(unix, false))
	if !Mounted(home) {
		_, _ = Cmd([]string{"mount", "--bind", filepath.Join(MountPoint, unix), home}, time.Minute)
	}
}

// InternalSpare is the space a move back leaves free on the internal disk, which the system
// itself needs.
const InternalSpare = 2 << 30

// RunBack is the copying part of a move back (as root): copy each person's home folder from
// the home drive to the internal disk and leave the rest to the next restart.
func RunBack(actor string, del bool, people []string) Move {
	j := &job{st: Move{Phase: PhaseCopy, Running: true, Back: true, Actor: actor, Started: Now().Unix(), Delete: del, People: []PersonMove{}}}
	for _, p := range people {
		j.st.People = append(j.st.People, PersonMove{Unix: p, State: Waiting})
	}
	marker := ReadMarker()
	j.st.UUID, j.st.Model = marker.UUID, marker.Model
	j.save()
	if marker.UUID == "" {
		return j.end(PhaseError, "there is no home drive")
	}
	if !Mounted(MountPoint) {
		return j.end(PhaseError, "the home drive isn't plugged in")
	}
	// HomeRoot again, without the mounts in it: each person's folder on the internal disk
	if err := os.MkdirAll(UnderDir, 0o700); err != nil {
		return j.end(PhaseError, err.Error())
	}
	if _, err := run(time.Minute, "mount", "--bind", HomeRoot, UnderDir); err != nil {
		return j.end(PhaseError, err.Error())
	}
	defer func() {
		_, _ = run(time.Minute, "umount", UnderDir)
		_ = os.Remove(UnderDir)
	}()
	copied := []int{}
	for i, unix := range people {
		if err := copyBack(j, i, unix, &marker); err != nil {
			j.person(i, Failed, err.Error())
			continue
		}
		j.person(i, Copied, "")
		copied = append(copied, i)
	}
	if len(copied) == 0 {
		return j.end(PhaseError, "nobody's home folder was copied")
	}
	if err := writeFinishUnit(); err != nil {
		return j.end(PhaseError, "the copy is on the internal disk, but the restart step couldn't be set: "+err.Error())
	}
	// after the units, so a mount is never left out of a start that has no hold
	left := 0
	for _, i := range copied {
		unix := people[i]
		if err := setFstab(filepath.Join(HomeRoot, unix), bindLine(unix, true)); err != nil {
			j.person(i, Failed, "the restart step couldn't be set for them: "+err.Error())
			continue
		}
		left++
	}
	if left == 0 {
		removeFinishUnit()
		return j.end(PhaseError, "the copy is on the internal disk, but the restart step couldn't be set")
	}
	j.say("Copied. The next restart finishes the move.")
	return j.end(PhaseReady, "")
}

// copyBack copies one person's home folder from the drive onto their folder on the internal
// disk, while they may be using it. What that folder held (their original from before they
// moved to the drive, when it was kept) is replaced.
func copyBack(j *job, i int, unix string, marker *Marker) error {
	if !accountRE.MatchString(unix) {
		return errors.New("not an account's name")
	}
	home, src, dst := filepath.Join(HomeRoot, unix), filepath.Join(MountPoint, unix), filepath.Join(UnderDir, unix)
	if _, on := marker.People[unix]; !on {
		return errors.New("their home folder isn't on the home drive")
	}
	if !Mounted(home) {
		return errors.New("their home folder isn't mounted from the home drive: restart the machine with the drive plugged in first")
	}
	for _, d := range []string{src, dst} {
		if info, err := os.Lstat(d); err != nil || !info.IsDir() {
			return fmt.Errorf("%s isn't a folder", d)
		}
	}
	if same, err := sameDevice(src, dst); err != nil || same {
		return errors.New("their folder on the internal disk can't be told apart from the drive's copy")
	}
	j.person(i, Copying, "")
	j.say(fmt.Sprintf("Measuring %s", home))
	du := func(dir string) int64 {
		n := int64(0)
		if r, err := run(2*time.Hour, "nice", "-n", "19", "du", "-sxB1", dir); err == nil {
			n, _ = strconv.ParseInt(strings.Fields(r.Stdout + " 0")[0], 10, 64)
		}
		return n
	}
	need := du(src)
	j.mu.Lock()
	j.st.People[i].Bytes = need
	j.mu.Unlock()
	// what the folder holds already (an original that was kept, an earlier copy) is replaced
	if free := FreeBytes(HomeRoot) + du(dst); need+need/50+InternalSpare > free {
		return fmt.Errorf("their home folder is %s and the internal disk has %s free (%s of it stays free for the system)", human(need), human(free), human(InternalSpare))
	}
	// an original that was deleted left the folder unwritable
	_, _ = Cmd([]string{"chattr", "-i", dst}, time.Minute)
	// from here the folder holds something: the page lists it, and offers to delete it
	marker.setOriginal(unix, true)
	if err := WriteMarker(*marker); err != nil {
		return err
	}
	j.say(fmt.Sprintf("Copying %s (%s) to the internal disk", home, human(need)))
	args := append([]string{"nice", "-n", "19", "ionice", "-c", "3"}, syncArgs(src, dst, "--info=progress2")...)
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

// switchBack finishes person i of a move back, whose home folder is held: the synchronizing
// copy from the drive, the comparison, their mount's /etc/fstab line and their place on the
// drive's record taken away, the drive's copy deleted when del says so, and the hold lifted.
// Under the hold is the internal disk's copy, written through UnderDir.
func switchBack(j *job, i int, marker *Marker, del bool) error {
	unix := j.st.People[i].Unix
	if !accountRE.MatchString(unix) {
		return errors.New("not an account's name")
	}
	home, src, dst := filepath.Join(HomeRoot, unix), filepath.Join(MountPoint, unix), filepath.Join(UnderDir, unix)
	if !heldHome(unix) {
		return errors.New("their home folder isn't held any more")
	}
	if same, err := sameDevice(src, dst); err != nil || same {
		return errors.New("the copy isn't on another disk than the drive's")
	}
	j.person(i, Syncing, "")
	j.say("Synchronizing " + home + ": what changed during the copy and after it goes onto the internal disk")
	if code, err := Stream(syncArgs(src, dst, "--info=progress2"), func(line string) { j.copyLine(i, line) }); err != nil || code != 0 {
		return fmt.Errorf("the synchronizing copy failed (rsync exit status %d)", code)
	}
	j.person(i, Comparing, "")
	j.say("Comparing the drive's copy of " + home + " with the internal disk's")
	differ := 0
	code, err := Stream(syncArgs(src, dst, "--dry-run", "--itemize-changes"), func(line string) {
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
		return fmt.Errorf("the internal disk's copy differs from the drive's in %d places", differ)
	}
	// from here the internal disk's copy is theirs: recorded first, so a restart cut short
	// doesn't mount the drive's over it
	if err := setFstab(home, ""); err != nil {
		return err
	}
	delete(marker.People, unix)
	marker.setOriginal(unix, false)
	if err := WriteMarker(*marker); err != nil {
		return err
	}
	kept := "; the drive keeps its copy, which nothing uses"
	if del {
		j.person(i, Deleting, "")
		j.say("Deleting " + unix + "'s copy from the home drive")
		if err := os.RemoveAll(src); err != nil {
			j.say("some of the drive's copy couldn't be deleted (nothing uses it): " + err.Error())
		} else {
			kept = "; the drive's copy is deleted"
		}
	}
	if err := liftHold(home); err != nil {
		return fmt.Errorf("their home folder is on the internal disk, but the hold didn't come off (a restart takes it off): %w", err)
	}
	j.say(home + " is on the internal disk" + kept)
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
// the one there; "" takes the mount point's line away). The file as it was before Tiny Guy's
// first change is kept beside it.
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
	if line != "" {
		out = append(out, line)
	}
	tmp := FstabPath + ".tinyguy-tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(out, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, FstabPath)
}
