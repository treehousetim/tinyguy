package github

// The functions other sections call (PORT.md, "Cross-section API"). Until this section is
// ported they are stubs returning helper.NotPorted; the owner replaces each body, keeping
// its signature (a change is reported, not made).

import (
	"os"

	"github.com/treehousetim/tinyguy/internal/helper"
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
	return nil, helper.NotPorted("github.GhMeta")
}

// GhWrite is _gh_write: a file in their ~/.config/tinyguy/github, written as them (mode 0
// is 600).
func GhWrite(h *helper.Helper, u *users.User, rel, data string, mode os.FileMode) error {
	return helper.NotPorted("github.GhWrite")
}

// GhShared is _gh_shared: shared.json, id -> {name, login, owner, owner_unix, repos,
// added, expires, checked}.
func GhShared(h *helper.Helper) (helper.Dict, error) {
	return nil, helper.NotPorted("github.GhShared")
}

// GhSaveShared is _gh_save_shared.
func GhSaveShared(h *helper.Helper, d helper.Dict) error {
	return helper.NotPorted("github.GhSaveShared")
}

// GhPick is gh_pick: repository -> its token (the person's own newest token covering it,
// else the newest shared token covering it).
func GhPick(meta, shared helper.Dict) map[string]Pick {
	panic(helper.NotPorted("github.GhPick"))
}

// GhRelink is _gh_relink: repo/<owner>__<repo>.token -> their own token or a shared one,
// made as them. shared nil reads shared.json.
func GhRelink(h *helper.Helper, u *users.User, meta, shared helper.Dict) error {
	return helper.NotPorted("github.GhRelink")
}

// GhReady is _gh_ready: can this person reach GitHub (for repo, when one is named)? The
// environment for gh/git ({"GH_TOKEN": ...}), or a refusal saying what is missing.
func GhReady(h *helper.Helper, u *users.User, repo string) (map[string]string, error) {
	return nil, helper.NotPorted("github.GhReady")
}

// GhIsAdmin is _gh_is_admin: the request's role and the person's are both admin.
func GhIsAdmin(req helper.Request, u *users.User) bool {
	return req.Str("role") == "admin" && u.Role == "admin"
}

// GithubAdd is github_add: check a token, keep it, apply it to the repositories it can
// push to (shared: an admin's, for everyone). Its answer is op_github_add's.
func GithubAdd(h *helper.Helper, u *users.User, token, name string, shared bool) (any, error) {
	return nil, helper.NotPorted("github.GithubAdd")
}

// DefaultName is default_name: web on its default branch; web-feature-checkout for
// feature/checkout.
func DefaultName(repo, branch string) string {
	panic(helper.NotPorted("github.DefaultName"))
}

// GhCoverNewRepo is gh_cover_new_repo: a repository joined the catalog; the shared tokens
// that can push to it start covering it.
func GhCoverNewRepo(h *helper.Helper, repo string) error {
	return helper.NotPorted("github.GhCoverNewRepo")
}

// GhCoverNewRepoFor is gh_cover_new_repo_for: a repository joined u's list; the shared
// tokens and their own tokens that can push to it start covering it.
func GhCoverNewRepoFor(h *helper.Helper, u *users.User, repo string) error {
	return helper.NotPorted("github.GhCoverNewRepoFor")
}

// GhRead is gh_read: repo as GitHub spells it, when u's own GitHub access (their gh login
// or one of their tokens) can read it; a refusal otherwise.
func GhRead(h *helper.Helper, u *users.User, repo string) (string, error) {
	return "", helper.NotPorted("github.GhRead")
}

// RepoFrom is repo_from: owner/name from what someone typed (owner/name, or a GitHub
// address); "" when it is none of those.
func RepoFrom(text string) string {
	panic(helper.NotPorted("github.RepoFrom"))
}
