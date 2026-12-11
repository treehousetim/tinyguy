package github

// GitHub tokens.
//
// A fine-grained token covers one owner's repositories (an organization's, or a person's
// own), so a person may need several. Each lives in their own account:
// ~/.config/tinyguy/github/tokens/<id> (600) and tokens.json (name, GitHub login,
// repositories it can push to, expiry). An admin can also add a shared token, kept for
// the whole machine: /etc/tinyguy/github/tokens/<id> (root:dev 640, so every account
// reads it) and /etc/tinyguy/github/shared.json (root, 600), written by this helper only.
// repo/<owner>__<repo>.token links to the token a person's copies of that repository use:
// their own newest token covering it (../tokens/<id>), else the newest shared one covering
// it (/etc/tinyguy/github/tokens/<id>). git asks bin/git-credential-tinyguy first (it
// answers from that link), then gh; copies' terminals and Claude get GH_TOKEN from it; a
// person's first token is also gh's own login (the fallback, and the repo list).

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
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/users"
)

// GitHubDir is GITHUB_DIR: the shared GitHub tokens (an admin's, for everyone):
// tokens/<id> (root:dev 640) and shared.json (root, 600): name, owner, GitHub login,
// repositories it can push to, expiry.
var GitHubDir = func() string {
	if v := os.Getenv("TINYGUY_GITHUB_DIR"); v != "" {
		return v
	}
	return "/etc/tinyguy/github"
}()

// Dir is _gh_dir: their ~/.config/tinyguy/github (tests point it elsewhere).
var Dir = func(h *helper.Helper, u *users.User) (string, error) {
	home, err := h.Home(u.Unix)
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "tinyguy", "github"), nil
}

const readWrite = "read and write"

func init() {
	helper.Register("github", helper.Changes, fileLocked(opGithub))
	helper.Register("github_add", helper.Changes, fileLocked(opGithubAdd))
	helper.Register("github_list", helper.ReadOnly, opGithubList)
	helper.Register("github_remove", helper.Changes, fileLocked(opGithubRemove))
	helper.Register("github_share", helper.Changes, fileLocked(opGithubShare))
	helper.Register("github_recheck", helper.Changes, fileLocked(opGithubRecheck))
	helper.Register("repos", helper.ReadOnly, opRepos)
	helper.Register("repo_check", helper.ReadOnly, opRepoCheck)
	helper.Register("branches", helper.ReadOnly, opBranches)
	helper.RegisterCommand("github-recheck", func(h *helper.Helper) error { // tinyguy-github-recheck.timer
		RecheckEveryone(h)
		return nil
	})
}

// fileLock takes GitHubDir/.lock, an flock. Every load-change-save of shared.json or of a
// person's tokens.json holds it: the helper's GitHub operations (which also hold the
// change lock) and the github-recheck job, which runs in a process of its own. Neither then
// saves over a change the other made meanwhile.
func fileLock() (*config.Lock, error) {
	if err := os.MkdirAll(GitHubDir, 0o750); err != nil {
		return nil, err
	}
	return config.FileLock(filepath.Join(GitHubDir, ".lock"))
}

// fileLocked runs an operation holding fileLock.
func fileLocked(fn helper.OpFunc) helper.OpFunc {
	return func(h *helper.Helper, req helper.Request) (any, error) {
		l, err := fileLock()
		if err != nil {
			return nil, err
		}
		defer l.Unlock()
		return fn(h, req)
	}
}

// $1: a token id, whose file (the person's own) this script reads as them; empty: the
// token comes on stdin (github_add: the one being added; a shared one). Then the
// repositories; one line out per repository: <repo> <http code>. Exit 3: no such token file.
const ghCheckScript = `
if [ -n "${1:-}" ]; then tok=$(cat -- "$HOME/.config/tinyguy/github/tokens/$1") || exit 3
else read -r tok; fi
shift
for repo in "$@"; do
  code=$(printf 'header = "Authorization: Basic %s"\n' "$(printf 'x-access-token:%s' "$tok" | base64 -w0)" \
    | curl -s -o /dev/null -w '%{http_code}' --max-time 15 --config - "https://github.com/$repo.git/info/refs?service=git-receive-pack")
  echo "$repo $code"
done
`

