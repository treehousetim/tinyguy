package accounts

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/apitokens"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/sites"
	"github.com/treehousetim/tinyguy/internal/mail"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/scans"
	"github.com/treehousetim/tinyguy/internal/serve"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/users"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	code := m.Run()
	done()
	os.Exit(code)
}

// ---------------------------------------------------------------- fixtures

// world is one test's machine: its files, and what the fakes saw.
type world struct {
	t       *testing.T
	root    string
	h       *helper.Helper
	mu      sync.Mutex
	audits  []string
	cmds    [][]string
	asUser  [][]string
	limits  []string // "set <account>" / "drop <account>": the memory limits' fakes
	answers func(args []string) person.Result
}

// newWorld is ProvisionTests' setUp: the multi-user config with the catalog's Org/web, a
// user list file, dry_run, the audit captured.
func newWorld(t *testing.T, dryRun bool, conf string, people ...*users.User) *world {
	t.Helper()
	root := t.TempDir()
	w := &world{t: t, root: root}
	if conf == "" {
		conf = "domain = \"tinyguy.example.com\"\ndashboard_host = \"tinyguy.example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n" +
			"[[project]]\nname = \"web\"\nrepo = \"Org/web\"\nhost = \"web\"\nupstream = \"127.0.0.1:8080\"\n"
	}
	if err := os.WriteFile(filepath.Join(root, "m.toml"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := &users.Registry{Path: filepath.Join(root, "users.json"), Users: people}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	h := helper.New()
	h.LoadConfig = func() (*config.Config, error) {
		return config.LoadWith(config.LoadOptions{Path: filepath.Join(root, "m.toml"), CatalogD: filepath.Join(root, "catalog.d"),
			CatalogGroupsD: filepath.Join(root, "catalog-groups.d")})
	}
	h.RegistryPath, h.ListsDir, h.CatalogD = reg.Path, filepath.Join(root, "lists"), filepath.Join(root, "catalog.d")
	h.CatalogGroupsD = filepath.Join(root, "catalog-groups.d")
	h.HomeOf = func(unix string) (string, error) { return filepath.Join(root, "homes", unix), nil }
	h.DryRun = dryRun
	w.h = h

	t.Cleanup(audit.Capture(func(line string) {
		w.mu.Lock()
		w.audits = append(w.audits, line)
		w.mu.Unlock()
	}))
	oldAsUser, oldRun, oldRunAs, oldChmod := person.AsUser, Run, person.RunAs, chmod
	person.AsUser = func(unix string, args []string, o person.Opts) (person.Result, error) {
		w.mu.Lock()
		w.asUser = append(w.asUser, append([]string{unix}, args...))
		w.mu.Unlock()
		if w.answers != nil {
			return w.answers(args), nil
		}
		return person.Result{Args: args}, nil
	}
	Run = func(args []string, check, capture bool, timeout time.Duration) error {
		w.mu.Lock()
		w.cmds = append(w.cmds, args)
		w.mu.Unlock()
		return nil
	}
	chmod = func(string, os.FileMode) error { return nil }
	person.RunAs = func(unix, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
		if fn == "provision.u_kinds" {
			n := len(args[0].([]string))
			out := make([]string, n)
			for i := range out {
				out[i] = "file"
			}
			return json.Marshal(out)
		}
		return json.RawMessage("null"), nil
	}
	t.Cleanup(func() { person.AsUser, Run, person.RunAs, chmod = oldAsUser, oldRun, oldRunAs, oldChmod })
	set(t, &personLimits, func(h *helper.Helper, unix string) error {
		w.limits = append(w.limits, "set "+unix)
		return nil
	})
	set(t, &dropLimits, func(h *helper.Helper, unix string) (bool, error) {
		w.limits = append(w.limits, "drop "+unix)
		return true, nil
	})
	return w
}

// accounts writes passwd and group files: name -> uid (gecos "tinyguy <login>" when a login
// is given as name=login).
func (w *world) accounts(entries ...string) {
	w.t.Helper()
	var b strings.Builder
	for i, e := range entries {
		name, gecos, _ := strings.Cut(e, "=")
		uid := 1001 + i
		fmt.Fprintf(&b, "%s:x:%d:%d:%s:%s:/bin/bash\n", name, uid, uid, gecos, filepath.Join(w.root, "homes", name))
	}
	p, g := filepath.Join(w.root, "passwd"), filepath.Join(w.root, "group")
	os.WriteFile(p, []byte(b.String()), 0o644)
	os.WriteFile(g, []byte("dev:x:1000:\n"), 0o644)
	oldP, oldG := pwd.PasswdFile, pwd.GroupFile
	pwd.PasswdFile, pwd.GroupFile = p, g
	w.t.Cleanup(func() { pwd.PasswdFile, pwd.GroupFile = oldP, oldG })
}

func (w *world) handle(req helper.Request) (map[string]any, error) {
	w.t.Helper()
	resp, err := w.h.Handle(req)
	if err != nil {
		return nil, err
	}
	b, err := pyjson.Dumps(resp, pyjson.Default)
	if err != nil {
		w.t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		w.t.Fatal(err)
	}
	return m, nil
}

func (w *world) must(req helper.Request) map[string]any {
	w.t.Helper()
	m, err := w.handle(req)
	if err != nil {
		w.t.Fatalf("%v: %v", req, err)
	}
	return m
}

func user(login, unix, role, status string) *users.User {
	return &users.User{Login: login, Unix: unix, Role: role, Status: status}
}

// set replaces a package variable for one test.
func set[T any](t *testing.T, p *T, v T) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// ---------------------------------------------------------------- ProvisionTests

func TestAdminOpsNeedAdmin(t *testing.T) {
	w := newWorld(t, true, "")
	for _, op := range []string{"list", "invite", "set_role", "revoke"} {
		_, err := w.handle(helper.Request{"op": op, "actor": "pat@example.com", "role": "member", "login": "x@y.z"})
		if !refused.Is(err) {
			t.Errorf("%s: %v", op, err)
		}
	}
	if _, err := w.handle(helper.Request{"op": "rm -rf /"}); !refused.Is(err) {
		t.Error(err)
	}
}

func TestInviteThenWelcome(t *testing.T) {
	w := newWorld(t, true, "")
	r := w.must(helper.Request{"op": "invite", "actor": "alice@example.com", "role": "admin", "login": "Pat@example.com"})
	if !strings.Contains(r["invitation"].(string), "/welcome?code=") {
		t.Fatal(r)
	}
	if reg, _ := users.Load(w.h.RegistryPath); reg.ByLogin("pat@example.com") != nil {
		t.Fatal("dry_run saves nothing")
	}
	reg := &users.Registry{Path: w.h.RegistryPath}
	_, code, err := reg.Invite("pat@example.com", "", "", "tinyguy", 0)
	if err != nil {
		t.Fatal(err)
	}
	reg.Save()
	if _, err := w.handle(helper.Request{"op": "welcome", "login": "pat@example.com", "code": "wrong"}); !users.IsError(err) {
		t.Fatal(err)
	}
	// bound to the login
	if _, err := w.handle(helper.Request{"op": "welcome", "login": "someone@else.org", "code": code}); !users.IsError(err) {
		t.Fatal(err)
	}
	w.audits = nil
	r = w.must(helper.Request{"op": "welcome", "login": "pat@example.com", "code": code})
	if r["account"] != "pat" || len(w.audits) == 0 {
		t.Fatal(r, w.audits)
	}
}

func TestInviteEmail(t *testing.T) {
	w := newWorld(t, true, "")
	base := func(login string, email bool) helper.Request {
		return helper.Request{"op": "invite", "actor": "alice@example.com", "role": "admin", "email": email, "login": login}
	}
	r := w.must(base("pat@example.com", true)) // dry_run: mail never "ready"
	if r["mailed"] != false || !strings.Contains(r["mail_error"].(string), "doesn't send mail") {
		t.Fatal(r)
	}
	w.h.DryRun = false // (the registry is saved from here on: a file of the test's own)
	set(t, &mailReadyFn, func(*helper.Helper) bool { return true })
	var sent [][]any
	var sendErr error
	set(t, &mailSend, func(h *helper.Helper, to []string, subject, body string) error {
		sent = append(sent, []any{to, subject, body})
		return sendErr
	})
	r = w.must(base("pat@example.com", true))
	if r["mailed"] != true || len(sent) != 1 {
		t.Fatal(r, sent)
	}
	if !reflect.DeepEqual(sent[0][0], []string{"pat@example.com"}) || !strings.Contains(sent[0][2].(string), "/welcome?code=") {
		t.Fatal(sent)
	}
	if sent[0][1] != "Your invitation to tinyguy.example.com" ||
		!strings.HasSuffix(sent[0][2].(string), "\n(Sent for alice@example.com from tinyguy.example.com.)\n") {
		t.Fatal(sent)
	}
	sendErr = &mail.Error{Msg: "relay said no"}
	r = w.must(base("sam@example.com", true))
	if r["mailed"] != false || !strings.Contains(r["mail_error"].(string), "relay said no") {
		t.Fatal(r)
	}
	if r["ok"] != true {
		t.Fatal("the invitation still exists; it can be copied")
	}
	r = w.must(base("pat@example.com", false))
	if _, ok := r["mail_error"]; ok {
		t.Fatal(r)
	}
}

func TestGitValidation(t *testing.T) {
	w := newWorld(t, true, "", user("pat@example.com", "pat", "member", "active"),
		user("new@example.com", "new", "member", "invited"))
	// not active yet
	if _, err := w.handle(helper.Request{"op": "git", "login": "new@example.com", "name": "N", "email": "n@x.org"}); !refused.Is(err) {
		t.Fatal(err)
	}
	for _, bad := range []helper.Request{{"name": "", "email": "p@x.org"}, {"name": "Pat", "email": "not-an-email"},
		{"name": "Pat\n[core]", "email": "p@x.org"}} {
		bad["op"], bad["login"] = "git", "pat@example.com"
		if _, err := w.handle(bad); !refused.Is(err) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	r := w.must(helper.Request{"op": "git", "login": "pat@example.com", "name": "Pat", "email": "1+pat@users.noreply.github.com"})
	if r["ok"] != true {
		t.Fatal(r)
	}
}

func TestGitSetsTheirIdentity(t *testing.T) {
	w := newWorld(t, false, "", user("pat@example.com", "pat", "member", "active"))
	w.must(helper.Request{"op": "git", "login": "pat@example.com", "name": "  Pat  ", "email": "pat@example.com"})
	want := [][]string{{"pat", "git", "config", "--global", "--", "user.name", "Pat"},
		{"pat", "git", "config", "--global", "--", "user.email", "pat@example.com"},
		{"pat", "git", "config", "--global", "--", "init.defaultBranch", "main"}}
	if !reflect.DeepEqual(w.asUser, want) {
		t.Fatal(w.asUser)
	}
	// a name or email that starts with "-" is a value after "--", never an option
	w.asUser = nil
	w.must(helper.Request{"op": "git", "login": "pat@example.com", "name": "--file=/tmp/x", "email": "-p@example.com"})
	want = [][]string{{"pat", "git", "config", "--global", "--", "user.name", "--file=/tmp/x"},
		{"pat", "git", "config", "--global", "--", "user.email", "-p@example.com"},
		{"pat", "git", "config", "--global", "--", "init.defaultBranch", "main"}}
	if !reflect.DeepEqual(w.asUser, want) {
		t.Fatal(w.asUser)
	}
	if git, err := exec.LookPath("git"); err == nil { // and git reads it so
		home := t.TempDir()
		for _, c := range want {
			cmd := exec.Command(git, c[2:]...)
			cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1"}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatal(c, string(out), err)
			}
		}
		b, _ := os.ReadFile(filepath.Join(home, ".gitconfig"))
		if !strings.Contains(string(b), "name = --file=/tmp/x\n") || !strings.Contains(string(b), "email = -p@example.com\n") {
			t.Fatal(string(b))
		}
	}
	w.answers = func(args []string) person.Result {
		return person.Result{Code: 1, Stderr: "  error: could not lock config file\n"}
	}
	_, err := w.handle(helper.Request{"op": "git", "login": "pat@example.com", "name": "Pat", "email": "pat@example.com"})
	if r, ok := refused.As(err); !ok || r.Msg != "git config failed: error: could not lock config file" {
		t.Fatal(err)
	}
}

func TestStatus(t *testing.T) {
	w := newWorld(t, true, "", user("new@example.com", "new", "member", "invited"))
	s := w.must(helper.Request{"op": "status", "login": "new@example.com"})
	if s["account"] != "new" || s["status"] != "invited" || !reflect.DeepEqual(s["repos"], []any{"Org/web"}) {
		t.Fatal(s)
	}
	steps := s["steps"].(map[string]any)
	for k, v := range steps {
		if v != false {
			t.Fatal(k, steps)
		}
	}
	if _, ok := steps["claude"]; !ok {
		t.Fatal(steps)
	}
	if _, err := w.handle(helper.Request{"op": "status", "login": "stranger@x.org"}); err == nil ||
		err.Error() != "not on this machine's user list" {
		t.Fatal(err)
	}
	// No Claude step on the welcome page when Claude Code is off
	load := w.h.LoadConfig
	w.h.LoadConfig = func() (*config.Config, error) {
		c, err := load()
		if err == nil {
			c.Agents.Claude = false
		}
		return c, err
	}
	s = w.must(helper.Request{"op": "status", "login": "new@example.com"})
	if _, ok := s["steps"].(map[string]any)["claude"]; ok {
		t.Fatal(s)
	}
}

// ---------------------------------------------------------------- SharedGitHubTokenTests (op_status)

func TestWelcomeGitHubStepWithASharedToken(t *testing.T) {
	// The GitHub step: done with their own gh login, or when every repository on the list
	// has a token their copies use (a shared one, or their own); the shared ones in use
	// are named.
	const tid, mineID = "aaaaaaaaaaaa", "bbbbbbbbbbbb"
	conf := "domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n" +
		"[[project]]\nname = \"web\"\nrepo = \"O/web\"\nhost = \"web\"\n" +
		"[[project]]\nname = \"api\"\nrepo = \"O/api\"\nhost = \"api\"\n"
	w := newWorld(t, false, conf, user("pat@example.com", "pat", "member", "active"),
		user("alice@example.com", "alice", "admin", "active"))
	w.accounts("pat=tinyguy pat@example.com", "alice")
	var shared, mine helper.Dict
	set(t, &ghShared, func(*helper.Helper) (helper.Dict, error) { return shared, nil })
	set(t, &ghMeta, func(*helper.Helper, *users.User) (helper.Dict, error) { return mine, nil })
	status := func(ghLogin bool, sh, me helper.Dict) map[string]any {
		shared, mine = sh, me
		w.answers = func(args []string) person.Result {
			switch {
			case len(args) >= 3 && args[0] == "gh" && args[1] == "auth" && args[2] == "status":
				if ghLogin {
					return person.Result{}
				}
				return person.Result{Code: 1}
			case len(args) >= 3 && args[0] == "gh" && args[1] == "api" && args[2] == "user":
				return person.Result{Stdout: "pat-gh\t42\tPat\n"}
			}
			return person.Result{}
		}
		return w.must(helper.Request{"op": "status", "login": "pat@example.com"})
	}
	tok := func(name string, added int, repos ...string) map[string]any {
		r := make([]any, len(repos))
		for i, x := range repos {
			r[i] = x
		}
		return map[string]any{"name": name, "added": json.Number(fmt.Sprint(added)), "repos": r}
	}
	steps := func(s map[string]any) map[string]any { return s["steps"].(map[string]any) }
	machine := []any{map[string]any{"repo": "O/api", "name": "machine"}, map[string]any{"repo": "O/web", "name": "machine"}}
	both := helper.Dict{tid: tok("machine", 1, "O/api", "O/web")}
	s := status(false, both, nil)
	if steps(s)["github"] != true || !reflect.DeepEqual(s["github_shared"], machine) ||
		!reflect.DeepEqual(s["github_uncovered"], []any{}) {
		t.Fatal(s)
	}
	if _, ok := s["github_noreply"]; ok {
		t.Fatal("the shared token's GitHub account isn't theirs")
	}
	// One repository not covered: their own token is still needed
	s = status(false, helper.Dict{tid: tok("machine", 1, "O/api")}, nil)
	if steps(s)["github"] != false || !reflect.DeepEqual(s["github_shared"], machine[:1]) ||
		!reflect.DeepEqual(s["github_uncovered"], []any{"O/web"}) {
		t.Fatal(s)
	}
	// ... or covered by a token of their own
	s = status(false, helper.Dict{tid: tok("machine", 1, "O/api")}, helper.Dict{mineID: tok("pat's", 2, "O/web")})
	if steps(s)["github"] != true || !reflect.DeepEqual(s["github_shared"], machine[:1]) {
		t.Fatal(s)
	}
	// No shared token, no gh login: not done; their gh login: done, and filled in from GitHub
	s = status(false, helper.Dict{}, nil)
	if steps(s)["github"] != false || !reflect.DeepEqual(s["github_shared"], []any{}) {
		t.Fatal(s)
	}
	s = status(true, both, nil)
	if steps(s)["github"] != true || s["github_noreply"] != "42+pat-gh@users.noreply.github.com" ||
		s["github_login"] != "pat-gh" || s["github_name"] != "Pat" || !reflect.DeepEqual(s["github_shared"], machine) {
		t.Fatal(s)
	}
	if steps(s)["account"] != true || steps(s)["claude"] != true {
		t.Fatal(s)
	}
}

func TestStatusRepairsAgentsAndKeepsGoingWhenTokensDontRead(t *testing.T) {
	conf := "domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n[agents]\nclaude = true\ngrok = true\nagy = true\n"
	w := newWorld(t, false, conf, user("pat@example.com", "pat", "member", "active"))
	w.accounts("pat=tinyguy pat@example.com")
	person.RunAs = func(unix, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
		return json.Marshal(make([]string, len(args[0].([]string)))) // nothing installed yet
	}
	var installs []string
	set(t, &ensureClaude, func(h *helper.Helper, unix, home string, on bool) (string, error) {
		installs = append(installs, "claude "+unix+" "+filepath.Base(home))
		return "installed Claude Code", nil
	})
	set(t, &ensureGrok, func(h *helper.Helper, unix string, on bool, version string) (string, error) {
		installs = append(installs, "grok "+version)
		return "installed Grok Build", nil
	})
	set(t, &ensureAgy, func(h *helper.Helper, unix string, on bool, version string) (string, error) {
		installs = append(installs, "agy "+version)
		return "installed agy", nil
	})
	set(t, &wantedVersion, func(id string, c *config.Config) string { return "9.9.9-" + id })
	set(t, &ghShared, func(*helper.Helper) (helper.Dict, error) { return nil, &person.Error{Msg: "tokens.json as pat: no"} })
	w.answers = func(args []string) person.Result {
		if args[0] == "git" && args[len(args)-1] == "user.email" {
			return person.Result{Stdout: "pat@example.com\n"}
		}
		return person.Result{Code: 1}
	}
	s := w.must(helper.Request{"op": "status", "login": "pat@example.com"})
	if !reflect.DeepEqual(installs, []string{"claude pat pat", "grok 9.9.9-grok", "agy 9.9.9-agy"}) {
		t.Fatal(installs)
	}
	if s["claude_install"] != "installed Claude Code" || s["grok_install"] != "installed Grok Build" || s["agy_install"] != "installed agy" {
		t.Fatal(s)
	}
	st := s["steps"].(map[string]any)
	if st["git"] != true || st["claude"] != false || st["github"] != false || s["git_email"] != "pat@example.com" {
		t.Fatal(s)
	}
}

// ---------------------------------------------------------------- welcome (not dry)

func TestWelcomeMakesTheAccount(t *testing.T) {
	w := newWorld(t, false, "", user("alice@example.com", "alice", "admin", "active"))
	reg, _ := users.Load(w.h.RegistryPath)
	_, code, _ := reg.Invite("pat@example.com", "", "", "tinyguy", 0)
	reg.Save()
	w.accounts("alice")
	// useradd makes the account: the passwd file gets it
	Run = func(args []string, check, capture bool, timeout time.Duration) error {
		w.cmds = append(w.cmds, args)
		if args[0] == "useradd" {
			f, _ := os.OpenFile(pwd.PasswdFile, os.O_APPEND|os.O_WRONLY, 0)
			fmt.Fprintf(f, "pat:x:1002:1002:tinyguy pat@example.com:/home/pat:/bin/bash\n")
			f.Close()
		}
		return nil
	}
	set(t, &ensurePersonAgents, func(h *helper.Helper, u *users.User, c *config.Config) ([]string, error) {
		return []string{"installed Claude Code"}, nil
	})
	set(t, &linger, func(*helper.Helper, *users.User) error { return nil })
	set(t, &ghShared, func(*helper.Helper) (helper.Dict, error) { return helper.Dict{"x": map[string]any{}}, nil })
	relinked := 0
	set(t, &ghRelink, func(h *helper.Helper, u *users.User, meta, shared helper.Dict) error {
		relinked++
		if len(meta) != 0 || shared != nil {
			t.Error(meta, shared)
		}
		return errors.New("as pat: timed out")
	})
	w.answers = func(args []string) person.Result {
		if len(args) == 3 && args[0] == "bash" && strings.Contains(args[2], "dockerd-rootless") {
			return person.Result{Stdout: "ok\n"}
		}
		return person.Result{}
	}
	r := w.must(helper.Request{"op": "welcome", "login": "Pat@example.com", "code": code})
	want := []any{"created account pat", "installed Claude Code", "set up your own Docker", "started their web terminal"}
	if r["account"] != "pat" || !reflect.DeepEqual(r["done"], want) || relinked != 1 {
		t.Fatal(r, relinked)
	}
	if !reflect.DeepEqual(w.cmds, [][]string{{"groupadd", "-f", "dev"},
		{"useradd", "--create-home", "--shell", "/bin/bash", "--groups", "dev", "--comment", "tinyguy pat@example.com", "pat"},
		{"systemctl", "enable", "--now", "tinyguy-term@pat.service"}}) {
		t.Fatal(w.cmds)
	}
	if reg, _ := users.Load(w.h.RegistryPath); reg.ByLogin("pat@example.com").Status != "active" {
		t.Fatal("activated and saved")
	}
	if !reflect.DeepEqual(w.limits, []string{"set pat"}) {
		t.Fatal("memory limits", w.limits)
	}
}

func TestWelcomeRefusesAccountsItDidntMake(t *testing.T) {
	w := newWorld(t, false, "", user("alice@example.com", "alice", "admin", "active"))
	reg, _ := users.Load(w.h.RegistryPath)
	_, code, _ := reg.Invite("pat@example.com", "", "", "tinyguy", 0)
	reg.Save()
	w.accounts("alice", "pat=someone else")
	_, err := w.handle(helper.Request{"op": "welcome", "login": "pat@example.com", "code": code})
	if err == nil || err.Error() != "an account called pat already exists: the account name comes from the Tailscale login, so this login can't get one here (ask an admin)" {
		t.Fatal(err)
	}
	if len(w.cmds) != 0 {
		t.Fatal(w.cmds)
	}
}

// ---------------------------------------------------------------- docker

func TestEnsureDockerNotes(t *testing.T) {
	w := newWorld(t, false, "", user("pat@example.com", "pat", "member", "active"),
		user("alice@example.com", "alice", "admin", "active"))
	set(t, &linger, func(*helper.Helper, *users.User) error { return nil })
	for out, want := range map[string]string{"already\n": "Docker already set up", "x\nupdated\n": "Docker updated (restarted)",
		"ok\n": "set up your own Docker", "": "set up your own Docker"} {
		w.answers = func([]string) person.Result { return person.Result{Stdout: out} }
		r := w.must(helper.Request{"op": "docker", "login": "pat@example.com"})
		if r["ok"] != true || r["note"] != want {
			t.Errorf("%q: %v", out, r)
		}
	}
	w.answers = func([]string) person.Result { return person.Result{Code: 1, Stdout: "docker isn't answering\n"} }
	r := w.must(helper.Request{"op": "docker", "login": "pat@example.com", "actor": "pat@example.com"})
	if r["ok"] != false || r["note"] != "Docker didn't set up (an admin can retry: dev users docker <login>)" {
		t.Fatal(r)
	}
	// Someone else's Docker: admins only
	if _, err := w.handle(helper.Request{"op": "docker", "login": "pat@example.com", "actor": "bob@example.com", "role": "member"}); !refused.Is(err) {
		t.Fatal(err)
	}
	w.must(helper.Request{"op": "docker", "login": "pat@example.com", "actor": "alice@example.com", "role": "admin"})
	if users.Hooks.Docker == nil || users.Hooks.StopPerson == nil {
		t.Fatal("dev users docker / revoke run the helper's steps")
	}
}

// ---------------------------------------------------------------- list, roles

func TestListAndSetRole(t *testing.T) {
	alice := user("alice@example.com", "alice", "admin", "active")
	pat := user("pat@example.com", "pat", "member", "invited")
	pat.InviteHash, pat.InviteExpires = "abc", 99
	w := newWorld(t, false, "", alice, pat)
	set(t, &mailReadyFn, func(*helper.Helper) bool { return true })
	resp, err := w.h.Handle(helper.Request{"op": "list", "actor": "alice@example.com", "role": "admin"})
	if err != nil {
		t.Fatal(err)
	}
	b := string(pyjson.MustDumps(resp, pyjson.Default))
	if strings.Contains(b, "invite_hash") || !strings.HasPrefix(b, `{"users": [{"login": "alice@example.com", "unix": "alice", "role": "admin", "status": "active", "name": "", "invite_expires": 0, "created": 0}`) ||
		!strings.HasSuffix(b, `], "mail": true}`) {
		t.Fatal(b)
	}
	w.must(helper.Request{"op": "set_role", "actor": "alice@example.com", "role": "admin", "login": "pat@example.com", "new_role": "admin"})
	if reg, _ := users.Load(w.h.RegistryPath); reg.ByLogin("pat@example.com").Role != "admin" {
		t.Fatal("saved")
	}
	_, err = w.handle(helper.Request{"op": "set_role", "actor": "alice@example.com", "role": "admin", "login": "pat@example.com", "new_role": "owner"})
	if !users.IsError(err) {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------- revoke (RootStaysOutOfHomesTests)

func TestRevokeStopsWhatTheyRun(t *testing.T) {
	w := newWorld(t, false, "domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n",
		user("pat@example.com", "pat", "member", "active"), user("x@example.com", "x-pat", "member", "active"),
		user("alice@example.com", "alice", "admin", "active"))
	w.accounts("alice", "pat", "x-pat") // pat: uid 1002
	db := helper.Dict{"slots": map[string]any{}, "sites": map[string]any{
		"web-pat":   map[string]any{"unix": "pat", "copy": "web", "port": json.Number("20000")},
		"web-alice": map[string]any{"unix": "alice", "copy": "web", "port": json.Number("21000")}}}
	toks := helper.Dict{"t1": map[string]any{"id": "t1", "name": "web", "owner": "pat@example.com", "owner_unix": "pat",
		"shared": true, "repos": []any{"O/web"}, "created": json.Number("1")}}
	var saved, routed, savedToks, relinked int
	var written []string
	set(t, &serveDB, func(*helper.Helper) (helper.Dict, error) { return db, nil })
	set(t, &saveServeDB, func(h *helper.Helper, d helper.Dict) error { saved++; return nil })
	set(t, &writeRoutes, func(h *helper.Helper, c *config.Config, d helper.Dict) error { routed++; return nil })
	set(t, &tokens, func(*helper.Helper) (helper.Dict, error) { return toks, nil })
	set(t, &saveTokens, func(h *helper.Helper, d helper.Dict) error { savedToks++; return nil })
	set(t, &writeValue, func(h *helper.Helper, tid, value string, shared bool, owner string) error {
		written = append(written, fmt.Sprintf("%s %q %v %s", tid, value, shared, owner))
		return nil
	})
	set(t, &relink, func(*helper.Helper, *config.Config, helper.Dict) error { relinked++; return nil })
	set(t, &forgetKeys, func(account, base string) ([]string, error) { return []string{"SHA256:aaa", "SHA256:bbb"}, nil })
	set(t, &sshSync, func(h *helper.Helper, actor string) string { return "" })
	set(t, &forgetAPITokens, func(path, account string) ([]string, error) { return []string{"0123456789ab"}, nil })
	oldScans := scans.Dir
	scans.Dir = filepath.Join(t.TempDir(), "scans")
	t.Cleanup(func() { scans.Dir = oldScans })
	scans.Save("pat@example.com", "scan-20261212-101001.pdf", []byte("%PDF"))
	scans.Save("pat@example.com", "scan-20261212-101002.png", []byte("png"))
	scans.Save("alice@example.com", "scan-20261212-101003.pdf", []byte("%PDF"))

	r := w.must(helper.Request{"op": "revoke", "actor": "alice@example.com", "role": "admin", "login": "pat@example.com"})
	if _, err := os.Lstat(filepath.Join(scans.Dir, "pat@example.com")); !os.IsNotExist(err) {
		t.Fatal("pat's kept scans are deleted", err)
	}
	if l, _ := scans.List("alice@example.com"); len(l) != 1 {
		t.Fatal("alice's are kept", l)
	}
	if sites := db["sites"].(map[string]any); len(sites) != 1 || sites["web-alice"] == nil || saved != 1 || routed != 1 {
		t.Fatal(db)
	}
	if toks["t1"].(map[string]any)["shared"] != false || savedToks != 1 || relinked != 1 ||
		!reflect.DeepEqual(written, []string{`t1 "" false pat`}) {
		t.Fatal(toks, written)
	}
	index := map[string]int{}
	for i, c := range w.cmds {
		index[strings.Join(c, " ")] = i
	}
	for _, want := range []string{"loginctl disable-linger pat", "systemctl stop user@1002.service",
		"systemctl disable --now tinyguy-term@pat.service", "usermod --lock --expiredate 1 pat", "pkill -KILL -u pat",
		"systemctl stop tinyguy-clone-pat_*.service", "systemctl stop tinyguy-checks-pat_*.service"} {
		if _, ok := index[want]; !ok {
			t.Errorf("%s not run: %v", want, w.cmds)
		}
	}
	if index["usermod --lock --expiredate 1 pat"] > index["systemctl stop user@1002.service"] {
		t.Fatal(w.cmds)
	}
	want := []any{"sites off: web-pat", "Doppler tokens made private: web", "SSH keys deleted: 2", "API tokens deleted: 1",
		"kept scans deleted: 2", "account locked; terminal, clone and check jobs, user services and processes stopped"}
	if r["ok"] != true || !reflect.DeepEqual(r["done"], want) ||
		r["note"] != "pat's files are kept; their account is locked and nothing of theirs is running." {
		t.Fatal(r)
	}
	if reg, _ := users.Load(w.h.RegistryPath); reg.ByLogin("pat@example.com").Status != "revoked" {
		t.Fatal("saved")
	}
	if !reflect.DeepEqual(w.limits, []string{"drop pat"}) {
		t.Fatal("memory limits", w.limits)
	}
	joined := strings.Join(w.audits, "\n")
	for _, a := range []string{"ssh-key remove account=pat SHA256:aaa SHA256:bbb (revoked) by=revoke",
		"api-token revoke account=pat 0123456789ab (revoked) by=revoke", "revoke login=pat@example.com account=pat: sites off: web-pat; "} {
		if !strings.Contains(joined, a) {
			t.Errorf("audit %q not in %s", a, joined)
		}
	}
}

// A revoke whose earlier steps fail (serve.json, the Doppler tokens, the SSH keys) still
// locks the account and stops what it runs; the answer names the failed steps with what
// was done.
func TestRevokeLocksTheAccountWhenEarlierStepsFail(t *testing.T) {
	w := newWorld(t, false, "domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n",
		user("pat@example.com", "pat", "member", "active"), user("alice@example.com", "alice", "admin", "active"))
	w.accounts("alice", "pat") // pat: uid 1002
	set(t, &serveDB, func(*helper.Helper) (helper.Dict, error) { return nil, errors.New("serve.json: bad JSON") })
	set(t, &tokens, func(*helper.Helper) (helper.Dict, error) { return nil, errors.New("tokens.json: unreadable") })
	set(t, &forgetKeys, func(account, base string) ([]string, error) { return nil, errors.New("keys: unreadable") })
	set(t, &sshSync, func(h *helper.Helper, actor string) string { return "" })
	set(t, &forgetAPITokens, func(path, account string) ([]string, error) { return []string{"0123456789ab"}, nil })

	r := w.must(helper.Request{"op": "revoke", "actor": "alice@example.com", "role": "admin", "login": "pat@example.com"})
	ran := map[string]bool{}
	for _, c := range w.cmds {
		ran[strings.Join(c, " ")] = true
	}
	for _, want := range []string{"usermod --lock --expiredate 1 pat", "systemctl disable --now tinyguy-term@pat.service",
		"loginctl disable-linger pat", "systemctl stop user@1002.service", "pkill -KILL -u pat"} {
		if !ran[want] {
			t.Errorf("%s not run: %v", want, w.cmds)
		}
	}
	wantDone := []any{"API tokens deleted: 1",
		"account locked; terminal, clone and check jobs, user services and processes stopped"}
	wantErr := "pat@example.com is revoked and can't get in, but some steps failed: sites: serve.json: bad JSON; " +
		"Doppler tokens: tokens.json: unreadable; SSH keys: keys: unreadable"
	if r["ok"] != false || r["error"] != wantErr || !reflect.DeepEqual(r["done"], wantDone) {
		t.Fatal(r)
	}
	if reg, _ := users.Load(w.h.RegistryPath); reg.ByLogin("pat@example.com").Status != "revoked" {
		t.Fatal("saved")
	}

	// A failing lock command doesn't stop the ones after it.
	w.cmds = nil
	Run = func(args []string, check, capture bool, timeout time.Duration) error {
		w.cmds = append(w.cmds, args)
		if args[0] == "usermod" {
			return errors.New("usermod: busy")
		}
		return nil
	}
	set(t, &serveDB, func(*helper.Helper) (helper.Dict, error) { return helper.Dict{"sites": map[string]any{}}, nil })
	set(t, &tokens, func(*helper.Helper) (helper.Dict, error) { return helper.Dict{}, nil })
	set(t, &forgetKeys, func(account, base string) ([]string, error) { return nil, nil })
	done, err := StopPerson(w.h, users.NewUser("pat@example.com", "pat"))
	var se *StopError
	if !errors.As(err, &se) || len(se.Problems) != 1 || !strings.HasPrefix(se.Problems[0], "usermod --lock") ||
		strings.Join(w.cmds[len(w.cmds)-1], " ") != "pkill -KILL -u pat" || len(done) != 1 {
		t.Fatal(done, err, w.cmds)
	}
}

func TestRevokeDryRunAndSSHProblem(t *testing.T) {
	// test_revoking_a_person_deletes_their_tokens's helper side: the tokens go, sshd's
	// problem is reported, nothing runs in a dry run.
	w := newWorld(t, true, "", user("pat@example.com", "pat", "member", "active"),
		user("alice@example.com", "alice", "admin", "active"))
	set(t, &serveDB, func(*helper.Helper) (helper.Dict, error) { return helper.Dict{"sites": map[string]any{}}, nil })
	set(t, &tokens, func(*helper.Helper) (helper.Dict, error) { return helper.Dict{}, nil })
	set(t, &forgetKeys, func(account, base string) ([]string, error) { return nil, nil })
	set(t, &sshSync, func(h *helper.Helper, actor string) string { return "sshd -t failed" })
	set(t, &forgetAPITokens, func(path, account string) ([]string, error) {
		if account != "pat" {
			t.Error(account)
		}
		return []string{"aaaaaaaaaaaa"}, nil
	})
	r := w.must(helper.Request{"op": "revoke", "actor": "alice@example.com", "role": "admin", "login": "pat@example.com"})
	if !reflect.DeepEqual(r["done"], []any{"SSH: sshd -t failed", "API tokens deleted: 1"}) || len(w.cmds) != 0 {
		t.Fatal(r, w.cmds)
	}
	// The last admin stays
	_, err := w.handle(helper.Request{"op": "revoke", "actor": "alice@example.com", "role": "admin", "login": "alice@example.com"})
	if !users.IsError(err) {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------- the checks

func TestNameAndEmailChecks(t *testing.T) {
	for s, want := range map[string]bool{"a@b.c": true, "1+pat@users.noreply.github.com": true, "a@b..c": true,
		"a@.c": false, "a@b.": false, "@b.c": false, "a@b@c.d": false, "a b@c.d": false, "a@b.c\n": false,
		"a<@b.c": false, "a@b": false, "a\u00a0@b.c": false, "": false} {
		if EmailOK(s) != want {
			t.Errorf("EmailOK(%q) != %v", s, want)
		}
	}
	for s, want := range map[string]bool{"Pat": true, "": false, strings.Repeat("é", 80): true, strings.Repeat("é", 81): false,
		"Pat\n": false, "a<b": false, "Pat\x7f": true} {
		if nameOK(s) != want {
			t.Errorf("nameOK(%q) != %v", s, want)
		}
	}
	if !isDigits("42") || isDigits("") || isDigits("4a") {
		t.Fatal("isDigits")
	}
	got := (&CalledProcessError{Args: []string{"groupadd", "-f", "dev"}, Code: 1}).Error()
	if got != "Command '['groupadd', '-f', 'dev']' returned non-zero exit status 1." {
		t.Fatal(got)
	}
}

// test_revoking_a_person_deletes_their_tokens: the store loses every token of theirs and
// keeps the others'.
func TestForgetPersonTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api", "tokens.json")
	d := apitokens.Empty()
	d.Tokens = []*apitokens.Token{{ID: "aaaaaaaaaaaa", Account: "pat"}, {ID: "bbbbbbbbbbbb", Account: "alice"},
		{ID: "cccccccccccc", Account: "pat"}}
	if err := apitokens.Save(d, path); err != nil {
		t.Fatal(err)
	}
	ids, err := forgetPersonTokens(path, "pat")
	if err != nil || !reflect.DeepEqual(ids, []string{"aaaaaaaaaaaa", "cccccccccccc"}) {
		t.Fatal(ids, err)
	}
	left, _ := apitokens.Load(path)
	if len(left.Tokens) != 1 || left.Tokens[0].ID != "bbbbbbbbbbbb" {
		t.Fatal(left.Tokens)
	}
	if ids, err := forgetPersonTokens(path, "pat"); err != nil || ids != nil {
		t.Fatal(ids, err)
	}
	if fps, err := forgetSSHKeys("pat", t.TempDir()); err != nil || fps != nil {
		t.Fatal(fps, err)
	}
}

// test_revoke_stops_what_they_run's file round trip: serve.json and Doppler's tokens.json
// are the real ones (in a temporary folder); only the token value files, the links and the
// edge's routes are faked, as the Python test patches _write_value and _relink.
func TestRevokeRoundTripsServeAndTokenFiles(t *testing.T) {
	w := newWorld(t, false, "domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n",
		user("pat@example.com", "pat", "member", "active"), user("alice@example.com", "alice", "admin", "active"))
	w.accounts("alice", "pat") // pat: uid 1002
	set(t, &sites.ServeDBPath, filepath.Join(w.root, "serve.json"))
	ddir := filepath.Join(w.root, "doppler")
	set(t, &serve.DopplerDir, ddir)
	os.WriteFile(sites.ServeDBPath, []byte(`{"slots": {}, "sites": {
		"web-pat": {"unix": "pat", "copy": "web", "port": 20000},
		"web-alice": {"unix": "alice", "copy": "web", "port": 21000}}}`), 0o644)
	os.MkdirAll(ddir, 0o750)
	os.WriteFile(filepath.Join(ddir, "tokens.json"), []byte(`{"t1": {"id": "t1", "name": "web", "owner": "pat@example.com",
		"owner_unix": "pat", "shared": true, "repos": ["O/web"], "created": 1}}`), 0o600)
	set(t, &writeRoutes, func(*helper.Helper, *config.Config, helper.Dict) error { return nil })
	set(t, &writeValue, func(*helper.Helper, string, string, bool, string) error { return nil })
	set(t, &relink, func(*helper.Helper, *config.Config, helper.Dict) error { return nil })
	set(t, &forgetKeys, func(string, string) ([]string, error) { return nil, nil })
	set(t, &sshSync, func(*helper.Helper, string) string { return "" })
	set(t, &forgetAPITokens, func(string, string) ([]string, error) { return nil, nil })

	r := w.must(helper.Request{"op": "revoke", "actor": "alice@example.com", "role": "admin", "login": "pat@example.com"})
	var db struct{ Sites map[string]any }
	b, _ := os.ReadFile(sites.ServeDBPath)
	if err := json.Unmarshal(b, &db); err != nil || len(db.Sites) != 1 || db.Sites["web-alice"] == nil {
		t.Fatal(string(b), err)
	}
	var toks map[string]map[string]any
	b, _ = os.ReadFile(filepath.Join(ddir, "tokens.json"))
	if err := json.Unmarshal(b, &toks); err != nil || toks["t1"]["shared"] != false || toks["t1"]["name"] != "web" {
		t.Fatal(string(b), err)
	}
	if r["ok"] != true {
		t.Fatal(r)
	}
}
