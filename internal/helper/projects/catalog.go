package projects

// The catalog (admins keep it), its groups, and Give… (admins).

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/github"
	"github.com/treehousetim/tinyguy/internal/helper/groups"
	"github.com/treehousetim/tinyguy/internal/helper/rcclone"
	"github.com/treehousetim/tinyguy/internal/helper/secrets"
	"github.com/treehousetim/tinyguy/internal/helper/sites"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/users"
)

func init() {
	helper.Register("catalog", helper.ReadOnly, opCatalog)
	helper.Register("catalog_admin", helper.ReadOnly, opCatalogAdmin)
	helper.Register("catalog_add", helper.Changes, opCatalogAdd)
	helper.Register("catalog_update", helper.Changes, opCatalogUpdate)
	helper.Register("catalog_remove", helper.Changes, opCatalogRemove)
	helper.Register("catalog_group_create", helper.Changes, opCatalogGroupCreate)
	helper.Register("catalog_group_update", helper.Changes, opCatalogGroupUpdate)
	helper.Register("catalog_group_remove", helper.Changes, opCatalogGroupRemove)
	helper.Register("give_people", helper.ReadOnly, opGivePeople)
	helper.Register("give", helper.Changes, opGive)
	helper.Register("project_add", helper.Changes, opProjectAdd)
	helper.Register("project_new", helper.Changes, opProjectNew)
	helper.Register("project_remove", helper.Changes, opProjectRemove)
	helper.Register("copies", helper.ReadOnly, opCopies)
	helper.Register("errors", helper.ReadOnly, opErrors)
}

// ---------------------------------------------------------------- seams (tests replace them)

// GitHub is the GitHub section's functions this section calls.
var GitHub = struct {
	RepoFrom        func(text string) string
	DefaultName     func(repo, branch string) string
	Read            func(h *helper.Helper, u *users.User, repo string) (string, error)
	CoverNewRepo    func(h *helper.Helper, repo string) error
	CoverNewRepoFor func(h *helper.Helper, u *users.User, repo string) error
	Create          func(h *helper.Helper, u *users.User, name, description string, private bool) (string, error)
}{github.RepoFrom, github.DefaultName, github.GhRead, github.GhCoverNewRepo, github.GhCoverNewRepoFor, github.GhCreate}

var (
	// StartClone is rcclone.StartClone (Give… starts each copy's clone).
	StartClone = rcclone.StartClone
	// AccountExists is account_exists.
	AccountExists = helper.AccountExists
	// The sites and secrets sections' functions the copies list uses.
	ServeDB      = sites.ServeDB
	ServeNote    = sites.ServeNote
	SecretValues = secrets.SecretValues
	// CopiesFacts is u_copies as the person: each copy's serve recipe and clone log's end.
	CopiesFacts = uCopies
	// Now is the time in seconds.
	Now = func() int64 { return time.Now().Unix() }
)

// labelRE is the Python helper's NAME_RE: a label, one line, up to 80 characters.
var labelRE = regexp.MustCompile(`^[^\x00-\x1f<>]{1,80}$`)

// ---------------------------------------------------------------- small Python rules

// get is req.get(key, def).
func get(req helper.Request, key string, def any) any {
	if v, ok := req[key]; ok {
		return v
	}
	return def
}

// strOr is str(req.get(key, "") or ""): "" for a missing or false value.
func strOr(req helper.Request, key string) string {
	v := req[key]
	if !pystr.Truthy(v) {
		return ""
	}
	return pystr.Str(v)
}

func short(repo string) string {
	_, name, _ := strings.Cut(repo, "/")
	return name
}

func orDefault(branch string) string {
	if branch == "" {
		return "(default)"
	}
	return branch
}

// cleanBranch is _clean_branch: a branch name or "", refused when git wouldn't take it.
func cleanBranch(value any) (string, error) {
	branch := ""
	if pystr.Truthy(value) {
		branch = pystr.Strip(pystr.Str(value))
	}
	if branch != "" && !config.BranchOK(branch) {
		return "", helper.Refusedf("%s isn't a git branch name", pystr.Repr(branch))
	}
	return branch, nil
}

