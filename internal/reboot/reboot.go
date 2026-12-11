// Package reboot restarts the machine into a newer kernel, safely (lib/tinyguy/reboot.py).
//
// Debian's unattended-upgrades installs new kernels; using one needs a restart. Tiny Guy
// restarts the machine when an admin asks (Settings → Machine → Reboot now, or the machine
// monitor's "reboot needed" chip) or on the [reboot] schedule, and keeps the new kernel
// only when the machine works with it.
//
// How a restart goes (Restart, one function for both)
//  1. Checks first (Checks): the machine boots with GRUB, set up as below; the kernel's
//     vmlinuz and initrd are in /boot, with a GRUB menu entry; /boot has room for another
//     initramfs; with Secure Boot on, the kernel image is signed (sbverify --list; without
//     sbverify, its package must come from Debian's signed kernel packages). Any failed
//     check: no restart, and the reasons are recorded and shown.
//  2. The sites that are running are recorded (their ports have a listener), with the
//     kernel running now and the one to try.
//  3. GRUB's saved default (the entry every boot uses) is set to the running kernel, and
//     the new kernel is set for the next boot only (grub-reboot). A kernel that hangs or
//     panics is restarted by the hardware watchdog or the panic setting, and that boot
//     uses the saved default: the previous kernel.
//  4. The admins are emailed (when mail is set up), the restart is in the audit log, and
//     the machine restarts.
//
// After the restart (tinyguy-boot-check.service, BootCheck)
//
// The check waits up to 10 minutes for: a Tailscale address; the dashboard answering on
// its socket; the account helper; the edge web server; and every site recorded in step 2
// listening again. All of them: the booted kernel becomes the saved default (kept). Any
// one missing: the reasons are recorded and the machine restarts once more, into the
// saved default (reverted); that next boot records the result and restarts nothing (at
// most one automatic restart back per attempt). A boot that came up with the previous
// kernel instead of the new one is recorded as reverted, with that reason.
//
// The machine's side (Setup, run by setup/base.sh as root on every install and upgrade)
//   - /etc/default/grub.d/99-tinyguy.cfg: GRUB_DEFAULT=saved, GRUB_SAVEDEFAULT=false, and
//     panic=10 on the kernel command line (for a panic before sysctl settings apply), then
//     update-grub; the saved default set to the running kernel when none is set.
//   - /etc/sysctl.d/90-tinyguy-panic.conf: kernel.panic = 10 (restart 10 s after a panic).
//   - With a hardware watchdog (/dev/watchdog0): /etc/systemd/system.conf.d/
//     50-tinyguy-watchdog.conf, RuntimeWatchdogSec=30s and RebootWatchdogSec=10min, so a
//     hung machine restarts. Without one, only the panic setting and the check after a
//     restart.
//   - The units: tinyguy-boot-check.service, tinyguy-reboot.service and its timer
//     (OnCalendar from [reboot]; rewritten when the setting changes), tinyguy-reboot-now
//     (Reboot now's countdown, a transient unit).
//
// A machine without GRUB (a container, systemd-boot) gets the sysctl and watchdog settings
// and a note; its restarts are refused by the checks.
//
// Files
//
//	/var/lib/tinyguy/reboot.json         root, 600: the attempt in progress, the results,
//	                                     a canceled night, a pending Reboot now
//	/var/lib/tinyguy/reboot-notice.json  644: what the dashboard needs for everyone's notice
//	                                     (when a pending restart happens, a canceled night)
//
// Commands
//
//	tinyguy reboot setup [--check]        base.sh
//	tinyguy reboot scheduled [--dry-run]  tinyguy-reboot.service (the timer)
//	tinyguy reboot now                    Reboot now's countdown unit
//	tinyguy reboot boot-check [--dry-run] tinyguy-boot-check.service
//	tinyguy reboot status                 what the Machine tab shows, as JSON
package reboot

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/mail"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/upgrade"
)

const (
	// Mark is the first line of every file this package writes.
	Mark          = "# Written by Tiny Guy (internal/reboot): edit that, not this file.\n"
	NoticeHours   = 3  // everyone's dashboard says so this long before a scheduled restart
	NowDelay      = 60 // Reboot now: the countdown, in seconds
	CheckFor      = 600
	CheckEvery    = 15
	History       = 20 // results kept in reboot.json
	PanicSeconds  = 10
	WatchdogRun   = "30s"
	WatchdogBoot  = "10min"
	NowUnit       = "tinyguy-reboot-now"
	oneHour       = 3600
	defaultInitrd = 64 << 20
)

// GrubWritable is the file systems on which GRUB writes its environment file at boot
// (save_env): a plain partition with one of these. Not LVM, RAID, LUKS, btrfs, XFS or ZFS.
var GrubWritable = []string{"ext2", "ext3", "ext4", "vfat"}

// DayNames are systemd's names of [reboot] day's values.
var DayNames = map[string]string{"mon": "Mon", "tue": "Tue", "wed": "Wed", "thu": "Thu", "fri": "Fri", "sat": "Sat", "sun": "Sun"}

var weekdays = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"} // by time.Weekday

// Error is RebootError: why a restart can't start, for the person.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

// Binary is the program the units and the countdown run.
func Binary() string { return filepath.Join(config.RepoRoot, "bin", "tinyguy") }

// ------------------------------------------------------------------ settings and the schedule

// LoadSettings is [reboot] from the machine's config (defaults when there is no table, or
// no config).
func LoadSettings(w Where) config.RebootConfig {
	var c *config.Config
	var err error
	if isFile(w.Config) {
		c, err = config.LoadWith(config.LoadOptions{Path: w.Config})
	} else {
		c, err = config.Load()
	}
	if err != nil {
		return config.DefaultReboot()
	}
	return c.Reboot
}

// OnCalendar is systemd's OnCalendar= for the schedule: every day, or one day a week, at
// the time.
func OnCalendar(r config.RebootConfig) string {
	when := "*-*-* " + r.Time + ":00"
	if r.Day == "any" {
		return when
	}
	return DayNames[r.Day] + " " + when
}

// NextRun is when the timer next runs, after now (local time).
func NextRun(r config.RebootConfig, now time.Time) time.Time {
	hh, _ := strconv.Atoi(r.Time[:2])
	mm, _ := strconv.Atoi(r.Time[3:])
	for i := range 8 {
		d := time.Date(now.Year(), now.Month(), now.Day()+i, hh, mm, 0, 0, now.Location())
		if d.After(now) && (r.Day == "any" || weekdays[d.Weekday()] == r.Day) {
			return d
		}
	}
	panic("unreachable")
}

