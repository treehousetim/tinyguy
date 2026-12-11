package cleanup

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

// Removing your own copy, and cleanup (tests/test_cleanup.py): the blocking check and the
// drill-down on real git repositories, the teardown with a fake docker, and the settings on
// fresh and upgraded machines. The helper's operations are tested in internal/helper/copies.

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	SettingsFile = filepath.Join(testenv.Root, "cleanup.json")
	LastFile = filepath.Join(testenv.Root, "cleanup-last.json")
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com", "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL": "/dev/null"} {
		os.Setenv(k, v)
	}
	code := m.Run()
	done()
	os.Exit(code)
}

func gitT(t *testing.T, cwd string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = cwd
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, errb.String())
	}
	return out.String()
}

func write(t *testing.T, p, text string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// PushedClone is a bare origin and a clone of it at root/<name>, with one commit pushed
// (main).
func PushedClone(t *testing.T, root, name string, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	origin := filepath.Join(root, ".origins", name+".git")
	os.MkdirAll(filepath.Dir(origin), 0o755)
	os.MkdirAll(root, 0o755)
	gitT(t, root, "init", "-q", "--bare", "-b", "main", origin)
	c := filepath.Join(root, name)
	gitT(t, root, "clone", "-q", origin, c)
	gitT(t, c, "checkout", "-q", "-B", "main")
	if files == nil {
		files = map[string]string{"README.md": "one\ntwo\n"}
	}
	for rel, text := range files {
		write(t, filepath.Join(c, rel), text)
	}
	write(t, filepath.Join(c, ".gitignore"), "ignored/\n")
	gitT(t, c, "add", "-A")
	gitT(t, c, "commit", "-qm", "first")
	gitT(t, c, "push", "-q", "-u", "origin", "main")
	return c
}

// ---------------------------------------------------------------- what blocks removing a copy

func blockers(t *testing.T, c string) Blockers {
	t.Helper()
	b, err := BlockersOf(c)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func countsJSON(c Counts) string {
	b, _ := json.Marshal(c)
	return string(b)
}

func TestBlockers(t *testing.T) {
	setup := func(t *testing.T) (string, string) {
		root := t.TempDir()
		return root, PushedClone(t, root, "web", nil)
	}
	t.Run("clean", func(t *testing.T) {
		_, c := setup(t)
		write(t, filepath.Join(c, "ignored", "cache.bin"), "x") // git ignores it: it doesn't count
		b := blockers(t, c)
		if b.Blocked || b.Working != 0 || len(b.Branches) != 0 || b.Stash != 0 {
			t.Fatalf("%+v", b)
		}
	})
	t.Run("untracked", func(t *testing.T) {
		_, c := setup(t)
		write(t, filepath.Join(c, "notes.txt"), "mine\n")
		if b := blockers(t, c); !b.Blocked || b.Working != 1 {
			t.Fatalf("%+v", b)
		}
	})
	t.Run("staged", func(t *testing.T) {
		_, c := setup(t)
		write(t, filepath.Join(c, "README.md"), "one\nthree\n")
		gitT(t, c, "add", "README.md")
		if b := blockers(t, c); !b.Blocked || b.Working != 1 {
			t.Fatalf("%+v", b)
		}
	})
	t.Run("unpushed commit", func(t *testing.T) {
		_, c := setup(t)
		write(t, filepath.Join(c, "README.md"), "changed\n")
		gitT(t, c, "commit", "-qam", "not pushed")
		b := blockers(t, c)
		if !b.Blocked || countsJSON(b.Branches) != `{"main":1}` || b.Working != 0 {
			t.Fatalf("%+v", b)
		}
	})
	t.Run("branch never pushed", func(t *testing.T) {
		_, c := setup(t)
		gitT(t, c, "checkout", "-q", "-b", "feature")
		write(t, filepath.Join(c, "f.txt"), "f\n")
		gitT(t, c, "add", "f.txt")
		gitT(t, c, "commit", "-qm", "feature work")
		gitT(t, c, "checkout", "-q", "main")
		if b := blockers(t, c); countsJSON(b.Branches) != `{"feature":1}` {
			t.Fatalf("%+v", b)
		}
	})
	t.Run("branch without new commits doesn't block", func(t *testing.T) {
		_, c := setup(t)
		gitT(t, c, "branch", "same-as-main") // never pushed, but every commit is on origin
		if b := blockers(t, c); b.Blocked {
			t.Fatalf("%+v", b)
		}
	})
	t.Run("stash", func(t *testing.T) {
		_, c := setup(t)
		write(t, filepath.Join(c, "README.md"), "stashed\n")
		gitT(t, c, "stash", "push", "-q")
		if b := blockers(t, c); b.Working != 0 || b.Stash != 1 || !b.Blocked {
			t.Fatalf("%+v", b)
		}
	})
	t.Run("detached head commit", func(t *testing.T) {
		_, c := setup(t)
		gitT(t, c, "checkout", "-q", "--detach")
		write(t, filepath.Join(c, "README.md"), "detached\n")
		gitT(t, c, "commit", "-qam", "on no branch")
		if b := blockers(t, c); countsJSON(b.Branches) != `{"HEAD (detached)":1}` {
			t.Fatalf("%+v", b)
		}
	})
	t.Run("not a repository or missing", func(t *testing.T) {
		root, _ := setup(t)
		plain := filepath.Join(root, "plain")
		os.Mkdir(plain, 0o755)
		if !blockers(t, plain).Blocked {
			t.Fatal("a plain folder blocks")
		}
		if blockers(t, filepath.Join(root, "gone")).Blocked {
			t.Fatal("a missing folder doesn't block")
		}
	})
}

func TestCountsKeepOrder(t *testing.T) {
	c := Counts{{"zeta", 2}, {"alpha", 1}}
	b, _ := json.Marshal(c)
	var back Counts
	if err := json.Unmarshal(b, &back); err != nil || len(back) != 2 || back[0].Name != "zeta" || back.Sum() != 3 {
		t.Fatalf("%s %v %v", b, back, err)
	}
}

// ---------------------------------------------------------------- the dialog's drill-down

func detailsCopy(t *testing.T) (string, string) {
	root := t.TempDir()
	c := PushedClone(t, root, "web", map[string]string{"README.md": "one\ntwo\n", "gone.txt": "bye\n", "logo.png": "x"})
	gitT(t, c, "checkout", "-q", "-b", "topic") // a branch never pushed
	write(t, filepath.Join(c, "topic.txt"), "t\n")
	gitT(t, c, "add", "topic.txt")
	gitT(t, c, "commit", "-qm", "topic commit")
	gitT(t, c, "checkout", "-q", "main")
	write(t, filepath.Join(c, "later.txt"), "l\n") // main: one commit ahead of origin/main
	gitT(t, c, "add", "later.txt")
	gitT(t, c, "commit", "-qm", "later on main")
	write(t, filepath.Join(c, "new.txt"), "stashed\n")
	gitT(t, c, "stash", "push", "-q", "-u", "-m", "half done", "--", "new.txt")
	write(t, filepath.Join(c, "README.md"), "one\nTWO\nthree\n") // modified: +2 -1
	os.Remove(filepath.Join(c, "gone.txt"))                      // deleted
	write(t, filepath.Join(c, "added.txt"), "a\n")
	gitT(t, c, "add", "added.txt")                                                  // added (staged)
	write(t, filepath.Join(c, "new.txt"), "n1\nn2\n")                               // untracked
	os.WriteFile(filepath.Join(c, "blob.bin"), []byte("\x00\x01\x02binary"), 0o644) // untracked, binary
	return root, c
}

func details(t *testing.T, c string) Details {
	t.Helper()
	d, err := DetailsOf(c)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func val(p *int) int {
	if p == nil {
		return -1
	}
	return *p
}

func get(o *pyjson.Ordered, k string) any {
	v, _ := o.Get(k)
	return v
}

func TestDetails(t *testing.T) {
	_, c := detailsCopy(t)
	t.Run("working folder", func(t *testing.T) {
		d := details(t, c)
		files := map[string]File{}
		for _, f := range d.Working.Files {
			files[f.Path] = f
		}
		if d.Working.Count != len(files) {
			t.Fatal(d.Working)
		}
		if f := files["README.md"]; f.Status != "modified" || val(f.Added) != 2 || val(f.Removed) != 1 {
			t.Fatalf("%+v", f)
		}
		if files["gone.txt"].Status != "deleted" || files["added.txt"].Status != "added" {
			t.Fatal(files)
		}
		if f := files["new.txt"]; f.Status != "untracked" || val(f.Added) != 2 {
			t.Fatalf("%+v", f)
		}
		if !files["blob.bin"].Binary {
			t.Fatal(files["blob.bin"])
		}
	})
	t.Run("branches", func(t *testing.T) {
		d := details(t, c)
		by := map[string]BranchDetail{}
		for _, b := range d.Branches {
			by[b.Name] = b
		}
		if by["topic"].Note != "never pushed" || len(by["topic"].Commits) != 1 || by["topic"].Commits[0].Subject != "topic commit" {
			t.Fatalf("%+v", by["topic"])
		}
		if by["main"].Note != "1 ahead of origin/main" || by["main"].Count != 1 {
			t.Fatalf("%+v", by["main"])
		}
		b, _ := json.Marshal(by["topic"].Commits[0])
		var keys map[string]any
		json.Unmarshal(b, &keys)
		if len(keys) != 4 || keys["hash"] == nil || keys["short"] == nil || keys["date"] == nil || keys["subject"] == nil {
			t.Fatal(string(b))
		}
	})
	t.Run("stash entry and its files", func(t *testing.T) {
		d := details(t, c)
		if len(d.Stash) != 1 || d.Stash[0].Ref != "stash@{0}" || d.Stash[0].Subject != "On main: half done" {
			t.Fatalf("%+v", d.Stash)
		}
		r, err := ItemFilesOf(c, "stash", "stash@{0}")
		if err != nil || len(r.Files) != 1 || r.Files[0].Path != "new.txt" || r.Files[0].Status != "untracked" {
			t.Fatalf("%+v %v", r, err)
		}
	})
	t.Run("commit files and diff", func(t *testing.T) {
		var h string
		for _, b := range details(t, c).Branches {
			if b.Name == "topic" {
				h = b.Commits[0].Hash
			}
		}
		r, err := ItemFilesOf(c, "commit", h)
		if err != nil || len(r.Files) != 1 || r.Files[0].Path != "topic.txt" || r.Files[0].Status != "added" || val(r.Files[0].Added) != 1 {
			t.Fatalf("%+v %v", r, err)
		}
		d, err := FileDiff(c, "commit", h, "topic.txt")
		if err != nil || !strings.Contains(get(d, "diff").(string), "+t") {
			t.Fatal(d, err)
		}
	})
	t.Run("diffs of the working folder", func(t *testing.T) {
		d, err := FileDiff(c, "working", "", "README.md")
		if err != nil {
			t.Fatal(err)
		}
		diff := get(d, "diff").(string)
		if !strings.Contains(diff, "-two") || !strings.Contains(diff, "+three") || get(d, "truncated") != false {
			t.Fatal(pyjson.String(d))
		}
		n, err := FileDiff(c, "working", "", "new.txt")
		if err != nil || !strings.Contains(get(n, "diff").(string), "+n2") {
			t.Fatal(n, err)
		}
		b, err := FileDiff(c, "working", "", "blob.bin")
		if err != nil || get(b, "binary") != true || get(b, "size") != int64(9) {
			t.Fatal(pyjson.String(b), err)
		}
		if _, has := b.Get("diff"); has {
			t.Fatal("a binary file has no diff")
		}
	})
	t.Run("only listed files and real refs", func(t *testing.T) {
		root := filepath.Dir(c)
		write(t, filepath.Join(root, "secret.txt"), "not in the copy\n")
		for _, a := range [][3]string{{"working", "", "../secret.txt"}, {"working", "", "later.txt"}, {"commit", "nothex", "x"},
			{"stash", "stash@{9}", "new.txt"}, {"commit", strings.Repeat("0", 40), "topic.txt"}} {
			if _, err := FileDiff(c, a[0], a[1], a[2]); !IsGitError(err) {
				t.Fatalf("%v: %v", a, err)
			}
		}
		r, err := UFileDiff(filepath.Join(root, "home"), "../x", "working", "", "a")
		if err != nil || !strings.Contains(pyjson.String(r), `"error"`) {
			t.Fatal(r, err)
		}
	})
}

func TestADiffIsCapped(t *testing.T) {
	_, c := detailsCopy(t)
	write(t, filepath.Join(c, "README.md"), strings.Repeat("x", 50)+"\n"+strings.Repeat("y\n", 5000))
	old := DiffLimit
	DiffLimit = 1000
	defer func() { DiffLimit = old }()
	d, err := FileDiff(c, "working", "", "README.md")
	if err != nil {
		t.Fatal(err)
	}
	if get(d, "truncated") != true || len(get(d, "diff").(string)) != 1000 {
		t.Fatal(len(get(d, "diff").(string)))
	}
}

func TestUDetailsAndBlockersByName(t *testing.T) {
	root := t.TempDir()
	PushedClone(t, filepath.Join(root, "projects"), "web", nil)
	b, err := UBlockers(root, "web")
	if err != nil || !b.Exists || !b.Git || b.Blocked {
		t.Fatal(b, err)
	}
	if _, err := UBlockers(root, "../web"); !IsGitError(err) || err.Error() != `'../web' isn't a copy's name` {
		t.Fatal(err)
	}
	d, err := UDetails(root, "-bad")
	if err != nil || !strings.Contains(pyjson.String(d), `"error": "'-bad' isn't a copy's name"`) {
		t.Fatal(pyjson.String(d), err)
	}
	if got := UPresent(root, []string{"web", "gone"}); len(got) != 1 || got[0] != "web" {
		t.Fatal(got)
	}
}

func TestLeftoverNames(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".config", "tinyguy", "serve", "old"), 0o755)
	os.MkdirAll(filepath.Join(home, ".config", "tinyguy", "serve", ".hidden"), 0o755)
	wants := filepath.Join(home, ".config", "systemd", "user", "default.target.wants")
	os.MkdirAll(wants, 0o755)
	os.Symlink("/nowhere", filepath.Join(wants, "tinyguy-serve@old.service"))
	os.Symlink("/nowhere", filepath.Join(wants, "tinyguy-rc@other.service"))
	os.Symlink("/nowhere", filepath.Join(wants, "docker.service"))
	got := pyjson.String(ULeftoverNames(home))
	if got != `{"names": {"old": ["state folder", "site unit"], "other": ["Remote Control unit"]}}` {
		t.Fatal(got)
	}
}

// ---------------------------------------------------------------- settings

func TestSettings(t *testing.T) {
	t.Run("an upgraded machine is off", func(t *testing.T) {
		s := ReadSettings(filepath.Join(t.TempDir(), "cleanup.json")) // no file: a machine from before cleanup
		if s.On || s.GraceDays != 7 {
			t.Fatal(s)
		}
	})
	t.Run("a fresh install is on", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "cleanup.json")
		if wrote, err := FreshInstall(f); !wrote || err != nil {
			t.Fatal(wrote, err)
		}
		s := ReadSettings(f)
		if !s.On || s.GraceDays != 7 {
			t.Fatal(s)
		}
		if st, _ := os.Stat(f); st.Mode().Perm() != 0o644 {
			t.Fatal(st.Mode())
		}
		WriteSettings(Settings{GraceDays: 3}, f)
		if wrote, _ := FreshInstall(f); wrote { // an admin's choice stays
			t.Fatal("rewrote")
		}
		if ReadSettings(f).On {
			t.Fatal("on")
		}
		b, _ := os.ReadFile(f)
		if string(b) != "{\n \"changed_at\": 0,\n \"changed_by\": \"\",\n \"grace_days\": 3,\n \"on\": false,\n \"version\": 1\n}\n" {
			t.Fatal(string(b))
		}
	})
	t.Run("a bad file is off", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "cleanup.json")
		write(t, f, `{"on": "yes", "grace_days": 0}`)
		if s := ReadSettings(f); s != Defaults() {
			t.Fatal(s)
		}
		write(t, f, `{"on": true, "grace_days": 7.0, "changed_by": null, "changed_at": -1}`)
		if s := ReadSettings(f); s != (Settings{On: true, GraceDays: 7, ChangedBy: "None"}) {
			t.Fatal(s)
		}
		write(t, f, "not json")
		if ReadSettings(f).On {
			t.Fatal("on")
		}
	})
	t.Run("delete on is a day start after the grace period", func(t *testing.T) {
		s := Settings{On: true, GraceDays: 7}
		at := time.Date(2026, 12, 1, 15, 0, 0, 0, time.Local).Unix()
		due := DeleteOn(at, s)
		if Day(due) != "2026-12-09" {
			t.Fatal(Day(due))
		}
		if h, m, sec := time.Unix(due, 0).Local().Clock(); h != 0 || m != 0 || sec != 0 {
			t.Fatal(h, m, sec)
		}
		if due-at < 7*86400 {
			t.Fatal(due - at)
		}
	})
}

