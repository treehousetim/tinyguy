package remotecontrol

// Remote Control session names: the titles made from the machine's config and the person's
// list, and renaming a running Claude (USync, as the person).

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/pyjson"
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
}

// Spec is what Titles needs for a person's sessions (l: their list), as JSON for run-as:
// {name: {"kind": "copy" or "group", "parts": [machine, middle, last]}} for every group and
// every copy outside one. A copy's last part "" is its checked-out branch (read where the
// copy is); a group's is always "".
func Spec(l lists.PersonalList, machine string) map[string]SpecEntry {
	out := map[string]SpecEntry{}
	for _, s := range l.Sessions() {
		if w := s.Workspace; w != nil {
			mid := w.RCName
			if mid == "" {
				mid = w.Label
			}
			out[w.Name] = SpecEntry{"group", []string{machine, mid, ""}}
			continue
		}
		p := s.Project
		mid := l.RepoNameFor(p.Repo)
		if mid == "" {
			mid = RepoDefault(p.Repo)
		}
		out[p.Name] = SpecEntry{"copy", []string{machine, mid, p.RCName}}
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
}

// Titles is {name: {"title", "branch"?}} for Spec's answer. "branch": a copy's checked-out
// branch (in <home>/projects/<name>), when it has one; a copy without a copy name gets it as
// its last part, else its name. Titles two or more sessions share get Sep + the copy's or
// group's name added.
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
		out[name] = t
	}
	counts := map[string]int{}
	for _, t := range out {
		counts[t.Title]++
	}
	for name, t := range out {
		if counts[t.Title] > 1 {
			tail := Sep + name
			t.Title = cut(cut(t.Title, NameMax-len([]rune(tail)))+tail, NameMax)
		}
	}
	return out
}

// ----------------------------------------------------------------- renaming, as the person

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

func typedFile(home string) string {
	return filepath.Join(home, ".config", "tinyguy", "rc-titles.json")
}

// readTyped is the titles USync typed: {name: {"pid": int, "title": str}}.
func readTyped(home string) map[string]map[string]any {
	b, err := os.ReadFile(typedFile(home))
	if err != nil {
		return map[string]map[string]any{}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var d map[string]any
	if dec.Decode(&d) != nil {
		return map[string]map[string]any{}
	}
	out := map[string]map[string]any{}
	for k, v := range d {
		if m, ok := v.(map[string]any); ok {
			out[k] = m
		}
	}
	return out
}

// typedTitle is the title typed into the process pid, from readTyped's entry.
func typedTitle(t map[string]any, pid int) (string, bool) {
	title, ok := t["title"].(string)
	if !ok {
		return "", false
	}
	if n, isInt := asInt(t["pid"]); isInt && n == int64(pid) {
		return title, true
	}
	return "", false
}

// userNamed is the name a person gave the running Claude pid by typing /rename into it, from
// Claude Code's record of that session (~/.claude/sessions/<pid>.json: its "name" when its
// "nameSource" is "user"). Claude Code records the names it derives itself there too, and
// those are not what Remote Control shows, so they are left out.
func userNamed(home string, pid int) (string, bool) {
	b, err := os.ReadFile(filepath.Join(home, ".claude", "sessions", strconv.Itoa(pid)+".json"))
	if err != nil {
		return "", false
	}
	var d struct {
		PID        int    `json:"pid"`
		Name       string `json:"name"`
		NameSource string `json:"nameSource"`
	}
	if json.Unmarshal(b, &d) != nil || d.PID != pid || d.NameSource != "user" || strings.TrimSpace(d.Name) == "" {
		return "", false
	}
	return d.Name, true
}

func writeTyped(home string, typed map[string]map[string]any) {
	f := typedFile(home)
	if os.MkdirAll(filepath.Dir(f), 0o777) != nil {
		return
	}
	b, err := pyjson.Dumps(typed, pyjson.Options{Indent: 1, SortKeys: true})
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(f), ".rc-titles.")
	if err != nil {
		return
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), f) != nil {
		os.Remove(tmp.Name())
	}
}

