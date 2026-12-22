package copies

// Removing your own copy, and cleanup (tests/test_cleanup.py): the mark and Keep, the
// cleanup run with a fake docker, the recheck, leftovers, port slots, removed catalog
// entries, and the settings operations. The other sections' files (serve.json,
// options.json, the token and secret files) are stood in for here with plain JSON files.
//
// Not here: test_dashboard_state_shows_the_date and DashboardTests (the dashboard's state
// and routes: the dashboard-server unit); the slot reuse half of
// test_slot_release_frees_the_slot_for_the_next_copy (_slot is the helper-sites unit's).

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/cleanup"
	"github.com/treehousetim/tinyguy/internal/cleanup/cleanuptest"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/sites"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/users"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	code := m.Run()
	done()
	os.Exit(code)
}

type fixture struct {
	t                  *testing.T
	root, ld, cd       string
	serveDB, optionsDB string
	h                  *helper.Helper
	fakes              *cleanuptest.Fakes
	audits             []string
	asUser             [][]string
	rootSystemctl      [][]string
	exists             func(string) bool
}

func readDict(path string) helper.Dict {
	b, err := os.ReadFile(path)
	if err != nil {
		return helper.Dict{}
	}
	return helper.DecodeDict(b)
}

func writeDict(path string, d any) error {
	return os.WriteFile(path, []byte(pyjson.String(d)), 0o644)
}