// Unit is one unit file.
type Unit struct{ Name, Text string }

// Units are the unit files: the check after a restart, the scheduled restart and its timer.
func Units(r config.RebootConfig) []Unit {
	bin := Binary()
	return []Unit{
		{"tinyguy-boot-check.service", Mark + fmt.Sprintf(`[Unit]
Description=tinyguy: check the machine after a restart; keep the new kernel or go back to the previous one
Wants=network-online.target
After=network-online.target tailscaled.service docker.service tinyguy-provision.service tinyguy-dashboard.service

[Service]
# simple, not oneshot: the boot doesn't wait for the check (up to %d minutes)
Type=simple
ExecStart=%s reboot boot-check

[Install]
WantedBy=multi-user.target
`, CheckFor/60, bin)},
		{"tinyguy-reboot.service", Mark + fmt.Sprintf(`[Unit]
Description=tinyguy: restart into a newer kernel when one is waiting ([reboot] in the config)

[Service]
Type=oneshot
ExecStart=%s reboot scheduled
`, bin)},
		{"tinyguy-reboot.timer", Mark + fmt.Sprintf(`[Unit]
Description=tinyguy: the restart schedule ([reboot] in the config; the Settings page's Machine tab)

[Timer]
OnCalendar=%s
AccuracySec=1min
# A time missed while the machine was off is not made up at the next start.
Persistent=false

[Install]
WantedBy=timers.target
`, OnCalendar(r))},
	}
}

// UnitText is one of Units' texts.
func UnitText(r config.RebootConfig, name string) string {
	for _, u := range Units(r) {
		if u.Name == name {
			return u.Text
		}
	}
	return ""
}

// ------------------------------------------------------------------ state

// State is reboot.json, as the Python's dict: numbers read as json.Number.
type State = map[string]any

func readJSONDict(path string) State {
	b, err := os.ReadFile(path)
	if err != nil {
		return State{}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return State{}
	}
	if d, ok := v.(map[string]any); ok {
		return d
	}
	return State{}
}

// ReadState is reboot.json ({} when it can't be read).
func ReadState(w Where) State { return readJSONDict(w.State) }

// ReadNoticeFile is reboot-notice.json ({} when it can't be read).
func ReadNoticeFile(w Where) State { return readJSONDict(w.Notice) }

// SaveState writes reboot.json (root, 600), and reboot-notice.json (644): the parts
// everyone's notice needs, without names.
func SaveState(m *Machine, st State) error {
	if m.DryRun {
		return nil
	}
	hist := list(st["history"])
	if len(hist) > History {
		hist = hist[len(hist)-History:]
	}
	st["history"] = hist
	pub := map[string]any{"skip": orEmpty(st, "skip")}
	if p := dict(st["pending"]); truthy(st["pending"]) {
		pub["pending"] = map[string]any{"at": p["at"], "kernel": p["kernel"]}
	}
	if a := dict(st["attempt"]); truthy(st["attempt"]) && a["boot_id"] == any(m.BootID()) {
		pub["restarting"] = a["started"]
		pub["boot_id"] = a["boot_id"] // the boot being left: the notice ends with it
	}
	b, err := pyjson.Dumps(st, pyjson.Options{Indent: 1, ASCII: true, SortKeys: true})
	if err != nil {
		return err
	}
	if err := m.Write(m.W.State, string(b), 0o600); err != nil {
		return err
	}
	b, err = pyjson.Dumps(pub, pyjson.Options{ASCII: true, SortKeys: true})
	if err != nil {
		return err
	}
	return m.Write(m.W.Notice, string(b), 0o644)
}

// save is SaveState where a failure to write is only logged: the Python raised, and the
// command's or the helper's caller reported it; here the step goes on, which is what the
// state then says.
func save(m *Machine, st State) {
	if err := SaveState(m, st); err != nil {
		m.Out("couldn't write " + m.W.State + ": " + err.Error())
	}
}

// recordAudit is the helper's audit log (journal tag tinyguy-users), as its other changes.
func recordAudit(m *Machine, action, detail, actor string) {
	if actor == "" {
		actor = "?"
	}
	line := "reboot " + action + " " + detail + " by=" + actor
	if m != nil && m.DryRun {
		m.Out("would record: " + line)
		return
	}
	audit.Line(line)
}

// TellAdmins emails the admins (mail's recipients), when mail is set up. Returns a note
// ("" when it was sent). Tests replace it.
var TellAdmins = func(m *Machine, subject, body string) string {
	env := mail.ReadEnv("")
	if !mail.Configured(env) {
		return "mail isn't set up: no email sent"
	}
	to := recipients(env)
	if m.DryRun {
		m.Out("would email " + strings.Join(to, ", ") + ": " + subject)
		return ""
	}
	host, _ := os.Hostname()
	if err := mail.Send(to, host+": "+subject, body, env); err != nil {
		return "the email wasn't sent: " + err.Error()
	}
	return ""
}

