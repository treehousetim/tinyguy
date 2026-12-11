package plugins_test

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/plugins/plugintest"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

// ManifestTests (tests/test_plugins.py).

func manifest() string { return plugintest.Manifest("", "") }

func mustParse(t *testing.T, text string) *plugins.Manifest {
	t.Helper()
	m, err := plugins.ParseManifest(text, "")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAValidManifest(t *testing.T) {
	m := mustParse(t, manifest())
	if m.ID != "hello" || m.Version != "1.0.0" || m.RequiresTinyguy != "0.18.0" || m.PluginAPI != 1 {
		t.Fatal(m)
	}
	if !reflect.DeepEqual(m.Commands, []string{"tg-hello", "tg-hi"}) {
		t.Fatal(m.Commands)
	}
	var files [][2]string
	for _, f := range m.AgentFiles {
		files = append(files, [2]string{f.Kind, f.Name})
	}
	if !reflect.DeepEqual(files, [][2]string{{"skill", "tinyguy-hello"}, {"command", "hello"}}) {
		t.Fatal(files)
	}
	if !reflect.DeepEqual(m.AdminActions, []string{"reset"}) {
		t.Fatal(m.AdminActions)
	}
	eff := plugins.EffectiveSettings(m, map[string]any{"loud": "yes", "greeting": "hey"})
	if !reflect.DeepEqual(eff, map[string]any{"greeting": "hey", "loud": false}) {
		t.Fatal(eff)
	}
	points := strings.Join(m.ExtensionPoints(), " ")
	for _, words := range []string{
		"Adds the commands tg-hello, tg-hi for everyone (in /opt/tinyguy/bin, at the end of people's PATH)",
		"Adds the skill tinyguy-hello and the command /hello to each turned-on coding agent",
		"Shows the panel \"Hello\" beside each agent terminal", "as the person using a panel",
		"Actions for admins only: reset", "Has settings for admins: \"Greeting\", \"Shout\"."} {
		if !strings.Contains(points, words) {
			t.Errorf("missing %q in %s", words, points)
		}
	}
	verb := regexp.MustCompile(`^(Adds|Shows|Runs|Reads|Loads|Has|Does) `)
	for _, line := range m.ExtensionPoints() { // each one a sentence starting with a verb
		if !verb.MatchString(line) || !strings.HasSuffix(line, ".") {
			t.Error(line)
		}
	}
	want := []plugins.FileNeeded{{"bin/tg-hello", true}, {"bin/tg-hi", true}, {"agent/skill.md", false},
		{"agent/hello.md", false}, {"panel/index.html", false}, {"handle", true}}
	if !reflect.DeepEqual(m.FilesNeeded(), want) {
		t.Fatal(m.FilesNeeded())
	}
}

func TestManifestRefused(t *testing.T) {
	r := func(old, new string) string { return strings.Replace(manifest(), old, new, 1) }
	bad := map[string]string{
		"unknown key":                 manifest() + "\nextra = 1\n",
		"reserved hooks":              manifest() + "\n[hooks]\nagent-on = \"x\"\n",
		"reserved user_services":      manifest() + "\n[user_services]\nx = 1\n",
		"id":                          r(`id = "hello"`, `id = "Hello"`),
		"id with ..":                  r(`id = "hello"`, `id = "../x"`),
		"version":                     plugintest.Manifest("1.0", ""),
		"version pre":                 plugintest.Manifest("1.0.0-beta", ""),
		"requires":                    r(`">=0.18.0"`, `"0.18.0"`),
		"api too new":                 r("plugin_api = 1", "plugin_api = 2"),
		"api bool":                    r("plugin_api = 1", "plugin_api = true"),
		"homepage http":               r("https://example.com", "http://example.com"),
		"license":                     r(`"MIT"`, `"MIT; rm"`),
		"command name":                plugintest.Manifest("", `"ls"`),
		"command other id":            plugintest.Manifest("", `"other-x"`),
		"command named by the id":     plugintest.Manifest("", `"hello"`),
		"command id-prefixed":         plugintest.Manifest("", `"hello-say"`),
		"command traversal":           plugintest.Manifest("", `"tg-../x"`),
		"command twice":               plugintest.Manifest("", `"tg-hello", "tg-hello"`),
		"deep nesting":                "a = " + strings.Repeat("[", 5000) + strings.Repeat("]", 5000),
		"skill name":                  r(`name = "tinyguy-hello"`, `name = "other"`),
		"body traversal":              r(`body = "agent/skill.md"`, `body = "../skill.md"`),
		"body absolute":               r(`body = "agent/skill.md"`, `body = "/etc/passwd.md"`),
		"body not md":                 r(`body = "agent/skill.md"`, `body = "agent/skill.sh"`),
		"allowed command not its own": r(`allowed_commands = ["tg-hello"]`, `allowed_commands = ["rm"]`),
		"page outside panel":          r(`page = "panel/index.html"`, `page = "index.html"`),
		"page traversal":              r(`page = "panel/index.html"`, `page = "panel/../handle.html"`),
		"location":                    r(`"agent-terminal"`, `"top-bar"`),
		"badge is admin-only":         r(`badge_action = "badge"`, `badge_action = "reset"`),
		"badge without handle":        r("[handle]\nadmin_actions = [\"reset\"]\n", ""),
		"setting type":                r(`type = "text"`, `type = "int"`),
		"setting default":             r(`default = false`, `default = "no"`),
		"text default newline":        r(`default = "hi"`, `default = "a\nb"`),
		"label control char":          r(`label = "Shout"`, `label = "Sh\u0007out"`),
		"not toml":                    "id = ",
		"too large":                   manifest() + strings.Repeat("#", 70000),
	}
	for why, text := range bad {
		t.Run(why, func(t *testing.T) {
			_, err := plugins.ParseManifest(text, "")
			if !plugins.IsError(err) {
				t.Fatalf("not refused: %v", err)
			}
		})
	}
	if _, err := plugins.ParseManifest(manifest(), "other"); err == nil || !strings.Contains(err.Error(), "catalog says") {
		t.Fatal(err)
	}
	if _, err := plugins.ParseManifest("a = "+strings.Repeat("[", 5000)+strings.Repeat("]", 5000)+"\n", ""); err == nil ||
		!strings.Contains(err.Error(), "isn't valid TOML") {
		t.Fatal(err)
	}
}

func TestManifestFiles(t *testing.T) {
	m := mustParse(t, manifest())
	if m.FilesServe || m.GoogleFonts || m.Summary().Files != (plugins.FilesSummary{}) {
		t.Fatal(m.Summary().Files)
	}
	m = mustParse(t, manifest()+"\n[files]\nserve = true\ngoogle_fonts = true\n")
	if !m.FilesServe || !m.GoogleFonts || m.Summary().Files != (plugins.FilesSummary{true, true}) {
		t.Fatal(m.Summary().Files)
	}
	points := strings.Join(m.ExtensionPoints(), " ")
	for _, w := range []string{"Reads files from people's copies: its handler, run as the person",
		"Loads fonts from Google Fonts (fonts.googleapis.com, fonts.gstatic.com)"} {
		if !strings.Contains(points, w) {
			t.Error(w)
		}
	}
	verb := regexp.MustCompile(`^(Adds|Shows|Runs|Reads|Loads|Has|Does) `)
	for _, line := range m.ExtensionPoints() {
		if !verb.MatchString(line) {
			t.Error(line)
		}
	}
	if !mustParse(t, manifest()+"\n[files]\ngoogle_fonts = true\n").GoogleFonts {
		t.Fatal("google_fonts")
	}
	noHandle := strings.Replace(strings.Replace(manifest(), "[handle]\nadmin_actions = [\"reset\"]\n", "", 1),
		"badge_action = \"badge\"\n", "", 1)
	bad := map[string]string{
		"not a bool":           manifest() + "\n[files]\nserve = \"yes\"\n",
		"unknown key":          manifest() + "\n[files]\nserve = true\nall = true\n",
		"not a table":          strings.Replace(manifest(), `id = "hello"`, "id = \"hello\"\nfiles = true", 1),
		"serve without handle": noHandle + "\n[files]\nserve = true\n",
		"file admin-only": strings.Replace(manifest(), `admin_actions = ["reset"]`, `admin_actions = ["reset", "file"]`, 1) +
			"\n[files]\nserve = true\n",
	}
	for why, text := range bad {
		if _, err := plugins.ParseManifest(text, ""); !plugins.IsError(err) {
			t.Errorf("%s: %v", why, err)
		}
	}
}

func TestFilePaths(t *testing.T) {
	for _, ok := range []string{"a.html", "components/Cover/preview.html", "a b/c (1).png", "x/y/z.woff2", "README"} {
		if got, good := plugins.FileRel(ok); !good || got != ok {
			t.Error(ok)
		}
	}
	for _, bad := range []any{"", "/etc/passwd", "../x", "a/../b", "a/./b", ".", "..", "a//b", "a/", ".git/config",
		"a/.env", "a\\b", "a\x00b", "a\nb", strings.Repeat("x", 1025), strings.Repeat("a/", 32) + "a", nil, 3} {
		if _, good := plugins.FileRel(bad); good {
			t.Errorf("%q", bad)
		}
	}
	for in, want := range map[string]string{"Text/HTML; charset=latin1": "text/html; charset=utf-8",
		"application/javascript": "text/javascript; charset=utf-8", "font/woff2": "font/woff2"} {
		if got, _ := plugins.FileType(in); got != want {
			t.Error(in, got)
		}
	}
	for _, bad := range []any{"text/xml", "application/octet-stream", "image/svg", "", nil, strings.Repeat("x", 200)} {
		if _, ok := plugins.FileType(bad); ok {
			t.Error(bad)
		}
	}
}

func TestChoiceSettingAndSettingsCheck(t *testing.T) {
	m := mustParse(t, manifest()+"\n[settings.mode]\ntype = \"choice\"\ndefault = \"a\"\nlabel = \"Mode\"\nchoices = [\"a\", \"b\"]\n")
	got, err := plugins.CheckSettings(m, map[string]any{"mode": "b", "loud": true})
	if err != nil || !reflect.DeepEqual(got, map[string]any{"mode": "b", "loud": true}) {
		t.Fatal(got, err)
	}
	for _, values := range []any{map[string]any{"mode": "c"}, map[string]any{"loud": "true"}, map[string]any{"nope": 1},
		map[string]any{"greeting": strings.Repeat("x", 201)}, []any{"loud"}} {
		if _, err := plugins.CheckSettings(m, values); !plugins.IsError(err) {
			t.Error(values, err)
		}
	}
	if _, err := plugins.ParseManifest(manifest()+"\n[settings.mode]\ntype = \"choice\"\ndefault = \"z\"\nlabel = \"M\"\nchoices = [\"a\"]\n", ""); err == nil {
		t.Fatal("a default that isn't a choice")
	}
	// the settings keep the manifest's order
	var keys []string
	for _, s := range m.Settings {
		keys = append(keys, s.Key)
	}
	if !reflect.DeepEqual(keys, []string{"greeting", "loud", "mode"}) {
		t.Fatal(keys)
	}
}

func TestCompatible(t *testing.T) {
	m := mustParse(t, manifest())
	for v, want := range map[plugins.Version]bool{{0, 18, 0}: true, {1, 0, 0}: true, {0, 17, 9}: false} {
		if plugins.Compatible(m, &v) != want {
			t.Error(v)
		}
	}
}

func TestCatalog(t *testing.T) {
	c, err := plugins.ParseCatalog("[[plugin]]\nid = \"messaging\"\nname = \"Agent messaging\"\ndescription = \"x\"\npath = \"messaging\"\n")
	if err != nil || c[0].Path != "messaging" {
		t.Fatal(c, err)
	}
	for _, text := range []string{
		"[[plugin]]\nid = \"a\"\nname = \"A\"\ndescription = \"x\"\npath = \"a\"\n", // id too short
		"[[plugin]]\nid = \"ab\"\nname = \"A\"\ndescription = \"x\"\npath = \"../ab\"\n",
		"[[plugin]]\nid = \"ab\"\nname = \"A\"\ndescription = \"x\"\npath = \"a/b\"\n",
		"[[plugin]]\nid = \"ab\"\nname = \"A\"\ndescription = \"x\"\npath = \"ab\"\nextra = 1\n",
		"[[plugin]]\nid = \"ab\"\nname = \"A\"\ndescription = \"x\"\npath = \"ab\"\n" +
			"[[plugin]]\nid = \"ab\"\nname = \"B\"\ndescription = \"x\"\npath = \"cd\"\n",
		"other = 1\n"} {
		if _, err := plugins.ParseCatalog(text); !plugins.IsError(err) {
			t.Error(text, err)
		}
	}
}

func TestTagsAndVersions(t *testing.T) {
	if plugins.TagFor("messaging", "1.2.3") != "messaging/v1.2.3" || plugins.VersionOfTag("messaging", "messaging/v1.2.3") != "1.2.3" {
		t.Fatal()
	}
	for _, tag := range []string{"messaging/v1.2", "messaging/1.2.3", "other/v1.2.3", "messaging/v01.2.3", "messaging/v1.2.3-rc1"} {
		if plugins.VersionOfTag("messaging", tag) != "" {
			t.Error(tag)
		}
	}
}

func TestStateFile(t *testing.T) {
	d := t.TempDir()
	path := d + "/plugins.json"
	st, err := plugins.ReadState(path)
	if err != nil || !reflect.DeepEqual(st, plugins.EmptyState()) {
		t.Fatal(st, err)
	}
	st["installed"]["hello"] = map[string]any{"version": "1.0.0", "installed": 1700000000}
	if err := plugins.WriteState(st, path); err != nil {
		t.Fatal(err)
	}
	b, _ := readFile(path)
	if !strings.HasPrefix(b, "{\n \"agent_paths\": {},\n \"blocked\": {},\n \"commands\": {},\n \"installed\": {\n  \"hello\": {\n   \"installed\": 1700000000,") {
		t.Fatal(b) // json.dumps(indent=1, sort_keys=True), as the Python release writes it
	}
	writeFile(path, "{not json")
	if _, err := plugins.ReadState(path); err == nil || !strings.Contains(err.Error(), "isn't valid") {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plugins.ReadStateOrEmpty(path), plugins.EmptyState()) {
		t.Fatal("not empty")
	}
	writeFile(path, `{"installed": []}`)
	if _, err := plugins.ReadState(path); err == nil {
		t.Fatal("a part of the wrong shape")
	}
	// json.loads refuses anything after the value, a stray brace too.
	for _, text := range []string{`{}}`, `{}]`, `{} {}`, `{}x`} {
		writeFile(path, text)
		if _, err := plugins.ReadState(path); err == nil {
			t.Errorf("%q read as valid", text)
		}
		if d := plugins.ReadJSON(path); len(d) != 0 {
			t.Errorf("%q: %v", text, d)
		}
	}
	writeFile(path, "{\"installed\": {}}\n \n")
	if _, err := plugins.ReadState(path); err != nil {
		t.Fatal(err)
	}
	unlock, err := plugins.Locked(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Locked(path, false); err == nil || !strings.Contains(err.Error(), "being changed") {
		t.Fatal(err)
	}
	unlock()
	unlock2, err := plugins.Locked(path, false)
	if err != nil {
		t.Fatal(err)
	}
	unlock2()
}

func TestSafeRel(t *testing.T) {
	if r, ok := plugins.SafeRel("a/b.txt"); !ok || r != "a/b.txt" {
		t.Fatal(r)
	}
	for _, bad := range []string{"", "/a", "a/../b", "./a", "a//b", "a/", "a\x00"} {
		if _, ok := plugins.SafeRel(bad); ok {
			t.Error(bad)
		}
	}
	if _, err := plugins.PluginDir("../x", "", ""); err == nil {
		t.Fatal("a bad id")
	}
	if _, err := plugins.PluginDir("hello", "1.0", ""); err == nil {
		t.Fatal("a bad version")
	}
}

func readFile(p string) (string, error) {
	b, err := os.ReadFile(p)
	return string(b), err
}

func writeFile(p, text string) { os.WriteFile(p, []byte(text), 0o644) }

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	plugins.State = filepath.Join(testenv.Root, "plugins.json")
	plugins.Index = filepath.Join(testenv.Root, "plugins-index.json")
	plugins.Root = filepath.Join(testenv.Root, "opt")
	plugins.Cache = filepath.Join(testenv.Root, "cache")
	plugins.Bin = filepath.Join(testenv.Root, "bin")
	code := m.Run()
	done()
	os.Exit(code)
}

// test_config_table: [plugins] in the machine's config reads back what PluginsTOML writes,
// and refuses every source or id that isn't one of its strict shapes.
func TestConfigTable(t *testing.T) {
	p, err := config.ParsePlugins(nil)
	if err != nil || !reflect.DeepEqual(p.Sources, []string{config.BuiltinPluginSource}) || len(p.On) != 0 {
		t.Fatal(p, err)
	}
	p, err = config.ParsePlugins(map[string]any{
		"sources": []any{"file:///srv/plugins", config.BuiltinPluginSource}, "on": []any{"messaging"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := config.LoadsTOML(config.PluginsTOML(p))
	if err != nil {
		t.Fatal(err)
	}
	back, err := config.ParsePlugins(raw)
	if err != nil || !reflect.DeepEqual(back, p) {
		t.Fatal(back, p, err)
	}
	for _, raw := range []map[string]any{
		{"sources": []any{"ssh://git@github.com/x/y"}}, {"sources": []any{"ext::sh -c x"}},
		{"sources": []any{"--upload-pack=x"}}, {"sources": []any{"https://github.com/x/../y"}},
		{"sources": []any{"file:///a/../b"}}, {"sources": "x"},
		{"sources": []any{"https://a.com/x", "https://a.com/x"}}, {"on": []any{"Messaging"}}, {"on": "messaging"},
		{"other": int64(1)}, {"sources": []any{"https://a.com/x y"}}, {"sources": []any{"https://a.com/x\n"}},
	} {
		if _, err := config.ParsePlugins(raw); err == nil {
			t.Errorf("%v: no error", raw)
		} else if _, ok := err.(*config.Error); !ok {
			t.Errorf("%v: %T is not a config error", raw, err)
		}
	}
}
