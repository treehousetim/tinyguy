package pluginops

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pluginjob"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/plugins/plugintest"
	"github.com/treehousetim/tinyguy/internal/pluginstore"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/users"
)

// The plugins' tests that go through the root helper (tests/test_plugins.py's PluginCase:
// StoreTests, ApplyTests, CallTests and FileTests' helper parts). The dashboard's parts
// (panel files, the files route, CSPs) are the dashboard-server unit's; the plugin API
// (pluginapi.py) stays Python with its own tests; migration 0001 is the migrations unit's.

// handlerEnv makes this test binary the plugins' handler (the Python tests' HANDLE): the
// source's handle program runs it with this set.
const handlerEnv = "TINYGUY_TEST_PLUGIN_HANDLER"

func TestMain(m *testing.M) {
	if os.Getenv(handlerEnv) == "1" {
		os.Exit(testHandler())
	}
	done := testenv.Isolate()
	os.Setenv("TINYGUY_UPGRADE_STATE", filepath.Join(testenv.Root, "upgrade.json"))
	person.RunAs = person.Inline
	code := m.Run()
	done()
	os.Exit(code)
}

// testHandler is the handler program (HANDLE in tests/test_plugins.py).
func testHandler() int {
	var call struct {
		Request map[string]any `json:"request"`
		Context map[string]any `json:"context"`
		Plugin  map[string]any `json:"plugin"`
	}
	if err := json.NewDecoder(os.Stdin).Decode(&call); err != nil {
		return 3
	}
	out := func(v any) { b, _ := json.Marshal(v); fmt.Println(string(b)) }
	switch action, _ := call.Request["action"].(string); action {
	case "file":
		path, _ := call.Request["path"].(string)
		switch path {
		case "big.png":
			out(map[string]any{"ok": true, "type": "image/png",
				"data": base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 15*1024*1024+3)))})
		case "page.xml":
			out(map[string]any{"ok": true, "type": "text/xml", "data": ""})
		case "nonsense.png":
			out(map[string]any{"ok": true, "type": "image/png", "data": "not base64!"})
		default:
			cp, _ := call.Context["copy"].(map[string]any)
			f := filepath.Join(cp["path"].(string), path)
			data, err := os.ReadFile(f)
			if err != nil {
				out(map[string]any{"error": "no such file"})
				break
			}
			kind := map[string]string{"html": "text/html", "png": "image/png", "css": "text/css"}[f[strings.LastIndex(f, ".")+1:]]
			out(map[string]any{"ok": true, "type": kind, "data": base64.StdEncoding.EncodeToString(data)})
		}
	case "badge":
		out(map[string]any{"count": 3})
	case "env":
		var keys []string
		for _, kv := range os.Environ() {
			keys = append(keys, kv[:strings.Index(kv, "=")])
		}
		sort.Strings(keys)
		cwd, _ := os.Getwd()
		out(map[string]any{"env": keys, "cwd": cwd, "context": call.Context, "plugin": call.Plugin})
	case "sleep":
		time.Sleep(30 * time.Second)
	case "big":
		os.Stdout.WriteString(strings.Repeat("x", 300000))
	case "text":
		fmt.Println("not json")
	case "fail":
		return 4
	case "leave":
		cmd := exec.Command("sleep", "60")
		cmd.Start()
		out(map[string]any{"pid": cmd.Process.Pid})
	case "refuse":
		out(map[string]any{"error": "no, not now"})
	default:
		out(map[string]any{"ok": action})
	}
	return 0
}

// handleScript is the source's handle program: this test binary, as the handler.
func handleScript(t testing.TB) string {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("#!/bin/sh\n%s=1 exec '%s'\n", handlerEnv, exe)
}

var me = func() string {
	u, err := user.Current()
	if err != nil {
		return "nobody"
	}
	return u.Username
}()

// pcase is a machine: its config, user list (pat is the account running the tests), the
// plugins' folders, a source, and the root helper running plugin jobs in place.
type pcase struct {
	t     *testing.T
	d     string
	src   *plugintest.Source
	home  string
	conf  string
	lists string
	w     *pluginjob.Where
	h     *helper.Helper
	audit *[]string
}

var caseMu sync.Mutex // the cases change package variables

