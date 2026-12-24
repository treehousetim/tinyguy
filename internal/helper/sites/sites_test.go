package sites

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/printers"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/serve"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/users"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	serve.SeedRoot = filepath.Join(testenv.Root, "seed")
	ServeDBPath = filepath.Join(testenv.Root, "serve.json")
	restore := audit.Capture(func(string) {})
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	code := m.Run()
	restore()
	done()
	os.Exit(code)
}

// ---------------------------------------------------------------- fixture

type runCall struct {
	unix, fn string
	args     []any
	timeout  time.Duration
}

type fixture struct {
	t      *testing.T
	h      *helper.Helper
	root   string
	mu     sync.Mutex
	runs   []runCall  // run_as calls
	cmds   [][]string // subprocess.run calls (Run)
	asUser [][]string // as_user calls
	answer func(fn string, args []any) any
	sysrun func(cmd []string) person.Result
	asRes  person.Result
}

// newFixture: a machine at example.com (admin account tinyguy), these people (login,
// unix, role), each with a list of these copies (name -> repo).
func newFixture(t *testing.T, people [][3]string, copies [][2]string) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{t: t, root: root}
	os.WriteFile(filepath.Join(root, "m.toml"), []byte("domain = \"example.com\"\nadmin_account = \"tinyguy\"\n"), 0o644)
	reg := &users.Registry{Path: filepath.Join(root, "users.json")}
	passwd := "tinyguy:x:1000:1000::/home/tinyguy:/bin/bash\n"
	uid := 1001
	for _, p := range people {
		reg.Users = append(reg.Users, &users.User{Login: p[0], Unix: p[1], Role: p[2], Status: "active"})
		u := uid
		switch p[1] {
		case "pat":
			u = 1002
		case "x-pat":
			u = 1003
		default:
			uid++
		}
		passwd += p[1] + ":x:" + itoa(u) + ":1002::/home/" + p[1] + ":/bin/bash\n"
		var ps []config.Project
		for _, c := range copies {
			ps = append(ps, config.Project{Name: c[0], Repo: c[1], Label: c[0]})
		}
		if _, err := lists.Save(lists.PersonalList{Unix: p[1], Copies: ps}, filepath.Join(root, "lists")); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "passwd"), []byte(passwd), 0o644)
	os.WriteFile(filepath.Join(root, "group"), []byte("dev:x:1500:\n"), 0o644)
	oldP, oldG := pwd.PasswdFile, pwd.GroupFile
	pwd.PasswdFile, pwd.GroupFile = filepath.Join(root, "passwd"), filepath.Join(root, "group")
	cd := filepath.Join(root, "catalog.d")
	h := helper.New()
	h.LoadConfig = func() (*config.Config, error) {
		return config.LoadWith(config.LoadOptions{Path: filepath.Join(root, "m.toml"), CatalogD: cd})
	}
	h.RegistryPath, h.ListsDir, h.CatalogD = reg.Path, filepath.Join(root, "lists"), cd
	f.h = h

	oldRunAs, oldAsUser, oldRun := person.RunAs, person.AsUser, Run
	oldLinger, oldOpt, oldSec, oldServe := linger, writeOptionsEnv, writeSecretsEnv, serveFn
	oldDB := ServeDBPath
	ServeDBPath = filepath.Join(root, "serve.json")
	person.RunAs = func(unix, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
		f.mu.Lock()
		f.runs = append(f.runs, runCall{unix, fn, args, timeout})
		f.mu.Unlock()
		var v any
		switch {
		case f.answer != nil:
			v = f.answer(fn, args)
		case fn == "provision.u_kinds":
			v = slices.Repeat([]string{"dir"}, len(args[0].([]string)))
		case fn == "provision.u_recipe":
			v = map[string]any{"kind": "command", "source": "", "proxy_host": true}
		}
		return json.Marshal(v)
	}
	f.asRes = person.Result{}
	person.AsUser = func(unix string, args []string, o person.Opts) (person.Result, error) {
		f.mu.Lock()
		f.asUser = append(f.asUser, append([]string{unix}, args...))
		f.mu.Unlock()
		return f.asRes, nil
	}
	Run = func(args []string, stdin *string, timeout time.Duration) (person.Result, error) {
		f.mu.Lock()
		f.cmds = append(f.cmds, args)
		f.mu.Unlock()
		if f.sysrun != nil {
			return f.sysrun(args), nil
		}
		return person.Result{Args: args}, nil
	}
	linger = func(*helper.Helper, *users.User) error { return nil }
	writeOptionsEnv = func(*helper.Helper, *users.User, config.Project, string, helper.Dict, helper.Dict) (helper.Dict, error) {
		return helper.Dict{}, nil
	}
	writeSecretsEnv = func(*helper.Helper, *users.User, string, string) error { return nil }
	t.Cleanup(func() {
		person.RunAs, person.AsUser, Run = oldRunAs, oldAsUser, oldRun
		linger, writeOptionsEnv, writeSecretsEnv, serveFn = oldLinger, oldOpt, oldSec, oldServe
		pwd.PasswdFile, pwd.GroupFile = oldP, oldG
		ServeDBPath = oldDB
	})
	return f
}

func itoa(n int) string { return strings.TrimSpace(string(pyjson.MustDumps(n, pyjson.Default))) }

func (f *fixture) handle(req helper.Request) (any, error) { return f.h.Handle(req) }

func (f *fixture) must(req helper.Request) map[string]any {
	f.t.Helper()
	resp, err := f.h.Handle(req)
	if err != nil {
		f.t.Fatalf("%v: %v", req, err)
	}
	return asMap(f.t, resp)
}

func asMap(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := pyjson.Dumps(v, pyjson.Default)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func refusedWith(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("want a refusal with %q, got %v", want, err)
	}
	if _, ok := helper.Answer(nil, err).(*pyjson.Ordered); !ok {
		t.Fatal("not an answer")
	}
}

// ---------------------------------------------------------------- serve

func TestPortBlocksDontOverlap(t *testing.T) {
	var starts []int
	for _, uid := range []int{1001, 1002, 1150} {
		for slot := 0; slot < serve.SlotsPerAccount; slot++ {
			b, err := PortBase(uid, slot)
			if err != nil {
				t.Fatal(err)
			}
			starts = append(starts, b)
		}
	}
	sort.Ints(starts)
	for i := 1; i < len(starts); i++ {
		if starts[i]-starts[i-1] < serve.PortsPerCopy {
			t.Fatal("overlap", starts[i-1], starts[i])
		}
	}
	if b, _ := PortBase(1001, 0); b != serve.BasePort {
		t.Fatal(b)
	}
	if _, err := PortBase(1001+1000, 0); err == nil || err.Error() != "no ports left for this account" {
		t.Fatal(err)
	}
}

