package remotecontrol

// Remote Control's state for a person's copies and groups, as the API reports it.
//
// Remote Control is on for a copy or group while ~/.config/tinyguy/rc/<name> exists; the
// copy's agent terminal (tmux session claude-<name>) then runs Claude in its "claude"
// window with `--remote-control <session name>` (bin/claude-shell;
// systemd/user/tinyguy-rc@.service starts it).
//
// The session's name (title) is `<machine prefix> · <repository prefix> · <copy name>` for
// a copy outside a group and `<machine prefix> · <group prefix>` for a group; empty parts
// are left out, and it is cut to NameMax characters. The machine prefix is [remote_control]
// prefix in the machine's config (default: DefaultPrefix of the dashboard's address); the
// repository prefix, the copy name and the group prefix are on the person's list
// (lists.PersonalList RepoNames, RCName), and default to the repository's name, the copy's
// checked-out branch and the group's label. When two of a person's sessions would have the
// same title, each gets ` · <its copy or group name>` added. A running Claude keeps its
// name: Tiny Guy reads it (USync) and never types a name into it, so its person can rename it
// in the chat.
//
// What is read, as the person (UFacts, through the account helper's run-as):
//
//   - the mark;
//   - the "claude" window of the tmux session: when its screen last changed, and its pane's
//     process;
//   - under that pane, the Claude process started with --remote-control: its session name
//     (the name its person typed with /rename in the chat, else its command line's) and when
//     it started (/proc);
//   - Claude Code's bridge-pointer.json for the folder (~/.claude/projects/<folder key>/),
//     which holds the Remote Control session's id while that Claude runs: the session's
//     address on claude.ai. The file is Claude Code's own; when it isn't there or doesn't
//     match the running Claude, the address is left out.
//
// Whether the Claude app or claude.ai has the session open isn't readable on the machine.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

const (
	// Agent is the window Remote Control runs in.
	Agent = "claude"
	// NameMax is the longest session name made here.
	NameMax = 64
	// IdleAfter is the seconds without a screen change before a running session is idle.
	IdleAfter = 300
	// KeyMax: Claude Code hashes longer folder keys; those aren't worked out here.
	KeyMax = 200
	// Sep is between the parts of a session name.
	Sep = " · "
)

var idRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)

func init() {
	person.Register("remotecontrol.u_facts", func(a []json.RawMessage) (any, error) {
		var home string
		var names []string
		if err := person.Args(a, &home, &names); err != nil {
			return nil, err
		}
		return UFacts(home, names), nil
	})
	person.Register("remotecontrol.u_claude", func(a []json.RawMessage) (any, error) {
		var home, name string
		if err := person.Args(a, &home, &name); err != nil {
			return nil, err
		}
		return UClaude(home, name), nil
	})
	person.Register("remotecontrol.u_sync", func(a []json.RawMessage) (any, error) {
		var home string
		var sp map[string]SpecEntry
		if err := person.Args(a, &home, &sp); err != nil {
			return nil, err
		}
		return USync(home, sp), nil
	})
}

// SessionName is the name bin/claude-shell falls back to when it can't work the title out
// (`tinyguy remotecontrol title` fails): tg-<account>-<copy or group>, at most NameMax
// characters.
func SessionName(account, name string) string {
	s := []rune("tg-" + account + "-" + name)
	if len(s) > NameMax {
		s = s[:NameMax]
	}
	return string(s)
}

