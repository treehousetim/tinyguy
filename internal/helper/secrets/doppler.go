package secrets

// Doppler tokens.
//
// A token is its own thing: a name, an owner, private or shared, and the repositories
// it's applied to (any on the list). Values live in /etc/tinyguy/doppler/tokens/<id>: a
// private one is readable by its owner only, a shared one by the dev group (every
// account). Each person's account has a link per repository,
// ~/.config/tinyguy/doppler/<owner>__<repo>.token, pointing at the token their copies
// use: their own token applied to it (newest first), else a shared one (newest first).
// Copies, Claude and terminals just read that link.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	gh "github.com/treehousetim/tinyguy/internal/helper/github"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/serve"
	"github.com/treehousetim/tinyguy/internal/users"
)

// DopplerTokenRE is DOPPLER_TOKEN_RE: personal (dp.pt.), CLI (dp.ct.), service (dp.st.),
// service account (dp.sa.). A service token names its config too: dp.st.dev.xxxx (or
// dp.st.dev_personal.xxxx).
var DopplerTokenRE = regexp.MustCompile(`^dp\.(pt|ct|st|sa)\.(?:[A-Za-z0-9_-]{1,80}\.)?[A-Za-z0-9_-]{20,200}$`)

func init() {
	helper.Register("doppler_list", helper.Changes, opDopplerList)
	helper.Register("doppler_add", helper.Changes, opDopplerAdd)
	helper.Register("doppler_update", helper.Changes, opDopplerUpdate)
	helper.Register("doppler_delete", helper.Changes, opDopplerDelete)
}

func tdir() string  { return filepath.Join(serve.DopplerDir, "tokens") }
func tmeta() string { return filepath.Join(serve.DopplerDir, "tokens.json") }

// tokenHex is secrets.token_hex(n).
func tokenHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func prepareDirs() (int, error) {
	gid, err := gh.DevGID()
	if err != nil {
		return 0, err
	}
	for _, d := range []string{serve.DopplerDir, tdir()} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return 0, err
		}
		if err := gh.Chown(d, 0, gid); err != nil {
			return 0, err
		}
		if err := os.Chmod(d, 0o750); err != nil {
			return 0, err
		}
	}
	return gid, nil
}

// A token's fields, as the file has them.
func owner(t map[string]any) string  { return gh.Str(t["owner"]) }
func isShared(t map[string]any) bool { return pystr.Truthy(t["shared"]) }
func repos(t map[string]any) []string {
	return gh.Strs(t["repos"])
}

func mineOf(t map[string]any, login string) bool {
	return strings.ToLower(owner(t)) == strings.ToLower(login)
}

func has(xs []string, x string) bool {
	for _, e := range xs {
		if e == x {
			return true
		}
	}
	return false
}

// resolve is _resolve: the token a person's copies of repo use: their own applied to it
// (newest first), else a shared one (newest first); "" when none.
func resolve(tokens helper.Dict, login, repo string) string {
	var mine, shared []map[string]any
	for _, k := range gh.SortedKeys(tokens) {
		t := gh.Map(tokens[k])
		if t == nil || !has(repos(t), repo) {
			continue
		}
		if mineOf(t, login) {
			mine = append(mine, t)
		} else if isShared(t) {
			shared = append(shared, t)
		}
	}
	for _, group := range [][]map[string]any{mine, shared} {
		if len(group) > 0 {
			best := group[0]
			for _, t := range group[1:] {
				if gh.Num(t["created"]) > gh.Num(best["created"]) {
					best = t
				}
			}
			return gh.Str(best["id"])
		}
	}
	return ""
}

// asInt is int(x) of a number in a file (def when it isn't one).
func asInt(v any, def int64) int64 {
	switch x := v.(type) {
	case json.Number, float64, int, int64:
		return int64(gh.Num(x))
	}
	return def
}

