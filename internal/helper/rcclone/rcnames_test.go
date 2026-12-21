package rcclone

// tests/test_rcnames_ops.py: the account helper's Remote Control name operations (rc_names,
// rc_names_get and rc_prefix) and the names in copies (RCNamesInto) and rc_status.
// remotecontrol.u_sync, which runs as the person, is a fake here. (system_get's
// remote_control and group_update keeping rc_name are internal/helper/system's and
// internal/helper/groups'.)

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/remotecontrol"
	"github.com/treehousetim/tinyguy/internal/users"
)

const confText = "domain = \"example.com\"\nadmin_account = \"tinyguy\"\n"

var (
	pat   = helper.Request{"login": "pat@example.com"}
	admin = helper.Request{"actor": "alice@example.com", "role": "admin"}
)

type syncCall struct {
	unix string
	sp   map[string]remotecontrol.SpecEntry
}

// rcCase: pat's list: web and web-2 (acme/web), api (acme/api), and the group g (label
// "Shop") holding lib. u_sync's fake: each copy's branch is "main"; running holds the
// titles of the running sessions; on the names with Remote Control on.
type rcCase struct {
	t       *testing.T
	root    string
	conf    string
	h       *helper.Helper
	on      map[string]bool
	running map[string]string
	calls   []syncCall
	broken  map[string]bool
	audited []string
}

