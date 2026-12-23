package jobqueue

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Queue is one account's jobs: a file for each, named by its place in line, locked (flock)
// for as long as the job waits or runs. A file nobody has locked is a job whose processes
// are gone, and is removed. The file "lock" is held while the folder is read or changed.
type Queue struct{ Dir string }

// Job is what a job's file says.
type Job struct {
	Seq     int64    `json:"seq"`
	Slot    string   `json:"slot"`
	Lock    string   `json:"lock,omitempty"`
	Memory  int64    `json:"memory"`
	Time    int64    `json:"time"` // seconds
	Command []string `json:"command"`
	Dir     string   `json:"dir"`
	Queued  int64    `json:"queued"`
	Started int64    `json:"started,omitempty"`
}

// Running says whether the job's turn has come.
func (j Job) Running() bool { return j.Started != 0 }

// Title is the command on one line, shortened, with nothing a terminal would act on.
func (j Job) Title() string {
	s := strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, strings.Join(j.Command, " "))
	if r := []rune(s); len(r) > 100 {
		s = string(r[:99]) + "…"
	}
	return s
}

// Place is a job's file, open and locked.
type Place struct {
	Job  Job
	File *os.File
	q    *Queue
}

// locked runs f with the folder's lock.
func (q *Queue) locked(f func() error) error {
	if err := os.Mkdir(q.Dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("can't make the queue's folder: %w", err)
	}
	l, err := os.OpenFile(filepath.Join(q.Dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer l.Close()
	if err := flock(l, syscall.LOCK_EX); err != nil {
		return err
	}
	return f()
}

func flock(f *os.File, how int) error {
	for {
		if err := syscall.Flock(int(f.Fd()), how); err != syscall.EINTR {
			return err
		}
	}
}

func (q *Queue) path(seq int64) string {
	return filepath.Join(q.Dir, strconv.FormatInt(seq, 10)+".job")
}

// read lists the jobs in line order and removes those whose processes are gone (except the
// caller's own, mine). The caller has the folder's lock.
func (q *Queue) read(mine int64) ([]Job, error) {
	es, err := os.ReadDir(q.Dir)
	if err != nil {
		return nil, err
	}
	var jobs []Job
	for _, e := range es {
		name, ok := strings.CutSuffix(e.Name(), ".job")
		seq, err := strconv.ParseInt(name, 10, 64)
		if !ok || err != nil {
			continue
		}
		f, err := os.Open(q.path(seq))
		if err != nil {
			continue
		}
		if seq != mine && flock(f, syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			os.Remove(q.path(seq))
			f.Close()
			continue
		}
		var j Job
		b, _ := io.ReadAll(f)
		f.Close()
		if err := json.Unmarshal(b, &j); err != nil {
			return nil, fmt.Errorf("%s can't be read: %w", q.path(seq), err)
		}
		jobs = append(jobs, j)
	}
	sort.Slice(jobs, func(a, b int) bool { return jobs[a].Seq < jobs[b].Seq })
	return jobs, nil
}

// Jobs are the running and waiting jobs, in line order.
func (q *Queue) Jobs() (jobs []Job, err error) {
	if _, err := os.Stat(q.Dir); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	err = q.locked(func() error { jobs, err = q.read(0); return err })
	return jobs, err
}

// Join puts a job at the end of the line.
func (q *Queue) Join(o Options) (*Place, error) {
	dir, _ := os.Getwd()
	p := &Place{q: q, Job: Job{Seq: 1, Slot: o.Slot, Lock: o.Lock, Memory: o.Memory, Time: int64(o.Time / time.Second),
		Command: o.Command, Dir: dir, Queued: time.Now().Unix()}}
	err := q.locked(func() error {
		jobs, err := q.read(0)
		if err != nil {
			return err
		}
		if len(jobs) > 0 {
			p.Job.Seq = jobs[len(jobs)-1].Seq + 1
		}
		if p.File, err = os.OpenFile(q.path(p.Job.Seq), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600); err != nil {
			return err
		}
		if err = flock(p.File, syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			err = p.write()
		}
		if err != nil {
			os.Remove(p.File.Name())
			p.File.Close()
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Place) write() error {
	b, err := json.Marshal(p.Job)
	if err != nil {
		return err
	}
	if err := p.File.Truncate(0); err != nil {
		return err
	}
	_, err = p.File.WriteAt(b, 0)
	return err
}

// Turn starts the job when nothing before it has its slot or its lock; otherwise it
// returns the jobs it waits for.
func (p *Place) Turn() (ahead []Job, err error) {
	err = p.q.locked(func() error {
		jobs, err := p.q.read(p.Job.Seq)
		if err != nil {
			return err
		}
		for _, j := range jobs {
			if j.Seq < p.Job.Seq && (j.Slot == p.Job.Slot || j.Lock != "" && j.Lock == p.Job.Lock) {
				ahead = append(ahead, j)
			}
		}
		if len(ahead) > 0 {
			return nil
		}
		p.Job.Started = time.Now().Unix()
		return p.write()
	})
	return ahead, err
}

// Leave takes the job out of the queue.
func (p *Place) Leave() {
	p.q.locked(func() error {
		os.Remove(p.q.path(p.Job.Seq))
		return p.File.Close()
	})
}
