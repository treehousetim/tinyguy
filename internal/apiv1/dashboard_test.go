// The dashboard's part of API v1 (tests/test_api_v1.py's Dashboard): /auth lets tailnet
// devices reach /api/v1 and /mcp without an identity (the token decides); a request to
// /api/v1 reaches Dispatch through the dashboard's API entry (which this package's init
// hooks in); the Settings endpoints for API tokens; View as refusing another admin.
package apiv1_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/apiv1/apiv1test"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dashboard"
	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/users"
)

var tailnet = map[string]*dashboard.Whois{
	"100.64.0.1": {Login: "alice@example.com", Device: "mac"},
	"100.64.0.2": {Login: "pat@example.com", Device: "phone"},
	"100.64.0.3": {Login: "stranger@example.com", Device: "ci"},
}

type noState struct{}

func (noState) Get(unix, login string) any { return map[string]any{} }

// dashboardServer is the Python's Dashboard fixture: the people (PEOPLE), this machine at
// 100.64.0.9, live help.
func dashboardServer(t *testing.T) (*dashboard.Server, *dashboard.LiveHub) {
	t.Helper()
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "passwd"), []byte("pat:x:1001:1001::/home/pat:/bin/bash\n"+
		"alice:x:1002:1002::/home/alice:/bin/bash\nbob:x:1003:1003::/home/bob:/bin/bash\n"), 0o644)
	os.WriteFile(filepath.Join(d, "group"), []byte("pat:x:1001:\n"), 0o644)
	oldP, oldG := pwd.PasswdFile, pwd.GroupFile
	pwd.PasswdFile, pwd.GroupFile = filepath.Join(d, "passwd"), filepath.Join(d, "group")
	t.Cleanup(func() { pwd.PasswdFile, pwd.GroupFile = oldP, oldG })
	id := &dashboard.Identity{WhoisFn: func(ip string) *dashboard.Whois { return tailnet[ip] },
		OwnerFn: func() string { return "alice@example.com" }}
	id.SetOwnAddresses("100.64.0.9")
	reg := &users.Registry{Users: []*users.User{
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"},
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"},
		{Login: "bob@example.com", Unix: "bob", Role: "admin", Status: "active"},
		{Login: "gone@example.com", Unix: "gone", Role: "member", Status: "revoked"},
		{Login: "new@example.com", Unix: "newbie", Role: "member", Status: "invited"}}}
	acc := &dashboard.Access{Identity: id, Me: "tg",
		LoadConfig: func() (*config.Config, error) {
			return config.Parse(map[string]any{"domain": "example.com", "admin_account": "tg"}, nil, nil)
		},
		LoadRegistry: func() (*users.Registry, error) { return reg, nil }}
	s := dashboard.NewServer(id, acc)
	s.SetSiteNames("example.com", "tinyguy.example.com")
	s.Static = t.TempDir()
	hub := dashboard.NewLiveHub(nil)
	dashboard.Install(s, hub, noState{}, nil)
	return s, hub
}

func authCall(s *dashboard.Server, ip, uri string) *http.Response {
	r := httptest.NewRequest("GET", "/auth?route=dashboard", nil)
	r.Header.Set("X-Forwarded-For", ip)
	r.Header.Set("X-Forwarded-Uri", uri)
	r.Header.Set("X-Forwarded-Host", "tinyguy.example.com")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w.Result()
}

func TestAuthLetsTailnetDevicesReachTheAPIWithoutAnIdentity(t *testing.T) {
	s, hub := dashboardServer(t)
	for _, uri := range []string{"/api/v1/me", "/API/v1/copies?x=1", "/mcp", "/mcp/"} {
		r := authCall(s, "100.64.0.3", uri) // not invited: the token decides
		if r.StatusCode != 204 || r.Header.Get("X-Tinyguy-Role") != "api" || r.Header.Get("X-Tinyguy-User") != "" {
			t.Fatalf("%s: %d %v", uri, r.StatusCode, r.Header)
		}
	}
	// View as doesn't reach the API.
	hub.Impersonate("alice@example.com", dashboard.Impersonation{Login: "pat@example.com", Unix: "pat", Role: "member"})
	r := authCall(s, "100.64.0.1", "/api/v1/me")
	hub.StopImpersonating("alice@example.com")
	if _, ok := r.Header["X-Tinyguy-Actor"]; ok || r.Header.Get("X-Tinyguy-Role") != "api" {
		t.Fatalf("view as: %v", r.Header)
	}
	for _, ip := range []string{"192.0.2.1", "100.64.0.8", "100.64.0.9"} { // off the tailnet, unknown, this machine
		if r := authCall(s, ip, "/api/v1/me"); r.StatusCode != 403 {
			t.Fatalf("%s: %d", ip, r.StatusCode)
		}
	}
	if r := authCall(s, "100.64.0.3", "/api/v1/../state"); r.StatusCode != 403 { // not the API: the person's rules
		t.Fatalf("../state: %d", r.StatusCode)
	}
}