func rcSetup(t *testing.T) *rcCase {
	f := &rcCase{t: t, root: t.TempDir(), on: map[string]bool{"web": true, "g": true}, running: map[string]string{},
		broken: map[string]bool{}}
	root := f.root
	f.conf = filepath.Join(root, "config.toml")
	os.WriteFile(f.conf, []byte(confText), 0o644)
	runAs, ae, passwd := person.RunAs, AccountExists, pwd.PasswdFile
	t.Cleanup(func() { person.RunAs, AccountExists, pwd.PasswdFile = runAs, ae, passwd })
	t.Cleanup(audit.Capture(func(line string) { f.audited = append(f.audited, line) }))
	AccountExists = func(string) bool { return true }
	reg := &users.Registry{Path: filepath.Join(root, "users.json"), Users: []*users.User{
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	h := helper.New()
	h.DNSConfig = f.conf
	h.LoadConfig = func() (*config.Config, error) {
		return config.LoadWith(config.LoadOptions{Path: f.conf, CatalogD: filepath.Join(root, "catalog.d")})
	}
	h.RegistryPath, h.ListsDir = reg.Path, filepath.Join(root, "lists")
	h.HomeOf = func(u string) (string, error) { return "/home/" + u, nil }
	f.h = h
	l := lists.PersonalList{Unix: "pat", Copies: []config.Project{{Name: "web", Repo: "acme/web", Label: "web"},
		{Name: "web-2", Repo: "acme/web", Label: "web"}, {Name: "api", Repo: "acme/api", Label: "api"},
		{Name: "lib", Repo: "acme/lib", Label: "lib"}}}
	lib, _ := l.Copy("lib")
	l, err := l.WithGroup(config.Workspace{Name: "g", Label: "Shop", Members: []config.Project{lib}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lists.Save(l, h.ListsDir); err != nil {
		t.Fatal(err)
	}
	person.RunAs = func(unix, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
		if fn == "remotecontrol.u_facts" {
			out := map[string]any{}
			for _, n := range args[1].([]string) {
				out[n] = map[string]any{"on": f.on[n]}
			}
			return json.Marshal(out)
		}
		if fn != "remotecontrol.u_sync" {
			t.Fatalf("run as %s %s", unix, fn)
		}
		// What run-as sends goes through JSON.
		b, err := json.Marshal(args[1])
		if err != nil {
			t.Fatal(err)
		}
		var sp map[string]remotecontrol.SpecEntry
		json.Unmarshal(b, &sp)
		if args[0] != "/home/"+unix {
			t.Fatal(args[0])
		}
		if f.broken[unix] {
			return nil, &person.Error{Msg: "no tmux"}
		}
		if len(args) != 2 {
			t.Fatal("u_sync takes the home and the spec: it renames nothing", args)
		}
		f.calls = append(f.calls, syncCall{unix, sp})
		out := map[string]map[string]any{}
		for n, e := range sp {
			parts := append([]string(nil), e.Parts...)
			if e.Kind == "copy" && parts[2] == "" {
				parts[2] = "main"
			}
			var kept []string
			for _, x := range parts {
				if x != "" {
					kept = append(kept, x)
				}
			}
			out[n] = map[string]any{"want": strings.Join(kept, remotecontrol.Sep), "on": f.on[n]}
			if e.Full != "" {
				out[n]["want"] = e.Full
			}
			if e.Kind == "copy" { // the branch, for copy_default, with a copy name set too
				out[n]["branch"] = "main"
			}
			if _, ok := f.running[n]; ok {
				out[n]["now"] = f.running[n]
			}
		}
		return json.Marshal(out)
	}
	return f
}

func with(a, b helper.Request) helper.Request {
	out := helper.Request{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// do is h.Handle's answer as JSON reads it back.
func (f *rcCase) do(req helper.Request) map[string]any {
	f.t.Helper()
	resp, err := f.h.Handle(req)
	if err != nil {
		f.t.Fatal(err)
	}
	b, _ := pyjson.Dumps(resp, pyjson.Default)
	var out map[string]any
	json.Unmarshal(b, &out)
	return out
}

func (f *rcCase) refusedBy(req helper.Request) string {
	f.t.Helper()
	_, err := f.h.Handle(req)
	if !refused.Is(err) {
		f.t.Fatalf("%v: %v", req, err)
	}
	return err.Error()
}

func (f *rcCase) mine() lists.PersonalList {
	l, err := lists.Load("pat", f.h.ListsDir)
	if err != nil {
		f.t.Fatal(err)
	}
	return l
}

func TestRCNamesGetCopy(t *testing.T) {
	f := rcSetup(t)
	r := f.do(with(pat, helper.Request{"op": "rc_names_get", "name": "web"}))
	eq(t, r, map[string]any{"ok": true, "name": "web", "kind": "copy", "machine": "example", "repo": "acme/web",
		"prefix": "", "prefix_default": "web", "copy_name": "", "copy_default": "main", "full_name": "", "full_max": float64(64),
		"title": "example · web · main", "on": true})
	eq(t, len(f.calls), 1)
	if m, _ := helper.ModeOf("rc_names_get"); m != helper.ReadOnly {
		t.Fatal("rc_names_get is read-only")
	}
	if m, _ := helper.ModeOf("rc_names"); m == helper.ReadOnly {
		t.Fatal("rc_names changes the list")
	}
}

func TestRCNamesGetGroupAndRunning(t *testing.T) {
	f := rcSetup(t)
	f.running["g"] = "tg-pat-g"
	r := f.do(with(pat, helper.Request{"op": "rc_names_get", "name": "g"}))
	eq(t, r, map[string]any{"ok": true, "name": "g", "kind": "group", "machine": "example", "prefix": "",
		"prefix_default": "Shop", "full_name": "", "full_max": float64(64), "title": "example · Shop", "now": "tg-pat-g", "on": true})
	eq(t, f.running["g"], "tg-pat-g", "nothing renamed")
}

func TestRCNamesGetRefused(t *testing.T) {
	f := rcSetup(t)
	for name, says := range map[string]string{"lib": "is in the group Shop", "nope": "no copy or group called nope",
		"": "no copy or group called"} {
		if msg := f.refusedBy(with(pat, helper.Request{"op": "rc_names_get", "name": name})); !strings.Contains(msg, says) {
			t.Error(name, msg)
		}
	}
	f.refusedBy(helper.Request{"op": "rc_names_get", "login": "nobody@example.com", "name": "web"})
}

func TestRCNamesCopyParts(t *testing.T) {
	f := rcSetup(t)
	f.running["web"] = "tg-pat-web"
	r := f.do(with(pat, helper.Request{"op": "rc_names", "name": "web", "repo_prefix": "  Shop   front ", "copy_name": "fix"}))
	l := f.mine()
	eq(t, l.RepoNameFor("ACME/web"), "Shop front")
	web, _ := l.Copy("web")
	web2, _ := l.Copy("web-2")
	eq(t, []string{web.RCName, web2.RCName}, []string{"fix", ""})
	eq(t, []any{r["prefix"], r["copy_name"], r["copy_default"]}, []any{"Shop front", "fix", "main"})
	eq(t, []any{r["title"], r["now"], r["on"]}, []any{"example · Shop front · fix", "tg-pat-web", true}, "a running session keeps its name")
	if _, ok := r["pending"]; ok {
		t.Fatal(r)
	}
	last := f.calls[len(f.calls)-1]
	eq(t, last.sp["web-2"].Parts, []string{"example", "Shop front", ""}, "every copy of the repository")
	if _, ok := last.sp["lib"]; ok {
		t.Fatal("a group member has none")
	}
	if !strings.Contains(strings.Join(f.audited, "\n"), "names web repo_prefix='Shop front' copy_name='fix' account=pat") {
		t.Fatal(f.audited)
	}
}

func TestRCNamesDefaultAndLeftOut(t *testing.T) {
	f := rcSetup(t)
	f.do(with(pat, helper.Request{"op": "rc_names", "name": "web", "repo_prefix": "front", "copy_name": "fix"}))
	f.do(with(pat, helper.Request{"op": "rc_names", "name": "web", "copy_name": nil}))
	l := f.mine()
	web, _ := l.Copy("web")
	eq(t, []string{l.RepoNameFor("acme/web"), web.RCName}, []string{"front", ""})
	r := f.do(with(pat, helper.Request{"op": "rc_names", "name": "web", "repo_prefix": ""}))
	eq(t, len(f.mine().RepoNames), 0)
	eq(t, r["title"], "example · web · main")
}

func TestRCNamesGroup(t *testing.T) {
	f := rcSetup(t)
	r := f.do(with(pat, helper.Request{"op": "rc_names", "name": "g", "group_prefix": "Store"}))
	eq(t, f.mine().Group("g").RCName, "Store")
	eq(t, []any{r["prefix"], r["prefix_default"], r["title"]}, []any{"Store", "Shop", "example · Store"})
}

func TestRCNamesRefused(t *testing.T) {
	f := rcSetup(t)
	bad := []helper.Request{{"name": "web", "copy_name": strings.Repeat("x", config.RCPartMax+1)},
		{"name": "web", "copy_name": "a\nb"}, {"name": "web", "copy_name": json.Number("5")},
		{"name": "web", "repo_prefix": []any{"x"}}, {"name": "web", "copy_name": "a\x1b[2Jb"},
		{"name": "web", "group_prefix": "x"}, {"name": "g", "copy_name": "x"}, {"name": "g", "repo_prefix": "x"},
		{"name": "lib", "copy_name": "x"}, {"name": "nope", "copy_name": "x"}}
	before, _ := os.ReadFile(filepath.Join(f.h.ListsDir, "pat.json"))
	for _, b := range bad {
		f.refusedBy(with(with(pat, helper.Request{"op": "rc_names"}), b))
	}
	after, _ := os.ReadFile(filepath.Join(f.h.ListsDir, "pat.json"))
	eq(t, string(after), string(before))
	eq(t, len(f.calls), 0)
}

func TestRCNamesSavedWhenTheRenameFails(t *testing.T) {
	f := rcSetup(t)
	f.broken["pat"] = true
	r := f.do(with(pat, helper.Request{"op": "rc_names", "name": "web", "copy_name": "fix"}))
	web, _ := f.mine().Copy("web")
	eq(t, web.RCName, "fix")
	eq(t, []any{r["ok"], r["copy_name"], r["title"], r["on"]}, []any{true, "fix", "", false})
}

func TestRCNamesDryRun(t *testing.T) {
	f := rcSetup(t)
	f.h.DryRun = true
	r := f.do(with(pat, helper.Request{"op": "rc_names", "name": "web", "copy_name": "fix"}))
	eq(t, []any{r["copy_name"], r["copy_default"], r["title"]}, []any{"fix", "web", ""})
	eq(t, len(f.calls), 0)
}

func TestRCPrefixAdminsOnly(t *testing.T) {
	f := rcSetup(t)
	for _, who := range []helper.Request{{"login": "pat@example.com", "role": "member", "actor": "pat@example.com"},
		{"actor": "", "role": "admin"}} {
		f.refusedBy(with(who, helper.Request{"op": "rc_prefix", "prefix": "x"}))
	}
	b, _ := os.ReadFile(f.conf)
	eq(t, string(b), confText)
}

func TestRCPrefixSetAndBackToDefault(t *testing.T) {
	f := rcSetup(t)
	f.running["web"] = "example · web · main"
	r := f.do(with(admin, helper.Request{"op": "rc_prefix", "prefix": " home  lab "}))
	eq(t, r, map[string]any{"ok": true, "prefix": "home lab", "default": "example", "effective": "home lab"})
	b, _ := os.ReadFile(f.conf)
	if !strings.HasPrefix(string(b), confText) { // the rest of the file stays
		t.Fatal(string(b))
	}
	c, err := f.h.Config()
	if err != nil || c.RemoteControl.Prefix != "home lab" {
		t.Fatal(c, err)
	}
	bak, _ := os.ReadFile(f.conf + ".bak")
	eq(t, string(bak), confText)
	eq(t, f.running["web"], "example · web · main", "a running session keeps its name")
	eq(t, len(f.calls), 0)
	if !strings.Contains(strings.Join(f.audited, "\n"), "prefix 'home lab' (was '')") {
		t.Fatal(f.audited)
	}
	r = f.do(with(admin, helper.Request{"op": "rc_prefix", "prefix": ""}))
	eq(t, []any{r["prefix"], r["effective"]}, []any{"", "example"})
	if c, _ := f.h.Config(); c.RemoteControl.Prefix != "" {
		t.Fatal(c.RemoteControl)
	}
}

func TestRCPrefixDefaultWritesNothing(t *testing.T) {
	f := rcSetup(t)
	r := f.do(with(admin, helper.Request{"op": "rc_prefix", "prefix": nil}))
	eq(t, r["prefix"], "")
	b, _ := os.ReadFile(f.conf)
	eq(t, string(b), confText)
	if _, err := os.Stat(f.conf + ".bak"); err == nil {
		t.Fatal("a backup without a change")
	}
	eq(t, len(f.calls), 0)
}

func TestRCPrefixRefused(t *testing.T) {
	f := rcSetup(t)
	for _, bad := range []any{strings.Repeat("x", config.RCPartMax+1), "a\tb", json.Number("3")} {
		f.refusedBy(with(admin, helper.Request{"op": "rc_prefix", "prefix": bad}))
	}
	b, _ := os.ReadFile(f.conf)
	eq(t, string(b), confText)
}

func entry(kv ...any) *pyjson.Ordered { return pyjson.NewOrdered(kv...) }

func asJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := pyjson.Dumps(v, pyjson.Default)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	json.Unmarshal(b, &out)
	return out
}

func (f *rcCase) intoCopies(out *pyjson.Ordered) {
	f.t.Helper()
	c, err := f.h.Config()
	if err != nil {
		f.t.Fatal(err)
	}
	RCNamesInto(f.h, &users.User{Login: "pat@example.com", Unix: "pat", Status: "active"}, f.mine(), c, out)
}

func TestRCNamesIntoCopies(t *testing.T) {
	f := rcSetup(t)
	f.running["web"], f.running["g"] = "tg-pat-web", "example · Shop"
	out := entry("web", entry("rc", "active"), "web-2", entry("rc", "off"), "api", entry("rc", "off"),
		"lib", entry("exists", false), "g", entry("rc", "active"))
	f.intoCopies(out)
	got := asJSON(t, out).(map[string]any)
	eq(t, got["web"], map[string]any{"rc": "active", "rc_name": "tg-pat-web",
		"rc_name_settings": "example · web · main"}, "the running name, and the one its settings give")
	eq(t, got["g"], map[string]any{"rc": "active", "rc_name": "example · Shop"})
	eq(t, []any{got["web-2"], got["api"]}, []any{map[string]any{"rc": "off"}, map[string]any{"rc": "off"}})
}

func TestRCNamesIntoCopiesNamedByThePerson(t *testing.T) {
	f := rcSetup(t)
	person.RunAs = func(string, string, []any, time.Duration) (json.RawMessage, error) {
		return json.RawMessage(`{"web": {"want": "example · web · main", "now": "my chat", "on": true}}`), nil
	}
	out := entry("web", entry("rc", "active"))
	f.intoCopies(out)
	eq(t, asJSON(t, out).(map[string]any)["web"], map[string]any{"rc": "active", "rc_name": "my chat",
		"rc_name_settings": "example · web · main"})
}

func TestRCNamesIntoCopiesFailure(t *testing.T) {
	f := rcSetup(t)
	f.broken["pat"] = true
	out := entry("web", entry("rc", "active"))
	f.intoCopies(out)
	eq(t, asJSON(t, out), map[string]any{"web": map[string]any{"rc": "active"}})
}

func TestRCStatusNames(t *testing.T) {
	f := rcSetup(t)
	s := f.do(with(pat, helper.Request{"op": "rc_status"}))["sessions"].(map[string]any)
	eq(t, s["web"].(map[string]any)["session_name"], "example · web · main")
	lib := s["lib"].(map[string]any)
	eq(t, []any{lib["session_name"], lib["group"]}, []any{"example · Shop", "g"}, "the group's")
	eq(t, s["g"].(map[string]any)["session_name"], "example · Shop")
	eq(t, len(f.calls), 1)
}

func TestRCStatusNamesFailure(t *testing.T) {
	f := rcSetup(t)
	f.broken["pat"] = true
	s := f.do(with(pat, helper.Request{"op": "rc_status", "name": "web"}))["sessions"].(map[string]any)
	eq(t, s["web"].(map[string]any)["state"], "offline")
}

func TestRCNamesWholeNameAndBackToParts(t *testing.T) {
	f := rcSetup(t)
	f.do(with(pat, helper.Request{"op": "rc_names", "name": "web", "repo_prefix": "front", "copy_name": "fix"}))
	r := f.do(with(pat, helper.Request{"op": "rc_names", "name": "web", "full_name": "  my   chat "}))
	web, _ := f.mine().Copy("web")
	eq(t, []string{web.RCFull, web.RCName, f.mine().RepoNameFor("acme/web")}, []string{"my chat", "fix", "front"}, "the parts are kept")
	eq(t, []any{r["full_name"], r["full_max"], r["title"]}, []any{"my chat", float64(64), "my chat"})
	web2, _ := f.mine().Copy("web-2")
	eq(t, web2.RCFull, "", "only this copy")
	// A group has one too.
	r = f.do(with(pat, helper.Request{"op": "rc_names", "name": "g", "full_name": "shop chat"}))
	eq(t, []any{r["full_name"], f.mine().Group("g").RCFull}, []any{"shop chat", "shop chat"})
	// "" or nil goes back to the parts.
	r = f.do(with(pat, helper.Request{"op": "rc_names", "name": "web", "full_name": ""}))
	eq(t, []any{r["full_name"], r["title"]}, []any{"", "example · front · fix"})
	got := f.do(with(pat, helper.Request{"op": "rc_names_get", "name": "web"}))
	eq(t, got["full_name"], "")
	for _, bad := range []any{strings.Repeat("x", config.RCFullMax+1), "a\nb", json.Number("5"), []any{"x"}} {
		f.refusedBy(with(pat, helper.Request{"op": "rc_names", "name": "web", "full_name": bad}))
	}
	f.refusedBy(with(pat, helper.Request{"op": "rc_names", "name": "lib", "full_name": "x"}))
}

func TestRCNamesIntoCopiesAClaudeWithoutRemoteControl(t *testing.T) {
	f := rcSetup(t)
	person.RunAs = func(string, string, []any, time.Duration) (json.RawMessage, error) {
		return json.RawMessage(`{"web": {"want": "example · web · main", "now": "macbook", "local": true, "on": true}}`), nil
	}
	out := entry("web", entry("rc", "active"))
	f.intoCopies(out)
	eq(t, asJSON(t, out).(map[string]any)["web"], map[string]any{"rc": "active", "rc_local": true, "rc_name": "macbook",
		"rc_name_settings": "example · web · main"})
}
