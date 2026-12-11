//go:build !linux

package sites

import "golang.org/x/sys/unix"

// statfsFree is shutil.disk_usage(path).free: f_bavail * f_bsize (the BSDs have no f_frsize).
func statfsFree(path string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(uint64(st.Bavail) * uint64(st.Bsize)), nil
}
