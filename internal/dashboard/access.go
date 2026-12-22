// Package dashboard is Tiny Guy's dashboard (dashboard/server.py): projects, people's
// copies, and the access check for the web terminals.
//
// It listens on a Unix socket only the edge Caddy (root) can open, which is the only thing
// in front of it. Who may use it is decided by Tailscale identity, not a password: /auth
// asks tailscaled who owns the connecting tailnet address (`tailscale whois`), then looks
// the login up in the user list (internal/users). Members get their own account; admins
// also the admin pages and the admin terminal; invited people only the welcome wizard (see
// PathRules). /auth tells Caddy who it is in X-Tailnet-User, X-Tinyguy-User (Linux
// account) and X-Tinyguy-Role, which it copies onto the request.
//
// The foundation's files here are the access rules (access.go, identity.go), /auth
// (auth.go) and the server's plumbing (server.go: routes, responses, the helper call, the
// API entry, static files, the socket). The "dashboard-server" unit owns every other file
// in this package: the routes themselves, the live-help hub, /api/state, plugins' panels
// and files, the docs, the settings page and seed uploads.
package dashboard

import (
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/users"
)

// StaticAsset are the suffixes an invited person may still load (the wizard's page needs
// them).
var StaticAsset = []string{".css", ".js", ".svg", ".png", ".ico", ".webmanifest"}

// PathRule is one entry of PathRules: a path prefix and the roles that may open it.
type PathRule struct {
	Prefix string
	Roles  []string
}

// PathRules say which paths each role may open. First match wins. "invited" people see
// only the welcome wizard and what its page needs.
var PathRules = []PathRule{
	{"/admin", []string{"admin"}}, // the Users page (/admin), and /admin/system's redirect to /settings
	{"/api/admin", []string{"admin"}},
	{"/term-admin", []string{"admin"}}, // the admin terminal (admin_account)
	{"/term-watch", []string{"admin"}}, // watching someone's terminal (read-only attach)
	{"/api/impersonate", []string{"admin"}},
	{"/printers", []string{"admin", "member"}}, // the Printers page
	{"/changes", []string{"admin", "member"}},  // a copy's Changes page
	{"/settings", []string{"admin", "member"}}, // Settings: Personal for everyone, the System tabs for admins
	{"/plugins", []string{"admin", "member"}},  // plugins' panel files and copies' files (sandboxed), a panel's own page
	{"/welcome", []string{"invited", "admin", "member"}},
	{"/docs", []string{"invited", "admin", "member"}},        // the documentation (the ☰ menu's only page for invited people)
	{"/api/version", []string{"invited", "admin", "member"}}, // the version at the foot of the ☰ menu
	{"/api/welcome", []string{"invited", "admin", "member"}},
	{"/api/whoami", []string{"invited", "admin", "member"}},
}

// AuthRoutes are the routes Caddy names on /auth (?route=).
var AuthRoutes = map[string]bool{"dashboard": true, "term-admin": true, "term-watch": true, "term": true, "site": true}

// APIRole is what /auth answers as X-Tinyguy-Role for the API and MCP: a tailnet device,
// nobody yet; the API token decides who it is (internal/apiv1). The dashboard serves
// nothing else to it.
const APIRole = "api"

// RealIdentityPaths always use the admin's own identity, also while they act as someone.
// A scan and the kept scans are the admin's own (a scan is kept for the person who made it).
var RealIdentityPaths = []string{"/api/impersonate", "/admin", "/api/admin", "/term-admin", "/term-watch",
	"/api/scan", "/api/scans"}

// IsAPIPath reports /api/v1/... and /mcp, in the form Caddy routes on (CanonicalPath):
// /auth and the dashboard decide this from the same text.
func IsAPIPath(p string) bool {
	p = CanonicalPath(p)
	return p == "/api/v1" || p == "/api/v1/" || p == "/mcp" || p == "/mcp/" ||
		strings.HasPrefix(p, "/api/v1/") || strings.HasPrefix(p, "/mcp/")
}

