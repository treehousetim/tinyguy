package system

// Memory per person ([limits] in the machine's config): each person's processes share one
// systemd slice, user-<uid>.slice. Their systemd user manager (user@<uid>.service) and
// everything it starts, rootless Docker's containers included, run inside it by
// themselves; their web terminal (tinyguy-term@<account>.service, a system unit), with the
// tmux server and coding agents it starts, is put there by a drop-in of its own, as are
// their clone and check jobs (systemd-run --slice). A drop-in per person sets the slice's
// MemoryHigh (past it their processes are slowed and their memory reclaimed), MemoryMax
// (past it the kernel stops processes in that slice only) and MemorySwapMax, so one
// person's work can't take the whole machine's memory and swap.
//
// The drop-ins are written when a person is welcomed, removed when they are revoked, and
// written for everyone when the setting changes and each time the helper starts (after
// every install and upgrade). `systemctl set-property --runtime` applies a change to a
// running slice at once, without anyone logging out; a running terminal whose drop-in is
// written is restarted (its tmux server, started before, stays where it was until it
// exits or the machine restarts).

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

func init() {
	helper.Register("limits_settings", helper.Changes, opLimitsSettings)
	helper.OnStart(func(h *helper.Helper) {
		n, err := ApplyAllLimits(h)
		if err != nil {
			slog.Error("memory limits per person: " + err.Error())
			return
		}
		slog.Info(fmt.Sprintf("memory limits per person: %d account(s)", n.Accounts))
	})
}

// The machine's files and commands (tests: their own).
var (
	// SystemdDir is where the slices' drop-ins go.
	SystemdDir = envOr("TINYGUY_SYSTEMD_DIR", "/etc/systemd/system")
	// MemInfo is /proc/meminfo (MemTotal is the machine's memory).
	MemInfo = "/proc/meminfo"
	// CgroupUserSlice is user.slice in the cgroup tree (each person's memory.current).
	CgroupUserSlice = "/sys/fs/cgroup/user.slice"
	// systemctl runs systemctl with args; an error when it fails.
	systemctl = func(args ...string) error {
		rc, _, stderr, err := run(60*time.Second, append([]string{"systemctl"}, args...)...)
		if err != nil {
			return err
		}
		if rc != 0 {
			return fmt.Errorf("systemctl %s: %s", strings.Join(args, " "), strings.TrimSpace(stderr))
		}
		return nil
	}
)

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// LimitsDropIn is the drop-in's file name inside user-<uid>.slice.d.
const LimitsDropIn = "50-tinyguy-limits.conf"

// limitsLabels name the values in refusals, as the Machine tab names its fields.
var limitsLabels = map[string]string{"memory_high": "slow-down point", "memory_max": "hard limit",
	"memory_swap_max": "swap limit"}

// RAMTotal is the machine's memory in bytes (MemTotal); 0 when it can't be read.
func RAMTotal() int64 {
	f, err := os.Open(MemInfo)
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 && fields[0] == "MemTotal:" {
			kb, err := strconv.ParseInt(fields[1], 10, 64)
			if err != nil {
				return 0
			}
			return kb * 1024
		}
	}
	return 0
}

// sliceDir is user-<uid>.slice.d; termDir is the drop-in folder of the person's web
// terminal (tinyguy-term@<account>.service, a system unit).
func sliceDir(uid int) string { return filepath.Join(SystemdDir, fmt.Sprintf("user-%d.slice.d", uid)) }

func termDir(unix string) string {
	return filepath.Join(SystemdDir, "tinyguy-term@"+unix+".service.d")
}

// DropInText is the slice's drop-in for limits b.
func DropInText(b config.LimitBytes) string {
	return "# Tiny Guy: the memory this person's processes may use together (Settings → Machine,\n" +
		"# [limits] in /etc/tinyguy/config.toml). The account helper writes this file.\n" +
		"[Slice]\n" + strings.Join(properties(b), "\n") + "\n"
}

// TermDropInText puts the person's web terminal (a system unit, so outside their slice by
// itself) and the tmux server and coding agents it starts in their slice.
func TermDropInText(uid int) string {
	return "# Tiny Guy: this web terminal and what it starts run in its person's slice, inside\n" +
		"# their memory limits ([limits] in /etc/tinyguy/config.toml). The account helper writes this file.\n" +
		fmt.Sprintf("[Service]\nSlice=user-%d.slice\n", uid)
}

func properties(b config.LimitBytes) []string {
	return []string{fmt.Sprintf("MemoryHigh=%d", b.MemoryHigh), fmt.Sprintf("MemoryMax=%d", b.MemoryMax),
		fmt.Sprintf("MemorySwapMax=%d", b.MemorySwapMax)}
}

// limitedPerson is one account the limits apply to.
type limitedPerson struct {
	login, unix string
	uid         int
}

