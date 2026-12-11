package pluginapply

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

func tokenHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ------------------------------------------------------------------ the handler

// HandlerEnv is the handler's whole environment: the person's own names, a system PATH,
// and where Tiny Guy's plugin API is. Nothing from the root helper's environment except
// the test paths of the config and plugins.json, when they are set.
func HandlerEnv(pw pwd.Passwd, pid, pdir string) []string {
	env := []string{"HOME=" + pw.Dir, "USER=" + pw.Name, "LOGNAME=" + pw.Name, "LANG=C.UTF-8",
		"PATH=/usr/local/bin:/usr/bin:/bin", "XDG_RUNTIME_DIR=/run/user/" + strconv.Itoa(pw.UID),
		"TINYGUY_CORE=" + config.RepoRoot, "TINYGUY_PLUGIN=" + pid, "TINYGUY_PLUGIN_DIR=" + pdir}
	for _, k := range []string{"TINYGUY_CONFIG", "TINYGUY_PLUGINS_STATE", "TINYGUY_PLUGINS_DIR"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// UseScope: run handlers in a systemd scope: as root, on a machine systemd manages, with
// setpriv (util-linux) to take on the person's identity inside it.
func UseScope() bool {
	if os.Geteuid() != 0 {
		return false
	}
	if info, err := os.Stat("/run/systemd/system"); err != nil || !info.IsDir() {
		return false
	}
	_, e1 := exec.LookPath("systemd-run")
	_, e2 := exec.LookPath("setpriv")
	return e1 == nil && e2 == nil
}

// HandlerCommand is the handler's command line: in a transient scope (unit) in the
// person's user slice, with ScopeLimits; inside it, setpriv takes on their uid, gid and
// supplementary groups (--init-groups) and drops every capability before running the
// handler. (systemd-run --scope --uid= keeps root's supplementary groups, so it isn't used
// for that.) Without a scope (tests, not root): the program alone.
func HandlerCommand(pw pwd.Passwd, exe, unit string, scope bool) []string {
	if !scope {
		return []string{exe}
	}
	cmd := []string{"systemd-run", "--scope", "--quiet", "--unit=" + unit, fmt.Sprintf("--slice=user-%d.slice", pw.UID)}
	for _, p := range ScopeLimits {
		cmd = append(cmd, "--property="+p)
	}
	return append(cmd, "--",
		"setpriv", fmt.Sprintf("--reuid=%d", pw.UID), fmt.Sprintf("--regid=%d", pw.GID), "--init-groups", "--inh-caps=-all",
		"--bounding-set=-all", "--no-new-privs", "--", exe)
}

// CallOpts are CallHandler's limits: Timeout (0 = HandlerTimeout), Cap (0 = MaxAnswer)
// and Scope (nil = UseScope()).
type CallOpts struct {
	Timeout time.Duration
	Cap     int
	Scope   *bool
}

// umaskWrap runs a command with umask 077: Go can't set a child's umask itself, and
// setting the helper's own would change every file the helper writes meanwhile. The shell
// execs the command, so the handler (or systemd-run) keeps the shell's process.
var umaskWrap = []string{"/bin/sh", "-c", `umask 077 && exec "$@"`, "tinyguy-handler"}

// child is the started handler.
type child struct {
	pid    int
	proc   *os.Process
	reaped bool
	status syscall.WaitStatus
}

// CallHandler runs <pdir>/handle as unix, with payload as JSON on stdin: their uid, gid and
// groups; cwd /; umask 077; a new session; HandlerEnv; on a machine, in a scope of their
// user slice (UseScope). Its answer: one JSON object on stdout, at most Cap bytes, within
// Timeout; otherwise a PluginError. Afterwards, whatever is left of it is killed (its
// process group, and its scope). Its stderr is discarded (it may hold the person's data).
func CallHandler(unix, pid, pdir string, payload any, o CallOpts) (map[string]any, error) {
	if o.Timeout == 0 {
		o.Timeout = HandlerTimeout
	}
	if o.Cap == 0 {
		o.Cap = MaxAnswer
	}
	pw, err := pwd.ByName(unix)
	if err != nil {
		return nil, fmt.Errorf("getpwnam(): name not found: %s", unix)
	}
	scope := UseScope()
	if o.Scope != nil {
		scope = *o.Scope
	}
	attr := &syscall.SysProcAttr{Setsid: true}
	euid := os.Geteuid()
	if euid == 0 && !scope {
		groups := []uint32{}
		for _, g := range pwd.GroupList(unix, pw.GID) {
			groups = append(groups, uint32(g))
		}
		attr.Credential = &syscall.Credential{Uid: uint32(pw.UID), Gid: uint32(pw.GID), Groups: groups}
	} else if euid != 0 && euid != pw.UID {
		return nil, plugins.Errorf("only root can run a handler as %s", unix)
	}
	unit := "tinyguy-plugin-" + pid + "-" + tokenHex(6)
	data, err := pyjson.Dumps(payload, pyjson.Default)
	if err != nil {
		return nil, err
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		stdinR.Close()
		stdinW.Close()
		return nil, err
	}
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return nil, err
	}
	argv := append(append([]string{}, umaskWrap...), HandlerCommand(pw, filepath.Join(pdir, "handle"), unit, scope)...)
	proc, err := os.StartProcess(argv[0], argv, &os.ProcAttr{Dir: "/", Env: HandlerEnv(pw, pid, pdir),
		Files: []*os.File{stdinR, stdoutW, devnull}, Sys: attr})
	stdinR.Close()
	stdoutW.Close()
	devnull.Close()
	if err != nil {
		stdinW.Close()
		stdoutR.Close()
		return nil, err
	}
	c := &child{pid: proc.Pid, proc: proc}
	go func() { // its stdin, while its stdout is read
		stdinW.Write(data)
		stdinW.Close()
	}()
	out, why := c.readCapped(stdoutR, time.Now().Add(o.Timeout), o.Cap)
	killUnit := ""
	if scope {
		killUnit = unit
	}
	c.kill(killUnit) // before it is reaped: its pid stays its group's
	rc := c.returncode()
	if why != "" {
		return nil, plugins.Errorf("the %s plugin's handler %s", pid, why)
	}
	if rc != 0 {
		return nil, plugins.Errorf("the %s plugin's handler failed (exit %d)", pid, rc)
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.UseNumber()
	var answer any
	if dec.Decode(&answer) != nil || dec.More() {
		return nil, plugins.Errorf("the %s plugin's handler didn't answer with JSON", pid)
	}
	m, ok := answer.(map[string]any)
	if !ok {
		return nil, plugins.Errorf("the %s plugin's handler didn't answer with an object", pid)
	}
	return m, nil
}

// readCapped reads stdout until it ends: what was read, and "" or why it was cut off.
func (c *child) readCapped(r *os.File, deadline time.Time, limit int) ([]byte, string) {
	defer r.Close()
	late := fmt.Sprintf("took longer than %g seconds", HandlerTimeout.Seconds())
	r.SetReadDeadline(deadline)
	var buf []byte
	chunk := make([]byte, 65536)
	for {
		n, err := r.Read(chunk)
		buf = append(buf, chunk[:n]...)
		if len(buf) > limit {
			return buf, fmt.Sprintf("answered with more than %d KB", limit/1024)
		}
		if err == io.EOF {
			break
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return buf, late
		}
		if err != nil {
			break
		}
	}
	for !c.exited() { // stdout closed; give it until the deadline to exit
		if time.Now().After(deadline) {
			return buf, late
		}
		time.Sleep(20 * time.Millisecond)
	}
	return buf, ""
}

// kill kills the handler's process group (whatever it started and left running), and
// stops its scope (what left the group), then reaps it.
func (c *child) kill(unit string) {
	syscall.Kill(-c.pid, syscall.SIGKILL)
	if unit != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		exec.CommandContext(ctx, "systemctl", "stop", "--quiet", unit+".scope").Run()
		cancel()
	}
	if !c.reaped {
		var ws syscall.WaitStatus
		for {
			_, err := syscall.Wait4(c.pid, &ws, 0, nil)
			if err != syscall.EINTR {
				break
			}
		}
		c.reaped, c.status = true, ws
	}
	c.proc.Release()
}

// returncode is the exit status as Python's Popen.returncode: -N for a signal.
func (c *child) returncode() int {
	if c.status.Signaled() {
		return -int(c.status.Signal())
	}
	return c.status.ExitStatus()
}
