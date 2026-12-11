package migrations

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pluginjob"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Migration 0001: agent messaging (tg-tell, tg-ask, tg-reply, tg-read, the agents' /tell
// and /ask commands and skill) moves out of Tiny Guy into the messaging plugin, in
// treehousetim/tinyguy-plugins.
//
//   - With `[agents] messaging = true`: request the messaging plugin from the built-in
//     source, turned on (plugins.json "pending"). Right after the migrations, the upgrade
//     checks the plugin sources (upgrade's PluginsRequests): Settings → Plugins offers the
//     newest messaging/v* release this Tiny Guy can run, with its commit, for an admin to
//     install. Without a release yet, the upgrade's output and the Plugins tab say so.
//   - In every case: take `messaging` out of [agents] in /etc/tinyguy/config.toml (the
//     previous file is kept as config.toml.bak, mode 600), and remove the files Tiny Guy
//     wrote for messaging in each person's home folder, as the person: only files that
//     carry the line `tinyguy:messaging` (the plugin writes the same files, with the same
//     line, when it is turned on), and the old /usr/local/bin/tg-* links into the
//     checkout's bin/ (install.sh removes them too).
//
// Safe to run twice; on a machine that never had messaging it changes nothing.
func init() {
	Register(Migration{ID: "0001", Name: "messaging-plugin", Run: run0001})
}

// marks0001 are the exact marker lines core's messaging wrote (Markdown files, Gemini
// CLI's TOML files).
var marks0001 = []string{
	"<!-- tinyguy:messaging: written by Tiny Guy while messaging between agents is on; it is removed when " +
		"messaging is turned off. -->",
	"# tinyguy:messaging: written by Tiny Guy while messaging between agents is on; it is removed when " +
		"messaging is turned off.",
}

// oldFiles0001 is every file core's messaging wrote (lib/tinyguy/agents.py before the
// plugin), under ~.
var oldFiles0001 = []string{".agents/skills/tinyguy-messaging/SKILL.md", ".claude/commands/ask.md", ".claude/commands/tell.md",
	".claude/skills/tinyguy-messaging/SKILL.md", ".codex/prompts/ask.md", ".codex/prompts/tell.md",
	".gemini/commands/ask.toml", ".gemini/commands/tell.toml", ".grok/skills/ask/SKILL.md",
	".grok/skills/tell/SKILL.md"}

var oldDirs0001 = []string{"tinyguy-messaging", "tell", "ask"}

// LegacyBin is where core's tg-* links were (tests: a folder of their own).
var LegacyBin = "/usr/local/bin"

func run0001(ctx Ctx) (string, error) {
	path := config.MachineConfig
	if !isFile(path) {
		return fmt.Sprintf("no %s: nothing to move", path), nil
	}
	lock, err := config.ConfigLock(path)
	if err != nil {
		return "", err
	}
	notes, err := config0001(path)
	lock.Unlock()
	if err != nil {
		return "", err
	}
	if notes == nil {
		return "[agents] has no messaging key: nothing to move", nil
	}
	notes = append(notes, unlinkLegacy0001(ctx.Repo))
	n, err := removeFiles0001(ctx)
	if err != nil {
		return "", err
	}
	notes = append(notes, n)
	return strings.Join(notes, "; "), nil
}

// unlinkLegacy0001 removes the /usr/local/bin/tg-* links into the checkout's bin/ (core's,
// before the plugin).
func unlinkLegacy0001(repo string) string {
	var gone []string
	for _, t := range []string{"tg-tell", "tg-ask", "tg-reply", "tg-read"} {
		p := filepath.Join(LegacyBin, t)
		if target, err := os.Readlink(p); err == nil && target == filepath.Join(repo, "bin", t) {
			if os.Remove(p) == nil {
				gone = append(gone, t)
			}
		}
	}
	if len(gone) == 0 {
		return "no old tg-* links"
	}
	return "removed the links " + strings.Join(gone, ", ")
}

// config0001 is the config's part, under the config lock; nil when there is nothing to
// move.
func config0001(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	text := string(b)
	raw := map[string]any{}
	md, err := toml.Decode(text, &raw)
	if err != nil {
		return nil, err
	}
	table, ok := raw["agents"].(map[string]any)
	if !ok {
		return nil, nil
	}
	if _, ok := table["messaging"]; !ok {
		return nil, nil
	}
	notes := []string{}
	if on, _ := table["messaging"].(bool); on {
		if err := pluginjob.Request(pluginjob.DefaultWhere(), "messaging", config.BuiltinPluginSource, true,
			"migration 0001 ([agents] messaging = true)"); err != nil {
			return nil, err
		}
		notes = append(notes, "requested the messaging plugin from the built-in source (Settings → Plugins)")
		plugins, err := config.ParsePlugins(raw["plugins"])
		if err != nil {
			return nil, err
		}
		if !contains(plugins.Sources, config.BuiltinPluginSource) {
			sources := append(append([]string{}, plugins.Sources...), config.BuiltinPluginSource)
			text, err = config.ReplaceTable(text, "plugins", config.PluginsTOML(config.PluginsConfig{Sources: sources, On: plugins.On}))
			if err != nil {
				return nil, err
			}
			notes = append(notes, "added the built-in plugin source")
		}
	}
	// The other keys as they are (true/false, "x.y.z"), in the file's order, and no key
	// added: the release before this one, which an upgrade that fails later rolls back to,
	// loads the result too.
	if _, err := config.ParseAgents(table); err != nil {
		return nil, err
	}
	var body strings.Builder
	for _, k := range md.Keys() {
		if len(k) != 2 || k[0] != "agents" || k[1] == "messaging" {
			continue
		}
		v, err := pyjson.Dumps(table[k[1]], pyjson.Default)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&body, "%s = %s\n", k[1], v)
	}
	updated, err := config.ReplaceTable(text, "agents", body.String())
	if err != nil {
		return nil, err
	}
	before, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := writeAtomic(path+".bak", string(before), 0o600); err != nil {
		return nil, err
	}
	if err := writeAtomic(path, updated, 0o644); err != nil {
		return nil, err
	}
	notes = append(notes, fmt.Sprintf("removed messaging from [agents] (the previous file is %s.bak)", filepath.Base(path)))
	return notes, nil
}

// removeFiles0001 removes core's old messaging files in each person's home folder, as the
// person.
func removeFiles0001(ctx Ctx) (string, error) {
	reg, err := users.Load("")
	if err != nil {
		return "", err
	}
	removed := 0
	for _, u := range reg.Users {
		if u.Status != "active" || !accountExists(u.Unix) {
			continue
		}
		home, err := homeOf(u.Unix)
		if err != nil {
			return "", err
		}
		res, err := callSyncMarked(u.Unix, home, oldFiles0001, marks0001, oldDirs0001)
		if err != nil {
			if !personFailure(err) {
				return "", err
			}
			ctx.Log(fmt.Sprintf("  %s: the old messaging files weren't removed: %s", u.Login, err))
			continue
		}
		removed += len(res.Removed)
	}
	return fmt.Sprintf("removed %d old messaging file(s) from people's home folders", removed), nil
}

// callSyncMarked is agents.u_sync_marked as the person, with nothing wanted: of
// candidates, the files that carry one of marks are removed (and their folders in
// ownDirs, when left empty).
func callSyncMarked(unix, home string, candidates, marks, ownDirs []string) (agents.Changes, error) {
	return person.Call[agents.Changes](unix, "agents.u_sync_marked", 30*time.Second,
		home, map[string]string{}, candidates, marks, ownDirs)
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
