package sysmon

import (
	"os"
	"sort"
	"testing"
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
