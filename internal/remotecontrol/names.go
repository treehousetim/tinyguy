package remotecontrol

// Remote Control session names: the titles made from the machine's config and the person's
// list, and the name a running Claude has (USync, as the person).

import (
	"encoding/json"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/lists"
)

func init() {
	cli.Register(cli.Command{Name: "remotecontrol",
		Help: "title <name>: the name of your copy's or group's Remote Control session", Run: Main})
}

// ----------------------------------------------------------------- session names

// DefaultPrefix is the machine prefix when none is set: the first label of the dashboard's
// address, after a leading "tinyguy" label when two or more labels follow it
// (tinyguy.example.com -> example, tinyguy.dev.example.com -> dev, tinyguy.com -> tinyguy).
func DefaultPrefix(fqdn string) string {
	var labels []string
	for _, x := range strings.Split(strings.ToLower(fqdn), ".") {
		if x != "" {
			labels = append(labels, x)
		}
	}
	if len(labels) >= 3 && labels[0] == "tinyguy" {
		labels = labels[1:]
	}
	if len(labels) == 0 {
		return ""
	}
	return labels[0]
}

// MachinePrefix is the machine prefix in effect: [remote_control] prefix, else
// DefaultPrefix.
func MachinePrefix(c *config.Config) string {
	if c.RemoteControl.Prefix != "" {
		return c.RemoteControl.Prefix
	}
	return DefaultPrefix(c.DashboardFQDN())
}

// RepoDefault is the repository prefix when none is set: the repository's name (Org/web ->
// web).
func RepoDefault(repo string) string {
	return repo[strings.LastIndex(repo, "/")+1:]
}

// SpecEntry is one session of Spec: "copy" or "group", and its parts [machine, middle,
// last].
type SpecEntry struct {
	Kind  string   `json:"kind"`
	Parts []string `json:"parts"`
	// Full: the whole name its person set ("" = made from Parts).
	Full string `json:"full,omitempty"`
}

// Spec is what Titles needs for a person's sessions (l: their list), as JSON for run-as:
// {name: {"kind": "copy" or "group", "parts": [machine, middle, last], "full"?}} for every
// group and every copy outside one. A copy's last part "" is its checked-out branch (read where the
// copy is); a group's is always "".
func Spec(l lists.PersonalList, machine string) map[string]SpecEntry {
	out := map[string]SpecEntry{}
	for _, s := range l.Sessions() {
		if w := s.Workspace; w != nil {
			mid := w.RCName
			if mid == "" {
				mid = w.Label
			}
			out[w.Name] = SpecEntry{"group", []string{machine, mid, ""}, w.RCFull}
			continue
		}
		p := s.Project
		mid := l.RepoNameFor(p.Repo)
		if mid == "" {
			mid = RepoDefault(p.Repo)
		}
		out[p.Name] = SpecEntry{"copy", []string{machine, mid, p.RCName}, p.RCFull}
	}
	return out
}

// Branch is the branch checked out in a git folder (.git/HEAD, or the HEAD a .git file
// points to); "" when HEAD is detached or can't be read.
func Branch(folder string) string {
	git := filepath.Join(folder, ".git")
	if st, err := os.Stat(git); err == nil && st.Mode().IsRegular() {
		b, err := os.ReadFile(git)
		if err != nil {
			return ""
		}
		line := strings.TrimSpace(strings.ToValidUTF8(string(b), "�"))
		if !strings.HasPrefix(line, "gitdir:") {
			return ""
		}
		dir := strings.TrimSpace(line[len("gitdir:"):])
		if filepath.IsAbs(dir) {
			git = dir
		} else {
			git = filepath.Join(folder, dir)
		}
	}
	b, err := os.ReadFile(filepath.Join(git, "HEAD"))
	if err != nil {
		return ""
	}
	head := strings.TrimSpace(strings.ToValidUTF8(string(b), "�"))
	if strings.HasPrefix(head, "ref: refs/heads/") {
		return head[len("ref: refs/heads/"):]
	}
	return ""
}

// cut is text at most n characters, without a separator left at its end. A negative n
// drops that many characters from the end (Python's text[:n]).
func cut(text string, n int) string {
	r := []rune(text)
	if n < 0 {
		n = max(0, len(r)+n)
	}
	if n < len(r) {
		r = r[:n]
	}
	out := []rune(strings.TrimRightFunc(string(r), unicode.IsSpace))
	dot := []rune(strings.TrimSpace(Sep))[0]
	if len(out) >= 2 && out[len(out)-1] == dot && out[len(out)-2] == ' ' {
		return strings.TrimRightFunc(string(out[:len(out)-1]), unicode.IsSpace)
	}
	return string(out)
}

// Title is one session's entry of Titles: its title, and a copy's checked-out branch.
type Title struct {
	Title  string `json:"title"`
	Branch string `json:"branch,omitempty"`
	// Whole: the title is a whole name its person set.
	Whole bool `json:"-"`
}

