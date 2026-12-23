// Package config loads and validates this machine's config file, and the catalog
// (lib/tinyguy/config.py).
//
// Every Tiny Guy is multi-user: people sign in with their Tailscale login and work in
// their own Linux account; the machine account (admin_account, "tinyguy") runs the
// dashboard. The catalog is the repositories anyone on the machine can add to their own
// list (admins keep it: Settings → Catalog); each person's list (internal/lists) holds
// their copies (~/projects/<name> in their account), each with its own agent terminal and
// dev site. Everything that names a path or a session goes through here, so the
// validation rules live in one place.
//
// Which file: /etc/tinyguy/config.toml, this machine's own config (outside the
// repository, so every machine runs the same code); a new machine starts from
// config/TEMPLATE.toml.example. $TINYGUY_CONFIG (a path) is used first, for tests and
// checks. Machines set up before that file existed name a file in the repository's
// config/ folder in /etc/tinyguy/machine ("<name>" means config/<name>.toml), or use
// config/projects.toml; install.sh copies that file to /etc/tinyguy/config.toml on the
// next upgrade.
//
// The catalog: /etc/tinyguy/catalog.d/<owner>__<name>.toml, one file per repository, and
// /etc/tinyguy/catalog-groups.d/<name>.toml, one per group of repositories; the account
// helper writes them. Earlier releases kept one shared list instead: [[project]] and
// [[workspace]] in config.toml, /etc/tinyguy/projects.d and /etc/tinyguy/groups.d.
// LoadLegacy reads that list; migration 0003 (`tinyguy lists import-legacy`) copies it
// into the catalog and each person's list. [[project]] and [[workspace]] in config.toml
// are still accepted, read as catalog entries, until install.sh's last step removes them
// (MigrateCatalog).
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
)

// Error is ConfigError: a config that can't be read or breaks a rule; the message says why.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

// Errorf makes a config Error.
func Errorf(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...)} }

// IsError reports whether err is (or wraps) a config Error.
func IsError(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// The paths, read from the environment once at start (as the Python reads them at
// import). Tests set them directly.
var (
	// RepoRoot is the Tiny Guy checkout this binary belongs to (see FindRepoRoot).
	RepoRoot = FindRepoRoot()
	// ConfigDir is the repository's config/ folder.
	ConfigDir = filepath.Join(RepoRoot, "config")
	// DefaultConfig: machines set up before /etc/tinyguy/config.toml existed, with no
	// /etc/tinyguy/machine.
	DefaultConfig  = filepath.Join(ConfigDir, "projects.toml")
	TemplateConfig = filepath.Join(ConfigDir, "TEMPLATE.toml.example")
	MachineFile    = env("TINYGUY_MACHINE_FILE", "/etc/tinyguy/machine")
	// MachineConfig is this machine's own config, outside the repository.
	MachineConfig = env("TINYGUY_MACHINE_CONFIG", "/etc/tinyguy/config.toml")
	// Earlier releases' shared list, read only by LoadLegacy: the projects added on the
	// dashboard (one TOML file each, the keys of a [[project]]) and the groups made there.
	ProjectsD = env("TINYGUY_PROJECTS_D", "/etc/tinyguy/projects.d")
	GroupsD   = env("TINYGUY_GROUPS_D", "/etc/tinyguy/groups.d")
	// The catalog (the account helper writes it): one file per repository, one per group.
	CatalogD       = env("TINYGUY_CATALOG_D", "/etc/tinyguy/catalog.d")
	CatalogGroupsD = env("TINYGUY_CATALOG_GROUPS_D", "/etc/tinyguy/catalog-groups.d")
	// ChatSpool is where the dashboard keeps an uploaded chat history until the account
	// helper has imported it (the dashboard's StateDirectory).
	ChatSpool = env("TINYGUY_CHAT_IMPORT", "/var/lib/tinyguy/chat-import")
	// ProjectsDir is this account's ~/projects (each person's copies are in their own home).
	ProjectsDir = env("TINYGUY_PROJECTS", filepath.Join(homeDir(), "projects"))
)

func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "/"
	}
	return h
}

// FindRepoRoot is the checkout: $TINYGUY_REPO; else, for the installed binary
// (<checkout>/bin/tinyguy), the folder above bin; else (go test, go run) the nearest
// folder above the working directory that has this module's go.mod.
func FindRepoRoot() string {
	if v := os.Getenv("TINYGUY_REPO"); v != "" {
		return v
	}
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		dir := filepath.Dir(exe)
		if filepath.Base(dir) == "bin" && isCheckout(filepath.Dir(dir)) {
			return filepath.Dir(dir)
		}
	}
	if wd, err := os.Getwd(); err == nil {
		for d := wd; ; d = filepath.Dir(d) {
			if isCheckout(d) {
				return d
			}
			if filepath.Dir(d) == d {
				break
			}
		}
	}
	return "/opt/tinyguy/core"
}