// GitSetupScript is GIT_SETUP_SCRIPT: git asks Tiny Guy's helper first, then gh's.
const GitSetupScript = `
key=credential.https://github.com
want=$(printf '\n%s\n%s' "$1" '!/usr/bin/gh auth git-credential')
[ "$(git config --global --get-all "$key.helper")" = "$want" ] && [ "$(git config --global "$key.useHttpPath")" = true ] && exit 0
git config --global --unset-all "$key.helper" 2>/dev/null
git config --global --add "$key.helper" ""
git config --global --add "$key.helper" "$1"
git config --global --add "$key.helper" '!/usr/bin/gh auth git-credential'
git config --global "$key.useHttpPath" true
`

// Shared tokens: root's files, outside every home.
func sharedTokens() string { return filepath.Join(GitHubDir, "tokens") }

// readText is u_read_text as the person, with the Python's 30 s.
func readText(unix, path string) (string, bool, error) {
	v, err := person.Call[*string](unix, "provision.u_read_text", 30*time.Second, path)
	if err != nil || v == nil {
		return "", false, err
	}
	return *v, true, nil
}

// writeNew writes a new file of root's (mode 600 when it is made), replacing what was there.
func writeNew(path, data string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// prepareDirs is _gh_prepare_dirs: /etc/tinyguy/github and its tokens/: root:dev 750
// (every account can open them).
func prepareDirs() (int, error) {
	gid, err := DevGID()
	if err != nil {
		return 0, err
	}
	for _, d := range []string{GitHubDir, sharedTokens()} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return 0, err
		}
		if err := Chown(d, 0, gid); err != nil {
			return 0, err
		}
		if err := os.Chmod(d, 0o750); err != nil {
			return 0, err
		}
	}
	return gid, nil
}

// writeShared is _gh_write_shared: a shared token's value: root:dev 640, in place at once
// (a file beside it, renamed).
func writeShared(tid, token string) error {
	gid, err := prepareDirs()
	if err != nil {
		return err
	}
	f := filepath.Join(sharedTokens(), tid)
	tmp := filepath.Join(sharedTokens(), "."+tid+".tmp")
	if err := writeNew(tmp, token); err != nil {
		return err
	}
	if err := Chown(tmp, 0, gid); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, f)
}

// sharedValue is _gh_shared_value: a shared token's value ("" when it is gone or isn't one).
func sharedValue(tid string) string {
	if !TidRE.MatchString(tid) {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(sharedTokens(), tid))
	if err != nil {
		return ""
	}
	v := pystr.Strip(string(b))
	if TokenRE.MatchString(v) {
		return v
	}
	return ""
}

// activePeople is everyone active with an account on this machine.
func activePeople(h *helper.Helper) ([]*users.User, error) {
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	var out []*users.User
	for _, u := range reg.Users {
		if u.Status == "active" && helper.AccountExists(u.Unix) {
			out = append(out, u)
		}
	}
	return out, nil
}

// checker is _gh_checker: the account a shared token's push check runs in: its owner's,
// else another admin's (both can read it: they are in the dev group). "" when there is none.
func checker(h *helper.Helper, t map[string]any) (string, error) {
	people, err := activePeople(h)
	if err != nil {
		return "", err
	}
	owner := Str(t["owner_unix"])
	rank := func(u *users.User) int {
		n := 0
		if u.Unix != owner {
			n += 2
		}
		if u.Role != "admin" {
			n++
		}
		return n
	}
	sort.SliceStable(people, func(i, j int) bool { return rank(people[i]) < rank(people[j]) })
	if len(people) == 0 {
		return "", nil
	}
	return people[0].Unix, nil
}

// relinkEveryone is _gh_relink_everyone: after a shared token changed, every active
// person's links again.
func relinkEveryone(h *helper.Helper, shared helper.Dict) error {
	if h.DryRun {
		return nil
	}
	if shared == nil {
		var err error
		if shared, err = GhShared(h); err != nil {
			return err
		}
	}
	people, err := activePeople(h)
	if err != nil {
		return err
	}
	for _, u := range people {
		meta, err := GhMeta(h, u)
		if err == nil {
			err = GhRelink(h, u, meta, shared)
		}
		if err != nil {
			slog.Warn(fmt.Sprintf("GitHub links for %s: %s", u.Unix, err)) // the others still get theirs
		}
	}
	return nil
}

