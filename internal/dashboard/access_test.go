package dashboard

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/users"
)

func TestPathRules(t *testing.T) {
	yes := [][2]string{{"admin", "/admin/users"}, {"admin", "/term-admin/"}, {"member", "/term/"}, {"member", "/api/state"},
		{"invited", "/welcome"}, {"invited", "/style.css"}, {"member", "/administrator"}, {"invited", "/docs/users"},
		{"invited", "/api/version"}, {"invited", "/nav.js"}}
	no := [][2]string{{"member", "/admin/users"}, {"member", "/term-admin/"}, {"member", "/api/admin/users"},
		{"invited", "/"}, {"invited", "/term/"}, {"invited", "/api/state"}, {"invited", "/administrator"},
		{"invited", "/api/printers"}, {"invited", "/api/upgrade"}}
	for _, path := range []string{"/settings", "/settings/", "/SETTINGS", "/%73ettings", "/settings.html", "/printers", "/%70rinters", "/changes"} {
		yes = append(yes, [2]string{"admin", path}, [2]string{"member", path})
		no = append(no, [2]string{"invited", path})
	}
	for _, c := range yes {
		if !PathAllowed(c[0], c[1]) {
			t.Error("refused", c)
		}
	}
	for _, c := range no {
		if PathAllowed(c[0], c[1]) {
			t.Error("allowed", c)
		}
	}
}

