package dashboard

// The dashboard's own routes (tests/test_core.py's HttpTests and MultiUserHttpTests beyond
// /auth, HubTests, WatchPollLoopTests, SeedUploadHttpTests; tests/test_lists.py's
// StateTests and StateHttpTests; tests/test_plugins.py's dashboard parts).

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/agentjob"
	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/cleanup"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dnsjob"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/pluginjob"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/plugins/plugintest"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/scans"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/upgrade"
	"github.com/treehousetim/tinyguy/internal/users"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	r := testenv.Root
	plugins.Root, plugins.State, plugins.Index = filepath.Join(r, "plugins"), filepath.Join(r, "plugins.json"), filepath.Join(r, "plugins-index.json")
	pluginjob.Job = filepath.Join(r, "plugins-job.json")
	agents.VersionsPath = filepath.Join(r, "agents-versions.json")
	agentjob.State = filepath.Join(r, "agents-apply.json")
	dnsjob.State = filepath.Join(r, "dns-job.json")
	cleanup.SettingsFile = filepath.Join(r, "cleanup.json")
	upgrade.StatePath = filepath.Join(r, "upgrade.json")
	// Nothing here reaches a real helper.
	HelperRequest = func(payload map[string]any, socket string, timeout time.Duration) (helperclient.Answer, error) {
		return nil, helperclient.ErrNoHelper
	}
	code := m.Run()
	done()
	os.Exit(code)
}

var people = map[string]*Whois{
	"100.64.0.1": {Login: "alice@example.com", Device: "mac", Name: "Alice A."},
	"100.64.0.2": {Login: "pat@example.com", Device: "phone"},
	"100.64.0.3": {Login: "stranger@x.org", Device: "laptop"},
}

type fakeState struct{}

func (fakeState) Get(unix, login string) any {
	return map[string]any{"projects": []any{}, "host": nil, "generated": 0}
}

// dashServer is a dashboard with alice (admin) and pat (member), the real static pages,
// a live-help hub and a state that answers an empty list.
func dashServer(t *testing.T) (*Server, *LiveHub) {
	t.Helper()
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "passwd"), []byte("pat:x:1001:1001::/home/pat:/bin/bash\nalice:x:1002:1002::/home/alice:/bin/bash\n"), 0o644)
	os.WriteFile(filepath.Join(d, "group"), []byte("pat:x:1001:\n"), 0o644)
	oldP, oldG := pwd.PasswdFile, pwd.GroupFile
	pwd.PasswdFile, pwd.GroupFile = filepath.Join(d, "passwd"), filepath.Join(d, "group")
	t.Cleanup(func() { pwd.PasswdFile, pwd.GroupFile = oldP, oldG })
	id := &Identity{WhoisFn: func(ip string) *Whois { return people[ip] }, OwnerFn: func() string { return "alice@example.com" }}
	id.SetOwnAddresses("100.64.0.9")
	reg := &users.Registry{Users: []*users.User{{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active", Name: "Alice"},
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active", Name: "Pat"}}}
	acc := &Access{Identity: id, Me: "tinyguy",
		LoadConfig: func() (*config.Config, error) {
			return config.Parse(map[string]any{"domain": "example.com", "admin_account": "tinyguy"}, nil, nil)
		},
		LoadRegistry: func() (*users.Registry, error) { return reg, nil }}
	s := NewServer(id, acc)
	s.SetSiteNames("example.com", "tinyguy.example.com")
	hub := NewLiveHub(nil)
	Install(s, hub, fakeState{}, nil)
	return s, hub
}

func do(s *Server, method, path string, hdr map[string]string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	if body != nil {
		r.Header.Set("Content-Length", strconvItoa(len(body)))
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func strconvItoa(n int) string { return string(pyjson.MustDumps(n, pyjson.Default)) }

func get(s *Server, path string, hdr map[string]string) *httptest.ResponseRecorder {
	return do(s, "GET", path, hdr, nil)
}

func postJSON(s *Server, path string, hdr map[string]string, body any) *httptest.ResponseRecorder {
	h := map[string]string{"Content-Type": "application/json"}
	for k, v := range hdr {
		h[k] = v
	}
	return do(s, "POST", path, h, pyjson.MustDumps(body, pyjson.Default))
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatalf("not JSON (%d): %s", w.Code, w.Body.String())
	}
	return d
}

var admin = map[string]string{"X-Tinyguy-Role": "admin", "X-Tailnet-User": "alice@example.com", "X-Tinyguy-User": "alice"}
var member = map[string]string{"X-Tinyguy-Role": "member", "X-Tailnet-User": "pat@example.com", "X-Tinyguy-User": "pat"}

// fakeHelper answers the helper's requests with answer, and records them.
func fakeHelper(t *testing.T, answer func(p map[string]any) helperclient.Answer) *[]map[string]any {
	t.Helper()
	var seen []map[string]any
	old := HelperRequest
	HelperRequest = func(payload map[string]any, socket string, timeout time.Duration) (helperclient.Answer, error) {
		seen = append(seen, payload)
		return answer(payload), nil
	}
	t.Cleanup(func() { HelperRequest = old })
	return &seen
}

// ------------------------------------------------ HttpTests

func TestStateAndStatic(t *testing.T) {
	s, _ := dashServer(t)
	w := get(s, "/api/state", nil)
	if w.Code != 200 || len(decode(t, w)["projects"].([]any)) != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = get(s, "/", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "<title>tinyguy</title>") ||
		!strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatal(w.Code)
	}
}

func TestAdminPages(t *testing.T) {
	s, _ := dashServer(t)
	refRE := regexp.MustCompile(`(?:src|href)="([^"]+\.(?:js|css|svg))"`)
	for path, title := range map[string]string{"/admin": "<title>Users", "/admin/users": "<title>Users",
		"/settings": "<title>Settings", "/settings/": "<title>Settings", "/printers": "<title>Printers", "/printers/": "<title>Printers",
		"/changes": "<title>Changes", "/changes/": "<title>Changes"} {
		w := get(s, path, admin)
		if w.Code != 200 || !strings.Contains(w.Body.String(), title) {
			t.Fatal(path, w.Code)
		}
		// Scripts and styles by absolute path: /settings/'s relative "x.js" would be /settings/x.js.
		for _, m := range refRE.FindAllStringSubmatch(w.Body.String(), -1) {
			if !strings.HasPrefix(m[1], "/") || get(s, m[1], nil).Code != 200 {
				t.Fatal(path, m[1])
			}
		}
	}
}

func TestSystemPageRedirectsToSettings(t *testing.T) {
	s, _ := dashServer(t)
	for _, path := range []string{"/admin/system", "/admin/system/"} {
		w := get(s, path, admin)
		if w.Code != 302 || w.Header().Get("Location") != "/settings?tab=machine" || w.Body.Len() != 0 {
			t.Fatal(path, w.Code)
		}
	}
	if PathAllowed("member", "/admin/system") {
		t.Fatal("a member's old link: refused, as before")
	}
}

func TestSettingsForAnAdminAndForAMember(t *testing.T) {
	s, _ := dashServer(t)
	links := regexp.MustCompile(`(?m)^ {8}<a href="#([a-z]+)">([^<]+)</a>$`)
	pages := regexp.MustCompile(`<div class="settings-page[^>]* data-page="([a-z]+)" data-label="([^"]+)" hidden>`)
	listed := func(re *regexp.Regexp, body string) string {
		var got []string
		for _, m := range re.FindAllStringSubmatch(body, -1) {
			got = append(got, m[1]+"="+m[2])
		}
		return strings.Join(got, " ")
	}
	personal := "commits=Git and Claude github=GitHub secrets=Secrets access=SSH keys and API tokens mcp=MCP"
	w := get(s, "/settings", admin)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "<h1>Settings</h1>") {
		t.Fatal(w.Code)
	}
	want := personal + " machine=Overview catalog=Catalog capacity=Memory and disk restarts=Updates and restarts upgrades=Tiny Guy upgrades" +
		" dns=DNS and certificates mail=Email logins=SSH logins agents=Agents plugins=Plugins"
	if got := listed(links, body); got != want {
		t.Fatal("the menu:", got)
	}
	if got := listed(pages, body); got != want {
		t.Fatal("the pages:", got)
	}
	for _, part := range []string{`id="settings-nav"`, `id="github"`, `id="doppler"`, `id="secrets"`, `id="git"`, `id="claude"`, `id="ptab-commits"`, `id="ptab-github"`, `id="ptab-secrets"`, `id="ptab-access"`,
		`id="machine-card"`, `id="plugins-card"`, "/system.js", "/settings.js", "/admin-plugins.js", "/personal.js", `id="catalog-card"`, "/catalog.js"} {
		if !strings.Contains(body, part) {
			t.Fatal("admin page without", part)
		}
	}
	// A member (and anyone the role header doesn't name an admin): the Personal sections
	// alone, without the Machine pages, their menu or their scripts, whatever the address.
	for _, c := range [][2]string{{"/settings", "member"}, {"/settings", ""}, {"/settings.html", "member"}, {"/SETTINGS.html", "member"}} {
		w := get(s, c[0], map[string]string{"X-Tinyguy-Role": c[1]})
		if w.Code == 404 { // /SETTINGS.html: only where the file system ignores case
			continue
		}
		body := w.Body.String()
		if w.Code != 200 {
			t.Fatal(c, w.Code)
		}
		for _, part := range []string{`id="settings-nav"`, `id="github"`, `id="doppler"`, `id="secrets"`, `id="git"`, `id="claude"`, `id="ptab-commits"`, `id="ptab-github"`, `id="ptab-secrets"`, `id="ptab-access"`,
			"/github.js", "/doppler.js", "/secrets.js", "/settings.js", "/personal.js", "/accounts.js", "/nav.js"} {
			if !strings.Contains(body, part) {
				t.Fatal(c, "without", part)
			}
		}
		if got := listed(links, body); got != personal || listed(pages, body) != personal {
			t.Fatal(c, got)
		}
		for _, part := range []string{"settings-nav-machine", "machine-card", "plugins-card", "system.js", "admin-",
			"catalog-card", "catalog.js", "plugins.js", "reboot.js", "<!-- admin", "<!-- /admin"} {
			if strings.Contains(body, part) {
				t.Fatal(c, "with", part)
			}
		}
		if strings.Count(body, "<main") != strings.Count(body, "</main>") {
			t.Fatal(c, "unbalanced <main>")
		}
	}
}

func TestEveryPageHasTheMenu(t *testing.T) {
	s, _ := dashServer(t)
	navRE := regexp.MustCompile(`<script src=["]?/?nav\.js`)
	for _, path := range []string{"/", "/admin", "/settings", "/printers", "/welcome", "/docs", "/docs/users"} {
		w := get(s, path, nil)
		want := `id="nav-btn"`
		if strings.HasPrefix(path, "/docs") {
			want = "id=nav-btn"
		}
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) || !navRE.MatchString(w.Body.String()) {
			t.Fatal(path, w.Code)
		}
	}
	if get(s, "/nav.js", nil).Code != 200 || strings.Contains(get(s, "/", nil).Body.String(), "printers-toggle") {
		t.Fatal("nav.js")
	}
}