func isCheckout(d string) bool {
	b, err := os.ReadFile(filepath.Join(d, "go.mod"))
	return err == nil && strings.Contains(string(b), "module github.com/treehousetim/tinyguy\n")
}

var sessionUnsafe = regexp.MustCompile(`[.:]`)

// TmuxSession is the agent terminal's tmux session for a copy or group name (tmux treats
// '.' and ':' specially in target names).
func TmuxSession(name string) string { return "claude-" + sessionUnsafe.ReplaceAllString(name, "_") }

// Project is a copy: a repository on a person's list under a name (~/projects/<name> in
// their account). LoadLegacy gives earlier releases' shared-list entries in the same shape.
type Project struct {
	Name    string
	Repo    string
	Label   string
	AddedBy string // the shared list (LoadLegacy): the Tailscale login that added it
	Branch  string // where a new copy starts ("" = default branch); switch freely after
	Source  string // the shared list (LoadLegacy): config file or projects.d/<name>.toml
	Origin  string // on a person's list: catalog, github, list, given:<login> or migrated
	Added   int64  // on a person's list: when it was added (Unix time)
	// RemovedAt: on a person's list, when its person removed it (Remove my copy); cleanup
	// deletes it once the grace period has passed (internal/cleanup).
	RemovedAt int64
	// RCName: on a person's list, the last part of its Remote Control session's name ("" =
	// the checked-out branch; internal/remotecontrol).
	RCName string
	// RCFull: on a person's list, the whole of its Remote Control session's name ("" = made
	// from the parts); it replaces the machine prefix, the repository prefix and RCName.
	RCFull string
	// Note: on a person's list, their own short line about what the copy is for ("" = none).
	Note string
}

// Path is this account's copy (each person's is in their own home).
func (p Project) Path() string { return filepath.Join(ProjectsDir, p.Name) }

// GitHub is the repository's address.
func (p Project) GitHub() string { return "https://github.com/" + p.Repo }

// TmuxSession is the copy's agent terminal.
func (p Project) TmuxSession() string { return TmuxSession(p.Name) }

// Workspace is several projects worked on together by one agent terminal (a group).
//
// The session runs in ~/projects/<name> (a plain folder, not a clone) with the member
// copies moved inside it (each ~/projects/<copy> left as a link) and added as extra
// working directories. The members keep their own git history, sites and releases; they
// just don't get an agent terminal of their own.
type Workspace struct {
	Name     string
	Label    string
	Members  []Project
	Source   string   // the shared list (LoadLegacy): the config file, or groups.d/<name>.toml
	AddedBy  string   // the shared list (LoadLegacy): the Tailscale login that made it
	Formerly []string // earlier names (the folder is renamed on the person's next sync)
	Catalog  string   // the catalog group it came from ("" = none): its hand-written files
	RCName   string   // its Remote Control session's name after the machine prefix ("" = the label)
	RCFull   string   // its Remote Control session's whole name ("" = made from the parts)
}

// Path is the group's folder in this account's ~/projects.
func (w Workspace) Path() string { return filepath.Join(ProjectsDir, w.Name) }

// TmuxSession is the group's agent terminal.
func (w Workspace) TmuxSession() string { return TmuxSession(w.Name) }

// Equal compares two groups field by field (a Python dataclass ==; nil and empty lists
// are the same).
func (w Workspace) Equal(o Workspace) bool {
	if w.Name != o.Name || w.Label != o.Label || w.Source != o.Source || w.AddedBy != o.AddedBy ||
		w.Catalog != o.Catalog || w.RCName != o.RCName || w.RCFull != o.RCFull || len(w.Members) != len(o.Members) || len(w.Formerly) != len(o.Formerly) {
		return false
	}
	for i := range w.Members {
		if w.Members[i] != o.Members[i] {
			return false
		}
	}
	for i := range w.Formerly {
		if w.Formerly[i] != o.Formerly[i] {
			return false
		}
	}
	return true
}

// CatalogEntry is a repository in the catalog: anyone may add a copy of it to their list.
// Branch is where a copy added from the catalog starts ("" = the repository's default
// branch). A removed entry (RemovedAt set: its file stays, as a tombstone) can't be added
// from the catalog; copies people have keep working.
type CatalogEntry struct {
	Repo      string
	Label     string
	Branch    string
	AddedBy   string
	Source    string // catalog.d/<file>, or the config file ([[project]]: read-only)
	RemovedAt int64
	RemovedBy string
	Added     int64
}

// Removed reports whether the entry is a tombstone.
func (e CatalogEntry) Removed() bool { return e.RemovedAt != 0 }