func TestCanonicalPath(t *testing.T) {
	for raw, want := range map[string]string{"/": "/", "/A/b/": "/a/b/", "//x//y": "/x/y", "/a/../b": "/b",
		"/%2e%2e/term-admin": "/term-admin", "/x?y=1": "/x", "": "/", "/term%2Dadmin/": "/term-admin/", "/./term-admin": "/term-admin"} {
		if got := CanonicalPath(raw); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
}

func TestSameOrigin(t *testing.T) {
	if !SameOrigin("", "tinyguy:8800") || !SameOrigin("http://tinyguy:8800", "tinyguy:8800") ||
		!SameOrigin("http://TinyGuy:8800", "tinyguy:8800") || SameOrigin("https://evil.example", "tinyguy:8800") ||
		SameOrigin("http://tinyguy:8801", "tinyguy:8800") || SameOrigin("http://tinyguy:8800", "") {
		t.Fatal("same origin")
	}
}

type fakeHub struct{ imp map[string]*Impersonation }

func (h *fakeHub) Saw(string)                                {}
func (h *fakeHub) Impersonating(admin string) *Impersonation { return h.imp[admin] }

var table = map[string]*Whois{
	"100.64.0.1": {Login: "alice@example.com", Device: "mac"},
	"100.64.0.2": {Login: "pat@example.com", Device: "phone"},
	"100.64.0.3": {Login: "stranger@x.org", Device: "laptop"},
	"100.64.0.9": {Login: "alice@example.com", Device: "the-box"},
}

func testServer(t *testing.T) (*Server, *fakeHub) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "passwd"), []byte("pat:x:1001:1001::/home/pat:/bin/bash\nalice:x:1002:1002::/home/alice:/bin/bash\n"), 0o644)
	os.WriteFile(filepath.Join(d, "group"), []byte("pat:x:1001:\n"), 0o644)
	oldP, oldG := pwd.PasswdFile, pwd.GroupFile
	pwd.PasswdFile, pwd.GroupFile = filepath.Join(d, "passwd"), filepath.Join(d, "group")
	t.Cleanup(func() { pwd.PasswdFile, pwd.GroupFile = oldP, oldG })
	id := &Identity{WhoisFn: func(ip string) *Whois { return table[ip] }, OwnerFn: func() string { return "alice@example.com" }}
	id.SetOwnAddresses("100.64.0.9")
	reg := &users.Registry{Users: []*users.User{{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"},
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"}}}
	acc := &Access{Identity: id, Me: "tinyguy",
		LoadConfig:   func() (*config.Config, error) { return config.Parse(map[string]any{"domain": "example.com"}, nil, nil) },
		LoadRegistry: func() (*users.Registry, error) { return reg, nil }}
	s := NewServer(id, acc)
	s.SetSiteNames("example.com", "tinyguy.example.com")
	hub := &fakeHub{imp: map[string]*Impersonation{}}
	s.Hub = hub
	return s, hub
}

func auth(s *Server, ip, uri, route, host string) *httptest.ResponseRecorder {
	target := "/auth"
	if route != "" {
		target += "?route=" + route
	}
	r := httptest.NewRequest("GET", target, nil)
	r.Header.Set("X-Forwarded-For", ip)
	r.Header.Set("X-Forwarded-Uri", uri)
	r.Header.Set("X-Forwarded-Host", host)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestRoles(t *testing.T) {
	s, _ := testServer(t)
	const host = "tinyguy.example.com"
	w := auth(s, "100.64.0.1", "/admin/users", "dashboard", host)
	if w.Code != 204 || w.Header().Get("X-Tinyguy-User") != "alice" || w.Header().Get("X-Tinyguy-Role") != "admin" {
		t.Fatal(w.Code, w.Header())
	}
	w = auth(s, "100.64.0.2", "/", "dashboard", host)
	if w.Code != 204 || w.Header().Get("X-Tinyguy-User") != "pat" || w.Header().Get("X-Tinyguy-Role") != "member" {
		t.Fatal(w.Code, w.Header())
	}
	if auth(s, "100.64.0.2", "/term-admin/", "dashboard", host).Code != 403 {
		t.Fatal("member to term-admin")
	}
	w = auth(s, "100.64.0.3", "/", "dashboard", host)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "stranger@x.org") {
		t.Fatal("tells them which login to get invited", w.Body.String())
	}
	w = auth(s, "100.64.0.9", "/", "dashboard", host)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "this machine itself") {
		t.Fatal("the machine itself", w.Body.String())
	}
}

func TestMemberCantReachAdminBySpelling(t *testing.T) {
	s, _ := testServer(t)
	const host = "tinyguy.example.com"
	for _, uri := range []string{"/TERM-ADMIN/", "/Term-Admin/?arg=~home", "/%74erm-admin/", "/term%2Dadmin/", "//term-admin/",
		"/x/../term-admin/", "/./term-admin", "/API/ADMIN/users", "/api/%61dmin/users", "/ADMIN"} {
		if w := auth(s, "100.64.0.2", uri, "dashboard", host); w.Code != 403 {
			t.Error(uri, w.Code)
		}
	}
	if auth(s, "100.64.0.2", "/anything", "term-admin", host).Code != 403 {
		t.Fatal("the terminal route decides")
	}
	if auth(s, "100.64.0.1", "/TERM-ADMIN/", "term-admin", host).Code != 204 {
		t.Fatal("admins still get in")
	}
	if auth(s, "100.64.0.1", "/term-watch/?u=pat&arg=~watch:x&arg=~home", "term-watch", host).Code != 403 {
		t.Fatal("a second arg ttyd would see")
	}
}

func TestWatchAndViewAs(t *testing.T) {
	s, hub := testServer(t)
	const host = "tinyguy.example.com"
	if w := auth(s, "100.64.0.1", "/term-watch/?u=pat&arg=~watch:claude-web", "dashboard", host); w.Code != 204 || w.Header().Get("X-Tinyguy-User") != "pat" {
		t.Fatal("watch", w.Code)
	}
	for _, c := range [][2]string{{"100.64.0.1", "/term-watch/?u=pat&arg=web"}, {"100.64.0.1", "/term-watch/?u=nobody&arg=~watch:home"},
		{"100.64.0.2", "/term-watch/?u=alice&arg=~watch:home"}} {
		if auth(s, c[0], c[1], "dashboard", host).Code != 403 {
			t.Error("watch allowed", c)
		}
	}
	hub.imp["alice@example.com"] = &Impersonation{"pat@example.com", "pat", "member"}
	w := auth(s, "100.64.0.1", "/", "dashboard", host)
	if w.Header().Get("X-Tailnet-User") != "pat@example.com" || w.Header().Get("X-Tinyguy-User") != "pat" ||
		w.Header().Get("X-Tinyguy-Actor") != "alice@example.com" {
		t.Fatal("view as", w.Header())
	}
	if w := auth(s, "100.64.0.1", "/term/?arg=~home", "dashboard", host); w.Code != 204 || w.Header().Get("X-Tinyguy-User") != "pat" {
		t.Fatal("their terminal", w.Code)
	}
	if w := auth(s, "100.64.0.1", "/admin/users", "dashboard", host); w.Header().Get("X-Tinyguy-User") != "alice" || w.Header().Get("X-Tinyguy-Actor") != "" {
		t.Fatal("the admin's own pages stay theirs")
	}
	for _, p := range []string{"/api/scan", "/api/scans", "/api/scans?all=1", "/api/scans/scan-20261212-101010.pdf"} {
		if w := auth(s, "100.64.0.1", p, "dashboard", host); w.Header().Get("X-Tailnet-User") != "alice@example.com" ||
			w.Header().Get("X-Tinyguy-Actor") != "" {
			t.Fatal("a scan and the kept scans are the admin's own", p, w.Header())
		}
	}
}

func TestRoutesAndSites(t *testing.T) {
	s, _ := testServer(t)
	for _, route := range []string{"", "nonsense", "site&route=dashboard"} {
		if auth(s, "100.64.0.2", "/", route, "tinyguy.example.com").Code != 403 {
			t.Error("route", route)
		}
	}
	if auth(s, "100.64.0.2", "/admin", "site", "tinyguy.example.com").Code != 403 ||
		auth(s, "100.64.0.2", "/admin", "site", "a.b.example.com").Code != 403 {
		t.Fatal("site route on other names")
	}
	if w := auth(s, "100.64.0.2", "/any/page?x=1", "site", "web-pat.example.com"); w.Code != 204 || w.Header().Get("X-Tinyguy-User") != "pat" {
		t.Fatal("copy site", w.Code)
	}
	if auth(s, "100.64.0.3", "/", "site", "web-pat.example.com").Code != 403 {
		t.Fatal("not invited")
	}
	r := httptest.NewRequest("GET", "/auth?route=dashboard", nil)
	r.Header.Set("X-Forwarded-For", "100.64.0.3")
	r.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 403 || !strings.HasPrefix(w.Body.String(), "<!doctype html>") || w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatal("a small page for a browser", w.Body.String())
	}
}

