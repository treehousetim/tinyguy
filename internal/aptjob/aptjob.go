// Package aptjob installs the machine's Debian package updates (every apt source: Debian's,
// Docker's, Tailscale's, NodeSource's, GitHub's), in the background, as root.
//
// An admin's Install updates (the dashboard's machine monitor, Settings → Machine) asks the
// root helper (op updates_install, internal/helper/system), which checks the request and
// starts this job as its own transient systemd unit (tinyguy-apt-upgrade), so it finishes
// when the helper, the dashboard or Tailscale restarts meanwhile (a Docker or Tailscale
// package restarts its service). The job runs
//
//	apt-get update
//	apt-get -y -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold upgrade
//
// with DEBIAN_FRONTEND=noninteractive and NEEDRESTART_MODE=a, for 30 minutes at most.
// Debian's unattended-upgrades installs the security updates by itself; this job installs
// all of them.
//
// Its state is /var/lib/tinyguy/apt-upgrade.json (root's, mode 644): running, started,
// finished, actor, error, and the last 8000 characters of its output. The helper's
// updates_status reads it, with /run/reboot-required and /run/reboot-required.pkgs.
//
//	tinyguy aptjob run [--actor LOGIN] | status
package aptjob

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/upgrade"
)

// State is the job's state file.
var State = func() string {
	if v := os.Getenv("TINYGUY_APT_JOB_STATE"); v != "" {
		return v
	}
	return "/var/lib/tinyguy/apt-upgrade.json"
}()

const (
	// Unit is the job's transient systemd unit.
	Unit = "tinyguy-apt-upgrade"
	// OutputTail is how many characters of output the state file keeps.
	OutputTail = 8000
	// Timeout is how long the job may take; apt-get is stopped after it.
	Timeout = 30 * time.Minute
)

// Commands are what the job runs, in order.
var Commands = [][]string{
	{"dpkg", "--configure", "-a"}, // finishes packages a run cut off before left half-installed
	{"apt-get", "update"},
	{"apt-get", "-y", "-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold", "upgrade"},
}

// Env is added to the commands' environment.
var Env = []string{"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=a", "LC_ALL=C"}

// ------------------------------------------------------------------ the state file

// ReadState is the state file ({} when it can't be read). path "" = State.
func ReadState(path string) helper.Dict {
	if path == "" {
		path = State
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return helper.Dict{}
	}
	return helper.DecodeDict(b)
}

