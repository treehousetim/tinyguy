// Package usbdrive is USB drives on the machine: which are plugged in, what one holds, and
// the home drive, a USB drive that holds the home folders of the people an admin picks.
//
// An admin's Settings → Machine → USB drives asks the root helper (ops usb_list,
// usb_contents, usb_home_start, usb_home_back, usb_home_cancel; internal/helper/system), which checks the
// request and starts the move as its own transient systemd unit (tinyguy-home-move).
// Erasing a drive, partitioning it and formatting a partition are in disk.go (ops
// usb_disk_erase, usb_disk_partition, usb_volume_format).
//
// The home drive is one ext4 file system, mounted at MountPoint by its UUID (an /etc/fstab
// line, nofail): one made over a whole drive, which erases the drive (label tinyguy-home),
// or an ext4 partition that is on a drive already, used as it is with what it holds. A person on it has their home folder at
// MountPoint/<account>, mounted over /home/<account> (an /etc/fstab bind line, nofail), so
// every path they use stays the same. Their original home folder stays under that mount, on
// the internal disk, as it was when they moved, unless the admin asked for it to be deleted:
// with the move (after the copy has been compared with it), or later (DeleteOriginal). With
// the drive unplugged, a person whose original is kept sees it again; one whose original is
// deleted has an empty home folder that can't be written (chattr +i), so nothing fills the
// internal disk in the drive's place. Everyone else, and Tiny Guy's own account, stay on the
// internal disk.
//
// A move has two parts:
//
//	tinyguy usbdrive run     while the machine works: set the drive up when it isn't the
//	                         home drive yet (this erases it), then copy each picked
//	                         person's home folder to it (rsync)
//	tinyguy usbdrive hold    at the next restart, before anything uses /home: an empty,
//	                         read-only file system over each picked person's home folder,
//	                         so nothing reaches the original from then on
//	tinyguy usbdrive finish  with the machine up: synchronize each copy with its original,
//	                         compare the two, and for each person whose copy is the same:
//	                         mount it in the hold's place (and, when asked, delete the
//	                         original first). The page shows its progress
//
// The restart's part is two units (tinyguy-home-hold.service, wanted by local-fs.target, and
// tinyguy-home-finish.service, wanted by multi-user.target), written by the first part and
// each removed when it runs. An original is deleted only when the admin asked, and never
// before its copy has been compared with it.
//
// A move back (tinyguy usbdrive run --back) takes people off the home drive the same way,
// the other way round: the copying part copies the drive's copy onto the person's folder on
// the internal disk, under their mount, and marks their /etc/fstab line noauto, so the next
// start of the machine leaves the mount out and the hold covers the internal disk's copy.
// The hold puts the line back as it was (a restart's part that is cut off leaves them on the
// drive). The restart's part synchronizes and compares, then takes their line and their
// place on the drive's record away and lifts the hold.
//
// State: /var/lib/tinyguy/home-move.json (the move running or the last one), and
// /etc/tinyguy/home-drive.json (the home drive and who is on it).
//
//	tinyguy usbdrive list | status | run --actor LOGIN --device NAME [--erase] [--delete-originals] --people A,B |
//	  run --back --actor LOGIN [--delete-originals] --people A,B | hold | finish | release
package usbdrive

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Places (tests replace them).
var (
	// MountPoint is where the home drive is mounted.
	MountPoint = "/mnt/tinyguy-home"
	// HomeRoot is where home folders are.
	HomeRoot = "/home"
	// PeekDir is where a drive is mounted, read-only, to show what it holds.
	PeekDir = "/run/tinyguy/usb"
	// SysBlock is the kernel's list of block devices.
	SysBlock = "/sys/block"
	// MarkerPath is the home drive's record.
	MarkerPath = "/etc/tinyguy/home-drive.json"
)

// Label is the home drive's file system label.
const Label = "tinyguy-home"

// CmdResult is a finished command.
type CmdResult struct {
	Stdout, Stderr string
	Code           int
}

