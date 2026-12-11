package secrets

// Secrets.
//
// The values of the secrets a repository's .tinyguy.toml declares ([secrets]). A person's
// own values: SECRETS_DIR/people/<account>.json (root, 600, in a folder only root opens).
// Shared values, set by admins for everyone's copies of a repository:
// SECRETS_DIR/shared/<owner>__<repo>.json (root:dev 640). A copy uses yours, else the
// shared one. Each copy gets its repository's in its state folder (serve.SECRETS_FILE,
// written as the person, 600) when its site starts and whenever a value changes. Folders
// are made when first used. Values are never logged, listed or shown again.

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
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/serve"
	"github.com/treehousetim/tinyguy/internal/users"
)

// SecretsDir is SECRETS_DIR: the values of the secrets repositories declare ([secrets] in
// .tinyguy.toml): people/<account>.json (root, 600; folder root, 700) a person's own,
// shared/<owner>__<repo>.json (root:dev 640; folder root:dev 750) an admin's for
// everyone's copies. Only this helper writes them; each copy gets its own in its state
// folder (serve.SECRETS_FILE, the person's, 600).
var SecretsDir = func() string {
	if v := os.Getenv("TINYGUY_SECRETS_DIR"); v != "" {
		return v
	}
	return "/etc/tinyguy/secrets"
}()

func init() {
	helper.Register("secrets_list", helper.ReadOnly, opSecretsList)
	helper.Register("secrets_set", helper.Changes, opSecretsSet)
	helper.Register("secrets_remove", helper.Changes, opSecretsRemove)
	helper.Register("secrets_share", helper.Changes, opSecretsShare)
}

func secKey(repo string) string { return strings.ReplaceAll(repo, "/", "__") }

func mineFile(unix string) string { return filepath.Join(SecretsDir, "people", unix+".json") }

// secPrepare is _sec_prepare: SECRETS_DIR and shared/: root:dev 750; people/: root, 700.
func secPrepare() (int, error) {
	gid, err := gh.DevGID()
	if err != nil {
		return 0, err
	}
	for _, x := range []struct {
		d     string
		group int
		mode  os.FileMode
	}{{SecretsDir, gid, 0o750}, {filepath.Join(SecretsDir, "shared"), gid, 0o750}, {SecPeopleDir(), 0, 0o700}} {
		if err := os.MkdirAll(x.d, x.mode); err != nil {
			return 0, err
		}
		if err := gh.Chown(x.d, 0, x.group); err != nil {
			return 0, err
		}
		if err := os.Chmod(x.d, x.mode); err != nil {
			return 0, err
		}
	}
	return gid, nil
}

// secApply is _sec_apply: write the copies' values again: one person's copies of the
// repository, or everyone's.
func secApply(h *helper.Helper, repo string, only *users.User) error {
	if h.DryRun {
		return nil
	}
	reg, err := h.Registry()
	if err != nil {
		return err
	}
	for _, other := range reg.Users {
		if other.Status != "active" || !helper.AccountExists(other.Unix) || (only != nil && other.Unix != only.Unix) {
			continue
		}
		l, err := h.List(other.Unix)
		if err != nil {
			return err
		}
		var names []string
		for _, p := range l.CopiesOf(repo) {
			names = append(names, p.Name)
		}
		err = func() error {
			have, err := h.CopiesPresent(other.Unix, names)
			if err != nil {
				return err
			}
			for _, n := range have {
				if err := WriteSecretsEnv(h, other, repo, n); err != nil {
					return err
				}
			}
			return nil
		}()
		if err != nil {
			slog.Warn(fmt.Sprintf("secrets for %s/%s: %s", other.Unix, repo, err))
		}
	}
	return nil
}

// declared is one repository's declared secrets: their names in the order the
// repository's file has them, with descriptions, and the names your Doppler token supplies.
type declared struct {
	names   []string
	desc    map[string]string
	doppler map[string]bool
}

