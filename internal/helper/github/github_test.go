package github

// tests/test_core.py's GitHubTokenTests and SharedGitHubTokenTests.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/users"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	person.RunAs = person.Inline
	acc := filepath.Join(testenv.Root, "passwd")
	os.WriteFile(acc, []byte("pat:x:1001:1001::/home/pat:/bin/bash\nalice:x:1002:1002::/home/alice:/bin/bash\n"+
		"bob:x:1003:1003::/home/bob:/bin/bash\ntinyguy:x:1000:1000::/home/tinyguy:/bin/bash\n"), 0o644)
	grp := filepath.Join(testenv.Root, "group")
	os.WriteFile(grp, []byte(fmt.Sprintf("dev:x:%d:\n", os.Getgid())), 0o644)
	pwd.PasswdFile, pwd.GroupFile = acc, grp
	code := m.Run()
	done()
	os.Exit(code)
}

// asUserFake answers every command with code 0 unless answer says otherwise, and records
// them.
type asUserFake struct {
	calls  [][]string
	units  []string
	answer func(unix string, args []string, o person.Opts) person.Result
}

func (f *asUserFake) install(t *testing.T) {
	old := person.AsUser
	person.AsUser = func(unix string, args []string, o person.Opts) (person.Result, error) {
		f.calls = append(f.calls, args)
		f.units = append(f.units, unix)
		if f.answer != nil {
			return f.answer(unix, args, o), nil
		}
		return person.Result{Args: args}, nil
	}
	t.Cleanup(func() { person.AsUser = old })
}

type fx struct {
	root, gdir, homes string
	reg               string
	h                 *helper.Helper
	audits            []string
	chowns            [][3]any
	as                *asUserFake
}

const (
	tidS  = "aaaaaaaaaaaa"
	mineT = "bbbbbbbbbbbb"
)

var tokenS = "github_pat_" + strings.Repeat("S1_x", 20)