// ContentLength is Content-Length as a number; -1 when it isn't one (the caller refuses
// the request).
func ContentLength(v string) int64 {
	if v == "" {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// CanonicalPath is the path as Caddy routes it: %-escapes decoded, lower case, // and /./
// and /../ resolved. Every access decision uses this form, so a path spelled /TERM-ADMIN/
// or /%74erm-admin/ is judged as /term-admin/.
func CanonicalPath(raw string) string {
	// Not url.Parse: it reads a leading // as a host name ("//term-admin/" -> host).
	if raw == "" {
		raw = "/"
	}
	p := strings.SplitN(strings.SplitN(raw, "?", 2)[0], "#", 2)[0]
	if p == "" {
		p = "/"
	}
	p = strings.ToLower(unquote(p))
	trailing := strings.HasSuffix(p, "/") && p != "/"
	p = posixNormpath("/" + strings.TrimLeft(p, "/"))
	if p == "." || p == "//" {
		p = "/"
	} else {
		p = strings.ReplaceAll(p, "//", "/")
	}
	if trailing && p != "/" {
		return p + "/"
	}
	return p
}

// unquote is urllib's unquote: %XX escapes decoded (invalid UTF-8 replaced); a '%' that
// isn't an escape stays as it is.
func unquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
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
	return strings.ToValidUTF8(string(b), "�")
}

// posixNormpath is posixpath.normpath for an absolute path: "." and ".." resolved,
// repeated slashes collapsed, except that a path starting with exactly two slashes keeps
// them (POSIX leaves "//" to the system).
func posixNormpath(p string) string {
	if p == "" {
		return "."
	}
	initial := 0
	if strings.HasPrefix(p, "/") {
		initial = 1
		if strings.HasPrefix(p, "//") && !strings.HasPrefix(p, "///") {
			initial = 2
		}
	}
	var out []string
	for _, comp := range strings.Split(p, "/") {
		if comp == "" || comp == "." {
			continue
		}
		if comp != ".." || (initial == 0 && len(out) == 0) || (len(out) > 0 && out[len(out)-1] == "..") {
			out = append(out, comp)
		} else if len(out) > 0 {
			out = out[:len(out)-1]
		}
	}
	res := strings.Join(out, "/")
	if initial > 0 {
		res = strings.Repeat("/", initial) + res
	}
	if res == "" {
		return "."
	}
	return res
}

// PathAllowed reports whether role may open p.
func PathAllowed(role, p string) bool {
	p = CanonicalPath(p)
	for _, r := range PathRules {
		if p == r.Prefix || strings.HasPrefix(p, r.Prefix+"/") || strings.HasPrefix(p, r.Prefix+"?") {
			return contains(r.Roles, role)
		}
	}
	if role == "invited" {
		for _, s := range StaticAsset {
			if strings.HasSuffix(p, s) {
				return true
			}
		}
		return false
	}
	return role == "admin" || role == "member"
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// HasTerminal says whether this account has a web terminal: the admin account's
// (tinyguy-term), or a person's own (tinyguy-term@<account>): a regular account, uid
// 1001-1299 (never a system account). Caddy finds the terminal's socket from the account
// name.
func HasTerminal(unix, adminAccount string) bool {
	if unix == "" {
		return false
	}
	if unix == adminAccount {
		return true
	}
	p, err := pwd.ByName(unix)
	if err != nil {
		return false
	}
	return p.UID > 1000 && p.UID < 1300
}

// SameOrigin: a request with an Origin header must come from this dashboard's own page.
// It stops other web pages open in the same browser from driving the terminal
// (cross-site WebSocket hijacking): the tailnet check alone would let them in, since they
// run on an allowed device.
func SameOrigin(origin, host string) bool {
	if origin == "" {
		return true // not a browser cross-origin request (e.g. navigation, curl)
	}
	if host == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, host)
}

// Access is who gets in and as whom: the user list and the machine account, re-read every
// few seconds, so `dev users ...` and config changes apply without a restart.
type Access struct {
	Identity     *Identity
	LoadConfig   func() (*config.Config, error)
	LoadRegistry func() (*users.Registry, error)
	Me           string // the account the dashboard runs as (the machine account without a config)

	mu     sync.Mutex
	at     time.Time
	admin  string
	reg    *users.Registry
	cached bool
}

// AccessTTL is how long Access keeps what it read.
const AccessTTL = 3 * time.Second

// NewAccess reads this machine's config and user list.
func NewAccess(id *Identity) *Access {
	return &Access{Identity: id, LoadConfig: config.Load,
		LoadRegistry: func() (*users.Registry, error) { return users.Load("") }, Me: os.Getenv("USER")}
}

// Settings is (admin_account, the user list), at most AccessTTL old.
func (a *Access) Settings() (string, *users.Registry) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.cached || time.Since(a.at) > AccessTTL {
		admin := a.Me // the account the dashboard runs as is the machine account
		if c, err := a.LoadConfig(); err == nil {
			admin = c.AdminAccount
		}
		reg, err := a.LoadRegistry()
		if err != nil {
			logf("ERROR user list unreadable, nobody but the owner gets in: %s", err)
			reg = &users.Registry{}
		}
		a.admin, a.reg, a.at, a.cached = admin, reg, time.Now(), true
	}
	return a.admin, a.reg
}

// AdminAccount is the machine account.
func (a *Access) AdminAccount() string {
	admin, _ := a.Settings()
	return admin
}

// Decide is (access, whois, admin_account) for this client and requested path.
func (a *Access) Decide(ip, p string) (users.Access, *Whois, string) {
	admin, reg := a.Settings()
	if addr, ok := normalizeIP(ip); ok && a.Identity.OwnAddresses()[addr] {
		return users.Access{Reason: "connections from this machine itself aren't accepted here"}, nil, admin
	}
	ok, who, why := a.Identity.Check(ip)
	if !ok {
		return users.Access{Reason: why}, who, admin
	}
	// The machine's owner counts only until an admin is listed (users.Decide); asking
	// tailscale is a process, so it is asked only then.
	owner := ""
	if !reg.HasActiveAdmin() {
		owner = a.Identity.Owner()
	}
	acc := users.Decide(who.Login, reg, owner, admin)
	if acc.Allowed && !PathAllowed(acc.Role, p) {
		acc = users.Access{Login: acc.Login, Unix: acc.Unix, Role: acc.Role, Reason: acc.Role + " may not open " + p}
	}
	return acc, who, admin
}
