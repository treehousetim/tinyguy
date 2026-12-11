package sshapi

// The functions other sections call (PORT.md, "Cross-section API"). Until this section is
// ported they are stubs returning helper.NotPorted; the owner replaces each body, keeping
// its signature (a change is reported, not made).

import (
	"github.com/treehousetim/tinyguy/internal/helper"
)

// SSHSync is ssh_sync: 30-tinyguy-people.conf written again, checked, and sshd reloaded.
// It returns "" or what went wrong (the previous file is then in place).
func SSHSync(h *helper.Helper, actor string) string {
	return helper.NotPorted("sshapi.SSHSync").Error()
}
