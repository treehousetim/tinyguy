package dashboard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

const gib = int64(1) << 30

// fakeSlices is a cgroup user.slice folder; slice writes uid's memory.current and cpu.stat.
type fakeSlices struct {
	t    *testing.T
	root string
}

func newFakeSlices(t *testing.T) fakeSlices { return fakeSlices{t, t.TempDir()} }

func (f fakeSlices) slice(uid int, mem, usec int64) {
	d := filepath.Join(f.root, fmt.Sprintf("user-%d.slice", uid))
	if err := os.MkdirAll(d, 0o755); err != nil {
		f.t.Fatal(err)
	}
	os.WriteFile(filepath.Join(d, "memory.current"), []byte(fmt.Sprintf("%d\n", mem)), 0o644)
	os.WriteFile(filepath.Join(d, "cpu.stat"), []byte(fmt.Sprintf("usage_usec %d\nuser_usec 1\nsystem_usec 1\n", usec)), 0o644)
}

// clock is a settable time.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time                  { return c.now }
func (c *clock) add(d time.Duration)             { c.now = c.now.Add(d) }
func usageConf() *config.Config                  { return &config.Config{AdminAccount: "tinyguy"} }
func ramOf(n int64) func() int64                 { return func() int64 { return n } }
func usageField(o *pyjson.Ordered, k string) any { v, _ := o.Get(k); return v }

func fakeUsage(f fakeSlices, c *clock) *Usage {
	return &Usage{Root: f.root, Now: c.Now, RAM: ramOf(16 * gib), Pwd: func(name string) (pwd.Passwd, error) {
		switch name {
		case "pat":
			return pwd.Passwd{Name: "pat", UID: 1001}, nil
		case "alice":
			return pwd.Passwd{Name: "alice", UID: 1002}, nil
		case "daemon":
			return pwd.Passwd{Name: "daemon", UID: 2}, nil
		case "tinyguy":
			return pwd.Passwd{Name: "tinyguy", UID: 1000}, nil
		}
		return pwd.Passwd{}, pwd.ErrNotFound
	}}
}

func TestCPUShare(t *testing.T) {
	for _, c := range []struct {
		prev, now int64
		gap       time.Duration
		want      float64
	}{
		{0, 1_200_000, 10 * time.Second, 12},           // 1.2 s of CPU in 10 s
		{5_000_000, 25_000_000, 10 * time.Second, 200}, // two cores busy
		{0, 0, 10 * time.Second, 0},
		{10, 5, 10 * time.Second, 0}, // the counter went back
		{0, 10, 0, 0},
	} {
		if got := CPUShare(c.prev, c.now, c.gap); got != c.want {
			t.Errorf("CPUShare(%d, %d, %s) = %v, want %v", c.prev, c.now, c.gap, got, c.want)
		}
	}
}

func TestUsageCPUBetweenReads(t *testing.T) {
	f, c := newFakeSlices(t), &clock{time.Unix(1_700_000_000, 0)}
	u := fakeUsage(f, c)
	f.slice(1001, gib, 50_000_000)
	o := u.Person(usageConf(), "pat")
	if usageField(o, "cpu") != "…" || usageField(o, "cpu_pct") != nil {
		t.Fatal("first read", pyjson.String(o))
	}
	c.add(10 * time.Second)
	f.slice(1001, gib, 51_200_000)
	o = u.Person(usageConf(), "pat")
	if usageField(o, "cpu") != "12%" || usageField(o, "cpu_pct") != 12.0 ||
		!strings.Contains(usageField(o, "cpu_title").(string), "share of one CPU core over the last 10 seconds") {
		t.Fatal("second read", pyjson.String(o))
	}
	// A read sooner than cpuMinGap answers the same figure; the next one is from the kept read.
	c.add(time.Second)
	f.slice(1001, gib, 52_000_000)
	if o = u.Person(usageConf(), "pat"); usageField(o, "cpu") != "12%" {
		t.Fatal("soon after", pyjson.String(o))
	}
	c.add(4 * time.Second)
	f.slice(1001, gib, 61_200_000) // 10 s of CPU in 5 s: two cores
	if o = u.Person(usageConf(), "pat"); usageField(o, "cpu") != "200%" ||
		!strings.Contains(usageField(o, "cpu_title").(string), "last 5 seconds") {
		t.Fatal("two cores", pyjson.String(o))
	}
	// The slice started again (the counter went back): no figure until the next read.
	c.add(10 * time.Second)
	f.slice(1001, gib, 1_000)
	if o = u.Person(usageConf(), "pat"); usageField(o, "cpu") != "…" {
		t.Fatal("restarted", pyjson.String(o))
	}
	// A read older than cpuMaxGap isn't used.
	c.add(cpuMaxGap + time.Second)
	f.slice(1001, gib, 9_000_000)
	if o = u.Person(usageConf(), "pat"); usageField(o, "cpu") != "…" {
		t.Fatal("stale", pyjson.String(o))
	}
	// Each person's reads are their own.
	f.slice(1002, gib, 0)
	if o = u.Person(usageConf(), "alice"); usageField(o, "cpu") != "…" {
		t.Fatal("alice's first", pyjson.String(o))
	}
}

