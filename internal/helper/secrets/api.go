package secrets

// The functions other sections call (PORT.md, "Cross-section API").

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	gh "github.com/treehousetim/tinyguy/internal/helper/github"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/serve"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Tokens is _tokens: the Doppler tokens' metadata.
func Tokens(h *helper.Helper) (helper.Dict, error) {
	b, err := os.ReadFile(tmeta())
	if err != nil {
		return helper.Dict{}, nil
	}
	return helper.DecodeDict(b), nil
}

// SaveTokens is _save_tokens.
func SaveTokens(h *helper.Helper, d helper.Dict) error {
	f := tmeta()
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		return err
	}
	tmp := strings.TrimSuffix(f, ".json") + ".tmp"
	if err := writeNew(tmp, gh.Dumps1(d, true)); err != nil {
		return err
	}
	return os.Rename(tmp, f)
}

// WriteValue is _write_value: the token's value file (shared: root:dev 640; private: the
// owner's, 600).
func WriteValue(h *helper.Helper, tid, value string, shared bool, ownerUnix string) error {
	gid, err := prepareDirs()
	if err != nil {
		return err
	}
	f := filepath.Join(tdir(), tid)
	if value != "" {
		tmp := f + ".tmp"
		if err := writeNew(tmp, pystr.Strip(value)+"\n"); err != nil {
			return err
		}
		if err := os.Rename(tmp, f); err != nil {
			return err
		}
	}
	if shared {
		if err := gh.Chown(f, 0, gid); err != nil {
			return err
		}
		return os.Chmod(f, 0o640)
	}
	pw, err := pwd.ByName(ownerUnix)
	if err != nil {
		return fmt.Errorf("no account %s", ownerUnix)
	}
	if err := gh.Chown(f, pw.UID, pw.GID); err != nil {
		return err
	}
	return os.Chmod(f, 0o600)
}

// Relink is _relink: every active person's per-repository Doppler links pointed at the
// token their copies use. tokens nil reads them.
func Relink(h *helper.Helper, c *config.Config, tokens helper.Dict) error {
	if h.DryRun {
		return nil
	}
	if tokens == nil {
		var err error
		if tokens, err = Tokens(h); err != nil {
			return err
		}
	}
	td := tdir()
	reg, err := h.Registry()
	if err != nil {
		return err
	}
	for _, u := range reg.Users {
		if u.Status != "active" || !helper.AccountExists(u.Unix) {
			continue
		}
		known, err := h.KnownRepos(u.Unix, c)
		if err != nil {
			return err
		}
		want := map[string]string{}
		for _, repo := range known {
			if tid := resolve(tokens, u.Login, repo); tid != "" {
				want[strings.ReplaceAll(repo, "/", "__")+".token"] = td + "/" + tid
			}
		}
		home, err := h.Home(u.Unix)
		if err != nil {
			return err
		}
		// their ~/.config/tinyguy/doppler, as them
		if _, err := person.RunAs(u.Unix, "provision.u_relink",
			[]any{filepath.Join(home, ".config", "tinyguy", "doppler"), want, td + "/"}, 30*time.Second); err != nil {
			if !gh.IsAsUserError(err) {
				return err
			}
			slog.Warn(fmt.Sprintf("Doppler links for %s: %s", u.Unix, err))
		}
	}
	return nil
}

// SecRead is _sec_read: a secrets file's values ({} when it can't be read).
func SecRead(path string) helper.Dict {
	b, err := os.ReadFile(path)
	if err != nil {
		return helper.Dict{}
	}
	return helper.DecodeDict(b)
}

