package dashboard

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/sysmon"
)

// fakeStreamer is a sampler whose events the test sends.
type fakeStreamer struct {
	events   chan []byte
	canceled atomic.Int32
}

func (f *fakeStreamer) Snapshot() any { return map[string]any{"history": map[string]any{}} }

func (f *fakeStreamer) Subscribe() ([]byte, <-chan []byte, func()) {
	return sysmon.Event("snapshot", []byte(`{"history": {}}`)), f.events, func() { f.canceled.Add(1) }
}

// shortStreams shortens the stream timings for one test.
func shortStreams(t *testing.T, max, beat, checks time.Duration) {
	oldMax, oldBeat, oldChecks := StreamMax, StreamHeartbeat, ChecksEvery
	StreamMax, StreamHeartbeat, ChecksEvery = max, beat, checks
	t.Cleanup(func() { StreamMax, StreamHeartbeat, ChecksEvery = oldMax, oldBeat, oldChecks })
}

// streamServer is the dashboard behind its real socket handlers (the request log wraps
// the writer, as on a machine), with sampler as /api/system's source.
func streamServer(t *testing.T, sampler Snapshotter) *httptest.Server {
	s, _ := dashServer(t)
	r := &Routes{S: s, Sampler: sampler}
	s.GET("/api/system/stream", r.systemStream)
	srv := httptest.NewServer(logRequests(limit(MaxRequests, s)))
	t.Cleanup(srv.Close)
	return srv
}

// openStream GETs path as hdr; the caller reads the body.
func openStream(t *testing.T, ctx context.Context, srv *httptest.Server, path string, hdr map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// readEvent reads up to the next blank line: one event, comment or retry field.
func readEvent(t *testing.T, br *bufio.Reader) string {
	t.Helper()
	var b strings.Builder
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended (%v) after %q", err, b.String())
		}
		if line == "\n" {
			return b.String()
		}
		b.WriteString(line)
	}
}

// eventually waits up to 2 s for ok.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(what)
}

func TestSystemStream(t *testing.T) {
	shortStreams(t, time.Minute, time.Minute, time.Minute)
	base := runtime.NumGoroutine()
	f := &fakeStreamer{events: make(chan []byte, 4)}
	srv := streamServer(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	resp := openStream(t, ctx, srv, "/api/system/stream", member)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" ||
		resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatal(resp.StatusCode, resp.Header)
	}
	br := bufio.NewReader(resp.Body)
	if e := readEvent(t, br); e != "retry: 3000\n" {
		t.Fatalf("%q", e)
	}
	if e := readEvent(t, br); e != "event: snapshot\ndata: {\"history\": {}}\n" {
		t.Fatalf("%q", e)
	}
	f.events <- sysmon.Event("tick", []byte(`{"n": 1}`)) // sent as soon as it is taken
	if e := readEvent(t, br); e != "event: tick\ndata: {\"n\": 1}\n" {
		t.Fatalf("%q", e)
	}
	// The page goes away: the stream closes, and nothing is left running.
	cancel()
	eventually(t, "stream closed when the page went", func() bool { return f.canceled.Load() == 1 })
	srv.CloseClientConnections()
	eventually(t, "goroutines left", func() bool { return runtime.NumGoroutine() <= base+2 })
}

func TestSystemStreamEnds(t *testing.T) {
	shortStreams(t, 300*time.Millisecond, 50*time.Millisecond, time.Minute)
	f := &fakeStreamer{events: make(chan []byte, 4)}
	srv := streamServer(t, f)
	resp := openStream(t, context.Background(), srv, "/api/system/stream", member)
	br := bufio.NewReader(resp.Body)
	readEvent(t, br)
	readEvent(t, br)
	if e := readEvent(t, br); e != ": \n" {
		t.Fatalf("heartbeat: %q", e)
	}
	// After StreamMax the stream ends (the browser opens a new one, through /auth).
	for {
		if _, err := br.ReadString('\n'); err != nil {
			break
		}
	}
	eventually(t, "closed after StreamMax", func() bool { return f.canceled.Load() == 1 })

	// The sampler ends a stream that fell behind (it closes its events).
	g := &fakeStreamer{events: make(chan []byte)}
	srv = streamServer(t, g)
	resp = openStream(t, context.Background(), srv, "/api/system/stream", member)
	br = bufio.NewReader(resp.Body)
	readEvent(t, br)
	readEvent(t, br)
	close(g.events)
	for {
		if _, err := br.ReadString('\n'); err != nil {
			break
		}
	}
	eventually(t, "closed when the sampler dropped it", func() bool { return g.canceled.Load() == 1 })
}

func TestSystemStreamWithoutSampler(t *testing.T) {
	s, _ := dashServer(t)
	if w := get(s, "/api/system/stream", member); w.Code != 503 {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestStreamsKeepTheirRoutesAccess(t *testing.T) {
	for _, role := range []string{"admin", "member", "invited", "api"} {
		if PathAllowed(role, "/api/system/stream") != PathAllowed(role, "/api/system") {
			t.Error(role, "system")
		}
		if PathAllowed(role, "/api/projects/checks/stream") != PathAllowed(role, "/api/projects/checks") {
			t.Error(role, "checks")
		}
	}
	for _, p := range []string{"/api/system/stream", "/api/projects/checks/stream"} {
		if realIdentity(p) {
			t.Error(p, "is read as the person being viewed, as its polled route")
		}
	}
}

// checksHelper answers checks from answers in turn (the last one again once they run
// out), recording each request.
type checksHelper struct {
	mu      sync.Mutex
	seen    []map[string]any
	answers []helperclient.Answer
}

func (h *checksHelper) install(t *testing.T) {
	old := HelperRequest
	HelperRequest = func(payload map[string]any, socket string, timeout time.Duration) (helperclient.Answer, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.seen = append(h.seen, payload)
		a := h.answers[0]
		if len(h.answers) > 1 {
			h.answers = h.answers[1:]
		}
		return a, nil
	}
	t.Cleanup(func() { HelperRequest = old })
}

func (h *checksHelper) requests() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]map[string]any{}, h.seen...)
}

