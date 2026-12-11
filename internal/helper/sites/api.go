package sites

// The functions other sections call (PORT.md, "Cross-section API").

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/users"
)

// ServeDBPath is serve.json: each person's port slots, and the sites that are on.
var ServeDBPath = envOr("TINYGUY_SERVE_DB", "/var/lib/tinyguy/serve.json")

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// ServeDB is _serve_db: serve.json (each person's port slots, and the sites that are on).
// A file that can't be read or isn't JSON is an empty one.
func ServeDB(h *helper.Helper) (helper.Dict, error) {
	b, err := os.ReadFile(ServeDBPath)
	d := helper.Dict{}
	if err == nil {
		d = helper.DecodeDict(b)
	}
	if _, ok := d["slots"]; !ok {
		d["slots"] = map[string]any{}
	}
	if _, ok := d["sites"]; !ok {
		d["sites"] = map[string]any{}
	}
	return d, nil
}

// SaveServeDB is _save_serve_db: the file replaced in one step (a .tmp beside it, renamed).
func SaveServeDB(h *helper.Helper, d helper.Dict) error {
	if h.DryRun {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(ServeDBPath), 0o755); err != nil {
		return err
	}
	b, err := pyjson.Dumps(d, pyjson.Options{Indent: 1, SortKeys: true, ASCII: true})
	if err != nil {
		return err
	}
	tmp := strings.TrimSuffix(ServeDBPath, filepath.Ext(ServeDBPath)) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, ServeDBPath)
}

// sitesOf and slotsOf are d["sites"] and d["slots"] as maps (made when missing).
func sitesOf(d helper.Dict) map[string]any { return subMap(d, "sites") }
func slotsOf(d helper.Dict) map[string]any { return subMap(d, "slots") }

func subMap(d map[string]any, key string) map[string]any {
	m, ok := d[key].(map[string]any)
	if !ok {
		m = map[string]any{}
		d[key] = m
	}
	return m
}

// RoutesFile is routes_file: the copies' Caddy routes, in the machine account's home.
func RoutesFile(c *config.Config) (string, error) {
	p, err := pwd.ByName(c.AdminAccount)
	if err != nil {
		return "", fmt.Errorf("no account %s", c.AdminAccount)
	}
	return filepath.Join(p.Dir, ".local", "state", "tinyguy", "copies.caddy"), nil
}

// IdentityHeaders: only the dashboard's /auth sets them (edge/Caddyfile, dashboard_routes).
var IdentityHeaders = []string{"X-Tailnet-User", "X-Tailnet-Device", "X-Tinyguy-User", "X-Tinyguy-Role", "X-Tinyguy-Actor"}

var matcherJunk = regexp.MustCompile(`[^A-Za-z0-9_]`)