// gitSetup is _gh_git_setup: git: Tiny Guy's helper first (the repository's own token),
// then gh's. Left as it is when it is already so.
func gitSetup(u *users.User) error {
	h := "!" + filepath.Join(config.RepoRoot, "bin", "git-credential-tinyguy")
	_, err := person.AsUser(u.Unix, []string{"bash", "-c", GitSetupScript, "x", h}, person.Opts{Timeout: 20 * time.Second})
	return err
}

// identify is _gh_identify: (GitHub login, expiry) of a token, asked of GitHub as that
// account. Tests replace it.
var identify = func(unix, token string) (string, string, error) {
	r, err := person.AsUser(unix, []string{"gh", "api", "-i", "user"},
		person.Opts{Timeout: 30 * time.Second, ExtraEnv: map[string]string{"GH_TOKEN": token}})
	if err != nil {
		return "", "", err
	}
	if r.Code != 0 {
		return "", "", helper.Refused("GitHub didn't accept that token: " + LastLine(r.Stderr))
	}
	user, expires := "", ""
	for _, line := range pystr.SplitLines(r.Stdout, false) {
		if strings.HasPrefix(strings.ToLower(line), "github-authentication-token-expiration:") {
			expires = pystr.Strip(strings.SplitN(line, ":", 2)[1])
		}
		if strings.HasPrefix(pystr.Strip(line), "{") {
			var d map[string]any
			if json.Unmarshal([]byte(r.Stdout[strings.Index(r.Stdout, "{"):]), &d) == nil {
				if s, ok := d["login"].(string); ok {
					user = s
				}
			}
			break
		}
	}
	return user, expires, nil
}

// coverOrder is the repositories a push check looks at, in order.
func coverOrder(repos []string) []string {
	out := []string{}
	for _, r := range repos {
		if RepoRE.MatchString(r) {
			out = append(out, r)
		}
	}
	return out
}

// cover is _gh_cover: repository -> "read and write" or "no access", for a token (a push
// check: what GitHub would let it do, not what the account could). The token is given
// (being added, or a shared one), or named by id and read from their token file as them.
// Tests replace it.
var cover = func(h *helper.Helper, unix string, repos []string, token, tid string) ([]access, error) {
	if tid != "" && !TidRE.MatchString(tid) {
		return nil, helper.Refused("no such token")
	}
	repos = coverOrder(repos)
	if len(repos) == 0 {
		return []access{}, nil
	}
	o := person.Opts{Timeout: time.Duration(30+20*len(repos)) * time.Second}
	if tid == "" {
		in := token + "\n"
		o.Stdin = &in
	}
	chk, err := person.AsUser(unix, append([]string{"bash", "-c", ghCheckScript, "chk", tid}, repos...), o)
	if err != nil {
		return nil, err
	}
	if chk.Code == 3 {
		return nil, helper.Refused("no such token") // its file is gone or unreadable
	}
	codes := map[string]string{}
	for _, line := range pystr.SplitLines(chk.Stdout, false) {
		if k, v, ok := strings.Cut(line, " "); ok {
			codes[k] = v
		}
	}
	// the Python's dict: a repository named twice is one entry, where it first appeared
	out := []access{}
	seen := map[string]bool{}
	for _, r := range repos {
		if seen[r] {
			continue
		}
		seen[r] = true
		if pystr.Strip(codes[r]) == "200" {
			out = append(out, access{r, readWrite})
		} else {
			out = append(out, access{r, "no access"})
		}
	}
	return out, nil
}

// access is one repository's push check: "read and write" or "no access" (the Python's
// dict, in its order).
type access struct{ Repo, Access string }

// accessOf is res.get(repo).
func accessOf(res []access, repo string) string {
	for _, a := range res {
		if a.Repo == repo {
			return a.Access
		}
	}
	return ""
}

// granted is the repositories a check found it can push to, in its order.
func granted(res []access) []string {
	out := []string{}
	for _, a := range res {
		if a.Access == readWrite {
			out = append(out, a.Repo)
		}
	}
	return out
}

