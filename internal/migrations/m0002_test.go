package migrations

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/agentjob"
	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pluginapply"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Migrations 0002 (Gemini CLI out, Antigravity CLI in its place) and 0001 with a config
// that still has gemini (tests/test_gemini_to_agy_migration.py). The agents job's request
// and start (agentjob), install.sh's migrate-agents (config) and ensure_agy (agentops) are
// those packages' tests.

type mcase struct {
	d, conf, state, pending, npm, home string
	npmCalls                           [][]string
}

func setPtr(t *testing.T, p *string, v string) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

func newCase(t *testing.T) *mcase {
	d := t.TempDir()
	c := &mcase{d: d, conf: filepath.Join(d, "config.toml"), state: filepath.Join(d, "plugins.json"),
		pending: filepath.Join(d, "agents-apply.pending"), npm: filepath.Join(d, "npm"),
		home: filepath.Join(d, "home", "pat")}
	os.MkdirAll(c.home, 0o755)
	setPtr(t, &config.MachineConfig, c.conf)
	setPtr(t, &plugins.State, c.state)
	setPtr(t, &agentjob.Pending, c.pending)
	setPtr(t, &agents.NPMPrefix, c.npm)
	setPtr(t, &users.File, filepath.Join(d, "users.json"))
	os.WriteFile(users.File, []byte(`{"users": [{"login": "pat@example.com", "unix": "pat", "role": "member", "status": "active"}]}`), 0o600)
	return c
}

// withFakes is the person side run here, as this account: as_user runs the command
// directly (the script is the migration's fixed text), run_as runs the function inline;
// npm is a fake that removes the package.
func (c *mcase) withFakes(t *testing.T) {
	oldExists, oldHome, oldAsUser, oldRunAs, oldLook, oldRun := accountExists, homeOf, person.AsUser, person.RunAs, lookPath, runCmd
	t.Cleanup(func() {
		accountExists, homeOf, person.AsUser, person.RunAs, lookPath, runCmd = oldExists, oldHome, oldAsUser, oldRunAs, oldLook, oldRun
	})
	accountExists = func(string) bool { return true }
	homeOf = func(unix string) (string, error) {
		if unix != "pat" {
			t.Errorf("as %s", unix)
		}
		return c.home, nil
	}
	person.AsUser = func(unix string, args []string, o person.Opts) (person.Result, error) {
		if unix != "pat" {
			t.Errorf("as %s", unix)
		}
		cmd := exec.Command(args[0], args[1:]...)
		var out, errb strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			return person.Result{}, err
		}
		return person.Result{Args: args, Code: code, Stdout: out.String(), Stderr: errb.String()}, nil
	}
	person.RunAs = person.Inline
	lookPath = func(string) (string, error) { return "/usr/bin/npm", nil }
	runCmd = func(args []string, timeout time.Duration) (cmdResult, error) {
		if args[0] != "npm" {
			t.Fatalf("ran %v", args)
		}
		c.npmCalls = append(c.npmCalls, args)
		os.RemoveAll(filepath.Join(c.npm, "lib", "node_modules", "@google", "gemini-cli"))
		return cmdResult{}, nil
	}
}

func (c *mcase) run(t *testing.T, fn func(Ctx) (string, error)) (string, []string) {
	t.Helper()
	var logged []string
	note, err := fn(Ctx{Repo: config.RepoRoot, Log: func(l string) { logged = append(logged, l) }})
	if err != nil {
		t.Fatal(err)
	}
	return note, logged
}

func needPython(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 isn't here: the settings script runs with it")
	}
}

