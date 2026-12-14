// Package diskscan finds the largest folders and files under a folder, for the
// Utilization card's disk detail: the whole root file system (admins) or a person's home.
//
// A scan stays on the folder's own file system (find -xdev), never follows a symbolic
// link, and opens folders only: each one relative to its parent's open descriptor with
// O_NOFOLLOW|O_DIRECTORY, so a folder swapped for a link while the scan runs is not
// entered. Files are looked at with fstatat(AT_SYMLINK_NOFOLLOW) and never opened. Sizes
// are the space used on disk (st_blocks), a file with several hard links counted once.
// It stops after Limits.Entries entries or Limits.Time and says the result is partial.
//
// The account helper runs it in a process of its own (Run, registered as the person-side
// function "diskscan.scan"): as the person for their home, as root for the whole machine,
// at the lowest CPU priority and the idle I/O class.
package diskscan

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/treehousetim/tinyguy/internal/person"
)

// Rows is how many folders and files a result lists.
const Rows = 20

// Limits bound one scan.
type Limits struct {
	Entries int64         // entries looked at (files, folders, links)
	Time    time.Duration // how long it may run
	Depth   int           // folders deeper than this are not entered
}

// DefaultLimits are the helper's.
var DefaultLimits = Limits{Entries: 2_000_000, Time: 60 * time.Second, Depth: 200}

// Entry is one folder or file and the space it uses (a folder: with everything in it).
type Entry struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// Result is one scan.
type Result struct {
	Root    string  `json:"root"`
	Dirs    []Entry `json:"dirs"`
	Files   []Entry `json:"files"`
	Total   int64   `json:"total"`   // space used under Root
	Entries int64   `json:"entries"` // entries looked at
	// Unreadable is the folders that couldn't be opened (no permission, gone meanwhile).
	Unreadable int64 `json:"unreadable"`
	// Partial: the scan stopped at a limit (Stopped: "entries" or "time"); the lists and
	// Total cover what it read before.
	Partial bool    `json:"partial"`
	Stopped string  `json:"stopped,omitempty"`
	Seconds float64 `json:"seconds"`
	// PeakKB is the scanning process's peak memory (Run fills it in).
	PeakKB int64 `json:"peak_kb,omitempty"`
}

// top keeps the Rows largest entries.
type top struct{ rows []Entry }

func (t *top) min() int64 {
	if len(t.rows) < Rows {
		return -1
	}
	return t.rows[len(t.rows)-1].Size
}

func (t *top) add(path string, size int64) {
	if size <= t.min() {
		return
	}
	i := sort.Search(len(t.rows), func(i int) bool { return t.rows[i].Size < size })
	t.rows = append(t.rows, Entry{})
	copy(t.rows[i+1:], t.rows[i:])
	t.rows[i] = Entry{path, size}
	if len(t.rows) > Rows {
		t.rows = t.rows[:Rows]
	}
}

type fileID struct{ dev, ino uint64 }

// maxLinks is how many hard-linked files a scan remembers (to count each once); past it,
// each further link counts again, so the scan's memory stays bounded.
const maxLinks = 200_000

type scan struct {
	lim      Limits
	dev      uint64
	skip     map[string]bool
	deadline time.Time
	res      *Result
	dirs     top
	files    top
	links    map[fileID]bool
}

var errStop = errors.New("stopped")

// Scan scans root (an absolute folder). Folders named in skip (absolute paths) are not
// entered, nor anything on another file system.
func Scan(root string, skip []string, lim Limits) (Result, error) {
	start := time.Now()
	root = filepath.Clean(root)
	res := Result{Root: root, Dirs: []Entry{}, Files: []Entry{}}
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return res, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return res, err
	}
	s := &scan{lim: lim, dev: uint64(st.Dev), skip: map[string]bool{}, deadline: start.Add(lim.Time), res: &res,
		links: map[fileID]bool{}}
	for _, p := range skip {
		s.skip[filepath.Clean(p)] = true
	}
	sub, err := s.walk(fd, root, 0)
	res.Total = int64(st.Blocks)*512 + sub
	if errors.Is(err, errStop) {
		res.Partial = true
	}
	res.Dirs, res.Files = s.dirs.rows, s.files.rows
	if res.Dirs == nil {
		res.Dirs = []Entry{}
	}
	if res.Files == nil {
		res.Files = []Entry{}
	}
	res.Seconds = float64(time.Since(start).Milliseconds()) / 1000
	return res, nil
}

