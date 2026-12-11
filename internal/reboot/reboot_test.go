package reboot

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/upgrade"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	upgrade.StatePath = filepath.Join(testenv.Root, "upgrade.json")
	// The hermetic machine has no mail.env: no email is sent.
	TellAdmins = func(*Machine, string, string) string { return "mail isn't set up: no email sent" }
	code := m.Run()
	done()
	os.Exit(code)
}

var sample = func() string {
	b, err := os.ReadFile("../../tests/data/grub-debian13.cfg")
	if err != nil {
		panic(err)
	}
	return string(b)
}()

const (
	OLD  = "6.12.118+deb13-amd64"
	NEW  = "6.12.121+deb13-amd64"
	UUID = "9b2e8f4a-1c3d-4e5f-8a6b-7c8d9e0f1a2b"
	ADV  = "gnulinux-advanced-" + UUID
)

var (
	OldEntry = ADV + ">gnulinux-" + OLD + "-advanced-" + UUID
	NewEntry = ADV + ">gnulinux-" + NEW + "-advanced-" + UUID
)

// setUp is the sample as update-grub writes it once setup's GRUB_DEFAULT=saved and
// panic=10 apply.
func setUp(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, `set default="0"`, `set default="${saved_entry}"`), " quiet\n", " quiet panic=10\n")
}

// fake is a machine in a temporary folder: commands are recorded and answered from
// answers; the clock, the kernel, the boot and the health checks are set by the test.
type fake struct {
	w        Where
	ran      [][]string
	answers  map[string][2]any
	clock    float64
	kernel   string
	bootid   string
	sb       bool
	free     int64
	fs       [2]string
	programs map[string]bool
	down     map[string]bool // health checks that fail ("tailscale", "edge", ...)
	ports    map[int]bool    // ports with a listener
	ask      func(args []string) (int, string)
	sleep    func(s float64)
}

func (f *fake) answer(args []string) (int, string) {
	if a, ok := f.answers[args[0]]; ok {
		return a[0].(int), a[1].(string)
	}
	return 0, ""
}

func (f *fake) Ask(args []string, _ time.Duration) (int, string) {
	if f.ask != nil {
		return f.ask(args)
	}
	f.ran = append(f.ran, slices.Clone(args))
	return f.answer(args)
}

func (f *fake) Act(args []string, _ time.Duration) (int, string) {
	f.ran = append(f.ran, slices.Clone(args))
	if args[0] == "update-grub" {
		b, _ := os.ReadFile(f.w.GrubCfg)
		os.WriteFile(f.w.GrubCfg, []byte(setUp(string(b))), 0o644)
	}
	if args[0] == "grub-set-default" {
		os.WriteFile(f.w.Grubenv, []byte("saved_entry="+args[1]+"\n"), 0o644)
	}
	return f.answer(args)
}

func (f *fake) Has(p string) bool        { return f.programs[p] }
func (f *fake) Now() float64             { return f.clock }
func (f *fake) Release() string          { return f.kernel }
func (f *fake) BootID() string           { return f.bootid }
func (f *fake) SecureBoot() bool         { return f.sb }
func (f *fake) BootFree() int64          { return f.free }
func (f *fake) BootFS() (string, string) { return f.fs[0], f.fs[1] }
func (f *fake) Upgradable() []Update     { return []Update{} }
func (f *fake) Timezone() string         { return "Etc/UTC" }
func (f *fake) Sleep(s float64) {
	if f.sleep != nil {
		f.sleep(s)
		return
	}
	f.clock += s
}
func (f *fake) TailscaleUp() string {
	if f.down["tailscale"] {
		return "Tailscale has no address"
	}
	return ""
}
func (f *fake) DashboardUp() string {
	if f.down["dashboard"] {
		return "the dashboard doesn't answer on its socket"
	}
	return ""
}
func (f *fake) UnitActive(string) bool { return !f.down["helper"] }
func (f *fake) EdgeUp() string {
	if f.down["edge"] {
		return "the edge web server (Caddy) isn't running"
	}
	return ""
}
func (f *fake) Listeners(port int) []int {
	if f.ports[port] {
		return []int{1001}
	}
	return nil
}

func (f *fake) commands(name string) [][]string {
	out := [][]string{}
	for _, c := range f.ran {
		if c[0] == name {
			out = append(out, c)
		}
	}
	return out
}

func (f *fake) didRun(args ...string) bool {
	for _, c := range f.ran {
		if reflect.DeepEqual(c, args) {
			return true
		}
	}
	return false
}

type tm struct {
	*Machine
	f    *fake
	said []string
}

type opts struct {
	release string
	grub    *string
	root    string
}

func machine(t *testing.T, o opts) *tm {
	t.Helper()
	root := o.root
	if root == "" {
		root = t.TempDir()
	}
	w := Under(root)
	f := &fake{w: w, answers: map[string][2]any{}, clock: 1_765_000_000.0, kernel: OLD, bootid: "boot-1",
		free: 700 << 20, fs: [2]string{"ext4", "/dev/nvme0n1p2"},
		programs: map[string]bool{"grub-reboot": true, "grub-set-default": true, "grub-editenv": true, "update-grub": true},
		down:     map[string]bool{}, ports: map[int]bool{}}
	if o.release != "" {
		f.kernel = o.release
	}
	x := &tm{f: f}
	x.Machine = &Machine{W: w, Out: func(s string) { x.said = append(x.said, s) }, Sys: f}
	os.MkdirAll(w.Boot, 0o755)
	for _, k := range []string{OLD, NEW} {
		os.WriteFile(filepath.Join(w.Boot, "vmlinuz-"+k), []byte(strings.Repeat("k", 100)), 0o644)
		os.WriteFile(filepath.Join(w.Boot, "initrd.img-"+k), []byte(strings.Repeat("i", 1000)), 0o644)
	}
	os.MkdirAll(filepath.Dir(w.GrubCfg), 0o755)
	g := setUp(sample)
	if o.grub != nil {
		g = *o.grub
	}
	os.WriteFile(w.GrubCfg, []byte(g), 0o644)
	os.WriteFile(w.Grubenv, []byte("# GRUB Environment Block\nsaved_entry="+OldEntry+"\n"+strings.Repeat("#", 900)), 0o644)
	os.MkdirAll(filepath.Dir(w.RebootRequired), 0o755)
	os.WriteFile(w.RebootRequired, []byte("*** System restart required ***\n"), 0o644)
	return x
}

func ptr(s string) *string { return &s }

