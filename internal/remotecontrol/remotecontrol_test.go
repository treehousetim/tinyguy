package remotecontrol

import (
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	code := m.Run()
	done()
	os.Exit(code)
}

const now = 1_000_000

func i64(n int64) *int64 { return &n }

func jsonOf(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	json.Unmarshal(b, &out)
	return out
}

func TestSessionName(t *testing.T) {
	if SessionName("tim", "shop-2") != "tg-tim-shop-2" || len(SessionName("tim", strings.Repeat("x", 100))) != NameMax {
		t.Fatal(SessionName("tim", "shop-2"))
	}
}

// Without `tinyguy remotecontrol title` (no $here/bin/tinyguy here), bin/claude-shell
// falls back to tg-<account>-<name>.
func TestClaudeShellFallsBackToItsOwnName(t *testing.T) {
	text, err := os.ReadFile(filepath.Join(config.RepoRoot, "bin", "claude-shell"))
	if err != nil {
		t.Skip("no bin/claude-shell")
	}
	fn := regexp.MustCompile(`(?ms)^rc_args\(\) \{\n.*?^\}\n`).FindString(string(text))
	if fn == "" {
		t.Fatal("rc_args in bin/claude-shell")
	}
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	home := t.TempDir()
	run := func(name, script string) string {
		cmd := exec.Command("bash", "-c", fn+script)
		cmd.Env = []string{"HOME=" + home, "name=" + name, "PATH=/usr/bin:/bin"}
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	for _, name := range []string{"shop", "web.v2", strings.Repeat("n", 80)} {
		os.MkdirAll(filepath.Join(home, ".config", "tinyguy", "rc"), 0o755)
		os.WriteFile(filepath.Join(home, ".config", "tinyguy", "rc", name), nil, 0o644)
		out := run(name, `rc_args | tr "\0" "\n"`)
		if got := strings.Split(strings.TrimRight(out, "\n"), "\n"); !reflect.DeepEqual(got, []string{"--remote-control", SessionName(me.Username, name)}) {
			t.Fatal(got)
		}
	}
	if out := run("off", "rc_args"); out != "" { // no mark: no option
		t.Fatal(out)
	}
}

func TestFolderKeyAndURL(t *testing.T) {
	if FolderKey("/home/tim/projects/web.v2") != "-home-tim-projects-web-v2" || FolderKey("/"+strings.Repeat("x", 300)) != "" {
		t.Fatal(FolderKey("/home/tim/projects/web.v2"))
	}
	if SessionURL("cse_01Abc") != "https://claude.ai/code/session_01Abc" || SessionURL("session_01Abc") != "https://claude.ai/code/session_01Abc" {
		t.Fatal(SessionURL("cse_01Abc"))
	}
	for _, bad := range []string{"", "a/b", "x y"} {
		if SessionURL(bad) != "" {
			t.Error(bad)
		}
	}
}

func TestRCArg(t *testing.T) {
	for _, c := range []struct {
		argv []string
		name string
		ok   bool
	}{
		{[]string{"--continue", "--remote-control", "tg-a-b", "--x"}, "tg-a-b", true},
		{[]string{"--rc=tg-a-b"}, "tg-a-b", true},
		{[]string{"--remote-control"}, "", true},
		{[]string{"--remote-control", "--continue"}, "", true},
		{[]string{"--continue"}, "", false},
	} {
		if name, ok := RCArg(c.argv); name != c.name || ok != c.ok {
			t.Error(c.argv, name, ok)
		}
	}
}

func TestDescribe(t *testing.T) {
	if got := jsonOf(t, DescribeFacts("web", Facts{}, now, "example · web · main")); !reflect.DeepEqual(got,
		map[string]any{"on": false, "state": "off", "session_name": "example · web · main", "agent": "claude"}) {
		t.Fatal(got)
	}
	if got := jsonOf(t, DescribeFacts("web", Facts{On: true}, now, "")); got["state"] != "offline" {
		t.Fatal(got)
	}
	got := jsonOf(t, DescribeFacts("web", Facts{On: true, Activity: i64(now - 5)}, now, "")) // the window, no Claude in it
	if got["state"] != "offline" || got["last_activity"] != float64(now-5) || got["started_at"] != nil {
		t.Fatal(got)
	}
	proc := &Process{PID: 42, SessionName: "tg-acme-main", Started: i64(now - 900)}
	out := DescribeFacts("web", Facts{On: true, Activity: i64(now - 10), Process: proc,
		Pointer: &Pointer{SessionID: "cse_01X", PID: i64(42)}}, now, "")
	if b, _ := json.Marshal(out); string(b) != `{"on":true,"state":"connected","session_name":"tg-acme-main","agent":"claude",`+
		`"started_at":999100,"last_activity":999990,"url":"https://claude.ai/code/session_01X"}` {
		t.Fatal(string(b))
	}
	got = jsonOf(t, DescribeFacts("web", Facts{On: true, Activity: i64(now - IdleAfter), Process: proc}, now, ""))
	if got["state"] != "idle" || got["url"] != nil {
		t.Fatal(got)
	}
}

func TestAPointerFromAnotherClaudeGivesNoAddress(t *testing.T) {
	proc := &Process{PID: 42, SessionName: "tg-tim-web", Started: i64(now)}
	if got := jsonOf(t, DescribeFacts("web", Facts{On: true, Activity: i64(now), Process: proc,
		Pointer: &Pointer{SessionID: "cse_01X", PID: i64(7)}}, now, "")); got["url"] != nil {
		t.Fatal(got)
	}
	if got := jsonOf(t, DescribeFacts("web", Facts{On: true, Activity: i64(now), Process: proc,
		Pointer: &Pointer{SessionID: "cse_01X"}}, now, "")); got["url"] != "https://claude.ai/code/session_01X" {
		t.Fatal(got)
	}
}

// UFacts, with a home folder, a fake tmux and a fake /proc.
func factsFixture(t *testing.T) string {
	home := t.TempDir()
	rc := filepath.Join(home, ".config", "tinyguy", "rc")
	os.MkdirAll(rc, 0o755)
	for _, n := range []string{"web", "api", "g"} {
		os.WriteFile(filepath.Join(rc, n), nil, 0o644)
	}
	os.MkdirAll(filepath.Join(home, "projects", "web"), 0o755)
	real, _ := filepath.EvalSymlinks(filepath.Join(home, "projects", "web"))
	ptr := filepath.Join(home, ".claude", "projects", FolderKey(real))
	os.MkdirAll(ptr, 0o755)
	os.WriteFile(filepath.Join(ptr, "bridge-pointer.json"),
		[]byte(`{"sessionId": "cse_01W", "environmentId": "e", "source": "repl", "pid": 300}`), 0o644)
	windows := "claude-web\tclaude\t990\t100\nclaude-web\tcodex\t991\t101\nclaude-api\tclaude\t500\t200\n"
	saved := []any{Tmux, Procs, Argv, BootTime}
	Tmux = func(args ...string) (int, string, error) { return 0, windows, nil }
	// web: bash (100) -> claude --remote-control (300); api: bash (200) running no Claude
	Procs = func() map[int]ProcInfo {
		return map[int]ProcInfo{100: {1, 0}, 300: {100, 5000}, 200: {1, 0}, 301: {200, 10}}
	}
	argv := map[int][]string{100: {"bash", "claude-shell", "web"}, 300: {"claude", "--continue", "--remote-control", "tg-x-web"},
		200: {"bash", "claude-shell", "api"}, 301: {"sleep", "3"}}
	Argv = func(pid int) []string { return argv[pid] }
	BootTime = func() int64 { return 900_000 }
	t.Cleanup(func() {
		Tmux = saved[0].(func(...string) (int, string, error))
		Procs = saved[1].(func() map[int]ProcInfo)
		Argv = saved[2].(func(int) []string)
		BootTime = saved[3].(func() int64)
	})
	return home
}

func TestFacts(t *testing.T) {
	home := factsFixture(t)
	out := UFacts(home, []string{"web", "api", "g", "off"})
	want := &Facts{On: true, Activity: i64(990),
		Process: &Process{PID: 300, SessionName: "tg-x-web", Started: i64(900_000 + 5000/ClockTick)},
		Pointer: &Pointer{SessionID: "cse_01W", PID: i64(300)}}
	if !reflect.DeepEqual(out["web"], want) {
		t.Fatalf("%+v", jsonOf(t, out["web"]))
	}
	if !reflect.DeepEqual(out["api"], &Facts{On: true, Activity: i64(500)}) {
		t.Fatal(jsonOf(t, out["api"]))
	}
	if !reflect.DeepEqual(out["g"], &Facts{On: true}) || !reflect.DeepEqual(out["off"], &Facts{On: false}) { // no tmux session
		t.Fatal(out["g"], out["off"])
	}
}

func TestNothingOnReadsNothing(t *testing.T) {
	home := factsFixture(t)
	Tmux = func(args ...string) (int, string, error) { t.Fatal("tmux run"); return 0, "", nil }
	if out := UFacts(home, []string{"off"}); !reflect.DeepEqual(out, map[string]*Facts{"off": {On: false}}) {
		t.Fatal(out)
	}
}
