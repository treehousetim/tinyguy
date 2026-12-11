package sites

// The functions other sections call (PORT.md, "Cross-section API"). Until this section is
// ported they are stubs returning helper.NotPorted; the owner replaces each body, keeping
// its signature (a change is reported, not made).

import (
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/users"
)

// ServeDB is _serve_db: serve.json (each person's port slots, and the sites that are on).
func ServeDB(h *helper.Helper) (helper.Dict, error) {
	return nil, helper.NotPorted("sites.ServeDB")
}

// SaveServeDB is _save_serve_db.
func SaveServeDB(h *helper.Helper, d helper.Dict) error {
	return helper.NotPorted("sites.SaveServeDB")
}

// WriteRoutes is write_routes: the edge web server's routes for every served copy, then a
// reload.
func WriteRoutes(h *helper.Helper, c *config.Config, d helper.Dict) error {
	return helper.NotPorted("sites.WriteRoutes")
}

// ServeNote is _serve_note: a copy's site's state, for the copies list.
func ServeNote(h *helper.Helper, u *users.User, name string) (string, error) {
	return "", helper.NotPorted("sites.ServeNote")
}

// ChecksUnit is checks_unit: tinyguy-checks-<unix>_<name>.service.
func ChecksUnit(unix, name string) string { return "tinyguy-checks-" + unix + "_" + name + ".service" }
