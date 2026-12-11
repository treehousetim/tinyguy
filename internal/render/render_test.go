package render

// tests/test_core.py's RenderTests, WorkspaceTests.test_sync_workspace and
// PersonalWorkspaceTests (there through `python3 -m tinyguy.render`; here Main in this
// process), with the person's home, tmux and systemd left out.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/foldertrust"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	DashboardFile = filepath.Join(testenv.Root, "state", "dashboard.caddy")
	WorkspaceSources = filepath.Join(testenv.Root, "workspaces")
	code := m.Run()
	done()
	os.Exit(code)
}

// isolate keeps a test off the account's home, tmux sessions and user units.
func isolate(t *testing.T) string {
	home := t.TempDir()
	oh, ofh, os_, ot := HomeDir, foldertrust.HomeDir, UserSystemctl, Tmux
	HomeDir = func() (string, error) { return home, nil }
	foldertrust.HomeDir = HomeDir
	UserSystemctl = func(...string) int { return 1 }
	Tmux = func(...string) int { return 1 }
	t.Cleanup(func() { HomeDir, foldertrust.HomeDir, UserSystemctl, Tmux = oh, ofh, os_, ot })
	return home
}

func parse(t *testing.T, raw map[string]any) *config.Config {
	c, err := config.Parse(raw, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func base(t *testing.T) *config.Config { return parse(t, map[string]any{"domain": "example.com"}) }

func readFile(t *testing.T, p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSyncWritesTheDashboardFileOnce(t *testing.T) {
	c := base(t)
	d := t.TempDir()
	f := filepath.Join(d, "state", "dashboard.caddy")
	tls := filepath.Join(filepath.Dir(f), "tls-dns.caddy")
	got, err := Sync(c, f, "")
	if err != nil || !reflect.DeepEqual(got, []string{"wrote " + tls, "wrote " + f}) {
		t.Fatal(got, err)
	}
	if readFile(t, f) != DashboardCaddy(c) || readFile(t, tls) != TLSDNSCaddy(c) {
		t.Fatal("contents")
	}
	if got, _ := Sync(c, f, ""); len(got) != 0 {
		t.Fatal(got)
	}
	var names []string
	filepath.Walk(d, func(p string, info os.FileInfo, err error) error {
		if p != d {
			names = append(names, info.Name())
		}
		return nil
	})
	sort.Strings(names)
	if !reflect.DeepEqual(names, []string{"dashboard.caddy", "state", "tls-dns.caddy"}) {
		t.Fatal(names)
	}
	if st, _ := os.Stat(f); st.Mode().Perm() != 0o644 {
		t.Fatal(st.Mode())
	}
}

func TestDashboardCaddy(t *testing.T) {
	// Inside the wildcard (tinyguy): only comments, no site block.
	text := DashboardCaddy(base(t))
	if strings.Contains(text, "{\n") {
		t.Fatal(text)
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "#") {
			t.Fatal(line)
		}
	}
	// Outside it (dev sites one level down): its own site, tailnet-only, behind the identity check.
	own := DashboardCaddy(parse(t, map[string]any{"domain": "tinyguy.example.com", "dashboard_host": "tinyguy.example.com"}))
	for _, s := range []string{"\ntinyguy.example.com {\n", "import tailnet_only", "import /etc/edge-gen/tls-dns.caddy", "import dashboard_routes"} {
		if !strings.Contains(own, s) {
			t.Errorf("%q not in %q", s, own)
		}
	}
}

func group(name string, members ...string) config.Workspace {
	w := config.Workspace{Name: name, Label: name}
	for _, m := range members {
		w.Members = append(w.Members, config.Project{Name: m, Repo: "owner/" + m})
	}
	return w
}

func withProjects(t *testing.T, d string) {
	old := config.ProjectsDir
	config.ProjectsDir = d
	t.Cleanup(func() { config.ProjectsDir = old })
}

func TestSyncWorkspace(t *testing.T) {
	isolate(t)
	w := group("both", "app.example", "static-site")
	d := t.TempDir()
	withProjects(t, filepath.Join(d, "projects"))
	src := filepath.Join(d, "sources", "both")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "CLAUDE.md"), []byte("# both\n"), 0o644)
	if _, err := SyncWorkspace(w, filepath.Join(d, "sources")); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(d, "projects", "both")
	if !isSymlink(filepath.Join(folder, "CLAUDE.md")) {
		t.Fatal("no link")
	}
	sf := filepath.Join(folder, ".claude", "settings.json")
	var settings map[string]any
	json.Unmarshal([]byte(readFile(t, sf)), &settings)
	dirs := settings["permissions"].(map[string]any)["additionalDirectories"]
	if !reflect.DeepEqual(dirs, []any{filepath.Join(d, "projects", "app.example"), filepath.Join(d, "projects", "static-site")}) {
		t.Fatal(dirs)
	}
	// Other settings in the file are kept; a second sync changes nothing.
	settings["model"] = "x"
	b, _ := json.Marshal(settings)
	os.WriteFile(sf, b, 0o644)
	SyncWorkspace(w, filepath.Join(d, "sources"))
	json.Unmarshal([]byte(readFile(t, sf)), &settings)
	if settings["model"] != "x" {
		t.Fatal(settings)
	}
	if got, _ := SyncWorkspace(w, filepath.Join(d, "sources")); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestWorkspaceSettingsKeepsTheFilesOrder(t *testing.T) {
	isolate(t)
	withProjects(t, "/p")
	existing := `{"model": "x", "permissions": {"allow": ["Bash"], "additionalDirectories": []}, "é": 1}`
	got := WorkspaceSettings(group("g", "a", "b"), &existing)
	want := "{\n  \"model\": \"x\",\n  \"permissions\": {\n    \"allow\": [\n      \"Bash\"\n    ],\n" +
		"    \"additionalDirectories\": [\n      \"/p/a\",\n      \"/p/b\"\n    ]\n  },\n  \"\\u00e9\": 1\n}\n"
	if got != want {
		t.Fatalf("%q", got)
	}
	bad := "[1]"
	if got := WorkspaceSettings(group("g", "a", "b"), &bad); !strings.HasPrefix(got, "{\n  \"permissions\"") {
		t.Fatal(got)
	}
}

func run(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	rc := Main(args, &out, &errb)
	return rc, out.String(), errb.String()
}

func saveList(t *testing.T, dir string, groups ...config.Workspace) {
	l := lists.PersonalList{Unix: lists.Me()}
	for _, g := range groups {
		l.Groups = append(l.Groups, g)
	}
	l.Copies = append(l.Copies, config.Project{Name: "app", Repo: "o/app"}, config.Project{Name: "site", Repo: "o/site"})
	if _, err := lists.Save(l, dir); err != nil {
		t.Fatal(err)
	}
}

func TestMakeAGroupFromYourCopies(t *testing.T) {
	// A group is on its person's list; they make its folder from their copies.
	isolate(t)
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "m.toml"), []byte("domain = \"example.com\"\n"), 0o644)
	t.Setenv("TINYGUY_CONFIG", filepath.Join(root, "m.toml"))
	oldDir := lists.Dir
	lists.Dir = filepath.Join(root, "lists")
	defer func() { lists.Dir = oldDir }()
	shop := group("shop", "app", "site")
	shop.Label = "Shop"
	for i := range shop.Members {
		shop.Members[i].Repo = "o/" + shop.Members[i].Name
	}
	saveList(t, lists.Dir, shop)
	home := filepath.Join(root, "projects")
	os.Mkdir(home, 0o755)
	withProjects(t, home)
	if rc, _, _ := run("workspace", "shop"); rc != 3 { // no copy of any member yet
		t.Fatal(rc)
	}
	os.MkdirAll(filepath.Join(home, "app", ".git"), 0o755)
	os.WriteFile(filepath.Join(home, "app", "README"), []byte("app"), 0o644)
	if rc, _, stderr := run("workspace", "shop"); rc != 0 {
		t.Fatal(rc, stderr)
	}
	// the copy moved inside the group's folder; ~/projects/app still leads to it
	if !isDir(filepath.Join(home, "shop", "app", ".git")) || !isSymlink(filepath.Join(home, "app")) ||
		readFile(t, filepath.Join(home, "app", "README")) != "app" {
		t.Fatal("not moved")
	}
	os.MkdirAll(filepath.Join(home, "site", ".git"), 0o755) // a later copy joins on the next sync
	if rc, _, _ := run("groups"); rc != 0 {
		t.Fatal(rc)
	}
	if !isDir(filepath.Join(home, "shop", "site", ".git")) || !isSymlink(filepath.Join(home, "site")) {
		t.Fatal("site not moved")
	}
	// renamed: the old folder moves to the new name, links follow
	store := shop
	store.Name, store.Formerly = "storefront", []string{"shop"}
	saveList(t, lists.Dir, store)
	if rc, _, stderr := run("workspace", "storefront"); rc != 0 {
		t.Fatal(rc, stderr)
	}
	if exists(filepath.Join(home, "shop")) || readFile(t, filepath.Join(home, "app", "README")) != "app" ||
		resolve(filepath.Join(home, "app")) != resolve(filepath.Join(home, "storefront", "app")) {
		t.Fatal("not renamed")
	}
	// ungroup: copies back where they were, the group's folder gone
	if rc, _, stderr := run("ungroup", "storefront", "app", "site"); rc != 0 {
		t.Fatal(rc, stderr)
	}
	for _, n := range []string{"app", "site"} {
		if !isDir(filepath.Join(home, n, ".git")) || isSymlink(filepath.Join(home, n)) {
			t.Fatal(n)
		}
	}
	if exists(filepath.Join(home, "storefront")) {
		t.Fatal("storefront left")
	}
	if rc, _, stderr := run("workspace", "nope"); rc != 2 || stderr != "no workspace called 'nope'\n" {
		t.Fatal(rc, stderr)
	}
}

