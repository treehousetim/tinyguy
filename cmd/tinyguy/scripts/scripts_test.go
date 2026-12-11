package scripts

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/remotecontrol"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	code := m.Run()
	done()
	os.Exit(code)
}

// repo is this checkout (the scripts and units the tests read).
func repo(t *testing.T) string {
	t.Helper()
	d, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "go.mod")); err != nil {
		t.Fatal(err)
	}
	return d
}

func read(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repo(t), rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ------------------------------------------------------------------ the hidden commands

func machineConfig(t *testing.T, text string) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(f, []byte(`domain = "example.com"`+"\n"+text), 0o644); err != nil {
		t.Fatal(err)
	}
	old := loadConfig
	loadConfig = func() (*config.Config, error) { return config.LoadWith(config.LoadOptions{Path: f}) }
	t.Cleanup(func() { loadConfig = old })
}

func myList(t *testing.T, l lists.PersonalList, err error) {
	t.Helper()
	old := loadMine
	loadMine = func() (lists.PersonalList, error) { return l, err }
	t.Cleanup(func() { loadMine = old })
}

func run(f func([]string, *bytes.Buffer, *bytes.Buffer) int, args ...string) (int, string) {
	var out, errb bytes.Buffer
	code := f(args, &out, &errb)
	return code, out.String()
}

func term(args []string, o, e *bytes.Buffer) int  { return termSession(args, o, e) }
func agent(args []string, o, e *bytes.Buffer) int { return agentOn(args, o, e) }

func TestTermSession(t *testing.T) {
	machineConfig(t, "[agents]\ncodex = true\n")
	web := config.Project{Name: "web.v2", Repo: "O/web", Label: "Web"}
	api := config.Project{Name: "api", Repo: "O/api"}
	ui := config.Project{Name: "ui", Repo: "O/ui"}
	team := config.Workspace{Name: "team", Members: []config.Project{api, ui}}
	myList(t, lists.PersonalList{Unix: "pat", Copies: []config.Project{web, api, ui}, Groups: []config.Workspace{team}}, nil)

	for _, c := range []struct {
		args []string
		code int
		out  string
	}{
		{[]string{"web.v2", "claude"}, 0, "web.v2 claude-web_v2 project\n"},
		{[]string{"team", "codex"}, 0, "team claude-team workspace\n"},
		{[]string{"ui", "claude"}, 0, "team claude-team workspace\n"}, // a member's name opens its group
		{[]string{"nope", "claude"}, 3, ""},
		{[]string{"web.v2", "grok"}, 4, ""},       // turned off
		{[]string{"web.v2", "notanagent"}, 4, ""}, // not an agent
	} {
		code, out := run(term, c.args...)
		if code != c.code || out != c.out {
			t.Errorf("%v: %d %q, want %d %q", c.args, code, out, c.code, c.out)
		}
	}
	if code, _ := run(term, "web"); code != 2 {
		t.Errorf("one argument: %d", code)
	}
}

func TestTermSessionListOrConfigFails(t *testing.T) {
	machineConfig(t, "")
	myList(t, lists.PersonalList{}, &lists.Error{Msg: "lists/pat.json: bad"})
	if code, _ := run(term, "web", "claude"); code != 3 {
		t.Errorf("a list that doesn't load: %d, want 3", code)
	}
	myList(t, lists.PersonalList{}, errors.New("something else"))
	if code, _ := run(term, "web", "claude"); code != 1 {
		t.Errorf("another failure: %d, want 1", code)
	}
	old := loadConfig
	loadConfig = func() (*config.Config, error) { return nil, errors.New("no config") }
	defer func() { loadConfig = old }()
	if code, _ := run(term, "web", "claude"); code != 1 {
		t.Errorf("a config that doesn't load: %d, want 1", code)
	}
}

func TestAgentOn(t *testing.T) {
	machineConfig(t, "")
	if code, _ := run(agent, "claude"); code != 0 {
		t.Errorf("claude is on unless claude = false: %d", code)
	}
	if code, _ := run(agent, "codex"); code != 1 {
		t.Errorf("codex off by default: %d", code)
	}
	machineConfig(t, "[agents]\nclaude = false\ncodex = true\n")
	if code, _ := run(agent, "claude"); code != 1 {
		t.Errorf("claude = false: %d", code)
	}
	if code, _ := run(agent, "codex"); code != 0 {
		t.Errorf("codex = true: %d", code)
	}
	old := loadConfig
	loadConfig = func() (*config.Config, error) { return nil, errors.New("no config") }
	defer func() { loadConfig = old }()
	if code, _ := run(agent, "claude"); code != 2 {
		t.Errorf("a config that doesn't load: %d, want 2 (base.sh counts it as on)", code)
	}
}