// logged captures the audit records for one test.
func logged(t *testing.T) *[]string {
	var lines []string
	restore := audit.Capture(func(line string) { lines = append(lines, line) })
	t.Cleanup(restore)
	return &lines
}

func joined(l *[]string) string { return strings.Join(*l, " | ") }

func local(y int, mo time.Month, d, h, mi int) time.Time {
	return time.Date(y, mo, d, h, mi, 0, 0, time.Local)
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// ------------------------------------------------------------------ GRUB's menu

func TestDebianSample(t *testing.T) {
	entries := ParseGrubCfg(sample)
	var paths, kernels []string
	var rec []bool
	for _, e := range entries {
		paths = append(paths, e.Path)
		kernels = append(kernels, e.Kernel)
		rec = append(rec, e.Recovery)
	}
	want := []string{"gnulinux-simple-" + UUID, NewEntry, ADV + ">gnulinux-" + NEW + "-recovery-" + UUID,
		OldEntry, ADV + ">gnulinux-" + OLD + "-recovery-" + UUID, "uefi-firmware"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatal(paths)
	}
	if !reflect.DeepEqual(kernels, []string{NEW, NEW, NEW, OLD, OLD, ""}) {
		t.Fatal(kernels)
	}
	if !reflect.DeepEqual(rec, []bool{false, false, true, false, true, false}) {
		t.Fatal(rec)
	}
	if entries[1].Title != "Debian GNU/Linux, with Linux "+NEW {
		t.Fatal(entries[1].Title)
	}
}

func TestEntryForTakesTheKernelsOwnEntry(t *testing.T) {
	entries := ParseGrubCfg(sample)
	if EntryFor(entries, NEW) != NewEntry { // not the "simple" one (always the newest)
		t.Fatal(EntryFor(entries, NEW))
	}
	if EntryFor(entries, OLD) != OldEntry { // not recovery mode
		t.Fatal(EntryFor(entries, OLD))
	}
	if EntryFor(entries, "6.1.0-9-amd64") != "" {
		t.Fatal("found one")
	}
}

func TestWithoutASubmenuAndWithBootInThePath(t *testing.T) {
	// GRUB_DISABLE_SUBMENU=y, and / and /boot on one file system (/boot/vmlinuz-...)
	text := "menuentry 'Debian GNU/Linux' --class debian $menuentry_id_option 'gnulinux-simple-X' {\n" +
		"\tlinux\t/boot/vmlinuz-" + NEW + " root=UUID=X ro quiet\n}\n" +
		"menuentry 'Debian GNU/Linux, with Linux " + NEW + "' $menuentry_id_option 'gnulinux-" + NEW + "-advanced-X' {\n" +
		"\tlinux\t/boot/vmlinuz-" + NEW + " root=UUID=X ro quiet\n}\n" +
		"menuentry 'Debian GNU/Linux, with Linux " + OLD + "' $menuentry_id_option 'gnulinux-" + OLD + "-advanced-X' {\n" +
		"\tif [ x$grub_platform = xxen ]; then insmod xzio; fi\n" +
		"\tlinux\t/boot/vmlinuz-" + OLD + " root=UUID=X ro quiet\n}\n"
	entries := ParseGrubCfg(text)
	if EntryFor(entries, NEW) != "gnulinux-"+NEW+"-advanced-X" || EntryFor(entries, OLD) != "gnulinux-"+OLD+"-advanced-X" {
		t.Fatal(entries)
	}
}

func TestGrubProblems(t *testing.T) {
	w := Under(t.TempDir())
	if p := GrubProblems(w, nil); !strings.Contains(p[0], "doesn't start with GRUB") {
		t.Fatal(p)
	}
	os.MkdirAll(filepath.Dir(w.Grubenv), 0o755)
	os.WriteFile(w.Grubenv, nil, 0o644)
	if p := GrubProblems(w, ptr(sample)); len(p) != 1 || !strings.Contains(p[0], "GRUB_DEFAULT=saved") { // GRUB_DEFAULT=0
		t.Fatal(p)
	}
	if p := GrubProblems(w, ptr(setUp(sample))); len(p) != 0 {
		t.Fatal(p)
	}
	saving := strings.Replace(setUp(sample), "\tload_video\n", "\tsavedefault\n\tload_video\n", 1)
	if p := GrubProblems(w, &saving); !strings.Contains(p[0], "GRUB_SAVEDEFAULT") {
		t.Fatal(p)
	}
}

func TestGrubenv(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "grubenv")
	os.WriteFile(f, []byte("# GRUB Environment Block\nsaved_entry="+OldEntry+"\nnext_entry=\n"+strings.Repeat("#", 1000)), 0o644)
	if got := ReadGrubenv(f); !reflect.DeepEqual(got, map[string]string{"saved_entry": OldEntry, "next_entry": ""}) {
		t.Fatal(got)
	}
	if got := ReadGrubenv(filepath.Join(d, "none")); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestVersionOrder(t *testing.T) {
	ks := []string{"6.12.99+deb13-amd64", "6.12.118+deb13-amd64", "6.1.0-18-amd64", "6.12.118+deb13-rt-amd64", "6.12.121+deb13-amd64"}
	slices.SortStableFunc(ks, compareVersions)
	want := []string{"6.1.0-18-amd64", "6.12.99+deb13-amd64", "6.12.118+deb13-amd64", "6.12.118+deb13-rt-amd64", "6.12.121+deb13-amd64"}
	if !reflect.DeepEqual(ks, want) {
		t.Fatal(ks)
	}
}

func TestWaiting(t *testing.T) {
	if WaitingKernel(OLD, []string{OLD, NEW}) != NEW || WaitingKernel(NEW, []string{OLD, NEW}) != "" || WaitingKernel(NEW, nil) != "" {
		t.Fatal()
	}
}

func TestInstalled(t *testing.T) {
	w := Under(t.TempDir())
	os.MkdirAll(w.Boot, 0o755)
	for _, n := range []string{"vmlinuz-" + NEW, "vmlinuz-" + OLD, "vmlinuz-;rm -rf", "initrd.img-x", "config-x"} {
		os.WriteFile(filepath.Join(w.Boot, n), nil, 0o644)
	}
	if got := InstalledKernels(w); !reflect.DeepEqual(got, []string{OLD, NEW}) {
		t.Fatal(got)
	}
}

// ------------------------------------------------------------------ [reboot] and the schedule

func TestOnCalendar(t *testing.T) {
	if OnCalendar(config.DefaultReboot()) != "*-*-* 04:00:00" {
		t.Fatal(OnCalendar(config.DefaultReboot()))
	}
	if got := OnCalendar(config.RebootConfig{Auto: true, Day: "sat", Time: "23:05"}); got != "Sat *-*-* 23:05:00" {
		t.Fatal(got)
	}
}

func TestNextRun(t *testing.T) {
	monNoon := local(2026, 12, 7, 12, 0) // a Monday
	cases := []struct {
		r    config.RebootConfig
		want time.Time
	}{
		{config.DefaultReboot(), local(2026, 12, 8, 4, 0)},
		{config.RebootConfig{Auto: true, Day: "any", Time: "13:00"}, local(2026, 12, 7, 13, 0)},
		{config.RebootConfig{Auto: true, Day: "mon", Time: "04:00"}, local(2026, 12, 14, 4, 0)},
		{config.RebootConfig{Auto: true, Day: "sun", Time: "04:00"}, local(2026, 12, 13, 4, 0)},
	}
	for _, c := range cases {
		if got := NextRun(c.r, monNoon); !got.Equal(c.want) {
			t.Fatal(c.r, got)
		}
	}
}

func TestUnits(t *testing.T) {
	r := config.RebootConfig{Auto: true, Day: "tue", Time: "03:00"}
	timer := UnitText(r, "tinyguy-reboot.timer")
	if !strings.Contains(timer, "OnCalendar=Tue *-*-* 03:00:00\n") || !strings.Contains(timer, "Persistent=false\n") { // a missed time isn't made up at boot
		t.Fatal(timer)
	}
	if s := UnitText(r, "tinyguy-reboot.service"); !strings.Contains(s, "/bin/tinyguy reboot scheduled\n") {
		t.Fatal(s)
	}
	bc := UnitText(r, "tinyguy-boot-check.service")
	for _, want := range []string{"After=network-online.target tailscaled.service", "Type=simple\n", "WantedBy=multi-user.target\n",
		"ExecStart=" + filepath.Join(config.RepoRoot, "bin", "tinyguy") + " reboot boot-check\n"} {
		if !strings.Contains(bc, want) {
			t.Fatal(want, bc)
		}
	}
}

// ------------------------------------------------------------------ the checks before a restart

func TestChecksAllPass(t *testing.T) {
	m := machine(t, opts{})
	if p := Checks(m.Machine, NEW, OLD, nil); len(p) != 0 {
		t.Fatal(p)
	}
}

func TestChecksGrubNotSetUp(t *testing.T) {
	m := machine(t, opts{grub: &sample})
	if p := strings.Join(Checks(m.Machine, NEW, OLD, nil), " "); !strings.Contains(p, "GRUB_DEFAULT=saved") {
		t.Fatal(p)
	}
}

func TestChecksNoGrub(t *testing.T) {
	m := machine(t, opts{})
	os.Remove(m.W.GrubCfg)
	if p := Checks(m.Machine, NEW, OLD, nil); !strings.Contains(p[0], "doesn't start with GRUB") {
		t.Fatal(p)
	}
}

func TestChecksMissingFilesEntryAndSpace(t *testing.T) {
	m := machine(t, opts{})
	os.Remove(filepath.Join(m.W.Boot, "initrd.img-"+NEW))
	os.Truncate(filepath.Join(m.W.Boot, "initrd.img-"+OLD), 60<<20) // a real initramfs's size (sparse)
	m.f.free = 10 << 20
	g := strings.ReplaceAll(strings.ReplaceAll(setUp(sample), "gnulinux-"+NEW+"-advanced", "gnulinux-other-advanced"), "vmlinuz-"+NEW, "vmlinuz-other")
	os.WriteFile(m.W.GrubCfg, []byte(g), 0o644)
	got := strings.Join(Checks(m.Machine, NEW, OLD, nil), " | ")
	for _, want := range []string{"initrd.img-" + NEW + " isn't there", "/boot has 10 MB free; another initramfs needs about 72 MB",
		"no entry for kernel " + NEW} {
		if !strings.Contains(got, want) {
			t.Fatal(want, got)
		}
	}
}

func TestChecksGrubCantWriteItsEnvironment(t *testing.T) {
	for _, fs := range [][2]string{{"ext4", "/dev/mapper/vg-boot"}, {"btrfs", "/dev/sda2"}, {"ext4", "/dev/md0"}} {
		m := machine(t, opts{})
		m.f.fs = fs
		if p := strings.Join(Checks(m.Machine, NEW, OLD, nil), " "); !strings.Contains(p, "can't write its environment file") {
			t.Fatal(fs, p)
		}
	}
}

func TestSecureBootWithSbverify(t *testing.T) {
	m := machine(t, opts{})
	m.f.sb = true
	m.f.programs["sbverify"] = true
	m.f.answers["sbverify"] = [2]any{0, "image signature issuers:\n - /CN=Debian Secure Boot CA\nsignature 1\n"}
	if p := Checks(m.Machine, NEW, OLD, nil); len(p) != 0 {
		t.Fatal(p)
	}
	m.f.answers["sbverify"] = [2]any{1, "No signature table present"}
	if p := strings.Join(Checks(m.Machine, NEW, OLD, nil), " "); !strings.Contains(p, "isn't signed") {
		t.Fatal(p)
	}
}

func TestSecureBootByPackage(t *testing.T) {
	m := machine(t, opts{})
	m.f.sb = true
	answers := map[[2]string][2]any{
		{"dpkg-query", "-S"}: {0, "linux-image-" + NEW + ": /boot/vmlinuz-" + NEW},
		{"dpkg-query", "-W"}: {0, "linux-signed-amd64"},
	}
	m.f.ask = func(args []string) (int, string) {
		if a, ok := answers[[2]string{args[0], args[1]}]; ok {
			return a[0].(int), a[1].(string)
		}
		return 1, ""
	}
	if p := Checks(m.Machine, NEW, OLD, nil); len(p) != 0 {
		t.Fatal(p)
	}
	answers[[2]string{"dpkg-query", "-W"}] = [2]any{0, "linux"}
	if p := strings.Join(Checks(m.Machine, NEW, OLD, nil), " "); !strings.Contains(p, "isn't one of Debian's signed kernel packages") {
		t.Fatal(p)
	}
	answers[[2]string{"dpkg-query", "-S"}] = [2]any{1, "no path found"}
	if p := strings.Join(Checks(m.Machine, NEW, OLD, nil), " "); !strings.Contains(p, "isn't from a package") {
		t.Fatal(p)
	}
}

func TestChecksAnUpgradeRunning(t *testing.T) {
	m := machine(t, opts{})
	os.WriteFile(upgrade.StatePath, []byte(`{"running": true}`), 0o644)
	defer os.Remove(upgrade.StatePath)
	if p := Checks(m.Machine, NEW, OLD, nil); !slices.Contains(p, "an upgrade of Tiny Guy is running") {
		t.Fatal(p)
	}
}

// ------------------------------------------------------------------ the restart

func writeServeDB(m *tm, js string) {
	os.MkdirAll(filepath.Dir(m.W.ServeDB), 0o755)
	os.WriteFile(m.W.ServeDB, []byte(js), 0o644)
}

func TestRestartIntoTheNewKernel(t *testing.T) {
	log := logged(t)
	m := machine(t, opts{})
	writeServeDB(m, `{"sites": {"web-bob": {"port": 7000, "unix": "bob"}, "api-bob": {"port": 7010, "unix": "bob"}}}`)
	m.f.ports[7000] = true
	res := Restart(m.Machine, "alice@example.com", "now")
	if !res.OK || res.Kernel != NEW || len(res.Problems) != 0 {
		t.Fatal(res)
	}
	if got := m.f.commands("grub-set-default"); !reflect.DeepEqual(got, [][]string{{"grub-set-default", OldEntry}}) { // every boot: this one
		t.Fatal(got)
	}
	if got := m.f.commands("grub-reboot"); !reflect.DeepEqual(got, [][]string{{"grub-reboot", NewEntry}}) { // the next boot only
		t.Fatal(got)
	}
	if last := m.f.ran[len(m.f.ran)-1]; !reflect.DeepEqual(last, []string{"systemctl", "reboot"}) {
		t.Fatal(last)
	}
	a := dict(ReadState(m.W)["attempt"])
	if a["kernel"] != NEW || a["previous"] != OLD || a["stage"] != "trying" || a["boot_id"] != "boot-1" || a["actor"] != "alice@example.com" {
		t.Fatal(a)
	}
	if got := pyjson.String(a["sites"]); got != `[{"port": 7000, "site": "web-bob"}]` { // only the running one
		t.Fatal(got)
	}
	if l := joined(log); !strings.Contains(l, "reboot start") || !strings.Contains(l, "kernel="+NEW) {
		t.Fatal(l)
	}
	if fi, _ := os.Stat(m.W.State); fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode())
	}
	pub, _ := os.ReadFile(m.W.Notice)
	if strings.Contains(string(pub), "alice") || !strings.Contains(string(pub), "restarting") { // no names in the public file
		t.Fatal(string(pub))
	}
}

