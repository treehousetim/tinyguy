package pluginops

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/pluginapply"
	"github.com/treehousetim/tinyguy/internal/pluginjob"
	"github.com/treehousetim/tinyguy/internal/plugins"
)

// ApplyTests (tests/test_plugins.py): the extension points applied and undone.

func (c *pcase) addAgents() {
	b, _ := os.ReadFile(c.conf)
	os.WriteFile(c.conf, append(b, []byte("\n[agents]\nagy = true\ngrok = true\n")...), 0o644)
}

func (c *pcase) read(rel string) string {
	b, _ := os.ReadFile(filepath.Join(c.home, rel))
	return string(b)
}

// syncPlugins is the agents section's sync_plugins for pat: every plugin's files.
func (c *pcase) syncPlugins() {
	c.t.Helper()
	st := c.state()
	if _, err := pluginapply.SyncPerson(me, c.home, "pat@example.com", c.config(), st, c.w.Root, ""); err != nil {
		c.t.Fatal(err)
	}
}

func TestOnAndOff(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	c.addAgents()
	c.install("1.0.0", true)
	for _, name := range []string{"tg-hello", "tg-hi"} {
		if c.readlink(filepath.Join(c.w.Bin, name)) != filepath.Join(c.w.Root, "hello", "current", "bin", name) {
			t.Fatal(name)
		}
	}
	if !reflect.DeepEqual(c.config().Plugins.On, []string{"hello"}) {
		t.Fatal(c.config().Plugins.On)
	}
	want := []string{".agents/skills/tinyguy-hello/SKILL.md", ".claude/commands/hello.md",
		".claude/skills/tinyguy-hello/SKILL.md", ".gemini/antigravity-cli/skills/hello/SKILL.md",
		".gemini/config/skills/tinyguy-hello/SKILL.md", ".grok/skills/hello/SKILL.md"}
	if got := c.homeFiles(); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	skill := c.read(".claude/skills/tinyguy-hello/SKILL.md")
	if !strings.HasPrefix(skill, "---\nname: tinyguy-hello\ndescription: \"Say hello to the other agents.\"\n---\n") ||
		!strings.Contains(skill, "tinyguy:hello") ||
		!strings.Contains(skill, "Agents here: claude, grok, agy. Person: pat@example.com. Greeting: hi.") {
		t.Fatal(skill)
	}
	if c.read(".gemini/config/skills/tinyguy-hello/SKILL.md") != skill {
		t.Fatal("agy's skill differs")
	}
	cmd := c.read(".claude/commands/hello.md")
	for _, w := range []string{`argument-hint: "<agent>"`, "allowed-tools: Bash(tg-hello:*)", "Run `hello $ARGUMENTS`"} {
		if !strings.Contains(cmd, w) {
			t.Fatal(w, cmd)
		}
	}
	// Antigravity CLI: the command is a skill in the CLI's own folder (its /hello)
	agy := c.read(".gemini/antigravity-cli/skills/hello/SKILL.md")
	if !strings.HasPrefix(agy, "---\nname: hello\ndescription: \"Say \\\"hello\\\" to an agent\"\n") ||
		!strings.Contains(agy, "<!-- tinyguy:hello: ") || !strings.Contains(agy, "Run `hello "+pluginapply.ArgsText+"`") ||
		strings.Contains(agy, "allowed-tools") {
		t.Fatal(agy)
	}
	os.WriteFile(filepath.Join(c.home, ".claude/commands/deploy.md"), []byte("mine\n"), 0o644)
	// settings: saved, and everyone's files written again
	r := c.mustOp("plugins_settings", "id", "hello", "values", map[string]any{"greeting": "good morning"})
	if !reflect.DeepEqual(r["settings"], map[string]any{"greeting": "good morning", "loud": false}) {
		t.Fatal(r)
	}
	if !strings.Contains(c.read(".claude/skills/tinyguy-hello/SKILL.md"), "Greeting: good morning.") {
		t.Fatal("not written again")
	}
	for _, bad := range []any{map[string]any{"greeting": "a\nb"}, map[string]any{"nope": 1}, map[string]any{"loud": "yes"}, "x"} {
		if _, err := c.op("plugins_settings", "id", "hello", "values", bad); err == nil {
			t.Error("not refused", bad)
		}
	}
	// off: the links and the marked files go; the person's own file stays
	c.mustOp("plugins_on", "id", "hello", "on", false)
	c.jobOK()
	if len(listDir(c.w.Bin)) != 0 {
		t.Fatal(listDir(c.w.Bin))
	}
	if got := c.homeFiles(); !reflect.DeepEqual(got, []string{".claude/commands/deploy.md"}) {
		t.Fatal(got)
	}
	if exists(filepath.Join(c.home, ".claude/skills/tinyguy-hello")) || exists(filepath.Join(c.home, ".gemini/antigravity-cli/skills/hello")) {
		t.Fatal("folders left")
	}
	if len(c.config().Plugins.On) != 0 {
		t.Fatal(c.config().Plugins.On)
	}
}