// FolderKey is Claude Code's folder name under ~/.claude/projects for a working folder:
// every character other than a letter or digit becomes '-'. "" for a key longer than
// KeyMax.
func FolderKey(path string) string {
	// Python's re.sub works on characters: one '-' for each, not for each byte.
	var b strings.Builder
	for _, r := range path {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	key := b.String()
	if len(key) > KeyMax {
		return ""
	}
	return key
}

// SessionURL is the address of a Remote Control session on claude.ai, from its id (cse_…
// is shown as session_…).
func SessionURL(sessionID string) string {
	if !idRE.MatchString(sessionID) {
		return ""
	}
	if strings.HasPrefix(sessionID, "cse_") {
		sessionID = "session_" + sessionID[4:]
	}
	return "https://claude.ai/code/" + sessionID
}

// RCArg is the session name given to --remote-control (or --rc) in a command line; ok false
// when the command has no such option, "" when it has one without a name.
func RCArg(argv []string) (name string, ok bool) {
	for i, a := range argv {
		for _, opt := range []string{"--remote-control", "--rc"} {
			if a == opt {
				nxt := ""
				if i+1 < len(argv) {
					nxt = argv[i+1]
				}
				if strings.HasPrefix(nxt, "-") {
					return "", true
				}
				return nxt, true
			}
			if strings.HasPrefix(a, opt+"=") {
				return a[len(opt)+1:], true
			}
		}
	}
	return "", false
}

// TmuxSession is a copy's or group's agent terminal.
func TmuxSession(name string) string { return config.TmuxSession(name) }

// Process is the Claude process with Remote Control: its pid, session name and start
// (seconds since 1970; nil when it couldn't be worked out).
type Process struct {
	PID         int    `json:"pid"`
	SessionName string `json:"session_name"`
	Started     *int64 `json:"started"`
	// Local: a Claude runs in the window but wasn't started with Remote Control (its person
	// ran `claude --resume` in the window, for one); SessionName is the name Claude Code
	// recorded for it.
	Local bool `json:"local,omitempty"`
}

// Pointer is Claude Code's bridge pointer: the session's id and the pid of the Claude that
// wrote it (nil when the file has none).
type Pointer struct {
	SessionID string `json:"session_id"`
	PID       *int64 `json:"pid"`
}

// Facts is one name's entry of UFacts.
type Facts struct {
	On       bool     `json:"on"`
	Activity *int64   `json:"activity,omitempty"`
	Process  *Process `json:"process,omitempty"`
	// Pointer: Claude Code's bridge pointer, read when a process is (nil: none).
	Pointer *Pointer `json:"pointer,omitempty"`
}

// Describe is one copy's or group's Remote Control, from UFacts' entry (decoded with
// json.Number numbers, as the account helper reads the person's answer):
// {on, state, session_name, agent, started_at?, last_activity?, url?}, in that order.
//
// state: off (Remote Control isn't on); offline (it is on, and no Claude with Remote Control
// runs in the agent terminal: it is starting, restarting, or stopped); connected (that
// Claude runs and its screen changed in the last IdleAfter seconds); idle (it runs, and its
// screen hasn't changed for longer); local (it is on, and the Claude in the agent terminal
// runs without Remote Control, such as one its person resumed by hand: it isn't connected
// to the Claude app). Times are seconds since 1970. session_name is the running Claude's;
// with none running, want (Titles: the one the next start gives).
func Describe(name string, facts map[string]any, now int64, want string) *pyjson.Ordered {
	on := pystr.Truthy(facts["on"])
	out := pyjson.NewOrdered("on", on, "state", "off", "session_name", want, "agent", Agent)
	if !on {
		return out
	}
	proc, _ := facts["process"].(map[string]any)
	activity, isInt := asInt(facts["activity"])
	active := isInt && activity > 0
	if len(proc) == 0 {
		out.Set("state", "offline")
		if active {
			out.Set("last_activity", activity)
		}
		return out
	}
	if sn := proc["session_name"]; pystr.Truthy(sn) {
		out.Set("session_name", sn)
	}
	local := pystr.Truthy(proc["local"])
	if started, ok := asInt(proc["started"]); ok {
		out.Set("started_at", started)
	}
	if active {
		out.Set("last_activity", activity)
	}
	switch {
	case local:
		out.Set("state", "local")
		return out
	case active && now-activity >= IdleAfter:
		out.Set("state", "idle")
	default:
		out.Set("state", "connected")
	}
	ptr, _ := facts["pointer"].(map[string]any)
	if id, ok := ptr["session_id"].(string); ok && id != "" && (ptr["pid"] == nil || samePID(ptr["pid"], proc["pid"])) {
		if url := SessionURL(id); url != "" {
			out.Set("url", url)
		}
	}
	return out
}

// DescribeFacts is Describe of a UFacts entry as it is before it crosses the run-as
// boundary.
func DescribeFacts(name string, facts Facts, now int64, want string) *pyjson.Ordered {
	b, _ := json.Marshal(facts)
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	_ = dec.Decode(&m)
	return Describe(name, m, now, want)
}

// asInt is a decoded JSON value as an integer when it is one (Python's isinstance(x, int);
// a bool is not one here, as the facts never hold one).
func asInt(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		if strings.ContainsAny(string(x), ".eE") {
			return 0, false
		}
		n, err := x.Int64()
		return n, err == nil
	case int:
		return int64(x), true
	case int64:
		return x, true
	}
	return 0, false
}

