package system

// USB drives and the home drive (internal/usbdrive): what is plugged in, what a drive
// holds, and moving the home folders of the people an admin picks onto a drive.
//
//	{"op": "usb_list", actor, role}                    the drives, the home drive, the move, the people
//	{"op": "usb_contents", actor, role, "volume"}      the top of a file system (sdb1)
//	{"op": "usb_home_start", actor, role, "device", "serial", "size", "erase", "volume", "delete", "people": [login…]}
//	                                                   "volume": an ext4 partition on the drive becomes the
//	                                                   home drive as it is (nothing erased)
//	{"op": "usb_home_back", actor, role, "delete", "people": [login…]}
//	                                                   people on the home drive: back onto the internal disk
//	                                                   ("delete": the drive's copy, once compared)
//	{"op": "usb_home_cancel", actor, role}             a move that waits for its restart: given up
//	{"op": "usb_original_delete", actor, role, "login"} someone on the drive: their original, kept on
//	                                                   the internal disk, is deleted
//	{"op": "usb_disk_erase", actor, role, "device", "serial", "size"}
//	                                                   every file system and the partition table: removed
//	{"op": "usb_disk_partition", actor, role, "device", "serial", "size", "parts": [{"size", "fstype", "label"}…]}
//	                                                   erased, then a GPT table with these partitions
//	{"op": "usb_volume_format", actor, role, "device", "serial", "size", "volume", "fstype", "label"}
//	                                                   one partition gets a file system
//
// Admins only. "serial" and "size" are the drive's as the page listed it: a drive that was
// swapped since isn't erased.

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/treehousetim/tinyguy/internal/aptjob"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/upgrade"
	"github.com/treehousetim/tinyguy/internal/usbdrive"
	"github.com/treehousetim/tinyguy/internal/users"
)

func init() {
	helper.Register("usb_list", helper.ReadOnly, opUSBList)
	helper.Register("usb_contents", helper.Changes, opUSBContents) // it mounts the volume while it reads
	helper.Register("usb_home_start", helper.Changes, opUSBHomeStart)
	helper.Register("usb_home_back", helper.Changes, opUSBHomeBack)
	helper.Register("usb_home_cancel", helper.Changes, opUSBHomeCancel)
	helper.Register("usb_original_delete", helper.Changes, opUSBOriginalDelete)
	helper.Register("usb_disk_erase", helper.Changes, opUSBDiskErase)
	helper.Register("usb_disk_partition", helper.Changes, opUSBDiskPartition)
	helper.Register("usb_volume_format", helper.Changes, opUSBVolumeFormat)
}

// dryDrives is what a dry run lists: one drive, so the page can be looked at.
var dryDrives = []usbdrive.Drive{{Name: "sdz", Path: "/dev/sdz", Size: 128 << 30, Model: "Example Drive", Serial: "EXAMPLE", Table: "gpt",
	Volumes: []usbdrive.Volume{{Name: "sdz1", Path: "/dev/sdz1", Size: 100 << 30, Start: 1 << 20, FSType: "exfat", Label: "PHOTOS", Mounts: []string{}}}}}

func usbDrives(h *helper.Helper) ([]usbdrive.Drive, error) {
	if h.DryRun {
		return dryDrives, nil
	}
	return usbdrive.List()
}

// movable is why u's home folder can't go on the home drive ("" when it can).
func movable(h *helper.Helper, c *config.Config, u *users.User, marker usbdrive.Marker) string {
	if u.Unix == "" {
		return "has no account here yet"
	}
	if _, on := marker.People[u.Unix]; on {
		return "is on the home drive"
	}
	home, err := h.Home(u.Unix)
	if err != nil {
		return "has no home folder"
	}
	if u.Unix == c.AdminAccount || strings.HasPrefix(config.RepoRoot+"/", home+"/") {
		return "runs Tiny Guy itself, which stays on the internal disk"
	}
	if home != filepath.Join(usbdrive.HomeRoot, u.Unix) {
		return fmt.Sprintf("has their home folder at %s, not in %s", home, usbdrive.HomeRoot)
	}
	return ""
}

