package sysmon

import (
	"os"
	"sort"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/pyjson"
)

func linuxOnly(t *testing.T) {
	if _, err := os.Stat("/proc/stat"); err != nil {
		t.Skip("Linux only: reads /proc (runs in CI and on the servers)")
	}
}

func TestReaders(t *testing.T) {
	linuxOnly(t)
	cpu := CPUTimes()
	if len(cpu) < 2 {
		t.Fatal("all-CPU line plus at least one core", cpu)
	}
	for _, c := range cpu {
		if !(c.Total >= c.Busy && c.Busy >= 0) {
			t.Fatal(c)
		}
	}
	if Meminfo()["MemTotal"] <= 0 {
		t.Fatal("MemTotal")
	}
	for _, x := range NetBytes() {
		if x.Name == "lo" {
			t.Fatal("lo is skipped")
		}
	}
	DiskBytes()
}

func TestSizeParsing(t *testing.T) {
	for s, want := range map[string]int64{"1.5GiB": 1610612736, "26.3MiB": 27577548, "512B": 512, "junk": 0} {
		if got := Size(s); got != want {
			t.Errorf("%s: %d, want %d", s, got, want)
		}
	}
}

func TestKernelVersionOrder(t *testing.T) {
	ks := []string{"6.12.99+deb13-amd64", "6.12.118+deb13-amd64", "6.12.117+deb13-amd64"}
	sorted := append([]string{}, ks...)
	SortKernels(sorted)
	if sorted[len(sorted)-1] != "6.12.118+deb13-amd64" {
		t.Fatal(sorted)
	}
	h := HealthFacts("6.12.117+deb13-amd64", sorted, true)
	if v, _ := h.Get("newer_kernel"); v != "6.12.118+deb13-amd64" {
		t.Fatal(v)
	}
	if v, _ := h.Get("reboot_required"); v != true {
		t.Fatal("reboot required")
	}
}

func TestRoundLikePython(t *testing.T) {
	if RoundN(2.675, 2) != 2.67 || RoundN(0.125, 2) != 0.12 || RoundN(1.25, 1) != 1.2 || round(2.5) != 2 || round(3.5) != 4 {
		t.Fatal("round")
	}
}

func TestHostFacts(t *testing.T) {
	linuxOnly(t)
	f := HostFacts()
	for _, key := range []string{"os", "machine", "kernel", "cpu", "storage", "network", "software", "health"} {
		if _, ok := f.Get(key); !ok {
			t.Fatal("missing", key)
		}
	}
	k, _ := f.Get("kernel")
	if rel, _ := k.(interface{ Get(string) (any, bool) }).Get("release"); rel == "" {
		t.Fatal("kernel release")
	}
}

func TestSnapshotShape(t *testing.T) {
	linuxOnly(t)
	snap := NewSampler().Snapshot().(interface {
		Get(string) (any, bool)
	}) // not started: empty history is fine
	for _, key := range []string{"history", "mem", "disk", "load", "cpus", "temps", "procs", "containers"} {
		if _, ok := snap.Get(key); !ok {
			t.Fatal("missing", key)
		}
	}
	h, _ := snap.Get("history")
	keys := h.(interface{ Keys() []string }).Keys()
	sort.Strings(keys)
	want := append([]string{}, histKeys...)
	sort.Strings(want)
	if len(keys) != len(want) {
		t.Fatal(keys)
	}
	for i := range keys {
		if keys[i] != want[i] {
			t.Fatal(keys)
		}
	}
}

// fakeSampler counts the programs it would run, on a clock the test moves.
type fakeSampler struct {
	*Sampler
	now         time.Time
	top, docker int
	facts       int
}

func newFakeSampler() *fakeSampler {
	f := &fakeSampler{Sampler: NewSampler(), now: time.Unix(1_000_000, 0)}
	f.Now = func() time.Time { return f.now }
	f.Top = func(int) []Proc { f.top++; return []Proc{{PID: int64(f.top), Name: "x"}} }
	f.Docker = func() []Container { f.docker++; return []Container{{Name: "c"}} }
	f.Facts = func() *pyjson.Ordered { f.facts++; return pyjson.NewOrdered() }
	return f
}

func (f *fakeSampler) tick(d time.Duration) { f.now = f.now.Add(d); f.details() }

func TestSamplerRunsProgramsOnlyWhileWatched(t *testing.T) {
	f := newFakeSampler()
	for i := 0; i < 100; i++ { // nobody has asked: no ps, no docker
		f.tick(Interval)
	}
	if f.top != 0 || f.docker != 0 {
		t.Fatal("ran while nobody watched", f.top, f.docker)
	}
	// The first answer reads both before it is given.
	snap := f.Snapshot().(*pyjson.Ordered)
	if f.top != 1 || f.docker != 1 {
		t.Fatal("first answer", f.top, f.docker)
	}
	if p, _ := snap.Get("procs"); len(p.([]Proc)) != 1 {
		t.Fatal("procs in the first answer", p)
	}
	// While watched: each on its cadence (ps every 4 s, docker every 10 s).
	for i := 0; i < 10; i++ { // 20 s
		f.tick(Interval)
		f.Snapshot()
	}
	if f.top != 6 || f.docker != 3 {
		t.Fatal("cadence while watched", f.top, f.docker)
	}
	// The answer within WatchFor doesn't read them itself.
	f.now = f.now.Add(WatchFor - time.Second)
	f.Snapshot()
	if f.top != 6 || f.docker != 3 {
		t.Fatal("answer within WatchFor", f.top, f.docker)
	}
	// WatchFor after the last answer: they stop.
	f.now = f.now.Add(WatchFor + time.Second)
	top, docker := f.top, f.docker
	for i := 0; i < 50; i++ {
		f.tick(Interval)
	}
	if f.top != top || f.docker != docker {
		t.Fatal("ran after WatchFor", f.top-top, f.docker-docker)
	}
	// And the next answer reads them again.
	f.Snapshot()
	if f.top != top+1 || f.docker != docker+1 {
		t.Fatal("answer after a quiet spell", f.top-top, f.docker-docker)
	}
}

func TestContainerRowsAsksDockerPsOnlyForRandomNames(t *testing.T) {
	asked := 0
	ps := func() string { asked++; return "edge-caddy-1\tcaddy:2\nhappy_turing\tnginx:latest\n" }
	compose := `{"CPUPerc":"0.50%","MemPerc":"0.33%","MemUsage":"26.02MiB / 7.65GiB","Name":"edge-caddy-1"}` + "\n" +
		`{"CPUPerc":"1.25%","MemPerc":"1.00%","MemUsage":"1GiB / 7.65GiB","Name":"site-web-1"}` + "\n"
	rows := ContainerRows(compose, ps)
	if asked != 0 || len(rows) != 2 || rows[0].Name != "site-web-1" || rows[1].Name != "edge-caddy-1" ||
		rows[0].Mem != 1<<30 || rows[1].CPU != 0.5 {
		t.Fatal("compose names: no docker ps", asked, rows)
	}
	random := compose + `{"CPUPerc":"2.00%","MemPerc":"0.10%","MemUsage":"5MiB / 7.65GiB","Name":"happy_turing"}` + "\n"
	rows = ContainerRows(random, ps)
	if asked != 1 || len(rows) != 3 || rows[0].Name != "happy_turing (nginx:latest)" || rows[2].Name != "edge-caddy-1" {
		t.Fatal("a random name: its image, from docker ps", asked, rows)
	}
	if rows := ContainerRows("", ps); asked != 1 || len(rows) != 0 || rows == nil {
		t.Fatal("no containers", asked, rows)
	}
}
