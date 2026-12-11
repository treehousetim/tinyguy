package copygit_test

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/cleanup/cleanuptest"
	"github.com/treehousetim/tinyguy/internal/copygit"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

// internal/copygit on real repositories (tests/test_api_v1_copies.py's Git class).

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	code := m.Run()
	done()
	os.Exit(code)
}

func setup(t *testing.T) (home, copy string) {
	home = t.TempDir()
	copy = cleanuptest.PushedClone(t, filepath.Join(home, "projects"), "app", map[string]string{"a": "1\n"})
	return home, copy
}

func str(v any) string { return pyjson.String(v) }

func hasError(v any) bool { return strings.Contains(str(v), `"error": `) }

func status(t *testing.T, home, name string) copygit.StatusAnswer {
	t.Helper()
	v, err := copygit.UStatus(home, name)
	if err != nil {
		t.Fatal(err)
	}
	s, ok := v.(copygit.StatusAnswer)
	if !ok {
		t.Fatal(str(v))
	}
	return s
}

func TestStatusAndBranches(t *testing.T) {
	home, c := setup(t)
	s := status(t, home, "app")
	if s.Branch != "main" || s.Changed != 0 || len(s.Unpushed) != 0 || s.Stash != 0 {
		t.Fatalf("%+v", s)
	}
	cleanuptest.Write(t, filepath.Join(c, "a"), "2\n")
	cleanuptest.Write(t, filepath.Join(c, "b"), "x\n")
	s = status(t, home, "app")
	var got []string
	for _, f := range s.Files {
		got = append(got, f.Path+" "+f.Status)
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, []string{"a modified", "b untracked"}) {
		t.Fatal(got)
	}
	if r, _ := copygit.UBranchCreate(home, "app", "feat", ""); !hasError(r) { // uncommitted changes
		t.Fatal(str(r))
	}
	cleanuptest.Git(t, c, "checkout", "--", "a")
	os.Remove(filepath.Join(c, "b"))
	if r, _ := copygit.UBranchCreate(home, "app", "feat", ""); str(r) != `{"branch": "feat"}` {
		t.Fatal(str(r))
	}
	if r, _ := copygit.UBranchCreate(home, "app", "feat", ""); !hasError(r) { // exists
		t.Fatal(str(r))
	}
	if r, _ := copygit.UCheckout(home, "app", "main"); str(r) != `{"branch": "main"}` {
		t.Fatal(str(r))
	}
	if r, _ := copygit.UCheckout(home, "app", "nope"); !hasError(r) {
		t.Fatal(str(r))
	}
}

func TestNamesAreChecked(t *testing.T) {
	home, _ := setup(t)
	for _, bad := range []any{"-x", "a b", "--detach", "a..b", "x.lock", "", 7} {
		if r, err := copygit.UBranchCreate(home, "app", bad, ""); err != nil || !hasError(r) {
			t.Fatal(bad, str(r), err)
		}
	}
	for _, name := range []string{"../app", "missing"} {
		if r, err := copygit.UStatus(home, name); err != nil || !hasError(r) {
			t.Fatal(name, str(r), err)
		}
	}
}

func TestOverviewCountsAhead(t *testing.T) {
	home, c := setup(t)
	cleanuptest.Write(t, filepath.Join(c, "a"), "3\n")
	cleanuptest.Git(t, c, "commit", "-qam", "second")
	o, err := copygit.UOverview(home, []string{"app", "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(o.Keys(), []string{"app"}) {
		t.Fatal(str(o))
	}
	app, _ := o.Get("app")
	a := app.(*pyjson.Ordered)
	ahead, _ := a.Get("ahead")
	lc, _ := a.Get("last_commit")
	subject, _ := lc.(*pyjson.Ordered).Get("subject")
	if ahead != 1 || subject != "second" {
		t.Fatal(str(o))
	}
}

func TestPullFastForwards(t *testing.T) {
	home, c := setup(t)
	// a second clone pushes a commit; the copy pulls it
	cleanuptest.Git(t, home, "clone", "-q", filepath.Join(home, "projects", ".origins", "app.git"), filepath.Join(home, "other"))
	cleanuptest.Write(t, filepath.Join(home, "other", "a"), "pushed\n")
	cleanuptest.Git(t, filepath.Join(home, "other"), "commit", "-qam", "from elsewhere")
	cleanuptest.Git(t, filepath.Join(home, "other"), "push", "-q", "origin", "HEAD:main")
	r, err := copygit.UPull(home, "app", "")
	if err != nil || !strings.Contains(str(r), `"changed": true`) || !strings.HasPrefix(str(r), `{"branch": "main"`) {
		t.Fatal(str(r), err)
	}
	if b, _ := os.ReadFile(filepath.Join(c, "a")); string(b) != "pushed\n" {
		t.Fatal(string(b))
	}
	cleanuptest.Git(t, c, "checkout", "-q", "--detach")
	if r, _ := copygit.UPull(home, "app", ""); str(r) != `{"error": "this copy isn't on a branch: switch to one first"}` {
		t.Fatal(str(r))
	}
}
