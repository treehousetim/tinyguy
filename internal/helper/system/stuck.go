package system

// An account stuck at its slow-down point. Past MemoryHigh the kernel only slows a
// person's processes. When one program keeps asking for memory and their swap is full, use
// stays between MemoryHigh and MemoryMax: the kernel stops nothing, and every process of
// theirs, the terminal and the dashboard's own calls included, waits for memory without
// end. The helper looks at each person's slice every stuckEvery; when nearly all of their
// waiting has been for memory for stuckFor, it stops the program that holds the most and
// records it for the dashboard (package memstop) and the audit log.

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/memstop"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/sysmon"
)

const (
	stuckEvery = 15 * time.Second
	// stuckFor is how long an account is stuck before a program is stopped.
	stuckFor = 2 * time.Minute
	// stuckStalled is the share of the last minute (percent) in which everything the
	// account had to run was waiting for memory.
	stuckStalled = 80
	// stopGrace is how long a program has to end by itself (SIGTERM) before it is ended
	// (SIGKILL).
	stopGrace = 10 * time.Second
)

func init() {
	helper.OnStart(func(h *helper.Helper) {
		if h.DryRun {
			return
		}
		go newStuckWatch().run(h)
	})
}

// stuckWatch looks for stuck accounts. Its fields are the machine's (tests: their own).
type stuckWatch struct {
	procs func(uid int) []sysmon.SliceProc
	stop  func(p sysmon.SliceProc) error
	now   func() time.Time
	since map[int]time.Time // uid -> stuck since
}

func newStuckWatch() *stuckWatch {
	r := sysmon.NewProcReader()
	return &stuckWatch{procs: r.SliceProcs, now: time.Now, since: map[int]time.Time{},
		stop: func(p sysmon.SliceProc) error { return stopProcess(r, p) }}
}

func (w *stuckWatch) run(h *helper.Helper) {
	for {
		time.Sleep(stuckEvery)
		if _, err := helper.Recovered(func() (any, error) { return nil, w.look(h) }); err != nil {
			slog.Error("accounts stuck at their memory limit: " + err.Error())
		}
	}
}

// look is one look at every limited person's slice.
func (w *stuckWatch) look(h *helper.Helper) error {
	c, err := h.Config()
	if err != nil {
		return err
	}
	people, err := limitedPeople(h, c)
	if err != nil {
		return err
	}
	for _, p := range people {
		high, stuck := isStuck(p.uid)
		if !stuck {
			delete(w.since, p.uid)
			continue
		}
		since, seen := w.since[p.uid]
		if !seen {
			w.since[p.uid] = w.now()
			continue
		}
		if w.now().Sub(since) < stuckFor {
			continue
		}
		w.since[p.uid] = w.now() // still stuck after stuckFor more: the next largest
		w.relieve(c, p, high)
	}
	return nil
}

// isStuck is whether uid's slice is at its slow-down point (high) with nearly everything in
// it waiting for memory.
func isStuck(uid int) (high int64, stuck bool) {
	high, ok := sysmon.SliceMemoryHigh(CgroupUserSlice, uid)
	if !ok || high <= 0 {
		return 0, false
	}
	use, ok := sysmon.SliceMemory(CgroupUserSlice, uid)
	if !ok || use < high/100*95 {
		return high, false
	}
	stalled, ok := sysmon.SliceStalled(CgroupUserSlice, uid)
	return high, ok && stalled >= stuckStalled
}

// relieve stops the largest program of p's that may be stopped, and records it. One that
// holds less than a tenth of the slow-down point would free too little to help: nothing is
// stopped, and the record says so.
func (w *stuckWatch) relieve(c *config.Config, p limitedPerson, high int64) {
	rec := memstop.Record{At: w.now().Unix()}
	if big, ok := largest(w.procs(p.uid)); ok && big.Mem >= high/10 {
		stopped := memstop.Record{At: rec.At, Program: programName(big), Size: big.Mem, Folder: projectFolder(p.unix, big.Cwd)}
		// The agent's note is written first: the agent reads it as soon as its command ends.
		writeNote(p, stopped)
		if err := w.stop(big); err != nil {
			slog.Error(fmt.Sprintf("stopping %s (%d) of %s: %s", big.Comm, big.PID, p.unix, err))
		} else {
			rec = stopped
		}
	}
	if rec.Program == "" {
		writeNote(p, rec)
	}
	if rec.Program != "" {
		audit.Log("memory_stopped", fmt.Sprintf("%s program=%q folder=%q size=%s", p.login, rec.Program, rec.Folder,
			config.FormatBytes(rec.Size)), "tinyguy")
	} else {
		audit.Log("memory_stuck", p.login+" nothing stopped", "tinyguy")
	}
	if err := writeStopped(c, p.uid, rec); err != nil {
		slog.Error("recording what was stopped for " + p.unix + ": " + err.Error())
	}
}

