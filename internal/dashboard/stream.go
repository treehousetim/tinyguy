package dashboard

// Server-sent event streams: the System panel (/api/system/stream) and a copy's Checks
// panel while its checks run (/api/projects/checks/stream). One long GET per open panel
// replaces a request every few seconds, so Caddy asks /auth once per stream instead of once
// per update. Each path keeps the access rules of its polled route (/api/system,
// /api/projects/checks), which the page falls back to when a stream fails. A stream ends
// when the page closes it, after StreamMax (the browser reconnects, and /auth decides
// again), or when the dashboard stops.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/sysmon"
)

// Streamer is /api/system/stream's source (sysmon's Sampler).
type Streamer interface {
	Subscribe() (first []byte, events <-chan []byte, cancel func())
}

// Stream timings (variables: tests shorten them).
var (
	// StreamMax is how long one stream lasts; the browser then opens a new one.
	StreamMax = 10 * time.Minute
	// StreamHeartbeat is the longest a stream stays silent: a comment line keeps proxies
	// from closing it.
	StreamHeartbeat = 25 * time.Second
	// StreamWriteTimeout is how long one event may take to reach the browser before the
	// stream is ended.
	StreamWriteTimeout = 30 * time.Second
	// ChecksEvery is how often a checks stream reads the checks (the panel's poll was
	// every 3 s); an event goes out only when the answer changed.
	ChecksEvery = 3 * time.Second
)

// streamRetry tells EventSource how long to wait before reconnecting (ms).
const streamRetry = "retry: 3000\n\n"

// stream is one open event stream.
type stream struct {
	c    *Ctx
	rc   *http.ResponseController
	last time.Time // the last write
}

// startStream answers 200 with an event stream and returns it.
func (c *Ctx) startStream() *stream {
	c.sent = true
	h := c.W.Header()
	h.Set("Server", "tinyguy-dashboard")
	for _, kv := range SecurityHeaders {
		h.Set(kv[0], kv[1])
	}
	h.Set("Content-Type", "text/event-stream")
	h.Set("X-Accel-Buffering", "no")
	c.W.WriteHeader(200)
	st := &stream{c: c, rc: http.NewResponseController(c.W)}
	st.write([]byte(streamRetry))
	return st
}

// write sends b at once; false when the browser is gone or too slow.
func (st *stream) write(b []byte) bool {
	st.rc.SetWriteDeadline(time.Now().Add(StreamWriteTimeout))
	if _, err := st.c.W.Write(b); err != nil {
		return false
	}
	st.last = time.Now()
	return st.rc.Flush() == nil
}

// beat writes a comment line when the stream has been silent for StreamHeartbeat.
func (st *stream) beat() bool {
	if time.Since(st.last) < StreamHeartbeat {
		return true
	}
	return st.write([]byte(": \n\n"))
}

// systemStream is /api/system/stream: the System panel's samples as they are taken.
func (r *Routes) systemStream(c *Ctx) {
	src, ok := r.Sampler.(Streamer)
	if !ok {
		c.JSON(map[string]any{"error": "sampler not running"}, 503)
		return
	}
	if c.R.Method == "HEAD" {
		c.Send(200, nil, "text/event-stream", nil)
		return
	}
	first, events, cancel := src.Subscribe()
	defer cancel()
	st := c.startStream()
	if !st.write(first) {
		return
	}
	end := time.NewTimer(StreamMax)
	defer end.Stop()
	beat := time.NewTicker(StreamHeartbeat)
	defer beat.Stop()
	done := c.R.Context().Done()
	for {
		select {
		case <-done:
			return
		case <-end.C:
			return
		case <-beat.C:
			if !st.beat() {
				return
			}
		case e, open := <-events:
			if !open || !st.write(e) {
				return
			}
		}
	}
}

// checksStream is /api/projects/checks/stream?name=: the copy's checks (the helper's
// checks op, as /api/projects/checks answers it) each time the answer changes, while they
// run. Once they aren't running the last answer is sent, then "end", and the stream ends.
// An answer that isn't ok before the stream starts is given as /api/projects/checks gives
// it.
func (r *Routes) checksStream(c *Ctx) {
	if c.R.Method == "HEAD" {
		c.Send(200, nil, "text/event-stream", nil)
		return
	}
	name := q1(c, "name")
	payload := map[string]any{"op": "checks", "login": c.Login(), "name": name}
	if actor := c.Header("X-Tinyguy-Actor"); actor != "" { // an admin acting as this person: on the record
		Audit(fmt.Sprintf("as=%s op=checks name=%s by=%s", c.Login(), name, actor))
	}
	resp, failed, code := c.askHelper(payload)
	if failed != nil || code != 200 {
		if failed == nil {
			failed = resp
		}
		c.JSON(failed, code)
		return
	}
	st := c.startStream()
	var last []byte
	// send writes the answer when it changed; more is false once the stream should end.
	send := func(resp helperclient.Answer) (more bool) {
		b, err := json.Marshal(resp)
		if err != nil {
			return false
		}
		if !bytes.Equal(b, last) {
			if !st.write(sysmon.Event("checks", b)) {
				return false
			}
			last = b
		}
		if !resp.OK(true) || !pystr.Truthy(resp["running"]) {
			st.write(sysmon.Event("end", []byte("{}")))
			return false
		}
		return true
	}
	if !send(resp) {
		return
	}
	end := time.NewTimer(StreamMax)
	defer end.Stop()
	tick := time.NewTicker(ChecksEvery)
	defer tick.Stop()
	beat := time.NewTicker(StreamHeartbeat)
	defer beat.Stop()
	done := c.R.Context().Done()
	for {
		select {
		case <-done:
			return
		case <-end.C:
			return
		case <-beat.C:
			if !st.beat() {
				return
			}
		case <-tick.C:
			resp, failed, _ := c.askHelper(payload)
			if failed != nil { // the browser reconnects; the polled route gives the error
				return
			}
			if !send(resp) {
				return
			}
		}
	}
}
