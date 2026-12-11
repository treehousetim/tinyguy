// Package person runs work as a person: a command (AsUser, the Python's as_user) or one of
// the registered person-side functions (RunAs / Call, the Python's run_as and its u_*
// functions).
//
// Root never opens, reads, writes, lists or links anything inside a person's home: a
// person can replace any path there with a symlink (to /etc/sudoers.d, /etc/shadow,
// another person's token) between a check and its use. Every such operation is a
// registered function run by RunAs in a new process with that person's uid, gid and
// groups, so the kernel applies their permissions to every path it touches.
//
// Go can't send a function to another process, so a person-side function is registered
// under a name ("<python module>.<function>", e.g. "provision.u_kinds") in an init
// function, and RunAs starts this same binary again as the person with the hidden command
// `tinyguy __person <name>`: the arguments go in as a JSON array on stdin, the answer
// comes back as one JSON object on the child's original stdout.
//
// AsUser and RunAs are variables: tests replace them (Inline runs a registered function in
// the test's own process, through JSON, as the Python tests' inline_run_as does).
package person

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/pwd"
)

// Result is a finished command (Python's CompletedProcess).
type Result struct {
	Args   []string
	Code   int // the exit status; -1 when it was killed by a signal
	Stdout string
	Stderr string
	// Truncated: its stdout or stderr was larger than MaxOutput and only the first
	// MaxOutput bytes were kept (Stderr ends with a line saying so).
	Truncated bool
}

// OK is Code == 0.
func (r Result) OK() bool { return r.Code == 0 }

// Opts are as_user's keyword arguments.
type Opts struct {
	Stdin    *string           // nil: no input (an empty stdin)
	Timeout  time.Duration     // 0: 120 s
	ExtraEnv map[string]string // added to (and over) the person's environment
}

// TimeoutError is subprocess.TimeoutExpired: the command ran longer than its timeout and
// was killed.
type TimeoutError struct {
	Args    []string
	Timeout time.Duration
}

func (e *TimeoutError) Error() string {
	return fmt.Sprintf("Command '%s' timed out after %g seconds", strings.Join(e.Args, " "), e.Timeout.Seconds())
}

// IsTimeout reports whether err is a TimeoutError.
func IsTimeout(err error) bool {
	var t *TimeoutError
	return errors.As(err, &t)
}

// UserPath is PATH for commands the helper runs as a person: the system's folders first,
// their ~/.local/bin (where Claude Code installs) last, so a program of theirs never
// stands in for gh, git, curl or doppler.
func UserPath(home string) string {
	return "/usr/local/bin:/usr/bin:/bin:" + home + "/.local/bin"
}

var safeWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// Quote is shlex.quote: a word the shell reads back as exactly s.
func Quote(s string) string {
	if s == "" {
		return "''"
	}
	if safeWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// AsUser runs a command as that person (see asUser). Tests replace it.
var AsUser = asUser

// asUser runs a command as that person: their uid, groups and home. Directly (the
// process's credentials), not through runuser/su: their PAM session modules (pam_keyinit)
// refuse to run inside this service.
//
// The shell is `bash --noprofile --norc`: their .bash_profile and .bashrc don't run, so a
// token passed on stdin or in ExtraEnv reaches only the command named here. What remains
// theirs: ~/.local/bin is on PATH (last), and the commands read their own config files
// (~/.gitconfig, ~/.config/gh). Both run as them, with data that is theirs (their own
// token, their own copy), never data only root may read.
func asUser(unix string, args []string, o Opts) (Result, error) {
	pw, err := pwd.ByName(unix)
	if err != nil {
		return Result{}, fmt.Errorf("no account %s: %w", unix, err)
	}
	if o.Timeout == 0 {
		o.Timeout = 120 * time.Second
	}
	envMap := map[string]string{
		"HOME": pw.Dir, "USER": unix, "LOGNAME": unix, "SHELL": pw.Shell, "PATH": UserPath(pw.Dir), "LANG": "C.UTF-8",
		// their own systemd (systemctl --user), for Remote Control per copy
		"XDG_RUNTIME_DIR":          fmt.Sprintf("/run/user/%d", pw.UID),
		"DBUS_SESSION_BUS_ADDRESS": fmt.Sprintf("unix:path=/run/user/%d/bus", pw.UID),
		"DOCKER_HOST":              fmt.Sprintf("unix:///run/user/%d/docker.sock", pw.UID),
	}
	if envMap["SHELL"] == "" {
		envMap["SHELL"] = "/bin/bash"
	}
	for k, v := range o.ExtraEnv {
		envMap[k] = v
	}
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = Quote(a)
	}
	ctx, cancel := context.WithTimeout(context.Background(), o.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "--noprofile", "--norc", "-c", strings.Join(quoted, " "))
	cmd.Dir = pw.Dir
	cmd.Env = envList(envMap)
	cmd.WaitDelay = 5 * time.Second
	attr, err := credentials(unix, pw, pwd.Supplementary(unix))
	if err != nil {
		return Result{}, err
	}
	cmd.SysProcAttr = attr
	if o.Stdin != nil {
		cmd.Stdin = strings.NewReader(*o.Stdin)
	}
	killGroup(cmd)
	stdout, stderr := &capped{max: MaxOutput}, &capped{max: MaxOutput}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return Result{}, &TimeoutError{args, o.Timeout}
	}
	res := Result{Args: args, Stdout: stdout.String(), Stderr: stderr.String(), Truncated: stdout.cut || stderr.cut}
	// The note goes last in stderr, where the callers' error messages look.
	for _, x := range []struct {
		what string
		cut  bool
	}{{"output", stdout.cut}, {"error output", stderr.cut}} {
		if x.cut {
			if res.Stderr = strings.TrimRight(res.Stderr, "\n"); res.Stderr != "" {
				res.Stderr += "\n"
			}
			res.Stderr += fmt.Sprintf("(its %s was larger than %d MB; only the first %d MB were kept)\n", x.what, mb(MaxOutput), mb(MaxOutput))
		}
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		res.Code = exit.ExitCode()
	default:
		return Result{}, err
	}
	return res, nil
}

func envList(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}

// credentials are the child's uid, gid and groups. As root: setgroups(groups),
// setgid(gid), setuid(uid), in that order (Go's exec sets them so, and for root setgid and
// setuid set the real, effective and saved IDs, so no root ID remains). As the person
// themselves (tests): nothing to change. As anyone else: refused.
func credentials(unix string, pw pwd.Passwd, groups []int) (*syscall.SysProcAttr, error) {
	switch os.Geteuid() {
	case 0:
		gs := make([]uint32, len(groups))
		for i, g := range groups {
			gs[i] = uint32(g)
		}
		return &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(pw.UID), Gid: uint32(pw.GID), Groups: gs}}, nil
	case pw.UID:
		return &syscall.SysProcAttr{}, nil
	default:
		return nil, &Error{Msg: "only root can run as " + unix}
	}
}