// migrateDoppler is _migrate_doppler: tokens kept the earlier way (one per person per
// repository, or one shared per repository) become tokens like any other, once.
func migrateDoppler(h *helper.Helper, c *config.Config) (helper.Dict, error) {
	tokens, err := Tokens(h)
	if err != nil || h.DryRun {
		return tokens, err
	}
	changed := false
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	inUse, err := h.ReposInUse(c)
	if err != nil {
		return nil, err
	}
	olds, _ := filepath.Glob(filepath.Join(serve.DopplerDir, "*__*.token"))
	sort.Strings(olds)
	for _, old := range olds { // shared per repository
		base := filepath.Base(old)
		repo := strings.Replace(strings.TrimSuffix(base, ".token"), "__", "/", 1)
		js := strings.TrimSuffix(old, ".token") + ".json"
		meta := map[string]any{}
		if b, err := os.ReadFile(js); err == nil {
			meta = helper.DecodeDict(b)
		}
		ownerLogin := gh.Str(meta["by"])
		if ownerLogin == "" {
			for _, u := range reg.Users {
				if u.Role == "admin" {
					ownerLogin = u.Login
					break
				}
			}
		}
		ownerUnix := c.AdminAccount
		if ou := reg.ByLogin(ownerLogin); ou != nil {
			ownerUnix = ou.Unix
		}
		value, err := os.ReadFile(old)
		if err != nil {
			return nil, err
		}
		tid := tokenHex(6)
		tokens[tid] = map[string]any{"id": tid, "name": strings.SplitN(repo, "/", 2)[1] + " (shared)", "owner": ownerLogin,
			"owner_unix": ownerUnix, "shared": true, "repos": []string{repo},
			"created": asInt(meta["at"], gh.Now().Unix())}
		if err := WriteValue(h, tid, string(value), true, ""); err != nil {
			return nil, err
		}
		if err := os.Remove(old); err != nil {
			return nil, err
		}
		if err := gh.RemoveMissingOK(js); err != nil {
			return nil, err
		}
		changed = true
	}
	for _, u := range reg.Users { // each person's own
		if u.Status != "active" || !helper.AccountExists(u.Unix) {
			continue
		}
		home, err := h.Home(u.Unix)
		if err != nil {
			return nil, err
		}
		// read as them: only files they can read themselves
		d := filepath.Join(home, ".config", "tinyguy", "doppler")
		found, err := person.Call[[][]any](u.Unix, "provision.u_read_files", 30*time.Second, d, "*__*.token")
		if err != nil {
			if !gh.IsAsUserError(err) {
				return nil, err
			}
			slog.Warn(fmt.Sprintf("Doppler tokens of %s: %s", u.Unix, err))
			continue
		}
		for _, f := range found {
			if len(f) < 3 {
				continue
			}
			fname, value := gh.Str(f[0]), gh.Str(f[1])
			repo := strings.Replace(strings.TrimSuffix(fname, ".token"), "__", "/", 1)
			if !has(inUse, repo) || !DopplerTokenRE.MatchString(pystr.Strip(value)) {
				continue
			}
			tid := tokenHex(6)
			tokens[tid] = map[string]any{"id": tid, "name": strings.SplitN(repo, "/", 2)[1], "owner": u.Login,
				"owner_unix": u.Unix, "shared": false, "repos": []string{repo}, "created": asInt(f[2], 0)}
			if err := WriteValue(h, tid, value, false, u.Unix); err != nil {
				return nil, err
			}
			if _, err := person.RunAs(u.Unix, "provision.u_unlink", []any{filepath.Join(d, fname)}, 30*time.Second); err != nil {
				return nil, err
			}
			changed = true
		}
	}
	if changed {
		if err := SaveTokens(h, tokens); err != nil {
			return nil, err
		}
		audit.Log("doppler-migrate", fmt.Sprintf("tokens=%d", len(tokens)), "tinyguy")
	}
	return tokens, nil
}

