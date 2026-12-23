package jobqueue

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	pollEvery = 500 * time.Millisecond
	// A waiting job says again what it waits for after this long without a change.
	sayEvery = 5 * time.Minute
	// scopeCommand is a job's whole command line (a variable: the tests run without systemd).
	scopeCommand = systemdScope
	// scopeResult is how systemd says the scope ended, and its peak memory.
	scopeResult = systemdResult
	stopScope   = func(unit string) {
		systemctl("stop", unit)
		systemctl("reset-failed", unit)
	}
)

// busEnv is the environment for the person's own systemd: a shell started by su or an
// agent's service may not have it.
func busEnv() []string {
	return append(os.Environ(), "XDG_RUNTIME_DIR="+runtimeDir(), "DBUS_SESSION_BUS_ADDRESS=unix:path="+runtimeDir()+"/bus")
}

func systemctl(args ...string) (string, error) {
	cmd := exec.Command("systemctl", append([]string{"--user", "--quiet"}, args...)...)
	cmd.Env = busEnv()
	b, err := cmd.Output()
	return string(b), err
}

func systemdScope(unit, outcome string, j Job, command []string) ([]string, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return append([]string{"systemd-run", "--user", "--scope", "--quiet", "--unit=" + unit,
		"--description=tg-run: " + j.Title(), "--expand-environment=no",
		"--property=MemoryMax=" + strconv.FormatInt(j.Memory, 10), "--property=MemorySwapMax=0",
		"--property=OOMPolicy=kill", "--property=CPUWeight=20",
		"--property=RuntimeMaxSec=" + strconv.FormatInt(j.Time, 10), "--property=TimeoutStopSec=10",
		"--", "nice", "-n", "19", "ionice", "-c", "3", self, "__job", unit, outcome}, command...), nil
}

func systemdResult(unit string) (result string, peak int64) {
	s, _ := systemctl("show", unit, "--property=Result", "--property=MemoryPeak")
	for _, l := range strings.Split(s, "\n") {
		k, v, _ := strings.Cut(l, "=")
		switch k {
		case "Result":
			result = v
		case "MemoryPeak":
			// "[not set]", or the largest number, for a scope that is gone
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				peak = n
			}
		}
	}
	return result, peak
}

