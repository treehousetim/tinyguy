package system

// disk_top: the Utilization card's disk detail (internal/diskscan), the largest folders
// and files.
//
//	{"op": "disk_top", "scope": "machine", "actor", "role"}  admins: the root file system, scanned as root
//	{"op": "disk_top", "scope": "home", "login"}             the person's own home, scanned as them
//
// Answer: {"ok": true, "scope", "root", "dirs", "files", "total", "entries", "unreadable",
// "partial", "stopped", "seconds"}. The scan runs in a process of its own (a person-side
// function), at the lowest CPU priority and the idle I/O class; the dashboard keeps its
// answer for ten minutes and runs one scan per scope at a time.

import (
	"time"

	"github.com/treehousetim/tinyguy/internal/diskscan"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

func init() {
	helper.Register("disk_top", helper.ReadOnly, opDiskTop)
}

// ScanTimeout is the longest a scan's process may run (its own limit is
// diskscan.DefaultLimits.Time; this covers starting it and a slow disk).
const ScanTimeout = 3 * time.Minute

// scanAs runs diskscan.Run(root, skip) as the account unix (tests replace it).
var scanAs = func(unix, root string, skip []string) (diskscan.Result, error) {
	return person.Call[diskscan.Result](unix, "diskscan.scan", ScanTimeout, root, skip)
}

func opDiskTop(h *helper.Helper, req helper.Request) (any, error) {
	scope := req.Str("scope")
	var unix, root string
	var skip []string
	switch scope {
	case "machine":
		if _, err := h.Admin(req); err != nil {
			return nil, err
		}
		unix, root, skip = "root", "/", diskscan.MachineSkip
	case "home":
		u, err := h.Active(req)
		if err != nil {
			return nil, err
		}
		home, err := h.Home(u.Unix)
		if err != nil {
			return nil, helper.Refused(err.Error())
		}
		unix, root = u.Unix, home
	default:
		return nil, helper.Refused("scope is machine or home")
	}
	res, err := scanAs(unix, root, skip)
	if err != nil {
		return nil, helper.Refusedf("the disk can't be read: %s", err)
	}
	return pyjson.NewOrdered("ok", true, "scope", scope, "root", res.Root, "dirs", res.Dirs, "files", res.Files,
		"total", res.Total, "entries", res.Entries, "unreadable", res.Unreadable, "partial", res.Partial,
		"stopped", res.Stopped, "seconds", res.Seconds, "peak_kb", res.PeakKB), nil
}
