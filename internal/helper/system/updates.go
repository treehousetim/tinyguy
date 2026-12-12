package system

// The machine's Debian package updates (internal/aptjob): Install updates, and what it
// installs, what it restarts and how the last run went.

import (
	"github.com/treehousetim/tinyguy/internal/aptjob"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/reboot"
	"github.com/treehousetim/tinyguy/internal/upgrade"
)

func init() {
	helper.Register("updates_install", helper.Changes, opUpdatesInstall)
	helper.Register("updates_status", helper.ReadOnly, opUpdatesStatus)
}

// registeredAdmin is the admin asking: the request says admin, and the user list has them
// as an active admin.
func registeredAdmin(h *helper.Helper, req helper.Request) (string, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return "", err
	}
	reg, err := h.Registry()
	if err != nil {
		return "", err
	}
	u := reg.ByLogin(actor)
	if u == nil || u.Status != "active" || !u.IsAdmin() {
		return "", helper.Refused("admins only")
	}
	return actor, nil
}

// opUpdatesInstall starts installing every package update (apt-get update, then apt-get
// upgrade) as its own transient unit, so it finishes when this helper, the dashboard or
// Tailscale restarts meanwhile.
func opUpdatesInstall(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := registeredAdmin(h, req)
	if err != nil {
		return nil, err
	}
	if aptjob.Running("", nil) {
		return nil, helper.Refused("updates are already being installed")
	}
	if upgrade.Running() {
		return nil, helper.Refused("a Tiny Guy upgrade is running; install updates after it finishes")
	}
	if h.DryRun {
		return helper.Ok(), nil
	}
	if why := aptjob.Start(actor, ""); why != "" {
		return nil, helper.Refused("couldn't start installing updates: " + why)
	}
	audit.Log("updates", "install", actor)
	return helper.Ok(), nil
}

// opUpdatesStatus is the run in progress or the last one (its output's last lines), the
// packages with an update and what installing them restarts, and whether Debian asks for
// a restart.
func opUpdatesStatus(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := registeredAdmin(h, req); err != nil {
		return nil, err
	}
	st := aptjob.ReadState("")
	running := pystr.Truthy(st["running"])
	errText := pystr.Str(orAny(st["error"], ""))
	if running && !aptjob.UnitActive() {
		running = false
		if errText == "" {
			errText = "the run stopped before it finished"
		}
	}
	m := machine(h)
	packages := []reboot.Update{}
	if !running {
		packages = m.Sys.Upgradable()
	}
	names := make([]string, 0, len(packages))
	for _, p := range packages {
		names = append(names, p.Name)
	}
	required, pkgs := aptjob.RebootRequired(m.W.RebootRequired, m.W.RebootPkgs)
	return helper.Ok("running", running, "actor", orAny(st["actor"], ""), "started", orAny(st["started"], 0),
		"finished", orAny(st["finished"], 0), "error", errText, "output", orAny(st["output"], ""),
		"packages", packages, "notes", aptjob.Notes(names),
		"reboot_required", required, "reboot_pkgs", pkgs), nil
}

func orAny(v, def any) any {
	if v == nil {
		return def
	}
	return v
}