// WriteState writes the state file (mode 644, replaced in one step). path "" = State.
func WriteState(d any, path string) error {
	if path == "" {
		path = State
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := pyjson.Dumps(d, pyjson.Options{Indent: 1, ASCII: true})
	if err != nil {
		return err
	}
	tmp := strings.TrimSuffix(path, filepath.Ext(path)) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// UnitActive says whether the job's unit is active (tests replace it).
var UnitActive = func() bool {
	return exec.Command("systemctl", "is-active", "--quiet", Unit+".service").Run() == nil
}

// Running says whether the job runs: its state says so and its unit is active. active nil
// is UnitActive.
func Running(path string, active func() bool) bool {
	if active == nil {
		active = UnitActive
	}
	return pystr.Truthy(ReadState(path)["running"]) && active()
}

// ------------------------------------------------------------------ starting it

// CmdResult is a finished command.
type CmdResult struct {
	Code   int
	Stderr string
}

// Runner runs a short command (systemd-run) with a timeout (tests replace it).
var Runner = func(args []string, timeout time.Duration) (CmdResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return CmdResult{ee.ExitCode(), errb.String()}, nil
	}
	if err != nil {
		return CmdResult{}, err
	}
	return CmdResult{0, errb.String()}, nil
}

// Now is the clock (tests replace it).
var Now = time.Now

// StartCommand is the systemd-run command that starts the job as its own unit.
func StartCommand(actor string) []string {
	return []string{"systemd-run", "--quiet", "--collect", "--unit=" + Unit,
		fmt.Sprintf("--property=RuntimeMaxSec=%d", int((Timeout + 5*time.Minute).Seconds())),
		filepath.Join(config.RepoRoot, "bin", "tinyguy"), "aptjob", "run", "--actor", actor}
}

// Start starts the job as its own transient unit. It returns "" when it started, or why it
// didn't. state "" = State.
func Start(actor, state string) string {
	_ = WriteState(pyjson.NewOrdered("running", true, "actor", actor, "started", Now().Unix(), "finished", 0,
		"error", "", "output", ""), state)
	r, err := Runner(StartCommand(actor), 30*time.Second)
	if err != nil {
		r = CmdResult{Code: 1, Stderr: err.Error()}
	}
	if r.Code == 0 {
		return ""
	}
	why := "?"
	if lines := pystr.SplitLines(pystr.Strip(r.Stderr), false); len(lines) > 0 {
		why = lines[len(lines)-1]
	}
	why = pystr.Head(why, 200)
	_ = WriteState(pyjson.NewOrdered("running", false, "actor", actor, "started", 0, "finished", Now().Unix(),
		"error", "couldn't start: "+why, "output", ""), state)
	return why
}

// ------------------------------------------------------------------ the job

// Exec runs one command until it ends or ctx is done, each line of its output (standard
// output and error together) given to line. It returns the exit status (tests replace it).
var Exec = func(ctx context.Context, args, env []string, line func(string)) (int, error) {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = append(os.Environ(), env...)
	w := &lineWriter{line: line}
	cmd.Stdout, cmd.Stderr = w, w
	err := cmd.Run()
	w.flush()
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

// lineWriter hands each complete line to line.
type lineWriter struct {
	mu   sync.Mutex
	buf  []byte
	line func(string)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexAny(w.buf, "\r\n")
		if i < 0 {
			break
		}
		if s := strings.TrimRight(string(w.buf[:i]), " "); s != "" {
			w.line(s)
		}
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if s := strings.TrimSpace(string(w.buf)); s != "" {
		w.line(s)
	}
	w.buf = nil
}

// Job is the job's state as Run writes it.
type Job struct {
	Running  bool
	Actor    string
	Started  int64
	Finished int64
	Error    string
	Output   string
}

// MarshalJSON writes the state in its order.
func (j *Job) MarshalJSON() ([]byte, error) {
	return pyjson.NewOrdered("running", j.Running, "actor", j.Actor, "started", j.Started, "finished", j.Finished,
		"error", j.Error, "output", j.Output).MarshalJSON()
}

// Run is the job (as root): each command in Commands, stopping at the first that fails,
// all of them within timeout (0 = Timeout). state "" = State.
func Run(actor, state string, timeout time.Duration) *Job {
	if timeout == 0 {
		timeout = Timeout
	}
	st := &Job{Running: true, Actor: actor, Started: Now().Unix()}
	_ = WriteState(st, state)
	var mu sync.Mutex
	var lines []string
	say := func(text string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, upgrade.StripANSI(text))
		if len(lines) > 2000 {
			lines = lines[len(lines)-1000:]
		}
		st.Output = pystr.Tail(strings.Join(lines, "\n"), OutputTail)
		_ = WriteState(st, state)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for _, args := range Commands {
		say("$ " + strings.Join(args, " "))
		code, err := Exec(ctx, args, Env, say)
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			st.Error = fmt.Sprintf("%s ran longer than %d minutes and was stopped", args[0], int(timeout.Minutes()))
		case err != nil:
			st.Error = fmt.Sprintf("%s didn't run: %s", args[0], pystr.Head(err.Error(), 200))
		case code != 0:
			st.Error = fmt.Sprintf("%s ended with exit status %d; the output says why", strings.Join(args[:min(len(args), 2)], " "), code)
		}
		if st.Error != "" {
			break
		}
	}
	mu.Lock()
	st.Running, st.Finished = false, Now().Unix()
	st.Output = pystr.Tail(strings.Join(lines, "\n"), OutputTail)
	_ = WriteState(st, state)
	mu.Unlock()
	return st
}

// ------------------------------------------------------------------ what it means

// RebootRequired is whether Debian asks for a restart (/run/reboot-required exists) and
// the packages that asked (/run/reboot-required.pkgs: one per line, each once, in order).
func RebootRequired(requiredPath, pkgsPath string) (bool, []string) {
	pkgs := []string{}
	if _, err := os.Stat(requiredPath); err != nil {
		return false, pkgs
	}
	b, _ := os.ReadFile(pkgsPath)
	seen := map[string]bool{}
	for _, p := range pystr.Split(string(b)) {
		if !seen[p] {
			seen[p] = true
			pkgs = append(pkgs, p)
		}
	}
	return true, pkgs
}

// Note kinds: what installing a package restarts.
const (
	NoteDocker    = "docker"
	NoteTailscale = "tailscale"
	NoteKernel    = "kernel"
)

// NoteText is each note's text.
var NoteText = map[string]string{
	NoteDocker:    "The system Docker restarts, so sites are unavailable for a few seconds (people's own Docker keeps running).",
	NoteTailscale: "The tailnet reconnects for a few seconds; this page reconnects by itself.",
	NoteKernel:    "The kernel takes effect after a restart.",
}

// noteOf is the note a package's name calls for ("" for none).
func noteOf(name string) string {
	switch {
	case strings.HasPrefix(name, "docker") || name == "containerd.io" || name == "containerd":
		return NoteDocker
	case name == "tailscale":
		return NoteTailscale
	case strings.HasPrefix(name, "linux-image"):
		return NoteKernel
	}
	return ""
}

// Note is one note: its kind, its text and the packages it is about.
type Note struct {
	Kind     string   `json:"kind"`
	Text     string   `json:"text"`
	Packages []string `json:"packages"`
}

// Notes are the notes for installing these packages: Docker, then Tailscale, then a kernel,
// each once, with its packages sorted.
func Notes(names []string) []Note {
	by := map[string][]string{}
	for _, n := range names {
		if k := noteOf(n); k != "" {
			by[k] = append(by[k], n)
		}
	}
	out := []Note{}
	for _, k := range []string{NoteDocker, NoteTailscale, NoteKernel} {
		if p := by[k]; len(p) > 0 {
			sort.Strings(p)
			out = append(out, Note{k, NoteText[k], p})
		}
	}
	return out
}

// ------------------------------------------------------------------ the command

func init() {
	cli.Register(cli.Command{Name: "aptjob", Help: "install the machine's package updates (run [--actor LOGIN] | status)", Run: Main})
}

// Geteuid is os.Geteuid (tests replace it).
var Geteuid = os.Geteuid

// Main is `tinyguy aptjob run [--actor LOGIN] | status`.
func Main(args []string, stdout, stderr io.Writer) int {
	const prog = "tinyguy-aptjob"
	fs := cli.NewFlags("aptjob", stderr)
	actor := fs.String("actor", "", "who asked")
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintf(stderr, "usage: %s [--actor LOGIN] {run,status}\n", prog)
		return 2
	}
	if !cli.Choice(stderr, prog, "what", pos[0], "run", "status") {
		return 2
	}
	if pos[0] == "status" {
		b, _ := pyjson.Dumps(ReadState(""), pyjson.Options{Indent: 1, ASCII: true})
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	if Geteuid() != 0 {
		fmt.Fprintln(stderr, "aptjob run is for root (the root helper starts it)")
		return 2
	}
	st := Run(*actor, "", 0)
	if st.Error != "" {
		fmt.Fprintln(stderr, st.Error)
		return 1
	}
	return 0
}