func TestSlots(t *testing.T) {
	d := helper.DecodeDict([]byte(`{"slots": {"pat": {"web": 0, "api": 2}}, "sites": {}}`))
	if s, _ := Slot(d, "pat", "web"); s != 0 {
		t.Fatal(s)
	}
	if s, _ := Slot(d, "pat", "new"); s != 1 {
		t.Fatal(s)
	}
	if s, _ := Slot(d, "pat", "newer"); s != 3 {
		t.Fatal(s)
	}
	if s, _ := Slot(d, "alice", "web"); s != 0 {
		t.Fatal(s)
	}
	full := helper.Dict{"slots": map[string]any{}}
	for i := 0; i < serve.SlotsPerAccount; i++ {
		Slot(full, "pat", "c"+itoa(i))
	}
	if _, err := Slot(full, "pat", "one-more"); err == nil || err.Error() != "you can serve at most 20 copies at once" {
		t.Fatal(err)
	}
}

func TestServeDBFile(t *testing.T) {
	f := newFixture(t, nil, nil)
	d, _ := ServeDB(f.h)
	if len(d) != 2 || len(sitesOf(d)) != 0 || len(slotsOf(d)) != 0 {
		t.Fatal(d)
	}
	os.WriteFile(ServeDBPath, []byte("not json"), 0o644)
	if d, _ := ServeDB(f.h); len(sitesOf(d)) != 0 {
		t.Fatal(d)
	}
	d["sites"] = map[string]any{"web-pat": map[string]any{"unix": "pat", "copy": "web", "port": 20000, "proxy_host": false}}
	d["slots"] = map[string]any{"pat": map[string]any{"web": 0}}
	if err := SaveServeDB(f.h, d); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(ServeDBPath)
	want := "{\n \"sites\": {\n  \"web-pat\": {\n   \"copy\": \"web\",\n   \"port\": 20000,\n   \"proxy_host\": false,\n   \"unix\": \"pat\"\n  }\n },\n" +
		" \"slots\": {\n  \"pat\": {\n   \"web\": 0\n  }\n }\n}"
	if string(b) != want {
		t.Fatalf("%s", b)
	}
	if _, err := os.Stat(strings.TrimSuffix(ServeDBPath, ".json") + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("the temporary file stays")
	}
	d2, _ := ServeDB(f.h)
	if p, _ := helper.AsInt(sitesOf(d2)["web-pat"].(map[string]any)["port"]); p != 20000 {
		t.Fatal(d2)
	}
}

func TestSiteBlockAndRoutes(t *testing.T) {
	f := newFixture(t, nil, nil)
	f.h.DryRun = true
	c, _ := f.h.Config()
	d := helper.DecodeDict([]byte(`{"slots": {}, "sites": {
		"web-pat": {"unix": "pat", "copy": "web", "port": 20000},
		"api-pat": {"unix": "pat", "copy": "api", "port": 20010, "proxy_host": true},
		"Bad_Label": {"unix": "pat", "copy": "x", "port": 1},
		"x-root": {"unix": "Root!", "copy": "x", "port": 1}}}`))
	if err := WriteRoutes(f.h, c, d); err != nil {
		t.Fatal(err)
	}
	text := LastRoutes()
	if !strings.HasPrefix(text, "# Written by tinyguy-provision") || !strings.HasSuffix(text, "}\n") {
		t.Fatal(text)
	}
	if strings.Contains(text, "Bad_Label") || strings.Contains(text, "x-root") {
		t.Fatal("bad labels and accounts are left out", text)
	}
	if strings.Index(text, "@copy_api_pat") > strings.Index(text, "@copy_web_pat") {
		t.Fatal("sorted by label")
	}
	want := "\n# web (pat)\n@copy_web_pat host web-pat.example.com\nhandle @copy_web_pat {\n\troute {\n" +
		"\t\trequest_header -X-Tailnet-User\n\t\trequest_header -X-Tailnet-Device\n\t\trequest_header -X-Tinyguy-User\n" +
		"\t\trequest_header -X-Tinyguy-Role\n\t\trequest_header -X-Tinyguy-Actor\n" +
		"\t\tforward_auth {$DASH_UPSTREAM} {\n\t\t\turi /auth?route=site\n\t\t\tcopy_headers X-Tailnet-User X-Tinyguy-User X-Tinyguy-Role\n\t\t}\n" +
		"\t\theader Content-Security-Policy \"upgrade-insecure-requests\"\n\t\treverse_proxy 127.0.0.1:20000\n\t}\n}"
	if got := SiteBlock("web-pat", sitesOf(d)["web-pat"].(map[string]any), "example.com"); got != want {
		t.Fatalf("%q", got)
	}
	if !strings.Contains(text, "\t\treverse_proxy 127.0.0.1:20010 {\n\t\t\theader_up Host {upstream_hostport}\n\t\t}\n") {
		t.Fatal(text)
	}
}

