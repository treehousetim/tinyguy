package migrations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/agentjob"
	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pluginapply"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Migration 0002: Gemini CLI out, agy (Antigravity CLI) in its place: since June 18, 2026
// Gemini CLI doesn't serve personal Google accounts (Google AI Pro and Ultra); Antigravity
// CLI (`agy`) is Google's tool for them
// (https://developers.googleblog.com/an-important-update-transitioning-gemini-cli-to-antigravity-cli/).
//
// This migration doesn't change /etc/tinyguy/config.toml. Until the upgrade has worked, the
// config keeps `[agents] gemini` and `gemini_version`, which this release reads as agy
// (gemini = true is agy on) and the release before it still loads, so a rollback to that
// release finds a config it knows. install.sh's last step, once every other step has
// worked, renames them (`tinyguy config migrate-agents`). What this migration does is safe
// if the previous release comes back:
//
//   - The machine-wide npm package @google/gemini-cli (installed as root under /usr/local)
//     is uninstalled. (A rollback's setup/base.sh installs it again; this release's base.sh
//     removes it whenever it is there: agents' retired npm packages.)
//   - In each person's home folder, as the person: only what Tiny Guy wrote under ~/.gemini
//     is removed. That is the update-settings record ~/.gemini/tinyguy-update-settings.json
//     and the keys it lists in ~/.gemini/settings.json (when they still hold Tiny Guy's
//     value, false), and the plugins' files under ~/.gemini/commands that carry a plugin's
//     marker line. Everything else in ~/.gemini (Gemini CLI's sign-in, settings, history,
//     GEMINI.md) stays.
//   - When the config has Gemini CLI on (agy, for this release), the agents job is
//     requested (agentjob.Request): setup/base.sh starts it at the end of the upgrade, and
//     it installs agy for each person, as Save on the Agents tab does.
//
// Safe to run twice; on a machine that never had Gemini CLI it changes nothing.
func init() {
	Register(Migration{ID: "0002", Name: "gemini-to-agy", Run: run0002})
}

const npmPackage0002 = "@google/gemini-cli"

// oldCommands0002 is where earlier releases wrote the plugins' command files for Gemini
// CLI (under ~).
const oldCommands0002 = ".gemini/commands/"

// settingsScript0002 runs as the person (person.AsUser, `python3 -I -c`): the
// update-settings part of what earlier releases' agents.u_update_settings removed when
// Gemini CLI was turned off. It prints a JSON list of what it changed. It stays the
// Python's text: it rewrites the person's settings.json with Python's json module, so
// their keys keep their order and their numbers their spelling, as the release that wrote
// them left them.
const settingsScript0002 = `
import json, os, sys
home = sys.argv[1]
p = os.path.join(home, ".gemini", "settings.json")
rec = os.path.join(home, ".gemini", "tinyguy-update-settings.json")
keys = ("enableAutoUpdate", "enableAutoUpdateNotification")
done = []
if os.path.islink(p) or os.path.islink(rec) or not os.path.isfile(rec):
    print(json.dumps(done)); sys.exit(0)
try:
    with open(rec) as fh:
        record = json.load(fh)
    record = record if isinstance(record, dict) else {}
except (OSError, ValueError):
    record = {}
ours = [k for k in record.get("set", []) if k in keys]
try:
    with open(p) as fh:
        settings = json.load(fh)
    existed = True
except FileNotFoundError:
    settings, existed = {}, False
except (OSError, ValueError):
    print(json.dumps(done)); sys.exit(0)
general = settings.get("general", {}) if isinstance(settings, dict) else None
if existed and isinstance(general, dict):
    changed = False
    for k in ours:
        if general.get(k) is False:
            del general[k]
            changed = True
    if "general" in settings and not general and record.get("created_general"):
        del settings["general"]
        changed = True
    if not settings and record.get("created_file"):
        os.unlink(p)
        done.append("~/.gemini/settings.json (removed: Tiny Guy had made it)")
    elif changed:
        mode = os.stat(p).st_mode & 0o777
        tmp = p + ".tinyguy-migrating"
        with open(tmp, "w") as fh:
            fh.write(json.dumps(settings, indent=2) + "\n")
        os.chmod(tmp, mode)
        os.replace(tmp, p)
        done.append("Tiny Guy's keys in ~/.gemini/settings.json")
os.unlink(rec)
done.append("~/.gemini/tinyguy-update-settings.json")
print(json.dumps(done))
`

// cmdResult is a finished command run as root.
type cmdResult struct {
	Code           int
	Stdout, Stderr string
}

var (
	// lookPath is shutil.which (tests: a fake).
	lookPath = exec.LookPath
	// runCmd runs a command as root, capturing its output (tests: a fake). A command that
	// runs longer than timeout is killed, and that is an error.
	runCmd = func(args []string, timeout time.Duration) (cmdResult, error) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		if ctx.Err() != nil {
			return cmdResult{}, &person.TimeoutError{Args: args, Timeout: timeout}
		}
		var ee *exec.ExitError
		if err != nil && !errors.As(err, &ee) {
			return cmdResult{}, err
		}
		code := 0
		if ee != nil {
			code = ee.ExitCode()
		}
		return cmdResult{Code: code, Stdout: out.String(), Stderr: errb.String()}, nil
	}
)

