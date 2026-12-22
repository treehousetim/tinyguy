package changes

import (
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/cleanup/cleanuptest"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

func setup(t *testing.T, files map[string]string) (home, copy string) {
	home = t.TempDir()
	root := filepath.Join(home, "projects")
	os.MkdirAll(root, 0o755)
	return home, cleanuptest.PushedClone(t, root, "app", files)
}

func ask(t *testing.T, copy string, a Ask) (string, string) {
	t.Helper()
	v, err := Diff(copy, a)
	if err != nil {
		t.Fatal(err)
	}
	o := v.(*pyjson.Ordered)
	d, _ := o.Get("diff")
	g, _ := o.Get("digest")
	return d.(string), g.(string)
}

func do(t *testing.T, home, action string, o Order) *pyjson.Ordered {
	t.Helper()
	v, err := Do(home, "app", action, o)
	if err != nil {
		t.Fatal(err)
	}
	return v.(*pyjson.Ordered)
}

func okay(t *testing.T, home, action string, o Order) string {
	t.Helper()
	r := do(t, home, action, o)
	if e, bad := r.Get("error"); bad {
		t.Fatalf("%s: %v", action, e)
	}
	fs, _ := r.Get("files")
	var out []string
	for _, f := range fs.([]File) {
		out = append(out, fmt.Sprintf("%s[%s|%s]", f.Path, f.X, f.Y))
	}
	return strings.Join(out, " ")
}

func refusal(t *testing.T, home, action string, o Order) string {
	t.Helper()
	e, bad := do(t, home, action, o).Get("error")
	if !bad {
		t.Fatal(action + " was allowed")
	}
	return e.(string)
}

// changed is the places of a diff's added and removed lines.
func changed(d string) (at []int, lines []string) {
	in := false
	lines = strings.SplitAfter(d, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "@@ ") {
			in = true
		} else if in && l != "" && (l[0] == '+' || l[0] == '-') {
			at = append(at, i)
		}
	}
	return at, lines
}

