package person

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
)

// The most the helper (root) keeps of what a person's process writes, and of a file it
// reads as them: a runaway or hostile child can't fill the helper's memory.
const (
	// MaxOutput is the bytes of a child's stdout, and of its stderr, that are kept; the rest
	// is read and dropped. It is larger than MaxRead, so a file of MaxRead bytes still
	// fits in u_read_text's JSON answer.
	MaxOutput = 16 * 1024 * 1024
	// MaxRead is the largest file u_read_text and u_read_json read.
	MaxRead = 8 * 1024 * 1024
)

// capped keeps the first max bytes written to it and drops the rest. Writes always
// succeed, so the child is never stopped by a broken pipe.
type capped struct {
	buf bytes.Buffer
	max int
	cut bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room < len(p) {
		c.cut = true
		if room > 0 {
			c.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return c.buf.Write(p)
}

func (c *capped) String() string { return c.buf.String() }

// mb is n bytes in whole megabytes, for messages.
func mb(n int64) int64 { return n / (1024 * 1024) }

// readLimited is the whole file at path, or an error when it is larger than max bytes.
func readLimited(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, tooLarge{path, max}
	}
	return b, nil
}

type tooLarge struct {
	path string
	max  int64
}

func (e tooLarge) Error() string    { return fmt.Sprintf("%s is larger than %d MB", e.path, mb(e.max)) }
func (e tooLarge) TypeName() string { return "FileTooLarge" }

// killGroup makes cmd start in a process group of its own and, when its context ends
// (the timeout), kills the whole group: the programs it started stop with it, rather than
// running on as the person after the helper has gone on.
func killGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