// secDeclared is _sec_declared: {repo: {"secrets": {NAME: description}, "doppler": {names
// your Doppler token supplies}}} for the repositories this server knows for you: from your
// copies, read as you; for a repository you have no copy of, from someone else's.
func secDeclared(h *helper.Helper, u *users.User, c *config.Config) (map[string]*declared, error) {
	out := map[string]*declared{}
	if h.DryRun {
		return out, nil
	}
	knownList, err := h.KnownRepos(u.Unix, c)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, r := range knownList {
		known[strings.ToLower(r)] = true
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	accounts := []*users.User{u}
	for _, x := range reg.Users {
		if x.Unix != u.Unix && x.Status == "active" {
			accounts = append(accounts, x)
		}
	}
	for _, who := range accounts {
		l, err := h.List(who.Unix)
		if err != nil {
			return nil, err
		}
		var repoOrder []string
		byRepo := map[string][]string{}
		for _, p := range l.Copies {
			if _, done := out[p.Repo]; known[strings.ToLower(p.Repo)] && !done {
				if _, ok := byRepo[p.Repo]; !ok {
					repoOrder = append(repoOrder, p.Repo)
				}
				byRepo[p.Repo] = append(byRepo[p.Repo], p.Name)
			}
		}
		var todo []string
		for _, r := range repoOrder {
			todo = append(todo, byRepo[r]...)
		}
		if len(todo) == 0 || !helper.AccountExists(who.Unix) {
			continue
		}
		home, err := h.Home(who.Unix)
		if err != nil {
			return nil, err
		}
		found, err := person.Call[map[string]json.RawMessage](who.Unix, "provision.u_secret_decls", 60*time.Second, home, todo)
		if err != nil {
			if !gh.IsAsUserError(err) {
				return nil, err
			}
			slog.Warn(fmt.Sprintf("secrets declared in %s's copies: %s", who.Unix, err))
			continue
		}
		for _, repo := range repoOrder {
			for _, n := range byRepo[repo] {
				var x struct {
					Secrets json.RawMessage `json:"secrets"`
					Doppler any             `json:"doppler"`
				}
				raw, ok := found[n]
				if !ok || json.Unmarshal(raw, &x) != nil {
					continue
				}
				secrets := helper.DecodeDict(x.Secrets)
				keys := gh.ObjectKeys(x.Secrets)
				if keys == nil {
					continue // not an object
				}
				d := out[repo]
				if d == nil {
					d = &declared{desc: map[string]string{}, doppler: map[string]bool{}}
					out[repo] = d
				}
				for _, k := range keys {
					if _, ok := d.desc[k]; !ok {
						d.names = append(d.names, k)
						d.desc[k] = pystr.Str(secrets[k])
					}
				}
				if who.Unix == u.Unix { // yours only: what your token supplies
					for _, k := range gh.Strs(x.Doppler) {
						d.doppler[k] = true
					}
				}
			}
		}
	}
	return out, nil
}

func opSecretsList(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	admin := gh.GhIsAdmin(req, u)
	decl, err := secDeclared(h, u, c)
	if err != nil {
		return nil, err
	}
	mine := SecRead(mineFile(u.Unix))
	repoNames := gh.SortedKeys(decl)
	sort.Strings(repoNames)
	reposOut := []*pyjson.Ordered{}
	for _, repo := range repoNames {
		shared := SecRead(SecSharedFile(repo))
		own := gh.Map(mine[repo])
		items := []*pyjson.Ordered{}
		for _, name := range decl[repo].names {
			var m, s any
			if x := gh.Map(own[name]); x != nil {
				m = pyjson.NewOrdered("at", getOr(x, "at", 0))
			}
			if x := gh.Map(shared[name]); x != nil {
				by := getOr(x, "by", "")
				s = pyjson.NewOrdered("at", getOr(x, "at", 0), "by", by,
					"mine", strings.ToLower(pystr.Str(by)) == strings.ToLower(u.Login))
			}
			dop := decl[repo].doppler[name]
			using := ""
			switch {
			case m != nil:
				using = "mine"
			case s != nil:
				using = "shared"
			case dop:
				using = "doppler"
			}
			items = append(items, pyjson.NewOrdered("name", name, "description", decl[repo].desc[name], "mine", m,
				"shared", s, "doppler", dop, "using", using))
		}
		reposOut = append(reposOut, pyjson.NewOrdered("repo", repo, "secrets", items))
	}
	return helper.Ok("admin", admin, "repos", reposOut), nil
}

// secRequest is _sec_request: (you, the repository, the secret's name, shared): the name
// must be one the repository declares, and shared values are for admins.
func secRequest(h *helper.Helper, req helper.Request) (*users.User, string, string, bool, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, "", "", false, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, "", "", false, err
	}
	shared := req.Bool("shared")
	if shared && !gh.GhIsAdmin(req, u) {
		return nil, "", "", false, helper.Refused("shared values reach everyone's copies: admins set them")
	}
	knownList, err := h.KnownRepos(u.Unix, c)
	if err != nil {
		return nil, "", "", false, err
	}
	known := map[string]string{}
	for _, r := range knownList {
		known[strings.ToLower(r)] = r
	}
	repo := known[strings.ToLower(req.Str("repo"))]
	if repo == "" {
		return nil, "", "", false, helper.Refusedf("%s isn't on this server's list", req.Str("repo"))
	}
	name := pystr.Strip(req.Str("name"))
	if !serve.OptionAllowed(name) {
		return nil, "", "", false, helper.Refusedf("%s isn't a secret's name", name)
	}
	if !h.DryRun {
		decl, err := secDeclared(h, u, c)
		if err != nil {
			return nil, "", "", false, err
		}
		d := decl[repo]
		if d == nil || !hasDesc(d, name) {
			return nil, "", "", false, helper.Refusedf("%s doesn't declare %s in its .tinyguy.toml [secrets]", repo, name)
		}
	}
	return u, repo, name, shared, nil
}