// ReadOnly: from config.toml's [[project]]; the dashboard doesn't change it.
func (e CatalogEntry) ReadOnly() bool { return !strings.HasPrefix(e.Source, "catalog.d/") }

// CatalogGroup is several catalog repositories worked on together: where a person's group
// starts.
type CatalogGroup struct {
	Name    string
	Label   string
	Repos   []string
	AddedBy string
	Source  string // catalog-groups.d/<file>, or the config file ([[workspace]])
}

// DNSConfig is the [dns] table: who serves the domain's DNS (internal/dnsprovider).
// CaddyModule and CaddyDNS name any other Caddy DNS module; its records are then created
// by hand (provider "manual").
type DNSConfig struct {
	Provider    string
	CaddyModule string
	CaddyDNS    string
}

// AgentsConfig is the [agents] table: which coding agents are turned on (Claude Code by
// default, the others not; none is required), whether the daily check installs their
// newer releases (AutoUpdate), and the version an admin chose for each (<agent>_version,
// "" = none chosen: the version pinned in internal/agents; Claude Code updates itself).
type AgentsConfig struct {
	Claude       bool
	Codex        bool
	Grok         bool
	Agy          bool
	AutoUpdate   bool
	NoGuide      bool // guide = false: no page about this machine for the agents (agents.Guide)
	CodexVersion string
	GrokVersion  string
	AgyVersion   string
	// Legacy: the old keys the table still has (LegacyAgentKeys, `gemini` read as agy):
	// install.sh renames them at the end of an upgrade (MigrateAgents). Not part of the
	// settings, and not compared by Equal.
	Legacy []string
}

// DefaultAgents is a config without [agents].
func DefaultAgents() AgentsConfig { return AgentsConfig{Claude: true} }

// Equal compares the settings (Legacy left out, as the Python's compare=False).
func (a AgentsConfig) Equal(o AgentsConfig) bool {
	a.Legacy, o.Legacy = nil, nil
	return reflect.DeepEqual(a, o)
}

// Switch returns the on/off key's value (claude, codex, grok, agy, auto_update, guide).
func (a AgentsConfig) Switch(key string) bool {
	switch key {
	case "claude":
		return a.Claude
	case "codex":
		return a.Codex
	case "grok":
		return a.Grok
	case "agy":
		return a.Agy
	case "auto_update":
		return a.AutoUpdate
	case "guide":
		return !a.NoGuide
	}
	return false
}

// SetSwitch sets an on/off key; false for a key that isn't one.
func (a *AgentsConfig) SetSwitch(key string, v bool) bool {
	switch key {
	case "claude":
		a.Claude = v
	case "codex":
		a.Codex = v
	case "grok":
		a.Grok = v
	case "agy":
		a.Agy = v
	case "auto_update":
		a.AutoUpdate = v
	case "guide":
		a.NoGuide = !v
	default:
		return false
	}
	return true
}

// On reports whether this agent is turned on.
func (a AgentsConfig) On(agentID string) bool {
	for _, s := range AgentSwitches {
		if s == agentID {
			return a.Switch(agentID)
		}
	}
	return false
}

// Version is the version an admin chose for this agent on this machine ("" when none).
func (a AgentsConfig) Version(agentID string) string {
	switch agentID {
	case "codex":
		return a.CodexVersion
	case "grok":
		return a.GrokVersion
	case "agy":
		return a.AgyVersion
	}
	return ""
}

// SetVersion sets <agent>_version; false for an agent without one.
func (a *AgentsConfig) SetVersion(agentID, v string) bool {
	switch agentID {
	case "codex":
		a.CodexVersion = v
	case "grok":
		a.GrokVersion = v
	case "agy":
		a.AgyVersion = v
	default:
		return false
	}
	return true
}

// AsDict is the switches (what the Agents tab's Save sends), in AgentsOrder.
func (a AgentsConfig) AsDict() map[string]bool {
	out := map[string]bool{}
	for _, k := range AgentsOrder {
		out[k] = a.Switch(k)
	}
	return out
}

// Versions is the chosen versions, by key (codex_version ...), "" where none is chosen.
func (a AgentsConfig) Versions() map[string]string {
	out := map[string]string{}
	for _, id := range AgentIDs {
		out[id+"_version"] = a.Version(id)
	}
	return out
}

// BuiltinPluginSource is the plugin source everyone starts with: one plugin per directory
// (internal/plugins).
const BuiltinPluginSource = "https://github.com/treehousetim/tinyguy-plugins"

// PluginsConfig is the [plugins] table: the git repositories plugins are installed from
// (Sources, in order; default: the built-in one) and the plugins turned on for the whole
// machine (On). An id in On takes effect only for an installed plugin; the root helper
// writes it once the plugin's extension points are applied (internal/pluginjob).
type PluginsConfig struct {
	Sources []string
	On      []string
}

