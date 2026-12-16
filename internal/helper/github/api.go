package github

// The functions other sections call (PORT.md, "Cross-section API").

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Pick is a repository's token: its id, and whether it is a shared one (gh_pick's tuple).
type Pick struct {
	ID     string
	Shared bool
}

// GhMeta is _gh_meta: the person's tokens.json, read as them; entries whose id isn't a
// token id are dropped.
func GhMeta(h *helper.Helper, u *users.User) (helper.Dict, error) {
	dir, err := Dir(h, u)
	if err != nil {
		return nil, err
	}
	raw, err := person.RunAs(u.Unix, "provision.u_read_json", []any{filepath.Join(dir, "tokens.json")}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	return onlyTokens(helper.DecodeDict(raw)), nil
}

// onlyTokens keeps the entries whose id is a token id and whose value is an object.
func onlyTokens(d helper.Dict) helper.Dict {
	out := helper.Dict{}
	for k, v := range d {
		if _, ok := v.(map[string]any); ok && TidRE.MatchString(k) {
			out[k] = v
		}
	}
	return out
}

// GhWrite is _gh_write: a file in their ~/.config/tinyguy/github, written as them (mode 0
// is 600).
func GhWrite(h *helper.Helper, u *users.User, rel, data string, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o600
	}
	dir, err := Dir(h, u)
	if err != nil {
		return err
	}
	_, err = person.RunAs(u.Unix, "provision.u_write", []any{filepath.Join(dir, rel), data, int(mode)}, 30*time.Second)
	return err
}

// GhShared is _gh_shared: shared.json, id -> {name, login, owner, owner_unix, repos,
// added, expires, checked}.
func GhShared(h *helper.Helper) (helper.Dict, error) {
	b, err := os.ReadFile(filepath.Join(GitHubDir, "shared.json"))
	if err != nil {
		return helper.Dict{}, nil
	}
	return onlyTokens(helper.DecodeDict(b)), nil
}

// GhSaveShared is _gh_save_shared.
func GhSaveShared(h *helper.Helper, d helper.Dict) error {
	if _, err := prepareDirs(); err != nil {
		return err
	}
	f := filepath.Join(GitHubDir, "shared.json")
	tmp := filepath.Join(GitHubDir, "shared.tmp")
	if err := writeNew(tmp, Dumps1(d, true)); err != nil {
		return err
	}
	return os.Rename(tmp, f)
}

// GhPick is gh_pick: repository -> its token (the person's own newest token covering it,
// else the newest shared token covering it).
func GhPick(meta, shared helper.Dict) map[string]Pick {
	out := map[string]Pick{}
	for r, tid := range GhChoose(shared) {
		out[r] = Pick{tid, true}
	}
	for r, tid := range GhChoose(meta) {
		out[r] = Pick{tid, false}
	}
	return out
}

// GhChoose is gh_choose: repository -> the token id its copies use: the newest token
// covering it.
func GhChoose(meta helper.Dict) map[string]string {
	out := map[string]string{}
	for _, tid := range SortedByAdded(meta, "added") {
		for _, repo := range Strs(Map(meta[tid])["repos"]) {
			out[repo] = tid
		}
	}
	return out
}

// GhRelink is _gh_relink: repo/<owner>__<repo>.token -> ../tokens/<id> (their own) or
// /etc/tinyguy/github/tokens/<id> (shared), made as them. shared nil reads shared.json.
func GhRelink(h *helper.Helper, u *users.User, meta, shared helper.Dict) error {
	if shared == nil {
		var err error
		if shared, err = GhShared(h); err != nil {
			return err
		}
	}
	sdir := sharedTokens()
	want := map[string]string{}
	anyShared := false
	for r, p := range GhPick(meta, shared) {
		if !RepoRE.MatchString(r) || !TidRE.MatchString(p.ID) {
			continue
		}
		target := "../tokens/" + p.ID
		if p.Shared {
			target = sdir + "/" + p.ID
			anyShared = true
		}
		want[strings.ReplaceAll(r, "/", "__")+".token"] = target
	}
	dir, err := Dir(h, u)
	if err != nil {
		return err
	}
	if _, err := person.RunAs(u.Unix, "provision.u_relink",
		[]any{filepath.Join(dir, "repo"), want, []string{"../tokens/", sdir + "/"}}, 30*time.Second); err != nil {
		return err
	}
	if len(meta) == 0 && anyShared {
		return gitSetup(u) // nobody ran github_add for them: git's helper, for the shared links
	}
	return nil
}

