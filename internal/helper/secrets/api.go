package secrets

// The functions other sections call (PORT.md, "Cross-section API"). Until this section is
// ported they are stubs returning helper.NotPorted; the owner replaces each body, keeping
// its signature (a change is reported, not made).

import (
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Tokens is _tokens: the Doppler tokens' metadata.
func Tokens(h *helper.Helper) (helper.Dict, error) {
	return nil, helper.NotPorted("secrets.Tokens")
}

// SaveTokens is _save_tokens.
func SaveTokens(h *helper.Helper, d helper.Dict) error {
	return helper.NotPorted("secrets.SaveTokens")
}

// WriteValue is _write_value: the token's value file (shared: root:dev 640; private: the
// owner's, 600).
func WriteValue(h *helper.Helper, tid, value string, shared bool, ownerUnix string) error {
	return helper.NotPorted("secrets.WriteValue")
}

// Relink is _relink: every active person's per-repository Doppler links pointed at the
// token their copies use. tokens nil reads them.
func Relink(h *helper.Helper, c *config.Config, tokens helper.Dict) error {
	return helper.NotPorted("secrets.Relink")
}

// SecRead is _sec_read: a secrets file's values ({} when it can't be read).
func SecRead(path string) helper.Dict {
	panic(helper.NotPorted("secrets.SecRead"))
}

// SecWrite is _sec_write: the file replaced at once (shared root:dev 640, a person's root
// 600); an empty one is removed.
func SecWrite(h *helper.Helper, path string, d helper.Dict, shared bool) error {
	return helper.NotPorted("secrets.SecWrite")
}

// SecSharedFile is _sec_shared_file: shared/<owner>__<repo>.json.
func SecSharedFile(repo string) string {
	panic(helper.NotPorted("secrets.SecSharedFile"))
}

// SecPeopleDir is SECRETS_DIR/people (forget_repo walks it).
func SecPeopleDir() string {
	panic(helper.NotPorted("secrets.SecPeopleDir"))
}

// SecretValues is secret_values: what a person's copies of a repository get, the shared
// values, then their own over them.
func SecretValues(h *helper.Helper, unix, repo string) (map[string]string, error) {
	return nil, helper.NotPorted("secrets.SecretValues")
}

// DopplerRepoState is doppler_repo_state: what the repository reads from Doppler, and
// which token this person's copies use ({"refs": [...], "using": ...}).
func DopplerRepoState(h *helper.Helper, c *config.Config, u *users.User, repo string) (helper.Dict, error) {
	return nil, helper.NotPorted("secrets.DopplerRepoState")
}

// WriteSecretsEnv is write_secrets_env: the values for the copy's repository -> its state
// folder (theirs, 600).
func WriteSecretsEnv(h *helper.Helper, u *users.User, repo, copyName string) error {
	return helper.NotPorted("secrets.WriteSecretsEnv")
}