// recipients is mail's recipients(): ALERTS_TO's addresses.
func recipients(env map[string]string) []string {
	out := []string{}
	for _, a := range strings.Split(env["ALERTS_TO"], ",") {
		if a = pystr.Strip(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// ------------------------------------------------------------------ before a restart

var signatureRE = regexp.MustCompile(`(?m)^signature \d+`)

// Checks is why the machine shouldn't restart into target now ([] when it can). entries
// nil reads GRUB's menu.
func Checks(m *Machine, target, running string, entries []Entry) []string {
	w := m.W
	text := m.GrubText()
	problems := GrubProblems(w, text)
	if upgrade.Running() {
		problems = append(problems, "an upgrade of Tiny Guy is running")
	}
	if text == nil {
		return problems
	}
	for _, p := range []string{"grub-reboot", "grub-set-default", "grub-editenv"} {
		if !m.Sys.Has(p) {
			problems = append(problems, p+" isn't installed")
		}
	}
	fstype, device := m.Sys.BootFS()
	if !contains(GrubWritable, fstype) || strings.HasPrefix(device, "/dev/mapper/") || strings.HasPrefix(device, "/dev/md") {
		// GRUB clears a one-time entry by writing its environment file while it starts; on
		// these it can't, and the new kernel would start every time.
		problems = append(problems, fmt.Sprintf("GRUB can't write its environment file on %s (%s), "+
			"so a kernel can't be tried for one boot only", orStr(device, "?"), orStr(fstype, "unknown")))
	}
	if entries == nil {
		entries = ParseGrubCfg(*text)
	}
	if EntryFor(entries, running) == "" {
		problems = append(problems, fmt.Sprintf("GRUB's menu has no entry for the running kernel %s (update-grub)", running))
	}
	if target != running && EntryFor(entries, target) == "" {
		problems = append(problems, fmt.Sprintf("GRUB's menu has no entry for kernel %s (update-grub)", target))
	}
	vmlinuz, initrd := filepath.Join(w.Boot, "vmlinuz-"+target), filepath.Join(w.Boot, "initrd.img-"+target)
	for _, f := range []struct{ path, what string }{{vmlinuz, "kernel image"}, {initrd, "initramfs"}} {
		fi, err := os.Stat(f.path)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("the %s %s isn't there", f.what, f.path))
		case fi.Size() == 0:
			problems = append(problems, fmt.Sprintf("the %s %s is empty", f.what, f.path))
		}
	}
	var biggest int64 = -1
	if es, err := os.ReadDir(w.Boot); err == nil {
		for _, e := range es {
			if strings.HasPrefix(e.Name(), "initrd.img-") {
				if fi, err := os.Stat(filepath.Join(w.Boot, e.Name())); err == nil && fi.Size() > biggest {
					biggest = fi.Size()
				}
			}
		}
	}
	if biggest < 0 {
		biggest = defaultInitrd
	}
	need := int64(float64(biggest) * 1.2)
	if free := m.Sys.BootFree(); free < need {
		problems = append(problems, fmt.Sprintf("/boot has %d MB free; another initramfs needs about %d MB", free>>20, need>>20))
	}
	if m.Sys.SecureBoot() && exists(vmlinuz) {
		if why := Signed(m, vmlinuz); why != "" {
			problems = append(problems, why)
		}
	}
	return problems
}

// Signed is "" when the kernel image is signed (Secure Boot would refuse an unsigned one).
func Signed(m *Machine, vmlinuz string) string {
	if m.Sys.Has("sbverify") {
		rc, out := m.Ask("sbverify", "--list", vmlinuz)
		if rc == 0 && signatureRE.MatchString(out) {
			return ""
		}
		return fmt.Sprintf("Secure Boot is on and %s isn't signed (sbverify --list)", vmlinuz)
	}
	rc, out := m.Ask("dpkg-query", "-S", vmlinuz)
	pkg := ""
	if rc == 0 {
		before, _, _ := strings.Cut(out, ":")
		pkg = pystr.Strip(before)
	}
	if pkg == "" {
		return fmt.Sprintf("Secure Boot is on and %s isn't from a package (sbverify isn't installed to check its signature)", vmlinuz)
	}
	rc, source := m.Ask("dpkg-query", "-W", "-f", "${source:Package}", pkg)
	if rc == 0 && strings.HasPrefix(pystr.Strip(source), "linux-signed") && !strings.HasSuffix(pkg, "-unsigned") {
		return ""
	}
	return fmt.Sprintf("Secure Boot is on and %s isn't one of Debian's signed kernel packages", pkg)
}

// Needed is (a scheduled restart is due, the kernel it would use): Debian says a restart
// is needed and a newer kernel than the running one is installed.
func Needed(m *Machine) (bool, string) {
	kernel := WaitingKernel(m.Release(), InstalledKernels(m.W))
	return exists(m.W.RebootRequired) && kernel != "", kernel
}

// Site is a site that was running before a restart.
type Site struct {
	Site string `json:"site"`
	Port int    `json:"port"`
}

// pyInt is Python's int(x) of a decoded value.
func pyInt(v any) (int, bool) {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n), true
		}
		if f, err := x.Float64(); err == nil {
			return int(f), true
		}
	case string:
		n, err := strconv.Atoi(pystr.Strip(x))
		return n, err == nil
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	}
	return 0, false
}

// RunningSites is the sites whose port has a listener now.
func RunningSites(m *Machine) []Site {
	out := []Site{}
	db := readJSONDict(m.W.ServeDB)
	sites, ok := db["sites"].(map[string]any)
	if !ok {
		return out
	}
	labels := make([]string, 0, len(sites))
	for k := range sites {
		labels = append(labels, k)
	}
	sort.Strings(labels)
	for _, label := range labels {
		s, ok := sites[label].(map[string]any)
		if !ok {
			continue
		}
		port, ok := pyInt(s["port"])
		if !ok {
			continue
		}
		if len(m.Sys.Listeners(port)) > 0 {
			out = append(out, Site{label, port})
		}
	}
	return out
}

func sitesOf(v any) []Site {
	out := []Site{}
	for _, x := range list(v) {
		switch s := x.(type) {
		case Site:
			out = append(out, s)
		case map[string]any:
			port, _ := pyInt(s["port"])
			out = append(out, Site{str(s["site"]), port})
		}
	}
	return out
}

