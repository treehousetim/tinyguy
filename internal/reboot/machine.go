package reboot

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"golang.org/x/sys/unix"
)

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

var (
	// StatePath is reboot.json (root, 600): the attempt in progress, the results, a
	// canceled night, a pending Reboot now.
	StatePath = env("TINYGUY_REBOOT_STATE", "/var/lib/tinyguy/reboot.json")
	// NoticePath is reboot-notice.json (644): what the dashboard needs for everyone's notice.
	NoticePath = env("TINYGUY_REBOOT_NOTICE", "/var/lib/tinyguy/reboot-notice.json")
	// ServeDBPath is serve.json, read for the sites that are running.
	ServeDBPath = env("TINYGUY_SERVE_DB", "/var/lib/tinyguy/serve.json")
)

// Where is every file this package reads or writes. Tests use Under(<folder>).
type Where struct {
	Boot, GrubCfg, Grubenv, GrubDropin, SysctlFile, PanicNow, Cmdline, BootID string
	WatchdogDev, WatchdogDropin, UnitDir, RebootRequired, RebootPkgs, Efivars string
	Timezone, State, Notice, ServeDB, Config                                  string
}

// DefaultWhere is this machine's files.
func DefaultWhere() Where {
	return Where{
		Boot: "/boot", GrubCfg: "/boot/grub/grub.cfg", Grubenv: "/boot/grub/grubenv",
		GrubDropin: "/etc/default/grub.d/99-tinyguy.cfg", SysctlFile: "/etc/sysctl.d/90-tinyguy-panic.conf",
		PanicNow: "/proc/sys/kernel/panic", Cmdline: "/proc/cmdline", BootID: "/proc/sys/kernel/random/boot_id",
		WatchdogDev: "/dev/watchdog0", WatchdogDropin: "/etc/systemd/system.conf.d/50-tinyguy-watchdog.conf",
		UnitDir: "/etc/systemd/system", RebootRequired: "/run/reboot-required", RebootPkgs: "/run/reboot-required.pkgs",
		Efivars: "/sys/firmware/efi/efivars", Timezone: "/etc/timezone",
		State: StatePath, Notice: NoticePath, ServeDB: ServeDBPath, Config: config.MachineConfig,
	}
}

// Under is every default path inside root (tests).
func Under(root string) Where {
	w := DefaultWhere()
	v := reflect.ValueOf(&w).Elem()
	for i := range v.NumField() {
		f := v.Field(i)
		f.SetString(filepath.Join(root, strings.TrimLeft(f.String(), "/")))
	}
	return w
}

// SBIN is the PATH the machine's commands run with.
const SBIN = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// DashboardSocket is where the dashboard answers.
const DashboardSocket = "/run/tinyguy-dashboard/dashboard.sock"

// System is what Restart and BootCheck use of the machine: its commands, its clock and
// its facts. Real is this machine; tests use a fake one.
type System interface {
	// Ask runs a command that changes nothing: (exit status, its output).
	Ask(args []string, timeout time.Duration) (int, string)
	// Act runs a command that changes something (Machine.Act prints it instead in a dry run).
	Act(args []string, timeout time.Duration) (int, string)
	Has(program string) bool
	Now() float64
	Sleep(seconds float64)
	Release() string
	BootID() string
	SecureBoot() bool
	BootFree() int64
	// BootFS is (file system type, device) of the folder holding GRUB's environment file.
	BootFS() (string, string)
	// Upgradable is the packages with a newer version in Debian's lists.
	Upgradable() []Update
	Timezone() string
	// The health checks after a restart (each "" when it passes, else why not).
	TailscaleUp() string
	DashboardUp() string
	UnitActive(unit string) bool
	EdgeUp() string
	Listeners(port int) []int
}

// Machine is the machine restarts work on: its files (W), its System, and DryRun:
// commands that change something are printed (Out), not run (questions still run).
type Machine struct {
	W      Where
	DryRun bool
	Out    func(string)
	Sys    System
}

// NewMachine is this machine (w: its files). out nil discards.
func NewMachine(w Where, dryRun bool, out func(string)) *Machine {
	if out == nil {
		out = func(string) {}
	}
	return &Machine{W: w, DryRun: dryRun, Out: out, Sys: &Real{W: w}}
}

func (m *Machine) Ask(args ...string) (int, string) { return m.Sys.Ask(args, 30*time.Second) }

// Act runs a command that changes something (printed instead in a dry run).
func (m *Machine) Act(timeout time.Duration, args ...string) (int, string) {
	if m.DryRun {
		m.Out("would run: " + strings.Join(args, " "))
		return 0, ""
	}
	return m.Sys.Act(args, timeout)
}

func (m *Machine) act(args ...string) (int, string) { return m.Act(120*time.Second, args...) }

func (m *Machine) Now() float64 { return m.Sys.Now() }

// Local is the machine's local time now.
func (m *Machine) Local() time.Time { return localTime(m.Sys.Now()) }

func localTime(t float64) time.Time {
	sec := int64(t)
	return time.Unix(sec, int64((t-float64(sec))*1e9)).In(time.Local)
}

