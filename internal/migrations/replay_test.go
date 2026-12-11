package migrations

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/agentjob"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/upgrade"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Every migration, replayed in order with this release's code, against the oldest machine
// state it can meet and against a fresh install, then again (AGENTS.md, Upgrade safety).
//
// A machine several releases behind runs every migration it hasn't done, with the newest
// release's code: a change to Tiny Guy's code that a migration uses must keep that
// migration working on an old machine. These tests fail when it doesn't. Each migration
// needs an entry in oldState (the machine before it) and checks (what it must leave): a
// migration without them fails TestEveryMigrationHasAFixture.
//
// People's home folders aren't touched here (that needs their accounts, as root): the users
// file lists a person whose account doesn't exist, so each migration reads the users file
// and skips them, as it does for anyone without an account.

const replayBase = `domain = "example.com"
dashboard_host = "tinyguy.example.com"
admin_account = "tinyguy"
`

// fixture is the machine before a migration: what the release before it wrote in the
// config (after replayBase), and other files (path under the tests' folder: text).
type fixture struct {
	config string
	files  map[string]string
}

var oldState = map[string]fixture{
	// v0.17.x: messaging was a switch in [agents]
	"0001-messaging-plugin": {config: "[agents]\ncodex = false\ngemini = true\nmessaging = true\nauto_update = false\n"},
	// v0.18.1: gemini was agy's name (gemini_version: a Gemini CLI version)
	"0002-gemini-to-agy": {config: "[agents]\ncodex = true\ngemini = true\ngemini_version = \"0.9.0\"\nauto_update = false\n"},
	// v0.18.20: one shared list: [[project]] / [[workspace]] in the config, projects.d, groups.d
	"0003-personal-lists": {
		config: "[agents]\nagy = false\n\n# the repositories\n[[project]]\nname = \"kawmeetup-app\"\n" +
			"repo = \"Tim/kawmeetup-app\"\nlabel = \"KAW meetup app\"\n\n[[project]]\nname = \"site\"\n" +
			"repo = \"Tim/kawmeetup-site\"\nbranch = \"main\"\n\n[[workspace]]\nname = \"both\"\n" +
			"projects = [\"kawmeetup-app\", \"site\"]\n",
		files: map[string]string{
			"projects.d/kawmeetup-app-2.toml": "name = \"kawmeetup-app-2\"\nrepo = \"tim/KAWMEETUP-APP\"\nbranch = \"next\"\n" +
				"added_by = \"tim@example.com\"\n",
			"projects.d/web.toml":          "name = \"web\"\nrepo = \"Org/web\"\nlabel = \"Web\"\nadded_by = \"pat@example.com\"\n",
			"projects.d/web-OMTL-116.toml": "name = \"web-OMTL-116\"\nrepo = \"Org/web\"\nbranch = \"OMTL-116\"\n",
			"groups.d/kaw.toml":            "name = \"kaw\"\nlabel = \"KAW\"\nprojects = [\"kawmeetup-app-2\", \"web\"]\n",
		},
	},
	// v0.18.30: the catalog and each person's list; no folder trust recorded for anyone
	"0004-folder-trust": {
		config: "[agents]\nagy = false\n",
		files: map[string]string{
			"catalog.d/org__web.toml": "repo = \"Org/web\"\nlabel = \"Web\"\n",
			"lists/tg-no-such-account.json": `{"version": 1, "copies": [{"name": "web", "repo": "Org/web", "branch": "", ` +
				`"label": "Web", "origin": "catalog", "added": 1765000000}], "groups": []}`,
		},
	},
}

