// Package plugins ports lib/tinyguy/plugins.py.
//
// Plugins: what a plugin is (its manifest, plugin.toml, plugin API v1), the catalog of a
// plugin source, versions, and the record of what this machine has installed.
//
// A plugin source is a git repository laid out as treehousetim/tinyguy-plugins is: a
// catalog.toml at the top that lists each plugin (id, name, description, path), and one
// directory per plugin with its plugin.toml. A plugin's versions are the repository's tags
// "<path>/vX.Y.Z" (messaging/v1.0.0). Tiny Guy installs the commit a tag points to, and
// records that commit the first time it sees the tag; a tag that later points elsewhere is
// refused (internal/pluginstore).
//
// Only admins install plugins and turn them on, for the whole machine (the root helper's
// plugins_* operations, internal/helper/pluginops; the work runs in internal/pluginjob).
// What a plugin may do is the extension points its manifest declares, and nothing else
// (internal/pluginapply):
//
//	commands      programs in its bin/, named tg-*, linked into /opt/tinyguy/bin (at the end
//	              of people's PATH only; never on root's or the machine account's)
//	agent_files   a skill or a slash command for each turned-on coding agent, written in
//	              each person's home folder, as the person
//	panels        static pages shown in a sandboxed frame on the dashboard
//	handle        a program the dashboard calls for its panels, run as the person asking
//	files         serve: files of the person's own copy, read by the handler's "file" action,
//	              served at /plugins/<id>/<version>/files/<copy>/<path> for frames inside its
//	              panels; google_fonts: its panels and those files may load Google Fonts
//	settings      values an admin sets (bool, choice, text), passed to the plugin
//
// user_services and hooks are reserved names for a later plugin API: a manifest that uses
// them is refused.
//
// Files (root's; mode 644, no secrets):
//
//	/var/lib/tinyguy/plugins.json         installed plugins ({id, version, commit, source}),
//	                                      the previous version kept for rollback, settings,
//	                                      requested installs, the pins (the commit first seen
//	                                      for each source, id and version; each id's folder in
//	                                      its source), the commands and home-folder files each
//	                                      plugin has written. Unreadable: plugins are refused
//	                                      (ReadState), never pinned again from scratch.
//	/var/lib/tinyguy/plugins-index.json   the last look at every source: plugins, versions
//	/opt/tinyguy/plugins/<id>/<version>/  an installed version (root:root, 755 / 644)
//	/opt/tinyguy/plugins/<id>/current     a link to the version in use
//
// Every file here keeps the Python release's format: lib/tinyguy/pluginapi.py (plugin API
// v1, which stays Python for plugins' own programs) reads plugins.json and the installed
// plugin.toml files.
//
// Owner: the "plugins" unit (PORT.md).

package plugins

import (
	"fmt"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/version"
)

// API is the plugin API this Tiny Guy provides.
const API = 1

// pattern is a regular expression used as Python's re.fullmatch, with the pattern's text
// as error messages show it.
type pattern struct {
	re  *regexp.Regexp
	src string
}

func pat(src string) pattern { return pattern{regexp.MustCompile(`^(?:` + src + `)$`), src} }

// Match is re.fullmatch(s) is not None.
func (p pattern) Match(s string) bool { return p.re.MatchString(s) }

// String is the pattern's text (re.Pattern.pattern).
func (p pattern) String() string { return p.src }

var (
	// IDRE is a plugin's id (config.PluginIDRE).
	IDRE = config.PluginIDRE
	// VersionRE is a version: three numbers.
	VersionRE   = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)
	PathRE      = pat(`[a-z0-9][a-z0-9-]{0,40}`) // a plugin's directory in its source
	ActionRE    = pat(`[a-z][a-z0-9_-]{0,40}`)   // a handler action
	SettingRE   = pat(`[a-z][a-z0-9_]{0,30}`)
	AgentNameRE = pat(`[a-z][a-z0-9-]{0,40}`) // a skill's or command's name
	ChoiceRE    = pat(`[A-Za-z0-9._ -]{1,40}`)
	LicenseRE   = pat(`[A-Za-z0-9.+-]{1,40}`)
	HomepageRE  = pat(`https://[A-Za-z0-9.-]{1,253}(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~%+=&?#/-]*)?`)
	commandsRE  = pat(`[a-z0-9-]{1,45}`)
	commandRE   = pat(`tg-[a-z0-9][a-z0-9-]{0,30}`)
	// relRE is a file inside a plugin: lower-case path parts, no hidden or parent parts
	// (and at most 120 characters: RelOK).
	relRE = pat(`[a-z0-9][a-z0-9._-]*(?:/[a-z0-9][a-z0-9._-]*)*`)
)

// Locations are where a panel may be shown.
var Locations = []string{"agent-terminal", "card", "system-tab"}

// SettingTypes are the kinds of setting.
var SettingTypes = []string{"bool", "choice", "text"}

