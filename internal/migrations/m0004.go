package migrations

import (
	"fmt"
	"strings"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/foldertrust"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/agentops"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Migration 0004: the coding agents' folder trust for the copies people have already:
// once, on upgrade.
//
// This release records the answer to Claude Code's, Codex CLI's and Grok Build's "Do you
// trust this folder?" question for the copies whose repository an admin chose (from the
// catalog, given by an admin, or from earlier releases' shared list) and for the groups
// made only of such copies (internal/foldertrust). Clones made from this release on get it
// when they are cloned; this migration records it for the copies cloned before.
//
// For each person on the user list whose account exists, and for the machine account: as
// the person (the account helper's folder_trust, agentops.FolderTrust), in their own
// ~/.claude.json, ~/.codex/config.toml and ~/.grok/trusted_folders.toml, for the turned-on
// agents only (nothing for Claude Code while `[agents] claude = false`). Every other key in
// those files stays as it is. A person whose files can't be written is logged and skipped;
// the upgrade goes on, and the agents job (Save on the Agents tab) records it later.
//
// Nothing in /etc/tinyguy changes, so the release before this one runs as before if the
// upgrade fails. Safe to run twice; a machine without a config (a fresh install) or without
// people changes nothing.
func init() {
	Register(Migration{ID: "0004", Name: "folder-trust", Run: run0004})
}

// folderTrust is the account helper's folder_trust (tests: a fake).
var folderTrust = agentops.FolderTrust

func run0004(ctx Ctx) (string, error) {
	if !isFile(config.MachineConfig) {
		return "no config: nothing to do", nil
	}
	c, err := config.Load()
	if err != nil {
		return "", err
	}
	if len(foldertrust.AgentsOn(c)) == 0 {
		return "no turned-on agent keeps a folder trust: nothing to do", nil
	}
	h := helper.New()
	reg, err := users.Load("")
	if err != nil {
		return "", err
	}
	var accounts []string
	for _, u := range reg.Users {
		if u.Status == "active" {
			accounts = append(accounts, u.Unix)
		}
	}
	if !contains(accounts, c.AdminAccount) {
		accounts = append(accounts, c.AdminAccount)
	}
	done := 0
	for _, unix := range accounts {
		if !accountExists(unix) {
			continue
		}
		line, err := folderTrust(h, unix, c, nil)
		if err != nil {
			return "", err
		}
		ctx.Log(fmt.Sprintf("  %s: %s", unix, line))
		if !strings.HasPrefix(line, "NOT OK") {
			done++
		}
	}
	return fmt.Sprintf("folder trust recorded for %d account(s)", done), nil
}
