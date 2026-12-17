package sites

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/options"
	"github.com/treehousetim/tinyguy/internal/helper/rcclone"
	"github.com/treehousetim/tinyguy/internal/helper/secrets"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/serve"
	"github.com/treehousetim/tinyguy/internal/users"
)

func init() {
	helper.Register("serve", helper.Changes, opServe)
	helper.Register("site_log", helper.ReadOnly, opSiteLog)
	helper.Register("migrate", helper.Changes, opMigrate)
	helper.Register("checks", helper.ReadOnly, opChecks)
	helper.Register("checks_run", helper.Changes, opChecksRun)
	helper.Register("reset", helper.Unlocked, opReset)
	helper.Register("seed_list", helper.Unlocked, opSeedList)
	helper.Register("seed_remove", helper.Unlocked, opSeedRemove)
	helper.RegisterStream("seed_put", SeedPut)
	helper.Register("watch_sessions", helper.ReadOnly, opWatchSessions)
	helper.Register("watch_notice", helper.Changes, opWatchNotice)
	helper.Register("watch_keys", helper.Changes, opWatchKeys)
	helper.Register("printers", helper.Changes, opPrinters)
	// install.sh: the copy sites' Caddy routes, rewritten
	helper.RegisterCommand("routes", func(h *helper.Helper) error {
		c, err := h.Config()
		if err != nil {
			return err
		}
		d, err := ServeDB(h)
		if err != nil {
			return err
		}
		return WriteRoutes(h, c, d)
	})
	serveFn = opServe
}

// The test seams: what the Python tests patch (subprocess.run, _linger, the other sections'
// writers, op_serve as checks_run calls it).
var (
	// Run runs a system command as root (subprocess.run with capture_output): its exit
	// status and output. stdin nil: no input. A command that runs past timeout is killed
	// and reported as a person.TimeoutError.
	Run = runCommand

	linger          = rcclone.Linger
	writeOptionsEnv = options.WriteOptionsEnv
	writeSecretsEnv = secrets.WriteSecretsEnv
	serveFn         func(h *helper.Helper, req helper.Request) (any, error)

	// Tinyguy is the tinyguy binary the person-side commands run (the Python's
	// `python3 -m tinyguy.serve`): this checkout's bin/tinyguy.
	Tinyguy = func() string { return filepath.Join(config.RepoRoot, "bin", "tinyguy") }
)

func runCommand(args []string, stdin *string, timeout time.Duration) (person.Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if stdin != nil {
		cmd.Stdin = strings.NewReader(*stdin)
	}
	err := cmd.Run()
	res := person.Result{Args: args, Stdout: out.String(), Stderr: errb.String()}
	if ctx.Err() == context.DeadlineExceeded {
		return res, &person.TimeoutError{Args: args, Timeout: timeout}
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.Code = ee.ExitCode()
		// killed by a signal: subprocess's returncode is -signal
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			res.Code = -int(ws.Signal())
		}
		return res, nil
	}
	return res, err
}

// lastLine is (text.strip().splitlines() or ["?"])[-1][:n]: the end of a command's
// complaint, for the person.
func lastLine(text string, n int) string {
	ls := pystr.SplitLines(pystr.Strip(text), false)
	if len(ls) == 0 {
		return "?"
	}
	return pystr.Head(ls[len(ls)-1], n)
}

// tailLines is "\n".join(text.splitlines()[-n:]).
func tailLines(text string, n int) string {
	ls := pystr.SplitLines(text, false)
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, "\n")
}

// hasCopy is any(p.name == name for p in their list's copies).
func hasCopy(h *helper.Helper, u *users.User, name string) (bool, error) {
	l, err := h.List(u.Unix)
	if err != nil {
		return false, err
	}
	for _, p := range l.Copies {
		if p.Name == name {
			return true, nil
		}
	}
	return false, nil
}

// present is whether their ~/projects/<name> is a clone.
func present(h *helper.Helper, u *users.User, name string) (bool, error) {
	got, err := h.CopiesPresent(u.Unix, []string{name})
	return len(got) > 0, err
}

// ----------------------------------------------------------- serve

// PortBase is port_base: the first of a copy's PortsPerCopy ports, from its person's uid
// and the copy's slot, so no two blocks overlap.
func PortBase(uid, slot int) (int, error) {
	base := serve.BasePort + (uid-1001)*serve.SlotsPerAccount*serve.PortsPerCopy + slot*serve.PortsPerCopy
	if !(1024 < base && base+serve.PortsPerCopy < 65536) {
		return 0, helper.Refused("no ports left for this account")
	}
	return base, nil
}