func run0002(ctx Ctx) (string, error) {
	notes := []string{}
	path := config.MachineConfig
	agyOn := false
	if isFile(path) {
		a, err := readAgents0002(path)
		if err != nil {
			notes = append(notes, fmt.Sprintf("%s not read (%s)", path, err))
		} else {
			agyOn = a.Agy && contains(a.Legacy, "gemini")
		}
	}
	n, err := npmUninstall0002(ctx.Log)
	if err != nil {
		return "", err
	}
	notes = append(notes, n)
	h, err := homes0002(ctx)
	if err != nil {
		return "", err
	}
	notes = append(notes, h)
	if agyOn {
		if err := agentjob.Request("migration 0002: agy (Antigravity CLI) in place of Gemini CLI", ""); err != nil {
			return "", err
		}
		notes = append(notes, "[agents] gemini = true is agy for this release: the agents job installs agy for each "+
			"person at the end of the upgrade, and install.sh renames the key")
	}
	return strings.Join(notes, "; "), nil
}

func readAgents0002(path string) (config.AgentsConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return config.AgentsConfig{}, err
	}
	raw, err := config.LoadsTOML(string(b))
	if err != nil {
		return config.AgentsConfig{}, err
	}
	return config.ParseAgents(raw["agents"])
}

// npmUninstall0002 uninstalls @google/gemini-cli, installed for the whole machine by
// earlier releases.
func npmUninstall0002(log func(string)) (string, error) {
	prefix := agents.NPMPrefix
	if _, err := os.Stat(filepath.Join(prefix, "lib", "node_modules", npmPackage0002)); err != nil {
		return fmt.Sprintf("no %s installed", npmPackage0002), nil
	}
	if _, err := lookPath("npm"); err != nil {
		return fmt.Sprintf("NOT OK: %s is in %s/lib/node_modules, and npm isn't there to remove it", npmPackage0002, prefix), nil
	}
	r, err := runCmd([]string{"npm", "uninstall", "--global", "--prefix", prefix, npmPackage0002}, 600*time.Second)
	if err != nil {
		return "", err
	}
	if r.Code != 0 {
		out := r.Stderr
		if out == "" {
			out = r.Stdout
		}
		lines := pystr.SplitLines(pystr.Strip(out), false)
		if len(lines) > 3 {
			lines = lines[len(lines)-3:]
		}
		log(fmt.Sprintf("  npm uninstall %s: %s", npmPackage0002, pystr.Head(strings.Join(lines, " | "), 300)))
		return fmt.Sprintf("NOT OK: %s wasn't uninstalled (npm uninstall --global --prefix %s %s)", npmPackage0002, prefix,
			npmPackage0002), nil
	}
	return "uninstalled " + npmPackage0002, nil
}

// homes0002 removes Tiny Guy's files under each person's ~/.gemini, as the person.
func homes0002(ctx Ctx) (string, error) {
	st := plugins.ReadStateOrEmpty(plugins.State)
	marked := map[string][]string{}
	for pid, paths := range st["agent_paths"] {
		var ours []string
		for _, p := range plugins.AsStrings(paths) {
			if strings.HasPrefix(p, oldCommands0002) {
				ours = append(ours, p)
			}
		}
		if len(ours) > 0 {
			sort.Strings(ours)
			marked[pid] = ours
		}
	}
	pids := make([]string, 0, len(marked))
	for pid := range marked {
		pids = append(pids, pid)
	}
	sort.Strings(pids)
	reg, err := users.Load("")
	if err != nil {
		return "", err
	}
	settings, files := 0, 0
	for _, u := range reg.Users {
		if u.Status != "active" || !accountExists(u.Unix) {
			continue
		}
		home, err := homeOf(u.Unix)
		if err != nil {
			return "", err
		}
		r, err := person.AsUser(u.Unix, []string{"python3", "-I", "-c", settingsScript0002, home}, person.Opts{Timeout: 60 * time.Second})
		if err != nil {
			return "", err
		}
		var done any
		ok := false
		if r.Code == 0 {
			ok = json.Unmarshal([]byte(r.Stdout), &done) == nil && done != nil
		}
		if !ok {
			out := r.Stderr
			if out == "" {
				out = r.Stdout
			}
			last := "no answer"
			if lines := pystr.SplitLines(pystr.Strip(out), false); len(lines) > 0 {
				last = lines[len(lines)-1]
			}
			ctx.Log(fmt.Sprintf("  %s: Tiny Guy's Gemini CLI update settings weren't removed: %s", u.Login, pystr.Head(last, 200)))
		} else if pystr.Truthy(done) {
			settings++
		}
		for _, pid := range pids {
			res, err := callSyncMarked(u.Unix, home, marked[pid], pluginapply.MarkLines(pid), []string{})
			if err != nil {
				if !personFailure(err) {
					return "", err
				}
				ctx.Log(fmt.Sprintf("  %s: the %s plugin's Gemini CLI files weren't removed: %s", u.Login, pid, err))
				continue
			}
			files += len(res.Removed)
		}
	}
	return fmt.Sprintf("removed Tiny Guy's Gemini CLI update settings for %d person(s) and %d plugin file(s) "+
		"under ~/.gemini/commands; the rest of each ~/.gemini stays", settings, files), nil
}