// limitedPeople is everyone with an account here: active on the user list, the account
// present; never root or the machine account.
func limitedPeople(h *helper.Helper, c *config.Config) ([]limitedPerson, error) {
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	var out []limitedPerson
	for _, u := range reg.Users {
		if u.Status != "active" {
			continue
		}
		if p, ok := limitedAccount(c, u.Unix); ok {
			out = append(out, limitedPerson{u.Login, u.Unix, p.UID})
		}
	}
	return out, nil
}

// limitedAccount is unix's account when the limits apply to it.
func limitedAccount(c *config.Config, unix string) (pwd.Passwd, bool) {
	if unix == "" || unix == "root" || unix == c.AdminAccount || !config.NameRE.MatchString(unix) {
		return pwd.Passwd{}, false
	}
	p, err := pwd.ByName(unix)
	if err != nil || p.UID < 1000 {
		return pwd.Passwd{}, false
	}
	return p, true
}

// writeDropIn writes dir/name (0644, through a temporary file and a rename; a folder that
// is a symbolic link is refused). Whether the file changed.
func writeDropIn(dir, name, text string) (bool, error) {
	if fi, err := os.Lstat(dir); err == nil && !fi.IsDir() {
		return false, fmt.Errorf("%s isn't a folder", dir)
	}
	path := filepath.Join(dir, name)
	if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() {
		if b, err := os.ReadFile(path); err == nil && string(b) == text {
			return false, nil
		}
	}
	if err := helper.WriteRootFile(path, text, 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// removeDropIn removes dir/name (and dir when that leaves it empty). Whether there was one.
func removeDropIn(dir, name string) (bool, error) {
	err := os.Remove(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	os.Remove(dir) // only when empty
	return true, nil
}

// personChange is what writing one person's drop-ins changed.
type personChange struct{ slice, term bool }

// writePerson writes p's slice and terminal drop-ins.
func writePerson(p limitedPerson, sliceText string) (personChange, error) {
	var ch personChange
	var err error
	if ch.slice, err = writeDropIn(sliceDir(p.uid), LimitsDropIn, sliceText); err != nil {
		return ch, err
	}
	ch.term, err = writeDropIn(termDir(p.unix), LimitsDropIn, TermDropInText(p.uid))
	return ch, err
}

// settle runs daemon-reload when anything changed, then applies b to each running slice
// whose drop-in changed, and restarts each running terminal whose drop-in changed (so it
// starts in the slice). Failures after daemon-reload are logged: the drop-ins apply when
// the slice or terminal next starts.
func settle(changed map[limitedPerson]personChange, removed bool, b config.LimitBytes) error {
	if len(changed) == 0 && !removed {
		return nil
	}
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	people := make([]limitedPerson, 0, len(changed))
	for p := range changed {
		people = append(people, p)
	}
	sort.Slice(people, func(i, j int) bool { return people[i].uid < people[j].uid })
	for _, p := range people {
		ch := changed[p]
		if ch.slice {
			args := append([]string{"set-property", "--runtime", fmt.Sprintf("user-%d.slice", p.uid)}, properties(b)...)
			if err := systemctl(args...); err != nil {
				slog.Warn(fmt.Sprintf("memory limits for %s: %s", p.unix, err))
			}
		}
		if ch.term {
			if err := systemctl("try-restart", "tinyguy-term@"+p.unix+".service"); err != nil {
				slog.Warn(fmt.Sprintf("memory limits for %s's terminal: %s", p.unix, err))
			}
		}
	}
	return nil
}

// limitBytes is the config's limits in bytes on this machine (false when its memory
// can't be read).
func limitBytes(c *config.Config) (config.LimitBytes, int64, bool) {
	ram := RAMTotal()
	if ram <= 0 {
		return config.LimitBytes{}, 0, false
	}
	return c.Limits.Bytes(ram).Clamped(), ram, true
}

// LimitsApplied is what ApplyAllLimits did: Accounts limited, Updated of them whose limits
// changed, Removed drop-ins of accounts no longer limited.
type LimitsApplied struct{ Accounts, Updated, Removed int }

// ApplyAllLimits writes every limited person's drop-ins from the machine's config, removes
// the drop-ins of accounts that aren't limited (revoked), and applies the changes to the
// running slices. Nothing in a dry run.
func ApplyAllLimits(h *helper.Helper) (LimitsApplied, error) {
	var out LimitsApplied
	if h.DryRun {
		return out, nil
	}
	c, err := h.Config()
	if err != nil {
		return out, err
	}
	b, _, ok := limitBytes(c)
	if !ok {
		return out, fmt.Errorf("couldn't read this machine's memory size (%s)", MemInfo)
	}
	people, err := limitedPeople(h, c)
	if err != nil {
		return out, err
	}
	text := DropInText(b)
	keepUID, keepUnix := map[int]bool{}, map[string]bool{}
	changed := map[limitedPerson]personChange{}
	var problems []string
	for _, p := range people {
		keepUID[p.uid], keepUnix[p.unix] = true, true
		out.Accounts++
		ch, err := writePerson(p, text)
		if ch.slice || ch.term {
			changed[p] = ch
		}
		if ch.slice {
			out.Updated++
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %s", p.unix, err))
		}
	}
	stale := func(pattern, prefix, suffix string, keep func(string) bool) {
		found, _ := filepath.Glob(filepath.Join(SystemdDir, pattern, LimitsDropIn))
		sort.Strings(found)
		for _, f := range found {
			dir := filepath.Dir(f)
			if keep(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(dir), prefix), suffix)) {
				continue
			}
			if gone, err := removeDropIn(dir, LimitsDropIn); err != nil {
				problems = append(problems, err.Error())
			} else if gone {
				out.Removed++
			}
		}
	}
	stale("user-*.slice.d", "user-", ".slice.d", func(id string) bool {
		uid, err := strconv.Atoi(id)
		return err != nil || keepUID[uid]
	})
	stale("tinyguy-term@*.service.d", "tinyguy-term@", ".service.d", func(unix string) bool { return keepUnix[unix] })
	if err := settle(changed, out.Removed > 0, b); err != nil {
		return out, err
	}
	if len(problems) > 0 {
		return out, errors.New(strings.Join(problems, "; "))
	}
	return out, nil
}

// ApplyPersonLimits writes unix's drop-ins and applies them (a person welcomed). Nothing
// in a dry run, or for an account the limits don't apply to.
func ApplyPersonLimits(h *helper.Helper, unix string) error {
	if h.DryRun {
		return nil
	}
	c, err := h.Config()
	if err != nil {
		return err
	}
	pw, ok := limitedAccount(c, unix)
	if !ok {
		return nil
	}
	b, _, ok := limitBytes(c)
	if !ok {
		return fmt.Errorf("couldn't read this machine's memory size (%s)", MemInfo)
	}
	p := limitedPerson{unix: unix, uid: pw.UID}
	ch, err := writePerson(p, DropInText(b))
	if err != nil {
		return err
	}
	changed := map[limitedPerson]personChange{}
	if ch.slice || ch.term {
		changed[p] = ch
	}
	return settle(changed, false, b)
}

// RemovePersonLimits removes unix's drop-ins (a person revoked). Whether there were any.
func RemovePersonLimits(h *helper.Helper, unix string) (bool, error) {
	if h.DryRun || !config.NameRE.MatchString(unix) {
		return false, nil
	}
	p, err := pwd.ByName(unix)
	if err != nil {
		return false, err
	}
	gone, err := removeDropIn(sliceDir(p.UID), LimitsDropIn)
	if err != nil {
		return false, err
	}
	goneTerm, err := removeDropIn(termDir(unix), LimitsDropIn)
	if err != nil {
		return false, err
	}
	if !gone && !goneTerm {
		return false, nil
	}
	return true, systemctl("daemon-reload")
}

// memoryCurrent is the memory uid's slice uses now (memory.current), or nil.
func memoryCurrent(uid int) any {
	b, err := os.ReadFile(filepath.Join(CgroupUserSlice, fmt.Sprintf("user-%d.slice", uid), "memory.current"))
	if err != nil {
		return nil
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return nil
	}
	return n
}

func limitsOrdered(l config.LimitsConfig) *pyjson.Ordered {
	o := pyjson.NewOrdered()
	for _, k := range config.LimitsKeys {
		o.Set(k, l.Get(k))
	}
	return o
}

func bytesOrdered(b config.LimitBytes) *pyjson.Ordered {
	return pyjson.NewOrdered("memory_high", b.MemoryHigh, "memory_max", b.MemoryMax, "memory_swap_max", b.MemorySwapMax)
}

// limitsInfo is system_get's "limits": the saved values ("" = default), the defaults, both
// in bytes for this machine (0 when its memory can't be read), the machine's memory, and
// each limited person's memory use now (null when unknown).
func limitsInfo(h *helper.Helper, c *config.Config) (*pyjson.Ordered, error) {
	ram := RAMTotal()
	var eff, def config.LimitBytes
	if ram > 0 {
		eff, def = c.Limits.Bytes(ram).Clamped(), (config.LimitsConfig{}).Bytes(ram).Clamped()
	}
	people, err := limitedPeople(h, c)
	if err != nil {
		return nil, err
	}
	use := []any{}
	for _, p := range people {
		use = append(use, pyjson.NewOrdered("login", p.login, "account", p.unix, "memory_current", memoryCurrent(p.uid)))
	}
	o := limitsOrdered(c.Limits)
	return o.Set("defaults", limitsOrdered(config.LimitDefaults)).Set("effective", bytesOrdered(eff)).
		Set("default_bytes", bytesOrdered(def)).Set("ram_total", ram).Set("people", use), nil
}

// opLimitsSettings writes [limits] in the machine's config (the Machine tab), the previous
// file kept as config.toml.bak, and applies it to everyone's slice. Each value is a string
// ("" or null = the default).
func opLimitsSettings(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	var want config.LimitsConfig
	for _, k := range config.LimitsKeys {
		v := req[k]
		if v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return nil, helper.Refusedf(`the %s must be a percentage ("50%%") or a size ("8G")`, limitsLabels[k])
		}
		if strings.TrimSpace(s) == "" {
			continue
		}
		_, written, err := config.ParseLimitValue(s)
		if err != nil {
			return nil, helper.Refusedf("the %s: %s", limitsLabels[k], err)
		}
		want.Set(k, written)
	}
	ram := RAMTotal()
	if ram <= 0 {
		return nil, helper.Refusedf("couldn't read this machine's memory size (%s)", MemInfo)
	}
	if err := checkLimits(want, ram); err != nil {
		return nil, err
	}
	var old config.LimitsConfig
	var changed bool
	if _, err := h.WithConfigLock(func() (any, error) {
		old, changed, err = saveLimits(h, want)
		return nil, err
	}); err != nil {
		return nil, err
	}
	audit.Log("limits", fmt.Sprintf("settings %s (was %s)", limitsWords(want), limitsWords(old)), actor)
	applied, err := ApplyAllLimits(h)
	out := helper.Ok("limits", limitsOrdered(want), "effective", bytesOrdered(want.Bytes(ram).Clamped()), "changed", changed,
		"accounts", applied.Accounts, "updated", applied.Updated)
	if err != nil {
		slog.Error("memory limits per person: " + err.Error())
		out.Set("error", "saved, but not every account's limits were written: "+err.Error())
	}
	return out, nil
}