// ---------------------------------------------------------------- the catalog

func catalogPublic(e config.CatalogEntry, l *lists.PersonalList) *pyjson.Ordered {
	out := pyjson.NewOrdered("repo", e.Repo, "label", e.Label, "branch", e.Branch, "added_by", e.AddedBy,
		"added", e.Added, "read_only", e.ReadOnly())
	if l != nil {
		on := []string{}
		for _, p := range l.CopiesOf(e.Repo) {
			on = append(on, p.Name)
		}
		out.Set("on_list", on)
	}
	if e.Removed() {
		out.Set("removed_at", e.RemovedAt).Set("removed_by", e.RemovedBy)
	}
	return out
}

func sortedEntries(es []config.CatalogEntry, withRemoved bool) []config.CatalogEntry {
	var out []config.CatalogEntry
	for _, e := range es {
		if withRemoved || !e.Removed() {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Repo) < strings.ToLower(out[j].Repo) })
	return out
}

// opCatalog is the catalog, for Add repository: the entries not removed, each with the
// names of the person's copies of it.
func opCatalog(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	entries := []any{}
	for _, e := range sortedEntries(c.Catalog, false) {
		entries = append(entries, catalogPublic(e, &l))
	}
	gs := []any{}
	for _, g := range c.CatalogGroups {
		gs = append(gs, pyjson.NewOrdered("name", g.Name, "label", g.Label, "repos", append([]string{}, g.Repos...)))
	}
	return helper.Ok("entries", entries, "groups", gs), nil
}

// opCatalogAdmin is Settings → Catalog: every entry, removed ones too, and the catalog
// groups (each repository with its label, and whether it was removed from the catalog).
func opCatalogAdmin(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := h.Admin(req); err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	entries := []any{}
	for _, e := range sortedEntries(c.Catalog, true) {
		entries = append(entries, catalogPublic(e, nil))
	}
	gs := append([]config.CatalogGroup(nil), c.CatalogGroups...)
	sort.SliceStable(gs, func(i, j int) bool { return strings.ToLower(gs[i].Label) < strings.ToLower(gs[j].Label) })
	out := []any{}
	for _, g := range gs {
		out = append(out, catalogGroupPublic(g, c))
	}
	return helper.Ok("entries", entries, "groups", out), nil
}

func writeCatalog(h *helper.Helper, e config.CatalogEntry) error {
	return config.WriteFile(config.CatalogFile(e.Repo, h.CatalogDir()), config.CatalogTOML(e), 0o644)
}

// opCatalogAdd is a repository into the catalog, when the admin's own GitHub access reads
// it; then everyone's GitHub tokens (and the shared ones) that reach it start covering
// it. A removed one comes back.
func opCatalogAdd(h *helper.Helper, req helper.Request) (any, error) {
	u, err := CatalogAdmin(h, req)
	if err != nil {
		return nil, err
	}
	repo := GitHub.RepoFrom(strOr(req, "repo"))
	if repo == "" {
		return nil, helper.Refused("give a repository: owner/name, or its GitHub address")
	}
	branch, err := cleanBranch(req["branch"])
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	old := c.CatalogEntryFor(repo, true)
	if old != nil && !old.Removed() {
		return nil, helper.Refusedf("%s is in the catalog already", old.Repo)
	}
	if old != nil && old.ReadOnly() {
		return nil, helper.Refusedf("%s is in %s; change it there", old.Repo, old.Source)
	}
	if repo, err = GitHub.Read(h, u, repo); err != nil {
		return nil, err
	}
	label := helper.CleanLabel(get(req, "label", ""), 60)
	if label == "" {
		if old != nil {
			label = old.Label
		} else {
			label = short(repo)
		}
	}
	if !labelRE.MatchString(label) {
		return nil, helper.Refused("the label is one line, up to 80 characters")
	}
	e := config.CatalogEntry{Repo: repo, Label: label, Branch: branch, AddedBy: u.Login, Added: Now()}
	if err := writeCatalog(h, e); err != nil {
		return nil, err
	}
	audit.Log("catalog-add", fmt.Sprintf("repo=%s branch=%s", repo, orDefault(branch)), u.Login)
	if err := GitHub.CoverNewRepo(h, repo); err != nil {
		return nil, err
	}
	return helper.Ok("entry", catalogPublic(e, nil)), nil
}