// DefaultPlugins is a config without [plugins].
func DefaultPlugins() PluginsConfig {
	return PluginsConfig{Sources: []string{BuiltinPluginSource}, On: []string{}}
}

// RebootConfig is the [reboot] table: whether the machine restarts by itself when a newer
// kernel is installed (Auto, default true), on which day (Day: "any", or "mon" ... "sun";
// default "any") and at what time (Time: "HH:MM", 24-hour, the machine's own time zone;
// default "04:00"). A machine without the table uses these defaults; only the Settings
// page's Machine tab writes it (the root helper's reboot_settings), never an upgrade, so a
// release that doesn't know the table never meets it during an upgrade.
type RebootConfig struct {
	Auto bool
	Day  string
	Time string
}

// DefaultReboot is a config without [reboot].
func DefaultReboot() RebootConfig { return RebootConfig{Auto: true, Day: "any", Time: "04:00"} }

// RemoteControlConfig is the [remote_control] table: Prefix, the first part of every Remote
// Control session's name on this machine ("" = the default, remotecontrol.DefaultPrefix:
// the part of the dashboard's address that tells this machine apart, such as "example" for
// tinyguy.example.com). Only the Settings page's Machine tab writes it (the root helper's
// rc_prefix).
type RemoteControlConfig struct {
	Prefix string
}

// Upgrade is the [upgrade] table: channel ("release" or "main") and auto.
type Upgrade struct {
	Channel string
	Auto    bool
}

// Config is this machine's config and the catalog.
type Config struct {
	Domain string
	// The catalog (catalog.d, then config.toml's [[project]] not already there) and its
	// groups (catalog-groups.d, [[workspace]]). Removed entries are in it too (tombstones).
	Catalog       []CatalogEntry
	CatalogGroups []CatalogGroup
	// DashboardHost is the dashboard's HTTPS name. Default tinyguy.<domain>, inside the dev
	// sites' wildcard; a machine whose sites live one level down (domain =
	// "tinyguy.example.com") sets it to that name itself, which then gets its own site
	// block (render.DashboardCaddy).
	DashboardHost string
	// AdminAccount is the machine account (internal/users): it runs the dashboard and the
	// edge web server's routes, and admins get a shell as it ("Admin terminal"). Who gets
	// in is the user list; each person works in their own account.
	AdminAccount string
	// MailDomain (internal/mail): the domain alerts and invitations are sent from, through
	// Resend. Empty: this machine sends no mail.
	MailDomain string
	// DNS: certificates' DNS challenge and `dev dns` / `dev mail setup` records.
	DNS DNSConfig
	// Agents: [agents], the coding agents besides Claude Code (internal/agents).
	Agents AgentsConfig
	// Plugins: [plugins], where plugins come from, and which are turned on.
	Plugins PluginsConfig
	// Reboot: [reboot], when the machine restarts by itself into a newer kernel.
	Reboot RebootConfig
	// RemoteControl: [remote_control], how Remote Control sessions are named
	// (internal/remotecontrol).
	RemoteControl RemoteControlConfig
	// Limits: [limits], the memory each person's processes may use (internal/helper/system).
	Limits LimitsConfig
	// Upgrade: [upgrade] (the Python reads it with parse_upgrade where it needs it).
	Upgrade Upgrade
}

// DashboardFQDN is the dashboard's name.
func (c *Config) DashboardFQDN() string {
	if c.DashboardHost != "" {
		return c.DashboardHost
	}
	return "tinyguy." + c.Domain
}

// DashboardInWildcard is true when *.<domain> already covers the dashboard's name.
func (c *Config) DashboardInWildcard() bool {
	head, rest, _ := strings.Cut(c.DashboardFQDN(), ".")
	return rest == c.Domain && HostRE.MatchString(head)
}

// CatalogEntryFor is the catalog's entry for repo (compared without regard to case), or
// nil. A removed one only with includeRemoved (admin views).
func (c *Config) CatalogEntryFor(repo string, includeRemoved bool) *CatalogEntry {
	for i := range c.Catalog {
		e := &c.Catalog[i]
		if strings.EqualFold(e.Repo, repo) && (includeRemoved || !e.Removed()) {
			return e
		}
	}
	return nil
}

// CatalogRepos is the catalog's repositories that aren't removed, in catalog order.
func (c *Config) CatalogRepos() []string {
	out := []string{}
	for _, e := range c.Catalog {
		if !e.Removed() {
			out = append(out, e.Repo)
		}
	}
	return out
}

// CatalogGroupFor is the catalog group called name, or nil.
func (c *Config) CatalogGroupFor(name string) *CatalogGroup {
	for i := range c.CatalogGroups {
		if c.CatalogGroups[i].Name == name {
			return &c.CatalogGroups[i]
		}
	}
	return nil
}
