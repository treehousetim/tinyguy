package dashboard

// The Utilization card's details, read only when a detail view asks:
//
//	GET /api/system/detail?kind=cpu|mem  the 20 busiest / largest processes (and memory by
//	                                     owner), read from /proc by the sampler; who may see
//	                                     /api/system may see these
//	GET /api/system/disk[?fresh=1]       the 20 largest folders and files: admins the whole
//	                                     root file system, everyone else their own home (the
//	                                     helper's disk_top)
//
// A disk answer is kept DiskFresh per scope (the machine; each person's home); fresh=1
// reads again. One scan per scope runs at a time: a request that comes while one runs gets
// its answer.

import (
	"fmt"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/helperclient"
)

// Detailer is /api/system/detail's source (sysmon's Sampler).
type Detailer interface {
	ProcDetail(kind string) map[string]any
}

// DiskFresh is how long a disk answer is kept.
var DiskFresh = 10 * time.Minute

// diskScans keeps each scope's last answer and its running scan.
type diskScans struct {
	mu   sync.Mutex
	last map[string]diskAnswer
	runs map[string]*diskRun
}

type diskAnswer struct {
	at   time.Time
	resp helperclient.Answer
}

type diskRun struct {
	done   chan struct{}
	resp   helperclient.Answer
	failed any
	code   int
}

// get is scope's answer: the kept one unless fresh or older than DiskFresh, else the
// running scan's, else a new scan's (scan). Only answers that are ok are kept.
func (d *diskScans) get(scope string, fresh bool, scan func() (helperclient.Answer, any, int)) (helperclient.Answer, time.Time, any, int) {
	d.mu.Lock()
	if d.last == nil {
		d.last, d.runs = map[string]diskAnswer{}, map[string]*diskRun{}
	}
	if a, ok := d.last[scope]; ok && !fresh && Now().Sub(a.at) < DiskFresh {
		d.mu.Unlock()
		return a.resp, a.at, nil, 200
	}
	run, running := d.runs[scope]
	if !running {
		run = &diskRun{done: make(chan struct{})}
		d.runs[scope] = run
	}
	d.mu.Unlock()
	if running {
		<-run.done
	} else {
		run.resp, run.failed, run.code = scan()
		d.mu.Lock()
		if run.failed == nil && run.code == 200 {
			d.last[scope] = diskAnswer{Now(), run.resp}
		}
		delete(d.runs, scope)
		d.mu.Unlock()
		close(run.done)
	}
	d.mu.Lock()
	at := d.last[scope].at
	d.mu.Unlock()
	return run.resp, at, run.failed, run.code
}

func (r *Routes) detailRoutes() {
	r.S.GET("/api/system/detail", r.systemDetail)
	r.S.GET("/api/system/disk", r.systemDisk)
}

func (r *Routes) systemDetail(c *Ctx) {
	src, ok := r.Sampler.(Detailer)
	if !ok {
		c.JSON(map[string]any{"ok": false, "error": "sampler not running"}, 503)
		return
	}
	kind := q1(c, "kind")
	if kind != "cpu" && kind != "mem" {
		c.JSON(map[string]any{"ok": false, "error": "kind is cpu or mem"}, 400)
		return
	}
	c.JSON(okWith(src.ProcDetail(kind)), 200)
}

func (r *Routes) systemDisk(c *Ctx) {
	scope, key := "home", "home:"+c.Login()
	if c.admin() {
		scope, key = "machine", "machine"
	}
	payload := map[string]any{"op": "disk_top", "scope": scope, "login": c.Login(), "actor": c.Login(), "role": c.role()}
	if actor := c.Header("X-Tinyguy-Actor"); actor != "" { // an admin acting as this person: on the record
		Audit(fmt.Sprintf("as=%s op=disk_top by=%s", c.Login(), actor))
	}
	resp, at, failed, code := r.disk.get(key, q1(c, "fresh") != "", func() (helperclient.Answer, any, int) {
		return c.askHelper(payload)
	})
	if failed != nil {
		c.JSON(failed, code)
		return
	}
	out := okWith(map[string]any(resp))
	if code == 200 {
		out.Set("read_at", at.Unix())
	}
	c.JSON(out, code)
}
