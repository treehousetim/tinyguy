package migrations

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/agentjob"
	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pluginjob"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/upgrade"
)

// The replay tests run each migration the way the upgrader does: a new process of "the
// checkout's program" (upgrade.Binary), `migrate run NNNN`. Here that program is this test
// binary: TestMain answers `migrate ...` as `tinyguy migrate ...` would.
func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && os.Args[1] == "migrate" {
		pwd.PasswdFile = os.Getenv("TINYGUY_TEST_PASSWD")
		pwd.GroupFile = os.Getenv("TINYGUY_TEST_GROUP")
		LegacyBin = os.Getenv("TINYGUY_TEST_LEGACY_BIN")
		os.Exit(Main(os.Args[2:], os.Stdout, os.Stderr))
	}
	done := testenv.Isolate()
	root := testenv.Root
	set := func(env string, p *string, path string) {
		*p = path
		os.Setenv(env, path)
	}
	set("TINYGUY_MIGRATIONS_DONE", &upgrade.DonePath, filepath.Join(root, "migrations.done"))
	set("TINYGUY_AGENTS_PENDING", &agentjob.Pending, filepath.Join(root, "agents-apply.pending"))
	set("TINYGUY_AGENTS_APPLY_STATE", &agentjob.State, filepath.Join(root, "agents-apply.json"))
	set("TINYGUY_PLUGINS_STATE", &plugins.State, filepath.Join(root, "plugins.json"))
	set("TINYGUY_PLUGINS_INDEX", &plugins.Index, filepath.Join(root, "plugins-index.json"))
	set("TINYGUY_PLUGINS_DIR", &plugins.Root, filepath.Join(root, "plugins"))
	set("TINYGUY_PLUGINS_CACHE", &plugins.Cache, filepath.Join(root, "plugin-sources"))
	set("TINYGUY_PLUGINS_BIN", &plugins.Bin, filepath.Join(root, "plugins-bin"))
	set("TINYGUY_PLUGINS_JOB", &pluginjob.Job, filepath.Join(root, "plugins-job.json"))
	set("TINYGUY_NPM_PREFIX", &agents.NPMPrefix, filepath.Join(root, "npm"))
	// No accounts: everyone on the user list, and the machine account, is skipped as a
	// person without an account is (people's home folders need their accounts, as root).
	set("TINYGUY_TEST_PASSWD", &pwd.PasswdFile, filepath.Join(root, "passwd"))
	set("TINYGUY_TEST_GROUP", &pwd.GroupFile, filepath.Join(root, "group"))
	set("TINYGUY_TEST_LEGACY_BIN", &LegacyBin, filepath.Join(root, "legacy-bin"))
	for _, f := range []string{pwd.PasswdFile, pwd.GroupFile} {
		os.WriteFile(f, nil, 0o644)
	}
	for _, d := range []string{"projects.d", "groups.d", "projects", "npm", "plugins", "legacy-bin"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	if exe, err := os.Executable(); err == nil {
		upgrade.Binary = func() string { return exe }
	}
	code := m.Run()
	done()
	os.Exit(code)
}

// ---------------------------------------------------------------- the registry and the shims

func stems() []string {
	var out []string
	for _, f := range upgrade.MigrationFiles(filepath.Join(config.RepoRoot, "migrations")) {
		out = append(out, strings.TrimSuffix(filepath.Base(f), ".py"))
	}
	return out
}

func TestEveryShimHasItsMigration(t *testing.T) {
	var reg []string
	for _, m := range All() {
		reg = append(reg, m.Stem())
	}
	if got := stems(); strings.Join(got, " ") != strings.Join(reg, " ") {
		t.Fatalf("migrations/*.py %v, registered %v", got, reg)
	}
	for _, s := range stems() {
		b, err := os.ReadFile(filepath.Join(config.RepoRoot, "migrations", s+".py"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `program.run("`+s[:4]+`", ctx)`) {
			t.Errorf("%s.py doesn't run migration %s", s, s[:4])
		}
	}
}

func TestCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if rc := Main([]string{"list"}, &out, &errb); rc != 0 || out.String() != strings.Join(stems(), "\n")+"\n" {
		t.Fatalf("list: %d %q", rc, out.String())
	}
	out.Reset()
	if rc := Main([]string{"run", "9999"}, &out, &errb); rc != 1 || errb.String() != "no migration 9999 in this program\n" {
		t.Fatalf("unknown: %d %q", rc, errb.String())
	}
	errb.Reset()
	if rc := Main(nil, &out, &errb); rc != 2 || !strings.HasPrefix(errb.String(), "usage: ") {
		t.Fatalf("usage: %d %q", rc, errb.String())
	}
	registry["9998"] = Migration{ID: "9998", Name: "test", Run: func(ctx Ctx) (string, error) {
		ctx.Log("  a line")
		if ctx.Repo == "" {
			return "", os.ErrInvalid
		}
		return "did it", nil
	}}
	defer delete(registry, "9998")
	errb.Reset()
	t.Setenv("TINYGUY_REPO", "/srv/checkout")
	if rc := Main([]string{"run", "9998-test"}, &out, &errb); rc != 0 || out.String() != "did it\n" || errb.String() != "  a line\n" {
		t.Fatalf("run: %d %q %q", rc, out.String(), errb.String())
	}
	if _, ok := Lookup("9998-other"); ok {
		t.Fatal("a stem with another name")
	}
}