// ------------------------------------------------------------------ the terminals

func TestEveryAttachSetsMouseAndHistory(t *testing.T) {
	src := read(t, "bin/claude-term")
	for _, want := range []string{"set-option -g mouse on", "history-limit 50000"} {
		if !strings.Contains(src, want) {
			t.Errorf("claude-term doesn't set %q", want)
		}
	}
	lines := strings.Split(src, "\n")
	attaches := 0
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "exec tmux attach-session") && !strings.Contains(l, "read-only") {
			attaches++
			if !strings.Contains(lines[i-1], "tg_tmux_settings") {
				t.Errorf("no settings before: %s", l)
			}
		}
	}
	if attaches < 4 {
		t.Errorf("%d attaches, want at least 4", attaches)
	}
	if strings.Contains(src, "new-session -A") {
		t.Error("new-session -A")
	}
}

func TestOptionDragSelects(t *testing.T) {
	for _, f := range []string{"tinyguy-term.service", "tinyguy-term@.service"} {
		if !strings.Contains(read(t, "systemd/"+f), "macOptionClickForcesSelection=true") {
			t.Errorf("%s: no macOptionClickForcesSelection", f)
		}
	}
}

func TestClaudeShellAppendsThePrompt(t *testing.T) {
	text := read(t, "bin/claude-shell")
	for _, want := range []string{
		`"$here/bin/tinyguy" serve prompt "$name"`,
		`sp=(--append-system-prompt "$prompt")`,
		`claude --continue "${rc[@]}" "${sp[@]}"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("claude-shell lacks %s", want)
		}
	}
}

func bashPath(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	return p
}

// bin/claude-shell's rc_args makes the name internal/remotecontrol makes.
func TestClaudeShellMakesTheSameName(t *testing.T) {
	bash := bashPath(t)
	text := read(t, "bin/claude-shell")
	fn := regexp.MustCompile(`(?ms)^rc_args\(\) \{\n.*?^\}\n`).FindString(text)
	if fn == "" {
		t.Fatal("no rc_args in claude-shell")
	}
	idOut, err := exec.Command("id", "-un").Output()
	if err != nil {
		t.Skip("no id")
	}
	account := strings.TrimSpace(string(idOut))
	home := t.TempDir()
	rc := filepath.Join(home, ".config", "tinyguy", "rc")
	if err := os.MkdirAll(rc, 0o755); err != nil {
		t.Fatal(err)
	}
	sh := func(name, script string) string {
		cmd := exec.Command(bash, "-c", fn+script)
		cmd.Env = []string{"HOME=" + home, "name=" + name, "PATH=/usr/bin:/bin"}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return string(out)
	}
	for _, name := range []string{"shop", "web.v2", strings.Repeat("n", 80)} {
		if err := os.WriteFile(filepath.Join(rc, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		got := strings.Split(strings.TrimSuffix(sh(name, `rc_args | tr "\0" "\n"`), "\n"), "\n")
		want := []string{"--remote-control", remotecontrol.SessionName(account, name)}
		if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if out := sh("off", "rc_args"); out != "" {
		t.Errorf("no mark: %q, want no option", out)
	}
}

func TestCredentialHelper(t *testing.T) {
	bashPath(t)
	home := t.TempDir()
	f := filepath.Join(home, ".config/tinyguy/github/repo/me__x.token")
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte("tok123"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := filepath.Join(repo(t), "bin", "git-credential-tinyguy")
	get := func(in string) string {
		cmd := exec.Command(h, "get")
		cmd.Stdin = strings.NewReader(in)
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if got := get("protocol=https\nhost=github.com\npath=me/x.git\n\n"); got != "username=x-access-token\npassword=tok123\n" {
		t.Errorf("covered: %q", got)
	}
	if got := get("protocol=https\nhost=github.com\npath=me/other.git\n\n"); got != "" { // falls through to gh
		t.Errorf("other repository: %q", got)
	}
	if got := get("protocol=https\nhost=gitlab.com\npath=me/x.git\n\n"); got != "" {
		t.Errorf("other host: %q", got)
	}
}

// ------------------------------------------------------------------ install.sh and the units

// install.sh's last step renames [agents]: after the health checks, only when none failed,
// as root (sudo).
func TestInstallShRunsMigrateAgentsLast(t *testing.T) {
	text := read(t, "install.sh")
	at := strings.Index(text, `"$TG" config migrate-agents 2>&1`)
	if at < 0 {
		t.Fatal("install.sh doesn't run tinyguy config migrate-agents")
	}
	if health := strings.Index(text, `step "Health"`); at < health {
		t.Error("migrate-agents runs before the health checks")
	}
	if end := strings.Index(text, "Dashboard:%s"); at > end {
		t.Error("migrate-agents runs after the last line")
	}
	start := strings.LastIndex(text[:at], "if [ -f /etc/tinyguy/config.toml ]; then")
	if !strings.Contains(text[start:at], "elif [ $fails = 0 ]; then") {
		t.Error("migrate-agents isn't kept for a run without failures")
	}
	if !strings.Contains(text[at-200:at], "sudo env") {
		t.Error("migrate-agents doesn't run as root")
	}
}

// Every command the scripts and units run is the checkout's program; nothing loads the
// Python modules (the plugin API stays Python, for plugins' programs only).
func TestNothingRunsThePythonModules(t *testing.T) {
	files := []string{"install.sh", "bin/dev", "bin/claude-term", "bin/claude-shell", "bin/copy-shell", "bin/agent-window",
		"bin/git-credential-tinyguy", "setup/base.sh", "setup/install-tinyguy.sh", "setup/build-tinyguy.sh",
		"tests/container/run.sh", "tests/container/ssh.sh", "tests/container/plugins.sh"}
	units, _ := filepath.Glob(filepath.Join(repo(t), "systemd", "*.service"))
	user, _ := filepath.Glob(filepath.Join(repo(t), "systemd", "user", "*.service"))
	for _, u := range append(units, user...) {
		rel, _ := filepath.Rel(repo(t), u)
		files = append(files, rel)
	}
	bad := regexp.MustCompile(`PYTHONPATH|-m tinyguy\.|from tinyguy import|dashboard/server\.py`)
	for _, f := range files {
		for i, l := range strings.Split(read(t, f), "\n") {
			if bad.MatchString(l) {
				t.Errorf("%s:%d: %s", f, i+1, l)
			}
		}
	}
}

// The units run <checkout>/bin/tinyguy <command>: each command is one the program has.
func TestUnitsRunTheProgram(t *testing.T) {
	want := map[string][]string{
		"systemd/tinyguy-provision.service":      {"ExecStart=@REPO@/bin/tinyguy provision"},
		"systemd/tinyguy-dashboard.service":      {"ExecStart=@REPO@/bin/tinyguy dashboard"},
		"systemd/tinyguy-cleanup.service":        {"ExecStart=@REPO@/bin/tinyguy cleanup daily"},
		"systemd/tinyguy-github-recheck.service": {"ExecStart=@REPO@/bin/tinyguy provision github-recheck"},
		"systemd/tinyguy-upgrade.service":        {"ExecStart=@REPO@/bin/tinyguy upgrade auto"},
		"systemd/user/tinyguy-serve@.service": {"ExecStart=@REPO@/bin/tinyguy serve start %i",
			"ExecStop=@REPO@/bin/tinyguy serve stop %i"},
	}
	for f, lines := range want {
		text := read(t, f)
		for _, l := range lines {
			if !strings.Contains(text, "\n"+l+"\n") {
				t.Errorf("%s: no %q", f, l)
			}
		}
	}
	// The account helper needs CAP_SETUID to run commands as people: no NoNewPrivileges.
	if strings.Contains(read(t, "systemd/tinyguy-provision.service"), "\nNoNewPrivileges=") {
		t.Error("tinyguy-provision.service sets NoNewPrivileges")
	}
}

// bin/tinyguy is never committed; the build's temporary file neither.
func TestBinaryIgnored(t *testing.T) {
	text := read(t, ".gitignore")
	for _, l := range []string{"/bin/tinyguy", "/bin/.tinyguy.new"} {
		if !strings.Contains(text, "\n"+l+"\n") {
			t.Errorf(".gitignore lacks %s", l)
		}
	}
}

// cmd/tinyguy imports every package under internal/ (each registers its commands,
// operations and person-side functions in init), and this one.
func TestMainImportsEveryPackage(t *testing.T) {
	r := repo(t)
	main := read(t, "cmd/tinyguy/main.go")
	var missing []string
	err := filepath.WalkDir(filepath.Join(r, "internal"), func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		goFiles, _ := filepath.Glob(filepath.Join(p, "*.go"))
		prod := false
		for _, g := range goFiles {
			if !strings.HasSuffix(g, "_test.go") {
				prod = true
			}
		}
		rel, _ := filepath.Rel(r, p)
		// Test-only helper packages (testenv, cleanuptest, ...) aren't part of the program.
		if !prod || strings.HasSuffix(rel, "testenv") || strings.HasSuffix(rel, "test") {
			return nil
		}
		if !strings.Contains(main, `"github.com/treehousetim/tinyguy/`+filepath.ToSlash(rel)+`"`) {
			missing = append(missing, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(main, `"github.com/treehousetim/tinyguy/cmd/tinyguy/scripts"`) {
		missing = append(missing, "cmd/tinyguy/scripts")
	}
	if len(missing) > 0 {
		t.Errorf("cmd/tinyguy/main.go doesn't import: %s", strings.Join(missing, ", "))
	}
}

// The edge Caddyfile takes its certificate's DNS line from the file `dev sync` writes for
// this machine's [dns] provider (render's tls-dns.caddy), never a provider of its own
// (test_core's test_tls_snippet: the Caddyfile part).
func TestCaddyfileImportsTheDNSSnippet(t *testing.T) {
	text := read(t, "edge/Caddyfile")
	if strings.Contains(text, "dns digitalocean") {
		t.Error("edge/Caddyfile names a DNS provider itself")
	}
	if !strings.Contains(text, "\t\timport /etc/edge-gen/tls-dns.caddy\n") {
		t.Error("edge/Caddyfile doesn't import /etc/edge-gen/tls-dns.caddy")
	}
}

// setup/build-tinyguy.sh in a throwaway checkout (a one-file program, the same go line as
// go.mod): it builds bin/tinyguy, then finds it up to date for the same commit, rebuilds
// after a new commit, and with local changes says it would build again (--check) without
// building. It runs as the checkout's owner here, the way install.sh runs it.
func TestBuildScript(t *testing.T) {
	for _, tool := range []string{"bash", "git", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	goLine := regexp.MustCompile(`(?m)^go [0-9.]+$`).FindString(read(t, "go.mod"))
	d := t.TempDir()
	files := map[string]string{
		"go.mod":                 "module example.com/tg\n\n" + goLine + "\n",
		"cmd/tinyguy/main.go":    "package main\n\nfunc main() { println(\"hi\") }\n",
		".gitignore":             "/bin/tinyguy\n/bin/.tinyguy.new\n",
		"setup/build-tinyguy.sh": read(t, "setup/build-tinyguy.sh"),
		"bin/.keep":              "",
	}
	for rel, text := range files {
		p := filepath.Join(d, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", d, "-c", "user.name=t", "-c", "user.email=t@example.com",
			"-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "one")
	build := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("bash", append([]string{filepath.Join(d, "setup", "build-tinyguy.sh")}, args...)...)
		cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOFLAGS=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("build-tinyguy.sh %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	head := git("rev-parse", "HEAD")
	if out := build("--check"); out != "would build bin/tinyguy ("+head[:12]+")" {
		t.Errorf("--check before a build: %q", out)
	}
	if out := build(); !strings.HasPrefix(out, "built bin/tinyguy ("+head[:12]+"; Go ") {
		t.Errorf("first build: %q", out)
	}
	if fi, err := os.Stat(filepath.Join(d, "bin", "tinyguy")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("bin/tinyguy: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(d, "bin", ".tinyguy.new")); !os.IsNotExist(err) {
		t.Error("the build's temporary file is left")
	}
	want := "ok bin/tinyguy is built from " + head[:12]
	if out := build(); out != want {
		t.Errorf("second run: %q, want %q", out, want)
	}
	if out := build("--check"); out != want {
		t.Errorf("--check when up to date: %q", out)
	}
	// local changes: --check says so and builds nothing
	if err := os.WriteFile(filepath.Join(d, "cmd", "tinyguy", "main.go"),
		[]byte("package main\n\nfunc main() { println(\"bye\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := build("--check"); out != "would build bin/tinyguy again ("+head[:12]+", with local changes)" {
		t.Errorf("--check with local changes: %q", out)
	}
	// a new commit: built again
	git("commit", "-q", "-am", "two")
	head2 := git("rev-parse", "HEAD")
	if out := build(); !strings.HasPrefix(out, "built bin/tinyguy ("+head2[:12]+"; Go ") {
		t.Errorf("after a commit: %q", out)
	}
	if out := build(); out != "ok bin/tinyguy is built from "+head2[:12] {
		t.Errorf("after the rebuild: %q", out)
	}
	cmd := exec.Command("bash", filepath.Join(d, "setup", "build-tinyguy.sh"), "--nope")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "usage:") {
		t.Errorf("an unknown option: %v %q", err, out)
	}
}