func hasDesc(d *declared, name string) bool {
	_, ok := d.desc[name]
	return ok
}

// secChange is _sec_change: set (entry) or remove (nil) one value, then write the copies
// it reaches.
func secChange(h *helper.Helper, u *users.User, repo, name string, shared bool, entry map[string]any) error {
	var f string
	var d helper.Dict
	if shared {
		f = SecSharedFile(repo)
		d = SecRead(f)
		if entry == nil {
			delete(d, name)
		} else {
			d[name] = entry
		}
	} else {
		f = mineFile(u.Unix)
		d = SecRead(f)
		vals := gh.Map(d[repo])
		if vals == nil {
			vals = map[string]any{}
		}
		if entry == nil {
			delete(vals, name)
		} else {
			vals[name] = entry
		}
		if len(vals) == 0 {
			delete(d, repo)
		} else {
			d[repo] = vals
		}
	}
	if err := SecWrite(h, f, d, shared); err != nil {
		return err
	}
	if shared {
		return secApply(h, repo, nil)
	}
	return secApply(h, repo, u)
}

func ownOrShared(shared bool) string {
	if shared {
		return "shared"
	}
	return "own"
}

func opSecretsSet(h *helper.Helper, req helper.Request) (any, error) {
	u, repo, name, shared, err := secRequest(h, req)
	if err != nil {
		return nil, err
	}
	value := pystr.Strip(req.Str("value"))
	if !serve.SecretValueOK(value) {
		return nil, helper.Refused("a value is one line, 1 to 4096 characters, with no control characters " +
			"(encode a multi-line value, e.g. base64)")
	}
	if !h.DryRun {
		entry := map[string]any{"value": value, "at": gh.Now().Unix()}
		if shared {
			entry["by"] = u.Login
		}
		if err := secChange(h, u, repo, name, shared, entry); err != nil {
			return nil, err
		}
	}
	audit.Log("secret", fmt.Sprintf("set repo=%s name=%s %s", repo, name, ownOrShared(shared)), u.Login)
	return helper.Ok(), nil
}

func opSecretsRemove(h *helper.Helper, req helper.Request) (any, error) {
	u, repo, name, shared, err := secRequest(h, req)
	if err != nil {
		return nil, err
	}
	if !h.DryRun {
		if err := secChange(h, u, repo, name, shared, nil); err != nil {
			return nil, err
		}
	}
	audit.Log("secret", fmt.Sprintf("remove repo=%s name=%s %s", repo, name, ownOrShared(shared)), u.Login)
	return helper.Ok(), nil
}

// opSecretsShare: shared: your own value becomes the shared one (replacing any), else the
// shared value you set becomes yours only. Admins only.
func opSecretsShare(h *helper.Helper, req helper.Request) (any, error) {
	asShared := helper.Request{}
	for k, v := range req {
		asShared[k] = v
	}
	asShared["shared"] = true
	u, repo, name, _, err := secRequest(h, asShared)
	if err != nil {
		return nil, err
	}
	toShared := req.Bool("shared")
	if !h.DryRun {
		mine := gh.Map(gh.Map(SecRead(mineFile(u.Unix))[repo])[name])
		have := gh.Map(SecRead(SecSharedFile(repo))[name])
		now := gh.Now().Unix()
		if toShared {
			if mine == nil {
				return nil, helper.Refusedf("you have no value of your own for %s", name)
			}
			if err := secChange(h, u, repo, name, true, map[string]any{"value": getOr(mine, "value", ""), "at": now,
				"by": u.Login}); err != nil {
				return nil, err
			}
			if err := secChange(h, u, repo, name, false, nil); err != nil {
				return nil, err
			}
		} else {
			if have == nil || strings.ToLower(pystr.Str(getOr(have, "by", ""))) != strings.ToLower(u.Login) {
				return nil, helper.Refused("only the admin who set a shared value can make it theirs only")
			}
			if err := secChange(h, u, repo, name, false, map[string]any{"value": getOr(have, "value", ""), "at": now}); err != nil {
				return nil, err
			}
			if err := secChange(h, u, repo, name, true, nil); err != nil {
				return nil, err
			}
		}
	}
	word := "unshare"
	if toShared {
		word = "share"
	}
	audit.Log("secret", fmt.Sprintf("%s repo=%s name=%s", word, repo, name), u.Login)
	return helper.Ok(), nil
}
