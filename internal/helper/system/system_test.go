package system

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/aptjob"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/reboot"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/upgrade"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	upgrade.StatePath = filepath.Join(testenv.Root, "upgrade.json")
	aptjob.State = filepath.Join(testenv.Root, "apt-upgrade.json")
	reboot.TellAdmins = func(*reboot.Machine, string, string) string { return "mail isn't set up: no email sent" }
	// 16 GiB of memory; no drop-ins or cgroups of the machine's own
	MemInfo = filepath.Join(testenv.Root, "meminfo")
	os.WriteFile(MemInfo, []byte("MemTotal:       16777216 kB\nMemFree:         1000 kB\n"), 0o644)
	SystemdDir = filepath.Join(testenv.Root, "systemd")
	CgroupUserSlice = filepath.Join(testenv.Root, "user.slice")
	systemctl = func(args ...string) error { panic("systemctl in a test without its fake") }
	code := m.Run()
	done()
	os.Exit(code)
}

var (
	admin  = helper.Request{"actor": "alice@example.com", "role": "admin"}
	member = helper.Request{"actor": "pat@example.com", "role": "member"}
)

func req(base helper.Request, kv ...any) helper.Request {
	r := helper.Request{}
	for k, v := range base {
		r[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		r[kv[i].(string)] = kv[i+1]
	}
	return r
}

// setup is a helper whose config is a temporary file (dry run: commands aren't run; the
// config is written, as the Python's dns_files make it).
func setup(t *testing.T, conf string, rm *reboot.Machine) (*helper.Helper, string, *[]string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "config.toml")
	os.WriteFile(path, []byte(conf), 0o644)
	var lines []string
	t.Cleanup(audit.Capture(func(l string) { lines = append(lines, l) }))
	h := &helper.Helper{
		LoadConfig:   func() (*config.Config, error) { return config.LoadWith(config.LoadOptions{Path: path}) },
		RegistryPath: filepath.Join(root, "users.json"), DryRun: true,
		DNSConfig: path, DNSEnv: filepath.Join(root, "dns.env"), DNSLegacy: filepath.Join(root, "do.env"),
		DNSState: filepath.Join(root, "dns-apply.json"), MailEnv: filepath.Join(root, "mail.env"), DNSWrites: true,
		RebootMachine: rm,
	}
	return h, path, &lines
}

func isRefused(err error) bool { _, ok := refused.As(err); return ok }

func read(path string) string { b, _ := os.ReadFile(path); return string(b) }

// ------------------------------------------------------------------ test_system.py

const CONF = "# This machine\ndomain = \"example.com\"\nmail_domain = \"example.com\"\n\n" +
	"[upgrade]\n# which line to follow\nchannel = \"release\"\n\n" +
	"[dns]\nprovider = \"digitalocean\"\n"

func TestUpgradeSettingsAdminsOnly(t *testing.T) {
	h, path, _ := setup(t, CONF, nil)
	for _, who := range []helper.Request{member, {"actor": "", "role": "admin"}, {"actor": "x@example.com", "role": "invited"}} {
		if _, err := h.Handle(req(who, "op", "upgrade_settings", "channel", "main", "auto", true)); !isRefused(err) {
			t.Fatal(who, err)
		}
	}
	if read(path) != CONF || isFile(path+".bak") {
		t.Fatal("changed")
	}
}

func TestUpgradeSettingsValidation(t *testing.T) {
	h, path, lines := setup(t, CONF, nil)
	for _, c := range [][2]any{{"releases", false}, {"", false}, {nil, false}, {"main", "yes"}, {"main", jsonNum("1")},
		{"main", nil}, {[]any{"main"}, true}, {"release", "false"}} {
		if _, err := h.Handle(req(admin, "op", "upgrade_settings", "channel", c[0], "auto", c[1])); !isRefused(err) {
			t.Fatal(c, err)
		}
	}
	if read(path) != CONF || len(*lines) != 0 {
		t.Fatal(*lines)
	}
}