// TemplateVars are the variables a body may use (and settings.<key>).
var TemplateVars = []string{"agents", "person", "args"}

// Reserved are the manifest keys kept for a later plugin API.
var Reserved = []string{"user_services", "hooks"}

const (
	MaxManifest    = 64 * 1024
	MaxTextSetting = 200
	// FileAction is the handler's action [files] serve reads files with.
	FileAction = "file"
	// MaxFile is the bytes of one file the files route serves.
	MaxFile = 15 * 1024 * 1024
	// MaxFileAnswer is the handler's answer for one file: the file in base64, and JSON.
	MaxFileAnswer = (MaxFile+2)/3*4 + 64*1024
	MaxFilePath   = 1024
	// RequestDays: a requested install expires after this many days.
	RequestDays = 30
)

// FileTypes: [files] serve: what the handler's "file" action may answer for the files
// route. A file's media type (the handler names it) is one of these; the type served is
// the value.
var FileTypes = map[string]string{
	"text/html": "text/html; charset=utf-8", "text/css": "text/css; charset=utf-8",
	"text/javascript": "text/javascript; charset=utf-8", "application/javascript": "text/javascript; charset=utf-8",
	"application/json": "application/json; charset=utf-8", "text/markdown": "text/markdown; charset=utf-8",
	"text/plain": "text/plain; charset=utf-8", "image/svg+xml": "image/svg+xml", "image/png": "image/png",
	"image/jpeg": "image/jpeg", "image/gif": "image/gif", "image/webp": "image/webp", "image/avif": "image/avif",
	"font/woff2": "font/woff2", "font/woff": "font/woff", "font/ttf": "font/ttf", "font/otf": "font/otf",
	"video/mp4": "video/mp4", "video/webm": "video/webm", "application/pdf": "application/pdf",
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

var (
	Root  = env("TINYGUY_PLUGINS_DIR", "/opt/tinyguy/plugins")
	State = env("TINYGUY_PLUGINS_STATE", "/var/lib/tinyguy/plugins.json")
	Index = env("TINYGUY_PLUGINS_INDEX", "/var/lib/tinyguy/plugins-index.json")
	Cache = env("TINYGUY_PLUGINS_CACHE", "/var/lib/tinyguy/plugin-sources")
	Bin   = env("TINYGUY_PLUGINS_BIN", "/opt/tinyguy/bin")
)

// RootPath is root's PATH (systemd's, sudo's secure_path), and the machine account's: a
// plugin command never takes a name that is, or later becomes, a program in one of these.
var RootPath = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

// Error is PluginError: something about a plugin is refused or failed; the message says
// what, for an admin. The root helper answers it as a refusal.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

// Refusal marks it as answered with its message (helper.Refusal).
func (e *Error) Refusal() {}

// TypeName is the Python's class name.
func (e *Error) TypeName() string { return "PluginError" }

// Errorf is a PluginError with a formatted message.
func Errorf(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...)} }

// IsError reports whether err is a PluginError.
func IsError(err error) bool {
	_, ok := err.(*Error)
	return ok
}

// ------------------------------------------------------------------ versions

// Version is a version as three numbers.
type Version [3]int

// Less is a < b.
func (a Version) Less(b Version) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// String is "X.Y.Z".
func (a Version) String() string { return fmt.Sprintf("%d.%d.%d", a[0], a[1], a[2]) }

