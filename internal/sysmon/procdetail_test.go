package sysmon

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCgroupPath(t *testing.T) {
	for _, c := range []struct{ file, want string }{
		{"0::/user.slice/user-1001.slice/session-3.scope\n", "/user.slice/user-1001.slice/session-3.scope"},
		{"12:pids:/system.slice/a.service\n1:name=systemd:/system.slice/b.service\n0::/system.slice/c.service\n", "/system.slice/c.service"},
		{"12:pids:/x\n4:memory:/system.slice/m.service\n1:name=systemd:/system.slice/s.service\n", "/system.slice/s.service"},
		{"12:pids:/x\n4:cpu,memory:/system.slice/m.service\n", "/system.slice/m.service"},
		{"12:pids:/x\n", "/x"},
		{"", ""},
	} {
		if got := CgroupPath(c.file); got != c.want {
			t.Errorf("%q: %q, want %q", c.file, got, c.want)
		}
	}
}

func TestClassifyCgroup(t *testing.T) {
	id := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, c := range []struct {
		path, base, kind, name, unit string
	}{
		{"/user.slice/user-1001.slice/session-3.scope", "/", "person", "1001", "/user.slice/user-1001.slice"},
		{"/system.slice/tinyguy-term@pat.service", "/", "service", "tinyguy-term@pat", "/system.slice/tinyguy-term@pat.service"},
		{"/system.slice/docker-" + id + ".scope", "/", "container", id[:12], "/system.slice/docker-" + id + ".scope"},
		{"/docker/" + id, "/", "container", id[:12], "/docker/" + id},
		// rootless Docker: the person's
		{"/user.slice/user-1002.slice/user@1002.service/app.slice/docker-" + id + ".scope", "/", "person", "1002", "/user.slice/user-1002.slice"},
		// systemd in a container that shares the host's tree: its base comes off first
		{"/docker/" + id + "/system.slice/caddy.service", "/docker/" + id, "service", "caddy", "/system.slice/caddy.service"},
		{"/docker/" + id + "/user.slice/user-1001.slice/x.scope", "/docker/" + id, "person", "1001", "/user.slice/user-1001.slice"},
		{"/init.scope", "/", "system", "system", ""},
		{"/", "/", "system", "system", ""},
		{"", "/", "system", "system", ""},
		{"/system.slice/foo.slice/bar.service", "/", "system", "system", ""},
	} {
		o := ClassifyCgroup(c.path, c.base)
		if o.Kind != c.kind || o.Name != c.name || o.unit != c.unit {
			t.Errorf("%s (base %s): %+v, want %s %s %s", c.path, c.base, o, c.kind, c.name, c.unit)
		}
	}
}

func TestParseStat(t *testing.T) {
	ps, ok := ParseStat("42 (tmux: server (x)) S 1 42 42 0 -1 4194560 100 0 0 0 30 12 0 0 20 0 1 0 5000 1000000 256 18446744073709551615\n")
	if !ok || ps.pid != 42 || ps.comm != "tmux: server (x)" || ps.ticks != 42 || ps.start != 5000 || ps.rssPage != 256 {
		t.Fatalf("%+v %v", ps, ok)
	}
	for _, bad := range []string{"", "42 noparens", "42 (x) S 1 2"} {
		if _, ok := ParseStat(bad); ok {
			t.Errorf("%q read", bad)
		}
	}
}

// fakeProc is a /proc and a cgroup tree in a temporary folder.
type fakeProc struct {
	t          *testing.T
	proc, cgfs string
}

func newFakeProc(t *testing.T) *fakeProc {
	d := t.TempDir()
	f := &fakeProc{t, filepath.Join(d, "proc"), filepath.Join(d, "cgroup")}
	os.MkdirAll(f.proc, 0o755)
	os.WriteFile(filepath.Join(f.proc, "uptime"), []byte("1000.00 900.00\n"), 0o644)
	return f
}