// GhReady is _gh_ready: can this person reach GitHub (for repo, when one is named)?
// {"GH_TOKEN": ...}: with the token their link for repo points at (their own newest token
// covering it, else the newest shared one), so someone with no gh login of their own can
// clone a copy given to them; {}: with gh's own login. A refusal: neither.
func GhReady(h *helper.Helper, u *users.User, repo string) (map[string]string, error) {
	if h.DryRun {
		return map[string]string{}, nil
	}
	if repo != "" {
		meta, err := GhMeta(h, u)
		if err != nil {
			return nil, err
		}
		shared, err := GhShared(h)
		if err != nil {
			return nil, err
		}
		pick := map[string]Pick{}
		for r, v := range GhPick(meta, shared) {
			pick[strings.ToLower(r)] = v
		}
		if p := pick[strings.ToLower(repo)]; p.ID != "" {
			var value string
			if p.Shared {
				value = sharedValue(p.ID)
			} else {
				dir, err := Dir(h, u)
				if err != nil {
					return nil, err
				}
				text, _, err := readText(u.Unix, filepath.Join(dir, "tokens", p.ID))
				if err != nil {
					return nil, err
				}
				value = pystr.Strip(text)
			}
			if TokenRE.MatchString(value) {
				return map[string]string{"GH_TOKEN": value}, nil
			}
		}
	}
	r, err := person.AsUser(u.Unix, []string{"gh", "auth", "status", "--hostname", "github.com"}, person.Opts{Timeout: 20 * time.Second})
	if err != nil {
		return nil, err
	}
	if r.Code != 0 {
		return nil, helper.Refused("your GitHub token isn't set up yet: Settings → GitHub tokens")
	}
	return map[string]string{}, nil
}

// GhIsAdmin is _gh_is_admin: the request's role and the person's are both admin.
func GhIsAdmin(req helper.Request, u *users.User) bool {
	return req.Str("role") == "admin" && u.Role == "admin"
}

// ghAdmin is _gh_admin.
func ghAdmin(req helper.Request, u *users.User) error {
	if !GhIsAdmin(req, u) {
		return helper.Refused("only an admin can add, share, recheck or remove a shared GitHub token")
	}
	return nil
}