func TestUpgradeSettingsRewritesTheTableAndKeepsTheRest(t *testing.T) {
	h, path, lines := setup(t, CONF, nil)
	r, err := h.Handle(req(admin, "op", "upgrade_settings", "channel", "main", "auto", true))
	if err != nil || pyjson.String(r) != `{"ok": true, "channel": "main", "auto": true, "changed": true}` {
		t.Fatal(pyjson.String(r), err)
	}
	if got := read(path); got != strings.Replace(CONF, "channel = \"release\"\n", "channel = \"main\"\nauto = true\n", 1) {
		t.Fatalf("%q", got)
	}
	c, err := config.LoadWith(config.LoadOptions{Path: path})
	if err != nil || c.Domain != "example.com" || c.MailDomain != "example.com" || c.DNS.Provider != "digitalocean" {
		t.Fatal(c, err)
	}
	if s := upgrade.ReadSettings(path); s != (upgrade.Settings{Channel: "main", Auto: true}) {
		t.Fatal(s)
	}
	if read(path+".bak") != CONF {
		t.Fatal("bak")
	}
	if fi, _ := os.Stat(path + ".bak"); fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode())
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o644 {
		t.Fatal(fi.Mode())
	}
	if l := strings.Join(*lines, " "); !strings.Contains(l, "settings channel=main auto=true (was channel=release auto=false)") ||
		!strings.HasSuffix(l, "by=alice@example.com") {
		t.Fatal(l)
	}
	// Back again; the same values twice change nothing.
	h.Handle(req(admin, "op", "upgrade_settings", "channel", "release", "auto", false))
	if s := upgrade.ReadSettings(path); s != (upgrade.Settings{Channel: "release", Auto: false}) {
		t.Fatal(s)
	}
	before := read(path)
	r, _ = h.Handle(req(admin, "op", "upgrade_settings", "channel", "release", "auto", false))
	if v, _ := r.(*pyjson.Ordered).Get("changed"); v != false || read(path) != before {
		t.Fatal(pyjson.String(r))
	}
}

func TestUpgradeSettingsAddsTheTableWhenMissing(t *testing.T) {
	h, path, _ := setup(t, "domain = \"example.com\"\n", nil)
	if _, err := h.Handle(req(admin, "op", "upgrade_settings", "channel", "release", "auto", true)); err != nil {
		t.Fatal(err)
	}
	if got := read(path); got != "domain = \"example.com\"\n\n[upgrade]\nchannel = \"release\"\nauto = true\n" {
		t.Fatalf("%q", got)
	}
}

func TestUpgradeSettingsRefusesAFileThatSetsItAnotherWay(t *testing.T) {
	text := "domain = \"example.com\"\nupgrade = { channel = \"main\" }\n"
	h, path, _ := setup(t, text, nil)
	if _, err := h.Handle(req(admin, "op", "upgrade_settings", "channel", "release", "auto", false)); !isRefused(err) {
		t.Fatal(err)
	}
	if read(path) != text {
		t.Fatal("changed")
	}
}

func TestModes(t *testing.T) {
	for op, want := range map[string]helper.Mode{"upgrade_settings": helper.Changes, "upgrade_start": helper.Changes,
		"upgrade_check": helper.ReadOnly, "system_get": helper.ReadOnly, "reboot_get": helper.ReadOnly,
		"reboot_settings": helper.Changes, "reboot_now": helper.Changes, "reboot_cancel": helper.Changes} {
		if m, ok := helper.ModeOf(op); !ok || m != want {
			t.Fatal(op, m, ok)
		}
	}
}

func TestSystemGet(t *testing.T) {
	h, path, _ := setup(t, CONF, nil)
	if _, err := h.Handle(req(member, "op", "system_get")); !isRefused(err) {
		t.Fatal(err)
	}
	r, err := h.Handle(req(admin, "op", "system_get"))
	if err != nil {
		t.Fatal(err)
	}
	if pyjson.String(r) != pyjson.String(pyjson.NewOrdered("ok", true, "domain", "example.com", "dashboard", "tinyguy.example.com",
		"tailnet", "", "config", path, "remote_control", pyjson.NewOrdered("prefix", "", "default", "example"),
		"limits", pyjson.NewOrdered("memory_high", "", "memory_max", "", "memory_swap_max", "",
			"defaults", pyjson.NewOrdered("memory_high", "50%", "memory_max", "65%", "memory_swap_max", "25%"),
			"effective", pyjson.NewOrdered("memory_high", 8589934592, "memory_max", 11166285824, "memory_swap_max", 4294967296),
			"default_bytes", pyjson.NewOrdered("memory_high", 8589934592, "memory_max", 11166285824, "memory_swap_max", 4294967296),
			"ram_total", 17179869184, "people", []any{}))) {
		t.Fatal(pyjson.String(r))
	}
}

// test_rcnames_ops.py Prefix.test_system_get: Settings -> Machine reads the saved
// Remote Control prefix and the one used when none is saved.
func TestSystemGetRemoteControlPrefix(t *testing.T) {
	h, _, _ := setup(t, CONF+"\n[remote_control]\nprefix = \"lab\"\n", nil)
	r, err := h.Handle(req(admin, "op", "system_get"))
	if err != nil {
		t.Fatal(err)
	}
	rc, _ := r.(*pyjson.Ordered).Get("remote_control")
	if got := pyjson.String(rc); got != `{"prefix": "lab", "default": "example"}` {
		t.Fatal(got)
	}
}

