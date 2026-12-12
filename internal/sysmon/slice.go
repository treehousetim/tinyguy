package sysmon

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// CgroupUserSlice is user.slice in the cgroup tree: each person's processes share
// user-<uid>.slice in it. Its files are readable by every account.
var CgroupUserSlice = userSliceRoot("/sys/fs/cgroup", "/proc/1/cgroup")

// userSliceRoot is user.slice under systemd's own place in the cgroup tree: the tree's
// root on a machine, a folder under it when systemd runs in a container
// ("0::/docker/<id>/init.scope" in /proc/1/cgroup).
func userSliceRoot(fsRoot, initCgroup string) string {
	b, _ := os.ReadFile(initCgroup)
	for _, line := range lines(string(b)) {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			return filepath.Join(fsRoot, filepath.Dir(filepath.Clean("/"+p)), "user.slice")
		}
	}
	return filepath.Join(fsRoot, "user.slice")
}

func sliceFile(root string, uid int, name string) string {
	return filepath.Join(root, fmt.Sprintf("user-%d.slice", uid), name)
}

// SliceMemory is the memory uid's slice under root (CgroupUserSlice) uses now, in bytes
// (memory.current); false when it can't be read (no slice).
func SliceMemory(root string, uid int) (int64, bool) {
	b, err := os.ReadFile(sliceFile(root, uid, "memory.current"))
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return n, err == nil
}

// SliceCPU is the CPU time uid's slice under root has used since it started, in
// microseconds (usage_usec in cpu.stat); false when it can't be read.
func SliceCPU(root string, uid int) (int64, bool) {
	for _, line := range lines(read(sliceFile(root, uid, "cpu.stat"))) {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "usage_usec" {
			n, err := strconv.ParseInt(f[1], 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}
