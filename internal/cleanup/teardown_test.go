package cleanup_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/cleanup"
	"github.com/treehousetim/tinyguy/internal/cleanup/cleanuptest"
)

// The teardown as the person, with a fake docker: what the cleanup run deletes.
func TestTeardown(t *testing.T) {
	f := cleanuptest.NewFakes(t)
	cleanuptest.ServeFakes(t)
	home := t.TempDir()
	projects := filepath.Join(home, "projects")
	cleanuptest.PushedClone(t, projects, "web", map[string]string{"compose.yml": "services:\n  app:\n    image: busybox\n"})
	cleanuptest.PushedClone(t, projects, "api", nil)
	sd := filepath.Join(home, ".config", "tinyguy", "serve", "web")
	cleanuptest.Write(t, filepath.Join(sd, "seeded"), "seed\n")
	cleanuptest.Write(t, filepath.Join(sd, "options.env"), "A=1\n")
	f.Volumes(map[string][]string{"web": {"web_db", "web_cache"}, "api": {"api_db"}})

	r, err := cleanup.Teardown(home, "web", []string{"api"}, true)
	if err != nil || !r.OK {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := os.Stat(filepath.Join(projects, "web")); !os.IsNotExist(err) {
		t.Fatal("the copy is there")
	}
	if _, err := os.Stat(sd); !os.IsNotExist(err) { // the seed marker and options.env with it
		t.Fatal("its state folder is there")
	}
	if _, err := os.Stat(filepath.Join(projects, "api")); err != nil {
		t.Fatal(err)
	}
	log := f.Log()
	if !strings.Contains(log, "compose --project-name web down -v --remove-orphans") || strings.Contains(log, "--project-name api") {
		t.Fatal(log)
	}
	if got := f.VolumesLeft(); !reflect.DeepEqual(got, map[string][]string{"web": {}, "api": {"api_db"}}) {
		t.Fatal(got)
	}
	if !strings.Contains(f.Systemctl(), "disable --now tinyguy-serve@web.service") {
		t.Fatal(f.Systemctl())
	}
	want := []string{"site, Remote Control and agent terminal stopped", "compose project web down, with its volumes",
		"~/projects/web and its state folder deleted"}
	if !reflect.DeepEqual(r.Done, want) {
		t.Fatal(r.Done)
	}
}

func TestTeardownKeepsWorkThatAppeared(t *testing.T) {
	f := cleanuptest.NewFakes(t)
	cleanuptest.ServeFakes(t)
	home := t.TempDir()
	c := cleanuptest.PushedClone(t, filepath.Join(home, "projects"), "web", nil)
	cleanuptest.Write(t, filepath.Join(c, "README.md"), "edited after removing\n")
	cleanuptest.Git(t, c, "commit", "-qam", "late commit")
	f.Volumes(map[string][]string{"web": {"web_db"}})
	r, err := cleanup.Teardown(home, "web", nil, true)
	if err != nil || r.OK || r.Blocked == nil || r.Blocked.Branches.Sum() != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if f.Log() != "" {
		t.Fatal(f.Log())
	}
	if _, err := os.Stat(c); err != nil {
		t.Fatal(err)
	}
}

func TestUTeardownRefusesABadName(t *testing.T) {
	r, err := cleanup.UTeardown(t.TempDir(), "../x", nil, true)
	if err != nil || r.OK || len(r.Problems) != 1 || r.Problems[0] != `'../x' isn't a copy's name` {
		t.Fatalf("%+v %v", r, err)
	}
}