// Cmd runs a command as this process (tests replace it).
var Cmd = func(args []string, timeout time.Duration) (CmdResult, error) {
	return start(args, "", timeout)
}

// Script is Cmd with text for the command's standard input (tests replace it).
var Script = func(args []string, stdin string, timeout time.Duration) (CmdResult, error) {
	return start(args, stdin, timeout)
}

func start(args []string, stdin string, timeout time.Duration) (CmdResult, error) {
	c := exec.Command(args[0], args[1:]...)
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	var out, errb strings.Builder
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Start(); err != nil {
		return CmdResult{Code: -1}, err
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case err := <-done:
		r := CmdResult{Stdout: out.String(), Stderr: errb.String()}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			r.Code = ee.ExitCode()
			return r, nil
		}
		if err != nil {
			r.Code = -1
		}
		return r, err
	case <-time.After(timeout):
		_ = c.Process.Kill()
		<-done
		return CmdResult{Code: -1}, fmt.Errorf("%s ran longer than %s and was stopped", args[0], timeout)
	}
}

// lastLine is the last line a command wrote to standard error ("?" for none).
func lastLine(r CmdResult) string {
	ls := strings.Split(strings.TrimSpace(r.Stderr), "\n")
	if s := strings.TrimSpace(ls[len(ls)-1]); s != "" {
		if len(s) > 200 {
			s = s[:200]
		}
		return s
	}
	return "?"
}

// run is Cmd, with a command that fails as an error saying why.
func run(timeout time.Duration, args ...string) (CmdResult, error) {
	r, err := Cmd(args, timeout)
	if err != nil {
		return r, fmt.Errorf("%s didn't run: %w", args[0], err)
	}
	if r.Code != 0 {
		return r, fmt.Errorf("%s failed: %s", args[0], lastLine(r))
	}
	return r, nil
}

// ------------------------------------------------------------------ what is plugged in

// Plugged is a USB drive as the kernel lists it: what the machine monitor shows the moment
// one is plugged in. Reading it needs no root and runs no command.
type Plugged struct {
	Name  string `json:"name"` // sdb
	Model string `json:"model"`
	Size  int64  `json:"size"` // bytes
	Home  bool   `json:"home"` // it is the home drive, mounted
}

// MountsFile is the kernel's list of what is mounted.
var MountsFile = "/proc/mounts"

// homeDevice is the device mounted at MountPoint (sdb), or "".
func homeDevice() string {
	b, err := os.ReadFile(MountsFile)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) >= 2 && f[1] == MountPoint {
			return filepath.Base(f[0])
		}
	}
	return ""
}

