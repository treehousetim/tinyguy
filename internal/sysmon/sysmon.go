package sysmon

// System sampler for the dashboard's visualizer.
//
// A background goroutine reads /proc and /sys every Interval and keeps History samples, so
// the panel has five minutes of history the moment it opens. The sources that run a
// program (top processes: ps; Docker containers: docker stats) refresh on their own
// cadence only while a stream is open (stream.go) or someone has asked for the panel within
// WatchFor; the first answer after a quiet spell reads them before it is given. Linux only
// (elsewhere the readers find nothing); standard library only.

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/usbdrive"
)

const (
	Interval    = 2 * time.Second
	History     = 150 // 150 x 2 s = 5 minutes
	ProcsEvery  = 4 * time.Second
	DockerEvery = 10 * time.Second
	// WatchFor is how long after the panel's last answer the top processes and the
	// containers keep refreshing (InfoEvery: the host facts are kept as long).
	WatchFor = InfoEvery
)

// SkipIfaces are interfaces not worth charting: virtual Docker veths and loopback.
var SkipIfaces = []string{"lo", "veth", "br-", "docker"}

// histKeys is the history's series, in the order the answer lists them.
var histKeys = []string{"t", "cpu", "cores", "mem", "rx", "tx", "read", "write", "temp", "ssd", "load"}

