// Package pluginapply ports lib/tinyguy/pluginapply.py: a plugin's extension points (plugin
// API v1), applied when it is turned on and undone when it is turned off, and its handler,
// called for the dashboard (as root, through the root helper and its job; nothing here
// runs a plugin's code as root).
//
//	commands     Each name in [commands] names (tg-*) is a program in the plugin's bin/. It
//	             is linked as /opt/tinyguy/bin/<name> -> /opt/tinyguy/plugins/<id>/current/bin/<name>,
//	             so it runs as whoever runs it. /opt/tinyguy/bin is at the end of people's
//	             PATH only (install.sh: /etc/profile.d, the terminals), never on root's,
//	             sudo's or the machine account's, so a plugin command can't stand in for a
//	             program root runs. A name is linked only when nothing is there yet or the
//	             link is this plugin's own; a name another plugin links, or a program of that
//	             name anywhere on root's PATH (plugins.RootPath), refuses the whole step. The
//	             daily check looks again (Blocked): a name that has since appeared on root's
//	             PATH is unlinked. Undone: exactly the links whose target is this plugin's,
//	             nothing else.
//	agent_files  A skill or a slash command, for each turned-on coding agent, written in each
//	             person's home folder, as the person ("agents.u_sync_marked" through
//	             person.RunAs). Where each agent keeps them is agents.PluginFiles; the plugin
//	             gives a body (a template) and core writes the agent's own form around it,
//	             with a marker line (MarkLines: the whole line is compared, not a part of
//	             it). Undone: the files with a marker line, at the paths recorded for the
//	             plugin (plugins.json "agent_paths").
//	panels       Nothing to apply: the dashboard serves panel/ of a plugin that is on.
//	handle       CallHandler: the plugin's handle program, as the person who asks, in a
//	             transient scope in their user slice (memory, tasks and time limited) on a
//	             machine.
//
// Template variables in a body: {{agents}} (the turned-on agents' ids, comma-separated),
// {{person}} (the person's login), {{args}} (where the agent puts a command's arguments),
// {{settings.<key>}} (a setting's value). Any other {{...}} refuses the plugin.
//
// Owner: the "plugins" unit (PORT.md).

package pluginapply

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

const (
	MaxAnswer      = 256 * 1024 // bytes of a handler's answer
	MaxRequest     = 16 * 1024  // bytes of what a panel sends
	HandlerTimeout = 20 * time.Second
)

// SystemDirs are the folders of root's PATH.
var SystemDirs = plugins.RootPath

// ScopeLimits are the handler's scope's limits.
var ScopeLimits = []string{"MemoryMax=512M", "TasksMax=64", "RuntimeMaxSec=25"}

// LegacyMarks are the marker lines core's own messaging wrote before it was a plugin: the
// messaging plugin's files take their place.
var LegacyMarks = map[string][]string{"messaging": {
	"<!-- tinyguy:messaging: written by Tiny Guy while messaging between agents is on; " +
		"it is removed when messaging is turned off. -->",
	"# tinyguy:messaging: written by Tiny Guy while messaging between agents is on; " +
		"it is removed when messaging is turned off."}}

// varRE is a template variable; its spaces are Python's \s (Unicode whitespace).
var varRE = regexp.MustCompile(`\{\{[\t\n\v\f\r \x{1c}-\x{1f}\x{85}\p{Zs}\x{2028}\x{2029}]*([A-Za-z0-9_.-]*)[\t\n\v\f\r \x{1c}-\x{1f}\x{85}\p{Zs}\x{2028}\x{2029}]*\}\}`)

// Mark is the marker in every file written for plugin pid.
func Mark(pid string) string { return "tinyguy:" + pid }

// Note is the marker's sentence.
func Note(pid string) string {
	return Mark(pid) + ": written by Tiny Guy while the " + pid + " plugin is on; it is removed when the plugin is turned off."
}

// MarkLines are the exact lines that make a file in a home folder this plugin's: the
// Markdown form, and the # form of the TOML command files earlier releases wrote under
// ~/.gemini/commands, so those are still recognized and removed.
func MarkLines(pid string) []string {
	return append([]string{"<!-- " + Note(pid) + " -->", "# " + Note(pid)}, LegacyMarks[pid]...)
}

// ------------------------------------------------------------------ commands

