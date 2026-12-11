package pluginops

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/plugins/plugintest"
	"github.com/treehousetim/tinyguy/internal/pluginstore"
)

// StoreTests (tests/test_plugins.py): sources, install, update, remove.

func TestCheckListsVersions(t *testing.T) {
	c := newCase(t)
	c1 := c.src.Release("1.0.0", "", nil)
	c.src.Release("1.1.0", strings.Replace(plugintest.Manifest("1.1.0", ""), `">=0.18.0"`, `">=0.99.0"`, 1), nil)
	c.mustOp("plugins_check")
	sources := c.index()["sources"].([]any)
	if len(sources) != 1 || sources[0].(map[string]any)["error"] != "" {
		t.Fatal(sources)
	}
	var got [][3]any
	for _, v := range c.versions() {
		got = append(got, [3]any{v["version"], v["compatible"], v["moved"]})
	}
	if !reflect.DeepEqual(got, [][3]any{{"1.1.0", false, false}, {"1.0.0", true, false}}) {
		t.Fatal(got)
	}
	if c.versions()[1]["commit"] != c1 || pluginstore.Newest(c.plugin0())["version"] != "1.0.0" {
		t.Fatal(c.versions())
	}
	st := c.state()
	if plugins.AsMap(st["pins"][c.src.URL])["hello@1.0.0"] != c1 ||
		!reflect.DeepEqual(st["paths"][c.src.URL], map[string]any{"hello": "hello"}) {
		t.Fatal(st)
	}
	// The caches' folder is root's alone; the folder above it keeps the usual mode.
	if info, err := os.Stat(c.w.Cache); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatal(info, err)
	}
	if info, err := os.Stat(filepath.Dir(c.w.Cache)); err != nil || info.Mode().Perm()&0o055 == 0 {
		t.Fatal(info, err)
	}
	r := c.mustOp("plugins_list")
	if !reflect.DeepEqual(r["sources"], []any{c.src.URL}) || len(r["installed"].(map[string]any)) != 0 ||
		r["index"].(map[string]any)["checked"] == nil {
		t.Fatal(r)
	}
}

func TestInstallCopiesTheTagsCommit(t *testing.T) {
	c := newCase(t)
	commit := c.src.Release("1.0.0", "", nil)
	c.src.Write("bin/tg-hello", "#!/bin/sh\necho changed after the tag\n", 0o755) // not committed: not installed
	c.install("1.0.0", false)
	d := filepath.Join(c.w.Root, "hello", "1.0.0")
	if b, _ := os.ReadFile(filepath.Join(d, "bin", "tg-hello")); string(b) != "#!/bin/sh\necho hello\n" {
		t.Fatal(string(b))
	}
	if c.readlink(filepath.Join(c.w.Root, "hello", "current")) != "1.0.0" {
		t.Fatal("current")
	}
	filepath.Walk(d, func(p string, info os.FileInfo, err error) error {
		li, _ := os.Lstat(p)
		if li.Mode()&os.ModeSymlink != 0 {
			t.Error("a link", p)
		}
		want := os.FileMode(0o644)
		if li.IsDir() || map[string]bool{"tg-hello": true, "tg-hi": true, "handle": true}[li.Name()] {
			want = 0o755
		}
		if li.Mode().Perm() != want {
			t.Error(p, li.Mode().Perm())
		}
		return nil
	})
	rec := c.state().Installed("hello")
	if rec["version"] != "1.0.0" || rec["commit"] != commit || rec["source"] != c.src.URL {
		t.Fatal(rec)
	}
	if len(listDir(c.w.Bin)) != 0 { // installed, not on: nothing applied
		t.Fatal(listDir(c.w.Bin))
	}
	if len(c.config().Plugins.On) != 0 {
		t.Fatal(c.config().Plugins.On)
	}
}