// Slot is _slot: the copy's slot among its person's served copies (the lowest free one for
// a copy that has none yet).
func Slot(d helper.Dict, unix, copyName string) (int, error) {
	slots := slotsOf(d)
	mine, ok := slots[unix].(map[string]any)
	if !ok {
		mine = map[string]any{}
		slots[unix] = mine
	}
	if v, ok := mine[copyName]; ok {
		return intOf(v), nil
	}
	used := map[int]bool{}
	for _, v := range mine {
		if n, ok := helper.AsInt(v); ok {
			used[int(n)] = true
		}
	}
	for i := 0; i < serve.SlotsPerAccount; i++ {
		if !used[i] {
			mine[copyName] = i
			return i, nil
		}
	}
	return 0, helper.Refusedf("you can serve at most %d copies at once", serve.SlotsPerAccount)
}

// SERVE_SWITCH turns the copy's site on, off, or restarts it, in their own systemd.
const serveSwitch = `
set -u
name=$1 what=$2 unit="tinyguy-serve@$1.service"
case $what in
  on)      systemctl --user reset-failed "$unit" 2>/dev/null
           systemctl --user enable -q "$unit" && systemctl --user restart --no-block "$unit" ;;
  off)     systemctl --user disable -q --now "$unit" ;;
  restart) systemctl --user reset-failed "$unit" 2>/dev/null; systemctl --user restart --no-block "$unit" ;;
esac
`

// ServeSwitch is SERVE_SWITCH (tests compare the command).
const ServeSwitch = serveSwitch

type recipe struct {
	Kind      string `json:"kind"`
	Source    string `json:"source"`
	ProxyHost any    `json:"proxy_host"`
}

// GrantTimeout is the longest u_grant_containers runs for Serve. Serve holds the change
// lock, which stops every other change on the machine meanwhile; past it the step's
// process group is killed and Serve fails (Serve again repeats the step).
const GrantTimeout = 300 * time.Second

// Serve is the serve operation, for another operation that holds the change lock (a copy's
// rename starts its site again).
func Serve(h *helper.Helper, req helper.Request) (any, error) { return opServe(h, req) }

func opServe(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	name, on := req.Str("name"), req.Str("on")
	if on != "on" && on != "off" && on != "restart" {
		return nil, helper.Refused("on must be on, off or restart")
	}
	lst, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	proj, err := lst.Copy(name)
	if err != nil {
		return nil, helper.Refusedf("no project called %s", name)
	}
	if on != "off" && proj.RemovedAt != 0 {
		return nil, helper.Refusedf("%s is removed: select Keep to use it again", name)
	}
	pw, err := pwd.ByName(u.Unix)
	if err != nil {
		return nil, helper.Refused("finish the account step first")
	}
	copyPath := filepath.Join(pw.Dir, "projects", name)
	if !h.DryRun {
		ok, err := present(h, u, name)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, helper.Refusedf("you have no copy of %s yet", name)
		}
	}
	d, err := ServeDB(h)
	if err != nil {
		return nil, err
	}
	sites := sitesOf(d)
	label := serve.HostLabel(name, u.Unix)
	site, _ := sites[label].(map[string]any)
	if len(site) > 0 && (site["unix"] != any(u.Unix) || site["copy"] != any(name)) {
		// e.g. copy web-x of alice and copy web of x-alice are both web-x-alice
		return nil, helper.Refusedf("the site name %s.%s is already used by %s's copy %s: add this project again under another name to serve it",
			label, c.Domain, getStr(site, "unix"), getStr(site, "copy"))
	}
	if on == "off" {
		if len(site) > 0 {
			delete(sites, label)
		}
	} else {
		r := recipe{Kind: "command", Source: "", ProxyHost: false}
		if !h.DryRun {
			if r, err = person.Call[recipe](u.Unix, "provision.u_recipe", 60*time.Second, copyPath); err != nil {
				return nil, err
			}
		}
		if r.Kind == "none" {
			return nil, helper.Refusedf("nothing to serve: %s", r.Source)
		}
		if !h.DryRun { // any kind: dev servers' scripts may run containers too
			// As them, so setfacl changes only files they own. Files their containers made
			// (owned by their subordinate IDs) keep the permissions they have.
			if _, err := person.RunAs(u.Unix, "provision.u_grant_containers", []any{copyPath, u.Unix, pw.UID}, GrantTimeout); err != nil {
				return nil, err
			}
		}
		if _, err := writeOptionsEnv(h, u, proj, copyPath, nil, nil); err != nil { // the options it starts with
			return nil, err
		}
		if err := writeSecretsEnv(h, u, proj.Repo, name); err != nil { // and its secrets' values
			return nil, err
		}
		slot, err := Slot(d, u.Unix, name)
		if err != nil {
			return nil, err
		}
		port, err := PortBase(pw.UID, slot)
		if err != nil {
			return nil, err
		}
		sites[label] = map[string]any{"unix": u.Unix, "copy": name, "port": port, "proxy_host": pystr.Truthy(r.ProxyHost)}
		var env strings.Builder
		for i := 0; i < serve.PortsPerCopy; i++ {
			key := "PORT"
			if i > 0 {
				key += "_" + strconv.Itoa(i)
			}
			fmt.Fprintf(&env, "%s=%d\n", key, port+i)
		}
		fmt.Fprintf(&env, "SITE_HOST=%s.%s\nSITE_URL=https://%s.%s\n", label, c.Domain, label, c.Domain)
		if !h.DryRun {
			sd := serve.StateDir(pw.Dir, name)
			text := env.String()
			if _, err := person.AsUser(u.Unix, []string{"bash", "-c", `mkdir -p "$1" && cat > "$1/ports.env"`, "w", sd},
				person.Opts{Stdin: &text, Timeout: 10 * time.Second}); err != nil {
				return nil, err
			}
		}
	}
	if err := SaveServeDB(h, d); err != nil {
		return nil, err
	}
	if err := WriteRoutes(h, c, d); err != nil {
		return nil, err
	}
	if !h.DryRun {
		if err := linger(h, u); err != nil {
			return nil, err
		}
		r, err := person.AsUser(u.Unix, []string{"bash", "-c", serveSwitch, "serve", name, on}, person.Opts{Timeout: 60 * time.Second})
		if err != nil {
			return nil, err
		}
		if r.Code != 0 {
			return nil, helper.Refused("couldn't switch it: " + lastLine(r.Stderr, 200))
		}
	}
	audit.Log("serve", fmt.Sprintf("name=%s %s site=%s", name, on, label), u.Login)
	site2 := ""
	if on != "off" {
		site2 = "https://" + label + "." + c.Domain
	}
	return helper.Ok("name", name, "site", site2), nil
}

