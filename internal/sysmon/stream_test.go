package sysmon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// streamSampler is a fake sampler whose host facts stay the same (HostFacts keeps them).
func streamSampler() *fakeSampler {
	f := newFakeSampler()
	info := pyjson.NewOrdered("os", "debian")
	f.Facts = func() *pyjson.Ordered { f.facts++; return info }
	return f
}

// sample takes one sample (every series = v) and sends it, as run does.
func (f *fakeSampler) sample(v float64) {
	f.mu.Lock()
	f.seq++
	for _, k := range histKeys {
		f.push(k, v)
	}
	f.mu.Unlock()
	f.broadcast()
}

// parseEvent splits "event: name\ndata: json\n\n".
func parseEvent(t *testing.T, e []byte) (string, map[string]any) {
	t.Helper()
	s := string(e)
	if !strings.HasPrefix(s, "event: ") || !strings.HasSuffix(s, "\n\n") || strings.Count(s, "\n") != 3 {
		t.Fatalf("not one event: %q", s)
	}
	name, data, _ := strings.Cut(strings.TrimSuffix(s[len("event: "):], "\n\n"), "\ndata: ")
	var d map[string]any
	if err := json.Unmarshal([]byte(data), &d); err != nil {
		t.Fatal(err, data)
	}
	return name, d
}

func recv(t *testing.T, ch <-chan []byte) []byte {
	t.Helper()
	select {
	case e, ok := <-ch:
		if !ok {
			t.Fatal("stream closed")
		}
		return e
	default:
		t.Fatal("no event waiting")
		return nil
	}
}

func none(t *testing.T, ch <-chan []byte) {
	t.Helper()
	select {
	case e := <-ch:
		t.Fatalf("unexpected event %q", e)
	default:
	}
}

func TestStreamSnapshotThenTicks(t *testing.T) {
	f := streamSampler()
	f.sample(1)
	f.sample(2)
	first, ch, cancel := f.Subscribe()
	defer cancel()
	name, d := parseEvent(t, first)
	if name != "snapshot" {
		t.Fatal(name)
	}
	if h := d["history"].(map[string]any)["cpu"].([]any); len(h) != 2 || h[1] != 2.0 {
		t.Fatal("history in the snapshot", h)
	}
	if _, ok := d["info"]; !ok {
		t.Fatal("info in the snapshot")
	}
	none(t, ch)
	f.sample(3)
	name, d = parseEvent(t, recv(t, ch))
	if name != "tick" || d["sample"].(map[string]any)["cpu"] != 3.0 || d["keep"] != float64(History) {
		t.Fatal(name, d)
	}
	if _, ok := d["history"]; ok {
		t.Fatal("a tick carries only the newest sample")
	}
	if _, ok := d["info"]; ok {
		t.Fatal("info only when it was read again")
	}
	none(t, ch)
}

func TestStreamSkipsTheSampleItsSnapshotHas(t *testing.T) {
	f := streamSampler()
	sub := func() (<-chan []byte, func()) {
		_, ch, cancel := f.Subscribe()
		return ch, cancel
	}
	// A sample taken (seq 1) but not yet sent when the stream opens: its snapshot has it.
	f.mu.Lock()
	f.seq++
	for _, k := range histKeys {
		f.push(k, 1.0)
	}
	f.mu.Unlock()
	ch, cancel := sub()
	defer cancel()
	f.broadcast()
	none(t, ch)
	f.sample(2)
	if _, d := parseEvent(t, recv(t, ch)); d["sample"].(map[string]any)["cpu"] != 2.0 {
		t.Fatal(d)
	}
}

