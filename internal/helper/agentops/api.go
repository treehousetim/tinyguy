package agentops

// The functions other sections call (PORT.md, "Cross-section API").

import (
	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/users"
)

// EnsureClaude is ensure_claude: Claude Code in the person's own account (home "" = their
// home); on false turns Remote Control off for each of their copies. It returns a note.
func EnsureClaude(h *helper.Helper, unix, home string, on bool) (string, error) {
	return ensureClaude(h, unix, home, on)
}

// EnsureGrok is ensure_grok: Grok Build in the person's own account at version ("" = the
// pinned one), or removed when off. It returns a note.
func EnsureGrok(h *helper.Helper, unix string, on bool, version string) (string, error) {
	return ensureGrok(h, unix, on, version)
}

// EnsureAgy is ensure_agy: Antigravity CLI in the person's own account, at version or
// newer, or removed when off. It returns a note.
func EnsureAgy(h *helper.Helper, unix string, on bool, version string) (string, error) {
	return ensureAgy(h, unix, on, version)
}

// EnsurePersonAgents is ensure_person_agents: the per-person agents, the plugins' files
// for the turned-on agents, the agents' update checks off, folder trust. One note each.
func EnsurePersonAgents(h *helper.Helper, u *users.User, c *config.Config) ([]string, error) {
	claude, err := ensureClaude(h, u.Unix, "", c.Agents.Claude)
	if err != nil {
		return nil, err
	}
	grok, err := ensureGrok(h, u.Unix, c.Agents.Grok, agents.Wanted(agents.Agents["grok"], c))
	if err != nil {
		return nil, err
	}
	agy, err := ensureAgy(h, u.Unix, c.Agents.Agy, agents.Wanted(agents.Agents["agy"], c))
	if err != nil {
		return nil, err
	}
	out := []string{claude, grok, agy}
	plugins, err := SyncPlugins(h, u, c)
	if err != nil {
		return nil, err
	}
	out = append(out, plugins...)
	settings, err := SyncUpdateSettings(h, u, c)
	if err != nil {
		return nil, err
	}
	trust, err := FolderTrust(h, u.Unix, c, nil)
	if err != nil {
		return nil, err
	}
	return append(out, settings, trust), nil
}

// AgentsNotBusy is _agents_not_busy: refused while an upgrade, a DNS change, the agents
// job or the plugins job is running.
func AgentsNotBusy(h *helper.Helper) error {
	return agentsNotBusy(h)
}
