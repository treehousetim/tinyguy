package dashboard

import (
	"crypto/rand"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// LiveHub is live help between an admin and a person, in memory (a restart ends it all):
//
//   - impersonation: admin login -> the person they're acting as (View as), 1 hour;
//   - watches: an admin following one of a person's tmux sessions (view / draw / help);
//   - events: what the person's dashboard is told (who's watching, the admin's drawings),
//     fetched by long-poll;
//   - activity: when the person last used the mouse or keys on a watched terminal, which
//     pauses the admin's typing in help mode (Quiet seconds).
//
// It is the foundation's Hub (Saw, Impersonating).
type LiveHub struct {
	// Clock is the time in seconds (time.time; tests: a fake).
	Clock func() float64
	// Wait waits up to secs for changed to close (a condition variable's timed wait; the
	// hub's lock is released meanwhile). Tests replace it.
	Wait func(changed <-chan struct{}, secs float64)

	mu       sync.Mutex
	changed  chan struct{}
	imp      map[string]*impersonation
	impOrder []string
	watches  map[string]*Watch
	wOrder   []string
	events   []hubEvent
	seq      int64
	activity map[[2]string]float64
	// Screen mirror (Watch → Their screen): each person's latest page snapshot, kept only
	// while an admin watches their screen (session "~page"), in memory.
	mirror map[string]*mirrorEntry
	// When each login last asked the dashboard anything (an open page asks every few
	// seconds): Reboot now's list of who is working. In memory only.
	seen map[string]float64
}

const (
	ImpersonateTTL = 3600 // seconds
	WatchTTL       = 45   // a watch without a heartbeat for this long is over
	Quiet          = 2.0  // help mode waits this long after the person's own input
	// PageSession is the screen mirror's session name.
	PageSession = "~page"
)

type impersonation struct {
	Impersonation
	admin string
	until float64
}

// Watch is an admin following one of a person's sessions.
type Watch struct {
	Admin, Unix, Session, Mode string
	seen                       float64
}

type hubEvent struct {
	seq  int64
	unix string
	ev   *pyjson.Ordered
}

type mirrorEntry struct {
	seq, htmlSeq int64
	vals         map[string]any
}

// NewLiveHub is an empty hub; clock nil is the time now.
func NewLiveHub(clock func() float64) *LiveHub {
	if clock == nil {
		clock = func() float64 { return float64(time.Now().UnixNano()) / 1e9 }
	}
	return &LiveHub{
		Clock: clock,
		Wait: func(ch <-chan struct{}, secs float64) {
			t := time.NewTimer(time.Duration(secs * float64(time.Second)))
			defer t.Stop()
			select {
			case <-ch:
			case <-t.C:
			}
		},
		changed:  make(chan struct{}),
		imp:      map[string]*impersonation{},
		watches:  map[string]*Watch{},
		seq:      1, // never 0: since=0 is a page's first call (answered at once), so a later call never asks for it
		activity: map[[2]string]float64{},
		mirror:   map[string]*mirrorEntry{},
		seen:     map[string]float64{},
	}
}

func (h *LiveHub) notifyAll() {
	close(h.changed)
	h.changed = make(chan struct{})
}

// waitLocked waits (lock held on entry and on return) up to secs for a change.
func (h *LiveHub) waitLocked(secs float64) {
	ch := h.changed
	h.mu.Unlock()
	h.Wait(ch, secs)
	h.mu.Lock()
}

func without(xs []string, x string) []string {
	for i, y := range xs {
		if y == x {
			return append(xs[:i:i], xs[i+1:]...)
		}
	}
	return xs
}

// -- who has the dashboard open

// Saw notes that login asked the dashboard something.
func (h *LiveHub) Saw(login string) {
	if login == "" {
		return
	}
	h.mu.Lock()
	h.seen[strings.ToLower(login)] = h.Clock()
	h.mu.Unlock()
}

// Seen is one login of Recent.
type Seen struct {
	Login string `json:"login"`
	Ago   int64  `json:"ago"`
}

// Recent is the logins seen in the last within seconds, most recent first, with seconds since.
func (h *LiveHub) Recent(within float64) []Seen {
	now := h.Clock()
	type item struct {
		t float64
		k string
	}
	var items []item
	h.mu.Lock()
	for k, t := range h.seen {
		if now-t <= within {
			items = append(items, item{t, k})
		}
	}
	h.mu.Unlock()
	sort.Slice(items, func(i, j int) bool {
		if items[i].t != items[j].t {
			return items[i].t > items[j].t
		}
		return items[i].k > items[j].k
	})
	out := []Seen{}
	for _, x := range items {
		out = append(out, Seen{x.k, int64(now - x.t)})
	}
	return out
}

// -- impersonation

// Impersonating is whom adminLogin is viewing the dashboard as, or nil (an hour at most).
func (h *LiveHub) Impersonating(adminLogin string) *Impersonation {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := strings.ToLower(adminLogin)
	x := h.imp[key]
	if x == nil {
		return nil
	}
	if x.until < h.Clock() {
		delete(h.imp, key)
		h.impOrder = without(h.impOrder, key)
		h.emit(x.Unix, h.presenceEvent(x.Unix))
		return nil
	}
	imp := x.Impersonation
	return &imp
}

// Impersonate starts adminLogin viewing the dashboard as target.
func (h *LiveHub) Impersonate(adminLogin string, target Impersonation) {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := strings.ToLower(adminLogin)
	if _, ok := h.imp[key]; !ok {
		h.impOrder = append(h.impOrder, key)
	}
	h.imp[key] = &impersonation{target, adminLogin, h.Clock() + ImpersonateTTL}
	h.emit(target.Unix, h.presenceEvent(target.Unix))
}

// StopImpersonating ends it; whom they were viewing as, or nil.
func (h *LiveHub) StopImpersonating(adminLogin string) *Impersonation {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := strings.ToLower(adminLogin)
	x := h.imp[key]
	if x == nil {
		return nil
	}
	delete(h.imp, key)
	h.impOrder = without(h.impOrder, key)
	h.emit(x.Unix, h.presenceEvent(x.Unix))
	imp := x.Impersonation
	return &imp
}

// -- watches

func (h *LiveHub) live() {
	now := h.Clock()
	for _, wid := range append([]string{}, h.wOrder...) {
		x := h.watches[wid]
		if now-x.seen > WatchTTL {
			delete(h.watches, wid)
			h.wOrder = without(h.wOrder, wid)
			h.emit(x.Unix, h.presenceEvent(x.Unix))
		}
	}
}

func tokenHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// StartWatch starts adminLogin watching unix's session; the watch's id.
func (h *LiveHub) StartWatch(adminLogin, unix, session string) string {
	wid := tokenHex(8)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.live()
	h.watches[wid] = &Watch{Admin: adminLogin, Unix: unix, Session: session, Mode: "view", seen: h.Clock()}
	h.wOrder = append(h.wOrder, wid)
	h.emit(unix, h.presenceEvent(unix))
	return wid
}

// GetWatch is the watch wid when adminLogin started it and it hasn't ended.
func (h *LiveHub) GetWatch(wid, adminLogin string) (Watch, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.live()
	x := h.watches[wid]
	if x == nil || x.Admin != adminLogin {
		return Watch{}, false
	}
	return *x, true
}

// Beat is the watch's heartbeat, and a change of mode (view, draw or help) when mode is one.
func (h *LiveHub) Beat(wid, adminLogin string, mode any) (Watch, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	x := h.watches[wid]
	if x == nil || x.Admin != adminLogin {
		return Watch{}, false
	}
	x.seen = h.Clock()
	if m, ok := mode.(string); ok && (m == "view" || m == "draw" || m == "help") && m != x.Mode {
		x.Mode = m
		h.emit(x.Unix, h.presenceEvent(x.Unix))
	}
	return *x, true
}

// StopWatch ends the watch; what it was.
func (h *LiveHub) StopWatch(wid, adminLogin string) (Watch, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	x := h.watches[wid]
	if x == nil || x.Admin != adminLogin {
		return Watch{}, false
	}
	delete(h.watches, wid)
	h.wOrder = without(h.wOrder, wid)
	h.emit(x.Unix, h.presenceEvent(x.Unix))
	return *x, true
}

// -- what the person sees

func (h *LiveHub) presenceEvent(unix string) *pyjson.Ordered {
	now := h.Clock()
	watching := []*pyjson.Ordered{}
	for _, wid := range h.wOrder {
		x := h.watches[wid]
		if x.Unix == unix && now-x.seen <= WatchTTL {
			watching = append(watching, pyjson.NewOrdered("admin", x.Admin, "session", x.Session, "mode", x.Mode))
		}
	}
	acting := []string{}
	for _, k := range h.impOrder {
		x := h.imp[k]
		if x.Unix == unix && x.until >= now {
			acting = append(acting, x.admin)
		}
	}
	return pyjson.NewOrdered("type", "presence", "watching", watching, "acting", acting)
}

// Presence is who is watching unix and who is acting as them.
func (h *LiveHub) Presence(unix string) *pyjson.Ordered {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.live()
	return h.presenceEvent(unix)
}

func (h *LiveHub) emit(unix string, ev *pyjson.Ordered) {
	h.seq++
	h.events = append(h.events, hubEvent{h.seq, unix, ev})
	if len(h.events) > 500 {
		h.events = append([]hubEvent{}, h.events[len(h.events)-500:]...)
	}
	h.notifyAll()
}

// Seq is the latest event's number.
func (h *LiveHub) Seq() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seq
}