func TestSummary(t *testing.T) {
	r := NewReport(1, "alice@example.com", false, Settings{On: true, GraceDays: 7})
	r.Removed = append(r.Removed, pyjson.NewOrdered("copy", "web"))
	if s := Summary(r); s != "cleanup: 1 copies deleted, 0 kept (work appeared), 0 waiting, 0 leftovers cleaned, 0 catalog entries cleaned, 0 problems" {
		t.Fatal(s)
	}
	if s := Summary(map[string]any{"off": true}); s != "cleanup is off" {
		t.Fatal(s)
	}
}

func TestMainCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Main([]string{"fresh"}, &out, &errb); code != 0 || out.String() != "cleanup: on (a fresh install)\n" {
		t.Fatal(code, out.String(), errb.String())
	}
	out.Reset()
	Main([]string{"fresh"}, &out, &errb)
	if out.String() != "cleanup: settings kept\n" {
		t.Fatal(out.String())
	}
	WriteSettings(Defaults(), "")
	out.Reset()
	if code := Main([]string{"daily"}, &out, &errb); code != 0 || out.String() != "cleanup is off (Settings → Machine → Cleanup)\n" {
		t.Fatal(code, out.String())
	}
	WriteSettings(Settings{On: true, GraceDays: 7}, "")
	old := Request
	defer func() { Request = old }()
	var asked any
	Request = func(payload any, path string, timeout time.Duration) (helperclient.Answer, error) {
		asked = payload
		return helperclient.Answer{"ok": true, "report": map[string]any{"removed": []any{map[string]any{}}}}, nil
	}
	out.Reset()
	if code := Main([]string{"daily"}, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), "cleanup: 1 copies deleted") {
		t.Fatal(code, out.String())
	}
	if pyjson.String(asked) != `{"op": "cleanup_run", "scheduled": true}` {
		t.Fatal(pyjson.String(asked))
	}
	errb.Reset()
	if code := Main([]string{"weekly"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "invalid choice: 'weekly'") {
		t.Fatal(code, errb.String())
	}
}
