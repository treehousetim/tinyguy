package lists

// tests/test_rcnames.py's ListFile cases: the parts of Remote Control session names on a
// person's list (repo_names, rc_name).

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
)

func rcList(t *testing.T) PersonalList {
	t.Helper()
	l := PersonalList{Unix: "pat", Copies: []config.Project{P("web", "Org/web", "Web"), P("web-2", "Org/web", "Web 2"),
		P("api", "Org/api", "API"), P("lib", "Org/lib", "Lib")}}
	api, _ := l.Copy("api")
	lib, _ := l.Copy("lib")
	l, err := l.WithGroup(config.Workspace{Name: "shop", Label: "Shop", Members: []config.Project{api, lib}}, "")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func ok(t *testing.T) func(PersonalList, error) PersonalList {
	return func(l PersonalList, err error) PersonalList {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
}

func TestRCNamesRoundTrip(t *testing.T) {
	l := ok(t)(rcList(t).WithRepoName("Org/web", "  my   site "))
	l = ok(t)(l.WithRCName("web", " fix   login"))
	l = ok(t)(l.WithRCName("shop", "Store"))
	web, _ := l.Copy("web")
	if l.RepoNameFor("ORG/WEB") != "my site" || web.RCName != "fix login" || l.Group("shop").RCName != "Store" {
		t.Fatal(l)
	}
	text := Dumps(l)
	var d map[string]any
	json.Unmarshal([]byte(text), &d)
	if !reflect.DeepEqual(d["repo_names"], map[string]any{"Org/web": "my site"}) {
		t.Fatal(d["repo_names"])
	}
	copies, groups := d["copies"].([]any), d["groups"].([]any)
	if copies[0].(map[string]any)["rc_name"] != "fix login" || groups[0].(map[string]any)["rc_name"] != "Store" {
		t.Fatal(text)
	}
	if _, has := copies[1].(map[string]any)["rc_name"]; has { // the default: left out
		t.Fatal(text)
	}
	if back, err := Parse(text, "pat"); err != nil || !back.Equal(l) {
		t.Fatal(back, err)
	}
	b, _ := json.Marshal(l.Dict())
	var dd map[string]any
	json.Unmarshal(b, &dd)
	if back := FromDict(dd, ""); !back.Equal(l) {
		t.Fatal(back)
	}
	if _, has := (PersonalList{Unix: "pat"}).Dict().Get("repo_names"); has {
		t.Fatal("repo_names without any")
	}
	if strings.Contains(Dumps(rcList(t)), "rc_name") {
		t.Fatal(Dumps(rcList(t)))
	}
}

func TestRCNamesKeepTheirOrder(t *testing.T) {
	l := ok(t)(rcList(t).WithRepoName("Org/web", "w"))
	l = ok(t)(l.WithRepoName("Org/api", "a"))
	l = ok(t)(l.WithRepoName("Org/lib", "l"))
	back, err := Parse(Dumps(l), "pat")
	if err != nil || !back.Equal(l) || !strings.Contains(Dumps(back), `"Org/web": "w",
  "Org/api": "a",
  "Org/lib": "l"`) {
		t.Fatal(Dumps(back), err)
	}
}

func TestRCNamesGroupMembersFollowTheirCopy(t *testing.T) {
	l := ok(t)(rcList(t).WithRCName("api", "core"))
	if l.Group("shop").Members[0].RCName != "core" {
		t.Fatal(l.Group("shop").Members)
	}
	if back, err := Parse(Dumps(l), "pat"); err != nil || !back.Equal(l) {
		t.Fatal(back, err)
	}
}

func TestRCNamesSetAndClear(t *testing.T) {
	l := ok(t)(rcList(t).WithRepoName("Org/web", "site"))
	l = ok(t)(l.WithRepoName("org/web", "web site"))
	if !reflect.DeepEqual(l.RepoNames, []RepoName{{"org/web", "web site"}}) {
		t.Fatal(l.RepoNames)
	}
	if x := ok(t)(l.WithRepoName("Org/WEB", " ")); len(x.RepoNames) != 0 {
		t.Fatal(x.RepoNames)
	}
	x := ok(t)(l.WithRCName("web", "x"))
	x = ok(t)(x.WithRCName("web", ""))
	if web, _ := x.Copy("web"); web.RCName != "" {
		t.Fatal(web)
	}
	if _, err := l.WithRCName("nope", "x"); err == nil || IsError(err) {
		t.Fatal(err) // ErrNoCopy (the Python's KeyError)
	}
	for _, bad := range []any{strings.Repeat("x", config.RCPartMax+1), "a\nb", "a\x1bb", nil, 5} {
		if _, err := l.WithRCName("web", bad); !IsError(err) {
			t.Error(bad, err)
		}
		if _, err := l.WithRepoName("Org/web", bad); !IsError(err) {
			t.Error(bad, err)
		}
	}
	if _, err := l.WithRepoName("not a repo", "x"); !IsError(err) {
		t.Fatal(err)
	}
}

func TestRCNamesOtherChangesKeepThem(t *testing.T) {
	l := ok(t)(rcList(t).WithRepoName("Org/web", "site"))
	for _, x := range []PersonalList{ok(t)(l.WithCopy(P("new", "Org/new", "New"))), ok(t)(l.WithRemoved("web", 5)),
		l.WithoutGroup("shop")} {
		if !reflect.DeepEqual(x.RepoNames, l.RepoNames) {
			t.Fatal(x.RepoNames)
		}
	}
}

func TestRCNamesParseRefuses(t *testing.T) {
	good := Dumps(rcList(t))
	for _, c := range []struct {
		change func(d map[string]any)
		words  string
	}{
		{func(d map[string]any) { d["copies"].([]any)[0].(map[string]any)["rc_name"] = strings.Repeat("x", 41) }, "rc_name"},
		{func(d map[string]any) { d["copies"].([]any)[0].(map[string]any)["rc_name"] = 5 }, "rc_name"},
		{func(d map[string]any) { d["groups"].([]any)[0].(map[string]any)["rc_name"] = "a\nb" }, "rc_name"},
		{func(d map[string]any) { d["repo_names"] = []any{"Org/web"} }, "repo_names"},
		{func(d map[string]any) { d["repo_names"] = map[string]any{"web": "x"} }, "isn't a repository"},
		{func(d map[string]any) { d["repo_names"] = map[string]any{"Org/web": 1} }, "Org/web"},
		{func(d map[string]any) { d["repo_names"] = map[string]any{"Org/web": "a\tb"} }, "Org/web"},
	} {
		var d map[string]any
		json.Unmarshal([]byte(good), &d)
		c.change(d)
		b, _ := json.Marshal(d)
		if _, err := Parse(string(b), "pat"); !IsError(err) || !strings.Contains(err.Error(), c.words) {
			t.Error(c.words, err)
		}
	}
}

func TestRCNamesParseLeavesOutEmptyRepoNames(t *testing.T) {
	var d map[string]any
	json.Unmarshal([]byte(Dumps(rcList(t))), &d)
	d["repo_names"] = map[string]any{"Org/web": ""}
	b, _ := json.Marshal(d)
	if l, err := Parse(string(b), "pat"); err != nil || len(l.RepoNames) != 0 {
		t.Fatal(l, err)
	}
}
