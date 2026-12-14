package diskscan

import (
	"os"
	"runtime"
	"strconv"

	"golang.org/x/sys/unix"
)

// ioprio_set's arguments: this thread (IOPRIO_WHO_PROCESS with 0), the idle class.
const (
	ioprioWhoProcess = 1
	ioprioClassIdle  = 3
	ioprioClassShift = 13
)

// lowerPriority puts every thread of this process at nice 19 and in the idle I/O class
// (Linux sets both per thread; a thread started later takes its creator's), and keeps the
// calling goroutine, which runs the scan, on its thread. The thread ends with the process.
func lowerPriority() {
	runtime.LockOSThread()
	tids := []int{0} // 0: the calling thread
	if ents, err := os.ReadDir("/proc/self/task"); err == nil {
		for _, e := range ents {
			if n, err := strconv.Atoi(e.Name()); err == nil {
				tids = append(tids, n)
			}
		}
	}
	for _, tid := range tids {
		_ = unix.Setpriority(unix.PRIO_PROCESS, tid, 19)
		_, _, _ = unix.Syscall(unix.SYS_IOPRIO_SET, ioprioWhoProcess, uintptr(tid), ioprioClassIdle<<ioprioClassShift)
	}
}

// maxRSSKB is ru_maxrss in KB (Linux reports KB).
func maxRSSKB(ru unix.Rusage) int64 { return ru.Maxrss }