// RestartResult is Restart's answer.
type RestartResult struct {
	OK       bool     `json:"ok"`
	Kernel   string   `json:"kernel"`
	Problems []string `json:"problems"`
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Restart is the one restart: checks, record, GRUB (saved default = this kernel, the new
// one once), email, audit, then `systemctl reboot`. kind: "now" (an admin) or "schedule".
// With problems, nothing was changed but the record.
func Restart(m *Machine, actor, kind string) RestartResult {
	w := m.W
	running := m.Release()
	target := orStr(WaitingKernel(running, InstalledKernels(w)), running)
	st := ReadState(w)
	entries := ParseGrubCfg(deref(m.GrubText()))
	problems := Checks(m, target, running, entries)
	probe := State{}
	for k, v := range st {
		probe[k] = v
	}
	probe["pending"] = nil
	if why := Busy(m, probe); why != "" {
		problems = append(problems, why)
	} else if truthy(st["attempt"]) { // its check never recorded a result (the hour in Busy has passed)
		old := dict(st["attempt"])
		delete(st, "attempt")
		rec := result(old, "unknown", []string{"the check after the restart didn't finish"})
		rec["finished"] = int64(m.Now())
		st["history"] = append(list(st["history"]), rec)
	}
	started := int64(m.Now())
	if len(problems) > 0 {
		hist := list(st["history"])
		var last map[string]any
		if len(hist) > 0 {
			last = dict(hist[len(hist)-1])
		}
		st["history"] = append(hist, map[string]any{"kernel": target, "previous": running, "result": "not started",
			"reasons": problems, "actor": actor, "kind": kind, "started": started, "finished": started})
		save(m, st)
		recordAudit(m, "refused", fmt.Sprintf("kernel=%s reasons=%s", target, strings.Join(problems, "; ")), actor)
		if kind == "schedule" && !(str(last["result"]) == "not started" && str(last["kernel"]) == target &&
			sameStrings(last["reasons"], problems)) { // once, not every night
			var body strings.Builder
			fmt.Fprintf(&body, "The scheduled restart into kernel %s didn't start:\n", target)
			for _, p := range problems {
				fmt.Fprintf(&body, "  - %s\n", p)
			}
			body.WriteString("It tries again at the next scheduled time.\n")
			if note := TellAdmins(m, "not restarting into kernel "+target, body.String()); note != "" {
				m.Out(note)
			}
		}
		return RestartResult{false, target, problems}
	}
	sites := RunningSites(m)
	attempt := map[string]any{"id": newID(), "kernel": target, "previous": running, "actor": actor, "kind": kind,
		"started": started, "boot_id": m.BootID(), "stage": "trying", "sites": sites}
	st["attempt"] = attempt
	delete(st, "pending")
	save(m, st)
	rc, out := m.act("grub-set-default", EntryFor(entries, running))
	if rc == 0 && target != running {
		rc, out = m.act("grub-reboot", EntryFor(entries, target))
	}
	if rc != 0 {
		delete(st, "attempt")
		why := []string{"GRUB's boot entries couldn't be set: " + pystr.Tail(out, 300)}
		rec := result(attempt, "not started", why)
		rec["finished"] = int64(m.Now())
		st["history"] = append(list(st["history"]), rec)
		save(m, st)
		recordAudit(m, "refused", fmt.Sprintf("kernel=%s reasons=%s", target, why[0]), actor)
		return RestartResult{false, target, why}
	}
	who := actor
	if kind == "schedule" {
		who = "the schedule"
	}
	change := fmt.Sprintf("with the same kernel %s", running)
	if target != running {
		change = fmt.Sprintf("to use kernel %s (running %s)", target, running)
	}
	body := fmt.Sprintf("This machine is restarting now %s.\nStarted by: %s.\n", change, who)
	if target != running {
		body += fmt.Sprintf("The new kernel is used for this boot only. After the restart, Tiny Guy checks Tailscale, "+
			"the dashboard, the account helper and the web server, keeps the new kernel when they all "+
			"come back, and restarts into %s when they don't. It also reports which of the "+
			"%d running site(s) don't come back.\n", running, len(sites))
	}
	note := TellAdmins(m, "restarting "+change, body)
	recordAudit(m, "start", fmt.Sprintf("kernel=%s previous=%s sites=%d kind=%s", target, running, len(sites), kind), actor)
	if note != "" {
		m.Out(note)
	}
	m.act("systemctl", "reboot")
	return RestartResult{true, target, []string{}}
}

// Busy is why another restart can't start now ("" when it can): a restart this boot
// started, or one whose check after the restart is still running (within the last hour).
func Busy(m *Machine, st State) string {
	if a := dict(st["attempt"]); truthy(st["attempt"]) {
		started, _ := num(a["started"])
		if a["boot_id"] == any(m.BootID()) || m.Now()-started < oneHour {
			return "a restart is already in progress"
		}
	}
	if truthy(st["pending"]) {
		return "a restart is already counting down"
	}
	return ""
}

func result(a map[string]any, res string, reasons []string) map[string]any {
	started := a["started"]
	if started == nil {
		started = 0
	}
	return map[string]any{"kernel": orDefault(a["kernel"], ""), "previous": orDefault(a["previous"], ""), "result": res,
		"reasons": reasons, "actor": orDefault(a["actor"], ""), "kind": orDefault(a["kind"], ""), "started": started}
}

// ------------------------------------------------------------------ after a restart

// Health is what of the machine's own services isn't back yet ([] when all are): Tailscale,
// the dashboard, the account helper, the edge web server (which runs in Docker, so a kernel
// that breaks Docker shows here). These decide whether a new kernel is kept. Sites are
// reported by SitesDown, never a reason to go back: a site can fail for its own reasons.
func Health(m *Machine) []string {
	out := []string{}
	for _, x := range []string{m.Sys.TailscaleUp(), m.Sys.DashboardUp()} {
		if x != "" {
			out = append(out, x)
		}
	}
	if !m.Sys.UnitActive("tinyguy-provision.service") {
		out = append(out, "the account helper (tinyguy-provision) isn't running")
	}
	if edge := m.Sys.EdgeUp(); edge != "" {
		out = append(out, edge)
	}
	return out
}

// SitesDown is the sites that were running before the restart and aren't running again.
func SitesDown(m *Machine, sites []Site) []string {
	out := []string{}
	for _, s := range sites {
		if len(m.Sys.Listeners(s.Port)) == 0 {
			out = append(out, s.Site)
		}
	}
	return out
}

// BootCheck is tinyguy-boot-check.service: the result of the restart this boot follows
// (see the package's comment). Returns what it did, in a line.
func BootCheck(m *Machine) string {
	w := m.W
	st := ReadState(w)
	if !truthy(st["attempt"]) {
		return "no restart to check"
	}
	a := dict(st["attempt"])
	if a["boot_id"] == any(m.BootID()) {
		if started, _ := num(a["started"]); m.Now()-started > oneHour { // the restart never happened
			delete(st, "attempt")
			rec := result(a, "not started", []string{"the machine didn't restart"})
			rec["finished"] = int64(m.Now())
			st["history"] = append(list(st["history"]), rec)
			save(m, st)
			return "the restart didn't happen; recorded"
		}
		return "the restart hasn't happened yet"
	}
	running := m.Release()
	entries := ParseGrubCfg(deref(m.GrubText()))
	notes := []string{}
	if ReadGrubenv(w.Grubenv)["next_entry"] != "" {
		// GRUB didn't clear the one-time entry: clear it, so the next start uses the saved one.
		m.act("grub-editenv", w.Grubenv, "unset", "next_entry")
		notes = append(notes, "GRUB hadn't cleared its one-time entry (cleared now)")
	}
	previous, kernel := str(a["previous"]), str(a["kernel"])
	if a["stage"] == "reverting" {
		reasons := append(strs(a["reasons"]), notes...)
		if running != previous {
			reasons = append(reasons, fmt.Sprintf("after going back, the machine runs %s, not %s", running, pystr.Str(a["previous"])))
		}
		return finish(m, st, a, "reverted", reasons)
	}
	if kernel != previous && running == previous {
		return finish(m, st, a, "reverted", append([]string{fmt.Sprintf("kernel %s didn't finish starting: the machine started again "+
			"with %s (the watchdog or the panic setting restarted it)", kernel, running)}, notes...))
	}
	sites := sitesOf(a["sites"])
	end := m.Now() + CheckFor
	missing := Health(m)
	for len(missing) > 0 && m.Now() < end {
		m.Sys.Sleep(CheckEvery)
		missing = Health(m)
	}
	if len(missing) == 0 {
		resultNotes := []string{}
		if running != previous { // kept first: waiting for the sites below doesn't hold it up
			rc, out := 1, "no menu entry for it"
			if mine := EntryFor(entries, running); mine != "" {
				rc, out = m.act("grub-set-default", mine)
			}
			if rc != 0 {
				resultNotes = append(resultNotes, fmt.Sprintf("everything came back, but GRUB's saved default couldn't be set to "+
					"%s (%s): the next start uses %s", running, pystr.Tail(out, 200), previous))
			}
		}
		// People's sites start after the machine's own services (their user managers,
		// Docker): they get the rest of the 10 minutes before one is reported as not
		// running again.
		down := SitesDown(m, sites)
		for len(down) > 0 && m.Now() < end {
			m.Sys.Sleep(CheckEvery)
			down = SitesDown(m, sites)
		}
		if len(down) > 0 { // reported (the result and the admins' email), not a reason to go back
			notes = append(notes, fmt.Sprintf("site(s) not running again after 10 minutes: %s (see each site's Logs)", strings.Join(down, ", ")))
		}
		return finish(m, st, a, "kept", append(resultNotes, notes...))
	}
	if running == previous { // the same kernel: nothing to go back to
		return finish(m, st, a, "failed", append(missing, notes...))
	}
	a["stage"] = "reverting"
	a["reasons"] = append(append([]string{}, missing...), notes...)
	st["attempt"] = a
	save(m, st)
	if prev := EntryFor(entries, previous); prev != "" { // (set before the restart already; never entry 0, the newest kernel)
		m.act("grub-set-default", prev)
	}
	recordAudit(m, "revert", fmt.Sprintf("kernel=%s back-to=%s reasons=%s", running, previous, strings.Join(missing, "; ")), str(a["actor"]))
	m.act("systemctl", "reboot")
	return fmt.Sprintf("going back to %s: %s", previous, strings.Join(missing, "; "))
}

func finish(m *Machine, st State, a map[string]any, res string, reasons []string) string {
	delete(st, "attempt")
	rec := result(a, res, reasons)
	rec["finished"] = int64(m.Now())
	rec["running"] = m.Release()
	st["history"] = append(list(st["history"]), rec)
	save(m, st)
	detail := fmt.Sprintf("%s kernel=%s running=%s", res, pystr.Str(a["kernel"]), m.Release())
	if len(reasons) > 0 {
		detail += " reasons=" + strings.Join(reasons, "; ")
	}
	recordAudit(m, "result", detail, str(a["actor"]))
	words := map[string]string{"kept": "kept kernel " + m.Release(), "reverted": "went back to kernel " + m.Release(),
		"failed": "restarted with kernel " + m.Release() + ", and something didn't come back"}[res]
	body := "After the restart, this machine " + words + ".\n"
	if len(reasons) > 0 {
		body += "Why:\n"
		for _, r := range reasons {
			body += "  - " + r + "\n"
		}
	}
	who := "?"
	if v, ok := a["actor"]; ok {
		who = pystr.Str(v)
	}
	if a["kind"] == "schedule" {
		who = "the schedule"
	}
	body += "Started by: " + who + ".\n"
	if note := TellAdmins(m, words, body); note != "" {
		m.Out(note)
	}
	out := res + ": " + words
	if len(reasons) > 0 {
		out += " (" + strings.Join(reasons, "; ") + ")"
	}
	return out
}

// ------------------------------------------------------------------ the schedule, Reboot now

// Scheduled is tinyguy-reboot.service: restart when [reboot] auto is on, tonight isn't
// canceled, and a newer kernel waits.
func Scheduled(m *Machine) string {
	r := LoadSettings(m.W)
	if !r.Auto {
		return "automatic restarts are off ([reboot] auto = false)"
	}
	st := ReadState(m.W)
	today := isoDate(m.Local())
	if st["skip"] == any(today) {
		st["skip"] = ""
		save(m, st)
		recordAudit(m, "skipped", "date="+today+" (canceled by an admin)", "schedule")
		return "tonight's restart was canceled (" + today + ")"
	}
	due, kernel := Needed(m)
	if !due {
		if kernel != "" {
			return "no restart needed (kernel " + kernel + " is installed, but Debian doesn't ask for a restart)"
		}
		return "no restart needed"
	}
	target := WaitingKernel(m.Release(), InstalledKernels(m.W))
	if target != "" {
		for _, h := range list(st["history"]) {
			if d := dict(h); d["kernel"] == any(target) && d["result"] == "reverted" {
				// it failed once: trying it every night would restart the machine twice a night for nothing
				return "kernel " + target + " didn't work here before (the machine went back): the schedule doesn't try it " +
					"again; an admin can with Reboot now, or a newer kernel is tried when it arrives"
			}
		}
	}
	res := Restart(m, "schedule", "schedule")
	if res.OK {
		if m.DryRun {
			return "dry run: would restart into " + res.Kernel
		}
		return "restarting into " + res.Kernel
	}
	return "not restarting into " + res.Kernel + ": " + strings.Join(res.Problems, "; ")
}

// RebootNowDue is Reboot now's countdown unit, when it ends: the restart, unless it was
// canceled.
func RebootNowDue(m *Machine) string {
	st := ReadState(m.W)
	if !truthy(st["pending"]) {
		return "no restart pending (canceled)"
	}
	p := dict(st["pending"])
	actor := ""
	if v, ok := p["actor"]; ok {
		actor = pystr.Str(v)
	}
	res := Restart(m, actor, "now")
	if !res.OK {
		st = ReadState(m.W)
		delete(st, "pending")
		save(m, st)
		return "not restarting: " + strings.Join(res.Problems, "; ")
	}
	return "restarting into " + res.Kernel
}

// NowInfo is Reboot now's answer: when, into which kernel, from which.
type NowInfo struct {
	At       int64  `json:"at"`
	Kernel   string `json:"kernel"`
	Previous string `json:"previous"`
}

// StartNow is Reboot now: the checks, then a countdown (a transient unit) after which the
// machine restarts; everyone's dashboard shows the time meanwhile. An *Error with the
// reasons when it can't.
func StartNow(m *Machine, actor string, delay int) (NowInfo, error) {
	running := m.Release()
	target := orStr(WaitingKernel(running, InstalledKernels(m.W)), running)
	st := ReadState(m.W)
	if why := Busy(m, st); why != "" {
		return NowInfo{}, &Error{why}
	}
	if problems := Checks(m, target, running, nil); len(problems) > 0 {
		recordAudit(m, "refused", fmt.Sprintf("kernel=%s reasons=%s", target, strings.Join(problems, "; ")), actor)
		return NowInfo{}, &Error{strings.Join(problems, "; ")}
	}
	at := int64(m.Now()) + int64(delay)
	st["pending"] = map[string]any{"at": at, "actor": actor, "kernel": target, "previous": running}
	if err := SaveState(m, st); err != nil {
		return NowInfo{}, err
	}
	rc, out := m.act("systemd-run", "--quiet", "--collect", "--unit="+NowUnit, fmt.Sprintf("--on-active=%d", delay),
		Binary(), "reboot", "now")
	if rc != 0 {
		delete(st, "pending")
		save(m, st)
		return NowInfo{}, &Error{"the countdown didn't start: " + pystr.Tail(out, 200)}
	}
	recordAudit(m, "now", fmt.Sprintf("kernel=%s previous=%s at=%d", target, running, at), actor)
	return NowInfo{at, target, running}, nil
}

// Cancel is Cancel: a counting-down Reboot now stops; otherwise the next scheduled run is
// skipped (undo: the next scheduled run happens again).
func Cancel(m *Machine, actor string, undo bool) string {
	st := ReadState(m.W)
	if undo {
		st["skip"] = ""
		save(m, st)
		recordAudit(m, "uncancel", "", actor)
		return "the next scheduled restart will happen"
	}
	if truthy(st["pending"]) {
		m.act("systemctl", "stop", NowUnit+".timer", NowUnit+".service")
		delete(st, "pending")
		save(m, st)
		recordAudit(m, "cancel", "reboot-now", actor)
		return "the restart was canceled"
	}
	r := LoadSettings(m.W)
	day := isoDate(NextRun(r, m.Local()))
	st["skip"] = day
	save(m, st)
	recordAudit(m, "cancel", "scheduled date="+day, actor)
	return "the scheduled restart on " + day + " won't happen"
}

func same(path, text string) bool {
	b, err := os.ReadFile(path)
	return err == nil && string(b) == text
}

// WriteTimer writes the timer file for r, and turns the timer on (auto) or off. Returns
// what changed.
func WriteTimer(m *Machine, r config.RebootConfig) ([]string, error) {
	done := []string{}
	path := filepath.Join(m.W.UnitDir, "tinyguy-reboot.timer")
	text := UnitText(r, "tinyguy-reboot.timer")
	isSame := same(path, text)
	if !isSame {
		if err := m.Write(path, text, 0o644); err != nil {
			return done, err
		}
		m.act("systemctl", "daemon-reload")
		done = append(done, fmt.Sprintf("wrote %s (%s)", path, OnCalendar(r)))
	}
	rc, _ := m.Ask("systemctl", "is-enabled", "-q", "tinyguy-reboot.timer")
	switch {
	case r.Auto && (rc != 0 || !isSame):
		m.act("systemctl", "enable", "-q", "tinyguy-reboot.timer")
		m.act("systemctl", "restart", "tinyguy-reboot.timer")
		done = append(done, "automatic restarts on")
	case !r.Auto && rc == 0:
		m.act("systemctl", "disable", "--now", "-q", "tinyguy-reboot.timer")
		done = append(done, "automatic restarts off")
	}
	return done, nil
}

// ------------------------------------------------------------------ what the pages show

// Notice is everyone's dashboard notice ({} when none): a Reboot now counting down, a
// restart in progress, or a scheduled restart within NoticeHours. Read by the dashboard
// (the machine account): the notice file, the config, /boot and /run only.
func Notice(w Where, r config.RebootConfig, release string, now float64) *pyjson.Ordered {
	pub := ReadNoticeFile(w)
	if p, ok := pub["pending"].(map[string]any); ok {
		if at, ok := num(p["at"]); ok && at > now-600 {
			return pyjson.NewOrdered("kind", "now", "at", int64(at), "kernel", truthyStr(p["kernel"]), "running", release)
		}
	}
	bootID := ""
	if b, err := os.ReadFile(w.BootID); err == nil {
		bootID = strings.TrimSpace(string(b))
	}
	if at, ok := num(pub["restarting"]); ok && now-at < 600 && pub["boot_id"] == any(bootID) {
		return pyjson.NewOrdered("kind", "restarting", "at", int64(at), "kernel", "", "running", release)
	}
	kernel := WaitingKernel(release, InstalledKernels(w))
	if !r.Auto || kernel == "" || !exists(w.RebootRequired) {
		return pyjson.NewOrdered()
	}
	at := NextRun(r, localTime(now))
	if pub["skip"] == any(isoDate(at)) || float64(at.Unix())-now > NoticeHours*3600 {
		return pyjson.NewOrdered()
	}
	return pyjson.NewOrdered("kind", "schedule", "at", at.Unix(), "kernel", kernel, "running", release)
}

// WatchdogFacts is the hardware watchdog's settings.
func WatchdogFacts(m *Machine) *pyjson.Ordered {
	rc, out := m.Sys.Ask([]string{"systemctl", "show", "-p", "RuntimeWatchdogUSec", "-p", "RebootWatchdogUSec"}, 10*time.Second)
	vals := map[string]string{}
	if rc == 0 {
		for _, line := range pystr.SplitLines(out, false) {
			if k, v, ok := strings.Cut(line, "="); ok {
				vals[k] = v
			}
		}
	}
	return pyjson.NewOrdered("device", exists(m.W.WatchdogDev), "runtime", vals["RuntimeWatchdogUSec"],
		"reboot", vals["RebootWatchdogUSec"], "ours", isFile(m.W.WatchdogDropin))
}

var panicArgRE = regexp.MustCompile(`(^|\s)panic=\d+`)

// Status is what Settings → Machine shows (the root helper's reboot_get). r nil reads the
// settings.
func Status(m *Machine, r *config.RebootConfig) *pyjson.Ordered {
	w := m.W
	if r == nil {
		s := LoadSettings(w)
		r = &s
	}
	running := m.Release()
	kernels := InstalledKernels(w)
	waiting := WaitingKernel(running, kernels)
	st := ReadState(w)
	text := m.GrubText()
	env := ReadGrubenv(w.Grubenv)
	entries := ParseGrubCfg(deref(text))
	saved := env["saved_entry"]
	savedKernel := ""
	for _, e := range entries {
		if saved != "" && (e.Path == saved || strings.HasSuffix(e.Path, ">"+saved) || e.Title == saved) {
			savedKernel = e.Kernel
			break
		}
	}
	panicNow := ""
	if b, err := os.ReadFile(w.PanicNow); err == nil {
		panicNow = pystr.Strip(string(b))
	}
	cmdline, _ := os.ReadFile(w.Cmdline)
	pkgs := []string{}
	if b, err := os.ReadFile(w.RebootPkgs); err == nil {
		pkgs = pystr.Split(string(b))
		if pkgs == nil {
			pkgs = []string{}
		}
	}
	if len(pkgs) > 20 {
		pkgs = pkgs[:20]
	}
	var attempt any
	if a := dict(st["attempt"]); truthy(st["attempt"]) {
		o := pyjson.NewOrdered()
		for _, k := range []string{"kernel", "previous", "actor", "kind", "started", "stage"} {
			o.Set(k, a[k])
		}
		attempt = o
	}
	hist := list(st["history"])
	rev := []any{}
	for i := len(hist) - 1; i >= 0 && len(rev) < 10; i-- {
		rev = append(rev, hist[i])
	}
	nxt := NextRun(*r, m.Local())
	var nextRun any
	if r.Auto {
		nextRun = nxt.Unix()
	}
	skip := ""
	if s, ok := st["skip"].(string); ok && s >= isoDate(m.Local()) {
		skip = s
	}
	required := exists(w.RebootRequired)
	return pyjson.NewOrdered(
		"running", running, "kernels", kernels, "waiting", waiting,
		"reboot_required", required, "reboot_pkgs", pkgs,
		"needed", required || waiting != "",
		"settings", pyjson.NewOrdered("auto", r.Auto, "day", r.Day, "time", r.Time), "on_calendar", OnCalendar(*r),
		"next_run", nextRun, "next_date", isoDate(nxt),
		"skip", skip,
		"timezone", m.Sys.Timezone(),
		"pending", st["pending"],
		"attempt", attempt,
		"history", rev,
		"watchdog", WatchdogFacts(m),
		"panic", pyjson.NewOrdered("sysctl", panicNow, "cmdline", panicArgRE.Match(cmdline), "ours", isFile(w.SysctlFile)),
		"grub", pyjson.NewOrdered("problems", GrubProblems(w, text), "saved_entry", saved, "saved_kernel", savedKernel,
			"secure_boot", m.Sys.SecureBoot()),
		"checks", Checks(m, orStr(waiting, running), running, entries),
		"updates", m.Sys.Upgradable(),
	)
}

// ------------------------------------------------------------------ setup (base.sh)

// GrubDropinText is /etc/default/grub.d/99-tinyguy.cfg.
var GrubDropinText = Mark + fmt.Sprintf(`# The saved entry is the one every boot uses (grub-set-default); a new kernel is tried for one
# boot (grub-reboot) and becomes the saved entry only once the check after the restart passes.
GRUB_DEFAULT=saved
GRUB_SAVEDEFAULT=false
# Restart %[1]d seconds after a kernel panic, also one before sysctl settings apply.
case " $GRUB_CMDLINE_LINUX_DEFAULT " in
  *" panic="*) ;;
  *) GRUB_CMDLINE_LINUX_DEFAULT="${GRUB_CMDLINE_LINUX_DEFAULT:+$GRUB_CMDLINE_LINUX_DEFAULT }panic=%[1]d" ;;
esac
`, PanicSeconds)

// SysctlText is /etc/sysctl.d/90-tinyguy-panic.conf.
var SysctlText = Mark + fmt.Sprintf("# Restart %[1]d seconds after a kernel panic.\nkernel.panic = %[1]d\n", PanicSeconds)

// WatchdogText is /etc/systemd/system.conf.d/50-tinyguy-watchdog.conf.
var WatchdogText = Mark + fmt.Sprintf(`# The hardware watchdog: a machine that hangs for %[1]s restarts by itself, and a
# restart that hangs is forced after %[2]s.
[Manager]
RuntimeWatchdogSec=%[1]s
RebootWatchdogSec=%[2]s
`, WatchdogRun, WatchdogBoot)

var panicLineRE = regexp.MustCompile(`(?m)^\s*linux\s.*\spanic=\d+`)

// Setup is the machine's side (the package's comment). Lines for base.sh: "ok ...",
// "would ...", "note ...", "NOT OK: ..." or what was done. check: report only.
func Setup(m *Machine, check bool) ([]string, error) {
	w := m.W
	out := []string{}
	m.DryRun = m.DryRun || check

	// GRUB: the saved default, one-time entries, panic= on the command line.
	text := m.GrubText()
	switch {
	case text == nil:
		out = append(out, fmt.Sprintf("note no GRUB on this machine (%s isn't there): restarts into a new kernel are refused", w.GrubCfg))
	case !m.Sys.Has("update-grub"):
		out = append(out, "NOT OK: update-grub isn't installed: restarts into a new kernel are refused")
	default:
		var old *string
		if isFile(w.GrubDropin) {
			b, err := os.ReadFile(w.GrubDropin)
			if err != nil {
				return out, err
			}
			s := string(b)
			old = &s
		}
		fresh := old == nil || *old != GrubDropinText
		stale := len(GrubProblems(w, text)) > 0 || !panicLineRE.MatchString(*text)
		if fresh || stale {
			if check {
				out = append(out, fmt.Sprintf("would write %s and run update-grub (saved default, panic=%d)", w.GrubDropin, PanicSeconds))
			} else {
				if err := m.Write(w.GrubDropin, GrubDropinText, 0o644); err != nil {
					return out, err
				}
				rc, msg := m.Act(300*time.Second, "update-grub")
				if rc != 0 {
					var err error
					if old == nil {
						err = m.Remove(w.GrubDropin)
					} else {
						err = m.Write(w.GrubDropin, *old, 0o644)
					}
					if err != nil {
						return out, err
					}
					m.Act(300*time.Second, "update-grub")
					out = append(out, fmt.Sprintf("NOT OK: update-grub failed, %s put back: %s", w.GrubDropin, pystr.Tail(msg, 300)))
				} else {
					out = append(out, fmt.Sprintf("GRUB: boots the saved entry; panic=%d on the kernel command line (%s, update-grub)",
						PanicSeconds, w.GrubDropin))
				}
				t := deref(m.GrubText())
				text = &t
			}
		} else {
			out = append(out, fmt.Sprintf("ok GRUB boots the saved entry, panic=%d (%s)", PanicSeconds, w.GrubDropin))
		}
		entries := ParseGrubCfg(*text)
		saved := ReadGrubenv(w.Grubenv)["saved_entry"]
		known := false
		for _, e := range entries {
			if saved != "" && (e.Path == saved || strings.HasSuffix(e.Path, ">"+saved) || e.Title == saved) {
				known = true
			}
		}
		mine := EntryFor(entries, m.Release())
		switch {
		case known:
			out = append(out, "ok GRUB's saved entry: "+saved)
		case mine == "":
			out = append(out, "NOT OK: GRUB's menu has no entry for the running kernel "+m.Release())
		case check:
			out = append(out, "would set GRUB's saved entry to the running kernel "+m.Release())
		default:
			if rc, msg := m.act("grub-set-default", mine); rc == 0 {
				out = append(out, "GRUB's saved entry: the running kernel "+m.Release())
			} else {
				out = append(out, "NOT OK: grub-set-default failed: "+pystr.Tail(msg, 200))
			}
		}
	}

	// The panic setting.
	switch {
	case same(w.SysctlFile, SysctlText):
		out = append(out, fmt.Sprintf("ok kernel.panic = %d (%s)", PanicSeconds, w.SysctlFile))
	case check:
		out = append(out, fmt.Sprintf("would write %s (kernel.panic = %d)", w.SysctlFile, PanicSeconds))
	default:
		if err := m.Write(w.SysctlFile, SysctlText, 0o644); err != nil {
			return out, err
		}
		if rc, msg := m.act("sysctl", "-q", "-p", w.SysctlFile); rc == 0 {
			out = append(out, fmt.Sprintf("kernel.panic = %d (%s)", PanicSeconds, w.SysctlFile))
		} else {
			out = append(out, fmt.Sprintf("note wrote %s; it applies at the next start (sysctl: %s)", w.SysctlFile, pystr.Tail(msg, 120)))
		}
	}

	// The hardware watchdog.
	if exists(w.WatchdogDev) {
		switch {
		case same(w.WatchdogDropin, WatchdogText):
			out = append(out, fmt.Sprintf("ok hardware watchdog: RuntimeWatchdogSec=%s (%s)", WatchdogRun, w.WatchdogDropin))
		case check:
			out = append(out, fmt.Sprintf("would write %s (RuntimeWatchdogSec=%s)", w.WatchdogDropin, WatchdogRun))
		default:
			if err := m.Write(w.WatchdogDropin, WatchdogText, 0o644); err != nil {
				return out, err
			}
			m.act("systemctl", "daemon-reexec")
			out = append(out, fmt.Sprintf("hardware watchdog: RuntimeWatchdogSec=%s, RebootWatchdogSec=%s (%s)",
				WatchdogRun, WatchdogBoot, w.WatchdogDropin))
		}
	} else {
		if isFile(w.WatchdogDropin) {
			if check {
				out = append(out, fmt.Sprintf("would remove %s (no %s)", w.WatchdogDropin, w.WatchdogDev))
			} else {
				if err := m.Remove(w.WatchdogDropin); err != nil {
					return out, err
				}
				m.act("systemctl", "daemon-reexec")
				out = append(out, fmt.Sprintf("removed %s (no %s)", w.WatchdogDropin, w.WatchdogDev))
			}
		}
		out = append(out, fmt.Sprintf("note no hardware watchdog (%s): a hung machine needs a person; "+
			"a panic restarts it, and a new kernel is checked after each restart", w.WatchdogDev))
	}

	// The units.
	r := LoadSettings(w)
	changed := false
	for _, u := range Units(r) {
		if u.Name == "tinyguy-reboot.timer" { // WriteTimer, below: it also turns it on or off
			continue
		}
		path := filepath.Join(w.UnitDir, u.Name)
		if same(path, u.Text) {
			continue
		}
		if check {
			out = append(out, "would install "+path)
			continue
		}
		if err := m.Write(path, u.Text, 0o644); err != nil {
			return out, err
		}
		changed = true
		out = append(out, "installed "+path)
	}
	if changed {
		m.act("systemctl", "daemon-reload")
	}
	if check {
		timer := filepath.Join(w.UnitDir, "tinyguy-reboot.timer")
		if !same(timer, UnitText(r, "tinyguy-reboot.timer")) {
			out = append(out, "would install "+timer)
		}
		return out, nil
	}
	if rc, _ := m.Ask("systemctl", "is-enabled", "-q", "tinyguy-boot-check.service"); rc != 0 {
		m.act("systemctl", "enable", "-q", "tinyguy-boot-check.service")
		out = append(out, "enabled tinyguy-boot-check.service (the check after a restart)")
	}
	done, err := WriteTimer(m, r)
	out = append(out, done...)
	if err != nil {
		return out, err
	}
	if len(done) == 0 {
		if r.Auto {
			out = append(out, "ok restart schedule: on, "+OnCalendar(r))
		} else {
			out = append(out, "ok restart schedule: off")
		}
	}
	return out, nil
}

// ------------------------------------------------------------------ values as the Python's dicts

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

func truthy(v any) bool {
	switch x := v.(type) {
	case []Site:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return pystr.Truthy(v)
}

func dict(v any) map[string]any {
	if d, ok := v.(map[string]any); ok {
		return d
	}
	return map[string]any{}
}

func list(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case []Site:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	}
	return []any{}
}

// str is a value as text: "" for None.
func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return pystr.Str(v)
}

// truthyStr is Python's str(x or "").
func truthyStr(v any) string {
	if !pystr.Truthy(v) {
		return ""
	}
	return pystr.Str(v)
}

func strs(v any) []string {
	out := []string{}
	for _, x := range list(v) {
		out = append(out, str(x))
	}
	return out
}

func sameStrings(v any, want []string) bool {
	if v == nil {
		return false
	}
	got := strs(v)
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func orEmpty(st State, k string) any {
	if v, ok := st[k]; ok {
		return v
	}
	return ""
}

func orDefault(v any, def any) any {
	if v == nil {
		return def
	}
	return v
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if x == y {
			return true
		}
	}
	return false
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func isoDate(t time.Time) string { return t.Format("2006-01-02") }