// sourceSafeDir is a temporary folder whose parents no one else can write, as a file://
// source must be (pluginstore.CheckFileSource): under $HOME, since /tmp is writable by
// everyone on Linux.
func sourceSafeDir(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home folder")
	}
	d, err := os.MkdirTemp(home, ".tg-plugins-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	if err := os.Chmod(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

func newCase(t *testing.T) *pcase {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git isn't installed")
	}
	caseMu.Lock()
	t.Cleanup(caseMu.Unlock)
	d := sourceSafeDir(t)
	c := &pcase{t: t, d: d, src: plugintest.NewSource(t, d, handleScript(t)), home: filepath.Join(d, "home"),
		conf: filepath.Join(d, "config.toml"), lists: filepath.Join(d, "lists")}
	os.Mkdir(c.home, 0o755)
	os.WriteFile(c.conf, []byte(fmt.Sprintf("domain = \"example.com\"\n\n[plugins]\nsources = [\"%s\"]\non = []\n", c.src.URL)), 0o644)
	// the person's list (this account's): one copy, web
	if _, err := lists.Save(lists.PersonalList{Unix: me, Copies: []config.Project{{Name: "web", Repo: "acme/web", Label: "web"}}},
		c.lists); err != nil {
		t.Fatal(err)
	}
	reg, _ := users.Load(filepath.Join(d, "users.json"))
	reg.Users = append(reg.Users, &users.User{Login: "pat@example.com", Unix: me, Role: "member", Status: "active"},
		&users.User{Login: "alice@example.com", Unix: "nobody-here-x", Role: "admin", Status: "active"})
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	// the accounts: this one (pat's) only
	u, _ := user.Current()
	os.WriteFile(filepath.Join(d, "passwd"), []byte(fmt.Sprintf("%s:x:%s:%s::%s:/bin/sh\n", me, u.Uid, u.Gid, c.home)), 0o644)
	os.WriteFile(filepath.Join(d, "group"), []byte(fmt.Sprintf("me:x:%s:\n", u.Gid)), 0o644)
	c.w = &pluginjob.Where{Root: filepath.Join(d, "opt"), State: filepath.Join(d, "plugins.json"),
		Index: filepath.Join(d, "index.json"), Cache: filepath.Join(d, "cache"), Bin: filepath.Join(d, "bin"),
		Job: filepath.Join(d, "job.json")}
	os.Mkdir(c.w.Bin, 0o755)
	conf := c.conf
	c.h = &helper.Helper{LoadConfig: func() (*config.Config, error) { return config.LoadWith(config.LoadOptions{Path: conf}) },
		RegistryPath: filepath.Join(d, "users.json"), ListsDir: c.lists,
		HomeOf:    func(string) (string, error) { return c.home, nil },
		DNSConfig: conf, DNSEnv: filepath.Join(d, "dns.env"), DNSLegacy: filepath.Join(d, "do.env"),
		DNSState: filepath.Join(d, "dns.json"), DNSWrites: true, AgentsState: filepath.Join(d, "agents.json"),
		AgentsVersions: filepath.Join(d, "agents-versions.json"), PluginWhere: c.w, JobsInline: true}
	var lines []string
	c.audit = &lines
	restore := []func(){audit.Capture(func(l string) { lines = append(lines, l) })}
	set := func(p *string, v string) {
		old := *p
		*p = v
		restore = append(restore, func() { *p = old })
	}
	set(&pwd.PasswdFile, filepath.Join(d, "passwd"))
	set(&pwd.GroupFile, filepath.Join(d, "group"))
	set(&plugins.State, c.w.State)
	set(&plugins.Root, c.w.Root)
	set(&lists.Dir, c.lists)
	oldTG, oldBusy, oldOwners := plugins.TinyguyVersion, notBusy, pluginstore.TrustedOwners
	plugins.TinyguyVersion = func() plugins.Version { return plugins.Version{0, 18, 0} }
	pluginstore.TrustedOwners = map[int]bool{0: true, os.Getuid(): true}
	notBusy = func(h *helper.Helper) error { // the agents section's check, once it is ported
		var np *helper.ErrNotPorted
		if err := oldBusy(h); err != nil && !errors.As(err, &np) {
			return err
		}
		return nil
	}
	t.Cleanup(func() {
		for _, f := range restore {
			f()
		}
		plugins.TinyguyVersion, notBusy, pluginstore.TrustedOwners = oldTG, oldBusy, oldOwners
	})
	return c
}