// writeNote writes the note for the person's coding agents (package agentnote).
func writeNote(p limitedPerson, rec memstop.Record) {
	if err := memstop.WriteNote(p.uid, rec); err != nil {
		slog.Error("the note for " + p.unix + "'s agents: " + err.Error())
	}
}

// keepRunning are the programs never stopped, beside the coding agents: shells, terminals,
// the person's own services, Docker's (its containers' programs may be stopped) and databases.
var keepRunning = map[string]bool{"sh": true, "bash": true, "dash": true, "zsh": true, "fish": true, "login": true,
	"su": true, "sudo": true, "tmux": true, "screen": true, "ttyd": true, "tinyguy": true, "systemd": true,
	"(sd-pam)": true, "dbus-daemon": true, "dbus-broker": true, "sshd": true, "sshd-session": true, "dockerd": true,
	"containerd": true, "containerd-shim": true, "rootlesskit": true, "slirp4netns": true, "docker-proxy": true,
	"runc": true,
	// a database server: every copy's site may use it
	"mysqld": true, "mariadbd": true, "postgres": true, "mongod": true}

// mayStop is whether p is a program that may be stopped.
func mayStop(p sysmon.SliceProc) bool {
	if p.UID == 0 || sysmon.IsClaude(p.Comm) {
		return false
	}
	// tmux's processes are "tmux: server" and "tmux: client"; the kernel's names are cut at
	// 15 characters ("containerd-shim"); a login shell's is "-bash".
	names := []string{strings.SplitN(p.Comm, ":", 2)[0]}
	for _, a := range p.Args[:min(len(p.Args), 2)] {
		names = append(names, strings.TrimPrefix(filepath.Base(a), "-"))
	}
	for i, n := range names {
		if i < 2 && keepRunning[n] {
			return false
		}
		for _, a := range agents.Agents { // one written in Node is node's first argument
			if strings.TrimSuffix(n, ".js") == a.Command[0] {
				return false
			}
		}
	}
	return true
}

// largest is the process that holds the most memory of those that may be stopped.
func largest(procs []sysmon.SliceProc) (sysmon.SliceProc, bool) {
	var best sysmon.SliceProc
	for _, p := range procs {
		if p.Mem > best.Mem && mayStop(p) {
			best = p
		}
	}
	return best, best.Mem > 0
}

// programName is what p is called: its program's file name, or the kernel's name for it when
// it wrote its own title over its command line. Its arguments are left out: they can hold
// passwords.
func programName(p sysmon.SliceProc) string {
	if len(p.Args) > 0 && !strings.ContainsAny(p.Args[0], " \t\n") {
		return strings.TrimPrefix(filepath.Base(p.Args[0]), "-")
	}
	return p.Comm
}

// projectFolder is the folder of unix's ~/projects that cwd is in ("" when it isn't in one).
func projectFolder(unix, cwd string) string {
	p, err := pwd.ByName(unix)
	if err != nil {
		return ""
	}
	rest, ok := strings.CutPrefix(cwd, filepath.Join(p.Dir, "projects")+"/")
	if !ok {
		return ""
	}
	return strings.SplitN(rest, "/", 2)[0]
}

// writeStopped writes uid's record, in a folder only root and the dashboard's account can
// open.
func writeStopped(c *config.Config, uid int, rec memstop.Record) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(memstop.Dir, 0o750); err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		p, err := pwd.ByName(c.AdminAccount)
		if err != nil {
			return err
		}
		if err := os.Chown(memstop.Dir, 0, p.GID); err != nil {
			return err
		}
	}
	return helper.WriteRootFile(memstop.Path(uid), string(b)+"\n", 0o644)
}

// stopProcess ends p: SIGTERM, then SIGKILL when it is still there after stopGrace. The
// process is held by a handle (pidfd) taken before its start time is compared, so a later
// process with the same number is never signaled.
func stopProcess(r *sysmon.ProcReader, p sysmon.SliceProc) error {
	same := func() bool { start, ok := r.Started(p.PID); return ok && start == p.Start }
	proc, err := os.FindProcess(int(p.PID))
	if err != nil {
		return err
	}
	defer proc.Release()
	if !same() {
		return fmt.Errorf("it ended by itself")
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	for end := time.Now().Add(stopGrace); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
		if !same() {
			return nil
		}
	}
	if err := proc.Signal(syscall.SIGKILL); err != nil && same() {
		return err
	}
	return nil
}
