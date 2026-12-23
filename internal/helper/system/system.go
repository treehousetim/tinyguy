package system

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/agentjob"
	"github.com/treehousetim/tinyguy/internal/aptjob"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dnsjob"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/reboot"
	"github.com/treehousetim/tinyguy/internal/remotecontrol"
	"github.com/treehousetim/tinyguy/internal/upgrade"
)

func init() {
	helper.Register("upgrade_check", helper.ReadOnly, opUpgradeCheck)
	helper.Register("upgrade_start", helper.Changes, opUpgradeStart)
	helper.Register("upgrade_settings", helper.Changes, opUpgradeSettings)
	helper.Register("reboot_get", helper.ReadOnly, opRebootGet)
	helper.Register("reboot_settings", helper.Changes, opRebootSettings)
	helper.Register("reboot_now", helper.Changes, opRebootNow)
	helper.Register("reboot_cancel", helper.Changes, opRebootCancel)
	helper.Register("system_get", helper.ReadOnly, opSystemGet)
	helper.Register("setup_get", helper.ReadOnly, opSetupGet)
}

// merge is {"ok": true, **d}.
func merge(o *pyjson.Ordered, d *pyjson.Ordered) *pyjson.Ordered {
	for _, k := range d.Keys() {
		v, _ := d.Get(k)
		o.Set(k, v)
	}
	return o
}

// run runs a command with a time limit: (exit status, stdout, stderr). An error only when
// it couldn't start or ran out of time.
var run = func(timeout time.Duration, args ...string) (int, string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return -1, stdout.String(), stderr.String(), ctx.Err()
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), stdout.String(), stderr.String(), nil
	}
	return 0, stdout.String(), stderr.String(), err
}

// ----------------------------------------------------------- upgrades (internal/upgrade)

func opUpgradeCheck(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := h.Admin(req); err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok(), nil
	}
	st, err := upgrade.Check(nil)
	if err != nil {
		return nil, err
	}
	return merge(helper.Ok(), st), nil
}