// VersionTuple is version_tuple: the three numbers of v.
func VersionTuple(v string) (Version, error) {
	m := VersionRE.FindStringSubmatch(v)
	if m == nil {
		return Version{}, Errorf("%s isn't a version (three numbers, such as 1.0.0)", pystr.Repr(v))
	}
	var out Version
	for i := range out {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out, nil
}

// mustVersion is VersionTuple of a version already checked (0.0.0 otherwise).
func mustVersion(v string) Version {
	t, _ := VersionTuple(v)
	return t
}

// TagFor is the git tag of a plugin's version: <path>/v<version>.
func TagFor(path, version string) string { return path + "/v" + version }

// VersionOfTag is the version a tag names for the plugin at path ("" when it names none).
func VersionOfTag(path, tag string) string {
	prefix := path + "/v"
	if !strings.HasPrefix(tag, prefix) {
		return ""
	}
	v := tag[len(prefix):]
	if VersionRE.MatchString(v) {
		return v
	}
	return ""
}

// TinyguyVersion is this Tiny Guy's release, from its newest release tag (0.0.0 when there
// is none). A variable: tests replace it.
var TinyguyVersion = func() Version {
	tag := version.Current().Tag
	if !strings.HasPrefix(tag, "v") {
		return Version{}
	}
	v, err := VersionTuple(tag[1:])
	if err != nil {
		return Version{}
	}
	return v
}

// ------------------------------------------------------------------ the manifest

// Setting is one of a plugin's settings.
type Setting struct {
	Key     string
	Type    string
	Default any
	Label   string
	Choices []string
}

// Check is value when it fits this setting; a PluginError otherwise.
func (s Setting) Check(value any) (any, error) {
	switch s.Type {
	case "bool":
		if b, ok := value.(bool); ok {
			return b, nil
		}
	case "choice":
		if v, ok := value.(string); ok && contains(s.Choices, v) {
			return v, nil
		}
	case "text":
		if v, ok := value.(string); ok && oneLine(v, MaxTextSetting, true) {
			return v, nil
		}
	}
	return nil, Errorf("setting %s: %s isn't a valid %s", s.Key, pystr.ReprAny(value), s.Type)
}

// AgentFile is a skill or a slash command for the coding agents.
type AgentFile struct {
	Kind            string // "skill" or "command"
	Name            string
	Description     string
	Body            string // a file in the plugin: the text, a template
	ArgumentHint    string
	AllowedCommands []string
}

// Panel is a page shown on the dashboard.
type Panel struct {
	Location    string
	Label       string
	Page        string // panel/....html
	BadgeAction string
}

// Manifest is a plugin.toml, validated.
type Manifest struct {
	ID              string
	Name            string
	Version         string
	Description     string
	License         string
	Homepage        string
	RequiresTinyguy string
	PluginAPI       int
	Commands        []string
	AgentFiles      []AgentFile
	Panels          []Panel
	Handle          bool
	AdminActions    []string
	Settings        []Setting
	FilesServe      bool // [files] serve
	GoogleFonts     bool // [files] google_fonts
	Raw             map[string]any
}

// Equal compares two manifests, leaving out Raw (the Python dataclass's compare=False).
func (m *Manifest) Equal(o *Manifest) bool {
	a, b := *m, *o
	a.Raw, b.Raw = nil, nil
	return reflect.DeepEqual(a, b)
}

// FileNeeded is one file a manifest names.
type FileNeeded struct {
	Rel        string
	Executable bool
}

// FilesNeeded is every file the manifest names, inside the plugin's directory.
func (m *Manifest) FilesNeeded() []FileNeeded {
	var out []FileNeeded
	for _, n := range m.Commands {
		out = append(out, FileNeeded{"bin/" + n, true})
	}
	for _, f := range m.AgentFiles {
		out = append(out, FileNeeded{f.Body, false})
	}
	for _, p := range m.Panels {
		out = append(out, FileNeeded{p.Page, false})
	}
	if m.Handle {
		out = append(out, FileNeeded{"handle", true})
	}
	return out
}

// ExtensionPoints is what turning it on does, one sentence each, starting with a verb:
// shown to the admin before installing (under "When it is on, it:").
func (m *Manifest) ExtensionPoints() []string {
	out := []string{}
	if len(m.Commands) > 0 {
		out = append(out, "Adds the commands "+strings.Join(m.Commands, ", ")+" for everyone (in /opt/tinyguy/bin, at "+
			"the end of people's PATH). They run as the person who runs them.")
	}
	var skills, commands []string
	for _, f := range m.AgentFiles {
		if f.Kind == "skill" {
			skills = append(skills, f.Name)
		} else {
			commands = append(commands, "/"+f.Name)
		}
	}
	if len(skills) > 0 || len(commands) > 0 {
		var parts []string
		if len(skills) > 0 {
			w := "the skills "
			if len(skills) == 1 {
				w = "the skill "
			}
			parts = append(parts, w+strings.Join(skills, ", "))
		}
		if len(commands) > 0 {
			w := "the commands "
			if len(commands) == 1 {
				w = "the command "
			}
			parts = append(parts, w+strings.Join(commands, ", "))
		}
		out = append(out, "Adds "+strings.Join(parts, " and ")+
			" to each turned-on coding agent, in each person's home folder, written as the person.")
	}
	where := map[string]string{"agent-terminal": "beside each agent terminal", "card": "from a button on each copy's card",
		"system-tab": "as a page in Settings, for admins"}
	for _, pn := range m.Panels {
		out = append(out, fmt.Sprintf("Shows the panel \"%s\" %s: a page in a sandboxed frame.", pn.Label, where[pn.Location]))
	}
	if m.Handle {
		extra := ""
		if len(m.AdminActions) > 0 {
			extra = " Actions for admins only: " + strings.Join(m.AdminActions, ", ") + "."
		}
		out = append(out, "Runs its handler (the program handle) as the person using a panel, with what the panel "+
			"sends, for at most 20 seconds."+extra)
	}
	if m.FilesServe {
		out = append(out, "Reads files from people's copies: its handler, run as the person, reads a file of their own "+
			"copy (at most 15 MB) for a frame inside its panels.")
	}
	if m.GoogleFonts {
		out = append(out, "Loads fonts from Google Fonts (fonts.googleapis.com, fonts.gstatic.com) in its panels and the "+
			"files they show; Google receives those requests from the person's browser.")
	}
	if len(m.Settings) > 0 {
		labels := make([]string, len(m.Settings))
		for i, st := range m.Settings {
			labels[i] = "\"" + st.Label + "\""
		}
		head := "Has settings for admins: "
		if len(m.Settings) == 1 {
			head = "Has one setting for admins: "
		}
		out = append(out, head+strings.Join(labels, ", ")+".")
	}
	if len(out) == 0 {
		return []string{"Does nothing: it declares no extension points."}
	}
	return out
}

// Setting is the setting called key, or nil.
func (m *Manifest) Setting(key string) *Setting {
	for i := range m.Settings {
		if m.Settings[i].Key == key {
			return &m.Settings[i]
		}
	}
	return nil
}

// Summary is what the dashboard shows of a manifest (JSON; the Python's summary()).
type Summary struct {
	ID           string           `json:"id"`
	Name         string           `json:"name"`
	Version      string           `json:"version"`
	Description  string           `json:"description"`
	License      string           `json:"license"`
	Homepage     string           `json:"homepage"`
	Requires     string           `json:"requires"`
	PluginAPI    int              `json:"plugin_api"`
	Points       []string         `json:"points"`
	Commands     []string         `json:"commands"`
	AdminActions []string         `json:"admin_actions"`
	Panels       []PanelSummary   `json:"panels"`
	Files        FilesSummary     `json:"files"`
	Settings     []SettingSummary `json:"settings"`
}

// PanelSummary is a panel in a Summary.
type PanelSummary struct {
	Location string `json:"location"`
	Label    string `json:"label"`
	Page     string `json:"page"`
	Badge    string `json:"badge"`
}

// FilesSummary is [files] in a Summary.
type FilesSummary struct {
	Serve       bool `json:"serve"`
	GoogleFonts bool `json:"google_fonts"`
}

// SettingSummary is a setting in a Summary.
type SettingSummary struct {
	Key     string   `json:"key"`
	Type    string   `json:"type"`
	Default any      `json:"default"`
	Label   string   `json:"label"`
	Choices []string `json:"choices"`
}

// Summary is what the dashboard shows of the manifest.
func (m *Manifest) Summary() Summary {
	s := Summary{ID: m.ID, Name: m.Name, Version: m.Version, Description: m.Description, License: m.License,
		Homepage: m.Homepage, Requires: m.RequiresTinyguy, PluginAPI: m.PluginAPI, Points: m.ExtensionPoints(),
		Commands: append([]string{}, m.Commands...), AdminActions: append([]string{}, m.AdminActions...),
		Panels: []PanelSummary{}, Files: FilesSummary{m.FilesServe, m.GoogleFonts}, Settings: []SettingSummary{}}
	for _, p := range m.Panels {
		s.Panels = append(s.Panels, PanelSummary{p.Location, p.Label, p.Page, p.BadgeAction})
	}
	for _, st := range m.Settings {
		s.Settings = append(s.Settings, SettingSummary{st.Key, st.Type, st.Default, st.Label, append([]string{}, st.Choices...)})
	}
	return s
}

// oneLine: is v printable text on one line, at most limit characters (and not empty)?
func oneLine(v string, limit int, empty bool) bool {
	if pystr.Len(v) > limit || (!empty && pystr.Strip(v) == "") {
		return false
	}
	for _, r := range v {
		if !pystr.IsPrintable(r) || (r >= 0xD800 && r <= 0xDFFF) {
			return false
		}
	}
	return true
}

// OneLine is _one_line for any value: a string that is printable text on one line.
func OneLine(v any, limit int, empty bool) bool {
	s, ok := v.(string)
	return ok && oneLine(s, limit, empty)
}

func contains(xs []string, x string) bool {
	for _, e := range xs {
		if e == x {
			return true
		}
	}
	return false
}

// keys is _keys: d as a table holding only allowed keys and every required one.
func keys(where string, d any, allowed []string, required ...string) (map[string]any, error) {
	m, ok := d.(map[string]any)
	if !ok {
		return nil, Errorf("%s must be a table", where)
	}
	var unknown []string
	for k := range m {
		if !contains(allowed, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, Errorf("%s: unknown key(s) %s (allowed: %s)", where, strings.Join(unknown, ", "), strings.Join(allowed, ", "))
	}
	var missing []string
	for _, k := range required {
		if _, ok := m[k]; !ok {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return nil, Errorf("%s: missing %s", where, strings.Join(missing, ", "))
	}
	return m, nil
}

func textOf(where string, v any, limit int, empty bool) (string, error) {
	if !OneLine(v, limit, empty) {
		return "", Errorf("%s must be text on one line, at most %d characters", where, limit)
	}
	return v.(string), nil
}

func list(where string, v any, item pattern, limit int) ([]string, error) {
	xs, ok := v.([]any)
	if ok && len(xs) <= limit {
		out := make([]string, 0, len(xs))
		for _, x := range xs {
			s, isStr := x.(string)
			if !isStr || !item.Match(s) {
				ok = false
				break
			}
			out = append(out, s)
		}
		if ok {
			seen := map[string]bool{}
			for _, s := range out {
				if seen[s] {
					return nil, Errorf("%s names something twice", where)
				}
				seen[s] = true
			}
			return out, nil
		}
	}
	return nil, Errorf("%s must be a list of at most %d names matching %s", where, limit, item)
}

// CommandNameOK: a plugin's command is called tg-<something>.
func CommandNameOK(name string) bool { return commandRE.Match(name) }

// SkillNameOK: a plugin's skill is called <id> or tinyguy-<id>, optionally followed by
// -<something>.
func SkillNameOK(pid, name string) bool {
	for _, p := range []string{pid, "tinyguy-" + pid} {
		if name == p || strings.HasPrefix(name, p+"-") {
			return true
		}
	}
	return false
}

// RelOK is REL_RE: a file inside a plugin, lower-case path parts, no hidden or parent
// parts, 1 to 120 characters.
func RelOK(s string) bool {
	n := pystr.Len(s)
	return n >= 1 && n <= 120 && relRE.Match(s)
}

func parseSettings(raw any, order []string) ([]Setting, error) {
	m, ok := raw.(map[string]any)
	if !ok || len(m) > 20 {
		return nil, Errorf("[settings] must hold at most 20 [settings.<key>] tables")
	}
	out := []Setting{}
	for _, key := range orderedKeys(m, order) {
		d := m[key]
		where := "[settings." + key + "]"
		if !SettingRE.Match(key) {
			return nil, Errorf("%s: a setting's key is lower-case letters, digits and _", where)
		}
		t, err := keys(where, d, []string{"type", "default", "label", "choices"}, "type", "default", "label")
		if err != nil {
			return nil, err
		}
		typ, _ := t["type"].(string)
		if !contains(SettingTypes, typ) {
			return nil, Errorf("%s: type must be one of %s", where, strings.Join(SettingTypes, ", "))
		}
		choices := []string{}
		if typ == "choice" {
			if choices, err = list(where+" choices", t["choices"], ChoiceRE, 20); err != nil {
				return nil, err
			}
			if len(choices) == 0 {
				return nil, Errorf("%s: a choice needs choices", where)
			}
		} else if _, ok := t["choices"]; ok {
			return nil, Errorf("%s: choices go only with type = \"choice\"", where)
		}
		label, err := textOf(where+" label", t["label"], 100, false)
		if err != nil {
			return nil, err
		}
		s := Setting{key, typ, nil, label, choices}
		def, err := s.Check(t["default"])
		if err != nil {
			return nil, Errorf("%s: the default isn't a valid %s", where, s.Type)
		}
		s.Default = def
		out = append(out, s)
	}
	return out, nil
}

// orderedKeys is m's keys in the document's order (order), then any others sorted.
func orderedKeys(m map[string]any, order []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, k := range order {
		if _, ok := m[k]; ok && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

func parseAgentFiles(pid string, raw any, commands []string) ([]AgentFile, error) {
	items, ok := raw.([]any)
	if !ok || len(items) > 20 {
		return nil, Errorf("[[agent_files]]: at most 20")
	}
	out := []AgentFile{}
	seen := map[[2]string]bool{}
	for i, x := range items {
		where := fmt.Sprintf("[[agent_files]] #%d", i+1)
		d, err := keys(where, x, []string{"kind", "name", "description", "body", "argument_hint", "allowed_commands"},
			"kind", "name", "description", "body")
		if err != nil {
			return nil, err
		}
		kind, _ := d["kind"].(string)
		if kind != "skill" && kind != "command" {
			return nil, Errorf("%s: kind must be \"skill\" or \"command\"", where)
		}
		name, isStr := d["name"].(string)
		if !isStr || !AgentNameRE.Match(name) {
			return nil, Errorf("%s: name must be lower-case letters, digits and -", where)
		}
		if kind == "skill" && !SkillNameOK(pid, name) {
			return nil, Errorf("%s: a skill is called %s or tinyguy-%s (optionally followed by -<more>)", where, pid, pid)
		}
		if seen[[2]string{kind, name}] {
			return nil, Errorf("%s: %s %s is declared twice", where, kind, name)
		}
		seen[[2]string{kind, name}] = true
		body, isStr := d["body"].(string)
		if !isStr || !RelOK(body) || !strings.HasSuffix(body, ".md") {
			return nil, Errorf("%s: body must be a .md file in the plugin (lower-case path)", where)
		}
		ac, ok := d["allowed_commands"]
		if !ok {
			ac = []any{}
		}
		allowed, err := list(where+" allowed_commands", ac, commandsRE, 20)
		if err != nil {
			return nil, err
		}
		var stray []string
		for _, c := range allowed {
			if !contains(commands, c) {
				stray = append(stray, c)
			}
		}
		if len(stray) > 0 {
			return nil, Errorf("%s: allowed_commands may name only this plugin's commands, not %s", where, strings.Join(stray, ", "))
		}
		_, hasHint := d["argument_hint"]
		if kind == "skill" && (hasHint || len(allowed) > 0) {
			return nil, Errorf("%s: argument_hint and allowed_commands go with commands", where)
		}
		desc, err := textOf(where+" description", d["description"], 500, false)
		if err != nil {
			return nil, err
		}
		hv, ok := d["argument_hint"]
		if !ok {
			hv = ""
		}
		hint, err := textOf(where+" argument_hint", hv, 80, true)
		if err != nil {
			return nil, err
		}
		out = append(out, AgentFile{kind, name, desc, body, hint, allowed})
	}
	return out, nil
}

func parsePanels(raw any, handle bool, actionOK func(string) bool) ([]Panel, error) {
	items, ok := raw.([]any)
	if !ok || len(items) > 5 {
		return nil, Errorf("[[panels]]: at most 5")
	}
	out := []Panel{}
	for i, x := range items {
		where := fmt.Sprintf("[[panels]] #%d", i+1)
		d, err := keys(where, x, []string{"location", "label", "page", "badge_action"}, "location", "label", "page")
		if err != nil {
			return nil, err
		}
		loc, _ := d["location"].(string)
		if !contains(Locations, loc) {
			return nil, Errorf("%s: location must be one of %s", where, strings.Join(Locations, ", "))
		}
		page, isStr := d["page"].(string)
		if !isStr || !RelOK(page) || !strings.HasPrefix(page, "panel/") || !strings.HasSuffix(page, ".html") {
			return nil, Errorf("%s: page must be an .html file in panel/", where)
		}
		badge := ""
		if bv, ok := d["badge_action"]; ok && pystr.Truthy(bv) {
			b, isStr := bv.(string)
			if !isStr || !ActionRE.Match(b) || !handle {
				return nil, Errorf("%s: badge_action names an action of the plugin's handler ([handle])", where)
			}
			if loc != "agent-terminal" {
				return nil, Errorf("%s: badge_action goes with location = \"agent-terminal\"", where)
			}
			if !actionOK(b) {
				return nil, Errorf("%s: the badge action can't be an admin-only action", where)
			}
			badge = b
		}
		label, err := textOf(where+" label", d["label"], 30, false)
		if err != nil {
			return nil, err
		}
		out = append(out, Panel{loc, label, page, badge})
	}
	return out, nil
}

// maxNesting is how deeply arrays and inline tables may nest: Python's tomllib stops
// (RecursionError) well before Go's parser would, and a manifest that deep is refused the
// same way.
const maxNesting = 400

// nesting is the deepest nesting of [ and { in a TOML text, outside strings and comments.
func nesting(text string) int {
	depth, deepest := 0, 0
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch c {
		case '#':
			for i < len(text) && text[i] != '\n' {
				i++
			}
		case '"', '\'':
			triple := strings.HasPrefix(text[i:], strings.Repeat(string(c), 3))
			end := string(c)
			if triple {
				end = strings.Repeat(string(c), 3)
				i += 3
			} else {
				i++
			}
			for i < len(text) && !strings.HasPrefix(text[i:], end) {
				if c == '"' && text[i] == '\\' {
					i += 2
					continue
				}
				if !triple && text[i] == '\n' {
					break
				}
				i++
			}
			i += len(end) - 1
		case '[', '{':
			depth++
			if depth > deepest {
				deepest = depth
			}
		case ']', '}':
			if depth > 0 {
				depth--
			}
		}
	}
	return deepest
}

// tomlDoc is a TOML text parsed: plain values (map[string]any, []any, string, int64,
// float64, bool, dates) as Python's tomllib gives them, and every key path in the order
// the document gives them. Any failure (invalid TOML, nesting too deep) is a PluginError.
func tomlDoc(name, text string) (map[string]any, []toml.Key, error) {
	if nesting(text) > maxNesting {
		return nil, nil, Errorf("%s isn't valid TOML: maximum recursion depth exceeded", name)
	}
	raw := map[string]any{}
	md, err := func() (md toml.MetaData, err error) {
		defer func() {
			if r := recover(); r != nil { // a refusal, never a crash
				err = fmt.Errorf("%v", r)
			}
		}()
		return toml.Decode(text, &raw)
	}()
	if err != nil {
		msg := pystr.Head(err.Error(), 200)
		if msg == "" {
			msg = "TOMLDecodeError"
		}
		return nil, nil, Errorf("%s isn't valid TOML: %s", name, msg)
	}
	return plain(raw).(map[string]any), md.Keys(), nil
}

// plain makes an array of tables ([]map[string]any) an []any, as every other array.
func plain(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = plain(e)
		}
		return x
	case []map[string]any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = plain(e)
		}
		return out
	case []any:
		for i, e := range x {
			x[i] = plain(e)
		}
		return x
	}
	return v
}

// ParseManifest is plugin.toml's text, validated as plugin API v1: every key known, every
// value checked against an allow-list. A PluginError says what is wrong. expectID "" checks
// no id.
func ParseManifest(text, expectID string) (*Manifest, error) {
	if len(text) > MaxManifest {
		return nil, Errorf("plugin.toml is larger than 64 KB")
	}
	raw, order, err := tomlDoc("plugin.toml", text)
	if err != nil {
		return nil, err
	}
	for _, r := range Reserved {
		if _, ok := raw[r]; ok {
			return nil, Errorf("plugin.toml: %s is reserved for a later plugin API; this Tiny Guy provides API %d", r, API)
		}
	}
	if _, err := keys("plugin.toml", raw, []string{"id", "name", "version", "description", "license", "homepage", "requires",
		"commands", "agent_files", "panels", "handle", "files", "settings"},
		"id", "name", "version", "description", "license", "homepage", "requires"); err != nil {
		return nil, err
	}
	pid, isStr := raw["id"].(string)
	if !isStr || !IDRE.MatchString(pid) {
		return nil, Errorf("plugin.toml: id must be lower-case letters, digits and - (2 to 41 characters, a letter first)")
	}
	if expectID != "" && pid != expectID {
		return nil, Errorf("plugin.toml says id = %s; the catalog says %s", pystr.Repr(pid), pystr.Repr(expectID))
	}
	ver, isStr := raw["version"].(string)
	if !isStr {
		return nil, Errorf("plugin.toml: version must be text such as \"1.0.0\"")
	}
	if _, err := VersionTuple(ver); err != nil {
		return nil, err
	}
	req, err := keys("[requires]", raw["requires"], []string{"tinyguy", "plugin_api"}, "tinyguy", "plugin_api")
	if err != nil {
		return nil, err
	}
	requires := ""
	if s, ok := req["tinyguy"].(string); ok && strings.HasPrefix(s, ">=") {
		if v := pystr.LStrip(s[2:]); VersionRE.MatchString(v) {
			requires = v
		}
	}
	if requires == "" {
		return nil, Errorf("[requires] tinyguy must be \">=X.Y.Z\"")
	}
	api, isInt := req["plugin_api"].(int64)
	if !isInt || api < 1 {
		return nil, Errorf("[requires] plugin_api must be a number (1)")
	}
	if api > API {
		return nil, Errorf("it needs plugin API %d; this Tiny Guy provides API %d", api, API)
	}
	homepage, isStr := raw["homepage"].(string)
	if !isStr || pystr.Len(homepage) > 300 || !HomepageRE.Match(homepage) {
		return nil, Errorf("plugin.toml: homepage must be an https:// address")
	}
	lic, isStr := raw["license"].(string)
	if !isStr || !LicenseRE.Match(lic) {
		return nil, Errorf("plugin.toml: license must be an SPDX identifier such as MIT")
	}
	commands := []string{}
	if c, ok := raw["commands"]; ok {
		t, err := keys("[commands]", c, []string{"names"}, "names")
		if err != nil {
			return nil, err
		}
		if commands, err = list("[commands] names", t["names"], commandsRE, 20); err != nil {
			return nil, err
		}
		var bad []string
		for _, n := range commands {
			if !CommandNameOK(n) {
				bad = append(bad, n)
			}
		}
		if len(bad) > 0 {
			return nil, Errorf("[commands]: %s: a plugin's command is called tg-<name>", strings.Join(bad, ", "))
		}
	}
	handle, adminActions := false, []string{}
	if h, ok := raw["handle"]; ok {
		t, err := keys("[handle]", h, []string{"admin_actions"})
		if err != nil {
			return nil, err
		}
		aa, ok := t["admin_actions"]
		if !ok {
			aa = []any{}
		}
		if adminActions, err = list("[handle] admin_actions", aa, ActionRE, 50); err != nil {
			return nil, err
		}
		handle = true
	}
	filesServe, googleFonts := false, false
	if f, ok := raw["files"]; ok {
		t, err := keys("[files]", f, []string{"serve", "google_fonts"})
		if err != nil {
			return nil, err
		}
		for _, v := range t {
			if _, isBool := v.(bool); !isBool {
				return nil, Errorf("[files]: serve and google_fonts are true or false")
			}
		}
		filesServe, _ = t["serve"].(bool)
		googleFonts, _ = t["google_fonts"].(bool)
		if filesServe && !handle {
			return nil, Errorf("[files] serve = true needs [handle]: its \"file\" action reads the files")
		}
		if filesServe && contains(adminActions, FileAction) {
			return nil, Errorf("[files] serve = true: the \"file\" action can't be an admin-only action")
		}
	}
	af, ok := raw["agent_files"]
	if !ok {
		af = []any{}
	}
	agentFiles, err := parseAgentFiles(pid, af, commands)
	if err != nil {
		return nil, err
	}
	pn, ok := raw["panels"]
	if !ok {
		pn = []any{}
	}
	panels, err := parsePanels(pn, handle, func(a string) bool { return !contains(adminActions, a) })
	if err != nil {
		return nil, err
	}
	st, ok := raw["settings"]
	if !ok {
		st = map[string]any{}
	}
	var settingOrder []string
	for _, k := range order {
		if len(k) == 2 && k[0] == "settings" {
			settingOrder = append(settingOrder, k[1])
		}
	}
	settings, err := parseSettings(st, settingOrder)
	if err != nil {
		return nil, err
	}
	name, err := textOf("plugin.toml name", raw["name"], 60, false)
	if err != nil {
		return nil, err
	}
	desc, err := textOf("plugin.toml description", raw["description"], 300, false)
	if err != nil {
		return nil, err
	}
	return &Manifest{ID: pid, Name: name, Version: ver, Description: desc, License: lic, Homepage: homepage,
		RequiresTinyguy: requires, PluginAPI: int(api), Commands: commands, AgentFiles: agentFiles, Panels: panels,
		Handle: handle, AdminActions: adminActions, Settings: settings, FilesServe: filesServe,
		GoogleFonts: googleFonts, Raw: raw}, nil
}

// Compatible is compatible(): does this Tiny Guy (tg; nil = TinyguyVersion()) meet the
// manifest's [requires]?
func Compatible(m *Manifest, tg *Version) bool {
	have := TinyguyVersion()
	if tg != nil {
		have = *tg
	}
	return !have.Less(mustVersion(m.RequiresTinyguy)) && m.PluginAPI <= API
}

// EffectiveSettings is each of the manifest's settings: the saved value when it is still
// valid, else its default.
func EffectiveSettings(m *Manifest, saved map[string]any) map[string]any {
	out := map[string]any{}
	for _, s := range m.Settings {
		v, ok := saved[s.Key]
		if !ok {
			v = s.Default
		}
		if c, err := s.Check(v); err == nil {
			out[s.Key] = c
		} else {
			out[s.Key] = s.Default
		}
	}
	return out
}

// CheckSettings is an admin's new settings: every key known, every value valid (a
// PluginError otherwise).
func CheckSettings(m *Manifest, values any) (map[string]any, error) {
	vm, ok := values.(map[string]any)
	if !ok {
		return nil, Errorf("settings must be an object")
	}
	var unknown, known []string
	for k := range vm {
		if m.Setting(k) == nil {
			unknown = append(unknown, k)
		} else {
			known = append(known, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, Errorf("%s has no setting %s", m.Name, strings.Join(unknown, ", "))
	}
	sort.Strings(known)
	out := map[string]any{}
	for _, k := range known {
		v, err := m.Setting(k).Check(vm[k])
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

// ------------------------------------------------------------------ the catalog

// CatalogEntry is one [[plugin]] of a source's catalog.toml.
type CatalogEntry struct {
	ID          string
	Name        string
	Description string
	Path        string
}

// ParseCatalog is catalog.toml: one [[plugin]] table per plugin (id, name, description,
// path).
func ParseCatalog(text string) ([]CatalogEntry, error) {
	if len(text) > 256*1024 {
		return nil, Errorf("catalog.toml is larger than 256 KB")
	}
	raw, _, err := tomlDoc("catalog.toml", text)
	if err != nil {
		return nil, err
	}
	if _, err := keys("catalog.toml", raw, []string{"plugin"}); err != nil {
		return nil, err
	}
	itemsV, ok := raw["plugin"]
	if !ok {
		itemsV = []any{}
	}
	items, ok := itemsV.([]any)
	if !ok || len(items) > 200 {
		return nil, Errorf("catalog.toml: [[plugin]] tables, at most 200")
	}
	out := []CatalogEntry{}
	ids, paths := map[string]bool{}, map[string]bool{}
	for i, x := range items {
		where := fmt.Sprintf("catalog.toml [[plugin]] #%d", i+1)
		d, err := keys(where, x, []string{"id", "name", "description", "path"}, "id", "name", "description", "path")
		if err != nil {
			return nil, err
		}
		id, isStr := d["id"].(string)
		if !isStr || !IDRE.MatchString(id) {
			return nil, Errorf("%s: id isn't a plugin id", where)
		}
		path, isStr := d["path"].(string)
		if !isStr || !PathRE.Match(path) {
			return nil, Errorf("%s: path must be one directory name (lower-case letters, digits, -)", where)
		}
		if ids[id] || paths[path] {
			return nil, Errorf("%s: id or path listed twice", where)
		}
		ids[id], paths[path] = true, true
		name, err := textOf(where+" name", d["name"], 60, false)
		if err != nil {
			return nil, err
		}
		desc, err := textOf(where+" description", d["description"], 300, false)
		if err != nil {
			return nil, err
		}
		out = append(out, CatalogEntry{id, name, desc, path})
	}
	return out, nil
}