func read(t *testing.T, p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Any choice of lines, at any context, gives the file those lines alone make.
func TestChosenLinesMakeExactlyThatFile(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	text := func() string {
		var b strings.Builder
		for n := r.Intn(14); n > 0; n-- {
			fmt.Fprintf(&b, "line %d\n", r.Intn(6))
		}
		if s := b.String(); r.Intn(4) == 0 {
			return strings.TrimSuffix(s, "\n")
		} else {
			return s
		}
	}
	home, c := setup(t, map[string]string{"a b": "x\n"})
	p := filepath.Join(c, "a b")
	refusals, tried := 0, 0
	for round := 0; round < 60; round++ {
		old, new := text(), text()
		if old == new {
			continue
		}
		cleanuptest.Write(t, p, old)
		cleanuptest.Git(t, c, "add", "-A")
		cleanuptest.Git(t, c, "commit", "-qm", "old", "--allow-empty")
		cleanuptest.Write(t, p, new)
		action := []string{"stage", "unstage", "discard"}[round%3]
		kind := "unstaged"
		if action == "unstage" {
			kind = "staged"
			cleanuptest.Git(t, c, "add", "-A")
		}
		a := Ask{Kind: kind, Path: "a b", Context: []int{0, 1, 3, ContextMax}[r.Intn(4)]}
		d, digest := ask(t, c, a)
		at, _ := changed(d)
		whole := a
		whole.Context = ContextMax
		wd, _ := ask(t, c, whole)
		wat, wlines := changed(wd)
		if len(at) != len(wat) {
			continue // git paired the lines another way at this context
		}
		var pick []int
		chosen := map[int]bool{}
		for i := range at {
			if r.Intn(2) == 0 {
				pick = append(pick, at[i])
				chosen[wat[i]] = true
			}
		}
		if len(pick) == 0 {
			continue
		}
		var want strings.Builder
		in := false
		for i, l := range wlines {
			if strings.HasPrefix(l, "@@ ") {
				in = true
				continue
			}
			if !in || l == "" || l[0] == '\\' {
				continue
			}
			keep := l[0] == ' ' || (l[0] == '-') == chosen[i]
			if action == "stage" {
				keep = l[0] == ' ' || (l[0] == '+') == chosen[i]
			}
			if keep {
				if i+1 < len(wlines) && strings.HasPrefix(wlines[i+1], "\\") {
					l = strings.TrimSuffix(l, "\n")
				}
				want.WriteString(l[1:])
			}
		}
		tried++
		res := do(t, home, action, Order{Ask: a, Lines: pick, Digest: digest})
		if e, bad := res.Get("error"); bad {
			if !strings.Contains(e.(string), "no line end") {
				t.Fatalf("round %d %s: %v\n%s\n%v", round, action, e, d, pick)
			}
			refusals++
			continue
		}
		got := ""
		if action == "discard" {
			got = read(t, p)
		} else {
			got = cleanuptest.Git(t, c, "show", ":a b")
			if read(t, p) != new {
				t.Fatal("the folder's file was changed")
			}
		}
		if got != want.String() {
			t.Fatalf("round %d %s context %d: got %q want %q\n%s\n%v", round, action, a.Context, got, want.String(), d, pick)
		}
	}
	if tried < 30 || refusals > tried/4 {
		t.Fatal(tried, refusals)
	}
}

func TestPartOfAFileMadeOrDeleted(t *testing.T) {
	home, c := setup(t, map[string]string{"gone": "1\n2\n3\n"})
	cleanuptest.Write(t, filepath.Join(c, "né w"), "a\nb\nc\n")
	os.Remove(filepath.Join(c, "gone"))
	some := func(action, kind, path string, which int) string {
		d, g := ask(t, c, Ask{Kind: kind, Path: path, Context: 3})
		at, _ := changed(d)
		return okay(t, home, action, Order{Ask: Ask{Kind: kind, Path: path, Context: 3}, Digest: g, Lines: []int{at[which]}})
	}
	if s := some("stage", "unstaged", "né w", 1); s != "gone[|D] né w[A|M]" {
		t.Fatal(s)
	}
	if s := cleanuptest.Git(t, c, "show", ":né w"); s != "b\n" {
		t.Fatal(s)
	}
	if s := some("stage", "unstaged", "gone", 0); s != "gone[M|D] né w[A|M]" {
		t.Fatal(s)
	}
	if s := cleanuptest.Git(t, c, "show", ":gone"); s != "2\n3\n" {
		t.Fatal(s)
	}
	some("discard", "unstaged", "né w", 0)
	if s := read(t, filepath.Join(c, "né w")); s != "b\nc\n" {
		t.Fatal(s)
	}
	some("unstage", "staged", "né w", 0)
	cleanuptest.Write(t, filepath.Join(c, "plain"), "a\nb\n")
	some("discard", "unstaged", "plain", 0)
	if s := read(t, filepath.Join(c, "plain")); s != "b\n" {
		t.Fatal(s)
	}
	some("discard", "unstaged", "plain", 0) // its last line: the file goes
	if _, err := os.Stat(filepath.Join(c, "plain")); err == nil {
		t.Fatal("still there")
	}
}

func TestLinesOfAChangedFileAreRefused(t *testing.T) {
	home, c := setup(t, map[string]string{"a": "1\n"})
	cleanuptest.Write(t, filepath.Join(c, "a"), "2\n")
	a := Ask{Kind: "unstaged", Path: "a", Context: 3}
	d, g := ask(t, c, a)
	at, _ := changed(d)
	cleanuptest.Write(t, filepath.Join(c, "a"), "3\n")
	if e := refusal(t, home, "discard", Order{Ask: a, Digest: g, Lines: at}); e != changedSince {
		t.Fatal(e)
	}
	if read(t, filepath.Join(c, "a")) != "3\n" {
		t.Fatal("changed")
	}
}

func TestFilesStageUnstageDiscard(t *testing.T) {
	home, c := setup(t, map[string]string{"a": "1\n", "*": "1\n", "gone": "1\n"})
	cleanuptest.Write(t, filepath.Join(c, "a"), "2\n")
	cleanuptest.Write(t, filepath.Join(c, "d/new"), "n\n")
	os.Remove(filepath.Join(c, "gone"))
	if s := okay(t, home, "stage", Order{Paths: []string{"*"}}); s != "a[|M] gone[|D] d/new[|?]" { // a file's name, not a pattern
		t.Fatal(s)
	}
	if s := okay(t, home, "stage", Order{Paths: []string{"a", "gone", "d/new"}}); s != "a[M|] d/new[A|] gone[D|]" {
		t.Fatal(s)
	}
	if s := okay(t, home, "unstage", Order{Paths: []string{"a", "gone", "d/new"}}); s != "a[|M] gone[|D] d/new[|?]" {
		t.Fatal(s)
	}
	if s := okay(t, home, "discard", Order{Paths: []string{"a", "gone", "d/new"}}); s != "" {
		t.Fatal(s)
	}
	for _, p := range []string{"../other", "/etc/passwd", ""} {
		refusal(t, home, "discard", Order{Paths: []string{p}})
	}
	refusal(t, home, "stage", Order{})
}

func TestCommitAndAmend(t *testing.T) {
	home, c := setup(t, map[string]string{"a": "1\n"})
	cleanuptest.Write(t, filepath.Join(c, "a"), "2\n")
	if e := refusal(t, home, "commit", Order{Message: "x"}); e != "nothing is staged for this commit" {
		t.Fatal(e)
	}
	if e := refusal(t, home, "commit", Order{Message: "x", Amend: true}); !strings.Contains(e, "on GitHub already") {
		t.Fatal(e)
	}
	okay(t, home, "stage", Order{Paths: []string{"a"}})
	refusal(t, home, "commit", Order{Message: "  "})
	r := do(t, home, "commit", Order{Message: "# Second\n\nMore."})
	if n, _ := r.Get("ahead"); n != 1 {
		t.Fatal(pyjson.String(r))
	}
	okay(t, home, "commit", Order{Message: "Third", Amend: true})
	if s := cleanuptest.Git(t, c, "log", "--format=%s"); s != "Third\nfirst\n" {
		t.Fatal(s)
	}
}

func TestAMergeConflict(t *testing.T) {
	home, c := setup(t, map[string]string{"a": "1\n", "b": "1\n"})
	cleanuptest.Git(t, c, "switch", "-qc", "side")
	cleanuptest.Write(t, filepath.Join(c, "a"), "2\n")
	cleanuptest.Git(t, c, "commit", "-qam", "two")
	cleanuptest.Git(t, c, "switch", "-q", "main")
	cleanuptest.Write(t, filepath.Join(c, "a"), "3\n")
	cleanuptest.Git(t, c, "commit", "-qam", "three")
	if _, err := git(c, "merge", "-q", "side"); err == nil {
		t.Fatal("the merge had no conflict")
	}
	cleanuptest.Write(t, filepath.Join(c, "b"), "2\n")
	for _, o := range []Order{{All: true}, {Paths: []string{"a"}}} {
		if e := refusal(t, home, "stage", o); !strings.Contains(e, "a still has the marks of its merge conflict") {
			t.Fatal(e)
		}
	}
	if e := refusal(t, home, "discard", Order{Paths: []string{"a"}}); !strings.Contains(e, "fix it and stage it") {
		t.Fatal(e)
	}
	okay(t, home, "stage", Order{Paths: []string{"b"}})
	if s := okay(t, home, "unstage", Order{All: true}); s != "a[|U] b[|M]" {
		t.Fatal(s)
	}
	cleanuptest.Write(t, filepath.Join(c, "a"), "4\n")
	if s := okay(t, home, "stage", Order{Paths: []string{"a"}}); s != "a[M|] b[|M]" {
		t.Fatal(s)
	}
}

func TestTheCurrentBranchIsAlwaysListed(t *testing.T) {
	home, c := setup(t, map[string]string{"a": "1\n"})
	cleanuptest.Git(t, c, "switch", "-qc", "old")
	cleanuptest.Write(t, filepath.Join(c, "a"), "2\n")
	t.Setenv("GIT_COMMITTER_DATE", "2001-01-01T00:00:00Z")
	cleanuptest.Git(t, c, "commit", "-qam", "old")
	in, main := "", cleanuptest.Git(t, c, "rev-parse", "main")
	for i := range RefsLimit {
		in += fmt.Sprintf("create refs/tags/t%d %s", i, main)
	}
	cmd := exec.Command("git", "-C", c, "update-ref", "--stdin")
	cmd.Stdin = strings.NewReader(in)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(string(b))
	}
	rs, err := refs(c, "old")
	if err != nil || rs[0].Name != "old" {
		t.Fatal(rs[0], err)
	}
	if e := refusal(t, home, "stage", Order{Ask: Ask{Kind: "unstaged", Path: "a"}, Ranges: [][2]int{{0, DiffLimitAll}}}); e == "" {
		t.Fatal("too many lines")
	}
}