func checksServer(t *testing.T) *httptest.Server {
	s, _ := dashServer(t)
	srv := httptest.NewServer(logRequests(limit(MaxRequests, s)))
	t.Cleanup(srv.Close)
	return srv
}

func TestChecksStream(t *testing.T) {
	shortStreams(t, time.Minute, time.Minute, 20*time.Millisecond)
	running := func(current string) helperclient.Answer {
		return helperclient.Answer{"ok": true, "running": true, "current": current, "checks": []any{}}
	}
	h := &checksHelper{answers: []helperclient.Answer{running("test"), running("test"), running("test"), running("lint"),
		{"ok": true, "running": false, "current": "", "checks": []any{}}}}
	h.install(t)
	srv := checksServer(t)
	resp := openStream(t, context.Background(), srv, "/api/projects/checks/stream?name=web", member)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal(resp.StatusCode)
	}
	br := bufio.NewReader(resp.Body)
	readEvent(t, br) // retry
	var got []string
	for {
		e := readEvent(t, br)
		got = append(got, e)
		if strings.HasPrefix(e, "event: end") {
			break
		}
	}
	// Only changes are sent: test (once), lint, the finished answer, then end.
	if len(got) != 4 || !strings.Contains(got[0], `"current":"test"`) || !strings.Contains(got[1], `"current":"lint"`) ||
		!strings.Contains(got[2], `"running":false`) || got[3] != "event: end\ndata: {}\n" {
		t.Fatalf("%q", got)
	}
	if _, err := br.ReadString('\n'); err == nil {
		t.Fatal("the stream ends after end")
	}
	reqs := h.requests()
	if len(reqs) != 5 {
		t.Fatal(len(reqs))
	}
	for _, p := range reqs {
		if p["op"] != "checks" || p["login"] != "pat@example.com" || p["name"] != "web" {
			t.Fatal(p)
		}
	}
}

func TestChecksStreamClosesWithThePage(t *testing.T) {
	shortStreams(t, time.Minute, time.Minute, 10*time.Millisecond)
	base := runtime.NumGoroutine()
	h := &checksHelper{answers: []helperclient.Answer{{"ok": true, "running": true, "checks": []any{}}}}
	h.install(t)
	srv := checksServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	resp := openStream(t, ctx, srv, "/api/projects/checks/stream?name=web", member)
	br := bufio.NewReader(resp.Body)
	readEvent(t, br)
	readEvent(t, br)
	cancel()
	time.Sleep(50 * time.Millisecond)
	n := len(h.requests())
	time.Sleep(100 * time.Millisecond)
	if len(h.requests()) != n {
		t.Fatal("still reading the checks after the page went")
	}
	srv.CloseClientConnections()
	eventually(t, "goroutines left", func() bool { return runtime.NumGoroutine() <= base+2 })
}

func TestChecksStreamRefusalsAsThePolledRoute(t *testing.T) {
	s, _ := dashServer(t)
	refused := helperclient.Answer{"ok": false, "error": "no project called web"}
	fakeHelper(t, func(map[string]any) helperclient.Answer { return refused })
	for _, path := range []string{"/api/projects/checks?name=web", "/api/projects/checks/stream?name=web"} {
		w := get(s, path, member)
		if w.Code != 400 || decode(t, w)["error"] != "no project called web" {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	HelperRequest = func(map[string]any, string, time.Duration) (helperclient.Answer, error) {
		return nil, helperclient.ErrNoHelper
	}
	if w := get(s, "/api/projects/checks/stream?name=web", member); w.Code != 503 {
		t.Fatal(w.Code)
	}
}

func TestChecksStreamAuditsAnAdminActingOnce(t *testing.T) {
	shortStreams(t, time.Minute, time.Minute, 10*time.Millisecond)
	var mu sync.Mutex
	var lines []string
	defer audit.Capture(func(text string) { mu.Lock(); lines = append(lines, text); mu.Unlock() })()
	h := &checksHelper{answers: []helperclient.Answer{{"ok": true, "running": true}, {"ok": true, "running": true},
		{"ok": true, "running": false}}}
	h.install(t)
	srv := checksServer(t)
	hdr := map[string]string{"X-Tinyguy-Role": "member", "X-Tailnet-User": "pat@example.com", "X-Tinyguy-User": "pat",
		"X-Tinyguy-Actor": "alice@example.com"}
	resp := openStream(t, context.Background(), srv, "/api/projects/checks/stream?name=web", hdr)
	br := bufio.NewReader(resp.Body)
	for {
		if _, err := br.ReadString('\n'); err != nil {
			break
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(lines) != 1 || lines[0] != "as=pat@example.com op=checks name=web by=alice@example.com" {
		t.Fatal(lines)
	}
}
