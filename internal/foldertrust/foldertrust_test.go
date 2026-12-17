package foldertrust

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	code := m.Run()
	done()
	os.Exit(code)
}

var catalog = []config.CatalogEntry{{Repo: "Org/web", Label: "Web"}, {Repo: "Org/api", Label: "API"},
	{Repo: "Org/gone", Label: "Gone", RemovedAt: 9, RemovedBy: "admin@example.com"}}

func conf(a config.AgentsConfig) *config.Config {
	return &config.Config{Domain: "example.com", Catalog: catalog, Agents: a}
}

var claudeOn = config.AgentsConfig{Claude: true}

func cp(name, repo, origin string) config.Project {
	return config.Project{Name: name, Repo: repo, Label: name, Origin: origin, Added: 1}
}

func TestQualifiesOrigins(t *testing.T) {
	c := conf(claudeOn)
	for _, x := range []struct {
		origin, repo string
		want         bool
	}{
		{"catalog", "Org/web", true},
		{"catalog", "Org/gone", true}, // the entry removed since: the copy came from the catalog
		{"given:admin@example.com", "Someone/else", true},
		{"migrated", "Someone/else", true},
		{"github", "Org/web", false}, // added from their own GitHub, whatever the address
		{"github", "Me/mine", false},
		{"list", "org/WEB", true},   // New copy: its repository is a catalog entry
		{"list", "Org/gone", false}, // ... removed from the catalog
		{"list", "Me/mine", false},  // ... not in the catalog
		{"", "Org/web", false},
	} {
		if got := Qualifies(cp("x", x.repo, x.origin), c); got != x.want {
			t.Errorf("%s %s: %v", x.origin, x.repo, got)
		}
	}
}

func TestAgentsOn(t *testing.T) {
	if got := AgentsOn(conf(claudeOn)); !reflect.DeepEqual(got, []string{"claude"}) {
		t.Fatal(got)
	}
	if got := AgentsOn(conf(config.AgentsConfig{})); len(got) != 0 {
		t.Fatal(got)
	}
	if got := AgentsOn(conf(config.AgentsConfig{Codex: true, Grok: true, Agy: true})); !reflect.DeepEqual(got, []string{"codex", "grok"}) {
		t.Fatal(got)
	}
}