// join is dir/name without a doubled slash at the root.
func join(dir, name string) string {
	if dir == "/" {
		return "/" + name
	}
	return dir + "/" + name
}

// walk adds up what is in the open folder fd (path), entering its folders; it closes fd.
// errStop: a limit was reached (what was read so far is counted).
func (s *scan) walk(fd int, path string, depth int) (int64, error) {
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var total int64
	for {
		names, err := f.Readdirnames(1024)
		for _, name := range names {
			s.res.Entries++
			if s.res.Entries > s.lim.Entries {
				s.res.Entries--
				s.res.Stopped = "entries"
				return total, errStop
			}
			if s.res.Entries%1024 == 0 && time.Now().After(s.deadline) {
				s.res.Stopped = "time"
				return total, errStop
			}
			var st unix.Stat_t
			if unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
				continue // gone meanwhile
			}
			size := int64(st.Blocks) * 512
			switch st.Mode & unix.S_IFMT {
			case unix.S_IFDIR:
				p := join(path, name)
				if uint64(st.Dev) != s.dev || s.skip[p] {
					continue // another file system (a mount point), or skipped
				}
				if depth >= s.lim.Depth {
					s.res.Unreadable++
					continue
				}
				sub, err := s.enter(fd, name, p, &st, depth)
				total += size + sub
				s.dirs.add(p, size+sub)
				if err != nil {
					return total, err
				}
			case unix.S_IFREG:
				if uint64(st.Nlink) > 1 && len(s.links) < maxLinks {
					id := fileID{uint64(st.Dev), uint64(st.Ino)}
					if s.links[id] {
						continue
					}
					s.links[id] = true
				}
				total += size
				if size > s.files.min() {
					s.files.add(join(path, name), size)
				}
			default: // links, sockets, devices: their own inode only
				total += size
			}
		}
		if err != nil { // io.EOF, or the folder can't be read further
			return total, nil
		}
	}
}

// enter opens the folder name in the open folder parent, checks it is the one fstatat saw
// (not swapped meanwhile), and walks it. A folder that can't be opened counts as
// unreadable (size 0, nil error).
func (s *scan) enter(parent int, name, path string, seen *unix.Stat_t, depth int) (int64, error) {
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		s.res.Unreadable++
		return 0, nil
	}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Dev != seen.Dev || st.Ino != seen.Ino {
		unix.Close(fd)
		s.res.Unreadable++
		return 0, nil
	}
	return s.walk(fd, path, depth+1)
}

// MachineSkip are the folders a whole-machine scan leaves out (kernel and runtime file
// systems; each is usually a mount of its own, which the scan leaves out anyway).
var MachineSkip = []string{"/proc", "/sys", "/dev", "/run"}

func init() {
	person.Register("diskscan.scan", func(a []json.RawMessage) (any, error) {
		var root string
		var skip []string
		if err := person.Args(a, &root, &skip); err != nil {
			return nil, err
		}
		return Run(root, skip)
	})
}

// Run is the person-side function: Scan at the lowest priority, with DefaultLimits and the
// process's peak memory. root must be absolute.
func Run(root string, skip []string) (Result, error) {
	if !filepath.IsAbs(root) || strings.ContainsRune(root, 0) {
		return Result{}, errors.New("the folder must be an absolute path")
	}
	lowerPriority()
	res, err := Scan(root, skip, DefaultLimits)
	if err != nil {
		return res, err
	}
	var ru unix.Rusage
	if unix.Getrusage(unix.RUSAGE_SELF, &ru) == nil {
		res.PeakKB = maxRSSKB(ru)
	}
	return res, nil
}
