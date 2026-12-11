package cleanup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/serve"
)

// Serve is what teardown needs from internal/serve: the copy's recipe, its compose project
// names, its state folder. Fields, so tests can stand in for them.
var Serve = struct {
	Detect       func(copy string) serve.Recipe
	ProjectName  func(home, copyName, copy string, r serve.Recipe, env map[string]string) (string, string)
	FixedProject func(copy string, r serve.Recipe) (string, string)
	StateDir     func(home, copyName string) string
	CopyProject  func(copyName string) string
	StartedHere  func(home, copyName string, env map[string]string) map[string]bool
}{serve.Detect, serve.ProjectName, serve.FixedProject, serve.StateDir, serve.CopyProject, serve.StartedHere}

// ---------------------------------------------------------------- teardown, as the person

// personEnv is the environment for the person's systemd and rootless Docker.
func personEnv() map[string]string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	run := env["XDG_RUNTIME_DIR"]
	if run == "" {
		run = "/run/user/" + strconv.Itoa(os.Getuid())
	}
	env["XDG_RUNTIME_DIR"] = run
	if env["DBUS_SESSION_BUS_ADDRESS"] == "" {
		env["DBUS_SESSION_BUS_ADDRESS"] = "unix:path=" + run + "/bus"
	}
	if env["DOCKER_HOST"] == "" {
		env["DOCKER_HOST"] = "unix://" + run + "/docker.sock"
	}
	return env
}

func envList(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k + "=" + m[k]
	}
	return out
}

func withEnv(m map[string]string, kv ...string) map[string]string {
	out := make(map[string]string, len(m)+len(kv)/2)
	for k, v := range m {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

type result struct {
	code           int
	stdout, stderr string
}

// run runs a command, its output captured: 127 when it isn't there, 124 when it takes
// longer than timeout. A variable: tests stand in for it (the Python tests patch _run).
var run = runCommand

// which is shutil.which(name, path=pathEnv) (a variable: tests answer for docker).
var which = lookPath

func runCommand(args []string, env map[string]string, cwd string, timeout time.Duration) result {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	if p, err := lookPath(args[0], env["PATH"]); err == nil {
		cmd.Path = p
		cmd.Err = nil
	} else {
		return result{127, "", args[0] + ": not found"}
	}
	cmd.Env = envList(env)
	cmd.Dir = cwd
	// docker compose and systemctl start helpers that may keep the output open after a
	// timeout kills them: don't wait for those (Python's subprocess.run kills and returns).
	cmd.WaitDelay = 5 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return result{124, "", fmt.Sprintf("%s: took longer than %gs", strings.Join(args[:min(3, len(args))], " "), timeout.Seconds())}
	}
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			if errors.Is(err, fs.ErrNotExist) {
				return result{127, "", args[0] + ": not found"}
			}
			return result{126, "", err.Error()}
		}
		return result{ee.ExitCode(), out.String(), errb.String()}
	}
	return result{0, out.String(), errb.String()}
}

// lookPath is shutil.which(name, path=pathEnv): the program in one of these folders.
func lookPath(name, pathEnv string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	for _, d := range filepath.SplitList(pathEnv) {
		if d == "" {
			d = "."
		}
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}

// dockerState is "yes" when the person's Docker answers, "none" when they have no Docker,
// else why it doesn't.
func dockerState(env map[string]string) string {
	if _, err := which("docker", env["PATH"]); err != nil {
		return "none"
	}
	info := []string{"docker", "info", "--format", "{{.ServerVersion}}"}
	if run(info, env, "", 60*time.Second).code == 0 {
		return "yes"
	}
	run([]string{"systemctl", "--user", "start", "docker.service"}, env, "", 120*time.Second)
	if run(info, env, "", 60*time.Second).code == 0 {
		return "yes"
	}
	home := env["HOME"]
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if !mayExist(filepath.Join(home, ".local", "share", "docker")) &&
		!mayExist(filepath.Join(home, ".config", "systemd", "user", "docker.service")) {
		return "none" // no rootless Docker was ever set up for them: nothing of theirs runs there
	}
	return "your Docker isn't answering"
}

// mayExist is whether p is there; when that can't be told, it counts as there.
func mayExist(p string) bool {
	_, err := os.Stat(p)
	if err == nil {
		return true
	}
	return !(errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP))
}

// composeHow is how to run compose for a copy: its compose files, where, and where a name
// every copy of the repository uses is set ("" when it's the copy's own).
type composeHow struct {
	files  []string
	cwd    string
	shared string
}

var projectNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func readText(p string, limit int) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return pystr.Head(Text(b), limit)
}

// projects is the copy's compose project names (its own, a kept earlier one, any its
// override file started), and how to run compose for it.
func projects(home, name, copy string, env map[string]string) ([]string, composeHow) {
	var how composeHow
	var proj string
	sd := Serve.StateDir(home, name)
	if IsRepo(copy) {
		r := Serve.Detect(copy)
		var where string
		proj, where = Serve.ProjectName(home, name, copy, r, env)
		how.shared = where
		ov := filepath.Join(sd, "compose.override.yml")
		if len(r.ComposeFiles) > 0 {
			for _, f := range r.ComposeFiles {
				how.files = append(how.files, filepath.Join(copy, f))
			}
			if exists(ov) {
				how.files = append(how.files, ov)
			}
			how.cwd = filepath.Join(copy, r.Dir)
		}
	} else {
		kept := pystr.Strip(readText(filepath.Join(sd, serve.ProjectFile), 200_000))
		if projectNameRE.MatchString(kept) {
			proj = kept
		} else {
			proj = Serve.CopyProject(name)
		}
	}
	others := Serve.StartedHere(home, name, env)
	delete(others, proj)
	return append([]string{proj}, sortedKeys(others)...), how
}

const labelFilter = "label=com.docker.compose.project="

// composeDown is `docker compose down -v --remove-orphans` for project, then anything
// still labeled with it. What is left (problems).
func composeDown(project string, how composeHow, env map[string]string, home string) []string {
	e := withEnv(env, "COMPOSE_PROFILES", "*")
	delete(e, "COMPOSE_FILE")
	down := []string{"docker", "compose", "--project-name", project, "down", "-v", "--remove-orphans"}
	done := false
	if len(how.files) > 0 && how.cwd != "" && isDir(how.cwd) {
		r := run(down, withEnv(e, "COMPOSE_FILE", strings.Join(how.files, ":")), how.cwd, 600*time.Second)
		done = r.code == 0
	}
	if !done { // no compose files (the folder is gone): by the project's name
		run(down, e, home, 600*time.Second)
	}
	for _, k := range []struct {
		kind string
		rm   []string
	}{{"ps", []string{"docker", "rm", "-f"}}, {"volume", []string{"docker", "volume", "rm", "-f"}},
		{"network", []string{"docker", "network", "rm"}}} {
		if ids := labeled(k.kind, project, env); len(ids) > 0 {
			run(append(append([]string{}, k.rm...), ids...), env, "", 300*time.Second)
		}
	}
	var left []string
	for _, k := range [][2]string{{"ps", "containers"}, {"volume", "volumes"}} {
		if ids := labeled(k[0], project, env); len(ids) > 0 {
			left = append(left, fmt.Sprintf("%d %s of compose project %s are still there", len(ids), k[1], project))
		}
	}
	return left
}

func labeled(kind, project string, env map[string]string) []string {
	args := []string{"docker", kind, "ls", "-q"}
	if kind == "ps" {
		args = []string{"docker", "ps", "-aq"}
	}
	r := run(append(args, "--filter", labelFilter+project), env, "", 60*time.Second)
	if r.code != 0 {
		return nil
	}
	return pystr.Split(r.stdout)
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func isLink(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode()&os.ModeSymlink != 0
}

// removeTree deletes a folder of the person's. Files their containers made (owned by their
// subordinate IDs) are deleted from inside their rootless Docker's user namespace
// (nsenter -U, where they own them). "" when it is gone, else why not.
func removeTree(path string, env map[string]string) (string, error) {
	if isLink(path) {
		return "", os.Remove(path)
	}
	if !exists(path) {
		return "", nil
	}
	os.RemoveAll(path)
	if !exists(path) {
		return "", nil
	}
	rundir := env["XDG_RUNTIME_DIR"]
	for _, pidFile := range []string{filepath.Join(rundir, "dockerd-rootless", "child_pid"), filepath.Join(rundir, "docker.pid")} {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			continue
		}
		pid := pystr.Strip(string(b))
		if _, ok := digits(pid); ok {
			run([]string{"nsenter", "-U", "--preserve-credentials", "-t", pid, "--", "rm", "-rf", "--", path}, env, "",
				600*time.Second)
			if !exists(path) {
				return "", nil
			}
		}
	}
	return path + " couldn't be deleted completely", nil
}