func setup(t *testing.T, dry bool) *fx {
	f := &fx{root: t.TempDir()}
	os.WriteFile(filepath.Join(f.root, "m.toml"), []byte("domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n"+
		"[[project]]\nname = \"web\"\nrepo = \"O/web\"\nhost = \"web\"\n[[project]]\nname = \"api\"\nrepo = \"O/api\"\nhost = \"api\"\n"), 0o644)
	f.reg = filepath.Join(f.root, "users.json")
	reg := &users.Registry{Path: f.reg, Users: []*users.User{
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"},
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	f.gdir = filepath.Join(f.root, "github")
	f.homes = filepath.Join(f.root, "homes")
	oldDir, oldGH, oldChown := Dir, GitHubDir, Chown
	GitHubDir = f.gdir
	Dir = func(h *helper.Helper, u *users.User) (string, error) {
		return filepath.Join(f.homes, u.Unix, "github"), nil
	}
	Chown = func(p string, uid, gid int) error {
		f.chowns = append(f.chowns, [3]any{p, uid, gid})
		return nil
	}
	restore := audit.Capture(func(line string) { f.audits = append(f.audits, line) })
	t.Cleanup(func() { Dir, GitHubDir, Chown = oldDir, oldGH, oldChown; restore() })
	f.as = &asUserFake{}
	f.as.install(t)
	person.InlineCalls = nil
	h := helper.New()
	mt := filepath.Join(f.root, "m.toml")
	h.LoadConfig = func() (*config.Config, error) { return config.LoadWith(config.LoadOptions{Path: mt}) }
	h.RegistryPath, h.ListsDir, h.CatalogD = f.reg, filepath.Join(f.root, "lists"), filepath.Join(f.root, "catalog.d")
	h.HomeOf = func(unix string) (string, error) { return filepath.Join(f.homes, unix), nil }
	h.DryRun = dry
	f.h = h
	return f
}

func (f *fx) user(t *testing.T, login string) *users.User {
	reg, err := users.Load(f.reg)
	if err != nil {
		t.Fatal(err)
	}
	return reg.ByLogin(login)
}

func (f *fx) mine(unix string, meta map[string]any, values map[string]string) {
	d := filepath.Join(f.homes, unix, "github")
	os.MkdirAll(filepath.Join(d, "tokens"), 0o700)
	b, _ := json.Marshal(meta)
	os.WriteFile(filepath.Join(d, "tokens.json"), b, 0o600)
	for tid, v := range values {
		os.WriteFile(filepath.Join(d, "tokens", tid), []byte(v), 0o600)
	}
}

// answer is the socket's answer to a request, as decoded JSON.
func answer(t *testing.T, resp any, err error) map[string]any {
	t.Helper()
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(pyjson.MustDumps(resp, pyjson.Default), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (f *fx) call(t *testing.T, req helper.Request) map[string]any {
	t.Helper()
	resp, err := f.h.Handle(req)
	return answer(t, resp, err)
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func mustRefuse(t *testing.T, err error, what string) {
	t.Helper()
	if _, ok := refused.As(err); !ok {
		t.Fatalf("%s: want a refusal, got %v", what, err)
	}
}

func link(t *testing.T, path string) string {
	t.Helper()
	l, err := os.Readlink(path)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// ---------------------------------------------------------------- GitHubTokenTests

func TestRecheckFollowsGitHub(t *testing.T) {
	f := setup(t, false)
	gh := filepath.Join(f.homes, "pat", "github")
	os.MkdirAll(filepath.Join(gh, "tokens"), 0o700)
	os.WriteFile(filepath.Join(gh, "tokens", "0123456789ab"), []byte("github_pat_x"), 0o600)
	// "../../etc": not a token id, so it is dropped (never a path root or the person uses)
	os.WriteFile(filepath.Join(gh, "tokens.json"), []byte(`{"0123456789ab": {"name": "mine", "repos": ["O/web"], "added": 1},
		"../../etc": {"name": "x", "repos": [], "added": 2}}`), 0o600)
	u := &users.User{Login: "pat@x", Unix: "pat", Role: "member", Status: "active"}
	old := cover
	cover = func(h *helper.Helper, unix string, repos []string, token, tid string) ([]access, error) {
		return []access{{"O/web", "no access"}, {"O/api", readWrite}}, nil
	}
	r, err := githubRecheck(f.h, u, "")
	cover = old
	got := answer(t, r, err)
	want := []any{map[string]any{"id": "0123456789ab", "name": "mine", "added": []any{"O/api"}, "removed": []any{"O/web"}}}
	if !reflect.DeepEqual(got["changes"], want) {
		t.Fatalf("changes %v", got["changes"])
	}
	saved := readJSON(t, filepath.Join(gh, "tokens.json"))
	e := saved["0123456789ab"].(map[string]any)
	if len(saved) != 1 || !reflect.DeepEqual(e["repos"], []any{"O/api"}) || e["added"] != float64(1) || e["name"] != "mine" || e["checked"] == nil {
		t.Fatalf("tokens.json %v", saved)
	}
	// a token id is 12 hex digits, never a path
	_, err = cover(f.h, "pat", []string{"O/web"}, "", "../../../etc/shadow")
	mustRefuse(t, err, "a path for an id")
}

func TestNewestCoveringTokenWins(t *testing.T) {
	meta := helper.Dict{"a": map[string]any{"added": 1, "repos": []any{"me/x", "me/y"}},
		"b": map[string]any{"added": 2, "repos": []any{"org/z", "me/y"}}}
	if got := GhChoose(meta); !reflect.DeepEqual(got, map[string]string{"me/x": "a", "me/y": "b", "org/z": "b"}) {
		t.Fatal(got)
	}
}

func TestCredentialHelper(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	home := t.TempDir()
	tf := filepath.Join(home, ".config/tinyguy/github/repo/me__x.token")
	os.MkdirAll(filepath.Dir(tf), 0o700)
	os.WriteFile(tf, []byte("tok123"), 0o600)
	script := filepath.Join(config.RepoRoot, "bin", "git-credential-tinyguy")
	run := func(in string) string {
		cmd := exec.Command(script, "get")
		cmd.Stdin = strings.NewReader(in)
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		out, _ := cmd.Output()
		return string(out)
	}
	if got := run("protocol=https\nhost=github.com\npath=me/x.git\n\n"); got != "username=x-access-token\npassword=tok123\n" {
		t.Fatalf("%q", got)
	}
	if got := run("protocol=https\nhost=github.com\npath=me/other.git\n\n"); got != "" { // falls through to gh
		t.Fatalf("%q", got)
	}
	if got := run("protocol=https\nhost=gitlab.com\npath=me/x.git\n\n"); got != "" {
		t.Fatalf("%q", got)
	}
}

// ---------------------------------------------------------------- SharedGitHubTokenTests

func TestOnlyAdminsAddShareRecheckOrRemoveASharedToken(t *testing.T) {
	f := setup(t, true)
	for _, req := range []helper.Request{
		{"op": "github_add", "token": tokenS, "name": "machine", "shared": true},
		{"op": "github_remove", "id": tidS, "shared": true},
		{"op": "github_recheck", "id": tidS, "shared": true},
		{"op": "github_share", "id": tidS, "shared": true}} {
		for _, who := range [][2]string{{"pat@example.com", "member"}, // a member
			{"pat@example.com", "admin"},      // a member, whatever the request says
			{"alice@example.com", "member"}} { // an admin viewing as a member
			r := helper.Request{"login": who[0], "role": who[1]}
			for k, v := range req {
				r[k] = v
			}
			_, err := f.h.Handle(r)
			mustRefuse(t, err, fmt.Sprint(req["op"], who))
		}
		r := helper.Request{"login": "alice@example.com", "role": "admin"}
		for k, v := range req {
			r[k] = v
		}
		if a := f.call(t, (r)); a["ok"] != true {
			t.Fatal(req["op"], a)
		}
	}
	// A token of one's own: anyone
	a := f.call(t, (helper.Request{"op": "github_add", "login": "pat@example.com", "role": "member", "token": tokenS, "name": "mine"}))
	if a["ok"] != true {
		t.Fatal(a)
	}
}

func TestTokenNamesFollowTheNameRule(t *testing.T) {
	f := setup(t, true)
	for _, name := range []string{"   ", "two\nlines", "<b>x</b>", "tab\there", strings.Repeat("x", 61)} {
		_, err := f.h.Handle(helper.Request{"op": "github_add", "login": "pat@example.com", "role": "member", "token": tokenS, "name": name})
		if err == nil || err.Error() != "give it a name (one line, up to 60 characters)" {
			t.Fatalf("%q: %v", name, err)
		}
		mustRefuse(t, err, name)
	}
	for _, name := range []string{"", "  laptop  ", strings.Repeat("é", 60)} { // "": GitHub
		if a := f.call(t, helper.Request{"op": "github_add", "login": "pat@example.com", "role": "member", "token": tokenS, "name": name}); a["ok"] != true {
			t.Fatal(name, a)
		}
	}
}

func TestOwnTokenFirstThenSharedThenNone(t *testing.T) {
	meta := helper.Dict{"m1": map[string]any{"added": 5, "repos": []any{"O/web"}}}
	shared := helper.Dict{"s1": map[string]any{"added": 1, "repos": []any{"O/web", "O/api"}},
		"s2": map[string]any{"added": 2, "repos": []any{"O/api"}}}
	want := map[string]Pick{"O/web": {"m1", false}, // your own, when one covers it
		"O/api": {"s2", true}} // else the newest shared one; else none
	if got := GhPick(meta, shared); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if got := GhPick(helper.Dict{}, helper.Dict{}); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestLinksPointAtTheSharedValueAndAreMadeAsThePerson(t *testing.T) {
	f := setup(t, false)
	u := f.user(t, "pat@example.com")
	sdir := filepath.Join(f.gdir, "tokens")
	err := GhRelink(f.h, u, helper.Dict{mineT: map[string]any{"added": 3, "repos": []any{"O/web"}}},
		helper.Dict{tidS: map[string]any{"added": 1, "repos": []any{"O/web", "O/api", "../../etc"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.as.calls) != 0 {
		t.Fatal("someone with a token of their own: git's helper is already set up")
	}
	l := filepath.Join(f.homes, "pat", "github", "repo")
	if got := link(t, filepath.Join(l, "O__web.token")); got != "../tokens/"+mineT {
		t.Fatal(got)
	}
	if got := link(t, filepath.Join(l, "O__api.token")); got != sdir+"/"+tidS {
		t.Fatal(got)
	}
	names := func() []string {
		es, _ := os.ReadDir(l)
		var out []string
		for _, e := range es {
			out = append(out, e.Name())
		}
		sort.Strings(out)
		return out
	}
	if got := names(); !reflect.DeepEqual(got, []string{"O__api.token", "O__web.token"}) {
		t.Fatal(got)
	}
	// The shared token removed, pat's own removed: no links left
	if err := GhRelink(f.h, u, helper.Dict{}, helper.Dict{}); err != nil {
		t.Fatal(err)
	}
	if got := names(); len(got) != 0 {
		t.Fatal(got)
	}
	// Only a shared token: git's credential helper is set up for them
	if err := GhRelink(f.h, u, helper.Dict{}, helper.Dict{tidS: map[string]any{"added": 1, "repos": []any{"O/web"}}}); err != nil {
		t.Fatal(err)
	}
	last := f.as.calls[len(f.as.calls)-1]
	if len(last) < 3 || last[2] != GitSetupScript || f.as.units[len(f.as.units)-1] != "pat" {
		t.Fatal(last)
	}
	for _, c := range person.InlineCalls {
		if c[1] == "provision.u_relink" && c[0] != "pat" {
			t.Fatal(c)
		}
	}
}

func TestAddListAndRemoveASharedToken(t *testing.T) {
	f := setup(t, false)
	alice := f.user(t, "alice@example.com")
	f.mine("pat", map[string]any{mineT: map[string]any{"name": "pat's", "added": 9, "repos": []any{"O/web"}}}, nil)
	oldI, oldC := identify, cover
	identify = func(unix, token string) (string, string, error) { return "tg-machine", "2027-03-01 00:00:00 UTC", nil }
	cover = func(h *helper.Helper, unix string, repos []string, token, tid string) ([]access, error) {
		return []access{{"O/api", readWrite}, {"O/web", readWrite}}, nil
	}
	t.Cleanup(func() { identify, cover = oldI, oldC })
	r := f.call(t, (helper.Request{"op": "github_add", "login": alice.Login, "role": "admin", "token": tokenS,
		"name": "machine", "shared": true}))
	if r["ok"] != true {
		t.Fatal(r)
	}
	sum := sha256.Sum256([]byte(tokenS))
	tid := hex.EncodeToString(sum[:])[:12]
	value := filepath.Join(f.gdir, "tokens", tid)
	if b, _ := os.ReadFile(value); string(b) != tokenS {
		t.Fatal(string(b))
	}
	mode := func(p string) os.FileMode {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return st.Mode().Perm()
	}
	if mode(value) != 0o640 || mode(filepath.Join(f.gdir, "shared.json")) != 0o600 || mode(filepath.Join(f.gdir, "tokens")) != 0o750 {
		t.Fatal("modes")
	}
	found := false
	for _, c := range f.chowns { // root:dev
		found = found || (c == [3]any{filepath.Join(f.gdir, "tokens", "."+tid+".tmp"), 0, os.Getgid()})
	}
	if !found {
		t.Fatal(f.chowns)
	}
	saved := readJSON(t, filepath.Join(f.gdir, "shared.json"))[tid].(map[string]any)
	if saved["owner"] != "alice@example.com" || saved["login"] != "tg-machine" || !reflect.DeepEqual(saved["repos"], []any{"O/api", "O/web"}) {
		t.Fatal(saved)
	}
	if lexists(filepath.Join(f.homes, "alice", "github", "tokens", tid)) {
		t.Fatal("kept outside every home")
	}
	// Everyone's links: pat's own token for web, the shared one for api; alice's, the shared one for both
	patLinks := filepath.Join(f.homes, "pat", "github", "repo")
	if got := link(t, filepath.Join(patLinks, "O__web.token")); got != "../tokens/"+mineT {
		t.Fatal(got)
	}
	if got := link(t, filepath.Join(patLinks, "O__api.token")); got != f.gdir+"/tokens/"+tid {
		t.Fatal(got)
	}
	if got := link(t, filepath.Join(f.homes, "alice", "github", "repo", "O__web.token")); got != f.gdir+"/tokens/"+tid {
		t.Fatal(got)
	}
	if !strings.Contains(f.audits[len(f.audits)-1], "add shared") {
		t.Fatal(f.audits)
	}

	ls := f.call(t, (helper.Request{"op": "github_list", "login": "pat@example.com", "role": "member"}))
	if ls["admin"] != false {
		t.Fatal(ls)
	}
	sh := ls["shared"].([]any)
	s0 := sh[0].(map[string]any)
	if len(sh) != 1 || s0["id"] != tid || s0["name"] != "machine" || s0["login"] != "tg-machine" ||
		s0["expires"] != "2027-03-01 00:00:00 UTC" || !reflect.DeepEqual(s0["repos"], []any{"O/api", "O/web"}) || s0["can_manage"] != false {
		t.Fatal(sh)
	}
	if toks := ls["tokens"].([]any); len(toks) != 1 || toks[0].(map[string]any)["id"] != mineT {
		t.Fatal(toks)
	}
	wantRepos := []any{map[string]any{"repo": "O/api", "using": tid, "shared": true, "name": "machine"},
		map[string]any{"repo": "O/web", "using": mineT, "shared": false, "name": "pat's"}}
	if !reflect.DeepEqual(ls["repos"], wantRepos) {
		t.Fatal(ls["repos"])
	}
	if b, _ := json.Marshal(ls); strings.Contains(string(b), tokenS) {
		t.Fatal("never the value")
	}
	ls = f.call(t, (helper.Request{"op": "github_list", "login": "alice@example.com", "role": "admin"}))
	s0 = ls["shared"].([]any)[0].(map[string]any)
	if ls["admin"] != true || s0["can_manage"] != true || s0["can_unshare"] != true || s0["mine"] != true {
		t.Fatal(ls)
	}

	// pat reaches both repositories; a clone of api needs no gh login of theirs. (gh_access,
	// the project list's, is the rcclone section's: its own tests.)
	pat := f.user(t, "pat@example.com")
	if env, err := GhReady(f.h, pat, "O/api"); err != nil || env["GH_TOKEN"] != tokenS {
		t.Fatal(env, err)
	}
	if env, err := GhReady(f.h, pat, "O/web"); err != nil || len(env) != 0 {
		t.Fatal("their own token's file is gone: gh's login", env, err)
	}
	own := tokenS[:len(tokenS)-2] + "pp"
	f.mine("pat", map[string]any{mineT: map[string]any{"name": "pat's", "added": 9, "repos": []any{"O/web"}}}, map[string]string{mineT: own})
	if env, err := GhReady(f.h, pat, "o/WEB"); err != nil || env["GH_TOKEN"] != own {
		t.Fatal("the token their link for it points at: their own", env, err)
	}

	if a := f.call(t, (helper.Request{"op": "github_remove", "login": alice.Login, "role": "admin", "id": tid, "shared": true})); a["ok"] != true {
		t.Fatal(a)
	}
	if lexists(value) {
		t.Fatal("value left")
	}
	if got := readJSON(t, filepath.Join(f.gdir, "shared.json")); len(got) != 0 {
		t.Fatal(got)
	}
	if got := link(t, filepath.Join(patLinks, "O__web.token")); got != "../tokens/"+mineT {
		t.Fatal("back to their own", got)
	}
	if lexists(filepath.Join(patLinks, "O__api.token")) || lexists(filepath.Join(f.homes, "alice", "github", "repo", "O__web.token")) {
		t.Fatal("or to none")
	}
	if !strings.Contains(f.audits[len(f.audits)-1], "remove shared") {
		t.Fatal(f.audits)
	}
	_, err := f.h.Handle(helper.Request{"op": "github_remove", "login": alice.Login, "role": "admin", "id": tid, "shared": true})
	mustRefuse(t, err, "removed twice")
}

func TestNoSharedTokenNoGhLoginIsRefused(t *testing.T) {
	f := setup(t, false)
	f.as.answer = func(unix string, args []string, o person.Opts) person.Result {
		return person.Result{Code: 1, Stderr: "not logged in"}
	}
	_, err := GhReady(f.h, f.user(t, "pat@example.com"), "O/web")
	if r, ok := refused.As(err); !ok || !strings.Contains(r.Msg, "isn't set up yet") {
		t.Fatal(err)
	}
}

func TestShareAndMakePrivateMoveTheValue(t *testing.T) {
	f := setup(t, false)
	alice := f.user(t, "alice@example.com")
	f.mine("alice", map[string]any{tidS: map[string]any{"name": "machine", "login": "tg", "added": 1, "repos": []any{"O/web"}}},
		map[string]string{tidS: tokenS})
	_, err := f.h.Handle(helper.Request{"op": "github_share", "login": alice.Login, "role": "admin", "id": mineT, "shared": true})
	mustRefuse(t, err, "not hers")
	f.call(t, (helper.Request{"op": "github_share", "login": alice.Login, "role": "admin", "id": tidS, "shared": true}))
	home := filepath.Join(f.homes, "alice", "github")
	if lexists(filepath.Join(home, "tokens", tidS)) {
		t.Fatal("her copy of the value stays")
	}
	if got := readJSON(t, filepath.Join(home, "tokens.json")); len(got) != 0 {
		t.Fatal(got)
	}
	if b, _ := os.ReadFile(filepath.Join(f.gdir, "tokens", tidS)); string(b) != tokenS {
		t.Fatal(string(b))
	}
	if got := readJSON(t, filepath.Join(f.gdir, "shared.json"))[tidS].(map[string]any)["owner"]; got != alice.Login {
		t.Fatal(got)
	}
	if got := link(t, filepath.Join(f.homes, "pat", "github", "repo", "O__web.token")); got != f.gdir+"/tokens/"+tidS {
		t.Fatal(got)
	}
	if !strings.Contains(f.audits[len(f.audits)-1], "share "+tidS) {
		t.Fatal(f.audits)
	}
	f.call(t, (helper.Request{"op": "github_share", "login": alice.Login, "role": "admin", "id": tidS, "shared": false}))
	if b, _ := os.ReadFile(filepath.Join(home, "tokens", tidS)); string(b) != tokenS {
		t.Fatal(string(b))
	}
	if got := readJSON(t, filepath.Join(home, "tokens.json"))[tidS].(map[string]any)["repos"]; !reflect.DeepEqual(got, []any{"O/web"}) {
		t.Fatal(got)
	}
	if lexists(filepath.Join(f.gdir, "tokens", tidS)) || lexists(filepath.Join(f.homes, "pat", "github", "repo", "O__web.token")) {
		t.Fatal("still shared")
	}
	if !strings.Contains(f.audits[len(f.audits)-1], "unshare "+tidS) {
		t.Fatal(f.audits)
	}
}

func TestDailyRecheckCoversSharedTokens(t *testing.T) {
	f := setup(t, false)
	os.MkdirAll(filepath.Join(f.gdir, "tokens"), 0o750)
	os.WriteFile(filepath.Join(f.gdir, "tokens", tidS), []byte(tokenS), 0o640)
	os.WriteFile(filepath.Join(f.gdir, "shared.json"), []byte(`{"`+tidS+`": {"name": "machine", "owner": "alice@example.com",
		"owner_unix": "alice", "added": 1, "repos": ["O/web"]}}`), 0o600)
	var seen [][2]string
	old := cover
	cover = func(h *helper.Helper, unix string, repos []string, token, tid string) ([]access, error) {
		seen = append(seen, [2]string{unix, token})
		return []access{{"O/web", "no access"}, {"O/api", readWrite}}, nil
	}
	t.Cleanup(func() { cover = old })
	if n := RecheckEveryone(f.h); n != 1 {
		t.Fatal(n)
	}
	if !reflect.DeepEqual(seen, [][2]string{{"alice", tokenS}}) {
		t.Fatal("checked in its owner's account, the value on stdin", seen)
	}
	if got := readJSON(t, filepath.Join(f.gdir, "shared.json"))[tidS].(map[string]any)["repos"]; !reflect.DeepEqual(got, []any{"O/api"}) {
		t.Fatal(got)
	}
	if got := link(t, filepath.Join(f.homes, "pat", "github", "repo", "O__api.token")); got != f.gdir+"/tokens/"+tidS {
		t.Fatal(got)
	}
}

// ---------------------------------------------------------------- the rest of the section

func TestRepoFromAndDefaultName(t *testing.T) {
	for in, want := range map[string]string{
		"O/web": "O/web", " https://github.com/example-org/web.git ": "example-org/web",
		"https://github.com/example-org/web/tree/main/src": "example-org/web", "github.com/alice/blog": "alice/blog",
		"git@github.com:example-org/api.git": "example-org/api", "https://www.github.com/a/b?tab=x": "a/b",
		"https://gitlab.com/a/b": "", "github.com/a/..": "", "nonsense": "", "": ""} {
		if got := RepoFrom(in); got != want {
			t.Errorf("RepoFrom(%q) = %q, want %q", in, got, want)
		}
	}
	for _, c := range [][3]string{{"O/web", "", "web"}, {"O/web", "feature/checkout", "web-feature-checkout"},
		{"O/web", "--", "web"}, {"O/" + strings.Repeat("x", 70), "", strings.Repeat("x", 63)}} {
		if got := DefaultName(c[0], c[1]); got != c[2] {
			t.Errorf("DefaultName(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestBranchesAndReposDryRun(t *testing.T) {
	f := setup(t, true)
	b := f.call(t, (helper.Request{"op": "branches", "login": "pat@example.com", "repo": "O/web"}))
	if b["default"] != "main" || len(b["branches"].([]any)) != 1 || b["branches"].([]any)[0].(map[string]any)["default"] != true {
		t.Fatal(b)
	}
	_, err := f.h.Handle(helper.Request{"op": "branches", "login": "pat@example.com", "repo": "../x"})
	mustRefuse(t, err, "not a repository")
	r := f.call(t, (helper.Request{"op": "repos", "login": "pat@example.com"}))
	if len(r["repos"].([]any)) != 1 || len(r["check"].([]any)) != 1 {
		t.Fatal(r)
	}
	c := f.call(t, (helper.Request{"op": "repo_check", "login": "pat@example.com", "repo": "O/web"}))
	if c["granted"] != false {
		t.Fatal(c)
	}
}

// The push check is the Python's dict: a repository named twice is one entry (where it
// first appeared), so a token's repositories never list one twice.
func TestCoverNamesEachRepositoryOnce(t *testing.T) {
	f := setup(t, false)
	f.as.answer = func(unix string, args []string, o person.Opts) person.Result {
		return person.Result{Args: args, Stdout: "O/web 200\nO/api 403\nO/web 200\n"}
	}
	res, err := cover(f.h, "pat", []string{"O/web", "O/api", "O/web", "not a repo"}, tokenS, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []access{{"O/web", readWrite}, {"O/api", "no access"}}
	if !reflect.DeepEqual(res, want) {
		t.Fatalf("cover: %v, want %v", res, want)
	}
	if got := granted(res); !reflect.DeepEqual(got, []string{"O/web"}) {
		t.Fatalf("granted: %v", got)
	}
}

// The GitHub operations that write the token files hold GitHubDir/.lock, the lock the
// github-recheck job (its own process) holds while it writes them: while it is held, they
// wait.
func TestGitHubWritesWaitForTheFileLock(t *testing.T) {
	f := setup(t, true)
	held, err := config.FileLock(filepath.Join(f.gdir, ".lock")) // as the recheck job holds it
	if err != nil {
		t.Fatal(err)
	}
	ran := make(chan struct{})
	go func() {
		fileLocked(func(*helper.Helper, helper.Request) (any, error) { close(ran); return nil, nil })(f.h, helper.Request{})
	}()
	select {
	case <-ran:
		t.Fatal("ran while the lock was held")
	case <-time.After(100 * time.Millisecond):
	}
	held.Unlock()
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("never ran")
	}
}

func TestCreateMakesARepositoryAsThePerson(t *testing.T) {
	f := setup(t, false)
	pat := f.user(t, "pat@example.com")
	out, errText, code := "pat/notes\n", "", 0
	f.as.answer = func(unix string, args []string, o person.Opts) person.Result {
		if len(args) > 2 && args[1] == "api" {
			return person.Result{Args: args, Stdout: out, Stderr: errText, Code: code}
		}
		return person.Result{Args: args}
	}
	repo, err := GhCreate(f.h, pat, "notes", "My notes", true)
	if err != nil || repo != "pat/notes" {
		t.Fatal(repo, err)
	}
	last := strings.Join(f.as.calls[len(f.as.calls)-1], " ")
	for _, want := range []string{"POST user/repos", "name=notes", "private=true", "auto_init=true", "description=My notes"} {
		if !strings.Contains(last, want) {
			t.Fatalf("%q isn't in %q", want, last)
		}
	}
	if f.as.units[len(f.as.units)-1] != "pat" {
		t.Fatal("asked as someone else")
	}
	if len(f.audits) == 0 || !strings.Contains(f.audits[len(f.audits)-1], "create pat/notes private=true") {
		t.Fatal(f.audits)
	}
	// GitHub's refusals, in the person's terms
	for _, c := range []struct{ out, err, want string }{
		{`{"message":"Repository creation failed.","errors":[{"message":"name already exists on this account"}]}`,
			"gh: Repository creation failed. (HTTP 422)", "already has a repository called notes"},
		{"", "gh: Resource not accessible by personal access token (HTTP 403)", "Administration"},
		{"", "gh: Server Error (HTTP 500)", "didn't create the repository"},
	} {
		out, errText, code = c.out, c.err, 1
		if _, err := GhCreate(f.h, pat, "notes", "", false); !refused.Is(err) || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("want %q, got %v", c.want, err)
		}
	}
	// a name GitHub wouldn't take never reaches it
	n := len(f.as.calls)
	for _, bad := range []string{"", "a/b", "has space", "..", strings.Repeat("x", 101)} {
		if _, err := GhCreate(f.h, pat, bad, "", true); !refused.Is(err) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	if len(f.as.calls) != n {
		t.Fatal("GitHub was asked about a bad name")
	}
}
