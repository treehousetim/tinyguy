//go:build !linux

package diskscan

import "golang.org/x/sys/unix"

// lowerPriority: only Linux machines run scans for the dashboard.
func lowerPriority() {}

// maxRSSKB is ru_maxrss in KB (macOS reports bytes).
func maxRSSKB(ru unix.Rusage) int64 { return ru.Maxrss / 1024 }