// add writes one process: CPU ticks used, started at start ticks since boot, rss pages.
func (f *fakeProc) add(pid int, comm string, ticks, start, rss int64, cgroup, cmd string) {
	d := filepath.Join(f.proc, fmt.Sprint(pid))
	os.MkdirAll(d, 0o755)
	stat := fmt.Sprintf("%d (%s) S 1 1 1 0 -1 0 0 0 0 0 %d 0 0 0 20 0 1 0 %d 1000 %d 0\n", pid, comm, ticks, start, rss)
	os.WriteFile(filepath.Join(d, "stat"), []byte(stat), 0o644)
	os.WriteFile(filepath.Join(d, "cgroup"), []byte("0::"+cgroup+"\n"), 0o644)
	os.WriteFile(filepath.Join(d, "cmdline"), []byte(cmd), 0o644)
}

func (f *fakeProc) cgroupMem(unit string, n int64) {
	d := filepath.Join(f.cgfs, unit)
	os.MkdirAll(d, 0o755)
	os.WriteFile(filepath.Join(d, "memory.current"), []byte(fmt.Sprintln(n)), 0o644)
}

func (f *fakeProc) reader(now *time.Time, dockerCalls *int) *ProcReader {
	return &ProcReader{Proc: f.proc, CgroupFS: f.cgfs, Base: "/", Now: func() time.Time { return *now },
		Users: func() map[int]string { return map[int]string{os.Getuid(): "me", 1001: "pat"} },
		DockerNames: func() map[string]string {
			*dockerCalls++
			return map[string]string{"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef": "web-1"}
		},
		Sleep: func(d time.Duration) { *now = now.Add(d) }}
}

const fakeID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestDetailCPURanksByUseBetweenReads(t *testing.T) {
	f := newFakeProc(t)
	f.add(1, "systemd", 500, 0, 100, "/init.scope", "/sbin/init\x00splash\x00")
	f.add(200, "node", 100, 50000, 2000, "/user.slice/user-1001.slice/session-1.scope", "node\x00server.js\x00")
	f.add(300, "2.1.332", 10, 90000, 4000, "/system.slice/docker-"+fakeID+".scope", "claude\x00")
	now := time.Unix(1_000_000, 0)
	calls := 0
	r := f.reader(&now, &calls)
	// The first answer reads twice, cpuGap apart: pid 300 used 40 ticks (0.4 s) in the
	// 0.5 s between, pid 200 none.
	r.Sleep = func(d time.Duration) {
		now = now.Add(d)
		f.add(300, "2.1.332", 50, 90000, 4000, "/system.slice/docker-"+fakeID+".scope", "claude\x00")
		f.add(200, "node", 100, 50000, 2000, "/user.slice/user-1001.slice/session-1.scope", "node\x00server.js\x00")
	}
	d := r.Detail("cpu")
	rows := d["procs"].([]DetailProc)
	if len(rows) != 3 || rows[0].PID != 300 || rows[0].CPU != 80 || rows[0].Name != "claude" {
		t.Fatalf("%+v", rows)
	}
	if rows[0].Owner.Kind != "container" || rows[0].Owner.Name != "web-1" || calls != 1 {
		t.Errorf("owner %+v, docker ps %d times", rows[0].Owner, calls)
	}
	// No CPU used by either other one: ranked by the time each has used.
	if rows[1].PID != 1 || rows[2].PID != 200 || rows[2].Owner.Kind != "person" || rows[2].Owner.Name != "pat" {
		t.Errorf("%+v", rows[1:])
	}
	if rows[1].Cmd != "/sbin/init splash" || rows[1].Elapsed != 1000 || rows[2].Elapsed != 500 {
		t.Errorf("%+v", rows[1])
	}
	// Within DetailFresh: the same answer, nothing read.
	f.add(200, "node", 900, 50000, 2000, "/user.slice/user-1001.slice/session-1.scope", "node\x00")
	now = now.Add(time.Second)
	if again := r.Detail("cpu"); again["procs"].([]DetailProc)[0].PID != 300 {
		t.Error("read again within DetailFresh")
	}
	// Later: compared with the previous read, without a second one (Sleep isn't called).
	r.Sleep = func(time.Duration) { t.Error("slept with a recent read to compare with") }
	now = now.Add(4 * time.Second) // 5 s after the last read: 800 ticks = 8 s of CPU = 160%
	rows = r.Detail("cpu")["procs"].([]DetailProc)
	if rows[0].PID != 200 || rows[0].CPU != 160 || rows[0].Cmd != "node" {
		t.Errorf("%+v", rows[0])
	}
	if calls != 1 {
		t.Errorf("docker ps %d times for a known container", calls)
	}
}