func TestAMovedTagIsRefused(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	first := c.commitOf("1.0.0") // the commit is pinned here
	c.src.Write("bin/tg-hello", "#!/bin/sh\necho moved\n", 0o755)
	plugintest.Git(t, c.src.Dir, "commit", "-q", "-am", "moved")
	plugintest.Git(t, c.src.Dir, "tag", "-f", "hello/v1.0.0") // the tag now points elsewhere
	moved := plugintest.Git(t, c.src.Dir, "rev-parse", "HEAD")
	for _, commit := range []string{first, moved} {
		c.mustOp("plugins_install", "id", "hello", "source", c.src.URL, "version", "1.0.0", "commit", commit)
		if !strings.Contains(c.jobError(), "a moved tag is refused") {
			t.Fatal(c.jobError())
		}
	}
	if exists(filepath.Join(c.w.Root, "hello", "1.0.0")) {
		t.Fatal("installed")
	}
	c.mustOp("plugins_check")
	if c.versions()[0]["moved"] != true {
		t.Fatal(c.versions())
	}
}

// An install carries the commit the admin saw; any other commit is refused.
func TestTheReviewedCommitMustStillBeTheTags(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	c.mustOp("plugins_install", "id", "hello", "source", c.src.URL, "version", "1.0.0", "commit", strings.Repeat("a", 40))
	if !strings.Contains(c.jobError(), "not aaaaaaaaaaaa, the one shown") {
		t.Fatal(c.jobError())
	}
	if exists(filepath.Join(c.w.Root, "hello")) {
		t.Fatal("installed")
	}
	c.refusedOp("names the commit", "plugins_install", "id", "hello", "source", c.src.URL, "version", "1.0.0")
}

// The catalog's folder for an id is pinned at first sight: tags under a new folder don't
// start new pins.
func TestAPluginMovedToAnotherFolderIsRefused(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	c.commitOf("1.0.0")
	os.WriteFile(filepath.Join(c.src.Dir, "catalog.toml"), []byte("[[plugin]]\nid = \"hello\"\nname = \"Hello\"\n"+
		"description = \"x\"\npath = \"hello2\"\n"), 0o644)
	copyTree(t, filepath.Join(c.src.Dir, "hello"), filepath.Join(c.src.Dir, "hello2"))
	plugintest.Git(t, c.src.Dir, "add", "-A")
	plugintest.Git(t, c.src.Dir, "commit", "-q", "-m", "moved folder")
	plugintest.Git(t, c.src.Dir, "tag", "hello2/v1.0.0")
	c.mustOp("plugins_check")
	p := c.plugin0()
	if p["path_moved"] != true {
		t.Fatal(p)
	}
	for _, v := range c.versions() {
		if v["moved"] != true {
			t.Fatal(v)
		}
	}
	c.mustOp("plugins_install", "id", "hello", "source", c.src.URL, "version", "1.0.0",
		"commit", plugintest.Git(t, c.src.Dir, "rev-parse", "HEAD"))
	if !strings.Contains(c.jobError(), "a moved plugin is refused") {
		t.Fatal(c.jobError())
	}
}

