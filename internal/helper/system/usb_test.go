package system

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/usbdrive"
)

const usbLsblk = `{"blockdevices": [
 {"name":"sdb","path":"/dev/sdb","size":128000000000,"type":"disk","tran":"usb","model":"Ultra","vendor":"SanDisk","serial":"S123","fstype":"exfat","label":"PHOTOS","uuid":"AAAA-BBBB","mountpoints":[null]}
]}`

// usbSetup is updatesSetup's helper (alice an admin, pat a member, both in /home), with one
// USB drive plugged in and usbdrive's state in a temporary folder. It answers the commands
// that were run.
func usbSetup(t *testing.T) (*helper.Helper, *[]string, *[]string) {
	t.Helper()
	h, _, lines, _, _ := updatesSetup(t, nil)
	h.DryRun = false
	h.HomeOf = func(unix string) (string, error) { return "/home/" + unix, nil }
	root := t.TempDir()
	oc, oa := usbdrive.Cmd, usbdrive.UnitActive
	os, om, oh := usbdrive.StatePath, usbdrive.MarkerPath, usbdrive.HomeRoot
	t.Cleanup(func() {
		usbdrive.Cmd, usbdrive.UnitActive, usbdrive.StatePath, usbdrive.MarkerPath, usbdrive.HomeRoot = oc, oa, os, om, oh
	})
	usbdrive.StatePath, usbdrive.MarkerPath, usbdrive.HomeRoot = filepath.Join(root, "move.json"), filepath.Join(root, "drive.json"), "/home"
	usbdrive.UnitActive = func() bool { return true }
	var cmds []string
	usbdrive.Cmd = func(args []string, _ time.Duration) (usbdrive.CmdResult, error) {
		cmds = append(cmds, strings.Join(args, " "))
		if args[0] == "lsblk" {
			return usbdrive.CmdResult{Stdout: usbLsblk}, nil
		}
		return usbdrive.CmdResult{}, nil
	}
	return h, lines, &cmds
}

func usbStart(kv ...any) helper.Request {
	return req(admin, append([]any{"op", "usb_home_start", "device", "sdb", "serial", "S123", "size", json.Number("128000000000")}, kv...)...)
}

func TestUSBAdminsOnly(t *testing.T) {
	h, lines, cmds := usbSetup(t)
	for _, op := range []string{"usb_list", "usb_contents", "usb_home_start", "usb_home_back", "usb_home_cancel", "usb_original_delete",
		"usb_disk_erase", "usb_disk_partition", "usb_volume_format"} {
		for _, who := range []helper.Request{member, {"actor": "pat@example.com", "role": "admin"}, {"actor": "old@example.com", "role": "admin"}} {
			if _, err := h.Handle(req(who, "op", op, "device", "sdb", "erase", true)); !isRefused(err) || err.Error() != "admins only" {
				t.Fatal(op, who, err)
			}
		}
	}
	if len(*cmds) != 0 || len(*lines) != 0 {
		t.Fatal(*cmds, *lines)
	}
}

