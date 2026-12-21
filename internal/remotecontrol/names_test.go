package remotecontrol

// tests/test_rcnames.py: the machine prefix's default, the titles made from a person's list,
// whether a Claude window's prompt is empty (so /rename may be typed into it), and USync's
// renaming. (The list's parts are internal/lists', [remote_control] internal/config's.)

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/lists"
)

const m = "example"

func aList(t *testing.T) lists.PersonalList {
	t.Helper()
	l := lists.PersonalList{Unix: "pat", Copies: []config.Project{{Name: "web", Repo: "Org/web", Label: "Web"},
		{Name: "web-2", Repo: "Org/web", Label: "Web 2"}, {Name: "api", Repo: "Org/api", Label: "API"},
		{Name: "lib", Repo: "Org/lib", Label: "Lib"}}}
	api, _ := l.Copy("api")
	lib, _ := l.Copy("lib")
	l, err := l.WithGroup(config.Workspace{Name: "shop", Label: "Shop", Members: []config.Project{api, lib}}, "")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func must(t *testing.T) func(lists.PersonalList, error) lists.PersonalList {
	return func(l lists.PersonalList, err error) lists.PersonalList {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
}

func head(t *testing.T, home, name, text string) {
	git := filepath.Join(home, "projects", name, ".git")
	if err := os.MkdirAll(git, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(git, "HEAD"), []byte(text), 0o644)
}

func same(t *testing.T, got, want any, why ...any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v: got %#v, want %#v", why, got, want)
	}
}

func TestDefaultPrefix(t *testing.T) {
	for fqdn, want := range map[string]string{"tinyguy.example.com": "example", "tinyguy.example.org": "example",
		"tinyguy.dev.example.com": "dev", "tinyguy.com": "tinyguy", "box.example.com": "box",
		"TinyGuy.Example.com": "example", "tinyguy.example.com.": "example", "localhost": "localhost", "": ""} {
		same(t, DefaultPrefix(fqdn), want, fqdn)
	}
}

func TestMachinePrefix(t *testing.T) {
	same(t, MachinePrefix(&config.Config{Domain: "example.com"}), "example")
	same(t, MachinePrefix(&config.Config{Domain: "example.com", DashboardHost: "tg.lab.example.com"}), "tg")
	same(t, MachinePrefix(&config.Config{Domain: "example.com", RemoteControl: config.RemoteControlConfig{Prefix: "Home lab"}}), "Home lab")
}

func TestRepoDefault(t *testing.T) {
	same(t, RepoDefault("Org/web"), "web")
	same(t, RepoDefault("Org/web.site"), "web.site")
}

func TestSpec(t *testing.T) {
	l := must(t)(aList(t).WithRepoName("org/WEB", "site"))
	l = must(t)(l.WithRCName("web-2", "review"))
	same(t, Spec(l, m), map[string]SpecEntry{"web": {Kind: "copy", Parts: []string{m, "site", ""}},
		"web-2": {Kind: "copy", Parts: []string{m, "site", "review"}}, "shop": {Kind: "group", Parts: []string{m, "Shop", ""}}})
	l = must(t)(l.WithRCName("shop", "Store"))
	same(t, Spec(l, m)["shop"].Parts, []string{m, "Store", ""})
	b, _ := json.Marshal(Spec(l, m))
	var back map[string]SpecEntry
	json.Unmarshal(b, &back)
	same(t, back, Spec(l, m))
}

func TestTitlesBranchOrName(t *testing.T) {
	home := t.TempDir()
	head(t, home, "web", "ref: refs/heads/fix/login\n")
	head(t, home, "web-2", "0123456789abcdef0123456789abcdef01234567\n") // detached
	out := Titles(home, Spec(aList(t), m))
	same(t, *out["web"], Title{Title: "example · web · fix/login", Branch: "fix/login"})
	same(t, *out["web-2"], Title{Title: "example · web · web-2"})
	same(t, *out["shop"], Title{Title: "example · Shop"}, "a group: never a branch")
}

func TestBranchFromAWorktreeGitFile(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, "projects", "web"), 0o755)
	os.WriteFile(filepath.Join(home, "projects", "web", ".git"), []byte("gitdir: ../gitdirs/web\n"), 0o644)
	os.MkdirAll(filepath.Join(home, "projects", "gitdirs", "web"), 0o755)
	os.WriteFile(filepath.Join(home, "projects", "gitdirs", "web", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	same(t, Branch(filepath.Join(home, "projects", "web")), "main")
	same(t, Branch(filepath.Join(home, "projects", "nope")), "")
}

func TestSetCopyNameWinsOverTheBranch(t *testing.T) {
	home := t.TempDir()
	head(t, home, "web", "ref: refs/heads/main\n")
	out := Titles(home, Spec(must(t)(aList(t).WithRCName("web", "Login fix")), m))
	same(t, *out["web"], Title{Title: "example · web · Login fix", Branch: "main"})
}

func TestEmptyPartsAreLeftOut(t *testing.T) {
	out := Titles(t.TempDir(), map[string]SpecEntry{"g": {Kind: "group", Parts: []string{"", "Shop", ""}},
		"w": {Kind: "copy", Parts: []string{"", "web", "x"}}})
	same(t, []string{out["g"].Title, out["w"].Title}, []string{"Shop", "web · x"})
}

func TestEqualTitlesGetTheirNames(t *testing.T) {
	home := t.TempDir()
	head(t, home, "web", "ref: refs/heads/main\n")
	head(t, home, "web-2", "ref: refs/heads/main\n")
	out := Titles(home, Spec(aList(t), m))
	same(t, out["web"].Title, "example · web · main · web")
	same(t, out["web-2"].Title, "example · web · main · web-2")
	same(t, out["shop"].Title, "example · Shop")
	// A group named like a copy's title.
	l := must(t)(aList(t).WithRCName("shop", "web · main"))
	out = Titles(home, Spec(must(t)(l.WithRCName("web-2", "other")), m))
	same(t, out["web"].Title, "example · web · main · web")
	same(t, out["shop"].Title, "example · web · main · shop")
}

func TestCutToNameMax(t *testing.T) {
	long := strings.Repeat("x", config.RCPartMax)
	l := must(t)(aList(t).WithRCName("web", long))
	l = must(t)(l.WithRCName("web-2", long))
	l = must(t)(l.WithRepoName("Org/web", long))
	out := Titles(t.TempDir(), Spec(l, m))
	same(t, utf8.RuneCountInString(out["web"].Title), NameMax)
	if !strings.HasSuffix(out["web"].Title, " · web") || !strings.HasSuffix(out["web-2"].Title, " · web-2") {
		t.Fatal(out["web"].Title, out["web-2"].Title) // the name that tells them apart is kept
	}
	same(t, utf8.RuneCountInString(out["web-2"].Title), NameMax)
	// A cut right after a separator doesn't leave it at the end.
	out = Titles(t.TempDir(), map[string]SpecEntry{"w": {Kind: "copy", Parts: []string{strings.Repeat("a", 62), "web", "x"}}})
	same(t, out["w"].Title, strings.Repeat("a", 62))
}

// syncFx is USync with tmux and /proc given.
type syncFx struct {
	home    string
	sp      map[string]SpecEntry
	running map[string]int
	procs   map[int]*Process
}

func syncSetup(t *testing.T) *syncFx {
	f := &syncFx{home: t.TempDir(), running: map[string]int{"claude-web": 10},
		procs: map[int]*Process{10: {PID: 11, SessionName: "tg-pat-web", Started: i64(1)}}}
	head(t, f.home, "web", "ref: refs/heads/main\n")
	os.MkdirAll(filepath.Join(f.home, ".config", "tinyguy", "rc"), 0o755)
	os.WriteFile(filepath.Join(f.home, ".config", "tinyguy", "rc", "web"), nil, 0o644)
	f.sp = Spec(aList(t), m)
	w, p, rp, tm := Windows, Procs, RCProcess, Tmux
	t.Cleanup(func() { Windows, Procs, RCProcess, Tmux = w, p, rp, tm })
	Windows = func() map[string]int { return f.running }
	Procs = func() map[int]ProcInfo { return map[int]ProcInfo{1: {0, 0}} }
	RCProcess = func(pane int, _ map[int]ProcInfo, _, _ int64) *Process {
		if p, ok := f.procs[pane]; ok {
			cp := *p
			return &cp
		}
		return nil
	}
	Tmux = func(args ...string) (int, string, error) {
		if args[0] == "list-windows" { // u_facts
			return 0, "claude-web\tclaude\t5\t10\n", nil
		}
		t.Fatalf("Tiny Guy ran tmux %v: it only reads names", args)
		return 0, "", nil
	}
	return f
}

// sessionRecord writes Claude Code's record of the running session pid.
func sessionRecord(t *testing.T, home string, pid int, name, source string) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "sessions")
	os.MkdirAll(dir, 0o755)
	b, _ := json.Marshal(map[string]any{"pid": pid, "name": name, "nameSource": source})
	os.WriteFile(filepath.Join(dir, strconv.Itoa(pid)+".json"), b, 0o644)
}