func TestDocs(t *testing.T) {
	s, _ := dashServer(t)
	w := get(s, "/docs", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "<li><a href='/docs/users'>") {
		t.Fatal(w.Code, w.Body.String())
	}
	w = get(s, "/docs/repo-config/", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "<article class='md'><h1") {
		t.Fatal(w.Code)
	}
	if get(s, "/docs/nope", nil).Code != 404 || get(s, "/docs/../server.py", nil).Code != 404 {
		t.Fatal("missing docs")
	}
}

func TestStaticTraversal(t *testing.T) {
	s, _ := dashServer(t)
	for _, p := range []string{"/../server.py", "/%2e%2e/server.py", "/../../lib/tinyguy/config.py"} {
		if w := get(s, p, nil); w.Code != 404 {
			t.Fatal(p, w.Code)
		}
	}
}

func TestUpgradeNamesAgentUpdatesForAdmins(t *testing.T) {
	s, _ := dashServer(t)
	st := `{"agents": {"agy": {"update": true}, "codex": {"update": false}, "grok": {"update": true}, "claude": {"update": true}}}`
	os.WriteFile(agents.VersionsPath, []byte(st), 0o644)
	defer os.Remove(agents.VersionsPath)
	got := decode(t, get(s, "/api/upgrade", admin))
	if pyjson.String(got["agent_updates"]) != `["Grok Build", "agy"]` {
		t.Fatal(got["agent_updates"])
	}
	if _, ok := decode(t, get(s, "/api/upgrade", member))["agent_updates"]; ok {
		t.Fatal("members see nothing")
	}
}

func TestReleaseNotesAreReadWhenOpened(t *testing.T) {
	s, _ := dashServer(t)
	var avail []any
	for i := 7; i >= 1; i-- {
		n := strconvItoa(i)
		avail = append(avail, pyjson.NewOrdered("tag", "v1.0."+n, "name", "v1.0."+n, "url", "", "date", "", "notes", "notes "+n))
	}
	old := UpgradeReadState
	UpgradeReadState = func() *pyjson.Ordered { return pyjson.NewOrdered("available", avail, "installed", avail[4:]) }
	defer func() { UpgradeReadState = old }()
	got := decode(t, get(s, "/api/upgrade", admin))["available"].([]any)
	if len(got) != 7 || got[0].(map[string]any)["tag"] != "v1.0.7" {
		t.Fatal(got)
	}
	for _, a := range got {
		if _, ok := a.(map[string]any)["notes"]; ok {
			t.Fatal("notes in the list")
		}
	}
	installed := decode(t, get(s, "/api/upgrade", admin))["installed"].([]any)
	if _, ok := installed[0].(map[string]any)["notes"]; ok || len(installed) != 3 {
		t.Fatal(installed)
	}
	w := get(s, "/api/upgrade/notes?list=installed&count=1", admin)
	if w.Body.String() != `{"ok": true, "total": 3, "releases": [{"tag": "v1.0.3", "notes": "notes 3"}]}` {
		t.Fatal(w.Body.String())
	}
	w = get(s, "/api/upgrade/notes?start=5&count=5", admin)
	if w.Body.String() != `{"ok": true, "total": 7, "releases": [{"tag": "v1.0.2", "notes": "notes 2"}, {"tag": "v1.0.1", "notes": "notes 1"}]}` {
		t.Fatal(w.Body.String())
	}
	if pyjson.String(decode(t, get(s, "/api/upgrade/notes", member))["releases"]) != "[]" {
		t.Fatal("members: no notes")
	}
	if get(s, "/api/upgrade/notes?start=x", admin).Code != 400 {
		t.Fatal("start and count are numbers")
	}
}

func TestUpgradeProgressForEveryone(t *testing.T) {
	s, _ := dashServer(t)
	w := get(s, "/api/upgrade/progress", member)
	if w.Body.String() != `{"ok": true, "running": false, "started": 0, "finished": 0, "failed": false, "target": "", "estimate": 0}` {
		t.Fatal(w.Body.String())
	}
}

// ------------------------------------------------ MultiUserHttpTests (beyond /auth)

func TestAgentList(t *testing.T) {
	s, _ := dashServer(t)
	old := ConfigLoad
	ConfigLoad = func() (*config.Config, error) {
		return config.Parse(map[string]any{"domain": "example.com", "agents": map[string]any{"codex": true}}, nil, nil)
	}
	defer func() { ConfigLoad = old }()
	body := decode(t, get(s, "/api/agents", member))
	var ids []string
	for _, a := range body["agents"].([]any) {
		ids = append(ids, a.(map[string]any)["id"].(string))
	}
	if strings.Join(ids, ",") != "claude,codex" {
		t.Fatal(ids)
	}
	if _, ok := body["messaging"]; ok {
		t.Fatal("messaging")
	}
}

func TestViewAsIsToldToThePerson(t *testing.T) {
	s, hub := dashServer(t)
	hub.Impersonate("alice@example.com", Impersonation{Login: "pat@example.com", Unix: "pat", Role: "member"})
	r := httptest.NewRequest("GET", "/auth?route=dashboard", nil)
	r.Header.Set("X-Forwarded-For", "100.64.0.1")
	r.Header.Set("X-Forwarded-Uri", "/")
	r.Header.Set("X-Forwarded-Host", "tinyguy.example.com")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Header().Get("X-Tinyguy-User") != "pat" || w.Header().Get("X-Tinyguy-Actor") != "alice@example.com" {
		t.Fatal(w.Header())
	}
	if pyjson.String(must(hub.Presence("pat").Get("acting"))) != `["alice@example.com"]` {
		t.Fatal("pat is told")
	}
	hub.StopImpersonating("alice@example.com")
	if hub.Impersonating("alice@example.com") != nil {
		t.Fatal("stopped")
	}
}

func must(v any, _ bool) any { return v }

func TestWhoami(t *testing.T) {
	s, _ := dashServer(t)
	h := map[string]string{"X-Tailnet-User": "alice@example.com", "X-Tailnet-Device": "mac", "X-Tinyguy-User": "alice",
		"X-Tinyguy-Role": "admin", "X-Forwarded-For": "100.64.0.1"}
	w := get(s, "/api/whoami", h)
	if w.Body.String() != `{"login": "alice@example.com", "name": "Alice A.", "device": "mac", "user": "alice", "role": "admin", "admin_account": "tinyguy", "actor": ""}` {
		t.Fatal(w.Body.String())
	}
	h["X-Forwarded-For"] = "100.64.0.2" // another person's device: the user list's name
	if got := decode(t, get(s, "/api/whoami", h))["name"]; got != "Alice" {
		t.Fatal(got)
	}
}