func TestSameKernelRestart(t *testing.T) {
	m := machine(t, opts{release: NEW})
	if !Restart(m.Machine, "alice@example.com", "now").OK {
		t.Fatal()
	}
	if len(m.f.commands("grub-reboot")) != 0 || !reflect.DeepEqual(m.f.commands("grub-set-default"), [][]string{{"grub-set-default", NewEntry}}) {
		t.Fatal(m.f.ran)
	}
}

func TestRefusedChangesNothingButTheRecord(t *testing.T) {
	log := logged(t)
	m := machine(t, opts{})
	for _, n := range []string{"vmlinuz-" + NEW, "initrd.img-" + NEW, "vmlinuz-" + OLD} {
		os.Remove(filepath.Join(m.W.Boot, n))
	}
	if Restart(m.Machine, "schedule", "schedule").OK {
		t.Fatal()
	}
	if len(m.f.ran) != 0 {
		t.Fatal(m.f.ran)
	}
	h := list(ReadState(m.W)["history"])
	if dict(h[len(h)-1])["result"] != "not started" || !strings.Contains(joined(log), "refused") {
		t.Fatal(h, *log)
	}
}

func TestOneAtATime(t *testing.T) {
	m := machine(t, opts{})
	if !Restart(m.Machine, "alice@example.com", "now").OK {
		t.Fatal()
	}
	m.f.ran = nil
	res := Restart(m.Machine, "bob@example.com", "now")
	if !reflect.DeepEqual(res.Problems, []string{"a restart is already in progress"}) || len(m.f.ran) != 0 {
		t.Fatal(res, m.f.ran)
	}
	if dict(ReadState(m.W)["attempt"])["actor"] != "alice@example.com" { // still there
		t.Fatal()
	}
}