func TestCommandAnswers(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "m.toml"), []byte("domain = \"tinyguy.example.com\"\ndashboard_host = \"tinyguy.example.com\"\n"), 0o644)
	t.Setenv("TINYGUY_CONFIG", filepath.Join(root, "m.toml"))
	for _, x := range [][2]string{
		{"domain", "tinyguy.example.com\n"},
		{"dashboard-host", "tinyguy.example.com\n"},
		{"path", filepath.Join(root, "m.toml") + "\n"},
		{"dns-provider", "digitalocean\n"},
		{"dns-env-vars", "DO_AUTH_TOKEN\n"},
	} {
		if rc, out, stderr := run(x[0]); rc != 0 || out != x[1] {
			t.Errorf("%s: %d %q %q", x[0], rc, out, stderr)
		}
	}
	if _, out, _ := run("check"); !strings.HasPrefix(out, "ok: m.toml: 0 repositories in the catalog, domain tinyguy.example.com, "+
		"dashboard tinyguy.example.com, DNS digitalocean\n") {
		t.Fatal(out)
	}
	if _, out, _ := run("dashboard"); !strings.Contains(out, "\ntinyguy.example.com {\n") {
		t.Fatal(out)
	}
	if _, out, _ := run("dns-providers"); !strings.HasPrefix(out, "digitalocean\tDigitalOcean\tapi\n") {
		t.Fatal(out)
	}
	if rc, _, stderr := run("nope"); rc != 2 || !strings.Contains(stderr, "invalid choice: 'nope'") {
		t.Fatal(rc, stderr)
	}
	t.Setenv("TINYGUY_CONFIG", filepath.Join(root, "missing.toml"))
	if rc, _, stderr := run("domain"); rc != 2 || !strings.HasPrefix(stderr, "config: ") {
		t.Fatal(rc, stderr)
	}
}
