package sysmon

import (
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// LoadAvg is os.getloadavg(): the 1, 5 and 15 minute load averages.
func LoadAvg() [3]float64 {
	var out [3]float64
	f := strings.Fields(read("/proc/loadavg"))
	for i := 0; i < 3 && i < len(f); i++ {
		out[i], _ = strconv.ParseFloat(f[i], 64)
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
	bs := int64(st.Frsize)
	return Usage{Total: int64(st.Blocks) * bs, Used: (int64(st.Blocks) - int64(st.Bfree)) * bs, Free: int64(st.Bavail) * bs}, true
}