func TestAnAgentTurnedOffLosesItsFiles(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	c.addAgents()
	c.install("1.0.0", true)
	b, _ := os.ReadFile(c.conf)
	os.WriteFile(c.conf, []byte(strings.Replace(string(b), "agy = true\ngrok = true", "agy = false\ngrok = false", 1)), 0o644)
	c.syncPlugins()
	files := strings.Join(c.homeFiles(), " ")
	for _, gone := range []string{".gemini/antigravity-cli/skills/hello/SKILL.md", ".gemini/config/skills/tinyguy-hello/SKILL.md",
		".agents/skills/tinyguy-hello/SKILL.md", ".grok/skills/hello/SKILL.md"} {
		if strings.Contains(files, gone) {
			t.Error(gone)
		}
	}
}

// A TOML command file an earlier release wrote for Gemini CLI (recorded in plugins.json)
// is still the plugin's: the next sync removes it; a person's own file there stays.
func TestGeminiCLIFilesOfEarlierReleasesAreRemoved(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	c.install("1.0.0", true)
	old := filepath.Join(c.home, ".gemini/commands/hello.toml")
	os.MkdirAll(filepath.Dir(old), 0o755)
	os.WriteFile(old, []byte("# "+pluginapply.Note("hello")+"\ndescription = \"x\"\nprompt = \"y\"\n"), 0o644)
	own := filepath.Join(c.home, ".gemini/commands/mine.toml")
	os.WriteFile(own, []byte("prompt = \"mine\"\n"), 0o644)
	st := c.state()
	paths := append(st.Strings("agent_paths", "hello"), ".gemini/commands/hello.toml", ".gemini/commands/mine.toml")
	st.SetStrings("agent_paths", "hello", paths)
	plugins.WriteState(st, c.w.State)
	c.syncPlugins()
	if exists(old) || !exists(own) {
		t.Fatal(exists(old), exists(own))
	}
}

func TestCommandCollisions(t *testing.T) {
	c := newCase(t)
	m, err := plugins.ParseManifest(manifestText(), "")
	if err != nil {
		t.Fatal(err)
	}
	none := []string{}
	p := filepath.Join(c.w.Bin, "tg-hello")
	os.WriteFile(p, []byte("a file\n"), 0o644)
	if err := pluginapply.CheckCommands(m, nil, c.w.Bin, c.w.Root, none); err == nil || !strings.Contains(err.Error(), "already there") {
		t.Fatal(err)
	}
	os.Remove(p)
	os.Symlink("/somewhere/else", p)
	if err := pluginapply.CheckCommands(m, nil, c.w.Bin, c.w.Root, none); err == nil || !strings.Contains(err.Error(), "already there") {
		t.Fatal(err)
	}
	os.Remove(p)
	if err := pluginapply.CheckCommands(m, map[string]string{"tg-hi": "other"}, c.w.Bin, c.w.Root, none); err == nil ||
		!strings.Contains(err.Error(), "belongs to the plugin other") {
		t.Fatal(err)
	}
	sys := filepath.Join(c.d, "sys")
	os.Mkdir(sys, 0o755)
	os.WriteFile(filepath.Join(sys, "tg-hi"), nil, 0o644)
	if err := pluginapply.CheckCommands(m, nil, c.w.Bin, c.w.Root, []string{sys}); err == nil ||
		!strings.Contains(err.Error(), "a program on root's PATH") {
		t.Fatal(err)
	}
	if len(listDir(c.w.Bin)) != 0 {
		t.Fatal(listDir(c.w.Bin))
	}
	want := []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}
	if !reflect.DeepEqual(plugins.RootPath, want) || !reflect.DeepEqual(pluginapply.SystemDirs, plugins.RootPath) {
		t.Fatal(plugins.RootPath)
	}
}