func unlinkMissingOK(p string) error {
	err := os.Remove(p)
	if err != nil && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func stopUnits(home, name string, env map[string]string) error {
	for _, unit := range []string{"tinyguy-serve@" + name + ".service", "tinyguy-rc@" + name + ".service"} {
		run([]string{"systemctl", "--user", "disable", "--now", unit}, env, "", 240*time.Second)
		run([]string{"systemctl", "--user", "reset-failed", unit}, env, "", 30*time.Second)
		// without their systemd running: the links that would start it
		if err := unlinkMissingOK(filepath.Join(home, ".config", "systemd", "user", "default.target.wants", unit)); err != nil {
			return err
		}
	}
	run([]string{"tmux", "kill-session", "-t", "=" + config.TmuxSession(name)}, env, "", 30*time.Second)
	return unlinkMissingOK(filepath.Join(home, ".config", "tinyguy", "rc", name))
}

// TeardownResult is {ok, blocked (when work was found), done, problems}.
type TeardownResult struct {
	OK       bool      `json:"ok"`
	Blocked  *Blockers `json:"blocked,omitempty"`
	Done     []string  `json:"done"`
	Problems []string  `json:"problems"`
}

// Teardown deletes the copy name: its site, Remote Control and agent terminal stopped, its
// compose project down with its volumes, its folder and its state folder deleted. With
// recheck (a copy whose folder is there), BlockersOf first, and again once its units are
// stopped: work found then keeps everything (Blocked). others: the person's other copies'
// names, so a compose project name every copy of a repository shares isn't taken down
// while another copy has it.
func Teardown(home, name string, others []string, recheck bool) (TeardownResult, error) {
	copy := filepath.Join(home, "projects", name)
	env := personEnv()
	done := []string{}
	problems := []string{}
	if recheck && exists(copy) {
		b, err := BlockersOf(copy)
		if err != nil {
			return TeardownResult{}, err
		}
		if b.Blocked {
			return TeardownResult{Blocked: &b, Done: []string{}, Problems: []string{}}, nil
		}
	}
	if err := stopUnits(home, name, env); err != nil {
		return TeardownResult{}, err
	}
	done = append(done, "site, Remote Control and agent terminal stopped")
	if recheck && exists(copy) {
		b, err := BlockersOf(copy)
		if err != nil {
			return TeardownResult{}, err
		}
		if b.Blocked {
			return TeardownResult{Blocked: &b, Done: done, Problems: []string{}}, nil
		}
	}
	docker := dockerState(env)
	if docker == "yes" {
		names, how := projects(home, name, copy, env)
		for i, p := range names {
			if how.shared != "" && i == 0 && sharedElsewhere(home, p, others) {
				done = append(done, fmt.Sprintf("compose project %s kept: another of your copies uses it too (%s)", p, how.shared))
				continue
			}
			left := composeDown(p, how, env, home)
			problems = append(problems, left...)
			if len(left) == 0 {
				done = append(done, fmt.Sprintf("compose project %s down, with its volumes", p))
			}
		}
	} else if docker != "none" {
		problems = append(problems, docker)
	}
	if len(problems) > 0 { // the folder stays until its containers and volumes are gone
		return TeardownResult{Done: done, Problems: problems}, nil
	}
	sd := Serve.StateDir(home, name)
	var had []string
	for _, x := range [][2]string{{copy, "~/projects/" + name}, {sd, "its state folder"}} {
		if isLink(x[0]) || exists(x[0]) {
			had = append(had, x[1])
		}
	}
	for _, p := range []string{copy, sd, filepath.Join(home, "projects", ".cloning-"+name)} {
		why, err := removeTree(p, env)
		if err != nil {
			return TeardownResult{}, err
		}
		if why != "" {
			problems = append(problems, why)
		}
	}
	if err := unlinkMissingOK(filepath.Join(home, "projects", ".cloning-"+name+".log")); err != nil {
		return TeardownResult{}, err
	}
	if len(had) > 0 && len(problems) == 0 {
		done = append(done, strings.Join(had, " and ")+" deleted")
	}
	return TeardownResult{OK: len(problems) == 0, Done: done, Problems: problems}, nil
}

func sharedElsewhere(home, project string, others []string) bool {
	for _, n := range others {
		c := filepath.Join(home, "projects", n)
		if IsRepo(c) {
			if name, _ := Serve.FixedProject(c, Serve.Detect(c)); name == project {
				return true
			}
		}
	}
	return false
}
