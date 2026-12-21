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
	same(t, Spec(l, m), map[string]SpecEntry{"web": {"copy", []string{m, "site", ""}},
		"web-2": {"copy", []string{m, "site", "review"}}, "shop": {"group", []string{m, "Shop", ""}}})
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
	same(t, *out["web"], Title{"example · web · fix/login", "fix/login"})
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
	same(t, *out["web"], Title{"example · web · Login fix", "main"})
}

func TestEmptyPartsAreLeftOut(t *testing.T) {
	out := Titles(t.TempDir(), map[string]SpecEntry{"g": {"group", []string{"", "Shop", ""}},
		"w": {"copy", []string{"", "web", "x"}}})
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
	out = Titles(t.TempDir(), map[string]SpecEntry{"w": {"copy", []string{strings.Repeat("a", 62), "web", "x"}}})
	same(t, out["w"].Title, strings.Repeat("a", 62))
}

// Screens as `tmux capture-pane -p -e` gives them (SGR 2 dim, 7 reverse; 38;5 / 38;2 colors).
var (
	rule             = "\x1b[38;5;244m" + strings.Repeat("─", 60) + "\x1b[39m"
	emptyPlaceholder = strings.Join([]string{"\x1b[1m⏺\x1b[0m Done. The tests pass.", "", rule,
		"❯ \x1b[7mT\x1b[27m\x1b[2mry \"write a test for login.py\"\x1b[22m", rule,
		"  \x1b[2m? for shortcuts\x1b[22m                                  \x1b[38;2;153;153;153m◯ /ide\x1b[39m", ""}, "\n")
	emptyBoxed = strings.Join([]string{"\x1b[38;5;246m╭" + strings.Repeat("─", 58) + "╮\x1b[39m",
		"\x1b[38;5;246m│\x1b[39m > \x1b[7m \x1b[27m" + strings.Repeat(" ", 54) + "\x1b[38;5;246m│\x1b[39m",
		"\x1b[38;5;246m╰" + strings.Repeat("─", 58) + "╯\x1b[39m", "  \x1b[2m? for shortcuts\x1b[0m", ""}, "\n")
	draft = strings.Join([]string{rule, "❯ fix the login redirect\x1b[7m \x1b[27m", rule,
		"  \x1b[2m? for shortcuts\x1b[22m", ""}, "\n")
	draftCursorAtStart = strings.Join([]string{rule, "❯ \x1b[7mf\x1b[27mix it", rule, ""}, "\n")
	oneLetter          = strings.Join([]string{rule, "❯ \x1b[7mx\x1b[27m", rule, ""}, "\n")
	grayText           = strings.Join([]string{rule, "❯ \x1b[38;2;2;2;2mtyped in a color\x1b[39m", rule, ""}, "\n")
	permission         = strings.Join([]string{"\x1b[1m⏺\x1b[0m \x1b[1mUpdate\x1b[0m(login.py)", "",
		"\x1b[38;5;174m╭" + strings.Repeat("─", 58) + "╮\x1b[39m",
		"\x1b[38;5;174m│\x1b[39m Do you want to make this edit to \x1b[1mlogin.py\x1b[22m?" + strings.Repeat(" ", 9) + "\x1b[38;5;174m│\x1b[39m",
		"\x1b[38;5;174m│\x1b[39m \x1b[38;5;153m❯ 1. Yes\x1b[39m" + strings.Repeat(" ", 48) + "\x1b[38;5;174m│\x1b[39m",
		"\x1b[38;5;174m│\x1b[39m   2. Yes, allow all edits during this session (shift+tab) \x1b[38;5;174m│\x1b[39m",
		"\x1b[38;5;174m│\x1b[39m   3. No, and tell Claude what to do differently (\x1b[1mesc\x1b[22m)  \x1b[38;5;174m│\x1b[39m",
		"\x1b[38;5;174m╰" + strings.Repeat("─", 58) + "╯\x1b[39m", ""}, "\n")
	shell = strings.Join([]string{"Claude exited. Restarting in 3s, continuing the conversation.",
		"Press Ctrl-C now for a shell instead (type 'exit' there to come back).", "pat@box:~/projects/web$ ", ""}, "\n")
	workingWithQuote = strings.Join([]string{"> a quoted line in Claude's answer",
		"\x1b[38;5;174m✻\x1b[39m Thinking… \x1b[2m(12s · esc to interrupt)\x1b[22m", rule, "❯ \x1b[7m \x1b[27m", rule, ""}, "\n")
)

