package sysmon

// The panel's stream (/api/system/stream): each sample, sent as it is taken, to every open
// stream. A subscriber gets the whole answer first ("snapshot"), then one "tick" per sample:
// the newest value of each history series and the latest details, which the page appends
// to its copy of the history. The host facts go out ("info") only when they were read
// again. Each event is encoded once, however many streams are open.

import (
	"encoding/json"
	"sync"

	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// StreamBuffer is how many events may wait for one stream. A stream that falls this far
// behind is ended (its page reconnects and starts again from a snapshot), so the sampler
// never waits for a slow reader.
const StreamBuffer = 8

type subscriber struct {
	ch   chan []byte
	seq  uint64          // the newest sample it has (its snapshot's, then each tick's)
	info *pyjson.Ordered // the host facts it has
}

// Event is one server-sent event: "event: <name>\ndata: <data>\n\n". data is one line
// (compact JSON).
func Event(name string, data []byte) []byte {
	b := make([]byte, 0, len(name)+len(data)+16)
	b = append(b, "event: "...)
	b = append(b, name...)
	b = append(b, "\ndata: "...)
	b = append(b, data...)
	return append(b, "\n\n"...)
}

// Subscribe opens a stream: first is the "snapshot" event, events receives each later
// event, and cancel closes the stream. events is closed when the stream falls
// StreamBuffer events behind. An open stream counts as watching the panel; WatchFor
// counts from when the last one closes.
func (s *Sampler) Subscribe() (first []byte, events <-chan []byte, cancel func()) {
	info := s.watch() // after a quiet spell: the details read again first
	s.mu.Lock()
	s.streams++ // watched from here on, so the details keep refreshing
	s.mu.Unlock()
	s.subsMu.Lock()
	data, seq := s.frame(info, true)
	b, err := json.Marshal(data)
	if err != nil {
		b = []byte(`{"error": "the answer doesn't encode"}`)
	}
	sub := &subscriber{ch: make(chan []byte, StreamBuffer), seq: seq, info: info}
	s.subs[sub] = struct{}{}
	s.subsMu.Unlock()
	var once sync.Once
	return Event("snapshot", b), sub.ch, func() { once.Do(func() { s.unsubscribe(sub) }) }
}

func (s *Sampler) unsubscribe(sub *subscriber) {
	s.subsMu.Lock()
	if _, ok := s.subs[sub]; ok {
		delete(s.subs, sub)
		close(sub.ch)
	}
	s.subsMu.Unlock()
	s.mu.Lock()
	s.streams--
	if s.streams == 0 {
		s.watchedAt = s.Now() // WatchFor counts from here
	}
	s.mu.Unlock()
}

// Streams is how many streams are open.
func (s *Sampler) Streams() int {
	s.subsMu.Lock()
	defer s.subsMu.Unlock()
	return len(s.subs)
}

// broadcast sends the newest sample to every open stream (nothing to do without one).
func (s *Sampler) broadcast() {
	s.subsMu.Lock()
	defer s.subsMu.Unlock()
	if len(s.subs) == 0 {
		return
	}
	info := s.Facts() // kept for InfoEvery: read again as often as the panel's answers did
	data, seq := s.frame(nil, false)
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	tick := Event("tick", b)
	var infoEvent []byte
	for sub := range s.subs {
		if sub.seq >= seq { // its snapshot already has this sample
			continue
		}
		var send [][]byte
		if sub.info != info {
			if infoEvent == nil {
				ib, err := json.Marshal(info)
				if err != nil {
					continue
				}
				infoEvent = Event("info", ib)
			}
			send = append(send, infoEvent)
		}
		send = append(send, tick)
		if cap(sub.ch)-len(sub.ch) < len(send) { // too far behind: end it
			delete(s.subs, sub)
			close(sub.ch)
			continue
		}
		for _, e := range send {
			sub.ch <- e
		}
		sub.seq, sub.info = seq, info
	}
}
