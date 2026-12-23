package agentops

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/agentjob"
	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pluginjob"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/users"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	os.Setenv("TINYGUY_UPGRADE_STATE", filepath.Join(testenv.Root, "upgrade.json"))
	agents.NPMPrefix = filepath.Join(testenv.Root, "npm")
	agents.VersionsPath = filepath.Join(testenv.Root, "agents-versions.json")
	agents.GuidePath = filepath.Join(testenv.Root, "claude-code", "CLAUDE.md")
	agentjob.State = filepath.Join(testenv.Root, "agents-apply.json")
	agentjob.Pending = filepath.Join(testenv.Root, "agents-apply.pending")
	agentjob.AccountExists = func(string) bool { return true }
	AccountExists = func(string) bool { return true }
	agentjob.Machine = func(c *config.Config, check bool, say func(string)) int { say("ok Codex CLI (off)"); return 0 }
	agentjob.UnitActive = func() bool { return false }
	code := m.Run()
	done()
	os.Exit(code)
}

var (
	admin  = helper.Request{"actor": "alice@example.com", "role": "admin"}
	member = helper.Request{"actor": "pat@example.com", "role": "member"}
)

const text = "# This machine\ndomain = \"example.com\"\n\n[dns]\nprovider = \"digitalocean\"\n"

type fix struct {
	t        *testing.T
	root     string
	conf     string
	h        *helper.Helper
	audits   []string
	listsDir string
}