func TestPromptEmpty(t *testing.T) {
	for name, screen := range map[string]string{"placeholder": emptyPlaceholder, "boxed": emptyBoxed,
		"working": workingWithQuote, "bare": "❯\n", "ascii": "> \n"} {
		if !PromptEmpty(screen) {
			t.Error(name)
		}
	}
	for name, screen := range map[string]string{"draft": draft, "cursor at start": draftCursorAtStart,
		"one letter": oneLetter, "color with a 2 in it": grayText, "permission menu": permission, "no prompt": shell,
		"nothing": "", "no space after the marker": "❯x\n", "draft, then a quote": "> \n❯ hi\n"} {
		if PromptEmpty(screen) {
			t.Error(name)
		}
	}
}

// Prompt lines captured from Claude Code 2.1 in tmux: the marker is followed by a no-break
// space, and the placeholder is dim.
func TestPromptEmptyClaudeCode21(t *testing.T) {
	r := "\x1b[38;5;245m" + strings.Repeat("─", 40)
	if !PromptEmpty(strings.Join([]string{r, "\x1b[39m❯ \x1b[2mTry \"how do I log an error?\"\x1b[0m", r, ""}, "\n")) {
		t.Error("empty")
	}
	if PromptEmpty(strings.Join([]string{r, "\x1b[39m❯ hello draft", r, ""}, "\n")) {
		t.Error("draft")
	}
}

func TestPromptEmptyDimResetBy0(t *testing.T) {
	if PromptEmpty("❯ \x1b[2mTry\x1b[0m typed\n") || !PromptEmpty("❯ \x1b[2;38;5;8mTry\x1b[0m   \n") {
		t.Fatal()
	}
}

// syncFx is USync with tmux and /proc given.
type syncFx struct {
	home     string
	sp       map[string]SpecEntry
	running  map[string]int
	procs    map[int]*Process
	screen   string
	activity string
	typed    [][]string
}

func syncSetup(t *testing.T) *syncFx {
	f := &syncFx{home: t.TempDir(), running: map[string]int{"claude-web": 10},
		procs: map[int]*Process{10: {PID: 11, SessionName: "tg-pat-web", Started: i64(1)}}, screen: emptyPlaceholder, activity: "0"}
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
		switch args[0] {
		case "list-clients":
			return 0, f.activity + "\n", nil
		case "capture-pane":
			return 0, f.screen, nil
		case "list-windows": // u_facts
			return 0, "claude-web\tclaude\t5\t10\n", nil
		}
		f.typed = append(f.typed, args)
		return 0, "", nil
	}
	return f
}

func TestSyncRenamesWhenSafe(t *testing.T) {
	f := syncSetup(t)
	want := "example · web · main"
	out := USync(f.home, f.sp, true)
	same(t, *out["web"], SyncEntry{Want: want, Branch: "main", On: true, Now: &want})
	same(t, *out["shop"], SyncEntry{Want: "example · Shop"})
	same(t, f.typed, [][]string{{"send-keys", "-t", "=claude-web:claude", "-l", "/rename " + want},
		{"send-keys", "-t", "=claude-web:claude", "Enter"}})
	rec, _ := os.ReadFile(filepath.Join(f.home, ".config", "tinyguy", "rc-titles.json"))
	var d map[string]any
	json.Unmarshal(rec, &d)
	same(t, d, map[string]any{"web": map[string]any{"pid": float64(11), "title": want}})
	// The same Claude: its title is the one typed; nothing more is typed.
	f.typed = nil
	same(t, *USync(f.home, f.sp, true)["web"].Now, want)
	same(t, len(f.typed), 0)
	// UFacts reports the typed title for that process.
	facts := UFacts(f.home, []string{"web"})
	same(t, facts["web"].Process.SessionName, want)
	// A Claude started again (another pid) has the name it started with.
	f.procs[10] = &Process{PID: 12, SessionName: want, Started: i64(2)}
	same(t, *USync(f.home, f.sp, true)["web"].Now, want)
	rec, _ = os.ReadFile(filepath.Join(f.home, ".config", "tinyguy", "rc-titles.json"))
	if strings.Trim(string(rec), "{}\n ") != "" {
		t.Fatal(string(rec))
	}
}