// GithubAdd is github_add: check a token, keep it, apply it to the repositories it can
// push to (shared: an admin's, for everyone). Its answer is op_github_add's.
func GithubAdd(h *helper.Helper, u *users.User, token, name string, shared bool) (any, error) {
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	if !TokenRE.MatchString(token) {
		return nil, helper.Refused("that isn't a GitHub token (they start with github_pat_)")
	}
	if name == "" {
		name = "GitHub"
	}
	if name = pystr.Strip(name); !ValidName(name) {
		return nil, helper.Refused("give it a name (one line, up to 60 characters)")
	}
	report := pyjson.NewOrdered("ok", false, "user", "", "repos", pyjson.NewOrdered(), "expires", "", "shared", shared)
	if h.DryRun {
		return report.Set("ok", true), nil
	}
	login, expires, err := identify(u.Unix, token)
	if err != nil {
		return nil, err
	}
	report.Set("user", login).Set("expires", expires)
	// a shared token: every repository in use (the catalog's and everyone's lists'); their
	// own: the catalog's and their list's
	var repos []string
	if shared {
		repos, err = h.ReposInUse(c)
	} else {
		repos, err = h.KnownRepos(u.Unix, c)
	}
	if err != nil {
		return nil, err
	}
	cov, err := cover(h, u.Unix, repos, token, "")
	if err != nil {
		return nil, err
	}
	reposOut := pyjson.NewOrdered()
	for _, a := range cov {
		reposOut.Set(a.Repo, a.Access)
	}
	covered := granted(cov)
	report.Set("repos", reposOut)
	// A token that covers none of this server's repositories yet is fine: its owner may be
	// about to add their own (Add repository), and it starts covering it then.
	sum := sha256.Sum256([]byte(token))
	tid := hex.EncodeToString(sum[:])[:12]
	entry := map[string]any{"name": name, "login": login, "repos": covered, "added": Now().Unix(), "expires": expires}
	var meta helper.Dict
	if shared {
		gs, err := GhShared(h)
		if err != nil {
			return nil, err
		}
		e := map[string]any{"owner": u.Login, "owner_unix": u.Unix}
		for k, v := range entry {
			e[k] = v
		}
		gs[tid] = e
		if err := writeShared(tid, token); err != nil {
			return nil, err
		}
		if err := GhSaveShared(h, gs); err != nil {
			return nil, err
		}
		if err := relinkEveryone(h, gs); err != nil {
			return nil, err
		}
		if meta, err = GhMeta(h, u); err != nil {
			return nil, err
		}
		audit.Log("github", fmt.Sprintf("login=%s add shared %s name=%s github=%s repos=%d", u.Login, tid, name, login, len(covered)),
			u.Login)
	} else {
		if meta, err = GhMeta(h, u); err != nil {
			return nil, err
		}
		first := len(meta) == 0
		meta[tid] = entry
		if err := GhWrite(h, u, "tokens/"+tid, token, 0o600); err != nil {
			return nil, err
		}
		if err := GhWrite(h, u, "tokens.json", Dumps1(meta, false), 0o600); err != nil {
			return nil, err
		}
		if err := GhRelink(h, u, meta, nil); err != nil {
			return nil, err
		}
		if err := ghLogin(u, token, first); err != nil {
			return nil, err
		}
		if err := gitSetup(u); err != nil {
			return nil, err
		}
		audit.Log("github", fmt.Sprintf("login=%s account=%s add %s github=%s repos=%d", u.Login, u.Unix, tid, login, len(covered)), u.Login)
	}
	report.Set("ok", true)
	gs, err := GhShared(h)
	if err != nil {
		return nil, err
	}
	pick := GhPick(meta, gs)
	uncovered := []string{}
	for _, a := range cov {
		if _, ok := pick[a.Repo]; a.Access != readWrite && !ok {
			uncovered = append(uncovered, a.Repo)
		}
	}
	report.Set("uncovered", uncovered)
	return report, nil
}

// ghLogin makes the token gh's own login too, when it is their first or gh has none.
func ghLogin(u *users.User, token string, first bool) error {
	if !first {
		r, err := person.AsUser(u.Unix, []string{"gh", "auth", "status", "--hostname", "github.com"}, person.Opts{Timeout: 20 * time.Second})
		if err != nil {
			return err
		}
		if r.Code == 0 {
			return nil
		}
	}
	_, err := person.AsUser(u.Unix, []string{"gh", "auth", "login", "--with-token", "--hostname", "github.com"},
		person.Opts{Stdin: &token, Timeout: 60 * time.Second})
	return err
}

var branchJunk = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// DefaultName is default_name: web on its default branch; web-feature-checkout for
// feature/checkout.
func DefaultName(repo, branch string) string {
	parts := strings.Split(repo, "/")
	base := ""
	if len(parts) > 1 {
		base = parts[1]
	}
	if branch != "" {
		base += "-" + strings.Trim(branchJunk.ReplaceAllString(branch, "-"), "-.")
	}
	base = strings.TrimRight(pystr.Head(base, 63), "-.")
	if base == "" {
		return "project"
	}
	return base
}