// LinkTarget is where a command's link points.
func LinkTarget(pid, name, root string) string {
	d, _ := plugins.PluginDir(pid, "current", root)
	return filepath.Join(d, "bin", name)
}

func lexists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// CheckCommands refuses (a PluginError) when one of m's command names is taken: by
// another plugin (others: {name: plugin id}), by a file or someone else's link in
// /opt/tinyguy/bin, or by a program anywhere on root's PATH (systemDirs; nil = SystemDirs).
func CheckCommands(m *plugins.Manifest, others map[string]string, binDir, root string, systemDirs []string) error {
	if binDir == "" {
		binDir = plugins.Bin
	}
	if systemDirs == nil {
		systemDirs = SystemDirs
	}
	for _, name := range m.Commands {
		if !plugins.CommandNameOK(name) {
			return plugins.Errorf("%s isn't a plugin command's name (tg-*)", name)
		}
		if o, ok := others[name]; ok && o != m.ID {
			return plugins.Errorf("the command %s belongs to the plugin %s", name, o)
		}
		p := filepath.Join(binDir, name)
		if lexists(p) {
			t, err := os.Readlink(p)
			if err != nil || t != LinkTarget(m.ID, name, root) {
				return plugins.Errorf("%s is already there; the command %s can't be added", p, name)
			}
		}
		if onPath := BlockedCommands([]string{name}, systemDirs); onPath[name] != "" {
			return plugins.Errorf("%s is a program on root's PATH (%s); a plugin can't use that name", name, onPath[name])
		}
	}
	return nil
}

// BlockedCommands is {name: the program's path} for each name that is a program in a
// folder of root's PATH (systemDirs).
func BlockedCommands(names, systemDirs []string) map[string]string {
	out := map[string]string{}
	for _, name := range names {
		for _, d := range systemDirs {
			if p := filepath.Join(d, name); lexists(p) {
				out[name] = p
				break
			}
		}
	}
	return out
}

// Blocked is BlockedCommands on root's PATH: what the daily check looks at (a variable:
// tests replace it).
var Blocked = func(names []string) map[string]string { return BlockedCommands(names, SystemDirs) }

// LinkCommands links each of m's commands into /opt/tinyguy/bin (after CheckCommands); it
// returns the names.
func LinkCommands(m *plugins.Manifest, others map[string]string, binDir, root string) ([]string, error) {
	if binDir == "" {
		binDir = plugins.Bin
	}
	if err := CheckCommands(m, others, binDir, root, nil); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.Chmod(binDir, 0o755); err != nil {
		return nil, err
	}
	for _, name := range m.Commands {
		target := LinkTarget(m.ID, name, root)
		p := filepath.Join(binDir, name)
		if t, err := os.Readlink(p); err == nil && t == target {
			continue
		}
		tmp := filepath.Join(binDir, ".tinyguy-"+name+"-"+tokenHex(4))
		if err := os.Symlink(target, tmp); err != nil {
			return nil, err
		}
		if err := os.Rename(tmp, p); err != nil {
			os.Remove(tmp)
			return nil, err
		}
	}
	return append([]string{}, m.Commands...), nil
}

// UnlinkCommands removes /opt/tinyguy/bin/<name> for each name whose link is this plugin's;
// it returns those removed.
func UnlinkCommands(pid string, names []string, binDir, root string) []string {
	if binDir == "" {
		binDir = plugins.Bin
	}
	out := []string{}
	for _, name := range names {
		if strings.Contains(name, "/") || name == "" || name == "." || name == ".." {
			continue
		}
		p := filepath.Join(binDir, name)
		if t, err := os.Readlink(p); err == nil && t == LinkTarget(pid, name, root) {
			if os.Remove(p) == nil {
				out = append(out, name)
			}
		}
	}
	return out
}

// ------------------------------------------------------------------ agent files

// pluginAgents are the agents with plugin files, in the agents' order.
func pluginAgents() []string {
	var out []string
	for _, a := range agents.Order {
		if _, ok := agents.PluginFiles[a]; ok {
			out = append(out, a)
		}
	}
	return out
}

// AgentPaths is every path (under ~) the plugin's agent files may take, for every agent.
func AgentPaths(m *plugins.Manifest) []string {
	set := map[string]bool{}
	for _, a := range pluginAgents() {
		for _, f := range m.AgentFiles {
			set[agents.PluginFilePath(a, f.Kind, f.Name)] = true
		}
	}
	return sortedSet(set)
}