func TestAPIEntryAndStatic(t *testing.T) {
	s, _ := testServer(t)
	s.Static = t.TempDir()
	os.WriteFile(filepath.Join(s.Static, "index.html"), []byte("<p>hi"), 0o644)
	os.WriteFile(filepath.Join(s.Static, "app.js"), []byte("1"), 0o644)
	get := func(path string, hdr map[string]string) *http.Response {
		r := httptest.NewRequest("GET", path, nil)
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Result()
	}
	resp := get("/", nil)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(b) != "<p>hi" || resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatal(resp.StatusCode, string(b))
	}
	if resp := get("/app.js", nil); resp.Header.Get("Content-Type") != "text/javascript; charset=utf-8" {
		t.Fatal(resp.Header.Get("Content-Type"))
	}
	if get("/../../etc/passwd", nil).StatusCode != 404 || get("/nope.html", nil).StatusCode != 404 {
		t.Fatal("outside the folder")
	}
	if resp := get("/api/state", map[string]string{"X-Tinyguy-Role": APIRole}); resp.StatusCode != 403 {
		t.Fatal("an API caller gets nothing else", resp.StatusCode)
	}
	old := APIDispatch
	APIDispatch = func(method, raw string, h http.Header, body []byte) (int, any) {
		return 401, map[string]any{"error": map[string]any{"code": "unauthorized"}}
	}
	defer func() { APIDispatch = old }()
	if resp := get("/api/v1/copies", nil); resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") != `Bearer realm="tinyguy"` {
		t.Fatal("API", resp.StatusCode)
	}
}

// tests/test_core.py MultiUserHttpTests: the parts of the /auth cases above not yet covered.

func TestWatchRouteAdminsReadOnlyOnly(t *testing.T) {
	s, _ := testServer(t)
	const host = "tinyguy.example.com"
	if w := auth(s, "100.64.0.1", "/term-watch/ws?u=pat&arg=~watch:home", "dashboard", host); w.Code != 204 || w.Header().Get("X-Tinyguy-User") != "pat" {
		t.Fatal("its WebSocket too", w.Code)
	}
	if w := auth(s, "100.64.0.1", "/term-watch/?u=pat&arg=~watch:claude-web", "term-watch", host); w.Code != 204 || w.Header().Get("X-Tinyguy-User") != "pat" {
		t.Fatal("the term-watch route", w.Code)
	}
	if auth(s, "100.64.0.1", "/term-watch/?u=pat&arg=web", "term-watch", host).Code != 403 {
		t.Fatal("not a watch: full access")
	}
}