// Titles is {name: {"title", "branch"?}} for Spec's answer. "branch": a copy's checked-out
// branch (in <home>/projects/<name>), when it has one; a copy without a copy name gets it as
// its last part, else its name. Titles two or more sessions share get Sep + the copy's or
// group's name added. A session with a whole name set has exactly that (cut to NameMax),
// whoever else has it.
func Titles(home string, sp map[string]SpecEntry) map[string]*Title {
	out := map[string]*Title{}
	for name, e := range sp {
		parts := append([]string(nil), e.Parts...)
		t := &Title{}
		if e.Kind == "copy" && len(parts) == 3 {
			t.Branch = Branch(filepath.Join(home, "projects", name))
			if parts[2] == "" {
				parts[2] = t.Branch
			}
			if parts[2] == "" {
				parts[2] = name
			}
		}
		var kept []string
		for _, x := range parts {
			if x != "" {
				kept = append(kept, x)
			}
		}
		t.Title = cut(strings.Join(kept, Sep), NameMax)
		if e.Full != "" {
			t.Title, t.Whole = cut(e.Full, NameMax), true
		}
		out[name] = t
	}
	counts := map[string]int{}
	for _, t := range out {
		if !t.Whole {
			counts[t.Title]++
		}
	}
	for name, t := range out {
		if !t.Whole && counts[t.Title] > 1 {
			tail := Sep + name
			t.Title = cut(cut(t.Title, NameMax-len([]rune(tail)))+tail, NameMax)
		}
	}
	return out
}

// ----------------------------------------------------------------- the running name, as the person

// Windows is {tmux session: its "claude" window's pane pid} (tests replace it).
var Windows = func() map[string]int {
	out := map[string]int{}
	code, stdout, err := Tmux("list-windows", "-a", "-F", "#{session_name}\t#{window_name}\t#{pane_pid}")
	if err != nil || code != 0 {
		return out
	}
	for _, line := range strings.Split(strings.TrimRight(stdout, "\n"), "\n") {
		x := strings.Split(line, "\t")
		if len(x) == 3 && x[1] == Agent && digits(x[2]) {
			if pid, err := strconv.Atoi(x[2]); err == nil {
				out[x[0]] = pid
			}
		}
	}
	return out
}

// userNamed is the name a person gave the running Claude pid by typing /rename into it, from
// Claude Code's record of that session (~/.claude/sessions/<pid>.json: its "name" when its
// "nameSource" is "user"). Claude Code records the names it derives itself there too, and
// those are not what Remote Control shows, so they are left out.
func userNamed(home string, pid int) (string, bool) {
	name, source := sessionRecordOf(home, pid)
	return name, source == "user" && name != ""
}

// recordedName is the name Claude Code recorded for the running Claude pid, whoever gave
// it ("" when there is none): the name of a Claude that runs without Remote Control.
func recordedName(home string, pid int) string {
	name, _ := sessionRecordOf(home, pid)
	return name
}

func sessionRecordOf(home string, pid int) (name, source string) {
	b, err := os.ReadFile(filepath.Join(home, ".claude", "sessions", strconv.Itoa(pid)+".json"))
	if err != nil {
		return "", ""
	}
	var d struct {
		PID        int    `json:"pid"`
		Name       string `json:"name"`
		NameSource string `json:"nameSource"`
	}
	if json.Unmarshal(b, &d) != nil || d.PID != pid || strings.TrimSpace(d.Name) == "" {
		return "", ""
	}
	return d.Name, d.NameSource
}

// SyncEntry is one session of USync's answer.
type SyncEntry struct {
	Want   string `json:"want"`
	Branch string `json:"branch,omitempty"`
	On     bool   `json:"on"`
	// Now: the running Claude's name (nil: none runs).
	Now *string `json:"now,omitempty"`
	// Local: that Claude runs without Remote Control.
	Local bool `json:"local,omitempty"`
}

// USync runs as the person: for every name in Spec's answer, {"want": the name its settings
// give, "branch"?, "now"?: the running Claude's name, "on": the mark exists}. It only
// reads: a running Claude's name is the one it started with, or the one its person typed
// with /rename in the chat, and Tiny Guy never types a name into it.
func USync(home string, sp map[string]SpecEntry) map[string]*SyncEntry {
	want := Titles(home, sp)
	out := map[string]*SyncEntry{}
	for n, t := range want {
		st, err := os.Stat(filepath.Join(home, ".config", "tinyguy", "rc", n))
		out[n] = &SyncEntry{Want: t.Title, Branch: t.Branch, On: err == nil && st.Mode().IsRegular()}
	}
	windows := Windows()
	procs, boot, tick := Procs(), BootTime(), ClockTick
	if len(procs) == 0 {
		return out
	}
	for n := range out {
		pane, ok := windows[TmuxSession(n)]
		if !ok {
			continue
		}
		if proc := RCProcess(pane, procs, boot, tick); proc != nil {
			now := proc.SessionName
			if name, ok := userNamed(home, proc.PID); ok {
				now = name
			}
			out[n].Now = &now
		} else if proc := ClaudeProcess(pane, procs, boot, tick); proc != nil {
			now := recordedName(home, proc.PID)
			out[n].Now, out[n].Local = &now, true
		}
	}
	return out
}

// Main is `tinyguy remotecontrol title <name>`, run by bin/claude-shell as the person: the
// title of their copy's or group's Remote Control session. Exit 1, printing nothing, when
// it can't be worked out (claude-shell then uses its own name).
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "title" {
		return 1
	}
	l, err := lists.LoadMine(lists.Dir)
	if err != nil {
		return 1
	}
	c, err := config.Load()
	if err != nil {
		return 1
	}
	home := os.Getenv("HOME")
	if home == "" {
		u, err := user.Current()
		if err != nil {
			return 1
		}
		home = u.HomeDir
	}
	t, ok := Titles(home, Spec(l, MachinePrefix(c)))[args[1]]
	if !ok || t.Title == "" {
		return 1
	}
	io.WriteString(stdout, t.Title+"\n")
	return 0
}
