package agents

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	NPMPrefix = filepath.Join(testenv.Root, "npm")
	VersionsPath = filepath.Join(testenv.Root, "agents-versions.json")
	GuidePath = filepath.Join(testenv.Root, "claude-code", "CLAUDE.md")
	code := m.Run()
	done()
	os.Exit(code)
}

const base = "domain = \"example.com\"\n\n[[project]]\nname = \"web\"\nrepo = \"acme/web\"\n\n" +
	"[[project]]\nname = \"api\"\nrepo = \"acme/api\"\n\n[[project]]\nname = \"docs\"\nrepo = \"acme/docs\"\n\n" +
	"[[workspace]]\nname = \"shop\"\nprojects = [\"api\", \"docs\"]\n"

func conf(t *testing.T, agents string) *config.Config {
	t.Helper()
	raw, err := config.LoadsTOML(base + agents)
	if err != nil {
		t.Fatal(err)
	}
	c, err := config.Parse(raw, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func ids(as []*Agent) []string {
	out := []string{}
	for _, a := range as {
		out = append(out, a.ID)
	}
	return out
}

func TestTurnedOn(t *testing.T) {
	if got := ids(TurnedOn(conf(t, "\n[agents]\nagy = true\ngrok = true\ncodex = true\n"))); !reflect.DeepEqual(got, []string{"claude", "codex", "grok", "agy"}) {
		t.Fatal(got)
	}
	if got := ids(TurnedOn(conf(t, "\n[agents]\ngemini = true\n"))); !reflect.DeepEqual(got, []string{"claude", "agy"}) {
		t.Fatal(got)
	}
	if got := TurnedOn(conf(t, "\n[agents]\nclaude = false\n")); len(got) != 0 {
		t.Fatal(got)
	}
}

// ------------------------------------------------------------------ the registry

func TestRegistry(t *testing.T) {
	if !reflect.DeepEqual(Order, []string{"claude", "codex", "grok", "agy"}) {
		t.Fatal(Order)
	}
	pin := regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	for _, a := range All() {
		if !IDRE.MatchString(a.ID) || a.Label == "" || len(a.Command) == 0 || a.Signin == "" || a.Needs == "" ||
			len(a.Creds) == 0 || a.Instructions == "" {
			t.Errorf("%s: incomplete", a.ID)
		}
		for _, x := range append([]string{a.ID, a.Package}, a.Command...) {
			if x == "gemini" {
				t.Errorf("%s: gemini", a.ID)
			}
		}
		if a.Install != "machine" && a.Install != "person" {
			t.Errorf("%s: install %s", a.ID, a.Install)
		}
		if a.Install == "machine" && (!pin.MatchString(a.Version) || !strings.HasPrefix(a.Package, "@")) {
			t.Errorf("%s: pinned to one release", a.ID)
		}
		if a.RemoteControl != (a.ID == "claude") || a.Untested != (a.ID == "codex") {
			t.Errorf("%s: flags", a.ID)
		}
	}
	g := Agents["grok"]
	if !pin.MatchString(g.Version) {
		t.Fatal(g.Version)
	}
	if s, _ := GrokInstallScript(g.Version); !strings.Contains(s, "bash -s "+g.Version) {
		t.Fatal(s)
	}
}

func TestAgy(t *testing.T) {
	a := Agents["agy"]
	if a.Label != "agy" || !reflect.DeepEqual(a.Command, []string{"agy"}) || a.Install != "person" || a.Package != "" ||
		a.Signin != "agy" || a.FullLabel != "agy (Antigravity CLI)" || a.Exact {
		t.Fatal(a)
	}
	for _, x := range All() {
		if x.ID != "agy" && !x.Exact {
			t.Error(x.ID)
		}
	}
	if !reflect.DeepEqual(a.EnvMap(), map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "true", "AGY_CLI_FORCE_FILE_TOKEN_STORAGE": "true"}) {
		t.Fatal(a.Env)
	}
	if !reflect.DeepEqual(a.Creds, []string{".gemini/antigravity-cli/antigravity-oauth-token"}) || a.Instructions != ".gemini/AGENTS.md" {
		t.Fatal(a)
	}
	if AgyInstallScript() != "curl -fsSL https://antigravity.google/cli/install.sh | bash" {
		t.Fatal(AgyInstallScript())
	}
	if _, ok := UpdateSettings["agy"]; !ok {
		t.Fatal("agy's update setting")
	}
	for _, s := range TOMLSettings {
		if s.ID == "agy" {
			t.Fatal("nothing written in a file for agy")
		}
	}
}

func TestAgyRemoveTakesOutOnlyTheInstallersLines(t *testing.T) {
	bash, err1 := exec.LookPath("bash")
	_, err2 := exec.LookPath("perl")
	if err1 != nil || err2 != nil {
		t.Skip("needs bash and perl")
	}
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".local", "bin"), 0o755)
	os.WriteFile(filepath.Join(home, ".local", "bin", "agy"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(home, ".local", "bin", "claude"), []byte("x"), 0o644)
	mine := "# mine\nexport PATH=\"$HOME/.local/bin:$PATH\"\n"
	added := "\n\n# Added by Antigravity CLI installer\nexport PATH=\"" + home + "/.local/bin:$PATH\"\n"
	os.WriteFile(filepath.Join(home, ".bashrc"), []byte(mine+added), 0o644)
	os.WriteFile(filepath.Join(home, ".profile"), []byte("# profile\n"), 0o644)
	cmd := exec.Command(bash, "-c", AgyRemove)
	cmd.Env = append(os.Environ(), "HOME="+home)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "agy")); err == nil {
		t.Fatal("agy left")
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "claude")); err != nil {
		t.Fatal("claude removed")
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".bashrc")); string(b) != mine {
		t.Fatalf("%q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".profile")); string(b) != "# profile\n" {
		t.Fatalf("%q", b)
	}
}