func TestHelperRoutes(t *testing.T) {
	s, _ := dashServer(t)
	seen := fakeHelper(t, func(p map[string]any) helperclient.Answer { return helperclient.Answer{"ok": true} })
	if w := get(s, "/api/admin/catalog/give?repo=Org/web&group=", admin); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if got := pyjson.String((*seen)[0]); got != `{"actor": "alice@example.com", "group": "", "op": "give_people", "repo": "Org/web", "role": "admin"}` {
		t.Fatal(got)
	}
	w := postJSON(s, "/api/projects/add", member, map[string]any{"repo": "Org/web", "name": "web"})
	if w.Code != 200 || pyjson.String((*seen)[1]) != `{"branch": "", "from": "", "label": "", "login": "pat@example.com", "name": "web", "op": "project_add", "repo": "Org/web"}` {
		t.Fatal(w.Code, pyjson.String((*seen)[1]))
	}
	postJSON(s, "/api/admin/catalog/update", admin, map[string]any{"repo": "Org/web", "label": "Web"})
	if got := pyjson.String((*seen)[2]); got != `{"actor": "alice@example.com", "label": "Web", "op": "catalog_update", "repo": "Org/web", "role": "admin"}` {
		t.Fatal(got)
	}
	// Changes only the person makes: not while an admin views the dashboard as them.
	asPat := map[string]string{"X-Tailnet-User": "pat@example.com", "X-Tinyguy-Actor": "alice@example.com"}
	w = postJSON(s, "/api/ssh/keys/add", asPat, map[string]any{"key": "x"})
	if w.Code != 403 || decode(t, w)["error"] != "Only the person themselves can add or remove their SSH keys." {
		t.Fatal(w.Code, w.Body.String())
	}
	w = get(s, "/api/projects/remove-files?name=web", asPat)
	if w.Code != 403 || decode(t, w)["error"] != "Only the copy's own person sees what it holds." {
		t.Fatal(w.Code)
	}
	if w := get(s, "/api/admin/seed", member); w.Code != 403 {
		t.Fatal("admins only", w.Code)
	}
	if w := postJSON(s, "/api/nope", member, map[string]any{}); w.Code != 404 {
		t.Fatal(w.Code)
	}
}

func TestAdminRebootListsWhoIsWorking(t *testing.T) {
	s, hub := dashServer(t)
	fakeHelper(t, func(p map[string]any) helperclient.Answer { return helperclient.Answer{"ok": true, "running": "6.12"} })
	hub.Saw("Pat@example.com")
	w := get(s, "/api/admin/reboot", admin) // alice is seen too: /api/...
	d := decode(t, w)
	logins := map[string]bool{}
	for _, x := range d["dashboard"].([]any) {
		logins[x.(map[string]any)["login"].(string)] = true
	}
	if !logins["pat@example.com"] || !logins["alice@example.com"] {
		t.Fatal(d)
	}
	if get(s, "/api/admin/reboot", member).Code != 403 {
		t.Fatal("admins only")
	}
	if get(s, "/api/system", member).Code != 503 {
		t.Fatal("no sampler")
	}
	if d := decode(t, get(s, "/api/reboot", member)); d["ok"] != true {
		t.Fatal(d)
	}
}

// ------------------------------------------------ live help: View as and Watch

func TestImpersonateAndWatch(t *testing.T) {
	s, hub := dashServer(t)
	var lines []string
	defer audit.Capture(func(text string) { lines = append(lines, text) })()
	seen := fakeHelper(t, func(p map[string]any) helperclient.Answer { return helperclient.Answer{"ok": true} })
	if w := postJSON(s, "/api/impersonate/start", member, map[string]any{"login": "alice@example.com"}); w.Code != 403 {
		t.Fatal("members can't", w.Code)
	}
	if w := postJSON(s, "/api/impersonate/start", admin, map[string]any{"login": "alice@example.com"}); decode(t, w)["error"] != "that's you" {
		t.Fatal(w.Body.String())
	}
	if w := postJSON(s, "/api/impersonate/start", admin, map[string]any{"login": "nobody"}); w.Code != 400 {
		t.Fatal(w.Code)
	}
	w := postJSON(s, "/api/impersonate/start", admin, map[string]any{"login": "PAT@example.com"})
	if w.Body.String() != `{"ok": true, "as": "pat@example.com"}` || hub.Impersonating("alice@example.com") == nil {
		t.Fatal(w.Body.String())
	}
	if (*seen)[0]["text"] != "alice@example.com is using your account (support)" || lines[0] != "impersonate start login=pat@example.com by=alice@example.com" {
		t.Fatal(*seen, lines)
	}
	postJSON(s, "/api/impersonate/stop", member, map[string]any{}) // anyone may stop their own (pat has none)
	if hub.Impersonating("alice@example.com") == nil {
		t.Fatal("pat stopped alice's")
	}
	postJSON(s, "/api/impersonate/stop", admin, map[string]any{})
	if hub.Impersonating("alice@example.com") != nil {
		t.Fatal("not stopped")
	}

	if w := postJSON(s, "/api/admin/watch/start", admin, map[string]any{"unix": "pat", "session": "bad session"}); w.Code != 400 {
		t.Fatal(w.Code)
	}
	wid := decode(t, postJSON(s, "/api/admin/watch/start", admin, map[string]any{"unix": "pat", "session": "claude-web"}))["id"].(string)
	if w := postJSON(s, "/api/admin/watch/draw", admin, map[string]any{"id": wid, "kind": "dot", "pts": []any{[]any{1.234, 5}}}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	_, evs := hub.Poll("pat", 0, 0)
	if last := pyjson.String(evs[len(evs)-1]); last != `{"kind": "dot", "pts": [[1.23, 5]], "type": "draw", "session": "claude-web", "admin": "alice@example.com"}` {
		t.Fatal(last)
	}
	for _, bad := range []any{[]any{}, []any{[]any{1}}, []any{[]any{"a", 1}}, "x"} {
		if w := postJSON(s, "/api/admin/watch/draw", admin, map[string]any{"id": wid, "kind": "stroke", "pts": bad}); w.Code != 400 {
			t.Fatal(bad, w.Code)
		}
	}
	if w := postJSON(s, "/api/admin/watch/keys", admin, map[string]any{"id": wid, "data": "ls\r"}); decode(t, w)["error"] != "help mode is off" {
		t.Fatal(w.Body.String())
	}
	if w := postJSON(s, "/api/admin/watch/beat", admin, map[string]any{"id": wid, "mode": "help"}); w.Body.String() != `{"ok": true, "mode": "help"}` {
		t.Fatal(w.Body.String())
	}
	postJSON(s, "/api/watch/activity", member, map[string]any{"session": "claude-web"})
	if w := postJSON(s, "/api/admin/watch/keys", admin, map[string]any{"id": wid, "data": "ls\r"}); w.Body.String() != `{"ok": true, "paused": true}` {
		t.Fatal(w.Body.String())
	}
	hub.mu.Lock()
	hub.activity[[2]string{"pat", "claude-web"}] -= 3
	hub.mu.Unlock()
	n := len(*seen)
	if w := postJSON(s, "/api/admin/watch/keys", admin, map[string]any{"id": wid, "data": "ls\r"}); w.Code != 200 || (*seen)[n]["op"] != "watch_keys" {
		t.Fatal(w.Body.String())
	}
	postJSON(s, "/api/admin/watch/stop", admin, map[string]any{"id": wid})
	if w := postJSON(s, "/api/admin/watch/beat", admin, map[string]any{"id": wid}); w.Code != 410 {
		t.Fatal(w.Code)
	}

	// the watch poll: the first call at once
	d := decode(t, get(s, "/api/watch/poll?since=0", member))
	if d["ok"] != true || len(d["events"].([]any)) != 1 {
		t.Fatal(d)
	}
	// the screen mirror
	wid = decode(t, postJSON(s, "/api/admin/watch/start", admin, map[string]any{"unix": "pat", "session": PageSession}))["id"].(string)
	if w := postJSON(s, "/api/watch/page", member, map[string]any{"path": "/", "html": "<p>x</p>", "vw": 800}); w.Body.String() != `{"ok": true, "watched": true}` {
		t.Fatal(w.Body.String())
	}
	page := decode(t, get(s, "/api/admin/watch/page?id="+wid, admin))
	if page["html"] != "<p>x</p>" || page["path"] != "/" {
		t.Fatal(page)
	}
	if get(s, "/api/admin/watch/page?id=nope", admin).Code != 410 {
		t.Fatal("ended")
	}
	if w := postJSON(s, "/api/watch/page", member, map[string]any{"html": strings.Repeat("x", 40000)}); w.Code != 200 {
		t.Fatal("a page snapshot is bigger", w.Code)
	}
	if w := postJSON(s, "/api/watch/activity", member, map[string]any{"html": strings.Repeat("x", 40000)}); w.Code != 413 {
		t.Fatal(w.Code)
	}
}

func TestScan(t *testing.T) {
	s, _ := dashServer(t)
	old := ScanFunc
	defer func() { ScanFunc = old }()
	var got []any
	ScanFunc = func(device, mode string, res int, format string) ([]byte, error) {
		got = []any{device, mode, res, format}
		return []byte("%PDF"), nil
	}
	w := postJSON(s, "/api/scan", member, map[string]any{"device": "airscan:e0:x"})
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/pdf" ||
		!regexp.MustCompile(`^attachment; filename="scan-\d{8}-\d{6}\.pdf"$`).MatchString(w.Header().Get("Content-Disposition")) {
		t.Fatal(w.Code, w.Header())
	}
	if pyjson.String(got) != `["airscan:e0:x", "Color", 300, "pdf"]` {
		t.Fatal(got)
	}
	if w := postJSON(s, "/api/scan", member, map[string]any{"resolution": "x"}); decode(t, w)["error"] != "invalid literal for int() with base 10: 'x'" {
		t.Fatal(w.Body.String())
	}
	ScanFunc = func(device, mode string, res int, format string) ([]byte, error) { return nil, errors.New("") }
	if w := postJSON(s, "/api/scan", member, map[string]any{}); decode(t, w)["error"] != "scan failed" {
		t.Fatal(w.Body.String())
	}
}

// Kept scans: each person's last 5; a member sees, downloads and deletes only their own,
// an admin everyone's.
func TestKeptScans(t *testing.T) {
	s, _ := dashServer(t)
	old, oldNow, oldDir := ScanFunc, Now, scans.Dir
	defer func() { ScanFunc, Now, scans.Dir = old, oldNow, oldDir }()
	scans.Dir = filepath.Join(t.TempDir(), "scans")
	ScanFunc = func(device, mode string, res int, format string) ([]byte, error) {
		return []byte("data-" + format), nil
	}
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.Local)
	Now = func() time.Time { return at }
	scan := func(who map[string]string, format string) {
		t.Helper()
		at = at.Add(time.Minute)
		if w := postJSON(s, "/api/scan", who, map[string]any{"format": format}); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	list := func(who map[string]string, path string) []map[string]any {
		t.Helper()
		w := get(s, path, who)
		if w.Code != 200 {
			t.Fatal(path, w.Code, w.Body.String())
		}
		out := []map[string]any{}
		for _, x := range decode(t, w)["scans"].([]any) {
			out = append(out, x.(map[string]any))
		}
		return out
	}
	if l := list(member, "/api/scans"); len(l) != 0 {
		t.Fatal(l)
	}
	for i := 0; i < 6; i++ {
		scan(member, "pdf")
	}
	scan(member, "jpeg")
	scan(admin, "png")
	mine := list(member, "/api/scans")
	if len(mine) != 5 || mine[0]["name"] != "scan-20261212-100700.jpg" || mine[0]["format"] != "jpeg" ||
		mine[0]["size"] != float64(len("data-jpeg")) || mine[4]["name"] != "scan-20261212-100300.pdf" || mine[0]["login"] != nil {
		t.Fatal(mine)
	}
	if d := decode(t, get(s, "/api/scans", member)); d["admin"] != false {
		t.Fatal(d)
	}
	if l := list(admin, "/api/scans"); len(l) != 1 || l[0]["name"] != "scan-20261212-100800.png" {
		t.Fatal("an admin's own list is their own", l)
	}

	// download: the content type, only the person's own
	w := get(s, "/api/scans/scan-20261212-100700.jpg", member)
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/jpeg" || w.Body.String() != "data-jpeg" ||
		w.Header().Get("Content-Disposition") != `attachment; filename="scan-20261212-100700.jpg"` {
		t.Fatal(w.Code, w.Header(), w.Body.String())
	}
	if w := get(s, "/api/scans/scan-20261212-100300.pdf", member); w.Header().Get("Content-Type") != "application/pdf" {
		t.Fatal(w.Header())
	}
	if w := get(s, "/api/scans/scan-20261212-100800.png", member); w.Code != 404 {
		t.Fatal("someone else's scan, by name", w.Code)
	}
	for _, p := range []string{"/api/scans/..%2falice@example.com%2fscan-20261212-100800.png", "/api/scans/scan-20261212-100800.png%00",
		"/api/scans/notes.txt", "/api/scans/", "/api/scans/a/b/c"} {
		if w := get(s, p, admin); w.Code != 404 {
			t.Fatal(p, w.Code)
		}
	}

	// a member can't reach anyone else's: all=1, another person's folder, a delete with a folder
	for _, p := range []string{"/api/scans?all=1", "/api/scans/alice@example.com/scan-20261212-100800.png",
		"/api/scans/pat@example.com/scan-20261212-100700.jpg"} {
		if w := get(s, p, member); w.Code != 403 {
			t.Fatal(p, w.Code)
		}
	}
	if w := postJSON(s, "/api/scans/delete", member, map[string]any{"name": "scan-20261212-100800.png", "folder": "alice@example.com"}); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := postJSON(s, "/api/scans/delete", member, map[string]any{"name": "scan-20261212-100800.png"}); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w := postJSON(s, "/api/scans/delete", member, map[string]any{"name": "../alice@example.com/scan-20261212-100800.png"}); w.Code != 404 {
		t.Fatal(w.Code)
	}

	// an admin: everyone's, with who, their own marked; downloads and deletes anyone's
	all := list(admin, "/api/scans?all=1")
	if len(all) != 6 || all[0]["login"] != "alice@example.com" || all[0]["mine"] != true ||
		all[1]["login"] != "pat@example.com" || all[1]["folder"] != "pat@example.com" || all[1]["mine"] != false {
		t.Fatal(all)
	}
	w = get(s, "/api/scans/pat%40example.com/scan-20261212-100700.jpg", admin)
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/jpeg" || w.Body.String() != "data-jpeg" {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := get(s, "/api/scans/..%2fpat@example.com/scan-20261212-100700.jpg", admin); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w := postJSON(s, "/api/scans/delete", admin, map[string]any{"name": "scan-20261212-100700.jpg", "folder": "pat@example.com"}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := postJSON(s, "/api/scans/delete", member, map[string]any{"name": "scan-20261212-100600.pdf"}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if l := list(member, "/api/scans"); len(l) != 3 || l[0]["name"] != "scan-20261212-100500.pdf" {
		t.Fatal(l)
	}
}