func (m *Machine) Release() string { return m.Sys.Release() }
func (m *Machine) BootID() string  { return m.Sys.BootID() }

// GrubText is grub.cfg's text (nil when there is none).
func (m *Machine) GrubText() *string {
	t, ok := readText(m.W.GrubCfg)
	if !ok {
		return nil
	}
	return &t
}

// Write replaces path in one step, root's.
func (m *Machine) Write(path, text string, mode os.FileMode) error {
	if m.DryRun {
		m.Out("would write " + path)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tinyguy-new")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, mode)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, mode)
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	return err
}

// Remove removes path (nothing when it isn't there).
func (m *Machine) Remove(path string) error {
	if m.DryRun {
		m.Out("would remove " + path)
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// ------------------------------------------------------------------ this machine

// Real is this machine's System.
type Real struct{ W Where }

func (r *Real) Ask(args []string, timeout time.Duration) (int, string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = append(os.Environ(), "PATH="+SBIN)
	if p, err := lookPath(args[0]); err == nil {
		cmd.Path, cmd.Err = p, nil
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return 127, "timed out after " + timeout.String()
	}
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return 127, err.Error()
		}
		return ee.ExitCode(), strings.TrimSpace(out.String())
	}
	return 0, strings.TrimSpace(out.String())
}

func (r *Real) Act(args []string, timeout time.Duration) (int, string) { return r.Ask(args, timeout) }

// lookPath finds a program on SBIN (the service's own PATH may be shorter).
func lookPath(program string) (string, error) {
	if strings.Contains(program, "/") {
		return program, nil
	}
	for _, d := range filepath.SplitList(SBIN) {
		p := filepath.Join(d, program)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}

func (r *Real) Has(program string) bool { _, err := lookPath(program); return err == nil }

func (r *Real) Now() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func (r *Real) Sleep(seconds float64) { time.Sleep(time.Duration(seconds * float64(time.Second))) }

func (r *Real) Release() string {
	var u unix.Utsname
	if err := unix.Uname(&u); err != nil {
		return ""
	}
	return unix.ByteSliceToString(u.Release[:])
}

func (r *Real) BootID() string {
	b, err := os.ReadFile(r.W.BootID)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func (r *Real) SecureBoot() bool {
	entries, err := os.ReadDir(r.W.Efivars)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "SecureBoot-") {
			b, err := os.ReadFile(filepath.Join(r.W.Efivars, e.Name()))
			return err == nil && len(b) > 0 && b[len(b)-1] == 1
		}
	}
	return false
}

func (r *Real) BootFree() int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(r.W.Boot, &st); err != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize)
}

func (r *Real) BootFS() (string, string) {
	rc, out := r.Ask([]string{"findmnt", "-n", "-o", "FSTYPE,SOURCE", "-T", filepath.Dir(r.W.Grubenv)}, 30*time.Second)
	if rc != 0 {
		return "", ""
	}
	f := strings.Fields(out)
	if len(f) < 2 {
		return "", ""
	}
	return f[0], f[1]
}

// Upgradable is apt list --upgradable (what the next apt upgrade or unattended-upgrades
// installs). Nothing when apt can't tell.
func (r *Real) Upgradable() []Update {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "apt", "list", "--upgradable")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		return []Update{}
	}
	return ParseUpgradable(string(out))
}

func (r *Real) Timezone() string {
	if b, err := os.ReadFile(r.W.Timezone); err == nil {
		return strings.TrimSpace(string(b))
	}
	if l, err := os.Readlink("/etc/localtime"); err == nil {
		if _, after, ok := strings.Cut(l, "zoneinfo/"); ok {
			return after
		}
		return l
	}
	name, _ := time.Now().Zone()
	return name
}

func (r *Real) TailscaleUp() string {
	rc, out := r.Ask([]string{"tailscale", "ip", "-4"}, 10*time.Second)
	if rc == 0 && strings.TrimSpace(out) != "" {
		return ""
	}
	return "Tailscale has no address"
}

func (r *Real) DashboardUp() string {
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", DashboardSocket)
		},
	}}
	resp, err := c.Get("http://dashboard/api/state")
	if err != nil {
		return "the dashboard doesn't answer on its socket"
	}
	resp.Body.Close()
	if resp.StatusCode < 500 {
		return ""
	}
	return "the dashboard answers " + strconv.Itoa(resp.StatusCode)
}

func (r *Real) UnitActive(unit string) bool {
	rc, _ := r.Ask([]string{"systemctl", "is-active", "-q", unit}, 10*time.Second)
	return rc == 0
}

func (r *Real) EdgeUp() string {
	rc, out := r.Ask([]string{"docker", "ps", "-q", "--filter", "label=com.docker.compose.project=edge",
		"--filter", "label=com.docker.compose.service=caddy", "--filter", "status=running"}, 30*time.Second)
	if rc == 0 && strings.TrimSpace(out) != "" {
		return ""
	}
	return "the edge web server (Caddy) isn't running"
}

func (r *Real) Listeners(port int) []int { return helper.PortListeners(port, nil) }