func read(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func hasAnyPrefix(s string, ps []string) bool {
	for _, p := range ps {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// lines is str.splitlines() for the files read here (only "\n" ends a line in them).
func lines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// atoi is int(s) for a decimal number (surrounding white space allowed); ok false otherwise.
func atoi(s string) (int64, bool) {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return n, err == nil
}

// RoundN is Python's round(x, n): the nearest value with n decimals, ties to even on the
// exact binary value.
func RoundN(x float64, n int) float64 {
	f, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', n, 64), 64)
	return f
}

// round is Python's round(x): the nearest integer, ties to even.
func round(x float64) int64 { return int64(math.RoundToEven(x)) }

// CPUTime is (busy, total) jiffies.
type CPUTime struct{ Busy, Total int64 }

// CPUTimes is (busy, total) jiffies: index 0 = all CPUs, then one per core.
func CPUTimes() []CPUTime {
	var out []CPUTime
	for _, line := range lines(read("/proc/stat")) {
		if !strings.HasPrefix(line, "cpu") {
			break
		}
		var f []int64
		for _, x := range strings.Fields(line)[1:] {
			n, _ := atoi(x)
			f = append(f, n)
		}
		if len(f) < 4 {
			continue
		}
		idle := f[3] // idle + iowait
		if len(f) > 4 {
			idle += f[4]
		}
		var total int64
		for i := 0; i < len(f) && i < 8; i++ {
			total += f[i]
		}
		out = append(out, CPUTime{total - idle, total})
	}
	return out
}

// IfaceBytes is (rx, tx) bytes of one interface.
type IfaceBytes struct {
	Name   string
	RX, TX int64
}

// NetBytes is each charted interface's bytes, in /proc/net/dev's order.
func NetBytes() []IfaceBytes {
	var res []IfaceBytes
	ls := lines(read("/proc/net/dev"))
	if len(ls) < 2 {
		return nil
	}
	for _, line := range ls[2:] {
		name, rest, _ := strings.Cut(line, ":")
		name = strings.TrimSpace(name)
		if name == "" || hasAnyPrefix(name, SkipIfaces) {
			continue
		}
		// Skip interfaces that are down (an unplugged Ethernet port).
		if strings.TrimSpace(read("/sys/class/net/"+name+"/operstate")) == "down" {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		rx, ok1 := atoi(f[0])
		tx, ok2 := atoi(f[8])
		if ok1 && ok2 {
			res = append(res, IfaceBytes{name, rx, tx})
		}
	}
	return res
}

// DiskBytes is the bytes read and written on whole disks (not partitions).
func DiskBytes() (int64, int64) {
	var rd, wr int64
	for _, line := range lines(read("/proc/diskstats")) {
		f := strings.Fields(line)
		if len(f) < 10 {
			continue
		}
		name := f[2]
		if hasAnyPrefix(name, []string{"loop", "ram", "dm-", "zram"}) || !exists("/sys/block/"+name) {
			continue
		}
		r, _ := atoi(f[5])
		w, _ := atoi(f[9])
		rd += r * 512
		wr += w * 512
	}
	return rd, wr
}

// Meminfo is /proc/meminfo in bytes.
func Meminfo() map[string]int64 {
	m := map[string]int64{}
	for _, line := range lines(read("/proc/meminfo")) {
		k, v, _ := strings.Cut(line, ":")
		if parts := strings.Fields(v); len(parts) > 0 {
			if n, ok := atoi(parts[0]); ok {
				m[k] = n * 1024
			}
		}
	}
	return m
}

// Temp is one sensor.
type Temp struct {
	Chip string   `json:"chip"`
	Name string   `json:"name"`
	C    float64  `json:"c"`
	Crit *float64 `json:"crit"`
}

// Temperatures is the named sensors from hwmon (coretemp, nvme, acpitz...), in °C.
func Temperatures() []Temp {
	out := []Temp{}
	hw, _ := globSorted("/sys/class/hwmon/hwmon*")
	for _, h := range hw {
		chip := strings.TrimSpace(read(h + "/name"))
		inputs, _ := globSorted(h + "/temp*_input")
		for _, inp := range inputs {
			raw, err := os.ReadFile(inp)
			if err != nil {
				continue
			}
			n, ok := atoi(string(raw))
			if !ok {
				continue
			}
			c := float64(n) / 1000
			label := strings.TrimSpace(read(strings.Replace(inp, "_input", "_label", 1)))
			crit := strings.TrimSpace(read(strings.Replace(inp, "_input", "_crit", 1)))
			name := map[string]string{"coretemp": "CPU", "nvme": "SSD", "acpitz": "Board"}[chip]
			if name == "" {
				name = chip
			}
			if label != "" {
				name = strings.TrimSpace(name + " " + label)
			}
			t := Temp{Chip: chip, Name: name, C: RoundN(c, 1)}
			if isDigits(crit) {
				cn, _ := atoi(crit)
				v := float64(round(float64(cn) / 1000))
				t.Crit = &v
			}
			out = append(out, t)
		}
	}
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Proc is one process of the top list.
type Proc struct {
	PID  int64   `json:"pid"`
	User string  `json:"user"`
	CPU  float64 `json:"cpu"`
	Mem  float64 `json:"mem"`
	RSS  int64   `json:"rss"`
	Name string  `json:"name"`
}

var claudeVersionName = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// output runs a command and gives its standard output whatever its exit status ("" when
// it can't start or runs past timeout).
func output(args []string, timeout time.Duration, env []string) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	if env != nil {
		cmd.Env = env
	}
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return ""
	}
	if err != nil {
		if _, exited := err.(*exec.ExitError); !exited {
			return ""
		}
	}
	return string(out)
}

// TopProcesses is the n busiest processes.
func TopProcesses(n int) []Proc {
	out := output([]string{"ps", "-eo", "pid=,user:20=,pcpu=,pmem=,rss=,comm=", "--sort=-pcpu"}, 3*time.Second, nil)
	rows := []Proc{}
	for _, line := range lines(out) {
		f := splitN(line, 6)
		if len(f) < 6 || f[5] == "ps" {
			continue
		}
		name := f[5]
		// Claude Code's binary is named after its version (e.g. 2.1.332).
		if claudeVersionName.MatchString(name) {
			name = "claude"
		}
		pid, ok1 := atoi(f[0])
		cpu, err2 := strconv.ParseFloat(f[2], 64)
		mem, err3 := strconv.ParseFloat(f[3], 64)
		rss, ok4 := atoi(f[4])
		if !ok1 || err2 != nil || err3 != nil || !ok4 {
			continue
		}
		rows = append(rows, Proc{pid, f[1], cpu, mem, rss * 1024, name})
		if len(rows) >= n {
			break
		}
	}
	return rows
}

// splitN is str.split(None, n-1): at most n fields, the last one the rest of the line.
func splitN(s string, n int) []string {
	var out []string
	s = strings.TrimLeft(s, " \t\r\n\f\v")
	for len(out) < n-1 && s != "" {
		i := strings.IndexAny(s, " \t\r\n\f\v")
		if i < 0 {
			break
		}
		out = append(out, s[:i])
		s = strings.TrimLeft(s[i:], " \t\r\n\f\v")
	}
	if s != "" {
		out = append(out, strings.TrimRight(s, " \t\r\n\f\v"))
	}
	return out
}

// Size is a Docker size ("1.5GiB", "26.3MiB", "512B") in bytes; 0 when it isn't one.
func Size(s string) int64 {
	s = strings.TrimSpace(s)
	units := []struct {
		u string
		n float64
	}{{"KiB", 1024}, {"MiB", 1 << 20}, {"GiB", 1 << 30}, {"kB", 1000}, {"MB", 1e6}, {"GB", 1e9}, {"B", 1}}
	for _, x := range units { // longest unit first
		if strings.HasSuffix(s, x.u) {
			f, err := strconv.ParseFloat(strings.TrimSpace(s[:len(s)-len(x.u)]), 64)
			if err != nil {
				return 0
			}
			return int64(f * x.n)
		}
	}
	return 0
}

// Container is one container's use.
type Container struct {
	Name   string  `json:"name"`
	CPU    float64 `json:"cpu"`
	Mem    int64   `json:"mem"`
	MemPct float64 `json:"mem_pct"`
}

var dockerRandomName = regexp.MustCompile(`^[a-z]+_[a-z]+$`)

func pct(s string) float64 {
	s = strings.TrimRight(s, "%")
	if s == "" {
		return 0
	}
	f, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f
}

// Containers is the running containers' CPU and memory, busiest first.
func Containers() []Container {
	if _, err := exec.LookPath("docker"); err != nil {
		return []Container{}
	}
	out := output([]string{"docker", "stats", "--no-stream", "--format", "{{json .}}"}, 8*time.Second, nil)
	return ContainerRows(out, func() string {
		return output([]string{"docker", "ps", "--format", "{{.Names}}\t{{.Image}}"}, 5*time.Second, nil)
	})
}

// ContainerRows is docker stats' lines as rows, busiest first. Containers started with
// `docker run` get random names; their image is shown too, from ps (docker ps' names and
// images), which is asked only when there is such a name.
func ContainerRows(stats string, ps func() string) []Container {
	var ds []map[string]any
	random := false
	for _, line := range lines(stats) {
		var d map[string]any
		if json.Unmarshal([]byte(line), &d) != nil {
			continue
		}
		ds = append(ds, d)
		if name, _ := d["Name"].(string); dockerRandomName.MatchString(name) {
			random = true
		}
	}
	images := map[string]string{}
	if random {
		for _, line := range lines(ps()) {
			if k, v, ok := strings.Cut(line, "\t"); ok {
				images[k] = v
			}
		}
	}
	rows := []Container{}
	for _, d := range ds {
		str := func(k, def string) string {
			if s, ok := d[k].(string); ok {
				return s
			}
			return def
		}
		used, _, _ := strings.Cut(str("MemUsage", ""), "/")
		name := str("Name", "")
		if image := images[name]; image != "" && dockerRandomName.MatchString(name) { // Docker's random adjective_name
			name += " (" + image + ")"
		}
		rows = append(rows, Container{Name: name, CPU: pct(str("CPUPerc", "0%")), Mem: Size(used), MemPct: pct(str("MemPerc", "0%"))})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].CPU != rows[j].CPU {
			return rows[i].CPU > rows[j].CPU
		}
		return rows[i].Mem > rows[j].Mem
	})
	return rows
}

// ------------------------------------------------------------------ the sampler

// Sampler keeps the history; Start runs it in the background.
type Sampler struct {
	// Top, Docker and Facts read the top processes, the containers and the host facts;
	// Now is the clock (tests replace them).
	Top    func(n int) []Proc
	Docker func() []Container
	Facts  func() *pyjson.Ordered
	Now    func() time.Time
	// Procs reads the Utilization card's CPU and memory details (ProcDetail).
	Procs *ProcReader

	mu        sync.Mutex
	hist      map[string][]any
	ifaces    *pyjson.Ordered
	procs     []Proc
	docker    []Container
	temps     []Temp
	procsAt   time.Time // when procs was read
	dockerAt  time.Time // when docker was read
	watchedAt time.Time // the panel's last answer
	seq       uint64    // samples taken (the stream's tick number)
	streams   int       // open streams (Subscribe): each counts as watching

	procsMu, dockerMu sync.Mutex // one ps, one docker stats at a time

	subsMu sync.Mutex // the stream's subscribers; held while a tick is sent
	subs   map[*subscriber]struct{}
}

// NewSampler is a sampler with no history yet.
func NewSampler() *Sampler {
	s := &Sampler{Top: TopProcesses, Docker: Containers, Facts: HostFacts, Now: time.Now, Procs: NewProcReader(),
		hist: map[string][]any{}, ifaces: pyjson.NewOrdered(), procs: []Proc{}, docker: []Container{}, temps: []Temp{},
		subs: map[*subscriber]struct{}{}}
	for _, k := range histKeys {
		s.hist[k] = []any{}
	}
	return s
}

// watchedLocked is whether a stream is open or the panel was answered within WatchFor of
// now (lock held).
func (s *Sampler) watchedLocked(now time.Time) bool {
	return s.streams > 0 || !s.watchedAt.IsZero() && now.Sub(s.watchedAt) <= WatchFor
}

// details is one tick's top processes and containers, each on its cadence, while the
// panel is watched.
func (s *Sampler) details() {
	s.mu.Lock()
	watched := s.watchedLocked(s.Now())
	s.mu.Unlock()
	if watched {
		s.refreshProcs(ProcsEvery)
		s.refreshDocker(DockerEvery)
	}
}

// refreshProcs reads the top processes, unless they were read within every of now.
func (s *Sampler) refreshProcs(every time.Duration) {
	s.procsMu.Lock()
	defer s.procsMu.Unlock()
	s.mu.Lock()
	fresh := !s.procsAt.IsZero() && s.Now().Sub(s.procsAt) < every
	s.mu.Unlock()
	if fresh {
		return
	}
	p := s.Top(8)
	s.mu.Lock()
	s.procs, s.procsAt = p, s.Now()
	s.mu.Unlock()
}

// refreshDocker reads the containers, unless they were read within every of now.
func (s *Sampler) refreshDocker(every time.Duration) {
	s.dockerMu.Lock()
	defer s.dockerMu.Unlock()
	s.mu.Lock()
	fresh := !s.dockerAt.IsZero() && s.Now().Sub(s.dockerAt) < every
	s.mu.Unlock()
	if fresh {
		return
	}
	d := s.Docker()
	s.mu.Lock()
	s.docker, s.dockerAt = d, s.Now()
	s.mu.Unlock()
}

// Start samples every Interval, in its own goroutine, for as long as the program runs.
func (s *Sampler) Start() { go s.run() }

func (s *Sampler) push(k string, v any) {
	h := append(s.hist[k], v)
	if len(h) > History {
		h = h[len(h)-History:]
	}
	s.hist[k] = h
}

func (s *Sampler) run() {
	prevCPU, prevNet := CPUTimes(), NetBytes()
	prevRd, prevWr := DiskBytes()
	prevT := time.Now()
	for {
		time.Sleep(Interval)
		func() {
			defer func() { // never let the sampler die; the next tick retries
				if recover() != nil {
					time.Sleep(Interval)
				}
			}()
			now := time.Now()
			dt := math.Max(now.Sub(prevT).Seconds(), 0.001)
			cpu, netb := CPUTimes(), NetBytes()
			rd, wr := DiskBytes()
			var pcts []float64
			for i := 0; i < len(cpu) && i < len(prevCPU); i++ {
				b1, t1, b0, t0 := cpu[i].Busy, cpu[i].Total, prevCPU[i].Busy, prevCPU[i].Total
				if t1 > t0 {
					pcts = append(pcts, RoundN(100*float64(b1-b0)/float64(t1-t0), 1))
				} else {
					pcts = append(pcts, 0)
				}
			}
			prev := map[string]IfaceBytes{}
			for _, x := range prevNet {
				prev[x.Name] = x
			}
			type rate struct {
				name   string
				rx, tx float64
			}
			var rates []rate
			var rxAll, txAll float64
			for _, x := range netb {
				p, ok := prev[x.Name]
				if !ok {
					continue
				}
				r := rate{x.Name, math.Max(float64(x.RX-p.RX), 0) / dt, math.Max(float64(x.TX-p.TX), 0) / dt}
				rates = append(rates, r)
				if x.Name != "tailscale0" {
					rxAll += r.rx
					txAll += r.tx
				}
			}
			m := Meminfo()
			temps := Temperatures()
			var cpuTemp, ssdTemp any
			for _, t := range temps {
				if t.Chip == "coretemp" && (cpuTemp == nil || t.C > cpuTemp.(float64)) {
					cpuTemp = t.C
				}
				if t.Chip == "nvme" && (ssdTemp == nil || t.C > ssdTemp.(float64)) {
					ssdTemp = t.C
				}
			}
			load := LoadAvg()
			s.mu.Lock()
			s.seq++
			s.push("t", time.Now().Unix())
			if len(pcts) > 0 {
				s.push("cpu", pcts[0])
				s.push("cores", append([]float64{}, pcts[1:]...))
			} else {
				s.push("cpu", 0)
				s.push("cores", []float64{})
			}
			s.push("mem", m["MemTotal"]-m["MemAvailable"])
			s.push("rx", round(rxAll))
			s.push("tx", round(txAll))
			s.push("read", round(math.Max(float64(rd-prevRd), 0)/dt))
			s.push("write", round(math.Max(float64(wr-prevWr), 0)/dt))
			s.push("temp", cpuTemp)
			s.push("ssd", ssdTemp)
			s.push("load", RoundN(load[0], 2))
			ifaces := pyjson.NewOrdered()
			for _, r := range rates {
				ifaces.Set(r.name, pyjson.NewOrdered("rx", round(r.rx), "tx", round(r.tx)))
			}
			s.ifaces, s.temps = ifaces, temps
			s.mu.Unlock()
			prevCPU, prevNet, prevRd, prevWr, prevT = cpu, netb, rd, wr, now
			s.details()
			s.broadcast()
		}()
	}
}

// ProcDetail is /api/system/detail's answer (ProcReader.Detail): read only when asked.
func (s *Sampler) ProcDetail(kind string) map[string]any { return s.Procs.Detail(kind) }

// Snapshot is /api/system's answer: the history, the latest details and the host's facts.
func (s *Sampler) Snapshot() any {
	data, _ := s.frame(s.watch(), true)
	return data
}

// watch marks the panel watched now and returns the host facts. After a quiet spell the
// top processes and the containers are old: they are read again, alongside the facts,
// before it returns.
func (s *Sampler) watch() *pyjson.Ordered {
	s.mu.Lock()
	now := s.Now()
	quiet := !s.watchedLocked(now)
	s.watchedAt = now
	s.mu.Unlock()
	var wg sync.WaitGroup
	if quiet {
		wg.Add(2)
		go func() { defer wg.Done(); s.refreshProcs(ProcsEvery) }()
		go func() { defer wg.Done(); s.refreshDocker(DockerEvery) }()
	}
	info := s.Facts()
	wg.Wait()
	return info
}

// frame is the answer with the whole history (full), or with only the newest sample under
// "sample" (the stream's tick); info nil leaves the host facts out. seq is the number of
// the newest sample in it.
func (s *Sampler) frame(info *pyjson.Ordered, full bool) (data *pyjson.Ordered, seq uint64) {
	m := Meminfo()
	du := DiskUsage("/")
	load := LoadAvg()
	s.mu.Lock()
	seq = s.seq
	hist := pyjson.NewOrdered()
	for _, k := range histKeys {
		if full {
			hist.Set(k, append([]any{}, s.hist[k]...))
		} else if h := s.hist[k]; len(h) > 0 {
			hist.Set(k, h[len(h)-1])
		}
	}
	data = pyjson.NewOrdered("interval", Interval.Seconds())
	if full {
		data.Set("history", hist)
	} else {
		data.Set("sample", hist)
		data.Set("keep", History)
	}
	data.Set("ifaces", s.ifaces)
	data.Set("temps", append([]Temp{}, s.temps...))
	data.Set("procs", append([]Proc{}, s.procs...))
	data.Set("containers", append([]Container{}, s.docker...))
	s.mu.Unlock()
	total, avail := m["MemTotal"], m["MemAvailable"]
	cache := m["Cached"] + m["Buffers"] + m["SReclaimable"] - m["Shmem"]
	uptime := int64(0)
	if f := strings.Fields(read("/proc/uptime")); len(f) > 0 {
		if v, err := strconv.ParseFloat(f[0], 64); err == nil {
			uptime = int64(v)
		}
	}
	host, _ := os.Hostname()
	data.Set("hostname", host)
	data.Set("cpus", runtime.NumCPU())
	data.Set("load", []float64{RoundN(load[0], 2), RoundN(load[1], 2), RoundN(load[2], 2)})
	data.Set("uptime", uptime)
	data.Set("mem", pyjson.NewOrdered("total", total, "used", max(total-avail, 0), "cache", max(min(cache, avail), 0),
		"free", m["MemFree"], "swap_total", m["SwapTotal"], "swap_used", m["SwapTotal"]-m["SwapFree"]))
	data.Set("disk", pyjson.NewOrdered("total", du.Total, "used", du.Used, "free", du.Free))
	data.Set("disks", Disks())                 // every mounted disk, with how full it is
	data.Set("home_moving", usbdrive.Moving()) // whose home folder a restart is putting on the home drive right now
	data.Set("usb", usbdrive.PluggedIn())      // the USB drives plugged in (admins: Settings → Machine)
	data.Set("home_drive", usbdrive.Check())   // the home drive, and whose home folder isn't mounted from it
	if info != nil {
		data.Set("info", info)
	}
	return data, seq
}

// Usage is shutil.disk_usage.
type Usage struct{ Total, Used, Free int64 }
