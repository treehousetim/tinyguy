// API v1's framework (tests/test_api_v1.py's Framework): routes, the caller, Act-As,
// scopes, errors, jobs. The token rules and the helper's api_token_* operations are
// internal/apitokens's and internal/helper/sshapi's tests; the dashboard's /auth for
// /api/v1 and /mcp, the Settings endpoints and View as are internal/dashboard's.
package apiv1_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/apiv1"
	"github.com/treehousetim/tinyguy/internal/apiv1/apiv1test"
	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	code := m.Run()
	done()
	os.Exit(code)
}

// asJSON is an answer as decoded JSON (what a client reads).
func asJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := pyjson.Dumps(v, pyjson.Default)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func errCode(t *testing.T, v any) string {
	t.Helper()
	e, _ := asJSON(t, v)["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func errMessage(t *testing.T, v any) string {
	t.Helper()
	e, _ := asJSON(t, v)["error"].(map[string]any)
	s, _ := e["message"].(string)
	return s
}

type framework struct {
	tb                 *apiv1test.Backend
	asked              []map[string]any
	pat, alice, reader string
}

func newFramework(t *testing.T) *framework {
	f := &framework{}
	f.tb = apiv1test.New(func(p map[string]any) map[string]any {
		f.asked = append(f.asked, p)
		return map[string]any{"ok": true, "branches": []any{"main"}}
	}).Install()
	t.Cleanup(f.tb.Uninstall)
	f.tb.AddPerson("bob@example.com", "admin", "", "")
	f.tb.AddPerson("gone@example.com", "", "revoked", "")
	f.pat = f.tb.Token("pat@example.com", nil, "", "", 0)
	f.alice = f.tb.Token("alice@example.com", nil, "ops", "admin", 0)
	f.reader = f.tb.Token("pat@example.com", []string{"read"}, "ro", "", 0)
	return f
}

func TestMeAndErrors(t *testing.T) {
	f := newFramework(t)
	st, b := apiv1.Dispatch("GET", "/api/v1/me", apiv1test.Bearer(f.pat), nil)
	m := asJSON(t, b)
	tok := m["token"].(map[string]any)
	if st != 200 || m["login"] != "pat@example.com" || m["unix"] != "pat" || m["role"] != "member" || tok["name"] != "test" {
		t.Fatalf("me: %d %v", st, m)
	}
	if _, ok := m["acting_as"]; ok {
		t.Fatal("acting_as without Act-As")
	}
	if st, b := apiv1.Dispatch("GET", "/api/v1/me", http.Header{}, nil); st != 401 || errCode(t, b) != "unauthorized" {
		t.Fatalf("no token: %d %v", st, asJSON(t, b))
	}
	if st, _ := apiv1.Dispatch("GET", "/api/v1/me", apiv1test.Bearer("tg_"+strings.Repeat("x", 43)), nil); st != 401 {
		t.Fatalf("unknown token: %d", st)
	}
	h := http.Header{}
	h.Set("authorization", "bearer "+f.pat)
	if st, _ := apiv1.Dispatch("GET", "/API/V1/me/", h, nil); st != 200 {
		t.Fatalf("case and trailing slash: %d", st)
	}
	if st, b := apiv1.Dispatch("GET", "/api/v1/nothing", apiv1test.Bearer(f.pat), nil); st != 404 || errCode(t, b) != "not_found" {
		t.Fatalf("nothing: %d", st)
	}
	if st, _ := apiv1.Dispatch("POST", "/api/v1/me", apiv1test.Bearer(f.pat), nil); st != 405 {
		t.Fatalf("POST /me: %d", st)
	}
	if st, _ := apiv1.Dispatch("GET", "/api/v1/../me", apiv1test.Bearer(f.pat), nil); st != 404 {
		t.Fatalf("..: %d", st)
	}
}

func TestRouteFieldsScopeAndHelper(t *testing.T) {
	f := newFramework(t)
	var seenParams map[string]string
	var seenBody map[string]any
	r, err := apiv1.Add(apiv1.Route{Method: "POST", Path: "/tests/{name}/thing", Scope: "control", Summary: "t", MCP: "test_thing",
		Body:  []apiv1.Field{{Name: "n", Type: "integer", Required: true, Desc: "a number"}, {Name: "flag", Type: "boolean"}},
		Query: []apiv1.Field{{Name: "lines", Type: "integer"}},
		Fn: func(c *apiv1.Ctx, params map[string]string, body map[string]any) (int, any, error) {
			seenParams, seenBody = params, body
			r, err := c.Helper(map[string]any{"op": "branches", "name": params["name"], "login": "evil"})
			if err != nil {
				return 0, nil, err
			}
			return 200, []any{r}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { apiv1.Remove(r) })

	st, b := apiv1.Dispatch("POST", "/api/v1/tests/a%20b/thing?lines=5", apiv1test.Bearer(f.pat), []byte(`{"n": 3}`))
	m := asJSON(t, b)
	items, _ := m["items"].([]any)
	if st != 200 || len(items) != 1 || !reflect.DeepEqual(items[0].(map[string]any)["branches"], []any{"main"}) {
		t.Fatalf("thing: %d %v", st, m)
	}
	if !reflect.DeepEqual(seenParams, map[string]string{"name": "a b", "lines": "5"}) || pyjson.String(seenBody) != `{"n": 3}` {
		t.Fatalf("seen %v %v", seenParams, seenBody)
	}
	last := f.asked[len(f.asked)-1]
	want := map[string]any{"op": "branches", "name": "a b", "login": "pat@example.com", "actor": "pat@example.com", "role": "member"}
	if !reflect.DeepEqual(last, want) {
		t.Fatalf("asked %v", last)
	}
	for _, c := range []struct{ raw, q string }{{`{"n": "3"}`, ""}, {`{"n": true}`, ""}, {`{}`, ""}, {`{"n": 1, "x": 1}`, ""},
		{`[1]`, ""}, {`nope`, ""}, {`{"n": 1}`, "?lines=x"}, {`{"n": 3.0}`, ""}} {
		st, b := apiv1.Dispatch("POST", "/api/v1/tests/a/thing"+c.q, apiv1test.Bearer(f.pat), []byte(c.raw))
		if st != 400 || errCode(t, b) != "bad_request" {
			t.Errorf("%s%s: %d %v", c.raw, c.q, st, asJSON(t, b))
		}
	}
	_, b = apiv1.Dispatch("POST", "/api/v1/tests/a/thing", apiv1test.Bearer(f.pat), []byte(`{"n": 1, "x": 1}`))
	if msg := errMessage(t, b); msg != "Unknown field 'x'; this call takes n, flag." {
		t.Errorf("unknown field: %q", msg)
	}
	_, b = apiv1.Dispatch("POST", "/api/v1/tests/a/thing", apiv1test.Bearer(f.pat), []byte(`{"n": "3"}`))
	if msg := errMessage(t, b); msg != "n is an integer." {
		t.Errorf("type: %q", msg)
	}
	if st, _ := apiv1.Dispatch("POST", "/api/v1/tests/a%2Fb/thing", apiv1test.Bearer(f.pat), []byte(`{"n": 1}`)); st != 404 {
		t.Fatalf("a/b: %d", st)
	}
	if st, b := apiv1.Dispatch("POST", "/api/v1/tests/a/thing", apiv1test.Bearer(f.reader), []byte(`{"n": 1}`)); st != 403 || errCode(t, b) != "forbidden" {
		t.Fatalf("reader: %d", st)
	}
	f.tb.SetFake(func(map[string]any) map[string]any {
		return map[string]any{"ok": false, "error": "you have no copy called a"}
	})
	st, b = apiv1.Dispatch("POST", "/api/v1/tests/a/thing", apiv1test.Bearer(f.pat), []byte(`{"n": 1}`))
	if got := string(pyjson.MustDumps(b, pyjson.Default)); st != 400 || got != `{"error": {"code": "refused", "message": "you have no copy called a"}}` {
		t.Fatalf("refused: %d %s", st, got)
	}
	f.tb.Fake = func(map[string]any) (map[string]any, error) { return nil, helperclient.ErrNoHelper }
	if st, b := apiv1.Dispatch("POST", "/api/v1/tests/a/thing", apiv1test.Bearer(f.pat), []byte(`{"n": 1}`)); st != 503 || errCode(t, b) != "unavailable" {
		t.Fatalf("no helper: %d", st)
	}
	f.tb.Fake = func(map[string]any) (map[string]any, error) { return nil, errors.New("connection refused") }
	_, b = apiv1.Dispatch("POST", "/api/v1/tests/a/thing", apiv1test.Bearer(f.pat), []byte(`{"n": 1}`))
	if msg := errMessage(t, b); msg != "The account helper didn't answer: connection refused" {
		t.Fatalf("no answer: %q", msg)
	}
}

func TestActAs(t *testing.T) {
	f := newFramework(t)
	st, b := apiv1.Dispatch("GET", "/api/v1/me", apiv1test.Bearer(f.alice, "Act-As", "pat@example.com"), nil)
	m := asJSON(t, b)
	if st != 200 || m["login"] != "pat@example.com" || m["acting_as"] != "pat@example.com" ||
		m["token"].(map[string]any)["login"] != "alice@example.com" {
		t.Fatalf("act as: %d %v", st, m)
	}
	if a := f.tb.Audits(); !reflect.DeepEqual(a, []string{"as=pat@example.com op=GET /me by=alice@example.com via token ops"}) {
		t.Fatalf("audits %v", a)
	}
	for _, c := range []struct{ tok, who string }{{f.pat, "alice@example.com"}, {f.alice, "bob@example.com"},
		{f.alice, "gone@example.com"}, {f.alice, "x@example.com"}} {
		st, b := apiv1.Dispatch("GET", "/api/v1/me", apiv1test.Bearer(c.tok, "Act-As", c.who), nil)
		if st != 403 || errCode(t, b) != "forbidden" {
			t.Errorf("%s: %d", c.who, st)
		}
	}
}

func TestPersonOnlyOpsUnderActAs(t *testing.T) {
	f := newFramework(t)
	c, err := apiv1.Authenticate(apiv1test.Bearer(f.alice, "Act-As", "pat"), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"ssh_key_add", "copy_check", "copy_diff", "git_send", "git_combine", "git_resolve", "secrets_set", "api_token_create"} {
		_, err := c.Helper(map[string]any{"op": op})
		var ae *apiv1.ApiError
		if !errors.As(err, &ae) || ae.Status != 403 {
			t.Errorf("%s: %v", op, err)
		}
	}
	if _, err := c.Helper(map[string]any{"op": "branches", "name": "web"}); err != nil {
		t.Fatal(err)
	}
	a := f.tb.Audits()
	if a[len(a)-1] != "as=pat@example.com op=branches name=web by=alice@example.com via token ops" {
		t.Fatalf("audit %q", a[len(a)-1])
	}
	if f.asked[len(f.asked)-1]["actor"] != "pat@example.com" {
		t.Fatalf("actor %v", f.asked[len(f.asked)-1])
	}
}

func TestDispatchAs(t *testing.T) {
	f := newFramework(t)
	c, err := apiv1.Authenticate(apiv1test.Bearer(f.alice), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	whoami := apiv1.FindTool("whoami")
	st, b := apiv1.DispatchAs(c, whoami, map[string]any{"act_as": "pat@example.com"}, nil, "", "mcp")
	if m := asJSON(t, b); st != 200 || m["acting_as"] != "pat@example.com" {
		t.Fatalf("as pat: %d %v", st, m)
	}
	if a := f.tb.Audits(); !strings.Contains(a[len(a)-1], "mcp whoami: GET /me") {
		t.Fatalf("audit %q", a[len(a)-1])
	}
	st, b = apiv1.DispatchAs(c, whoami, map[string]any{}, nil, "", "mcp")
	if m := asJSON(t, b); st != 200 || m["login"] != "alice@example.com" {
		t.Fatalf("self: %d %v", st, m)
	}
	if st, _ := apiv1.DispatchAs(c, whoami, map[string]any{}, nil, "bob@example.com", "mcp"); st != 403 {
		t.Fatalf("as bob: %d", st)
	}
}

func waitJob(t *testing.T, path, tok string) map[string]any {
	t.Helper()
	var j map[string]any
	for i := 0; i < 250; i++ {
		_, b := apiv1.Dispatch("GET", path, apiv1test.Bearer(tok), nil)
		j = asJSON(t, b)
		if j["state"] != "running" {
			return j
		}
		time.Sleep(20 * time.Millisecond)
	}
	return j
}

func TestJobs(t *testing.T) {
	f := newFramework(t)
	c, err := apiv1.Authenticate(apiv1test.Bearer(f.pat), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	f.tb.SetFake(func(map[string]any) map[string]any {
		select {
		case <-gate:
		case <-time.After(5 * time.Second):
		}
		return map[string]any{"ok": true, "output": "cloned\n"}
	})
	st, b, err := c.Job("clone", map[string]any{"op": "clone", "name": "web"}, nil)
	if err != nil || st != 202 {
		t.Fatalf("job: %d %v", st, err)
	}
	id, _ := b.Get("job")
	path := "/api/v1/jobs/" + id.(string)
	st, jb := apiv1.Dispatch("GET", path, apiv1test.Bearer(f.pat), nil)
	if j := asJSON(t, jb); st != 200 || j["state"] != "running" || j["finished"] != nil {
		t.Fatalf("running: %d %v", st, j)
	}
	close(gate)
	j := waitJob(t, path, f.pat)
	if j["state"] != "done" || j["output_tail"] != "cloned\n" || j["result"].(map[string]any)["ok"] != true || j["finished"] == nil {
		t.Fatalf("done: %v", j)
	}
	if st, _ := apiv1.Dispatch("GET", path, apiv1test.Bearer(f.alice), nil); st != 404 { // someone else's job
		t.Fatalf("someone else's: %d", st)
	}
	f.tb.SetFake(func(map[string]any) map[string]any { return map[string]any{"ok": false, "error": "no"} })
	_, b, _ = c.Job("clone", map[string]any{"op": "clone", "name": "web"}, nil)
	id, _ = b.Get("job")
	j = waitJob(t, "/api/v1/jobs/"+id.(string), f.pat)
	if j["state"] != "failed" || j["result"].(map[string]any)["error"].(map[string]any)["message"] != "no" {
		t.Fatalf("failed: %v", j)
	}
}

func TestJobFollow(t *testing.T) {
	f := newFramework(t)
	c, _ := apiv1.Authenticate(apiv1test.Bearer(f.pat), nil, "")
	looks := 0
	follow := func(c *apiv1.Ctx, answer map[string]any) (string, string, any, error) {
		looks++
		return "done", strings.Repeat("x", apiv1.Tail+10), map[string]any{"looks": looks}, nil
	}
	_, b, _ := c.Job("checks_run", map[string]any{"op": "checks_run"}, follow)
	id, _ := b.Get("job")
	j := waitJob(t, "/api/v1/jobs/"+id.(string), f.pat)
	if j["state"] != "done" || len(j["output_tail"].(string)) != apiv1.Tail || j["kind"] != "checks_run" {
		t.Fatalf("follow: %v", j)
	}
}

func TestRegistryRefusesMistakes(t *testing.T) {
	noop := func(*apiv1.Ctx, map[string]string, map[string]any) (int, any, error) { return 200, nil, nil }
	for _, r := range []apiv1.Route{
		{Method: "GET", Path: "/me", Scope: "read", Summary: "x"},
		{Method: "GET", Path: "/x", Scope: "root", Summary: "x"},
		{Method: "GET", Path: "x", Scope: "read", Summary: "x"},
		{Method: "GET", Path: "/a/{Bad}", Scope: "read", Summary: "x"},
		{Method: "TRACE", Path: "/x", Scope: "read", Summary: "x"},
		{Method: "GET", Path: "/x", Scope: "read", Summary: "x", Body: []apiv1.Field{{Name: "a", Type: "float"}}},
		{Method: "GET", Path: "/y", Scope: "read", Summary: "x", MCP: "whoami"},
	} {
		r.Fn = noop
		if added, err := apiv1.Add(r); err == nil {
			apiv1.Remove(added)
			t.Errorf("%s %s: accepted", r.Method, r.Path)
		}
	}
	_, err := apiv1.Add(apiv1.Route{Method: "GET", Path: "/x", Scope: "root", Summary: "x", Fn: noop})
	if err == nil || err.Error() != "GET /x: unknown scope 'root'" {
		t.Fatalf("message: %v", err)
	}
}

func TestSplitPathAndMatch(t *testing.T) {
	rel, q, err := apiv1.SplitPath("/api/v1/copies/a%20b/logs?lines=5&x=1&x=2&flag&y=a+b")
	if err != nil || rel != "/copies/a%20b/logs" || !reflect.DeepEqual(q, map[string]string{"lines": "5", "x": "2", "flag": "", "y": "a b"}) {
		t.Fatalf("split: %q %v %v", rel, q, err)
	}
	if rel, _, err := apiv1.SplitPath("/api/v1/me#x"); err != nil || rel != "/me" {
		t.Fatalf("fragment: %q %v", rel, err)
	}
	for _, p := range []string{"/api/v2/me", "/api", "/other/v1/me", "/api/v1//me", "/api/v1/%2e%2e/me"} {
		if _, _, err := apiv1.SplitPath(p); err == nil {
			t.Errorf("%s: accepted", p)
		}
	}
	r, v, err := apiv1.Match("GET", "/copies/%E2%9C%93/site")
	if err != nil || r.Path != "/copies/{name}/site" || v["name"] != "✓" {
		t.Fatalf("match: %v %v %v", r, v, err)
	}
	_, _, err = apiv1.Match("PUT", "/copies/app/site")
	if err == nil || err.Error() != "/copies/app/site doesn't take PUT; it takes GET, POST." {
		t.Fatalf("405: %v", err)
	}
	if _, _, err := apiv1.Match("GET", "/copies/%0a/site"); err == nil {
		t.Fatal("a control character in a name")
	}
}

func TestStripANSI(t *testing.T) {
	if got := apiv1.StripANSI("\x1b[1;32mgreen\x1b[0m \x1b]0;title\x07done\r\x1bM\tx\n"); got != "green done\tx\n" {
		t.Fatalf("%q", got)
	}
}

func TestHelperTimeouts(t *testing.T) {
	// A prompt's wait (at most WaitMax seconds) fits in the default 900 seconds.
	if _, ok := apiv1.HelperTimeouts["agent_prompt"]; ok || apiv1.WaitMax >= 900 {
		t.Fatal("agent_prompt's timeout")
	}
	if apiv1.HelperTimeouts["clone"] != 2*3600+60 || apiv1.HelperTimeouts["reset"] != 2*3600+60 {
		t.Fatal("clone and reset")
	}
}

// A helper that answers api_token_check without the person (the Python's r["login"]) is
// a 500 naming KeyError, never a call that goes on as an empty login.
func TestTokenCheckWithoutTheLoginIsAnError(t *testing.T) {
	saved := apiv1.Helper
	t.Cleanup(func() { apiv1.Helper = saved })
	asked := 0
	apiv1.Helper = func(p map[string]any) (map[string]any, error) {
		asked++
		return map[string]any{"ok": true, "account": "pat", "role": "member",
			"token": map[string]any{"name": "t", "scopes": []any{"read"}}}, nil
	}
	st, b := apiv1.Dispatch("GET", "/api/v1/me", apiv1test.Bearer("tg_"+strings.Repeat("x", 43)), nil)
	if st != 500 || errCode(t, b) != "internal" || errMessage(t, b) != "The call hit an error (KeyError)." {
		t.Fatalf("no login: %d %v", st, asJSON(t, b))
	}
	if asked != 1 {
		t.Fatalf("asked the helper %d times", asked)
	}
}