func TestStreamEncodesOncePerTickAndSendsInfoWhenRead(t *testing.T) {
	f := streamSampler()
	info := pyjson.NewOrdered("os", "one")
	f.Facts = func() *pyjson.Ordered { return info }
	_, a, cancelA := f.Subscribe()
	defer cancelA()
	_, b, cancelB := f.Subscribe()
	defer cancelB()
	f.sample(1)
	ea, eb := recv(t, a), recv(t, b)
	if &ea[0] != &eb[0] {
		t.Fatal("each stream got its own encoding")
	}
	info = pyjson.NewOrdered("os", "two") // read again (InfoEvery)
	f.sample(2)
	for _, ch := range []<-chan []byte{a, b} {
		name, d := parseEvent(t, recv(t, ch))
		if name != "info" || d["os"] != "two" {
			t.Fatal(name, d)
		}
		if name, _ := parseEvent(t, recv(t, ch)); name != "tick" {
			t.Fatal(name)
		}
	}
	f.sample(3)
	if name, _ := parseEvent(t, recv(t, a)); name != "tick" {
		t.Fatal("info once", name)
	}
}

func TestStreamEndsASlowReaderAndCleansUp(t *testing.T) {
	f := streamSampler()
	_, slow, cancelSlow := f.Subscribe()
	_, fast, cancelFast := f.Subscribe()
	if f.Streams() != 2 {
		t.Fatal(f.Streams())
	}
	for i := 0; i < StreamBuffer+1; i++ {
		f.sample(float64(i))
		recv(t, fast)
	}
	n := 0
	for range slow { // drained, then closed
		n++
	}
	if n != StreamBuffer || f.Streams() != 1 {
		t.Fatal("slow reader", n, f.Streams())
	}
	cancelSlow()
	cancelSlow() // twice is harmless
	cancelFast()
	if _, open := <-fast; open || f.Streams() != 0 {
		t.Fatal("cancel closes the stream", f.Streams())
	}
	f.mu.Lock()
	streams := f.streams
	f.mu.Unlock()
	if streams != 0 {
		t.Fatal("watching streams", streams)
	}
	f.sample(9) // nobody left: nothing to send
}

func TestStreamCountsAsWatching(t *testing.T) {
	f := streamSampler()
	_, _, cancel := f.Subscribe()
	if f.top != 1 || f.docker != 1 {
		t.Fatal("the first stream after a quiet spell reads them first", f.top, f.docker)
	}
	// Open for longer than WatchFor, with no answers: they keep their cadence.
	for i := 0; i < int(2*WatchFor/Interval); i++ {
		f.tick(Interval)
	}
	if f.top < int(2*WatchFor/ProcsEvery) {
		t.Fatal("stopped while a stream was open", f.top, f.docker)
	}
	cancel()
	// WatchFor from the stream's end, as from the panel's last answer.
	f.now = f.now.Add(WatchFor - 10*time.Second)
	top := f.top
	f.tick(ProcsEvery)
	if f.top == top {
		t.Fatal("WatchFor counts from when the last stream closed")
	}
	f.now = f.now.Add(WatchFor)
	top = f.top
	for i := 0; i < 20; i++ {
		f.tick(Interval)
	}
	if f.top != top {
		t.Fatal("ran after WatchFor", f.top-top)
	}
}

func TestEventFormat(t *testing.T) {
	if got := string(Event("tick", []byte(`{"a": 1}`))); got != "event: tick\ndata: {\"a\": 1}\n\n" {
		t.Fatalf("%q", got)
	}
}

// The snapshot with each tick appended (as sysviz.js does) is the history /api/system
// answers, also once it is full.
func TestStreamRebuildsTheAnswersHistory(t *testing.T) {
	f := streamSampler()
	f.sample(0)
	first, ch, cancel := f.Subscribe()
	defer cancel()
	_, d := parseEvent(t, first)
	hist := d["history"].(map[string]any)
	for i := 1; i <= History+20; i++ {
		f.sample(float64(i))
		_, tick := parseEvent(t, recv(t, ch))
		keep := int(tick["keep"].(float64))
		for k, v := range tick["sample"].(map[string]any) {
			h := append(hist[k].([]any), v)
			if len(h) > keep {
				h = h[len(h)-keep:]
			}
			hist[k] = h
		}
	}
	b, _ := json.Marshal(f.Snapshot())
	var want map[string]any
	json.Unmarshal(b, &want)
	got, _ := json.Marshal(hist)
	w, _ := json.Marshal(want["history"])
	if string(got) != string(w) {
		t.Fatalf("rebuilt %s\nanswer  %s", got, w)
	}
}