func TestViewAsWithTheLiveHub(t *testing.T) {
	s, _ := testServer(t)
	hub := NewLiveHub(nil)
	s.Hub = hub
	const host = "tinyguy.example.com"
	hub.Impersonate("alice@example.com", Impersonation{"pat@example.com", "pat", "member"})
	w := auth(s, "100.64.0.1", "/", "dashboard", host)
	if w.Header().Get("X-Tailnet-User") != "pat@example.com" || w.Header().Get("X-Tinyguy-User") != "pat" ||
		w.Header().Get("X-Tinyguy-Role") != "member" || w.Header().Get("X-Tinyguy-Actor") != "alice@example.com" {
		t.Fatal("view as", w.Header())
	}
	if w := auth(s, "100.64.0.1", "/admin/users", "dashboard", host); w.Header().Get("X-Tinyguy-User") != "alice" || w.Header().Get("X-Tinyguy-Actor") != "" {
		t.Fatal("the admin's own pages stay theirs")
	}
	if w := auth(s, "100.64.0.2", "/", "dashboard", host); w.Header().Get("X-Tinyguy-User") != "pat" || w.Header().Get("X-Tinyguy-Actor") != "" {
		t.Fatal("pat isn't affected", w.Header())
	}
	if acting, _ := hub.Presence("pat").Get("acting"); len(acting.([]string)) != 1 || acting.([]string)[0] != "alice@example.com" {
		t.Fatal("and is told", acting)
	}
	hub.StopImpersonating("alice@example.com")
	if w := auth(s, "100.64.0.1", "/", "dashboard", host); w.Header().Get("X-Tinyguy-User") != "alice" || w.Header().Get("X-Tinyguy-Actor") != "" {
		t.Fatal("back to themselves", w.Header())
	}
}

func TestAgentTerminal(t *testing.T) {
	s, _ := testServer(t)
	const host = "tinyguy.example.com"
	// pat's account is a regular one (uid 1001 in the test passwd file): it has a terminal.
	for _, uri := range []string{"/term/?arg=web&arg=agy", "/term/?arg=~signin:codex"} { // copy + agent; sign-in, own home
		if w := auth(s, "100.64.0.2", uri, "term", host); w.Code != 204 || w.Header().Get("X-Tinyguy-User") != "pat" {
			t.Fatal(uri, w.Code, w.Body.String())
		}
	}
}

// The machine's owner is asked of tailscale (a process) only while no admin is listed.
func TestOwnerAskedOnlyBeforeAnAdmin(t *testing.T) {
	asked := 0
	id := &Identity{WhoisFn: func(ip string) *Whois { return table[ip] }, OwnerFn: func() string { asked++; return "alice@example.com" }}
	id.SetOwnAddresses("100.64.0.9")
	reg := &users.Registry{Users: []*users.User{{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"}}}
	acc := &Access{Identity: id, Me: "tinyguy",
		LoadConfig:   func() (*config.Config, error) { return config.Parse(map[string]any{"domain": "example.com"}, nil, nil) },
		LoadRegistry: func() (*users.Registry, error) { return reg, nil }}
	if a, _, _ := acc.Decide("100.64.0.1", "/"); !a.Allowed || a.Role != "admin" || asked != 0 {
		t.Fatal(a, asked)
	}
	acc2 := &Access{Identity: id, Me: "tinyguy", LoadConfig: acc.LoadConfig,
		LoadRegistry: func() (*users.Registry, error) { return &users.Registry{}, nil }}
	if a, _, _ := acc2.Decide("100.64.0.1", "/"); !a.Allowed || a.Role != "admin" || asked != 1 {
		t.Fatal("the owner, before any admin", a, asked)
	}
}

func TestChatUploadBodyIsStreamedPastTheAPILimit(t *testing.T) {
	s, _ := testServer(t)
	old := APIUpload
	defer func() { APIUpload = old }()
	var got string
	var size int64
	APIUpload = func(token string, body io.Reader, length int64) (int, any) {
		n, _ := io.Copy(io.Discard, body)
		got, size = token, n
		return 200, map[string]any{"sessions": 1}
	}
	big := strings.NewReader(strings.Repeat("x", int(APIMaxBody)*4))
	put := func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, big)
		r.Header.Set("Content-Length", strconv.Itoa(big.Len()))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	if w := put("PUT", "/api/v1/chat-import/abc123"); w.Code != 200 || got != "abc123" || size != APIMaxBody*4 {
		t.Fatal(w.Code, got, size)
	}
	// anything else under /api/v1 keeps the limit
	big.Seek(0, io.SeekStart)
	if w := put("PUT", "/api/v1/copies/app"); w.Code != 413 {
		t.Fatal(w.Code)
	}
}