func opUSBList(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := registeredAdmin(h, req); err != nil {
		return nil, err
	}
	drives, err := usbDrives(h)
	if err != nil {
		return nil, helper.Refusedf("the drives can't be listed: %s", err)
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	marker := usbdrive.ReadMarker()
	type person struct {
		Login   string `json:"login"`
		Unix    string `json:"unix"`
		OnDrive bool   `json:"on_drive"`
		// Original: they are on the drive and their original home folder is still on the internal disk
		Original bool   `json:"original"`
		Why      string `json:"why"` // why they can't be picked ("" when they can)
	}
	people := []person{}
	for _, u := range reg.Users {
		if u.Status != "active" || u.Unix == "" {
			continue
		}
		_, on := marker.People[u.Unix]
		people = append(people, person{Login: u.Login, Unix: u.Unix, OnDrive: on, Original: on && marker.HasOriginal(u.Unix), Why: movable(h, c, u, marker)})
	}
	sort.Slice(people, func(i, j int) bool { return people[i].Login < people[j].Login })
	mv := usbdrive.Settled(usbdrive.ReadMove())
	if mv.Phase == usbdrive.PhaseCopy && mv.Running && !usbdrive.UnitActive() {
		mv.Running, mv.Phase = false, usbdrive.PhaseError
		if mv.Error == "" {
			mv.Error = "the copy stopped before it finished"
		}
	}
	if usbdrive.Stale(mv) {
		mv.Running, mv.Phase = false, usbdrive.PhaseError
		mv.Error = "the restart's part was cut off before it ended; whoever it didn't reach keeps their home folder on the internal disk"
		if mv.Back {
			mv.Error = "the restart's part was cut off before it ended; whoever it didn't reach keeps their home folder on the home drive"
		}
	}
	free := int64(0)
	health := usbdrive.Check()
	if health.Mounted {
		free = usbdrive.FreeBytes(usbdrive.MountPoint)
	}
	return helper.Ok("drives", drives, "home", marker, "health", health, "free", free, "mount", usbdrive.MountPoint,
		"internal_free", usbdrive.FreeBytes(usbdrive.HomeRoot),
		"move", mv, "people", people, "formats", usbdrive.Formats()), nil
}

func opUSBContents(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := registeredAdmin(h, req); err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("contents", usbdrive.Contents{Volume: req.Str("volume"), FSType: "exfat", Label: "PHOTOS", Total: 128 << 30, Used: 40 << 30,
			Entries: []usbdrive.Entry{{Name: "DCIM", Dir: true}, {Name: "notes.txt", Size: 1200}}}), nil
	}
	if usbdrive.Busy() {
		return nil, helper.Refused("a move to the home drive is under way; look at the drive after it")
	}
	c, err := usbdrive.Peek(req.Str("volume"))
	if err != nil {
		return nil, helper.Refused(err.Error())
	}
	return helper.Ok("contents", c), nil
}