// SiteBlock is site_block: one served copy's Caddy routes. One `route`, so the steps run in
// this order: drop identity headers the browser sent, ask the dashboard's /auth
// (route=site: any active person) and copy its answer onto the request, then proxy to the
// copy.
func SiteBlock(label string, s map[string]any, domain string) string {
	m := "@copy_" + matcherJunk.ReplaceAllString(label, "_")
	port := intOf(s["port"])
	proxy := fmt.Sprintf("\t\treverse_proxy 127.0.0.1:%d\n", port)
	if pystr.Truthy(s["proxy_host"]) {
		proxy = fmt.Sprintf("\t\treverse_proxy 127.0.0.1:%d {\n\t\t\theader_up Host {upstream_hostport}\n\t\t}\n", port)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n# %s (%s)\n%s host %s.%s\nhandle %s {\n\troute {\n", pystr.Str(s["copy"]), pystr.Str(s["unix"]), m, label, domain, m)
	for _, h := range IdentityHeaders {
		b.WriteString("\t\trequest_header -" + h + "\n")
	}
	b.WriteString("\t\tforward_auth {$DASH_UPSTREAM} {\n\t\t\turi /auth?route=site\n" +
		"\t\t\tcopy_headers X-Tailnet-User X-Tinyguy-User X-Tinyguy-Role\n\t\t}\n")
	// Apps behind the box's https often build http:// links (they see plain http): the
	// browser upgrades those subresources instead of blocking them.
	b.WriteString("\t\theader Content-Security-Policy \"upgrade-insecure-requests\"\n")
	b.WriteString(proxy + "\t}\n}")
	return b.String()
}

// intOf is int(x) of a serve.json number (or a string of one); 0 when it is neither.
func intOf(v any) int {
	if n, ok := helper.AsInt(v); ok {
		return int(n)
	}
	switch x := v.(type) {
	case string:
		if n, err := strconv.Atoi(pystr.Strip(x)); err == nil {
			return n
		}
	case json.Number: // int(20000.0): a fraction is cut off
		if f, err := x.Float64(); err == nil {
			return int(f)
		}
	case float64:
		return int(x)
	case bool:
		if x {
			return 1
		}
	}
	return 0
}

var siteLabelRE = regexp.MustCompile(`^[a-z0-9-]{1,63}$`)

var (
	lastRoutesMu sync.Mutex
	lastRoutes   string
)

// LastRoutes is the routes WriteRoutes would have written in a dry run (tests).
func LastRoutes() string {
	lastRoutesMu.Lock()
	defer lastRoutesMu.Unlock()
	return lastRoutes
}

// WriteRoutes is write_routes: the edge web server's routes for every served copy
// (imported in its *.<domain> site, edge/Caddyfile), then a reload. The file is in the
// machine account's home, so it is written as that account.
func WriteRoutes(h *helper.Helper, c *config.Config, d helper.Dict) error {
	lines := []string{"# Written by tinyguy-provision (lib/tinyguy/provision.py): served project copies.",
		"# Each person's copy, on that person's ports. Tailnet only, like every dev site, and",
		"# only for people on this machine's user list (the dashboard's /auth, route=site)."}
	sites := sitesOf(d)
	labels := make([]string, 0, len(sites))
	for l := range sites {
		labels = append(labels, l)
	}
	sort.Strings(labels)
	for _, label := range labels {
		s, ok := sites[label].(map[string]any)
		if !ok {
			continue
		}
		unix := ""
		if v, ok := s["unix"]; ok {
			unix = pystr.Str(v)
		}
		if !siteLabelRE.MatchString(label) || !users.UnixRE.MatchString(unix) {
			continue
		}
		lines = append(lines, SiteBlock(label, s, c.Domain))
	}
	text := strings.Join(lines, "\n") + "\n"
	if h.DryRun {
		lastRoutesMu.Lock()
		lastRoutes = text
		lastRoutesMu.Unlock()
		return nil
	}
	f, err := RoutesFile(c)
	if err != nil {
		return err
	}
	old, err := person.Call[*string](c.AdminAccount, "provision.u_read_text", 30*time.Second, f)
	if err != nil {
		return err
	}
	if old != nil && *old == text {
		return nil
	}
	if _, err := person.RunAs(c.AdminAccount, "provision.u_write", []any{f, text, 0o644, 0o755}, 30*time.Second); err != nil {
		return err
	}
	r, err := Run([]string{"docker", "compose", "-f", filepath.Join(config.RepoRoot, "edge", "compose.yml"), "exec", "-T",
		"caddy", "caddy", "reload", "--config", "/etc/caddy/Caddyfile"}, nil, 60*time.Second)
	if err != nil {
		return err
	}
	if r.Code != 0 {
		out := r.Stderr
		if out == "" {
			out = r.Stdout
		}
		slog.Warn("caddy reload failed: " + pystr.Tail(pystr.Strip(out), 300))
	}
	return nil
}

// ServeNote is _serve_note: why a copy's site isn't running, from the end of its log (the
// runner's own explanation is the most useful line).
func ServeNote(h *helper.Helper, u *users.User, name string) (string, error) {
	if h.DryRun {
		return "", nil
	}
	p, err := pwd.ByName(u.Unix)
	if err != nil {
		return "", nil
	}
	r, err := Run([]string{"journalctl", "_SYSTEMD_USER_UNIT=tinyguy-serve@" + name + ".service", fmt.Sprintf("_UID=%d", p.UID),
		"-n", "30", "-o", "cat", "--no-pager"}, nil, 10*time.Second)
	if err != nil {
		return "", err
	}
	var lines []string
	for _, l := range pystr.SplitLines(r.Stdout, false) {
		if pystr.Strip(l) != "" {
			lines = append(lines, l)
		}
	}
	// the runner's own explanation (SystemExit text) is the most useful line
	for i := len(lines) - 1; i >= 0; i-- {
		if !strings.HasPrefix(lines[i], "tinyguy:") && !strings.HasPrefix(lines[i], "  ") {
			return pystr.Head(lines[i], 300), nil
		}
	}
	if len(lines) > 0 {
		return pystr.Head(lines[len(lines)-1], 300), nil
	}
	return "", nil
}

// ChecksUnit is checks_unit: tinyguy-checks-<unix>_<name>.service ("_": as clone_unit).
func ChecksUnit(unix, name string) string { return "tinyguy-checks-" + unix + "_" + name + ".service" }
