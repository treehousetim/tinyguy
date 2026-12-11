package serve

// The runner's plumbing: commands it runs (a variable, so tests run none), what it says,
// and how it stops with a message (Python's SystemExit).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Cmd is one command the runner runs (subprocess.run's arguments).
type Cmd struct {
	Args    []string
	Dir     string            // "": the current folder
	Env     map[string]string // nil: this process's environment (env=None)
	Capture bool              // capture_output: else the output is the runner's own
	Timeout time.Duration     // 0: none
}

// Result is a finished command: its exit status (a negative signal number when a signal
// ended it, as Python's returncode) and, captured, its output.
type Result struct {
	Code           int
	Stdout, Stderr []byte
}

// errTimeout is subprocess.TimeoutExpired.
type errTimeout struct{ cmd []string }

func (e *errTimeout) Error() string {
	return fmt.Sprintf("Command '%s' timed out", strings.Join(e.cmd, " "))
}

// Run runs a command (subprocess.run). The error is the Python's OSError (it couldn't
// start) or TimeoutExpired; an exit status isn't an error. Tests replace it.
var Run = runCmd

// Stdout and Stderr are where the runner's own output goes (tinyguy serve's).
var (
	Stdout io.Writer = os.Stdout
	Stderr io.Writer = os.Stderr
)

func envList(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func runCmd(c Cmd) (Result, error) {
	ctx := context.Background()
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	prog := c.Args[0]
	if c.Env != nil && !strings.Contains(prog, "/") {
		// as subprocess with env=: the program is looked up on that environment's PATH
		if p := lookPath(prog, c.Env["PATH"]); p != "" {
			prog = p
		}
	}
	cmd := exec.CommandContext(ctx, prog, c.Args[1:]...)
	cmd.Args[0] = c.Args[0]
	cmd.Dir = c.Dir
	if c.Env != nil {
		cmd.Env = envList(c.Env)
	}
	var out, errb bytes.Buffer
	if c.Capture {
		cmd.Stdout, cmd.Stderr = &out, &errb
	} else {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, Stdout, Stderr
	}
	err := cmd.Run()
	res := Result{Stdout: out.Bytes(), Stderr: errb.Bytes()}
	if ctx.Err() == context.DeadlineExceeded {
		return res, &errTimeout{c.Args}
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.Code = exitCode(ee.ProcessState)
		return res, nil
	}
	if err != nil {
		return res, err
	}
	return res, nil
}

func exitCode(ps *os.ProcessState) int {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return -int(ws.Signal())
	}
	return ps.ExitCode()
}

// lookPath finds a program on a PATH value ("" when it isn't there).
func lookPath(prog, path string) string {
	for _, d := range filepath.SplitList(path) {
		if d == "" {
			d = "."
		}
		p := filepath.Join(d, prog)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// which is shutil.which (this process's PATH). Tests replace it.
var which = func(prog string) string {
	p, err := exec.LookPath(prog)
	if err != nil {
		return ""
	}
	return p
}

// Exec makes this process the given program (os.chdir, then os.execvpe), as the runner
// does once the copy is up: its logs, or its dev server. Returns only on failure. Tests
// replace it.
var Exec = func(dir, prog string, argv []string, env map[string]string) error {
	if err := os.Chdir(dir); err != nil {
		return err
	}
	path := prog
	if !strings.Contains(prog, "/") {
		if path = lookPath(prog, env["PATH"]); path == "" {
			return fmt.Errorf("[Errno 2] No such file or directory: %s", prog)
		}
	}
	return syscall.Exec(path, argv, envList(env))
}

// Home is Path.home(): the account's home folder. Tests replace it.
var Home = func() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	if u, err := user.Current(); err == nil {
		return u.HomeDir
	}
	return "/"
}

// now and sleep are the clock (tests replace sleep).
var (
	now   = time.Now
	sleep = time.Sleep
)

func unixNow() float64 { return float64(now().UnixNano()) / 1e9 }

func me() string {
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return ""
}

// exitError is Python's SystemExit(message): the command stops, saying why (exit 1).
type exitError struct{ msg string }

func (e *exitError) Error() string { return e.msg }

func exitf(format string, a ...any) error { return &exitError{fmt.Sprintf(format, a...)} }

// calledError is subprocess.CalledProcessError (check=True).
type calledError struct {
	cmd  []string
	code int
}

func (e *calledError) Error() string {
	return fmt.Sprintf("Command '%s' returned non-zero exit status %d.", strings.Join(e.cmd, " "), e.code)
}

func say(format string, a ...any) {
	fmt.Fprintf(Stdout, "tinyguy: "+format+"\n", a...)
}

// bash runs `bash -lc <command>` in dir with env, its output the runner's.
func bash(command, dir string, env map[string]string) (int, error) {
	res, err := Run(Cmd{Args: []string{"bash", "-lc", command}, Dir: dir, Env: env})
	return res.Code, err
}

// bashCheck is bash with check=True.
func bashCheck(command, dir string, env map[string]string) error {
	rc, err := bash(command, dir, env)
	if err != nil {
		return err
	}
	if rc != 0 {
		return &calledError{[]string{"bash", "-lc", command}, rc}
	}
	return nil
}

// resolve is Path.resolve() (not strict): links resolved as far as the path exists.
func resolve(p string) string {
	p, _ = filepath.Abs(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	dir, base := filepath.Split(p)
	if dir == p || dir == "" || dir == "/" {
		return p
	}
	return filepath.Join(resolve(filepath.Clean(dir)), base)
}