func copyTree(t *testing.T, from, to string) {
	filepath.Walk(from, func(p string, info os.FileInfo, err error) error {
		rel, _ := filepath.Rel(from, p)
		target := filepath.Join(to, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		b, _ := os.ReadFile(p)
		return os.WriteFile(target, b, info.Mode().Perm())
	})
}

// plugins.json that can't be read: refused, never pinned again from scratch.
func TestAnUnreadableRecordRefusesEverything(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	commit := c.commitOf("1.0.0")
	os.WriteFile(c.w.State, []byte("{not json"), 0o644)
	c.mustOp("plugins_install", "id", "hello", "source", c.src.URL, "version", "1.0.0", "commit", commit)
	if !strings.Contains(c.jobError(), "isn't valid") {
		t.Fatal(c.jobError())
	}
	c.refusedOp("isn't valid", "plugins_list")
	if b, _ := os.ReadFile(c.w.State); string(b) != "{not json" {
		t.Fatal(string(b))
	}
	if !reflect.DeepEqual(plugins.ReadStateOrEmpty(c.w.State), plugins.EmptyState()) {
		t.Fatal("not empty")
	}
}

func TestOneSourceOneSpelling(t *testing.T) {
	c := newCase(t)
	r := c.mustOp("plugins_sources", "sources", []any{"https://GitHub.com/treehousetim/tinyguy-plugins.git", c.src.URL + "/"})
	if !reflect.DeepEqual(r["sources"], []any{config.BuiltinPluginSource, c.src.URL}) {
		t.Fatal(r)
	}
	if _, err := c.op("plugins_sources", "sources", []any{config.BuiltinPluginSource, config.BuiltinPluginSource + ".git"}); err == nil {
		t.Fatal("not refused")
	}
}

func TestSourceLimits(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	srcErr := func() string { return c.index()["sources"].([]any)[0].(map[string]any)["error"].(string) }
	old := pluginstore.MaxTags
	pluginstore.MaxTags = 0
	c.mustOp("plugins_check")
	pluginstore.MaxTags = old
	if !strings.Contains(srcErr(), "more than 0 tags") {
		t.Fatal(srcErr())
	}
	oldC := pluginstore.MaxCache
	pluginstore.MaxCache = 10
	c.mustOp("plugins_check")
	pluginstore.MaxCache = oldC
	if !strings.Contains(srcErr(), "larger than 0 MB") {
		t.Fatal(srcErr())
	}
	if exists(pluginstore.CacheDir(c.src.URL, c.w.Cache)) {
		t.Fatal("the cache stayed")
	}
	c.mustOp("plugins_check")
	if info, _ := os.Stat(c.w.Cache); info.Mode().Perm() != 0o700 {
		t.Fatal(info.Mode())
	}
}

func TestAFileSourceOthersCanChangeIsRefused(t *testing.T) {
	c := newCase(t)
	os.Chmod(c.src.Dir, 0o777)
	c.mustOp("plugins_check")
	if e := c.index()["sources"].([]any)[0].(map[string]any)["error"].(string); !strings.Contains(e, "writable by no one else") {
		t.Fatal(e)
	}
	os.Chmod(c.src.Dir, 0o755)
	pluginstore.TrustedOwners = map[int]bool{0: true}
	c.refusedOp("must belong to root", "plugins_sources", "sources", []any{c.src.URL})
}

func TestAManifestTooDeepForTheParserIsReported(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "a = "+strings.Repeat("[", 5000)+strings.Repeat("]", 5000)+"\n", nil)
	c.mustOp("plugins_check")
	if c.jobError() != "" || c.job()["running"] != false {
		t.Fatal(c.job())
	}
	if e := c.versions()[0]["error"].(string); !strings.Contains(e, "isn't valid TOML") {
		t.Fatal(e)
	}
}

func TestALinkInThePluginIsRefused(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	os.Symlink("/etc/passwd", filepath.Join(c.src.Dir, "hello", "panel", "passwd.html"))
	c.src.Write("plugin.toml", plugintest.Manifest("1.0.1", ""), 0o644)
	plugintest.Git(t, c.src.Dir, "add", "-A")
	plugintest.Git(t, c.src.Dir, "commit", "-q", "-m", "a link")
	plugintest.Git(t, c.src.Dir, "tag", "hello/v1.0.1")
	c.mustOp("plugins_install", "id", "hello", "source", c.src.URL, "version", "1.0.1", "commit", c.commitOf("1.0.1"))
	if !strings.Contains(c.jobError(), "only plain files and folders") {
		t.Fatal(c.jobError())
	}
	if exists(filepath.Join(c.w.Root, "hello", "1.0.1")) {
		t.Fatal("installed")
	}
}