func TestAStaleAttemptDoesntBlock(t *testing.T) {
	m := machine(t, opts{})
	Restart(m.Machine, "alice@example.com", "now")
	m.f.bootid, m.f.clock = "boot-2", m.f.clock+7200
	if !Restart(m.Machine, "alice@example.com", "now").OK {
		t.Fatal()
	}
	h := list(ReadState(m.W)["history"])
	if dict(h[len(h)-1])["result"] != "unknown" {
		t.Fatal(h)
	}
}

func TestGrubFailureUndoesTheAttempt(t *testing.T) {
	m := machine(t, opts{})
	m.f.answers["grub-reboot"] = [2]any{1, "error: environment block too small"}
	if Restart(m.Machine, "alice@example.com", "now").OK {
		t.Fatal()
	}
	if m.f.didRun("systemctl", "reboot") {
		t.Fatal(m.f.ran)
	}
	if _, ok := ReadState(m.W)["attempt"]; ok {
		t.Fatal("attempt left")
	}
}

func TestRestartDryRun(t *testing.T) {
	m := machine(t, opts{})
	m.DryRun = true
	if !Restart(m.Machine, "schedule", "schedule").OK {
		t.Fatal()
	}
	if len(m.f.ran) != 0 || !slices.Contains(m.said, "would run: grub-reboot "+NewEntry) || !slices.Contains(m.said, "would run: systemctl reboot") {
		t.Fatal(m.f.ran, m.said)
	}
	if exists(m.W.State) {
		t.Fatal("state written")
	}
}

// ------------------------------------------------------------------ after the restart

func restarted(t *testing.T, o opts) *tm {
	t.Helper()
	m := machine(t, o)
	writeServeDB(m, `{"sites": {"web-bob": {"port": 7000}}}`)
	m.f.ports[7000] = true
	if !Restart(m.Machine, "alice@example.com", "now").OK {
		t.Fatal("restart")
	}
	m.f.ran = nil
	m.f.bootid = "boot-2"
	m.f.kernel = NEW
	m.f.clock += 120
	return m
}

func lastHistory(m *tm) map[string]any {
	h := list(ReadState(m.W)["history"])
	return dict(h[len(h)-1])
}