// SecWrite is _sec_write: the file replaced at once (a file beside it, renamed): shared
// root:dev 640, a person's root 600. An empty one is removed.
func SecWrite(h *helper.Helper, path string, d helper.Dict, shared bool) error {
	gid, err := secPrepare()
	if err != nil {
		return err
	}
	if len(d) == 0 {
		return gh.RemoveMissingOK(path)
	}
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
	if err := writeNew(tmp, gh.Dumps1(d, true)); err != nil {
		return err
	}
	group, mode := 0, os.FileMode(0o600)
	if shared {
		group, mode = gid, 0o640
	}
	if err := gh.Chown(tmp, 0, group); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// SecSharedFile is _sec_shared_file: shared/<owner>__<repo>.json.
func SecSharedFile(repo string) string {
	return filepath.Join(SecretsDir, "shared", secKey(repo)+".json")
}

// SecPeopleDir is SECRETS_DIR/people (forget_repo walks it).
func SecPeopleDir() string {
	return filepath.Join(SecretsDir, "people")
}

// SecretValues is secret_values: what a person's copies of a repository get, the shared
// values, then their own over them.
func SecretValues(h *helper.Helper, unix, repo string) (map[string]string, error) {
	all := map[string]any{}
	for k, v := range SecRead(SecSharedFile(repo)) {
		if m := gh.Map(v); m != nil {
			all[k] = getOr(m, "value", "")
		}
	}
	for k, v := range gh.Map(SecRead(mineFile(unix))[repo]) {
		if m := gh.Map(v); m != nil {
			all[k] = getOr(m, "value", "")
		}
	}
	out := map[string]string{}
	for k, v := range all {
		if s, ok := v.(string); ok && serve.OptionAllowed(k) && serve.SecretValueOK(s) {
			out[k] = s
		}
	}
	return out, nil
}

// DopplerRepoState is doppler_repo_state: what the repository reads from Doppler, and
// which token this person's copies use ({"refs": [...], "using": ...}).
func DopplerRepoState(h *helper.Helper, c *config.Config, u *users.User, repo string) (helper.Dict, error) {
	if h.DryRun {
		return helper.Dict{"refs": []any{}, "using": nil}, nil
	}
	if c == nil {
		var err error
		if c, err = h.Config(); err != nil {
			return nil, err
		}
	}
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, p := range l.CopiesOf(repo) {
		names = append(names, p.Name)
	}
	home, err := h.Home(u.Unix)
	if err != nil {
		return nil, err
	}
	found, err := person.Call[map[string]any](u.Unix, "provision.u_doppler_refs", 60*time.Second, home, names)
	if err != nil {
		return nil, err
	}
	var refs any = []any{}
	for _, n := range names {
		if v, ok := found[n]; ok {
			refs = v
			break
		}
	}
	tokens, err := migrateDoppler(h, c)
	if err != nil {
		return nil, err
	}
	var using any
	if t := gh.Map(tokens[resolve(tokens, u.Login, repo)]); len(t) > 0 { // Python's `if t`: {} is none
		using = pyjson.NewOrdered("id", t["id"], "name", t["name"], "owner", t["owner"], "shared", t["shared"],
			"mine", strings.ToLower(gh.Str(t["owner"])) == strings.ToLower(u.Login))
	}
	return helper.Dict{"refs": refs, "using": using}, nil
}

// WriteSecretsEnv is write_secrets_env: the values for the copy's repository -> its state
// folder (theirs, 600). copy_env takes only the names the copy's own .tinyguy.toml declares.
func WriteSecretsEnv(h *helper.Helper, u *users.User, repo, copyName string) error {
	if h.DryRun {
		return nil
	}
	values, err := SecretValues(h, u.Unix, repo)
	if err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("# Written by tinyguy (secrets): your values for this repository, else the shared ones.\n")
	keys := gh.SortedKeys(values)
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(k + "=" + values[k] + "\n")
	}
	home, err := h.Home(u.Unix)
	if err != nil {
		return err
	}
	_, err = person.RunAs(u.Unix, "provision.u_write",
		[]any{filepath.Join(serve.StateDir(home, copyName), serve.SecretsFile), b.String(), 0o600}, 30*time.Second)
	return err
}

// getOr is t.get(k, def).
func getOr(t map[string]any, k string, def any) any {
	if v, ok := t[k]; ok {
		return v
	}
	return def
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