func TestSyncReportsTheRunningName(t *testing.T) {
	f := syncSetup(t)
	want := "example · web · main"
	// A Claude that started under another name has it: nothing is typed to change it.
	out := USync(f.home, f.sp)
	same(t, *out["web"], SyncEntry{Want: want, Branch: "main", On: true, Now: s("tg-pat-web")})
	same(t, *out["shop"], SyncEntry{Want: "example · Shop"})

	// Claude's own derived name isn't what Remote Control shows: it is ignored.
	sessionRecord(t, f.home, 11, "web-d3", "derived")
	same(t, *USync(f.home, f.sp)["web"].Now, "tg-pat-web")

	// The person types /rename in the chat: that is the name, as soon as it is asked for.
	sessionRecord(t, f.home, 11, "my chat", "user")
	same(t, *USync(f.home, f.sp)["web"].Now, "my chat")
	same(t, UFacts(f.home, []string{"web"})["web"].Process.SessionName, "my chat")

	// They rename it again: the newest name is the one reported.
	sessionRecord(t, f.home, 11, "my chat 2", "user")
	same(t, *USync(f.home, f.sp)["web"].Now, "my chat 2")

	// A Claude started again (another pid) has its own record: the name it started with.
	f.procs[10] = &Process{PID: 12, SessionName: want, Started: i64(2)}
	same(t, *USync(f.home, f.sp)["web"].Now, want)

	// No Claude runs: no name.
	delete(f.procs, 10)
	if USync(f.home, f.sp)["web"].Now != nil {
		t.Fatal("a name with no Claude")
	}
}

