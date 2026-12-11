package sshkeys

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/pystr"
)

// RealSshd is the machine's sshd.
type RealSshd struct{}

// run runs a command with a timeout: its exit code, stdout and stderr. A program that isn't
// there and a timeout are errors worded as the Python's (FileNotFoundError,
// subprocess.TimeoutExpired).
func run(timeout time.Duration, name string, args ...string) (int, string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		q := make([]string, 0, len(args)+1)
		for _, a := range append([]string{name}, args...) {
			q = append(q, pystr.Repr(a))
		}
		return -1, "", "", fmt.Errorf("Command '[%s]' timed out after %d seconds", strings.Join(q, ", "), int(timeout.Seconds()))
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), out.String(), errb.String(), nil
		}
		if errors.Is(err, exec.ErrNotFound) {
			return -1, "", "", fmt.Errorf("[Errno 2] No such file or directory: %s", pystr.Repr(name))
		}
		return -1, "", "", err
	}
	return 0, out.String(), errb.String(), nil
}

// said is (stderr or stdout).strip()[-500:].
func said(stdout, stderr string) string {
	s := stderr
	if s == "" {
		s = stdout
	}
	return pystr.Tail(pystr.Strip(s), 500)
}

// Test is "" when sshd -t accepts the settings; else what it said.
func (RealSshd) Test() (string, error) {
	code, stdout, stderr, err := run(30*time.Second, "sshd", "-t")
	if err != nil {
		return "", err
	}
	if code == 0 {
		return "", nil
	}
	if s := said(stdout, stderr); s != "" {
		return s, nil
	}
	return fmt.Sprintf("sshd -t exited %d", code), nil
}

// Effective is sshd -T -C user=<user>, parsed.
func (RealSshd) Effective(user string) (map[string][]string, error) {
	code, stdout, stderr, err := run(30*time.Second, "sshd", "-T", "-C", "user="+user)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		if s := said(stdout, stderr); s != "" {
			return nil, errors.New(s)
		}
		return nil, fmt.Errorf("sshd -T exited %d", code)
	}
	return ParseEffective(stdout), nil
}

// Reload reloads sshd (or restarts it).
func (RealSshd) Reload() error {
	_, _, _, err := run(60*time.Second, "systemctl", "reload-or-restart", "ssh")
	return err
}

func readFile(p string) (string, error) {
	b, err := os.ReadFile(p)
	return string(b), err
}