func TestUSBListHasTheDrivesAndWhoCanMove(t *testing.T) {
	h, _, _ := usbSetup(t)
	r, err := h.Handle(req(admin, "op", "usb_list"))
	if err != nil {
		t.Fatal(err)
	}
	text := jsonOf(t, r)
	for _, want := range []string{`"name":"sdb"`, `"model":"SanDisk Ultra"`, `"label":"PHOTOS"`,
		`{"login":"alice@example.com","unix":"alice","on_drive":false,"original":false,"why":""}`, `"login":"pat@example.com"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("%s isn't in %s", want, text)
		}
	}
	if strings.Contains(text, "old@example.com") {
		t.Fatal("someone revoked is listed")
	}
}

func TestUSBHomeStart(t *testing.T) {
	h, lines, cmds := usbSetup(t)
	refuses := func(r helper.Request, want string) {
		t.Helper()
		if _, err := h.Handle(r); !isRefused(err) || !strings.Contains(err.Error(), want) {
			t.Fatalf("want %q, got %v", want, err)
		}
	}
	// the drive as the page listed it is the one that is erased
	refuses(usbStart("erase", true, "serial", "OTHER"), "isn't plugged in any more")
	refuses(usbStart("erase", true, "size", float64(5)), "isn't plugged in any more")
	refuses(usbStart("erase", true, "device", "sdq"), "isn't plugged in any more")
	// people are moved to the home drive only, and it becomes one only by erasing it
	refuses(usbStart("people", []any{"pat@example.com"}), "isn't the home drive yet")
	refuses(usbStart("volume", "sdb", "people", []any{"pat@example.com"}), "isn't ext4") // a partition is used as it is only when it can hold home folders
	refuses(usbStart("volume", "sdb9"), "no partition called sdb9")
	refuses(usbStart(), "pick at least one person")
	refuses(usbStart("erase", true, "people", []any{"old@example.com"}), "isn't an active person")
	// Tiny Guy's own account stays on the internal disk
	h.HomeOf = func(unix string) (string, error) {
		if unix == "pat" {
			return "/srv/pat", nil
		}
		return "/home/" + unix, nil
	}
	refuses(usbStart("erase", true, "people", []any{"pat@example.com"}), "not in /home")
	h.HomeOf = func(unix string) (string, error) { return "/home/" + unix, nil }
	for _, c := range *cmds {
		if strings.HasPrefix(c, "systemd-run") {
			t.Fatal("a refused request started the move")
		}
	}
	// someone already on the drive, and a drive with people on it
	usbdrive.WriteMarker(usbdrive.Marker{UUID: "x", People: map[string]int64{"pat": 1}})
	refuses(usbStart("erase", true), "has people on it")
	usbdrive.WriteMarker(usbdrive.Marker{People: map[string]int64{}})

	if _, err := h.Handle(usbStart("erase", true, "delete", true, "people", []any{"pat@example.com"})); err != nil {
		t.Fatal(err)
	}
	last := (*cmds)[len(*cmds)-1]
	if !strings.HasPrefix(last, "systemd-run --quiet --collect --unit=tinyguy-home-move ") ||
		!strings.HasSuffix(last, " usbdrive run --actor alice@example.com --device sdb --people pat --erase --delete-originals") {
		t.Fatal(last)
	}
	if l := strings.Join(*lines, " "); !strings.Contains(l, "home-drive start device=sdb") || !strings.Contains(l, "erase=true delete-originals=true people=pat") {
		t.Fatal(l)
	}
	// one move at a time
	refuses(usbStart("erase", true), "under way")
}

func TestUSBHomeBack(t *testing.T) {
	h, lines, cmds := usbSetup(t)
	mounted := map[string]bool{}
	om := usbdrive.Mounted
	t.Cleanup(func() { usbdrive.Mounted = om })
	usbdrive.Mounted = func(path string) bool { return mounted[path] }
	back := func(kv ...any) helper.Request { return req(admin, append([]any{"op", "usb_home_back"}, kv...)...) }
	refuses := func(r helper.Request, want string) {
		t.Helper()
		if _, err := h.Handle(r); !isRefused(err) || !strings.Contains(err.Error(), want) {
			t.Fatalf("want %q, got %v", want, err)
		}
	}
	usbdrive.WriteMarker(usbdrive.Marker{UUID: "x", Model: "Elements", People: map[string]int64{"pat": 1}})
	refuses(back(), "pick at least one person")
	refuses(back("people", []any{"pat@example.com"}), "isn't plugged in")
	mounted[usbdrive.MountPoint] = true
	refuses(back("people", []any{"alice@example.com"}), "isn't on the home drive")
	refuses(back("people", []any{"old@example.com"}), "isn't an active person")
	refuses(back("people", []any{"pat@example.com"}), "isn't mounted from the drive")
	for _, c := range *cmds {
		if strings.HasPrefix(c, "systemd-run") {
			t.Fatal("a refused request started the move")
		}
	}
	mounted["/home/pat"] = true
	if _, err := h.Handle(back("delete", true, "people", []any{"pat@example.com"})); err != nil {
		t.Fatal(err)
	}
	last := (*cmds)[len(*cmds)-1]
	if !strings.HasPrefix(last, "systemd-run --quiet --collect --unit=tinyguy-home-move ") ||
		!strings.HasSuffix(last, " usbdrive run --back --actor alice@example.com --people pat --delete-originals") {
		t.Fatal(last)
	}
	if l := strings.Join(*lines, " "); !strings.Contains(l, "home-drive back model=\"Elements\" delete-copies=true people=pat") {
		t.Fatal(l)
	}
	// one move at a time
	refuses(back("people", []any{"pat@example.com"}), "under way")
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func usbDisk(op string, kv ...any) helper.Request {
	return req(admin, append([]any{"op", op, "device", "sdb", "serial", "S123", "size", json.Number("128000000000")}, kv...)...)
}

func TestUSBDiskOpsActOnTheDriveThePageListed(t *testing.T) {
	h, lines, cmds := usbSetup(t)
	usbdrive.UnitActive = func() bool { return false }
	oh, oe, os := usbdrive.HasTool, usbdrive.Exists, usbdrive.Script
	t.Cleanup(func() { usbdrive.HasTool, usbdrive.Exists, usbdrive.Script = oh, oe, os })
	usbdrive.HasTool = func(string) bool { return true }
	usbdrive.Exists = func(string) bool { return true }
	usbdrive.Script = func(args []string, stdin string, _ time.Duration) (usbdrive.CmdResult, error) {
		*cmds = append(*cmds, strings.Join(args, " ")+" <<"+stdin)
		return usbdrive.CmdResult{}, nil
	}
	ran := func(part string) bool { return strings.Contains(strings.Join(*cmds, "\n"), part) }
	// another drive under the same name: nothing is touched
	for _, op := range []string{"usb_disk_erase", "usb_disk_partition", "usb_volume_format"} {
		if _, err := h.Handle(usbDisk(op, "serial", "OTHER")); !isRefused(err) || !strings.Contains(err.Error(), "isn't plugged in any more") {
			t.Fatal(op, err)
		}
	}
	if _, err := h.Handle(usbDisk("usb_disk_partition", "parts", []any{map[string]any{"size": float64(1), "fstype": "ext4"}})); !isRefused(err) {
		t.Fatal(err)
	}
	if ran("wipefs") || ran("sfdisk") || ran("mkfs") {
		t.Fatal(*cmds)
	}
	parts := []any{map[string]any{"size": json.Number("34359738368"), "fstype": "ext4", "label": "backup"}, map[string]any{"size": json.Number("0"), "fstype": "exfat", "label": ""}}
	if _, err := h.Handle(usbDisk("usb_disk_partition", "parts", parts)); err != nil {
		t.Fatal(err)
	}
	if !ran("wipefs --all /dev/sdb") || !ran("size=32768MiB") || !ran("mkfs.ext4 -F -q -m 0 -L backup /dev/sdb1") || !ran("mkfs.exfat /dev/sdb2") {
		t.Fatal(*cmds)
	}
	if _, err := h.Handle(usbDisk("usb_disk_erase")); err != nil {
		t.Fatal(err)
	}
	log := strings.Join(*lines, "\n")
	if !strings.Contains(log, "partition device=sdb") || !strings.Contains(log, "erase device=sdb") {
		t.Fatal(log)
	}
}