func TestSyncPendingWhileTypingOrAskedNotTo(t *testing.T) {
	f := syncSetup(t)
	f.activity = strconv.FormatInt(int64(TimeNow())-3, 10)
	out := USync(f.home, f.sp, true)
	same(t, []any{*out["web"].Now, out["web"].Pending}, []any{"tg-pat-web", true})
	f.activity, f.screen = "0", draft
	same(t, USync(f.home, f.sp, true)["web"].Pending, true)
	f.screen = emptyPlaceholder
	same(t, USync(f.home, f.sp, false)["web"].Pending, true)
	same(t, len(f.typed), 0)
}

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

// sessionRecord writes Claude Code's record of the running session pid.
func sessionRecord(t *testing.T, home string, pid int, name, source string) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "sessions")
	os.MkdirAll(dir, 0o755)
	b, _ := json.Marshal(map[string]any{"pid": pid, "name": name, "nameSource": source})
	os.WriteFile(filepath.Join(dir, strconv.Itoa(pid)+".json"), b, 0o644)
}

func TestSyncReportsAndKeepsANameThePersonTyped(t *testing.T) {
	f := syncSetup(t)
	want := "example · web · main"
	// Claude's own derived name isn't what Remote Control shows: it is ignored.
	sessionRecord(t, f.home, 11, "web-d3", "derived")
	out := USync(f.home, f.sp, true)
	same(t, *out["web"].Now, want)
	same(t, len(f.typed), 2)

	// The person types /rename in the chat: that is the name, at once, and nothing is typed
	// over it, whether the window is quiet or not.
	f.typed = nil
	sessionRecord(t, f.home, 11, "my chat", "user")
	out = USync(f.home, f.sp, true)
	same(t, []any{*out["web"].Now, out["web"].Pending}, []any{"my chat", false})
	same(t, len(f.typed), 0)
	same(t, UFacts(f.home, []string{"web"})["web"].Process.SessionName, "my chat")

	// They rename it again: the newest name is the one reported.
	sessionRecord(t, f.home, 11, "my chat 2", "user")
	same(t, *USync(f.home, f.sp, true)["web"].Now, "my chat 2")
	same(t, len(f.typed), 0)

	// A Claude started again (another pid) has its own record and starts with its own name.
	f.procs[10] = &Process{PID: 12, SessionName: want, Started: i64(2)}
	same(t, *USync(f.home, f.sp, true)["web"].Now, want)
}

func TestSyncOwnRenameIsNotTakenForThePersons(t *testing.T) {
	f := syncSetup(t)
	want := "example · web · main"
	USync(f.home, f.sp, true) // typed /rename <want>: Claude records it as a name typed in
	sessionRecord(t, f.home, 11, want, "user")
	f.typed = nil
	out := USync(f.home, f.sp, true)
	same(t, []any{*out["web"].Now, out["web"].Pending, len(f.typed)}, []any{want, false, 0})
	// The machine's prefix changes: that rename is still typed.
	sp := Spec(aList(t), "other")
	out = USync(f.home, sp, true)
	if want2 := "other · web · main"; *out["web"].Now != want2 {
		t.Fatal(*out["web"].Now)
	}
}