// getStr is str(d.get(k)) ("None" when it is missing).
func getStr(d map[string]any, k string) string { return pystr.Str(d[k]) }

// SiteLogLines: the default, and the most.
const siteLogDefault, siteLogMax = 200, 5000

// opSiteLog is op_site_log: the end of a copy's site log (its tinyguy-serve@ unit, in their
// own journal), read as them: what the copy's Logs terminal starts with.
func opSiteLog(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	name := req.Str("name")
	lines := int64(siteLogDefault)
	if req.Has("lines") {
		n, ok := req.Int("lines")
		if !ok || n < 1 || n > siteLogMax {
			return nil, helper.Refusedf("lines must be a whole number from 1 to %d", siteLogMax)
		}
		lines = n
	}
	if ok, err := hasCopy(h, u, name); err != nil {
		return nil, err
	} else if !ok {
		return nil, helper.Refusedf("no project called %s", name)
	}
	if h.DryRun {
		return helper.Ok("name", name, "log", ""), nil
	}
	r, err := person.AsUser(u.Unix, []string{"journalctl", "--user", "-u", "tinyguy-serve@" + name + ".service", "-n",
		strconv.FormatInt(lines, 10), "-o", "short", "--no-pager", "--quiet"}, person.Opts{Timeout: 30 * time.Second})
	if err != nil {
		return nil, err
	}
	if r.Code != 0 {
		return nil, helper.Refused("couldn't read its log: " + lastLine(r.Stderr, 300))
	}
	return helper.Ok("name", name, "log", r.Stdout), nil
}

func opMigrate(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	name := req.Str("name")
	if ok, err := hasCopy(h, u, name); err != nil {
		return nil, err
	} else if !ok {
		return nil, helper.Refusedf("no project called %s", name)
	}
	if h.DryRun {
		return helper.Ok("output", ""), nil
	}
	r, err := person.AsUser(u.Unix, []string{Tinyguy(), "serve", "migrate", name},
		person.Opts{Timeout: 900 * time.Second, ExtraEnv: map[string]string{"TINYGUY_REPO": config.RepoRoot}})
	if err != nil {
		return nil, err
	}
	out := pystr.Strip(r.Stdout + r.Stderr)
	audit.Log("migrate", fmt.Sprintf("name=%s exit=%d", name, r.Code), u.Login)
	if r.Code != 0 {
		return nil, helper.Refusedf("migrate failed (exit %d): %s", r.Code, lastLine(out, 300))
	}
	return helper.Ok("output", tailLines(out, 40)), nil
}