func TestANameThatAppearsOnRootsPathLaterIsUnlinked(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	c.install("1.0.0", true)
	old := pluginapply.Blocked
	pluginapply.Blocked = func(names []string) map[string]string {
		out := map[string]string{}
		for _, n := range names {
			if n == "tg-hi" {
				out[n] = "/usr/sbin/" + n
			}
		}
		return out
	}
	defer func() { pluginapply.Blocked = old }()
	*c.audit = nil
	var said []string
	gone, err := pluginjob.RecheckCommands(c.w, func(s string) { said = append(said, s) })
	if err != nil || !reflect.DeepEqual(gone, []string{"tg-hi"}) {
		t.Fatal(gone, err)
	}
	if exists(filepath.Join(c.w.Bin, "tg-hi")) || !exists(filepath.Join(c.w.Bin, "tg-hello")) {
		t.Fatal(listDir(c.w.Bin))
	}
	st := c.state()
	if !reflect.DeepEqual(st.Strings("blocked", "hello"), []string{"tg-hi"}) || len(st["blocked"]) != 1 ||
		!reflect.DeepEqual(st.Strings("commands", "hello"), []string{"tg-hello"}) {
		t.Fatal(st)
	}
	if !strings.Contains(said[0], "a program on root's PATH") {
		t.Fatal(said)
	}
	if a := *c.audit; len(a) == 0 || !strings.Contains(a[len(a)-1], "unlinked id=hello command=tg-hi") {
		t.Fatal(a)
	}
}

func TestUnlinkRemovesOnlyItsOwnLinks(t *testing.T) {
	c := newCase(t)
	os.Symlink("/elsewhere/tg-hi", filepath.Join(c.w.Bin, "tg-hi"))
	os.WriteFile(filepath.Join(c.w.Bin, "tg-hello"), []byte("x"), 0o644)
	if got := pluginapply.UnlinkCommands("hello", []string{"tg-hi", "tg-hello", "../etc", ""}, c.w.Bin, c.w.Root); len(got) != 0 {
		t.Fatal(got)
	}
	if c.readlink(filepath.Join(c.w.Bin, "tg-hi")) == "" || !exists(filepath.Join(c.w.Bin, "tg-hello")) {
		t.Fatal(listDir(c.w.Bin))
	}
}

func TestAnAgentFileAnotherPluginWritesIsRefused(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	c.install("1.0.0", false)
	st := c.state()
	st.SetStrings("agent_paths", "other", []string{".claude/commands/hello.md"})
	st["installed"]["other"] = map[string]any{"version": "1.0.0"}
	plugins.WriteState(st, c.w.State)
	b, _ := os.ReadFile(c.conf)
	os.WriteFile(c.conf, []byte(strings.Replace(string(b), "on = []", `on = ["other"]`, 1)), 0o644)
	c.mustOp("plugins_on", "id", "hello", "on", true)
	if !strings.Contains(c.jobError(), "another plugin writes ~/.claude/commands/hello.md") {
		t.Fatal(c.jobError())
	}
	if len(listDir(c.w.Bin)) != 0 {
		t.Fatal(listDir(c.w.Bin))
	}
}

func TestTemplates(t *testing.T) {
	got, err := pluginapply.Fill("a {{agents}} {{ person }}", map[string]string{"agents": "x", "person": "y"})
	if err != nil || got != "a x y" {
		t.Fatal(got, err)
	}
	if _, err := pluginapply.Fill("{{secret}}", nil); err == nil || !strings.Contains(err.Error(), "unknown template variable") {
		t.Fatal(err)
	}
	v := pluginapply.TemplateValues([]string{"claude"}, "pat\n@x", map[string]any{"t": "a\x1b[31mb", "b": true})
	if v["person"] != "pat @x" || v["settings.t"] != "a [31mb" || v["settings.b"] != "true" {
		t.Fatal(v)
	}
}