// repoRefs is _repo_refs: each repository in use on this machine (lists.repos_in_use) ->
// the Doppler project/configs it reads: from any copy of it on any person's list (the
// machine account's too), each person's read as them.
func repoRefs(h *helper.Helper, c *config.Config) (map[string][]string, error) {
	inUse, err := h.ReposInUse(c)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	key := map[string]string{}
	for _, r := range inUse {
		out[r] = []string{}
		key[strings.ToLower(r)] = r
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	var accounts []string
	for _, u := range reg.Users {
		if u.Status == "active" && helper.AccountExists(u.Unix) {
			accounts = append(accounts, u.Unix)
		}
	}
	if helper.AccountExists(c.AdminAccount) {
		accounts = append(accounts, c.AdminAccount)
	}
	allFound := func() bool {
		for _, v := range out {
			if len(v) == 0 {
				return false
			}
		}
		return true
	}
	for _, unix := range accounts {
		if allFound() {
			break
		}
		l, err := h.List(unix)
		if err != nil {
			if _, ok := refused.As(err); !ok {
				return nil, err
			}
			slog.Warn(fmt.Sprintf("Doppler references in %s's copies: %s", unix, err))
			continue
		}
		var todo []config.Project
		for _, p := range l.Copies {
			if r, ok := key[strings.ToLower(p.Repo)]; ok && len(out[r]) == 0 {
				todo = append(todo, p)
			}
		}
		if len(todo) == 0 {
			continue
		}
		names := make([]string, len(todo))
		for i, p := range todo {
			names[i] = p.Name
		}
		home, err := h.Home(unix)
		if err != nil {
			return nil, err
		}
		refs, err := person.Call[map[string]any](unix, "provision.u_doppler_refs", 60*time.Second, home, names)
		if err != nil {
			if !gh.IsAsUserError(err) {
				return nil, err
			}
			slog.Warn(fmt.Sprintf("Doppler references in %s's copies: %s", unix, err))
			continue
		}
		for _, p := range todo {
			r := key[strings.ToLower(p.Repo)]
			if got := gh.Strs(refs[p.Name]); len(out[r]) == 0 && pystr.Truthy(refs[p.Name]) {
				out[r] = got
			}
		}
	}
	return out, nil
}

// check is _check: can this token read what each repository reads?
// {repo: {ref: can read | no access}}.
func check(u *users.User, value string, repoList []string, refs map[string][]string) (*pyjson.Ordered, error) {
	out := pyjson.NewOrdered()
	for _, repo := range repoList {
		res := pyjson.NewOrdered()
		for _, ref := range refs[repo] {
			proj, conf, _ := strings.Cut(ref, "/")
			r, err := person.AsUser(u.Unix, []string{"doppler", "secrets", "--project", proj, "--config", conf, "--only-names",
				"--json", "--no-check-version"}, person.Opts{Timeout: 30 * time.Second, ExtraEnv: map[string]string{"DOPPLER_TOKEN": value}})
			if err != nil {
				return nil, err
			}
			if r.Code == 0 {
				res.Set(ref, "can read")
			} else {
				res.Set(ref, "no access")
			}
		}
		out.Set(repo, res)
	}
	return out, nil
}

// cantRead is the check's failures: "<repo>: <ref>" each.
func cantRead(chk *pyjson.Ordered) []string {
	var bad []string
	for _, repo := range chk.Keys() {
		v, _ := chk.Get(repo)
		res := v.(*pyjson.Ordered)
		for _, ref := range res.Keys() {
			if x, _ := res.Get(ref); x != "can read" {
				bad = append(bad, repo+": "+ref)
			}
		}
	}
	return bad
}

func public(t map[string]any, login, role string) *pyjson.Ordered {
	mine := mineOf(t, login)
	return pyjson.NewOrdered("id", t["id"], "name", t["name"], "owner", t["owner"], "shared", t["shared"],
		"repos", t["repos"], "created", t["created"], "mine", mine, "can_edit", mine, "can_delete", mine || role == "admin")
}

func opDopplerList(h *helper.Helper, req helper.Request) (any, error) {
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	// admin: the request says so and the person is one (an admin viewing as a member, or a
	// member's request that claims the role, sees what a member sees)
	role := "member"
	if gh.GhIsAdmin(req, u) {
		role = "admin"
	}
	tokens, err := migrateDoppler(h, c)
	if err != nil {
		return nil, err
	}
	if err := Relink(h, c, tokens); err != nil {
		return nil, err
	}
	type row struct {
		o    *pyjson.Ordered
		mine bool
		name string
	}
	var visible []row
	for _, k := range gh.SortedKeys(tokens) {
		t := gh.Map(tokens[k])
		if t == nil {
			continue
		}
		if isShared(t) || mineOf(t, u.Login) || role == "admin" {
			visible = append(visible, row{public(t, u.Login, role), mineOf(t, u.Login), strings.ToLower(gh.Str(t["name"]))})
		}
	}
	sort.SliceStable(visible, func(i, j int) bool {
		if visible[i].mine != visible[j].mine {
			return visible[i].mine
		}
		return visible[i].name < visible[j].name
	})
	refs := map[string][]string{}
	if !h.DryRun {
		if refs, err = repoRefs(h, c); err != nil {
			return nil, err
		}
	}
	known, err := h.KnownRepos(u.Unix, c)
	if err != nil {
		return nil, err
	}
	using := map[string]string{}
	for _, repo := range known {
		using[repo] = resolve(tokens, u.Login, repo)
	}
	tokensOut := make([]*pyjson.Ordered, len(visible))
	for i, v := range visible {
		tokensOut[i] = v.o
	}
	reposOut := []*pyjson.Ordered{}
	for _, r := range gh.SortedKeys(using) {
		d := refs[r]
		if d == nil {
			d = []string{}
		}
		reposOut = append(reposOut, pyjson.NewOrdered("repo", r, "doppler", d, "using", using[r]))
	}
	return helper.Ok("tokens", tokensOut, "repos", reposOut), nil
}

// cleanRepos is _clean_repos: the repositories a token is applied to: each one this server
// knows for them (or already in keep, the token's own: a repository since removed from
// the catalog stays), in its known spelling.
func cleanRepos(h *helper.Helper, c *config.Config, u *users.User, list any, keep []string) ([]string, error) {
	known, err := h.KnownRepos(u.Unix, c)
	if err != nil {
		return nil, err
	}
	spell := map[string]string{}
	for _, r := range append(append([]string{}, keep...), known...) {
		spell[strings.ToLower(r)] = r
	}
	l, ok := list.([]any)
	if !ok {
		if ss, isSS := list.([]string); isSS {
			for _, s := range ss {
				l = append(l, s)
			}
		} else {
			return nil, helper.Refused("repos must be a list")
		}
	}
	out := []string{}
	for _, r := range l {
		s, ok := spell[strings.ToLower(pystr.Str(r))]
		if !ok {
			return nil, helper.Refusedf("%s isn't on this server's list", pystr.Str(r))
		}
		if !has(out, s) {
			out = append(out, s)
		}
	}
	return out, nil
}

func validName(name string) bool { return gh.ValidName(name) }

func pyBool(b bool) string {
	if b {
		return "True"
	}
	return "False"
}

func opDopplerAdd(h *helper.Helper, req helper.Request) (any, error) {
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	name := pystr.Strip(req.Str("name"))
	value := pystr.Strip(req.Str("token"))
	shared := req.Bool("shared")
	if !validName(name) {
		return nil, helper.Refused("give it a name (one line, up to 60 characters)")
	}
	if !DopplerTokenRE.MatchString(value) {
		return nil, helper.Refused("that isn't a Doppler token (a service token starts with dp.st.)")
	}
	var list any = []any{}
	if req.Has("repos") {
		list = req["repos"]
	}
	repoList, err := cleanRepos(h, c, u, list, nil)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("id", "dry", "check", pyjson.NewOrdered()), nil
	}
	r, err := person.AsUser(u.Unix, []string{"doppler", "me", "--json", "--no-check-version"},
		person.Opts{Timeout: 30 * time.Second, ExtraEnv: map[string]string{"DOPPLER_TOKEN": value}})
	if err != nil {
		return nil, err
	}
	if r.Code != 0 {
		return nil, helper.Refused("Doppler didn't accept that token: " + gh.LastLine(r.Stderr))
	}
	refs, err := repoRefs(h, c)
	if err != nil {
		return nil, err
	}
	chk, err := check(u, value, repoList, refs)
	if err != nil {
		return nil, err
	}
	if bad := cantRead(chk); len(bad) > 0 {
		return nil, helper.Refused("that token can't read " + strings.Join(bad, "; "))
	}
	tokens, err := migrateDoppler(h, c)
	if err != nil {
		return nil, err
	}
	tid := tokenHex(6)
	tokens[tid] = map[string]any{"id": tid, "name": name, "owner": u.Login, "owner_unix": u.Unix, "shared": shared,
		"repos": repoList, "created": gh.Now().Unix()}
	if err := WriteValue(h, tid, value, shared, u.Unix); err != nil {
		return nil, err
	}
	if err := SaveTokens(h, tokens); err != nil {
		return nil, err
	}
	if err := Relink(h, c, tokens); err != nil {
		return nil, err
	}
	audit.Log("doppler-add", fmt.Sprintf("id=%s name=%s shared=%s repos=%s", tid, name, pyBool(shared), strings.Join(repoList, ",")), u.Login)
	return helper.Ok("id", tid, "check", chk), nil
}