// ------------------------------------------------ SeedUploadHttpTests

func TestSeedUploadStreamsToTheHelper(t *testing.T) {
	s, _ := dashServer(t)
	var seen []byte
	var payload string
	old := HelperStream
	defer func() { HelperStream = old }()
	HelperStream = func(p any, src io.Reader, size int64) (helperclient.Answer, error) {
		payload = pyjson.String(p)
		seen, _ = io.ReadAll(io.LimitReader(src, size))
		return helperclient.Answer{"ok": true, "size": size}, nil
	}
	post := func(body []byte, role, ctype string) *httptest.ResponseRecorder {
		return do(s, "POST", "/api/admin/seed/upload?repo=Acme/Shop&name=a.sql", map[string]string{"Content-Type": ctype,
			"X-Tailnet-User": "alice@example.com", "X-Tinyguy-Role": role}, body)
	}
	w := post(bytes.Repeat([]byte("x"), 5000), "admin", "application/octet-stream")
	if w.Code != 200 || decode(t, w)["ok"] != true {
		t.Fatal(w.Code, w.Body.String())
	}
	if payload != `{"op": "seed_put", "actor": "alice@example.com", "role": "admin", "repo": "Acme/Shop", "name": "a.sql", "size": 5000}` ||
		!bytes.Equal(seen, bytes.Repeat([]byte("x"), 5000)) {
		t.Fatal(payload, len(seen))
	}
	if post([]byte("abc"), "member", "application/octet-stream").Code != 403 || post([]byte("abc"), "admin", "application/json").Code != 415 {
		t.Fatal("refusals")
	}
	HelperStream = func(p any, src io.Reader, size int64) (helperclient.Answer, error) {
		return helperclient.Answer{"ok": false, "error": "admins only"}, nil
	}
	w = post([]byte("abc"), "admin", "application/octet-stream")
	if w.Code != 400 || w.Body.String() != `{"error": "admins only", "ok": false}` || w.Header().Get("Connection") != "close" {
		t.Fatal(w.Code, w.Body.String())
	}
	HelperStream = func(p any, src io.Reader, size int64) (helperclient.Answer, error) {
		return nil, helperclient.ErrNoHelper
	}
	if d := decode(t, post([]byte("abc"), "admin", "application/octet-stream")); d["error"] != "user management isn't running here (tinyguy-provision)" {
		t.Fatal(d)
	}
}

// ------------------------------------------------ StateTests (tests/test_lists.py)

func sample(unix string) lists.PersonalList {
	P := func(name, repo, label, branch, origin string, added int64) config.Project {
		return config.Project{Name: name, Repo: repo, Label: label, Branch: branch, Origin: origin, Added: added}
	}
	copies := []config.Project{P("web", "Org/web", "Web", "", "catalog", 1), P("api", "Org/api", "api", "", "catalog", 0),
		P("web-2", "org/WEB", "web (next)", "next", "list", 0), P("solo", "Other/solo", "solo", "", "github", 0)}
	return lists.PersonalList{Unix: unix, Copies: copies,
		Groups: []config.Workspace{{Name: "shop", Label: "Shop", Members: []config.Project{copies[1], copies[2]}, Catalog: "shop"}}}
}

func names(xs any, key string) []string {
	var out []string
	for _, x := range xs.([]*pyjson.Ordered) {
		v, _ := x.Get(key)
		out = append(out, pyjson.String(v))
	}
	return out
}

func stateFor(t *testing.T) (*State, *[]string) {
	var asked []string
	mine := map[string]lists.PersonalList{"alice@example.com": sample("alice"),
		"bob@example.com": {Unix: "bob", Copies: []config.Project{{Name: "solo", Repo: "Other/solo", Label: "Solo"}}}}
	return NewState(func(login string) (lists.PersonalList, error) {
		asked = append(asked, login)
		l, ok := mine[login]
		if !ok {
			return l, &ListError{"finish the account step first"}
		}
		return l, nil
	}), &asked
}

func field(o any, k string) any { v, _ := o.(*pyjson.Ordered).Get(k); return v }

