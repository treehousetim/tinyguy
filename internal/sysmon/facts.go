package sysmon

// Host facts: slow-changing facts about the OS, kernel and hardware, refreshed every few
// minutes (the software versions and packages waiting: when their files change, or
// hourly). Everything here is readable without root.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"golang.org/x/sys/unix"
)

// InfoEvery is how long the host facts are kept.
const InfoEvery = 300 * time.Second

// Sbin is put before PATH for the commands run here (lsblk, findmnt and the like live in
// sbin folders).
const Sbin = "/usr/local/sbin:/usr/sbin:/sbin:/usr/local/bin:/usr/bin:/bin"

var (
	infoMu    sync.Mutex
	infoAt    time.Time
	infoCache *pyjson.Ordered
)

// run is a command's trimmed standard output, whatever its exit status ("" when it can't
// run or takes longer than timeout).
func run(args []string, timeout time.Duration) string {
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	env := append(os.Environ(), "PATH="+Sbin+":"+os.Getenv("PATH"))
	return strings.TrimSpace(output(args, timeout, env))
}

func kvFile(path string) map[string]string {
	out := map[string]string{}
	for _, line := range lines(read(path)) {
		k, v, _ := strings.Cut(line, "=")
		if k != "" {
			out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return out
}

func kvText(text string) map[string]string {
	out := map[string]string{}
	for _, l := range lines(text) {
		if k, v, ok := strings.Cut(l, "="); ok {
			out[k] = v
		}
	}
	return out
}

func dmi(name string) string { return strings.TrimSpace(read("/sys/class/dmi/id/" + name)) }

func globSorted(pattern string) ([]string, error) {
	m, err := filepath.Glob(pattern)
	sort.Strings(m)
	return m, err
}

// Chassis names the DMI chassis types seen on small machines.
var Chassis = map[string]string{"3": "Desktop", "4": "Low-profile desktop", "6": "Mini tower", "7": "Tower", "8": "Portable",
	"9": "Laptop", "10": "Notebook", "13": "All-in-one", "35": "Mini PC", "36": "Stick PC"}

// Taint names the kernel's taint bits, in bit order.
var Taint = []string{"proprietary module", "forced module load", "SMP unsafe", "forced unload", "machine check",
	"bad page", "user request", "kernel died", "ACPI override", "kernel warning", "staging driver",
	"firmware workaround", "out-of-tree module", "unsigned module", "soft lockup", "live patched",
	"auxiliary", "randstruct", "test module"}

// bracketed is the [selected] word of a sysfs choice file ("none [mq-deadline] kyber").
func bracketed(text string) string {
	for _, s := range strings.Fields(text) {
		if strings.HasPrefix(s, "[") {
			return strings.Trim(s, "[]")
		}
	}
	return ""
}

func optInt(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

// CPUFacts is the processor: model, frequencies, caches, instruction sets, vulnerabilities.
func CPUFacts() *pyjson.Ordered {
	lscpu := map[string]string{}
	for _, line := range lines(run([]string{"lscpu"}, 0)) {
		k, v, _ := strings.Cut(line, ":")
		lscpu[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	caches := []string{}
	idxs, _ := globSorted("/sys/devices/system/cpu/cpu0/cache/index*")
	for _, idx := range idxs {
		lvl, typ, size := strings.TrimSpace(read(idx+"/level")), strings.TrimSpace(read(idx+"/type")), strings.TrimSpace(read(idx+"/size"))
		if size != "" {
			caches = append(caches, "L"+lvl+map[string]string{"Data": "d", "Instruction": "i"}[typ]+" "+size)
		}
	}
	var sum, n int64
	anyFreq := false
	for i := 0; i < max(runtime.NumCPU(), 1); i++ {
		f, _ := atoi(read("/sys/devices/system/cpu/cpu" + strconv.Itoa(i) + "/cpufreq/scaling_cur_freq"))
		sum += f
		n++
		anyFreq = anyFreq || f != 0
	}
	flags := map[string]bool{}
	for _, f := range strings.Fields(lscpu["Flags"]) {
		flags[f] = true
	}
	isa := []string{}
	for _, f := range []string{"sse4_2", "avx", "avx2", "avx512f", "aes", "sha_ni", "fma", "bmi2", "rdrand", "vmx", "svm"} {
		if flags[f] {
			isa = append(isa, f)
		}
	}
	vulns := []*pyjson.Ordered{}
	vs, _ := globSorted("/sys/devices/system/cpu/vulnerabilities/*")
	for _, p := range vs {
		status := strings.TrimSpace(read(p))
		state := "mitigated"
		if strings.HasPrefix(status, "Not affected") {
			state = "ok"
		} else if strings.HasPrefix(status, "Vulnerable") {
			state = "bad"
		}
		vulns = append(vulns, pyjson.NewOrdered("name", strings.ReplaceAll(filepath.Base(p), "_", " "), "status", status, "state", state))
	}
	microcode := ""
	for _, l := range lines(read("/proc/cpuinfo")) {
		if strings.HasPrefix(l, "microcode") {
			if parts := strings.Split(l, ":"); len(parts) > 1 {
				microcode = strings.TrimSpace(parts[1])
			}
			break
		}
	}
	var mhzNow any
	if anyFreq {
		mhzNow = round(float64(sum) / float64(n) / 1000)
	}
	cpufreq := "/sys/devices/system/cpu/cpu0/cpufreq"
	mn, _ := atoi(read(cpufreq + "/cpuinfo_min_freq"))
	mx, _ := atoi(read(cpufreq + "/cpuinfo_max_freq"))
	get := func(k, def string) string {
		if v, ok := lscpu[k]; ok {
			return v
		}
		return def
	}
	return pyjson.NewOrdered(
		"model", get("Model name", ""),
		"vendor", get("Vendor ID", ""),
		"arch", get("Architecture", ""),
		"sockets", get("Socket(s)", ""),
		"cores", get("Core(s) per socket", ""),
		"threads_per_core", get("Thread(s) per core", ""),
		"logical", runtime.NumCPU(),
		"family_model_stepping", get("CPU family", "?")+" / "+get("Model", "?")+" / "+get("Stepping", "?"),
		"microcode", microcode,
		"mhz_now", mhzNow,
		"mhz_min", optInt(round(float64(mn)/1000)),
		"mhz_max", optInt(round(float64(mx)/1000)),
		"governor", strings.TrimSpace(read(cpufreq+"/scaling_governor")),
		"driver", strings.TrimSpace(read(cpufreq+"/scaling_driver")),
		"epp", strings.TrimSpace(read(cpufreq+"/energy_performance_preference")),
		"caches", caches,
		"virtualization", get("Virtualization", ""),
		"address_sizes", get("Address sizes", ""),
		"bogomips", get("BogoMIPS", ""),
		"isa", isa,
		"vulnerabilities", vulns,
	)
}

var mountOptions = map[string]bool{"ro": true, "rw": true, "relatime": true, "noatime": true, "discard": true}

// StorageFacts is the disks, the mounted filesystems, swap and LVM volumes.
func StorageFacts() *pyjson.Ordered {
	disks := []*pyjson.Ordered{}
	for _, line := range lines(run([]string{"lsblk", "-dno", "NAME,MODEL,SIZE,ROTA,TRAN,TYPE"}, 0)) {
		f := strings.Fields(line)
		if len(f) < 4 || f[len(f)-1] != "disk" {
			continue
		}
		name, size, rota, tran := f[0], f[len(f)-4], f[len(f)-3], f[len(f)-2]
		model := ""
		if len(f) > 5 {
			model = strings.Join(f[1:len(f)-4], " ")
		}
		kind := "SSD"
		if rota == "1" {
			kind = "HDD"
		}
		disks = append(disks, pyjson.NewOrdered("name", name, "model", model, "size", size, "tran", tran, "kind", kind,
			"scheduler", bracketed(read("/sys/block/"+name+"/queue/scheduler"))))
	}
	mounts := []*pyjson.Ordered{}
	for _, line := range lines(run([]string{"findmnt", "-rno", "TARGET,SOURCE,FSTYPE,OPTIONS", "-t", "ext4,xfs,btrfs,vfat,zfs,f2fs"}, 0)) {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		target := strings.ReplaceAll(f[0], `\x20`, " ")
		// Bind mounts (source "dev[/path]") are views of a filesystem already listed, e.g.
		// the dashboard service's own sandbox; skip them.
		if strings.Contains(f[1], "[") {
			continue
		}
		du, ok := DiskUsageOK(target)
		if !ok {
			continue
		}
		var opts []string
		for _, o := range strings.Split(f[3], ",") {
			if mountOptions[o] || strings.HasPrefix(o, "errors=") {
				opts = append(opts, o)
			}
		}
		mounts = append(mounts, pyjson.NewOrdered("target", target, "source", f[1], "fstype", f[2],
			"options", strings.Join(opts, ","), "total", du.Total, "used", du.Used, "free", du.Free))
	}
	swaps := []string{}
	if ls := lines(read("/proc/swaps")); len(ls) > 1 {
		for _, l := range ls[1:] {
			if f := strings.Fields(l); len(f) >= 2 {
				swaps = append(swaps, f[0]+" "+f[1])
			}
		}
	}
	lvmSet := map[string]bool{}
	for _, l := range lines(run([]string{"lsblk", "-rno", "NAME,TYPE"}, 0)) {
		if strings.HasSuffix(l, " lvm") {
			lvmSet[strings.Fields(l)[0]] = true
		}
	}
	lvm := []string{}
	for k := range lvmSet {
		lvm = append(lvm, k)
	}
	sort.Strings(lvm)
	return pyjson.NewOrdered("disks", disks, "mounts", mounts, "swap", swaps, "lvm", lvm)
}

func jsonList(text string) []any {
	var v []any
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber() // numbers as written (a prefix length is 24, not 24.0)
	if text == "" || dec.Decode(&v) != nil {
		return []any{}
	}
	return v
}

func dget(d map[string]any, k string) any {
	if d == nil {
		return nil
	}
	return d[k]
}

func dstr(d map[string]any, k string) string {
	s, _ := dget(d, k).(string)
	return s
}

// NetworkFacts is the interfaces, the default route, DNS servers, Wi-Fi and Tailscale.
func NetworkFacts() *pyjson.Ordered {
	ifaces := []*pyjson.Ordered{}
	for _, x := range jsonList(run([]string{"ip", "-j", "addr"}, 0)) {
		d, _ := x.(map[string]any)
		name := dstr(d, "ifname")
		if strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "lo") {
			continue
		}
		addrs := []string{}
		infos, _ := dget(d, "addr_info").([]any)
		for _, ai := range infos {
			a, _ := ai.(map[string]any)
			if dstr(a, "scope") != "link" {
				addrs = append(addrs, pystr.Str(dget(a, "local"))+"/"+pystr.Str(dget(a, "prefixlen")))
			}
		}
		ifaces = append(ifaces, pyjson.NewOrdered("name", name, "state", dstr(d, "operstate"), "mac", dstr(d, "address"),
			"mtu", dget(d, "mtu"), "addrs", addrs))
	}
	var gw map[string]any
	if routes := jsonList(run([]string{"ip", "-j", "route", "show", "default"}, 0)); len(routes) > 0 {
		gw, _ = routes[0].(map[string]any)
	}
	dns := []string{}
	for _, l := range lines(read("/etc/resolv.conf")) {
		if strings.HasPrefix(l, "nameserver") {
			if f := strings.Fields(l); len(f) > 1 {
				dns = append(dns, f[1])
			}
		}
	}
	wifi := pyjson.NewOrdered()
	if ls := lines(read("/proc/net/wireless")); len(ls) > 2 {
		for _, line := range ls[2:] {
			name, rest, _ := strings.Cut(line, ":")
			if f := strings.Fields(rest); len(f) >= 3 {
				wifi = pyjson.NewOrdered("iface", strings.TrimSpace(name), "quality", strings.TrimRight(f[1], "."),
					"signal_dbm", strings.TrimRight(f[2], "."))
			}
		}
	}
	if iface, ok := wifi.Get("iface"); ok {
		for _, line := range lines(run([]string{"iw", "dev", iface.(string), "link"}, 0)) {
			line = strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(line, "SSID:"):
				wifi.Set("ssid", strings.TrimSpace(line[5:]))
			case strings.HasPrefix(line, "tx bitrate:"):
				_, v, _ := strings.Cut(line, ":")
				b, _, _ := strings.Cut(strings.TrimSpace(v), " MBit/s")
				wifi.Set("bitrate", b+" Mbit/s")
			case strings.HasPrefix(line, "freq:"):
				_, v, _ := strings.Cut(line, ":")
				wifi.Set("freq", strings.TrimSpace(v)+" MHz")
			}
		}
	}
	ts := pyjson.NewOrdered()
	var st map[string]any
	text := run([]string{"tailscale", "status", "--json", "--peers=false"}, 0)
	if text == "" {
		text = "{}"
	}
	if json.Unmarshal([]byte(text), &st) == nil && st != nil {
		self, _ := st["Self"].(map[string]any)
		ips := dget(self, "TailscaleIPs")
		if ips == nil {
			ips = []any{}
		}
		v, _, _ := strings.Cut(dstr(st, "Version"), "-")
		ts = pyjson.NewOrdered("ips", ips, "name", strings.TrimRight(dstr(self, "DNSName"), "."), "version", v,
			"online", dget(self, "Online"), "relay", dstr(self, "Relay"))
	}
	return pyjson.NewOrdered("interfaces", ifaces, "gateway", dstr(gw, "gateway"), "gateway_dev", dstr(gw, "dev"),
		"dns", dns, "wifi", wifi, "tailscale", ts)
}

// firstLine is the first line of a command's output, picked; "" when there is none.
func firstLine(args []string, pick func(string) string) string {
	out := run(args, 0)
	if out == "" {
		return ""
	}
	l := lines(out)[0]
	if pick != nil {
		return pick(l)
	}
	return l
}

// SoftwareEvery is the longest the software facts are kept; they are read again sooner
// when one of SoftwareFiles (dpkg's database, apt's package lists, Claude Code's binary)
// changes.
const SoftwareEvery = time.Hour

// SoftwareFiles are the files whose change means the software facts changed: dpkg's
// status (a package installed, upgraded or removed), apt's lists folder (apt update), and
// Claude Code's binary in the dashboard account's home (it updates itself). A variable:
// tests replace it.
var SoftwareFiles = func() []string {
	home, _ := os.UserHomeDir()
	return []string{"/var/lib/dpkg/status", "/var/lib/apt/lists", "/etc/apt", filepath.Join(home, ".local/bin/claude")}
}

// softwareRead reads the software facts (a variable: tests count the reads).
var softwareRead = SoftwareFacts

var (
	swMu    sync.Mutex
	swKey   string
	swAt    time.Time
	swCache *pyjson.Ordered
)

// softwareKey is each of SoftwareFiles' target, size and change time.
func softwareKey() string {
	var b strings.Builder
	for _, p := range SoftwareFiles() {
		if t, err := filepath.EvalSymlinks(p); err == nil {
			p = t
		}
		b.WriteString(p)
		if st, err := os.Stat(p); err == nil {
			b.WriteString(" " + strconv.FormatInt(st.Size(), 10) + " " + strconv.FormatInt(st.ModTime().UnixNano(), 10))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// keptSoftwareFacts is SoftwareFacts, kept while SoftwareFiles are unchanged, up to
// SoftwareEvery (the commands behind it, apt list among them, are the slowest facts).
func keptSoftwareFacts() *pyjson.Ordered {
	key := softwareKey()
	swMu.Lock()
	if swCache != nil && key == swKey && time.Since(swAt) < SoftwareEvery {
		c := swCache
		swMu.Unlock()
		return c
	}
	swMu.Unlock()
	sw := softwareRead()
	swMu.Lock()
	swCache, swKey, swAt = sw, key, time.Now()
	swMu.Unlock()
	return sw
}

// SoftwareFacts is the versions of the programs Tiny Guy uses, and the packages waiting.
func SoftwareFacts() *pyjson.Ordered {
	home, _ := os.UserHomeDir()
	claude := filepath.Join(home, ".local/bin/claude")
	var upgradable, security, names []string
	for _, l := range lines(run([]string{"apt", "list", "--upgradable"}, 20*time.Second)) {
		if strings.Contains(l, "/") {
			upgradable = append(upgradable, l)
			if strings.Contains(l, "-security") {
				security = append(security, l)
			}
			if len(names) < 12 {
				n, _, _ := strings.Cut(l, "/")
				names = append(names, n)
			}
		}
	}
	if names == nil {
		names = []string{}
	}
	claudeV := ""
	if exists(claude) {
		claudeV = firstLine([]string{claude, "--version"}, func(s string) string {
			if f := strings.Fields(s); len(f) > 0 {
				return f[0]
			}
			return ""
		})
	}
	before := func(sep string) func(string) string {
		return func(s string) string { a, _, _ := strings.Cut(s, sep); return a }
	}
	return pyjson.NewOrdered(
		"systemd", firstLine([]string{"systemctl", "--version"}, func(s string) string {
			if _, after, ok := strings.Cut(s, "("); ok {
				a, _, _ := strings.Cut(after, "(")
				return strings.TrimRight(a, ")")
			}
			return s
		}),
		"docker", firstLine([]string{"docker", "--version"}, func(s string) string {
			return before(",")(strings.ReplaceAll(s, "Docker version ", ""))
		}),
		"compose", firstLine([]string{"docker", "compose", "version", "--short"}, nil),
		"tailscale", firstLine([]string{"tailscale", "version"}, nil),
		// The machine's Python (plugin programs run with it).
		"python", firstLine([]string{"python3", "--version"}, func(s string) string { return strings.TrimPrefix(s, "Python ") }),
		"git", firstLine([]string{"git", "--version"}, func(s string) string { return strings.ReplaceAll(s, "git version ", "") }),
		"tmux", firstLine([]string{"tmux", "-V"}, func(s string) string { return strings.ReplaceAll(s, "tmux ", "") }),
		"ttyd", firstLine([]string{"ttyd", "--version"}, func(s string) string {
			return before("-")(strings.ReplaceAll(s, "ttyd version ", ""))
		}),
		"claude", claudeV,
		"packages", len(lines(run([]string{"dpkg-query", "-f", ".\n", "-W"}, 0))),
		"upgradable", len(upgradable),
		"security_updates", len(security),
		"upgradable_names", names,
		"kernels_installed", installedKernels(),
	)
}

func installedKernels() []string {
	ks := []string{}
	m, _ := filepath.Glob("/boot/vmlinuz-*")
	for _, p := range m {
		ks = append(ks, strings.TrimPrefix(filepath.Base(p), "vmlinuz-"))
	}
	SortKernels(ks)
	return ks
}

var versionSplit = regexp.MustCompile(`[.+-]`)

// VersionLess is _version_key(a) < _version_key(b): 6.12.118+deb13-amd64 -> [6, 12, 118,
// "deb13", "amd64"], so 6.12.99 sorts before 6.12.118. Numbers compare as numbers, words as
// text; where a number meets a word (Python can't compare those) the number comes first.
func VersionLess(a, b string) bool {
	pa, pb := versionSplit.Split(a, -1), versionSplit.Split(b, -1)
	for i := 0; i < len(pa) && i < len(pb); i++ {
		x, y := pa[i], pb[i]
		nx, okx := digits(x)
		ny, oky := digits(y)
		switch {
		case okx && oky:
			if nx != ny {
				return nx < ny
			}
		case okx != oky:
			return okx
		case x != y:
			return x < y
		}
	}
	return len(pa) < len(pb)
}

func digits(s string) (int64, bool) {
	if !isDigits(s) {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

// SortKernels sorts kernel releases oldest first.
func SortKernels(ks []string) {
	sort.SliceStable(ks, func(i, j int) bool { return VersionLess(ks[i], ks[j]) })
}

// HealthFacts is what needs attention: failed units, a restart for a newer kernel, the clock.
func HealthFacts(kernelRelease string, kernels []string, ntp bool) *pyjson.Ordered {
	failed := []string{}
	for _, l := range lines(run([]string{"systemctl", "list-units", "--failed", "--no-legend", "--plain"}, 0)) {
		if f := strings.Fields(l); len(f) > 0 {
			failed = append(failed, f[0])
		}
	}
	newest := kernelRelease
	if len(kernels) > 0 {
		newest = kernels[len(kernels)-1]
	}
	newer := ""
	if VersionLess(kernelRelease, newest) {
		newer = newest
	}
	pkgs := strings.Fields(read("/run/reboot-required.pkgs"))
	if pkgs == nil {
		pkgs = []string{}
	}
	return pyjson.NewOrdered("failed_units", failed, "reboot_required", exists("/run/reboot-required") || newer != "",
		"reboot_pkgs", pkgs, "newer_kernel", newer, "ntp_synced", ntp)
}

func cstr(b []byte) string {
	if i := strings.IndexByte(string(b), 0); i >= 0 {
		return string(b[:i])
	}
	return string(b)
}

// ForgetFacts drops the kept host facts, so the next HostFacts reads them again (after
// package updates were installed, for the count of packages waiting).
func ForgetFacts() {
	infoMu.Lock()
	infoCache = nil
	infoMu.Unlock()
	swMu.Lock()
	swCache = nil
	swMu.Unlock()
}

// HostFacts is the OS, the machine, the kernel, the CPU, storage, network, software and
// health, kept InfoEvery.
func HostFacts() *pyjson.Ordered {
	infoMu.Lock()
	if infoCache != nil && time.Since(infoAt) < InfoEvery {
		c := infoCache
		infoMu.Unlock()
		return c
	}
	infoMu.Unlock()
	osr := kvFile("/etc/os-release")
	var un unix.Utsname
	unix.Uname(&un)
	nodename, release, kversion, machine := cstr(un.Nodename[:]), cstr(un.Release[:]), cstr(un.Version[:]), cstr(un.Machine[:])
	td := kvText(run([]string{"timedatectl", "show"}, 0))
	up := 0.0
	if f := strings.Fields(read("/proc/uptime")); len(f) > 0 {
		up, _ = strconv.ParseFloat(f[0], 64)
	}
	taint, _ := atoi(read("/proc/sys/kernel/tainted"))
	procs := "0/0"
	if f := strings.Fields(read("/proc/loadavg")); len(f) > 3 {
		procs = f[3]
	}
	fileNr := strings.Fields(read("/proc/sys/fs/file-nr"))
	sw := keptSoftwareFacts()
	version := osr["DEBIAN_VERSION_FULL"]
	if version == "" {
		version = osr["VERSION_ID"]
	}
	ntp := td["NTPSynchronized"] == "yes"
	chassisType := dmi("chassis_type")
	chassis, ok := Chassis[chassisType]
	if !ok {
		chassis = chassisType
	}
	firmware := "BIOS (legacy)"
	if exists("/sys/firmware/efi") {
		firmware = "UEFI"
	}
	var tainted []string
	for i, name := range Taint {
		if taint>>i&1 == 1 {
			tainted = append(tainted, name)
		}
	}
	if tainted == nil {
		tainted = []string{}
	}
	preempt := "none"
	if strings.Contains(kversion, "PREEMPT_DYNAMIC") {
		preempt = "PREEMPT_DYNAMIC"
	} else if strings.Contains(kversion, "PREEMPT") {
		preempt = "PREEMPT"
	}
	threads := ""
	if _, after, ok := strings.Cut(procs, "/"); ok {
		threads = after
	}
	idx := func(xs []string, i int) string {
		if i < len(xs) {
			return xs[i]
		}
		return ""
	}
	kernels, _ := sw.Get("kernels_installed")
	facts := pyjson.NewOrdered(
		"os", pyjson.NewOrdered(
			"name", osr["PRETTY_NAME"],
			"version", version,
			"codename", osr["VERSION_CODENAME"],
			"id", osr["ID"],
			"hostname", nodename,
			"timezone", td["Timezone"],
			"ntp", ntp,
			"boot_time", int64(float64(time.Now().UnixNano())/1e9-up),
			"users", len(lines(run([]string{"who"}, 0))),
			"lsm", strings.Split(strings.TrimSpace(read("/sys/kernel/security/lsm")), ","),
		),
		"machine", pyjson.NewOrdered(
			"vendor", dmi("sys_vendor"), "product", dmi("product_name"), "family", dmi("product_family"),
			"board", strings.TrimSpace(dmi("board_vendor")+" "+dmi("board_name")),
			"chassis", chassis,
			"bios", strings.TrimSpace(dmi("bios_vendor")+" "+dmi("bios_version")+" ("+dmi("bios_date")+")"),
			"firmware", firmware,
			"secure_boot", secureBoot(),
		),
		"kernel", pyjson.NewOrdered(
			"release", release,
			"build", kversion,
			"arch", machine,
			"cmdline", strings.TrimSpace(read("/proc/cmdline")),
			"modules", len(lines(read("/proc/modules"))),
			"tainted", tainted,
			"lockdown", bracketed(read("/sys/kernel/security/lockdown")),
			"processes", countProcesses(),
			"threads", threads,
			"open_files", idx(fileNr, 0),
			"file_max", idx(fileNr, 2),
			"pid_max", strings.TrimSpace(read("/proc/sys/kernel/pid_max")),
			"swappiness", strings.TrimSpace(read("/proc/sys/vm/swappiness")),
			"entropy", strings.TrimSpace(read("/proc/sys/kernel/random/entropy_avail")),
			"preempt", preempt,
			"hz", kernelHz(release),
		),
		"cpu", CPUFacts(),
		"storage", StorageFacts(),
		"network", NetworkFacts(),
		"software", sw,
	)
	facts.Set("health", HealthFacts(release, kernels.([]string), ntp))
	infoMu.Lock()
	infoCache, infoAt = facts, time.Now()
	infoMu.Unlock()
	return facts
}

func secureBoot() string {
	m, _ := filepath.Glob("/sys/firmware/efi/efivars/SecureBoot-*")
	for _, p := range m {
		b, err := os.ReadFile(p)
		if err != nil || len(b) == 0 {
			return "unknown"
		}
		if b[len(b)-1] == 1 {
			return "on"
		}
		return "off"
	}
	if exists("/sys/firmware/efi") {
		return "off"
	}
	return "n/a"
}

func countProcesses() int {
	ents, _ := os.ReadDir("/proc")
	n := 0
	for _, e := range ents {
		if isDigits(e.Name()) {
			n++
		}
	}
	return n
}

func kernelHz(release string) string {
	for _, line := range lines(read("/boot/config-" + release)) {
		if strings.HasPrefix(line, "CONFIG_HZ=") {
			return strings.Split(line, "=")[1] + " Hz"
		}
	}
	return ""
}
