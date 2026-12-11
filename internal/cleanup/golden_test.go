package cleanup

// testdata/golden/upgrade-reboot-cleanup/cleanup.json: lib/tinyguy/cleanup.py, call by
// call. The git scenarios and teardown homes are built again here as the recorder built
// them (record.py's record_cleanup), with its fixed git names and dates, so the commit
// hashes in the cases are this test's too.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/cleanup/goldentest"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helperclient"
)

const goldenNow = 1_765_000_000

func gg(t *testing.T, cwd string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = cwd
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			t.Fatalf("git %v: %v: %s", args, err, ee.Stderr)
		}
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

func wr(t *testing.T, p string, b []byte) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func tmp(t *testing.T) string {
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// pushedClone is the recorder's pushed_clone: root/<name>-origin.git, cloned to
// root/home/projects/<name>, the files committed ("first") and pushed.
func pushedClone(t *testing.T, root, name string, files map[string][]byte) string {
	origin := filepath.Join(root, name+"-origin.git")
	gg(t, root, "init", "-q", "--bare", "-b", "main", origin)
	c := filepath.Join(root, "home", "projects", name)
	os.MkdirAll(filepath.Dir(c), 0o755)
	gg(t, root, "clone", "-q", origin, c)
	gg(t, c, "checkout", "-q", "-b", "main")
	if files == nil {
		files = map[string][]byte{"README.md": []byte("hello\n"), "app.py": []byte("print('hi')\n")}
	}
	for p, b := range files {
		wr(t, filepath.Join(c, p), b)
	}
	gg(t, c, "add", "-A")
	gg(t, c, "commit", "-q", "-m", "first")
	gg(t, c, "push", "-q", "-u", "origin", "main")
	return c
}

func rep(b string, n int) []byte { return []byte(strings.Repeat(b, n)) }

// scenarios: each git scenario's description (the cases' setup.copy) and how it was built.
var scenarios = []struct {
	name, desc string
	build      func(t *testing.T, root string) string
}{
	{"clean", "a clone with one commit pushed to its origin (main)", func(t *testing.T, r string) string {
		return pushedClone(t, r, "web", nil)
	}},
	{"working", "pushed clone (README.md, app.py, gone.txt, logo.bin binary); then README.md modified, gone.txt deleted, " +
		"logo.bin changed (binary), added.txt staged, untracked: new.txt (no final newline), dir/nested.md, blob.bin " +
		"(binary), .gitignore, empty.txt, link (symlink); ignored.log ignored", func(t *testing.T, r string) string {
		c := pushedClone(t, r, "web", map[string][]byte{"README.md": []byte("hello\n"), "app.py": []byte("print('hi')\n"),
			"gone.txt": []byte("bye\n"), "logo.bin": rep("\x00\x01\x02\x03", 10)})
		wr(t, filepath.Join(c, "README.md"), []byte("hello\nworld\n"))
		os.Remove(filepath.Join(c, "gone.txt"))
		wr(t, filepath.Join(c, "new.txt"), []byte("one\ntwo\nthree"))
		wr(t, filepath.Join(c, "dir", "nested.md"), []byte("n\n"))
		wr(t, filepath.Join(c, "blob.bin"), rep("\x00", 20))
		wr(t, filepath.Join(c, "added.txt"), []byte("a\n"))
		gg(t, c, "add", "added.txt")
		wr(t, filepath.Join(c, "logo.bin"), rep("\x00\x09", 10))
		wr(t, filepath.Join(c, ".gitignore"), []byte("ignored.log\n"))
		wr(t, filepath.Join(c, "ignored.log"), []byte("x\n"))
		wr(t, filepath.Join(c, "empty.txt"), nil)
		os.Symlink("README.md", filepath.Join(c, "link"))
		return c
	}},
	{"unpushed", "pushed clone; then 2 commits on main ('second', 'third\\x1fwith unit separator'), a never-pushed branch " +
		"feature (1 more commit, f.txt), a branch same-as-main-origin at origin/main", func(t *testing.T, r string) string {
		c := pushedClone(t, r, "web", nil)
		wr(t, filepath.Join(c, "README.md"), []byte("v2\n"))
		gg(t, c, "commit", "-qam", "second")
		wr(t, filepath.Join(c, "README.md"), []byte("v3\n"))
		gg(t, c, "commit", "-qam", "third\x1fwith unit separator")
		gg(t, c, "checkout", "-q", "-b", "feature")
		wr(t, filepath.Join(c, "f.txt"), []byte("f\n"))
		gg(t, c, "add", "f.txt")
		gg(t, c, "commit", "-qm", "feature work")
		gg(t, c, "checkout", "-q", "main")
		gg(t, c, "branch", "-q", "same-as-main-origin", "origin/main")
		return c
	}},
	{"no-upstream", "pushed clone; main's upstream unset; one commit on main (x.txt)", func(t *testing.T, r string) string {
		c := pushedClone(t, r, "web", nil)
		gg(t, c, "branch", "-q", "--unset-upstream", "main")
		wr(t, filepath.Join(c, "x.txt"), []byte("x\n"))
		gg(t, c, "add", "x.txt")
		gg(t, c, "commit", "-qm", "x")
		return c
	}},
	{"detached", "pushed clone; HEAD detached; one commit on it (d.txt)", func(t *testing.T, r string) string {
		c := pushedClone(t, r, "web", nil)
		gg(t, c, "checkout", "-q", "--detach")
		wr(t, filepath.Join(c, "d.txt"), []byte("d\n"))
		gg(t, c, "add", "d.txt")
		gg(t, c, "commit", "-qm", "on a detached head")
		return c
	}},
	{"stash", "pushed clone (README.md, pic.bin binary); stash@{1}: README.md and pic.bin changed, untracked.txt (with -u, " +
		"message 'wip one'); stash@{0}: README.md changed ('wip two')", func(t *testing.T, r string) string {
		c := pushedClone(t, r, "web", map[string][]byte{"README.md": []byte("hello\n"), "pic.bin": rep("\x00\x01", 5)})
		wr(t, filepath.Join(c, "README.md"), []byte("stashed change\n"))
		wr(t, filepath.Join(c, "pic.bin"), rep("\x00\x02", 5))
		wr(t, filepath.Join(c, "untracked.txt"), []byte("u\n"))
		gg(t, c, "stash", "push", "-q", "-u", "-m", "wip one")
		wr(t, filepath.Join(c, "README.md"), []byte("second stash\n"))
		gg(t, c, "stash", "push", "-q", "-m", "wip two")
		return c
	}},
	{"no-commits", "git init, no commits; untracked first.txt", func(t *testing.T, r string) string {
		c := filepath.Join(r, "home", "projects", "web")
		os.MkdirAll(c, 0o755)
		gg(t, c, "init", "-q", "-b", "main")
		wr(t, filepath.Join(c, "first.txt"), []byte("1\n2\n"))
		return c
	}},
	{"no-commits-staged", "git init, no commits; first.txt staged", func(t *testing.T, r string) string {
		c := filepath.Join(r, "home", "projects", "web")
		os.MkdirAll(c, 0o755)
		gg(t, c, "init", "-q", "-b", "main")
		wr(t, filepath.Join(c, "first.txt"), []byte("1\n2\n"))
		gg(t, c, "add", "first.txt")
		return c
	}},
	{"not-git", "a folder with a file, no .git", func(t *testing.T, r string) string {
		c := filepath.Join(r, "home", "projects", "web")
		wr(t, filepath.Join(c, "file"), []byte("x"))
		return c
	}},
	{"missing", "no folder", func(t *testing.T, r string) string { return filepath.Join(r, "home", "projects", "web") }},
	{"kinds", "pushed clone (a.txt, b.bin binary, c.txt); then one commit 'kinds': a.txt deleted, b.bin changed, c.txt " +
		"changed and made executable, d.bin added (binary)", func(t *testing.T, r string) string {
		c := pushedClone(t, r, "web", map[string][]byte{"a.txt": []byte("a\n"), "b.bin": rep("\x00", 8), "c.txt": []byte("c\n")})
		os.Remove(filepath.Join(c, "a.txt"))
		wr(t, filepath.Join(c, "b.bin"), rep("\x00\x01", 8))
		wr(t, filepath.Join(c, "c.txt"), []byte("c\nc2\n"))
		os.Chmod(filepath.Join(c, "c.txt"), 0o755)
		wr(t, filepath.Join(c, "d.bin"), []byte("\x00\x03"))
		gg(t, c, "add", "-A")
		gg(t, c, "commit", "-qm", "kinds")
		return c
	}},
}

// ---------------------------------------------------------------- teardown's fakes

type goldenCmd struct {
	Args            []string `json:"args"`
	Cwd             *string  `json:"cwd"`
	Timeout         int      `json:"timeout"`
	ComposeFile     string   `json:"COMPOSE_FILE,omitempty"`
	ComposeProfiles string   `json:"COMPOSE_PROFILES,omitempty"`
}

var tdState = map[string]string{".config/tinyguy/serve/web/ports": "7000\n", ".config/tinyguy/rc/web": "",
	".config/systemd/user/default.target.wants/tinyguy-serve@web.service": "", "projects/.cloning-web.log": "log\n"}

func with(m map[string]string, kv ...string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

func cleanCopy(t *testing.T, root, home string) {
	origin := filepath.Join(root, "o.git")
	gg(t, root, "init", "-q", "--bare", "-b", "main", origin)
	c := filepath.Join(home, "projects", "web")
	gg(t, root, "clone", "-q", origin, c)
	gg(t, c, "checkout", "-q", "-b", "main")
	wr(t, filepath.Join(c, "README.md"), []byte("x\n"))
	gg(t, c, "add", "-A")
	gg(t, c, "commit", "-qm", "c")
	gg(t, c, "push", "-q", "-u", "origin", "main")
}

func dirtyCopy(t *testing.T, root, home string) {
	cleanCopy(t, root, home)
	wr(t, filepath.Join(home, "projects", "web", "new.txt"), []byte("work\n"))
}

// teardownHomes: how each teardown case's home was built (record.py's teardown_case calls).
var teardownHomes = map[string]struct {
	build  func(t *testing.T, root, home string)
	files  map[string]string
	docker bool
}{
	"teardown/clean-no-docker":             {cleanCopy, tdState, false},
	"teardown/dirty-blocked":               {dirtyCopy, tdState, false},
	"teardown/dirty-no-recheck":            {dirtyCopy, tdState, false},
	"teardown/folder-gone-no-docker":       {nil, tdState, false},
	"teardown/nothing-at-all":              {nil, nil, false},
	"teardown/docker-not-answering":        {nil, with(tdState, ".local/share/docker/x", ""), true},
	"teardown/docker-never-set-up":         {nil, tdState, true},
	"teardown/docker-yes-folder-gone":      {nil, tdState, true},
	"teardown/docker-yes-kept-project":     {nil, with(tdState, ".config/tinyguy/serve/web/compose.project", "shared-proj\n"), true},
	"teardown/docker-yes-bad-kept-project": {nil, map[string]string{".config/tinyguy/serve/web/compose.project": "Bad Name!\n"}, true},
	"teardown/docker-leftovers":            {nil, tdState, true},
	"u_teardown/u-clean":                   {cleanCopy, tdState, false},
}

// fakeTeardown stands in for run (each command recorded, answered by its first two words)
// and for which("docker"); serve's started_here answers nothing.
func fakeTeardown(t *testing.T, root, home string, docker bool, answers map[string][3]any) *[]goldenCmd {
	cmds := &[]goldenCmd{}
	oldRun, oldWhich, oldServe := run, which, Serve
	t.Cleanup(func() { run, which, Serve = oldRun, oldWhich, oldServe })
	run = func(args []string, env map[string]string, cwd string, timeout time.Duration) result {
		c := goldenCmd{Args: append([]string{}, args...), Timeout: int(timeout / time.Second),
			ComposeFile: env["COMPOSE_FILE"], ComposeProfiles: env["COMPOSE_PROFILES"]}
		if cwd != "" {
			c.Cwd = &cwd
		}
		*cmds = append(*cmds, c)
		key := strings.Join(args[:min(2, len(args))], " ")
		if a, ok := answers[key]; ok {
			code, _ := strconv.Atoi(fmt.Sprint(a[0]))
			return result{code, fmt.Sprint(a[1]), fmt.Sprint(a[2])}
		}
		return result{}
	}
	which = func(name, path string) (string, error) {
		if name == "docker" {
			if docker {
				return "/usr/bin/docker", nil
			}
			return "", exec.ErrNotFound
		}
		return lookPath(name, path)
	}
	Serve.StartedHere = func(string, string, map[string]string) map[string]bool { return map[string]bool{} }
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "run"))
	t.Setenv("HOME", home)
	os.Unsetenv("COMPOSE_FILE")
	os.Unsetenv("COMPOSE_PROFILES")
	return cmds
}