func TestUpgradeStart(t *testing.T) {
	h, _, _ := setup(t, CONF, nil)
	if _, err := h.Handle(req(admin, "op", "upgrade_start", "to", "latest")); err == nil || err.Error() != "that isn't a release (vX.Y.Z)" {
		t.Fatal(err)
	}
	if r, err := h.Handle(req(admin, "op", "upgrade_start", "to", "v1.2.3")); err != nil || pyjson.String(r) != `{"ok": true}` {
		t.Fatal(err)
	}
	os.WriteFile(upgrade.StatePath, []byte(`{"running": true}`), 0o644)
	defer os.Remove(upgrade.StatePath)
	if _, err := h.Handle(req(admin, "op", "upgrade_start")); err == nil || err.Error() != "an upgrade is already running" {
		t.Fatal(err)
	}
	if r, err := h.Handle(req(admin, "op", "upgrade_check")); err != nil || pyjson.String(r) != `{"ok": true}` {
		t.Fatal(err)
	}
}

// ------------------------------------------------------------------ test_reboot.py HelperTests

const (
	OLD = "6.12.118+deb13-amd64"
	NEW = "6.12.121+deb13-amd64"
)

// fake is a machine whose commands are recorded and answer 0 (reboot's own tests have the
// full one).
type fake struct {
	ran    [][]string
	clock  float64
	kernel string
}

func (f *fake) Ask(a []string, _ time.Duration) (int, string) { f.ran = append(f.ran, a); return 0, "" }
func (f *fake) Act(a []string, _ time.Duration) (int, string) { f.ran = append(f.ran, a); return 0, "" }
func (f *fake) Has(string) bool                               { return true }
func (f *fake) Now() float64                                  { return f.clock }
func (f *fake) Sleep(s float64)                               { f.clock += s }
func (f *fake) Release() string                               { return f.kernel }
func (f *fake) BootID() string                                { return "boot-1" }
func (f *fake) SecureBoot() bool                              { return false }
func (f *fake) BootFree() int64                               { return 700 << 20 }
func (f *fake) BootFS() (string, string)                      { return "ext4", "/dev/nvme0n1p2" }
func (f *fake) Upgradable() []reboot.Update                   { return []reboot.Update{} }
func (f *fake) Timezone() string                              { return "Etc/UTC" }
func (f *fake) TailscaleUp() string                           { return "" }
func (f *fake) DashboardUp() string                           { return "" }
func (f *fake) UnitActive(string) bool                        { return true }
func (f *fake) EdgeUp() string                                { return "" }
func (f *fake) Listeners(int) []int                           { return nil }

func rebootMachine(t *testing.T) (*reboot.Machine, *fake) {
	b, err := os.ReadFile("../../../tests/data/grub-debian13.cfg")
	if err != nil {
		t.Fatal(err)
	}
	grub := strings.ReplaceAll(strings.ReplaceAll(string(b), `set default="0"`, `set default="${saved_entry}"`), " quiet\n", " quiet panic=10\n")
	w := reboot.Under(t.TempDir())
	os.MkdirAll(w.Boot, 0o755)
	for _, k := range []string{OLD, NEW} {
		os.WriteFile(filepath.Join(w.Boot, "vmlinuz-"+k), []byte(strings.Repeat("k", 100)), 0o644)
		os.WriteFile(filepath.Join(w.Boot, "initrd.img-"+k), []byte(strings.Repeat("i", 1000)), 0o644)
	}
	os.MkdirAll(filepath.Dir(w.GrubCfg), 0o755)
	os.WriteFile(w.GrubCfg, []byte(grub), 0o644)
	os.WriteFile(w.Grubenv, []byte("saved_entry=gnulinux-advanced-9b2e8f4a-1c3d-4e5f-8a6b-7c8d9e0f1a2b>gnulinux-"+OLD+
		"-advanced-9b2e8f4a-1c3d-4e5f-8a6b-7c8d9e0f1a2b\n"), 0o644)
	os.MkdirAll(filepath.Dir(w.RebootRequired), 0o755)
	os.WriteFile(w.RebootRequired, []byte("*** System restart required ***\n"), 0o644)
	f := &fake{clock: 1_765_000_000, kernel: OLD}
	return &reboot.Machine{W: w, Out: func(string) {}, Sys: f}, f
}