// handle is h.Handle with its answer as plain JSON values; a refusal is the error.
func (c *pcase) handle(req helper.Request) (map[string]any, error) {
	resp, err := c.h.Handle(req)
	if err != nil {
		if _, ok := refused.As(err); ok {
			return nil, err
		}
		c.t.Fatalf("%v: not a refusal: %v", req["op"], err)
	}
	b, err := pyjson.Dumps(resp, pyjson.Default)
	if err != nil {
		c.t.Fatal(err)
	}
	var out map[string]any
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		c.t.Fatal(err)
	}
	return out, nil
}

// op is an admin's request.
func (c *pcase) op(op string, kv ...any) (map[string]any, error) {
	req := helper.Request{"op": op, "actor": "alice@example.com", "role": "admin"}
	for i := 0; i < len(kv); i += 2 {
		req[kv[i].(string)] = kv[i+1]
	}
	return c.handle(req)
}

// mustOp is op, failing the test on a refusal.
func (c *pcase) mustOp(op string, kv ...any) map[string]any {
	c.t.Helper()
	r, err := c.op(op, kv...)
	if err != nil {
		c.t.Fatalf("%s: %v", op, err)
	}
	return r
}

// refusedOp is op, failing the test unless it is refused with words in the message.
func (c *pcase) refusedOp(words, op string, kv ...any) {
	c.t.Helper()
	_, err := c.op(op, kv...)
	if err == nil || !strings.Contains(err.Error(), words) {
		c.t.Fatalf("%s: want a refusal with %q, got %v", op, words, err)
	}
}

func (c *pcase) job() map[string]any { return pluginjob.ReadJob(c.w.Job) }

func (c *pcase) jobError() string { return plugins.Str(c.job()["error"]) }

// jobOK fails the test when the last job failed.
func (c *pcase) jobOK() {
	c.t.Helper()
	if e := c.jobError(); e != "" {
		c.t.Fatalf("job: %s\n%s", e, plugins.Str(c.job()["output"]))
	}
}

func (c *pcase) index() map[string]any { return plugins.ReadJSON(c.w.Index) }

// plugin0 is the index's first source's first plugin.
func (c *pcase) plugin0() map[string]any {
	s := c.index()["sources"].([]any)[0].(map[string]any)
	return s["plugins"].([]any)[0].(map[string]any)
}

func (c *pcase) versions() []map[string]any {
	var out []map[string]any
	for _, v := range c.plugin0()["versions"].([]any) {
		out = append(out, v.(map[string]any))
	}
	return out
}

// commitOf is the commit the index shows for hello version (what an admin sees), after a
// check.
func (c *pcase) commitOf(version string) string {
	c.t.Helper()
	c.mustOp("plugins_check")
	for _, v := range c.versions() {
		if v["version"] == version {
			return v["commit"].(string)
		}
	}
	c.t.Fatalf("no version %s in the index", version)
	return ""
}

func (c *pcase) install(version string, on bool) {
	c.t.Helper()
	c.mustOp("plugins_install", "id", "hello", "source", c.src.URL, "version", version, "commit", c.commitOf(version))
	c.jobOK()
	if on {
		c.mustOp("plugins_on", "id", "hello", "on", true)
		c.jobOK()
	}
}

func (c *pcase) state() plugins.StateFile {
	st, err := plugins.ReadState(c.w.State)
	if err != nil {
		c.t.Fatal(err)
	}
	return st
}

func (c *pcase) homeFiles() []string {
	out := []string{}
	filepath.Walk(c.home, func(p string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			rel, _ := filepath.Rel(c.home, p)
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func (c *pcase) config() *config.Config {
	cf, err := config.LoadWith(config.LoadOptions{Path: c.conf})
	if err != nil {
		c.t.Fatal(err)
	}
	return cf
}

func (c *pcase) readlink(p string) string {
	v, _ := os.Readlink(p)
	return v
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func listDir(p string) []string {
	es, _ := os.ReadDir(p)
	out := []string{}
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}