func TestServeGrantsAccessAsThePersonAndRoutesWithSignIn(t *testing.T) { // H2, H4
	f := newFixture(t, [][3]string{{"pat@example.com", "pat", "member"}, {"x@example.com", "x-pat", "member"},
		{"alice@example.com", "alice", "admin"}}, [][2]string{{"web", "O/web"}, {"web-x", "O/web"}})
	r := f.must(helper.Request{"op": "serve", "login": "pat@example.com", "name": "web", "on": "on"})
	if r["site"] != "https://web-pat.example.com" || r["name"] != "web" {
		t.Fatal(r)
	}
	var grant, routes *runCall
	for i := range f.runs {
		x := &f.runs[i]
		if x.fn == "provision.u_grant_containers" && x.unix == "pat" {
			grant = x
		}
		if x.fn == "provision.u_write" && strings.HasSuffix(x.args[0].(string), "copies.caddy") && routes == nil {
			routes = x
		}
	}
	if grant == nil || grant.args[0] != "/home/pat/projects/web" || grant.args[2] != 1002 || grant.timeout != 300*time.Second {
		t.Fatal("grant as the person", f.runs)
	}
	for _, c := range f.cmds {
		if len(c) > 0 && c[0] == "setfacl" {
			t.Fatal("root runs no setfacl")
		}
	}
	if routes == nil || routes.unix != "tinyguy" || routes.args[0] != "/home/tinyguy/.local/state/tinyguy/copies.caddy" {
		t.Fatal("the machine account's file, written as it", routes)
	}
	text := routes.args[1].(string)
	block := text[strings.Index(text, "handle @copy_web_pat {"):]
	var order []int
	for _, x := range []string{"route {", "request_header -X-Tailnet-User", "request_header -X-Tinyguy-Actor",
		"forward_auth {$DASH_UPSTREAM}", "uri /auth?route=site",
		"copy_headers X-Tailnet-User X-Tinyguy-User X-Tinyguy-Role", "reverse_proxy 127.0.0.1:"} {
		order = append(order, strings.Index(block, x))
	}
	if !sort.IntsAreSorted(order) || order[0] < 0 {
		t.Fatal(order)
	}
	for _, h := range []string{"X-Tailnet-Device", "X-Tinyguy-User", "X-Tinyguy-Role"} {
		if !strings.Contains(block, "request_header -"+h+"\n") {
			t.Fatal(h)
		}
	}
	// the ports, the reload and the switch
	var ports, sw []string
	for _, a := range f.asUser {
		if len(a) > 3 && strings.Contains(a[3], "ports.env") {
			ports = a
		}
		if len(a) > 3 && a[3] == ServeSwitch {
			sw = a
		}
	}
	if !reflect.DeepEqual(ports[len(ports)-1], "/home/pat/.config/tinyguy/serve/web") {
		t.Fatal(ports)
	}
	if !reflect.DeepEqual(sw, []string{"pat", "bash", "-c", ServeSwitch, "serve", "web", "on"}) {
		t.Fatal(sw)
	}
	if !slices.ContainsFunc(f.cmds, func(c []string) bool { return len(c) > 1 && c[0] == "docker" && slices.Contains(c, "reload") }) {
		t.Fatal("caddy reloads", f.cmds)
	}
	db, _ := ServeDB(f.h)
	site := sitesOf(db)["web-pat"].(map[string]any)
	if p, _ := helper.AsInt(site["port"]); p != 20200 || site["proxy_host"] != true {
		t.Fatal(site) // uid 1002: the second account's block
	}
}

func TestSiteNamesThatCollideAreRefused(t *testing.T) { // M5
	f := newFixture(t, [][3]string{{"pat@example.com", "pat", "member"}, {"x@example.com", "x-pat", "member"}},
		[][2]string{{"web", "O/web"}, {"web-x", "O/web"}})
	f.must(helper.Request{"op": "serve", "login": "pat@example.com", "name": "web-x", "on": "on"}) // web-x-pat
	_, err := f.handle(helper.Request{"op": "serve", "login": "x@example.com", "name": "web", "on": "on"})
	refusedWith(t, err, "already used by pat's copy web-x")
	refusedWith(t, err, "the site name web-x-pat.example.com is already used by pat's copy web-x: add this project again under another name to serve it")
	_, err = f.handle(helper.Request{"op": "serve", "login": "x@example.com", "name": "web", "on": "off"}) // and x-pat can't take it down either
	refusedWith(t, err, "already used")
	b, _ := os.ReadFile(ServeDBPath)
	if !strings.Contains(string(b), "web-x-pat") {
		t.Fatal(string(b))
	}
}

func TestServeOffAndRefusals(t *testing.T) {
	f := newFixture(t, [][3]string{{"pat@example.com", "pat", "member"}}, [][2]string{{"web", "O/web"}})
	f.must(helper.Request{"op": "serve", "login": "pat@example.com", "name": "web", "on": "on"})
	r := f.must(helper.Request{"op": "serve", "login": "pat@example.com", "name": "web", "on": "off"})
	if r["site"] != "" {
		t.Fatal(r)
	}
	db, _ := ServeDB(f.h)
	if len(sitesOf(db)) != 0 {
		t.Fatal(db)
	}
	if s, _ := helper.AsInt(slotsOf(db)["pat"].(map[string]any)["web"]); s != 0 {
		t.Fatal("the slot stays", db)
	}
	for want, req := range map[string]helper.Request{
		"on must be on, off or restart": {"on": "up", "name": "web"},
		"no project called nope":        {"on": "on", "name": "nope"},
	} {
		req["op"], req["login"] = "serve", "pat@example.com"
		_, err := f.handle(req)
		refusedWith(t, err, want)
	}
	_, err := f.handle(helper.Request{"op": "serve", "login": "nobody@example.com", "name": "web", "on": "on"})
	refusedWith(t, err, "finish the account step first")
	f.answer = func(fn string, args []any) any {
		switch fn {
		case "provision.u_kinds":
			return []string{""}
		}
		return nil
	}
	_, err = f.handle(helper.Request{"op": "serve", "login": "pat@example.com", "name": "web", "on": "on"})
	refusedWith(t, err, "you have no copy of web yet")
	f.answer = func(fn string, args []any) any {
		switch fn {
		case "provision.u_kinds":
			return []string{"dir"}
		case "provision.u_recipe":
			return map[string]any{"kind": "none", "source": "no compose file or package.json", "proxy_host": false}
		}
		return nil
	}
	_, err = f.handle(helper.Request{"op": "serve", "login": "pat@example.com", "name": "web", "on": "on"})
	refusedWith(t, err, "nothing to serve: no compose file or package.json")
	f.answer = nil
	f.asRes = person.Result{Code: 1, Stderr: "Failed to enable unit\nUnit not found.\n"}
	_, err = f.handle(helper.Request{"op": "serve", "login": "pat@example.com", "name": "web", "on": "restart"})
	refusedWith(t, err, "couldn't switch it: Unit not found.")
}

func TestServeRemovedCopy(t *testing.T) {
	f := newFixture(t, [][3]string{{"pat@example.com", "pat", "member"}}, nil)
	lists.Save(lists.PersonalList{Unix: "pat", Copies: []config.Project{{Name: "web", Repo: "O/web", Label: "web", RemovedAt: 5}}}, f.h.ListsDir)
	_, err := f.handle(helper.Request{"op": "serve", "login": "pat@example.com", "name": "web", "on": "on"})
	refusedWith(t, err, "web is removed: select Keep to use it again")
	f.must(helper.Request{"op": "serve", "login": "pat@example.com", "name": "web", "on": "off"})
}

func TestServeDryRun(t *testing.T) {
	f := newFixture(t, [][3]string{{"pat@example.com", "pat", "member"}}, [][2]string{{"web", "O/web"}})
	f.h.DryRun = true
	r := f.must(helper.Request{"op": "serve", "login": "pat@example.com", "name": "web", "on": "on"})
	if r["site"] != "https://web-pat.example.com" || len(f.runs)+len(f.asUser)+len(f.cmds) != 0 {
		t.Fatal(r, f.runs, f.asUser, f.cmds)
	}
	if !strings.Contains(LastRoutes(), "reverse_proxy 127.0.0.1:20200\n") {
		t.Fatal(LastRoutes())
	}
	if _, err := os.Stat(ServeDBPath); !os.IsNotExist(err) {
		t.Fatal("a dry run saves nothing")
	}
}