const rebootConf = "# This machine\ndomain = \"example.com\"\n\n[upgrade]\nchannel = \"release\"\n"

func TestRebootAdminsOnly(t *testing.T) {
	m, f := rebootMachine(t)
	h, path, _ := setup(t, rebootConf, m)
	for _, op := range []string{"reboot_get", "reboot_settings", "reboot_now", "reboot_cancel"} {
		for _, who := range []helper.Request{member, {"actor": "", "role": "admin"}} {
			if _, err := h.Handle(req(who, "op", op, "auto", true, "day", "any", "time", "04:00")); !isRefused(err) {
				t.Fatal(op, who, err)
			}
		}
	}
	if len(f.ran) != 0 || read(path) != rebootConf {
		t.Fatal(f.ran)
	}
}

func TestRebootGet(t *testing.T) {
	m, _ := rebootMachine(t)
	h, _, _ := setup(t, rebootConf, m)
	r, err := h.Handle(req(admin, "op", "reboot_get"))
	if err != nil {
		t.Fatal(err)
	}
	o := r.(*pyjson.Ordered)
	get := func(k string) any { v, _ := o.Get(k); return v }
	if get("ok") != true || get("running") != OLD || get("waiting") != NEW || get("needed") != true || len(get("checks").([]string)) != 0 {
		t.Fatal(pyjson.String(r))
	}
	if s := pyjson.String(get("settings")); s != `{"auto": true, "day": "any", "time": "04:00"}` {
		t.Fatal(s)
	}
	if k, _ := get("grub").(*pyjson.Ordered).Get("saved_kernel"); k != OLD {
		t.Fatal(k)
	}
	if s := pyjson.String(get("working")); s != `[]` {
		t.Fatal(s)
	}
}

func TestRebootSettings(t *testing.T) {
	m, _ := rebootMachine(t)
	h, path, lines := setup(t, rebootConf, m)
	r, err := h.Handle(req(admin, "op", "reboot_settings", "auto", false, "day", "sun", "time", "03:30"))
	if err != nil {
		t.Fatal(err)
	}
	if s := pyjson.String(r); s != `{"ok": true, "auto": false, "day": "sun", "time": "03:30", "on_calendar": "Sun *-*-* 03:30:00", "changed": true, "done": []}` {
		t.Fatal(s)
	}
	if !strings.HasPrefix(read(path), rebootConf) { // comments and other tables stay
		t.Fatal(read(path))
	}
	c, _ := config.LoadWith(config.LoadOptions{Path: path})
	if c.Reboot != (config.RebootConfig{Auto: false, Day: "sun", Time: "03:30"}) {
		t.Fatal(c.Reboot)
	}
	if read(path+".bak") != rebootConf {
		t.Fatal("bak")
	}
	if l := strings.Join(*lines, " "); !strings.Contains(l, "settings auto=false day=sun time=03:30 (was auto=true day=any time=04:00)") {
		t.Fatal(l)
	}
	for _, bad := range [][3]any{{"on", "any", "04:00"}, {true, "x", "04:00"}, {true, "any", "4"}} {
		if _, err := h.Handle(req(admin, "op", "reboot_settings", "auto", bad[0], "day", bad[1], "time", bad[2])); !isRefused(err) {
			t.Fatal(bad, err)
		}
	}
}

func TestRebootNowAndCancel(t *testing.T) {
	m, _ := rebootMachine(t)
	h, _, _ := setup(t, rebootConf, m)
	r, err := h.Handle(req(admin, "op", "reboot_now"))
	if err != nil {
		t.Fatal(err)
	}
	if k, _ := r.(*pyjson.Ordered).Get("kernel"); k != NEW {
		t.Fatal(pyjson.String(r))
	}
	r, err = h.Handle(req(admin, "op", "reboot_cancel"))
	if err != nil || pyjson.String(r) != `{"ok": true, "note": "the restart was canceled"}` {
		t.Fatal(pyjson.String(r), err)
	}
}

func TestRebootNowRefused(t *testing.T) {
	m, _ := rebootMachine(t)
	os.Remove(filepath.Join(m.W.Boot, "initrd.img-"+NEW))
	h, _, _ := setup(t, rebootConf, m)
	_, err := h.Handle(req(admin, "op", "reboot_now"))
	if !isRefused(err) || !strings.Contains(err.Error(), "not restarting:") || !strings.Contains(err.Error(), "initrd.img-"+NEW+" isn't there") {
		t.Fatal(err)
	}
}

func jsonNum(s string) json.Number { return json.Number(s) }
