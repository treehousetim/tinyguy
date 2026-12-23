package sysmon

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// SliceMemoryHigh is the slow-down point in force on uid's slice under root (memory.high),
// in bytes; false when it can't be read or there is none ("max").
func SliceMemoryHigh(root string, uid int) (int64, bool) {
	return atoi(strings.TrimSpace(read(sliceFile(root, uid, "memory.high"))))
}

// SliceStalled is how much of the last minute every process of uid's slice that had work
// to do was waiting for memory, in percent (the "full" line's avg60 in memory.pressure);
// false when it can't be read.
func SliceStalled(root string, uid int) (float64, bool) {
	for _, line := range lines(read(sliceFile(root, uid, "memory.pressure"))) {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] != "full" {
			continue
		}
		for _, kv := range f[1:] {
			if v, ok := strings.CutPrefix(kv, "avg60="); ok {
				pct, err := strconv.ParseFloat(v, 64)
				return pct, err == nil
			}
		}
	}
	return 0, false
}

// SliceProc is one process of a person's slice.
type SliceProc struct {
	PID   int64
	UID   int
	Comm  string
	Args  []string
	Start int64  // its start, in ticks since boot: with PID, this process and no later one
	Mem   int64  // the memory ending it gives back: its own pages, in memory and in swap (bytes)
	Cwd   string // the folder it works in ("" when it can't be read)
}

// SliceProcs is every process of uid's slice, its rootless Docker's containers included.
func (r *ProcReader) SliceProcs(uid int) []SliceProc {
	var out []SliceProc
	for _, p := range r.readAll() {
		if o := r.owner(p.pid); o.Kind != "person" || o.uid != uid {
			continue
		}
		dir := filepath.Join(r.Proc, strconv.FormatInt(p.pid, 10))
		sp := SliceProc{PID: p.pid, UID: p.uid, Comm: p.comm, Start: p.start}
		if cmd := strings.TrimRight(read(filepath.Join(dir, "cmdline")), "\x00"); cmd != "" {
			sp.Args = strings.Split(cmd, "\x00")
		}
		for _, line := range lines(read(filepath.Join(dir, "status"))) {
			f := strings.Fields(line)
			if len(f) >= 2 && (f[0] == "RssAnon:" || f[0] == "VmSwap:") {
				if kb, ok := atoi(f[1]); ok {
					sp.Mem += kb * 1024
				}
			}
		}
		sp.Cwd, _ = os.Readlink(filepath.Join(dir, "cwd"))
		out = append(out, sp)
	}
	return out
}

// Started is process pid's start, in ticks since boot; false when there is no such process.
func (r *ProcReader) Started(pid int64) (int64, bool) {
	p, ok := ParseStat(read(filepath.Join(r.Proc, strconv.FormatInt(pid, 10), "stat")))
	return p.start, ok
}

// IsClaude is whether a process named comm is Claude Code, whose program is named after
// its version.
func IsClaude(comm string) bool { return comm == "claude" || claudeVersionName.MatchString(comm) }