func TestServeNote(t *testing.T) {
	f := newFixture(t, [][3]string{{"pat@example.com", "pat", "member"}}, nil)
	u := &users.User{Login: "pat@example.com", Unix: "pat", Status: "active"}
	f.sysrun = func(cmd []string) person.Result {
		return person.Result{Stdout: "tinyguy: starting\nnpm ERR! missing script: dev\n  at x\ntinyguy: exit 1\n\n"}
	}
	if n, _ := ServeNote(f.h, u, "web"); n != "npm ERR! missing script: dev" {
		t.Fatal(n)
	}
	if !reflect.DeepEqual(f.cmds[0], []string{"journalctl", "_SYSTEMD_USER_UNIT=tinyguy-serve@web.service", "_UID=1002",
		"-n", "30", "-o", "cat", "--no-pager"}) {
		t.Fatal(f.cmds)
	}
	f.sysrun = func([]string) person.Result { return person.Result{Stdout: "tinyguy: a\n  b\n"} }
	if n, _ := ServeNote(f.h, u, "web"); n != "  b" {
		t.Fatalf("%q", n)
	}
	if n, _ := ServeNote(f.h, &users.User{Unix: "ghost"}, "web"); n != "" {
		t.Fatal(n)
	}
}

func TestSiteLogAndMigrate(t *testing.T) {
	f := newFixture(t, [][3]string{{"pat@example.com", "pat", "member"}}, [][2]string{{"web", "O/web"}})
	for _, n := range []any{0, 5001, true, "3", 2.5} {
		_, err := f.handle(helper.Request{"op": "site_log", "login": "pat@example.com", "name": "web", "lines": n})
		refusedWith(t, err, "lines must be a whole number from 1 to 5000")
	}
	_, err := f.handle(helper.Request{"op": "site_log", "login": "pat@example.com", "name": "nope"})
	refusedWith(t, err, "no project called nope")
	f.asRes = person.Result{Stdout: "Dec 01 line\n"}
	r := f.must(helper.Request{"op": "site_log", "login": "pat@example.com", "name": "web"})
	if r["log"] != "Dec 01 line\n" || !slices.Contains(f.asUser[0], "200") || !slices.Contains(f.asUser[0], "tinyguy-serve@web.service") {
		t.Fatal(r, f.asUser)
	}
	f.asRes = person.Result{Code: 1, Stderr: "No journal files were found.\n"}
	_, err = f.handle(helper.Request{"op": "site_log", "login": "pat@example.com", "name": "web", "lines": 50})
	refusedWith(t, err, "couldn't read its log: No journal files were found.")

	f.asRes = person.Result{Stdout: "migrating\n", Stderr: "done\n"}
	r = f.must(helper.Request{"op": "migrate", "login": "pat@example.com", "name": "web"})
	if r["output"] != "migrating\ndone" {
		t.Fatal(r)
	}
	last := f.asUser[len(f.asUser)-1]
	if !reflect.DeepEqual(last[2:], []string{"serve", "migrate", "web"}) || !strings.HasSuffix(last[1], "/bin/tinyguy") {
		t.Fatal(last)
	}
	f.asRes = person.Result{Code: 2, Stdout: "a\nphinx: table exists\n"}
	_, err = f.handle(helper.Request{"op": "migrate", "login": "pat@example.com", "name": "web"})
	refusedWith(t, err, "migrate failed (exit 2): phinx: table exists")
}

// ---------------------------------------------------------------- checks

type checksFixture struct {
	*fixture
	state  map[string]any
	served []helper.Request
}

func newChecks(t *testing.T) *checksFixture {
	f := newFixture(t, [][3]string{{"pat@example.com", "pat", "member"}}, [][2]string{{"web", "O/web"}})
	cf := &checksFixture{fixture: f}
	cf.state = map[string]any{"checks": []any{
		map[string]any{"name": "test", "needs": "site", "timeout": 900, "required": true},
		map[string]any{"name": "lint", "needs": "none", "timeout": 1800, "required": false}},
		"running": false, "error": ""}
	f.answer = func(fn string, args []any) any {
		switch fn {
		case "provision.u_kinds":
			return slices.Repeat([]string{"dir"}, len(args[0].([]string)))
		case "provision.u_checks":
			return cf.state
		}
		return nil
	}
	f.sysrun = func(cmd []string) person.Result {
		if len(cmd) > 1 && cmd[0] == "systemctl" && cmd[1] == "is-active" {
			return person.Result{Code: 3}
		}
		return person.Result{}
	}
	f.asRes = person.Result{Stdout: "inactive\n"}
	serveFn = func(h *helper.Helper, req helper.Request) (any, error) {
		cf.served = append(cf.served, req)
		return helper.Ok(), nil
	}
	return cf
}

func (c *checksFixture) req(kv ...any) helper.Request {
	r := helper.Request{"op": "checks_run", "login": "pat@example.com", "name": "web"}
	for i := 0; i+1 < len(kv); i += 2 {
		r[kv[i].(string)] = kv[i+1]
	}
	return r
}

func (c *checksFixture) job() []string {
	for _, x := range c.cmds {
		if x[0] == "systemd-run" {
			return x
		}
	}
	return nil
}

func TestChecksGetReadsAsThePerson(t *testing.T) {
	c := newChecks(t)
	if m, _ := helper.ModeOf("checks"); m != helper.ReadOnly {
		t.Fatal("checks is read-only")
	}
	resp, err := c.handle(helper.Request{"op": "checks", "login": "pat@example.com", "name": "web"})
	if err != nil {
		t.Fatal(err)
	}
	s := pyjson.String(resp)
	if !strings.HasPrefix(s, `{"ok": true, "checks": [{"name": "test", "needs": "site", "required": true, "timeout": 900}`) {
		t.Fatal(s)
	}
	last := c.runs[len(c.runs)-1]
	if last.unix != "pat" || last.fn != "provision.u_checks" || !reflect.DeepEqual(last.args, []any{"/home/pat", "web"}) {
		t.Fatal(last)
	}
}

