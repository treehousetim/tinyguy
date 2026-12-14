package sysmon

// The Utilization card's CPU and memory details (/api/system/detail): the 20 busiest
// processes, the 20 largest, and memory by what it belongs to (a person, a Docker
// container, a system service). Read from /proc and the cgroup tree only when a detail
// view asks, and kept for DetailFresh, so a view open on several pages reads once.

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/pwd"
)

const (
	// DetailRows is how many rows each detail list has.
	DetailRows = 20
	// DetailFresh is how long a detail answer is reused.
	DetailFresh = 2 * time.Second
	// cpuGap is the wait between the two reads that give each process's CPU use when
	// there is no recent read to compare with.
	cpuGap = 500 * time.Millisecond
	// cpuPrevMax is how old the previous read may be and still be compared with.
	cpuPrevMax = 30 * time.Second
	// dockerNamesFresh is how long the containers' names are reused.
	dockerNamesFresh = time.Minute
	// cmdMax is the longest command line kept (characters).
	cmdMax = 1000
	// clkTck is the kernel's USER_HZ: /proc counts CPU time in 1/100 s on every Linux
	// architecture Tiny Guy runs on.
	clkTck = 100
)

// Owner is what a process belongs to, from its cgroup: a person (their login name), a
// Docker container (its name), a system service (its unit name, without ".service"), or
// "system" (anything else: the kernel, init, scopes outside these).
type Owner struct {
	Kind string `json:"kind"` // person, container, service, system
	Name string `json:"name"`
	unit string // the owner's cgroup, under systemd's place in the tree ("" = none)
	uid  int    // person: the uid of user-<uid>.slice
	id   string // container: its full id
}

// DetailProc is one process of a detail list.
type DetailProc struct {
	PID     int64   `json:"pid"`
	User    string  `json:"user"`
	CPU     float64 `json:"cpu"` // percent of one core
	RSS     int64   `json:"rss"` // bytes
	Elapsed int64   `json:"elapsed"`
	Name    string  `json:"name"`
	Cmd     string  `json:"cmd"`
	Owner   Owner   `json:"owner"`
}

// App is one owner's memory: its cgroup's memory.current where it has one ("cgroup"),
// otherwise its processes' RSS added up ("rss").
type App struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Mem    int64  `json:"mem"`
	Source string `json:"source"`
	Procs  int    `json:"procs"`
}

// ProcReader reads the detail lists. Its fields are where it reads (tests: their own).
type ProcReader struct {
	Proc     string // /proc
	CgroupFS string // /sys/fs/cgroup
	// Base is systemd's place in the cgroup tree ("/" on a machine, /docker/<id> when
	// systemd runs in a container that shares the host's tree).
	Base string
	Now  func() time.Time
	// Users is the account names by uid; DockerNames the running containers' names by
	// full id (docker ps, run only when a process is in a container whose name isn't
	// known).
	Users       func() map[int]string
	DockerNames func() map[string]string
	Sleep       func(time.Duration)

	mu       sync.Mutex
	cache    map[string]detailAnswer
	prev     map[int64]int64 // pid -> CPU ticks at prevAt
	prevAt   time.Time
	names    map[string]string
	namesAt  time.Time
	pageSize int64
}

type detailAnswer struct {
	at   time.Time
	data map[string]any
}

// NewProcReader reads this machine.
func NewProcReader() *ProcReader {
	return &ProcReader{Proc: "/proc", CgroupFS: "/sys/fs/cgroup", Base: systemdBase("/proc/1/cgroup"),
		Now: time.Now, Users: accountNames, DockerNames: dockerNames, Sleep: time.Sleep}
}

// systemdBase is the folder of init's cgroup (userSliceRoot's rule): "/" on a machine.
func systemdBase(initCgroup string) string {
	if p := CgroupPath(read(initCgroup)); p != "" {
		return filepath.Dir(p)
	}
	return "/"
}

