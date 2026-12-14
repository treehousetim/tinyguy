package dashboard

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/helperclient"
)

type fakeDetailer struct{ kinds []string }

func (f *fakeDetailer) Snapshot() any { return map[string]any{} }

func (f *fakeDetailer) ProcDetail(kind string) map[string]any {
	f.kinds = append(f.kinds, kind)
	return map[string]any{"kind": kind, "procs": []any{}}
}

func detailServer(t *testing.T, sampler Snapshotter) (*Server, *Routes) {
	s, _ := dashServer(t)
	r := &Routes{S: s, Sampler: sampler}
	r.detailRoutes()
	return s, r
}

func TestSystemDetailRoutesAccess(t *testing.T) {
	for _, role := range []string{"admin", "member", "invited", "api"} {
		for _, p := range []string{"/api/system/detail", "/api/system/disk"} {
			if PathAllowed(role, p) != PathAllowed(role, "/api/system") {
				t.Error(role, p)
			}
		}
	}
	for _, p := range []string{"/api/system/detail", "/api/system/disk"} {
		if realIdentity(p) {
			t.Error(p, "is read as the person being viewed")
		}
	}
}

func TestSystemDetail(t *testing.T) {
	f := &fakeDetailer{}
	s, _ := detailServer(t, f)
	for _, who := range []map[string]string{admin, member} {
		w := get(s, "/api/system/detail?kind=cpu", who)
		if d := decode(t, w); w.Code != 200 || d["ok"] != true || d["kind"] != "cpu" {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if w := get(s, "/api/system/detail?kind=mem", member); w.Code != 200 || decode(t, w)["kind"] != "mem" {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, q := range []string{"", "?kind=disk", "?kind=../x"} {
		if w := get(s, "/api/system/detail"+q, member); w.Code != 400 {
			t.Error(q, w.Code)
		}
	}
	if len(f.kinds) != 3 {
		t.Errorf("read %v", f.kinds)
	}
	s, _ = detailServer(t, nil)
	if w := get(s, "/api/system/detail?kind=cpu", member); w.Code != 503 {
		t.Error(w.Code)
	}
}

// The disk detail: admins the machine, everyone else their own home; the scope is decided
// here (and again by the helper), never by the request.
func TestSystemDiskScope(t *testing.T) {
	s, _ := detailServer(t, nil)
	seen := fakeHelper(t, func(p map[string]any) helperclient.Answer {
		return helperclient.Answer{"ok": true, "scope": p["scope"], "dirs": []any{}}
	})
	w := get(s, "/api/system/disk", admin)
	if d := decode(t, w); w.Code != 200 || d["scope"] != "machine" || d["read_at"] == nil {
		t.Fatal(w.Code, w.Body.String())
	}
	w = get(s, "/api/system/disk?scope=machine", member)
	if d := decode(t, w); w.Code != 200 || d["scope"] != "home" {
		t.Fatal(w.Code, w.Body.String())
	}
	if len(*seen) != 2 {
		t.Fatal(*seen)
	}
	a, m := (*seen)[0], (*seen)[1]
	if a["op"] != "disk_top" || a["scope"] != "machine" || a["role"] != "admin" || a["actor"] != "alice@example.com" {
		t.Errorf("admin %v", a)
	}
	if m["scope"] != "home" || m["login"] != "pat@example.com" || m["role"] != "member" {
		t.Errorf("member %v", m)
	}
}

func TestSystemDiskKeepsAnswers(t *testing.T) {
	s, _ := detailServer(t, nil)
	now := time.Unix(2_000_000, 0)
	oldNow := Now
	Now = func() time.Time { return now }
	t.Cleanup(func() { Now = oldNow })
	fail := false
	seen := fakeHelper(t, func(p map[string]any) helperclient.Answer {
		if fail {
			return helperclient.Answer{"ok": false, "error": "the disk can't be read"}
		}
		return helperclient.Answer{"ok": true, "n": float64(len(p))}
	})
	calls := func() int { return len(*seen) }
	get(s, "/api/system/disk", member)
	now = now.Add(5 * time.Minute)
	if w := get(s, "/api/system/disk", member); calls() != 1 || decode(t, w)["read_at"] != float64(2_000_000) {
		t.Fatalf("not kept: %d calls, %s", calls(), w.Body.String())
	}
	// Each scope has its own.
	get(s, "/api/system/disk", admin)
	if calls() != 2 {
		t.Fatal("the machine's answer is the member's", calls())
	}
	// Read again.
	if w := get(s, "/api/system/disk?fresh=1", member); calls() != 3 || decode(t, w)["read_at"] != float64(now.Unix()) {
		t.Fatal(calls(), w.Body.String())
	}
	// Past DiskFresh: read again.
	now = now.Add(DiskFresh + time.Second)
	get(s, "/api/system/disk", member)
	if calls() != 4 {
		t.Fatal(calls())
	}
	// A failure is given, and not kept.
	fail = true
	if w := get(s, "/api/system/disk?fresh=1", member); w.Code != 400 || calls() != 5 {
		t.Fatal(w.Code, calls())
	}
	if w := get(s, "/api/system/disk", member); w.Code != 200 || calls() != 5 {
		t.Fatal("the last good answer is kept", w.Code, calls())
	}
}

// Requests that come while a scan runs share it.
func TestSystemDiskOneScanAtATime(t *testing.T) {
	s, _ := detailServer(t, nil)
	release := make(chan struct{})
	var calls atomic.Int32
	old := HelperRequest
	HelperRequest = func(payload map[string]any, socket string, timeout time.Duration) (helperclient.Answer, error) {
		calls.Add(1)
		<-release
		return helperclient.Answer{"ok": true}, nil
	}
	t.Cleanup(func() { HelperRequest = old })
	var wg sync.WaitGroup
	codes := make([]int, 4)
	for i := range codes {
		wg.Add(1)
		go func() { defer wg.Done(); codes[i] = get(s, "/api/system/disk", admin).Code }()
	}
	eventually(t, "the scan started", func() bool { return calls.Load() == 1 })
	time.Sleep(50 * time.Millisecond) // the others are waiting for it
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Errorf("%d scans", calls.Load())
	}
	for _, c := range codes {
		if c != 200 {
			t.Error(codes)
		}
	}
}