// homeAfter is every path under home, sorted (Python's sorted(home.rglob("*"))).
func homeAfter(home string) []string {
	out := []string{}
	filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == home {
			return nil
		}
		rel, _ := filepath.Rel(home, p)
		out = append(out, rel)
		return nil
	})
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------- the cases

// pyInt is Python's int() of a recorded argument (a number, or a string of digits).
func pyInt(t *testing.T, v any) int64 {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		f, _ := x.Float64()
		return int64(f)
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	t.Fatalf("not a number: %v", v)
	return 0
}

func settingsArg(t *testing.T, c goldentest.Case, i int) Settings {
	var s Settings
	c.Arg(t, i, &s)
	return s
}

var repeatArg = regexp.MustCompile(`^'(.)' \* (\d+)$`)

func TestGolden(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	gold := goldentest.LoadGolden(t, "upgrade-reboot-cleanup/cleanup.json")
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t",
		"GIT_COMMITTER_EMAIL": "t@example.com", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null",
		"GIT_AUTHOR_DATE": "2026-01-02T03:04:05Z", "GIT_COMMITTER_DATE": "2026-01-02T03:04:05Z"} {
		t.Setenv(k, v)
	}
	oldLocal := time.Local
	time.Local = time.UTC // the recorder ran with TZ=UTC
	t.Cleanup(func() { time.Local = oldLocal })

	built := map[string][2]string{} // scenario description: its root and copy (built once)
	scenario := func(t *testing.T, desc string) (string, string) {
		if rc, ok := built[desc]; ok {
			return rc[0], rc[1]
		}
		for _, s := range scenarios {
			if s.desc == desc {
				root, err := filepath.EvalSymlinks(os.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				root, err = os.MkdirTemp(root, "golden-cl-"+s.name+"-")
				if err != nil {
					t.Fatal(err)
				}
				// built once for every case of the scenario: removed when the whole test ends
				cleanupDirs = append(cleanupDirs, root)
				c := s.build(t, root)
				built[desc] = [2]string{root, c}
				return root, c
			}
		}
		t.Fatalf("no scenario %q", desc)
		return "", ""
	}
	t.Cleanup(func() {
		for _, d := range cleanupDirs {
			os.RemoveAll(d)
		}
		cleanupDirs = nil
	})

	var freshRoot, mainRoot string
	for _, c := range gold.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var setup map[string]any
			if s, ok := goldentest.Decode(c.Setup).(map[string]any); ok {
				setup = s
			}
			root := tmp(t)
			ph := goldentest.Placeholders{"<root>", root}
			if desc, ok := setup["copy"].(string); ok {
				r, _ := scenario(t, desc)
				root = r
				ph = goldentest.Placeholders{"<root>", root}
			}
			str := func(i int) string {
				var x string
				c.Arg(t, i, &x)
				if m := repeatArg.FindStringSubmatch(x); m != nil {
					n, _ := strconv.Atoi(m[2])
					return strings.Repeat(m[1], n)
				}
				return ph.Sub(x)
			}
			anyArg := func(i int) any {
				var x any
				c.Arg(t, i, &x)
				if s, ok := x.(string); ok {
					if m := repeatArg.FindStringSubmatch(s); m != nil {
						n, _ := strconv.Atoi(m[2])
						return strings.Repeat(m[1], n)
					}
					return ph.Sub(s)
				}
				return x
			}
			var got any
			var err error
			var after func() any
			fileAfter := func(f string, mode bool) func() any {
				return func() any {
					b, _ := os.ReadFile(f)
					a := map[string]any{"file": string(b)}
					if mode {
						st, _ := os.Stat(f)
						a["mode"] = fmt.Sprintf("0o%o", st.Mode().Perm())
					}
					return a
				}
			}
			fn := c.Fn
			switch {
			case strings.HasPrefix(c.Name, "u_blockers/name-") || strings.HasPrefix(c.Name, "u_details/name-") ||
				strings.HasPrefix(c.Name, "u_item_files/name-"):
				ph = goldentest.Placeholders{"<home>", root}
			}
			switch fn {
			case "read_settings", "read_last":
				f := str(0)
				key := "cleanup.json"
				if fn == "read_last" {
					key = "cleanup-last.json"
				}
				if text, ok := setup[key].(string); ok {
					wr(t, f, []byte(text))
				}
				if fn == "read_settings" {
					got = ReadSettings(f)
				} else {
					got = ReadLast(f)
				}
			case "write_settings":
				f := str(1)
				err = WriteSettings(settingsArg(t, c, 0), f)
				after = fileAfter(f, true)
			case "fresh_install":
				if freshRoot == "" { // both cases share the file: the second finds the first's
					freshRoot = keptDir(t)
				}
				f := strings.ReplaceAll(str(0), root, freshRoot)
				old := Now
				Now = func() int64 { return goldenNow }
				defer func() { Now = old }()
				got, err = FreshInstall(f)
				after = fileAfter(f, false)
			case "delete_on":
				got = DeleteOn(pyInt(t, anyArg(0)), settingsArg(t, c, 1))
			case "day":
				got = Day(pyInt(t, anyArg(0)))
			case "write_last":
				var rep any
				c.Arg(t, 0, &rep)
				f := str(1)
				err = WriteLast(rep, f)
				after = fileAfter(f, true)
			case "summary":
				var rep map[string]any
				c.Arg(t, 0, &rep)
				got = Summary(rep)
			case "session_name":
				got = config.TmuxSession(str(0))
			case "blockers":
				got, err = BlockersOf(str(0))
			case "details":
				got, err = DetailsOf(str(0))
			case "item_files":
				got, err = ItemFilesOf(str(0), str(1), str(2))
			case "file_diff":
				got, err = FileDiff(str(0), str(1), str(2), str(3))
			case "u_blockers":
				got, err = UBlockers(str(0), str(1))
			case "u_details":
				got, err = UDetails(str(0), str(1))
			case "u_item_files":
				got, err = UItemFiles(str(0), str(1), str(2), str(3))
			case "u_file_diff":
				got, err = UFileDiff(str(0), str(1), str(2), str(3), anyArg(4))
			case "u_leftover_names":
				home := str(0)
				if strings.HasSuffix(c.Name, "/mixed") {
					sd := filepath.Join(home, ".config", "tinyguy", "serve")
					for _, n := range []string{"web", "api.v2", "-bad", strings.Repeat("x", 70)} {
						os.MkdirAll(filepath.Join(sd, n), 0o755)
					}
					wr(t, filepath.Join(sd, "afile"), nil)
					os.Symlink(filepath.Join(sd, "web"), filepath.Join(sd, "linked"))
					wants := filepath.Join(home, ".config", "systemd", "user", "default.target.wants")
					for _, f := range []string{"tinyguy-serve@web.service", "tinyguy-rc@web.service", "tinyguy-rc@gone.service",
						"tinyguy-serve@.service", "other.service", "tinyguy-serve@a b.service"} {
						wr(t, filepath.Join(wants, f), nil)
					}
				}
				r := ULeftoverNames(home)
				for _, w := range r["names"] {
					sort.Strings(w) // the recorder sorted each list: Python's order is the directory listing's
				}
				got = r
			case "u_present":
				home := str(0)
				pj := filepath.Join(home, "projects")
				os.MkdirAll(filepath.Join(pj, "here"), 0o755)
				os.MkdirAll(filepath.Join(pj, ".cloning-coming"), 0o755)
				os.Symlink(filepath.Join(pj, "here"), filepath.Join(pj, "link"))
				os.Symlink(filepath.Join(pj, "nowhere"), filepath.Join(pj, "dangling"))
				var names []string
				c.Arg(t, 1, &names)
				got = UPresent(home, names)
			case "teardown", "u_teardown":
				if c.Name == "u_teardown/bad-name" {
					got, err = UTeardown(str(0), str(1), []any{}, true)
					break
				}
				spec, ok := teardownHomes[c.Name]
				if !ok {
					t.Fatalf("no home for %s", c.Name)
				}
				home := filepath.Join(root, "home")
				os.MkdirAll(filepath.Join(home, "projects"), 0o755)
				if spec.build != nil {
					spec.build(t, root, home)
				}
				for rel, text := range spec.files {
					wr(t, filepath.Join(home, rel), []byte(text))
				}
				answers := map[string][3]any{}
				if a, ok := setup["run_answers"].(map[string]any); ok {
					for k, v := range a {
						l := v.([]any)
						answers[k] = [3]any{l[0], l[1], l[2]}
					}
				}
				cmds := fakeTeardown(t, root, home, spec.docker, answers)
				var others []any
				c.Arg(t, 2, &others)
				var recheck bool
				c.Arg(t, 3, &recheck)
				if fn == "u_teardown" {
					got, err = UTeardown(home, str(1), others, recheck)
				} else {
					names := []string{}
					for _, o := range others {
						names = append(names, fmt.Sprint(o))
					}
					got, err = Teardown(home, str(1), names, recheck)
				}
				after = func() any { return map[string]any{"commands": *cmds, "home_after": homeAfter(home)} }
			case "main":
				if mainRoot == "" { // the main cases follow one another on one machine
					mainRoot = keptDir(t)
				}
				oldS, oldL, oldReq, oldNow := SettingsFile, LastFile, Request, Now
				defer func() { SettingsFile, LastFile, Request, Now = oldS, oldL, oldReq, oldNow }()
				SettingsFile, LastFile = filepath.Join(mainRoot, "cleanup.json"), filepath.Join(mainRoot, "last.json")
				Now = func() int64 { return goldenNow }
				if c.Name == "main/status-on" {
					wr(t, LastFile, []byte(`{"removed": ["web"]}`))
				}
				if pr, ok := setup["provision.request"]; ok {
					Request = func(payload any, sock string, timeout time.Duration) (helperclient.Answer, error) {
						if m, ok := pr.(map[string]any); ok {
							if r, ok := m["raises"].(map[string]any); ok {
								return nil, errors.New(fmt.Sprint(r["message"]))
							}
							return m, nil
						}
						return nil, errors.New("no answer")
					}
				}
				var args []string
				c.Arg(t, 0, &args)
				var out, errb strings.Builder
				code := Main(args, &out, &errb)
				ret := any(code)
				if c.Name == "main/bad-choice" {
					ret = map[string]any{"SystemExit": code}
				}
				// Python's argparse prog is tinyguy-cleanup; the Go command is `tinyguy cleanup`.
				stderr := strings.ReplaceAll(errb.String(), "tinyguy cleanup", "tinyguy-cleanup")
				got = map[string]any{"return": ret, "stdout": out.String(), "stderr": stderr}
			default:
				t.Skipf("no Go mapping for %s", fn)
			}
			goldentest.Compare(t, c, ph, got, err)
			if raw, ok := c.Extra["after"]; ok && after != nil {
				goldentest.SameJSON(t, "after", goldentest.Decode(raw), goldentest.Normalize(after(), ph))
			}
		})
	}
}

var cleanupDirs []string

// keptDir is a folder kept from one case to the next (removed when TestGolden ends).
func keptDir(t *testing.T) string {
	d, err := filepath.EvalSymlinks(os.TempDir())
	if err == nil {
		d, err = os.MkdirTemp(d, "golden-cl-")
	}
	if err != nil {
		t.Fatal(err)
	}
	cleanupDirs = append(cleanupDirs, d)
	return d
}