func accountNames() map[int]string {
	out := map[int]string{}
	all, _ := pwd.All()
	for _, p := range all {
		if _, dup := out[p.UID]; !dup {
			out[p.UID] = p.Name
		}
	}
	return out
}

func dockerNames() map[string]string {
	out := map[string]string{}
	for _, line := range lines(output([]string{"docker", "ps", "--no-trunc", "--format", "{{.ID}}\t{{.Names}}"}, 5*time.Second, nil)) {
		if id, name, ok := strings.Cut(line, "\t"); ok {
			out[id] = name
		}
	}
	return out
}

// CgroupPath is a process's cgroup from /proc/<pid>/cgroup: the unified (v2) line's path;
// on a v1-only machine, systemd's own hierarchy, else the memory controller's, else the
// first line's.
func CgroupPath(content string) string {
	var named, memory, first string
	for _, line := range lines(content) {
		f := strings.SplitN(line, ":", 3)
		if len(f) != 3 {
			continue
		}
		if f[0] == "0" && f[1] == "" {
			return f[2]
		}
		if first == "" {
			first = f[2]
		}
		for _, c := range strings.Split(f[1], ",") {
			switch c {
			case "name=systemd":
				named = f[2]
			case "memory":
				memory = f[2]
			}
		}
	}
	for _, p := range []string{named, memory, first} {
		if p != "" {
			return p
		}
	}
	return ""
}

var (
	userSlice   = regexp.MustCompile(`^user-(\d+)\.slice$`)
	dockerScope = regexp.MustCompile(`^docker-([0-9a-f]{12,64})\.scope$`)
	containerID = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ClassifyCgroup is the owner of a process in cgroup path (CgroupPath), with base
// (systemd's place in the tree) taken off the front. A person's slice comes first, so
// rootless Docker's containers count as their person's; then a Docker container
// (system.slice/docker-<id>.scope, or /docker/<id> with the cgroupfs driver); then a
// service (system.slice/<name>.service); anything else is "system". Names are filled in
// by the caller (a person's and a container's are a uid and an id here).
func ClassifyCgroup(path, base string) Owner {
	p := filepath.Clean("/" + path)
	if b := filepath.Clean("/" + base); b != "/" {
		if p == b {
			p = "/"
		} else if strings.HasPrefix(p, b+"/") {
			p = p[len(b):]
		}
	}
	segs := strings.Split(strings.Trim(p, "/"), "/")
	unit := func(i int) string { return "/" + strings.Join(segs[:i+1], "/") }
	for i, s := range segs {
		if m := userSlice.FindStringSubmatch(s); m != nil {
			uid, _ := strconv.Atoi(m[1])
			return Owner{Kind: "person", Name: m[1], unit: unit(i), uid: uid}
		}
	}
	for i, s := range segs {
		if m := dockerScope.FindStringSubmatch(s); m != nil {
			return Owner{Kind: "container", Name: shortID(m[1]), unit: unit(i), id: m[1]}
		}
		if s == "docker" && i+1 < len(segs) && containerID.MatchString(segs[i+1]) {
			return Owner{Kind: "container", Name: shortID(segs[i+1]), unit: unit(i + 1), id: segs[i+1]}
		}
	}
	for i, s := range segs {
		if strings.HasSuffix(s, ".service") && i > 0 && segs[i-1] == "system.slice" {
			return Owner{Kind: "service", Name: strings.TrimSuffix(s, ".service"), unit: unit(i)}
		}
	}
	return Owner{Kind: "system", Name: "system"}
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// procStat is what one /proc/<pid>/stat says, plus the process's owner uid.
type procStat struct {
	pid     int64
	uid     int
	comm    string
	ticks   int64 // utime + stime
	start   int64 // starttime, in ticks since boot
	rssPage int64
}

// ParseStat reads /proc/<pid>/stat's text. The command name is in parentheses and may
// itself hold spaces and parentheses: the fields start after the last ')'.
func ParseStat(s string) (procStat, bool) {
	open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || end < open {
		return procStat{}, false
	}
	pid, ok := atoi(s[:open])
	f := strings.Fields(s[end+1:])
	if !ok || len(f) < 22 {
		return procStat{}, false
	}
	// f[0] is field 3 (state): field n is f[n-3].
	ut, ok1 := atoi(f[11])
	st, ok2 := atoi(f[12])
	start, ok3 := atoi(f[19])
	rss, ok4 := atoi(f[21])
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return procStat{}, false
	}
	return procStat{pid: pid, comm: s[open+1 : end], ticks: ut + st, start: start, rssPage: rss}, true
}

// readAll is every process's stat (processes that end while being read are left out).
func (r *ProcReader) readAll() []procStat {
	ents, _ := os.ReadDir(r.Proc)
	out := make([]procStat, 0, len(ents))
	for _, e := range ents {
		name := e.Name()
		if name == "" || name[0] < '0' || name[0] > '9' {
			continue
		}
		b, err := os.ReadFile(filepath.Join(r.Proc, name, "stat"))
		if err != nil {
			continue
		}
		ps, ok := ParseStat(string(b))
		if !ok {
			continue
		}
		ps.uid = -1
		if fi, err := os.Stat(filepath.Join(r.Proc, name)); err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				ps.uid = int(st.Uid)
			}
		}
		out = append(out, ps)
	}
	return out
}

