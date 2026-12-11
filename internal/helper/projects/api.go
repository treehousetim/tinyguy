package projects

// The functions other sections call (PORT.md, "Cross-section API"). Until this section is
// ported they are stubs returning helper.NotPorted; the owner replaces each body, keeping
// its signature (a change is reported, not made).

import (
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/users"
)

// CatalogAdmin is _catalog_admin: the admin asking (on the user list, as an admin, with an
// account); refused otherwise.
func CatalogAdmin(h *helper.Helper, req helper.Request) (*users.User, error) {
	return nil, helper.NotPorted("projects.CatalogAdmin")
}