func TestNothingToCheck(t *testing.T) {
	if got := BootCheck(machine(t, opts{}).Machine); got != "no restart to check" {
		t.Fatal(got)
	}
}

func TestKept(t *testing.T) {
	log := logged(t)
	m := restarted(t, opts{})
	if got := BootCheck(m.Machine); !strings.HasPrefix(got, "kept") {
		t.Fatal(got)
	}
	if !reflect.DeepEqual(m.f.commands("grub-set-default"), [][]string{{"grub-set-default", NewEntry}}) || m.f.didRun("systemctl", "reboot") {
		t.Fatal(m.f.ran)
	}
	st := ReadState(m.W)
	if _, ok := st["attempt"]; ok {
		t.Fatal("attempt left")
	}
	if h := lastHistory(m); h["result"] != "kept" || h["kernel"] != NEW {
		t.Fatal(h)
	}
	if !strings.Contains(joined(log), "result kept") {
		t.Fatal(*log)
	}
}

func TestWaitsForThingsToComeBack(t *testing.T) {
	m := restarted(t, opts{})
	m.f.down["edge"] = true
	var sleeps []float64
	m.f.sleep = func(s float64) {
		sleeps = append(sleeps, s)
		m.f.clock += s
		if len(sleeps) == 3 {
			m.f.down = map[string]bool{}
		}
	}
	if got := BootCheck(m.Machine); !strings.HasPrefix(got, "kept") || len(sleeps) != 3 {
		t.Fatal(got, sleeps)
	}
}

// A site can fail for its own reasons: the kernel is kept, and the site is named.
func TestASiteThatDidntComeBackIsReportedNotReverted(t *testing.T) {
	m := restarted(t, opts{})
	m.f.ports = map[int]bool{} // the site didn't come back
	if got := BootCheck(m.Machine); !strings.HasPrefix(got, "kept") || m.f.didRun("systemctl", "reboot") {
		t.Fatal(got)
	}
	h := lastHistory(m)
	if h["result"] != "kept" || !strings.Contains(strings.Join(strs(h["reasons"]), "|"), "site(s) not running again after 10 minutes: web-bob") {
		t.Fatal(h)
	}
}

// Sites start after the machine's own services: one that is up within the 10 minutes is fine.
func TestASlowSiteIsntReported(t *testing.T) {
	m := restarted(t, opts{})
	m.f.ports = map[int]bool{}
	m.f.sleep = func(s float64) {
		m.f.clock += s
		m.f.ports = map[int]bool{7000: true} // up by the next look
	}
	if got := BootCheck(m.Machine); !strings.HasPrefix(got, "kept") {
		t.Fatal(got)
	}
	if h := lastHistory(m); h["result"] != "kept" || len(strs(h["reasons"])) != 0 {
		t.Fatal(h)
	}
}

func TestRevertsOnce(t *testing.T) {
	m := restarted(t, opts{})
	m.f.down["helper"] = true // the account helper didn't come back
	if got := BootCheck(m.Machine); !strings.Contains(got, "going back to "+OLD) {
		t.Fatal(got)
	}
	if !reflect.DeepEqual(m.f.commands("grub-set-default"), [][]string{{"grub-set-default", OldEntry}}) {
		t.Fatal(m.f.ran)
	}
	if last := m.f.ran[len(m.f.ran)-1]; !reflect.DeepEqual(last, []string{"systemctl", "reboot"}) {
		t.Fatal(last)
	}
	a := dict(ReadState(m.W)["attempt"])
	if a["stage"] != "reverting" || !slices.Contains(strs(a["reasons"]), "the account helper (tinyguy-provision) isn't running") {
		t.Fatal(a)
	}
	if m.f.clock-1_765_000_120 > CheckFor+CheckEvery {
		t.Fatal(m.f.clock)
	}
	// The next boot (the previous kernel): recorded, and no further restart.
	m.f.ran = nil
	m.f.bootid, m.f.kernel = "boot-3", OLD
	if got := BootCheck(m.Machine); !strings.HasPrefix(got, "reverted") || m.f.didRun("systemctl", "reboot") {
		t.Fatal(got)
	}
	h := lastHistory(m)
	if h["result"] != "reverted" || h["kernel"] != NEW || h["running"] != OLD ||
		!slices.Contains(strs(h["reasons"]), "the account helper (tinyguy-provision) isn't running") {
		t.Fatal(h)
	}
	m.f.down = map[string]bool{}
	// and a later boot has nothing to do
	m.f.bootid = "boot-4"
	if got := BootCheck(m.Machine); got != "no restart to check" {
		t.Fatal(got)
	}
}

func TestTheNewKernelNeverCameUp(t *testing.T) {
	m := restarted(t, opts{})
	m.f.kernel = OLD // GRUB's saved entry started after a panic or hang
	if got := BootCheck(m.Machine); !strings.HasPrefix(got, "reverted") {
		t.Fatal(got)
	}
	if r := strs(lastHistory(m)["reasons"]); !strings.Contains(r[0], "didn't finish starting") {
		t.Fatal(r)
	}
	if len(m.f.commands("grub-set-default")) != 0 || m.f.didRun("systemctl", "reboot") {
		t.Fatal(m.f.ran)
	}
}

func TestSameKernelFailureDoesntRestart(t *testing.T) {
	m := machine(t, opts{release: NEW})
	Restart(m.Machine, "alice@example.com", "now")
	m.f.ran = nil
	m.f.bootid = "boot-2"
	m.f.down["tailscale"] = true
	if got := BootCheck(m.Machine); !strings.HasPrefix(got, "failed") || m.f.didRun("systemctl", "reboot") {
		t.Fatal(got)
	}
}

func TestBeforeTheRestart(t *testing.T) {
	m := machine(t, opts{})
	Restart(m.Machine, "alice@example.com", "now")
	if got := BootCheck(m.Machine); got != "the restart hasn't happened yet" {
		t.Fatal(got)
	}
	m.f.clock += 4000
	if got := BootCheck(m.Machine); got != "the restart didn't happen; recorded" {
		t.Fatal(got)
	}
	if lastHistory(m)["result"] != "not started" {
		t.Fatal()
	}
}

func TestAOneTimeEntryLeftBehindIsCleared(t *testing.T) {
	m := restarted(t, opts{})
	os.WriteFile(m.W.Grubenv, []byte("saved_entry="+OldEntry+"\nnext_entry="+NewEntry+"\n"), 0o644)
	BootCheck(m.Machine)
	if !m.f.didRun("grub-editenv", m.W.Grubenv, "unset", "next_entry") {
		t.Fatal(m.f.ran)
	}
}