func writeJSON(t *testing.T, p string, v any) {
	b, _ := json.Marshal(v)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readJSON(t *testing.T, p string) any {
	var v any
	if err := json.Unmarshal([]byte(readText(t, p)), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// geminiHome is what earlier releases left in pat's ~/.gemini: Tiny Guy's update settings
// and record, a plugin's TOML command, and pat's own files.
func (c *mcase) geminiHome(t *testing.T) {
	g := filepath.Join(c.home, ".gemini")
	os.MkdirAll(filepath.Join(g, "commands"), 0o755)
	os.WriteFile(filepath.Join(g, "settings.json"), []byte("{\n  \"theme\": \"Default\",\n  \"general\": {\n    \"vimMode\": true,\n"+
		"    \"enableAutoUpdate\": false,\n    \"enableAutoUpdateNotification\": false\n  }\n}"), 0o640)
	os.Chmod(filepath.Join(g, "settings.json"), 0o640)
	writeJSON(t, filepath.Join(g, "tinyguy-update-settings.json"), map[string]any{
		"set": []string{"enableAutoUpdate", "enableAutoUpdateNotification"}, "created_general": false, "created_file": false})
	os.WriteFile(filepath.Join(g, "commands", "tell.toml"), []byte("# "+pluginapply.Note("messaging")+"\ndescription = \"x\"\nprompt = \"y\"\n"), 0o644)
	os.WriteFile(filepath.Join(g, "commands", "mine.toml"), []byte("prompt = \"my own\"\n"), 0o644)
	os.WriteFile(filepath.Join(g, "oauth_creds.json"), []byte("{}"), 0o600)
	os.WriteFile(filepath.Join(g, "GEMINI.md"), []byte("my notes\n"), 0o644)
	st := plugins.EmptyState()
	st.SetStrings("agent_paths", "messaging", []string{".claude/commands/tell.md", ".gemini/commands/tell.toml"})
	if err := plugins.WriteState(st, c.state); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(c.npm, "lib", "node_modules", "@google", "gemini-cli", "package.json")
	os.MkdirAll(filepath.Dir(f), 0o755)
	os.WriteFile(f, []byte(`{"version": "0.72.0"}`), 0o644)
}

func contain(t *testing.T, s, part string) {
	t.Helper()
	if !strings.Contains(s, part) {
		t.Errorf("%q doesn't have %q", s, part)
	}
}

func loadAgents(t *testing.T, path string) config.AgentsConfig {
	t.Helper()
	c, err := config.LoadWith(config.LoadOptions{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	return c.Agents
}

func TestMigration0002GeminiOn(t *testing.T) {
	needPython(t)
	c := newCase(t)
	c.withFakes(t)
	text := "# mine\ndomain = \"example.com\"\n\n[agents]\n# which agents\ngemini = true\ncodex = true\n" +
		"gemini_version = \"0.73.0\"\ngrok_version = \"1.0.110\"\n"
	os.WriteFile(c.conf, []byte(text), 0o644)
	c.geminiHome(t)
	claudeCmd := filepath.Join(c.home, ".claude", "commands", "tell.md")
	os.MkdirAll(filepath.Dir(claudeCmd), 0o755)
	os.WriteFile(claudeCmd, []byte("<!-- "+pluginapply.Note("messaging")+" -->\n"), 0o644)
	note, _ := c.run(t, run0002)
	// the config isn't touched (install.sh renames the keys once the upgrade has worked)
	if readText(t, c.conf) != text {
		t.Error("the config changed")
	}
	if exists(c.conf + ".bak") {
		t.Error("a .bak was written")
	}
	contain(t, note, "[agents] gemini = true is agy for this release")
	a := loadAgents(t, c.conf)
	if got := fmt.Sprintf("%v|%v|%v|%s|%s|%v", a.Agy, a.Codex, a.Grok, a.GrokVersion, a.AgyVersion, a.Legacy); got != "true|true|false|1.0.110||[gemini gemini_version]" {
		t.Errorf("agents: %s", got)
	}
	// npm: the machine-wide package uninstalled
	if want := [][]string{{"npm", "uninstall", "--global", "--prefix", c.npm, "@google/gemini-cli"}}; !reflect.DeepEqual(c.npmCalls, want) {
		t.Errorf("npm: %v", c.npmCalls)
	}
	contain(t, note, "uninstalled @google/gemini-cli")
	// pat's ~/.gemini: only Tiny Guy's parts gone
	g := filepath.Join(c.home, ".gemini")
	if got := readJSON(t, filepath.Join(g, "settings.json")); !reflect.DeepEqual(got, map[string]any{"theme": "Default", "general": map[string]any{"vimMode": true}}) {
		t.Errorf("settings: %v", got)
	}
	if st, _ := os.Stat(filepath.Join(g, "settings.json")); st.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", st.Mode().Perm())
	}
	if exists(filepath.Join(g, "tinyguy-update-settings.json")) || exists(filepath.Join(g, "commands", "tell.toml")) {
		t.Error("Tiny Guy's record or the plugin's command is still there")
	}
	for _, kept := range []string{"commands/mine.toml", "oauth_creds.json", "GEMINI.md"} {
		if !isFile(filepath.Join(g, kept)) {
			t.Error(kept)
		}
	}
	if !isFile(claudeCmd) { // Claude's file isn't under ~/.gemini/commands: the plugin's sync keeps it
		t.Error("Claude's command was removed")
	}
	contain(t, note, "for 1 person(s) and 1 plugin file(s)")
	// the agents job, at the end of the upgrade
	contain(t, readText(t, c.pending), "agy (Antigravity CLI) in place of Gemini CLI")
	// twice: nothing more
	os.Remove(c.pending)
	note, _ = c.run(t, run0002)
	if readText(t, c.conf) != text {
		t.Error("the config changed")
	}
	contain(t, note, "no @google/gemini-cli installed")
	contain(t, note, "for 0 person(s) and 0 plugin file(s)")
	if !exists(c.pending) { // requested again: the job finds agy installed
		t.Error("no request the second time")
	}
	if len(c.npmCalls) != 1 {
		t.Errorf("npm ran %d times", len(c.npmCalls))
	}
}

func TestMigration0002GeminiOffChangesNoConfigAndAsksForNoJob(t *testing.T) {
	needPython(t)
	c := newCase(t)
	c.withFakes(t)
	text := "domain = \"example.com\"\n\n[agents]\ngemini = false\ngrok = true\n"
	os.WriteFile(c.conf, []byte(text), 0o644)
	c.run(t, run0002)
	if readText(t, c.conf) != text {
		t.Error("the config changed")
	}
	if a := loadAgents(t, c.conf); a.Agy || !a.Grok {
		t.Errorf("agents %+v", a)
	}
	if exists(c.pending) {
		t.Error("the job was requested")
	}
	// agy already on by its own name: no request either (nothing changed for it)
	os.WriteFile(c.conf, []byte("domain = \"example.com\"\n\n[agents]\nagy = true\n"), 0o644)
	c.run(t, run0002)
	if exists(c.pending) {
		t.Error("the job was requested")
	}
}

func TestMigration0002ASettingsFileTinyGuyMadeIsRemoved(t *testing.T) {
	needPython(t)
	c := newCase(t)
	c.withFakes(t)
	g := filepath.Join(c.home, ".gemini")
	os.Mkdir(g, 0o755)
	os.WriteFile(filepath.Join(g, "settings.json"), []byte(`{"general": {"enableAutoUpdate": false, "enableAutoUpdateNotification": false}}`), 0o644)
	writeJSON(t, filepath.Join(g, "tinyguy-update-settings.json"), map[string]any{
		"set": []string{"enableAutoUpdate", "enableAutoUpdateNotification"}, "created_general": true, "created_file": true})
	c.run(t, run0002)
	if left, _ := os.ReadDir(g); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestMigration0002TheirOwnValuesAndOddFilesStay(t *testing.T) {
	needPython(t)
	c := newCase(t)
	c.withFakes(t)
	g := filepath.Join(c.home, ".gemini")
	os.Mkdir(g, 0o755)
	settings, rec := filepath.Join(g, "settings.json"), filepath.Join(g, "tinyguy-update-settings.json")
	os.WriteFile(settings, []byte(`{"general": {"enableAutoUpdate": true}}`), 0o644)
	os.WriteFile(rec, []byte(`{"set": ["enableAutoUpdateNotification"]}`), 0o644)
	c.run(t, run0002)
	if got := readJSON(t, settings); !reflect.DeepEqual(got, map[string]any{"general": map[string]any{"enableAutoUpdate": true}}) {
		t.Errorf("settings %v", got)
	}
	if exists(rec) {
		t.Error("the record stays")
	}
	// a settings file that isn't JSON: left as it is, record too
	os.WriteFile(settings, []byte("{ // comment\n}"), 0o644)
	os.WriteFile(rec, []byte(`{"set": ["enableAutoUpdate"]}`), 0o644)
	c.run(t, run0002)
	if readText(t, settings) != "{ // comment\n}" {
		t.Error("changed a file that isn't JSON")
	}
	// a link is never followed
	target := filepath.Join(c.d, "elsewhere.json")
	os.WriteFile(target, []byte(`{"general": {"enableAutoUpdate": false}}`), 0o644)
	os.Remove(settings)
	os.Symlink(target, settings)
	c.run(t, run0002)
	if readText(t, target) != `{"general": {"enableAutoUpdate": false}}` {
		t.Error("followed a link")
	}
}

func TestMigration0002NoConfig(t *testing.T) {
	c := newCase(t)
	c.withFakes(t)
	accountExists = func(string) bool { return false }
	note, _ := c.run(t, run0002)
	contain(t, note, "no @google/gemini-cli installed")
	if exists(c.conf) {
		t.Error("a config was written")
	}
}

func TestMigration0002NpmFailureAndAnUnreadConfig(t *testing.T) {
	c := newCase(t)
	c.withFakes(t)
	accountExists = func(string) bool { return false }
	os.WriteFile(c.conf, []byte("[agents]\ngemini = true\nagy = true\n"), 0o644)
	f := filepath.Join(c.npm, "lib", "node_modules", "@google", "gemini-cli")
	os.MkdirAll(f, 0o755)
	runCmd = func(args []string, timeout time.Duration) (cmdResult, error) {
		return cmdResult{Code: 1, Stderr: "a\nb\nc\nd: permission denied\n"}, nil
	}
	note, logged := c.run(t, run0002)
	contain(t, note, c.conf+" not read ([agents]: gemini and agy are both set")
	contain(t, note, "NOT OK: @google/gemini-cli wasn't uninstalled (npm uninstall --global --prefix "+c.npm+" @google/gemini-cli)")
	if want := []string{"  npm uninstall @google/gemini-cli: b | c | d: permission denied"}; !reflect.DeepEqual(logged, want) {
		t.Errorf("logged %q", logged)
	}
	lookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	note, _ = c.run(t, run0002)
	contain(t, note, "NOT OK: @google/gemini-cli is in "+c.npm+"/lib/node_modules, and npm isn't there to remove it")
	if exists(c.pending) {
		t.Error("the job was requested")
	}
}

func TestMigration0001KeepsGeminiFor0002(t *testing.T) {
	c := newCase(t)
	c.withFakes(t)
	accountExists = func(string) bool { return false }
	os.WriteFile(c.conf, []byte("domain = \"example.com\"\n\n[agents]\ngemini = true\nmessaging = true\n"+
		"gemini_version = \"0.73.0\"\ncodex = true\n"), 0o644)
	note, _ := c.run(t, run0001)
	contain(t, note, "removed messaging")
	contain(t, note, "requested the messaging plugin from the built-in source (Settings → Plugins)")
	// only messaging goes; no key is added (0.17.x, which a failed upgrade rolls back to, loads it)
	if got := readText(t, c.conf); got != "domain = \"example.com\"\n\n[agents]\ngemini = true\ngemini_version = \"0.73.0\"\ncodex = true\n" {
		t.Errorf("config %q", got)
	}
	if st, _ := os.Stat(c.conf + ".bak"); st == nil || st.Mode().Perm() != 0o600 {
		t.Error("config.toml.bak, mode 600")
	}
	st, err := plugins.ReadState(c.state)
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := st["pending"]["messaging"].(map[string]any); p == nil || p["source"] != config.BuiltinPluginSource || p["on"] != true {
		t.Errorf("pending %v", st["pending"])
	}
	// 0002 leaves it; this release reads gemini as agy; install.sh's last step renames it
	before := readText(t, c.conf)
	c.run(t, run0002)
	if readText(t, c.conf) != before {
		t.Error("0002 changed the config")
	}
	if a := loadAgents(t, c.conf); !a.Agy || !a.Codex {
		t.Errorf("agents %+v", a)
	}
	if _, err := config.MigrateAgents(c.conf, false); err != nil {
		t.Fatal(err)
	}
	raw, _ := config.LoadsTOML(readText(t, c.conf))
	if got := raw["agents"]; !reflect.DeepEqual(got, map[string]any{"codex": true, "grok": false, "agy": true, "auto_update": false}) {
		t.Errorf("agents %v", got)
	}
}

func TestMigration0001AddsTheBuiltInSourceAndRemovesOldFiles(t *testing.T) {
	c := newCase(t)
	c.withFakes(t)
	other := "https://github.com/example/plugins"
	os.WriteFile(c.conf, []byte("domain = \"example.com\"\n\n[agents]\nmessaging = true\n\n[plugins]\nsources = [\""+other+"\"]\n"), 0o644)
	// core's old files: one with the marker line goes, pat's own of the same name stays
	tell := filepath.Join(c.home, ".claude", "commands", "tell.md")
	ask := filepath.Join(c.home, ".claude", "commands", "ask.md")
	skill := filepath.Join(c.home, ".claude", "skills", "tinyguy-messaging", "SKILL.md")
	for p, body := range map[string]string{tell: marks0001[0] + "\nTell.\n", ask: "my own ask\n", skill: marks0001[0] + "\n"} {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	// the old links into the checkout's bin/; a link elsewhere stays
	os.Symlink(filepath.Join(config.RepoRoot, "bin", "tg-tell"), filepath.Join(LegacyBin, "tg-tell"))
	os.Symlink("/opt/elsewhere/tg-ask", filepath.Join(LegacyBin, "tg-ask"))
	defer os.Remove(filepath.Join(LegacyBin, "tg-ask"))
	note, _ := c.run(t, run0001)
	contain(t, note, "added the built-in plugin source")
	contain(t, note, "removed the links tg-tell")
	contain(t, note, "removed 2 old messaging file(s) from people's home folders")
	if exists(tell) || exists(filepath.Dir(skill)) || !isFile(ask) {
		t.Error("files: the marked ones go (with the skill's folder), pat's own stays")
	}
	c2, err := config.LoadWith(config.LoadOptions{Path: c.conf})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c2.Plugins.Sources, []string{other, config.BuiltinPluginSource}) {
		t.Errorf("sources %v", c2.Plugins.Sources)
	}
	if _, err := os.Lstat(filepath.Join(LegacyBin, "tg-ask")); err != nil {
		t.Error("removed a link that isn't the checkout's")
	}
	// again: nothing to move
	note, _ = c.run(t, run0001)
	if note != "[agents] has no messaging key: nothing to move" {
		t.Errorf("again: %q", note)
	}
}

func TestMigration0001NoConfig(t *testing.T) {
	c := newCase(t)
	note, _ := c.run(t, run0001)
	if note != "no "+c.conf+": nothing to move" {
		t.Errorf("%q", note)
	}
}

func TestMigration0004(t *testing.T) {
	c := newCase(t)
	c.withFakes(t)
	t.Setenv("TINYGUY_CONFIG", "") // the machine's config, as on a machine
	note, _ := c.run(t, run0004)
	if note != "no config: nothing to do" {
		t.Errorf("%q", note)
	}
	os.WriteFile(c.conf, []byte("domain = \"example.com\"\nadmin_account = \"tinyguy\"\n\n[agents]\nclaude = false\n"), 0o644)
	if note, _ := c.run(t, run0004); note != "no turned-on agent keeps a folder trust: nothing to do" {
		t.Errorf("%q", note)
	}
	os.WriteFile(c.conf, []byte("domain = \"example.com\"\nadmin_account = \"tinyguy\"\n"), 0o644)
	os.WriteFile(users.File, []byte(`{"users": [{"login": "pat@example.com", "unix": "pat", "role": "member", "status": "active"}, `+
		`{"login": "sam@example.com", "unix": "sam", "role": "member", "status": "revoked"}, `+
		`{"login": "gone@example.com", "unix": "gone", "role": "member", "status": "active"}]}`), 0o600)
	accountExists = func(unix string) bool { return unix != "gone" }
	var asked []string
	old := folderTrust
	t.Cleanup(func() { folderTrust = old })
	folderTrust = func(h *helper.Helper, unix string, cfg *config.Config, names []string) (string, error) {
		asked = append(asked, unix)
		if unix == "tinyguy" {
			return "NOT OK: folder trust: no", nil
		}
		return "folder trust: 1 folder(s)", nil
	}
	note, logged := c.run(t, run0004)
	if note != "folder trust recorded for 1 account(s)" {
		t.Errorf("%q", note)
	}
	sort.Strings(asked)
	if !reflect.DeepEqual(asked, []string{"pat", "tinyguy"}) {
		t.Errorf("asked %v", asked)
	}
	if !reflect.DeepEqual(logged, []string{"  pat: folder trust: 1 folder(s)", "  tinyguy: NOT OK: folder trust: no"}) {
		t.Errorf("logged %q", logged)
	}
}

func TestMigration0003(t *testing.T) {
	old := importLegacy
	t.Cleanup(func() { importLegacy = old })
	var got string
	importLegacy = func(o lists.ImportOptions) (string, error) {
		o.Log("  a line")
		return "imported", nil
	}
	note, err := run0003(Ctx{Log: func(l string) { got = l }})
	if note != "imported" || err != nil || got != "  a line" {
		t.Errorf("%q %v %q", note, err, got)
	}
}
