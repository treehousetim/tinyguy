package dashboard

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pluginjob"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// PanelCSP is a plugin's panel files' policy: a sandboxed document (the `sandbox` directive
// gives it an opaque origin even when opened on its own), only its own scripts and styles,
// no network.
const PanelCSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"connect-src 'none'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'; sandbox allow-scripts"

// PanelTypes are the panel files served, by extension.
var PanelTypes = map[string]string{".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8",
	".css": "text/css; charset=utf-8", ".svg": "image/svg+xml", ".png": "image/png",
	".jpg": "image/jpeg", ".webp": "image/webp", ".json": "application/json"}

var (
	panelPathRE = regexp.MustCompile(`^/plugins/([a-z][a-z0-9-]{1,40})/([0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6})/(panel/[A-Za-z0-9._/-]{1,200})$`)
	filesPathRE = regexp.MustCompile(`^/plugins/([a-z][a-z0-9-]{1,40})/([0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6})/files/` +
		`([A-Za-z0-9][A-Za-z0-9._-]{0,62})/([^?#]+)$`) // the path: at most filesPathMax characters (Go's regexp counts to 1000)
	viewPathRE = regexp.MustCompile(`^/plugins/view/([a-z][a-z0-9-]{1,40})/?$`)
)

// filesPathMax is the longest path in a files address (FILES_PATH_RE's {1,3072}).
const filesPathMax = 3072

// filesMatch is FILES_PATH_RE.fullmatch(path): its groups, or nil.
func filesMatch(path string) []string {
	m := filesPathRE.FindStringSubmatch(path)
	if m == nil || utf8.RuneCountInString(m[4]) > filesPathMax {
		return nil
	}
	return m
}

// PanelMax is the largest panel file served.
const PanelMax = 5 * 1024 * 1024

const (
	googleStyles = "https://fonts.googleapis.com"
	googleFonts  = "https://fonts.gstatic.com"
)

// PanelCSPFor is a panel's policy: PanelCSP, and for a plugin with [files] serve = true,
// frames of this origin (the files route); with googleFonts, Google Fonts' stylesheets and
// fonts.
func PanelCSPFor(filesServe, gFonts bool) string {
	if !filesServe && !gFonts {
		return PanelCSP
	}
	style := "style-src 'self' 'unsafe-inline'"
	if gFonts {
		style += " " + googleStyles
	}
	out := []string{"default-src 'none'", "script-src 'self'", style, "img-src 'self' data:"}
	if gFonts {
		out = append(out, "font-src 'self' data: "+googleFonts)
	}
	if filesServe {
		out = append(out, "frame-src 'self'")
	}
	out = append(out, "connect-src 'none'", "frame-ancestors 'self'", "base-uri 'none'", "form-action 'none'", "sandbox allow-scripts")
	return strings.Join(out, "; ")
}

// FilesCSPFor is a file of a person's copy (the files route): a sandboxed document with an
// opaque origin, its own scripts and styles inline or from this origin, no network. No
// frame-ancestors: the file is framed by a plugin panel, whose sandbox gives it an opaque
// origin, and a browser compares each ancestor's origin with 'self' (which an opaque origin
// never matches).
func FilesCSPFor(gFonts bool) string {
	gStyle, gFont := "", ""
	if gFonts {
		gStyle, gFont = " "+googleStyles, " "+googleFonts
	}
	return "default-src 'none'; script-src 'self' 'unsafe-inline'; " +
		"style-src 'self' 'unsafe-inline'" + gStyle + "; font-src 'self' data:" + gFont + "; " +
		"img-src 'self' data: blob:; media-src 'self'; connect-src 'none'; frame-src 'self'; " +
		"base-uri 'self'; form-action 'none'; sandbox allow-scripts"
}

// FilesCSP is FilesCSPFor(false).
var FilesCSP = FilesCSPFor(false)

// FilesRequest is what a /plugins/<id>/<version>/files/<copy>/<path> address asks for.
type FilesRequest struct{ ID, Version, Copy, Path string }

// unquoteStrict is urllib's unquote(s, errors="strict"): %XX escapes decoded; ok false when
// the result isn't UTF-8.
func unquoteStrict(s string) (string, bool) {
	var b []byte
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b = append(b, byte(v))
				i += 2
				continue
			}
		}
		b = append(b, s[i])
	}
	return string(b), utf8.Valid(b)
}