func TestFormatMemoryOf(t *testing.T) {
	for _, c := range []struct {
		use, limit int64
		want       string
	}{
		{2254857830, 8912896000, "2.1 of 8.3 GB"},
		{512 << 20, 8912896000, "512 MB of 8.3 GB"},
		{12 * gib, 16 * gib, "12 of 16 GB"},
		{gib / 2, 0, "512 MB"},
		{0, 8 * gib, "0 B of 8.0 GB"},
	} {
		if got := FormatMemoryOf(c.use, c.limit); got != c.want {
			t.Errorf("FormatMemoryOf(%d, %d) = %q, want %q", c.use, c.limit, got, c.want)
		}
	}
}

func TestMemoryWarnAt80Percent(t *testing.T) {
	high := 10 * gib
	if MemoryWarn(high*4/5-1, high) || !MemoryWarn(high*4/5, high) || !MemoryWarn(high*2, high) || MemoryWarn(gib, 0) {
		t.Fatal("80% of the slow-down point")
	}
	f, c := newFakeSlices(t), &clock{time.Unix(1_700_000_000, 0)}
	u := fakeUsage(f, c) // 16 GB machine: memory_high 50% = 8 GB, memory_max 65% = 10.4 GB
	f.slice(1001, 6*gib, 0)
	o := u.Person(usageConf(), "pat")
	if usageField(o, "memory") != "6.0 of 8.0 GB" || usageField(o, "memory_warn") != false ||
		usageField(o, "memory_high") != 8*gib {
		t.Fatal("below", pyjson.String(o))
	}
	title := usageField(o, "memory_title").(string)
	if !strings.Contains(title, "slow-down point (8.0 GB)") || !strings.Contains(title, "hard limit (10 GB)") {
		t.Fatal(title)
	}
	f.slice(1001, 7*gib, 0)
	if o = u.Person(usageConf(), "pat"); usageField(o, "memory_warn") != true {
		t.Fatal("at 87%", pyjson.String(o))
	}
}

func TestUsageNothingToShow(t *testing.T) {
	f, c := newFakeSlices(t), &clock{time.Unix(1_700_000_000, 0)}
	u := fakeUsage(f, c)
	f.slice(2, gib, 0)
	f.slice(1000, gib, 0)
	for _, unix := range []string{"", "root", "nobody", "daemon", "tinyguy", "pat"} { // pat: no slice yet
		if o := u.Person(usageConf(), unix); o != nil {
			t.Error(unix, pyjson.String(o))
		}
	}
}

// A person's /api/state carries their own slice's numbers only: the account comes from
// X-Tinyguy-User, which the edge sets from who is signed in (or whom an admin views as).
func TestStateUsageEachPersonTheirOwn(t *testing.T) {
	s, _ := dashServer(t)
	old := ConfigLoad
	ConfigLoad = func() (*config.Config, error) { return usageConf(), nil }
	defer func() { ConfigLoad = old }()
	f, c := newFakeSlices(t), &clock{time.Unix(1_700_000_000, 0)}
	f.slice(1001, 1*gib, 0) // pat
	f.slice(1002, 3*gib, 0) // alice
	st := NewState(func(login string) (lists.PersonalList, error) {
		return lists.PersonalList{Unix: strings.Split(login, "@")[0]}, nil
	})
	st.Usage = fakeUsage(f, c)
	Install(s, nil, st, nil)
	for login, want := range map[string]string{"pat@example.com": "1.0 of 8.0 GB", "alice@example.com": "3.0 of 8.0 GB"} {
		d := decode(t, get(s, "/api/state", map[string]string{"X-Tailnet-User": login,
			"X-Tinyguy-User": strings.Split(login, "@")[0], "X-Tinyguy-Role": "member"}))
		u, _ := d["usage"].(map[string]any)
		if u == nil || u["memory"] != want {
			t.Fatal(login, d)
		}
	}
	// No account yet: no "usage".
	d := decode(t, get(s, "/api/state", map[string]string{"X-Tailnet-User": "new@example.com", "X-Tinyguy-User": "new"}))
	if _, has := d["usage"]; has {
		t.Fatal(d)
	}
}