func TestTokensEndpointsAndViewAs(t *testing.T) {
	s, hub := dashboardServer(t)
	var asked []map[string]any
	old := dashboard.HelperRequest
	dashboard.HelperRequest = func(p map[string]any, socket string, timeout time.Duration) (helperclient.Answer, error) {
		asked = append(asked, p)
		return helperclient.Answer{"ok": true}, nil
	}
	t.Cleanup(func() { dashboard.HelperRequest = old })
	h := map[string]string{"X-Tailnet-User": "pat@example.com", "X-Tinyguy-User": "pat", "X-Tinyguy-Role": "member",
		"Content-Type": "application/json"}
	body := `{"name": "n", "scopes": ["read"], "days": 30}`
	for _, c := range [][3]string{{"GET", "/api/tokens", ""}, {"POST", "/api/tokens/create", body},
		{"POST", "/api/tokens/revoke", `{"id": "abc"}`}} {
		if r := dashboardCall(t, s, c[0], c[1], h, c[2]); r.StatusCode != 200 {
			t.Fatalf("%s: %d", c[1], r.StatusCode)
		}
	}
	var ops []string
	for _, a := range asked {
		ops = append(ops, a["op"].(string))
	}
	if strings.Join(ops, " ") != "api_tokens api_token_create api_token_revoke" || asked[1]["login"] != "pat@example.com" {
		t.Fatalf("asked %v", asked)
	}
	// While an admin views the page as pat: none of it.
	va := map[string]string{"X-Tinyguy-Actor": "alice@example.com"}
	for k, v := range h {
		va[k] = v
	}
	for _, c := range [][3]string{{"GET", "/api/tokens", ""}, {"POST", "/api/tokens/create", body},
		{"POST", "/api/tokens/revoke", `{"id": "abc"}`}} {
		if r := dashboardCall(t, s, c[0], c[1], va, c[2]); r.StatusCode != 403 {
			t.Fatalf("view as %s: %d", c[1], r.StatusCode)
		}
	}
	if len(asked) != 3 {
		t.Fatalf("asked %v", asked)
	}
	adm := map[string]string{"X-Tailnet-User": "alice@example.com", "X-Tinyguy-User": "alice", "X-Tinyguy-Role": "admin",
		"Content-Type": "application/json"}
	r := dashboardCall(t, s, "POST", "/api/impersonate/start", adm, `{"login": "bob@example.com"}`)
	var out map[string]any
	json.NewDecoder(r.Body).Decode(&out)
	if e, _ := out["error"].(string); r.StatusCode != 403 || !strings.Contains(e, "another admin") {
		t.Fatalf("another admin: %d %v", r.StatusCode, out)
	}
	if hub.Impersonating("alice@example.com") != nil {
		t.Fatal("impersonating")
	}
}

func dashboardCall(t *testing.T, s *dashboard.Server, method, path string, hdr map[string]string, body string) *http.Response {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	if body != "" { // as a client sends it (the dashboard reads the header)
		r.Header.Set("Content-Length", strconv.Itoa(len(body)))
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w.Result()
}

func TestDispatchThroughTheDashboard(t *testing.T) {
	tb := apiv1test.New(nil).Install()
	t.Cleanup(tb.Uninstall)
	tok := tb.Token("pat@example.com", nil, "", "", 0)
	s := dashboard.NewServer(&dashboard.Identity{}, &dashboard.Access{})
	s.Static = t.TempDir()

	resp := dashboardCall(t, s, "GET", "/api/v1/me", map[string]string{"Authorization": "Bearer " + tok,
		"X-Tinyguy-Role": dashboard.APIRole}, "")
	var me map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&me); err != nil || resp.StatusCode != 200 || me["login"] != "pat@example.com" {
		t.Fatalf("me: %d %v %v", resp.StatusCode, me, err)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content type %q", ct)
	}
	resp = dashboardCall(t, s, "GET", "/api/v1/me", map[string]string{"X-Tinyguy-Role": dashboard.APIRole}, "")
	if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") != `Bearer realm="tinyguy"` {
		t.Fatalf("no token: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	if resp := dashboardCall(t, s, "DELETE", "/api/v1/me", map[string]string{"Authorization": "Bearer " + tok}, ""); resp.StatusCode != 405 {
		t.Fatalf("DELETE /me: %d", resp.StatusCode)
	}
	// A body that isn't JSON by its Content-Type is refused before the API sees it.
	resp = dashboardCall(t, s, "POST", "/api/v1/copies", map[string]string{"Authorization": "Bearer " + tok,
		"Content-Type": "text/plain"}, `{"from": "catalog"}`)
	if resp.StatusCode != 415 {
		t.Fatalf("text/plain: %d", resp.StatusCode)
	}
	// The API's pass opens nothing else.
	if resp := dashboardCall(t, s, "GET", "/api/state", map[string]string{"X-Tinyguy-Role": dashboard.APIRole}, ""); resp.StatusCode != 403 {
		t.Fatalf("/api/state: %d", resp.StatusCode)
	}
}