func folderList(t *testing.T) lists.PersonalList {
	web, api, mine, given := cp("web", "Org/web", "catalog"), cp("api", "Org/api", "list"),
		cp("mine", "Me/mine", "github"), cp("tool", "X/tool", "given:a@b.c")
	l := lists.PersonalList{Unix: "pat", Copies: []config.Project{web, api, mine, given}}
	l, err := l.WithGroup(config.Workspace{Name: "shop", Label: "Shop", Members: []config.Project{web, api}}, "")
	if err != nil {
		t.Fatal(err)
	}
	l, err = l.WithGroup(config.Workspace{Name: "mixed", Label: "Mixed", Members: []config.Project{mine, given}}, "")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestFolders(t *testing.T) {
	c, l := conf(claudeOn), folderList(t)
	if got := Folders(c, l, nil); !reflect.DeepEqual(got, []string{"projects/web", "projects/api", "projects/tool", "projects/shop"}) {
		t.Fatal(got) // a group needs every copy: no projects/mixed
	}
	for name, want := range map[string][]string{"web": {"projects/web", "projects/shop"},
		"shop": {"projects/web", "projects/api", "projects/shop"}, "mine": {}, "mixed": {"projects/tool"}} {
		if got := Folders(c, l, []string{name}); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// ------------------------------------------------------------------ ~/.claude.json

func str(s string) *string { return &s }

func TestClaudeNewFileHoldsOnlyTheEntry(t *testing.T) {
	text, n, ok := ClaudeTrust(nil, []string{"/home/pat/projects/web"})
	if !ok || n != 1 || text != "{\n  \"projects\": {\n    \"/home/pat/projects/web\": {\n      \"hasTrustDialogAccepted\": true\n    }\n  }\n}" {
		t.Fatal(text)
	}
}

func TestClaudeKeepsOtherKeysAndProjects(t *testing.T) {
	old := `{"numStartups": 4, "oauthAccount": {"emailAddress": "pat@example.com"}, "theme": "dark", ` +
		`"projects": {"/home/pat/projects/other": {"allowedTools": ["Bash"], "hasTrustDialogAccepted": false}, ` +
		`"/home/pat/projects/web": {"lastCost": 1.5, "hasTrustDialogAccepted": false}}, "zLast": "é"}`
	text, n, ok := ClaudeTrust(str(old), []string{"/home/pat/projects/web"})
	if !ok || n != 1 {
		t.Fatal(text)
	}
	want := "{\n  \"numStartups\": 4,\n  \"oauthAccount\": {\n    \"emailAddress\": \"pat@example.com\"\n  },\n  \"theme\": \"dark\",\n" +
		"  \"projects\": {\n    \"/home/pat/projects/other\": {\n      \"allowedTools\": [\n        \"Bash\"\n      ],\n" +
		"      \"hasTrustDialogAccepted\": false\n    },\n    \"/home/pat/projects/web\": {\n      \"lastCost\": 1.5,\n" +
		"      \"hasTrustDialogAccepted\": true\n    }\n  },\n  \"zLast\": \"é\"\n}"
	if text != want {
		t.Fatal(text) // order kept
	}
}

func TestClaudeIdempotent(t *testing.T) {
	text, _, _ := ClaudeTrust(nil, []string{"/p/a"})
	again, n, ok := ClaudeTrust(&text, []string{"/p/a"})
	if again != text || n != 0 || !ok {
		t.Fatal(again, n)
	}
}

func TestClaudeNotAnObject(t *testing.T) {
	for _, bad := range []string{"not json", "[]", `{"projects": []}`, ""} {
		if _, n, ok := ClaudeTrust(str(bad), []string{"/p/a"}); ok || n != 0 {
			t.Error(bad)
		}
	}
}

// ------------------------------------------------------------------ TOML

var items = []Item{{"trust_level", "trusted"}}

func TestTOMLAddedAtTheEnd(t *testing.T) {
	old := "model = \"x\"\n\n[projects.\"/p/other\"]\ntrust_level = \"untrusted\"\n"
	text, ok := TOMLTrust(old, "projects", "/p/a", items)
	if !ok || !strings.HasPrefix(text, old) {
		t.Fatal(text)
	}
	d, _ := config.LoadsTOML(text)
	p := d["projects"].(map[string]any)
	if !reflect.DeepEqual(p["/p/a"], map[string]any{"trust_level": "trusted"}) ||
		!reflect.DeepEqual(p["/p/other"], map[string]any{"trust_level": "untrusted"}) || d["model"] != "x" {
		t.Fatal(d)
	}
}

func TestTOMLAnAnswerRecordedStays(t *testing.T) {
	old := "[projects.\"/p/a\"]\ntrust_level = \"untrusted\"\n"
	if text, ok := TOMLTrust(old, "projects", "/p/a", items); !ok || text != old {
		t.Fatal(text)
	}
}

func TestTOMLUnsafe(t *testing.T) {
	for _, bad := range []string{"x = = 1", "projects = \"no\"\n", "[projects.\"/p/a\"]\nother = 1\n"} {
		if _, ok := TOMLTrust(bad, "projects", "/p/a", items); ok {
			t.Error(bad)
		}
	}
}

func TestTOMLNoFinalNewline(t *testing.T) {
	text, ok := TOMLTrust("a = 1", "folders", "/p/a", []Item{{"trusted", true}, {"decided_at", int64(5)}})
	d, _ := config.LoadsTOML(text)
	if !ok || !reflect.DeepEqual(d, map[string]any{"a": int64(1), "folders": map[string]any{"/p/a": map[string]any{"trusted": true, "decided_at": int64(5)}}}) {
		t.Fatal(text, d)
	}
}

// ------------------------------------------------------------------ in a home folder
// (the tests' own account stands in for the person)

type homeFix struct {
	home, real string
}

func newHome(t *testing.T) homeFix {
	home := t.TempDir()
	for _, d := range []string{"projects/web/.git", "projects/shop/api/.git", "projects/mine/.git"} {
		os.MkdirAll(filepath.Join(home, d), 0o755)
	}
	os.Symlink("shop/api", filepath.Join(home, "projects", "api"))
	real, _ := filepath.EvalSymlinks(home)
	return homeFix{home, real}
}

func (h homeFix) p(parts ...string) string {
	return filepath.Join(append([]string{h.real, "projects"}, parts...)...)
}

func (h homeFix) claude(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.home, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func accepted() map[string]any { return map[string]any{"hasTrustDialogAccepted": true} }

func TestCreatesTheFileWithRealPaths(t *testing.T) {
	h := newHome(t)
	res := UTrust(h.home, []string{"projects/web", "projects/api", "projects/shop", "projects/gone"}, []string{"claude"})
	if !reflect.DeepEqual(res.Written, map[string]int{"claude": 3}) {
		t.Fatal(res)
	}
	want := map[string]any{"projects": map[string]any{h.p("web"): accepted(), h.p("shop", "api"): accepted(), h.p("shop"): accepted()}}
	if got := h.claude(t); !reflect.DeepEqual(got, want) {
		t.Fatal(got) // the link's real path
	}
	if st, _ := os.Stat(filepath.Join(h.home, ".claude.json")); st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
	if _, err := os.Stat(filepath.Join(h.home, ".claude.json.lock")); err == nil {
		t.Fatal("lock left")
	}
}

func TestNeverAParentFolder(t *testing.T) {
	h := newHome(t)
	os.Symlink("..", filepath.Join(h.home, "projects", "up"))
	os.Symlink(filepath.Dir(h.home), filepath.Join(h.home, "projects", "out"))
	res := UTrust(h.home, []string{"projects", "projects/.", "projects/up", "projects/out", ".", "projects/web/.."}, []string{"claude"})
	if len(res.Folders) != 0 {
		t.Fatal(res.Folders)
	}
	if _, err := os.Stat(filepath.Join(h.home, ".claude.json")); err == nil {
		t.Fatal("written")
	}
}

func TestEditsInPlaceKeepingTheRest(t *testing.T) {
	h := newHome(t)
	f := filepath.Join(h.home, ".claude.json")
	old, _ := json.Marshal(map[string]any{"hasCompletedOnboarding": true, "projects": map[string]any{h.p("mine"): map[string]any{"allowedTools": []any{}}}})
	os.WriteFile(f, old, 0o640)
	os.Chmod(f, 0o640)
	before, _ := os.Stat(f)
	UTrust(h.home, []string{"projects/web"}, []string{"claude"})
	d := h.claude(t)
	p := d["projects"].(map[string]any)
	if d["hasCompletedOnboarding"] != true || !reflect.DeepEqual(p[h.p("mine")], map[string]any{"allowedTools": []any{}}) ||
		!reflect.DeepEqual(p[h.p("web")], accepted()) {
		t.Fatal(d)
	}
	after, _ := os.Stat(f)
	if os.SameFile(before, after) {
		t.Fatal("a new file renamed over it")
	}
	if after.Mode().Perm() != 0o640 {
		t.Fatal(after.Mode())
	}
	if got := claudeFiles(h.home); !reflect.DeepEqual(got, []string{".claude.json"}) {
		t.Fatal(got)
	}
}

func claudeFiles(home string) []string {
	ents, _ := os.ReadDir(home)
	var out []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".claude") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func TestIdempotentInAHome(t *testing.T) {
	h := newHome(t)
	all := []string{"claude", "codex", "grok"}
	UTrust(h.home, []string{"projects/web"}, all)
	read := func() map[string]string {
		out := map[string]string{}
		for _, n := range []string{ClaudeFile, CodexFile, GrokFile} {
			b, _ := os.ReadFile(filepath.Join(h.home, n))
			out[n] = string(b)
		}
		return out
	}
	before := read()
	res := UTrust(h.home, []string{"projects/web"}, all)
	if !reflect.DeepEqual(res.Written, map[string]int{"claude": 0, "codex": 0, "grok": 0}) || !reflect.DeepEqual(read(), before) {
		t.Fatal(res)
	}
}

func TestAFailedWriteLeavesTheFile(t *testing.T) {
	h := newHome(t)
	f := filepath.Join(h.home, ".claude.json")
	os.WriteFile(f, []byte(`{"keep": 1}`), 0o600)
	rename = func(a, b string) error {
		return &os.LinkError{Op: "rename", Old: a, New: b, Err: errors.New("disk full")}
	}
	defer func() { rename = os.Rename }()
	res := UTrust(h.home, []string{"projects/web"}, []string{"claude"})
	if b, _ := os.ReadFile(f); string(b) != `{"keep": 1}` {
		t.Fatal(string(b))
	}
	if len(res.Kept) == 0 || !strings.Contains(res.Kept[0], "disk full") || res.Kept[0] != "Claude Code: disk full" {
		t.Fatal(res.Kept)
	}
	if got := claudeFiles(h.home); !reflect.DeepEqual(got, []string{".claude.json"}) {
		t.Fatal(got)
	}
}

func TestInvalidOrLinkedFileIsLeft(t *testing.T) {
	h := newHome(t)
	f := filepath.Join(h.home, ".claude.json")
	os.WriteFile(f, []byte("{oops"), 0o600)
	res := UTrust(h.home, []string{"projects/web"}, []string{"claude"})
	if b, _ := os.ReadFile(f); string(b) != "{oops" || !reflect.DeepEqual(res.Written, map[string]int{"claude": 0}) || len(res.Kept) == 0 {
		t.Fatal(res)
	}
	os.Remove(f)
	target := filepath.Join(h.home, "dotfiles.json")
	os.WriteFile(target, []byte("{}"), 0o600)
	os.Symlink(target, f)
	UTrust(h.home, []string{"projects/web"}, []string{"claude"})
	if b, _ := os.ReadFile(target); string(b) != "{}" {
		t.Fatal(string(b))
	}
}

func TestWaitsForClaudesLock(t *testing.T) {
	h := newHome(t)
	lock := filepath.Join(h.home, ".claude.json.lock")
	os.Mkdir(lock, 0o700) // Claude Code holds it
	LockWait = 300 * time.Millisecond
	defer func() { LockWait = 15 * time.Second }()
	res := UTrust(h.home, []string{"projects/web"}, []string{"claude"})
	if !reflect.DeepEqual(res.Written, map[string]int{"claude": 0}) {
		t.Fatal(res)
	}
	if _, err := os.Stat(filepath.Join(h.home, ".claude.json")); err == nil {
		t.Fatal("written")
	}
	if st, err := os.Stat(lock); err != nil || !st.IsDir() {
		t.Fatal("theirs: left alone")
	}
	old := time.Now().Add(-60 * time.Second) // a lock left by a process that died
	os.Chtimes(lock, old, old)
	res = UTrust(h.home, []string{"projects/web"}, []string{"claude"})
	if !reflect.DeepEqual(res.Written, map[string]int{"claude": 1}) {
		t.Fatal(res)
	}
	if _, err := os.Stat(lock); err == nil {
		t.Fatal("lock left")
	}
}

func TestCodexAndGrok(t *testing.T) {
	h := newHome(t)
	codex := filepath.Join(h.home, CodexFile)
	os.MkdirAll(filepath.Dir(codex), 0o700)
	os.WriteFile(codex, []byte("check_for_update_on_startup = false\n"), 0o600)
	res := UTrust(h.home, []string{"projects/web", "projects/shop"}, []string{"codex", "grok"})
	if !reflect.DeepEqual(res.Written, map[string]int{"codex": 2, "grok": 2}) {
		t.Fatal(res)
	}
	d, err := config.ReadTOML(codex)
	if err != nil || d["check_for_update_on_startup"] != false {
		t.Fatal(d, err)
	}
	if !reflect.DeepEqual(d["projects"], map[string]any{h.p("web"): map[string]any{"trust_level": "trusted"},
		h.p("shop"): map[string]any{"trust_level": "trusted"}}) {
		t.Fatal(d)
	}
	g, err := config.ReadTOML(filepath.Join(h.home, GrokFile))
	if err != nil {
		t.Fatal(err)
	}
	folders := g["folders"].(map[string]any)
	if len(folders) != 2 || folders[h.p("web")] == nil || folders[h.p("shop")] == nil {
		t.Fatal(folders)
	}
	for _, v := range folders {
		m := v.(map[string]any)
		if _, isInt := m["decided_at"].(int64); m["trusted"] != true || !isInt {
			t.Fatal(m)
		}
	}
	if _, err := os.Stat(filepath.Join(h.home, ".claude.json")); err == nil {
		t.Fatal("Claude Code not asked for")
	}
}

func TestMineWithClaudeOff(t *testing.T) {
	h := newHome(t)
	HomeDir = func() (string, error) { return h.home, nil }
	defer func() { HomeDir = os.UserHomeDir }()
	l := lists.PersonalList{Unix: "pat", Copies: []config.Project{cp("web", "Org/web", "catalog")}}
	if res, _ := Mine(conf(config.AgentsConfig{}), l, nil); len(res.Written) != 0 {
		t.Fatal(res)
	}
	if _, err := os.Stat(filepath.Join(h.home, ".claude.json")); err == nil {
		t.Fatal("written")
	}
	if res, _ := Mine(conf(claudeOn), l, nil); !reflect.DeepEqual(res.Written, map[string]int{"claude": 1}) {
		t.Fatal(res)
	}
	if h.claude(t)["projects"].(map[string]any)[h.p("web")] == nil {
		t.Fatal(h.claude(t))
	}
}

func TestSummary(t *testing.T) {
	if s := Summary(Result{Folders: []string{"a"}, Written: map[string]int{"grok": 1, "claude": 2}, Kept: []string{"x"}}); s != "folder trust recorded (Claude Code 2, Grok Build 1); x" {
		t.Fatal(s)
	}
	if s := Summary(Result{Folders: []string{"a", "b"}, Written: map[string]int{"claude": 0}}); s != "folder trust: up to date (2 folder(s))" {
		t.Fatal(s)
	}
}

func TestSigninMakesATrustedFolderForTheSigninWindow(t *testing.T) {
	home := t.TempDir()
	dir, err := Signin(home, []string{"claude", "nosuchagent"})
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() || !strings.HasSuffix(dir, SigninRel) {
		t.Fatal(dir, err)
	}
	b, err := os.ReadFile(filepath.Join(home, ClaudeFile))
	if err != nil || !strings.Contains(string(b), dir) || !strings.Contains(string(b), "hasTrustDialogAccepted") {
		t.Fatalf("Claude isn't told the folder is trusted: %s %v", b, err)
	}
	// again: the same folder, and nothing written twice
	again, _ := Signin(home, []string{"claude"})
	b2, _ := os.ReadFile(filepath.Join(home, ClaudeFile))
	if again != dir || string(b2) != string(b) {
		t.Fatal(again, string(b2))
	}
}