func TestNpmCommands(t *testing.T) {
	g := Agents["codex"]
	got, _ := NpmArgs(g, "install", "/usr/local", "")
	want := []string{"npm", "install", "--global", "--prefix", "/usr/local", "--no-fund", "--no-audit", "@openai/codex@" + g.Version}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if got, _ := NpmArgs(g, "remove", "/usr/local", ""); !reflect.DeepEqual(got[:2], []string{"npm", "uninstall"}) {
		t.Fatal(got)
	}
}

func plan(p []PlanStep) map[string]string {
	out := map[string]string{}
	for _, s := range p {
		out[s.Agent.ID] = s.Action
	}
	return out
}

func TestMachinePlan(t *testing.T) {
	prefix := t.TempDir()
	c := conf(t, "\n[agents]\ncodex = true\nagy = true\n")
	if got := plan(MachinePlan(c, prefix)); !reflect.DeepEqual(got, map[string]string{"codex": "install"}) {
		t.Fatal(got)
	}
	f := filepath.Join(prefix, "lib", "node_modules", Agents["codex"].Package, "package.json")
	os.MkdirAll(filepath.Dir(f), 0o755)
	os.WriteFile(f, []byte(`{"version": "`+Agents["codex"].Version+`"}`), 0o644)
	if got := plan(MachinePlan(c, prefix)); !reflect.DeepEqual(got, map[string]string{"codex": ""}) {
		t.Fatal(got)
	}
	if got := plan(MachinePlan(conf(t, ""), prefix)); !reflect.DeepEqual(got, map[string]string{"codex": "remove"}) {
		t.Fatal(got)
	}
}

func TestSigninShellIsFixedText(t *testing.T) {
	for _, a := range All() {
		sh := SigninShell(a)
		if !strings.Contains(sh, a.Signin) || !strings.HasSuffix(sh, "exec bash -l") {
			t.Error(a.ID, sh)
		}
	}
	if !strings.Contains(SigninShell(Agents["agy"]), "export AGY_CLI_DISABLE_AUTO_UPDATE=true; export AGY_CLI_FORCE_FILE_TOKEN_STORAGE=true;") {
		t.Fatal(SigninShell(Agents["agy"]))
	}
	want := `export PATH="$HOME/.grok/bin:$HOME/.local/bin:$PATH"; printf '\n  Signing in to Codex CLI. Open the link it prints and enter the code it shows.\n\n'; ` +
		`if ! command -v codex >/dev/null; then printf '  Codex CLI is being installed for you. Sign-in starts when it is ready.\n'; ` +
		`for i in $(seq 180); do sleep 5; command -v codex >/dev/null && break; done; fi; codex login --device-auth; ` +
		`printf '\n  When you are signed in, close this tab (or type exit).\n\n'; cd; exec bash -l`
	if got := SigninShell(Agents["codex"]); got != want {
		t.Fatalf("%s\n%s", got, want)
	}
}

