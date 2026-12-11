package rcclone

// The functions other sections call (PORT.md, "Cross-section API"). Until this section is
// ported they are stubs returning helper.NotPorted; the owner replaces each body, keeping
// its signature (a change is reported, not made).

import (
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Linger is _linger: their own systemd, running without a login and after a reboot.
func Linger(h *helper.Helper, u *users.User) error {
	return helper.NotPorted("rcclone.Linger")
}

// ClaudeReady is claude_ready: Claude Code is installed and signed in for them.
func ClaudeReady(h *helper.Helper, u *users.User) bool {
	panic(helper.NotPorted("rcclone.ClaudeReady"))
}

// CloneUnit is clone_unit: tinyguy-clone-<unix>_<name>.service ("_" after the account:
// account names can't contain it, so one person's jobs never match another's).
func CloneUnit(unix, name string) string { return "tinyguy-clone-" + unix + "_" + name + ".service" }

// CloneState is clone_state: from the end of the clone log, {cloning, pct, phase} /
// {failed} / {done}; nil when there is nothing to say.
func CloneState(h *helper.Helper, u *users.User, name, tail string) (helper.Dict, error) {
	return nil, helper.NotPorted("rcclone.CloneState")
}

// GhAccess is gh_access: the server's repositories this person's GitHub tokens can push to;
// known false when not known yet.
func GhAccess(h *helper.Helper, u *users.User) (repos []string, known bool, err error) {
	return nil, false, helper.NotPorted("rcclone.GhAccess")
}

// StartClone is start_clone: the clone job for their copy p. needGH: refused unless they
// can reach GitHub for it. Its answer is op_clone's.
func StartClone(h *helper.Helper, u *users.User, p config.Project, needGH bool) (any, error) {
	return nil, helper.NotPorted("rcclone.StartClone")
}
