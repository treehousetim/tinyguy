package system

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/memstop"
	"github.com/treehousetim/tinyguy/internal/sysmon"
)

// stuckSetup: limitsSetup's machine, pat's slice with an 8 GiB slow-down point, and a watch
// whose clock and processes are the test's; stopped records what it stops.
type stuckTest struct {
	w       *stuckWatch
	now     time.Time
	procs   []sysmon.SliceProc
	stopped []int64
	err     error
}

func stuckSetup(t *testing.T) (*stuckTest, func(), func(use int64, stalled float64)) {
	t.Helper()
	h, _, _, _ := limitsSetup(t, CONF)
	old, oldNotes := memstop.Dir, memstop.NoteDir
	memstop.Dir, memstop.NoteDir = filepath.Join(t.TempDir(), "memory"), filepath.Join(t.TempDir(), "notes")
	t.Cleanup(func() { memstop.Dir, memstop.NoteDir = old, oldNotes })
	s := &stuckTest{now: time.Unix(1_700_000_000, 0)}
	s.w = &stuckWatch{now: func() time.Time { return s.now }, since: map[int]time.Time{},
		procs: func(uid int) []sysmon.SliceProc {
			if uid != 1002 {
				t.Fatal("not stuck:", uid)
			}
			return s.procs
		},
		stop: func(p sysmon.SliceProc) error {
			if rec, ok := memstop.ReadNote(1002, s.now); !ok || rec.Program != "node" {
				t.Error("the agent's note is written before the program ends:", rec, ok)
			}
			if s.err == nil {
				s.stopped = append(s.stopped, p.PID)
			}
			return s.err
		}}
	slice := func(use int64, stalled float64) {
		d := filepath.Join(CgroupUserSlice, "user-1002.slice")
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "memory.high"), []byte(fmt.Sprintln(8*gib)), 0o644)
		os.WriteFile(filepath.Join(d, "memory.current"), []byte(fmt.Sprintln(use)), 0o644)
		os.WriteFile(filepath.Join(d, "memory.pressure"), []byte(fmt.Sprintf("some avg10=0 avg60=99 avg300=0 total=0\nfull avg10=0 avg60=%.2f avg300=0 total=0\n", stalled)), 0o644)
	}
	look := func() {
		t.Helper()
		if err := s.w.look(h); err != nil {
			t.Fatal(err)
		}
		s.now = s.now.Add(stuckEvery)
	}
	return s, look, slice
}

func (s *stuckTest) times(n int, look func()) {
	for range n {
		look()
	}
}

var testProc = sysmon.SliceProc{PID: 10, UID: 1002, Comm: "node", Args: []string{"node", "--test", "--token=secret"},
	Mem: 6 * gib, Cwd: "/home/pat/projects/web/api"}

func TestStuckStopsTheLargestAfterTwoMinutes(t *testing.T) {
	s, look, slice := stuckSetup(t)
	s.procs = []sysmon.SliceProc{{PID: 9, UID: 1002, Comm: "claude", Args: []string{"claude"}, Mem: 7 * gib}, testProc,
		{PID: 11, UID: 1002, Comm: "go", Args: []string{"go", "test"}, Mem: gib}}
	slice(8*gib, 96)
	s.times(8, look) // 0:00 to 1:45
	if len(s.stopped) != 0 {
		t.Fatal("too early")
	}
	look()
	if fmt.Sprint(s.stopped) != "[10]" {
		t.Fatal(s.stopped)
	}
	rec, ok := memstop.Read(1002, s.now)
	if !ok || rec.Program != "node" || rec.Folder != "web" || rec.Size != 6*gib {
		t.Fatal(rec, ok)
	}
	if _, ok := memstop.Read(1002, s.now.Add(25*time.Hour)); ok {
		t.Fatal("shown for a day")
	}
	// Still stuck: another two minutes before the next.
	s.times(7, look)
	if len(s.stopped) != 1 {
		t.Fatal(s.stopped)
	}
	look()
	if len(s.stopped) != 2 {
		t.Fatal(s.stopped)
	}
}

func TestStuckNeedsBothSignsWithoutABreak(t *testing.T) {
	s, look, slice := stuckSetup(t)
	s.procs = []sysmon.SliceProc{testProc}
	slice(8*gib, 40) // at the slow-down point, still working
	s.times(12, look)
	slice(4*gib, 96) // waiting for memory below it: not this account's own limit
	s.times(12, look)
	slice(8*gib, 96)
	s.times(8, look)
	slice(8*gib, 10) // a break starts the count again
	look()
	slice(8*gib, 96)
	s.times(8, look)
	if len(s.stopped) != 0 {
		t.Fatal(s.stopped)
	}
}

func TestStuckWithNothingToStop(t *testing.T) {
	s, look, slice := stuckSetup(t)
	slice(8*gib, 96)
	small := testProc
	small.Mem = gib / 2
	s.procs = []sysmon.SliceProc{small}
	s.times(9, look)
	if rec, ok := memstop.Read(1002, s.now); !ok || rec.Program != "" || len(s.stopped) != 0 {
		t.Fatal(rec, ok, s.stopped)
	}
	s.procs, s.err = []sysmon.SliceProc{testProc}, errors.New("it ended by itself")
	s.times(8, look)
	if rec, _ := memstop.Read(1002, s.now); rec.Program != "" {
		t.Fatal(rec)
	}
	if rec, ok := memstop.ReadNote(1002, s.now); !ok || rec.Program != "" {
		t.Fatal(rec, ok)
	}
}

func TestMayStop(t *testing.T) {
	p := func(comm string, args ...string) sysmon.SliceProc {
		return sysmon.SliceProc{UID: 1002, Comm: comm, Args: args}
	}
	for _, keep := range []sysmon.SliceProc{p("claude", "claude"), p("2.1.314", "/home/pat/.local/share/claude/versions/2.1.314"),
		p("node", "node", "/usr/lib/node_modules/.bin/codex"), p("codex", "/opt/codex"), p("node", "node", "/x/grok.js"),
		p("agy", "agy"), p("mysqld", "mysqld"), p("postgres", "postgres: checkpointer"), p("tmux: server", "tmux", "new"), p("bash", "-bash"), p("ttyd", "ttyd"), p("dockerd", "dockerd"),
		p("containerd-shim", "/usr/bin/containerd-shim-runc-v2"), p("tinyguy", "/opt/tinyguy/bin/tinyguy", "person"),
		p("systemd", "/usr/lib/systemd/systemd", "--user"), {UID: 0, Comm: "node", Args: []string{"node"}}} {
		if mayStop(keep) {
			t.Errorf("stops %+v", keep)
		}
	}
	for _, ok := range []sysmon.SliceProc{p("node", "node", "--test"), p("go", "go", "test", "./..."), p("java", "java", "-jar", "x.jar"),
		p("python3", "python3", "/home/pat/projects/web/claude_report.py"), p("web.test", "/tmp/go-build1/web.test")} {
		if !mayStop(ok) {
			t.Errorf("keeps %+v", ok)
		}
	}
}

// A program that doesn't end on SIGTERM is ended; one whose number belongs to a later
// process is left alone.
func TestStopProcess(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	r := sysmon.NewProcReader()
	c := exec.Command("sleep", "60")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	pid := int64(c.Process.Pid)
	start, ok := r.Started(pid)
	if !ok {
		t.Fatal("no process")
	}
	if err := stopProcess(r, sysmon.SliceProc{PID: pid, Start: start + 1}); err == nil {
		t.Fatal("another process with its number")
	}
	if err := stopProcess(r, sysmon.SliceProc{PID: pid, Start: start}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still running")
	}
}