func TestTwoPeopleGetTheirOwn(t *testing.T) {
	st, _ := stateFor(t)
	a, b := st.Get("alice", "alice@example.com"), st.Get("bob", "bob@example.com")
	if strings.Join(names(field(a, "sessions"), "name"), " ") != `"web" "shop" "solo"` ||
		strings.Join(names(field(b, "sessions"), "name"), " ") != `"solo"` ||
		strings.Join(names(field(b, "projects"), "name"), " ") != `"solo"` {
		t.Fatal(pyjson.String(a))
	}
	sessions := map[string]string{}
	for _, p := range field(a, "projects").([]*pyjson.Ordered) {
		n, _ := p.Get("name")
		s, _ := p.Get("session")
		o, _ := p.Get("origin")
		sessions[n.(string)] = s.(string) + "/" + o.(string)
	}
	if sessions["web-2"] != "shop/list" || sessions["solo"] != "solo/github" {
		t.Fatal(sessions)
	}
	if strings.Join(names(field(a, "sessions"), "catalog"), " ") != `"" "shop" ""` {
		t.Fatal("catalog")
	}
	if _, ok := a.(*pyjson.Ordered).Get("error"); ok {
		t.Fatal("error")
	}
}

func TestKeptPerPerson(t *testing.T) {
	st, asked := stateFor(t)
	st.Get("alice", "alice@example.com")
	st.Get("alice", "alice@example.com")
	st.Get("bob", "bob@example.com")
	if strings.Join(*asked, " ") != "alice@example.com bob@example.com" {
		t.Fatal(*asked)
	}
	old := StateTTL
	StateTTL = -1
	st.Get("alice", "alice@example.com")
	StateTTL = old
	if len(*asked) != 3 || (*asked)[2] != "alice@example.com" {
		t.Fatal(*asked)
	}
}

func TestAChangeToTheListIsShownAtOnce(t *testing.T) {
	st, asked := stateFor(t)
	st.Get("alice", "alice@example.com")
	st.Get("bob", "bob@example.com")
	st.Forget("ALICE@example.com") // alice added a copy
	st.Get("alice", "alice@example.com")
	st.Get("bob", "bob@example.com")
	if strings.Join(*asked, " ") != "alice@example.com bob@example.com alice@example.com" {
		t.Fatal(*asked)
	}
	for _, op := range []string{"project_add", "project_remove", "group_create", "group_update", "group_remove", "copy_rename", "copy_note", "rc_names"} {
		if !ListOps[op] {
			t.Fatal(op)
		}
	}
	if ListOps["rc_names_get"] { // test_rcnames_routes.py: reading the names changes nothing
		t.Fatal("rc_names_get")
	}
}

func TestARefusalIsThePagesError(t *testing.T) {
	st, _ := stateFor(t)
	got := st.Get("new", "new@example.com")
	if field(got, "error") != "finish the account step first" || pyjson.String(field(got, "projects")) != "[]" ||
		pyjson.String(field(got, "sessions")) != "[]" {
		t.Fatal(pyjson.String(got))
	}
}

