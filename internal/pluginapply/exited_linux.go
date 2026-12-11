package pluginapply

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// exited reports whether the child has exited, without reaping it (WNOWAIT), so its pid
// can't be reused before kill() sends its group SIGKILL.
func (c *child) exited() bool {
	var info unix.Siginfo
	err := unix.Waitid(unix.P_PID, c.pid, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil)
	if err == syscall.ECHILD {
		return true
	}
	return err == nil && info.Signo != 0
}