// catalogEntry is _catalog_entry: the entry a request names (removed ones too), refused
// when it is none or the config file's.
func catalogEntry(c *config.Config, repo any) (config.CatalogEntry, error) {
	key := ""
	if pystr.Truthy(repo) {
		key = pystr.Str(repo)
	}
	e := c.CatalogEntryFor(key, true)
	if e == nil {
		return config.CatalogEntry{}, helper.Refusedf("%s isn't in the catalog", pystr.Str(repo))
	}
	if e.ReadOnly() {
		return config.CatalogEntry{}, helper.Refusedf("%s is in %s; change it there", e.Repo, e.Source)
	}
	return *e, nil
}

func opCatalogUpdate(h *helper.Helper, req helper.Request) (any, error) {
	u, err := CatalogAdmin(h, req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	e, err := catalogEntry(c, get(req, "repo", ""))
	if err != nil {
		return nil, err
	}
	label := e.Label
	if req.Has("label") {
		label = helper.CleanLabel(req["label"], 60)
	}
	if label == "" || !labelRE.MatchString(label) {
		return nil, helper.Refused("the label is one line, up to 80 characters")
	}
	branch := e.Branch
	if req.Has("branch") {
		if branch, err = cleanBranch(req["branch"]); err != nil {
			return nil, err
		}
	}
	e.Label, e.Branch = label, branch
	if err := writeCatalog(h, e); err != nil {
		return nil, err
	}
	audit.Log("catalog-update", fmt.Sprintf("repo=%s label=%s branch=%s", e.Repo, pystr.Repr(label), orDefault(branch)), u.Login)
	return helper.Ok("entry", catalogPublic(e, nil)), nil
}

// opCatalogRemove leaves a tombstone: the file stays, marked removed (when, by whom).
// Nobody can add it from the catalog; the copies people have, their option values and the
// Doppler and GitHub tokens applied to it stay.
func opCatalogRemove(h *helper.Helper, req helper.Request) (any, error) {
	u, err := CatalogAdmin(h, req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	e, err := catalogEntry(c, get(req, "repo", ""))
	if err != nil {
		return nil, err
	}
	if e.Removed() {
		return helper.Ok("entry", catalogPublic(e, nil)), nil
	}
	e.RemovedAt, e.RemovedBy = Now(), u.Login
	if err := writeCatalog(h, e); err != nil {
		return nil, err
	}
	audit.Log("catalog-remove", "repo="+e.Repo, u.Login)
	return helper.Ok("entry", catalogPublic(e, nil)), nil
}

// ---------------------------------------------------------------- catalog groups
// catalog-groups.d/<name>.toml: several catalog entries worked on together. Give… on one
// puts a copy of each entry on a person's list, with a group of their own holding those
// copies ("catalog": <name>); from then on that group is theirs, and changing or removing
// the catalog group changes nobody's.

func catalogGroupPublic(g config.CatalogGroup, c *config.Config) *pyjson.Ordered {
	repos := []any{}
	for _, r := range g.Repos {
		e := c.CatalogEntryFor(r, false)
		label := short(r)
		if e != nil {
			label = e.Label
		}
		repos = append(repos, pyjson.NewOrdered("repo", r, "label", label, "removed", e == nil))
	}
	return pyjson.NewOrdered("name", g.Name, "label", g.Label, "added_by", g.AddedBy,
		"read_only", !strings.HasPrefix(g.Source, "catalog-groups.d/"), "repos", repos)
}

func catalogGroup(c *config.Config, name any) (config.CatalogGroup, error) {
	key := ""
	if pystr.Truthy(name) {
		key = pystr.Str(name)
	}
	g := c.CatalogGroupFor(key)
	if g == nil {
		return config.CatalogGroup{}, helper.Refusedf("no catalog group called %s", pystr.Str(name))
	}
	if !strings.HasPrefix(g.Source, "catalog-groups.d/") {
		return config.CatalogGroup{}, helper.Refusedf("%s is in %s; change it there", g.Label, g.Source)
	}
	return *g, nil
}

// groupRepos is _group_repos: the catalog's spelling of each repository asked for (each
// once); refused unless each is a catalog entry not removed, and there are least or more.
func groupRepos(c *config.Config, repos any, least int) ([]string, error) {
	l, ok := repos.([]any)
	if !ok {
		return nil, helper.Refused("repos must be a list of catalog repositories")
	}
	seen := map[string]bool{}
	out := []string{}
	for _, r := range l {
		e := c.CatalogEntryFor(pystr.Str(r), false)
		if e == nil {
			return nil, helper.Refusedf("%s isn't in the catalog", pystr.Str(r))
		}
		if k := strings.ToLower(e.Repo); !seen[k] {
			seen[k] = true
			out = append(out, e.Repo)
		}
	}
	if len(out) < least {
		if least > 1 {
			return nil, helper.Refused("a group needs two or more repositories from the catalog")
		}
		return nil, helper.Refused("a group keeps at least one repository: use Remove instead")
	}
	return out, nil
}

func writeCatalogGroup(h *helper.Helper, g config.CatalogGroup) error {
	return config.WriteFile(config.CatalogGroupFile(g.Name, h.CatalogGroupsDir()), config.CatalogGroupTOML(g), 0o644)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func opCatalogGroupCreate(h *helper.Helper, req helper.Request) (any, error) {
	u, err := CatalogAdmin(h, req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	label := helper.CleanLabel(get(req, "label", ""), 60)
	if label == "" || !labelRE.MatchString(label) {
		return nil, helper.Refused("give the group a label: one line, up to 80 characters")
	}
	repos, err := groupRepos(c, req["repos"], 2)
	if err != nil {
		return nil, err
	}
	base := groups.GroupSlug(label)
	taken := map[string]bool{}
	for _, g := range c.CatalogGroups {
		taken[g.Name] = true
	}
	name := ""
	for i := 1; i < 1000; i++ {
		n := base
		if i > 1 {
			n = base + "-" + strconv.Itoa(i)
		}
		if !taken[n] && !exists(config.CatalogGroupFile(n, h.CatalogGroupsDir())) {
			name = n
			break
		}
	}
	if name == "" {
		return nil, errors.New("StopIteration")
	}
	g := config.CatalogGroup{Name: name, Label: label, Repos: repos, AddedBy: u.Login, Source: "catalog-groups.d/" + name + ".toml"}
	if err := writeCatalogGroup(h, g); err != nil {
		return nil, err
	}
	audit.Log("catalog-group", fmt.Sprintf("create %s label=%s repos=%s", name, pystr.Repr(label), groups.ReprList(repos)), u.Login)
	return helper.Ok("group", catalogGroupPublic(g, c)), nil
}

// opCatalogGroupUpdate changes its label, or its repositories. The groups people were
// given from it stay as they are.
func opCatalogGroupUpdate(h *helper.Helper, req helper.Request) (any, error) {
	u, err := CatalogAdmin(h, req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	g, err := catalogGroup(c, get(req, "name", ""))
	if err != nil {
		return nil, err
	}
	label := g.Label
	if req.Has("label") {
		label = helper.CleanLabel(req["label"], 60)
	}
	if label == "" || !labelRE.MatchString(label) {
		return nil, helper.Refused("the label is one line, up to 80 characters")
	}
	repos := g.Repos
	if req.Has("repos") {
		if repos, err = groupRepos(c, req["repos"], 1); err != nil {
			return nil, err
		}
	}
	g.Label, g.Repos = label, repos
	if err := writeCatalogGroup(h, g); err != nil {
		return nil, err
	}
	audit.Log("catalog-group", fmt.Sprintf("update %s label=%s repos=%s", g.Name, pystr.Repr(label), groups.ReprList(repos)), u.Login)
	return helper.Ok("group", catalogGroupPublic(g, c)), nil
}

// opCatalogGroupRemove deletes its file. The groups people were given from it stay as
// they are.
func opCatalogGroupRemove(h *helper.Helper, req helper.Request) (any, error) {
	u, err := CatalogAdmin(h, req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	g, err := catalogGroup(c, get(req, "name", ""))
	if err != nil {
		return nil, err
	}
	if err := os.Remove(config.CatalogGroupFile(g.Name, h.CatalogGroupsDir())); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	audit.Log("catalog-group", "remove "+g.Name, u.Login)
	return helper.Ok(), nil
}

// ---------------------------------------------------------------- Give… (admins)

// giveWhat is _give_what: the catalog entries a give is about (one, or a group's that
// aren't removed) and the group, if it is one.
func giveWhat(c *config.Config, req helper.Request) ([]config.CatalogEntry, *config.CatalogGroup, error) {
	if pystr.Truthy(req["group"]) {
		g := c.CatalogGroupFor(pystr.Str(req["group"]))
		if g == nil {
			return nil, nil, helper.Refusedf("no catalog group called %s", pystr.Str(req["group"]))
		}
		var entries []config.CatalogEntry
		for _, r := range g.Repos {
			if e := c.CatalogEntryFor(r, false); e != nil {
				entries = append(entries, *e)
			}
		}
		if len(entries) == 0 {
			return nil, nil, helper.Refusedf("every repository of %s was removed from the catalog", g.Label)
		}
		return entries, g, nil
	}
	e := c.CatalogEntryFor(strOr(req, "repo"), false)
	if e == nil {
		return nil, nil, helper.Refusedf("%s isn't in the catalog", pystr.Str(get(req, "repo", "")))
	}
	return []config.CatalogEntry{*e}, nil, nil
}

// people is _people: the active people with an account, in user-list order.
func people(h *helper.Helper) ([]*users.User, error) {
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	var out []*users.User
	for _, x := range reg.Users {
		if x.Status == "active" && AccountExists(x.Unix) {
			out = append(out, x)
		}
	}
	return out, nil
}

// opGivePeople is Give…'s dialog: the active people, each with the repositories of it
// their list has a copy of already.
func opGivePeople(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := CatalogAdmin(h, req); err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	entries, _, err := giveWhat(c, req)
	if err != nil {
		return nil, err
	}
	ppl, err := people(h)
	if err != nil {
		return nil, err
	}
	out := []any{}
	for _, x := range ppl {
		l, err := h.List(x.Unix)
		if err != nil {
			if !refused.Is(err) {
				return nil, err
			}
			l = lists.PersonalList{Unix: x.Unix}
		}
		have := []string{}
		for _, e := range entries {
			if len(l.CopiesOf(e.Repo)) > 0 {
				have = append(have, e.Repo)
			}
		}
		out = append(out, pyjson.NewOrdered("login", x.Login, "name", x.Name, "unix", x.Unix, "has", have,
			"has_all", len(have) == len(entries)))
	}
	repos := []string{}
	for _, e := range entries {
		repos = append(repos, e.Repo)
	}
	return helper.Ok("repos", repos, "people", out), nil
}

// opGive puts a copy of a catalog entry (or of each entry of a catalog group not removed)
// on each person's list, with origin given:<admin>, a name of its own on their list, and
// for a group, a group of their own holding the copies (its "catalog": the group's name);
// then each copy is cloned for them. A repository the person's list has a copy of already
// is skipped for them. Without GitHub access for it the copy stays on their list and its
// card shows the clone's failure. One result per person.
func opGive(h *helper.Helper, req helper.Request) (any, error) {
	admin, err := CatalogAdmin(h, req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	entries, g, err := giveWhat(c, req)
	if err != nil {
		return nil, err
	}
	asked, ok := req.List("people")
	if !ok || len(asked) == 0 {
		return nil, helper.Refused("pick one or more people")
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	results := []any{}
	seen := map[string]bool{}
	for _, x := range asked {
		login := strings.ToLower(pystr.Str(x))
		if seen[login] {
			continue
		}
		seen[login] = true
		u := reg.ByLogin(login)
		if u == nil || u.Status != "active" || !AccountExists(u.Unix) {
			results = append(results, pyjson.NewOrdered("login", login, "ok", false, "error", "not an active person here"))
			continue
		}
		r, err := giveOne(h, admin, u, entries, g)
		if err != nil {
			if !refused.Is(err) && !lists.IsError(err) { // their list doesn't load: the others still get it
				return nil, err
			}
			results = append(results, pyjson.NewOrdered("login", u.Login, "ok", false, "error", err.Error()))
			continue
		}
		results = append(results, r)
	}
	return helper.Ok("results", results), nil
}

func giveOne(h *helper.Helper, admin, u *users.User, entries []config.CatalogEntry, g *config.CatalogGroup) (*pyjson.Ordered, error) {
	now := Now()
	var added []config.Project
	var skipped []string
	group := ""
	err := h.ChangeList(u.Unix, func(l lists.PersonalList) (lists.PersonalList, error) {
		added, skipped, group = nil, nil, ""
		for _, e := range entries {
			if len(l.CopiesOf(e.Repo)) > 0 {
				skipped = append(skipped, e.Repo)
				continue
			}
			base := GitHub.DefaultName(e.Repo, "")
			disk, err := groups.OnDisk(h, u, base, "")
			if err != nil {
				return l, err
			}
			p := config.Project{Name: lists.FreeName(l, base, disk), Repo: e.Repo, Label: e.Label, Branch: e.Branch,
				Origin: "given:" + admin.Login, Added: now}
			if l, err = l.WithCopy(p); err != nil {
				return l, err
			}
			added = append(added, p)
		}
		if g != nil && len(added) > 0 {
			slug := groups.GroupSlug(g.Name)
			disk, err := groups.OnDisk(h, u, slug, "")
			if err != nil {
				return l, err
			}
			group = lists.FreeName(l, slug, disk)
			return l.WithGroup(config.Workspace{Name: group, Label: g.Label, Members: added, Catalog: g.Name}, "")
		}
		return l, nil
	})
	if err != nil {
		return nil, err
	}
	what := "repo=" + entries[0].Repo
	if g != nil {
		what = "group=" + g.Name
	}
	names := []string{}
	for _, p := range added {
		names = append(names, p.Name)
	}
	if skipped == nil {
		skipped = []string{}
	}
	shown := group
	if shown == "" {
		shown = "-"
	}
	audit.Log("give", fmt.Sprintf("%s to=%s account=%s copies=%s group=%s skipped=%s", what, u.Login, u.Unix,
		groups.ReprList(names), shown, groups.ReprList(skipped)), admin.Login)
	notes := []string{}
	for _, p := range added {
		if err := GitHub.CoverNewRepoFor(h, u, p.Repo); err != nil {
			return nil, err
		}
		if _, err := StartClone(h, u, p, false); err != nil {
			if !refused.Is(err) { // the copy stays on their list: Get my copy tries again
				return nil, err
			}
			notes = append(notes, p.Name+": "+err.Error())
		}
	}
	return pyjson.NewOrdered("login", u.Login, "ok", true, "added", names, "skipped", skipped, "group", group,
		"notes", notes), nil
}