// A requested plugin is offered (version and commit), never installed by the daily check.
func TestARequestWaitsForAnAdmin(t *testing.T) {
	c := newCase(t)
	if err := pluginjob.Request(c.w, "hello", c.src.URL, true, "migration 0001"); err != nil {
		t.Fatal(err)
	}
	var said []string
	say := func(s string) { said = append(said, s) }
	if _, err := pluginjob.Daily(c.h, c.w, say); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(said, " "), "has no release of it that this Tiny Guy can run yet") {
		t.Fatal(said)
	}
	commit := c.src.Release("1.0.0", "", nil)
	said = nil
	pluginjob.Daily(c.h, c.w, say)
	if !strings.Contains(strings.Join(said, " "), "install it in Settings → Plugins (1.0.0, commit "+commit[:12]+")") {
		t.Fatal(said)
	}
	if len(c.state()["installed"]) != 0 {
		t.Fatal("installed")
	}
	reqs := c.mustOp("plugins_list")["requests"].([]any)
	r := reqs[0].(map[string]any)
	if len(reqs) != 1 || r["id"] != "hello" || r["version"] != "1.0.0" || r["commit"] != commit || r["on"] != true || r["expired"] != false {
		t.Fatal(reqs)
	}
	c.mustOp("plugins_install", "id", "hello", "source", c.src.URL, "version", "1.0.0", "commit", commit)
	c.jobOK()
	if len(c.state()["pending"]) != 0 || !reflect.DeepEqual(c.config().Plugins.On, []string{"hello"}) {
		t.Fatal(c.state()["pending"], c.config().Plugins.On)
	}
}

// Plugins are installed only by an admin's click: the daily check only offers a requested
// plugin, whatever [upgrade] auto says.
func TestAutomaticUpgradesDontInstallPlugins(t *testing.T) {
	c := newCase(t)
	pluginjob.Request(c.w, "hello", c.src.URL, true, "migration 0001")
	commit := c.src.Release("1.0.0", "", nil)
	b, _ := os.ReadFile(c.conf)
	os.WriteFile(c.conf, append(b, []byte("\n[upgrade]\nauto = true\n")...), 0o644)
	*c.audit = nil
	var said []string
	pluginjob.Daily(c.h, c.w, func(s string) { said = append(said, s) })
	if !strings.Contains(strings.Join(said, " "), "install it in Settings → Plugins (1.0.0, commit "+commit[:12]+")") {
		t.Fatal(said)
	}
	if len(c.state()["installed"]) != 0 || strings.Contains(strings.Join(*c.audit, " "), "install") ||
		exists(filepath.Join(c.w.Bin, "tg-hello")) {
		t.Fatal("installed", *c.audit)
	}
}

func TestARequestExpires(t *testing.T) {
	c := newCase(t)
	pluginjob.Request(c.w, "hello", c.src.URL, true, "installer")
	st := c.state()
	plugins.AsMap(st["pending"]["hello"])["since"] = time.Now().Unix() - 31*86400
	plugins.WriteState(st, c.w.State)
	c.src.Release("1.0.0", "", nil)
	var said []string
	pluginjob.Daily(c.h, c.w, func(s string) { said = append(said, s) })
	if !strings.Contains(strings.Join(said, " "), "the request has expired") || len(c.state()["installed"]) != 0 {
		t.Fatal(said)
	}
	if c.mustOp("plugins_list")["requests"].([]any)[0].(map[string]any)["expired"] != true {
		t.Fatal("not expired")
	}
}

func TestTheJobsOutputNamesNoOne(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	c.install("1.0.0", true)
	out := plugins.Str(c.job()["output"])
	if !strings.Contains(out, "hello files: written or checked for 1 person(s)") || strings.Contains(out, "pat@example.com") {
		t.Fatal(out)
	}
}
