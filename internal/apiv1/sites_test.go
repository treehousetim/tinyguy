// API v1, a copy's site, logs, migrate, reset, checks, errors and Remote Control
// (tests/test_api_v1_sites.py): each endpoint sends the helper op the dashboard's own
// buttons send, and refuses what it should before the helper is asked. The Python calls
// the handlers with a stand-in ctx; here they run through Dispatch with a fake helper.
package apiv1_test

import (
	"reflect"
	"testing"

	"github.com/treehousetim/tinyguy/internal/apiv1"
	"github.com/treehousetim/tinyguy/internal/apiv1/apiv1test"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

type sitesAPI struct {
	tb     *apiv1test.Backend
	tok    string
	copies map[string]any
	refuse string
}

func newSitesAPI(t *testing.T) *sitesAPI {
	s := &sitesAPI{copies: j(`{"app": {"exists": true, "serve": "active", "site": "https://a.example", "health": "ok",
	  "ports": [4000, 4001]}}`)}
	s.tb = apiv1test.New(func(p map[string]any) map[string]any {
		if s.refuse != "" {
			return map[string]any{"ok": false, "error": s.refuse}
		}
		if p["op"] == "copies" {
			return map[string]any{"ok": true, "copies": s.copies}
		}
		return j(`{"ok": true, "site": "https://a.example", "log": "line\n", "output": "done", "started": false,
		  "rc": "on", "checks": [{"name": "t"}], "running": false}`)
	}).Install()
	t.Cleanup(s.tb.Uninstall)
	s.tok = s.tb.Token("pat@example.com", nil, "", "", 0)
	return s
}

func (s *sitesAPI) call(t *testing.T, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var raw []byte
	if body != nil {
		raw = pyjson.MustDumps(body, pyjson.Default)
	}
	st, out := apiv1.Dispatch(method, "/api/v1"+path, apiv1test.Bearer(s.tok), raw)
	return st, asJSON(t, out)
}

// calls is what reached the helper but the token checks, without the login, actor and
// role every call carries.
func (s *sitesAPI) calls() []map[string]any {
	var out []map[string]any
	for _, c := range s.tb.Calls() {
		if c["op"] == "api_token_check" {
			continue
		}
		m := map[string]any{}
		for k, v := range c {
			if k != "login" && k != "actor" && k != "role" {
				m[k] = v
			}
		}
		out = append(out, m)
	}
	return out
}

func TestSiteGet(t *testing.T) {
	s := newSitesAPI(t)
	st, out := s.call(t, "GET", "/copies/app/site", nil)
	want := map[string]any{"state": "active", "url": "https://a.example", "health": "ok", "ports": []any{4000.0, 4001.0}}
	if st != 200 || !reflect.DeepEqual(out, want) {
		t.Fatal(st, out)
	}
}

func TestSiteGetUnknownCopy(t *testing.T) {
	s := newSitesAPI(t)
	s.copies = j(`{"app": {"exists": false}}`)
	if st, _ := s.call(t, "GET", "/copies/app/site", nil); st != 404 {
		t.Fatal(st)
	}
}

func TestSiteSetActions(t *testing.T) {
	for action, on := range map[string]string{"start": "on", "stop": "off", "restart": "restart"} {
		s := newSitesAPI(t)
		st, out := s.call(t, "POST", "/copies/app/site", map[string]any{"action": action})
		if st != 200 || out["action"] != action || out["url"] != "https://a.example" {
			t.Fatal(st, out)
		}
		if c := s.calls(); !reflect.DeepEqual(c, []map[string]any{{"op": "serve", "name": "app", "on": on}}) {
			t.Fatal(c)
		}
	}
}

func TestSiteSetBadAction(t *testing.T) {
	s := newSitesAPI(t)
	if st, _ := s.call(t, "POST", "/copies/app/site", map[string]any{"action": "explode"}); st != 400 {
		t.Fatal(st)
	}
	if c := s.calls(); len(c) != 0 {
		t.Fatal(c)
	}
}

func TestSiteLogs(t *testing.T) {
	s := newSitesAPI(t)
	_, out := s.call(t, "GET", "/copies/app/logs?lines=50", nil)
	if !reflect.DeepEqual(out, map[string]any{"log": "line\n"}) {
		t.Fatal(out)
	}
	if c := s.calls(); pyjson.String(c) != `[{"lines": 50, "name": "app", "op": "site_log"}]` {
		t.Fatal(pyjson.String(c))
	}
	s.call(t, "GET", "/copies/app/logs", nil)
	if c := s.calls(); c[len(c)-1]["lines"] != 200 {
		t.Fatal(c)
	}
}

func TestSiteLogsBadLines(t *testing.T) {
	for _, bad := range []string{"0", "5001", "x", "-1"} {
		s := newSitesAPI(t)
		if st, _ := s.call(t, "GET", "/copies/app/logs?lines="+bad, nil); st != 400 {
			t.Errorf("%s: %d", bad, st)
		}
		if c := s.calls(); len(c) != 0 {
			t.Errorf("%s: %v", bad, c)
		}
	}
}

func TestMigrate(t *testing.T) {
	s := newSitesAPI(t)
	st, out := s.call(t, "POST", "/copies/app/migrate", nil)
	if st != 200 || !reflect.DeepEqual(out, map[string]any{"output": "done"}) {
		t.Fatal(st, out)
	}
	if c := s.calls(); !reflect.DeepEqual(c, []map[string]any{{"op": "migrate", "name": "app"}}) {
		t.Fatal(c)
	}
}

func TestResetNeedsTheCopysName(t *testing.T) {
	for _, body := range []map[string]any{{}, {"confirm": "other"}, {"confirm": ""}} {
		s := newSitesAPI(t)
		st, out := s.call(t, "POST", "/copies/app/reset", body)
		if st != 400 {
			t.Errorf("%v: %d", body, st)
		}
		if len(body) == 1 && out["error"].(map[string]any)["message"] != "confirm must be the copy's name, app" {
			t.Errorf("%v", out)
		}
		if c := s.calls(); len(c) != 0 {
			t.Errorf("%v: %v", body, c)
		}
	}
}

func TestReset(t *testing.T) {
	s := newSitesAPI(t)
	st, out := s.call(t, "POST", "/copies/app/reset", map[string]any{"confirm": "app"})
	if st != 200 || !reflect.DeepEqual(out, map[string]any{"started": false, "output": "done"}) {
		t.Fatal(st, out)
	}
	if c := s.calls(); !reflect.DeepEqual(c, []map[string]any{{"op": "reset", "name": "app"}}) {
		t.Fatal(c)
	}
}

func TestChecks(t *testing.T) {
	s := newSitesAPI(t)
	_, out := s.call(t, "GET", "/copies/app/checks", nil)
	if !reflect.DeepEqual(out["checks"], []any{map[string]any{"name": "t"}}) {
		t.Fatal(out)
	}
	if _, ok := out["ok"]; ok {
		t.Fatal("ok in the answer")
	}
	if s.calls()[0]["op"] != "checks" {
		t.Fatal(s.calls())
	}
}

func TestChecksRunIsAJob(t *testing.T) {
	s := newSitesAPI(t)
	st, out := s.call(t, "POST", "/copies/app/checks/run", nil)
	if st != 202 || len(out) != 1 || out["job"] == nil {
		t.Fatal(st, out)
	}
	path := "/api/v1/jobs/" + out["job"].(string)
	jb := waitJob(t, path, s.tok)
	if jb["kind"] != "checks_run" {
		t.Fatal(jb)
	}
	want := map[string]any{"op": "checks_run", "name": "app", "action": "run"}
	if c := s.calls(); !reflect.DeepEqual(c, []map[string]any{want}) {
		t.Fatal(c)
	}
	s2 := newSitesAPI(t)
	_, out = s2.call(t, "POST", "/copies/app/checks/run", map[string]any{"check": "lint"})
	waitJob(t, "/api/v1/jobs/"+out["job"].(string), s2.tok)
	if c := s2.calls(); c[0]["check"] != "lint" {
		t.Fatal(c)
	}
}

func TestErrors(t *testing.T) {
	s := newSitesAPI(t)
	s.call(t, "GET", "/copies/app/errors", nil)
	if s.calls()[0]["since_start"] != false {
		t.Fatal(s.calls())
	}
	s = newSitesAPI(t)
	s.call(t, "GET", "/copies/app/errors?since_start=true", nil)
	if s.calls()[0]["since_start"] != true {
		t.Fatal(s.calls())
	}
	if st, _ := s.call(t, "GET", "/copies/app/errors?since_start=maybe", nil); st != 400 {
		t.Fatal(st)
	}
}

func TestRemoteControl(t *testing.T) {
	for on, word := range map[bool]string{true: "on", false: "off"} {
		s := newSitesAPI(t)
		st, out := s.call(t, "POST", "/copies/app/rc", map[string]any{"on": on})
		if st != 200 || out["on"] != on || out["rc"] != "on" {
			t.Fatal(st, out)
		}
		if c := s.calls(); !reflect.DeepEqual(c, []map[string]any{{"op": "rc", "name": "app", "on": word}}) {
			t.Fatal(c)
		}
	}
	s := newSitesAPI(t)
	if st, _ := s.call(t, "POST", "/copies/app/rc", map[string]any{"on": "yes"}); st != 400 {
		t.Fatal(st)
	}
}

func TestRemoteControlStatus(t *testing.T) {
	s := newSitesAPI(t)
	s.tb.SetFake(func(p map[string]any) map[string]any {
		return j(`{"ok": true, "sessions": {
		  "web": {"name": "web", "kind": "copy", "on": true, "state": "idle", "agent": "claude", "extra": 1},
		  "g": {"name": "g", "kind": "group", "on": true, "state": "connected"},
		  "off": {"name": "off", "kind": "copy", "on": false, "state": "off"}}}`)
	})
	st, out := s.call(t, "GET", "/copies/web/rc", nil)
	if st != 200 || !reflect.DeepEqual(out, map[string]any{"on": true, "state": "idle", "agent": "claude"}) {
		t.Fatal(st, out)
	}
	if st, _ := s.call(t, "GET", "/copies/nope/rc", nil); st != 404 {
		t.Fatal(st)
	}
	st, out = s.call(t, "GET", "/remote-control", nil)
	want := []any{map[string]any{"name": "g", "kind": "group", "on": true, "state": "connected"},
		map[string]any{"name": "web", "kind": "copy", "on": true, "state": "idle", "agent": "claude"}}
	if st != 200 || !reflect.DeepEqual(out["sessions"], want) {
		t.Fatal(st, out)
	}
}

// The helper's own order (its copies, then its groups), as the real answer's
// *pyjson.Ordered objects carry it, not by name.
func TestRemoteControlListKeepsTheHelpersOrder(t *testing.T) {
	s := newSitesAPI(t)
	s.tb.SetFake(func(p map[string]any) map[string]any {
		return map[string]any{"ok": true, "sessions": pyjson.NewOrdered(
			"web", map[string]any{"name": "web", "kind": "copy", "on": true, "state": "idle"},
			"api", map[string]any{"name": "api", "kind": "copy", "on": true, "state": "offline"},
			"g", map[string]any{"name": "g", "kind": "group", "on": true, "state": "connected"})}
	})
	st, out := s.call(t, "GET", "/remote-control", nil)
	var names []any
	for _, e := range out["sessions"].([]any) {
		names = append(names, e.(map[string]any)["name"])
	}
	if st != 200 || !reflect.DeepEqual(names, []any{"web", "api", "g"}) {
		t.Fatal(st, out)
	}
}

func TestSitesHelperRefusalPassesThrough(t *testing.T) {
	s := newSitesAPI(t)
	s.refuse = "no project called app"
	st, out := s.call(t, "POST", "/copies/app/migrate", nil)
	if st != 400 || out["error"].(map[string]any)["message"] != "no project called app" {
		t.Fatal(st, out)
	}
}
