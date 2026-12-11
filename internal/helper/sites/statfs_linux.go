package sites

import "golang.org/x/sys/unix"

// statfsFree is shutil.disk_usage(path).free: f_bavail * f_frsize (the fragment size, which
// is what free blocks are counted in; f_bsize is only the preferred transfer size).
func statfsFree(path string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * st.Frsize, nil
}
