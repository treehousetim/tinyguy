package agentjob

// Applying the Agents tab's settings: install, update and remove coding agents, in the
// background.
//
// The Settings page's Agents tab saves [agents] in /etc/tinyguy/config.toml through the
// account helper (op agents_set, or agents_update for a version), which starts this job as
// its own transient systemd unit (tinyguy-agents-apply). It:
//
//  1. installs the turned-on machine-wide agents (Codex CLI: npm, as root, at its wanted
//     version, agents.Wanted) and removes the turned-off ones (internal/agents);
//  2. for each active person, as the person: installs Grok Build with xAI's script at its
//     wanted version, and Antigravity CLI with Google's script (the newest release; `agy
//     update` when theirs is older than the wanted version), when each is on (removes
//     each when it is off), writes or removes the turned-on plugins' files for each
//     turned-on agent (internal/pluginapply), and turns off each turned-on agent's own
//     update check in their settings (removing Tiny Guy's setting for the turned-off ones);
//  3. checks the versions again (agents.CheckVersions), for the Agents tab.
//
// The job's state is /var/lib/tinyguy/agents-apply.json (root's, mode 644: the dashboard
// reads it): kind (apply, update, auto), running, started, finished, error, installed (the
// version of each turned-on agent it installed or found), and the last lines of its
// output, without terminal color codes.
//
// An upgrade can ask for this job (Request: migration 0002 does when the config has Gemini
// CLI on, which this release reads as agy): it leaves /var/lib/tinyguy/agents-apply.pending,
// and setup/base.sh, at the end of the upgrade (as root, with the new release's code),
// starts the job with `start-pending`, the same way the Agents tab's Save does, once the
// machine-wide agents are in place.
//
// The daily timer (tinyguy-upgrade.service: upgrade auto, after Tiny Guy's own upgrade
// step) runs `daily`: the version check, and with [agents] auto_update = true, the newest
// published version of each agent that has a newer one, installed by this job in the
// timer's own process.
//
//	tinyguy agentjob run [--kind apply|update] | daily | status | start-pending [--check]

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/upgrade"
	"github.com/treehousetim/tinyguy/internal/users"
)

var (
	// State is the job's state file.
	State = envOr("TINYGUY_AGENTS_APPLY_STATE", "/var/lib/tinyguy/agents-apply.json")
	// Pending is an upgrade's request for the job (Request).
	Pending = envOr("TINYGUY_AGENTS_PENDING", "/var/lib/tinyguy/agents-apply.pending")
)

// Unit is the job's transient unit.
const Unit = "tinyguy-agents-apply"

// OutputTail is the characters of output the state file keeps.
const OutputTail = 8000

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// Hooks are the account helper's steps this job runs, set by internal/helper/agentops in
// its init (it imports this package, so this one can't import it).
var Hooks struct {
	// EnsurePersonAgents is the helper's ensure_person_agents: one person's agents.
	EnsurePersonAgents func(h *helper.Helper, u *users.User, c *config.Config) ([]string, error)
	// CheckVersions is agents.CheckVersions with the helper's people, fetcher and file.
	CheckVersions func(h *helper.Helper, c *config.Config) (agents.VersionCheck, error)
	// AutoUpdate is the helper's auto_update_agents: nil when nothing was installed.
	AutoUpdate func(h *helper.Helper, st agents.VersionCheck, say func(string)) (*Job, error)
}

func init() {
	cli.Register(cli.Command{Name: "agentjob", Help: "run [--kind apply|update] | daily | status | start-pending [--check]", Run: Main})
}

// ReadState is the state file as written ({} when it can't be read). path "" = State.
func ReadState(path string) helper.Dict {
	if path == "" {
		path = State
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return helper.Dict{}
	}
	return helper.DecodeDict(b)
}