// coverShared is _gh_cover_shared: cover for a shared token (root reads it, the check runs
// in an admin's account with it on stdin). nil: its file is gone, or no account to run the
// check in.
func coverShared(h *helper.Helper, t map[string]any, tid string, repos []string) ([]access, error) {
	value := sharedValue(tid)
	unix, err := checker(h, t)
	if err != nil {
		return nil, err
	}
	if value == "" || unix == "" {
		return nil, nil
	}
	return cover(h, unix, repos, value, "")
}

// setDiff is sorted(a - b).
func setDiff(a, b []string) []string {
	in := map[string]bool{}
	for _, x := range b {
		in[x] = true
	}
	seen := map[string]bool{}
	out := []string{}
	for _, x := range a {
		if !in[x] && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

func changesNote(changes []*pyjson.Ordered) string {
	parts := make([]string, len(changes))
	for i, c := range changes {
		name, _ := c.Get("name")
		added, _ := c.Get("added")
		removed, _ := c.Get("removed")
		parts[i] = fmt.Sprintf("%s +%s -%s", pystr.Str(name), ReprList(added.([]string)), ReprList(removed.([]string)))
	}
	return strings.Join(parts, "; ")
}

// recheck tests one token's repositories again; nil when they didn't change.
func recheckOne(t map[string]any, tid string, got []string, shared bool) *pyjson.Ordered {
	before := Strs(t["repos"])
	var change *pyjson.Ordered
	if added, removed := setDiff(got, before), setDiff(before, got); len(added) > 0 || len(removed) > 0 {
		name := t["name"]
		if name == nil {
			name = ""
		}
		change = pyjson.NewOrdered("id", tid, "name", name, "added", added, "removed", removed)
		if shared {
			change.Set("shared", true)
		}
	}
	t["repos"], t["checked"] = got, Now().Unix()
	return change
}

// githubRecheck is github_recheck: test their tokens (or one) against every repository on
// the list again: GitHub permissions change (a repository granted or taken away, a token
// expired).
func githubRecheck(h *helper.Helper, u *users.User, only string) (*pyjson.Ordered, error) {
	meta, err := GhMeta(h, u)
	if err != nil {
		return nil, err
	}
	if _, ok := meta[only]; only != "" && !ok {
		return nil, helper.Refused("no such token")
	}
	repos, err := h.KnownRepos(u.Unix, nil)
	if err != nil {
		return nil, err
	}
	changes := []*pyjson.Ordered{}
	for _, tid := range SortedKeys(meta) {
		if only != "" && tid != only {
			continue
		}
		res, err := cover(h, u.Unix, repos, "", tid)
		if _, ok := refused.As(err); ok {
			continue
		}
		if err != nil {
			return nil, err
		}
		got := granted(res)
		if c := recheckOne(Map(meta[tid]), tid, got, false); c != nil {
			changes = append(changes, c)
		}
	}
	if err := GhWrite(h, u, "tokens.json", Dumps1(meta, false), 0o600); err != nil {
		return nil, err
	}
	if err := GhRelink(h, u, meta, nil); err != nil {
		return nil, err
	}
	if len(changes) > 0 {
		audit.Log("github", fmt.Sprintf("recheck %s: %s", u.Login, changesNote(changes)), u.Login)
	}
	return helper.Ok("changes", changes), nil
}

// githubRecheckShared is github_recheck_shared: the same for the shared tokens (or one);
// everyone's links again when one changed.
func githubRecheckShared(h *helper.Helper, only, actor string, relink bool) (*pyjson.Ordered, error) {
	gs, err := GhShared(h)
	if err != nil {
		return nil, err
	}
	if _, ok := gs[only]; only != "" && !ok {
		return nil, helper.Refused("no such token")
	}
	repos, err := h.ReposInUse(nil)
	if err != nil {
		return nil, err
	}
	changes := []*pyjson.Ordered{}
	for _, tid := range SortedKeys(gs) {
		if only != "" && tid != only {
			continue
		}
		t := Map(gs[tid])
		res, err := coverShared(h, t, tid, repos)
		if err != nil {
			return nil, err
		}
		if res == nil {
			continue
		}
		got := granted(res)
		if c := recheckOne(t, tid, got, true); c != nil {
			changes = append(changes, c)
		}
	}
	if len(gs) > 0 {
		if err := GhSaveShared(h, gs); err != nil {
			return nil, err
		}
	}
	if len(changes) > 0 {
		if relink {
			if err := relinkEveryone(h, gs); err != nil {
				return nil, err
			}
		}
		audit.Log("github", "recheck shared: "+changesNote(changes), actor)
	}
	return helper.Ok("changes", changes), nil
}

// RecheckEveryone is recheck_everyone: the daily recheck (tinyguy-github-recheck.timer):
// the shared tokens, then everyone's. The number of tokens whose repositories changed.
func RecheckEveryone(h *helper.Helper) int {
	n := 0
	// Each step holds fileLock while it reads, checks and writes its file, released
	// between them so the helper's GitHub operations wait for one step at most.
	withLock := func(fn func() error) error {
		l, err := fileLock()
		if err != nil {
			return err
		}
		defer l.Unlock()
		return fn()
	}
	var r *pyjson.Ordered
	if err := withLock(func() (err error) {
		r, err = githubRecheckShared(h, "", "tinyguy", false)
		return err
	}); err != nil { // people's own tokens are still checked
		slog.Warn(fmt.Sprintf("recheck shared: %s", err))
	} else {
		c, _ := r.Get("changes")
		n += len(c.([]*pyjson.Ordered))
	}
	shared, _ := GhShared(h)
	people, err := activePeople(h)
	if err != nil {
		slog.Warn(fmt.Sprintf("recheck: %s", err))
	}
	for _, u := range people {
		err := withLock(func() error {
			meta, err := GhMeta(h, u)
			if err != nil {
				return err
			}
			if len(meta) > 0 {
				r, err := githubRecheck(h, u, "") // relinks them, shared tokens included
				if err != nil {
					return err
				}
				c, _ := r.Get("changes")
				n += len(c.([]*pyjson.Ordered))
			} else if len(shared) > 0 {
				return GhRelink(h, u, helper.Dict{}, shared)
			}
			return nil
		})
		if err != nil { // one person's trouble doesn't stop the rest
			slog.Warn(fmt.Sprintf("recheck %s: %s", u.Unix, err))
		}
	}
	slog.Info(fmt.Sprintf("GitHub tokens rechecked: %d changed", n))
	return n
}

// ---------------------------------------------------------------- operations

func opGithubRecheck(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	if req.Bool("shared") {
		if err := ghAdmin(req, u); err != nil {
			return nil, err
		}
	}
	if h.DryRun {
		return helper.Ok("changes", []any{}), nil
	}
	if req.Bool("shared") {
		return githubRecheckShared(h, req.Str("id"), u.Login, true)
	}
	return githubRecheck(h, u, req.Str("id"))
}

// opGithub is the welcome wizard's step.
func opGithub(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	return GithubAdd(h, u, pystr.Strip(req.Str("token")), "GitHub", false)
}

func opGithubAdd(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	shared := req.Bool("shared")
	if shared {
		if err := ghAdmin(req, u); err != nil {
			return nil, err
		}
	}
	return GithubAdd(h, u, pystr.Strip(req.Str("token")), req.Str("name"), shared)
}

func opGithubList(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	meta := helper.Dict{}
	if !h.DryRun {
		if meta, err = GhMeta(h, u); err != nil {
			return nil, err
		}
	}
	if len(meta) == 0 && !h.DryRun { // from before several tokens: gh's own login becomes the first
		r, err := person.AsUser(u.Unix, []string{"gh", "auth", "token", "--hostname", "github.com"}, person.Opts{Timeout: 20 * time.Second})
		if err != nil {
			return nil, err
		}
		if tok := pystr.Strip(r.Stdout); r.Code == 0 && TokenRE.MatchString(tok) {
			// github_list is read-only, but this adds a token (tokens.json, the links): it
			// takes the change lock and the file lock, as github_add does.
			err := func() error {
				helper.ChangeLock.Lock()
				defer helper.ChangeLock.Unlock()
				l, err := fileLock()
				if err != nil {
					return err
				}
				defer l.Unlock()
				_, err = GithubAdd(h, u, tok, "GitHub", false)
				return err
			}()
			if err != nil {
				if _, ok := refused.As(err); !ok {
					return nil, err
				}
			}
			if meta, err = GhMeta(h, u); err != nil {
				return nil, err
			}
		}
	}
	shared, err := GhShared(h)
	if err != nil {
		return nil, err
	}
	admin := GhIsAdmin(req, u)
	using := GhPick(meta, shared)
	repos, err := h.KnownRepos(u.Unix, nil)
	if err != nil {
		return nil, err
	}
	names := map[string]any{}
	for tid, t := range shared {
		names[tid] = nameOf(Map(t))
	}
	for tid, t := range meta {
		names[tid] = nameOf(Map(t))
	}
	tokens := []*pyjson.Ordered{}
	for _, tid := range SortedByAdded(meta, "added") {
		t := Map(meta[tid])
		o := pyjson.NewOrdered("id", tid)
		for _, k := range SortedKeys(t) {
			o.Set(k, t[k])
		}
		tokens = append(tokens, o)
	}
	sharedOut := []*pyjson.Ordered{}
	for _, tid := range SortedByAdded(shared, "added") {
		t := Map(shared[tid])
		o := pyjson.NewOrdered("id", tid)
		for _, k := range []string{"name", "login", "repos", "added", "expires", "checked"} {
			if v, ok := t[k]; ok {
				o.Set(k, v)
			}
		}
		owner := t["owner"]
		if owner == nil {
			owner = ""
		}
		mine := strings.ToLower(pystr.Str(owner)) == strings.ToLower(u.Login)
		o.Set("owner", owner).Set("mine", mine).Set("can_manage", admin).Set("can_unshare", admin && mine)
		sharedOut = append(sharedOut, o)
	}
	reposOut := []*pyjson.Ordered{}
	for _, r := range repos {
		p := using[r]
		name := names[p.ID]
		if name == nil {
			name = ""
		}
		reposOut = append(reposOut, pyjson.NewOrdered("repo", r, "using", p.ID, "shared", p.Shared, "name", name))
	}
	return helper.Ok("admin", admin, "tokens", tokens, "shared", sharedOut, "repos", reposOut), nil
}

// nameOf is t.get("name", "").
func nameOf(t map[string]any) any {
	if v, ok := t["name"]; ok {
		return v
	}
	return ""
}

func opGithubRemove(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	tid := req.Str("id")
	if !TidRE.MatchString(tid) {
		return nil, helper.Refused("no such token")
	}
	if req.Bool("shared") {
		if err := ghAdmin(req, u); err != nil {
			return nil, err
		}
		if h.DryRun {
			return helper.Ok(), nil
		}
		gs, err := GhShared(h)
		if err != nil {
			return nil, err
		}
		t, ok := gs[tid]
		if !ok {
			return nil, helper.Refused("no such token")
		}
		delete(gs, tid)
		if err := GhSaveShared(h, gs); err != nil {
			return nil, err
		}
		if err := RemoveMissingOK(filepath.Join(sharedTokens(), tid)); err != nil {
			return nil, err
		}
		if err := relinkEveryone(h, gs); err != nil { // people fall back to their own token, or to none
			return nil, err
		}
		audit.Log("github", fmt.Sprintf("login=%s remove shared %s name=%s owner=%s", u.Login, tid,
			pystr.Str(getOr(Map(t), "name", "")), pystr.Str(getOr(Map(t), "owner", ""))), u.Login)
		return helper.Ok(), nil
	}
	meta := helper.Dict{tid: map[string]any{}}
	if !h.DryRun {
		if meta, err = GhMeta(h, u); err != nil {
			return nil, err
		}
	}
	if _, ok := meta[tid]; !ok {
		return nil, helper.Refused("no such token")
	}
	if !h.DryRun {
		delete(meta, tid)
		if err := GhWrite(h, u, "tokens.json", Dumps1(meta, false), 0o600); err != nil {
			return nil, err
		}
		dir, err := Dir(h, u)
		if err != nil {
			return nil, err
		}
		if _, err := person.RunAs(u.Unix, "provision.u_unlink", []any{filepath.Join(dir, "tokens", tid)}, 30*time.Second); err != nil {
			return nil, err
		}
		if err := GhRelink(h, u, meta, nil); err != nil {
			return nil, err
		}
	}
	audit.Log("github", fmt.Sprintf("login=%s remove %s", u.Login, tid), u.Login)
	return helper.Ok(), nil
}

// getOr is t.get(k, def).
func getOr(t map[string]any, k string, def any) any {
	if v, ok := t[k]; ok {
		return v
	}
	return def
}

// opGithubShare: an admin's own token becomes shared (shared: true), or a shared token
// they own becomes theirs only again (shared: false). The value moves; its id, name and
// repositories stay.
func opGithubShare(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	if err := ghAdmin(req, u); err != nil {
		return nil, err
	}
	tid := req.Str("id")
	if !TidRE.MatchString(tid) {
		return nil, helper.Refused("no such token")
	}
	share := req.Bool("shared")
	if h.DryRun {
		return helper.Ok("shared", share), nil
	}
	gs, err := GhShared(h)
	if err != nil {
		return nil, err
	}
	meta, err := GhMeta(h, u)
	if err != nil {
		return nil, err
	}
	dir, err := Dir(h, u)
	if err != nil {
		return nil, err
	}
	missing := "that token's file is missing: remove it and add it again"
	if share {
		t, ok := meta[tid]
		if !ok {
			return nil, helper.Refused("no such token of yours")
		}
		text, _, err := readText(u.Unix, filepath.Join(dir, "tokens", tid))
		if err != nil {
			return nil, err
		}
		value := pystr.Strip(text)
		if !TokenRE.MatchString(value) {
			return nil, helper.Refused(missing)
		}
		delete(meta, tid)
		e := map[string]any{}
		for k, v := range Map(t) {
			e[k] = v
		}
		e["owner"], e["owner_unix"] = u.Login, u.Unix
		gs[tid] = e
		if err := writeShared(tid, value); err != nil {
			return nil, err
		}
		if err := GhSaveShared(h, gs); err != nil {
			return nil, err
		}
		if err := GhWrite(h, u, "tokens.json", Dumps1(meta, false), 0o600); err != nil {
			return nil, err
		}
		if _, err := person.RunAs(u.Unix, "provision.u_unlink", []any{filepath.Join(dir, "tokens", tid)}, 30*time.Second); err != nil {
			return nil, err
		}
	} else {
		t := Map(gs[tid])
		if t == nil || strings.ToLower(pystr.Str(getOr(t, "owner", ""))) != strings.ToLower(u.Login) {
			return nil, helper.Refused("only the admin who owns a shared token can make it theirs only")
		}
		value := sharedValue(tid)
		if value == "" {
			return nil, helper.Refused(missing)
		}
		delete(gs, tid)
		first := len(meta) == 0
		e := map[string]any{}
		for k, v := range t {
			if k != "owner" && k != "owner_unix" {
				e[k] = v
			}
		}
		meta[tid] = e
		if err := GhWrite(h, u, "tokens/"+tid, value, 0o600); err != nil {
			return nil, err
		}
		if err := GhWrite(h, u, "tokens.json", Dumps1(meta, false), 0o600); err != nil {
			return nil, err
		}
		if err := GhSaveShared(h, gs); err != nil {
			return nil, err
		}
		if err := RemoveMissingOK(filepath.Join(sharedTokens(), tid)); err != nil {
			return nil, err
		}
		if err := ghLogin(u, value, first); err != nil {
			return nil, err
		}
		if err := gitSetup(u); err != nil {
			return nil, err
		}
	}
	if err := relinkEveryone(h, gs); err != nil {
		return nil, err
	}
	t := Map(gs[tid])
	if len(t) == 0 { // gs.get(tid) or meta.get(tid): an empty entry counts as none
		t = Map(meta[tid])
	}
	word := "unshare"
	if share {
		word = "share"
	}
	audit.Log("github", fmt.Sprintf("login=%s %s %s name=%s", u.Login, word, tid, pystr.Str(getOr(t, "name", ""))), u.Login)
	return helper.Ok("shared", share), nil
}