// newFix is the Python tests' HelperCase: a machine config, pat (active), a dry-run helper.
func newFix(t *testing.T) *fix {
	root := t.TempDir()
	f := &fix{t: t, root: root, conf: filepath.Join(root, "config.toml"), listsDir: filepath.Join(root, "lists")}
	f.write(text)
	reg := &users.Registry{Path: filepath.Join(root, "users.json"), Users: []*users.User{
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	h := helper.New()
	h.LoadConfig = func() (*config.Config, error) {
		return config.LoadWith(config.LoadOptions{Path: f.conf, CatalogD: filepath.Join(root, "catalog.d")})
	}
	h.RegistryPath, h.DryRun, h.DNSWrites = reg.Path, true, true
	h.DNSConfig, h.DNSEnv, h.DNSLegacy = f.conf, filepath.Join(root, "dns.env"), filepath.Join(root, "do.env")
	h.DNSState, h.MailEnv = filepath.Join(root, "dns-apply.json"), filepath.Join(root, "mail.env")
	h.AgentsState, h.AgentsVersions = filepath.Join(root, "agents.json"), filepath.Join(root, "agents-versions.json")
	h.ListsDir, h.CatalogD = f.listsDir, filepath.Join(root, "catalog.d")
	h.HomeOf = func(string) (string, error) { return filepath.Join(root, "home"), nil }
	f.h = h
	t.Cleanup(audit.Capture(func(l string) { f.audits = append(f.audits, l) }))
	h.PluginWhere = &pluginjob.Where{Root: filepath.Join(root, "plugins"), State: filepath.Join(root, "plugins.json"),
		Index: filepath.Join(root, "index.json"), Cache: filepath.Join(root, "cache"), Bin: filepath.Join(root, "bin"),
		Job: filepath.Join(root, "plugins-job.json")}
	return f
}

func (f *fix) write(s string) {
	if err := os.WriteFile(f.conf, []byte(s), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fix) read() string {
	b, _ := os.ReadFile(f.conf)
	return string(b)
}

func (f *fix) config() *config.Config {
	c, err := f.h.Config()
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

// give is unix's list: a copy of acme/<name> for each name.
func (f *fix) give(unix string, names ...string) {
	l := lists.PersonalList{Unix: unix}
	for _, n := range names {
		l.Copies = append(l.Copies, config.Project{Name: n, Repo: "acme/" + n, Label: n})
	}
	if _, err := lists.Save(l, f.listsDir); err != nil {
		f.t.Fatal(err)
	}
}

func req(parts ...helper.Request) helper.Request {
	out := helper.Request{}
	for _, p := range parts {
		for k, v := range p {
			out[k] = v
		}
	}
	return out
}

// ok runs a request that must succeed and returns its answer as plain JSON values.
func (f *fix) ok(r helper.Request) map[string]any {
	f.t.Helper()
	resp, err := f.h.Handle(r)
	if err != nil {
		f.t.Fatalf("%v: %v", r, err)
	}
	return plain(f.t, resp)
}

func plain(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	json.Unmarshal(b, &out)
	return out
}

// refusedBy runs a request that must be refused and returns the message.
func (f *fix) refusedBy(r helper.Request) string {
	f.t.Helper()
	_, err := f.h.Handle(r)
	rf, ok := refused.As(err)
	if !ok {
		f.t.Fatalf("%v: not refused: %v", r, err)
	}
	return rf.Msg
}

var set = helper.Request{"claude": true, "codex": false, "grok": true, "agy": true}

// ------------------------------------------------------------------ the Agents tab

func TestAgentsAdminsOnly(t *testing.T) {
	f := newFix(t)
	for _, who := range []helper.Request{member, {"actor": "", "role": "admin"}, {"actor": "x@example.com", "role": "invited"}} {
		for _, op := range []string{"agents_set", "agents_get"} {
			f.refusedBy(req(helper.Request{"op": op}, who, set))
		}
	}
	if f.read() != text {
		t.Fatal(f.read())
	}
}

func TestAgentsSetValidation(t *testing.T) {
	f := newFix(t)
	for _, bad := range []helper.Request{{"agy": "yes"}, {"grok": nil}, {"codex": 1}} {
		f.refusedBy(req(helper.Request{"op": "agents_set"}, admin, set, bad))
	}
	if f.read() != text || len(f.audits) != 0 {
		t.Fatal(f.read(), f.audits)
	}
}

func TestAgentsSetWritesTheTableAndKeepsACopy(t *testing.T) {
	f := newFix(t)
	r := f.ok(req(helper.Request{"op": "agents_set"}, admin, set))
	want := map[string]any{"ok": true, "claude": true, "codex": false, "grok": true, "agy": true, "auto_update": false, "guide": true, "changed": true}
	if !reflect.DeepEqual(r, want) {
		t.Fatal(r)
	}
	if got := f.read(); got != text+"\n[agents]\ncodex = false\ngrok = true\nagy = true\nauto_update = false\n" {
		t.Fatal(got)
	}
	bak := f.conf + ".bak"
	if b, _ := os.ReadFile(bak); string(b) != text {
		t.Fatal(string(b))
	}
	if st, _ := os.Stat(bak); st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
	if !strings.Contains(strings.Join(f.audits, " "), "agents set claude=true codex=false grok=true agy=true auto_update=false") {
		t.Fatal(f.audits)
	}
	g := f.ok(req(helper.Request{"op": "agents_get"}, admin))
	var got [][2]any
	for _, a := range g["agents"].([]any) {
		m := a.(map[string]any)
		got = append(got, [2]any{m["id"], m["on"]})
	}
	if !reflect.DeepEqual(got, [][2]any{{"claude", true}, {"codex", false}, {"grok", true}, {"agy", true}}) {
		t.Fatal(got)
	}
	if _, ok := g["messaging"]; ok {
		t.Fatal(g)
	}
}

func TestAgentsSetTheMachinePage(t *testing.T) {
	f := newFix(t)
	f.ok(req(helper.Request{"op": "agents_set"}, admin, set, helper.Request{"guide": false}))
	if !strings.Contains(f.read(), "guide = false\n") {
		t.Fatal(f.read())
	}
	g := f.ok(req(helper.Request{"op": "agents_get"}, admin))
	if g["guide"] != false || !strings.HasPrefix(g["guide_text"].(string), "# This machine runs Tiny Guy") || g["guide_foreign"] != false {
		t.Fatal(g)
	}
	// a request that doesn't name it leaves it as it is; on is the default and isn't written
	f.ok(req(helper.Request{"op": "agents_set"}, admin, set))
	if !strings.Contains(f.read(), "guide = false\n") {
		t.Fatal(f.read())
	}
	f.ok(req(helper.Request{"op": "agents_set"}, admin, set, helper.Request{"guide": true}))
	if strings.Contains(f.read(), "guide") {
		t.Fatal(f.read())
	}
	f.refusedBy(req(helper.Request{"op": "agents_set"}, admin, set, helper.Request{"guide": "yes"}))
}

func TestAgentsSetRefusedWhileAJobRuns(t *testing.T) {
	f := newFix(t)
	agentjob.WriteState(map[string]any{"running": true}, filepath.Join(f.root, "agents.json"))
	f.refusedBy(req(helper.Request{"op": "agents_set"}, admin, set))
}

func TestTheEarlierNameIsShownUntilRenamed(t *testing.T) {
	f := newFix(t)
	f.write(text + "\n[agents]\ngemini = true\n")
	g := f.ok(req(helper.Request{"op": "agents_get"}, admin))
	if !reflect.DeepEqual(g["legacy_keys"], []any{"gemini"}) || !g["agents"].([]any)[3].(map[string]any)["on"].(bool) {
		t.Fatal(g)
	}
	// (`render check`'s note is the render unit's test.)
	// Save writes the table in this release's names
	f.ok(req(helper.Request{"op": "agents_set"}, admin, helper.Request{"codex": false, "grok": false, "agy": true}))
	if strings.Contains(f.read(), "gemini") {
		t.Fatal(f.read())
	}
	if g := f.ok(req(helper.Request{"op": "agents_get"}, admin)); !reflect.DeepEqual(g["legacy_keys"], []any{}) {
		t.Fatal(g)
	}
}

func TestStatusAndSession(t *testing.T) {
	f := newFix(t)
	f.write(text + "\n[agents]\ncodex = true\n")
	f.give("pat", "web")
	r := f.ok(helper.Request{"op": "agents_status", "login": "pat@example.com"})
	var ids []any
	for _, a := range r["agents"].([]any) {
		ids = append(ids, a.(map[string]any)["id"])
	}
	if !reflect.DeepEqual(ids, []any{"claude", "codex"}) {
		t.Fatal(r)
	}
	f.refusedBy(helper.Request{"op": "agents_status", "login": "nobody@example.com"})
	if s := f.ok(helper.Request{"op": "agents_session", "login": "pat@example.com", "name": "web"}); s["session"] != "claude-web" {
		t.Fatal(s)
	}
}

// fakeRunAs answers provision.u_kinds with kinds(path) and runs every other function
// inline; each call is recorded.
type runAsCall struct {
	unix, fn string
	args     []any
}

func fakeRunAs(t *testing.T, kinds func(string) string, calls *[]runAsCall) {
	saved := person.RunAs
	t.Cleanup(func() { person.RunAs = saved })
	person.RunAs = func(unix, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
		*calls = append(*calls, runAsCall{unix, fn, args})
		if fn == "provision.u_kinds" {
			out := []string{}
			for _, p := range args[0].([]string) {
				out = append(out, kinds(p))
			}
			return json.Marshal(out)
		}
		return person.Inline(unix, fn, args, timeout)
	}
}

func TestStatusSaysWhatIsInstalled(t *testing.T) {
	f := newFix(t)
	f.write(text + "\n[agents]\ncodex = true\ngrok = true\nagy = true\n")
	r := f.ok(helper.Request{"op": "agents_status", "login": "pat@example.com"}) // dry run: all installed
	if r["installing"] != false {
		t.Fatal(r)
	}
	for _, a := range r["agents"].([]any) {
		if a.(map[string]any)["installed"] != true {
			t.Fatal(r)
		}
	}
	f.h.DryRun = false
	home := filepath.Join(f.root, "home")
	os.MkdirAll(filepath.Join(home, ".claude"), 0o755)
	os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte("{}"), 0o600)
	prefix := filepath.Join(f.root, "npm")
	os.MkdirAll(filepath.Join(prefix, "bin"), 0o755)
	saved := agents.NPMPrefix
	agents.NPMPrefix = prefix
	defer func() { agents.NPMPrefix = saved }()
	var calls []runAsCall
	fakeRunAs(t, func(p string) string {
		if strings.HasSuffix(p, ".local/bin/claude") {
			return "file" // claude there; grok and agy not yet
		}
		return ""
	}, &calls)
	agentjob.WriteState(map[string]any{"running": true}, f.h.AgentsState)
	agentjob.UnitActive = func() bool { return true }
	defer func() { agentjob.UnitActive = func() bool { return false } }()
	r = f.ok(helper.Request{"op": "agents_status", "login": "pat@example.com"})
	if r["installing"] != true {
		t.Fatal(r)
	}
	got := map[string][2]any{}
	for _, a := range r["agents"].([]any) {
		m := a.(map[string]any)
		got[m["id"].(string)] = [2]any{m["installed"], m["signed_in"]}
	}
	if !reflect.DeepEqual(got, map[string][2]any{"claude": {true, true}, "codex": {false, false}, "grok": {false, false}, "agy": {false, false}}) {
		t.Fatal(got)
	}
	var kinds []any
	for _, c := range calls {
		if c.unix != "pat" {
			t.Fatal(c)
		}
		if c.fn == "provision.u_kinds" {
			kinds = c.args
		}
	}
	want := []string{filepath.Join(home, ".local/bin/claude"), filepath.Join(home, ".grok/bin/grok"), filepath.Join(home, ".local/bin/agy")}
	if !reflect.DeepEqual(kinds, []any{want}) {
		t.Fatal(kinds)
	}
	os.WriteFile(filepath.Join(prefix, "bin", "codex"), nil, 0o755)
	r = f.ok(helper.Request{"op": "agents_status", "login": "pat@example.com"})
	if r["agents"].([]any)[1].(map[string]any)["installed"] != true {
		t.Fatal(r)
	}
	for _, name := range []string{"nope", "../web", ""} {
		f.refusedBy(helper.Request{"op": "agents_session", "login": "pat@example.com", "name": name})
	}
	// the pause switch is the messaging plugin's
	f.refusedBy(helper.Request{"op": "agents_pause", "login": "pat@example.com", "name": "web", "paused": true})
}

// ------------------------------------------------------------------ the agents job

func TestAgentJobRunsForEachPerson(t *testing.T) {
	f := newFix(t)
	state := filepath.Join(f.root, "job.json")
	st, err := agentjob.Run(f.h, f.config(), state, "apply", true)
	if err != nil {
		t.Fatal(err)
	}
	if st.Running || st.Error != "" {
		t.Fatal(st)
	}
	for _, want := range []string{"pat@example.com: Grok Build removed", "pat@example.com: agy removed",
		"pat@example.com: plugin files: 0 plugin(s)"} {
		if !strings.Contains(st.Output, want) {
			t.Fatal(st.Output)
		}
	}
	if agentjob.ReadState(state)["output"] != st.Output {
		t.Fatal(agentjob.ReadState(state))
	}
}

func TestAgentJobAFailureIsReported(t *testing.T) {
	f := newFix(t)
	saved := agentjob.Hooks.EnsurePersonAgents
	agentjob.Hooks.EnsurePersonAgents = func(*helper.Helper, *users.User, *config.Config) ([]string, error) {
		return nil, &person.Error{Msg: "\x1b[31mboom\x1b[0m"}
	}
	defer func() { agentjob.Hooks.EnsurePersonAgents = saved }()
	st, _ := agentjob.Run(f.h, f.config(), filepath.Join(f.root, "job.json"), "apply", true)
	if !strings.Contains(st.Error, "1 step(s)") || !strings.Contains(st.Output, "pat@example.com: NOT OK: boom") ||
		strings.Contains(st.Output, "\x1b") {
		t.Fatal(st)
	}
}

func TestUpdateSettingsWrittenAsThePerson(t *testing.T) {
	h := helper.New()
	h.HomeOf = func(string) (string, error) { return "/home/pat", nil }
	var calls []runAsCall
	saved := person.RunAs
	defer func() { person.RunAs = saved }()
	person.RunAs = func(unix, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
		calls = append(calls, runAsCall{unix, fn, args})
		return json.RawMessage(`{"written": [".codex/config.toml"], "removed": [], "kept": []}`), nil
	}
	c := &config.Config{Agents: config.AgentsConfig{Claude: true, Codex: true}}
	u := &users.User{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"}
	got, err := SyncUpdateSettings(h, u, c)
	if err != nil || !strings.Contains(got, "turned off in ~/.codex/config.toml") {
		t.Fatal(got, err)
	}
	if !reflect.DeepEqual(calls, []runAsCall{{"pat", "agents.u_update_settings", []any{"/home/pat", []string{"codex"}}}}) {
		t.Fatal(calls)
	}
}

// ------------------------------------------------------------------ versions and updates

func updateFix(t *testing.T) *fix {
	f := newFix(t)
	f.write(text + "\n[agents]\nagy = true\ncodex = false\ngrok = true\n")
	f.h.FetchLatest = func(a *agents.Agent) (string, error) {
		return map[string]string{"agy": "99.0.0", "codex": "99.1.0", "grok": "99.2.0"}[a.ID], nil
	}
	return f
}

func (f *fix) update(kw helper.Request) (map[string]any, error) {
	resp, err := f.h.Handle(req(helper.Request{"op": "agents_update"}, admin, kw))
	if err != nil {
		return nil, err
	}
	return plain(f.t, resp), nil
}

func TestUpdateAdminsOnly(t *testing.T) {
	f := updateFix(t)
	before := f.read()
	for _, who := range []helper.Request{member, {"actor": "", "role": "admin"}} {
		for _, op := range []string{"agents_update", "agents_check"} {
			f.refusedBy(req(helper.Request{"op": op, "agent": "grok"}, who))
		}
	}
	if f.read() != before {
		t.Fatal(f.read())
	}
}

func TestUpdateValidation(t *testing.T) {
	f := updateFix(t)
	before := f.read()
	for _, kw := range []helper.Request{{"agent": "claude"}, {"agent": "codex"}, {"agent": "nope"}, {"agent": "gemini"},
		{"version": "1.2.3"}, {"agent": "grok", "version": "latest"}, {"agent": "grok", "version": "1.2.3 x"},
		{"agent": "grok", "version": "0.0.1"}, {"agent": []any{"grok"}}, {"agent": "grok", "version": 3},
		{"agent": "agy", "version": "99.5.0"}} { // its installer takes no version
		if _, err := f.update(kw); err == nil {
			t.Error(kw)
		} else if _, ok := refused.As(err); !ok {
			t.Error(kw, err)
		}
	}
	if f.read() != before || len(f.audits) != 0 {
		t.Fatal(f.audits)
	}
}

func TestUpdateOneAgentAGivenVersion(t *testing.T) {
	f := updateFix(t)
	r, err := f.update(helper.Request{"agent": "grok", "version": "99.5.0"})
	if err != nil || !reflect.DeepEqual(r["versions"], map[string]any{"grok": "99.5.0"}) {
		t.Fatal(r, err)
	}
	a := f.config().Agents
	if a.GrokVersion != "99.5.0" || a.AgyVersion != "" || !a.Agy || !a.Grok {
		t.Fatal(a)
	}
	r, _ = f.update(helper.Request{"agent": "agy"}) // the newest: allowed
	if !reflect.DeepEqual(r["versions"], map[string]any{"agy": "99.0.0"}) {
		t.Fatal(r)
	}
	if _, err := os.Stat(f.conf + ".bak"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(f.audits, " "), "agents update") {
		t.Fatal(f.audits)
	}
}

func TestUpdateAllTurnedOnAgentsAtTheirNewest(t *testing.T) {
	f := updateFix(t)
	r, _ := f.update(helper.Request{})
	if b, _ := json.Marshal(r["versions"]); string(b) != `{"agy":"99.0.0","grok":"99.2.0"}` {
		t.Fatal(r)
	}
	if got := f.config().Agents.Versions(); !reflect.DeepEqual(got, map[string]string{"codex_version": "", "grok_version": "99.2.0", "agy_version": "99.0.0"}) {
		t.Fatal(got)
	}
	// Save keeps the chosen versions, and auto_update when the request leaves it out
	f.ok(req(helper.Request{"op": "agents_set", "agy": true, "codex": true, "grok": true, "auto_update": true}, admin))
	f.ok(req(helper.Request{"op": "agents_set", "agy": true, "codex": true, "grok": true}, admin))
	a := f.config().Agents
	if a.AgyVersion != "99.0.0" || a.GrokVersion != "99.2.0" || !a.AutoUpdate || !a.Codex {
		t.Fatal(a)
	}
}

func TestUpdateOrderOfVersions(t *testing.T) {
	f := updateFix(t)
	resp, err := f.h.Handle(req(helper.Request{"op": "agents_update"}, admin))
	if err != nil {
		t.Fatal(err)
	}
	if s := pyjson.String(resp); !strings.Contains(s, `"versions": {"grok": "99.2.0", "agy": "99.0.0"}`) {
		t.Fatal(s)
	}
}

func TestUpdateNewestOlderThanThePinIsSkipped(t *testing.T) {
	f := updateFix(t)
	f.h.FetchLatest = func(a *agents.Agent) (string, error) { return "0.0.1", nil }
	r, _ := f.update(helper.Request{})
	if !reflect.DeepEqual(r["versions"], map[string]any{}) || len(r["notes"].([]any)) != 2 {
		t.Fatal(r)
	}
}

func TestUpdateRefusedWhileAJobRuns(t *testing.T) {
	f := updateFix(t)
	agentjob.WriteState(map[string]any{"running": true}, filepath.Join(f.root, "agents.json"))
	if _, err := f.update(helper.Request{"agent": "grok"}); err == nil {
		t.Fatal("not refused")
	}
}

func TestGetShowsVersions(t *testing.T) {
	f := updateFix(t)
	agents.WriteVersions(map[string]any{"checked": 1, "agents": map[string]any{"agy": map[string]any{"latest": "99.0.0", "update": true}}},
		f.h.AgentsVersions)
	g := f.ok(req(helper.Request{"op": "agents_get"}, admin))
	if g["versions"].(map[string]any)["agents"].(map[string]any)["agy"].(map[string]any)["latest"] != "99.0.0" || g["auto_update"] != false {
		t.Fatal(g)
	}
	var agy map[string]any
	for _, a := range g["agents"].([]any) {
		if a.(map[string]any)["id"] == "agy" {
			agy = a.(map[string]any)
		}
		if a.(map[string]any)["id"] == "gemini" {
			t.Fatal(g)
		}
	}
	if agy["wanted"] != agents.Agents["agy"].Version || agy["exact"] != false || agy["install"] != "person" ||
		agy["label"] != "agy" || agy["full_label"] != "agy (Antigravity CLI)" ||
		!strings.Contains(agy["own_update_setting"].(string), "AGY_CLI_DISABLE_AUTO_UPDATE") {
		t.Fatal(agy)
	}
}

func versionCheck(entries map[string][2]any) agents.VersionCheck {
	st := agents.VersionCheck{Agents: map[string]*agents.AgentVersions{}}
	for id, e := range entries {
		st.Agents[id] = &agents.AgentVersions{Latest: e[0].(string), Update: e[1].(bool)}
	}
	return st
}

func TestAutoUpdate(t *testing.T) {
	f := updateFix(t)
	st := versionCheck(map[string][2]any{"agy": {"99.0.0", true}, "grok": {"99.2.0", true}, "codex": {"1.2.3; x", true}})
	var kinds []string
	saved := RunJob
	defer func() { RunJob = saved }()
	RunJob = func(h *helper.Helper, c *config.Config, state, kind string, recheck bool) (*agentjob.Job, error) {
		kinds = append(kinds, kind)
		return &agentjob.Job{}, nil
	}
	AutoUpdateAgents(f.h, st, func(string) {})
	if !reflect.DeepEqual(kinds, []string{"auto"}) {
		t.Fatal(kinds)
	}
	if got := f.config().Agents.Versions(); !reflect.DeepEqual(got, map[string]string{"codex_version": "", "grok_version": "99.2.0", "agy_version": "99.0.0"}) {
		t.Fatal(got)
	}
	if job, _ := AutoUpdateAgents(f.h, agents.VersionCheck{}, func(string) {}); job != nil || len(kinds) != 1 {
		t.Fatal(job, kinds)
	}
}

func TestDailyInstallsOnlyWithAutoUpdate(t *testing.T) {
	f := newFix(t)
	st := versionCheck(map[string][2]any{"agy": {"99.0.0", true}})
	savedCheck, savedAuto := agentjob.Hooks.CheckVersions, agentjob.Hooks.AutoUpdate
	defer func() { agentjob.Hooks.CheckVersions, agentjob.Hooks.AutoUpdate = savedCheck, savedAuto }()
	agentjob.Hooks.CheckVersions = func(*helper.Helper, *config.Config) (agents.VersionCheck, error) { return st, nil }
	for _, c := range []struct {
		auto  string
		calls int
	}{{"false", 0}, {"true", 1}} {
		calls := 0
		agentjob.Hooks.AutoUpdate = func(*helper.Helper, agents.VersionCheck, func(string)) (*agentjob.Job, error) {
			calls++
			return nil, nil
		}
		f.write(text + "\n[agents]\nagy = true\nauto_update = " + c.auto + "\n")
		agentjob.Daily(f.h, f.config(), func(string) {})
		if calls != c.calls {
			t.Error(c.auto, calls)
		}
	}
}

func TestJobRecordsWhatItInstalled(t *testing.T) {
	f := newFix(t)
	f.write(text + "\n[agents]\ngrok = true\ngrok_version = \"99.2.0\"\n")
	st, err := agentjob.Run(f.h, f.config(), filepath.Join(f.root, "job.json"), "update", true)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(st.Installed); st.Kind != "update" || string(b) != `{"grok":"99.2.0"}` {
		t.Fatal(st)
	}
	for _, want := range []string{"pat@example.com: Grok Build 99.2.0 ready", "pat@example.com: agents' own update checks: turned off for grok"} {
		if !strings.Contains(st.Output, want) {
			t.Fatal(st.Output)
		}
	}
}

// ------------------------------------------------------------------ closing a window

type asUserCall struct {
	args []string
	opts person.Opts
}

func fakeAsUser(t *testing.T, fn func(args []string, o person.Opts) person.Result) *[]asUserCall {
	calls := &[]asUserCall{}
	saved := person.AsUser
	t.Cleanup(func() { person.AsUser = saved })
	person.AsUser = func(unix string, args []string, o person.Opts) (person.Result, error) {
		if unix != "pat" {
			t.Fatalf("as %s", unix)
		}
		*calls = append(*calls, asUserCall{args, o})
		return fn(args, o), nil
	}
	return calls
}

func closeFix(t *testing.T) *fix {
	f := newFix(t)
	f.write(text + "\n[agents]\nagy = true\ncodex = true\n")
	f.give("pat", "web")
	return f
}

func (f *fix) runClose(agent string, rcActive bool, stopRC int) (map[string]any, []asUserCall, error) {
	calls := fakeAsUser(f.t, func(args []string, o person.Opts) person.Result {
		if len(args) > 1 && args[0] == "systemctl" && args[1] == "--user" {
			if rcActive {
				return person.Result{Code: 0}
			}
			return person.Result{Code: 3}
		}
		return person.Result{Code: stopRC, Stderr: "no such window"}
	})
	f.h.DryRun = false
	resp, err := f.h.Handle(helper.Request{"op": "agents_close", "login": "pat@example.com", "name": "web", "agent": agent})
	if err != nil {
		return nil, *calls, err
	}
	return plain(f.t, resp), *calls, nil
}

func TestCloseThatAgentsWindowOnly(t *testing.T) {
	f := closeFix(t)
	r, calls, err := f.runClose("agy", false, 0)
	if err != nil || !reflect.DeepEqual(r, map[string]any{"ok": true}) {
		t.Fatal(r, err)
	}
	stop := calls[len(calls)-1].args
	if !strings.HasSuffix(stop[0], "bin/agent-window") || !reflect.DeepEqual(stop[1:], []string{"stop", "claude-web", "agy"}) {
		t.Fatal(stop)
	}
	for _, c := range calls {
		if c.args[0] == "systemctl" {
			t.Fatal("only Claude checks Remote Control")
		}
	}
}

func TestCloseClaudeWithRemoteControlOnIsKept(t *testing.T) {
	f := closeFix(t)
	_, _, err := f.runClose("claude", true, 0)
	if r, ok := refused.As(err); !ok || !strings.Contains(r.Msg, "Remote Control") {
		t.Fatal(err)
	}
	if r, _, err := f.runClose("claude", false, 0); err != nil || r["ok"] != true {
		t.Fatal(r, err)
	}
}

func TestCloseRefusals(t *testing.T) {
	f := closeFix(t)
	for _, agent := range []string{"", "bash", "../x", "Antigravity", "gemini"} {
		f.refusedBy(helper.Request{"op": "agents_close", "login": "pat@example.com", "name": "web", "agent": agent})
	}
	f.refusedBy(helper.Request{"op": "agents_close", "login": "pat@example.com", "name": "no-such-copy", "agent": "agy"})
	f.refusedBy(helper.Request{"op": "agents_close", "login": "stranger@example.com", "name": "web", "agent": "agy"})
	if _, _, err := f.runClose("codex", false, 1); err == nil { // agent-window failed
		t.Fatal("not refused")
	} else if r, _ := refused.As(err); r.Msg != "couldn't close it: no such window" {
		t.Fatal(r.Msg)
	}
}

// ------------------------------------------------------------------ sign-in links

const link = "https://accounts.google.com/o/oauth2/auth?access_type=offline&client_id=1071-x.apps.googleusercontent.com" +
	"&code_challenge=CK0uerJb96nKkH1uqrME7OJ5&scope=https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fcloud-platform+openid" +
	"&state=ip6H-uIxOXFivWLQAHWARA"

func agyScreen() string {
	var lines []string
	for i := 0; i < len(link); i += 60 {
		lines = append(lines, " "+link[i:min(i+60, len(link))])
	}
	return "Your browser should open automatically. If not:\n\n" + strings.Join(lines, "\n") + "\n\nauthorization code..."
}

func (f *fix) signin(agent, windows, screen string, captureRC int) (map[string]any, []asUserCall, error) {
	calls := fakeAsUser(f.t, func(args []string, o person.Opts) person.Result {
		if args[1] == "list-windows" {
			return person.Result{Code: 0, Stdout: windows}
		}
		return person.Result{Code: captureRC, Stdout: screen}
	})
	f.h.DryRun = false
	resp, err := f.h.Handle(helper.Request{"op": "agents_signin_link", "login": "pat@example.com", "agent": agent})
	if err != nil {
		return nil, *calls, err
	}
	return plain(f.t, resp), *calls, nil
}

func TestSigninLinkNamedAgent(t *testing.T) {
	f := newFix(t)
	r, calls, _ := f.signin("agy", "0 bash\n1 signin-agy\n", agyScreen(), 0)
	if !reflect.DeepEqual(r, map[string]any{"ok": true, "agent": "agy", "link": link}) {
		t.Fatal(r)
	}
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].args, []string{"tmux", "capture-pane", "-p", "-S", "-300", "-t", "=home:=signin-agy"}) {
		t.Fatal(calls)
	}
}

func TestSigninLinkMyTerminal(t *testing.T) {
	f := newFix(t)
	r, calls, _ := f.signin("", "0 bash\n1 signin-agy\n", agyScreen(), 0)
	if !reflect.DeepEqual(r, map[string]any{"ok": true, "agent": "agy", "link": link}) {
		t.Fatal(r)
	}
	if last := calls[len(calls)-1].args; last[len(last)-1] != "=home:=signin-agy" {
		t.Fatal(last)
	}
	for _, windows := range []string{"1 bash\n0 signin-agy\n", "1 signin-../x\n", "1 signin-agy x\n", ""} {
		r, calls, _ := f.signin("", windows, agyScreen(), 0)
		if !reflect.DeepEqual(r, map[string]any{"ok": true, "agent": "", "link": ""}) || len(calls) != 1 {
			t.Fatal(windows, r, calls) // no screen read
		}
	}
}

func TestSigninLinkNoWindowOrNoLink(t *testing.T) {
	f := newFix(t)
	if r, _, _ := f.signin("codex", "", agyScreen(), 1); !reflect.DeepEqual(r, map[string]any{"ok": true, "agent": "codex", "link": ""}) {
		t.Fatal(r)
	}
	if r, _, _ := f.signin("agy", "", "Signing in to agy.\n", 0); !reflect.DeepEqual(r, map[string]any{"ok": true, "agent": "agy", "link": ""}) {
		t.Fatal(r)
	}
}

func TestSigninLinkRefusals(t *testing.T) {
	f := newFix(t)
	for _, agent := range []string{"../x", "Agy", "a b", strings.Repeat("x", 21)} {
		if _, _, err := f.signin(agent, "", "", 0); err == nil {
			t.Error(agent)
		}
	}
	f.refusedBy(helper.Request{"op": "agents_signin_link", "login": "stranger@example.com", "agent": "agy"})
}

// ------------------------------------------------------------------ folder trust

func TestFolderTrustHelper(t *testing.T) {
	f := newFix(t)
	l := lists.PersonalList{Unix: "pat", Copies: []config.Project{
		{Name: "web", Repo: "Org/web", Label: "web", Origin: "catalog", Added: 1},
		{Name: "m", Repo: "Me/m", Label: "m", Origin: "github", Added: 1}}}
	if _, err := lists.Save(l, f.listsDir); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Domain: "example.com", Agents: config.AgentsConfig{}}
	if got, _ := FolderTrust(f.h, "pat", c, nil); got != "folder trust: no turned-on agent keeps one" {
		t.Fatal(got)
	}
	c.Agents.Claude = true
	if got, _ := FolderTrust(f.h, "pat", c, nil); got != "folder trust: 1 folder(s) for Claude Code" {
		t.Fatal(got)
	}
	got, err := EnsurePersonAgents(f.h, &users.User{Login: "pat@example.com", Unix: "pat"}, c)
	if err != nil || !contains(got, "folder trust: 1 folder(s) for Claude Code") {
		t.Fatal(got, err)
	}
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------------ agent windows (the API's)

// fakeTmux is a person's tmux server: sessions of windows, each with a screen. A window
// given work changes its screen on each of that many looks after Enter, then stays the
// same.
type window struct {
	screen   string
	activity int64
	work     int
	endless  bool
	left     int
	typed    string
}

type fakeTmux struct {
	sessions map[string]map[string]*window
	order    map[string][]string
	calls    [][]string
	stdin    []string
	buffers  map[string]string
}

func newTmux() *fakeTmux {
	return &fakeTmux{sessions: map[string]map[string]*window{}, order: map[string][]string{}, buffers: map[string]string{}}
}

func (x *fakeTmux) window(session, name, screen string, activity int64, work int, endless bool) {
	if x.sessions[session] == nil {
		x.sessions[session] = map[string]*window{}
	}
	if _, ok := x.sessions[session][name]; !ok {
		x.order[session] = append(x.order[session], name)
	}
	x.sessions[session][name] = &window{screen: screen, activity: activity, work: work, endless: endless}
}

func argAfter(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func (x *fakeTmux) run(args []string, stdin *string) person.Result {
	x.calls = append(x.calls, args)
	in := ""
	if stdin != nil {
		in = *stdin
	}
	x.stdin = append(x.stdin, in)
	ok := func(out string) person.Result { return person.Result{Code: 0, Stdout: out} }
	bad := person.Result{Code: 1, Stderr: "can't find session"}
	switch args[0] {
	case "list-sessions":
		if len(x.sessions) == 0 {
			return bad
		}
		var b strings.Builder
		for s := range x.sessions {
			b.WriteString(s + "\n")
		}
		return ok(b.String())
	case "list-windows":
		s := strings.TrimPrefix(argAfter(args, "-t"), "=")
		ws, has := x.sessions[s]
		if !has {
			return bad
		}
		var b strings.Builder
		for _, n := range x.order[s] {
			b.WriteString(n + "\t" + itoa(ws[n].activity) + "\n")
		}
		return ok(b.String())
	case "capture-pane", "paste-buffer", "send-keys":
		s, n, _ := strings.Cut(argAfter(args, "-t"), ":")
		w := x.sessions[strings.TrimPrefix(s, "=")][strings.TrimPrefix(n, "=")]
		if w == nil {
			return bad
		}
		switch args[0] {
		case "paste-buffer":
			buf := argAfter(args, "-b")
			w.typed += x.buffers[buf]
			delete(x.buffers, buf)
			return ok("")
		case "send-keys":
			w.screen += "\n> " + w.typed
			w.typed, w.left = "", w.work
			return ok("")
		}
		if w.left > 0 || w.endless { // the agent at work: its screen changes each look
			w.left--
			w.screen += "\n."
		}
		if argAfter(args, "-S") != "" {
			return ok(w.screen + "\n\n\n")
		}
		return ok(w.screen)
	case "load-buffer":
		x.buffers[argAfter(args, "-b")] = in
		return ok("")
	case "delete-buffer":
		delete(x.buffers, argAfter(args, "-b"))
		return ok("")
	}
	panic("unexpected tmux " + strings.Join(args, " "))
}

func itoa(n int64) string { return pyjson.String(n) }

type clock struct{ t float64 }

type termFix struct {
	*fix
	tmux  *fakeTmux
	runs  [][]string
	clock *clock
}

func newTermFix(t *testing.T) *termFix {
	f := &termFix{fix: newFix(t), tmux: newTmux(), clock: &clock{100}}
	f.write(text + "\n[agents]\nagy = true\ncodex = true\n")
	f.give("pat", "web", "api")
	f.h.DryRun = false
	savedClock, savedSleep, savedNow, savedLinger := Clock, Sleep, Now, Linger
	t.Cleanup(func() { Clock, Sleep, Now, Linger = savedClock, savedSleep, savedNow, savedLinger })
	Clock = func() float64 { return f.clock.t }
	Sleep = func(d time.Duration) { f.clock.t += d.Seconds() }
	Now = func() int64 { return 1_000_030 }
	Linger = func(*helper.Helper, *users.User) error { return nil }
	saved := person.AsUser
	t.Cleanup(func() { person.AsUser = saved })
	person.AsUser = func(unix string, args []string, o person.Opts) (person.Result, error) {
		if unix != "pat" {
			t.Fatalf("as %s", unix)
		}
		if args[0] == "tmux" {
			return f.tmux.run(args[1:], o.Stdin), nil
		}
		f.runs = append(f.runs, args)
		for i, a := range args {
			if a == "start" && i > 0 && strings.HasSuffix(args[i-1], "bin/agent-window") {
				aw := args[i-1:]
				f.tmux.window(aw[2], aw[5], "", 1_000_000, 0, false)
			}
		}
		return person.Result{Code: 0}, nil
	}
	// copies cloned (a .git folder); agent programs: codex isn't installed (no npm program)
	var calls []runAsCall
	fakeRunAs(t, func(p string) string {
		if strings.HasSuffix(p, ".git") || strings.HasSuffix(p, "/projects/web") || strings.HasSuffix(p, "/projects/api") {
			return "dir"
		}
		return "file"
	}, &calls)
	return f
}

func TestAgentListTurnedOnAgentsWithRunningAndQuiet(t *testing.T) {
	f := newTermFix(t)
	f.tmux.window("claude-web", "claude", "", 1_000_000, 0, false)
	f.tmux.window("claude-web", "shell-x", "", 1_000_000, 0, false) // not an agent's window
	r := f.ok(helper.Request{"op": "agent_list", "login": "pat@example.com", "name": "web"})
	want := []any{
		map[string]any{"agent": "claude", "installed": true, "running": true, "quiet_for_seconds": float64(30)},
		map[string]any{"agent": "codex", "installed": false, "running": false, "quiet_for_seconds": nil},
		map[string]any{"agent": "agy", "installed": true, "running": false, "quiet_for_seconds": nil}}
	if !reflect.DeepEqual(r["agents"], want) {
		t.Fatal(r)
	}
	f.refusedBy(helper.Request{"op": "agent_list", "login": "pat@example.com", "name": "nope"})
}

func TestAgentStart(t *testing.T) {
	f := newTermFix(t)
	f.tmux.window("claude-api", "claude", "", 1_000_000, 0, false)
	r := f.ok(helper.Request{"op": "agent_start", "login": "pat@example.com", "name": "web", "agent": "agy"})
	if !reflect.DeepEqual(r, map[string]any{"ok": true, "agent": "agy", "started": true}) {
		t.Fatal(r)
	}
	args := f.runs[len(f.runs)-1]
	if !strings.HasSuffix(args[0], "bin/agent-window") ||
		!reflect.DeepEqual(args[1:], []string{"start", "claude-web", filepath.Join(f.root, "home", "projects", "web"), "web", "agy"}) {
		t.Fatal(args)
	}
	if f.tmux.sessions["claude-web"]["agy"] == nil || f.audits[len(f.audits)-1] != "agents start agy session=claude-web by=pat@example.com" {
		t.Fatal(f.audits)
	}
	// running already: nothing changes
	n := len(f.runs)
	if r := f.ok(helper.Request{"op": "agent_start", "login": "pat@example.com", "name": "web", "agent": "agy"}); r["started"] != false || len(f.runs) != n {
		t.Fatal(r)
	}
	f.refusedBy(helper.Request{"op": "agent_start", "login": "pat@example.com", "name": "web", "agent": "grok"}) // off here
	f.refusedBy(helper.Request{"op": "agent_start", "login": "pat@example.com", "name": "web", "agent": "bash"})
}

func TestAgentStartWithoutATmuxServerUsesTheirSystemd(t *testing.T) {
	f := newTermFix(t)
	f.ok(helper.Request{"op": "agent_start", "login": "pat@example.com", "name": "web", "agent": "claude"})
	args := f.runs[len(f.runs)-1]
	if !reflect.DeepEqual(args[:3], []string{"bash", "-c", AgentTmuxServer}) || !strings.HasSuffix(args[4], "bin/agent-window") {
		t.Fatal(args)
	}
	if !strings.Contains(AgentTmuxServer, "systemd-run --user") || !strings.Contains(AgentTmuxServer, "RemainAfterExit=yes") {
		t.Fatal(AgentTmuxServer)
	}
}

func TestAgentScreen(t *testing.T) {
	f := newTermFix(t)
	msg := f.refusedBy(helper.Request{"op": "agent_screen", "login": "pat@example.com", "name": "web", "agent": "claude"})
	if !strings.Contains(msg, "start it first") {
		t.Fatal(msg) // not running
	}
	var rows []string
	for i := 0; i < 10; i++ {
		rows = append(rows, "row "+itoa(int64(i))+"  ")
	}
	f.tmux.window("claude-web", "claude", strings.Join(rows, "\n"), 1_000_025, 0, false)
	r := f.ok(helper.Request{"op": "agent_screen", "login": "pat@example.com", "name": "web", "agent": "claude", "lines": 3})
	if !reflect.DeepEqual(r, map[string]any{"ok": true, "agent": "claude", "screen": "row 7\nrow 8\nrow 9", "quiet_for_seconds": float64(5)}) {
		t.Fatal(r)
	}
	if last := f.tmux.calls[len(f.tmux.calls)-1]; !reflect.DeepEqual(last, []string{"capture-pane", "-p", "-J", "-t", "=claude-web:=claude", "-S", "-3"}) {
		t.Fatal(last)
	}
	for _, lines := range []any{0, 2001, "5", true, 2.5} { // the helper checks too
		f.refusedBy(helper.Request{"op": "agent_screen", "login": "pat@example.com", "name": "web", "agent": "claude", "lines": lines})
	}
}

func (f *termFix) prompt(kw helper.Request) (map[string]any, error) {
	resp, err := f.h.Handle(req(helper.Request{"op": "agent_prompt", "login": "pat@example.com", "name": "web", "agent": "claude"}, kw))
	if err != nil {
		return nil, err
	}
	return plain(f.t, resp), nil
}

func TestPromptTypesThroughABufferThenEnter(t *testing.T) {
	f := newTermFix(t)
	f.tmux.window("claude-web", "claude", "", 1_000_000, 0, false)
	r, err := f.prompt(helper.Request{"text": "fix the\ntests\tplease"})
	if err != nil || !reflect.DeepEqual(r, map[string]any{"ok": true, "sent": true, "quiet": false}) {
		t.Fatal(r, err)
	}
	var typed [][]string
	var input string
	for i, c := range f.tmux.calls {
		switch c[0] {
		case "load-buffer":
			input = f.tmux.stdin[i]
			fallthrough
		case "paste-buffer", "send-keys":
			typed = append(typed, c)
		}
	}
	buf := argAfter(typed[0], "-b")
	if !reflect.DeepEqual(typed, [][]string{{"load-buffer", "-b", buf, "-"}, {"paste-buffer", "-d", "-p", "-b", buf, "-t", "=claude-web:=claude"},
		{"send-keys", "-t", "=claude-web:=claude", "Enter"}}) || input != "fix the tests please" {
		t.Fatal(typed, input) // on stdin, newlines as spaces
	}
	for _, c := range f.tmux.calls {
		if strings.Contains(strings.Join(c, " "), "fix the") {
			t.Fatal("never in arguments")
		}
	}
	if f.clock.t != 100.3 {
		t.Fatal(f.clock.t) // the paste settles before Enter
	}
	if f.audits[len(f.audits)-1] != "agents prompt claude session=claude-web chars=20 wait=0 by=pat@example.com" {
		t.Fatal(f.audits)
	}
}

func near(a, b float64) bool { return a-b < 1e-6 && b-a < 1e-6 }

func TestPromptWaitUntilQuiet(t *testing.T) {
	f := newTermFix(t)
	f.tmux.window("claude-web", "claude", "Claude", 1_000_000, 6, false)
	r, _ := f.prompt(helper.Request{"text": "hello", "wait": 120, "lines": 7})
	if !reflect.DeepEqual(r, map[string]any{"ok": true, "sent": true, "quiet": true, "screen": "> hello" + strings.Repeat("\n.", 6)}) {
		t.Fatal(r)
	}
	// the first look right after Enter, five more changes half a second apart, then three
	// seconds of the same screen
	if !near(f.clock.t, 100.3+5*0.5+3.0) {
		t.Fatal(f.clock.t)
	}
}

func TestPromptWaitRunsOut(t *testing.T) {
	f := newTermFix(t)
	f.tmux.window("claude-web", "claude", "Claude", 1_000_000, 0, true)
	r, _ := f.prompt(helper.Request{"text": "hello", "wait": 10})
	if r["quiet"] != false || !near(f.clock.t, 100.3+10) || !strings.Contains(r["screen"].(string), "> hello") {
		t.Fatal(r, f.clock.t)
	}
}

func TestPromptRefusals(t *testing.T) {
	f := newTermFix(t)
	f.tmux.window("claude-web", "claude", "", 1_000_000, 0, false)
	for _, kw := range []helper.Request{{}, {"text": ""}, {"text": "  "}, {"text": 5}, {"text": strings.Repeat("x", 16001)},
		{"text": "hi", "wait": 601}, {"text": "hi", "wait": -1}, {"text": "hi", "wait": true}, {"text": "hi", "wait": 1.5},
		{"text": "hi", "lines": 0}} {
		if _, err := f.prompt(kw); err == nil {
			t.Error(kw)
		}
	}
	agentWaits["pat@example.com"] = AgentWaitsPerLog
	_, err := f.prompt(helper.Request{"text": "hi", "wait": 5})
	if r, ok := refused.As(err); !ok || !strings.Contains(r.Msg, "waiting already") {
		t.Fatal(err)
	}
	delete(agentWaits, "pat@example.com")
	if _, err := f.prompt(helper.Request{"text": "hi", "wait": 5}); err != nil {
		t.Fatal(err)
	}
	if len(agentWaits) != 0 {
		t.Fatal(agentWaits) // the slot is given back
	}
}

func TestOpModes(t *testing.T) {
	for op, want := range map[string]helper.Mode{"agent_prompt": helper.Unlocked, "agent_start": helper.Unlocked,
		"agent_screen": helper.ReadOnly, "agent_list": helper.ReadOnly, "agents_get": helper.ReadOnly,
		"agents_status": helper.ReadOnly, "agents_session": helper.ReadOnly, "agents_signin_link": helper.ReadOnly,
		"agents_set": helper.Changes, "agents_check": helper.Changes, "agents_update": helper.Changes, "agents_close": helper.Changes} {
		if m, ok := helper.ModeOf(op); !ok || m != want {
			t.Error(op, m)
		}
	}
}

func TestRefusedWhileThePluginsJobRuns(t *testing.T) {
	f := newFix(t)
	if err := pluginjob.WriteJob(map[string]any{"running": true}, pluginjob.WhereOf(f.h).Job); err != nil {
		t.Fatal(err)
	}
	if msg := f.refusedBy(req(helper.Request{"op": "agents_set"}, admin, set)); msg != "plugins are being changed; try again when that has finished" {
		t.Fatal(msg)
	}
}