func TestStateWiredToTheHelper(t *testing.T) {
	d := t.TempDir()
	reg, ld := filepath.Join(d, "users.json"), filepath.Join(d, "lists")
	r := &users.Registry{Users: []*users.User{{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"},
		{Login: "bob@example.com", Unix: "bob", Role: "member", Status: "active"}}, Path: reg}
	if err := r.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := lists.Save(sample("alice"), ld); err != nil {
		t.Fatal(err)
	}
	conf, _ := config.Parse(map[string]any{"domain": "example.com"}, nil, nil)
	h := &helper.Helper{LoadConfig: func() (*config.Config, error) { return conf, nil }, RegistryPath: reg, DryRun: true, ListsDir: ld}
	old, oldLoad := HelperRequest, ConfigLoad
	defer func() { HelperRequest, ConfigLoad = old, oldLoad }()
	HelperRequest = func(payload map[string]any, socket string, timeout time.Duration) (helperclient.Answer, error) {
		b := pyjson.MustDumps(helper.Answer(h.Handle(helper.Request(payload))), pyjson.Default)
		var a helperclient.Answer
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		return a, dec.Decode(&a)
	}
	ConfigLoad = func() (*config.Config, error) { return conf, nil }
	st := NewState(nil)
	a, b := st.Get("alice", "alice@example.com"), st.Get("bob", "bob@example.com")
	if strings.Join(names(field(a, "sessions"), "name"), " ") != `"web" "shop" "solo"` {
		t.Fatal(pyjson.String(a))
	}
	if pyjson.String(field(b, "sessions")) != "[]" {
		t.Fatal("bob hasn't added anything: an empty list", pyjson.String(b))
	}
}

func TestStateWithoutTheHelper(t *testing.T) {
	got := NewState(nil).Get("alice", "alice@example.com")
	if e, _ := field(got, "error").(string); !strings.Contains(e, "tinyguy-provision") {
		t.Fatal(pyjson.String(got))
	}
}

func TestDashboardStateOfAGroup(t *testing.T) {
	c, _ := config.Parse(map[string]any{"domain": "example.com"}, nil, nil)
	app := config.Project{Name: "app.example", Repo: "owner/app.example", Label: "App"}
	static := config.Project{Name: "static-site", Repo: "owner/static-site", Label: "static-site"}
	solo := config.Project{Name: "solo", Repo: "owner/solo", Label: "solo"}
	l := lists.PersonalList{Unix: "alice", Copies: []config.Project{app, static, solo},
		Groups: []config.Workspace{{Name: "both", Label: "Both", Members: []config.Project{app, static}}}}
	st := BuildState(c, l)
	cards := map[string]*pyjson.Ordered{}
	var order []string
	for _, x := range field(st, "sessions").([]*pyjson.Ordered) {
		n, _ := x.Get("name")
		cards[n.(string)] = x
		order = append(order, n.(string))
	}
	if strings.Join(order, ",") != "both,solo" || field(cards["both"], "workspace") != true || field(cards["solo"], "workspace") != false {
		t.Fatal(pyjson.String(st))
	}
	if strings.Join(names(field(cards["both"], "members"), "name"), ",") != `"app.example","static-site"` {
		t.Fatal("members")
	}
	ps := field(st, "projects").([]*pyjson.Ordered)
	if field(ps[1], "session") != "both" || field(ps[0], "github") != "https://github.com/owner/app.example" {
		t.Fatal(pyjson.String(ps))
	}
}

func TestRemovedCopyShowsItsDeleteDay(t *testing.T) {
	c, _ := config.Parse(map[string]any{"domain": "example.com"}, nil, nil)
	l := lists.PersonalList{Unix: "alice", Copies: []config.Project{{Name: "web", Repo: "Org/web", Label: "Web", RemovedAt: 1700000000}}}
	p := field(BuildState(c, l), "projects").([]*pyjson.Ordered)[0]
	if field(p, "removed_at") != int64(1700000000) || field(p, "delete_on") != int64(0) || field(p, "delete_day") != "" {
		t.Fatal("cleanup off", pyjson.String(p))
	}
	os.WriteFile(cleanup.SettingsFile, []byte(`{"version": 1, "on": true, "grace_days": 7}`), 0o644)
	defer os.Remove(cleanup.SettingsFile)
	p = field(BuildState(c, l), "projects").([]*pyjson.Ordered)[0]
	due := cleanup.DeleteOn(1700000000, cleanup.ReadSettings(""))
	if field(p, "delete_on") != due || field(p, "delete_day") != cleanup.Day(due) {
		t.Fatal("cleanup on", pyjson.String(p))
	}
}

func TestStateHTTPEachPersonTheirOwn(t *testing.T) {
	s, _ := dashServer(t)
	Install(s, nil, NewState(func(login string) (lists.PersonalList, error) {
		u := strings.Split(login, "@")[0]
		return lists.PersonalList{Unix: u, Copies: []config.Project{{Name: u + "-web", Repo: "Org/web", Label: "Web"}}}, nil
	}), nil)
	for login, want := range map[string]string{"alice@example.com": "alice-web", "bob@example.com": "bob-web"} {
		d := decode(t, get(s, "/api/state", map[string]string{"X-Tailnet-User": login, "X-Tinyguy-User": strings.Split(login, "@")[0]}))
		if p := d["projects"].([]any); len(p) != 1 || p[0].(map[string]any)["name"] != want {
			t.Fatal(login, d)
		}
	}
}

// ------------------------------------------------ plugins' panels and files (tests/test_plugins.py)

func TestFilesRoutePaths(t *testing.T) {
	got, ok := ParseFilesRequest("/plugins/hello/1.0.0/files/web/components/Cover/preview.html")
	if !ok || got != (FilesRequest{"hello", "1.0.0", "web", "components/Cover/preview.html"}) {
		t.Fatal(got)
	}
	if got, _ := ParseFilesRequest("/plugins/hello/1.0.0/files/web/a%20b/c.png"); got.Path != "a b/c.png" {
		t.Fatal(got)
	}
	for _, p := range []string{"/plugins/hello/1.0.0/files/web/..%2fsecret", "/plugins/hello/1.0.0/files/web/%2e%2e/x",
		"/plugins/hello/1.0.0/files/web/.git/config", "/plugins/hello/1.0.0/files/web//etc/passwd",
		"/plugins/hello/1.0.0/files/web/a%5cb", "/plugins/hello/1.0.0/files/web/a%00b",
		"/plugins/hello/1.0.0/files/web/%ff.png", "/plugins/hello/1.0.0/files/.web/x.html",
		"/plugins/hello/1.0.0/files/web/", "/plugins/hello/current/files/web/x.html"} {
		if _, ok := ParseFilesRequest(p); ok {
			t.Fatal(p)
		}
	}
}

func TestCSPs(t *testing.T) {
	if PanelCSPFor(false, false) != PanelCSP || PanelCSP != "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; "+
		"img-src 'self' data:; connect-src 'none'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'; sandbox allow-scripts" {
		t.Fatal(PanelCSP)
	}
	files := PanelCSPFor(true, false)
	if !strings.Contains(files, "frame-src 'self'") || !strings.Contains(files, "img-src 'self' data:;") ||
		strings.Contains(files, "fonts.g") || !strings.Contains(files, "sandbox allow-scripts") {
		t.Fatal(files)
	}
	fonts := PanelCSPFor(true, true)
	if !strings.Contains(fonts, "style-src 'self' 'unsafe-inline' https://fonts.googleapis.com;") ||
		!strings.Contains(fonts, "font-src 'self' data: https://fonts.gstatic.com;") {
		t.Fatal(fonts)
	}
	if FilesCSP != "default-src 'none'; script-src 'self' 'unsafe-inline'; "+
		"style-src 'self' 'unsafe-inline'; font-src 'self' data:; img-src 'self' data: blob:; "+
		"media-src 'self'; connect-src 'none'; frame-src 'self'; "+
		"base-uri 'self'; form-action 'none'; sandbox allow-scripts" {
		t.Fatal(FilesCSP)
	}
	g := FilesCSPFor(true)
	if !strings.Contains(g, "style-src 'self' 'unsafe-inline' https://fonts.googleapis.com;") ||
		!strings.Contains(g, "font-src 'self' data: https://fonts.gstatic.com;") {
		t.Fatal(g)
	}
	for _, csp := range []string{files, fonts, FilesCSP, g, PanelCSP} {
		if strings.Contains(csp, "allow-same-origin") || !strings.Contains(csp, "connect-src 'none'") {
			t.Fatal(csp)
		}
	}
	if strings.Contains(strings.Split(strings.Split(PanelCSP, "script-src")[1], ";")[0], "unsafe-inline") {
		t.Fatal("inline scripts")
	}
}

// installHello is the hello plugin installed at 1.0.0 and turned on (files: its panel's).
func installHello(t *testing.T, filesServe bool) *config.Config {
	t.Helper()
	dir := filepath.Join(plugins.Root, "hello", "1.0.0")
	os.MkdirAll(filepath.Join(dir, "panel"), 0o755)
	t.Cleanup(func() { os.RemoveAll(plugins.Root); os.Remove(plugins.State) })
	text := plugintest.Manifest("1.0.0", `"tg-hello"`)
	if filesServe {
		text += "\n[files]\nserve = true\n"
	}
	os.WriteFile(filepath.Join(dir, "plugin.toml"), []byte(text), 0o644)
	os.WriteFile(filepath.Join(dir, "panel", "index.html"), []byte("<!doctype html><title>Hello</title>"), 0o644)
	os.WriteFile(filepath.Join(dir, "panel", "panel.js"), []byte("1"), 0o644)
	os.WriteFile(filepath.Join(dir, "panel", ".hidden.js"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, "panel", "x.py"), []byte("x"), 0o644)
	os.WriteFile(plugins.State, []byte(`{"installed": {"hello": {"version": "1.0.0"}}}`), 0o644)
	if _, err := plugins.InstalledManifest("hello", "1.0.0", ""); err != nil {
		t.Fatal(err)
	}
	c, err := config.Parse(map[string]any{"domain": "example.com", "plugins": map[string]any{"on": []any{"hello"}}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPanelFilesServed(t *testing.T) {
	c := installHello(t, false)
	st := plugins.ReadStateOrEmpty("")
	found := func(p string) (string, string, bool) { return PanelFile(p, c, st, "", false) }
	f, ctype, ok := found("/plugins/hello/1.0.0/panel/index.html")
	if !ok || filepath.Base(f) != "index.html" || ctype != "text/html; charset=utf-8" {
		t.Fatal(f, ctype)
	}
	if _, ctype, _ := found("/plugins/hello/1.0.0/panel/panel.js"); ctype != "text/javascript; charset=utf-8" {
		t.Fatal(ctype)
	}
	for _, p := range []string{"/plugins/hello/1.0.1/panel/index.html", "/plugins/hello/1.0.0/handle",
		"/plugins/hello/1.0.0/panel/../plugin.toml", "/plugins/hello/1.0.0/panel/../../../etc/passwd",
		"/plugins/hello/1.0.0/panel/.hidden.js", "/plugins/hello/1.0.0/panel/x.py",
		"/plugins/hello/1.0.0/panel/missing.js", "/plugins/other/1.0.0/panel/index.html",
		"/plugins/hello/current/panel/index.html", "/plugins/hello/1.0.0/panel/"} {
		if _, _, ok := found(p); ok {
			t.Fatal(p)
		}
	}
	os.Symlink("/etc/hosts", filepath.Join(plugins.Root, "hello", "1.0.0", "panel", "hosts.html"))
	if _, _, ok := found("/plugins/hello/1.0.0/panel/hosts.html"); ok {
		t.Fatal("a link")
	}
	off, _ := config.Parse(map[string]any{"domain": "example.com"}, nil, nil)
	if _, _, ok := PanelFile("/plugins/hello/1.0.0/panel/index.html", off, st, "", false); ok {
		t.Fatal("turned off")
	}
}

func TestPanelHTTP(t *testing.T) {
	c := installHello(t, false)
	s, _ := dashServer(t)
	old := ConfigLoad
	ConfigLoad = func() (*config.Config, error) { return c, nil }
	defer func() { ConfigLoad = old }()
	w := get(s, "/plugins/hello/1.0.0/panel/index.html", member)
	if w.Code != 200 || w.Header().Get("Content-Security-Policy") != PanelCSP || w.Header().Get("X-Content-Type-Options") != "nosniff" ||
		w.Header().Get("Cross-Origin-Resource-Policy") != "" || !strings.Contains(w.Body.String(), "<title>Hello</title>") {
		t.Fatal(w.Code, w.Header())
	}
	if get(s, "/plugins/hello/1.0.0/panel/..%2fplugin.toml", member).Code != 404 {
		t.Fatal("outside the panel")
	}
	got := get(s, "/api/plugins/panels", member).Body.String()
	if got != `{"ok": true, "panels": [{"plugin": "hello", "name": "Hello", "version": "1.0.0", "location": "agent-terminal", "label": "Hello", "src": "/plugins/hello/1.0.0/panel/index.html", "badge": "badge", "index": 0}]}` {
		t.Fatal(got)
	}
	w = get(s, "/plugins/view/hello", member)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "plugin-view.js") {
		t.Fatal(w.Code)
	}
}

func TestCopyFilesHTTP(t *testing.T) {
	c := installHello(t, true)
	s, _ := dashServer(t)
	old := ConfigLoad
	ConfigLoad = func() (*config.Config, error) { return c, nil }
	defer func() { ConfigLoad = old }()
	files := map[string]string{"components/Cover/preview.html": "PCFkb2N0eXBlIGh0bWw+PHA+Q292ZXI8L3A+"} // <!doctype html><p>Cover</p>
	seen := fakeHelper(t, func(p map[string]any) helperclient.Answer {
		if data, ok := files[p["path"].(string)]; ok && p["copy"] == "web" && p["login"] == "pat@example.com" {
			return helperclient.Answer{"ok": true, "type": "text/html", "data": data}
		}
		return helperclient.Answer{"ok": false, "error": "no such file"}
	})
	w := get(s, "/plugins/hello/1.0.0/files/web/components/Cover/preview.html", member)
	if w.Code != 200 || w.Body.String() != "<!doctype html><p>Cover</p>" || w.Header().Get("Content-Security-Policy") != FilesCSP ||
		w.Header().Get("Cache-Control") != "private, max-age=10" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal(w.Code, w.Body.String(), w.Header())
	}
	if (*seen)[0]["op"] != "plugin_file" || (*seen)[0]["id"] != "hello" {
		t.Fatal(*seen)
	}
	if w := get(s, "/plugins/hello/1.0.0/panel/index.html", member); w.Header().Get("Content-Security-Policy") != PanelCSPFor(true, false) {
		t.Fatal("its panel may frame them")
	}
	for _, p := range []string{"/plugins/hello/1.0.0/files/web/missing.html", "/plugins/hello/1.0.0/files/web/..%2f..%2fx",
		"/plugins/hello/1.0.0/files/other/x.html"} {
		if get(s, p, member).Code != 404 {
			t.Fatal(p)
		}
	}
}

func TestSystemTabPagesAreForAdmins(t *testing.T) {
	c := installHello(t, false)
	dir := filepath.Join(plugins.Root, "hello", "1.0.0")
	text := strings.Replace(plugintest.Manifest("1.0.0", `"tg-hello"`), `location = "agent-terminal"`, `location = "system-tab"`, 1)
	os.WriteFile(filepath.Join(dir, "plugin.toml"), []byte(text), 0o644)
	st := plugins.ReadStateOrEmpty("")
	for _, p := range []string{"/plugins/hello/1.0.0/panel/index.html", "/plugins/hello/1.0.0/panel/panel.js"} {
		if _, _, ok := PanelFile(p, c, st, "", false); ok {
			t.Fatal("member", p)
		}
		if _, _, ok := PanelFile(p, c, st, "", true); !ok {
			t.Fatal("admin", p)
		}
	}
}

func TestRequestedPlugins(t *testing.T) {
	st := plugins.EmptyState()
	now := float64(time.Now().Unix())
	st["pending"]["hello"] = map[string]any{"since": json.Number(strconvItoa(int(now)))}
	st["pending"]["old"] = map[string]any{"since": json.Number("1")}
	st["pending"]["anon"] = map[string]any{"since": json.Number(strconvItoa(int(now)))}
	index := map[string]any{"requests": []any{map[string]any{"id": "hello", "name": "Hello"}}}
	if got := strings.Join(RequestedPlugins(index, st), ","); got != "anon,Hello" {
		t.Fatal(got)
	}
}

// The live-help POSTs read their bodies as do_POST does: JSON only, sized, one object.
func TestLocalPostBodies(t *testing.T) {
	s, _ := dashServer(t)
	h := map[string]string{"Content-Type": "application/json"}
	for k, v := range member {
		h[k] = v
	}
	for body, want := range map[string]string{
		`{"session": "x"} {}`: "bad JSON", // json.loads: "Extra data"
		`[1]`:                 "bad JSON",
		`null`:                "bad JSON",
		`{"session": "x"}`:    "",
	} {
		w := do(s, "POST", "/api/watch/activity", h, []byte(body))
		if want == "" {
			if w.Code != 200 {
				t.Fatal(body, w.Code, w.Body.String())
			}
			continue
		}
		if w.Code != 400 || decode(t, w)["error"] != want {
			t.Fatal(body, w.Code, w.Body.String())
		}
	}
	if w := do(s, "POST", "/api/watch/activity", member, []byte(`{}`)); w.Code != 415 {
		t.Fatal("not JSON", w.Code)
	}
	if w := do(s, "POST", "/api/watch/activity", h, bytes.Repeat([]byte(" "), 32769)); w.Code != 413 {
		t.Fatal("too large", w.Code)
	}
}

// projects is a dict by name: a second copy of a name takes the first one's place.
func TestStateCopyNamedTwice(t *testing.T) {
	c, _ := config.Parse(map[string]any{"domain": "example.com"}, nil, nil)
	l := lists.PersonalList{Unix: "alice", Copies: []config.Project{{Name: "web", Repo: "owner/web", Label: "One"},
		{Name: "api", Repo: "owner/api", Label: "api"}, {Name: "web", Repo: "owner/web", Label: "Two"}}}
	ps := field(BuildState(c, l), "projects").([]*pyjson.Ordered)
	if len(ps) != 2 || field(ps[0], "label") != "Two" || field(ps[1], "name") != "api" {
		t.Fatal(pyjson.String(ps))
	}
}

// ------------------------------------------------ tests/test_dns.py DnsRouteTests

func TestAgentsSetPassesEverySwitch(t *testing.T) {
	s, _ := dashServer(t)
	seen := fakeHelper(t, func(p map[string]any) helperclient.Answer { return helperclient.Answer{"ok": true} })
	body := map[string]any{}
	for _, k := range config.AgentsOrder {
		body[k] = false
	}
	postJSON(s, "/api/admin/agents/set", admin, body)
	for _, k := range config.AgentsOrder {
		if (*seen)[0][k] != false {
			t.Error(k, pyjson.String((*seen)[0]))
		}
	}
}

func TestDNSRoutesMapToHelperOps(t *testing.T) {
	s, _ := dashServer(t)
	seen := fakeHelper(t, func(p map[string]any) helperclient.Answer { return helperclient.Answer{"ok": true} })
	body := map[string]any{"provider": "cloudflare", "values": map[string]any{"CF_API_TOKEN": "cf-token-value-0123456789"}, "role": "admin"}
	ops := [][2]string{{"/api/admin/dns/check", "dns_check"}, {"/api/admin/dns/set", "dns_set"},
		{"/api/admin/dns/apply", "dns_apply"}, {"/api/admin/dns/records", "dns_records"}}
	for i, c := range ops {
		if w := postJSON(s, c[0], admin, body); w.Code != 200 {
			t.Fatal(c[0], w.Code, w.Body.String())
		}
		got := (*seen)[i]
		if got["op"] != c[1] || got["actor"] != "alice@example.com" || got["role"] != "admin" {
			t.Fatal(c[0], pyjson.String(got))
		}
	}
	if got := pyjson.String((*seen)[1]); got != `{"actor": "alice@example.com", "op": "dns_set", "provider": "cloudflare", "role": "admin", "values": {"CF_API_TOKEN": "cf-token-value-0123456789"}}` {
		t.Fatal(got)
	}
	// The role comes from the request's headers (set by Caddy), never from the body.
	postJSON(s, "/api/admin/dns/set", member, body)
	if got := (*seen)[len(*seen)-1]; got["role"] != "member" || got["actor"] != "pat@example.com" {
		t.Fatal(pyjson.String(got))
	}
	get(s, "/api/admin/dns", admin)
	if got := pyjson.String((*seen)[len(*seen)-1]); got != `{"actor": "alice@example.com", "op": "dns_get", "role": "admin"}` {
		t.Fatal(got)
	}
	// The job is read here (the helper restarts while it runs), from dnsjob's state file.
	if err := dnsjob.WriteState(pyjson.NewOrdered("running", true, "output", "building", "error", ""), ""); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(dnsjob.State)
	n := len(*seen)
	w := get(s, "/api/admin/dns/job", admin)
	if w.Code != 200 || w.Body.String() != `{"ok": true, "running": true, "output": "building", "error": ""}` || len(*seen) != n {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := get(s, "/api/admin/dns/job", member); w.Code != 403 {
		t.Fatal("admins only", w.Code)
	}
}

func TestLimitsPost(t *testing.T) {
	s, _ := dashServer(t)
	seen := fakeHelper(t, func(p map[string]any) helperclient.Answer { return helperclient.Answer{"ok": true} })
	postJSON(s, "/api/admin/limits", admin, map[string]any{"memory_high": "40%", "memory_max": "8G", "role": "member"})
	if len(*seen) != 1 || pyjson.String((*seen)[0]) != `{"actor": "alice@example.com", "memory_high": "40%", "memory_max": "8G", `+
		`"memory_swap_max": null, "op": "limits_settings", "role": "admin"}` {
		t.Fatal(*seen)
	}
	if PathAllowed("member", "/api/admin/limits") {
		t.Fatal("admins only")
	}
}

// ------------------------------------------------ tests/test_reboot.py RouteTests

func TestRebootPosts(t *testing.T) {
	s, _ := dashServer(t)
	seen := fakeHelper(t, func(p map[string]any) helperclient.Answer { return helperclient.Answer{"ok": true} })
	postJSON(s, "/api/admin/reboot/settings", admin, map[string]any{"auto": false, "day": "mon", "time": "05:00"})
	postJSON(s, "/api/admin/reboot/now", admin, map[string]any{})
	postJSON(s, "/api/admin/reboot/cancel", admin, map[string]any{"undo": 1})
	want := []string{
		`{"actor": "alice@example.com", "auto": false, "day": "mon", "op": "reboot_settings", "role": "admin", "time": "05:00"}`,
		`{"actor": "alice@example.com", "op": "reboot_now", "role": "admin"}`,
		`{"actor": "alice@example.com", "op": "reboot_cancel", "role": "admin", "undo": true}`,
	}
	if len(*seen) != len(want) {
		t.Fatal(len(*seen))
	}
	for i, w := range want {
		if got := pyjson.String((*seen)[i]); got != w {
			t.Errorf("%d: %s", i, got)
		}
	}
	if PathAllowed("member", "/api/admin/reboot") || !PathAllowed("member", "/api/reboot") {
		t.Fatal("path rules")
	}
}

// ------------------------------------------------ tests/test_system.py test_posts_map_to_helper_ops

func TestSystemPostsMapToHelperOps(t *testing.T) {
	s, _ := dashServer(t)
	seen := fakeHelper(t, func(p map[string]any) helperclient.Answer { return helperclient.Answer{"ok": true} })
	postJSON(s, "/api/admin/upgrade/settings", admin, map[string]any{"channel": "main", "auto": true, "role": "admin"})
	if got := pyjson.String((*seen)[0]); got != `{"actor": "alice@example.com", "auto": true, "channel": "main", "op": "upgrade_settings", "role": "admin"}` {
		t.Fatal(got)
	}
	postJSON(s, "/api/admin/mail/test", admin, map[string]any{})
	if (*seen)[1]["op"] != "mail_test" {
		t.Fatal(pyjson.String((*seen)[1]))
	}
	// The System tabs' calls are admins' only (members load Settings without the tabs' scripts).
	for _, path := range []string{"/admin/system", "/admin/system/", "/api/admin/system", "/api/admin/setup", "/api/admin/mail",
		"/api/admin/upgrade/settings", "/ADMIN/System", "/%61dmin/system", "/api/admin/dns",
		"/api/admin/agents", "/api/admin/plugins", "/api/admin/reboot", "/api/admin/upgrade/check"} {
		if !PathAllowed("admin", path) || PathAllowed("member", path) || PathAllowed("invited", path) {
			t.Error(path)
		}
	}
	// Settings itself: admins and members
	for _, path := range []string{"/settings", "/settings/"} {
		if !PathAllowed("admin", path) || !PathAllowed("member", path) || PathAllowed("invited", path) {
			t.Error(path)
		}
	}
}

// ------------------------------------------------ tests/test_ssh.py test_endpoints

func TestSSHEndpoints(t *testing.T) {
	s, _ := dashServer(t)
	seen := fakeHelper(t, func(p map[string]any) helperclient.Answer { return helperclient.Answer{"ok": true} })
	call := func(method, path string, body any, actor, role string) (int, map[string]any) {
		h := map[string]string{"X-Tailnet-User": "pat@example.com", "X-Tinyguy-User": "pat", "X-Tinyguy-Role": role,
			"Content-Type": "application/json"}
		if actor != "" {
			h["X-Tinyguy-Actor"] = actor
		}
		var b []byte
		if body != nil {
			b = pyjson.MustDumps(body, pyjson.Default)
		}
		w := do(s, method, path, h, b)
		return w.Code, decode(t, w)
	}
	for _, c := range []struct {
		method, path string
		body         any
		role         string
	}{{"GET", "/api/ssh/keys", nil, "member"},
		{"POST", "/api/ssh/keys/add", map[string]any{"key": "ssh-ed25519 AAAA x"}, "member"},
		{"POST", "/api/ssh/keys/remove", map[string]any{"id": "abc+/d"}, "member"}} {
		if code, d := call(c.method, c.path, c.body, "", c.role); code != 200 {
			t.Fatal(c.path, code, d)
		}
	}
	// Each person's own keys: not while an admin views the page as them.
	for _, path := range []string{"/api/ssh/keys/add", "/api/ssh/keys/remove"} {
		code, d := call("POST", path, map[string]any{"key": "k", "id": "i"}, "alice@example.com", "member")
		if code != 403 || d["ok"] != false {
			t.Fatal(path, code, d)
		}
	}
	for _, c := range []struct {
		method, path string
		body         any
	}{{"GET", "/api/admin/ssh", nil}, {"POST", "/api/admin/ssh/settings", map[string]any{"enabled": true}},
		{"POST", "/api/admin/ssh/remove", map[string]any{"account": "bob", "id": "x"}}} {
		if code, d := call(c.method, c.path, c.body, "", "admin"); code != 200 {
			t.Fatal(c.path, code, d)
		}
	}
	want := []string{
		`{"login": "pat@example.com", "op": "ssh_keys"}`,
		`{"key": "ssh-ed25519 AAAA x", "login": "pat@example.com", "op": "ssh_key_add"}`,
		`{"id": "abc+/d", "login": "pat@example.com", "op": "ssh_key_remove"}`,
		`{"actor": "pat@example.com", "op": "ssh_get", "role": "admin"}`,
		`{"actor": "pat@example.com", "enabled": true, "op": "ssh_settings", "role": "admin"}`,
		`{"account": "bob", "actor": "pat@example.com", "id": "x", "op": "ssh_remove", "role": "admin"}`,
	}
	if len(*seen) != len(want) {
		t.Fatal(len(*seen), *seen)
	}
	for i, w := range want {
		if got := pyjson.String((*seen)[i]); got != w {
			t.Errorf("%d: %s", i, got)
		}
	}
}

// ------------------------------------------------ tests/test_cleanup.py's dashboard parts

func TestOnlyThePersonReadsWhatTheirCopyHolds(t *testing.T) {
	s, _ := dashServer(t)
	seen := fakeHelper(t, func(p map[string]any) helperclient.Answer { return helperclient.Answer{"ok": true} })
	for _, actor := range []string{"", "alice@example.com"} {
		h := map[string]string{"X-Tailnet-User": "pat@example.com", "X-Tinyguy-User": "pat", "X-Tinyguy-Role": "member"}
		if actor != "" {
			h["X-Tinyguy-Actor"] = actor
		}
		want := 200
		if actor != "" {
			want = 403
		}
		if w := get(s, "/api/projects/remove-diff?name=web&kind=working&path=a.txt", h); w.Code != want {
			t.Fatal(actor, w.Code)
		}
	}
	if len(*seen) != 1 || pyjson.String((*seen)[0]) != `{"kind": "working", "login": "pat@example.com", "name": "web", "op": "copy_diff", "path": "a.txt", "ref": ""}` {
		t.Fatal(*seen)
	}
}

func TestDashboardStateShowsTheDate(t *testing.T) {
	c, _ := config.Parse(map[string]any{"domain": "example.com"}, nil, nil)
	l := lists.PersonalList{Unix: "pat", Copies: []config.Project{{Name: "web", Repo: "Org/web", Label: "web", RemovedAt: 1_800_000_000}}}
	os.WriteFile(cleanup.SettingsFile, []byte(`{"version": 1, "on": true, "grace_days": 7}`), 0o644)
	on := field(BuildState(c, l), "projects").([]*pyjson.Ordered)[0]
	os.WriteFile(cleanup.SettingsFile, []byte(`{"version": 1, "on": false, "grace_days": 7}`), 0o644)
	off := field(BuildState(c, l), "projects").([]*pyjson.Ordered)[0]
	os.Remove(cleanup.SettingsFile)
	due := cleanup.DeleteOn(1_800_000_000, cleanup.Settings{On: true, GraceDays: 7})
	if field(on, "removed_at") != int64(1_800_000_000) || field(on, "delete_on") != due || field(on, "delete_day") != cleanup.Day(due) {
		t.Fatal("on", pyjson.String(on))
	}
	if field(off, "delete_on") != int64(0) || field(off, "delete_day") != "" {
		t.Fatal("off", pyjson.String(off))
	}
	// FromDict (the dashboard's read of my_list) keeps the mark.
	var d map[string]any
	dec := json.NewDecoder(bytes.NewReader(pyjson.MustDumps(l.Dict(), pyjson.Default)))
	dec.UseNumber()
	if err := dec.Decode(&d); err != nil {
		t.Fatal(err)
	}
	cp, err := lists.FromDict(d, "").Copy("web")
	if err != nil || cp.RemovedAt != 1_800_000_000 {
		t.Fatal(cp, err)
	}
}

// ------------------------------------------------ Install updates (the machine's packages)

func TestUpdatesRoutes(t *testing.T) {
	s, _ := dashServer(t)
	answer := helperclient.Answer{"ok": true, "running": true, "finished": 0}
	seen := fakeHelper(t, func(p map[string]any) helperclient.Answer { return answer })
	forgot := 0
	old := ForgetFacts
	ForgetFacts = func() { forgot++ }
	t.Cleanup(func() { ForgetFacts = old })

	if w := postJSON(s, "/api/admin/updates/install", admin, map[string]any{"role": "admin", "actor": "x"}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := pyjson.String((*seen)[0]); got != `{"actor": "alice@example.com", "op": "updates_install", "role": "admin"}` {
		t.Fatal(got)
	}
	if w := get(s, "/api/admin/updates/status", admin); w.Code != 200 || decode(t, w)["running"] != true {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := pyjson.String((*seen)[1]); got != `{"actor": "alice@example.com", "op": "updates_status", "role": "admin"}` {
		t.Fatal(got)
	}
	if forgot != 0 {
		t.Fatal("forgot the facts while it runs")
	}
	// Finished: the machine monitor's facts are read again, once per run.
	answer = helperclient.Answer{"ok": true, "running": false, "finished": 200}
	get(s, "/api/admin/updates/status", admin)
	get(s, "/api/admin/updates/status", admin)
	if forgot != 1 {
		t.Fatal(forgot)
	}
	answer = helperclient.Answer{"ok": true, "running": false, "finished": 300}
	get(s, "/api/admin/updates/status", admin)
	if forgot != 2 {
		t.Fatal(forgot)
	}
	// A refusal is the page's error.
	answer = helperclient.Answer{"ok": false, "error": "admins only"}
	if w := get(s, "/api/admin/updates/status", admin); w.Code != 400 {
		t.Fatal(w.Code)
	}
	// Members: neither route; the status isn't asked of the helper for them.
	n := len(*seen)
	for _, path := range []string{"/api/admin/updates/install", "/api/admin/updates/status"} {
		if PathAllowed("member", path) || PathAllowed("invited", path) || !PathAllowed("admin", path) {
			t.Error(path)
		}
	}
	if w := get(s, "/api/admin/updates/status", member); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if len(*seen) != n {
		t.Fatal("asked the helper for a member", (*seen)[n:])
	}
	// (/auth keeps members off /api/admin; behind it, the helper refuses a member's role.)
	if w := postJSON(s, "/api/admin/updates/install", member, map[string]any{"role": "admin"}); w.Code != 400 ||
		pyjson.String((*seen)[n]) != `{"actor": "pat@example.com", "op": "updates_install", "role": "member"}` {
		t.Fatal(w.Code, pyjson.String((*seen)[n]))
	}
}