func TestChecksRunStartsTheSiteThenAJobAsThePerson(t *testing.T) {
	c := newChecks(t)
	r := c.must(c.req("action", "run"))
	if r["started"] != true {
		t.Fatal(r)
	}
	if len(c.served) != 1 || c.served[0]["on"] != "on" {
		t.Fatal(c.served)
	}
	job := c.job()
	if !slices.Contains(job, "--unit=tinyguy-checks-pat_web.service") || !slices.Contains(job, "--uid=1002") || !slices.Contains(job, "--slice=user-1002.slice") {
		t.Fatal(job)
	}
	if !slices.Contains(job, "--property=RuntimeMaxSec="+itoa(900+1800+serve.SiteWait+600)) {
		t.Fatal(job)
	}
	i := slices.Index(job, "/bin/bash")
	if !reflect.DeepEqual(job[i:], []string{"/bin/bash", "-c", `exec "$TINYGUY_REPO/bin/tinyguy" serve check "$@" --quiet`, "check", "web"}) {
		t.Fatal(job[i:])
	}
	if !slices.Contains(job, "--setenv=TINYGUY_REPO="+config.RepoRoot) || !slices.Contains(job, "--setenv=HOME=/home/pat") {
		t.Fatal(job)
	}
}

func TestChecksRunOneCheckWithoutTheSite(t *testing.T) {
	c := newChecks(t)
	c.must(c.req("action", "run", "check", "lint"))
	if len(c.served) != 0 {
		t.Fatal("no site for lint")
	}
	job := c.job()
	if !reflect.DeepEqual(job[len(job)-2:], []string{"web", "lint"}) {
		t.Fatal(job)
	}
	if !slices.Contains(job, "--property=RuntimeMaxSec="+itoa(1800+serve.SiteWait+600)) {
		t.Fatal(job)
	}
}

func TestChecksRefusals(t *testing.T) {
	c := newChecks(t)
	for _, x := range []struct {
		kv  []any
		err string
	}{{[]any{"action", "run", "check", "nope"}, "no check called nope (its checks: test, lint)"},
		{[]any{"action", "run", "check", "Bad Name"}, "no check called Bad Name"},
		{[]any{"action", "explode"}, "action must be get, run or stop"}} {
		_, err := c.handle(c.req(x.kv...))
		refusedWith(t, err, x.err)
	}
	c.state["running"] = true
	_, err := c.handle(c.req("action", "run"))
	refusedWith(t, err, "already running")
	c.state["running"], c.state["checks"] = false, []any{}
	_, err = c.handle(c.req("action", "run"))
	refusedWith(t, err, "this repository has no checks ([checks] in its .tinyguy.toml)")
	c.state["error"] = "[checks.test] needs a command"
	_, err = c.handle(c.req("action", "run"))
	refusedWith(t, err, ".tinyguy.toml: [checks.test] needs a command")
	if c.job() != nil {
		t.Fatal("no job started")
	}
}

func TestChecksStop(t *testing.T) {
	c := newChecks(t)
	if c.must(c.req("action", "stop"))["ok"] != true {
		t.Fatal()
	}
	if !slices.ContainsFunc(c.cmds, func(x []string) bool {
		return reflect.DeepEqual(x, []string{"systemctl", "stop", "tinyguy-checks-pat_web.service"})
	}) {
		t.Fatal(c.cmds)
	}
}

func TestChecksDryRun(t *testing.T) {
	c := newChecks(t)
	c.h.DryRun = true
	r := c.must(c.req("action", "run"))
	if r["started"] != true || r["running"] != false {
		t.Fatal(r)
	}
}

// ---------------------------------------------------------------- reset

func TestResetStartsTheCopyFirst(t *testing.T) {
	f := newFixture(t, [][3]string{{"pat@example.com", "pat", "member"}}, [][2]string{{"shop", "Acme/Shop"}})
	var served []helper.Request
	serveFn = func(h *helper.Helper, req helper.Request) (any, error) {
		if helper.ChangeLock.TryLock() {
			helper.ChangeLock.Unlock()
			t.Error("starting the copy holds the change lock")
		}
		served = append(served, req)
		return helper.Ok(), nil
	}
	if m, _ := helper.ModeOf("reset"); m != helper.Unlocked {
		t.Fatal("reset is unlocked")
	}
	f.asRes = person.Result{Stdout: "inactive\n"}
	r := f.must(helper.Request{"op": "reset", "login": "pat@example.com", "name": "shop"})
	if r["started"] != true || len(served) != 1 || served[0]["on"] != "on" {
		t.Fatal(r, served)
	}
	if !slices.ContainsFunc(f.runs, func(x runCall) bool {
		return x.fn == "provision.u_unlink" && x.args[0] == "/home/pat/.config/tinyguy/serve/shop/start.state"
	}) {
		t.Fatal(f.runs)
	}
	last := f.asUser[len(f.asUser)-1]
	if !reflect.DeepEqual(last[2:], []string{"serve", "reset", "shop", "--wait"}) {
		t.Fatal(last)
	}
	f.asRes = person.Result{Stdout: "active\n"}
	served = nil
	r = f.must(helper.Request{"op": "reset", "login": "pat@example.com", "name": "shop"})
	if r["started"] != false || served != nil {
		t.Fatal(r)
	}
	f.asRes = person.Result{Code: 1, Stdout: "active\n", Stderr: "reset: ./reset failed\n"}
	_, err := f.handle(helper.Request{"op": "reset", "login": "pat@example.com", "name": "shop"})
	refusedWith(t, err, "reset failed (exit 1): reset: ./reset failed")
}

func TestResetInDryRun(t *testing.T) {
	f := newFixture(t, [][3]string{{"pat@example.com", "pat", "member"}}, [][2]string{{"shop", "Acme/Shop"}})
	f.h.DryRun = true
	if f.must(helper.Request{"op": "reset", "login": "pat@example.com", "name": "shop"})["ok"] != true {
		t.Fatal()
	}
	_, err := f.handle(helper.Request{"op": "reset", "login": "pat@example.com", "name": "nope"})
	refusedWith(t, err, "no project called nope")
}

// ---------------------------------------------------------------- seed files

type seedFixture struct {
	*fixture
	seedRoot string
	admin    helper.Request
}

