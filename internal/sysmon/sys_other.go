//go:build !linux

package sysmon

import (
	"encoding/binary"

	"golang.org/x/sys/unix"
)

// LoadAvg is os.getloadavg(): the 1, 5 and 15 minute load averages (vm.loadavg on macOS,
// for `make dashboard` on a development machine).
func LoadAvg() [3]float64 {
	var out [3]float64
	b, err := unix.SysctlRaw("vm.loadavg")
	if err != nil || len(b) < 24 {
		return out
	}
	// struct loadavg { fixpt_t ldavg[3]; long fscale; }
	scale := float64(binary.LittleEndian.Uint64(b[16:24]))
	if scale == 0 {
		return out
	}
	for i := 0; i < 3; i++ {
		out[i] = float64(binary.LittleEndian.Uint32(b[i*4:])) / scale
	}
	return out
}

// DiskUsage is shutil.disk_usage(path) (zeros when it can't be read).
func DiskUsage(path string) Usage {
	u, _ := DiskUsageOK(path)
	return u
}

// DiskUsageOK is DiskUsage, and false when the path can't be read (shutil.disk_usage's OSError).
func DiskUsageOK(path string) (Usage, bool) {
	var st unix.Statfs_t
	if unix.Statfs(path, &st) != nil {
		return Usage{}, false
	}
	bs := int64(st.Bsize)
	return Usage{Total: int64(st.Blocks) * bs, Used: (int64(st.Blocks) - int64(st.Bfree)) * bs, Free: int64(st.Bavail) * bs}, true
}