// set replaces a package variable for this test.
func set[T any](t *testing.T, p *T, v T) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, fakes: cleanuptest.NewFakes(t)}
	cleanuptest.ServeFakes(t)
	root := t.TempDir()
	f.root, f.ld, f.cd = root, filepath.Join(root, "lists"), filepath.Join(root, "catalog.d")
	os.WriteFile(filepath.Join(root, "m.toml"), []byte("domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n"), 0o644)
	reg := &users.Registry{Path: filepath.Join(root, "users.json"), Users: []*users.User{
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"},
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	h := helper.New()
	h.LoadConfig = func() (*config.Config, error) {
		return config.LoadWith(config.LoadOptions{Path: filepath.Join(root, "m.toml"), CatalogD: f.cd})
	}
	h.RegistryPath, h.ListsDir, h.CatalogD = reg.Path, f.ld, f.cd
	h.HomeOf = func(unix string) (string, error) { return filepath.Join(root, "home-"+unix), nil }
	h.CleanupSettings, h.CleanupLast = filepath.Join(root, "cleanup.json"), filepath.Join(root, "cleanup-last.json")
	f.h = h
	f.serveDB, f.optionsDB = filepath.Join(root, "serve.json"), filepath.Join(root, "options.json")
	f.exists = func(string) bool { return true }

	set(t, &person.RunAs, person.Inline)
	set(t, &person.AsUser, func(unix string, args []string, o person.Opts) (person.Result, error) {
		f.asUser = append(f.asUser, args)
		return person.Result{Args: args}, nil
	})
	t.Cleanup(audit.Capture(func(line string) { f.audits = append(f.audits, line) }))
	set(t, &accountExists, func(u string) bool { return f.exists(u) })
	set(t, &serveDB, func(*helper.Helper) (helper.Dict, error) {
		d := readDict(f.serveDB)
		for _, k := range []string{"slots", "sites"} {
			if _, ok := d[k].(map[string]any); !ok {
				d[k] = map[string]any{}
			}
		}
		return d, nil
	})
	set(t, &saveServeDB, func(_ *helper.Helper, d helper.Dict) error { return writeDict(f.serveDB, d) })
	set(t, &writeRoutes, func(*helper.Helper, *config.Config, helper.Dict) error { return nil })
	set(t, &loadOptions, func(*helper.Helper) (helper.Dict, error) {
		d := readDict(f.optionsDB)
		for _, k := range []string{"repo", "branch", "copy"} {
			if _, ok := d[k].(map[string]any); !ok {
				d[k] = map[string]any{}
			}
		}
		return d, nil
	})
	set(t, &saveOptions, func(_ *helper.Helper, d helper.Dict) error { return writeDict(f.optionsDB, d) })
	set(t, &linger, func(*helper.Helper, *users.User) error { return nil })
	set(t, &systemctl, func(_ time.Duration, args ...string) int {
		f.rootSystemctl = append(f.rootSystemctl, args)
		return 3
	})
	return f
}

func (f *fixture) home(unix string) string { return filepath.Join(f.root, "home-"+unix) }

func (f *fixture) list(unix string) lists.PersonalList {
	l, err := lists.Load(unix, f.ld)
	if err != nil {
		f.t.Fatal(err)
	}
	return l
}

func (f *fixture) save(l lists.PersonalList, err error) {
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := lists.Save(l, f.ld); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) copy(name string, removedAt int64, files map[string]string) string {
	c := cleanuptest.PushedClone(f.t, filepath.Join(f.home("pat"), "projects"), name, files)
	l, err := f.list("pat").WithCopy(config.Project{Name: name, Repo: "O/web", Label: name, Origin: "catalog"})
	f.save(l, err)
	if removedAt != 0 {
		f.save(f.list("pat").WithRemoved(name, removedAt))
	}
	return c
}

func (f *fixture) state(name string) string {
	sd := filepath.Join(f.home("pat"), ".config", "tinyguy", "serve", name)
	cleanuptest.Write(f.t, filepath.Join(sd, "seeded"), "seed\n")
	cleanuptest.Write(f.t, filepath.Join(sd, "options.env"), "A=1\n")
	return sd
}

func (f *fixture) settings(on bool, days int) {
	if err := cleanup.WriteSettings(cleanup.Settings{On: on, GraceDays: days}, f.h.CleanupSettings); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) serve(d any) { writeDict(f.serveDB, d) }

func (f *fixture) handle(req helper.Request) (map[string]any, error) {
	r, err := f.h.Handle(req)
	if err != nil {
		return nil, err
	}
	b := pyjson.MustDumps(r, pyjson.Default)
	return helper.DecodeDict(b), nil
}

func (f *fixture) ask(op, name string, kv ...any) (map[string]any, error) {
	req := helper.Request{"op": op, "login": "pat@example.com", "name": name}
	for i := 0; i+1 < len(kv); i += 2 {
		req[kv[i].(string)] = kv[i+1]
	}
	return f.handle(req)
}

func (f *fixture) sweep(kv ...any) map[string]any {
	req := helper.Request{"op": "cleanup_run", "actor": "alice@example.com", "role": "admin"}
	for i := 0; i+1 < len(kv); i += 2 {
		req[kv[i].(string)] = kv[i+1]
	}
	r, err := f.handle(req)
	if err != nil {
		f.t.Fatal(err)
	}
	return r["report"].(map[string]any)
}

func (f *fixture) audited(action string) bool {
	for _, a := range f.audits {
		if strings.HasPrefix(a, action+" ") {
			return true
		}
	}
	return false
}

func num(v any) int64 {
	n, _ := helper.AsInt(v)
	return n
}

func js(v any) string { return pyjson.String(v) }

func items(v any, key string) []string {
	var out []string
	for _, x := range v.([]any) {
		m := x.(map[string]any)
		out = append(out, pyjson.String(m["account"])+"/"+m[key].(string))
	}
	return out
}

// ---------------------------------------------------------------- the mark and Keep

func TestRemoveMarksAndStopsTheSite(t *testing.T) {
	f := newFixture(t)
	f.copy("web", 0, nil)
	f.serve(map[string]any{"slots": map[string]any{"pat": map[string]any{"web": 0, "api": 1}},
		"sites": map[string]any{"web-pat": map[string]any{"unix": "pat", "copy": "web", "port": 20000},
			"api-pat": map[string]any{"unix": "pat", "copy": "api", "port": 20010}}})
	f.settings(true, 7)
	before := time.Now().Unix()
	r, err := f.ask("copy_remove", "web")
	if err != nil || r["ok"] != true {
		t.Fatal(r, err)
	}
	p, _ := f.list("pat").Copy("web")
	if p.RemovedAt < before {
		t.Fatal(p)
	}
	c := r["cleanup"].(map[string]any)
	if num(c["delete_on"]) != cleanup.DeleteOn(p.RemovedAt, cleanup.ReadSettings(f.h.CleanupSettings)) ||
		num(c["delete_on"])-p.RemovedAt < 7*86400 {
		t.Fatal(c)
	}
	db := readDict(f.serveDB)
	if js(db["sites"]) != `{"api-pat": {"copy": "api", "port": 20010, "unix": "pat"}}` { // its route is off
		t.Fatal(js(db))
	}
	if js(db["slots"]) != `{"pat": {"api": 1, "web": 0}}` { // its slot stays until cleanup
		t.Fatal(js(db))
	}
	want := []string{"bash", "-c", sites.ServeSwitch, "serve", "web", "off"}
	found := false
	for _, a := range f.asUser {
		found = found || reflect.DeepEqual(a, want)
	}
	if !found {
		t.Fatal(f.asUser)
	}
	if _, err := os.Stat(filepath.Join(f.home("pat"), "projects", "web")); err != nil { // nothing deleted yet
		t.Fatal(err)
	}
	if !strings.HasPrefix(f.audits[len(f.audits)-1], "copy-remove ") {
		t.Fatal(f.audits)
	}
	// the list file carries the mark
	raw := readDict(filepath.Join(f.ld, "pat.json"))
	if _, has := raw["copies"].([]any)[0].(map[string]any)["removed_at"]; !has {
		t.Fatal(js(raw))
	}
}

func TestRemoveIsRefusedWhileWorkWouldBeLost(t *testing.T) {
	f := newFixture(t)
	c := f.copy("web", 0, nil)
	cleanuptest.Write(t, filepath.Join(c, "draft.txt"), "unsaved\n")
	r, err := f.ask("copy_remove", "web")
	if err != nil || r["ok"] != false || r["blocked"] != true {
		t.Fatal(r, err)
	}
	if p, _ := f.list("pat").Copy("web"); p.RemovedAt != 0 {
		t.Fatal(p)
	}
	d, err := f.ask("copy_check", "web")
	if err != nil || d["blocked"] != true {
		t.Fatal(d, err)
	}
	copy := d["copies"].([]any)[0].(map[string]any)
	if copy["working"].(map[string]any)["files"].([]any)[0].(map[string]any)["path"] != "draft.txt" || copy["name"] != "web" {
		t.Fatal(js(d))
	}
	diff, err := f.ask("copy_diff", "web", "kind", "working", "ref", "", "path", "draft.txt")
	if err != nil || !strings.Contains(diff["diff"].(string), "+unsaved") {
		t.Fatal(diff, err)
	}
	b, err := f.ask("copy_blockers", "web")
	if err != nil || js(b) != `{"blocked": true, "branches": {}, "exists": true, "git": true, "ok": true, "stash": 0, "working": 1}` {
		t.Fatal(js(b), err)
	}
}

func TestCheckFilesAndDiffsAreTheOwnersOnly(t *testing.T) {
	f := newFixture(t)
	f.copy("web", 0, nil)
	if _, err := f.handle(helper.Request{"op": "copy_check", "login": "alice@example.com", "name": "web"}); !refused.Is(err) {
		t.Fatal(err)
	}
	if _, err := f.ask("copy_files", "web", "kind", "commit", "ref", "--all"); !refused.Is(err) || err.Error() != `'--all' isn't a commit` {
		t.Fatal(err)
	}
	if _, err := f.ask("copy_files", "web", "kind", "working", "ref", ""); !refused.Is(err) || err.Error() != "kind must be commit or stash" {
		t.Fatal(err)
	}
}

func TestACopyInAGroupOrNotCloned(t *testing.T) {
	f := newFixture(t)
	f.copy("web", 0, nil)
	f.copy("api", 0, nil)
	l := f.list("pat")
	web, _ := l.Copy("web")
	api, _ := l.Copy("api")
	f.save(l.WithGroup(config.Workspace{Name: "shop", Label: "Shop", Members: []config.Project{web, api}}, ""))
	if _, err := f.ask("copy_remove", "web"); !refused.Is(err) || !strings.Contains(err.Error(), "group") {
		t.Fatal(err)
	}
	f.save(f.list("pat").WithCopy(config.Project{Name: "later", Repo: "O/web", Label: "later"}))
	if _, err := f.ask("copy_remove", "later"); !refused.Is(err) || !strings.Contains(err.Error(), "Remove from my list") {
		t.Fatal(err)
	}
}

func TestKeepUnmarks(t *testing.T) {
	f := newFixture(t)
	f.copy("web", 1000, nil)
	if _, err := f.ask("serve", "web", "on", "on"); err != nil && !strings.Contains(err.Error(), "Keep") {
		t.Fatal(err)
	}
	if _, err := f.ask("git_status", "web"); !refused.Is(err) || err.Error() != "web is removed: Keep it first" {
		t.Fatal(err)
	}
	if r, err := f.ask("copy_keep", "web"); err != nil || r["ok"] != true {
		t.Fatal(r, err)
	}
	if p, _ := f.list("pat").Copy("web"); p.RemovedAt != 0 {
		t.Fatal(p)
	}
	raw := readDict(filepath.Join(f.ld, "pat.json"))
	if _, has := raw["copies"].([]any)[0].(map[string]any)["removed_at"]; has {
		t.Fatal(js(raw))
	}
}

// ---------------------------------------------------------------- the cleanup run

func TestAMarkedCopyPastItsGracePeriodIsDeleted(t *testing.T) {
	f := newFixture(t)
	f.settings(true, 7)
	f.copy("web", time.Now().Unix()-9*86400, map[string]string{"compose.yml": "services:\n  app:\n    image: busybox\n"})
	f.copy("api", 0, nil)
	sd := f.state("web")
	f.fakes.Volumes(map[string][]string{"web": {"web_db", "web_cache"}, "api": {"api_db"}})
	f.serve(map[string]any{"slots": map[string]any{"pat": map[string]any{"web": 0, "api": 1}},
		"sites": map[string]any{"api-pat": map[string]any{"unix": "pat", "copy": "api", "port": 1}}})
	writeDict(f.optionsDB, map[string]any{"repo": map[string]any{"O/web": map[string]any{"A": "1"}}, "branch": map[string]any{},
		"copy": map[string]any{"pat": map[string]any{"web": map[string]any{"X": "1"}, "api": map[string]any{"Y": "2"}}}})
	r := f.sweep()
	if got := items(r["removed"], "copy"); !reflect.DeepEqual(got, []string{`"pat"/web`}) {
		t.Fatal(js(r))
	}
	if _, err := os.Stat(filepath.Join(f.home("pat"), "projects", "web")); !os.IsNotExist(err) {
		t.Fatal("web is there")
	}
	if _, err := os.Stat(sd); !os.IsNotExist(err) { // the seed marker and options.env with it
		t.Fatal("its state folder is there")
	}
	if _, err := os.Stat(filepath.Join(f.home("pat"), "projects", "api")); err != nil {
		t.Fatal(err)
	}
	if names := f.list("pat").Names(); len(names) != 1 || !names["api"] {
		t.Fatal(names)
	}
	log := f.fakes.Log()
	if !strings.Contains(log, "compose --project-name web down -v --remove-orphans") || strings.Contains(log, "--project-name api") {
		t.Fatal(log)
	}
	if got := f.fakes.VolumesLeft(); !reflect.DeepEqual(got, map[string][]string{"web": {}, "api": {"api_db"}}) {
		t.Fatal(got)
	}
	if db := readDict(f.serveDB); js(db["slots"]) != `{"pat": {"api": 1}}` { // web's slot released
		t.Fatal(js(db))
	}
	o := readDict(f.optionsDB)
	if js(o["copy"]) != `{"pat": {"api": {"Y": "2"}}}` || js(o["repo"]) != `{"O/web": {"A": "1"}}` { // the repository's values stay
		t.Fatal(js(o))
	}
	if !f.audited("cleanup") {
		t.Fatal(f.audits)
	}
	last := cleanup.ReadLast(f.h.CleanupLast)
	if last["removed"].([]any)[0].(map[string]any)["copy"] != "web" {
		t.Fatal(js(last))
	}
	if !strings.Contains(f.fakes.Systemctl(), "disable --now tinyguy-serve@web.service") {
		t.Fatal(f.fakes.Systemctl())
	}
	stopped := false
	for _, a := range f.rootSystemctl {
		stopped = stopped || reflect.DeepEqual(a, []string{"stop", "tinyguy-clone-pat_web.service"})
	}
	if !stopped {
		t.Fatal(f.rootSystemctl)
	}
}

func TestNotYetDueWaits(t *testing.T) {
	f := newFixture(t)
	f.settings(true, 7)
	f.copy("web", time.Now().Unix()-2*86400, nil)
	r := f.sweep()
	if len(r["removed"].([]any)) != 0 || r["waiting"].([]any)[0].(map[string]any)["copy"] != "web" {
		t.Fatal(js(r))
	}
	if _, err := os.Stat(filepath.Join(f.home("pat"), "projects", "web")); err != nil {
		t.Fatal(err)
	}
	if f.fakes.Log() != "" {
		t.Fatal(f.fakes.Log())
	}
}

func TestWorkThatAppearedUnmarksTheCopy(t *testing.T) {
	f := newFixture(t)
	f.settings(true, 1)
	c := f.copy("web", time.Now().Unix()-5*86400, nil)
	cleanuptest.Write(t, filepath.Join(c, "README.md"), "edited after removing\n")
	cleanuptest.Git(t, c, "commit", "-qam", "late commit")
	f.fakes.Volumes(map[string][]string{"web": {"web_db"}})
	r := f.sweep()
	kept := r["kept"].([]any)
	if len(kept) != 1 || kept[0].(map[string]any)["copy"] != "web" ||
		!strings.Contains(kept[0].(map[string]any)["reason"].(string), "1 commits on main") {
		t.Fatal(js(r))
	}
	if p, _ := f.list("pat").Copy("web"); p.RemovedAt != 0 {
		t.Fatal(p)
	}
	if _, err := os.Stat(c); err != nil {
		t.Fatal(err)
	}
	if got := f.fakes.VolumesLeft(); !reflect.DeepEqual(got, map[string][]string{"web": {"web_db"}}) {
		t.Fatal(got)
	}
	if !f.audited("cleanup-keep") {
		t.Fatal(f.audits)
	}
}

func TestScheduledRunsOnlyFromRootAndWhileOn(t *testing.T) {
	f := newFixture(t)
	f.copy("web", 1, nil)
	if _, err := f.handle(helper.Request{"op": "cleanup_run", "scheduled": true, "_peer_uid": 1001}); !refused.Is(err) {
		t.Fatal(err)
	}
	f.settings(false, 7)
	r, err := f.handle(helper.Request{"op": "cleanup_run", "scheduled": true, "_peer_uid": 0})
	if err != nil || r["report"].(map[string]any)["off"] != true {
		t.Fatal(r, err)
	}
	if _, err := os.Stat(filepath.Join(f.home("pat"), "projects", "web")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.handle(helper.Request{"op": "cleanup_run", "actor": "pat@example.com", "role": "member"}); !refused.Is(err) {
		t.Fatal(err)
	}
	// Run cleanup now (an admin) runs while it is off too
	if got := items(f.sweep()["removed"], "copy"); !reflect.DeepEqual(got, []string{`"pat"/web`}) {
		t.Fatal(got)
	}
}

func TestOneRunAtATime(t *testing.T) {
	f := newFixture(t)
	cleanupLock.Lock()
	defer cleanupLock.Unlock()
	if _, err := f.handle(helper.Request{"op": "cleanup_run", "actor": "alice@example.com", "role": "admin"}); !refused.Is(err) ||
		err.Error() != "cleanup is running already" {
		t.Fatal(err)
	}
}

func TestLeftovers(t *testing.T) {
	f := newFixture(t)
	f.settings(true, 7)
	f.copy("web", 0, nil) // a copy that's there: left alone
	f.state("web")
	old := f.state("old") // its folder deleted by hand
	f.state("gone")       // on the list, not marked: stays on it
	f.state("dropped")    // on the list, marked: taken off it
	l, err := f.list("pat").WithCopy(config.Project{Name: "gone", Repo: "O/web", Label: "gone"})
	if err != nil {
		t.Fatal(err)
	}
	l, err = l.WithCopy(config.Project{Name: "dropped", Repo: "O/web", Label: "dropped"})
	if err != nil {
		t.Fatal(err)
	}
	f.save(l.WithRemoved("dropped", time.Now().Unix()))
	f.fakes.Volumes(map[string][]string{"old": {"old_db"}, "web": {"web_db"}})
	f.serve(map[string]any{"slots": map[string]any{"pat": map[string]any{"web": 0, "old": 1, "gone": 2}, "nobody": map[string]any{"x": 0}},
		"sites": map[string]any{"old-pat": map[string]any{"unix": "pat", "copy": "old", "port": 1}}})
	f.exists = func(u string) bool { return u != "nobody" }
	r := f.sweep()
	got := items(r["leftovers"], "copy")
	sort.Strings(got)
	if !reflect.DeepEqual(got, []string{`"nobody"/x`, `"pat"/dropped`, `"pat"/gone`, `"pat"/old`}) {
		t.Fatal(js(r))
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("old's state folder is there")
	}
	if _, err := os.Stat(filepath.Join(f.home("pat"), ".config", "tinyguy", "serve", "web")); err != nil {
		t.Fatal(err)
	}
	if got := f.fakes.VolumesLeft(); !reflect.DeepEqual(got, map[string][]string{"old": {}, "web": {"web_db"}}) {
		t.Fatal(got)
	}
	if db := readDict(f.serveDB); js(db) != `{"sites": {}, "slots": {"pat": {"web": 0}}}` {
		t.Fatal(js(db))
	}
	names := f.list("pat").Names()
	if len(names) != 2 || !names["gone"] || !names["web"] {
		t.Fatal(names)
	}
}

func TestSlotReleaseFreesTheSlot(t *testing.T) {
	f := newFixture(t)
	f.serve(map[string]any{"slots": map[string]any{"pat": map[string]any{"web": 0, "api": 1, "docs": 2}}, "sites": map[string]any{}})
	done, err := release(f.h, "pat", "api")
	if err != nil || !reflect.DeepEqual(done, []string{"port slot released"}) {
		t.Fatal(done, err)
	}
	if db := readDict(f.serveDB); js(db["slots"]) != `{"pat": {"docs": 2, "web": 0}}` {
		t.Fatal(js(db))
	}
	if done, _ := release(f.h, "pat", "missing"); len(done) != 0 {
		t.Fatal(done)
	}
}

// ---------------------------------------------------------------- removed catalog entries

type tombstoneFixture struct {
	*fixture
	sdir, dop, gh string
}

func newTombstones(t *testing.T) *tombstoneFixture {
	f := &tombstoneFixture{fixture: newFixture(t)}
	os.MkdirAll(f.cd, 0o755)
	for _, repo := range []string{"O/old", "O/kept"} {
		e := config.CatalogEntry{Repo: repo, Label: "Old", AddedBy: "alice@example.com", Added: 1, RemovedAt: 2,
			RemovedBy: "alice@example.com"}
		if err := os.WriteFile(config.CatalogFile(repo, f.cd), []byte(config.CatalogTOML(e)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.save(lists.PersonalList{Unix: "pat", Copies: []config.Project{{Name: "kept", Repo: "O/kept", Label: "kept"}}}, nil)
	writeDict(f.optionsDB, map[string]any{"repo": map[string]any{"o/OLD": map[string]any{"A": "1"}, "O/kept": map[string]any{"B": "2"}},
		"branch": map[string]any{"O/old": map[string]any{"main": map[string]any{"C": "3"}}}, "copy": map[string]any{}})
	f.sdir = filepath.Join(f.root, "secrets")
	os.MkdirAll(filepath.Join(f.sdir, "shared"), 0o755)
	os.MkdirAll(filepath.Join(f.sdir, "people"), 0o755)
	cleanuptest.Write(t, filepath.Join(f.sdir, "shared", "O__old.json"), `{"K": {"value": "v"}}`)
	writeDict(filepath.Join(f.sdir, "people", "pat.json"), map[string]any{"O/old": map[string]any{"K": map[string]any{"value": "p"}},
		"O/kept": map[string]any{"K": map[string]any{"value": "q"}}})
	f.gh = filepath.Join(f.root, "github")
	os.MkdirAll(f.gh, 0o755)
	writeDict(filepath.Join(f.gh, "shared.json"), map[string]any{"aaaaaaaaaaaa": map[string]any{"name": "t", "repos": []any{"O/old", "O/kept"}}})
	f.dop = filepath.Join(f.root, "doppler")
	os.MkdirAll(f.dop, 0o755)
	writeDict(filepath.Join(f.dop, "tokens.json"), map[string]any{"t1": map[string]any{"id": "t1", "repos": []any{"o/old", "O/kept"}}})

	set(t, &tokens, func(*helper.Helper) (helper.Dict, error) { return readDict(filepath.Join(f.dop, "tokens.json")), nil })
	set(t, &saveTokens, func(_ *helper.Helper, d helper.Dict) error { return writeDict(filepath.Join(f.dop, "tokens.json"), d) })
	set(t, &ghShared, func(*helper.Helper) (helper.Dict, error) { return readDict(filepath.Join(f.gh, "shared.json")), nil })
	set(t, &ghSaveShared, func(_ *helper.Helper, d helper.Dict) error { return writeDict(filepath.Join(f.gh, "shared.json"), d) })
	set(t, &ghMeta, func(*helper.Helper, *users.User) (helper.Dict, error) { return helper.Dict{}, nil })
	set(t, &secSharedFile, func(repo string) string {
		return filepath.Join(f.sdir, "shared", strings.ReplaceAll(repo, "/", "__")+".json")
	})
	set(t, &secPeopleDir, func() string { return filepath.Join(f.sdir, "people") })
	set(t, &secRead, func(p string) helper.Dict { return readDict(p) })
	set(t, &secWrite, func(_ *helper.Helper, p string, d helper.Dict, shared bool) error { return writeDict(p, d) })
	return f
}

func TestForgottenSettings(t *testing.T) {
	f := newTombstones(t)
	r := f.sweep()
	if got := r["catalog"].([]any); len(got) != 1 || got[0].(map[string]any)["repo"] != "O/old" {
		t.Fatal(js(r))
	}
	if _, err := os.Stat(config.CatalogFile("O/old", f.cd)); !os.IsNotExist(err) { // the tombstone
		t.Fatal("O/old's catalog entry is there")
	}
	if _, err := os.Stat(config.CatalogFile("O/kept", f.cd)); err != nil { // pat still has a copy
		t.Fatal(err)
	}
	o := readDict(f.optionsDB)
	if js(o["repo"]) != `{"O/kept": {"B": "2"}}` || js(o["branch"]) != `{}` {
		t.Fatal(js(o))
	}
	if js(readDict(filepath.Join(f.dop, "tokens.json"))["t1"]) != `{"id": "t1", "repos": ["O/kept"]}` {
		t.Fatal("Doppler token")
	}
	if js(readDict(filepath.Join(f.gh, "shared.json"))["aaaaaaaaaaaa"]) != `{"name": "t", "repos": ["O/kept"]}` {
		t.Fatal("GitHub token")
	}
	if _, err := os.Stat(filepath.Join(f.sdir, "shared", "O__old.json")); !os.IsNotExist(err) {
		t.Fatal("shared secrets are there")
	}
	if js(readDict(filepath.Join(f.sdir, "people", "pat.json"))) != `{"O/kept": {"K": {"value": "q"}}}` {
		t.Fatal("pat's secrets")
	}
	if got := f.sweep()["catalog"].([]any); len(got) != 0 { // done once
		t.Fatal(got)
	}
}

func TestAListThatCantBeReadStopsIt(t *testing.T) {
	f := newTombstones(t)
	cleanuptest.Write(t, filepath.Join(f.ld, "bob.json"), "{not json")
	r := f.sweep()
	if len(r["catalog"].([]any)) != 0 {
		t.Fatal(js(r))
	}
	if _, err := os.Stat(config.CatalogFile("O/old", f.cd)); err != nil {
		t.Fatal(err)
	}
	if e := r["errors"].([]any)[0].(map[string]any)["error"].(string); !strings.Contains(e, "not cleaned") {
		t.Fatal(e)
	}
}

// ---------------------------------------------------------------- the settings operations

func TestTheSettingsOp(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "m.toml"), []byte("domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n"), 0o644)
	h := helper.New()
	h.LoadConfig = func() (*config.Config, error) {
		return config.LoadWith(config.LoadOptions{Path: filepath.Join(root, "m.toml")})
	}
	h.DryRun, h.ListsDir = true, filepath.Join(root, "lists")
	h.CleanupSettings, h.CleanupLast = filepath.Join(root, "cleanup.json"), filepath.Join(root, "last.json")
	t.Cleanup(audit.Capture(func(string) {}))
	admin := func(kv ...any) helper.Request {
		r := helper.Request{"op": "cleanup_settings", "actor": "alice@example.com", "role": "admin"}
		for i := 0; i+1 < len(kv); i += 2 {
			r[kv[i].(string)] = kv[i+1]
		}
		return r
	}
	member := admin("role", "member", "on", true)
	if _, err := h.Handle(member); !refused.Is(err) {
		t.Fatal(err)
	}
	for _, bad := range []helper.Request{admin("grace_days", json.Number("0")), admin("grace_days", json.Number("366")),
		admin("grace_days", "7"), admin("on", "true"), admin("grace_days", json.Number("7.0"))} {
		if _, err := h.Handle(bad); !refused.Is(err) {
			t.Fatal(bad, err)
		}
	}
	if _, err := os.Stat(h.CleanupSettings); !os.IsNotExist(err) {
		t.Fatal("written")
	}
	if _, err := h.Handle(admin("on", true, "grace_days", json.Number("14"))); err != nil {
		t.Fatal(err)
	}
	g, err := h.Handle(helper.Request{"op": "cleanup_get", "actor": "alice@example.com", "role": "admin"})
	if err != nil {
		t.Fatal(err)
	}
	d := helper.DecodeDict(pyjson.MustDumps(g, pyjson.Default))
	if d["on"] != true || num(d["grace_days"]) != 14 || d["changed_by"] != "alice@example.com" || js(d["waiting"]) != "[]" {
		t.Fatal(js(d))
	}
}

func TestBlockedText(t *testing.T) {
	b := cleanup.Blockers{Git: true, Working: 2, Branches: cleanup.Counts{{Name: "main", N: 1}}, Stash: 1}
	if s := BlockedText(b); s != "work appeared: 2 changed files, 1 commits on main not on GitHub, 1 stash entries" {
		t.Fatal(s)
	}
	b = cleanup.Blockers{Git: true, Worktrees: []cleanup.Worktree{{Working: 2}, {Working: 1, Commits: 3}}}
	if s := BlockedText(b); s != "work appeared: 3 changed files in its git worktrees, 3 commits in its git worktrees not on GitHub" {
		t.Fatal(s)
	}
	if s := BlockedText(cleanup.Blockers{Exists: true}); s != "work appeared: its folder isn't a git repository" {
		t.Fatal(s)
	}
}

func TestDecodeAnswerKeepsOrder(t *testing.T) {
	a, err := decodeAnswer(json.RawMessage(`{"z": 1, "a": {"y": 2, "b": 3}}`))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	out.Write(pyjson.MustDumps(a.into(helper.Ok()), pyjson.Default))
	if out.String() != `{"ok": true, "z": 1, "a": {"y": 2, "b": 3}}` {
		t.Fatal(out.String())
	}
}

// renameFixture is the fixture with the operations a rename calls recorded: the site and
// Remote Control started again, the agents' folder trust.
func renameFixture(t *testing.T) (*fixture, *[]string) {
	f := newFixture(t)
	var started []string
	op := func(_ *helper.Helper, req helper.Request) (any, error) {
		started = append(started, req.Str("op")+" "+req.Str("name")+" "+req.Str("on")+" "+req.Str("login"))
		return helper.Ok(), nil
	}
	set(t, &serveOp, op)
	set(t, &rcOp, op)
	set(t, &folderTrust, func(_ *helper.Helper, unix string, _ *config.Config, names []string) (string, error) {
		started = append(started, "trust "+unix+" "+strings.Join(names, ","))
		return "", nil
	})
	return f, &started
}

func TestRenameMovesTheCopyAndWhatIsKeptForIt(t *testing.T) {
	f, started := renameFixture(t)
	f.copy("Web_App", 0, nil)
	f.copy("api", 0, nil)
	f.state("Web_App")
	cleanuptest.Write(t, filepath.Join(f.home("pat"), ".config", "tinyguy", "rc", "Web_App"), "")
	f.serve(map[string]any{"slots": map[string]any{"pat": map[string]any{"Web_App": 3, "api": 1}},
		"sites": map[string]any{"web-app-pat": map[string]any{"unix": "pat", "copy": "Web_App", "port": 20030}}})
	writeDict(f.optionsDB, map[string]any{"copy": map[string]any{"pat": map[string]any{"Web_App": map[string]any{"MODE": "x"}}}})

	r, err := f.ask("copy_rename", "Web_App", "to", " shop ")
	if err != nil || r["ok"] != true || r["name"] != "shop" || r["site"] != "https://shop-pat.example.com" || js(r["notes"]) != "[]" {
		t.Fatal(r, err)
	}
	l := f.list("pat")
	if p, err := l.Copy("shop"); err != nil || p.Label != "shop" || p.Repo != "O/web" || l.Names()["Web_App"] {
		t.Fatal(p, err)
	}
	projects := filepath.Join(f.home("pat"), "projects")
	if _, err := os.Stat(filepath.Join(projects, "shop", ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(projects, "Web_App")); !os.IsNotExist(err) {
		t.Fatal("the folder is still there under the old name")
	}
	if _, err := os.Stat(filepath.Join(f.home("pat"), ".config", "tinyguy", "serve", "shop", "options.env")); err != nil {
		t.Fatal(err)
	}
	db := readDict(f.serveDB)
	if js(db["slots"]) != `{"pat": {"api": 1, "shop": 3}}` { // its ports stay its own
		t.Fatal(js(db))
	}
	if js(db["sites"]) != `{}` { // the old address is off (the serve operation, a stand-in here, adds the new one)
		t.Fatal(js(db))
	}
	if got := js(readDict(f.optionsDB)["copy"]); got != `{"pat": {"shop": {"MODE": "x"}}}` {
		t.Fatal(got)
	}
	want := []string{"trust pat shop", "serve shop on pat@example.com", "rc shop on pat@example.com"}
	if !reflect.DeepEqual(*started, want) {
		t.Fatal(*started)
	}
	if !f.audited("copy-rename") {
		t.Fatal(f.audits)
	}
}

func TestRenameIsRefused(t *testing.T) {
	f, started := renameFixture(t)
	f.copy("web", 0, nil)
	f.copy("api", 0, nil)
	f.copy("gone", 5, nil)
	f.copy("m1", 0, nil)
	f.copy("m2", 0, nil)
	ms := []config.Project{}
	for _, n := range []string{"m1", "m2"} {
		p, _ := f.list("pat").Copy(n)
		ms = append(ms, p)
	}
	f.save(f.list("pat").WithGroup(config.Workspace{Name: "both", Label: "Both", Members: ms}, ""))
	f.serve(map[string]any{"sites": map[string]any{"shop-pat": map[string]any{"unix": "x", "copy": "shop-pat-thing", "port": 20000}}})
	for _, c := range [][3]string{{"web", "a/b", "a name is"}, {"web", "", "a name is"}, {"web", "api", "already have a copy or group called api"},
		{"web", "both", "already have a copy or group called both"}, {"web", "API", "same address as your copy api"},
		{"gone", "x", "is removed"}, {"m1", "x", "is in the group Both"}, {"nothing", "x", "no copy called nothing"},
		{"web", "shop", "already used by x's copy"}} {
		r, err := f.ask("copy_rename", c[0], "to", c[1])
		if err == nil || !strings.Contains(err.Error(), c[2]) {
			t.Fatalf("%v: %v %v", c, r, err)
		}
	}
	if r, err := f.ask("copy_rename", "web", "to", "web"); err != nil || r["name"] != "web" { // its own name: nothing to do
		t.Fatal(r, err)
	}
	if len(*started) != 0 || len(f.asUser) != 0 || f.audited("copy-rename") {
		t.Fatal(*started, f.asUser)
	}
	if _, err := os.Stat(filepath.Join(f.home("pat"), "projects", "web", ".git")); err != nil {
		t.Fatal(err)
	}
}

func TestNote(t *testing.T) {
	f := newFixture(t)
	f.copy("web", 0, nil)
	r, err := f.ask("copy_note", "web", "note", "  Clean main  for reviews ")
	if err != nil || r["ok"] != true || r["note"] != "Clean main for reviews" {
		t.Fatal(r, err)
	}
	if p, err := f.list("pat").Copy("web"); err != nil || p.Note != "Clean main for reviews" {
		t.Fatal(p, err)
	}
	if r, err := f.ask("copy_note", "web", "note", strings.Repeat("x", 81)); err == nil {
		t.Fatal(r)
	}
	if r, err := f.ask("copy_note", "web", "note", ""); err != nil || r["note"] != "" {
		t.Fatal(r, err)
	}
	if r, err := f.ask("copy_note", "nothing", "note", "x"); err == nil {
		t.Fatal(r)
	}
}
