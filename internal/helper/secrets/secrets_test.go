package secrets

// tests/test_secrets.py's HelperTests, and test_core.py's DopplerTests and
// DopplerTokenTests. (ParseTests and CopyEnvTests are serve's: internal/serve.)

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	gh "github.com/treehousetim/tinyguy/internal/helper/github"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/serve"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/users"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	acc := filepath.Join(testenv.Root, "passwd")
	os.WriteFile(acc, []byte("pat:x:1002:1002::/home/pat:/bin/bash\nalice:x:1003:1003::/home/alice:/bin/bash\n"+
		"bob:x:1004:1004::/home/bob:/bin/bash\ntinyguy:x:1000:1000::/home/tinyguy:/bin/bash\n"), 0o644)
	grp := filepath.Join(testenv.Root, "group")
	os.WriteFile(grp, []byte("dev:x:4242:\n"), 0o644)
	pwd.PasswdFile, pwd.GroupFile = acc, grp
	code := m.Run()
	done()
	os.Exit(code)
}

// The serve section's person-side functions (provision.u_secret_decls, u_doppler_refs),
// answered here from the test's own copies: their .tinyguy.toml declares DECL.
func fakeRunAs(t *testing.T) {
	old := person.RunAs
	person.RunAs = func(unix, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
		switch fn {
		case "provision.u_secret_decls":
			home, names := args[0].(string), args[1].([]string)
			out := pyjson.NewOrdered()
			for _, n := range names {
				if st, err := os.Stat(filepath.Join(home, "projects", n, ".git")); err == nil && st.IsDir() {
					out.Set(n, pyjson.NewOrdered("secrets", pyjson.NewOrdered("STRIPE_SECRET_KEY", "Stripe test-mode secret key",
						"MAIL_API_TOKEN", "Sending token for the mail sandbox"), "doppler", []string{}))
				}
			}
			return json.Marshal(out)
		case "provision.u_doppler_refs":
			return json.Marshal(map[string]any{})
		}
		return person.Inline(unix, fn, args, timeout)
	}
	t.Cleanup(func() { person.RunAs = old })
}

type fx struct {
	root, sdir string
	homes      map[string]string
	h          *helper.Helper
	audits     []string
	chowns     [][3]any
}