func TestCLIRefusesAgentsTurnedOff(t *testing.T) {
	c := conf(t, "")
	LoadConfig = func() (*config.Config, error) { return c, nil }
	defer func() { LoadConfig = config.Load }()
	var out, errb bytes.Buffer
	for args, want := range map[string]int{"command agy": 4, "command gemini": 3, "command nope": 3, "command claude": 0} {
		if got := Main(strings.Fields(args), &out, &errb); got != want {
			t.Errorf("%s: %d", args, got)
		}
	}
	if !strings.Contains(out.String(), "Settings → Agents") || !strings.Contains(out.String(), "'gemini' isn't a coding agent") {
		t.Fatal(out.String())
	}
	out.Reset()
	if Main([]string{"command", "claude"}, &out, &errb) != 0 || out.String() != "claude\n" {
		t.Fatal(out.String())
	}
}

// ------------------------------------------------------------------ signed in

func TestSignedIn(t *testing.T) {
	home := t.TempDir()
	all := map[string]bool{"claude": false, "codex": false, "grok": false, "agy": false}
	if got := USignedIn(home, Order); !reflect.DeepEqual(got, all) {
		t.Fatal(got)
	}
	os.MkdirAll(filepath.Join(home, ".codex"), 0o755)
	os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte("{}"), 0o644)
	os.MkdirAll(filepath.Join(home, ".grok"), 0o755)
	os.WriteFile(filepath.Join(home, ".grok", "config.toml"), []byte("# api_key = \n[cli]\n"), 0o644)
	if got := USignedIn(home, Order); !reflect.DeepEqual(got, map[string]bool{"claude": false, "codex": true, "grok": false, "agy": false}) {
		t.Fatal(got)
	}
	os.WriteFile(filepath.Join(home, ".grok", "config.toml"), []byte("api_key = \"xai-1\"\n"), 0o644)
	if !USignedIn(home, []string{"grok"})["grok"] {
		t.Fatal("grok's key")
	}
	os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0o755)
	os.WriteFile(filepath.Join(home, ".gemini", "oauth_creds.json"), []byte("{}"), 0o644) // Gemini CLI's: not Antigravity's
	if USignedIn(home, []string{"agy"})["agy"] {
		t.Fatal("agy")
	}
	os.WriteFile(filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token"), []byte("x"), 0o644)
	if got := USignedIn(home, []string{"agy", "gemini"}); !reflect.DeepEqual(got, map[string]bool{"agy": true}) {
		t.Fatal(got)
	}
}

// ------------------------------------------------------------------ marked files

const mark = "tinyguy:example"

var wantFiles = map[string]string{".claude/commands/hello.md": "tinyguy:example\nhello\n", ".agents/skills/example/SKILL.md": "tinyguy:example\n"}