// Run waits for the job's turn, runs it and says how it ended.
func Run(q *Queue, o Options, stdout, stderr io.Writer) int {
	say := func(format string, a ...any) { fmt.Fprintf(stderr, "tg-run: "+format+"\n", a...) }
	if held, inside := os.LookupEnv(InsideEnv); inside {
		if o.Lock != "" && "job:"+o.Lock != held {
			say("this runs inside another tg-run job, which doesn't have the lock %s: give --lock %s to the outer tg-run", o.Lock, o.Lock)
			return ExitUsage
		}
		return runInside(o, stderr)
	}
	if _, _, err := dockerRun(o.Command, o.Memory, ""); err != nil {
		say("%v", err)
		return ExitUsage
	}

	signals := make(chan os.Signal, 4)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)

	place, err := q.Join(o)
	if err != nil {
		say("the command wasn't run: %v", err)
		return ExitNotRun
	}
	defer place.Leave()
	if !wait(place, o, signals, say) {
		return ExitNotRun
	}

	unit := fmt.Sprintf("tg-run-%d-%d.scope", os.Getpid(), place.Job.Seq)
	outcome := filepath.Join(q.Dir, unit+".json")
	defer os.Remove(outcome)
	command, container, err := dockerRun(o.Command, o.Memory, strings.TrimSuffix(unit, ".scope"))
	if err == nil {
		command, err = scopeCommand(unit, outcome, place.Job, command)
	}
	if err != nil {
		say("the command wasn't run: %v", err)
		return ExitNotRun
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, stderr
	cmd.Env = append(busEnv(), InsideEnv+"=job:"+o.Lock)
	cmd.ExtraFiles = []*os.File{place.File}
	begun := time.Now()
	if err := cmd.Start(); err != nil {
		say("the command wasn't run: %v", err)
		return ExitNotRun
	}
	watched := func() (int64, bool) { return 0, false }
	if container != nil {
		watched = container.Watch()
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	var stopped os.Signal
	select {
	case <-done:
	case stopped = <-signals:
		if container != nil {
			container.Stop()
		}
		stopScope(unit)
		<-done
	}
	took := time.Since(begun)

	end, started := readOutcome(outcome)
	code, peak, result := end.Code, end.Peak, ""
	if !end.Ended {
		code = exitCode(cmd.ProcessState)
	}
	// Whatever is over a limit was killed, so only a failure needs systemd's word on why;
	// systemd may write it a moment after the last process is gone.
	if started && stopped == nil && (code != 0 || !end.Ended) {
		for i := 0; i < 10; i++ {
			var p int64
			if result, p = scopeResult(unit); p > peak {
				peak = p
			}
			if end.Ended && took < o.Time || result == "oom-kill" || result == "timeout" {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	containerPeak, containerOOM := watched()
	if container != nil {
		if result != "" && result != "success" {
			container.Stop()
		}
		peak = containerPeak
		if container.Memory > 0 && code == ExitMemory && stopped == nil && result != "timeout" {
			// A container removed at its end (--rm) can go before its last count is read.
			result = "probably-oom"
			if containerOOM {
				result = "oom-kill"
			}
		}
	}
	// What the command left running goes with the job.
	stopScope(unit)

	used := "peak memory " + size(peak)
	if peak == 0 {
		used = "peak memory not known"
	} else if container != nil {
		used = "the container's peak memory " + size(peak)
	}
	limit := " of " + size(o.Memory)
	if peak == 0 || container != nil && container.Memory == 0 {
		limit = ""
	}
	title := place.Job.Title()
	switch {
	case stopped != nil:
		say("stopped after %s (%s): %s", span(took), used, title)
		return 128 + int(stopped.(syscall.Signal))
	case !started:
		say("the command wasn't run: systemd couldn't start the job")
		return ExitNotRun
	case result == "oom-kill":
		say("STOPPED AT THE MEMORY LIMIT, %s, after %s: %s", size(o.Memory), span(took), title)
		say("run again unchanged, it would be stopped again: run less at a time, or give more with --memory")
		return ExitMemory
	case result == "probably-oom":
		say("THE CONTAINER WAS KILLED, probably at the memory limit, %s, after %s: %s", size(o.Memory), span(took), title)
		say("run again unchanged, it would probably be killed again: run less at a time, or give more with --memory")
		return ExitMemory
	case result == "timeout":
		say("STOPPED AT THE TIME LIMIT, %s (%s): %s", span(o.Time), used, title)
		say("run again unchanged, it would probably be stopped again: run less at a time, or give more with --time")
		return ExitTimeout
	}
	say("exit status %d after %s, %s%s", code, span(took), used, limit)
	return code
}

// wait returns when it's the job's turn, or false when it gave up or was stopped.
func wait(place *Place, o Options, signals <-chan os.Signal, say func(string, ...any)) bool {
	begun := time.Now()
	said, saidAt := "", time.Time{}
	for {
		ahead, err := place.Turn()
		if err != nil {
			say("the command wasn't run: %v", err)
			return false
		}
		if len(ahead) == 0 {
			if said != "" {
				say("started after waiting %s", span(time.Since(begun)))
			}
			return true
		}
		if key := waitKey(ahead); key != said || time.Since(saidAt) >= sayEvery {
			said, saidAt = key, time.Now()
			say("%s", waitText(place.Job, ahead))
		}
		if o.Wait > 0 && time.Since(begun) >= o.Wait {
			say("the command wasn't run: still waiting after %s", span(o.Wait))
			return false
		}
		select {
		case <-signals:
			say("the command wasn't run: stopped while waiting")
			return false
		case <-time.After(pollEvery):
		}
	}
}

func waitKey(ahead []Job) string {
	var b strings.Builder
	for _, j := range ahead {
		fmt.Fprintf(&b, "%d:%v ", j.Seq, j.Running())
	}
	return b.String()
}

func waitText(mine Job, ahead []Job) string {
	what := "the " + mine.Slot + " slot"
	if mine.Lock != "" {
		what += " and the lock " + mine.Lock
	}
	s := fmt.Sprintf("waiting for %s, %d ahead", what, len(ahead))
	for _, j := range ahead {
		if j.Running() {
			s += fmt.Sprintf("\n  running for %s (limit %s): %s", ago(j.Started), span(time.Duration(j.Time)*time.Second), j.Title())
		} else {
			s += fmt.Sprintf("\n  waiting for %s: %s", ago(j.Queued), j.Title())
		}
	}
	return s
}

// runInside runs a command that is already part of a job.
func runInside(o Options, stderr io.Writer) int {
	path, err := exec.LookPath(o.Command[0])
	if err == nil {
		err = syscall.Exec(path, o.Command, os.Environ())
	}
	fmt.Fprintf(stderr, "tg-run: %v\n", err)
	return exitNotFound
}
