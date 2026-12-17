package cleanup_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/cleanup"
	"github.com/treehousetim/tinyguy/internal/cleanup/cleanuptest"
)

func text(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A copy's rename as the person: what is kept under its name moves to the new one, and its
// containers and volumes stay under the compose project they had.
func TestURenameMovesWhatIsKeptUnderTheName(t *testing.T) {
	f := cleanuptest.NewFakes(t)
	cleanuptest.ServeFakes(t)
	home := t.TempDir()
	projects := filepath.Join(home, "projects")
	src := cleanuptest.PushedClone(t, projects, "Web_App", map[string]string{"compose.yml": "services:\n  app:\n    image: busybox\n"})
	cleanuptest.PushedClone(t, projects, "Web_App-2", nil)
	sd := filepath.Join(home, ".config", "tinyguy", "serve")
	cleanuptest.Write(t, filepath.Join(sd, "Web_App", "ports.env"), "PORT=20000\nSITE_HOST=web-app-pat.example.com\nSITE_URL=https://web-app-pat.example.com\n")
	cleanuptest.Write(t, filepath.Join(sd, "Web_App", "options.env"), "A=1\n")
	cleanuptest.Write(t, filepath.Join(home, ".config", "tinyguy", "rc", "Web_App"), "")
	claude := filepath.Join(home, ".claude", "projects")
	enc := strings.NewReplacer("/", "-", "_", "-", ".", "-").Replace(src)
	for _, d := range []string{enc, enc + "--claude-worktrees-a1", enc + "-2"} { // the last is the other copy's
		cleanuptest.Write(t, filepath.Join(claude, d, "s.jsonl"), "{}\n")
	}
	f.Volumes(map[string][]string{"web_app": {"web_app_db"}})
	cleanuptest.Write(t, filepath.Join(home, ".claude.json"), `{"numStartups": 3, "projects": {"`+src+`": {"hasTrustDialogAccepted": true, "x": 1}}}`)

	r, err := cleanup.URename(home, "Web_App", "shop", "web-app-pat.example.com", "shop-pat.example.com")
	if err != nil || !r.OK || !r.RC || len(r.Notes) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	dst := filepath.Join(projects, "shop")
	if _, err := os.Stat(filepath.Join(dst, "compose.yml")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(src); !os.IsNotExist(err) {
		t.Fatal("the folder is still there under the old name")
	}
	if got := text(t, filepath.Join(sd, "shop", "ports.env")); got != "PORT=20000\nSITE_HOST=shop-pat.example.com\nSITE_URL=https://shop-pat.example.com\n" {
		t.Fatal(got)
	}
	if got := text(t, filepath.Join(sd, "shop", "options.env")); got != "A=1\n" {
		t.Fatal(got)
	}
	// its containers and volumes are under the name they had
	if got := text(t, filepath.Join(sd, "shop", "compose.project")); got != "web_app\n" {
		t.Fatal(got)
	}
	if len(f.VolumesLeft()["web_app"]) != 1 || strings.Contains(f.Log(), " down") {
		t.Fatal(f.Log())
	}
	sys := f.Systemctl()
	if !strings.Contains(sys, "disable --now tinyguy-serve@Web_App.service") || !strings.Contains(sys, "disable --now tinyguy-rc@Web_App.service") {
		t.Fatal(sys)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "tinyguy", "rc", "Web_App")); !os.IsNotExist(err) {
		t.Fatal("the Remote Control mark is still there under the old name")
	}
	// Claude trusted the folder, and trusts it under its new name
	var cj struct {
		NumStartups int `json:"numStartups"`
		Projects    map[string]struct {
			Trusted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if err := json.Unmarshal([]byte(text(t, filepath.Join(home, ".claude.json"))), &cj); err != nil {
		t.Fatal(err)
	}
	trusts := false
	for p, v := range cj.Projects { // by the folder's real path
		trusts = trusts || (strings.HasSuffix(p, "/projects/shop") && v.Trusted)
	}
	if !trusts || cj.NumStartups != 3 || len(cj.Projects) != 2 {
		t.Fatalf("%+v", cj)
	}
	encNew := strings.NewReplacer("/", "-", "_", "-", ".", "-").Replace(dst)
	for _, d := range []string{encNew, encNew + "--claude-worktrees-a1", enc + "-2"} {
		if _, err := os.Stat(filepath.Join(claude, d, "s.jsonl")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(claude, enc)); !os.IsNotExist(err) {
		t.Fatal("Claude's conversations are still under the old name")
	}
}

func TestURenameChangesNothingWhenItCant(t *testing.T) {
	cleanuptest.NewFakes(t)
	cleanuptest.ServeFakes(t)
	home := t.TempDir()
	projects := filepath.Join(home, "projects")
	cleanuptest.PushedClone(t, projects, "web", nil)
	cleanuptest.PushedClone(t, projects, "api", nil)
	cleanuptest.Write(t, filepath.Join(home, ".config", "tinyguy", "serve", "old", "seeded"), "x\n")
	os.MkdirAll(filepath.Join(projects, "group", "inside"), 0o755)
	os.Symlink(filepath.Join("group", "inside"), filepath.Join(projects, "inside"))
	for _, c := range [][3]string{{"web", "api", "already"}, {"nothing", "x", "you have no"}, {"web", "old", "keeps settings"},
		{"inside", "x", "in a group's folder"}, {"web", "a/b", "isn't a name"}} {
		r, err := cleanup.URename(home, c[0], c[1], "", "")
		if err != nil || r.OK || !strings.Contains(r.Error, c[2]) {
			t.Fatalf("%v: %+v %v", c, r, err)
		}
	}
	if _, err := os.Stat(filepath.Join(projects, "web", ".git")); err != nil {
		t.Fatal(err)
	}
}
