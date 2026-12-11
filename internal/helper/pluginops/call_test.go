package pluginops

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pluginapply"
	"github.com/treehousetim/tinyguy/internal/plugins/plugintest"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/users"
)

func manifestText() string { return plugintest.Manifest("", "") }

// CallTests (tests/test_plugins.py): plugin_call as the person.

func callCase(t *testing.T) *pcase {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	c.install("1.0.0", true)
	return c
}

func (c *pcase) call(action, login string, kv ...any) (map[string]any, error) {
	if login == "" {
		login = "pat@example.com"
	}
	req := helper.Request{"op": "plugin_call", "login": login, "id": "hello", "request": map[string]any{"action": action}}
	for i := 0; i < len(kv); i += 2 {
		req[kv[i].(string)] = kv[i+1]
	}
	return c.handle(req)
}

func (c *pcase) mustCall(action string, kv ...any) map[string]any {
	c.t.Helper()
	r, err := c.call(action, "", kv...)
	if err != nil {
		c.t.Fatalf("%s: %v", action, err)
	}
	return r
}

func TestRunsAsThePersonWithACleanEnvironment(t *testing.T) {
	c := callCase(t)
	t.Setenv("SECRET_TOKEN", "x")
	t.Setenv("GH_TOKEN", "y")
	a := c.mustCall("env", "name", "web", "role", "admin")["answer"].(map[string]any)
	if a["cwd"] != "/" {
		t.Fatal(a["cwd"])
	}
	env := map[string]bool{}
	for _, k := range a["env"].([]any) {
		env[k.(string)] = true
	}
	if env["SECRET_TOKEN"] || env["GH_TOKEN"] {
		t.Fatal(env)
	}
	for _, k := range []string{"HOME", "USER", "PATH", "TINYGUY_CORE", "TINYGUY_PLUGIN"} {
		if !env[k] {
			t.Error("missing", k)
		}
	}
	ctx := a["context"].(map[string]any)
	if ctx["login"] != "pat@example.com" || ctx["unix"] != me || ctx["role"] != "member" { // not the request's role
		t.Fatal(ctx)
	}
	if !reflect.DeepEqual(ctx["session"], map[string]any{"name": "web", "label": "web", "tmux": "claude-web"}) {
		t.Fatal(ctx["session"])
	}
	if !reflect.DeepEqual(ctx["settings"], map[string]any{"greeting": "hi", "loud": false}) {
		t.Fatal(ctx["settings"])
	}
	if !reflect.DeepEqual(a["plugin"], map[string]any{"id": "hello", "version": "1.0.0"}) {
		t.Fatal(a["plugin"])
	}
}

func TestAdminActions(t *testing.T) {
	c := callCase(t)
	if _, err := c.call("reset", "", "role", "admin"); err == nil || !strings.Contains(err.Error(), "admins only") {
		t.Fatal(err) // the request's role isn't trusted
	}
	reg, _ := c.h.Registry()
	reg.Users[0] = &users.User{Login: "pat@example.com", Unix: me, Role: "admin", Status: "active"}
	reg.Save()
	if a := c.mustCall("reset")["answer"]; !reflect.DeepEqual(a, map[string]any{"ok": "reset"}) {
		t.Fatal(a)
	}
}

func TestCallRefusals(t *testing.T) {
	c := callCase(t)
	for _, req := range []any{map[string]any{"action": "Bad"}, map[string]any{"x": 1}, "text",
		map[string]any{"action": strings.Repeat("a", 50)}, map[string]any{"action": "ok", "pad": strings.Repeat("x", 20000)}} {
		if _, err := c.handle(helper.Request{"op": "plugin_call", "login": "pat@example.com", "id": "hello", "request": req}); err == nil {
			t.Error("not refused", req)
		}
	}
	if _, err := c.call("ok", "stranger@example.com"); err == nil {
		t.Fatal("a stranger")
	}
	if _, err := c.call("ok", "", "name", "../web"); err == nil || !strings.Contains(err.Error(), "no such project") {
		t.Fatal(err)
	}
	if r := c.mustCall("refuse"); !reflect.DeepEqual(r, map[string]any{"ok": false, "error": "no, not now"}) {
		t.Fatal(r)
	}
	for action, why := range map[string]string{"text": "didn't answer with JSON", "fail": "failed (exit 4)"} {
		if _, err := c.call(action, ""); err == nil || !strings.Contains(err.Error(), why) {
			t.Error(action, err)
		}
	}
	c.mustOp("plugins_on", "id", "hello", "on", false)
	if _, err := c.call("ok", ""); err == nil || !strings.Contains(err.Error(), "isn't on") {
		t.Fatal(err)
	}
}