func TestDetailMemoryGroupsByOwner(t *testing.T) {
	f := newFakeProc(t)
	pg := int64(os.Getpagesize())
	f.add(10, "bash", 0, 0, 100, "/user.slice/user-1001.slice/session-1.scope", "bash")
	f.add(11, "node", 0, 0, 3000, "/user.slice/user-1001.slice/user@1001.service/app.slice/x.service", "node")
	f.add(20, "caddy", 0, 0, 100, "/system.slice/caddy.service", "caddy")
	f.add(21, "caddy-helper", 0, 0, 50, "/system.slice/caddy.service", "caddy")
	f.add(30, "nginx", 0, 0, 1000, "/system.slice/docker-"+fakeID+".scope", "nginx")
	f.add(2, "kthreadd", 0, 0, 0, "/", "")
	f.cgroupMem("user.slice/user-1001.slice", 99<<20)
	f.cgroupMem("system.slice/docker-"+fakeID+".scope", 7<<20)
	now := time.Unix(1_000_000, 0)
	calls := 0
	d := f.reader(&now, &calls).Detail("mem")
	rows := d["procs"].([]DetailProc)
	if rows[0].PID != 11 || rows[0].RSS != 3000*pg || rows[1].PID != 30 || rows[len(rows)-1].PID != 2 {
		t.Errorf("by RSS: %+v", rows)
	}
	apps := d["apps"].([]App)
	want := []App{
		{"person", "pat", 99 << 20, "cgroup", 2},
		{"container", "web-1", 7 << 20, "cgroup", 1},
		{"service", "caddy", 150 * pg, "rss", 2}, // no memory.current: RSS added up
		{"system", "system", 0, "rss", 1},
	}
	if len(apps) != len(want) {
		t.Fatalf("%+v", apps)
	}
	for i := range want {
		if apps[i] != want[i] {
			t.Errorf("app %d: %+v, want %+v", i, apps[i], want[i])
		}
	}
}

func TestDetailListsAreCapped(t *testing.T) {
	f := newFakeProc(t)
	for i := 0; i < 30; i++ {
		f.add(100+i, "w", int64(i), 0, int64(i), fmt.Sprintf("/system.slice/w%d.service", i), "w")
	}
	now := time.Unix(1_000_000, 0)
	calls := 0
	r := f.reader(&now, &calls)
	d := r.Detail("mem")
	if n := len(d["procs"].([]DetailProc)); n != DetailRows {
		t.Errorf("%d processes", n)
	}
	if apps := d["apps"].([]App); len(apps) != DetailRows || apps[0].Name != "w29" {
		t.Errorf("%d apps, first %+v", len(apps), apps[0])
	}
	if d["count"] != 30 {
		t.Errorf("count %v", d["count"])
	}
	if n := len(r.Detail("cpu")["procs"].([]DetailProc)); n != DetailRows {
		t.Errorf("%d processes", n)
	}
}

func TestDetailOnThisMachine(t *testing.T) {
	linuxOnly(t)
	r := NewProcReader()
	r.Sleep = func(time.Duration) {}
	if rows := r.Detail("cpu")["procs"].([]DetailProc); len(rows) == 0 {
		t.Fatal("no processes")
	}
}