func TestBootCheckDryRunChangesNothing(t *testing.T) {
	m := restarted(t, opts{})
	before, _ := os.ReadFile(m.W.State)
	m.DryRun = true
	BootCheck(m.Machine)
	if after, _ := os.ReadFile(m.W.State); string(after) != string(before) {
		t.Fatal("changed")
	}
	if !slices.Contains(m.said, "would run: grub-set-default "+NewEntry) {
		t.Fatal(m.said)
	}
}

// ------------------------------------------------------------------ the schedule, Reboot now, cancel

func TestScheduleOff(t *testing.T) {
	m := machine(t, opts{})
	os.MkdirAll(filepath.Dir(m.W.Config), 0o755)
	os.WriteFile(m.W.Config, []byte("domain = \"example.com\"\n\n[reboot]\nauto = false\n"), 0o644)
	if got := Scheduled(m.Machine); !strings.Contains(got, "off") || len(m.f.ran) != 0 {
		t.Fatal(got, m.f.ran)
	}
}

func TestScheduleNotNeeded(t *testing.T) {
	m := machine(t, opts{release: NEW})
	if got := Scheduled(m.Machine); got != "no restart needed" {
		t.Fatal(got)
	}
	m = machine(t, opts{})
	os.Remove(m.W.RebootRequired)
	if got := Scheduled(m.Machine); !strings.Contains(got, "Debian doesn't ask for a restart") || len(m.f.ran) != 0 {
		t.Fatal(got)
	}
}

func TestScheduleDue(t *testing.T) {
	m := machine(t, opts{})
	if got := Scheduled(m.Machine); got != "restarting into "+NEW {
		t.Fatal(got)
	}
	if dict(ReadState(m.W)["attempt"])["actor"] != "schedule" {
		t.Fatal()
	}
}

// A kernel the machine went back from is not tried every night (twice-a-night restarts
// for nothing); Reboot now still tries it.
func TestAKernelThatWentBackIsntTriedAgain(t *testing.T) {
	m := machine(t, opts{})
	st := ReadState(m.W)
	st["history"] = []any{map[string]any{"kernel": NEW, "previous": OLD, "result": "reverted", "reasons": []any{"x"}}}
	if err := SaveState(m.Machine, st); err != nil {
		t.Fatal(err)
	}
	if got := Scheduled(m.Machine); !strings.Contains(got, "the schedule doesn't try it again") || len(m.f.ran) != 0 {
		t.Fatal(got)
	}
	if !Restart(m.Machine, "alice@example.com", "now").OK {
		t.Fatal()
	}
}

func TestScheduleDryRun(t *testing.T) {
	m := machine(t, opts{})
	m.DryRun = true
	if got := Scheduled(m.Machine); got != "dry run: would restart into "+NEW || exists(m.W.State) {
		t.Fatal(got)
	}
}

func TestARefusalIsMailedOnce(t *testing.T) {
	m := machine(t, opts{})
	os.Remove(filepath.Join(m.W.Boot, "initrd.img-"+NEW))
	var subjects []string
	old := TellAdmins
	TellAdmins = func(_ *Machine, subject, _ string) string { subjects = append(subjects, subject); return "" }
	defer func() { TellAdmins = old }()
	if got := Scheduled(m.Machine); !strings.Contains(got, "not restarting") {
		t.Fatal(got)
	}
	Scheduled(m.Machine)
	if len(subjects) != 1 || !strings.Contains(subjects[0], "not restarting into kernel "+NEW) || len(m.f.ran) != 0 {
		t.Fatal(subjects, m.f.ran)
	}
}

func TestCanceledTonight(t *testing.T) {
	m := machine(t, opts{})
	m.f.clock = float64(local(2026, 12, 7, 12, 0).Unix())
	if got := Cancel(m.Machine, "alice@example.com", false); got != "the scheduled restart on 2026-12-08 won't happen" {
		t.Fatal(got)
	}
	if pub := ReadNoticeFile(m.W); pub["skip"] != "2026-12-08" {
		t.Fatal(pub)
	}
	m.f.clock = float64(local(2026, 12, 8, 4, 0).Unix())
	if got := Scheduled(m.Machine); !strings.Contains(got, "was canceled") || len(m.f.ran) != 0 {
		t.Fatal(got)
	}
	if ReadState(m.W)["skip"] != "" { // the next night restarts again
		t.Fatal()
	}
	if got := Scheduled(m.Machine); got != "restarting into "+NEW {
		t.Fatal(got)
	}
}

func TestUndo(t *testing.T) {
	m := machine(t, opts{})
	Cancel(m.Machine, "alice@example.com", false)
	Cancel(m.Machine, "alice@example.com", true)
	if ReadState(m.W)["skip"] != "" {
		t.Fatal()
	}
}

func TestRebootNow(t *testing.T) {
	m := machine(t, opts{})
	got, err := StartNow(m.Machine, "alice@example.com", NowDelay)
	if err != nil || got.Kernel != NEW || got.Previous != OLD || got.At != int64(m.f.clock)+60 {
		t.Fatal(got, err)
	}
	run := m.f.commands("systemd-run")[0]
	if !slices.Contains(run, "--on-active=60") || !reflect.DeepEqual(run[len(run)-3:], []string{Binary(), "reboot", "now"}) {
		t.Fatal(run)
	}
	b, _ := os.ReadFile(m.W.Notice)
	var pub struct {
		Pending map[string]any `json:"pending"`
	}
	json.Unmarshal(b, &pub)
	if pub.Pending["at"] != float64(got.At) || pub.Pending["kernel"] != NEW || len(pub.Pending) != 2 {
		t.Fatal(string(b))
	}
	if _, err := StartNow(m.Machine, "bob@example.com", NowDelay); err == nil { // already counting down
		t.Fatal("started twice")
	}
	// The countdown ends: the restart, by whoever started it.
	if got := RebootNowDue(m.Machine); got != "restarting into "+NEW {
		t.Fatal(got)
	}
	st := ReadState(m.W)
	if _, ok := st["pending"]; ok {
		t.Fatal("pending left")
	}
	if a := dict(st["attempt"]); a["actor"] != "alice@example.com" || a["kind"] != "now" {
		t.Fatal(a)
	}
}