// checkLimits refuses limits this machine can't use: a size above its memory, or the
// slow-down point above the hard limit.
func checkLimits(l config.LimitsConfig, ram int64) error {
	e := l.Effective()
	for _, k := range config.LimitsKeys {
		v, _, err := config.ParseLimitValue(e.Get(k))
		if err != nil {
			return helper.Refusedf("the %s: %s", limitsLabels[k], err)
		}
		if v.Pct == 0 && v.Bytes > ram {
			return helper.Refusedf("the %s (%s) is more than this machine's memory (%s)", limitsLabels[k], e.Get(k),
				config.FormatBytes(ram))
		}
	}
	if b := l.Bytes(ram); b.MemoryHigh > b.MemoryMax {
		return helper.Refusedf("the slow-down point (%s) must not be above the hard limit (%s)",
			config.FormatBytes(b.MemoryHigh), config.FormatBytes(b.MemoryMax))
	}
	return nil
}

func limitsWords(l config.LimitsConfig) string {
	var parts []string
	for _, k := range config.LimitsKeys {
		v := l.Get(k)
		if v == "" {
			v = "default"
		}
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, " ")
}

// saveLimits writes [limits] in the machine's config, the previous file kept as
// config.toml.bak. A file without the table gets none when every value is the default.
// (the old limits, whether the file changed)
func saveLimits(h *helper.Helper, want config.LimitsConfig) (config.LimitsConfig, bool, error) {
	path := h.ConfigPath()
	if !isFile(path) {
		return config.LimitsConfig{}, false, helper.Refusedf("this machine has no %s; run install.sh once first", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return config.LimitsConfig{}, false, err
	}
	oldConf := string(b)
	var old config.LimitsConfig
	newConf := oldConf
	err = func() error {
		raw, err := config.LoadsTOML(oldConf)
		if err != nil {
			return err
		}
		if old, err = config.ParseLimits(raw["limits"]); err != nil {
			return err
		}
		if _, has := raw["limits"]; has || want != (config.LimitsConfig{}) {
			if newConf, err = config.ReplaceTable(oldConf, "limits", config.LimitsTOML(want)); err != nil {
				return err
			}
		}
		if raw, err = config.LoadsTOML(newConf); err != nil {
			return err
		}
		back, err := config.ParseLimits(raw["limits"])
		if err == nil && back != want {
			err = fmt.Errorf("[limits] didn't read back as written")
		}
		return err
	}()
	if err != nil {
		return config.LimitsConfig{}, false, helper.Refusedf("%s: %s", path, err)
	}
	if err := writeConfig(h, path, oldConf, newConf); err != nil {
		return config.LimitsConfig{}, false, err
	}
	return old, newConf != oldConf, nil
}