func opUSBHomeStart(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := registeredAdmin(h, req)
	if err != nil {
		return nil, err
	}
	erase := pystr.Truthy(req["erase"])
	var logins []string
	if xs, ok := req["people"].([]any); ok {
		for _, x := range xs {
			if s, ok := x.(string); ok && s != "" {
				logins = append(logins, s)
			}
		}
	}
	volume := req.Str("volume") // an ext4 partition on the drive, used as it is
	if !erase && volume == "" && len(logins) == 0 {
		return nil, helper.Refused("pick at least one person")
	}
	switch {
	case usbdrive.Busy():
		return nil, helper.Refused("a move to the home drive is under way")
	case aptjob.Running("", nil):
		return nil, helper.Refused("updates are being installed; start the move after they finish")
	case upgrade.Running():
		return nil, helper.Refused("a Tiny Guy upgrade is running; start the move after it finishes")
	}
	drives, err := usbDrives(h)
	if err != nil {
		return nil, helper.Refusedf("the drives can't be listed: %s", err)
	}
	var dr *usbdrive.Drive
	for i := range drives {
		if drives[i].Name == req.Str("device") {
			dr = &drives[i]
		}
	}
	size, _ := req.Int("size")
	if dr == nil || dr.Serial != req.Str("serial") || dr.Size != size {
		return nil, helper.Refused("that drive isn't plugged in any more (or another one took its place): look at the list again")
	}
	marker := usbdrive.ReadMarker()
	switch {
	case erase && len(marker.People) > 0:
		return nil, helper.Refused("the home drive has people on it: it can't be erased, and another drive can't take its place")
	case erase && dr.Busy != "":
		return nil, helper.Refused(dr.Busy + ": unmount it first")
	case !erase && !dr.Home && volume == "":
		return nil, helper.Refused("that drive isn't the home drive yet: pick an ext4 partition on it, or erase it")
	}
	device := dr.Name
	if !erase && !dr.Home && volume != "" {
		var vol *usbdrive.Volume
		for i := range dr.Volumes {
			if dr.Volumes[i].Name == volume {
				vol = &dr.Volumes[i]
			}
		}
		if vol == nil {
			return nil, helper.Refusedf("%s has no partition called %s", dr.Name, volume)
		}
		if err := usbdrive.CanAdopt(dr, vol, marker); err != nil {
			return nil, helper.Refused(err.Error())
		}
		device = vol.Name
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	var accounts []string
	for _, login := range logins {
		u := reg.ByLogin(login)
		if u == nil || u.Status != "active" {
			return nil, helper.Refusedf("%s isn't an active person here", login)
		}
		if why := movable(h, c, u, marker); why != "" {
			return nil, helper.Refusedf("%s %s", login, why)
		}
		accounts = append(accounts, u.Unix)
	}
	if h.DryRun {
		return helper.Ok(), nil
	}
	del := pystr.Truthy(req["delete"])
	if why := usbdrive.Start(actor, device, erase, del, accounts); why != "" {
		return nil, helper.Refused("couldn't start: " + why)
	}
	audit.Log("home-drive", fmt.Sprintf("start device=%s model=%q serial=%s erase=%t delete-originals=%t people=%s", device, dr.Model,
		dr.Serial, erase, del, strings.Join(accounts, ",")), actor)
	return helper.Ok(), nil
}

// opUSBHomeBack starts the move of people on the home drive back onto the internal disk.
func opUSBHomeBack(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := registeredAdmin(h, req)
	if err != nil {
		return nil, err
	}
	var logins []string
	if xs, ok := req["people"].([]any); ok {
		for _, x := range xs {
			if s, ok := x.(string); ok && s != "" {
				logins = append(logins, s)
			}
		}
	}
	if len(logins) == 0 {
		return nil, helper.Refused("pick at least one person")
	}
	switch {
	case usbdrive.Busy():
		return nil, helper.Refused("a move is under way")
	case aptjob.Running("", nil):
		return nil, helper.Refused("updates are being installed; start the move after they finish")
	case upgrade.Running():
		return nil, helper.Refused("a Tiny Guy upgrade is running; start the move after it finishes")
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	marker, health := usbdrive.ReadMarker(), usbdrive.Check()
	if !h.DryRun && !health.Mounted {
		return nil, helper.Refused("the home drive isn't plugged in: plug it in and restart the machine first")
	}
	var accounts []string
	for _, login := range logins {
		u := reg.ByLogin(login)
		if u == nil || u.Status != "active" || u.Unix == "" {
			return nil, helper.Refusedf("%s isn't an active person here", login)
		}
		if _, on := marker.People[u.Unix]; !on {
			return nil, helper.Refusedf("%s isn't on the home drive", login)
		}
		for _, missing := range health.Missing {
			if missing == u.Unix {
				return nil, helper.Refusedf("%s's home folder isn't mounted from the drive: restart the machine with the drive plugged in first", login)
			}
		}
		accounts = append(accounts, u.Unix)
	}
	if h.DryRun {
		return helper.Ok(), nil
	}
	del := pystr.Truthy(req["delete"])
	if why := usbdrive.StartBack(actor, del, accounts); why != "" {
		return nil, helper.Refused("couldn't start: " + why)
	}
	audit.Log("home-drive", fmt.Sprintf("back model=%q delete-copies=%t people=%s", marker.Model, del, strings.Join(accounts, ",")), actor)
	return helper.Ok(), nil
}

func opUSBHomeCancel(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := registeredAdmin(h, req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok(), nil
	}
	if err := usbdrive.Cancel(); err != nil {
		return nil, helper.Refused(err.Error())
	}
	audit.Log("home-drive", "cancel", actor)
	return helper.Ok(), nil
}

func opUSBOriginalDelete(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := registeredAdmin(h, req)
	if err != nil {
		return nil, err
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	u := reg.ByLogin(req.Str("login"))
	if u == nil || u.Unix == "" {
		return nil, helper.Refusedf("%s has no account here", req.Str("login"))
	}
	if usbdrive.Busy() {
		return nil, helper.Refused("a move to the home drive is under way; delete originals after it")
	}
	if h.DryRun {
		return helper.Ok(), nil
	}
	if err := usbdrive.DeleteOriginal(u.Unix); err != nil {
		return nil, helper.Refused(err.Error())
	}
	audit.Log("home-drive", "delete-original account="+u.Unix, actor)
	return helper.Ok(), nil
}

// usbTarget is the drive a request names, when it is still the one the page listed and
// nothing uses it: not the home drive, nothing on it mounted, no move under way.
func usbTarget(h *helper.Helper, req helper.Request) (*usbdrive.Drive, error) {
	if usbdrive.Busy() {
		return nil, helper.Refused("a move to the home drive is under way; change drives after it")
	}
	drives, err := usbDrives(h)
	if err != nil {
		return nil, helper.Refusedf("the drives can't be listed: %s", err)
	}
	size, _ := req.Int("size")
	for i := range drives {
		dr := &drives[i]
		if dr.Name != req.Str("device") || dr.Serial != req.Str("serial") || dr.Size != size {
			continue
		}
		if err := usbdrive.InUse(dr); err != nil {
			return nil, helper.Refused(err.Error())
		}
		return dr, nil
	}
	return nil, helper.Refused("that drive isn't plugged in any more (or another one took its place): look at the list again")
}

func opUSBDiskErase(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := registeredAdmin(h, req)
	if err != nil {
		return nil, err
	}
	dr, err := usbTarget(h, req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok(), nil
	}
	if err := usbdrive.Erase(dr); err != nil {
		return nil, helper.Refused(err.Error())
	}
	audit.Log("usb-drive", fmt.Sprintf("erase device=%s model=%q serial=%s", dr.Name, dr.Model, dr.Serial), actor)
	return helper.Ok(), nil
}

func opUSBDiskPartition(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := registeredAdmin(h, req)
	if err != nil {
		return nil, err
	}
	dr, err := usbTarget(h, req)
	if err != nil {
		return nil, err
	}
	var parts []usbdrive.PartSpec
	var said []string
	xs, _ := req["parts"].([]any)
	for _, x := range xs {
		m, ok := x.(map[string]any)
		if !ok {
			return nil, helper.Refused("a partition is {size, fstype, label}")
		}
		size, whole := helper.AsInt(m["size"])
		if !whole {
			return nil, helper.Refused("a partition's size is a whole number of bytes")
		}
		fstype, _ := m["fstype"].(string)
		label, _ := m["label"].(string)
		parts = append(parts, usbdrive.PartSpec{Size: size, FSType: fstype, Label: label})
		said = append(said, fmt.Sprintf("%d:%s:%s", size, fstype, label))
	}
	if err := usbdrive.CheckParts(dr, parts); err != nil {
		return nil, helper.Refused(err.Error())
	}
	if h.DryRun {
		return helper.Ok(), nil
	}
	if err := usbdrive.Partition(dr, parts); err != nil {
		return nil, helper.Refused(err.Error())
	}
	audit.Log("usb-drive", fmt.Sprintf("partition device=%s model=%q serial=%s parts=%s", dr.Name, dr.Model, dr.Serial,
		strings.Join(said, ",")), actor)
	return helper.Ok(), nil
}

func opUSBVolumeFormat(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := registeredAdmin(h, req)
	if err != nil {
		return nil, err
	}
	dr, err := usbTarget(h, req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok(), nil
	}
	if err := usbdrive.Format(dr, req.Str("volume"), req.Str("fstype"), req.Str("label")); err != nil {
		return nil, helper.Refused(err.Error())
	}
	audit.Log("usb-drive", fmt.Sprintf("format volume=%s fstype=%s label=%q model=%q serial=%s", req.Str("volume"), req.Str("fstype"),
		req.Str("label"), dr.Model, dr.Serial), actor)
	return helper.Ok(), nil
}
