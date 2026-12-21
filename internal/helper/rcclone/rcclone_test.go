package rcclone

// tests/test_core.py's clone_progress case, tests/test_remotecontrol.py's rc_status parts
// (the helper's answer, with u_facts' answer given), and gh_access, clone_state and
// _linger with the machine faked.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/github"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/remotecontrol"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/users"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	code := m.Run()
	done()
	os.Exit(code)
}

const now = 1_000_000

type fx struct {
	t      *testing.T
	root   string
	h      *helper.Helper
	runs   [][]string
	active bool
	asked  [][]string
}

func setup(t *testing.T) *fx {
	f := &fx{t: t, root: t.TempDir()}
	root := f.root
	os.WriteFile(filepath.Join(root, "m.toml"), []byte("domain = \"example.com\"\nadmin_account = \"tinyguy\"\n"), 0o644)
	os.WriteFile(filepath.Join(root, "passwd"), []byte(fmt.Sprintf("pat:x:1002:1002::%s:/bin/bash\n", filepath.Join(root, "home-pat"))), 0o644)
	os.WriteFile(filepath.Join(root, "group"), []byte("pat:x:1002:\n"), 0o644)
	asUser, runAs, gh, runF, sleep, nowF := person.AsUser, person.RunAs, GitHub, Run, Sleep, Now
	passwd, group, ld, ru, ae := pwd.PasswdFile, pwd.GroupFile, LingerDir, RunUserDir, AccountExists
	t.Cleanup(func() {
		person.AsUser, person.RunAs, GitHub, Run, Sleep, Now = asUser, runAs, gh, runF, sleep, nowF
		pwd.PasswdFile, pwd.GroupFile, LingerDir, RunUserDir, AccountExists = passwd, group, ld, ru, ae
	})
	t.Cleanup(audit.Capture(func(string) {}))
	pwd.PasswdFile, pwd.GroupFile = filepath.Join(root, "passwd"), filepath.Join(root, "group")
	reg := &users.Registry{Path: filepath.Join(root, "users.json"), Users: []*users.User{
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	h := helper.New()
	h.LoadConfig = func() (*config.Config, error) {
		return config.LoadWith(config.LoadOptions{Path: filepath.Join(root, "m.toml"), CatalogD: filepath.Join(root, "catalog.d")})
	}
	h.RegistryPath, h.ListsDir = reg.Path, filepath.Join(root, "lists")
	h.HomeOf = func(string) (string, error) { return "/home/pat", nil }
	f.h = h
	l := lists.PersonalList{Unix: "pat", Copies: []config.Project{{Name: "web", Repo: "acme/web", Label: "web"},
		{Name: "api", Repo: "acme/api", Label: "api"}, {Name: "lib", Repo: "acme/lib", Label: "lib"}}}
	lib, _ := l.Copy("lib")
	l, err := l.WithGroup(config.Workspace{Name: "g", Label: "G", Members: []config.Project{lib}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lists.Save(l, h.ListsDir); err != nil {
		t.Fatal(err)
	}
	facts := map[string]any{"web": map[string]any{"on": true, "activity": now - 10,
		"process": map[string]any{"pid": 3, "session_name": "tg-pat-web", "started": now - 60},
		"pointer": map[string]any{"session_id": "cse_01W", "pid": 3}},
		"api": map[string]any{"on": false}, "lib": map[string]any{"on": false}, "g": map[string]any{"on": true}}
	person.RunAs = func(unix, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
		if unix != "pat" || args[0] != "/home/pat" {
			t.Fatalf("run as %s %s %v", unix, fn, args)
		}
		if fn == "remotecontrol.u_sync" { // the titles: "want-<name>" stands for each one
			if len(args) != 2 {
				t.Fatal("u_sync takes the home and the spec: it renames nothing")
			}
			out := map[string]any{}
			for n := range args[1].(map[string]remotecontrol.SpecEntry) {
				out[n] = map[string]any{"want": "want-" + n, "on": facts[n].(map[string]any)["on"]}
			}
			return json.Marshal(out)
		}
		if fn != "remotecontrol.u_facts" {
			t.Fatalf("run as %s %s %v", unix, fn, args)
		}
		names := args[1].([]string)
		f.asked = append(f.asked, names)
		out := map[string]any{}
		for _, n := range names {
			out[n] = facts[n]
		}
		return json.Marshal(out)
	}
	person.AsUser = func(string, []string, person.Opts) (person.Result, error) { return person.Result{}, nil }
	Now = func() int64 { return now }
	Run = func(args []string, _ time.Duration) (person.Result, error) {
		f.runs = append(f.runs, args)
		code := 0
		if args[0] == "systemctl" && !f.active {
			code = 1
		}
		return person.Result{Args: args, Code: code}, nil
	}
	Sleep = func(time.Duration) {}
	return f
}

func (f *fx) do(req helper.Request) map[string]any {
	f.t.Helper()
	resp, err := f.h.Handle(req)
	if err != nil {
		f.t.Fatal(err)
	}
	b, _ := pyjson.Dumps(resp, pyjson.Default)
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func eq(t *testing.T, got, want any, why ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v: got %#v, want %#v", why, got, want)
	}
}

func TestCloneProgressFromGitOutput(t *testing.T) {
	prog := func(s string) map[string]any {
		b, _ := pyjson.Dumps(CloneProgress(s), pyjson.Default)
		var out map[string]any
		json.Unmarshal(b, &out)
		return out
	}
	log := "TINYGUY-PHASE Connecting to GitHub\nCloning into '.cloning-web'...\n" +
		"remote: Counting objects: 100% (5/5)\rReceiving objects:  10% (1/9)\rReceiving objects:  42% (4/9)\r"
	eq(t, prog(log), map[string]any{"phase": "Receiving objects", "pct": float64(42)})
	eq(t, prog(log + "Resolving deltas:  7% (1/12)\r")["phase"], "Resolving deltas")
	eq(t, prog(log + "TINYGUY-NOTE new branch x\nTINYGUY-DONE\n")["done"], true)
	got := prog(log + "fatal: could not read from remote\nTINYGUY-FAILED git clone failed\n")
	if !strings.Contains(got["failed"].(string), "git clone failed: fatal: could not read") {
		t.Fatal(got)
	}
	b, _ := pyjson.Dumps(CloneProgress(""), pyjson.Default)
	eq(t, string(b), `{"phase": "Starting", "pct": null}`)
}

func TestCloneState(t *testing.T) {
	f := setup(t)
	u := &users.User{Login: "pat@example.com", Unix: "pat", Status: "active"}
	var unlinked []string
	person.RunAs = func(unix, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
		unlinked = append(unlinked, fn+" "+args[0].(string))
		return json.RawMessage("null"), nil
	}
	st, _ := CloneState(f.h, u, "web", "TINYGUY-PHASE Switching to dev\n")
	eq(t, st, helper.Dict{"failed": "the clone stopped before it finished"})
	f.active = true
	st, _ = CloneState(f.h, u, "web", "TINYGUY-PHASE Switching to dev\n")
	eq(t, st, helper.Dict{"cloning": true, "phase": "Switching to dev", "pct": nil})
	st, _ = CloneState(f.h, u, "web", "TINYGUY-NOTE x\nTINYGUY-DONE\n") // as clone_progress: the end starts afresh
	eq(t, st, helper.Dict{"done": true, "note": ""})
	eq(t, unlinked, []string{"provision.u_unlink /home/pat/projects/.cloning-web.log"}, "the log goes once done, as them")
	st, _ = CloneState(f.h, u, "web", "TINYGUY-FAILED git clone failed\n")
	eq(t, st, helper.Dict{"failed": "git clone failed"})
	f.h.DryRun = true
	st, _ = CloneState(f.h, u, "web", "TINYGUY-DONE\n")
	if st != nil {
		t.Fatal(st)
	}
}

func TestRCStatusOne(t *testing.T) {
	f := setup(t)
	out := f.do(helper.Request{"op": "rc_status", "login": "pat@example.com", "name": "web"})
	eq(t, out["sessions"].(map[string]any)["web"], map[string]any{"name": "web", "kind": "copy", "on": true, "state": "connected",
		"session_name": "tg-pat-web", "agent": "claude", "started_at": float64(now - 60), "last_activity": float64(now - 10),
		"url": "https://claude.ai/code/session_01W"})
	eq(t, f.asked, [][]string{{"web"}})
	g := f.do(helper.Request{"op": "rc_status", "login": "pat@example.com", "name": "g"})["sessions"].(map[string]any)["g"]
	eq(t, g.(map[string]any)["state"], "offline")
	lib := f.do(helper.Request{"op": "rc_status", "login": "pat@example.com", "name": "lib"})["sessions"].(map[string]any)["lib"]
	eq(t, lib, map[string]any{"name": "lib", "kind": "copy", "on": false, "state": "off", "session_name": "want-g",
		"agent": "claude", "group": "g"}, "a group member: its group's name")
	api := f.do(helper.Request{"op": "rc_status", "login": "pat@example.com", "name": "api"})["sessions"].(map[string]any)["api"]
	eq(t, api.(map[string]any)["session_name"], "want-api")
}

func TestRCStatusUnknownName(t *testing.T) {
	f := setup(t)
	eq(t, f.do(helper.Request{"op": "rc_status", "login": "pat@example.com", "name": "nope"}),
		map[string]any{"ok": false, "code": "not_found", "error": "you have no copy or group called nope"})
}

func TestRCStatusEveryOne(t *testing.T) {
	f := setup(t)
	out := f.do(helper.Request{"op": "rc_status", "login": "pat@example.com"})
	eq(t, f.asked, [][]string{{"web", "api", "lib", "g"}})
	s := out["sessions"].(map[string]any)
	eq(t, []any{s["web"].(map[string]any)["state"], s["g"].(map[string]any)["kind"]}, []any{"connected", "group"})
	if m, _ := helper.ModeOf("rc_status"); m != helper.ReadOnly {
		t.Fatal("rc_status is read-only")
	}
}

func TestGhAccess(t *testing.T) {
	f := setup(t)
	u := &users.User{Login: "pat@example.com", Unix: "pat", Status: "active"}
	AccountExists = func(string) bool { return true }
	meta := helper.Dict{}
	var added []string
	GitHub.Meta = func(*helper.Helper, *users.User) (helper.Dict, error) { return meta, nil }
	GitHub.Shared = func(*helper.Helper) (helper.Dict, error) { return helper.Dict{}, nil }
	GitHub.Add = func(h *helper.Helper, u *users.User, token, name string, shared bool) (any, error) {
		added = append(added, token+" "+name)
		meta = helper.Dict{"abc": helper.Dict{}}
		return nil, nil
	}
	GitHub.Pick = func(meta, shared helper.Dict) map[string]github.Pick {
		if len(meta) == 0 {
			return map[string]github.Pick{}
		}
		return map[string]github.Pick{"O/web": {ID: "abc"}, "O/api": {ID: "abc"}}
	}
	tok := "ghp_" + strings.Repeat("a", 30)
	person.AsUser = func(unix string, args []string, o person.Opts) (person.Result, error) {
		eq(t, args, []string{"gh", "auth", "token", "--hostname", "github.com"})
		return person.Result{Stdout: tok + "\n"}, nil
	}
	repos, known, err := GhAccess(f.h, u)
	if err != nil || !known {
		t.Fatal(err)
	}
	eq(t, repos, []string{"O/api", "O/web"})
	eq(t, added, []string{tok + " GitHub"}, "their gh login becomes the first token")
	AccountExists = func(string) bool { return false }
	if _, known, _ := GhAccess(f.h, u); known {
		t.Fatal("not known without an account")
	}
}

func TestLinger(t *testing.T) {
	f := setup(t)
	u := &users.User{Login: "pat@example.com", Unix: "pat", Status: "active"}
	LingerDir, RunUserDir = filepath.Join(f.root, "linger"), filepath.Join(f.root, "run")
	err := Linger(f.h, u)
	if !refused.Is(err) || err.Error() != "your systemd user session didn't start; try again" {
		t.Fatal(err)
	}
	eq(t, f.runs[0], []string{"loginctl", "enable-linger", "pat"})
	os.MkdirAll(filepath.Join(RunUserDir, "1002"), 0o755)
	os.WriteFile(filepath.Join(RunUserDir, "1002", "bus"), nil, 0o600)
	os.MkdirAll(LingerDir, 0o755)
	os.WriteFile(filepath.Join(LingerDir, "pat"), nil, 0o644)
	f.runs = nil
	if err := Linger(f.h, u); err != nil {
		t.Fatal(err)
	}
	eq(t, len(f.runs), 0, "linger is on already")
}

func TestCloneUnit(t *testing.T) {
	eq(t, CloneUnit("bob", "x"), "tinyguy-clone-bob_x.service")
}

func TestUnitScriptKeepsTheShellsDollarsFromSystemd(t *testing.T) {
	if got := UnitScript(`tf="$HOME/${repo/\//__}.token" $1`); got != `tf="$$HOME/$${repo/\//__}.token" $$1` {
		t.Fatal(got)
	}
	// the clone job's script has the expansion systemd would take for its own
	if !strings.Contains(CloneScript, `${repo/\//__}`) || strings.Contains(strings.ReplaceAll(UnitScript(CloneScript), "$$", ""), "$") {
		t.Fatal("a $ in the clone job's script reaches systemd as it is")
	}
}