func TestRebootNowCanceled(t *testing.T) {
	m := machine(t, opts{})
	must(StartNow(m.Machine, "alice@example.com", NowDelay))
	if got := Cancel(m.Machine, "bob@example.com", false); got != "the restart was canceled" {
		t.Fatal(got)
	}
	if !m.f.didRun("systemctl", "stop", "tinyguy-reboot-now.timer", "tinyguy-reboot-now.service") {
		t.Fatal(m.f.ran)
	}
	if got := RebootNowDue(m.Machine); got != "no restart pending (canceled)" || m.f.didRun("systemctl", "reboot") {
		t.Fatal(got)
	}
}

func TestRebootNowRefused(t *testing.T) {
	m := machine(t, opts{grub: &sample})
	_, err := StartNow(m.Machine, "alice@example.com", NowDelay)
	if _, ok := err.(*Error); !ok || !strings.Contains(err.Error(), "GRUB_DEFAULT=saved") || len(m.f.commands("systemd-run")) != 0 {
		t.Fatal(err)
	}
}

// ------------------------------------------------------------------ the notice

func TestNoticeScheduleWithinThreeHours(t *testing.T) {
	m := machine(t, opts{})
	r := config.DefaultReboot()
	at := float64(local(2026, 12, 8, 4, 0).Unix())
	if n := Notice(m.W, r, OLD, at-4*3600); n.Len() != 0 {
		t.Fatal(pyjson.String(n))
	}
	if n := pyjson.String(Notice(m.W, r, OLD, at-2*3600)); n != pyjson.String(pyjson.NewOrdered("kind", "schedule", "at", int64(at), "kernel", NEW, "running", OLD)) {
		t.Fatal(n)
	}
	if n := Notice(m.W, config.RebootConfig{Auto: false, Day: "any", Time: "04:00"}, OLD, at-3600); n.Len() != 0 {
		t.Fatal(pyjson.String(n))
	}
	if n := Notice(m.W, r, NEW, at-3600); n.Len() != 0 { // nothing newer
		t.Fatal(pyjson.String(n))
	}
}

func TestNoticeCanceledNight(t *testing.T) {
	m := machine(t, opts{})
	m.f.clock = float64(local(2026, 12, 8, 2, 0).Unix())
	Cancel(m.Machine, "alice@example.com", false)
	if n := Notice(m.W, config.DefaultReboot(), OLD, m.f.clock); n.Len() != 0 {
		t.Fatal(pyjson.String(n))
	}
}

func TestNoticeRestartingEndsWithTheBoot(t *testing.T) {
	m := machine(t, opts{})
	os.MkdirAll(filepath.Dir(m.W.BootID), 0o755)
	os.WriteFile(m.W.BootID, []byte("boot-1\n"), 0o644)
	Restart(m.Machine, "alice@example.com", "now")
	if k, _ := Notice(m.W, config.DefaultReboot(), OLD, m.f.clock+5).Get("kind"); k != "restarting" {
		t.Fatal(k)
	}
	os.WriteFile(m.W.BootID, []byte("boot-2\n"), 0o644) // up again
	if k, _ := Notice(m.W, config.DefaultReboot(), NEW, m.f.clock+60).Get("kind"); k == "restarting" {
		t.Fatal(k)
	}
}

func TestNoticeRebootNow(t *testing.T) {
	m := machine(t, opts{})
	got := must(StartNow(m.Machine, "alice@example.com", NowDelay))
	n := Notice(m.W, config.RebootConfig{Auto: false, Day: "any", Time: "04:00"}, OLD, m.f.clock)
	if pyjson.String(n) != pyjson.String(pyjson.NewOrdered("kind", "now", "at", got.At, "kernel", NEW, "running", OLD)) {
		t.Fatal(pyjson.String(n))
	}
}

// ------------------------------------------------------------------ setup (base.sh)

func TestSetupFirstRunThenNothing(t *testing.T) {
	m := machine(t, opts{grub: &sample})
	os.WriteFile(m.W.Grubenv, []byte("# GRUB Environment Block\n"), 0o644)
	os.MkdirAll(filepath.Dir(m.W.WatchdogDev), 0o755)
	os.WriteFile(m.W.WatchdogDev, nil, 0o644)
	m.f.answers["systemctl"] = [2]any{1, ""} // nothing enabled yet
	out := must(Setup(m.Machine, false))
	if b, _ := os.ReadFile(m.W.GrubDropin); string(b) != GrubDropinText {
		t.Fatal(string(b))
	}
	if !m.f.didRun("update-grub") || !m.f.didRun("grub-set-default", OldEntry) { // keeps booting the running kernel
		t.Fatal(m.f.ran)
	}
	if b, _ := os.ReadFile(m.W.SysctlFile); string(b) != SysctlText {
		t.Fatal(string(b))
	}
	if b, _ := os.ReadFile(m.W.WatchdogDropin); !strings.Contains(string(b), "RuntimeWatchdogSec=30s\n") {
		t.Fatal(string(b))
	}
	if !m.f.didRun("systemctl", "daemon-reexec") {
		t.Fatal(m.f.ran)
	}
	for _, u := range []string{"tinyguy-boot-check.service", "tinyguy-reboot.service", "tinyguy-reboot.timer"} {
		if !isFile(filepath.Join(m.W.UnitDir, u)) {
			t.Fatal(u)
		}
	}
	if !m.f.didRun("systemctl", "enable", "-q", "tinyguy-reboot.timer") || !m.f.didRun("systemctl", "enable", "-q", "tinyguy-boot-check.service") {
		t.Fatal(m.f.ran)
	}
	for _, x := range out {
		if strings.HasPrefix(x, "NOT OK") {
			t.Fatal(out)
		}
	}
	// Run again: the files match and the saved entry is known.
	m.f.ran = nil
	m.f.answers["systemctl"] = [2]any{0, ""}
	out = must(Setup(m.Machine, false))
	for _, c := range m.f.ran {
		if c[0] != "systemctl" || c[1] != "is-enabled" {
			t.Fatal(c, out)
		}
	}
	for _, x := range out {
		if !strings.HasPrefix(x, "ok ") {
			t.Fatal(out)
		}
	}
}

func TestDropinSetsPanicOnlyOnce(t *testing.T) {
	for _, c := range [][2]string{{`"quiet"`, "quiet panic=10"}, {`""`, "panic=10"}, {`"quiet panic=5"`, "quiet panic=5"}} {
		sh := "GRUB_CMDLINE_LINUX_DEFAULT=" + c[0] + "\n" + GrubDropinText + `printf %s "$GRUB_CMDLINE_LINUX_DEFAULT|$GRUB_DEFAULT"`
		got, err := exec.Command("sh", "-c", sh).Output()
		if err != nil || string(got) != c[1]+"|saved" {
			t.Fatal(c, string(got), err)
		}
	}
}

