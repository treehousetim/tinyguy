package dashboard

// tests/test_rcnames_routes.py: the routes for Remote Control session names each map their
// body to the account helper's rc_names, rc_names_get or rc_prefix request.

import (
	"net/http/httptest"
	"reflect"
	"testing"
)

func rcCtx(role string) *Ctx {
	r := httptest.NewRequest("POST", "/", nil)
	r.Header.Set("X-Tailnet-User", "bob@example.com")
	r.Header.Set("X-Tinyguy-Role", role)
	return &Ctx{R: r}
}

func TestRCNamesPassOnlyTheKeysSent(t *testing.T) {
	post := posts()["/api/projects/rc-names"]
	c := rcCtx("member")
	for _, x := range []struct{ body, want map[string]any }{
		{map[string]any{"name": "web", "repo_prefix": "w", "copy_name": ""},
			map[string]any{"op": "rc_names", "login": "bob@example.com", "name": "web", "repo_prefix": "w", "copy_name": ""}},
		{map[string]any{"name": "team", "group_prefix": nil, "role": "admin"},
			map[string]any{"op": "rc_names", "login": "bob@example.com", "name": "team", "group_prefix": nil}},
		{map[string]any{}, map[string]any{"op": "rc_names", "login": "bob@example.com", "name": ""}},
	} {
		if got := post(c, x.body); !reflect.DeepEqual(got, x.want) {
			t.Errorf("%v: %v", x.body, got)
		}
	}
}

func TestRCNamesGetRoute(t *testing.T) {
	got := posts()["/api/projects/rc-names/get"](rcCtx("member"), map[string]any{"name": "web", "login": "eve@example.com"})
	if !reflect.DeepEqual(got, map[string]any{"op": "rc_names_get", "login": "bob@example.com", "name": "web"}) {
		t.Fatal(got)
	}
}

func TestRCPrefixIsAnAdminRoute(t *testing.T) {
	got := posts()["/api/admin/rc-prefix"](rcCtx("admin"), map[string]any{"prefix": "lab", "role": "member"})
	if !reflect.DeepEqual(got, map[string]any{"op": "rc_prefix", "actor": "bob@example.com", "role": "admin", "prefix": "lab"}) {
		t.Fatal(got)
	}
	if PathAllowed("member", "/api/admin/rc-prefix") || !PathAllowed("member", "/api/projects/rc-names") {
		t.Fatal("rc-prefix is admins' only; rc-names everyone's")
	}
}