// opUpgradeStart starts the upgrade as its own background job (a transient unit), so it
// carries on while install.sh restarts this helper and the dashboard.
func opUpgradeStart(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	to := ""
	if pystr.Truthy(req["to"]) {
		to = pystr.Str(req["to"])
	}
	if _, ok := upgrade.ParseTag(to); to != "" && !ok {
		return nil, helper.Refused("that isn't a release (vX.Y.Z)")
	}
	if upgrade.Running() {
		return nil, helper.Refused("an upgrade is already running")
	}
	if !h.DryRun && dnsjob.Running(h.DNSState, nil) {
		return nil, helper.Refused("a DNS provider change is being applied; upgrade after it finishes")
	}
	if !h.DryRun && agentjob.Running(h.AgentsState, nil) {
		return nil, helper.Refused("coding agents are being installed; upgrade after that finishes")
	}
	if !h.DryRun && aptjob.Running("", nil) {
		return nil, helper.Refused("the machine's package updates are being installed; upgrade after they finish")
	}
	if h.DryRun {
		return helper.Ok(), nil
	}
	cmd := []string{"systemd-run", "--quiet", "--collect", "--unit=tinyguy-upgrade-run", "--property=TimeoutStartSec=3600",
		upgrade.Binary(), "upgrade", "run"}
	if to != "" {
		cmd = append(cmd, "--to", to)
	}
	rc, _, stderr, err := run(30*time.Second, cmd...)
	if err != nil {
		return nil, err
	}
	if rc != 0 {
		lines := pystr.SplitLines(pystr.Strip(stderr), false)
		last := "?"
		if len(lines) > 0 {
			last = lines[len(lines)-1]
		}
		return nil, helper.Refused("couldn't start the upgrade: " + pystr.Head(last, 200))
	}
	audit.Log("upgrade", "start to="+orStr(to, "newest"), actor)
	return helper.Ok(), nil
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func boolWord(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// tableOf is tomllib.loads(text).get(name, def).
func tableOf(d map[string]any, name string, def any) any {
	if v, ok := d[name]; ok {
		return v
	}
	return def
}

// opUpgradeSettings writes [upgrade] in the machine's config (the Settings page). The
// previous file is kept as config.toml.bak, as dns_set does.
func opUpgradeSettings(h *helper.Helper, req helper.Request) (any, error) {
	return h.WithConfigLock(func() (any, error) {
		actor, err := h.Admin(req)
		if err != nil {
			return nil, err
		}
		want, err := config.ParseUpgrade(map[string]any{"channel": req["channel"], "auto": req["auto"]})
		if err != nil {
			return nil, helper.Refused(err.Error())
		}
		path := h.ConfigPath()
		if !isFile(path) {
			return nil, helper.Refusedf("this machine has no %s; run install.sh once first", path)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		oldConf := string(b)
		oldChannel, oldAuto := "?", "?"
		if d, err := config.LoadsTOML(oldConf); err == nil {
			if up, err := config.ParseUpgrade(tableOf(d, "upgrade", map[string]any{})); err == nil {
				oldChannel, oldAuto = up.Channel, boolWord(up.Auto)
			}
		}
		newConf, err := config.ReplaceTable(oldConf, "upgrade",
			fmt.Sprintf("channel = %s\nauto = %s\n", helper.TOMLStr(want.Channel), boolWord(want.Auto)))
		if err == nil {
			var d map[string]any
			if d, err = config.LoadsTOML(newConf); err == nil {
				_, err = config.ParseUpgrade(tableOf(d, "upgrade", map[string]any{}))
			}
		}
		if err != nil {
			return nil, helper.Refusedf("%s: %s", path, err)
		}
		if err := writeConfig(h, path, oldConf, newConf); err != nil {
			return nil, err
		}
		audit.Log("upgrade", fmt.Sprintf("settings channel=%s auto=%s (was channel=%s auto=%s)", want.Channel,
			boolWord(want.Auto), oldChannel, oldAuto), actor)
		return helper.Ok("channel", want.Channel, "auto", want.Auto, "changed", newConf != oldConf), nil
	})
}

// writeConfig writes config.toml (644) when it changed, the previous one kept as
// config.toml.bak (600).
func writeConfig(h *helper.Helper, path, oldConf, newConf string) error {
	if !h.DNSWrites || newConf == oldConf {
		return nil
	}
	if err := helper.WriteRootFile(path+".bak", oldConf, 0o600); err != nil {
		return err
	}
	return helper.WriteRootFile(path, newConf, 0o644)
}

func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// ----------------------------------------------------------- restarts (internal/reboot)

// machine is the helper's reboot.Machine: Helper.RebootMachine (tests: a fake one), else
// this machine's.
func machine(h *helper.Helper) *reboot.Machine {
	if m, ok := h.RebootMachine.(*reboot.Machine); ok && m != nil {
		return m
	}
	return reboot.NewMachine(reboot.DefaultWhere(), h.DryRun, func(s string) { slog.Info(s) })
}

func opRebootGet(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := h.Admin(req); err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	r := c.Reboot
	out := merge(helper.Ok(), reboot.Status(machine(h), &r))
	w, err := working(h)
	if err != nil {
		return nil, err
	}
	return out.Set("working", w), nil
}

// TmuxClients asks tmux for its clients: session, last activity, read-only.
var TmuxClients = []string{"tmux", "list-clients", "-F", "#{session_name}\t#{client_activity}\t#{client_readonly}"}

// Working is one person with a terminal attached.
type Working struct {
	Login    string   `json:"login"`
	Account  string   `json:"account"`
	Sessions []string `json:"sessions"`
	Typed    int64    `json:"typed"`
}

// working is who has a terminal attached now (tmux clients, read-only watchers left out):
// each person's login, their sessions and when they last typed. The Admin terminal is the
// machine account's.
func working(h *helper.Helper) ([]Working, error) {
	out := []Working{}
	if h.DryRun {
		return out, nil
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	type who struct{ login, unix string }
	var people []who
	for _, u := range reg.Users {
		if u.Status == "active" && helper.AccountExists(u.Unix) {
			people = append(people, who{u.Login, u.Unix})
		}
	}
	people = append(people, who{"Admin terminal", c.AdminAccount})
	for _, p := range people {
		r, err := person.AsUser(p.unix, TmuxClients, person.Opts{Timeout: 10 * time.Second})
		if err != nil {
			continue
		}
		sessions := map[string]bool{}
		var last int64
		for _, line := range pystr.SplitLines(r.Stdout, false) {
			x := strings.Split(line, "\t")
			if len(x) == 3 && x[2] != "1" {
				sessions[x[0]] = true
				if n, err := strconv.ParseInt(x[1], 10, 64); err == nil && digits(x[1]) && n > last {
					last = n
				}
			}
		}
		if len(sessions) > 0 {
			names := make([]string, 0, len(sessions))
			for s := range sessions {
				names = append(names, s)
			}
			sort.Strings(names)
			out = append(out, Working{p.login, p.unix, names, last})
		}
	}
	return out, nil
}

func digits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}

// opRebootSettings writes [reboot] in the machine's config (the Machine tab), the previous
// file kept as config.toml.bak, and rewrites the timer from it.
func opRebootSettings(h *helper.Helper, req helper.Request) (any, error) {
	return h.WithConfigLock(func() (any, error) {
		actor, err := h.Admin(req)
		if err != nil {
			return nil, err
		}
		want, err := config.ParseReboot(map[string]any{"auto": req["auto"], "day": req["day"], "time": req["time"]})
		if err != nil {
			return nil, helper.Refused(err.Error())
		}
		path := h.ConfigPath()
		if !isFile(path) {
			return nil, helper.Refusedf("this machine has no %s; run install.sh once first", path)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		oldConf := string(b)
		var old config.RebootConfig
		var newConf string
		err = func() error {
			d, err := config.LoadsTOML(oldConf)
			if err != nil {
				return err
			}
			if old, err = config.ParseReboot(d["reboot"]); err != nil {
				return err
			}
			if newConf, err = config.ReplaceTable(oldConf, "reboot", config.RebootTOML(want)); err != nil {
				return err
			}
			if d, err = config.LoadsTOML(newConf); err != nil {
				return err
			}
			_, err = config.ParseReboot(d["reboot"])
			return err
		}()
		if err != nil {
			return nil, helper.Refusedf("%s: %s", path, err)
		}
		if err := writeConfig(h, path, oldConf, newConf); err != nil {
			return nil, err
		}
		done := []string{}
		if !h.DryRun {
			if done, err = reboot.WriteTimer(machine(h), want); err != nil {
				return nil, err
			}
		}
		audit.Log("reboot", fmt.Sprintf("settings auto=%s day=%s time=%s (was auto=%s day=%s time=%s)",
			boolWord(want.Auto), want.Day, want.Time, boolWord(old.Auto), old.Day, old.Time), actor)
		return helper.Ok("auto", want.Auto, "day", want.Day, "time", want.Time, "on_calendar", reboot.OnCalendar(want),
			"changed", newConf != oldConf, "done", done), nil
	})
}

// opRebootNow is Reboot now: refused with the reasons when a check fails; otherwise the
// machine restarts in a minute (everyone's dashboard says when), unless an admin cancels.
func opRebootNow(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	info, err := reboot.StartNow(machine(h), actor, reboot.NowDelay)
	if err != nil {
		var re *reboot.Error
		if errors.As(err, &re) {
			return nil, helper.Refused("not restarting: " + re.Msg)
		}
		return nil, err
	}
	return helper.Ok("at", info.At, "kernel", info.Kernel, "previous", info.Previous), nil
}

func opRebootCancel(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	return helper.Ok("note", reboot.Cancel(machine(h), actor, req.Bool("undo"))), nil
}

// ----------------------------------------------------------- the Settings page

// tailnetName is this machine's name on the tailnet ("" when Tailscale can't tell).
var tailnetName = func() string {
	_, stdout, _, err := run(10*time.Second, "tailscale", "status", "--json", "--peers=false")
	if err != nil {
		return ""
	}
	var st map[string]any
	if json.Unmarshal([]byte(stdout), &st) != nil {
		return ""
	}
	self, ok := st["Self"].(map[string]any)
	if !ok {
		if _, present := st["Self"]; present {
			return "" // not a dict: AttributeError in the Python
		}
		self = map[string]any{}
	}
	name, ok := self["DNSName"]
	if !ok {
		name = ""
	}
	return strings.TrimRight(pystr.Str(name), ".")
}

func opSystemGet(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := h.Admin(req); err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	tailnet := ""
	if !h.DryRun {
		tailnet = tailnetName()
	}
	limits, err := limitsInfo(h, c)
	if err != nil {
		return nil, err
	}
	return helper.Ok("domain", c.Domain, "dashboard", c.DashboardFQDN(), "tailnet", tailnet, "config", h.ConfigPath(),
		"remote_control", pyjson.NewOrdered("prefix", c.RemoteControl.Prefix, "default", remotecontrol.DefaultPrefix(c.DashboardFQDN())),
		"limits", limits), nil
}
