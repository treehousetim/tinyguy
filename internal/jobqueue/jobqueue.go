// Package jobqueue is tg-run: a person's queue for heavy commands (test runs, builds), so
// several agents in one account don't run them all at once, and a command that grows past
// its memory limit is stopped instead of slowing down everything the person runs.
//
//	tg-run [--short] [--memory 3G] [--time 45m] [--wait 30m] [--lock NAME] [--] <command>...
//	tg-run --list
//
// Each account has two slots, "full" and "short", and each runs one job at a time, first
// come, first served. A lock is a name jobs of both slots can share: one job at a time has
// it. A job waits for every earlier job, running or waiting, that has its slot or its lock.
//
// The queue (queue.go) is a folder in the person's /run/user/<uid>; nothing here needs root.
// The job (run.go) runs in a systemd scope of the person's own, with the memory limit, no
// swap and the time limit, which starts when the job starts. Inside the scope, the command's
// parent is `tinyguy __job` (hold.go): it keeps the job's place in the queue for as long as
// the command runs, and records the peak memory, which goes away with the scope.
//
// `docker run` starts its container outside the scope, so the container gets the memory
// limit itself (docker.go).
package jobqueue

import (
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/cli"
)

// The exit statuses that are tg-run's own. A job that ends by itself keeps its own.
const (
	ExitUsage    = 2   // the arguments are wrong
	ExitNotRun   = 75  // the command never started (EX_TEMPFAIL)
	ExitTimeout  = 124 // stopped at the time limit
	ExitMemory   = 137 // stopped at the memory limit
	exitNotFound = 127
)

// InsideEnv is set for a job's command: the lock the job has ("" for none), after "job:".
// A tg-run started by a job runs its command in that job, as waiting for the slot its own
// job has would never end.
const InsideEnv = "TG_RUN_INSIDE"

// Slots is each slot's default limits.
var Slots = map[string]struct {
	Memory int64
	Time   time.Duration
}{
	"full":  {3 << 30, 45 * time.Minute},
	"short": {1 << 30, 5 * time.Minute},
}

const usage = `usage: tg-run [options] [--] <command> [arguments]
       tg-run --list

Runs a heavy command (tests, a build) when it's its turn, with a memory and a time limit.

  --short        the short slot: 1G of memory, 5m (otherwise the full slot: 3G, 45m)
  --memory 3G    the memory limit (M or G)
  --time 45m     the time limit, from when the command starts (s, m or h)
  --wait 30m     give up when the command hasn't started after this long
  --lock NAME    run one job at a time of those that name this lock, in both slots
  --list         the running and waiting jobs

Exit status: the command's own; 75 when it never started; 124 when it was stopped at the
time limit; 137 when it was stopped at the memory limit.
`

func init() {
	cli.Register(cli.Command{Name: "jobqueue", Help: "a person's queue for heavy commands (tg-run)", Run: Main})
	cli.Register(cli.Command{Name: "__job", Hidden: true, Run: holdMain})
}

// Options is a parsed command line.
type Options struct {
	List    bool
	Slot    string
	Memory  int64
	Time    time.Duration
	Wait    time.Duration // 0: no limit
	Lock    string
	Command []string
}