func readText(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func check0001(t *testing.T, text string) {
	raw, err := config.LoadsTOML(text)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["agents"].(map[string]any)["messaging"]; ok {
		t.Error("messaging is still in [agents]")
	}
	st := ""
	if exists(plugins.State) {
		st = readText(t, plugins.State)
	}
	if !strings.Contains(st, "messaging") {
		t.Error("the messaging plugin is requested")
	}
}

func check0002(t *testing.T, text string) {
	// the config isn't changed (install.sh renames gemini at its end); this release reads it as agy
	raw, err := config.LoadsTOML(text)
	if err != nil {
		t.Fatal(err)
	}
	a, err := config.ParseAgents(raw["agents"])
	if err != nil || !a.Agy {
		t.Errorf("agy: %v %v", a.Agy, err)
	}
	if !exists(agentjob.Pending) {
		t.Error("the agents job is requested, to install agy")
	}
}

func tomlNames(t *testing.T, dir string) []string {
	m, _ := filepath.Glob(filepath.Join(dir, "*.toml"))
	out := []string{}
	for _, f := range m {
		out = append(out, filepath.Base(f))
	}
	sort.Strings(out)
	return out
}

func check0003(t *testing.T, text string) {
	// one catalog file per repository, one catalog group per group; the shared list itself
	// (the config, projects.d, groups.d) byte for byte as it was, and read the same
	if got := tomlNames(t, config.CatalogD); !reflect.DeepEqual(got, []string{"org__web.toml", "tim__kawmeetup-app.toml", "tim__kawmeetup-site.toml"}) {
		t.Errorf("catalog.d: %v", got)
	}
	if got := tomlNames(t, config.CatalogGroupsD); !reflect.DeepEqual(got, []string{"both.toml", "kaw.toml"}) {
		t.Errorf("catalog-groups.d: %v", got)
	}
	fx := oldState["0003-personal-lists"]
	if text != replayBase+"\n"+fx.config {
		t.Errorf("the config changed: %q", text)
	}
	for rel, body := range fx.files {
		if got := readText(t, filepath.Join(testenv.Root, rel)); got != body {
			t.Errorf("%s changed: %q", rel, got)
		}
	}
	projects, workspaces, err := config.LoadLegacy(config.LegacyOptions{Path: config.MachineConfig})
	if err != nil {
		t.Fatal(err)
	}
	var pn, wn []string
	for _, p := range projects {
		pn = append(pn, p.Name)
	}
	for _, w := range workspaces {
		wn = append(wn, w.Name)
	}
	if !reflect.DeepEqual(pn, []string{"kawmeetup-app", "site", "kawmeetup-app-2", "web-OMTL-116", "web"}) {
		t.Errorf("projects: %v", pn)
	}
	if !reflect.DeepEqual(wn, []string{"both", "kaw"}) {
		t.Errorf("workspaces: %v", wn)
	}
	c, err := config.LoadWith(config.LoadOptions{Path: config.MachineConfig, CatalogD: config.CatalogD})
	if err != nil {
		t.Fatal(err)
	}
	if e := c.CatalogEntryFor("TIM/kawmeetup-app", false); e == nil || e.Label != "KAW meetup app" {
		t.Errorf("TIM/kawmeetup-app: %+v", e)
	}
	if e := c.CatalogEntryFor("Tim/kawmeetup-site", false); e == nil || e.Branch != "main" {
		t.Errorf("Tim/kawmeetup-site: %+v", e)
	}
	if e := c.CatalogEntryFor("org/web", false); e == nil || e.Label != "Web" {
		t.Errorf("org/web: %+v", e)
	}
	if g := c.CatalogGroupFor("kaw"); g == nil || !reflect.DeepEqual(g.Repos, []string{"tim/KAWMEETUP-APP", "Org/web"}) {
		t.Errorf("kaw: %+v", g)
	}
}

func check0004(t *testing.T, text string) {
	// nothing outside people's home folders changes; a person without an account is skipped
	fx := oldState["0004-folder-trust"]
	if text != replayBase+"\n"+fx.config {
		t.Errorf("the config changed: %q", text)
	}
	for rel, body := range fx.files {
		if got := readText(t, filepath.Join(testenv.Root, rel)); got != body {
			t.Errorf("%s changed: %q", rel, got)
		}
	}
}

var checks = map[string]func(*testing.T, string){
	"0001-messaging-plugin": check0001, "0002-gemini-to-agy": check0002, "0003-personal-lists": check0003,
	"0004-folder-trust": check0004,
}

// folders a migration reads or writes, emptied between the tests: the earlier shared
// list's (projects.d, groups.d), the catalog's and the people's lists.
func folders() []string {
	return []string{config.ProjectsD, config.GroupsD, config.CatalogD, config.CatalogGroupsD, lists.Dir}
}

func clean() {
	for _, p := range []string{config.MachineConfig, config.MachineConfig + ".bak", users.File, upgrade.DonePath,
		agentjob.Pending, plugins.State} {
		os.Remove(p)
	}
	for _, d := range folders() {
		os.RemoveAll(d)
		if b := filepath.Base(d); b == "projects.d" || b == "groups.d" {
			os.MkdirAll(d, 0o755)
		}
	}
}

func writeState(t *testing.T, mid string) {
	fx := oldState[mid]
	if err := os.WriteFile(config.MachineConfig, []byte(replayBase+"\n"+fx.config), 0o644); err != nil {
		t.Fatal(err)
	}
	for rel, body := range fx.files {
		p := filepath.Join(testenv.Root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// snapshot is every file the migrations may touch: the config and the folders.
func snapshot() map[string]string {
	out := map[string]string{}
	if b, err := os.ReadFile(config.MachineConfig); err == nil {
		out["config"] = string(b)
	}
	for _, d := range folders() {
		filepath.Walk(d, func(p string, info os.FileInfo, err error) error {
			if err == nil && info.Mode().IsRegular() {
				b, _ := os.ReadFile(p)
				out[p] = string(b)
			}
			return nil
		})
	}
	return out
}

func replay(t *testing.T) []string {
	t.Helper()
	var log []string
	ran, err := upgrade.RunMigrations(filepath.Join(config.RepoRoot, "migrations"), upgrade.DonePath,
		func(line string) { log = append(log, line) })
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(log, "\n"))
	}
	return ran
}

func replaySetup(t *testing.T) {
	clean()
	t.Cleanup(clean)
	os.WriteFile(users.File, []byte(`{"users": [{"login": "gone@example.com", "unix": "tg-no-such-account", "role": "member", "status": "active"}]}`), 0o644)
}

func TestEveryMigrationHasAFixture(t *testing.T) {
	for _, mid := range stems() {
		if _, ok := oldState[mid]; !ok {
			t.Errorf("%s: add the machine state before this migration to oldState", mid)
		}
		if _, ok := checks[mid]; !ok {
			t.Errorf("%s: add what this migration must leave to checks", mid)
		}
	}
}

// A machine that last ran the release before each migration: every migration from there,
// in order; the config still loads; then all of them again change nothing.
func TestFromEachOldState(t *testing.T) {
	ids := stems()
	for start, mid := range ids {
		t.Run(mid, func(t *testing.T) {
			replaySetup(t)
			os.WriteFile(users.File, []byte(`{"users": []}`), 0o644)
			writeState(t, mid)
			var done strings.Builder
			for _, x := range ids[:start] { // the ones before it are done
				fmt.Fprintf(&done, "%s %s 0\n", strings.SplitN(x, "-", 2)[0], x)
			}
			os.WriteFile(upgrade.DonePath, []byte(done.String()), 0o644)
			if got := replay(t); !reflect.DeepEqual(got, ids[start:]) {
				t.Fatalf("ran %v, want %v", got, ids[start:])
			}
			text := readText(t, config.MachineConfig)
			if _, err := config.LoadWith(config.LoadOptions{Path: config.MachineConfig}); err != nil { // this release reads it
				t.Fatal(err)
			}
			checks[mid](t, text)
			before := snapshot()
			os.Remove(upgrade.DonePath) // run twice: nothing changes
			replay(t)
			if after := snapshot(); !reflect.DeepEqual(after, before) {
				t.Errorf("the second run changed files:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

// A fresh install runs every migration: no config, nothing to change, no error.
func TestFreshInstall(t *testing.T) {
	replaySetup(t)
	if got := replay(t); !reflect.DeepEqual(got, stems()) {
		t.Fatalf("ran %v", got)
	}
	if exists(config.MachineConfig) {
		t.Fatal("a config was written")
	}
	os.Remove(upgrade.DonePath)
	if got := replay(t); !reflect.DeepEqual(got, stems()) {
		t.Fatalf("ran %v", got)
	}
}

// An installer-written config (no old keys): every migration leaves it as it is.
func TestFreshConfig(t *testing.T) {
	replaySetup(t)
	text := replayBase + "\n[agents]\ncodex = false\ngrok = false\nagy = false\nauto_update = false\n"
	os.WriteFile(config.MachineConfig, []byte(text), 0o644)
	replay(t)
	if got := readText(t, config.MachineConfig); got != text {
		t.Fatalf("changed: %q", got)
	}
}