// OwnDirs are the folders made for the plugin's files (a skill's, Grok Build's and
// Antigravity CLI's command's): removed when left empty.
func OwnDirs(m *plugins.Manifest) []string {
	set := map[string]bool{}
	for _, f := range m.AgentFiles {
		set[f.Name] = true
	}
	return sortedSet(set)
}

func sortedSet(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Fill is template with each {{name}} replaced by values[name]; a PluginError for an
// unknown name.
func Fill(template string, values map[string]string) (string, error) {
	var bad error
	out := varRE.ReplaceAllStringFunc(template, func(s string) string {
		name := varRE.FindStringSubmatch(s)[1]
		v, ok := values[name]
		if !ok {
			if bad == nil {
				bad = plugins.Errorf("unknown template variable {{%s}}", name)
			}
			return s
		}
		return v
	})
	if bad != nil {
		return "", bad
	}
	return out, nil
}

// q is a YAML double-quoted string: JSON's escapes, characters outside ASCII as they are.
func q(text string) string {
	return strings.ReplaceAll(pyjson.Quote(text, false), "\x7f", `\u007f`)
}

// ArgsText is {{args}} for Antigravity CLI.
const ArgsText = "the text typed after the command"

// RenderFile is one agent's file for f: Markdown with the agent's front matter, the
// marker, and the body with the variables filled in. {{args}} is $ARGUMENTS, except for
// Antigravity CLI, whose skills (its commands) document no placeholder for the text typed
// after them.
func RenderFile(pid, agent string, f plugins.AgentFile, body string, values map[string]string) (string, error) {
	vals := map[string]string{}
	for k, v := range values {
		vals[k] = v
	}
	vals["args"] = "$ARGUMENTS"
	if agent == "agy" {
		vals["args"] = ArgsText
	}
	text, err := Fill(body, vals)
	if err != nil {
		return "", err
	}
	var front []string
	if f.Kind == "skill" || agent == "grok" || agent == "agy" {
		front = append(front, "name: "+f.Name)
	}
	front = append(front, "description: "+q(f.Description))
	if f.Kind == "command" {
		if f.ArgumentHint != "" {
			front = append(front, "argument-hint: "+q(f.ArgumentHint))
		}
		if agent == "claude" && len(f.AllowedCommands) > 0 {
			tools := make([]string, len(f.AllowedCommands))
			for i, c := range f.AllowedCommands {
				tools[i] = "Bash(" + c + ":*)"
			}
			front = append(front, "allowed-tools: "+strings.Join(tools, ", "))
		}
		if agent == "grok" {
			front = append(front, "user-invocable: true", "disable-model-invocation: true")
		}
	}
	return "---\n" + strings.Join(front, "\n") + "\n---\n<!-- " + Note(pid) + " -->\n\n" + text, nil
}

// TemplateValues are the variables a body may use (each value printable, on one line).
func TemplateValues(agentIDs []string, login string, settings map[string]any) map[string]string {
	clean := func(v any) string {
		var s string
		if b, ok := v.(bool); ok {
			s = "false"
			if b {
				s = "true"
			}
		} else {
			s = pystr.Str(v)
		}
		var b strings.Builder
		for _, r := range s {
			if pystr.IsPrintable(r) {
				b.WriteRune(r)
			} else {
				b.WriteByte(' ')
			}
		}
		return pystr.Head(strings.Join(pystr.Split(b.String()), " "), 200)
	}
	out := map[string]string{"agents": strings.Join(agentIDs, ", "), "person": clean(login)}
	for k, v := range settings {
		out["settings."+k] = clean(v)
	}
	return out
}

// RenderFiles is {path under ~: text}: m's agent files for each of these turned-on agents.
func RenderFiles(m *plugins.Manifest, pdir string, agentIDs []string, login string, settings map[string]any) (map[string]string, error) {
	values := TemplateValues(agentIDs, login, settings)
	out := map[string]string{}
	for _, f := range m.AgentFiles {
		b, err := os.ReadFile(filepath.Join(pdir, f.Body))
		if err != nil {
			return nil, err
		}
		body := strings.ToValidUTF8(string(b), "�")
		for _, a := range agentIDs {
			if _, ok := agents.PluginFiles[a]; ok {
				text, err := RenderFile(m.ID, a, f, body, values)
				if err != nil {
					return nil, err
				}
				out[agents.PluginFilePath(a, f.Kind, f.Name)] = text
			}
		}
	}
	return out, nil
}

// CheckTemplates renders every agent's files once with sample values: an unknown variable
// refuses the plugin before it is used.
func CheckTemplates(m *plugins.Manifest, pdir string) error {
	_, err := RenderFiles(m, pdir, pluginAgents(), "person@example.com", plugins.EffectiveSettings(m, nil))
	return err
}

// TurnedOnIDs is the turned-on agents' ids, Claude Code first.
func TurnedOnIDs(c *config.Config) []string {
	var out []string
	for _, a := range agents.TurnedOn(c) {
		out = append(out, a.ID)
	}
	return out
}

// Plan is one plugin's files for one person.
type Plan struct {
	ID         string
	Want       map[string]string // path under ~: text
	Candidates []string          // the paths it may have written
	Dirs       []string          // folders removed when left empty
}

// PersonPlan is, for one person, each plugin that is on (its files) or has files recorded
// while off (none wanted: they are removed); with only, for that plugin alone.
func PersonPlan(c *config.Config, st plugins.StateFile, login, root, only string) ([]Plan, error) {
	ids := TurnedOnIDs(c)
	on := plugins.OnPlugins(c, st)
	set := map[string]bool{}
	for _, p := range on {
		set[p] = true
	}
	for p := range st["agent_paths"] {
		set[p] = true
	}
	var out []Plan
	for _, pid := range sortedSet(set) {
		if only != "" && pid != only {
			continue
		}
		recorded := st.Strings("agent_paths", pid)
		want, dirs := map[string]string{}, []string{}
		if contains(on, pid) {
			ver := plugins.Str(st.Installed(pid)["version"])
			m, err := plugins.InstalledManifest(pid, ver, root)
			if err != nil {
				return nil, err
			}
			pdir, err := plugins.PluginDir(pid, ver, root)
			if err != nil {
				return nil, err
			}
			saved := plugins.AsMap(st["settings"][pid])
			if want, err = RenderFiles(m, pdir, ids, login, plugins.EffectiveSettings(m, saved)); err != nil {
				return nil, err
			}
			dirs = OwnDirs(m)
			rs := map[string]bool{}
			for _, p := range append(recorded, AgentPaths(m)...) {
				rs[p] = true
			}
			recorded = sortedSet(rs)
		}
		ds := map[string]bool{}
		for _, d := range dirs {
			ds[d] = true
		}
		for _, p := range recorded {
			if strings.HasSuffix(p, "SKILL.md") {
				ds[filepath.Base(filepath.Dir(p))] = true
			}
		}
		out = append(out, Plan{pid, want, recorded, sortedSet(ds)})
	}
	return out, nil
}

func contains(xs []string, x string) bool {
	for _, e := range xs {
		if e == x {
			return true
		}
	}
	return false
}

// SyncResult is agents.u_sync_marked's answer.
type SyncResult struct {
	Written []string `json:"written"`
	Removed []string `json:"removed"`
	Kept    []string `json:"kept"`
}

// SyncPerson writes and removes one person's plugin files (of every plugin, or only), as
// them (person.RunAs). It returns a line per plugin.
func SyncPerson(unix, home, login string, c *config.Config, st plugins.StateFile, root, only string) ([]string, error) {
	plans, err := PersonPlan(c, st, login, root, only)
	if err != nil {
		return nil, err
	}
	lines := []string{}
	for _, p := range plans {
		if len(p.Want) == 0 && len(p.Candidates) == 0 {
			continue
		}
		res, err := person.Call[SyncResult](unix, "agents.u_sync_marked", 30*time.Second, home, p.Want, p.Candidates,
			MarkLines(p.ID), p.Dirs)
		if err != nil {
			return lines, err
		}
		var parts []string
		for _, k := range []struct {
			said  string
			files []string
		}{{"wrote", res.Written}, {"removed", res.Removed}, {"left their own", res.Kept}} {
			if len(k.files) > 0 {
				fs := make([]string, len(k.files))
				for i, f := range k.files {
					fs[i] = "~/" + f
				}
				parts = append(parts, k.said+" "+strings.Join(fs, ", "))
			}
		}
		line := "up to date"
		if len(parts) > 0 {
			line = strings.Join(parts, "; ")
		}
		lines = append(lines, p.ID+" files: "+line)
	}
	return lines, nil
}