var (
	sizeRE = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)([MmGg])(?:i?[Bb])?$`)
	lockRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

func parseSize(s string) (int64, error) {
	m := sizeRE.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("--memory %s isn't a size such as 512M or 3G", s)
	}
	f, _ := strconv.ParseFloat(m[1], 64)
	shift := 20
	if strings.EqualFold(m[2], "G") {
		shift = 30
	}
	b := f * float64(int64(1)<<shift)
	if b < 64<<20 || b > math.MaxInt64/2 {
		return 0, fmt.Errorf("--memory %s: the limit must be at least 64M", s)
	}
	return int64(b), nil
}

func parseTime(name, s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil || d < time.Second {
		return 0, fmt.Errorf("%s %s isn't a time such as 90s, 45m or 2h", name, s)
	}
	return d, nil
}

// ParseArgs reads tg-run's options, which end at "--" or at the command's first word.
func ParseArgs(args []string) (Options, error) {
	o := Options{Slot: "full"}
	i := 0
loop:
	for ; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		name, value, given := strings.Cut(a, "=")
		switch name {
		case "--short", "--list":
			if given {
				return o, fmt.Errorf("%s takes no value", name)
			}
			if name == "--short" {
				o.Slot = "short"
			} else {
				o.List = true
			}
			continue
		case "--memory", "--time", "--wait", "--lock":
			if !given {
				if i++; i >= len(args) {
					return o, fmt.Errorf("%s needs a value", name)
				}
				value = args[i]
			}
		default:
			if strings.HasPrefix(a, "-") {
				return o, fmt.Errorf("no option %s", a)
			}
			break loop
		}
		var err error
		switch name {
		case "--memory":
			o.Memory, err = parseSize(value)
		case "--time":
			o.Time, err = parseTime(name, value)
		case "--wait":
			o.Wait, err = parseTime(name, value)
		case "--lock":
			if o.Lock = value; !lockRE.MatchString(value) {
				err = fmt.Errorf("--lock %q isn't a lock's name (letters, digits, . _ -)", value)
			}
		}
		if err != nil {
			return o, err
		}
	}
	o.Command = args[i:]
	if o.List {
		if len(o.Command) > 0 {
			return o, fmt.Errorf("--list takes no command")
		}
		return o, nil
	}
	if len(o.Command) == 0 {
		return o, fmt.Errorf("no command to run")
	}
	if o.Memory == 0 {
		o.Memory = Slots[o.Slot].Memory
	}
	if o.Time == 0 {
		o.Time = Slots[o.Slot].Time
	}
	return o, nil
}

// Main is tg-run.
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stdout, usage)
		return 0
	}
	o, err := ParseArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "tg-run: %v\n\n%s", err, usage)
		return ExitUsage
	}
	q := &Queue{Dir: queueDir()}
	if o.List {
		if err := List(q, stdout); err != nil {
			fmt.Fprintf(stderr, "tg-run: %v\n", err)
			return 1
		}
		return 0
	}
	return Run(q, o, stdout, stderr)
}

func runtimeDir() string { return fmt.Sprintf("/run/user/%d", os.Getuid()) }

// queueDir is the account's own, whatever the caller's environment says: every shell and
// agent of the person must find the same queue.
func queueDir() string { return filepath.Join(runtimeDir(), "tg-run") }

// List prints the jobs, running ones first.
func List(q *Queue, out io.Writer) error {
	jobs, err := q.Jobs()
	if err != nil {
		return err
	}
	if len(jobs) == 0 {
		fmt.Fprintln(out, "No jobs are running or waiting.")
		return nil
	}
	fmt.Fprintf(out, "%-8s %-6s %-8s %-7s %-7s %-12s %s\n", "STATE", "SLOT", "FOR", "MEMORY", "TIME", "LOCK", "COMMAND")
	for _, running := range []bool{true, false} {
		for _, j := range jobs {
			if j.Running() != running {
				continue
			}
			state, since := "waiting", j.Queued
			if running {
				state, since = "running", j.Started
			}
			lock := j.Lock
			if lock == "" {
				lock = "-"
			}
			fmt.Fprintf(out, "%-8s %-6s %-8s %-7s %-7s %-12s %s\n", state, j.Slot, ago(since), size(j.Memory),
				span(time.Duration(j.Time)*time.Second), lock, j.Title())
		}
	}
	return nil
}

func size(n int64) string {
	if n >= 1<<30 {
		return strings.TrimSuffix(strconv.FormatFloat(float64(n)/(1<<30), 'f', 1, 64), ".0") + "G"
	}
	return strconv.FormatInt((n+1<<19)>>20, 10) + "M"
}

func ago(unix int64) string { return span(time.Since(time.Unix(unix, 0))) }

// span is a time in its largest unit or two: "40s", "12m", "1h 5m".
func span(d time.Duration) string {
	s := int64(d.Round(time.Second) / time.Second)
	switch {
	case s < 0:
		return "0s"
	case s < 120:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm", s/60)
	case s%3600 < 60:
		return fmt.Sprintf("%dh", s/3600)
	}
	return fmt.Sprintf("%dh %dm", s/3600, s%3600/60)
}