// Draw tells the watched person about an admin's drawing (ev: kind and pts).
func (h *LiveHub) Draw(x Watch, ev *pyjson.Ordered) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := pyjson.NewOrdered()
	for _, k := range ev.Keys() {
		v, _ := ev.Get(k)
		out.Set(k, v)
	}
	out.Set("type", "draw").Set("session", x.Session).Set("admin", x.Admin)
	h.emit(x.Unix, out)
}

// Poll is the events for unix after since (waits up to timeout seconds for one).
func (h *LiveHub) Poll(unix string, since int64, timeout float64) (int64, []*pyjson.Ordered) {
	end := h.Clock() + timeout
	h.mu.Lock()
	defer h.mu.Unlock()
	for {
		out := []*pyjson.Ordered{}
		for _, e := range h.events {
			if e.seq > since && e.unix == unix {
				out = append(out, e.ev)
			}
		}
		left := end - h.Clock()
		if len(out) > 0 || left <= 0 {
			return h.seq, out
		}
		h.waitLocked(min(left, 5.0))
	}
}

// -- screen mirror

func (h *LiveHub) pageWatchedLocked(unix string) bool {
	h.live()
	for _, x := range h.watches {
		if x.Unix == unix && x.Session == PageSession {
			return true
		}
	}
	return false
}