func samePID(a, b any) bool {
	x, ok1 := asInt(a)
	y, ok2 := asInt(b)
	if ok1 && ok2 {
		return x == y
	}
	return reflect.DeepEqual(a, b)
}

// ----------------------------------------------------------------- read as the person

// ProcInfo is a process's parent and start (clock ticks since boot).
type ProcInfo struct{ PPID, Start int64 }

// Procs is {pid: (parent pid, start time in clock ticks since boot)} from /proc (tests
// replace it).
var Procs = func() map[int]ProcInfo {
	out := map[int]ProcInfo{}
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return out
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid < 0 {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		stat := string(b)
		i := strings.LastIndex(stat, ")")
		if i < 0 || i+2 > len(stat) {
			continue
		}
		fields := strings.Fields(stat[i+2:])
		if len(fields) < 20 {
			continue
		}
		ppid, err1 := strconv.ParseInt(fields[1], 10, 64)
		start, err2 := strconv.ParseInt(fields[19], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		out[pid] = ProcInfo{ppid, start}
	}
	return out
}

// BootTime is the machine's boot (seconds since 1970; 0 when unknown) (tests replace it).
var BootTime = func() int64 {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "btime ") {
			f := strings.Fields(line)
			if len(f) > 1 {
				if n, err := strconv.ParseInt(f[1], 10, 64); err == nil {
					return n
				}
			}
			return 0
		}
	}
	return 0
}

// Argv is a process's command line (tests replace it).
var Argv = func(pid int) []string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return nil
	}
	parts := strings.Split(strings.ToValidUTF8(string(b), "�"), "\x00")
	return parts[:len(parts)-1]
}

// ClockTick is the kernel's clock ticks per second (os.sysconf("SC_CLK_TCK")): 100 on every
// Linux architecture Tiny Guy runs on (Go reads no sysconf without cgo).
var ClockTick int64 = 100

// Tmux runs tmux as this process (the person), with a timeout (tests replace it): exit
// status and stdout.
var Tmux = func(args ...string) (int, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tmux", args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), out.String(), nil
	}
	if err != nil {
		return -1, "", err
	}
	return 0, out.String(), nil
}

// RCProcess is the process under a pane started with --remote-control (tests replace it).
var RCProcess = rcProcess

func rcProcess(panePID int, procs map[int]ProcInfo, boot, tick int64) *Process {
	children := map[int][]int{}
	for pid, p := range procs {
		children[int(p.PPID)] = append(children[int(p.PPID)], pid)
	}
	todo, seen := []int{panePID}, map[int]bool{}
	for len(todo) > 0 {
		pid := todo[0]
		todo = todo[1:]
		if seen[pid] || len(seen) > 64 {
			continue
		}
		seen[pid] = true
		argv := Argv(pid)
		if len(argv) > 0 {
			argv = argv[1:]
		}
		if name, ok := RCArg(argv); ok && pid != panePID {
			var started *int64
			if p, in := procs[pid]; boot != 0 && in {
				s := boot + p.Start/tick
				started = &s
			}
			return &Process{PID: pid, SessionName: name, Started: started}
		}
		kids := append([]int{}, children[pid]...)
		sort.Ints(kids)
		todo = append(todo, kids...)
	}
	return nil
}

