package options

// Option values (settings, not secrets): per repository, per repository branch, per copy,
// and the recipe (how a repository runs, from the person's own copy of it).

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	gh "github.com/treehousetim/tinyguy/internal/helper/github"
	"github.com/treehousetim/tinyguy/internal/helper/secrets"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/serve"
	"github.com/treehousetim/tinyguy/internal/users"
)

// OptionsDB is OPTIONS_DB: option values (settings, not secrets): per repository, per
// repository branch, per copy.
var OptionsDB = func() string {
	if v := os.Getenv("TINYGUY_OPTIONS_DB"); v != "" {
		return v
	}
	return "/var/lib/tinyguy/options.json"
}()

func init() {
	helper.Register("options_get", helper.ReadOnly, opOptionsGet)
	helper.Register("options_set", helper.Changes, opOptionsSet)
	helper.Register("recipe", helper.ReadOnly, opRecipe)
}

func sortStrings(xs []string) { sort.Strings(xs) }

// level is one of a copy's option levels: its name (repository, branch <b>, copy) and values.
type level struct {
	name   string
	values map[string]any
}

// RepoKey is repo_key: the key repo has in an options table (repositories compared
// without regard to case): the one already there, else repo.
func RepoKey(table map[string]any, repo string) string {
	for _, k := range gh.SortedKeys(table) {
		if strings.EqualFold(k, repo) {
			return k
		}
	}
	return repo
}

// sub is table[key] when it is an object, else an empty one.
func sub(table map[string]any, key string) map[string]any {
	if m := gh.Map(table[key]); m != nil {
		return m
	}
	return map[string]any{}
}

// optionLevels is option_levels.
func optionLevels(d helper.Dict, repo, branch, unix, copyName string) []level {
	repos, branches, copies := sub(d, "repo"), sub(d, "branch"), sub(d, "copy")
	byBranch := sub(branches, RepoKey(branches, repo))
	bname, bvals := "branch", map[string]any{}
	if branch != "" {
		bname, bvals = "branch "+branch, sub(byBranch, branch)
	}
	return []level{{"repository", sub(repos, RepoKey(repos, repo))}, {bname, bvals}, {"copy", sub(sub(copies, unix), copyName)}}
}

// originMatches is origin_matches: is the copy's folder a clone of the repository its list
// entry names (its origin, compared without regard to case)?
func originMatches(facts helper.Dict, p config.Project) bool {
	return pystr.Truthy(facts["git"]) && strings.ToLower(gh.Str(facts["repo"])) == strings.ToLower(p.Repo)
}

// copyFacts is _copy_facts: u_copy_facts as the person: git, repo, branch, declared,
// error; and the declared options' names in the order the repository's file has them.
func copyFacts(u *users.User, copyPath string) (helper.Dict, []string, error) {
	raw, err := person.RunAs(u.Unix, "provision.u_copy_facts", []any{copyPath}, 60*time.Second)
	if err != nil {
		return nil, nil, err
	}
	f := helper.DecodeDict(raw)
	var parts map[string]json.RawMessage
	_ = json.Unmarshal(raw, &parts)
	keys := gh.ObjectKeys(parts["declared"])
	if pystr.Truthy(f["git"]) {
		b := gh.Str(f["branch"])
		if b == "" {
			b = "x"
		}
		if !config.BranchOK(b) {
			f["branch"] = "" // not a branch name: no branch level
		}
	}
	return f, keys, nil
}

// effective is one option's value and where it came from.
type effective struct {
	Value  any    `json:"value"`
	Source string `json:"source"`
}

// effectiveOptions is serve.effective_options: {NAME: {value, source}}: the declared
// default, then each level in order (repository, branch, copy), the last one that sets a
// name wins. Undeclared names are included. keys: the declared names' order.
func effectiveOptions(keys []string, declared map[string]any, levels []level) *pyjson.Ordered {
	out := pyjson.NewOrdered()
	for _, n := range keys {
		if d, ok := declared[n]; ok {
			out.Set(n, &effective{gh.Map(d)["default"], "default"})
		}
	}
	for _, l := range levels {
		for _, n := range gh.SortedKeys(l.values) {
			out.Set(n, &effective{l.values[n], l.name})
		}
	}
	return out
}