// PageWatched is whether an admin watches unix's screen.
func (h *LiveHub) PageWatched(unix string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pageWatchedLocked(unix)
}

var pageKeys = []string{"path", "title", "vw", "vh", "scroll", "pointer"}

// PageReport is the person's page: its view (path, size, scroll, pointer) and, when it
// changed, its HTML. Kept only while someone watches their screen; true if so.
func (h *LiveHub) PageReport(unix string, report map[string]any) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.pageWatchedLocked(unix) {
		delete(h.mirror, unix)
		return false
	}
	m := h.mirror[unix]
	if m == nil {
		m = &mirrorEntry{vals: map[string]any{}}
		h.mirror[unix] = m
	}
	m.seq++
	for _, k := range pageKeys {
		if v, ok := report[k]; ok {
			m.vals[k] = v
		}
	}
	if s, ok := report["html"].(string); ok {
		m.vals["html"] = s
		m.htmlSeq = m.seq
	}
	m.vals["at"] = h.Clock()
	h.notifyAll()
	return true
}

// PageRead is the latest snapshot after since (waits up to timeout seconds); the HTML only
// when it changed after htmlSince.
func (h *LiveHub) PageRead(unix string, since, htmlSince int64, timeout float64) *pyjson.Ordered {
	end := h.Clock() + timeout
	h.mu.Lock()
	defer h.mu.Unlock()
	var m *mirrorEntry
	for {
		m = h.mirror[unix]
		left := end - h.Clock()
		if (m != nil && m.seq > since) || left <= 0 {
			break
		}
		h.waitLocked(min(left, 2.0))
	}
	if m == nil {
		return pyjson.NewOrdered("seq", since, "waiting", true)
	}
	out := pyjson.NewOrdered("seq", m.seq, "html_seq", m.htmlSeq)
	for _, k := range append(append([]string{}, pageKeys...), "at") {
		out.Set(k, m.vals[k])
	}
	if m.htmlSeq > htmlSince {
		html, _ := m.vals["html"].(string)
		out.Set("html", html)
	}
	return out
}

// hasMirror is whether a snapshot of unix's page is kept (tests).
func (h *LiveHub) hasMirror(unix string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.mirror[unix]
	return ok
}

// -- the person's own input pauses help mode

// Touch notes the person's own input on a session.
func (h *LiveHub) Touch(unix, session string) {
	h.mu.Lock()
	h.activity[[2]string{unix, session}] = h.Clock()
	h.mu.Unlock()
}

// IsQuiet is whether the person has been quiet on the session for Quiet seconds.
func (h *LiveHub) IsQuiet(unix, session string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.Clock()-h.activity[[2]string{unix, session}] >= Quiet
}