// WriteState writes the state file (json indent=1, mode 644, replaced in one step).
func WriteState(d any, path string) error {
	if path == "" {
		path = State
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := pyjson.Dumps(d, pyjson.Options{Indent: 1, ASCII: true})
	if err != nil {
		return err
	}
	tmp := strings.TrimSuffix(path, filepath.Ext(path)) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// UnitActive says whether a unit that runs this job is active: its own (started by the
// account helper), or the daily timer's (tinyguy-upgrade.service, with [agents]
// auto_update)? `is-active` with several units answers 0 when at least one is. (Tests
// replace it.)
var UnitActive = func() bool {
	return exec.Command("systemctl", "is-active", "--quiet", Unit+".service", "tinyguy-upgrade.service").Run() == nil
}

// Running says whether the job runs: the state says so and its unit is active. active nil
// is UnitActive.
func Running(path string, active func() bool) bool {
	if active == nil {
		active = UnitActive
	}
	return pystr.Truthy(ReadState(path)["running"]) && active()
}

// Request asks for the job at the end of this upgrade (setup/base.sh runs start-pending).
// path "" = Pending.
func Request(reason, path string) error {
	if path == "" {
		path = Pending
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(pystr.Head(pystr.Strip(reason), 200)+"\n"), 0o644); err != nil {
		return err
	}
	return os.Chmod(path, 0o644)
}

// CmdResult is a finished command.
type CmdResult struct {
	Code           int
	Stdout, Stderr string
}

// Runner runs a command as root (systemd-run) with a timeout (tests replace it).
var Runner = func(args []string, timeout time.Duration) (CmdResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return CmdResult{ee.ExitCode(), out.String(), errb.String()}, nil
	}
	if err != nil {
		return CmdResult{}, err
	}
	return CmdResult{0, out.String(), errb.String()}, nil
}

// Now is the clock (tests replace it).
var Now = time.Now

// StartUnit starts the job as its own transient unit (as the account helper's Save does).
// It returns "" when it started, or why it didn't. state "" = State.
func StartUnit(kind, state string) string {
	_ = WriteState(pyjson.NewOrdered("running", true, "kind", kind, "started", Now().Unix(), "finished", 0,
		"error", "", "output", ""), state)
	cmd := []string{"systemd-run", "--quiet", "--collect", "--unit=" + Unit, "--property=TimeoutStartSec=3600",
		filepath.Join(config.RepoRoot, "bin", "tinyguy"), "agentjob", "run", "--kind", kind}
	r, err := Runner(cmd, 30*time.Second)
	if err != nil {
		r = CmdResult{Code: 1, Stderr: err.Error()}
	}
	if r.Code != 0 {
		why := "?"
		if lines := pystr.SplitLines(pystr.Strip(r.Stderr), false); len(lines) > 0 {
			why = lines[len(lines)-1]
		}
		why = pystr.Head(why, 200)
		_ = WriteState(pyjson.NewOrdered("running", false, "kind", kind, "finished", Now().Unix(),
			"error", "couldn't start: "+why, "output", ""), state)
		return why
	}
	return ""
}

// StartPending is setup/base.sh's step: when an upgrade asked for the job (Request), start
// it, unless it is running already. It returns 1 when it didn't start. path "" = Pending,
// state "" = State, active nil = UnitActive.
func StartPending(check bool, path, state string, active func() bool, say func(string)) int {
	if path == "" {
		path = Pending
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	reason := pystr.Strip(string(b))
	if check {
		say(fmt.Sprintf("would install the turned-on agents for each person (%s)", reason))
		return 0
	}
	if Running(state, active) {
		say(fmt.Sprintf("the agents job is running already (%s); it installs the turned-on agents", reason))
		os.Remove(path)
		return 0
	}
	if why := StartUnit("apply", state); why != "" {
		say("NOT OK: the agents job didn't start: " + why)
		return 1
	}
	os.Remove(path)
	say(fmt.Sprintf("started installing the turned-on agents for each person (%s; Settings → Agents shows it)", reason))
	return 0
}

// Job is the job's state as Run writes it.
type Job struct {
	Running   bool
	Kind      string
	Started   int64
	Finished  int64
	Error     string
	Output    string
	Installed *pyjson.Ordered // {agent: version}, in the turned-on agents' order
}

// MarshalJSON writes the Python's dict in its order.
func (j *Job) MarshalJSON() ([]byte, error) {
	inst := j.Installed
	if inst == nil {
		inst = pyjson.NewOrdered()
	}
	return pyjson.NewOrdered("running", j.Running, "kind", j.Kind, "started", j.Started, "finished", j.Finished,
		"error", j.Error, "output", j.Output, "installed", inst).MarshalJSON()
}

// Machine is the machine-wide step (tests replace it).
var Machine = agents.Machine

// AccountExists is helper.AccountExists (tests replace it).
var AccountExists = helper.AccountExists

// person is one person's agents: Grok Build installed or removed, and their plugins' files.
// It returns the number of steps that failed.
func person(h *helper.Helper, u *users.User, c *config.Config, say func(string)) int {
	var msg []string
	var err error
	if Hooks.EnsurePersonAgents == nil {
		err = helper.NotPorted("agentjob.Hooks.EnsurePersonAgents")
	} else {
		msg, err = Hooks.EnsurePersonAgents(h, u, c)
	}
	// one person's failure doesn't stop the others
	if err != nil {
		say(fmt.Sprintf("%s: NOT OK: %s", u.Login, pystr.Head(err.Error(), 300)))
		return 1
	}
	for _, line := range msg {
		say(fmt.Sprintf("%s: %s", u.Login, line))
	}
	return 0
}

// People is the active people whose accounts exist.
func People(h *helper.Helper) ([]*users.User, error) {
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	var out []*users.User
	for _, u := range reg.Users {
		if u.Status == "active" && AccountExists(u.Unix) {
			out = append(out, u)
		}
	}
	return out, nil
}

// Run is the job (as root). h is the account helper; state "" = State.
func Run(h *helper.Helper, c *config.Config, state, kind string, recheck bool) (*Job, error) {
	st := &Job{Running: true, Kind: kind, Started: Now().Unix(), Installed: pyjson.NewOrdered()}
	_ = WriteState(st, state)
	var lines []string
	say := func(text string) {
		lines = append(lines, upgrade.StripANSI(text))
		st.Output = pystr.Tail(strings.Join(lines, "\n"), OutputTail)
		_ = WriteState(st, state)
	}
	failed := 0
	say("Machine-wide agents (npm):")
	failed += Machine(c, false, func(t string) { say("  " + t) })
	people, err := People(h)
	if err != nil {
		return nil, err
	}
	say(fmt.Sprintf("People (%d):", len(people)))
	for _, u := range people {
		failed += person(h, u, c, func(t string) { say("  " + t) })
	}
	for _, a := range agents.TurnedOn(c) {
		if a.Install == "machine" {
			v := ""
			if !h.DryRun {
				v = agents.NpmInstalledVersion(a, "")
			}
			st.Installed.Set(a.ID, v)
		} else if a.ID != "claude" {
			st.Installed.Set(a.ID, agents.Wanted(a, c))
		}
	}
	if recheck && !h.DryRun {
		// the install itself is done; the check runs again daily
		var err error
		if Hooks.CheckVersions == nil {
			err = helper.NotPorted("agentjob.Hooks.CheckVersions")
		} else {
			_, err = Hooks.CheckVersions(h, c)
		}
		if err != nil {
			say("Version check didn't run: " + pystr.Head(err.Error(), 300))
		}
	}
	st.Running, st.Finished = false, Now().Unix()
	st.Output = pystr.Tail(strings.Join(lines, "\n"), OutputTail)
	if failed > 0 {
		st.Error = fmt.Sprintf("%d step(s) didn't work; the NOT OK lines say which", failed)
	}
	_ = WriteState(st, state)
	return st, nil
}

// Daily is the daily timer's agents step (upgrade auto, after Tiny Guy's upgrade step):
// check the versions; with [agents] auto_update = true, install the newer ones (the job,
// here). It returns the version check.
func Daily(h *helper.Helper, c *config.Config, say func(string)) (agents.VersionCheck, error) {
	if Hooks.CheckVersions == nil {
		return agents.VersionCheck{}, helper.NotPorted("agentjob.Hooks.CheckVersions")
	}
	st, err := Hooks.CheckVersions(h, c)
	if err != nil {
		return st, err
	}
	newer := agents.UpdatesAvailable(st)
	var parts []string
	for _, i := range newer {
		parts = append(parts, fmt.Sprintf("%s %s available", i, st.Agents[i].Latest))
	}
	if len(parts) == 0 {
		say("agents: up to date")
	} else {
		say("agents: " + strings.Join(parts, ", "))
	}
	if c.Agents.AutoUpdate && len(newer) > 0 {
		if Hooks.AutoUpdate == nil {
			return st, helper.NotPorted("agentjob.Hooks.AutoUpdate")
		}
		job, err := Hooks.AutoUpdate(h, st, say)
		if err != nil {
			return st, err
		}
		if job != nil {
			if job.Error != "" {
				say("agents: " + job.Error)
			} else {
				var inst []string
				for _, k := range job.Installed.Keys() {
					v, _ := job.Installed.Get(k)
					inst = append(inst, fmt.Sprintf("%s %s", k, v))
				}
				say("agents: installed " + strings.Join(inst, ", "))
			}
		}
	}
	return st, nil
}

// Geteuid is os.Geteuid (tests replace it).
var Geteuid = os.Geteuid

// Main is `tinyguy agentjob run [--kind apply|update] | daily | status | start-pending [--check]`.
func Main(args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlags("agentjob", stderr)
	kind := fs.String("kind", "apply", "apply or update")
	check := fs.Bool("check", false, "only say what would be done")
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, "usage: tinyguy-agentjob [-h] [--kind {apply,update}] [--check] {run,daily,status,start-pending}")
		return 2
	}
	if !cli.Choice(stderr, "tinyguy-agentjob", "what", pos[0], "run", "daily", "status", "start-pending") ||
		!cli.Choice(stderr, "tinyguy-agentjob", "--kind", *kind, "apply", "update") {
		return 2
	}
	what := pos[0]
	say := func(s string) { fmt.Fprintln(stdout, s) }
	if what == "status" {
		b, _ := pyjson.Dumps(ReadState(""), pyjson.Options{Indent: 1, ASCII: true})
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	if what == "start-pending" && *check {
		return StartPending(true, "", "", nil, say)
	}
	if Geteuid() != 0 {
		fmt.Fprintf(stderr, "agentjob %s is for root (the account helper and the daily timer start it)\n", what)
		return 2
	}
	if what == "start-pending" {
		return StartPending(false, "", "", nil, say)
	}
	h := helper.New()
	c, err := h.Config()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if what == "daily" {
		if _, err := Daily(h, c, say); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	st, err := Run(h, c, "", *kind, true)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if st.Error != "" {
		return 1
	}
	return 0
}