func opDopplerUpdate(h *helper.Helper, req helper.Request) (any, error) {
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	tokens, err := migrateDoppler(h, c)
	if err != nil {
		return nil, err
	}
	t := gh.Map(tokens[req.Str("id")])
	if len(t) == 0 {
		return nil, helper.Refused("no such token")
	}
	if !mineOf(t, u.Login) {
		return nil, helper.Refused("only its owner can change a token")
	}
	chk := pyjson.NewOrdered()
	if req.Has("name") {
		name := pystr.Strip(pystr.Str(req["name"]))
		if !validName(name) {
			return nil, helper.Refused("give it a name (one line, up to 60 characters)")
		}
		t["name"] = name
	}
	if req.Has("repos") {
		repoList, err := cleanRepos(h, c, u, req["repos"], repos(t))
		if err != nil {
			return nil, err
		}
		var added []string
		for _, r := range repoList {
			if !has(repos(t), r) {
				added = append(added, r)
			}
		}
		if len(added) > 0 && !h.DryRun {
			b, err := os.ReadFile(filepath.Join(tdir(), gh.Str(t["id"])))
			if err != nil {
				return nil, err
			}
			refs, err := repoRefs(h, c)
			if err != nil {
				return nil, err
			}
			if chk, err = check(u, pystr.Strip(string(b)), added, refs); err != nil {
				return nil, err
			}
			if bad := cantRead(chk); len(bad) > 0 {
				return nil, helper.Refused("that token can't read " + strings.Join(bad, "; "))
			}
		}
		t["repos"] = repoList
	}
	if req.Has("shared") && req.Bool("shared") != isShared(t) {
		t["shared"] = req.Bool("shared")
		if !h.DryRun {
			if err := WriteValue(h, gh.Str(t["id"]), "", isShared(t), gh.Str(t["owner_unix"])); err != nil {
				return nil, err
			}
		}
	}
	if !h.DryRun {
		if err := SaveTokens(h, tokens); err != nil {
			return nil, err
		}
		if err := Relink(h, c, tokens); err != nil {
			return nil, err
		}
	}
	audit.Log("doppler-update", fmt.Sprintf("id=%s name=%s shared=%s repos=%s", gh.Str(t["id"]), pystr.Str(t["name"]),
		pyBool(isShared(t)), strings.Join(repos(t), ",")), u.Login)
	return helper.Ok("check", chk), nil
}

func opDopplerDelete(h *helper.Helper, req helper.Request) (any, error) {
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	tokens, err := migrateDoppler(h, c)
	if err != nil {
		return nil, err
	}
	t := gh.Map(tokens[req.Str("id")])
	if len(t) == 0 {
		return nil, helper.Refused("no such token")
	}
	if !mineOf(t, u.Login) && !gh.GhIsAdmin(req, u) {
		return nil, helper.Refused("only its owner or an admin can delete a token")
	}
	id := gh.Str(t["id"])
	delete(tokens, id)
	if !h.DryRun {
		if err := gh.RemoveMissingOK(filepath.Join(tdir(), id)); err != nil {
			return nil, err
		}
		if err := SaveTokens(h, tokens); err != nil {
			return nil, err
		}
		if err := Relink(h, c, tokens); err != nil {
			return nil, err
		}
	}
	audit.Log("doppler-delete", fmt.Sprintf("id=%s name=%s owner=%s", id, pystr.Str(t["name"]), owner(t)), u.Login)
	return helper.Ok(), nil
}
