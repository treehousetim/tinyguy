package system

import (
	"testing"

	"github.com/treehousetim/tinyguy/internal/diskscan"
	"github.com/treehousetim/tinyguy/internal/helper"
)

// disk_top: the whole machine for admins only, scanned as root; a person's own home,
// scanned as them; nobody else's.
func TestDiskTopScopes(t *testing.T) {
	h, _, _, _ := limitsSetup(t, CONF)
	h.HomeOf = func(unix string) (string, error) { return "/home/" + unix, nil }
	type call struct{ unix, root string }
	var calls []call
	old := scanAs
	t.Cleanup(func() { scanAs = old })
	scanAs = func(unix, root string, skip []string) (diskscan.Result, error) {
		calls = append(calls, call{unix, root})
		if root == "/" && len(skip) == 0 {
			t.Error("the machine scan skips /proc and the others")
		}
		return diskscan.Result{Root: root, Dirs: []diskscan.Entry{{Path: root + "/x", Size: 1}}, Files: []diskscan.Entry{}}, nil
	}
	alice := helper.Request{"actor": "alice@example.com", "role": "admin", "login": "alice@example.com"}
	pat := helper.Request{"actor": "pat@example.com", "role": "member", "login": "pat@example.com"}

	for _, who := range []helper.Request{pat, {"actor": "", "role": "admin"}, {"actor": "x@example.com", "role": "invited"}} {
		if _, err := h.Handle(req(who, "op", "disk_top", "scope", "machine")); !isRefused(err) {
			t.Errorf("%v: machine scope not refused: %v", who, err)
		}
	}
	if len(calls) != 0 {
		t.Fatalf("scanned for a refused request: %v", calls)
	}
	resp, err := h.Handle(req(alice, "op", "disk_top", "scope", "machine"))
	if err != nil || len(calls) != 1 || calls[0] != (call{"root", "/"}) {
		t.Fatalf("%v %v %v", resp, err, calls)
	}
	resp, err = h.Handle(req(pat, "op", "disk_top", "scope", "home"))
	if err != nil || len(calls) != 2 || calls[1] != (call{"pat", "/home/pat"}) {
		t.Fatalf("%v %v %v", resp, err, calls)
	}
	// A revoked person, someone not on the list, and an unknown scope.
	for _, r := range []helper.Request{
		req(member, "op", "disk_top", "scope", "home", "login", "sam@example.com"),
		req(member, "op", "disk_top", "scope", "home", "login", "nobody@example.com"),
		req(alice, "op", "disk_top", "scope", "/etc"),
		req(alice, "op", "disk_top"),
	} {
		if _, err := h.Handle(r); !isRefused(err) {
			t.Errorf("%v: %v", r, err)
		}
	}
	if len(calls) != 2 {
		t.Errorf("scanned for a refused request: %v", calls)
	}
}
