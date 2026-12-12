package system

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/aptjob"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/reboot"
	"github.com/treehousetim/tinyguy/internal/upgrade"
	"github.com/treehousetim/tinyguy/internal/users"
)

// withUpdates is fake whose Upgradable answers these packages.
type withUpdates struct {
	*fake
	updates []reboot.Update
}

func (w withUpdates) Upgradable() []reboot.Update { return w.updates }

// updatesSetup is a helper with alice (admin) and pat (member) on the user list, the
// package-update job's state in a temporary file, its unit active when active says so and
// systemd-run recorded.
func updatesSetup(t *testing.T, updates []reboot.Update) (*helper.Helper, *reboot.Machine, *[]string, *bool, *[][]string) {
	t.Helper()
	m, f := rebootMachine(t)
	m.Sys = withUpdates{f, updates}
	h, _, lines := setup(t, rebootConf, m)
	reg := &users.Registry{Path: h.RegistryPath, Users: []*users.User{
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"},
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"},
		{Login: "old@example.com", Unix: "old", Role: "admin", Status: "revoked"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	oldState, oldActive, oldRunner := aptjob.State, aptjob.UnitActive, aptjob.Runner
	aptjob.State = filepath.Join(t.TempDir(), "apt-upgrade.json")
	active := false
	aptjob.UnitActive = func() bool { return active }
	var started [][]string
	aptjob.Runner = func(args []string, _ time.Duration) (aptjob.CmdResult, error) {
		started = append(started, args)
		active = true
		return aptjob.CmdResult{}, nil
	}
	t.Cleanup(func() { aptjob.State, aptjob.UnitActive, aptjob.Runner = oldState, oldActive, oldRunner })
	return h, m, lines, &active, &started
}

func TestUpdatesAdminsOnly(t *testing.T) {
	h, _, lines, _, started := updatesSetup(t, nil)
	h.DryRun = false
	for _, op := range []string{"updates_install", "updates_status"} {
		for _, who := range []helper.Request{member, {"actor": "", "role": "admin"},
			// the request says admin, the user list doesn't
			{"actor": "pat@example.com", "role": "admin"}, {"actor": "old@example.com", "role": "admin"},
			{"actor": "nobody@example.com", "role": "admin"}} {
			if _, err := h.Handle(req(who, "op", op)); !isRefused(err) || err.Error() != "admins only" {
				t.Fatal(op, who, err)
			}
		}
	}
	if len(*started) != 0 || len(*lines) != 0 {
		t.Fatal(*started, *lines)
	}
}

func TestUpdatesModes(t *testing.T) {
	for op, want := range map[string]helper.Mode{"updates_install": helper.Changes, "updates_status": helper.ReadOnly} {
		if m, ok := helper.ModeOf(op); !ok || m != want {
			t.Fatal(op, m, ok)
		}
	}
}

func TestUpdatesInstall(t *testing.T) {
	h, _, lines, active, started := updatesSetup(t, nil)
	h.DryRun = false
	r, err := h.Handle(req(admin, "op", "updates_install"))
	if err != nil || pyjson.String(r) != `{"ok": true}` {
		t.Fatal(pyjson.String(r), err)
	}
	if len(*started) != 1 || !strings.Contains(strings.Join((*started)[0], " "),
		"systemd-run --quiet --collect --unit=tinyguy-apt-upgrade ") ||
		!strings.HasSuffix(strings.Join((*started)[0], " "), " aptjob run --actor alice@example.com") {
		t.Fatal(*started)
	}
	if d := aptjob.ReadState(""); d["running"] != true || d["actor"] != "alice@example.com" {
		t.Fatal(d)
	}
	if l := strings.Join(*lines, " "); !strings.Contains(l, "updates install by=alice@example.com") {
		t.Fatal(l)
	}
	// A second one while it runs: refused.
	if _, err := h.Handle(req(admin, "op", "updates_install")); !isRefused(err) || err.Error() != "updates are already being installed" {
		t.Fatal(err)
	}
	// So is a Tiny Guy upgrade.
	if _, err := h.Handle(req(admin, "op", "upgrade_start")); !isRefused(err) ||
		err.Error() != "the machine's package updates are being installed; upgrade after they finish" {
		t.Fatal(err)
	}
	// The state says running, the unit isn't: it can start again.
	*active = false
	if _, err := h.Handle(req(admin, "op", "updates_install")); err != nil || len(*started) != 2 {
		t.Fatal(err, len(*started))
	}
}

func TestUpdatesInstallRefusedDuringAnUpgrade(t *testing.T) {
	h, _, _, _, started := updatesSetup(t, nil)
	h.DryRun = false
	os.WriteFile(upgrade.StatePath, []byte(`{"running": true}`), 0o644)
	defer os.Remove(upgrade.StatePath)
	if _, err := h.Handle(req(admin, "op", "updates_install")); !isRefused(err) ||
		err.Error() != "a Tiny Guy upgrade is running; install updates after it finishes" {
		t.Fatal(err)
	}
	if len(*started) != 0 {
		t.Fatal(*started)
	}
}

func TestUpdatesInstallThatDoesntStart(t *testing.T) {
	h, _, lines, _, _ := updatesSetup(t, nil)
	h.DryRun = false
	aptjob.Runner = func([]string, time.Duration) (aptjob.CmdResult, error) {
		return aptjob.CmdResult{Code: 1, Stderr: "Failed to connect to bus\n"}, nil
	}
	if _, err := h.Handle(req(admin, "op", "updates_install")); !isRefused(err) ||
		err.Error() != "couldn't start installing updates: Failed to connect to bus" {
		t.Fatal(err)
	}
	if d := aptjob.ReadState(""); d["running"] != false || d["error"] != "couldn't start: Failed to connect to bus" {
		t.Fatal(d)
	}
	if len(*lines) != 0 {
		t.Fatal(*lines)
	}
}

func TestUpdatesStatus(t *testing.T) {
	ups := []reboot.Update{{Name: "openssl", Version: "3.5.1-1+deb13u1", Current: "3.5.1-1", Security: true},
		{Name: "docker-ce", Version: "5:28.4.0-1", Current: "5:28.3.3-1"}, {Name: "tailscale", Version: "1.88.1", Current: "1.86.2"},
		{Name: "linux-image-amd64", Version: "6.12.121-1", Current: "6.12.118-1"}}
	h, m, _, active, _ := updatesSetup(t, ups)
	get := func() map[string]any {
		t.Helper()
		r, err := h.Handle(req(admin, "op", "updates_status"))
		if err != nil {
			t.Fatal(err)
		}
		var d map[string]any
		if err := json.Unmarshal(pyjson.MustDumps(r, pyjson.Default), &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	// Nothing run yet: the packages, what they restart, and Debian's restart request.
	os.WriteFile(m.W.RebootPkgs, []byte("linux-image-6.12.121+deb13-amd64\n"), 0o644)
	d := get()
	if d["running"] != false || pyjson.String(d["finished"]) != "0" || d["error"] != "" || len(d["packages"].([]any)) != 4 {
		t.Fatal(d)
	}
	if got := pyjson.String(d["reboot_pkgs"]); d["reboot_required"] != true || got != `["linux-image-6.12.121+deb13-amd64"]` {
		t.Fatal(got)
	}
	kinds := []string{}
	for _, n := range d["notes"].([]any) {
		kinds = append(kinds, n.(map[string]any)["kind"].(string))
	}
	if strings.Join(kinds, " ") != "docker tailscale kernel" {
		t.Fatal(kinds)
	}
	// Running: its output; the list isn't read meanwhile.
	aptjob.WriteState(map[string]any{"running": true, "actor": "alice@example.com", "started": 100, "finished": 0,
		"error": "", "output": "$ apt-get update"}, "")
	*active = true
	d = get()
	if d["running"] != true || d["output"] != "$ apt-get update" || d["actor"] != "alice@example.com" || len(d["packages"].([]any)) != 0 {
		t.Fatal(d)
	}
	// The unit ended without the job writing its end (stopped by systemd): not running.
	*active = false
	d = get()
	if d["running"] != false || d["error"] != "the run stopped before it finished" {
		t.Fatal(d)
	}
	// Finished, with no restart asked for.
	aptjob.WriteState(map[string]any{"running": false, "actor": "alice@example.com", "started": 100, "finished": 200,
		"error": "", "output": "done"}, "")
	os.Remove(m.W.RebootRequired)
	d = get()
	if d["running"] != false || pyjson.String(d["finished"]) != "200" || d["error"] != "" || d["reboot_required"] != false ||
		pyjson.String(d["reboot_pkgs"]) != "[]" {
		t.Fatal(d)
	}
}
