package jobqueue

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

// Outcome is what `tinyguy __job` writes for tg-run: {} when it starts, the rest when the
// command has ended.
type Outcome struct {
	Ended bool  `json:"ended"`
	Code  int   `json:"code"`
	Peak  int64 `json:"peak"`
}

// placeFD is the job's place in the queue: the first of tg-run's ExtraFiles.
const placeFD = 3

func writeOutcome(path string, o Outcome) error {
	b, _ := json.Marshal(o)
	if err := os.WriteFile(path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func readOutcome(path string) (o Outcome, started bool) {
	b, err := os.ReadFile(path)
	return o, err == nil && json.Unmarshal(b, &o) == nil
}

// holdMain is `tinyguy __job <unit> <outcome file> <command>...`, run by tg-run in the job's
// scope with the job's place in the queue as an open file. When tg-run is gone without having
// stopped the job (killed), it stops the job.
func holdMain(args []string, stdout, stderr io.Writer) int {
	if len(args) < 3 {
		return ExitUsage
	}
	unit, outcome, command := args[0], args[1], args[2:]
	// The command gets these signals too; its parent stays to record how it ended.
	signal.Notify(make(chan os.Signal, 1), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	// The job's place in the queue is this process's, not something the command starts and
	// leaves running.
	syscall.CloseOnExec(placeFD)
	parent := os.Getppid()
	if err := writeOutcome(outcome, Outcome{}); err != nil {
		fmt.Fprintf(stderr, "tg-run: %v\n", err)
		return ExitNotRun
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	code := 0
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderr, "tg-run: %v\n", err)
		code = 126
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			code = exitNotFound
		}
	} else {
		go func() {
			for os.Getppid() == parent {
				time.Sleep(time.Second)
			}
			if _, c, _ := dockerRun(command, 0, ""); c != nil {
				c.Stop()
			}
			os.Remove(outcome)
			systemctl("stop", unit)
		}()
		cmd.Wait()
		code = exitCode(cmd.ProcessState)
	}
	peak := int64(0)
	if g := cgroupOf("self"); g != "" {
		peak = readCount(filepath.Join(g, "memory.peak"))
	}
	if os.Getppid() == parent {
		writeOutcome(outcome, Outcome{Ended: true, Code: code, Peak: peak})
	}
	return code
}

// exitCode is a process's exit status, as a shell gives it (128 + the signal's number).
func exitCode(s *os.ProcessState) int {
	if ws, ok := s.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return s.ExitCode()
}