// PluggedIn is the USB disks in SysBlock, by name.
func PluggedIn() []Plugged {
	out := []Plugged{}
	es, err := os.ReadDir(SysBlock)
	if err != nil {
		return out
	}
	home := homeDevice()
	for _, e := range es {
		dir := filepath.Join(SysBlock, e.Name())
		target, err := os.Readlink(dir)
		if err != nil || !strings.Contains(target, "/usb") {
			continue
		}
		sectors := int64(0)
		fmt.Sscan(readTrim(filepath.Join(dir, "size")), &sectors)
		if sectors == 0 { // a card reader with no card
			continue
		}
		model := strings.TrimSpace(readTrim(filepath.Join(dir, "device", "vendor")) + " " + readTrim(filepath.Join(dir, "device", "model")))
		out = append(out, Plugged{Name: e.Name(), Model: model, Size: sectors * 512, Home: home != "" && strings.HasPrefix(home, e.Name())})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ------------------------------------------------------------------ the drives, in full

// Volume is a file system on a drive: a partition's, or the whole drive's.
type Volume struct {
	Name   string   `json:"name"` // sdb1
	Path   string   `json:"path"` // /dev/sdb1
	Size   int64    `json:"size"`
	FSType string   `json:"fstype"`
	Label  string   `json:"label"`
	UUID   string   `json:"uuid"`
	Mounts []string `json:"mounts"`
	// Start is where a partition begins on the drive, in bytes (0 when the kernel doesn't say).
	Start int64 `json:"start"`
	// table is the partition table blkid found on it (the whole drive only).
	table string
}

// Drive is a USB disk.
type Drive struct {
	Name    string   `json:"name"` // sdb
	Path    string   `json:"path"` // /dev/sdb
	Size    int64    `json:"size"`
	Model   string   `json:"model"`
	Serial  string   `json:"serial"`
	Volumes []Volume `json:"volumes"`
	// Table is its partition table: "gpt", "dos" (MBR), or "" for none.
	Table string `json:"table"`
	// Home: this is the home drive (its file system's UUID is the marker's).
	Home bool `json:"home"`
	// Busy is why it can't be erased ("" when it can): something on it is mounted.
	Busy string `json:"busy"`
}

type lsblkDev struct {
	Name     string     `json:"name"`
	Path     string     `json:"path"`
	Size     any        `json:"size"`
	Type     string     `json:"type"`
	Tran     string     `json:"tran"`
	Model    string     `json:"model"`
	Vendor   string     `json:"vendor"`
	Serial   string     `json:"serial"`
	FSType   string     `json:"fstype"`
	Label    string     `json:"label"`
	UUID     string     `json:"uuid"`
	PTType   string     `json:"pttype"`
	Mounts   []*string  `json:"mountpoints"`
	Children []lsblkDev `json:"children"`
}

func (d lsblkDev) bytes() int64 {
	switch v := d.Size.(type) {
	case float64:
		return int64(v)
	case string:
		n := int64(0)
		fmt.Sscan(v, &n)
		return n
	}
	return 0
}

func (d lsblkDev) volume() Volume {
	v := Volume{Name: d.Name, Path: d.Path, Size: d.bytes(), FSType: d.FSType, Label: d.Label, UUID: d.UUID, Mounts: []string{}}
	for _, m := range d.Mounts {
		if m != nil && *m != "" {
			v.Mounts = append(v.Mounts, *m)
		}
	}
	return v
}

// probe fills in a volume's file system when lsblk didn't have it: lsblk reads what udev
// recorded, which is behind for a moment after a drive is plugged in or formatted; blkid
// reads the drive itself.
func probe(v Volume) Volume {
	if v.FSType != "" {
		return v
	}
	r, err := Cmd([]string{"blkid", "-o", "export", v.Path}, 20*time.Second)
	if err != nil || r.Code != 0 {
		return v
	}
	for _, l := range strings.Split(r.Stdout, "\n") {
		k, val, ok := strings.Cut(strings.TrimSpace(l), "=")
		if !ok {
			continue
		}
		switch k {
		case "TYPE":
			v.FSType = val
		case "UUID":
			v.UUID = val
		case "LABEL":
			v.Label = val
		case "PTTYPE":
			v.table = val
		}
	}
	return v
}

// List is the USB disks plugged in, with their file systems (lsblk).
func List() ([]Drive, error) {
	r, err := run(20*time.Second, "lsblk", "-J", "-b", "-o", "NAME,PATH,SIZE,TYPE,TRAN,MODEL,VENDOR,SERIAL,FSTYPE,LABEL,UUID,PTTYPE,MOUNTPOINTS")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Devices []lsblkDev `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(r.Stdout), &doc); err != nil {
		return nil, fmt.Errorf("lsblk's answer can't be read: %w", err)
	}
	home := ReadMarker().UUID
	out := []Drive{}
	for _, d := range doc.Devices {
		if d.Type != "disk" || d.Tran != "usb" || d.bytes() == 0 {
			continue
		}
		dr := Drive{Name: d.Name, Path: d.Path, Size: d.bytes(), Serial: strings.TrimSpace(d.Serial),
			Model: strings.TrimSpace(strings.TrimSpace(d.Vendor) + " " + strings.TrimSpace(d.Model)), Volumes: []Volume{}}
		// a file system over the whole drive (no partitions), or one per partition
		whole := probe(d.volume())
		if len(d.Children) == 0 && (whole.FSType != "" || len(whole.Mounts) > 0) {
			dr.Volumes = append(dr.Volumes, whole)
		}
		if dr.Table = d.PTType; dr.Table == "" {
			dr.Table = whole.table
		}
		for _, c := range d.Children {
			v := probe(c.volume())
			sectors := int64(0)
			fmt.Sscan(readTrim(filepath.Join(SysBlock, d.Name, c.Name, "start")), &sectors)
			v.Start = sectors * 512 // the kernel counts 512-byte sectors here, whatever the drive's are
			dr.Volumes = append(dr.Volumes, v)
		}
		for _, v := range dr.Volumes {
			if home != "" && v.UUID == home {
				dr.Home = true
			}
			for _, m := range v.Mounts {
				if !strings.HasPrefix(m, PeekDir+"/") && dr.Busy == "" {
					dr.Busy = fmt.Sprintf("%s is mounted at %s", v.Name, m)
				}
			}
		}
		out = append(out, dr)
	}
	return out, nil
}

// Find is the drive called name, from List.
func Find(name string) (*Drive, error) {
	ds, err := List()
	if err != nil {
		return nil, err
	}
	for i := range ds {
		if ds[i].Name == name {
			return &ds[i], nil
		}
	}
	return nil, fmt.Errorf("no USB drive called %s is plugged in", name)
}

// ------------------------------------------------------------------ what a drive holds

// Entry is a file or folder at the top of a file system.
type Entry struct {
	Name  string `json:"name"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"` // a file's size; 0 for a folder
	MTime int64  `json:"mtime"`
}

// Contents is the top of a file system, and how full it is.
type Contents struct {
	Volume  string  `json:"volume"`
	FSType  string  `json:"fstype"`
	Label   string  `json:"label"`
	Total   int64   `json:"total"`
	Used    int64   `json:"used"`
	Entries []Entry `json:"entries"`
	More    int     `json:"more"` // entries past MaxEntries
}

// MaxEntries is how many entries Contents lists.
const MaxEntries = 200

var volumeNameRE = regexp.MustCompile(`^[a-z][a-z0-9]{1,31}$`)

// Peek is what the volume called name (sdb1) holds: the top of its file system. The file
// system is mounted read-only (no programs, no devices) while it is read, and unmounted
// after; one that is mounted already is read where it is.
func Peek(name string) (*Contents, error) {
	if !volumeNameRE.MatchString(name) {
		return nil, errors.New("not a volume's name")
	}
	ds, err := List()
	if err != nil {
		return nil, err
	}
	var vol *Volume
	for i := range ds {
		for j := range ds[i].Volumes {
			if ds[i].Volumes[j].Name == name {
				vol = &ds[i].Volumes[j]
			}
		}
	}
	if vol == nil {
		return nil, fmt.Errorf("no volume called %s is on a USB drive here", name)
	}
	if vol.FSType == "" {
		return nil, fmt.Errorf("%s has no file system this machine recognizes", name)
	}
	if vol.FSType == "apfs" {
		return nil, fmt.Errorf("%s is Mac-formatted (APFS), which this machine can't read. A Mac can show what it holds", name)
	}
	dir := ""
	if len(vol.Mounts) > 0 {
		dir = vol.Mounts[0]
	} else {
		dir = filepath.Join(PeekDir, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		if _, err := run(60*time.Second, "mount", "-o", "ro,nosuid,nodev,noexec", vol.Path, dir); err != nil {
			_ = os.Remove(dir)
			return nil, fmt.Errorf("%s can't be read here (%s): %w", name, vol.FSType, err)
		}
		defer func() {
			_, _ = run(60*time.Second, "umount", dir)
			_ = os.Remove(dir)
		}()
	}
	c := &Contents{Volume: name, FSType: vol.FSType, Label: vol.Label, Entries: []Entry{}}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err == nil {
		c.Total = int64(st.Blocks) * int64(st.Bsize)
		c.Used = c.Total - int64(st.Bfree)*int64(st.Bsize)
	}
	es, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range es {
		if len(c.Entries) >= MaxEntries {
			c.More++
			continue
		}
		en := Entry{Name: e.Name(), Dir: e.IsDir()}
		if info, err := e.Info(); err == nil {
			en.MTime = info.ModTime().Unix()
			if !e.IsDir() {
				en.Size = info.Size()
			}
		}
		c.Entries = append(c.Entries, en)
	}
	sort.SliceStable(c.Entries, func(i, j int) bool {
		if c.Entries[i].Dir != c.Entries[j].Dir {
			return c.Entries[i].Dir
		}
		return strings.ToLower(c.Entries[i].Name) < strings.ToLower(c.Entries[j].Name)
	})
	return c, nil
}

// ------------------------------------------------------------------ the home drive's record

// Marker is the home drive and who is on it.
type Marker struct {
	UUID   string           `json:"uuid"`
	Model  string           `json:"model"`
	Serial string           `json:"serial"`
	Size   int64            `json:"size"`
	Set    int64            `json:"set"` // when it was set up
	By     string           `json:"by"`
	People map[string]int64 `json:"people"` // account -> when their home folder moved
	// Originals: the people on it whose original home folder is still on the internal
	// disk, under the mount.
	Originals []string `json:"originals"`
	// Adopted: the file system was on the drive before, and was used as it was (not erased).
	Adopted bool `json:"adopted"`
}

// HasOriginal says whether unix's original home folder is still on the internal disk.
func (m Marker) HasOriginal(unix string) bool {
	for _, u := range m.Originals {
		if u == unix {
			return true
		}
	}
	return false
}

func (m *Marker) setOriginal(unix string, kept bool) {
	out := []string{}
	for _, u := range m.Originals {
		if u != unix {
			out = append(out, u)
		}
	}
	if kept {
		out = append(out, unix)
		sort.Strings(out)
	}
	m.Originals = out
}

// ReadMarker is the home drive's record (an empty one when there is no home drive).
func ReadMarker() Marker {
	m := Marker{People: map[string]int64{}}
	if b, err := os.ReadFile(MarkerPath); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	if m.People == nil {
		m.People = map[string]int64{}
	}
	if m.Originals == nil {
		m.Originals = []string{}
	}
	return m
}

// WriteMarker replaces the record in one step.
func WriteMarker(m Marker) error {
	return writeJSON(MarkerPath, m)
}

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// sameDevice says whether two paths are on one file system (tests replace it).
var sameDevice = func(a, b string) (bool, error) {
	var sa, sb syscall.Stat_t
	if err := syscall.Stat(a, &sa); err != nil {
		return false, err
	}
	if err := syscall.Stat(b, &sb); err != nil {
		return false, err
	}
	return sa.Dev == sb.Dev, nil
}

// Mounted is a variable so tests answer for it: is path a mount of its own (on another
// file system than its parent folder)?
var Mounted = func(path string) bool {
	same, err := sameDevice(path, filepath.Dir(path))
	return err == nil && !same
}

// Health is the home drive as the machine has it right now.
type Health struct {
	Drive   bool     `json:"drive"`   // there is a home drive
	Mounted bool     `json:"mounted"` // it is mounted at MountPoint
	Missing []string `json:"missing"` // people on it whose home folder isn't mounted from it
}

// Check is the home drive's health. It reads the record and a few folders' file systems:
// no command, no root.
func Check() Health {
	m := ReadMarker()
	h := Health{Missing: []string{}}
	if m.UUID == "" {
		return h
	}
	h.Drive = true
	h.Mounted = Mounted(MountPoint)
	for unix := range m.People {
		if !Mounted(filepath.Join(HomeRoot, unix)) {
			h.Missing = append(h.Missing, unix)
		}
	}
	sort.Strings(h.Missing)
	return h
}