func s(v string) *string { return &v }

func TestDescribeUsesWantWithoutAClaude(t *testing.T) {
	same(t, DescribeFacts("web", Facts{On: true}, 0, "example · web · main").Keys()[2], "session_name")
	d := DescribeFacts("web", Facts{On: true}, 0, "example · web · main")
	v, _ := d.Get("session_name")
	same(t, v, "example · web · main")
	d = DescribeFacts("web", Facts{On: true, Activity: i64(1), Process: &Process{PID: 1, SessionName: "a"}}, 5, "b")
	v, _ = d.Get("session_name")
	same(t, v, "a")
}

func TestTitleCommand(t *testing.T) {
	var out, errs strings.Builder
	if Main([]string{"nope"}, &out, &errs) != 1 || out.Len() != 0 {
		t.Fatal(out.String())
	}
}

func TestWholeNameReplacesTheParts(t *testing.T) {
	home := t.TempDir()
	head(t, home, "web", "ref: refs/heads/main\n")
	head(t, home, "web-2", "ref: refs/heads/main\n")
	l := must(t)(aList(t).WithRCFull("web", "  my   chat "))
	out := Titles(home, Spec(l, m))
	same(t, *out["web"], Title{Title: "my chat", Branch: "main", Whole: true}, "as typed, whitespace made one space")
	// It isn't a part of the sessions that share a title: web-2 has its own title alone now.
	same(t, out["web-2"].Title, "example · web · main")
	// A group's too, and a whole name is cut to NameMax.
	l = must(t)(l.WithRCFull("shop", strings.Repeat("x", NameMax)))
	same(t, Titles(home, Spec(l, m))["shop"].Title, strings.Repeat("x", NameMax))
	// "" goes back to the parts.
	l = must(t)(l.WithRCFull("web", ""))
	same(t, Titles(home, Spec(l, m))["web"].Title, "example · web · main · web")
	if _, err := l.WithRCFull("web", strings.Repeat("x", 65)); err == nil {
		t.Fatal("a name over the limit")
	}
	if _, err := l.WithRCFull("web", "a\nb"); err == nil {
		t.Fatal("a name with a line break")
	}
	if _, err := l.WithRCFull("nope", "x"); err == nil {
		t.Fatal("no such copy")
	}
}