// ParseFilesRequest is what a files address asks for, the path %-decoded and checked
// (plugins.FileRel); ok false for anything else.
func ParseFilesRequest(path string) (FilesRequest, bool) {
	m := filesMatch(path)
	if m == nil {
		return FilesRequest{}, false
	}
	p, ok := unquoteStrict(m[4])
	if !ok {
		return FilesRequest{}, false
	}
	rel, ok := plugins.FileRel(p)
	if !ok {
		return FilesRequest{}, false
	}
	return FilesRequest{m[1], m[2], m[3], rel}, true
}

func contains2(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// PluginFlags is ([files] serve, google_fonts) of a turned-on plugin at its installed
// version; ok false for any other. root "" is plugins.Root.
func PluginFlags(pid, version string, c *config.Config, st plugins.StateFile, root string) (bool, bool, bool) {
	if !contains2(plugins.OnPlugins(c, st), pid) || plugins.Str(st.Installed(pid)["version"]) != version {
		return false, false, false
	}
	m, err := plugins.InstalledManifest(pid, version, root)
	if err != nil {
		return false, false, false
	}
	return m.FilesServe, m.GoogleFonts, true
}

func dictGet(v any, k string) (any, bool) {
	switch d := v.(type) {
	case map[string]any:
		x, ok := d[k]
		return x, ok
	case interface{ Get(string) (any, bool) }:
		return d.Get(k)
	}
	return nil, false
}

func isDict(v any) bool {
	switch v.(type) {
	case map[string]any, interface{ Get(string) (any, bool) }:
		return true
	}
	return false
}

// RequestedPlugins is the names of the plugins requested and not expired (plugins.json
// "pending"), for the ☰ dot and the upgrade banner.
func RequestedPlugins(index map[string]any, st plugins.StateFile) []string {
	names := map[string]any{}
	reqs, _ := index["requests"].([]any)
	for _, r := range reqs {
		if d, ok := r.(map[string]any); ok {
			names[pystr.Str(d["id"])] = d["name"]
		}
	}
	pids := make([]string, 0, len(st["pending"]))
	for pid := range st["pending"] {
		pids = append(pids, pid)
	}
	sort.Strings(pids)
	out := []string{}
	for _, pid := range pids {
		want, ok := st["pending"][pid].(map[string]any)
		if !ok || pluginjob.Expired(want, 0) {
			continue
		}
		if n := names[pid]; pystr.Truthy(n) {
			out = append(out, pystr.Str(n))
		} else {
			out = append(out, pid)
		}
	}
	return out
}

// PanelFile is the file a /plugins/<id>/<version>/panel/... address names, and its type:
// only of a plugin that is on, at its installed version, a plain file (no links on the
// way), of an allowed type. A system-tab panel's page, and every file of a plugin whose
// panels are all system-tab ones, only for admin. ok false for anything else.
func PanelFile(path string, c *config.Config, st plugins.StateFile, root string, admin bool) (string, string, bool) {
	m := panelPathRE.FindStringSubmatch(path)
	if m == nil || !contains2(plugins.OnPlugins(c, st), m[1]) || plugins.Str(st.Installed(m[1])["version"]) != m[2] {
		return "", "", false
	}
	rel, ok := plugins.SafeRel(m[3])
	ctype, typed := PanelTypes[strings.ToLower(filepath.Ext(m[3]))]
	if !ok || !typed {
		return "", "", false
	}
	parts := strings.Split(rel, "/")
	for _, x := range parts {
		if strings.HasPrefix(x, ".") {
			return "", "", false
		}
	}
	if !admin {
		man, err := plugins.InstalledManifest(m[1], m[2], root)
		if err != nil {
			return "", "", false
		}
		all := true
		for _, p := range man.Panels {
			if p.Location != "system-tab" {
				all = false
			}
			if p.Location == "system-tab" && p.Page == m[3] {
				return "", "", false
			}
		}
		if all {
			return "", "", false
		}
	}
	base, err := plugins.PluginDir(m[1], m[2], root)
	if err != nil {
		return "", "", false
	}
	f := base
	for _, part := range parts {
		f = filepath.Join(f, part)
		if st, err := os.Lstat(f); err == nil && st.Mode()&os.ModeSymlink != 0 {
			return "", "", false
		}
	}
	st2, err := os.Lstat(f)
	if err != nil || !st2.Mode().IsRegular() || st2.Size() > PanelMax {
		return "", "", false
	}
	return f, ctype, true
}

// panelInfo is one panel of /api/plugins/panels.
type panelInfo struct {
	Plugin   string `json:"plugin"`
	Name     string `json:"name"`
	Version  string `json:"version"`
	Location string `json:"location"`
	Label    string `json:"label"`
	Src      string `json:"src"`
	Badge    string `json:"badge"`
	Index    int    `json:"index"`
}

// panels is the panels of the turned-on plugins: plugin, name, version, location, label,
// src (its page's address) and badge (an action the dashboard calls for a count). A
// system-tab panel only for admins.
func panels(c *Ctx) any {
	conf, err := ConfigLoad()
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	st, out := plugins.ReadStateOrEmpty(""), []panelInfo{}
	admin := c.Header("X-Tinyguy-Role") == "admin"
	for _, pid := range plugins.OnPlugins(conf, st) {
		version := plugins.Str(st.Installed(pid)["version"])
		m, err := plugins.InstalledManifest(pid, version, "")
		if err != nil {
			continue
		}
		for i, p := range m.Panels {
			if p.Location == "system-tab" && !admin {
				continue
			}
			out = append(out, panelInfo{pid, m.Name, version, p.Location, p.Label,
				"/plugins/" + pid + "/" + version + "/" + p.Page, p.BadgeAction, i})
		}
	}
	return orderedOK("panels", out)
}

// pluginFile answers a panel file (PanelCSPFor), 404 for anything refused.
func pluginFile(c *Ctx) {
	var f, ctype string
	found := false
	var serve, fonts, flagged bool
	if conf, err := ConfigLoad(); err == nil {
		st := plugins.ReadStateOrEmpty("")
		f, ctype, found = PanelFile(c.Path, conf, st, "", c.Header("X-Tinyguy-Role") == "admin")
		if found {
			parts := strings.Split(c.Path, "/")
			serve, fonts, flagged = PluginFlags(parts[2], parts[3], conf, st, "")
		}
	}
	if !found || !flagged {
		c.NotFound()
		return
	}
	b, err := os.ReadFile(f)
	if err != nil {
		c.NotFound()
		return
	}
	// No Cross-Origin-Resource-Policy: the panel's own document has an opaque origin, so
	// same-origin would stop it loading its scripts and styles. PanelCSP keeps it sandboxed.
	c.Send(200, b, ctype, map[string]string{"Content-Security-Policy": PanelCSPFor(serve, fonts)})
}

// copyFile is the files route: the plugin's handler reads the file as the person (the
// helper's plugin_file, which checks the plugin, the version, the copy and the answer),
// sent as a sandboxed document (FilesCSPFor). 404 for anything refused.
func copyFile(c *Ctx) {
	want, ok := ParseFilesRequest(c.Path)
	serve, fonts, flagged := false, false, false
	if ok {
		if conf, err := ConfigLoad(); err == nil {
			serve, fonts, flagged = PluginFlags(want.ID, want.Version, conf, plugins.ReadStateOrEmpty(""), "")
		}
	}
	if !flagged || !serve {
		c.NotFound()
		return
	}
	if actor := c.Header("X-Tinyguy-Actor"); actor != "" { // an admin acting as this person: on the record
		Audit("as=" + c.Login() + " op=plugin_file id=" + want.ID + " copy=" + want.Copy + " by=" + actor)
	}
	r, err := HelperRequest(map[string]any{"op": "plugin_file", "login": c.Login(), "id": want.ID, "version": want.Version,
		"copy": want.Copy, "path": want.Path}, c.S.HelperSocket, 60*time.Second)
	if err != nil {
		r = nil
	}
	ctype, typed := "", false
	if r.OK(false) {
		ctype, typed = plugins.FileType(r["type"])
	}
	var body []byte
	if typed {
		data := r["data"]
		s, isStr := data.(string)
		if !pystr.Truthy(data) {
			s, isStr = "", true
		}
		// validate=True: only the base64 alphabet (Go's decoder skips line breaks; Python's doesn't).
		if !isStr || strings.ContainsAny(s, "\r\n") {
			typed = false
		} else if body, err = base64.StdEncoding.DecodeString(s); err != nil {
			typed = false
		}
	}
	if !typed || len(body) > plugins.MaxFile {
		c.NotFound()
		return
	}
	// No Cross-Origin-Resource-Policy, as for panel files: the panel's document, which loads
	// these, has an opaque origin.
	c.Send(200, body, ctype, map[string]string{"Content-Security-Policy": FilesCSPFor(fonts),
		"Cache-Control": "private, max-age=10"})
}
