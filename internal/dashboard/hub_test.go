package dashboard

// The live-help hub (tests/test_core.py's HubTests and WatchPollLoopTests).

import (
	"testing"

	"github.com/treehousetim/tinyguy/internal/pyjson"
)

func fakeClockHub() (*LiveHub, *float64) {
	now := 1000.0
	return NewLiveHub(func() float64 { return now }), &now
}

func val(o *pyjson.Ordered, k string) any {
	v, _ := o.Get(k)
	return v
}

func TestScreenMirrorOnlyWhileWatched(t *testing.T) {
	h, _ := fakeClockHub()
	if h.PageReport("pat", map[string]any{"path": "/", "html": "<p>x</p>"}) || h.hasMirror("pat") { // nobody watching: dropped
		t.Fatal("kept without a watch")
	}
	wid := h.StartWatch("alice@x", "pat", PageSession)
	if !h.PageReport("pat", map[string]any{"path": "/welcome", "vw": 800, "vh": 600, "html": "<p>one</p>"}) {
		t.Fatal("not kept while watched")
	}
	r := h.PageRead("pat", 0, 0, 0)
	if val(r, "path") != "/welcome" || val(r, "html") != "<p>one</p>" || val(r, "vw") != 800 {
		t.Fatal(pyjson.String(r))
	}
	h.PageReport("pat", map[string]any{"pointer": []any{10, 20}}) // a pointer move: no new HTML
	r2 := h.PageRead("pat", val(r, "seq").(int64), val(r, "html_seq").(int64), 0)
	if pyjson.String(val(r2, "pointer")) != "[10, 20]" {
		t.Fatal(pyjson.String(r2))
	}
	if _, ok := r2.Get("html"); ok {
		t.Fatal("html again", pyjson.String(r2))
	}
	h.StopWatch(wid, "alice@x")
	if h.PageReport("pat", map[string]any{"html": "<p>two</p>"}) || h.hasMirror("pat") { // watch over: forgotten
		t.Fatal("kept after the watch")
	}
}

func TestWatchPresenceModesAndDrawings(t *testing.T) {
	h, _ := fakeClockHub()
	wid := h.StartWatch("alice@x", "pat", "claude-web")
	seq, evs := h.Poll("pat", 0, 0)
	if got := pyjson.String(val(evs[len(evs)-1], "watching")); got != `[{"admin": "alice@x", "session": "claude-web", "mode": "view"}]` {
		t.Fatal(got)
	}
	if _, ok := h.Beat(wid, "someone@else", nil); ok { // only the admin who started it
		t.Fatal("someone else's beat")
	}
	h.Beat(wid, "alice@x", "help")
	x, _ := h.GetWatch(wid, "alice@x")
	h.Draw(x, pyjson.NewOrdered("kind", "dot", "pts", []any{[]any{3, 4}}))
	_, evs = h.Poll("pat", seq, 0)
	if len(evs) != 2 || val(evs[0], "type") != "presence" || val(evs[1], "type") != "draw" {
		t.Fatal(pyjson.String(evs))
	}
	w0 := val(evs[0], "watching").([]*pyjson.Ordered)[0]
	if val(w0, "mode") != "help" || val(evs[1], "session") != "claude-web" || pyjson.String(val(evs[1], "pts")) != "[[3, 4]]" {
		t.Fatal(pyjson.String(evs))
	}
	if _, evs := h.Poll("bob", 0, 0); len(evs) != 0 { // nobody else's
		t.Fatal(pyjson.String(evs))
	}
	h.StopWatch(wid, "alice@x")
	if pyjson.String(val(h.Presence("pat"), "watching")) != "[]" {
		t.Fatal("still watching")
	}
}

func TestQuietAfterTheirInput(t *testing.T) {
	h, now := fakeClockHub()
	if !h.IsQuiet("pat", "home") {
		t.Fatal("quiet at first")
	}
	h.Touch("pat", "home")
	if h.IsQuiet("pat", "home") {
		t.Fatal("just typed")
	}
	*now += 2.1
	if !h.IsQuiet("pat", "home") {
		t.Fatal("quiet again")
	}
}

func TestThingsEndByThemselves(t *testing.T) {
	h, now := fakeClockHub()
	wid := h.StartWatch("alice@x", "pat", "home")
	h.Impersonate("alice@x", Impersonation{Login: "pat@x", Unix: "pat", Role: "member"})
	*now += WatchTTL + 1
	if _, ok := h.GetWatch(wid, "alice@x"); ok { // no heartbeat
		t.Fatal("watch without a heartbeat")
	}
	if h.Impersonating("alice@x") == nil {
		t.Fatal("ended too soon")
	}
	*now += ImpersonateTTL
	if h.Impersonating("alice@x") != nil { // an hour at most
		t.Fatal("more than an hour")
	}
	if got := pyjson.String(h.Presence("pat")); got != `{"type": "presence", "watching": [], "acting": []}` {
		t.Fatal(got)
	}
}

func TestRecentMostRecentFirst(t *testing.T) {
	h, now := fakeClockHub()
	h.Saw("Pat@x")
	*now += 10
	h.Saw("alice@x")
	h.Saw("")
	*now += 5
	if got := pyjson.String(h.Recent(300)); got != `[{"login": "alice@x", "ago": 5}, {"login": "pat@x", "ago": 15}]` {
		t.Fatal(got)
	}
	*now += 300
	if got := h.Recent(300); len(got) != 0 {
		t.Fatal(got)
	}
}

// A page's watch poll: the first call (since=0) is answered at once; every later call waits
// for news. The counter it hands back is never 0, so a page that has seen no events doesn't
// ask with since=0 again and again (a dashboard tab did ~17 requests a second).
func TestCounterNeverZeroAndLaterCallsWait(t *testing.T) {
	h, now := fakeClockHub()
	if h.Seq() < 1 {
		t.Fatal(h.Seq())
	}
	waited := 0.0
	h.Wait = func(_ <-chan struct{}, secs float64) {
		waited += secs
		*now += secs
	}
	seq, events := h.Poll("alice", h.Seq(), 25)
	if len(events) != 0 || waited < 25 || seq < 1 { // it waited the whole time for news
		t.Fatal(seq, events, waited)
	}
}