func TestTimeAndSizeLimits(t *testing.T) {
	c := callCase(t)
	pdir := filepath.Join(c.w.Root, "hello", "1.0.0")
	payload := map[string]any{"request": map[string]any{"action": "sleep"}, "context": map[string]any{}, "plugin": map[string]any{}}
	start := time.Now()
	_, err := pluginapply.CallHandler(me, "hello", pdir, payload, pluginapply.CallOpts{Timeout: time.Second})
	if err == nil || !strings.Contains(err.Error(), "took longer than") || time.Since(start) > 10*time.Second {
		t.Fatal(err, time.Since(start))
	}
	payload["request"] = map[string]any{"action": "big"}
	if _, err := pluginapply.CallHandler(me, "hello", pdir, payload, pluginapply.CallOpts{}); err == nil ||
		!strings.Contains(err.Error(), "more than 256 KB") {
		t.Fatal(err)
	}
}

func TestWhatAHandlerLeavesRunningIsKilled(t *testing.T) {
	c := callCase(t)
	n, _ := c.mustCall("leave")["answer"].(map[string]any)["pid"].(interface{ Int64() (int64, error) }).Int64()
	pid := int(n)
	time.Sleep(200 * time.Millisecond)
	alive := syscall.Kill(pid, 0) == nil || syscall.Kill(pid, 0) == syscall.EPERM
	if alive { // a zombie of the killed child counts as gone
		out, _ := exec.Command("ps", "-o", "stat=", "-p", itoa(pid)).Output()
		s := strings.TrimSpace(string(out))
		alive = s != "" && s != "Z" && s != "Z+"
	}
	if alive {
		t.Fatal("still running", pid)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func jsonNum(s string) json.Number { return json.Number(s) }

func TestTwoCallsAtOncePerPerson(t *testing.T) {
	r1, err := callSlot("pat@example.com")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := callSlot("pat@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callSlot("pat@example.com"); err == nil || !strings.Contains(err.Error(), "calls of yours") {
		t.Fatal(err)
	}
	r3, err := callSlot("alice@example.com") // another person still may
	if err != nil {
		t.Fatal(err)
	}
	r3()
	r2()
	r1()
	if len(callsByLogin) != 0 {
		t.Fatal(callsByLogin)
	}
	r, err := callSlot("pat@example.com")
	if err != nil {
		t.Fatal(err)
	}
	r()
}

func TestOnAMachineHandlersRunInAScope(t *testing.T) {
	pw := pwd.Passwd{Name: "pat", UID: 1001, GID: 1001}
	cmd := pluginapply.HandlerCommand(pw, "/opt/tinyguy/plugins/hello/1.0.0/handle", "tinyguy-plugin-hello-x", true)
	if !reflect.DeepEqual(cmd[:4], []string{"systemd-run", "--scope", "--quiet", "--unit=tinyguy-plugin-hello-x"}) {
		t.Fatal(cmd)
	}
	has := map[string]bool{}
	for _, a := range cmd {
		has[a] = true
		if strings.HasPrefix(a, "--uid") { // it keeps root's groups: setpriv does it
			t.Fatal(a)
		}
	}
	for _, a := range []string{"--slice=user-1001.slice", "--property=MemoryMax=512M", "--property=TasksMax=64",
		"--property=RuntimeMaxSec=25", "--reuid=1001", "--regid=1001", "--init-groups", "--inh-caps=-all", "--no-new-privs"} {
		if !has[a] {
			t.Error("missing", a)
		}
	}
	idx := func(s string) int {
		for i, a := range cmd {
			if a == s {
				return i
			}
		}
		return -1
	}
	if idx("systemd-run") > idx("setpriv") || !reflect.DeepEqual(cmd[len(cmd)-2:], []string{"--", "/opt/tinyguy/plugins/hello/1.0.0/handle"}) {
		t.Fatal(cmd)
	}
	if !reflect.DeepEqual(pluginapply.HandlerCommand(pw, "/x/handle", "u", false), []string{"/x/handle"}) {
		t.Fatal("without a scope")
	}
	if os.Geteuid() != 0 && pluginapply.UseScope() { // not root here: run directly
		t.Fatal("a scope")
	}
}

func TestTheCopyACallIsAbout(t *testing.T) {
	c := callCase(t)
	copy := map[string]any{"name": "web", "label": "web", "path": filepath.Join(c.home, "projects", "web")}
	ctx := func(r map[string]any) any { return r["answer"].(map[string]any)["context"].(map[string]any)["copy"] }
	if got := ctx(c.mustCall("env", "name", "web")); !reflect.DeepEqual(got, copy) {
		t.Fatal(got)
	}
	if got := ctx(c.mustCall("env")); got != nil {
		t.Fatal(got)
	}
	r, err := c.handle(helper.Request{"op": "plugin_call", "login": "pat@example.com", "id": "hello",
		"request": map[string]any{"action": "env", "copy": "web"}})
	if err != nil || !reflect.DeepEqual(ctx(r), copy) {
		t.Fatal(r, err)
	}
	_, err = c.handle(helper.Request{"op": "plugin_call", "login": "pat@example.com", "id": "hello",
		"request": map[string]any{"action": "env", "copy": "someone-elses"}})
	if err == nil || !strings.Contains(err.Error(), "no copy called") {
		t.Fatal(err)
	}
}

func TestBadgeCallsAreNotAudited(t *testing.T) {
	c := callCase(t)
	*c.audit = nil
	if a := c.mustCall("badge", "name", "web")["answer"]; !reflect.DeepEqual(a, map[string]any{"count": jsonNum("3")}) {
		t.Fatal(a)
	}
	if len(*c.audit) != 0 {
		t.Fatal(*c.audit)
	}
	c.mustCall("ok")
	if a := *c.audit; len(a) == 0 || !strings.Contains(a[len(a)-1], "call id=hello action=ok") {
		t.Fatal(a)
	}
}

// FileTests (tests/test_plugins.py): [files] serve = true, plugin_file (the helper). The
// route itself (GET /plugins/<id>/<version>/files/...) and the CSPs are the dashboard's.

func fileCase(t *testing.T) *pcase {
	c := newCase(t)
	c.src.Release("1.0.0", manifestText()+"\n[files]\nserve = true\n", nil)
	c.install("1.0.0", true)
	d := filepath.Join(c.home, "projects", "web", "components", "Cover")
	os.MkdirAll(d, 0o755)
	os.WriteFile(filepath.Join(d, "preview.html"), []byte("<!doctype html><p>Cover</p>"), 0o644)
	return c
}

func (c *pcase) file(path, cp, login, version string) (map[string]any, error) {
	return c.handle(helper.Request{"op": "plugin_file", "login": login, "id": "hello", "version": version, "copy": cp, "path": path})
}

func TestAFileOfThePersonsOwnCopy(t *testing.T) {
	c := fileCase(t)
	r, err := c.file("components/Cover/preview.html", "web", "pat@example.com", "1.0.0")
	if err != nil || r["ok"] != true || r["type"] != "text/html; charset=utf-8" {
		t.Fatal(r, err)
	}
	if b, _ := base64.StdEncoding.DecodeString(r["data"].(string)); string(b) != "<!doctype html><p>Cover</p>" {
		t.Fatal(string(b))
	}
	if r, _ := c.file("missing.html", "web", "pat@example.com", "1.0.0"); !reflect.DeepEqual(r, map[string]any{"ok": false, "error": "no such file"}) {
		t.Fatal(r)
	}
}

func TestFileRefusals(t *testing.T) {
	c := fileCase(t)
	want := func(words string, path, cp, login, version string) {
		t.Helper()
		if _, err := c.file(path, cp, login, version); err == nil || !strings.Contains(err.Error(), words) {
			t.Errorf("%s: want %q, got %v", path, words, err)
		}
	}
	for _, path := range []string{"../x", "/etc/passwd", ".git/config", "a/../../b", "a\\b", "", "a//b"} {
		want("isn't a file's path", path, "web", "pat@example.com", "1.0.0")
	}
	want("no copy called", "components/Cover/preview.html", "someone-elses", "pat@example.com", "1.0.0") // not on their list
	want("isn't a copy's name", "x.html", "../web", "pat@example.com", "1.0.0")
	want("finish the account step", "components/Cover/preview.html", "web", "stranger@example.com", "1.0.0")
	want("isn't the installed version", "components/Cover/preview.html", "web", "pat@example.com", "0.9.0")
	want("larger than 15 MB", "big.png", "web", "pat@example.com", "1.0.0")
	want("no file of an allowed type", "page.xml", "web", "pat@example.com", "1.0.0")
	want("isn't base64", "nonsense.png", "web", "pat@example.com", "1.0.0")
	c.mustOp("plugins_on", "id", "hello", "on", false)
	want("isn't on", "components/Cover/preview.html", "web", "pat@example.com", "1.0.0")
}

func TestAPluginThatDoesntDeclareFiles(t *testing.T) {
	c := fileCase(t)
	c.src.Release("1.1.0", "", nil)
	c.mustOp("plugins_update", "id", "hello", "version", "1.1.0", "commit", c.commitOf("1.1.0"))
	c.jobOK()
	if _, err := c.file("components/Cover/preview.html", "web", "pat@example.com", "1.1.0"); err == nil ||
		!strings.Contains(err.Error(), "serves no files") {
		t.Fatal(err)
	}
}

func TestAPersonWaitsForASlot(t *testing.T) {
	old := FileWait
	FileWait = 200 * time.Millisecond
	defer func() { FileWait = old }()
	var rel []func()
	for i := 0; i < FilesPerLogin; i++ {
		r, err := fileSlot("pat@example.com")
		if err != nil {
			t.Fatal(err)
		}
		rel = append(rel, r)
	}
	if _, err := fileSlot("pat@example.com"); err == nil || !strings.Contains(err.Error(), "files of yours") {
		t.Fatal(err)
	}
	r, err := fileSlot("alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	r()
	// a slot given back lets a waiting read go on
	done := make(chan error)
	go func() {
		r, err := fileSlot("pat@example.com")
		if err == nil {
			r()
		}
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	rel[0]()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, r := range rel[1:] {
		r()
	}
	if len(filesByLogin) != 0 {
		t.Fatal(filesByLogin)
	}
}
