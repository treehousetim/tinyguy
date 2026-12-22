package copies

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/cleanup/cleanuptest"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/remotecontrol"
	"github.com/treehousetim/tinyguy/internal/users"
)

// githubFixture is pat's copy web, cloned from a bare repository that stands in for
// GitHub, and another clone of it (a colleague's).
func githubFixture(t *testing.T) (f *fixture, web, other string) {
	f = newFixture(t)
	f.copy("web", 0, nil)
	set(t, &ghReady, func(*helper.Helper, *users.User, string) (map[string]string, error) {
		return map[string]string{"GH_TOKEN": "t"}, nil
	})
	set(t, &remotecontrol.AgentPanes, func() map[string]map[string]int { return nil })
	projects := filepath.Join(f.home("pat"), "projects")
	os.RemoveAll(filepath.Join(projects, "web"))
	os.MkdirAll(projects, 0o755)
	web = cleanuptest.PushedClone(t, projects, "web", map[string]string{"a.txt": "one\n"})
	other = filepath.Join(t.TempDir(), "other")
	cleanuptest.Git(t, projects, "clone", "-q", strings.TrimSpace(cleanuptest.Git(t, web, "remote", "get-url", "origin")), other)
	return f, web, other
}

func TestUpdateSendAndPush(t *testing.T) {
	f, web, other := githubFixture(t)
	cleanuptest.Write(t, filepath.Join(other, "a.txt"), "two\n")
	cleanuptest.Git(t, other, "commit", "-qam", "Two")
	cleanuptest.Git(t, other, "push", "-q")

	if r, err := f.ask("git_fetch", "", "now", true); err != nil || js(r["errors"]) != "{}" {
		t.Fatal(r, err)
	}
	r, err := f.ask("git_update", "web")
	if err != nil || r["updated"] != true || js(r["commits"]) != "1" || !f.audited("git-update") {
		t.Fatal(js(r), err)
	}
	if b, _ := os.ReadFile(filepath.Join(web, "a.txt")); string(b) != "two\n" {
		t.Fatal(string(b))
	}
	cleanuptest.Write(t, filepath.Join(web, "b.txt"), "new\n")
	r, err = f.ask("git_update", "web")
	if err != nil || r["updated"] != false || !strings.Contains(js(r["skipped"]), "1 changed file") {
		t.Fatal(js(r), err)
	}
	r, err = f.ask("git_send", "web", "message", "Add b")
	if err != nil || js(r["committed"]) != "1" || !f.audited("git-send") {
		t.Fatal(js(r), err)
	}
	cleanuptest.Git(t, other, "pull", "-q")
	if b, _ := os.ReadFile(filepath.Join(other, "b.txt")); string(b) != "new\n" {
		t.Fatal(string(b))
	}
	if r, err = f.ask("git_push", "web"); err != nil || r["branch"] == "" || !f.audited("git-push") {
		t.Fatal(js(r), err)
	}
}

func TestCombine(t *testing.T) {
	f, web, other := githubFixture(t)
	cleanuptest.Write(t, filepath.Join(other, "a.txt"), "two\n")
	cleanuptest.Git(t, other, "commit", "-qam", "Two")
	cleanuptest.Git(t, other, "push", "-q")
	cleanuptest.Write(t, filepath.Join(web, "b.txt"), "new\n")
	r, err := f.ask("git_combine", "web", "message", "Add b")
	if err != nil || r["combined"] != true || js(r["committed"]) != "1" || !f.audited("git-combine") {
		t.Fatal(js(r), err)
	}
}

func TestFetchSaysWhatWentWrong(t *testing.T) {
	f, _, _ := githubFixture(t)
	set(t, &ghReady, func(*helper.Helper, *users.User, string) (map[string]string, error) {
		return nil, helper.Refused("no GitHub access")
	})
	if r, err := f.ask("git_fetch", ""); err != nil || !strings.Contains(js(r["errors"]), "no GitHub access") {
		t.Fatal(js(r), err)
	}
	if _, err := f.ask("git_send", "web", "message", "x"); !refused.Is(err) {
		t.Fatal(err)
	}
}

func TestChanges(t *testing.T) {
	f, web, _ := githubFixture(t)
	cleanuptest.Write(t, filepath.Join(web, "a.txt"), "two\n")
	r, err := f.ask("changes_read", "web", "what", "diff", "ask", map[string]any{"kind": "unstaged", "path": "a.txt", "context": 3})
	if err != nil || !strings.Contains(js(r["diff"]), "+two") {
		t.Fatal(js(r), err)
	}
	if r, err = f.ask("changes_do", "web", "do", "stage", "ask", map[string]any{"all": true}); err != nil {
		t.Fatal(js(r), err)
	}
	if r, err = f.ask("changes_do", "web", "do", "unstage", "ask", map[string]any{"all": true}); err != nil || !strings.Contains(js(r["files"]), `"y": "M"`) {
		t.Fatal(js(r), err)
	}
	r, _ = f.ask("changes_read", "web", "what", "diff", "ask", map[string]any{"kind": "unstaged", "path": "a.txt", "context": 3})
	n := len(strings.Split(strings.TrimRight(r["diff"].(string), "\n"), "\n"))
	if r, err = f.ask("changes_do", "web", "do", "stage", "ask", map[string]any{"kind": "unstaged", "path": "a.txt", "context": 3,
		"digest": r["digest"], "ranges": []any{[]any{n - 2, n - 1}}}); err != nil {
		t.Fatal(js(r), err)
	}
	r, err = f.ask("changes_do", "web", "do", "commit", "ask", map[string]any{"message": "Two"})
	if err != nil || js(r["files"]) != "[]" || js(r["ahead"]) != "1" || !f.audited("git-commit") {
		t.Fatal(js(r), err)
	}
	for _, x := range [][]any{{"changes_read", "what", "secrets"}, {"changes_do", "do", "push"},
		{"changes_read", "what", "state", "ask", "x"}} {
		if _, err := f.ask(x[0].(string), "web", x[1:]...); !refused.Is(err) {
			t.Fatal(x, err)
		}
	}
}
