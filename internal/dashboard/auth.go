package dashboard

import (
	"log/slog"
	"net/url"
	"regexp"
	"strings"

	"github.com/treehousetim/tinyguy/internal/users"
)

func warnf(format string, a ...any) { slog.Warn(sprintf(format, a...)) }

// Target is an active person, by login or account name (whom an admin watches), or nil.
func (s *Server) Target(loginOrUnix string) *Impersonation {
	reg, err := s.Access.LoadRegistry()
	if err != nil {
		return nil
	}
	key := strings.ToLower(loginOrUnix)
	for _, u := range reg.Users {
		if u.Status == "active" && (key == strings.ToLower(u.Login) || key == u.Unix) {
			return &Impersonation{u.Login, u.Unix, u.Role}
		}
	}
	return nil
}

var argEscapes = regexp.MustCompile(`(?i)%(3d|26)`)

// auth is /auth: the forward_auth target for every dashboard, terminal and copy-site
// request. 204 with who it is (X-Tailnet-User, X-Tailnet-Device, X-Tinyguy-User,
// X-Tinyguy-Role, and X-Tinyguy-Actor while an admin views as someone), or a 403.
func (s *Server) auth(c *Ctx) {
	ip := c.ClientIP()
	host := c.Header("X-Forwarded-Host")
	if host == "" {
		host = c.R.Host
	}
	q := c.R.URL.Query()
	routes := q["route"]
	route := ""
	if len(routes) > 0 {
		route = routes[0]
	}
	// Caddy sets exactly one route on every /auth call; anything else didn't come from it.
	if len(routes) != 1 || !AuthRoutes[route] {
		warnf("refused %s: /auth without a known route (%q)", ip, c.R.URL.RequestURI())
		c.Refuse("Not allowed.\n")
		return
	}
	// A copy site's route is only for copy-site names (<copy>-<person>.<domain>), never the
	// dashboard's.
	if route == "site" && !s.IsSiteHost(host) {
		warnf("refused %s: route=site for %s", ip, host)
		c.Refuse("Not allowed.\n")
		return
	}
	// Copy sites may call each other from the browser (their own CORS rules apply); the
	// dashboard and terminals accept only their own origin.
	if route != "site" && !SameOrigin(c.Header("Origin"), host) {
		warnf("refused %s: cross-origin request from %s", ip, c.Header("Origin"))
		c.Refuse("Cross-origin request refused.\n")
		return
	}
	// The path the browser asked for (Caddy's forward_auth passes it along), in the form
	// Caddy routes on; and, from the terminal routes, which terminal it is.
	fwdURI := c.Header("X-Forwarded-Uri")
	if fwdURI == "" {
		fwdURI = "/"
	}
	p := CanonicalPath(fwdURI)
	if route == "dashboard" && IsAPIPath(p) {
		s.authAPI(c, ip)
		return
	}
	switch {
	case route == "term-admin":
		p = "/term-admin/"
	case route == "term-watch":
		p = "/term-watch/"
	case route == "term" && !strings.HasPrefix(p, "/term"):
		p = "/term/"
	case route == "site": // a copy's site: any set-up person, no page rules
		p = "/"
	}
	acc, who, admin := s.Access.Decide(ip, p)
	if !acc.Allowed {
		login := acc.Login
		if login == "" {
			login = "?"
		}
		warnf("refused %s (%s) %s: %s", ip, login, p, acc.Reason)
		msg := "Not allowed: " + acc.Reason + ".\n"
		if acc.Login != "" && acc.Reason == "not on this machine's user list" {
			msg += "\nYou're signed in to Tailscale as " + acc.Login + ". Ask an admin to invite that login.\n"
		}
		if acc.Role == "invited" { // invited, but not set up yet: only their link opens
			h := c.R.Host
			if h == "" {
				h = "this-server"
			}
			msg = "You're invited (" + acc.Login + "), but your account isn't set up yet.\n\n" +
				"Open the link from your invitation: it looks like\n" +
				"  https://" + h + "/welcome?code=...\n" +
				"and walks you through the setup. Lost it, or it expired? Ask an admin for a new one.\n"
		}
		c.Refuse(msg)
		return
	}
	device := ""
	if who != nil {
		device = who.Device
	}
	headers := map[string]string{"X-Tailnet-User": acc.Login, "X-Tailnet-Device": device,
		"X-Tinyguy-User": acc.Unix, "X-Tinyguy-Role": acc.Role}
	if route == "site" {
		if acc.Role != "admin" && acc.Role != "member" {
			c.Refuse("Not allowed.\n")
			return
		}
		c.Send(204, nil, "text/plain", headers)
		return
	}
	uri, _ := url.Parse(fwdURI)
	if uri == nil {
		uri = &url.URL{}
	}
	if strings.HasPrefix(p, "/term-watch") {
		// Watching someone: their own terminal (ttyd as them), read-only attach only. Exactly
		// one arg, so ttyd can't be handed a second one this check didn't see.
		if strings.Count(uri.RawQuery, "arg=") > 1 || argEscapes.MatchString(uri.RawQuery) {
			c.Refuse("Not allowed.\n")
			return
		}
		wq, _ := url.ParseQuery(uri.RawQuery)
		var t *Impersonation
		if acc.Role == "admin" {
			t = s.Target(wq.Get("u"))
		}
		if t == nil || !strings.HasPrefix(wq.Get("arg"), "~watch:") {
			c.Refuse("Not allowed.\n")
			return
		}
		headers["X-Tinyguy-User"] = t.Unix
		c.Send(204, nil, "text/plain", headers)
		return
	}
	var imp *Impersonation
	if acc.Role == "admin" && s.Hub != nil {
		imp = s.Hub.Impersonating(acc.Login)
	}
	if imp != nil && !realIdentity(p) {
		// View as: everything else is theirs (their copies, their terminal, their role).
		if !PathAllowed(imp.Role, p) {
			c.Refuse("Not allowed while viewing as someone.\n")
			return
		}
		headers["X-Tailnet-User"], headers["X-Tinyguy-User"], headers["X-Tinyguy-Role"] = imp.Login, imp.Unix, imp.Role
		headers["X-Tinyguy-Actor"] = acc.Login
		acc = users.Access{Allowed: true, Login: imp.Login, Unix: imp.Unix, Role: imp.Role, Reason: "viewing as"}
	}
	// /term-admin is admins only (PathRules) and Caddy's route to it is fixed; /term goes to
	// the socket of X-Tinyguy-User's own terminal.
	if strings.HasPrefix(p, "/term-admin") && acc.Role != "admin" {
		c.Refuse("Not allowed.\n")
		return
	}
	if strings.HasPrefix(p, "/term") && !strings.HasPrefix(p, "/term-admin") && !HasTerminal(acc.Unix, admin) {
		c.Refuse("No terminal for this account yet.\n")
		return
	}
	c.Send(204, nil, "text/plain", headers)
}

func realIdentity(p string) bool {
	for _, r := range RealIdentityPaths {
		if p == r || strings.HasPrefix(p, r+"/") {
			return true
		}
	}
	return false
}

// authAPI is /auth for /api/v1 and /mcp: a device on the tailnet (tailscale whois knows its
// address; not this machine itself), whoever its login is. No person's identity goes with
// it: X-Tinyguy-Role is APIRole, and the dashboard takes the caller from the API token
// alone.
func (s *Server) authAPI(c *Ctx, ip string) {
	if a, ok := normalizeIP(ip); ok && s.Identity.OwnAddresses()[a] {
		c.Refuse("Not allowed: connections from this machine itself aren't accepted here.\n")
		return
	}
	ok, who, why := s.Identity.Check(ip)
	if !ok {
		warnf("refused %s (API): %s", ip, why)
		c.Refuse("Not allowed: " + why + ".\n")
		return
	}
	device := ""
	if who != nil {
		device = who.Device
	}
	c.Send(204, nil, "text/plain", map[string]string{"X-Tailnet-User": "", "X-Tailnet-Device": device,
		"X-Tinyguy-User": "", "X-Tinyguy-Role": APIRole})
}