var escRE = regexp.MustCompile(`^\x1b(?:\[([0-9;:?]*)([@-~])|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)

var sgrSepRE = regexp.MustCompile(`[;:]`)

const box = "│┃|"

type cell struct {
	ch       rune
	dim, rev bool
}

// cells is the screen's lines as cells (character, dim, reverse), from tmux capture-pane
// -e: SGR 2 starts dim and 22 or 0 ends it, 7 starts reverse and 27 or 0 ends it; other
// escapes are left out.
func cells(screen string) [][]cell {
	lines := [][]cell{{}}
	dim, rev := false, false
	for i := 0; i < len(screen); {
		if screen[i] == '\x1b' {
			m := escRE.FindStringSubmatchIndex(screen[i:])
			if m == nil {
				i++
				continue
			}
			if m[4] >= 0 && screen[i+m[4]:i+m[5]] == "m" {
				params := "0"
				if m[3] > m[2] {
					params = screen[i+m[2] : i+m[3]]
				}
				var ps []int
				for _, x := range sgrSepRE.Split(params, -1) {
					n := 0
					if digits(x) {
						if v, err := strconv.Atoi(x); err == nil {
							n = v
						} else {
							n = -1 // too large to be one of the codes read here
						}
					}
					ps = append(ps, n)
				}
				for j := 0; j < len(ps); {
					switch p := ps[j]; p {
					case 38, 48, 58: // a color: 5;n or 2;r;g;b follows
						if j+1 < len(ps) && ps[j+1] == 5 {
							j += 3
						} else {
							j += 5
						}
						continue
					case 0:
						dim, rev = false, false
					case 2:
						dim = true
					case 22:
						dim = false
					case 7:
						rev = true
					case 27:
						rev = false
					}
					j++
				}
			}
			i += m[1]
			continue
		}
		r, size := utf8.DecodeRuneInString(screen[i:])
		if r == '\n' {
			lines = append(lines, []cell{})
		} else if r >= ' ' {
			lines[len(lines)-1] = append(lines[len(lines)-1], cell{r, dim, rev})
		}
		i += size
	}
	return lines
}

func isSpace(r rune) bool { return unicode.IsSpace(r) }

// PromptEmpty is whether a Claude window's screen (tmux capture-pane -p -e) shows Claude's
// prompt with nothing typed in it: the last line that starts (after box edges and spaces)
// with ">" or "❯" and a space has only spaces and dim text (the placeholder) after it. One
// reverse-video cell right after the marker is the cursor: a space, dim, or followed by dim
// text (the placeholder's first letter). A menu line ("❯ 1. Yes") or a draft is not empty.
func PromptEmpty(screen string) bool {
	ls := cells(screen)
	for i := len(ls) - 1; i >= 0; i-- {
		line := ls[i]
		a, b := 0, len(line)
		for a < b && (isSpace(line[a].ch) || strings.ContainsRune(box, line[a].ch)) {
			a++
		}
		for b > a && (isSpace(line[b-1].ch) || strings.ContainsRune(box, line[b-1].ch)) {
			b--
		}
		cs := line[a:b]
		if len(cs) == 0 || (cs[0].ch != '>' && cs[0].ch != '❯') {
			continue
		}
		if len(cs) > 1 && !isSpace(cs[1].ch) {
			continue
		}
		var rest []cell
		if len(cs) > 2 {
			rest = cs[2:]
		}
		if len(rest) > 0 && rest[0].rev {
			c := rest[0]
			if !(isSpace(c.ch) || c.dim || (len(rest) > 1 && rest[1].dim)) {
				return false
			}
			rest = rest[1:]
		}
		for _, c := range rest {
			if !isSpace(c.ch) && !c.dim {
				return false
			}
		}
		return true
	}
	return false
}

// TimeNow is the time in seconds (tests replace it).
var TimeNow = func() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// safeToType: nobody used a terminal attached to session in the last TypingWindow seconds,
// and its Claude window shows an empty prompt.
func safeToType(session string) bool {
	code, stdout, err := Tmux("list-clients", "-t", "="+session, "-F", "#{client_activity}")
	if err != nil || code != 0 {
		return false
	}
	now := TimeNow()
	for _, x := range strings.Fields(stdout) {
		if digits(x) {
			if n, err := strconv.ParseFloat(x, 64); err == nil && now-n < TypingWindow {
				return false
			}
		}
	}
	code, stdout, err = Tmux("capture-pane", "-p", "-e", "-t", "="+session+":"+Agent)
	return err == nil && code == 0 && PromptEmpty(stdout)
}

// rename types /rename <title> and Enter into session's Claude window.
func rename(session, title string) bool {
	target := "=" + session + ":" + Agent
	if code, _, err := Tmux("send-keys", "-t", target, "-l", "/rename "+title); err != nil || code != 0 {
		return false
	}
	code, _, err := Tmux("send-keys", "-t", target, "Enter")
	return err == nil && code == 0
}

// SyncEntry is one session of USync's answer.
type SyncEntry struct {
	Want    string `json:"want"`
	Branch  string `json:"branch,omitempty"`
	On      bool   `json:"on"`
	Pending bool   `json:"pending,omitempty"`
	// Now: the running Claude's title (nil: none runs).
	Now *string `json:"now,omitempty"`
}

// USync runs as the person: for every name in Spec's answer, {"want": its title,
// "branch"?, "now"?: the running Claude's title, "pending"?: true, "on": the mark exists}.
// With rename, a running Claude whose title isn't want is renamed (/rename typed into its
// window) when that is safe (safeToType); otherwise, or without rename, it is "pending".
// The titles typed are kept per process in ~/.config/tinyguy/rc-titles.json.
func USync(home string, sp map[string]SpecEntry, doRename bool) map[string]*SyncEntry {
	want := Titles(home, sp)
	out := map[string]*SyncEntry{}
	for n, t := range want {
		st, err := os.Stat(filepath.Join(home, ".config", "tinyguy", "rc", n))
		out[n] = &SyncEntry{Want: t.Title, Branch: t.Branch, On: err == nil && st.Mode().IsRegular()}
	}
	windows := Windows()
	panes := map[string]int{}
	for n := range out {
		if pid, ok := windows[TmuxSession(n)]; ok {
			panes[n] = pid
		}
	}
	if len(panes) == 0 {
		return out
	}
	procs, boot, tick := Procs(), BootTime(), ClockTick
	typed := readTyped(home)
	kept := map[string]map[string]any{}
	for n, pane := range panes {
		if len(procs) == 0 {
			continue
		}
		proc := RCProcess(pane, procs, boot, tick)
		if proc == nil {
			continue
		}
		now := proc.SessionName
		typedNow, wasTyped := typedTitle(typed[n], proc.PID)
		if wasTyped {
			now = typedNow
		}
		// A name the person typed is theirs: it is reported as the name, and no other is
		// typed over it.
		custom := false
		if name, ok := userNamed(home, proc.PID); ok {
			now = name
			custom = name != out[n].Want && !(wasTyped && name == typedNow)
		}
		if now != out[n].Want && !custom {
			if doRename && safeToType(TmuxSession(n)) && rename(TmuxSession(n), out[n].Want) {
				now = out[n].Want
			} else {
				out[n].Pending = true
			}
		}
		if now != proc.SessionName {
			kept[n] = map[string]any{"pid": proc.PID, "title": now}
		}
		out[n].Now = &now
	}
	mine := map[string]map[string]any{}
	for n, v := range typed {
		if _, ok := out[n]; ok {
			mine[n] = v
		}
	}
	if !sameJSON(kept, mine) {
		all := map[string]map[string]any{}
		for n, v := range typed {
			if _, ok := out[n]; !ok {
				all[n] = v
			}
		}
		for n, v := range kept {
			all[n] = v
		}
		writeTyped(home, all)
	}
	return out
}

// sameJSON compares two records as JSON (a pid read from the file is a json.Number).
func sameJSON(a, b any) bool {
	x, err1 := pyjson.Dumps(a, pyjson.Options{SortKeys: true})
	y, err2 := pyjson.Dumps(b, pyjson.Options{SortKeys: true})
	return err1 == nil && err2 == nil && reflect.DeepEqual(x, y)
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