func TestAClaudeWithoutRemoteControlIsReportedWithItsOwnName(t *testing.T) {
	f := syncSetup(t)
	f.procs = map[int]*Process{} // no Claude started with --remote-control
	cp := ClaudeProcess
	t.Cleanup(func() { ClaudeProcess = cp })
	ClaudeProcess = func(pane int, _ map[int]ProcInfo, _, _ int64) *Process {
		if pane != 10 {
			return nil
		}
		return &Process{PID: 21, Started: i64(5), Local: true}
	}
	sessionRecord(t, f.home, 21, "macbook", "user")
	out := USync(f.home, f.sp)
	same(t, []any{*out["web"].Now, out["web"].Local}, []any{"macbook", true})

	// A name Claude Code made up is still the Claude's name here: there is no other.
	sessionRecord(t, f.home, 21, "web-d3", "derived")
	same(t, *USync(f.home, f.sp)["web"].Now, "web-d3")

	// UFacts and Describe say it runs, and isn't connected.
	facts := UFacts(f.home, []string{"web"})["web"]
	same(t, facts.Process.Local, true)
	d := DescribeFacts("web", *facts, 100, "example · web · main")
	st, _ := d.Get("state")
	sn, _ := d.Get("session_name")
	_, hasURL := d.Get("url")
	same(t, []any{st, sn, hasURL}, []any{"local", "web-d3", false})

	// No Claude at all: offline, with the name the next start gives.
	ClaudeProcess = func(int, map[int]ProcInfo, int64, int64) *Process { return nil }
	same(t, USync(f.home, f.sp)["web"].Now == nil, true)
	facts = UFacts(f.home, []string{"web"})["web"]
	st, _ = DescribeFacts("web", *facts, 100, "example · web · main").Get("state")
	same(t, st, "offline")
}

func TestClaudeProcessFindsTheClaudeUnderThePane(t *testing.T) {
	a := Argv
	t.Cleanup(func() { Argv = a })
	argv := map[int][]string{10: {"bash", "claude-shell"}, 11: {"/bin/bash", "-l"}, 12: {"/home/pat/.local/bin/claude", "--resume"},
		13: {"claude", "--continue", "--remote-control", "x"}, 20: {"claude"}}
	Argv = func(pid int) []string { return argv[pid] }
	procs := map[int]ProcInfo{10: {1, 0}, 11: {10, 0}, 12: {11, 500}, 20: {1, 0}}
	p := ClaudeProcess(10, procs, 1000, 100)
	if p == nil || p.PID != 12 || !p.Local || p.Started == nil || *p.Started != 1005 {
		t.Fatalf("%+v", p)
	}
	if ClaudeProcess(10, map[int]ProcInfo{10: {1, 0}, 11: {10, 0}}, 1000, 100) != nil {
		t.Fatal("a Claude that isn't under the pane")
	}
	if ClaudeProcess(10, map[int]ProcInfo{10: {1, 0}}, 1000, 100) != nil {
		t.Fatal("the pane's own process is the script, not a Claude")
	}
}
