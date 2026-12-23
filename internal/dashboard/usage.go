package dashboard

import (
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/memstop"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/sysmon"
)

// A person's CPU and memory use, for the line in the page's header (/api/state's "usage").
// Each person's processes share one systemd slice, user-<uid>.slice; its cgroup files
// (memory.current, cpu.stat) are readable by every account, so the dashboard reads them
// itself. Memory is shown against the person's slow-down point ([limits] memory_high).
// CPU is the slice's CPU time between two reads, as a share of one core: the dashboard
// keeps each person's previous read, so the first answer after a start has no CPU figure.
// "stopped" is the program the account helper stopped because their account was stuck at
// that point (package memstop), for a day.

const (
	// cpuMinGap is the shortest time between two reads a CPU figure is worked out from; a
	// read sooner than that answers the previous figure.
	cpuMinGap = 2 * time.Second
	// cpuMaxGap is the longest: an older read is replaced, and that answer has no figure.
	cpuMaxGap = 2 * time.Minute
)

type cpuRead struct {
	usec int64     // usage_usec
	at   time.Time // when it was read
	pct  float64   // the figure from the read before it to this one
	secs float64   // over this many seconds (0: no figure)
}

// Usage reads people's slices and keeps each one's previous CPU read.
type Usage struct {
	Root string           // user.slice in the cgroup tree (tests: a folder)
	Now  func() time.Time // the clock
	RAM  func() int64     // the machine's memory in bytes (MemTotal)
	Pwd  func(string) (pwd.Passwd, error)

	mu   sync.Mutex
	last map[int]cpuRead
}

// NewUsage reads the machine's own cgroup tree.
func NewUsage() *Usage {
	return &Usage{Root: sysmon.CgroupUserSlice, Now: time.Now,
		RAM: func() int64 { return sysmon.Meminfo()["MemTotal"] }, Pwd: pwd.ByName}
}

// CPUShare is the CPU time used between two reads of usage_usec, taken gap apart, as a
// percentage of one core (above 100 when more than one core was busy).
func CPUShare(prevUsec, usec int64, gap time.Duration) float64 {
	if gap <= 0 || usec < prevUsec {
		return 0
	}
	return float64(usec-prevUsec) / float64(gap.Microseconds()) * 100
}

// cpu records uid's read usec and answers the figure (percentage, over secs seconds);
// secs 0 when there is none yet.
func (u *Usage) cpu(uid int, usec int64) (float64, float64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.Now()
	if u.last == nil {
		u.last = map[int]cpuRead{}
	}
	for id, r := range u.last {
		if now.Sub(r.at) > cpuMaxGap {
			delete(u.last, id)
		}
	}
	prev, ok := u.last[uid]
	gap := now.Sub(prev.at)
	switch {
	case !ok || usec < prev.usec: // the first read, or the slice started again
		u.last[uid] = cpuRead{usec: usec, at: now}
		return 0, 0
	case gap < cpuMinGap:
		return prev.pct, prev.secs
	}
	r := cpuRead{usec, now, CPUShare(prev.usec, usec, gap), gap.Seconds()}
	u.last[uid] = r
	return r.pct, r.secs
}

// MemoryWarn is whether use has reached 80% of the slow-down point high.
func MemoryWarn(use, high int64) bool { return high > 0 && use*5 >= high*4 }

// sizeUnit is the unit n is shown in (1024s, as the page's sizes) and its divisor.
func sizeUnit(n int64) (string, float64) {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	i, d := 0, 1.0
	for float64(n)/d >= 1024 && i < len(units)-1 {
		d *= 1024
		i++
	}
	return units[i], d
}

// sizeNumber is n/d with one decimal below 10, whole above (as the page's sizes).
func sizeNumber(n int64, d float64) string {
	v := float64(n) / d
	if v < 10 && d > 1 {
		return strconv.FormatFloat(math.Round(v*10)/10, 'f', 1, 64)
	}
	return strconv.FormatFloat(math.Round(v), 'f', 0, 64)
}

// FormatSize is n with its unit ("2.1 GB").
func FormatSize(n int64) string {
	unit, d := sizeUnit(n)
	return sizeNumber(n, d) + " " + unit
}

// FormatMemoryOf is use of limit: "2.1 of 8.3 GB", "512 MB of 8.3 GB"; use alone when
// there is no limit.
func FormatMemoryOf(use, limit int64) string {
	if limit <= 0 {
		return FormatSize(use)
	}
	uu, ud := sizeUnit(use)
	lu, ld := sizeUnit(limit)
	if uu == lu {
		return sizeNumber(use, ud) + " of " + sizeNumber(limit, ld) + " " + lu
	}
	return FormatSize(use) + " of " + FormatSize(limit)
}

// Person is the header's line for the person with account unix, or nil when there is
// nothing to show (no account, an account the limits don't apply to, or no slice).
func (u *Usage) Person(c *config.Config, unix string) *pyjson.Ordered {
	if unix == "" || unix == "root" || unix == c.AdminAccount || !config.NameRE.MatchString(unix) {
		return nil
	}
	p, err := u.Pwd(unix)
	if err != nil || p.UID < 1000 {
		return nil
	}
	use, ok := sysmon.SliceMemory(u.Root, p.UID)
	if !ok {
		return nil
	}
	var limits config.LimitBytes
	if ram := u.RAM(); ram > 0 {
		limits = c.Limits.Bytes(ram).Clamped()
	}
	var pct, secs float64
	if usec, ok := sysmon.SliceCPU(u.Root, p.UID); ok {
		pct, secs = u.cpu(p.UID, usec)
	}
	o := usageLine(use, limits, pct, secs)
	if rec, ok := memstop.Read(p.UID, u.Now()); ok {
		size := ""
		if rec.Program != "" {
			size = FormatSize(rec.Size)
		}
		o.Set("stopped", pyjson.NewOrdered("at", rec.At, "program", rec.Program, "folder", rec.Folder, "size", size))
	}
	return o
}

// usageLine is the header's figures and words.
func usageLine(use int64, limits config.LimitBytes, pct, secs float64) *pyjson.Ordered {
	o := pyjson.NewOrdered()
	if secs > 0 {
		n := int64(math.Round(secs))
		o.Set("cpu_pct", math.Round(pct)).Set("cpu", fmt.Sprintf("%d%%", int64(math.Round(pct)))).
			Set("cpu_title", fmt.Sprintf("Your processes' share of one CPU core over the last %d seconds "+
				"(above 100%% when they use more than one core)", n))
	} else {
		o.Set("cpu_pct", nil).Set("cpu", "…").
			Set("cpu_title", "Your processes' share of one CPU core, shown from the next update")
	}
	title := "The memory your processes use together"
	if limits.MemoryHigh > 0 {
		title = fmt.Sprintf("The memory your processes use together, of your slow-down point (%s). Past it your work "+
			"slows down; past the hard limit (%s) your processes can be stopped.",
			FormatSize(limits.MemoryHigh), FormatSize(limits.MemoryMax))
	}
	return o.Set("memory_current", use).Set("memory_high", limits.MemoryHigh).Set("memory_max", limits.MemoryMax).
		Set("memory", FormatMemoryOf(use, limits.MemoryHigh)).Set("memory_title", title).
		Set("memory_warn", MemoryWarn(use, limits.MemoryHigh))
}