// copyAndProject is _copy_and_project: the person, their list entry for the request's
// name, its folder, and its facts.
func copyAndProject(h *helper.Helper, req helper.Request) (*users.User, config.Project, string, helper.Dict, []string, error) {
	var p config.Project
	u, err := h.Active(req)
	if err != nil {
		return nil, p, "", nil, nil, err
	}
	name := req.Str("name")
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, p, "", nil, nil, err
	}
	found := false
	for _, x := range l.Copies {
		if x.Name == name {
			p, found = x, true
			break
		}
	}
	if !found {
		return nil, p, "", nil, nil, helper.Refusedf("no project called %s", name)
	}
	if h.DryRun {
		return u, p, filepath.Join("/nonexistent", name), helper.Dict{"git": true, "repo": p.Repo, "branch": req.Str("branch"),
			"declared": map[string]any{}, "error": ""}, []string{}, nil
	}
	home, err := h.Home(u.Unix)
	if err != nil {
		return nil, p, "", nil, nil, err
	}
	copyPath := filepath.Join(home, "projects", name)
	facts, keys, err := copyFacts(u, copyPath)
	if err != nil {
		return nil, p, "", nil, nil, err
	}
	if !pystr.Truthy(facts["git"]) {
		return nil, p, "", nil, nil, helper.Refusedf("you have no copy of %s yet", name)
	}
	return u, p, copyPath, facts, keys, nil
}

// maySetShared is _may_set_shared: repository and branch values reach everyone's copies
// of the repository (every project made from it, whoever added it): admins only.
func maySetShared(u *users.User, p config.Project) bool {
	return u.IsAdmin()
}

// getOr is d.get(k, def).
func getOr(d map[string]any, k string, def any) any {
	if v, ok := d[k]; ok {
		return v
	}
	return def
}

func opOptionsGet(h *helper.Helper, req helper.Request) (any, error) {
	u, p, _, facts, keys, err := copyAndProject(h, req)
	if err != nil {
		return nil, err
	}
	d, err := Options(h)
	if err != nil {
		return nil, err
	}
	declared := gh.Map(facts["declared"])
	if declared == nil {
		declared = map[string]any{}
	}
	branch := getOr(facts, "branch", "")
	levels := optionLevels(d, p.Repo, gh.Str(branch), u.Unix, p.Name)
	declOut := pyjson.NewOrdered()
	for _, k := range keys {
		if v, ok := declared[k]; ok {
			declOut.Set(k, v)
		}
	}
	return helper.Ok("repo", p.Repo, "branch", branch, "declared", declOut, "error", getOr(facts, "error", ""),
		"levels", pyjson.NewOrdered("repo", levels[0].values, "branch", levels[1].values, "copy", levels[2].values),
		"effective", effectiveOptions(keys, declared, levels),
		"may_set_shared", maySetShared(u, p)), nil
}

func opOptionsSet(h *helper.Helper, req helper.Request) (any, error) {
	u, p, _, facts, _, err := copyAndProject(h, req)
	if err != nil {
		return nil, err
	}
	lvl := req.Str("level")
	key := pystr.Strip(req.Str("key"))
	var value *string
	if v := req["value"]; v != nil {
		s := pystr.Str(v)
		value = &s
	}
	if lvl != "repo" && lvl != "branch" && lvl != "copy" {
		return nil, helper.Refused("level must be repo, branch or copy")
	}
	if !serve.OptionNameOK(key) {
		return nil, helper.Refused("names are UPPER_CASE letters, digits and _ (and not one Tiny Guy sets itself, like PORT)")
	}
	if !serve.OptionAllowed(key) {
		return nil, helper.Refusedf("%s changes how programs start (a loader, hook or tool setting), so it can't be an option", key)
	}
	declared := gh.Map(facts["declared"])
	if lvl != "copy" {
		if !maySetShared(u, p) {
			return nil, helper.Refused("repository and branch values reach everyone's copies: admins set them")
		}
		if _, ok := declared[key]; !ok {
			return nil, helper.Refusedf("%s isn't declared in the repository's .tinyguy.toml [options]; "+
				"set undeclared variables on your own copy", key)
		}
		if strings.ToLower(gh.Str(facts["repo"])) != strings.ToLower(p.Repo) {
			origin := gh.Str(facts["repo"])
			if origin == "" {
				origin = "not set"
			}
			return nil, helper.Refusedf("your copy of %s isn't a clone of %s (its origin is %s)", p.Name, p.Repo, origin)
		}
	}
	if value != nil {
		if !serve.OptionValueOK(*value) {
			return nil, helper.Refused("a value is one line of text, up to 500 characters, with no control characters")
		}
		if o := gh.Map(declared[key]); len(o) > 0 {
			if t := o["type"]; t == "bool" || t == "choice" {
				choices := gh.Strs(o["choices"])
				in := false
				for _, c := range choices {
					in = in || c == *value
				}
				if !in {
					return nil, helper.Refusedf("%s is one of: %s", key, strings.Join(choices, ", "))
				}
			}
		}
	}
	d, err := Options(h)
	if err != nil {
		return nil, err
	}
	branch := gh.Str(facts["branch"])
	// child is table[key] as an object, made (or replaced) when it isn't one.
	child := func(table map[string]any, key string) map[string]any {
		m := gh.Map(table[key])
		if m == nil {
			m = map[string]any{}
			table[key] = m
		}
		return m
	}
	var bucket map[string]any
	switch lvl {
	case "repo":
		repos := child(d, "repo")
		bucket = child(repos, RepoKey(repos, p.Repo))
	case "branch":
		if branch == "" {
			return nil, helper.Refused("this copy isn't on a branch")
		}
		branches := child(d, "branch")
		bucket = child(child(branches, RepoKey(branches, p.Repo)), branch)
	default:
		bucket = child(child(child(d, "copy"), u.Unix), p.Name)
	}
	if value == nil {
		delete(bucket, key)
	} else {
		bucket[key] = *value
	}
	if err := SaveOptions(h, d); err != nil {
		return nil, err
	}
	// every copy whose options this changes: yours, or (repo / branch) everyone's copies of
	// it; each read and written as its person
	if !h.DryRun {
		if err := rewriteCopies(h, u, p, lvl, branch, d); err != nil {
			return nil, err
		}
	}
	// the key only: values can be private
	where := p.Repo
	if lvl == "branch" {
		where += "@" + branch
	}
	if lvl == "copy" {
		where += "/" + p.Name
	}
	done := "set"
	if value == nil {
		done = "cleared"
	}
	audit.Log("option", fmt.Sprintf("%s=%s %s %s", lvl, where, key, done), u.Login)
	restart := getOr(gh.Map(declared[key]), "restart", "")
	return helper.Ok("restart", restart), nil
}