// cmdline is the process's command line, its arguments joined by spaces ("" for a kernel
// thread), at most cmdMax characters.
func (r *ProcReader) cmdline(pid int64) string {
	b, _ := os.ReadFile(filepath.Join(r.Proc, strconv.FormatInt(pid, 10), "cmdline"))
	s := strings.TrimRight(strings.ReplaceAll(string(b), "\x00", " "), " ")
	s = strings.ToValidUTF8(s, "?")
	if rs := []rune(s); len(rs) > cmdMax {
		s = string(rs[:cmdMax]) + "…"
	}
	return s
}

func (r *ProcReader) owner(pid int64) Owner {
	return ClassifyCgroup(CgroupPath(read(filepath.Join(r.Proc, strconv.FormatInt(pid, 10), "cgroup"))), r.Base)
}

// name fills in a person's login name and a container's name.
func (r *ProcReader) name(o Owner, users map[int]string) Owner {
	switch o.Kind {
	case "person":
		if n := users[o.uid]; n != "" {
			o.Name = n
		}
	case "container":
		// docker ps: at most once per answer for an id not seen yet, and once a minute.
		age := r.Now().Sub(r.namesAt)
		if _, known := r.names[o.id]; !known && age >= DetailFresh || age > dockerNamesFresh {
			r.names, r.namesAt = r.DockerNames(), r.Now()
			if r.names == nil {
				r.names = map[string]string{}
			}
			if _, ok := r.names[o.id]; !ok {
				r.names[o.id] = "" // not the machine's Docker's (rootless, or gone): its short id
			}
		}
		if n := r.names[o.id]; n != "" {
			o.Name = n
		}
	}
	return o
}

