package copygit

// testdata/golden/agents/copygit.json: lib/tinyguy/copygit.py on real local repositories,
// each case's home built again here from its setup steps (the recorder's fresh()).

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/cleanup/cleanuptest"
	"github.com/treehousetim/tinyguy/internal/cleanup/goldentest"
)

// goldenGitEnv is the recorder's GIT_ENV: fixed names and dates, so the hashes are its.
var goldenGitEnv = map[string]string{"GIT_AUTHOR_NAME": "Pat", "GIT_AUTHOR_EMAIL": "pat@example.com",
	"GIT_COMMITTER_NAME": "Pat", "GIT_COMMITTER_EMAIL": "pat@example.com", "GIT_AUTHOR_DATE": "2026-01-01T00:00:00Z",
	"GIT_COMMITTER_DATE": "2026-01-01T00:00:00Z", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"}

type goldenSetup struct {
	Base  string            `json:"base"`
	Steps []json.RawMessage `json:"steps"`
	Extra string            `json:"extra"`
}

func g(t *testing.T, cwd string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = cwd
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// newHome is a temporary home, its links resolved; its placeholders.
func newHome(t *testing.T) (string, goldentest.Placeholders) {
	h, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return h, goldentest.Placeholders{"<home>", h}
}

// fresh is a home with ~/projects/app cloned from <home>/o.git (main, one commit "first",
// pushed), then the steps applied.
func fresh(t *testing.T, s goldenSetup) string {
	t.Helper()
	home, _ := newHome(t)
	if len(s.Steps) == 1 {
		var one []string
		json.Unmarshal(s.Steps[0], &one)
		if len(one) == 1 && one[0] == "git init -b main ~/projects/empty" {
			os.MkdirAll(filepath.Join(home, "projects"), 0o755)
			g(t, filepath.Join(home, "projects"), "init", "-q", "-b", "main", "empty")
			return home
		}
	}
	origin := filepath.Join(home, "o.git")
	g(t, home, "init", "-q", "--bare", "-b", "main", origin)
	os.MkdirAll(filepath.Join(home, "projects"), 0o755)
	app := filepath.Join(home, "projects", "app")
	g(t, home, "clone", "-q", origin, app)
	g(t, app, "checkout", "-q", "-B", "main")
	cleanuptest.Write(t, filepath.Join(app, "a"), "1\n")
	g(t, app, "add", "-A")
	g(t, app, "commit", "-qm", "first")
	g(t, app, "push", "-q", "-u", "origin", "main")
	for _, raw := range s.Steps {
		var st []string
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatal(err)
		}
		switch st[0] {
		case "write":
			cleanuptest.Write(t, filepath.Join(app, st[1]), st[2])
		case "rm":
			os.Remove(filepath.Join(app, st[1]))
		case "git":
			g(t, app, st[1:]...)
		case "git-home":
			g(t, home, st[1:]...)
		case "mkdir":
			os.MkdirAll(filepath.Join(home, st[1]), 0o755)
		default:
			t.Fatalf("unknown step %v", st)
		}
	}
	if strings.HasPrefix(s.Extra, "505 untracked files") {
		for i := 0; i < 505; i++ {
			cleanuptest.Write(t, filepath.Join(app, fmt.Sprintf("f%03d", i)), "x\n")
		}
	}
	return home
}

func TestGolden(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	gold := goldentest.LoadGolden(t, "agents/copygit.json")
	for k, v := range goldenGitEnv {
		t.Setenv(k, v)
	}
	for _, c := range gold.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var s goldenSetup
			if len(c.Setup) > 0 {
				json.Unmarshal(c.Setup, &s)
			}
			home := fresh(t, s)
			ph := goldentest.Placeholders{"<home>", home}
			str := func(i int) string {
				var x string
				c.Arg(t, i, &x)
				return ph.Sub(x)
			}
			anyArg := func(i int) any { var x any; c.Arg(t, i, &x); return x }
			var got any
			var err error
			switch c.Fn {
			case "const:FILES_LIMIT":
				got = FilesLimit
			case "const:BRANCH_RE":
				got = BranchRE.String()
			case "tinyguy.copygit._branch_name":
				got, err = branchName(str(0), anyArg(1))
			case "tinyguy.copygit.status":
				var st Status
				st, err = StatusOf(str(0))
				if err == nil && strings.Contains(c.Name, "summarized") {
					got = map[string]any{"branch": st.Branch, "detached": st.Detached, "upstream": st.Upstream,
						"ahead": st.Ahead, "behind": st.Behind, "changed": st.Changed, "truncated": st.Truncated,
						"unpushed": st.Unpushed, "stash": st.Stash,
						"files": map[string]any{"count": len(st.Files), "first": st.Files[0], "last": st.Files[len(st.Files)-1]}}
				} else {
					got = st
				}
			case "tinyguy.copygit.last_commit":
				got, err = LastCommit(str(0))
			case "tinyguy.copygit.u_status":
				got, err = UStatus(str(0), str(1))
			case "tinyguy.copygit.u_overview":
				var names []string
				c.Arg(t, 1, &names)
				h := str(0)
				if len(names) == 0 {
					h = "/nonexistent"
				}
				got, err = UOverview(h, names)
			case "tinyguy.copygit.u_branch_create":
				got, err = UBranchCreate(str(0), str(1), anyArg(2), anyArg(3))
			case "tinyguy.copygit.u_checkout":
				got, err = UCheckout(str(0), str(1), anyArg(2))
			case "tinyguy.copygit.u_pull":
				got, err = UPull(str(0), str(1), "")
			default:
				t.Skipf("no Go mapping for %s", c.Fn)
			}
			goldentest.Compare(t, c, ph, got, err)
			if raw, ok := c.Extra["branch_after"]; ok {
				b, _ := current(filepath.Join(home, "projects", "app"))
				goldentest.SameJSON(t, "branch_after", goldentest.Decode(raw), b)
			}
		})
	}
}