func newSeed(t *testing.T) *seedFixture {
	f := newFixture(t, [][3]string{{"alice@example.com", "alice", "admin"}, {"pat@example.com", "pat", "member"}},
		[][2]string{{"shop", "Acme/Shop"}})
	cd := filepath.Join(f.root, "catalog.d")
	if err := config.WriteFile(config.CatalogFile("Acme/Shop", cd), config.CatalogTOML(config.CatalogEntry{Repo: "Acme/Shop", Label: "Shop"}), 0o644); err != nil {
		t.Fatal(err)
	}
	old, oldDecl, oldFree := serve.SeedRoot, seedDeclared, diskFree
	serve.SeedRoot = filepath.Join(f.root, "seed")
	seedDeclared = func(*helper.Helper, *config.Config) (map[string]*declaredRepo, error) {
		return map[string]*declaredRepo{"acme__shop": {Repo: "Acme/Shop", Names: []string{"accounts.sql.gz"},
			Files: map[string]string{"accounts.sql.gz": "Anonymized accounts"}}}, nil
	}
	t.Cleanup(func() { serve.SeedRoot, seedDeclared, diskFree = old, oldDecl, oldFree })
	return &seedFixture{f, serve.SeedRoot, helper.Request{"actor": "alice@example.com", "role": "admin"}}
}

