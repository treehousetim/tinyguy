//go:build !linux

package pluginapply

import "syscall"

// exited reports whether the child has exited. Linux (the target) asks without reaping it
// (exited_linux.go); elsewhere (macOS, development only) there is no waitid in
// golang.org/x/sys, so the child is reaped here and its status kept for reap().
func (c *child) exited() bool {
	if c.reaped {
		return true
	}
	var ws syscall.WaitStatus
	pid, err := syscall.Wait4(c.pid, &ws, syscall.WNOHANG, nil)
	if err == syscall.ECHILD {
		c.reaped = true
		return true
	}
	if pid == c.pid {
		c.reaped, c.status = true, ws
		return true
	}
	return false
}