// ClaudeProcess is a Claude under a pane that wasn't started with --remote-control (tests
// replace it); nil when none runs.
var ClaudeProcess = claudeProcess

func claudeProcess(panePID int, procs map[int]ProcInfo, boot, tick int64) *Process {
	children := map[int][]int{}
	for pid, p := range procs {
		children[int(p.PPID)] = append(children[int(p.PPID)], pid)
	}
	todo, seen := []int{panePID}, map[int]bool{}
	for len(todo) > 0 {
		pid := todo[0]
		todo = todo[1:]
		if seen[pid] || len(seen) > 64 {
			continue
		}
		seen[pid] = true
		if argv := Argv(pid); len(argv) > 0 && pid != panePID && filepath.Base(argv[0]) == "claude" {
			var started *int64
			if p, in := procs[pid]; boot != 0 && in {
				s := boot + p.Start/tick
				started = &s
			}
			return &Process{PID: pid, Started: started, Local: true}
		}
		kids := append([]int{}, children[pid]...)
		sort.Ints(kids)
		todo = append(todo, kids...)
	}
	return nil
}

// pointer is Claude Code's bridge-pointer.json for a folder; nil when there is none.
func pointer(home, folder string) *Pointer {
	real, err := filepath.EvalSymlinks(folder)
	if err != nil {
		real = folder
	}
	key := FolderKey(real)
	if key == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(home, ".claude", "projects", key, "bridge-pointer.json"))
	if err != nil {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var d map[string]any
	if dec.Decode(&d) != nil {
		return nil
	}
	id, ok := d["sessionId"].(string)
	if !ok {
		return nil
	}
	p := &Pointer{SessionID: id}
	if n, ok := d["pid"].(json.Number); ok && !strings.ContainsAny(string(n), ".eE") {
		if v, err := n.Int64(); err == nil {
			p.PID = &v
		}
	}
	return p
}

// UFacts is for the account helper's rc_status, run as the person: each name's mark, its
// Claude window's last screen change, the Remote Control process and Claude Code's bridge
// pointer.
func UFacts(home string, names []string) map[string]*Facts {
	out := map[string]*Facts{}
	anyOn := false
	for _, n := range names {
		st, err := os.Stat(filepath.Join(home, ".config", "tinyguy", "rc", n))
		on := err == nil && st.Mode().IsRegular()
		out[n] = &Facts{On: on}
		anyOn = anyOn || on
	}
	if !anyOn {
		return out
	}
	type window struct {
		activity int64
		pane     int
	}
	windows := map[string]window{}
	if code, stdout, err := Tmux("list-windows", "-a", "-F",
		"#{session_name}\t#{window_name}\t#{window_activity}\t#{pane_pid}"); err == nil && code == 0 {
		for _, line := range strings.Split(strings.TrimRight(stdout, "\n"), "\n") {
			x := strings.Split(line, "\t")
			if len(x) == 4 && x[1] == Agent && digits(x[2]) && digits(x[3]) {
				a, _ := strconv.ParseInt(x[2], 10, 64)
				p, _ := strconv.Atoi(x[3])
				windows[x[0]] = window{a, p}
			}
		}
	}
	var procs map[int]ProcInfo
	if len(windows) > 0 {
		procs = Procs()
	}
	boot, tick := BootTime(), ClockTick
	for _, n := range names {
		w, ok := windows[TmuxSession(n)]
		if !out[n].On || !ok {
			continue
		}
		act := w.activity
		out[n].Activity = &act
		if len(procs) > 0 {
			proc := RCProcess(w.pane, procs, boot, tick)
			if proc == nil {
				if proc = ClaudeProcess(w.pane, procs, boot, tick); proc != nil {
					proc.SessionName = recordedName(home, proc.PID)
				}
			}
			if proc != nil {
				if name, ok := userNamed(home, proc.PID); ok {
					proc.SessionName = name
				}
				out[n].Process = proc
				out[n].Pointer = pointer(home, filepath.Join(home, "projects", n))
			}
		}
	}
	return out
}

func digits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