// Detail is the detail view's answer: kind "cpu" (the 20 busiest processes) or "mem" (the
// 20 largest, and the 20 largest owners). An answer is reused for DetailFresh.
func (r *ProcReader) Detail(kind string) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.Now()
	if a, ok := r.cache[kind]; ok && now.Sub(a.at) < DetailFresh {
		return a.data
	}
	if r.pageSize == 0 {
		r.pageSize = int64(os.Getpagesize())
	}
	procs := r.readAll()
	at := r.Now()
	if kind == "cpu" && (r.prev == nil || at.Sub(r.prevAt) > cpuPrevMax) {
		r.remember(procs, at)
		r.Sleep(cpuGap)
		procs = r.readAll()
		at = r.Now()
	}
	cpu := map[int64]float64{}
	if r.prev != nil {
		if dt := at.Sub(r.prevAt).Seconds(); dt > 0 {
			for _, p := range procs {
				if before, ok := r.prev[p.pid]; ok && p.ticks >= before {
					cpu[p.pid] = RoundN(100*float64(p.ticks-before)/clkTck/dt, 1)
				}
			}
		}
	}
	r.remember(procs, at)
	users := r.Users()
	uptime := 0.0
	if f := strings.Fields(read(filepath.Join(r.Proc, "uptime"))); len(f) > 0 {
		uptime, _ = strconv.ParseFloat(f[0], 64)
	}
	row := func(p procStat, o Owner) DetailProc {
		user := users[p.uid]
		if user == "" && p.uid >= 0 {
			user = strconv.Itoa(p.uid)
		}
		name := p.comm
		if claudeVersionName.MatchString(name) {
			name = "claude"
		}
		el := int64(uptime - float64(p.start)/clkTck)
		return DetailProc{PID: p.pid, User: user, CPU: cpu[p.pid], RSS: p.rssPage * r.pageSize, Elapsed: max(el, 0),
			Name: name, Cmd: r.cmdline(p.pid), Owner: r.name(o, users)}
	}
	data := map[string]any{"kind": kind, "read_at": at.Unix(), "count": len(procs)}
	switch kind {
	case "cpu":
		sort.SliceStable(procs, func(i, j int) bool {
			if cpu[procs[i].pid] != cpu[procs[j].pid] {
				return cpu[procs[i].pid] > cpu[procs[j].pid]
			}
			return procs[i].ticks > procs[j].ticks
		})
		rows := []DetailProc{}
		for _, p := range procs[:min(len(procs), DetailRows)] {
			rows = append(rows, row(p, r.owner(p.pid)))
		}
		data["procs"] = rows
	case "mem":
		owners := make(map[int64]Owner, len(procs))
		for _, p := range procs {
			owners[p.pid] = r.owner(p.pid)
		}
		sort.SliceStable(procs, func(i, j int) bool { return procs[i].rssPage > procs[j].rssPage })
		rows := []DetailProc{}
		for _, p := range procs[:min(len(procs), DetailRows)] {
			rows = append(rows, row(p, owners[p.pid]))
		}
		data["procs"] = rows
		data["apps"] = r.apps(procs, owners, users)
		data["total"] = Meminfo()["MemTotal"]
	}
	if r.cache == nil {
		r.cache = map[string]detailAnswer{}
	}
	r.cache[kind] = detailAnswer{at: r.Now(), data: data}
	return data
}

func (r *ProcReader) remember(procs []procStat, at time.Time) {
	r.prev = make(map[int64]int64, len(procs))
	for _, p := range procs {
		r.prev[p.pid] = p.ticks
	}
	r.prevAt = at
}

// apps is memory by owner, largest first, at most DetailRows: each owner's cgroup's
// memory.current where it can be read, else its processes' RSS added up.
func (r *ProcReader) apps(procs []procStat, owners map[int64]Owner, users map[int]string) []App {
	type group struct {
		o     Owner
		rss   int64
		procs int
	}
	groups := map[string]*group{}
	var order []string
	for _, p := range procs {
		o := owners[p.pid]
		key := o.Kind + "\x00" + o.unit
		if o.unit == "" {
			key = o.Kind + "\x00" + o.Name
		}
		g := groups[key]
		if g == nil {
			g = &group{o: o}
			groups[key] = g
			order = append(order, key)
		}
		g.rss += p.rssPage * r.pageSize
		g.procs++
	}
	out := []App{}
	for _, k := range order {
		g := groups[k]
		o := r.name(g.o, users)
		a := App{Kind: o.Kind, Name: o.Name, Mem: g.rss, Source: "rss", Procs: g.procs}
		if o.unit != "" {
			if n, ok := atoi(read(filepath.Join(r.CgroupFS, r.Base, o.unit, "memory.current"))); ok {
				a.Mem, a.Source = n, "cgroup"
			}
		}
		out = append(out, a)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Mem > out[j].Mem })
	return out[:min(len(out), DetailRows)]
}