func keys(m map[string]string) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func syncMarked(t *testing.T, home string, want map[string]string) Changes {
	t.Helper()
	r, err := USyncMarked(home, want, keys(wantFiles), []string{mark}, []string{"example"})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func files(home string) []string {
	var out []string
	filepath.Walk(home, func(p string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			rel, _ := filepath.Rel(home, p)
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func sorted(xs ...[]string) []string {
	var out []string
	for _, x := range xs {
		out = append(out, x...)
	}
	sort.Strings(out)
	return out
}

func TestPluginPaths(t *testing.T) {
	for _, c := range [][4]string{{"claude", "skill", "x", ".claude/skills/x/SKILL.md"},
		{"agy", "skill", "x", ".gemini/config/skills/x/SKILL.md"},
		{"agy", "command", "tell", ".gemini/antigravity-cli/skills/tell/SKILL.md"},
		{"grok", "command", "ask", ".grok/skills/ask/SKILL.md"},
		{"codex", "skill", "x", ".agents/skills/x/SKILL.md"}} {
		if got := PluginFilePath(c[0], c[1], c[2]); got != c[3] {
			t.Error(c, got)
		}
	}
	if len(PluginFiles) != len(Order) {
		t.Fatal(PluginFiles)
	}
}

func TestMarkedWrittenAndRemovedLeavingOtherFiles(t *testing.T) {
	home := t.TempDir()
	mine := map[string]string{".claude/commands/deploy.md": "deploy", ".agents/skills/other/SKILL.md": "theirs"}
	for rel, text := range mine {
		os.MkdirAll(filepath.Dir(filepath.Join(home, rel)), 0o755)
		os.WriteFile(filepath.Join(home, rel), []byte(text), 0o644)
	}
	if got := syncMarked(t, home, wantFiles).Written; !reflect.DeepEqual(sorted(got), keys(wantFiles)) {
		t.Fatal(got)
	}
	if got := files(home); !reflect.DeepEqual(got, sorted(keys(mine), keys(wantFiles))) {
		t.Fatal(got)
	}
	if st, _ := os.Stat(filepath.Join(home, ".claude/commands/hello.md")); st.Mode().Perm() != 0o644 {
		t.Fatal(st.Mode())
	}
	if got := syncMarked(t, home, wantFiles); !reflect.DeepEqual(got, newChanges()) {
		t.Fatal(got)
	}
	if got := syncMarked(t, home, map[string]string{}).Removed; !reflect.DeepEqual(sorted(got), keys(wantFiles)) {
		t.Fatal(got)
	}
	if got := files(home); !reflect.DeepEqual(got, keys(mine)) {
		t.Fatal(got)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents/skills/example")); err == nil {
		t.Fatal("its own folder, left empty, stays")
	}
	if st, err := os.Stat(filepath.Join(home, ".agents/skills/other")); err != nil || !st.IsDir() {
		t.Fatal(err)
	}
}

func TestMarkedAPersonsOwnFileIsKept(t *testing.T) {
	home := t.TempDir()
	own := filepath.Join(home, ".claude/commands/hello.md")
	os.MkdirAll(filepath.Dir(own), 0o755)
	os.WriteFile(own, []byte("my own /hello\n"), 0o644)
	if got := syncMarked(t, home, wantFiles).Kept; !reflect.DeepEqual(got, []string{".claude/commands/hello.md"}) {
		t.Fatal(got)
	}
	syncMarked(t, home, map[string]string{})
	if b, _ := os.ReadFile(own); string(b) != "my own /hello\n" {
		t.Fatal(string(b))
	}
}

func TestMarkedALinkIsNotFollowed(t *testing.T) {
	home := t.TempDir()
	target := filepath.Join(home, "elsewhere.md")
	os.WriteFile(target, []byte(mark+"\n"), 0o644)
	link := filepath.Join(home, ".claude/commands/hello.md")
	os.MkdirAll(filepath.Dir(link), 0o755)
	os.Symlink(target, link)
	if got := syncMarked(t, home, wantFiles).Kept; !contains(got, ".claude/commands/hello.md") {
		t.Fatal(got)
	}
	syncMarked(t, home, map[string]string{})
	if !isLink(link) {
		t.Fatal("link replaced")
	}
	if b, _ := os.ReadFile(target); string(b) != mark+"\n" {
		t.Fatal(string(b))
	}
}

func TestMarkedPathsOutsideHomeAreIgnored(t *testing.T) {
	home := t.TempDir()
	r, err := USyncMarked(home, map[string]string{"../x.md": mark, "/tmp/x.md": mark}, []string{"../y.md"}, []string{mark}, nil)
	if err != nil || !reflect.DeepEqual(r, newChanges()) {
		t.Fatal(r, err)
	}
	person.RunAs = person.Inline
	for _, marks := range []any{[]string{}, []string{""}, []string{"short"}, "tinyguy:example", []string{"tinyguy:example\nx"}} {
		_, err := person.RunAs("me", "agents.u_sync_marked", []any{home, map[string]string{}, []string{}, marks, []string{}}, 0)
		var pe *person.Error
		if !errors.As(err, &pe) || !strings.Contains(err.Error(), "ValueError: marker lines are needed") {
			t.Errorf("%v: %v", marks, err)
		}
	}
}

func TestMarkerIsAWholeLine(t *testing.T) {
	home := t.TempDir()
	own := filepath.Join(home, ".claude/commands/hello.md")
	os.MkdirAll(filepath.Dir(own), 0o755)
	os.WriteFile(own, []byte("my notes: Tiny Guy writes tinyguy:example in its files\n"), 0o644)
	if got := syncMarked(t, home, wantFiles).Kept; !reflect.DeepEqual(got, []string{".claude/commands/hello.md"}) {
		t.Fatal(got)
	}
	syncMarked(t, home, map[string]string{})
	if _, err := os.Stat(own); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(own, []byte("mine\ntinyguy:example   \n"), 0o644) // the whole line (trailing spaces aside)
	if got := syncMarked(t, home, map[string]string{}).Removed; !reflect.DeepEqual(got, []string{".claude/commands/hello.md"}) {
		t.Fatal(got)
	}
}

// ------------------------------------------------------------------ versions

func TestVersionOrder(t *testing.T) {
	for _, c := range [][2]string{{"1.0.10", "1.0.9"}, {"0.73.0", "0.72.0"}, {"1.0.0", "1.0.0-beta.2"},
		{"1.0.0-beta.10", "1.0.0-beta.9"}, {"1.0.0-beta", "1.0.0-alpha"}, {"2.0.0", "nonsense"}} {
		if !Newer(c[0], c[1]) || Newer(c[1], c[0]) {
			t.Error(c)
		}
	}
	if Newer("1.2.3", "1.2.3") {
		t.Fatal("equal")
	}
}

func TestWantedIsTheNewerOfPinAndChoice(t *testing.T) {
	for _, i := range []string{"codex", "agy"} {
		g := Agents[i]
		if got := Wanted(g, conf(t, "")); got != g.Version {
			t.Error(i, got)
		}
		if got := Wanted(g, conf(t, "\n[agents]\n"+i+"_version = \"99.0.0\"\n")); got != "99.0.0" {
			t.Error(i, got)
		}
		if got := Wanted(g, conf(t, "\n[agents]\n"+i+"_version = \"0.0.1\"\n")); got != g.Version {
			t.Error(i, got)
		}
	}
	if Wanted(Agents["claude"], conf(t, "")) != "" {
		t.Fatal("claude")
	}
}

func TestMachineInstallsTheWantedVersion(t *testing.T) {
	prefix := t.TempDir()
	f := filepath.Join(prefix, "lib", "node_modules", "@openai/codex", "package.json")
	os.MkdirAll(filepath.Dir(f), 0o755)
	os.WriteFile(f, []byte(`{"version": "`+Agents["codex"].Version+`"}`), 0o644)
	c := conf(t, "\n[agents]\ncodex = true\ncodex_version = \"99.1.0\"\n")
	if got := plan(MachinePlan(c, prefix)); !reflect.DeepEqual(got, map[string]string{"codex": "install"}) {
		t.Fatal(got)
	}
	if got, _ := NpmArgs(Agents["codex"], "install", "/usr/local", "0.200.0"); got[len(got)-1] != "@openai/codex@0.200.0" {
		t.Fatal(got)
	}
	for _, bad := range []string{"latest", "1.2.3 --registry=http://x", "1.2"} {
		if _, err := NpmArgs(Agents["codex"], "install", "/usr/local", bad); err == nil {
			t.Error(bad)
		}
		if _, err := GrokInstallScript(bad); err == nil {
			t.Error(bad)
		}
	}
}

func TestMachineRunsNpm(t *testing.T) {
	var ran [][]string
	RunCmd = func(args []string, _ time.Duration) (CmdResult, error) {
		ran = append(ran, args)
		return CmdResult{Code: 1, Stderr: "a\nb\nc\nnpm ERR! no network\n"}, nil
	}
	defer func() { RunCmd = runCmd }()
	var said []string
	c := conf(t, "\n[agents]\ncodex = true\n")
	if n := Machine(c, true, func(s string) { said = append(said, s) }); n != 0 || len(ran) != 0 ||
		!reflect.DeepEqual(said, []string{"would write " + GuidePath, "would write " + notesPath(), "would install Codex CLI " + Agents["codex"].Version}) {
		t.Fatal(n, ran, said)
	}
	said = nil
	if n := Machine(c, false, func(s string) { said = append(said, s) }); n != 1 ||
		!reflect.DeepEqual(said, []string{"wrote " + GuidePath, "wrote " + notesPath(), "NOT OK: Codex CLI didn't install: b | c | npm ERR! no network"}) {
		t.Fatal(n, said)
	}
}

func TestFindVersion(t *testing.T) {
	for in, want := range map[string]string{"2.0.14 (Claude Code)\n": "2.0.14", "grok 1.0.104-beta.1 (abc)": "1.0.104-beta.1",
		"command not found": ""} {
		if got := FindVersion(in); got != want {
			t.Error(in, got)
		}
	}
}

func TestFetchLatest(t *testing.T) {
	var seen []string
	opener := func(bodies ...any) func(string) (string, error) {
		return func(url string) (string, error) {
			seen = append(seen, url)
			b := bodies[0]
			bodies = bodies[1:]
			if err, ok := b.(error); ok {
				return "", err
			}
			return b.(string), nil
		}
	}
	defer func() { HTTPGet = httpGet }()
	try := func(id string, bodies ...any) (string, error) {
		HTTPGet = opener(bodies...)
		return FetchLatest(Agents[id])
	}
	// Antigravity CLI: the release manifest its installer reads (JSON)
	if v, err := try("agy", `{"version": "1.5.25", "url": "https://storage.googleapis.com/x.tar.gz", "sha512": "ab"}`); v != "1.5.25" || err != nil {
		t.Fatal(v, err)
	}
	if seen[len(seen)-1] != AgyManifest || !strings.HasSuffix(AgyManifest, "/manifests/linux_amd64.json") {
		t.Fatal(seen)
	}
	if v, _ := try("codex", `{"version": "0.175.0"}`); v != "0.175.0" || seen[len(seen)-1] != "https://registry.npmjs.org/@openai/codex/latest" {
		t.Fatal(v, seen)
	}
	if v, _ := try("claude", "2.1.0\n"); v != "2.1.0" || seen[len(seen)-1] != "https://downloads.claude.ai/claude-code-releases/latest" {
		t.Fatal(v, seen)
	}
	// Grok Build: the installer's channel file, then its fallback host
	if v, _ := try("grok", errors.New("down"), "1.0.120\r\n"); v != "1.0.120" {
		t.Fatal(v)
	}
	if !reflect.DeepEqual(seen[len(seen)-2:], []string{"https://x.ai/cli/stable", "https://storage.googleapis.com/grok-build-public-artifacts/cli/stable"}) {
		t.Fatal(seen)
	}
	for _, body := range []string{"<html>", `{"version": "1.2.3; x"}`, "not json"} {
		if _, err := try("codex", body); err == nil {
			t.Error(body)
		}
	}
}

func TestCheckVersions(t *testing.T) {
	people := func(c *config.Config) (map[string]map[string]string, error) {
		return map[string]map[string]string{
			"pat@example.com": {"claude": "2.0.1", "grok": "1.0.100", "agy": "1.5.25"},
			"al@example.com":  {"claude": "2.0.3", "grok": "", "agy": "1.5.26"}}, nil
	}
	latest := map[string]string{"claude": "2.1.0", "agy": "99.0.0", "codex": "0.0.1", "grok": "1.0.200"}
	fetch := func(a *Agent) (string, error) {
		if a.ID == "codex" {
			return "", errors.New("registry down")
		}
		return latest[a.ID], nil
	}
	d := t.TempDir()
	path, prefix := filepath.Join(d, "v.json"), filepath.Join(d, "npm")
	st, err := CheckVersions(people, conf(t, "\n[agents]\nagy = true\ncodex = true\ngrok = true\n"), fetch, path, prefix)
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o644 {
		t.Fatal(info.Mode())
	}
	b, _ := os.ReadFile(path)
	mine, _ := json.Marshal(st)
	var x, y any
	json.Unmarshal(b, &x)
	json.Unmarshal(mine, &y)
	if !reflect.DeepEqual(x, y) {
		t.Fatalf("%s\n%s", b, mine)
	}
	if !strings.HasPrefix(string(b), "{\n \"checked\": ") || !strings.Contains(string(b), "\"agents\": {\n  \"claude\": {\n   \"label\": \"Claude Code\",") {
		t.Fatal(string(b))
	}
	a := st.Agents
	if !reflect.DeepEqual(a["claude"].People, map[string]string{"al@example.com": "2.0.3", "pat@example.com": "2.0.1"}) || a["claude"].Update {
		t.Fatal(a["claude"])
	}
	if !reflect.DeepEqual(a["agy"].People, map[string]string{"al@example.com": "1.5.26", "pat@example.com": "1.5.25"}) ||
		a["agy"].Installed != "1.5.25" || a["agy"].Latest != "99.0.0" || !a["agy"].Update {
		t.Fatal(a["agy"])
	}
	if a["codex"].Error != "registry down" || a["codex"].Update {
		t.Fatal(a["codex"])
	}
	if a["grok"].Installed != "1.0.100" || !a["grok"].Update {
		t.Fatal(a["grok"])
	}
	if got := UpdatesAvailable(st); !reflect.DeepEqual(got, []string{"grok", "agy"}) {
		t.Fatal(got)
	}
	st, _ = CheckVersions(people, conf(t, ""), fetch, filepath.Join(t.TempDir(), "v.json"), prefix)
	if got := UpdatesAvailable(st); len(got) != 0 || len(st.Agents["grok"].People) != 0 {
		t.Fatal(got, st.Agents["grok"]) // turned off: no updates
	}
	if r := ReadVersions(path); r["checked"] == nil {
		t.Fatal(r)
	}
}

// ------------------------------------------------------------------ the agents' own update checks

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func loads(t *testing.T, text string) map[string]any {
	t.Helper()
	d, err := config.LoadsTOML(text)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func updateSettings(t *testing.T, home string, on ...string) Changes {
	t.Helper()
	r, err := UUpdateSettings(home, on)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestUpdateSettingsNewFilesWrittenAndRemoved(t *testing.T) {
	home := t.TempDir()
	r := updateSettings(t, home, "codex", "grok", "agy")
	if !reflect.DeepEqual(sorted(r.Written), []string{".codex/config.toml", ".grok/config.toml"}) {
		t.Fatal(r)
	}
	if v := loads(t, read(t, filepath.Join(home, ".codex/config.toml")))["check_for_update_on_startup"]; v != false {
		t.Fatal(v)
	}
	if v := loads(t, read(t, filepath.Join(home, ".grok/config.toml")))["cli"].(map[string]any)["auto_update"]; v != false {
		t.Fatal(v)
	}
	if st, _ := os.Stat(filepath.Join(home, ".grok/config.toml")); st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini")); err == nil {
		t.Fatal("Antigravity CLI's is in its environment")
	}
	if r := updateSettings(t, home, "codex", "grok", "agy"); !reflect.DeepEqual(r, newChanges()) {
		t.Fatal(r)
	}
	r = updateSettings(t, home)
	if !reflect.DeepEqual(sorted(r.Removed), []string{".codex/config.toml", ".grok/config.toml"}) {
		t.Fatal(r)
	}
	for _, f := range []string{".codex/config.toml", ".grok/config.toml"} {
		if s := strings.TrimSpace(read(t, filepath.Join(home, f))); s != "" {
			t.Errorf("%s: %q", f, s)
		}
	}
}

func TestUpdateSettingsMergedIntoTheirFiles(t *testing.T) {
	home := t.TempDir()
	codex := "# mine\nmodel = \"gpt-5\"\n\n# servers\n[mcp_servers.x]\ncommand = \"x\"\n"
	grok := "api_key = \"xai-secret\"\n\n[cli]\nchannel = \"stable\"\n\n[ui]\ntheme = \"dark\"\n"
	for rel, text := range map[string]string{".codex/config.toml": codex, ".grok/config.toml": grok} {
		os.MkdirAll(filepath.Dir(filepath.Join(home, rel)), 0o755)
		os.WriteFile(filepath.Join(home, rel), []byte(text), 0o644)
	}
	updateSettings(t, home, "codex", "grok")
	ctext := read(t, filepath.Join(home, ".codex/config.toml"))
	c := loads(t, ctext)
	if c["model"] != "gpt-5" || c["check_for_update_on_startup"] != false ||
		c["mcp_servers"].(map[string]any)["x"].(map[string]any)["command"] != "x" || !strings.HasPrefix(ctext, "# mine\nmodel") {
		t.Fatal(ctext)
	}
	g := loads(t, read(t, filepath.Join(home, ".grok/config.toml")))
	if g["api_key"] != "xai-secret" || !reflect.DeepEqual(g["cli"], map[string]any{"channel": "stable", "auto_update": false}) ||
		!reflect.DeepEqual(g["ui"], map[string]any{"theme": "dark"}) {
		t.Fatal(g)
	}
	updateSettings(t, home) // turned off: their files as they were
	if read(t, filepath.Join(home, ".codex/config.toml")) != codex || read(t, filepath.Join(home, ".grok/config.toml")) != grok {
		t.Fatal(read(t, filepath.Join(home, ".codex/config.toml")), read(t, filepath.Join(home, ".grok/config.toml")))
	}
}

func TestUpdateSettingsTheirOwnValuesStay(t *testing.T) {
	home := t.TempDir()
	p := filepath.Join(home, ".codex/config.toml")
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("check_for_update_on_startup = true\n"), 0o644)
	if r := updateSettings(t, home, "codex"); !contains(r.Kept, ".codex/config.toml") {
		t.Fatal(r)
	}
	if read(t, p) != "check_for_update_on_startup = true\n" {
		t.Fatal(read(t, p))
	}
	updateSettings(t, home)
	if read(t, p) != "check_for_update_on_startup = true\n" {
		t.Fatal(read(t, p))
	}
}

func TestUpdateSettingsTheirKeysUnderOurTableKeepIt(t *testing.T) {
	home := t.TempDir()
	updateSettings(t, home, "grok")
	p := filepath.Join(home, ".grok/config.toml")
	os.WriteFile(p, []byte(read(t, p)+"channel = \"alpha\"\n"), 0o600)
	updateSettings(t, home)
	if got := loads(t, read(t, p)); !reflect.DeepEqual(got, map[string]any{"cli": map[string]any{"channel": "alpha"}}) {
		t.Fatal(got)
	}
	if strings.Contains(read(t, p), "tinyguy") {
		t.Fatal(read(t, p))
	}
}

func TestUpdateSettingsBrokenFilesAndLinksAreLeft(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".codex"), 0o755)
	os.WriteFile(filepath.Join(home, ".codex/config.toml"), []byte("this is = = not toml\n"), 0o644)
	os.MkdirAll(filepath.Join(home, ".grok"), 0o755)
	target := filepath.Join(home, "elsewhere.toml")
	os.WriteFile(target, nil, 0o644)
	os.Symlink(target, filepath.Join(home, ".grok/config.toml"))
	r := updateSettings(t, home, "codex", "grok")
	if !reflect.DeepEqual(sorted(r.Kept), []string{".codex/config.toml", ".grok/config.toml"}) {
		t.Fatal(r)
	}
	if read(t, target) != "" || read(t, filepath.Join(home, ".codex/config.toml")) != "this is = = not toml\n" {
		t.Fatal("changed")
	}
}

// ------------------------------------------------------------------ sign-in links

const link = "https://accounts.google.com/o/oauth2/auth?access_type=offline&client_id=1071-x.apps.googleusercontent.com" +
	"&code_challenge=CK0uerJb96nKkH1uqrME7OJ5&scope=https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fcloud-platform+openid" +
	"&state=ip6H-uIxOXFivWLQAHWARA"

func wrapped(s string, width int, indent string) string {
	var lines []string
	for i := 0; i < len(s); i += width {
		lines = append(lines, indent+s[i:min(i+width, len(s))])
	}
	return strings.Join(lines, "\n")
}

func TestSigninLinks(t *testing.T) {
	screen := "Your browser should open automatically. If not:\n\n" + wrapped(link, 60, " ") +
		"\n\nIf you aren't automatically redirected, paste the authorization code below:\n\nauthorization code..."
	for name, c := range map[string]struct {
		screen string
		want   []string
	}{
		"agy's screen":                {screen, []string{link}},
		"wrapped by the terminal":     {"Open:\n" + wrapped(link, 80, "") + "\n", []string{link}},
		"text after a link":           {"go to https://a.example/x now\nhttps://b.example/y\nnext line", []string{"https://a.example/x", "https://b.example/y"}},
		"a line with spaces":          {"https://a.example/abc\nand more text", []string{"https://a.example/abc"}},
		"a deep indent ends the link": {"https://a.example/abc\n        def", []string{"https://a.example/abc"}},
		"no link":                     {"nothing here\n", []string{}},
	} {
		if got := SigninLinks(c.screen); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}
