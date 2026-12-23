package config

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/dnsprovider"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

func str(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func get(m map[string]any, k string, def any) any {
	if v, ok := m[k]; ok {
		return v
	}
	return def
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func unknownKeys(m map[string]any, known []string) []string {
	var out []string
	for _, k := range sortedKeys(m) {
		if !contains(known, k) {
			out = append(out, k)
		}
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func sortedCopy(xs []string) []string {
	out := append([]string(nil), xs...)
	sort.Strings(out)
	return out
}

// DNSKeys are [dns]'s keys.
var DNSKeys = []string{"provider", "caddy_module", "caddy_dns"}

// ParseDNS reads [dns] (nil: no table).
func ParseDNS(raw any) (DNSConfig, error) {
	if raw == nil {
		return DNSConfig{Provider: dnsprovider.DefaultProvider}, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return DNSConfig{}, Errorf("dns must be a table: [dns]")
	}
	if unknown := unknownKeys(m, DNSKeys); len(unknown) > 0 {
		return DNSConfig{}, Errorf("[dns]: unknown key(s) %s (known: %s)", strings.Join(unknown, ", "),
			strings.Join(sortedCopy(DNSKeys), ", "))
	}
	module, mok := str(get(m, "caddy_module", ""))
	line, lok := str(get(m, "caddy_dns", ""))
	if !mok || !lok {
		return DNSConfig{}, Errorf("[dns]: caddy_module and caddy_dns must be strings")
	}
	line = pystr.Strip(line)
	custom := module != "" || line != ""
	def := dnsprovider.DefaultProvider
	if custom {
		def = dnsprovider.Manual
	}
	pv := get(m, "provider", def)
	provider, _ := str(pv)
	if _, isStr := pv.(string); !isStr || !dnsprovider.KnownName(provider) {
		return DNSConfig{}, Errorf("[dns]: provider must be one of %s", strings.Join(dnsprovider.Names, ", "))
	}
	if custom {
		if provider != dnsprovider.Manual {
			return DNSConfig{}, Errorf(`[dns]: caddy_module and caddy_dns go with provider = "manual" (or no provider), not %s`,
				pystr.Repr(provider))
		}
		if module == "" || line == "" {
			return DNSConfig{}, Errorf("[dns]: caddy_module and caddy_dns go together")
		}
		if !dnsprovider.ModuleRE.MatchString(module) {
			return DNSConfig{}, Errorf("[dns]: caddy_module %s isn't a Go module path such as github.com/caddy-dns/porkbun",
				pystr.Repr(module))
		}
		if why := dnsprovider.CheckCaddyDNS(line); why != "" {
			return DNSConfig{}, Errorf("[dns]: %s", why)
		}
	} else if provider == dnsprovider.Manual {
		return DNSConfig{}, Errorf(`[dns]: provider = "manual" needs caddy_module and caddy_dns ` +
			"(the certificate still comes through a Caddy DNS module)")
	}
	return DNSConfig{provider, module, line}, nil
}

var (
	// AgentIDs are the agents with a chosen version (<id>_version).
	AgentIDs = []string{"codex", "grok", "agy"}
	// AgentSwitches are every agent's on/off key.
	AgentSwitches = []string{"claude", "codex", "grok", "agy"}
	// AgentsOrder is the [agents] switches in the order they are written.
	AgentsOrder       = []string{"claude", "codex", "grok", "agy", "auto_update", "guide"}
	AgentsVersionKeys = []string{"codex_version", "grok_version", "agy_version"}
	// AgentsRetired: read only by migration 0001 (agent messaging is a plugin): accepted
	// here and ignored, so the release that moves it loads a config the migration hasn't
	// rewritten yet.
	AgentsRetired = []string{"messaging"}
	// LegacyAgentKeys are earlier releases' names, read until install.sh renames them
	// (MigrateAgents), the last step of an upgrade: `gemini = true` is agy turned on;
	// `gemini_version` (a Gemini CLI version) is ignored. The config keeps them through the
	// upgrade so that a release it rolls back to, which knows only these names, still loads
	// it.
	LegacyAgentKeys = []string{"gemini", "gemini_version"}
)

func agentsKeys() []string {
	out := append([]string{}, AgentsOrder...)
	out = append(out, AgentsVersionKeys...)
	out = append(out, AgentsRetired...)
	return append(out, LegacyAgentKeys...)
}

// ParseAgents reads [agents]: claude (default true), codex, grok, agy and auto_update
// (default false), each true or false; codex_version, grok_version and agy_version, each a
// version such as "1.5.25" (the Agents tab's Update writes them). `messaging`
// (AgentsRetired) is accepted and ignored. `gemini` (LegacyAgentKeys) is read as agy, and
// `gemini_version` is ignored, until install.sh renames them; `gemini` together with `agy`
// is refused.
func ParseAgents(raw any) (AgentsConfig, error) {
	if raw == nil {
		return DefaultAgents(), nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return AgentsConfig{}, Errorf("agents must be a table: [agents]")
	}
	unknown := unknownKeys(m, agentsKeys())
	_, hasGemini := m["gemini"]
	_, hasAgy := m["agy"]
	if hasGemini && hasAgy {
		return AgentsConfig{}, Errorf("[agents]: gemini and agy are both set; gemini is agy's earlier name: keep agy = ... " +
			"and remove gemini and gemini_version")
	}
	if len(unknown) > 0 {
		known := append(append([]string{}, AgentsOrder...), AgentsVersionKeys...)
		return AgentsConfig{}, Errorf("[agents]: unknown key(s) %s (known: %s)", strings.Join(unknown, ", "),
			strings.Join(known, ", "))
	}
	// Python checks the keys in the file's order; Go's map has none, so the first
	// complaint can differ when two keys are wrong at once.
	for _, k := range sortedKeys(m) {
		v := m[k]
		switch {
		case k == "gemini_version":
			if _, ok := v.(string); !ok {
				return AgentsConfig{}, Errorf(`[agents] gemini_version must be a version such as "1.2.3"`)
			}
		case contains(AgentsVersionKeys, k):
			s, ok := v.(string)
			if !ok || !AgentVersionRE.MatchString(s) {
				return AgentsConfig{}, Errorf(`[agents] %s must be a version such as "1.2.3"`, k)
			}
		default:
			if _, ok := v.(bool); !ok {
				return AgentsConfig{}, Errorf("[agents] %s must be true or false", k)
			}
		}
	}
	a := DefaultAgents()
	for k, v := range m {
		if contains(AgentsRetired, k) || contains(LegacyAgentKeys, k) {
			continue
		}
		if b, ok := v.(bool); ok {
			a.SetSwitch(k, b)
		} else if s, ok := v.(string); ok {
			a.SetVersion(strings.TrimSuffix(k, "_version"), s)
		}
	}
	if hasGemini {
		a.Agy = m["gemini"].(bool)
	}
	for _, k := range LegacyAgentKeys {
		if _, ok := m[k]; ok {
			a.Legacy = append(a.Legacy, k)
		}
	}
	return a, nil
}

// AgentsTOML is the [agents] table's lines for a: every switch, and the chosen versions.
// `claude` only when it is off (true is its default), so a release from before the key,
// which refuses keys it doesn't know, still reads the file after a rollback.
func AgentsTOML(a AgentsConfig) string {
	var b strings.Builder
	for _, k := range AgentsOrder {
		if (k == "claude" || k == "guide") && a.Switch(k) {
			continue
		}
		v := "false"
		if a.Switch(k) {
			v = "true"
		}
		fmt.Fprintf(&b, "%s = %s\n", k, v)
	}
	for _, id := range AgentIDs {
		if v := a.Version(id); v != "" {
			fmt.Fprintf(&b, "%s_version = \"%s\"\n", id, v)
		}
	}
	return b.String()
}

// NormalizeSource is a plugin source's one spelling (PluginSourceOK first): the scheme and
// host in lower case; for https, no trailing ".git" or "/"; for file://, no trailing "/".
// So one repository can't be listed (or pinned) twice under two spellings.
func NormalizeSource(url string) (string, error) {
	if !PluginSourceOK(url) {
		return "", Errorf("%s isn't a plugin source (https://... or file:///...)", pystr.Repr(url))
	}
	if strings.HasPrefix(url, "file://") {
		out := strings.TrimRight(url, "/")
		if out == "" {
			out = "file:///"
		}
		return out, nil
	}
	head, path, _ := strings.Cut(strings.TrimPrefix(url, "https://"), "/")
	path = strings.TrimRight(path, "/")
	path = strings.TrimSuffix(path, ".git")
	path = strings.TrimRight(path, "/")
	if path == "" {
		return "", Errorf("%s names no repository", pystr.Repr(url))
	}
	return "https://" + strings.ToLower(head) + "/" + path, nil
}

// PluginsKeys are [plugins]'s keys.
var PluginsKeys = []string{"sources", "on"}

func stringList(v any) ([]string, bool) {
	xs, ok := v.([]any)
	if !ok {
		if ss, ok := v.([]string); ok {
			return ss, true
		}
		return nil, false
	}
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		s, ok := x.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// ParsePlugins reads [plugins]: sources (a list of git repository addresses,
// PluginSourceOK; default: the built-in source) and on (a list of plugin ids, PluginIDRE).
// Nothing else.
func ParsePlugins(raw any) (PluginsConfig, error) {
	if raw == nil {
		return DefaultPlugins(), nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return PluginsConfig{}, Errorf("plugins must be a table: [plugins]")
	}
	if unknown := unknownKeys(m, PluginsKeys); len(unknown) > 0 {
		return PluginsConfig{}, Errorf("[plugins]: unknown key(s) %s (known: sources, on)", strings.Join(unknown, ", "))
	}
	sources := []string{BuiltinPluginSource}
	if v, ok := m["sources"]; ok {
		ss, ok := stringList(v)
		valid := ok
		for _, s := range ss {
			valid = valid && PluginSourceOK(s)
		}
		if !valid {
			return PluginsConfig{}, Errorf("[plugins] sources must be a list of git addresses (https://... or file:///...)")
		}
		sources = ss
	}
	norm := make([]string, 0, len(sources))
	seen := map[string]bool{}
	for _, s := range sources {
		n, err := NormalizeSource(s)
		if err != nil {
			return PluginsConfig{}, err
		}
		seen[n] = true
		norm = append(norm, n)
	}
	if len(seen) != len(norm) || len(norm) > 20 {
		return PluginsConfig{}, Errorf("[plugins] sources: each repository once (however it is spelled), at most 20")
	}
	on := []string{}
	if v, ok := m["on"]; ok {
		ids, ok := stringList(v)
		valid := ok
		for _, id := range ids {
			valid = valid && PluginIDRE.MatchString(id)
		}
		if !valid {
			return PluginsConfig{}, Errorf("[plugins] on must be a list of plugin ids (lower-case letters, digits and -)")
		}
		for _, id := range ids {
			if !contains(on, id) {
				on = append(on, id)
			}
		}
	}
	return PluginsConfig{norm, on}, nil
}

// PluginsTOML is the [plugins] table's lines for p (every value matched a strict pattern).
func PluginsTOML(p PluginsConfig) string {
	arr := func(xs []string) string {
		q := make([]string, len(xs))
		for i, x := range xs {
			q[i] = `"` + x + `"`
		}
		return "[" + strings.Join(q, ", ") + "]"
	}
	return fmt.Sprintf("sources = %s\non = %s\n", arr(p.Sources), arr(p.On))
}

var (
	RebootDays = []string{"any", "mon", "tue", "wed", "thu", "fri", "sat", "sun"}
	RebootKeys = []string{"auto", "day", "time"}
)

// ParseReboot reads [reboot]: auto (true or false), day ("any", "mon" ... "sun") and time
// ("HH:MM").
func ParseReboot(raw any) (RebootConfig, error) {
	if raw == nil {
		return DefaultReboot(), nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return RebootConfig{}, Errorf("reboot must be a table: [reboot]")
	}
	if unknown := unknownKeys(m, RebootKeys); len(unknown) > 0 {
		return RebootConfig{}, Errorf("[reboot]: unknown key(s) %s (known: %s)", strings.Join(unknown, ", "),
			strings.Join(RebootKeys, ", "))
	}
	auto, ok := get(m, "auto", true).(bool)
	if !ok {
		return RebootConfig{}, Errorf("[reboot] auto must be true or false")
	}
	day, ok := get(m, "day", "any").(string)
	if !ok || !contains(RebootDays, day) {
		return RebootConfig{}, Errorf("[reboot] day must be one of %s", strings.Join(RebootDays, ", "))
	}
	tm, ok := get(m, "time", "04:00").(string)
	if !ok || !RebootTimeRE.MatchString(tm) {
		return RebootConfig{}, Errorf(`[reboot] time must be a 24-hour time such as "04:00"`)
	}
	return RebootConfig{auto, day, tm}, nil
}

// RebootTOML is the [reboot] table's lines for r.
func RebootTOML(r RebootConfig) string {
	auto := "false"
	if r.Auto {
		auto = "true"
	}
	return fmt.Sprintf("auto = %s\nday = \"%s\"\ntime = \"%s\"\n", auto, r.Day, r.Time)
}

// RCPartMax is the longest part of a Remote Control session's name that may be set.
const RCPartMax = 40

// RCPartOK: a part of a Remote Control session's name is one line of up to RCPartMax
// characters, no control characters ("" = the default).
func RCPartOK(value any) bool { return rcLineOK(value, RCPartMax) }

// RCFullMax is the longest whole Remote Control session name that may be set.
const RCFullMax = 64

// RCFullOK: a whole session name is one line of up to RCFullMax characters, no control
// characters ("" = none set).
func RCFullOK(value any) bool { return rcLineOK(value, RCFullMax) }

// NoteMax is the longest note a person may set on a copy.
const NoteMax = 80

// NoteOK: a copy's note is one line of up to NoteMax characters, no control characters
// ("" = none).
func NoteOK(value any) bool { return rcLineOK(value, NoteMax) }

func rcLineOK(value any, max int) bool {
	s, ok := value.(string)
	if !ok || !utf8.ValidString(s) || utf8.RuneCountInString(s) > max {
		return false
	}
	for _, r := range s {
		if r < 32 || (r >= 127 && r < 160) {
			return false
		}
	}
	return true
}

// ParseRemoteControl reads [remote_control]: prefix (a string of up to RCPartMax
// characters), whitespace runs made one space and the ends trimmed.
func ParseRemoteControl(raw any) (RemoteControlConfig, error) {
	if raw == nil {
		return RemoteControlConfig{}, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return RemoteControlConfig{}, Errorf("remote_control must be a table: [remote_control]")
	}
	if unknown := unknownKeys(m, []string{"prefix"}); len(unknown) > 0 {
		return RemoteControlConfig{}, Errorf("[remote_control]: unknown key(s) %s (known: prefix)", strings.Join(unknown, ", "))
	}
	prefix := get(m, "prefix", "")
	if !RCPartOK(prefix) {
		return RemoteControlConfig{}, Errorf("[remote_control] prefix must be one line of up to %d characters", RCPartMax)
	}
	return RemoteControlConfig{strings.Join(strings.Fields(prefix.(string)), " ")}, nil
}

// RemoteControlTOML is the [remote_control] table's lines for r.
func RemoteControlTOML(r RemoteControlConfig) string {
	return "prefix = " + TOMLString(r.Prefix) + "\n"
}

// ParseUpgrade reads [upgrade]: channel ("release" or "main") and auto (true or false).
func ParseUpgrade(raw any) (Upgrade, error) {
	m, ok := raw.(map[string]any)
	if raw == nil {
		m, ok = map[string]any{}, true
	}
	if !ok || len(unknownKeys(m, []string{"channel", "auto"})) > 0 {
		return Upgrade{}, Errorf(`[upgrade] takes channel ("release" or "main") and auto (true or false)`)
	}
	ch, isStr := get(m, "channel", "release").(string)
	if !isStr || (ch != "release" && ch != "main") {
		return Upgrade{}, Errorf(`[upgrade] channel must be "release" or "main"`)
	}
	auto, ok := get(m, "auto", false).(bool)
	if !ok {
		return Upgrade{}, Errorf("[upgrade] auto must be true or false")
	}
	return Upgrade{ch, auto}, nil
}

func label(v any, def string) string {
	if pystr.Truthy(v) {
		return pystr.Str(v)
	}
	return def
}

// parseProjects reads [[project]] entries (and earlier releases' projects.d files): each
// name unique, repo owner/name, branch a git branch name. Machine-site keys from before
// (host, upstream, static, env, build, built, run, proxy_host) are ignored: older files
// still have them.
func parseProjects(items any) ([]Project, error) {
	xs, ok := tables(items)
	if !ok {
		return nil, Errorf("project must be a list of tables: [[project]]")
	}
	projects := []Project{}
	seen := map[string]bool{}
	for i, x := range xs {
		p, ok := x.(map[string]any)
		if !ok {
			return nil, Errorf("project #%d must be a table: [[project]]", i+1)
		}
		nameV := get(p, "name", "")
		name, isStr := nameV.(string)
		shown := "?"
		if pystr.Truthy(nameV) {
			shown = pystr.Str(nameV)
		}
		where := fmt.Sprintf("project #%d (%s)", i+1, shown)
		if !isStr || !NameRE.MatchString(name) {
			return nil, Errorf("%s: name may only use letters, digits, '.', '_' and '-'", where)
		}
		if seen[name] {
			return nil, Errorf("%s: duplicate name", where)
		}
		seen[name] = true
		repo, isStr := get(p, "repo", "").(string)
		if !isStr || !RepoRE.MatchString(repo) {
			return nil, Errorf("%s: repo must be owner/name", where)
		}
		branchV := get(p, "branch", "")
		branch := ""
		if pystr.Truthy(branchV) {
			b, isStr := branchV.(string)
			if !isStr || !BranchOK(b) {
				return nil, Errorf("%s: branch %s isn't a git branch name", where, pystr.ReprAny(branchV))
			}
			branch = b
		}
		projects = append(projects, Project{Name: name, Repo: repo, Label: label(p["label"], name),
			AddedBy: pystr.Str(get(p, "added_by", "")), Branch: branch, Source: pystr.Str(get(p, "_source", ""))})
	}
	return projects, nil
}

// parseWorkspaces reads [[workspace]] entries (and earlier releases' groups.d files): each
// name unique and not a project's, two or more of projects, each in one group. Not strict
// (config.toml's own, read as catalog groups): a member that isn't one of projects (it
// was in projects.d) is left out, and a group left with none is too.
func parseWorkspaces(items any, projects []Project, strict bool) ([]Workspace, error) {
	xs, ok := tables(items)
	if !ok {
		return nil, Errorf("workspace must be a list of tables: [[workspace]]")
	}
	byName := map[string]Project{}
	for _, p := range projects {
		byName[p.Name] = p
	}
	workspaces := []Workspace{}
	taken := map[string]string{}
	for i, x := range xs {
		w, ok := x.(map[string]any)
		if !ok {
			return nil, Errorf("workspace #%d must be a table: [[workspace]]", i+1)
		}
		nameV := get(w, "name", "")
		name, isStr := nameV.(string)
		shown := "?"
		if pystr.Truthy(nameV) {
			shown = pystr.Str(nameV)
		}
		where := fmt.Sprintf("workspace #%d (%s)", i+1, shown)
		if !isStr || !NameRE.MatchString(name) {
			return nil, Errorf("%s: name may only use letters, digits, '.', '_' and '-'", where)
		}
		_, isProject := byName[name]
		dup := false
		for _, o := range workspaces {
			dup = dup || o.Name == name
		}
		if isProject || dup {
			return nil, Errorf("%s: name is already used by a project or workspace", where)
		}
		members, ok := get(w, "projects", []any{}).([]any)
		if !ok || len(members) < 2 {
			return nil, Errorf("%s: projects must list at least two project names", where)
		}
		var found []Project
		for _, mv := range members {
			m, isStr := mv.(string)
			p, known := byName[m]
			if !isStr || !known {
				if strict {
					return nil, Errorf("%s: %s is not a project", where, pystr.ReprAny(mv))
				}
				continue
			}
			if g, ok := taken[m]; ok {
				return nil, Errorf("%s: %s is already in workspace %s", where, pystr.Repr(m), g)
			}
			taken[m] = name
			found = append(found, p)
		}
		if len(found) == 0 {
			continue
		}
		formerly := []string{}
		if fs, ok := get(w, "formerly", []any{}).([]any); ok {
			for _, f := range fs {
				if s, ok := f.(string); ok && NameRE.MatchString(s) {
					formerly = append(formerly, s)
				}
			}
		}
		workspaces = append(workspaces, Workspace{Name: name, Label: label(w["label"], name), Members: found,
			Source: pystr.Str(get(w, "_source", "")), AddedBy: pystr.Str(get(w, "added_by", "")), Formerly: formerly})
	}
	return workspaces, nil
}

func wholeSeconds(v any, where, key string) (int64, error) {
	n, ok := v.(int64)
	if !ok || n < 0 {
		return 0, Errorf("%s: %s must be a whole number of seconds", where, key)
	}
	return n, nil
}

// ParseCatalogEntry reads a catalog.d file's table. Keys it doesn't know are left alone
// (a later release's).
func ParseCatalogEntry(d map[string]any) (CatalogEntry, error) {
	where := label(d["_source"], "catalog entry")
	repo, ok := get(d, "repo", "").(string)
	if !ok || !RepoRE.MatchString(repo) {
		return CatalogEntry{}, Errorf("%s: repo must be owner/name", where)
	}
	branchV := get(d, "branch", "")
	branch := ""
	if pystr.Truthy(branchV) {
		b, ok := branchV.(string)
		if !ok || !BranchOK(b) {
			return CatalogEntry{}, Errorf("%s: branch %s isn't a git branch name", where, pystr.ReprAny(branchV))
		}
		branch = b
	}
	for _, k := range []string{"label", "added_by", "removed_by"} {
		if _, ok := get(d, k, "").(string); !ok {
			return CatalogEntry{}, Errorf("%s: %s must be a string", where, k)
		}
	}
	removedAt, err := wholeSeconds(get(d, "removed_at", int64(0)), where, "removed_at")
	if err != nil {
		return CatalogEntry{}, err
	}
	added, err := wholeSeconds(get(d, "added", int64(0)), where, "added")
	if err != nil {
		return CatalogEntry{}, err
	}
	lbl, _ := get(d, "label", "").(string)
	if lbl == "" {
		lbl = strings.SplitN(repo, "/", 2)[1]
	}
	return CatalogEntry{Repo: repo, Label: lbl, Branch: branch, AddedBy: get(d, "added_by", "").(string),
		Source: pystr.Str(get(d, "_source", "")), RemovedAt: removedAt, RemovedBy: get(d, "removed_by", "").(string),
		Added: added}, nil
}

// ParseCatalogGroup reads a catalog-groups.d file's table.
func ParseCatalogGroup(d map[string]any) (CatalogGroup, error) {
	where := label(d["_source"], "catalog group")
	name, ok := get(d, "name", "").(string)
	if !ok || !NameRE.MatchString(name) {
		return CatalogGroup{}, Errorf("%s: name may only use letters, digits, '.', '_' and '-'", where)
	}
	repos, ok := stringList(get(d, "repos", []any{}))
	valid := ok && len(repos) > 0
	for _, r := range repos {
		valid = valid && RepoRE.MatchString(r)
	}
	if !valid {
		return CatalogGroup{}, Errorf("%s: repos must list one or more repositories (owner/name)", where)
	}
	for _, k := range []string{"label", "added_by"} {
		if _, ok := get(d, k, "").(string); !ok {
			return CatalogGroup{}, Errorf("%s: %s must be a string", where, k)
		}
	}
	var uniq []string
	for _, r := range repos {
		if !contains(uniq, r) {
			uniq = append(uniq, r)
		}
	}
	lbl, _ := get(d, "label", "").(string)
	if lbl == "" {
		lbl = name
	}
	return CatalogGroup{Name: name, Label: lbl, Repos: uniq, AddedBy: get(d, "added_by", "").(string),
		Source: pystr.Str(get(d, "_source", ""))}, nil
}

// CatalogFromProjects is one catalog entry per repository among projects (compared
// without regard to case; the first spelling is kept). Its label: the first project on
// the default branch (one named after the repository first), else the repository's own
// name. Its branch: "" when any project is on the default branch, the branch they all name
// when they name the same one, else "".
func CatalogFromProjects(projects []Project, source string) []CatalogEntry {
	var order []string
	byRepo := map[string][]Project{}
	for _, p := range projects {
		k := strings.ToLower(p.Repo)
		if _, ok := byRepo[k]; !ok {
			order = append(order, k)
		}
		byRepo[k] = append(byRepo[k], p)
	}
	out := []CatalogEntry{}
	for _, k := range order {
		ps := byRepo[k]
		repo := ps[0].Repo
		short := strings.SplitN(repo, "/", 2)[1]
		var plain []Project
		for _, p := range ps {
			if p.Branch == "" {
				plain = append(plain, p)
			}
		}
		lbl := short
		if len(plain) > 0 {
			lbl = plain[0].Label
			for _, p := range plain {
				if strings.EqualFold(p.Name, short) {
					lbl = p.Label
					break
				}
			}
		}
		branches := map[string]bool{}
		for _, p := range ps {
			branches[p.Branch] = true
		}
		branch := ""
		if len(plain) == 0 && len(branches) == 1 {
			for b := range branches {
				branch = b
			}
		}
		src := source
		if src == "" {
			src = ps[0].Source
		}
		out = append(out, CatalogEntry{Repo: repo, Label: lbl, Branch: branch, AddedBy: ps[0].AddedBy, Source: src})
	}
	return out
}

// Parse reads the config file's tables (raw), and the catalog's files (catalog.d's and
// catalog-groups.d's tables, each with _source). [[project]] / [[workspace]] in raw are
// catalog entries and groups too, after the files' (a repository or group name that has a
// file is read from its file).
func Parse(raw map[string]any, catalog, catalogGroups []map[string]any) (*Config, error) {
	up, err := ParseUpgrade(get(raw, "upgrade", map[string]any{}))
	if err != nil {
		return nil, err
	}
	domain, ok := raw["domain"].(string)
	if !ok || !DomainOK(domain) {
		return nil, Errorf("domain must be a domain name such as example.com")
	}
	dashV := get(raw, "dashboard_host", "")
	dash := ""
	if pystr.Truthy(dashV) {
		s, ok := dashV.(string)
		if !ok || !DomainOK(s) {
			return nil, Errorf("dashboard_host must be a domain name such as tinyguy.example.com")
		}
		dash = s
	}
	// `users = true` is what older files say; every box is multi-user now, so it's ignored.
	// The machine account (dashboard, sudo, Admin terminal): "tinyguy" on every box unless set.
	admin, ok := get(raw, "admin_account", "tinyguy").(string)
	if !ok || !accountRE.MatchString(admin) {
		return nil, Errorf("admin_account must be a Linux account name")
	}
	mailV := get(raw, "mail_domain", "")
	mail := ""
	if pystr.Truthy(mailV) {
		s, ok := mailV.(string)
		if !ok || !DomainOK(s) {
			return nil, Errorf("mail_domain must be a domain name such as example.com")
		}
		mail = s
	}

	// The catalog: its files first, then config.toml's [[project]] / [[workspace]]
	// (accepted until install.sh removes them; migration 0003 copied them into files).
	projects, err := parseProjects(get(raw, "project", []any{}))
	if err != nil {
		return nil, err
	}
	workspaces, err := parseWorkspaces(get(raw, "workspace", []any{}), projects, false)
	if err != nil {
		return nil, err
	}
	var entries []CatalogEntry
	have := map[string]bool{}
	for _, d := range catalog {
		e, err := ParseCatalogEntry(d)
		if err != nil {
			return nil, err
		}
		if k := strings.ToLower(e.Repo); !have[k] {
			have[k] = true
			entries = append(entries, e)
		}
	}
	for _, e := range CatalogFromProjects(projects, "") {
		if k := strings.ToLower(e.Repo); !have[k] {
			have[k] = true
			entries = append(entries, e)
		}
	}
	var groups []CatalogGroup
	haveG := map[string]bool{}
	for _, d := range catalogGroups {
		g, err := ParseCatalogGroup(d)
		if err != nil {
			return nil, err
		}
		if !haveG[g.Name] {
			haveG[g.Name] = true
			groups = append(groups, g)
		}
	}
	for _, w := range workspaces {
		if haveG[w.Name] {
			continue
		}
		haveG[w.Name] = true
		// Each repository once (compared without regard to case): the first member's
		// spelling, placed where its last member is. What the Python's
		// {m.repo.lower(): m.repo for m in reversed(members)}, reversed, gives.
		var keys []string
		spell := map[string]string{}
		for i := len(w.Members) - 1; i >= 0; i-- {
			k := strings.ToLower(w.Members[i].Repo)
			if _, ok := spell[k]; !ok {
				keys = append(keys, k)
			}
			spell[k] = w.Members[i].Repo
		}
		repos := make([]string, len(keys))
		for i, k := range keys {
			repos[len(keys)-1-i] = spell[k]
		}
		groups = append(groups, CatalogGroup{Name: w.Name, Label: w.Label, Repos: repos, AddedBy: w.AddedBy, Source: w.Source})
	}
	dns, err := ParseDNS(raw["dns"])
	if err != nil {
		return nil, err
	}
	agents, err := ParseAgents(raw["agents"])
	if err != nil {
		return nil, err
	}
	plugins, err := ParsePlugins(raw["plugins"])
	if err != nil {
		return nil, err
	}
	reboot, err := ParseReboot(raw["reboot"])
	if err != nil {
		return nil, err
	}
	rc, err := ParseRemoteControl(raw["remote_control"])
	if err != nil {
		return nil, err
	}
	limits, err := ParseLimits(raw["limits"])
	if err != nil {
		return nil, err
	}
	if entries == nil {
		entries = []CatalogEntry{}
	}
	if groups == nil {
		groups = []CatalogGroup{}
	}
	return &Config{Domain: domain, Catalog: entries, CatalogGroups: groups, DashboardHost: dash, AdminAccount: admin,
		MailDomain: mail, DNS: dns, Agents: agents, Plugins: plugins, Reboot: reboot, RemoteControl: rc, Limits: limits, Upgrade: up}, nil
}
