package projects

// tests/test_core.py's ProjectOpsTests, tests/test_lists.py's HelperListTests and
// tests/test_errors.py's helper parts: the helper's catalog and list operations, with
// `gh`/`git` (AsUser), GitHub and systemd faked.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/github"
	"github.com/treehousetim/tinyguy/internal/helper/rcclone"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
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

var repoRE = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}$`)
var ghURL = regexp.MustCompile(`^(?:https?://)?(?:www\.)?github\.com/([A-Za-z0-9-]{1,39})/([A-Za-z0-9._-]{1,100}?)(?:\.git)?/?(?:[/?#].*)?$`)
var slugBad = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// fakeRepoFrom and fakeDefaultName stand in for the GitHub section's (its own tests check
// them: test_repo_from is the github unit's).
func fakeRepoFrom(text string) string {
	t := strings.TrimSpace(text)
	if repoRE.MatchString(t) {
		return t
	}
	if m := ghURL.FindStringSubmatch(t); m != nil && m[2] != "." && m[2] != ".." {
		return m[1] + "/" + m[2]
	}
	return ""
}

func fakeDefaultName(repo, branch string) string {
	_, base, _ := strings.Cut(repo, "/")
	if branch != "" {
		base += "-" + strings.Trim(slugBad.ReplaceAllString(branch, "-"), "-.")
	}
	if len(base) > 63 {
		base = base[:63]
	}
	base = strings.TrimRight(base, "-.")
	if base == "" {
		return "project"
	}
	return base
}

type fx struct {
	t        *testing.T
	root     string
	h        *helper.Helper
	calls    [][]string // AsUser: the account, then the command
	readers  []string   // who GitHub was asked as
	readable map[string]string
	audits   []string
	runs     [][]string // root's commands (rcclone.Run)
	active   bool       // systemctl is-active answers yes
	clones   [][3]string
	fakeGive bool
	created  []string // repositories made on GitHub: who, the name, private, the description
}

func setup(t *testing.T) *fx {
	f := &fx{t: t, root: t.TempDir(),
		readable: map[string]string{"example-org/web": "example-org/web", "alice/blog": "alice/blog", "other/app": "Other/App"}}
	root := f.root
	os.WriteFile(filepath.Join(root, "m.toml"), []byte("domain = \"example.com\"\nusers = true\nadmin_account = \"tinyguy\"\n"), 0o644)
	var pw, gr strings.Builder
	for i, n := range []string{"alice", "pat", "bob", "tinyguy"} {
		fmt.Fprintf(&pw, "%s:x:%d:%d::%s:/bin/bash\n", n, 1001+i, 1001+i, filepath.Join(root, "home-"+n))
		fmt.Fprintf(&gr, "%s:x:%d:\n", n, 1001+i)
	}
	os.WriteFile(filepath.Join(root, "passwd"), []byte(pw.String()), 0o644)
	os.WriteFile(filepath.Join(root, "group"), []byte(gr.String()), 0o644)
	restore := saveSeams()
	t.Cleanup(restore)
	pwd.PasswdFile, pwd.GroupFile = filepath.Join(root, "passwd"), filepath.Join(root, "group")
	reg := &users.Registry{Path: filepath.Join(root, "users.json"), Users: []*users.User{
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"},
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"},
		{Login: "bob@example.com", Unix: "bob", Role: "member", Status: "active"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	cd := filepath.Join(root, "catalog.d")
	h := helper.New()
	h.LoadConfig = func() (*config.Config, error) {
		return config.LoadWith(config.LoadOptions{Path: filepath.Join(root, "m.toml"), CatalogD: cd,
			CatalogGroupsD: filepath.Join(root, "catalog-groups.d")})
	}
	h.RegistryPath, h.CatalogD, h.ListsDir = reg.Path, cd, filepath.Join(root, "lists")
	h.HomeOf = func(unix string) (string, error) { return filepath.Join(root, "home-"+unix), nil }
	f.h = h

	person.AsUser = func(unix string, args []string, o person.Opts) (person.Result, error) {
		f.calls = append(f.calls, append([]string{unix}, args...))
		return person.Result{Args: args}, nil
	}
	person.RunAs = person.Inline
	t.Cleanup(audit.Capture(func(line string) { f.audits = append(f.audits, line) }))
	GitHub.RepoFrom, GitHub.DefaultName = fakeRepoFrom, fakeDefaultName
	GitHub.Read = func(h *helper.Helper, u *users.User, repo string) (string, error) {
		f.readers = append(f.readers, u.Unix)
		if name := f.readable[strings.ToLower(repo)]; name != "" {
			return name, nil
		}
		return "", helper.Refusedf("your GitHub access can't read %s (or it doesn't exist): Settings → GitHub tokens", repo)
	}
	GitHub.Create = func(h *helper.Helper, u *users.User, name, description string, private bool) (string, error) {
		f.created = append(f.created, fmt.Sprintf("%s %s private=%t %q", u.Unix, name, private, description))
		return u.Unix + "/" + name, nil
	}
	GitHub.CoverNewRepo = func(*helper.Helper, string) error { return nil }
	GitHub.CoverNewRepoFor = func(*helper.Helper, *users.User, string) error { return nil }
	rcclone.GitHub.Meta = func(*helper.Helper, *users.User) (helper.Dict, error) { return helper.Dict{}, nil }
	rcclone.GitHub.Shared = func(*helper.Helper) (helper.Dict, error) { return helper.Dict{}, nil }
	rcclone.GitHub.Pick = func(meta, shared helper.Dict) map[string]github.Pick { return map[string]github.Pick{} }
	rcclone.GitHub.Ready = func(*helper.Helper, *users.User, string) (map[string]string, error) { return nil, nil }
	rcclone.GitHub.Relink = func(*helper.Helper, *users.User, helper.Dict, helper.Dict) error { return nil }
	rcclone.Run = f.run
	rcclone.Sleep = func(time.Duration) {}
	ServeDB = func(*helper.Helper) (helper.Dict, error) {
		return helper.Dict{"slots": helper.Dict{}, "sites": helper.Dict{}}, nil
	}
	ServeNote = func(*helper.Helper, *users.User, string) (string, error) { return "", nil }
	CopiesFacts = func(h *helper.Helper, u *users.User, names []string) (map[string]map[string]any, error) {
		return map[string]map[string]any{}, nil
	}
	StartClone = func(h *helper.Helper, u *users.User, p config.Project, needGH bool) (any, error) {
		if !f.fakeGive {
			return rcclone.StartClone(h, u, p, needGH)
		}
		f.clones = append(f.clones, [3]string{u.Unix, p.Name, fmt.Sprint(needGH)})
		return helper.Ok("started", true), nil
	}
	if _, err := f.do(helper.Request{"op": "catalog_add", "actor": "alice@example.com", "role": "admin",
		"repo": "example-org/web", "label": "Web app"}); err != nil {
		t.Fatal(err)
	}
	return f
}

// saveSeams keeps every seam the tests change, to put back after.
func saveSeams() func() {
	asUser, runAs, gh, rgh, run, sleep := person.AsUser, person.RunAs, GitHub, rcclone.GitHub, rcclone.Run, rcclone.Sleep
	db, note, facts, start, exists, ae := ServeDB, ServeNote, CopiesFacts, StartClone, AccountExists, rcclone.AccountExists
	passwd, group, lingerDir, runUser := pwd.PasswdFile, pwd.GroupFile, rcclone.LingerDir, rcclone.RunUserDir
	return func() {
		person.AsUser, person.RunAs, GitHub, rcclone.GitHub, rcclone.Run, rcclone.Sleep = asUser, runAs, gh, rgh, run, sleep
		ServeDB, ServeNote, CopiesFacts, StartClone, AccountExists, rcclone.AccountExists = db, note, facts, start, exists, ae
		pwd.PasswdFile, pwd.GroupFile, rcclone.LingerDir, rcclone.RunUserDir = passwd, group, lingerDir, runUser
	}
}

func (f *fx) run(args []string, _ time.Duration) (person.Result, error) {
	f.runs = append(f.runs, args)
	code := 0
	if len(args) > 1 && args[0] == "systemctl" && args[1] == "is-active" && !f.active {
		code = 1
	}
	return person.Result{Args: args, Code: code}, nil
}

// do runs a request and gives its answer as decoded JSON (what the socket would send).
func (f *fx) do(req helper.Request) (map[string]any, error) {
	resp, err := f.h.Handle(req)
	if err != nil {
		return nil, err
	}
	b, err := pyjson.Dumps(resp, pyjson.Default)
	if err != nil {
		f.t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		f.t.Fatal(err)
	}
	return out, nil
}

func (f *fx) must(req helper.Request) map[string]any {
	f.t.Helper()
	r, err := f.do(req)
	if err != nil {
		f.t.Fatalf("%v: %v", req, err)
	}
	return r
}

// refuses checks that req is refused with a message matching pattern ("" = any refusal).
func (f *fx) refuses(req helper.Request, pattern string) {
	f.t.Helper()
	_, err := f.do(req)
	if !refused.Is(err) {
		f.t.Fatalf("%v: want a refusal, got %v", req, err)
	}
	if pattern != "" && !regexp.MustCompile(pattern).MatchString(err.Error()) {
		f.t.Fatalf("%v: refusal %q doesn't match %q", req, err, pattern)
	}
}

func (f *fx) add(login string, kv ...any) map[string]any {
	f.t.Helper()
	r, err := f.addErr(login, kv...)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func (f *fx) addErr(login string, kv ...any) (map[string]any, error) {
	if login == "" {
		login = "pat@example.com"
	}
	req := helper.Request{"op": "project_add", "login": login, "from": "catalog", "repo": "example-org/web"}
	for i := 0; i+1 < len(kv); i += 2 {
		req[kv[i].(string)] = kv[i+1]
	}
	return f.do(req)
}

func (f *fx) list(unix string) lists.PersonalList {
	l, err := lists.Load(unix, f.h.ListsDir)
	if err != nil {
		f.t.Fatal(err)
	}
	return l
}

func (f *fx) names(unix string) []string {
	out := []string{}
	for _, p := range f.list(unix).Copies {
		out = append(out, p.Name)
	}
	return out
}

func (f *fx) config() *config.Config {
	c, err := f.h.Config()
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

func eq(t *testing.T, got, want any, why ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v: got %#v, want %#v", why, got, want)
	}
}

func strs(v any) []string {
	out := []string{}
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

var admin = helper.Request{"actor": "alice@example.com", "role": "admin"}

func with(a, b helper.Request) helper.Request {
	out := helper.Request{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

func TestCatalogAddUpdateRemove(t *testing.T) {
	f := setup(t)
	if _, err := os.Stat(filepath.Join(f.root, "catalog.d", "example-org__web.toml")); err != nil {
		t.Fatal(err)
	}
	for _, u := range f.readers {
		if u != "alice" {
			t.Fatal("GitHub is asked as the admin, never root")
		}
	}
	f.refuses(with(admin, helper.Request{"op": "catalog_add", "repo": "Example-Org/Web"}), "already")
	f.refuses(with(admin, helper.Request{"op": "catalog_add", "repo": "nobody/secret"}), "can't read")
	r := f.must(with(admin, helper.Request{"op": "catalog_add", "repo": "https://github.com/other/app.git"}))
	e := r["entry"].(map[string]any)
	eq(t, []any{e["repo"], e["label"]}, []any{"Other/App", "App"}, "GitHub's own spelling")
	for _, who := range []helper.Request{{"actor": "pat@example.com", "role": "member"}, {"actor": "pat@example.com", "role": "admin"}} {
		f.refuses(with(who, helper.Request{"op": "catalog_add", "repo": "alice/blog"}), "") // admins only, by the user list too
	}
	f.must(with(admin, helper.Request{"op": "catalog_update", "repo": "other/app", "label": "The app", "branch": "dev"}))
	got := f.config().CatalogEntryFor("Other/App", false)
	eq(t, []string{got.Label, got.Branch}, []string{"The app", "dev"})
	f.refuses(with(admin, helper.Request{"op": "catalog_update", "repo": "other/app", "branch": "a..b"}), "")
	f.must(with(admin, helper.Request{"op": "catalog_remove", "repo": "Other/App"}))
	if _, err := os.Stat(filepath.Join(f.root, "catalog.d", "other__app.toml")); err != nil {
		t.Fatal("a tombstone: the file stays")
	}
	if f.config().CatalogEntryFor("Other/App", false) != nil {
		t.Fatal("removed")
	}
	listed := f.must(helper.Request{"op": "catalog", "login": "pat@example.com"})
	var repos []string
	for _, x := range listed["entries"].([]any) {
		repos = append(repos, x.(map[string]any)["repo"].(string))
	}
	eq(t, repos, []string{"example-org/web"})
	every := f.must(with(admin, helper.Request{"op": "catalog_admin"}))
	removed := map[string]bool{}
	for _, x := range every["entries"].([]any) {
		m := x.(map[string]any)
		removed[m["repo"].(string)] = m["removed_at"] != nil && m["removed_at"] != float64(0)
	}
	eq(t, removed, map[string]bool{"example-org/web": false, "Other/App": true})
	f.refuses(helper.Request{"op": "catalog_admin", "actor": "pat@example.com", "role": "member"}, "")
	f.must(with(admin, helper.Request{"op": "catalog_add", "repo": "other/app"})) // added again: back in the catalog
	eq(t, f.config().CatalogEntryFor("other/app", false).Label, "The app")
}

func TestCatalogGroupsAreForAdmins(t *testing.T) {
	f := setup(t)
	f.must(with(admin, helper.Request{"op": "catalog_add", "repo": "other/app"}))
	r := f.must(with(admin, helper.Request{"op": "catalog_group_create", "label": "The Shop",
		"repos": []any{"example-org/WEB", "other/app"}}))
	g := r["group"].(map[string]any)
	var rs []string
	for _, x := range g["repos"].([]any) {
		rs = append(rs, x.(map[string]any)["repo"].(string))
	}
	eq(t, g["name"], "the-shop")
	eq(t, rs, []string{"example-org/web", "Other/App"}, "the catalog's spelling")
	eq(t, g["read_only"], false)
	file := filepath.Join(f.root, "catalog-groups.d", "the-shop.toml")
	if _, err := os.Stat(file); err != nil {
		t.Fatal(err)
	}
	cg := f.config().CatalogGroupFor("the-shop")
	eq(t, []any{cg.Label, cg.Repos, cg.AddedBy}, []any{"The Shop", []string{"example-org/web", "Other/App"}, "alice@example.com"})
	r = f.must(with(admin, helper.Request{"op": "catalog_group_create", "label": "The Shop", "repos": []any{"example-org/web", "other/app"}}))
	eq(t, r["group"].(map[string]any)["name"], "the-shop-2")
	for _, bad := range []helper.Request{{"label": "x", "repos": []any{"example-org/web"}}, // two or more
		{"label": "x", "repos": []any{"example-org/web", "nobody/else"}}, // not in the catalog
		{"label": "", "repos": []any{"example-org/web", "other/app"}},
		{"label": "x", "repos": "example-org/web"}} {
		f.refuses(with(with(admin, helper.Request{"op": "catalog_group_create"}), bad), "")
	}
	for _, who := range []helper.Request{{"actor": "pat@example.com", "role": "member"}, {"actor": "pat@example.com", "role": "admin"},
		{"actor": "alice@example.com", "role": "member"}} {
		for _, req := range []helper.Request{
			{"op": "catalog_group_create", "label": "x", "repos": []any{"example-org/web", "other/app"}},
			{"op": "catalog_group_update", "name": "the-shop", "label": "y"},
			{"op": "catalog_group_remove", "name": "the-shop"},
			{"op": "give", "repo": "example-org/web", "people": []any{"pat@example.com"}},
			{"op": "give_people", "repo": "example-org/web"}} {
			f.refuses(with(req, who), "admins only")
		}
	}
	f.must(with(admin, helper.Request{"op": "catalog_group_update", "name": "the-shop", "label": "Shop", "repos": []any{"other/app"}}))
	cg = f.config().CatalogGroupFor("the-shop")
	eq(t, []any{cg.Name, cg.Label, cg.Repos}, []any{"the-shop", "Shop", []string{"Other/App"}}, "its name stays")
	f.refuses(with(admin, helper.Request{"op": "catalog_group_update", "name": "the-shop", "repos": []any{}}), "at least one")
	// a removed entry: shown as removed, and can't be put in a group
	f.must(with(admin, helper.Request{"op": "catalog_remove", "repo": "other/app"}))
	listed := map[string]any{}
	for _, x := range f.must(with(admin, helper.Request{"op": "catalog_admin"}))["groups"].([]any) {
		listed[x.(map[string]any)["name"].(string)] = x
	}
	eq(t, listed["the-shop"].(map[string]any)["repos"], []any{map[string]any{"repo": "Other/App", "label": "App", "removed": true}})
	f.refuses(with(admin, helper.Request{"op": "catalog_group_update", "name": "the-shop", "repos": []any{"other/app"}}), "isn't in the catalog")
	f.must(with(admin, helper.Request{"op": "catalog_group_remove", "name": "the-shop"}))
	if _, err := os.Stat(file); err == nil {
		t.Fatal("its file is deleted")
	}
	if f.config().CatalogGroupFor("the-shop") != nil {
		t.Fatal("gone")
	}
	f.refuses(with(admin, helper.Request{"op": "catalog_group_remove", "name": "the-shop"}), "no catalog group")
}

func (f *fx) give(req helper.Request) (map[string]any, error) {
	f.fakeGive = true
	AccountExists = func(string) bool { return true }
	defer func() { f.fakeGive = false; AccountExists = helper.AccountExists }()
	return f.do(with(with(admin, helper.Request{"op": "give"}), req))
}

func results(r map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, x := range r["results"].([]any) {
		m := x.(map[string]any)
		out[m["login"].(string)] = m
	}
	return out
}

func TestGiveARepository(t *testing.T) {
	f := setup(t)
	f.add("") // pat has web already
	r, err := f.give(helper.Request{"repo": "Example-Org/Web", "people": []any{"pat@example.com", "BOB@example.com", "nobody@x.com"}})
	if err != nil {
		t.Fatal(err)
	}
	got := results(r)
	eq(t, []any{got["pat@example.com"]["added"], got["pat@example.com"]["skipped"]}, []any{[]any{}, []any{"example-org/web"}})
	eq(t, []any{got["bob@example.com"]["added"], got["bob@example.com"]["skipped"]}, []any{[]any{"web"}, []any{}})
	eq(t, got["nobody@x.com"]["ok"], false)
	p, _ := f.list("bob").Copy("web")
	eq(t, []string{p.Repo, p.Label, p.Origin}, []string{"example-org/web", "Web app", "given:alice@example.com"})
	eq(t, f.clones, [][3]string{{"bob", "web", "false"}}, "cloned for them, with no GitHub check first")
	eq(t, f.names("pat"), []string{"web"}, "nothing added for someone who has it")
	gives := 0
	for _, a := range f.audits {
		if strings.HasPrefix(a, "give ") {
			gives++
			if !strings.HasSuffix(a, " by=alice@example.com") {
				t.Fatal(a)
			}
		}
	}
	eq(t, gives, 2)
	// the dialog: who has it
	AccountExists = func(string) bool { return true }
	ppl := f.must(with(admin, helper.Request{"op": "give_people", "repo": "example-org/web"}))["people"].([]any)
	AccountExists = helper.AccountExists
	has := map[string]any{}
	for _, x := range ppl {
		has[x.(map[string]any)["unix"].(string)] = x.(map[string]any)["has_all"]
	}
	eq(t, has, map[string]any{"alice": false, "pat": true, "bob": true})
	if _, err := f.give(helper.Request{"repo": "example-org/web", "people": []any{}}); !refused.Is(err) || !strings.Contains(err.Error(), "pick one or more") {
		t.Fatal(err)
	}
	f.must(with(admin, helper.Request{"op": "catalog_remove", "repo": "example-org/web"}))
	if _, err := f.give(helper.Request{"repo": "example-org/web", "people": []any{"bob@example.com"}}); !refused.Is(err) || !strings.Contains(err.Error(), "isn't in the catalog") {
		t.Fatal(err)
	}
}

func TestGiveAGroup(t *testing.T) {
	f := setup(t)
	f.must(with(admin, helper.Request{"op": "catalog_add", "repo": "other/app"}))
	f.must(with(admin, helper.Request{"op": "catalog_add", "repo": "alice/blog"}))
	f.must(with(admin, helper.Request{"op": "catalog_group_create", "label": "Shop", "repos": []any{"example-org/web", "other/app", "alice/blog"}}))
	f.add("")                                                                         // pat has web already
	os.MkdirAll(filepath.Join(f.root, "home-pat", "projects", "App"), 0o755)          // a folder of theirs
	f.must(with(admin, helper.Request{"op": "catalog_remove", "repo": "alice/blog"})) // left out of a give
	r, err := f.give(helper.Request{"group": "shop", "people": []any{"pat@example.com", "bob@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	got := results(r)
	eq(t, []any{got["pat@example.com"]["added"], got["pat@example.com"]["skipped"], got["pat@example.com"]["group"]},
		[]any{[]any{"App-2"}, []any{"example-org/web"}, "shop"})
	eq(t, []any{got["bob@example.com"]["added"], got["bob@example.com"]["group"]}, []any{[]any{"web", "App"}, "shop"})
	bob := f.list("bob")
	w := bob.Group("shop")
	eq(t, []any{[]string{w.Members[0].Name, w.Members[1].Name}, w.Label, w.Catalog}, []any{[]string{"web", "App"}, "Shop", "shop"})
	for _, p := range bob.Copies {
		eq(t, p.Origin, "given:alice@example.com")
	}
	pg := f.list("pat").Group("shop")
	eq(t, len(pg.Members), 1)
	eq(t, pg.Members[0].Name, "App-2", "a group of the copies they were given")
	clones := slices.Clone(f.clones)
	slices.SortFunc(clones, func(a, b [3]string) int { return strings.Compare(a[0]+a[1], b[0]+b[1]) })
	eq(t, clones, [][3]string{{"bob", "App", "false"}, {"bob", "web", "false"}, {"pat", "App-2", "false"}})
	// their group is theirs: changing or removing the catalog group changes nobody's
	f.must(with(admin, helper.Request{"op": "catalog_group_update", "name": "shop", "label": "Store", "repos": []any{"other/app"}}))
	f.must(with(admin, helper.Request{"op": "catalog_group_remove", "name": "shop"}))
	if !f.list("bob").Equal(bob) {
		t.Fatal("bob's list changed")
	}
	// given again (another group with the same repositories): everything skipped, no group
	f.must(with(admin, helper.Request{"op": "catalog_group_create", "label": "Shop", "repos": []any{"example-org/web", "other/app"}}))
	f.clones = nil
	r, err = f.give(helper.Request{"group": "shop", "people": []any{"bob@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	res := r["results"].([]any)[0].(map[string]any)
	eq(t, []any{res["added"], res["group"], len(f.clones)}, []any{[]any{}, "", 0})
	if !f.list("bob").Equal(bob) {
		t.Fatal("bob's list changed")
	}
}

func TestGiveWithoutGitHubAccess(t *testing.T) {
	// Someone with no GitHub access for it: the copy stays on their list, the clone job runs
	// (its card shows the failure); a clone that can't start is reported, the copy stays.
	f := setup(t)
	f.h.DryRun = true
	AccountExists = func(string) bool { return true }
	rcclone.GitHub.Ready = func(*helper.Helper, *users.User, string) (map[string]string, error) {
		return nil, helper.Refused("your GitHub token isn't set up yet: Settings → GitHub tokens")
	}
	r := f.must(with(admin, helper.Request{"op": "give", "repo": "example-org/web", "people": []any{"bob@example.com"}}))
	res := r["results"].([]any)[0].(map[string]any)
	eq(t, []any{res["added"], res["notes"]}, []any{[]any{"web"}, []any{}})
	f.refuses(helper.Request{"op": "clone", "login": "bob@example.com", "name": "web"}, "isn't set up yet") // Get my copy still checks
	StartClone = func(*helper.Helper, *users.User, config.Project, bool) (any, error) {
		return nil, helper.Refused("couldn't start the clone: x")
	}
	r = f.must(with(admin, helper.Request{"op": "give", "repo": "example-org/web", "people": []any{"pat@example.com"}}))
	res = r["results"].([]any)[0].(map[string]any)
	eq(t, []any{res["ok"], res["notes"]}, []any{true, []any{"web: couldn't start the clone: x"}})
	eq(t, [][]string{f.names("bob"), f.names("pat")}, [][]string{{"web"}, {"web"}})
}

func TestEachPersonTheirOwn(t *testing.T) {
	f := setup(t)
	eq(t, f.add("")["name"], "web")
	eq(t, f.add("bob@example.com")["name"], "web", "alice and bob both have web")
	eq(t, f.names("pat"), []string{"web"})
	eq(t, f.names("bob"), []string{"web"})
	_, err := lists.Load("alice", f.h.ListsDir)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, f.names("alice"), []string{})
	p, _ := f.list("pat").Copy("web")
	eq(t, []string{p.Repo, p.Label, p.Origin}, []string{"example-org/web", "Web app", "catalog"})
	st, err := os.Stat(filepath.Join(f.h.ListsDir, "pat.json"))
	if err != nil || st.Mode().Perm() != 0o640 {
		t.Fatal(st, err)
	}
	if _, err := f.addErr("", "name", "web"); !refused.Is(err) || !strings.Contains(err.Error(), "already") { // a name that's taken on your list
		t.Fatal(err)
	}
	r := f.must(helper.Request{"op": "catalog", "login": "pat@example.com"})
	eq(t, r["entries"].([]any)[0].(map[string]any)["on_list"], []any{"web"})
	ml := f.must(helper.Request{"op": "my_list", "login": "bob@example.com"})
	eq(t, ml["copies"].([]any)[0].(map[string]any)["origin"], "catalog")
}

func TestFromGitHubAndFromTheList(t *testing.T) {
	f := setup(t)
	r := f.must(helper.Request{"op": "project_add", "login": "pat@example.com", "from": "github", "repo": "https://github.com/alice/blog/tree/main"})
	eq(t, []any{r["name"], r["repo"]}, []any{"blog", "alice/blog"})
	p, _ := f.list("pat").Copy("blog")
	eq(t, p.Origin, "github")
	if f.config().CatalogEntryFor("alice/blog", false) != nil {
		t.Fatal("only they see it")
	}
	f.refuses(helper.Request{"op": "project_add", "login": "pat@example.com", "from": "github", "repo": "nobody/secret"}, "can't read")
	// New copy of a repository on the list
	r = f.must(helper.Request{"op": "project_add", "login": "pat@example.com", "from": "list", "repo": "alice/blog", "branch": "draft"})
	eq(t, []any{r["name"], r["label"]}, []any{"blog-draft", "blog (draft)"})
	f.refuses(helper.Request{"op": "project_add", "login": "bob@example.com", "from": "list", "repo": "alice/blog"}, "isn't on your list")
	// a catalog entry removed: not from the catalog; New copy of it through their own access
	f.add("")
	f.must(with(admin, helper.Request{"op": "catalog_remove", "repo": "example-org/web"}))
	if _, err := f.addErr(""); !refused.Is(err) || !strings.Contains(err.Error(), "was removed from the catalog") {
		t.Fatal(err)
	}
	delete(f.readable, "example-org/web")
	f.refuses(helper.Request{"op": "project_add", "login": "pat@example.com", "from": "list", "repo": "example-org/web"}, "can't read")
	f.readable["example-org/web"] = "example-org/web"
	r = f.must(helper.Request{"op": "project_add", "login": "pat@example.com", "from": "list", "repo": "example-org/web"})
	eq(t, r["name"], "web-2")
}

func TestSameRepoOnSeveralBranches(t *testing.T) {
	f := setup(t)
	eq(t, f.add("")["name"], "web")
	r := f.add("", "branch", "feature/checkout")
	eq(t, []any{r["name"], r["branch"]}, []any{"web-feature-checkout", "feature/checkout"})
	p, _ := f.list("pat").Copy("web-feature-checkout")
	eq(t, []string{p.Branch, p.Label}, []string{"feature/checkout", "Web app (feature/checkout)"})
	eq(t, f.add("")["name"], "web-2") // another copy, same branch
	eq(t, f.add("", "branch", "feature/checkout")["name"], "web-feature-checkout-2")
	eq(t, f.add("", "branch", "hotfix", "name", "web-hot")["name"], "web-hot") // a name of your own
	for _, bad := range []string{"-x", "a..b", "a b", "x.lock", "x/", "a//b", "a@{1}"} {
		if _, err := f.addErr("", "branch", bad); !refused.Is(err) {
			t.Fatal(bad, err)
		}
	}
}

func TestTheCatalogEntrysBranch(t *testing.T) {
	// an entry whose copies start on main: a copy of it is App (not App-main), on main
	f := setup(t)
	f.must(with(admin, helper.Request{"op": "catalog_add", "repo": "other/app", "label": "The app", "branch": "main"}))
	r := f.add("", "repo", "other/app")
	eq(t, []any{r["name"], r["branch"], r["label"]}, []any{"App", "main", "The app"})
	r = f.add("", "repo", "other/app", "branch", "dev")
	eq(t, []any{r["name"], r["branch"], r["label"]}, []any{"App-dev", "dev", "The app (dev)"})
}

func TestAFolderAlreadyThereIsntTaken(t *testing.T) {
	f := setup(t)
	os.MkdirAll(filepath.Join(f.root, "home-pat", "projects", "web"), 0o755) // something of theirs, not on the list
	eq(t, f.add("")["name"], "web-2")
	if _, err := f.addErr("", "name", "web"); !refused.Is(err) || !strings.Contains(err.Error(), "already have ~/projects/web") {
		t.Fatal(err)
	}
}

func TestRemoveOnlyWhatIsntCloned(t *testing.T) {
	f := setup(t)
	f.add("")
	f.add("", "branch", "dev")
	home := filepath.Join(f.root, "home-pat")
	os.MkdirAll(filepath.Join(home, "projects", "web", ".git"), 0o755)
	f.refuses(helper.Request{"op": "project_remove", "login": "pat@example.com", "name": "web"}, "cloned copy stays")
	f.refuses(helper.Request{"op": "project_remove", "login": "bob@example.com", "name": "web-dev"}, "") // not on their list
	f.active = true
	f.refuses(helper.Request{"op": "project_remove", "login": "pat@example.com", "name": "web-dev"}, "is being cloned")
	f.active = false
	f.must(helper.Request{"op": "project_remove", "login": "pat@example.com", "name": "web-dev"})
	eq(t, f.names("pat"), []string{"web"})
	if st, err := os.Stat(filepath.Join(home, "projects", "web", ".git")); err != nil || !st.IsDir() {
		t.Fatal("nothing in their home is touched")
	}
}

func TestBadInput(t *testing.T) {
	f := setup(t)
	for _, req := range []helper.Request{{"repo": "nope"}, {"repo": "a/b; rm -rf ~"}, {"repo": "example-org/web", "name": "../x"},
		{"repo": "example-org/web", "from": "x"}, {"repo": "O/not-in-catalog"}} {
		f.refuses(with(helper.Request{"op": "project_add", "login": "pat@example.com", "from": "catalog"}, req), "")
	}
	f.refuses(helper.Request{"op": "project_add", "login": "stranger@x.com", "from": "catalog", "repo": "example-org/web"}, "") // not on the user list
}

// clone starts a clone with systemd faked; it returns the systemd-run command.
func (f *fx) clone(name string) []string {
	f.t.Helper()
	f.runs = nil
	r := f.must(helper.Request{"op": "clone", "login": "pat@example.com", "name": name})
	if r["started"] != true {
		f.t.Fatal(r)
	}
	for _, c := range f.runs {
		if c[0] == "systemd-run" {
			return c
		}
	}
	f.t.Fatal("no systemd-run")
	return nil
}

func TestCloneRunsAsItsOwnJobAsThePerson(t *testing.T) {
	f := setup(t)
	f.add("")
	home := filepath.Join(f.root, "home-pat")
	cmd := f.clone("web")
	if !slices.Contains(cmd, "--uid=1002") || !slices.Contains(cmd, "--slice=user-1002.slice") || !slices.Contains(cmd, "--unit=tinyguy-clone-pat_web.service") {
		t.Fatal(cmd)
	}
	eq(t, cmd[len(cmd)-4:], []string{"example-org/web", "web", "", ""}) // repo, name, branch, reference
	// systemd (root) opens nothing in their home: the script writes its own log, as them
	for _, c := range cmd {
		if strings.HasPrefix(c, "--property=Standard") {
			t.Fatal(c)
		}
	}
	// the script's $ are written $$: systemd reads ${NAME} in a unit's command as its own
	script := cmd[slices.Index(cmd, "-c")+1]
	if !strings.Contains(script, `exec >>"$$HOME/projects/.cloning-$$name.log" 2>&1`) {
		t.Fatal("the script opens its log")
	}
	if !strings.Contains(script, `$${repo/\//__}.token`) || strings.Contains(strings.ReplaceAll(script, "$$", ""), "$") {
		t.Fatal("a $ in the script reaches systemd as it is: the job wouldn't find the person's token")
	}
	os.MkdirAll(filepath.Join(home, "projects"), 0o755)
	f.active = true // the job is running
	var asked []string
	CopiesFacts = func(h *helper.Helper, u *users.User, names []string) (map[string]map[string]any, error) {
		asked = append(asked, u.Unix)
		return map[string]map[string]any{"web": {"clone_log": "TINYGUY-PHASE Connecting to GitHub\n"}}, nil
	}
	r := f.must(helper.Request{"op": "copies", "login": "pat@example.com"})
	eq(t, r["claude"], false) // not logged in to Claude: no Remote Control yet
	web := r["copies"].(map[string]any)["web"].(map[string]any)
	eq(t, web["clone"], map[string]any{"cloning": true, "phase": "Connecting to GitHub", "pct": nil}) // its log, read as them
	eq(t, asked, []string{"pat"})
	f.refuses(helper.Request{"op": "clone", "login": "bob@example.com", "name": "web"}, "") // bob has no web on his list
}

func TestSecondCopyClonesFromTheFirst(t *testing.T) {
	f := setup(t)
	f.add("")
	f.add("", "branch", "dev")
	os.MkdirAll(filepath.Join(f.root, "home-pat", "projects", "web", ".git"), 0o755)
	cmd := f.clone("web-dev")
	eq(t, cmd[len(cmd)-4:], []string{"example-org/web", "web-dev", "dev", "web"})
}

func TestGroupsAreEachPersonsOwn(t *testing.T) {
	f := setup(t)
	f.add("")
	f.add("", "branch", "dev")
	f.add("bob@example.com")
	g := f.must(helper.Request{"op": "group_create", "login": "pat@example.com", "label": "Both webs", "projects": []any{"web", "web-dev"}})
	eq(t, g["name"], "both-webs")
	eq(t, len(f.list("pat").Groups), 1)
	eq(t, f.list("pat").Groups[0].Name, "both-webs")
	eq(t, len(f.list("bob").Groups), 0, "nobody else's list changes")
	renders := 0
	for _, c := range f.calls {
		if len(c) > 2 && c[2] == "render" {
			renders++
			eq(t, c[0], "pat")
		}
	}
	if renders == 0 {
		t.Fatal("the group's folder is made as them")
	}
	f.refuses(helper.Request{"op": "group_create", "login": "bob@example.com", "label": "x", "projects": []any{"web", "web-dev"}},
		"two or more of your copies") // bob's web isn't pat's
	f.refuses(helper.Request{"op": "group_create", "login": "pat@example.com", "label": "x", "projects": []any{"web", "web-dev"}},
		"already in a group")
	// a member out (one is enough), renamed, then ungrouped
	f.must(helper.Request{"op": "group_update", "login": "pat@example.com", "name": "both-webs", "remove": "web-dev"})
	f.refuses(helper.Request{"op": "group_update", "login": "pat@example.com", "name": "both-webs", "remove": "web"}, "at least one")
	r := f.must(helper.Request{"op": "group_update", "login": "pat@example.com", "name": "both-webs", "label": "Shop"})
	w := f.list("pat").Group("shop")
	eq(t, []any{r["name"], w.Formerly, w.Members[0].Name, len(w.Members)}, []any{"shop", []string{"both-webs"}, "web", 1})
	f.refuses(helper.Request{"op": "group_remove", "login": "bob@example.com", "name": "shop"}, "") // a group needs to be theirs
	f.must(helper.Request{"op": "group_remove", "login": "pat@example.com", "name": "shop"})
	eq(t, len(f.list("pat").Groups), 0)
}

func TestRemoteControlNeedsACopyAndAClaudeLogin(t *testing.T) {
	f := setup(t)
	f.add("")
	home := filepath.Join(f.root, "home-pat")
	rcclone.LingerDir, rcclone.RunUserDir = filepath.Join(f.root, "linger"), filepath.Join(f.root, "run-user")
	os.MkdirAll(rcclone.LingerDir, 0o755)
	os.WriteFile(filepath.Join(rcclone.LingerDir, "pat"), nil, 0o644)
	os.MkdirAll(filepath.Join(rcclone.RunUserDir, "1002"), 0o755)
	os.WriteFile(filepath.Join(rcclone.RunUserDir, "1002", "bus"), nil, 0o644)
	rc := func(on string) helper.Request {
		return helper.Request{"op": "rc", "login": "pat@example.com", "name": "web", "on": on}
	}
	f.refuses(rc("on"), "") // no copy yet
	os.MkdirAll(filepath.Join(home, "projects", "web", ".git"), 0o755)
	f.refuses(rc("on"), "")    // not logged in to Claude
	f.refuses(rc("maybe"), "") // bad switch value
	os.MkdirAll(filepath.Join(home, ".claude"), 0o755)
	os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte("{}"), 0o600)
	f.must(rc("on"))
	// Claude Code turned off on the machine: Remote Control (Claude's) is refused
	load := f.h.LoadConfig
	f.h.LoadConfig = func() (*config.Config, error) {
		c, err := load()
		if c != nil {
			c.Agents.Claude = false
		}
		return c, err
	}
	f.refuses(rc("on"), "Claude Code isn't turned on")
	f.must(rc("off")) // off still works
	var switches [][]string
	for _, c := range f.calls {
		if len(c) > 3 && c[3] == rcclone.RCSwitch {
			switches = append(switches, c)
			eq(t, c[0], "pat", "their own systemd, as them")
		}
	}
	last, prev := switches[len(switches)-1], switches[len(switches)-2]
	eq(t, prev[len(prev)-3:len(prev)-1], []string{"web", "on"})
	eq(t, last[len(last)-3:len(last)-1], []string{"web", "off"})
	if !strings.HasSuffix(last[len(last)-1], "/bin/agent-window") {
		t.Fatal("only Claude's window restarts")
	}
}

// ---------------------------------------------------------------- HelperListTests

func sample(unix string) lists.PersonalList {
	copies := []config.Project{{Name: "web", Repo: "Org/web", Label: "Web", Origin: "catalog", Added: 1},
		{Name: "api", Repo: "Org/api", Label: "api", Origin: "catalog"},
		{Name: "web-2", Repo: "org/WEB", Label: "web (next)", Branch: "next", Origin: "list"},
		{Name: "solo", Repo: "Other/solo", Label: "solo", Origin: "github"}}
	return lists.PersonalList{Unix: unix, Copies: copies,
		Groups: []config.Workspace{{Name: "shop", Label: "Shop", Members: []config.Project{copies[1], copies[2]}, Catalog: "shop"}}}
}

func listFixture(t *testing.T) *fx {
	f := setup(t)
	f.h.DryRun = true
	reg := &users.Registry{Path: f.h.RegistryPath, Users: []*users.User{
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"},
		{Login: "bob@example.com", Unix: "bob", Role: "member", Status: "active"},
		{Login: "new@example.com", Unix: "new", Role: "member", Status: "invited"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	for _, l := range []lists.PersonalList{sample("alice"),
		{Unix: "bob", Copies: []config.Project{{Name: "solo", Repo: "Other/solo", Label: "Solo"}}},
		{Unix: "tinyguy", Copies: []config.Project{{Name: "machine", Repo: "Org/machine", Label: "machine"}}}} {
		if _, err := lists.Save(l, f.h.ListsDir); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func TestMyList(t *testing.T) {
	f := listFixture(t)
	if m, _ := helper.ModeOf("my_list"); m != helper.ReadOnly {
		t.Fatal("my_list is read-only")
	}
	a := f.must(helper.Request{"op": "my_list", "login": "alice@example.com"})
	b := f.must(helper.Request{"op": "my_list", "login": "BOB@example.com"})
	eq(t, []any{a["ok"], a["account"], b["account"]}, []any{true, "alice", "bob"})
	var an []string
	for _, x := range a["copies"].([]any) {
		an = append(an, x.(map[string]any)["name"].(string))
	}
	eq(t, an, []string{"web", "api", "web-2", "solo"})
	eq(t, a["groups"].([]any)[0].(map[string]any)["copies"], []any{"api", "web-2"})
	for _, login := range []string{"new@example.com", "nobody@example.com"} {
		f.refuses(helper.Request{"op": "my_list", "login": login}, "")
	}
}

func TestABrokenListIsARefusal(t *testing.T) {
	f := listFixture(t)
	os.WriteFile(filepath.Join(f.h.ListsDir, "bob.json"), []byte("{"), 0o640)
	f.refuses(helper.Request{"op": "my_list", "login": "bob@example.com"}, "your list doesn't load")
}

func TestNamesGoThroughTheList(t *testing.T) {
	// rc names a group of alice's list (dry run): the list decides, not the request
	f := listFixture(t)
	eq(t, f.must(helper.Request{"op": "rc", "login": "alice@example.com", "name": "shop", "on": "off"})["ok"], true)
	f.refuses(helper.Request{"op": "rc", "login": "bob@example.com", "name": "shop", "on": "off"}, "no project or workspace called shop")
}

func TestReadOnlyOps(t *testing.T) {
	for _, op := range []string{"catalog", "catalog_admin", "give_people", "copies", "errors", "rc_status"} {
		if m, ok := helper.ModeOf(op); !ok || m != helper.ReadOnly {
			t.Error(op)
		}
	}
	for _, op := range []string{"catalog_add", "give", "project_add", "project_remove", "group_create", "rc", "clone"} {
		if m, ok := helper.ModeOf(op); !ok || m != helper.Changes {
			t.Error(op)
		}
	}
}

// ---------------------------------------------------------------- tests/test_errors.py's helper parts

func TestCopiesCountErrorsAndErrorsOp(t *testing.T) {
	f := setup(t)
	if _, err := lists.Save(lists.PersonalList{Unix: "pat", Copies: []config.Project{{Name: "web", Repo: "O/web", Label: "web"},
		{Name: "api", Repo: "O/api", Label: "api"}}}, f.h.ListsDir); err != nil {
		t.Fatal(err)
	}
	CopiesFacts = func(h *helper.Helper, u *users.User, names []string) (map[string]map[string]any, error) {
		recipe := func(errs bool) map[string]any {
			return map[string]any{"kind": "compose", "migrate": "", "reset": "", "links": []any{}, "health": "",
				"secrets": []any{}, "doppler_secrets": []any{}, "errors": errs}
		}
		return map[string]map[string]any{"web": {"recipe": recipe(true)}, "api": {"recipe": recipe(false)}}, nil
	}
	var calls [][]string
	person.AsUser = func(unix string, args []string, o person.Opts) (person.Result, error) {
		calls = append(calls, args)
		switch {
		case slices.Contains(args, "error-counts"):
			return person.Result{Stdout: `{"web": 3}`}, nil
		case slices.Contains(args, "errors"):
			return person.Result{Stdout: `{"copy": "web", "declared": true, "count": 3, "groups": [], "notes": [], "sources": []}`}, nil
		}
		return person.Result{Stdout: "web\t1\tmain\t0\tabc x · now\toff\tactive\napi\t1\tmain\t0\tabc x · now\toff\tactive\n"}, nil
	}
	r := f.must(helper.Request{"op": "copies", "login": "pat@example.com"})
	cs := r["copies"].(map[string]any)
	web, api := cs["web"].(map[string]any), cs["api"].(map[string]any)
	eq(t, []any{web["errors"], web["errors_declared"]}, []any{float64(3), true})
	if _, ok := api["errors"]; ok {
		t.Fatal("api declares none")
	}
	if _, ok := api["errors_declared"]; ok {
		t.Fatal("api declares none")
	}
	var counted []string
	for _, c := range calls {
		if slices.Contains(c, "error-counts") {
			counted = c
		}
	}
	eq(t, counted[len(counted)-2:], []string{"error-counts", "web"})
	got := f.must(helper.Request{"op": "errors", "login": "pat@example.com", "name": "web"})
	eq(t, []any{got["ok"], got["count"]}, []any{true, float64(3)})
	eq(t, calls[len(calls)-1][1:], []string{"serve", "errors", "web", "--json"})
	f.refuses(helper.Request{"op": "errors", "login": "pat@example.com", "name": "../x"}, "")
}

func TestAStoppedCopyIsntCounted(t *testing.T) {
	f := setup(t)
	u := &users.User{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"}
	ran := 0
	person.AsUser = func(string, []string, person.Opts) (person.Result, error) {
		ran++
		return person.Result{}, &person.TimeoutError{Args: []string{"tinyguy"}, Timeout: 60 * time.Second}
	}
	out := pyjson.NewOrdered("web", pyjson.NewOrdered("exists", true, "serve", "inactive"))
	facts := map[string]map[string]any{"web": {"recipe": map[string]any{"errors": true}}}
	if err := errorCounts(f.h, u, out, []string{"web"}, facts); err != nil {
		t.Fatal(err)
	}
	eq(t, ran, 0)
	b, _ := pyjson.Dumps(out, pyjson.Default)
	eq(t, string(b), `{"web": {"exists": true, "serve": "inactive", "errors_declared": true}}`)
	w, _ := out.Get("web")
	w.(*pyjson.Ordered).Set("serve", "failed") // a failed site is counted; reading too slowly isn't fatal
	if err := errorCounts(f.h, u, out, []string{"web"}, facts); err != nil {
		t.Fatal(err)
	}
	eq(t, ran, 1)
	if _, ok := w.(*pyjson.Ordered).Get("errors"); ok {
		t.Fatal("no count")
	}
}

func TestNewRepositoryIsMadeOnGitHubAndPutOnTheirList(t *testing.T) {
	f := setup(t)
	r := f.must(helper.Request{"op": "project_new", "login": "pat@example.com", "repo_name": " notes ", "description": "My notes"})
	eq(t, []any{r["name"], r["repo"], r["label"]}, []any{"notes", "pat/notes", "notes"})
	eq(t, f.created, []string{`pat notes private=true "My notes"`})
	p, _ := f.list("pat").Copy("notes")
	eq(t, []any{p.Repo, p.Origin, p.Branch}, []any{"pat/notes", "github", ""})
	if f.config().CatalogEntryFor("pat/notes", false) != nil {
		t.Fatal("only they see it")
	}
	// public when asked, under the copy name asked for
	r = f.must(helper.Request{"op": "project_new", "login": "pat@example.com", "repo_name": "site", "private": false, "name": "www"})
	eq(t, []any{r["name"], r["repo"]}, []any{"www", "pat/site"})
	eq(t, f.created[1], `pat site private=false ""`)
	// refused before GitHub is asked: no name, a copy name that is taken or malformed
	f.refuses(helper.Request{"op": "project_new", "login": "pat@example.com"}, "give the repository a name")
	f.refuses(helper.Request{"op": "project_new", "login": "pat@example.com", "repo_name": "other", "name": "www"}, "already a copy or group called www")
	f.refuses(helper.Request{"op": "project_new", "login": "pat@example.com", "repo_name": "other", "name": "a b"}, "letters, digits")
	eq(t, len(f.created), 2)
	// GitHub's refusal is theirs to read, and nothing joins the list
	GitHub.Create = func(*helper.Helper, *users.User, string, string, bool) (string, error) {
		return "", helper.Refused("GitHub refused to create it")
	}
	f.refuses(helper.Request{"op": "project_new", "login": "pat@example.com", "repo_name": "other"}, "GitHub refused")
	eq(t, len(f.list("pat").Copies), 2)
}