func (s *seedFixture) put(data []byte, kv ...any) (any, int, error) {
	req := helper.Request{"repo": "acme/shop", "name": "accounts.sql.gz", "size": len(data)}
	for k, v := range s.admin {
		req[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		req[kv[i].(string)] = kv[i+1]
	}
	ready := 0
	r, err := SeedPut(s.h, req, bytes.NewReader(data), func() error { ready++; return nil })
	return r, ready, err
}

func (s *seedFixture) adminReq(kv ...any) helper.Request {
	r := helper.Request{}
	for k, v := range s.admin {
		r[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		r[kv[i].(string)] = kv[i+1]
	}
	return r
}

func mode(t *testing.T, p string) os.FileMode {
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestSeedUploadReplaceRemove(t *testing.T) {
	s := newSeed(t)
	data := make([]byte, 3*1024*1024+5) // more than one 1 MB piece
	rand.Read(data)
	r, ready, err := s.put(data)
	if err != nil || ready != 1 || asMap(t, r)["ok"] != true {
		t.Fatal(r, ready, err)
	}
	f := filepath.Join(s.seedRoot, "acme__shop", "accounts.sql.gz")
	if b, _ := os.ReadFile(f); !bytes.Equal(b, data) {
		t.Fatal("the file")
	}
	if mode(t, f) != 0o644 || mode(t, filepath.Dir(f)) != 0o755 || mode(t, s.seedRoot) != 0o750 {
		t.Fatal(mode(t, f), mode(t, filepath.Dir(f)), mode(t, s.seedRoot))
	}
	_, _, err = s.put([]byte("short"), "size", 100) // the upload stops early: the old file stays
	refusedWith(t, err, "the upload stopped after 5 of 100 bytes")
	if b, _ := os.ReadFile(f); !bytes.Equal(b, data) {
		t.Fatal("the old file stays")
	}
	if ents, _ := os.ReadDir(filepath.Dir(f)); len(ents) != 1 { // no partial file left
		t.Fatal(ents)
	}
	s.put([]byte("new"))
	if b, _ := os.ReadFile(f); string(b) != "new" {
		t.Fatal(string(b))
	}
	os.WriteFile(filepath.Join(filepath.Dir(f), "old.sql"), []byte("x"), 0o644) // not in [seed_files]
	lst := s.must(s.adminReq("op", "seed_list"))
	if lst["max"] != float64(5<<30) {
		t.Fatal(lst)
	}
	repos := lst["repos"].([]any)
	if len(repos) != 1 {
		t.Fatal(repos)
	}
	repo := repos[0].(map[string]any)
	if repo["repo"] != "Acme/Shop" || repo["dir"] != filepath.Dir(f) || repo["on_list"] != true {
		t.Fatal(repo)
	}
	type row struct {
		name     string
		declared bool
		present  bool
		size     any
	}
	var got []row
	for _, x := range repo["files"].([]any) {
		m := x.(map[string]any)
		got = append(got, row{m["name"].(string), m["declared"].(bool), m["present"].(bool), m["size"]})
	}
	if !reflect.DeepEqual(got, []row{{"accounts.sql.gz", true, true, float64(3)}, {"old.sql", false, true, float64(1)}}) {
		t.Fatal(got)
	}
	s.must(s.adminReq("op", "seed_remove", "repo", "Acme/Shop", "name", "accounts.sql.gz"))
	if _, err := os.Stat(f); !os.IsNotExist(err) {
		t.Fatal("removed")
	}
	repo = s.must(s.adminReq("op", "seed_list"))["repos"].([]any)[0].(map[string]any)
	files := repo["files"].([]any)
	if files[0].(map[string]any)["present"] != false || files[1].(map[string]any)["present"] != true {
		t.Fatal(files)
	}
	if _, ok := files[0].(map[string]any)["size"]; ok {
		t.Fatal("no size for a missing file")
	}
}

func TestSeedRefusalsBeforeAnythingIsRead(t *testing.T) {
	s := newSeed(t)
	cases := []struct {
		kv  []any
		err string
	}{{[]any{"role", "member"}, "admins only"}, {[]any{"repo", "acme/other"}, "isn't on this server's list"},
		{[]any{"name", ".env"}, "isn't a valid seed file name"}, {[]any{"name", "a/b.sql"}, "isn't a valid seed file name"},
		{[]any{"name", "../x"}, "'../x' isn't a valid seed file name"}, {[]any{"name", "other.sql"}, "isn't in the repository's [seed_files]"},
		{[]any{"size", 0}, "1 byte to 5 GB"}, {[]any{"size", 5<<30 + 1}, "1 byte to 5 GB"}, {[]any{"size", "3"}, "1 byte to 5 GB"},
		{[]any{"size", true}, "1 byte to 5 GB"}}
	for _, c := range cases {
		_, ready, err := s.put([]byte("abc"), c.kv...)
		refusedWith(t, err, c.err)
		if ready != 0 {
			t.Fatal("ready before a refusal")
		}
	}
	for _, kv := range [][]any{{"role", "member"}, {"name", "../x"}} {
		req := s.adminReq("op", "seed_remove", "repo", "Acme/Shop", "name", "accounts.sql.gz")
		req[kv[0].(string)] = kv[1]
		if _, err := s.handle(req); err == nil {
			t.Fatal(kv)
		}
	}
}

func TestSeedOneUploadAtATimeAndDiskSpace(t *testing.T) {
	s := newSeed(t)
	seedLock.Lock()
	_, _, err := s.put([]byte("abc"))
	seedLock.Unlock()
	refusedWith(t, err, "another seed file is uploading; try again when it has finished")
	diskFree = func(string) (int64, error) { return 1<<30 + 2, nil }
	_, _, err = s.put([]byte("abc"))
	refusedWith(t, err, "not enough free disk space: 1024 MB free, and an upload must leave 1 GB")
	if seedLock.TryLock() {
		seedLock.Unlock()
	} else {
		t.Fatal("the lock is released")
	}
}

func TestSeedFolderThatIsALink(t *testing.T) {
	s := newSeed(t)
	os.MkdirAll(s.seedRoot, 0o750)
	other := t.TempDir()
	os.Symlink(other, filepath.Join(s.seedRoot, "acme__shop"))
	_, _, err := s.put([]byte("abc"))
	refusedWith(t, err, "acme__shop isn't a folder")
}

func TestSeedStreamedThroughTheSocket(t *testing.T) {
	s := newSeed(t)
	d, err := os.MkdirTemp("/tmp", "tg")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(d)
	sock := filepath.Join(d, "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go s.h.ServeListener(ln, os.Getuid())
	data := make([]byte, 2*1024*1024+7)
	rand.Read(data)
	payload := func(kv ...any) map[string]any {
		p := map[string]any{"op": "seed_put", "actor": "alice@example.com", "role": "admin", "repo": "Acme/Shop", "name": "accounts.sql.gz"}
		for i := 0; i+1 < len(kv); i += 2 {
			p[kv[i].(string)] = kv[i+1]
		}
		return p
	}
	a, err := helperclient.RequestStream(payload("size", len(data)), bytes.NewReader(data), int64(len(data)), sock, 10*time.Second)
	if err != nil || pyjson.String(a) != `{"name": "accounts.sql.gz", "ok": true, "size": 2097159}` {
		t.Fatal(a, err)
	}
	f := filepath.Join(s.seedRoot, "acme__shop", "accounts.sql.gz")
	if b, _ := os.ReadFile(f); !bytes.Equal(b, data) {
		t.Fatal("the file")
	}
	a, _ = helperclient.RequestStream(payload("size", 10), strings.NewReader("abc"), 10, sock, 10*time.Second)
	if !strings.Contains(a.Error(), "the upload stopped after 3 of 10 bytes") {
		t.Fatal(a)
	}
	a, _ = helperclient.RequestStream(payload("size", 3, "actor", "pat@example.com", "role", "member"), strings.NewReader("abc"), 3, sock, 10*time.Second)
	if pyjson.String(a) != `{"error": "admins only", "ok": false}` { // refused before the file is sent
		t.Fatal(a)
	}
	if b, _ := os.ReadFile(f); !bytes.Equal(b, data) {
		t.Fatal("the file stays")
	}
}

func TestSeedDeclaredReadAsEachPerson(t *testing.T) {
	f := newFixture(t, [][3]string{{"alice@example.com", "alice", "admin"}, {"pat@example.com", "pat", "member"}},
		[][2]string{{"shop", "Acme/Shop"}, {"other", "Acme/Other"}})
	f.answer = func(fn string, args []any) any {
		if fn != "provision.u_seed_declared" {
			return nil
		}
		return []any{[]any{"acme/shop", []any{[]any{"accounts.sql.gz", "Anonymized accounts"}, []any{"../x", "bad"}}},
			[]any{"Elsewhere/Repo", []any{[]any{"a.sql", "x"}}}}
	}
	// account_exists reads the passwd file: alice and pat are there
	c, _ := f.h.Config()
	got, err := seedDeclaredFiles(f.h, c)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["acme__shop"].Repo != "Acme/Shop" || !reflect.DeepEqual(got["acme__shop"].Names, []string{"accounts.sql.gz"}) {
		t.Fatal(got)
	}
	n := 0
	for _, r := range f.runs {
		if r.fn == "provision.u_seed_declared" {
			n++
		}
	}
	if n != 2 {
		t.Fatal("as each person", f.runs)
	}
	f.h.DryRun = true
	if got, _ := seedDeclaredFiles(f.h, c); len(got) != 0 {
		t.Fatal(got)
	}
}

// ---------------------------------------------------------------- live help

func TestWatch(t *testing.T) {
	f := newFixture(t, [][3]string{{"alice@example.com", "alice", "admin"}, {"pat@example.com", "pat", "member"}}, nil)
	admin := func(kv ...any) helper.Request {
		r := helper.Request{"actor": "alice@example.com", "role": "admin", "unix": "pat"}
		for i := 0; i+1 < len(kv); i += 2 {
			r[kv[i].(string)] = kv[i+1]
		}
		return r
	}
	_, err := f.handle(helper.Request{"op": "watch_sessions", "actor": "pat@example.com", "role": "member", "unix": "pat"})
	refusedWith(t, err, "admins only")
	_, err = f.handle(admin("op", "watch_sessions", "unix", "nobody"))
	refusedWith(t, err, "no active person with that account")
	f.asRes = person.Result{Stdout: "web\t1\t100\nmain\t0\t300\nbad line\nx\t\t\n"}
	r := f.must(admin("op", "watch_sessions"))
	if pyjson.String(r["sessions"]) != `[{"activity": 300, "attached": 0, "name": "main"}, {"activity": 100, "attached": 1, "name": "web"}, {"activity": 0, "attached": 0, "name": "x"}]` ||
		r["account"] != "pat" || r["login"] != "pat@example.com" {
		t.Fatal(r)
	}
	f.asRes = person.Result{}
	f.must(admin("op", "watch_notice", "session", "web", "text", "Hi Pat! I'm looking at `web` (now) — ünïcode ok"))
	last := f.asUser[len(f.asUser)-1]
	if last[len(last)-1] != "Hi Pat Im looking at web (now)  ünïcode ok" || last[len(last)-2] != "web" {
		t.Fatalf("%q", last)
	}
	for _, kv := range [][]any{{"session", "-bad", "data", "x"}, {"session", "web", "data", ""}, {"session", "web", "data", 5},
		{"session", "web", "data", strings.Repeat("x", 2001)}} {
		_, err := f.handle(admin(append([]any{"op", "watch_keys"}, kv...)...))
		refusedWith(t, err, "bad session or keys")
	}
	f.asRes = person.Result{Stdout: "paused\n"}
	r = f.must(admin("op", "watch_keys", "session", "web", "data", "ls\r", "quiet", 0.2))
	last = f.asUser[len(f.asUser)-1]
	if r["paused"] != true || last[len(last)-1] != "1" || last[len(last)-2] != "web" || slices.Contains(last, "ls\r") {
		t.Fatal(r, last) // the keys go on stdin, never in the arguments
	}
	for q, want := range map[any]int{nil: 2, 3.2: 4, 50: 10, -5: 1, "2.5": 3, true: 1} {
		req := helper.Request{}
		if q != nil {
			req["quiet"] = q
		}
		if n, err := quietSeconds(req); err != nil || n != want {
			t.Fatal(q, n, err)
		}
	}
	if _, err := quietSeconds(helper.Request{"quiet": "soon"}); err == nil {
		t.Fatal("not a number")
	}
	// int(float("1e400") + 0.999): inf, an OverflowError (not a parse error)
	for _, q := range []any{"1e400", json.Number("1e400"), json.Number("-1e400")} {
		if _, err := quietSeconds(helper.Request{"quiet": q}); err == nil || !strings.Contains(err.Error(), "infinity") {
			t.Fatal(q, err)
		}
	}
	f.asRes = person.Result{Code: 1, Stderr: "can't find session: web\n"}
	_, err = f.handle(admin("op", "watch_keys", "session", "web", "data", "x"))
	refusedWith(t, err, "couldn't type into that session: can't find session: web")
}

// ---------------------------------------------------------------- printers

func TestWhoMayChangePrinters(t *testing.T) {
	f := newFixture(t, [][3]string{{"alice@x", "alice", "admin"}, {"pat@x", "pat", "member"}}, nil)
	f.h.DryRun = true
	_, err := f.handle(helper.Request{"op": "printers", "actor": "pat@x", "role": "member", "action": "add", "name": "P", "uri": "ipp://x/p"})
	refusedWith(t, err, "admins only") // members can't add or remove
	_, err = f.handle(helper.Request{"op": "printers", "actor": "pat@x", "role": "member", "action": "airprint-on", "name": "P"})
	refusedWith(t, err, "admins only")
	if f.must(helper.Request{"op": "printers", "actor": "alice@x", "role": "admin", "action": "add", "name": "P", "uri": "ipp://x/p"})["ok"] != true {
		t.Fatal()
	}
	old := jobOwner
	defer func() { jobOwner = old }()
	jobOwner = func(string) (string, error) { return "someone", nil }
	_, err = f.handle(helper.Request{"op": "printers", "login": "pat@x", "role": "member", "action": "cancel", "job": "P-1"})
	refusedWith(t, err, "you can cancel only your own print jobs") // not your job
	_, err = f.handle(helper.Request{"op": "printers", "login": "pat@x", "role": "admin", "action": "cancel", "job": "P-1"})
	refusedWith(t, err, "you can cancel only your own print jobs") // a member, whatever the request says
	if f.must(helper.Request{"op": "printers", "login": "alice@x", "actor": "alice@x", "role": "admin", "action": "cancel", "job": "P-1"})["ok"] != true {
		t.Fatal("an admin cancels anyone's job")
	}
	jobOwner = func(string) (string, error) { return "pat", nil }
	if f.must(helper.Request{"op": "printers", "login": "pat@x", "role": "member", "action": "cancel", "job": "P-1"})["ok"] != true {
		t.Fatal()
	}
}

func TestPrintersRun(t *testing.T) {
	f := newFixture(t, [][3]string{{"alice@x", "alice", "admin"}}, nil)
	var calls []string
	olds := []any{printerAdd, printerRemove, printerSetDefault, printerTestPage, printerCancel, printerAirPrint}
	defer func() {
		printerAdd = olds[0].(func(string, string, bool, string, string) error)
		printerRemove = olds[1].(func(string) error)
		printerSetDefault = olds[2].(func(string) error)
		printerTestPage = olds[3].(func(string) (string, error))
		printerCancel = olds[4].(func(string) error)
		printerAirPrint = olds[5].(func(string, bool, string, string) error)
	}()
	printerAirPrint = func(n string, on bool, as, by string) error {
		calls = append(calls, "airprint "+n+" "+pyjson.String(on)+" "+as+" "+by)
		return nil
	}
	printerAdd = func(n, uri string, d bool, info, loc string) error {
		calls = append(calls, "add "+n+" "+uri+" "+pyjson.String(d)+" "+info+" "+loc)
		return nil
	}
	printerRemove = func(n string) error { return &printersError{"a queue name is letters, digits, _ and -"} }
	printerTestPage = func(n string) (string, error) { return "request id is P-7 (1 file(s))", nil }
	admin := helper.Request{"op": "printers", "actor": "alice@x", "role": "admin"}
	with := func(kv ...any) helper.Request {
		r := helper.Request{}
		for k, v := range admin {
			r[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			r[kv[i].(string)] = kv[i+1]
		}
		return r
	}
	f.must(with("action", "add", "name", "P", "uri", "ipp://x/p", "default", 1, "info", "Office"))
	if !reflect.DeepEqual(calls, []string{"add P ipp://x/p true Office "}) {
		t.Fatal(calls)
	}
	calls = nil
	f.must(with("action", "airprint-on", "name", "P", "as", "Den"))
	f.must(with("action", "airprint-off", "name", "P"))
	if !reflect.DeepEqual(calls, []string{"airprint P true Den alice@x", "airprint P false  alice@x"}) {
		t.Fatal(calls)
	}
	if r := f.must(with("action", "test", "name", "P")); r["job"] != "request id is P-7 (1 file(s))" {
		t.Fatal(r)
	}
	_, err := f.handle(with("action", "explode"))
	refusedWith(t, err, "unknown printer action")
	printerSetDefault = func(string) error { return &printers.PrintError{Msg: "a queue name is letters, digits, _ and -"} }
	_, err = f.handle(with("action", "default", "name", "bad name!"))
	refusedWith(t, err, "a queue name is letters, digits, _ and -")
	_, err = f.handle(with("action", "remove", "name", "P")) // another failure isn't a refusal
	if err == nil || refusedErr(err) {
		t.Fatal(err)
	}
}

func refusedErr(err error) bool {
	_, ok := helper.Answer(nil, err).(*pyjson.Ordered)
	return ok && !strings.Contains(pyjson.String(helper.Answer(nil, err)), "the helper hit an error")
}

// printersError stands in for a printers failure that isn't a PrintError: not a refusal.
type printersError struct{ msg string }

func (e *printersError) Error() string { return e.msg }

// int(s["port"]) of serve.json: a number written as 20000.0 is still the port.
func TestIntOfServeDBNumbers(t *testing.T) {
	for v, want := range map[any]int{json.Number("20000"): 20000, json.Number("20000.0"): 20000, " 7 ": 7, true: 1, "x": 0} {
		if got := intOf(v); got != want {
			t.Errorf("intOf(%#v) = %d, want %d", v, got, want)
		}
	}
}

// subprocess.run's returncode of a command killed by a signal is -signal.
func TestRunReportsASignalAsMinusIt(t *testing.T) {
	r, err := runCommand([]string{"/bin/sh", "-c", "kill -TERM $$"}, nil, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if r.Code != -15 {
		t.Fatalf("code %d, want -15", r.Code)
	}
}
