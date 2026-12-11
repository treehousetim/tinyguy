package system

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/users"
)

const gib = int64(1) << 30

// limitsSetup: a 16 GiB machine (TestMain's meminfo) with alice (uid 1001, admin) and pat
// (1002) active, sam (1003) revoked and the machine account tinyguy (999) on the list;
// drop-ins and cgroups in the test's own folders; systemctl a fake that records its calls.
func limitsSetup(t *testing.T, conf string) (*helper.Helper, string, *[]string, *[]string) {
	t.Helper()
	h, path, lines := setup(t, conf, nil)
	h.DryRun = false
	root := filepath.Dir(path)
	oldDir, oldCg, oldCtl, oldP := SystemdDir, CgroupUserSlice, systemctl, pwd.PasswdFile
	t.Cleanup(func() { SystemdDir, CgroupUserSlice, systemctl, pwd.PasswdFile = oldDir, oldCg, oldCtl, oldP })
	SystemdDir, CgroupUserSlice = filepath.Join(root, "systemd"), filepath.Join(root, "user.slice")
	var calls []string
	systemctl = func(args ...string) error { calls = append(calls, strings.Join(args, " ")); return nil }
	pwd.PasswdFile = filepath.Join(root, "passwd")
	os.WriteFile(pwd.PasswdFile, []byte("root:x:0:0:root:/root:/bin/bash\ntinyguy:x:999:999::/home/tinyguy:/bin/bash\n"+
		"alice:x:1001:1001:tinyguy alice@example.com:/home/alice:/bin/bash\npat:x:1002:1002:tinyguy pat@example.com:/home/pat:/bin/bash\n"+
		"sam:x:1003:1003:tinyguy sam@example.com:/home/sam:/bin/bash\n"), 0o644)
	reg := &users.Registry{Path: h.RegistryPath, Users: []*users.User{
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"},
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"},
		{Login: "sam@example.com", Unix: "sam", Role: "member", Status: "revoked"},
		{Login: "box@example.com", Unix: "tinyguy", Role: "member", Status: "active"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	return h, path, lines, &calls
}

func dropIn(uid string) string {
	return read(filepath.Join(SystemdDir, "user-"+uid+".slice.d", LimitsDropIn))
}

func termDropIn(unix string) string {
	return read(filepath.Join(SystemdDir, "tinyguy-term@"+unix+".service.d", LimitsDropIn))
}

const defaultProps = "MemoryHigh=8589934592 MemoryMax=11166285824 MemorySwapMax=4294967296"

func TestDropInText(t *testing.T) {
	want := "# Tiny Guy: the memory this person's processes may use together (Settings → Machine,\n" +
		"# [limits] in /etc/tinyguy/config.toml). The account helper writes this file.\n" +
		"[Slice]\nMemoryHigh=8589934592\nMemoryMax=11166285824\nMemorySwapMax=4294967296\n"
	if got := DropInText((config.LimitsConfig{}).Bytes(16 * gib).Clamped()); got != want {
		t.Fatalf("%q", got)
	}
}

func TestRAMTotal(t *testing.T) {
	if got := RAMTotal(); got != 16*gib {
		t.Fatal(got)
	}
	old := MemInfo
	defer func() { MemInfo = old }()
	MemInfo = filepath.Join(t.TempDir(), "none")
	if got := RAMTotal(); got != 0 {
		t.Fatal(got)
	}
}

func TestApplyAllLimits(t *testing.T) {
	h, _, _, calls := limitsSetup(t, CONF)
	// sam was revoked: a drop-in of theirs is removed
	os.MkdirAll(filepath.Join(SystemdDir, "user-1003.slice.d"), 0o755)
	os.WriteFile(filepath.Join(SystemdDir, "user-1003.slice.d", LimitsDropIn), []byte("old"), 0o644)
	os.WriteFile(filepath.Join(SystemdDir, "user-1003.slice.d", "60-other.conf"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(SystemdDir, "tinyguy-term@sam.service.d"), 0o755)
	os.WriteFile(filepath.Join(SystemdDir, "tinyguy-term@sam.service.d", LimitsDropIn), []byte("old"), 0o644)
	n, err := ApplyAllLimits(h)
	if err != nil || n != (LimitsApplied{Accounts: 2, Updated: 2, Removed: 2}) {
		t.Fatal(n, err)
	}
	want := DropInText(config.LimitBytes{MemoryHigh: 8 * gib, MemoryMax: 11166285824, MemorySwapMax: 4 * gib})
	if dropIn("1001") != want || dropIn("1002") != want {
		t.Fatal(dropIn("1001"))
	}
	if fi, err := os.Stat(filepath.Join(SystemdDir, "user-1002.slice.d", LimitsDropIn)); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatal(fi, err)
	}
	// not root, not the machine account, not sam (and sam's other drop-in stays)
	for _, uid := range []string{"0", "999", "1003"} {
		if dropIn(uid) != "" {
			t.Fatal(uid)
		}
	}
	if read(filepath.Join(SystemdDir, "user-1003.slice.d", "60-other.conf")) != "x" {
		t.Fatal("another drop-in removed")
	}
	// each terminal runs in its person's slice; sam's terminal drop-in and its folder are gone
	if termDropIn("pat") != "# Tiny Guy: this web terminal and what it starts run in its person's slice, inside\n"+
		"# their memory limits ([limits] in /etc/tinyguy/config.toml). The account helper writes this file.\n"+
		"[Service]\nSlice=user-1002.slice\n" || termDropIn("alice") != TermDropInText(1001) || termDropIn("tinyguy") != "" {
		t.Fatal(termDropIn("pat"))
	}
	if _, err := os.Stat(filepath.Join(SystemdDir, "tinyguy-term@sam.service.d")); !os.IsNotExist(err) {
		t.Fatal("sam's terminal drop-in stays")
	}
	if !reflect.DeepEqual(*calls, []string{"daemon-reload", "set-property --runtime user-1001.slice " + defaultProps,
		"try-restart tinyguy-term@alice.service", "set-property --runtime user-1002.slice " + defaultProps,
		"try-restart tinyguy-term@pat.service"}) {
		t.Fatal(*calls)
	}
	// again: nothing to change, nothing run
	*calls = nil
	if n, err := ApplyAllLimits(h); err != nil || n != (LimitsApplied{Accounts: 2}) || len(*calls) != 0 {
		t.Fatal(n, err, *calls)
	}
	// a dry run does nothing
	h.DryRun = true
	os.RemoveAll(SystemdDir)
	if n, err := ApplyAllLimits(h); err != nil || n != (LimitsApplied{}) || dropIn("1001") != "" {
		t.Fatal(n, err)
	}
}

func TestApplyAllLimitsRefusesALinkedFolder(t *testing.T) {
	h, _, _, _ := limitsSetup(t, CONF)
	os.MkdirAll(SystemdDir, 0o755)
	elsewhere := t.TempDir()
	os.Symlink(elsewhere, filepath.Join(SystemdDir, "user-1001.slice.d"))
	n, err := ApplyAllLimits(h)
	if err == nil || !strings.Contains(err.Error(), "alice:") || n.Updated != 1 {
		t.Fatal(n, err)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatal("written through the link")
	}
}

func TestPersonLimits(t *testing.T) {
	h, _, _, calls := limitsSetup(t, CONF)
	if err := ApplyPersonLimits(h, "pat"); err != nil || dropIn("1002") == "" {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*calls, []string{"daemon-reload", "set-property --runtime user-1002.slice " + defaultProps,
		"try-restart tinyguy-term@pat.service"}) || termDropIn("pat") != TermDropInText(1002) {
		t.Fatal(*calls)
	}
	// again: nothing changed, nothing run
	*calls = nil
	if err := ApplyPersonLimits(h, "pat"); err != nil || len(*calls) != 0 {
		t.Fatal(err, *calls)
	}
	// the machine account and root get none
	for _, unix := range []string{"tinyguy", "root"} {
		if err := ApplyPersonLimits(h, unix); err != nil {
			t.Fatal(err)
		}
	}
	if dropIn("999") != "" || dropIn("0") != "" {
		t.Fatal("limited")
	}
	*calls = nil
	if gone, err := RemovePersonLimits(h, "pat"); !gone || err != nil || dropIn("1002") != "" || termDropIn("pat") != "" {
		t.Fatal(gone, err)
	}
	if _, err := os.Stat(filepath.Join(SystemdDir, "user-1002.slice.d")); !os.IsNotExist(err) {
		t.Fatal("the empty folder stays")
	}
	if gone, err := RemovePersonLimits(h, "pat"); gone || err != nil {
		t.Fatal(gone, err)
	}
	if !reflect.DeepEqual(*calls, []string{"daemon-reload"}) {
		t.Fatal(*calls)
	}
}

func TestLimitsSettingsAdminsOnly(t *testing.T) {
	h, path, _, calls := limitsSetup(t, CONF)
	for _, who := range []helper.Request{member, {"actor": "", "role": "admin"}} {
		if _, err := h.Handle(req(who, "op", "limits_settings", "memory_max", "8G")); !isRefused(err) {
			t.Fatal(who, err)
		}
	}
	if read(path) != CONF || len(*calls) != 0 {
		t.Fatal("changed")
	}
}

func TestLimitsSettingsRefused(t *testing.T) {
	h, path, lines, calls := limitsSetup(t, CONF)
	for _, c := range []struct {
		kv  []any
		msg string
	}{
		{[]any{"memory_high", "5%"}, "the slow-down point: a percentage must be from 10% to 95%"},
		{[]any{"memory_max", "100M"}, "the hard limit: a size must be at least 512M"},
		{[]any{"memory_swap_max", "lots"}, `the swap limit: "lots" isn't a percentage ("50%") or a size ("8G")`},
		{[]any{"memory_max", "32G"}, "the hard limit (32G) is more than this machine's memory (16G)"},
		{[]any{"memory_high", "12G", "memory_max", "8G"}, "the slow-down point (12G) must not be above the hard limit (8G)"},
		{[]any{"memory_high", "70%"}, "the slow-down point (11.2G) must not be above the hard limit (10.4G)"},
		{[]any{"memory_high", jsonNum("50")}, `the slow-down point must be a percentage ("50%") or a size ("8G")`},
	} {
		_, err := h.Handle(req(admin, append([]any{"op", "limits_settings"}, c.kv...)...))
		if !isRefused(err) || err.Error() != c.msg {
			t.Errorf("%v: %v", c.kv, err)
		}
	}
	if read(path) != CONF || len(*lines) != 0 || len(*calls) != 0 {
		t.Fatal(*lines, *calls)
	}
}

func TestLimitsSettingsWritesAndApplies(t *testing.T) {
	h, path, lines, calls := limitsSetup(t, CONF)
	r, err := h.Handle(req(admin, "op", "limits_settings", "memory_high", " 6g ", "memory_max", "8G", "memory_swap_max", ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := pyjson.String(r); got != `{"ok": true, "limits": {"memory_high": "6G", "memory_max": "8G", "memory_swap_max": ""}, `+
		`"effective": {"memory_high": 6442450944, "memory_max": 8589934592, "memory_swap_max": 4294967296}, "changed": true, `+
		`"accounts": 2, "updated": 2}` {
		t.Fatal(got)
	}
	if got := read(path); got != CONF+"\n[limits]\nmemory_high = \"6G\"\nmemory_max = \"8G\"\nmemory_swap_max = \"\"\n" {
		t.Fatalf("%q", got)
	}
	if read(path+".bak") != CONF {
		t.Fatal("bak")
	}
	if c, err := h.Config(); err != nil || c.Limits != (config.LimitsConfig{MemoryHigh: "6G", MemoryMax: "8G"}) {
		t.Fatal(c, err)
	}
	if !strings.Contains(dropIn("1001"), "MemoryHigh=6442450944\nMemoryMax=8589934592\nMemorySwapMax=4294967296\n") {
		t.Fatal(dropIn("1001"))
	}
	props := "MemoryHigh=6442450944 MemoryMax=8589934592 MemorySwapMax=4294967296"
	if !reflect.DeepEqual(*calls, []string{"daemon-reload", "set-property --runtime user-1001.slice " + props,
		"try-restart tinyguy-term@alice.service", "set-property --runtime user-1002.slice " + props,
		"try-restart tinyguy-term@pat.service"}) {
		t.Fatal(*calls)
	}
	if l := strings.Join(*lines, "\n"); !strings.Contains(l,
		"settings memory_high=6G memory_max=8G memory_swap_max=default (was memory_high=default memory_max=default memory_swap_max=default)") ||
		!strings.HasSuffix(l, "by=alice@example.com") {
		t.Fatal(l)
	}
	// back to the defaults: the table stays, with every value empty
	*calls = nil
	r, err = h.Handle(req(admin, "op", "limits_settings", "memory_high", "", "memory_max", nil))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := r.(*pyjson.Ordered).Get("updated"); v != 2 {
		t.Fatal(pyjson.String(r))
	}
	if c, _ := h.Config(); c.Limits != (config.LimitsConfig{}) {
		t.Fatal(c.Limits)
	}
	if !strings.Contains(dropIn("1002"), "MemoryHigh=8589934592\n") {
		t.Fatal(dropIn("1002"))
	}
	// the terminals' drop-ins didn't change: they aren't restarted again
	if !reflect.DeepEqual(*calls, []string{"daemon-reload", "set-property --runtime user-1001.slice " + defaultProps,
		"set-property --runtime user-1002.slice " + defaultProps}) {
		t.Fatal(*calls)
	}
}

func TestLimitsSettingsDefaultWritesNothing(t *testing.T) {
	h, path, _, _ := limitsSetup(t, CONF)
	r, err := h.Handle(req(admin, "op", "limits_settings"))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := r.(*pyjson.Ordered).Get("changed"); v != false || read(path) != CONF || isFile(path+".bak") {
		t.Fatal(pyjson.String(r))
	}
}

func TestSystemGetLimits(t *testing.T) {
	h, _, _, _ := limitsSetup(t, CONF+"\n[limits]\nmemory_max = \"12G\"\n")
	os.MkdirAll(filepath.Join(CgroupUserSlice, "user-1002.slice"), 0o755)
	os.WriteFile(filepath.Join(CgroupUserSlice, "user-1002.slice", "memory.current"), []byte("123456789\n"), 0o644)
	old := tailnetName
	defer func() { tailnetName = old }()
	tailnetName = func() string { return "" }
	r, err := h.Handle(req(admin, "op", "system_get"))
	if err != nil {
		t.Fatal(err)
	}
	l, _ := r.(*pyjson.Ordered).Get("limits")
	if got := pyjson.String(l); got != `{"memory_high": "", "memory_max": "12G", "memory_swap_max": "", `+
		`"defaults": {"memory_high": "50%", "memory_max": "65%", "memory_swap_max": "25%"}, `+
		`"effective": {"memory_high": 8589934592, "memory_max": 12884901888, "memory_swap_max": 4294967296}, `+
		`"default_bytes": {"memory_high": 8589934592, "memory_max": 11166285824, "memory_swap_max": 4294967296}, `+
		`"ram_total": 17179869184, "people": [{"login": "alice@example.com", "account": "alice", "memory_current": null}, `+
		`{"login": "pat@example.com", "account": "pat", "memory_current": 123456789}]}` {
		t.Fatal(got)
	}
}

func TestLimitsSettingsMode(t *testing.T) {
	if m, ok := helper.ModeOf("limits_settings"); !ok || m != helper.Changes {
		t.Fatal(m, ok)
	}
}