// GhCoverNewRepo is gh_cover_new_repo: a repository joined the catalog; the shared tokens
// and every person's tokens that can push to it start covering it (their copies then use
// the right one).
func GhCoverNewRepo(h *helper.Helper, repo string) error {
	if h.DryRun {
		return nil
	}
	l, err := fileLock() // the github-recheck job writes these files too
	if err != nil {
		return err
	}
	defer l.Unlock()
	sharedChanged, err := coverNewRepoShared(h, repo)
	if err != nil {
		slog.Warn(fmt.Sprintf("covering %s with the shared tokens: %s", repo, err))
	}
	people, err := activePeople(h)
	if err != nil {
		return err
	}
	for _, u := range people {
		if err := coverNewRepoFor(h, u, repo, sharedChanged); err != nil {
			slog.Warn(fmt.Sprintf("covering %s for %s: %s", repo, u.Unix, err)) // the others still get it
		}
	}
	return nil
}

// GhCoverNewRepoFor is gh_cover_new_repo_for: a repository joined u's list; the shared
// tokens and their own tokens that can push to it start covering it.
func GhCoverNewRepoFor(h *helper.Helper, u *users.User, repo string) error {
	if h.DryRun {
		return nil
	}
	l, err := fileLock() // the github-recheck job writes these files too
	if err != nil {
		return err
	}
	defer l.Unlock()
	sharedChanged, err := coverNewRepoShared(h, repo)
	if err != nil {
		slog.Warn(fmt.Sprintf("covering %s with the shared tokens: %s", repo, err))
	}
	if err := coverNewRepoFor(h, u, repo, true); err != nil {
		slog.Warn(fmt.Sprintf("covering %s for %s: %s", repo, u.Unix, err))
	}
	if sharedChanged {
		return relinkEveryone(h, nil)
	}
	return nil
}

func coverNewRepoShared(h *helper.Helper, repo string) (bool, error) {
	gs, err := GhShared(h)
	if err != nil {
		return false, err
	}
	changed := false
	for _, tid := range SortedKeys(gs) {
		t := Map(gs[tid])
		if contains(Strs(t["repos"]), repo) {
			continue
		}
		res, err := coverShared(h, t, tid, []string{repo})
		if err != nil {
			return changed, err
		}
		if accessOf(res, repo) == readWrite {
			t["repos"] = appendRepo(t["repos"], repo)
			changed = true
		}
	}
	if changed {
		if err := GhSaveShared(h, gs); err != nil {
			return changed, err
		}
	}
	return changed, nil
}

func coverNewRepoFor(h *helper.Helper, u *users.User, repo string, relink bool) error {
	meta, err := GhMeta(h, u)
	if err != nil {
		return err
	}
	changed := false
	for _, tid := range SortedKeys(meta) {
		t := Map(meta[tid])
		if contains(Strs(t["repos"]), repo) {
			continue
		}
		res, err := cover(h, u.Unix, []string{repo}, "", tid)
		if _, ok := refused.As(err); ok {
			continue
		}
		if err != nil {
			return err
		}
		if accessOf(res, repo) == readWrite {
			t["repos"] = appendRepo(t["repos"], repo)
			changed = true
		}
	}
	if changed {
		if err := GhWrite(h, u, "tokens.json", Dumps1(meta, false), 0o600); err != nil {
			return err
		}
	}
	if changed || relink {
		return GhRelink(h, u, meta, nil)
	}
	return nil
}

// appendRepo is t.setdefault("repos", []).append(repo).
func appendRepo(v any, repo string) any {
	switch x := v.(type) {
	case []any:
		return append(x, repo)
	case []string:
		return append(x, repo)
	}
	return []any{repo}
}

func contains(xs []string, x string) bool {
	for _, e := range xs {
		if e == x {
			return true
		}
	}
	return false
}