func TestStoreRefusals(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	for _, kw := range [][]any{{"id", "hello", "source", "https://example.com/other.git", "version", "1.0.0"},
		{"id", "hello", "source", c.src.URL, "version", "1.0"},
		{"id", "../hello", "source", c.src.URL, "version", "1.0.0"},
		{"id", []any{"hello"}, "source", c.src.URL, "version", "1.0.0"}} {
		if _, err := c.op("plugins_install", kw...); err == nil {
			t.Error("not refused", kw)
		}
	}
	for _, who := range []map[string]any{{"actor": "pat@example.com", "role": "member"}, {"actor": "", "role": "admin"}} {
		for _, op := range []string{"plugins_list", "plugins_install", "plugins_check", "plugins_on", "plugins_remove",
			"plugins_update", "plugins_settings", "plugins_sources"} {
			req := helper.Request{"op": op, "id": "hello", "source": c.src.URL, "version": "1.0.0"}
			for k, v := range who {
				req[k] = v
			}
			if _, err := c.handle(req); err == nil {
				t.Error("not refused", op, who)
			}
		}
	}
	c.mustOp("plugins_install", "id", "hello", "source", c.src.URL, "version", "2.0.0", "commit", strings.Repeat("0", 40))
	if !strings.Contains(c.jobError(), "no tag hello/v2.0.0") {
		t.Fatal(c.jobError())
	}
	c.refusedOp("isn't installed", "plugins_on", "id", "hello", "on", true)
}

func TestTooNewAPluginIsRefused(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", strings.Replace(plugintest.Manifest("", ""), `">=0.18.0"`, `">=0.99.0"`, 1), nil)
	c.mustOp("plugins_install", "id", "hello", "source", c.src.URL, "version", "1.0.0", "commit", c.commitOf("1.0.0"))
	if !strings.Contains(c.jobError(), "needs Tiny Guy 0.99.0 or newer") {
		t.Fatal(c.jobError())
	}
}

func TestUpdateKeepsThePreviousUntilItApplies(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	c.install("1.0.0", true)
	c.src.Release("1.1.0", "", nil)
	commit := c.commitOf("1.1.0")
	want := []any{map[string]any{"id": "hello", "name": "Hello", "installed": "1.0.0", "newest": "1.1.0", "commit": commit}}
	if got := c.mustOp("plugins_list")["updates"]; !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if _, err := c.op("plugins_update", "id", "hello"); err == nil {
		t.Fatal("an update without the version and commit")
	}
	c.mustOp("plugins_update", "id", "hello", "version", "1.1.0", "commit", strings.Repeat("b", 40))
	if !strings.Contains(c.jobError(), "review it again") {
		t.Fatal(c.jobError())
	}
	c.mustOp("plugins_update", "id", "hello", "version", "1.1.0", "commit", commit)
	c.jobOK()
	if c.readlink(filepath.Join(c.w.Root, "hello", "current")) != "1.1.0" {
		t.Fatal("current")
	}
	if exists(filepath.Join(c.w.Root, "hello", "1.0.0")) { // applied: the previous one went
		t.Fatal("the previous version stayed")
	}
	if _, ok := c.state().Installed("hello")["previous"]; ok {
		t.Fatal("previous")
	}
}