func setup(t *testing.T) *fx {
	f := &fx{root: t.TempDir(), homes: map[string]string{}}
	root := f.root
	os.WriteFile(filepath.Join(root, "m.toml"), []byte("domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n"), 0o644)
	reg := &users.Registry{Path: filepath.Join(root, "users.json"), Users: []*users.User{
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"},
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	ld := filepath.Join(root, "lists")
	for _, who := range []string{"pat", "alice"} { // each one's list: web and web-2, copies of O/web
		l := lists.PersonalList{Unix: who, Copies: []config.Project{{Name: "web", Repo: "O/web", Label: "web"},
			{Name: "web-2", Repo: "O/web", Label: "web-2"}}}
		if _, err := lists.Save(l, ld); err != nil {
			t.Fatal(err)
		}
		c := filepath.Join(root, who, "projects", "web")
		os.MkdirAll(filepath.Join(c, ".git"), 0o755)
		f.homes[who] = filepath.Join(root, who)
	}
	f.sdir = filepath.Join(root, "secrets")
	oldS, oldC := SecretsDir, gh.Chown
	SecretsDir = f.sdir
	gh.Chown = func(p string, uid, gid int) error {
		f.chowns = append(f.chowns, [3]any{filepath.Base(p), uid, gid})
		return nil
	}
	restore := audit.Capture(func(line string) { f.audits = append(f.audits, line) })
	t.Cleanup(func() { SecretsDir, gh.Chown = oldS, oldC; restore() })
	fakeRunAs(t)
	h := helper.New()
	mt := filepath.Join(root, "m.toml")
	h.LoadConfig = func() (*config.Config, error) { return config.LoadWith(config.LoadOptions{Path: mt}) }
	h.RegistryPath, h.ListsDir, h.CatalogD = reg.Path, ld, filepath.Join(root, "catalog.d")
	h.HomeOf = func(unix string) (string, error) { return filepath.Join(root, unix), nil }
	f.h = h
	return f
}

func (f *fx) call(who, op, role string, kw map[string]any) (map[string]any, error) {
	req := helper.Request{"op": op, "login": who + "@example.com", "actor": who + "@example.com", "role": role, "repo": "O/web"}
	for k, v := range kw {
		req[k] = v
	}
	resp, err := f.h.Handle(req)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	json.Unmarshal(pyjson.MustDumps(resp, pyjson.Default), &m)
	return m, nil
}

func (f *fx) must(t *testing.T, who, op, role string, kw map[string]any) map[string]any {
	t.Helper()
	m, err := f.call(who, op, role, kw)
	if err != nil {
		t.Fatalf("%s %s: %v", who, op, err)
	}
	return m
}

func (f *fx) env(who string) string {
	b, err := os.ReadFile(filepath.Join(serve.StateDir(f.homes[who], "web"), serve.SecretsFile))
	if err != nil {
		return ""
	}
	return string(b)
}

func (f *fx) audited() string { return strings.Join(f.audits, "\n") }

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func (f *fx) chowned(c [3]any) bool {
	for _, x := range f.chowns {
		if x == c {
			return true
		}
	}
	return false
}

func TestOwnValues(t *testing.T) {
	f := setup(t)
	f.must(t, "pat", "secrets_set", "member", map[string]any{"name": "STRIPE_SECRET_KEY", "value": "sk_test_pat="})
	mine := filepath.Join(f.sdir, "people", "pat.json")
	if mode(t, mine) != 0o600 || mode(t, filepath.Join(f.sdir, "people")) != 0o700 {
		t.Fatal("modes")
	}
	if !f.chowned([3]any{".pat.json.tmp", 0, 0}) { // root's (renamed into place)
		t.Fatal(f.chowns)
	}
	if !strings.Contains(f.env("pat"), "STRIPE_SECRET_KEY=sk_test_pat=") || f.env("alice") != "" { // only pat's copies
		t.Fatal(f.env("pat"), f.env("alice"))
	}
	listed := f.must(t, "pat", "secrets_list", "member", nil)
	r0 := listed["repos"].([]any)[0].(map[string]any)
	items := r0["secrets"].([]any)
	i0 := items[0].(map[string]any)
	if r0["repo"] != "O/web" || i0["name"] != "STRIPE_SECRET_KEY" || i0["using"] != "mine" {
		t.Fatal(listed)
	}
	if b, _ := json.Marshal(listed); strings.Contains(string(b), "sk_test_pat") { // never shown again
		t.Fatal(string(b))
	}
	if items[1].(map[string]any)["using"] != "" { // MAIL_API_TOKEN: missing
		t.Fatal(items[1])
	}
	if strings.Contains(f.audited(), "sk_test_pat") || !strings.Contains(f.audited(), "set repo=O/web name=STRIPE_SECRET_KEY own") {
		t.Fatal(f.audited())
	}
	f.must(t, "pat", "secrets_remove", "member", map[string]any{"name": "STRIPE_SECRET_KEY"})
	if strings.Contains(f.env("pat"), "STRIPE_SECRET_KEY") || exists(mine) {
		t.Fatal("not removed")
	}
}

func TestRefusals(t *testing.T) {
	f := setup(t)
	for _, c := range []struct {
		kw   map[string]any
		role string
	}{
		{map[string]any{"name": "UNDECLARED", "value": "x"}, "member"},
		{map[string]any{"name": "NODE_OPTIONS", "value": "x"}, "member"},
		{map[string]any{"name": "STRIPE_SECRET_KEY", "value": "a\nb"}, "member"},
		{map[string]any{"name": "STRIPE_SECRET_KEY", "value": ""}, "member"},
		{map[string]any{"name": "STRIPE_SECRET_KEY", "value": "x", "repo": "O/nope"}, "member"},
		{map[string]any{"name": "STRIPE_SECRET_KEY", "value": "x", "shared": true}, "member"},
		{map[string]any{"name": "STRIPE_SECRET_KEY", "value": "x", "shared": true}, "admin"}} { // pat isn't one
		_, err := f.call("pat", "secrets_set", c.role, c.kw)
		if _, ok := refused.As(err); !ok {
			t.Errorf("%v: %v", c.kw, err)
		}
	}
	_, err := f.call("alice", "secrets_set", "member", map[string]any{"name": "STRIPE_SECRET_KEY", "value": "x", "shared": true})
	if _, ok := refused.As(err); !ok { // an admin viewing as a member
		t.Error(err)
	}
	_, err = f.call("pat", "secrets_share", "member", map[string]any{"name": "STRIPE_SECRET_KEY", "shared": true})
	if _, ok := refused.As(err); !ok {
		t.Error(err)
	}
}

func TestSharedValues(t *testing.T) {
	f := setup(t)
	f.must(t, "alice", "secrets_set", "admin", map[string]any{"name": "STRIPE_SECRET_KEY", "value": "sk_test_shared", "shared": true})
	sf := filepath.Join(f.sdir, "shared", "O__web.json")
	if mode(t, sf) != 0o640 || !f.chowned([3]any{".O__web.json.tmp", 0, 4242}) { // root:dev (renamed into place)
		t.Fatal(f.chowns)
	}
	for _, who := range []string{"pat", "alice"} { // everyone's copies
		if !strings.Contains(f.env(who), "STRIPE_SECRET_KEY=sk_test_shared") {
			t.Fatal(who, f.env(who))
		}
	}
	f.must(t, "pat", "secrets_set", "member", map[string]any{"name": "STRIPE_SECRET_KEY", "value": "sk_test_mine"})
	if !strings.Contains(f.env("pat"), "STRIPE_SECRET_KEY=sk_test_mine") { // your own comes first
		t.Fatal(f.env("pat"))
	}
	item := f.must(t, "pat", "secrets_list", "member", nil)["repos"].([]any)[0].(map[string]any)["secrets"].([]any)[0].(map[string]any)
	if item["using"] != "mine" || item["shared"].(map[string]any)["by"] != "alice@example.com" {
		t.Fatal(item)
	}
	f.must(t, "pat", "secrets_remove", "member", map[string]any{"name": "STRIPE_SECRET_KEY"})
	if !strings.Contains(f.env("pat"), "STRIPE_SECRET_KEY=sk_test_shared") { // then the shared one
		t.Fatal(f.env("pat"))
	}
	// an admin's own value becomes the shared one, and back
	f.must(t, "alice", "secrets_set", "admin", map[string]any{"name": "MAIL_API_TOKEN", "value": "mail-1"})
	f.must(t, "alice", "secrets_share", "admin", map[string]any{"name": "MAIL_API_TOKEN", "shared": true})
	if !strings.Contains(f.env("pat"), "MAIL_API_TOKEN=mail-1") {
		t.Fatal(f.env("pat"))
	}
	if exists(filepath.Join(f.sdir, "people", "alice.json")) { // her own moved to shared
		t.Fatal("alice.json left")
	}
	f.must(t, "alice", "secrets_share", "admin", map[string]any{"name": "MAIL_API_TOKEN", "shared": false})
	if strings.Contains(f.env("pat"), "MAIL_API_TOKEN") || !strings.Contains(f.env("alice"), "MAIL_API_TOKEN=mail-1") {
		t.Fatal(f.env("pat"), f.env("alice"))
	}
	for _, word := range []string{"share repo=O/web name=MAIL_API_TOKEN", "unshare repo=O/web name=MAIL_API_TOKEN",
		"set repo=O/web name=STRIPE_SECRET_KEY shared"} {
		if !strings.Contains(f.audited(), word) {
			t.Error(word)
		}
	}
	for _, v := range []string{"sk_test_shared", "sk_test_mine", "mail-1"} {
		if strings.Contains(f.audited(), v) {
			t.Error(v)
		}
	}
}

func TestMissingOnTheCopy(t *testing.T) {
	// (u_copies' recipe secrets list is the serve section's; this is the helper's half.)
	f := setup(t)
	f.must(t, "pat", "secrets_set", "member", map[string]any{"name": "STRIPE_SECRET_KEY", "value": "x"})
	have, _ := SecretValues(f.h, "pat", "O/web")
	if !reflect.DeepEqual(have, map[string]string{"STRIPE_SECRET_KEY": "x"}) {
		t.Fatal(have)
	}
}

// ---------------------------------------------------------------- Doppler

func TestDopplerTokenShape(t *testing.T) {
	ok := DopplerTokenRE.MatchString
	a1 := strings.Repeat("a1B2", 10)
	for _, good := range []string{"dp.pt." + a1, "dp.st.dev." + a1, "dp.st.dev_personal." + a1} { // service tokens name their config
		if !ok(good) {
			t.Error(good)
		}
	}
	for _, bad := range []string{"dp.st.dev.x.y." + strings.Repeat("a", 40), "", "dp.pt.short", "github_pat_" + strings.Repeat("a", 40),
		"dp.pt." + strings.Repeat("a", 40) + "; rm -rf ~", "dp.xx." + strings.Repeat("a", 40)} {
		if ok(bad) {
			t.Error(bad)
		}
	}
}

func tok(tid, owner string, shared bool, repos []any, created int) map[string]any {
	return map[string]any{"id": tid, "name": tid, "owner": owner, "owner_unix": strings.Split(owner, "@")[0], "shared": shared,
		"repos": repos, "created": created}
}

func TestWhichTokenACopyUses(t *testing.T) {
	tokens := helper.Dict{}
	for _, x := range []map[string]any{tok("pat-old", "pat@x", false, []any{"O/web"}, 1), tok("pat-new", "pat@x", false, []any{"O/web"}, 2),
		tok("alice-shared", "alice@x", true, []any{"O/web", "O/api"}, 3), tok("alice-private", "alice@x", false, []any{"O/web"}, 4)} {
		tokens[x["id"].(string)] = x
	}
	for _, c := range [][3]string{{"pat@x", "O/web", "pat-new"}, // your own, newest first
		{"pat@x", "O/api", "alice-shared"}, // else a shared one
		{"bob@x", "O/web", "alice-shared"}, // someone else's private: never
		{"bob@x", "O/other", ""}} {
		if got := resolve(tokens, c[0], c[1]); got != c[2] {
			t.Errorf("%v: %q", c, got)
		}
	}
}

func TestWhoCanChangeWhat(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "m.toml"), []byte("domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n"+
		"[[project]]\nname = \"web\"\nrepo = \"O/web\"\nhost = \"web\"\n"), 0o644)
	reg := &users.Registry{Path: filepath.Join(root, "users.json"), Users: []*users.User{
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"},
		{Login: "bob@example.com", Unix: "bob", Role: "member", Status: "active"},
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	ddir := filepath.Join(root, "doppler")
	os.MkdirAll(ddir, 0o755)
	b, _ := json.Marshal(map[string]any{"t1": tok("t1", "pat@example.com", false, []any{"O/web"}, 1)})
	os.WriteFile(filepath.Join(ddir, "tokens.json"), b, 0o600)
	oldD := serve.DopplerDir
	serve.DopplerDir = ddir
	restore := audit.Capture(func(string) {})
	t.Cleanup(func() { serve.DopplerDir = oldD; restore() })
	h := helper.New()
	mt := filepath.Join(root, "m.toml")
	h.LoadConfig = func() (*config.Config, error) { return config.LoadWith(config.LoadOptions{Path: mt}) }
	h.RegistryPath, h.ListsDir, h.DryRun = reg.Path, filepath.Join(root, "lists"), true
	do := func(req helper.Request) (map[string]any, error) {
		resp, err := h.Handle(req)
		if err != nil {
			return nil, err
		}
		var m map[string]any
		json.Unmarshal(pyjson.MustDumps(resp, pyjson.Default), &m)
		return m, nil
	}
	for i, req := range []helper.Request{
		{"op": "doppler_update", "login": "bob@example.com", "id": "t1", "shared": true},           // not the owner
		{"op": "doppler_delete", "login": "bob@example.com", "role": "member", "id": "t1"},         // not the owner, not an admin
		{"op": "doppler_delete", "login": "bob@example.com", "role": "admin", "id": "t1"},          // a member, whatever the request says
		{"op": "doppler_delete", "login": "alice@example.com", "role": "member", "id": "t1"},       // an admin viewing as a member
		{"op": "doppler_update", "login": "pat@example.com", "id": "t1", "repos": []any{"O/nope"}}, // only repositories on the list
		{"op": "doppler_add", "login": "pat@example.com", "name": "x", "token": "hunter2", "repos": []any{}}} {
		if _, err := do(req); err == nil {
			t.Errorf("%d: want a refusal", i)
		} else if _, ok := refused.As(err); !ok {
			t.Errorf("%d: %v", i, err)
		}
	}
	if m, err := do(helper.Request{"op": "doppler_update", "login": "pat@example.com", "id": "t1", "name": "web dev"}); err != nil || m["ok"] != true {
		t.Fatal(m, err)
	}
	ls, err := do(helper.Request{"op": "doppler_list", "login": "bob@example.com", "role": "member"})
	if err != nil || len(ls["tokens"].([]any)) != 0 { // pat's private token isn't listed to bob
		t.Fatal(ls, err)
	}
	for _, who := range [][2]string{{"bob@example.com", "admin"}, {"alice@example.com", "member"}} {
		ls, err = do(helper.Request{"op": "doppler_list", "login": who[0], "role": who[1]})
		if err != nil || len(ls["tokens"].([]any)) != 0 { // nor to a member claiming the role, nor to an admin viewing as a member
			t.Fatal(who, ls, err)
		}
	}
	ls, err = do(helper.Request{"op": "doppler_list", "login": "alice@example.com", "role": "admin"})
	if err != nil {
		t.Fatal(err)
	}
	toks := ls["tokens"].([]any)
	t0 := toks[0].(map[string]any)
	if got := fmt.Sprintf("%v %v %v %v", len(toks), t0["id"], t0["can_edit"], t0["can_delete"]); got != "1 t1 false true" {
		t.Fatal(got)
	}
	if m, err := do(helper.Request{"op": "doppler_delete", "login": "alice@example.com", "role": "admin", "id": "t1"}); err != nil || m["ok"] != true {
		t.Fatal(m, err)
	}
}