// GhRead is gh_read: repo as GitHub spells it, when u's own GitHub access (their gh login
// or one of their tokens) can read it; a refusal otherwise.
func GhRead(h *helper.Helper, u *users.User, repo string) (string, error) {
	if h.DryRun {
		return repo, nil
	}
	r, err := person.AsUser(u.Unix, []string{"bash", "-c", readScript, "read", repo}, person.Opts{Timeout: 90 * time.Second})
	if err != nil {
		return "", err
	}
	name := pystr.Strip(r.Stdout)
	if r.Code != 0 || !RepoRE.MatchString(name) || strings.ToLower(name) != strings.ToLower(repo) {
		return "", helper.Refusedf("your GitHub access can't read %s (or it doesn't exist): Settings → GitHub tokens", repo)
	}
	return name, nil
}

var repoAddress = regexp.MustCompile(`^(?:(?:https?://)?(?:www\.)?github\.com/([A-Za-z0-9-]{1,39})/([A-Za-z0-9._-]{1,100}?)(?:\.git)?/?` +
	`(?:[/?#].*)?|git@github\.com:([A-Za-z0-9-]{1,39})/([A-Za-z0-9._-]{1,100}?)(?:\.git)?)$`)

// RepoFrom is repo_from: owner/name from what someone typed: owner/name, or a GitHub
// address (https://github.com/owner/name, with .git or a path after it;
// github.com/owner/name; git@github.com:owner/name.git). "" when it is none of those.
func RepoFrom(text string) string {
	t := pystr.Strip(text)
	if RepoRE.MatchString(t) {
		return t
	}
	m := repoAddress.FindStringSubmatch(t)
	if m == nil {
		return ""
	}
	owner, name := m[1], m[2]
	if owner == "" {
		owner, name = m[3], m[4]
	}
	repo := owner + "/" + name
	if RepoRE.MatchString(repo) && name != "." && name != ".." {
		return repo
	}
	return ""
}

// RepoNameRE is a repository's own name (no owner), as GitHub allows it.
var RepoNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

// GhCreate makes a repository in u's own GitHub account, as them (gh's own login), with a
// first commit (a README) so it has a branch to clone. Its answer is owner/name as GitHub
// spells it. A refusal: GitHub's own reason, and what a token needs when it is the token.
func GhCreate(h *helper.Helper, u *users.User, name, description string, private bool) (string, error) {
	if !RepoNameRE.MatchString(name) || name == "." || name == ".." {
		return "", helper.Refused("a repository's name may use letters, digits, '.', '_' and '-' (up to 100)")
	}
	if h.DryRun {
		return "example/" + name, nil
	}
	if _, err := GhReady(h, u, ""); err != nil {
		return "", err
	}
	args := []string{"gh", "api", "-X", "POST", "user/repos", "-f", "name=" + name, "-F", "private=" + strconv.FormatBool(private),
		"-F", "auto_init=true", "--jq", ".full_name"}
	if description != "" {
		args = append(args, "-f", "description="+description)
	}
	r, err := person.AsUser(u.Unix, args, person.Opts{Timeout: 60 * time.Second})
	if err != nil {
		return "", err
	}
	repo := pystr.Strip(r.Stdout)
	if r.Code != 0 || !RepoRE.MatchString(repo) {
		why := LastLine(r.Stderr)
		switch {
		case strings.Contains(r.Stdout+r.Stderr, "name already exists"):
			return "", helper.Refusedf("your GitHub account already has a repository called %s", name)
		case strings.Contains(why, "HTTP 403") || strings.Contains(why, "HTTP 404"):
			return "", helper.Refused("GitHub refused to create it: " + why + ". Your token needs the Administration " +
				"permission (read and write) on all repositories: Settings → GitHub tokens")
		}
		return "", helper.Refused("GitHub didn't create the repository: " + why)
	}
	audit.Log("github", fmt.Sprintf("login=%s account=%s create %s private=%t", u.Login, u.Unix, repo, private), u.Login)
	return repo, nil
}
