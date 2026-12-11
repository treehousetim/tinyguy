package projects

// The functions other sections call (PORT.md, "Cross-section API").

import (
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/users"
)

// CatalogAdmin is _catalog_admin: the admin asking (on the user list, as an admin, with an
// account); refused otherwise.
func CatalogAdmin(h *helper.Helper, req helper.Request) (*users.User, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	u := reg.ByLogin(actor)
	if u == nil || u.Status != "active" || !u.IsAdmin() {
		return nil, helper.Refused("admins only")
	}
	return u, nil
}