func TestSetupCheckChangesNothing(t *testing.T) {
	m := machine(t, opts{grub: &sample})
	out := must(Setup(m.Machine, true))
	for _, c := range m.f.ran {
		if c[0] != "systemctl" {
			t.Fatal(c)
		}
	}
	if exists(m.W.GrubDropin) {
		t.Fatal("dropin written")
	}
	if !slices.ContainsFunc(out, func(x string) bool { return strings.HasPrefix(x, "would write") }) {
		t.Fatal(out)
	}
}

func TestSetupNoGrubNoWatchdog(t *testing.T) {
	m := machine(t, opts{})
	os.Remove(m.W.GrubCfg)
	out := must(Setup(m.Machine, false))
	if !slices.ContainsFunc(out, func(x string) bool { return strings.Contains(x, "no GRUB") }) ||
		!slices.ContainsFunc(out, func(x string) bool { return strings.Contains(x, "no hardware watchdog") }) {
		t.Fatal(out)
	}
	if exists(m.W.WatchdogDropin) || m.f.didRun("update-grub") {
		t.Fatal(m.f.ran)
	}
}

func TestSetupUpdateGrubFails(t *testing.T) {
	m := machine(t, opts{grub: &sample})
	m.f.answers["update-grub"] = [2]any{1, "grub-mkconfig: error"}
	out := must(Setup(m.Machine, false))
	if !slices.ContainsFunc(out, func(x string) bool { return strings.HasPrefix(x, "NOT OK: update-grub failed") }) || exists(m.W.GrubDropin) {
		t.Fatal(out)
	}
}

func TestTimerOff(t *testing.T) {
	m := machine(t, opts{})
	m.f.answers["systemctl"] = [2]any{0, ""}
	done := must(WriteTimer(m.Machine, config.RebootConfig{Auto: false, Day: "any", Time: "04:00"}))
	if !m.f.didRun("systemctl", "disable", "--now", "-q", "tinyguy-reboot.timer") || !slices.Contains(done, "automatic restarts off") {
		t.Fatal(m.f.ran, done)
	}
}

// ------------------------------------------------------------------ apt

func TestParseUpgradable(t *testing.T) {
	text := `Listing... Done
openssl/stable-security 3.5.4-1~deb13u2 amd64 [upgradable from: 3.5.4-1~deb13u1]
curl/stable 8.14.1-2+deb13u2 amd64 [upgradable from: 8.14.1-2+deb13u1]
linux-image-amd64/stable-security,stable 6.12.122-1 amd64 [upgradable from: 6.12.121-1]
`
	u := ParseUpgradable(text)
	var names []string
	for _, x := range u {
		names = append(names, x.Name)
	}
	if !reflect.DeepEqual(names, []string{"linux-image-amd64", "openssl", "curl"}) {
		t.Fatal(names)
	}
	if u[2] != (Update{"curl", "8.14.1-2+deb13u2", "8.14.1-2+deb13u1", false}) || !u[0].Security {
		t.Fatal(u)
	}
	if len(ParseUpgradable("")) != 0 {
		t.Fatal()
	}
}

func TestStatus(t *testing.T) {
	m := machine(t, opts{})
	st := Status(m.Machine, nil)
	get := func(k string) any { v, _ := st.Get(k); return v }
	if get("running") != OLD || get("waiting") != NEW || get("needed") != true || len(get("checks").([]string)) != 0 {
		t.Fatal(pyjson.String(st))
	}
	if g, _ := get("grub").(*pyjson.Ordered).Get("saved_kernel"); g != OLD {
		t.Fatal(g)
	}
	if s := pyjson.String(get("settings")); s != `{"auto": true, "day": "any", "time": "04:00"}` {
		t.Fatal(s)
	}
	if s := pyjson.String(get("history")); s != `[]` {
		t.Fatal(s)
	}
	keys := strings.Join(st.Keys(), ",")
	if keys != "running,kernels,waiting,reboot_required,reboot_pkgs,needed,settings,on_calendar,next_run,next_date,skip,timezone,pending,attempt,history,watchdog,panic,grub,checks,updates" {
		t.Fatal(keys)
	}
}

// test_reboot.py's SettingsTests: [reboot] as the config reads and writes it.
func TestRebootTable(t *testing.T) {
	if r, err := config.ParseReboot(nil); err != nil || r != (config.RebootConfig{Auto: true, Day: "any", Time: "04:00"}) {
		t.Fatal(r, err)
	}
	if r, err := config.ParseReboot(map[string]any{"auto": false, "day": "sun", "time": "23:30"}); err != nil ||
		r != (config.RebootConfig{Auto: false, Day: "sun", Time: "23:30"}) {
		t.Fatal(r, err)
	}
	for _, bad := range []map[string]any{{"auto": "yes"}, {"day": "sunday"}, {"time": "4:00"}, {"time": "24:00"},
		{"time": int64(400)}, {"when": "now"}} {
		if _, err := config.ParseReboot(bad); err == nil {
			t.Fatal(bad)
		}
	}
	r := config.RebootConfig{Auto: false, Day: "wed", Time: "02:15"}
	d, err := config.LoadsTOML(config.RebootTOML(r))
	if got, err2 := config.ParseReboot(map[string]any(d)); err != nil || err2 != nil || got != r {
		t.Fatal(got, err, err2)
	}
	f := filepath.Join(t.TempDir(), "c.toml")
	os.WriteFile(f, []byte("domain = \"example.com\"\n\n[reboot]\nauto = false\nday = \"fri\"\ntime = \"01:00\"\n"), 0o644)
	c, err := config.LoadWith(config.LoadOptions{Path: f})
	if err != nil || c.Domain != "example.com" || c.Reboot != (config.RebootConfig{Auto: false, Day: "fri", Time: "01:00"}) {
		t.Fatal(c, err)
	}
	// LoadSettings: the machine's config, or the defaults without one.
	if got := LoadSettings(Where{Config: f}); got != c.Reboot {
		t.Fatal(got)
	}
}

func TestMainNeedsRoot(t *testing.T) {
	old := geteuid
	geteuid = func() int { return 1000 }
	defer func() { geteuid = old }()
	var out, errb strings.Builder
	if code := Main([]string{"scheduled"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "runs as root") {
		t.Fatal(code, errb.String())
	}
	if code := Main([]string{"reboot"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "invalid choice: 'reboot'") {
		t.Fatal(code, errb.String())
	}
}