func TestLogRefsAndACommit(t *testing.T) {
	_, c := setup(t, map[string]string{"a": "1\n2\n3\n4\n", "b": "x\n"})
	cleanuptest.Git(t, c, "tag", "-a", "v1", "-m", "one")
	cleanuptest.Git(t, c, "switch", "-qc", "side")
	cleanuptest.Git(t, c, "mv", "a", "c")
	cleanuptest.Write(t, filepath.Join(c, "bin"), "\x00\x01")
	cleanuptest.Git(t, c, "add", "-A")
	cleanuptest.Git(t, c, "commit", "-qm", "Move a\n\nWhy.")
	cleanuptest.Git(t, c, "switch", "-q", "main")
	cleanuptest.Write(t, filepath.Join(c, "b"), "y\n")
	cleanuptest.Git(t, c, "commit", "-qam", "b")
	cleanuptest.Git(t, c, "merge", "-q", "--no-ff", "-m", "merged", "side")

	v, err := Log(c, "", "", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := v.(*pyjson.Ordered).Get("commits")
	more, _ := v.(*pyjson.Ordered).Get("more")
	if l := cs.([]Commit); len(l) != 2 || l[0].Subject != "merged" || len(l[0].Parents) != 2 || more != true {
		t.Fatal(pyjson.String(v))
	}
	v, _ = Log(c, "", "MOVE", 0, 50)
	cs, _ = v.(*pyjson.Ordered).Get("commits")
	if l := cs.([]Commit); len(l) != 1 || l[0].Subject != "Move a" {
		t.Fatal(pyjson.String(v))
	}
	v, err = Show(c, cs.([]Commit)[0].Hash)
	if err != nil {
		t.Fatal(err)
	}
	fs, _ := v.(*pyjson.Ordered).Get("files")
	if s := fmt.Sprint(fs); s != "[{bin  A 0 0 true} {c a R 0 0 false}]" {
		t.Fatal(s)
	}
	if m, _ := v.(*pyjson.Ordered).Get("message"); m != "Move a\n\nWhy." {
		t.Fatal(m)
	}
	rs, err := refs(c, "main")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Ref{}
	for _, r := range rs {
		got[r.Kind+" "+r.Name] = r
	}
	first := strings.TrimSpace(cleanuptest.Git(t, c, "rev-parse", "origin/main"))
	if got["branch main"].Ahead != 3 || got["tag v1"].Hash != first || got["remote origin/main"].Hash != first || got["branch side"].Name == "" {
		t.Fatal(got)
	}
	if _, err := Show(c, "--output=x"); err == nil {
		t.Fatal("an option was taken as a commit")
	}
	if _, err := Log(c, "--all", "", 0, 5); err == nil {
		t.Fatal("an option was taken as a commit")
	}
}

func TestARepositoryWithoutCommits(t *testing.T) {
	home := t.TempDir()
	cleanuptest.GitEnv(t)
	c := filepath.Join(home, "projects", "app")
	cleanuptest.Write(t, filepath.Join(c, "a"), "1\n")
	cleanuptest.Git(t, c, "init", "-q", "-b", "main")
	if s := okay(t, home, "stage", Order{Paths: []string{"a"}}); s != "a[A|]" {
		t.Fatal(s)
	}
	cleanuptest.Write(t, filepath.Join(c, "a"), "2\n") // edited since it was staged
	if s := okay(t, home, "unstage", Order{Paths: []string{"a"}}); s != "a[|?]" || read(t, filepath.Join(c, "a")) != "2\n" {
		t.Fatal(s)
	}
	if v, err := Log(c, "", "", 0, 5); err != nil || pyjson.String(v) != `{"commits": [], "more": false}` {
		t.Fatal(pyjson.String(v), err)
	}
	okay(t, home, "stage", Order{Paths: []string{"a"}})
	okay(t, home, "commit", Order{Message: "First"})
}

func TestAFolderInAFilesPlaceIsKept(t *testing.T) {
	home, c := setup(t, map[string]string{"a": "1\n", "d/b": "1\n"})
	os.Remove(filepath.Join(c, "a"))
	cleanuptest.Write(t, filepath.Join(c, "a/new"), "work\n")
	os.RemoveAll(filepath.Join(c, "d"))
	cleanuptest.Write(t, filepath.Join(c, "d"), "work\n")
	if e := refusal(t, home, "discard", Order{Paths: []string{"a"}}); !strings.Contains(e, "while the folder a is in its place") {
		t.Fatal(e)
	}
	if e := refusal(t, home, "discard", Order{Paths: []string{"d/b"}}); !strings.Contains(e, "while d is in its place") {
		t.Fatal(e)
	}
	if s := read(t, filepath.Join(c, "a/new")) + read(t, filepath.Join(c, "d")); s != "work\nwork\n" {
		t.Fatal(s)
	}
}

func TestDiscardAFileGitHasOnlyTheNameOf(t *testing.T) {
	home, c := setup(t, map[string]string{"a": "1\n"})
	file := filepath.Join(c, "new")
	cleanuptest.Write(t, file, "one\ntwo\n")
	cleanuptest.Git(t, c, "add", "-N", "new")
	a := Ask{Kind: "unstaged", Path: "new", Context: 3}
	d, digest := ask(t, c, a)
	at, _ := changed(d)
	okay(t, home, "discard", Order{Ask: a, Digest: digest, Lines: at[:1]})
	if s := read(t, file); s != "two\n" {
		t.Fatal(s)
	}
	if s := okay(t, home, "discard", Order{Paths: []string{"new"}}); s != "" {
		t.Fatal(s)
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("an empty file was left")
	}
}

func TestAmendOnlyTheCommitThatWasSeen(t *testing.T) {
	home, c := setup(t, map[string]string{"a": "1\n"})
	cleanuptest.Write(t, filepath.Join(c, "a"), "2\n")
	cleanuptest.Git(t, c, "commit", "-qam", "mine")
	seen := strings.TrimSpace(cleanuptest.Git(t, c, "rev-parse", "HEAD"))
	cleanuptest.Write(t, filepath.Join(c, "a"), "3\n")
	cleanuptest.Git(t, c, "commit", "-qam", "an agent's")
	if e := refusal(t, home, "commit", Order{Message: "mine", Amend: true, Head: seen}); !strings.Contains(e, "there is a newer commit") {
		t.Fatal(e)
	}
	seen = strings.TrimSpace(cleanuptest.Git(t, c, "rev-parse", "HEAD"))
	okay(t, home, "commit", Order{Message: "ours", Amend: true, Head: seen})
	if s := cleanuptest.Git(t, c, "log", "--format=%s"); s != "ours\nmine\nfirst\n" {
		t.Fatal(s)
	}
}

func TestARepositoryInsideTheCopy(t *testing.T) {
	home, c := setup(t, map[string]string{"a": "1\n"})
	cleanuptest.Write(t, filepath.Join(c, "tools/x/f"), "1\n")
	cleanuptest.Git(t, filepath.Join(c, "tools/x"), "init", "-q") // without commits, git add fails on it
	cleanuptest.Write(t, filepath.Join(c, "a"), "2\n")
	if s := okay(t, home, "stage", Order{All: true}); s != "a[M|] tools/x/[|?]" {
		t.Fatal(s)
	}
	for _, action := range []string{"stage", "discard"} {
		if e := refusal(t, home, action, Order{Paths: []string{"tools/x/"}}); !strings.Contains(e, "tools/x is a repository of its own") {
			t.Fatal(e)
		}
	}
	// one that the copy tracks (a submodule)
	cleanuptest.Git(t, filepath.Join(c, "tools/x"), "add", "f")
	cleanuptest.Git(t, filepath.Join(c, "tools/x"), "commit", "-qm", "f")
	cleanuptest.Git(t, c, "add", "tools/x")
	cleanuptest.Git(t, c, "commit", "-qm", "with it")
	cleanuptest.Write(t, filepath.Join(c, "tools/x/f"), "2\n")
	if e := refusal(t, home, "discard", Order{Paths: []string{"tools/x"}}); !strings.Contains(e, "can't be discarded here") {
		t.Fatal(e)
	}
}

func TestAFileThatBecameALink(t *testing.T) {
	home, c := setup(t, map[string]string{"a": "1\n"})
	os.Remove(filepath.Join(c, "a"))
	os.Symlink("b", filepath.Join(c, "a"))
	a := Ask{Kind: "unstaged", Path: "a", Context: 3}
	d, digest := ask(t, c, a)
	at, _ := changed(d)
	if e := refusal(t, home, "stage", Order{Ask: a, Digest: digest, Lines: at}); !strings.Contains(e, "take the whole file") {
		t.Fatal(e)
	}
	if s := okay(t, home, "stage", Order{Paths: []string{"a"}}); s != "a[T|]" {
		t.Fatal(s)
	}
}
