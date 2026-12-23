package jobqueue

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The tests run jobs with this program as `tinyguy __job`, without a systemd scope.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "__job" {
		os.Exit(holdMain(os.Args[2:], os.Stdout, os.Stderr))
	}
	os.Unsetenv(InsideEnv)
	pollEvery = 10 * time.Millisecond
	scopeCommand = func(unit, outcome string, j Job, command []string) ([]string, error) {
		return append([]string{os.Args[0], "__job", unit, outcome}, command...), nil
	}
	scopeResult = func(string) (string, int64) { return "success", 0 }
	stopScope = func(string) {}
	os.Exit(m.Run())
}

func queue(t *testing.T) *Queue { return &Queue{Dir: filepath.Join(t.TempDir(), "q")} }

func opts(t *testing.T, args ...string) Options {
	t.Helper()
	o, err := ParseArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestParseArgs(t *testing.T) {
	o := opts(t, "go", "test", "--short", "./...")
	if o.Slot != "full" || o.Memory != 3<<30 || o.Time != 45*time.Minute || len(o.Command) != 4 {
		t.Fatalf("%+v", o)
	}
	o = opts(t, "--short", "--memory=1.5G", "--time", "90s", "--wait", "1h", "--lock", "mysql", "--", "-x")
	if !reflect.DeepEqual(o, Options{Slot: "short", Memory: 3 << 29, Time: 90 * time.Second, Wait: time.Hour, Lock: "mysql", Command: []string{"-x"}}) {
		t.Fatalf("%+v", o)
	}
	for _, bad := range [][]string{{}, {"--short"}, {"--memory", "3", "ls"}, {"--memory", "1M", "ls"}, {"--memory"}, {"--time", "45", "ls"},
		{"--time", "10ms", "ls"}, {"--lock", "a/b", "ls"}, {"--lock", "", "ls"}, {"--nope", "ls"}, {"--short=1", "ls"}, {"--list", "ls"}} {
		if _, err := ParseArgs(bad); err == nil {
			t.Error(bad)
		}
	}
}

func seqs(jobs []Job) (out []int64) {
	for _, j := range jobs {
		out = append(out, j.Seq)
	}
	return out
}

func TestTurns(t *testing.T) {
	q := queue(t)
	join := func(args ...string) *Place {
		p, err := q.Join(opts(t, append(args, "x")...))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	ahead := func(p *Place, want ...int64) {
		t.Helper()
		a, err := p.Turn()
		if err != nil || !reflect.DeepEqual(seqs(a), want) {
			t.Fatalf("job %d waits for %v (%v), want %v", p.Job.Seq, seqs(a), err, want)
		}
	}
	first := join("--lock", "mysql")
	second := join()
	short := join("--short", "--lock", "mysql")
	short2 := join("--short")
	other := join("--lock", "mysql")
	ahead(second, 1) // even when it asks before the first has started
	ahead(first)
	ahead(short, 1)  // the lock
	ahead(short2, 3) // in line behind a job that waits for the lock
	ahead(other, 1, 2, 3)
	first.Leave()
	ahead(second)
	ahead(short)
	ahead(other, 2, 3)
	short.Leave()
	ahead(short2)
	// A job whose processes are gone: its file is no longer locked.
	second.File.Close()
	ahead(other)
	if jobs, _ := q.Jobs(); !reflect.DeepEqual(seqs(jobs), []int64{4, 5}) {
		t.Fatal(jobs)
	}
}

func run(t *testing.T, q *Queue, args ...string) (int, string, string) {
	t.Helper()
	outf, _ := os.Create(filepath.Join(t.TempDir(), "out"))
	defer outf.Close()
	var errb bytes.Buffer
	code := Run(q, opts(t, args...), outf, &errb)
	b, _ := os.ReadFile(outf.Name())
	return code, string(b), errb.String()
}

func TestRun(t *testing.T) {
	q := queue(t)
	code, out, said := run(t, q, "sh", "-c", "echo hello $TG_RUN_INSIDE; exit 7")
	if code != 7 || out != "hello job:\n" || !strings.Contains(said, "exit status 7 after") {
		t.Fatal(code, out, said)
	}
	if code, _, said := run(t, q, "no-such-command-here"); code != exitNotFound {
		t.Fatal(code, said)
	}
	if es, _ := os.ReadDir(q.Dir); len(es) != 1 {
		t.Fatal("left behind:", es)
	}
}

// A process the command leaves running doesn't keep the job's place.
func TestLeftoverDoesNotHoldThePlace(t *testing.T) {
	q := queue(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	if code, _, said := run(t, q, "sh", "-c", "sleep 30 >/dev/null 2>&1 & echo $! >"+pidFile+"; (: <&3) 2>/dev/null && exit 9; exit 0"); code != 0 {
		t.Fatal(code, said)
	}
	b, _ := os.ReadFile(pidFile)
	var pid int
	fmt.Sscan(string(b), &pid)
	syscall.Kill(pid, syscall.SIGKILL)
}

func TestLimits(t *testing.T) {
	q := queue(t)
	saved := scopeResult
	defer func() { scopeResult = saved }()
	scopeResult = func(string) (string, int64) { return "oom-kill", 3 << 30 }
	code, _, said := run(t, q, "sh", "-c", "kill -9 $PPID; exit 1")
	if code != ExitMemory || !strings.Contains(said, "MEMORY LIMIT, 3G") || !strings.Contains(said, "sh -c") {
		t.Fatal(code, said)
	}
	scopeResult = func(string) (string, int64) { return "timeout", 2 << 30 }
	code, _, said = run(t, q, "sh", "-c", "exit 143")
	if code != ExitTimeout || !strings.Contains(said, "TIME LIMIT, 45m (peak memory 2G)") {
		t.Fatal(code, said)
	}
	// A command that succeeded wasn't stopped.
	if code, _, said = run(t, q, "true"); code != 0 {
		t.Fatal(code, said)
	}
}

func TestNeverStarted(t *testing.T) {
	q := queue(t)
	p, err := q.Join(opts(t, "make", "test"))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Leave()
	p.Turn()
	code, out, said := run(t, q, "--wait", "1s", "echo", "ran")
	if code != ExitNotRun || out != "" || !strings.Contains(said, "waiting for the full slot, 1 ahead\n  running for ") || !strings.Contains(said, "(limit 45m): make test") ||
		!strings.Contains(said, "wasn't run: still waiting after 1s") {
		t.Fatal(code, out, said)
	}
	go func() { time.Sleep(200 * time.Millisecond); syscall.Kill(os.Getpid(), syscall.SIGTERM) }()
	if code, _, said := run(t, q, "echo", "ran"); code != ExitNotRun || !strings.Contains(said, "stopped while waiting") {
		t.Fatal(code, said)
	}
	saved := scopeCommand
	defer func() { scopeCommand = saved }()
	scopeCommand = func(string, string, Job, []string) ([]string, error) { return []string{"false"}, nil }
	if code, _, said := run(t, q, "--short", "echo", "ran"); code != ExitNotRun || !strings.Contains(said, "couldn't start the job") {
		t.Fatal(code, said)
	}
}

func TestInsideAJob(t *testing.T) {
	t.Setenv(InsideEnv, "job:mysql")
	q := queue(t)
	if code, _, said := run(t, q, "--lock", "other", "true"); code != ExitUsage || !strings.Contains(said, "--lock other to the outer") {
		t.Fatal(code, said)
	}
	if code, _, _ := run(t, q, "--lock", "mysql", "no-such-command-here"); code != exitNotFound {
		t.Fatal(code)
	}
}

func TestList(t *testing.T) {
	q := queue(t)
	var b bytes.Buffer
	if List(q, &b); b.String() != "No jobs are running or waiting.\n" {
		t.Fatal(b.String())
	}
	a, _ := q.Join(opts(t, "--lock", "mysql", "make", "a\x1b[2J"))
	c, _ := q.Join(opts(t, "make", "b"))
	defer a.Leave()
	defer c.Leave()
	a.Turn()
	b.Reset()
	if err := List(q, &b); err != nil {
		t.Fatal(err)
	}
	l := strings.Split(strings.ReplaceAll(b.String(), " 1s ", " 0s "), "\n")
	if len(l) != 4 || strings.Join(strings.Fields(l[1]), " ") != "running full 0s 3G 45m mysql make a [2J" ||
		strings.Join(strings.Fields(l[2]), " ") != "waiting full 0s 3G 45m - make b" {
		t.Fatal(b.String())
	}
}

func TestDockerRun(t *testing.T) {
	const m = "--memory=1073741824 --memory-swap=1073741824 "
	for in, want := range map[string]string{
		"go test":                              "go test",
		"docker build .":                       "docker build .",
		"docker compose run web":               "docker compose run web",
		"docker run --rm -it img sh -c x":      "docker run " + m + "--name=N --rm -it img sh -c x",
		"docker container run img --name z -d": "docker container run " + m + "--name=N img --name z -d",
		"docker --context c run img":           "docker --context c run " + m + "--name=N img",
		"docker run --name db -v a:b img":      "docker run " + m + "--name db -v a:b img",
		"docker run --name=db img":             "docker run " + m + "--name=db img",
		"docker run -m 512m img":               "docker run --name=N -m 512m img",
		"docker run -itm512m img":              "docker run --name=N -itm512m img",
		"docker run -v -d img":                 "docker run " + m + "--name=N -v -d img",
	} {
		out, c, err := dockerRun(strings.Fields(in), 1<<30, "N")
		if got := strings.Join(out, " "); err != nil || got != want {
			t.Errorf("%s:\n got %s (%v)\nwant %s", in, got, err, want)
		}
		if strings.Contains(in, "db") && c.Name != "db" {
			t.Error(in, c.Name)
		}
		if in == "docker --context c run img" && !reflect.DeepEqual(c.docker, []string{"docker", "--context", "c"}) {
			t.Error(c.docker)
		}
	}
	for _, in := range []string{"docker run -d img", "docker run -itd img", "docker run --rm --detach img", "docker run --detach=true img"} {
		if _, _, err := dockerRun(strings.Fields(in), 1<<30, "N"); err == nil {
			t.Error(in)
		}
	}
}

// A container removed at its end leaves only its exit status to say it was killed.
func TestContainerKilled(t *testing.T) {
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "docker"), []byte("#!/bin/sh\n[ $1 = run ] && exit 137\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", d+":"+os.Getenv("PATH"))
	q := queue(t)
	code, _, said := run(t, q, "docker", "run", "--rm", "img")
	if code != ExitMemory || !strings.Contains(said, "probably at the memory limit, 3G") {
		t.Fatal(code, said)
	}
	if code, _, said = run(t, q, "docker", "run", "-m", "1g", "img"); code != 137 || strings.Contains(said, "KILLED") {
		t.Fatal(code, said)
	}
}
