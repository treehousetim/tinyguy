package groups

// The functions other sections call (PORT.md, "Cross-section API"). Until this section is
// ported they are stubs returning helper.NotPorted; the owner replaces each body, keeping
// its signature (a change is reported, not made).

import (
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/users"
)

// GroupSlug is group_slug: a label as a group's folder name ("group" when nothing is left).
func GroupSlug(label string) string {
	panic(helper.NotPorted("groups.GroupSlug"))
}

// OnDisk is _on_disk: which of base, base-2 ... base-40 are already something in their
// ~/projects (as they see it), apart from keep: lists.FreeName doesn't pick those.
func OnDisk(h *helper.Helper, u *users.User, base, keep string) ([]string, error) {
	return nil, helper.NotPorted("groups.OnDisk")
}