func rewriteCopies(h *helper.Helper, u *users.User, p config.Project, lvl, branch string, d helper.Dict) error {
	reg, err := h.Registry()
	if err != nil {
		return err
	}
	for _, other := range reg.Users {
		if other.Status != "active" || !helper.AccountExists(other.Unix) || (lvl == "copy" && other.Unix != u.Unix) {
			continue
		}
		home, err := h.Home(other.Unix)
		if err != nil {
			return err
		}
		l, err := h.List(other.Unix)
		if err != nil {
			if _, ok := refused.As(err); !ok {
				return err
			}
			slog.Warn(fmt.Sprintf("options for %s: %s", other.Unix, err))
			continue
		}
		for _, q := range l.CopiesOf(p.Repo) {
			if lvl == "copy" && q.Name != p.Name {
				continue
			}
			c2 := filepath.Join(home, "projects", q.Name)
			err := func() error {
				f2, _, err := copyFacts(other, c2)
				if err != nil {
					return err
				}
				if pystr.Truthy(f2["git"]) && (lvl != "branch" || gh.Str(f2["branch"]) == branch) {
					_, err = WriteOptionsEnv(h, other, q, c2, d, f2)
				}
				return err
			}()
			if err != nil {
				slog.Warn(fmt.Sprintf("options for %s/%s: %s", other.Unix, q.Name, err))
			}
		}
	}
	return nil
}

// opRecipe: how a repository runs, from the person's own copy of it (any of them).
func opRecipe(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	repo := req.Str("repo")
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	known, err := h.KnownRepos(u.Unix, c)
	if err != nil {
		return nil, err
	}
	onList := false
	for _, r := range known {
		onList = onList || strings.ToLower(r) == strings.ToLower(repo)
	}
	if !onList {
		return nil, helper.Refusedf("%s isn't on this server's list", repo)
	}
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, p := range l.CopiesOf(repo) {
		names = append(names, p.Name)
	}
	if h.DryRun {
		from := ""
		if len(names) > 0 {
			from = names[0]
		}
		return helper.Ok("repo", repo, "from", from, "describe", serve.Describe("/nonexistent")), nil
	}
	have, err := h.CopiesPresent(u.Unix, names)
	if err != nil {
		return nil, err
	}
	if len(have) == 0 {
		return helper.Ok("repo", repo, "from", "", "note", "Get a copy first: the settings are worked out from it."), nil
	}
	r, err := person.AsUser(u.Unix, []string{filepath.Join(config.RepoRoot, "bin", "tinyguy"), "serve", "describe", have[0]},
		person.Opts{Timeout: 90 * time.Second})
	if err != nil {
		return nil, err
	}
	out := []byte(strings.TrimSpace(r.Stdout))
	if !json.Valid(out) {
		return nil, helper.Refused("couldn't read its settings: " + gh.LastLine(r.Stderr))
	}
	dop, err := secrets.DopplerRepoState(h, c, u, repo)
	if err != nil {
		return nil, err
	}
	return helper.Ok("repo", repo, "from", have[0], "describe", json.RawMessage(out), "doppler", dop), nil
}