func TestAFailedUpdateRollsBack(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	c.install("1.0.0", true)
	c.src.Release("1.1.0", plugintest.Manifest("1.1.0", `"tg-hello", "tg-hi", "tg-new"`), map[string]string{"bin/tg-new": "#!/bin/sh\n"})
	os.Chmod(filepath.Join(c.src.Dir, "hello", "bin", "tg-new"), 0o755)
	plugintest.Git(t, c.src.Dir, "commit", "-q", "-am", "exec")
	plugintest.Git(t, c.src.Dir, "tag", "-f", "hello/v1.1.0")
	os.WriteFile(filepath.Join(c.w.Bin, "tg-new"), []byte("someone else's\n"), 0o644) // the new command's name is taken
	c.mustOp("plugins_install", "id", "hello", "source", c.src.URL, "version", "1.1.0", "commit", c.commitOf("1.1.0"))
	e := c.jobError()
	if !strings.Contains(e, "1.0.0 is back in use") || !strings.Contains(e, "is already there") {
		t.Fatal(e)
	}
	if c.readlink(filepath.Join(c.w.Root, "hello", "current")) != "1.0.0" || c.state().Installed("hello")["version"] != "1.0.0" {
		t.Fatal("not rolled back")
	}
	if info, err := os.Stat(filepath.Join(c.w.Root, "hello", "1.0.0")); err != nil || !info.IsDir() {
		t.Fatal(err)
	}
	if c.readlink(filepath.Join(c.w.Bin, "tg-hello")) != filepath.Join(c.w.Root, "hello", "current", "bin", "tg-hello") {
		t.Fatal(c.readlink(filepath.Join(c.w.Bin, "tg-hello")))
	}
	if b, _ := os.ReadFile(filepath.Join(c.w.Bin, "tg-new")); string(b) != "someone else's\n" {
		t.Fatal(string(b))
	}
}

func TestInstallingAnOlderVersionKeepsTheNewerUntilApplied(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	c.src.Release("1.1.0", "", nil)
	c.install("1.1.0", false)
	c.install("1.0.0", false)
	if c.readlink(filepath.Join(c.w.Root, "hello", "current")) != "1.0.0" {
		t.Fatal("current")
	}
	if plugins.AsMap(c.state().Installed("hello")["previous"])["version"] != "1.1.0" {
		t.Fatal(c.state().Installed("hello"))
	}
	if !exists(filepath.Join(c.w.Root, "hello", "1.1.0")) { // off: kept until turned on
		t.Fatal("1.1.0 went")
	}
	c.mustOp("plugins_on", "id", "hello", "on", true)
	if exists(filepath.Join(c.w.Root, "hello", "1.1.0")) {
		t.Fatal("1.1.0 stayed")
	}
}

func TestRemove(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	c.install("1.0.0", true)
	c.mustOp("plugins_remove", "id", "hello")
	c.jobOK()
	if exists(filepath.Join(c.w.Root, "hello")) || len(listDir(c.w.Bin)) != 0 || len(c.homeFiles()) != 0 {
		t.Fatal("left behind", listDir(c.w.Bin), c.homeFiles())
	}
	if st := c.state(); len(st["installed"]) != 0 || len(st["agent_paths"]) != 0 {
		t.Fatal(st)
	}
	if len(c.config().Plugins.On) != 0 {
		t.Fatal(c.config().Plugins.On)
	}
}

func TestSources(t *testing.T) {
	c := newCase(t)
	c.src.Release("1.0.0", "", nil)
	r := c.mustOp("plugins_sources", "sources", []any{c.src.URL, config.BuiltinPluginSource})
	if r["changed"] != true {
		t.Fatal(r)
	}
	if got := c.config().Plugins.Sources; !reflect.DeepEqual(got, []string{c.src.URL, config.BuiltinPluginSource}) {
		t.Fatal(got)
	}
	if !exists(c.conf + ".bak") {
		t.Fatal("no config.toml.bak")
	}
	for _, bad := range []any{[]any{"ssh://x/y"}, "x", []any{c.src.URL, c.src.URL}} {
		if _, err := c.op("plugins_sources", "sources", bad); err == nil {
			t.Error("not refused", bad)
		}
	}
	c.install("1.0.0", false)
	c.refusedOp("remove that plugin first", "plugins_sources", "sources", []any{config.BuiltinPluginSource})
}

// The config's writes hold the config lock (.config.lock beside config.toml).
func TestConfigWritesHoldTheConfigLock(t *testing.T) {
	c := newCase(t)
	c.mustOp("plugins_sources", "sources", []any{c.src.URL})
	if !exists(filepath.Join(filepath.Dir(c.conf), ".config.lock")) {
		t.Fatal("no lock")
	}
}
