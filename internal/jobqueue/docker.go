package jobqueue

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// docker run's options that take no value (docker run --help); every other option does.
var dockerFlags = map[string]bool{"--detach": true, "--disable-content-trust": true, "--help": true, "--init": true,
	"--interactive": true, "--no-healthcheck": true, "--oom-kill-disable": true, "--privileged": true,
	"--publish-all": true, "--quiet": true, "--read-only": true, "--rm": true, "--sig-proxy": true, "--tty": true,
	"--use-api-socket": true}

const dockerShortFlags = "diPqt"

// docker's own options that take a value, before the word "run".
var dockerGlobal = map[string]bool{"--config": true, "-c": true, "--context": true, "-H": true, "--host": true,
	"-l": true, "--log-level": true, "--tlscacert": true, "--tlscert": true, "--tlskey": true}

// Container is the container a `docker run` command starts.
type Container struct {
	Name   string
	Memory int64 // the limit tg-run gave it; 0 when the command has its own
	docker []string
}

// dockerRun is the command with the memory limit and a name for its container, for a
// `docker run`; c is nil for any other command.
func dockerRun(args []string, memory int64, name string) (out []string, c *Container, err error) {
	if filepath.Base(args[0]) != "docker" {
		return args, nil, nil
	}
	i := 1
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		if dockerGlobal[args[i]] {
			i++
		}
		i++
	}
	docker := args[:min(i, len(args))]
	if i < len(args) && args[i] == "container" {
		i++
	}
	if i >= len(args) || args[i] != "run" {
		return args, nil, nil
	}
	i++
	c = &Container{Name: name, Memory: memory, docker: docker}
	named := false
	for k := i; k < len(args) && strings.HasPrefix(args[k], "-") && args[k] != "--"; k++ {
		flag, value, given := strings.Cut(args[k], "=")
		detach := flag == "--detach" && value != "false"
		if !strings.HasPrefix(flag, "--") {
			// -it, -m512m, -itm 512m: letters, up to one that takes a value
			letters := strings.TrimLeft(args[k][1:], dockerShortFlags)
			detach = strings.Contains(args[k][1:len(args[k])-len(letters)], "d")
			if letters == "" {
				flag, given = "--tty", true
			} else {
				flag, given = "-"+letters[:1], len(letters) > 1
			}
		}
		if detach {
			return nil, nil, fmt.Errorf("docker run --detach returns while its container still runs, so the queue can't tell when the job ends: leave --detach out")
		}
		if !given && !dockerFlags[flag] {
			if k++; k < len(args) {
				value = args[k]
			}
		}
		switch flag {
		case "--name":
			named, c.Name = true, value
		case "-m", "--memory":
			c.Memory = 0
		}
	}
	out = append(out, args[:i]...)
	if c.Memory > 0 {
		m := strconv.FormatInt(memory, 10)
		out = append(out, "--memory="+m, "--memory-swap="+m)
	}
	if !named {
		out = append(out, "--name="+name)
	}
	return append(out, args[i:]...), c, nil
}

func (c *Container) run(args ...string) (string, error) {
	cmd := exec.Command(c.docker[0], append(append([]string{}, c.docker[1:]...), args...)...)
	timer := time.AfterFunc(30*time.Second, func() {
		if cmd.Process != nil {
			cmd.Process.Kill()
		}
	})
	defer timer.Stop()
	b, err := cmd.Output()
	return strings.TrimSpace(string(b)), err
}

// Stop stops the container, if it runs.
func (c *Container) Stop() { c.run("stop", "--time", "5", c.Name) }

// Watch reads the container's peak memory until the function it returns is called, which
// returns the last peak read (0 for none) and whether a process of it was stopped at the
// memory limit. The kernel's counts go away with the container, so they are read twice a
// second.
func (c *Container) Watch() func() (peak int64, oom bool) {
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var peak int64
	var oom bool
	wg.Add(1)
	go func() {
		defer wg.Done()
		group := ""
		for {
			if group == "" {
				if pid, err := c.run("inspect", "--format", "{{.State.Pid}}", c.Name); err == nil && pid != "0" {
					group = cgroupOf(pid)
				}
			}
			if group != "" {
				if n := readCount(filepath.Join(group, "memory.peak")); n > peak {
					peak = n
				}
				oom = oom || oomKills(group)
			}
			select {
			case <-stop:
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	return func() (int64, bool) {
		close(stop)
		wg.Wait()
		// A container kept after its end (no --rm) says so itself.
		if s, err := c.run("inspect", "--format", "{{.State.OOMKilled}}", c.Name); err == nil && s == "true" {
			oom = true
		}
		return peak, oom
	}
}

// cgroupOf is the folder of a process's cgroup ("" when it can't be read).
func cgroupOf(pid string) string {
	b, err := os.ReadFile("/proc/" + pid + "/cgroup")
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(l, "0::/"); ok && p != "" {
			return filepath.Join("/sys/fs/cgroup", p)
		}
	}
	return ""
}

func readCount(path string) int64 {
	b, _ := os.ReadFile(path)
	n, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return n
}

func oomKills(group string) bool {
	b, _ := os.ReadFile(filepath.Join(group, "memory.events"))
	for _, l := range strings.Split(string(b), "\n") {
		if n, ok := strings.CutPrefix(l, "oom_kill "); ok {
			return n != "0"
		}
	}
	return false
}
