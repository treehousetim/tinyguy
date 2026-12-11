package agentops

// The functions other sections call (PORT.md, "Cross-section API"). Until this section is
// ported they are stubs returning helper.NotPorted; the owner replaces each body, keeping
// its signature (a change is reported, not made).

import (
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/users"
)

// EnsureClaude is ensure_claude: Claude Code in the person's own account (home "" = their
// home); on false turns Remote Control off for each of their copies. It returns a note.
func EnsureClaude(h *helper.Helper, unix, home string, on bool) (string, error) {
	return "", helper.NotPorted("agentops.EnsureClaude")
}

// EnsureGrok is ensure_grok: Grok Build in the person's own account at version ("" = the
// pinned one), or removed when off. It returns a note.
func EnsureGrok(h *helper.Helper, unix string, on bool, version string) (string, error) {
	return "", helper.NotPorted("agentops.EnsureGrok")
}

// EnsureAgy is ensure_agy: Antigravity CLI in the person's own account, at version or
// newer, or removed when off. It returns a note.
func EnsureAgy(h *helper.Helper, unix string, on bool, version string) (string, error) {
	return "", helper.NotPorted("agentops.EnsureAgy")
}

// EnsurePersonAgents is ensure_person_agents: the per-person agents, the plugins' files
// for the turned-on agents, the agents' update checks off, folder trust. One note each.
func EnsurePersonAgents(h *helper.Helper, u *users.User, c *config.Config) ([]string, error) {
	return nil, helper.NotPorted("agentops.EnsurePersonAgents")
}

// AgentsNotBusy is _agents_not_busy: refused while an upgrade, a DNS change, the agents
// job or the plugins job is running.
func AgentsNotBusy(h *helper.Helper) error {
	return helper.NotPorted("agentops.AgentsNotBusy")
}
