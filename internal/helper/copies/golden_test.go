package copies

// testdata/golden/helper-ops (copies.json and system.json): this section's operations sent
// through Helper.Handle in dry-run, from record.py's world (rebuilt for each case), as each
// of five callers. The other sections' operations in those files are theirs to check.

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/cleanup/goldentest"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/users"
)

const worldNow = 1765000000

var goldenOps = map[string]bool{"copy_check": true, "copy_blockers": true, "copy_files": true, "copy_diff": true,
	"copy_remove": true, "copy_keep": true, "copies_git": true, "git_status": true, "git_branch": true,
	"git_checkout": true, "git_pull": true, "cleanup_get": true, "cleanup_settings": true, "cleanup_run": true}

// buildWorld is record.py's build_world in dir: the config, four people, two catalog
// entries, pat's list (web and api, in the group team) and everyone's home.
func buildWorld(t *testing.T, dir string) *helper.Helper {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "m.toml"), []byte("domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n\n"+
		"[upgrade]\nchannel = \"release\"\n\n[dns]\nprovider = \"digitalocean\"\n"), 0o644))
	reg := &users.Registry{Path: filepath.Join(dir, "users.json"), Users: []*users.User{
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active", Created: worldNow},
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active", Created: worldNow},
		{Login: "bob@example.com", Unix: "bob", Role: "member", Status: "active", Created: worldNow},
		{Login: "sam@example.com", Unix: "sam", Role: "member", Status: "invited", Created: worldNow}}}
	must(reg.Save())
	cd := filepath.Join(dir, "catalog.d")
	for _, e := range []config.CatalogEntry{{Repo: "example-org/web", Label: "Web app", AddedBy: "alice@example.com", Added: worldNow},
		{Repo: "example-org/api", Label: "API", Branch: "main", AddedBy: "alice@example.com", Added: worldNow}} {
		must(config.WriteFile(config.CatalogFile(e.Repo, cd), config.CatalogTOML(e), 0o644))
	}
	web := config.Project{Name: "web", Repo: "example-org/web", Label: "Web app"}
	api := config.Project{Name: "api", Repo: "example-org/api", Label: "api"}
	l, err := lists.PersonalList{Unix: "pat"}.WithCopy(web)
	must(err)
	l, err = l.WithCopy(api)
	must(err)
	l, err = l.WithGroup(config.Workspace{Name: "team", Label: "Team", Members: []config.Project{web, api}}, "")
	must(err)
	_, err = lists.Save(l, filepath.Join(dir, "lists"))
	must(err)
	for _, unix := range []string{"tinyguy", "alice", "pat", "bob", "sam"} {
		must(os.MkdirAll(filepath.Join(dir, "home-"+unix), 0o755))
	}
	for _, n := range []string{"web", "api"} {
		must(os.MkdirAll(filepath.Join(dir, "home-pat", "projects", n, ".git"), 0o755))
	}
	h := helper.New()
	h.LoadConfig = func() (*config.Config, error) {
		return config.LoadWith(config.LoadOptions{Path: filepath.Join(dir, "m.toml"), CatalogD: cd})
	}
	h.RegistryPath, h.ListsDir, h.CatalogD = reg.Path, filepath.Join(dir, "lists"), cd
	h.HomeOf = func(unix string) (string, error) { return filepath.Join(dir, "home-"+unix), nil }
	h.CleanupSettings, h.CleanupLast = filepath.Join(dir, "cleanup.json"), filepath.Join(dir, "cleanup-last.json")
	h.DryRun = true
	return h
}

var lockFile = regexp.MustCompile(`(^|/)\.lock$|\.lock$`)

// snapshot is every file under dir and its text (record.py's snapshot: lock files left out).
func snapshot(dir string) map[string]string {
	out := map[string]string{}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		if lockFile.MatchString(rel) {
			return nil
		}
		b, _ := os.ReadFile(p)
		out[rel] = string(b)
		return nil
	})
	return out
}

func filesChanged(before, after map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range after {
		if b, ok := before[k]; !ok || b != v {
			out[k] = v
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			out[k] = nil
		}
	}
	return out
}

func TestGoldenOps(t *testing.T) {
	set(t, &person.RunAs, person.Inline)
	set(t, &person.AsUser, func(string, []string, person.Opts) (person.Result, error) {
		t.Fatal("as_user in a dry run")
		return person.Result{}, nil
	})
	set(t, &now, func() int64 { return worldNow })
	set(t, &time.Local, time.UTC)
	t.Cleanup(audit.Capture(func(string) {}))
	for _, file := range []string{"helper-ops/copies.json", "helper-ops/system.json"} {
		gold := goldentest.LoadGolden(t, file)
		for _, c := range gold.Cases {
			var op string
			json.Unmarshal(c.Extra["op"], &op)
			if !goldenOps[op] {
				continue
			}
			t.Run(c.Name, func(t *testing.T) {
				dir, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				h := buildWorld(t, dir)
				before := snapshot(dir)
				var req helper.Request
				c.Arg(t, 0, &req)
				got, err := h.Handle(req)
				ph := goldentest.Placeholders{"<DIR>", dir}
				goldentest.Compare(t, c, ph, got, err)
				if raw, ok := c.Extra["files_changed"]; ok {
					goldentest.SameJSON(t, "files_changed", goldentest.Decode(raw),
						goldentest.Normalize(filesChanged(before, snapshot(dir)), ph))
				}
			})
		}
	}
}
