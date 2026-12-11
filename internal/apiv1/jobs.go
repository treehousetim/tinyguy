package apiv1

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// Background jobs: a helper call that takes minutes runs here, and GET /jobs/{id} reports it.
const (
	JobKeep      = 3600 // a finished job is kept this long (seconds)
	JobMax       = 500
	JobFollowMax = 2 * 3600
	Tail         = 4000
)

type job struct {
	id, kind, login string
	state           string
	started         float64
	finished        float64
	outputTail      string
	result          any
}

func (j *job) public() *pyjson.Ordered {
	var finished any
	if int64(j.finished) != 0 {
		finished = int64(j.finished)
	}
	return pyjson.NewOrdered("id", j.id, "kind", j.kind, "state", j.state, "started", int64(j.started),
		"finished", finished, "output_tail", j.outputTail, "result", j.result)
}

var (
	// Jobs are the jobs by id; JobsLock guards them and each job's fields.
	Jobs     = map[string]*job{}
	JobsLock sync.Mutex
)

// Seams for tests: the clock and the pause between follow's looks.
var (
	clock = func() float64 { return float64(time.Now().UnixNano()) / 1e9 }
	sleep = time.Sleep
)

func jobPrune(now float64) {
	for id, j := range Jobs {
		if j.state != "running" && now-j.finished > JobKeep {
			delete(Jobs, id)
		}
	}
	for len(Jobs) >= JobMax {
		var old *job
		for _, j := range Jobs {
			if old == nil || j.started < old.started {
				old = j
			}
		}
		delete(Jobs, old.id)
	}
}

// Follow is asked every 2 seconds after the helper answered a job's call, for work the
// helper started and keeps doing on its own: (state, output tail, result).
type Follow func(c *Ctx, answer map[string]any) (state, tail string, result any, err error)

func tokenHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// Job is a helper call that takes minutes, run in the background: 202 {"job": id}. GET
// /jobs/{id} gives its state (running, done or failed), output_tail and result (the
// helper's answer). follow, when given, is asked every 2 seconds after the helper
// answered, until it says done or failed.
func (c *Ctx) Job(kind string, payload map[string]any, follow Follow) (int, *pyjson.Ordered, error) {
	now := clock()
	j := &job{id: tokenHex(8), kind: kind, login: c.Login, state: "running", started: now}
	JobsLock.Lock()
	jobPrune(now)
	Jobs[j.id] = j
	JobsLock.Unlock()
	go c.runJob(j, payload, follow)
	return 202, pyjson.NewOrdered("job", j.id), nil
}

func (c *Ctx) runJob(j *job, payload map[string]any, follow Follow) {
	var (
		state, tail string
		result      any
	)
	func() {
		defer func() {
			if p := recover(); p != nil {
				if ae, ok := p.(*ApiError); ok {
					state, tail, result = "failed", "", ae.Body()
					return
				}
				slog.Error(fmt.Sprintf("job %s (%s) failed", j.id, j.kind), "error", fmt.Sprint(p))
				state, tail, result = "failed", "", pyjson.NewOrdered("error",
					pyjson.NewOrdered("code", "internal", "message", fmt.Sprint(p)))
			}
		}()
		fail := func(err error) {
			var ae *ApiError
			if errors.As(err, &ae) {
				state, tail, result = "failed", "", ae.Body()
				return
			}
			slog.Error(fmt.Sprintf("job %s (%s) failed", j.id, j.kind), "error", err.Error())
			state, tail, result = "failed", "", pyjson.NewOrdered("error",
				pyjson.NewOrdered("code", "internal", "message", err.Error()))
		}
		r, err := c.Helper(payload)
		if err != nil {
			fail(err)
			return
		}
		tail = ""
		if o := r["output"]; pystr.Truthy(o) {
			tail = pystr.Tail(str(o), Tail)
		}
		state, result = "done", c.Answer(r) // the helper's answer, in its key order
		if follow == nil {
			return
		}
		until := clock() + JobFollowMax
		for {
			s, t, res, err := follow(c, r)
			if err != nil {
				fail(err)
				return
			}
			state, tail, result = s, pystr.Tail(t, Tail), res
			if state != "running" || clock() > until {
				break
			}
			JobsLock.Lock()
			j.outputTail, j.result = tail, result
			JobsLock.Unlock()
			sleep(2 * time.Second)
		}
		if state == "running" {
			state = "failed"
			tail += "\n(stopped following it after two hours)"
		}
	}()
	JobsLock.Lock()
	j.state, j.outputTail, j.result, j.finished = state, tail, result, clock()
	JobsLock.Unlock()
}

// decodeJSON is json.loads of a request body: one JSON value, numbers as json.Number,
// UTF-8 (a leading byte order mark is dropped, as json.loads of bytes does).
func decodeJSON(b []byte) (any, error) {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(b) {
		return nil, errors.New("not UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("extra data")
	}
	return v, nil
}
