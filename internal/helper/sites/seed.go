package sites

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/serve"
)

// ----------------------------------------------------------- seed files (admins)
// One folder per repository, serve.SeedDir(repo): serve.SeedRoot is root:dev 750 (the dev
// group can reach it, other accounts can't), each repository's folder 755 and its files
// 644, so a database image's own user reads them through a bind mount. Only this helper
// writes them.

const (
	SeedMax  = 5 << 30 // SEED_MAX: the largest seed file
	SeedFree = 1 << 30 // SEED_FREE: what an upload must leave free on the disk
	devGroup = "dev"   // everyone with an account
)

var (
	// seedLock: one seed file upload at a time.
	seedLock sync.Mutex
	// seedDeclared is _seed_declared (tests replace it).
	seedDeclared = seedDeclaredFiles
	// diskFree is shutil.disk_usage(path).free (tests replace it).
	diskFree = statfsFree
)

// declaredRepo is one repository's declared seed files: {"repo", "files": {name: description}}
// (the files in the order they were first seen).
type declaredRepo struct {
	Repo  string
	Names []string
	Files map[string]string
}

func (d *declaredRepo) add(name, desc string) {
	if _, ok := d.Files[name]; !ok {
		d.Names = append(d.Names, name)
		d.Files[name] = desc
	}
}

// seedRoot is _seed_root: SeedRoot made, root:dev 750.
func seedRoot() (string, error) {
	root := serve.SeedRoot
	if err := os.MkdirAll(root, 0o750); err != nil {
		return "", err
	}
	gid := 0
	if g, err := pwd.GroupByName(devGroup); err == nil {
		gid = g.GID
	} // no dev group (a test machine): root's only
	if os.Geteuid() == 0 {
		if err := os.Chown(root, 0, gid); err != nil {
			return "", err
		}
	}
	return root, os.Chmod(root, 0o750)
}

// seedDeclaredFiles is _seed_declared: {owner__repo (lower case): its declared files} for
// the repositories in use (the catalog's and everyone's lists') whose .tinyguy.toml declares
// [seed_files], from everyone's copies (as each person, the copies on their list). Two
// copies on different branches may declare different files: both count.
func seedDeclaredFiles(h *helper.Helper, c *config.Config) (map[string]*declaredRepo, error) {
	inUse, err := h.ReposInUse(c)
	if err != nil {
		return nil, err
	}
	repos := map[string]string{}
	for _, r := range inUse {
		repos[strings.ToLower(r)] = r
	}
	out := map[string]*declaredRepo{}
	if h.DryRun || len(repos) == 0 {
		return out, nil
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	for _, u := range reg.Users {
		if u.Status != "active" || !helper.AccountExists(u.Unix) {
			continue
		}
		l, err := h.List(u.Unix)
		if err != nil {
			return nil, err
		}
		var names []string
		for _, p := range l.Copies {
			names = append(names, p.Name)
		}
		if len(names) == 0 {
			continue
		}
		home, err := h.Home(u.Unix)
		if err != nil {
			return nil, err
		}
		found, err := person.Call[[][]json.RawMessage](u.Unix, "provision.u_seed_declared", 60*time.Second, home, names)
		if err != nil {
			var pe *person.Error
			if errors.As(err, &pe) || refused.Is(err) || person.IsTimeout(err) {
				slog.Warn(fmt.Sprintf("seed files: couldn't read %s's copies: %s", u.Unix, err))
				continue
			}
			return nil, err
		}
		for _, item := range found {
			var repo string
			var files [][2]string
			if len(item) != 2 || json.Unmarshal(item[0], &repo) != nil || json.Unmarshal(item[1], &files) != nil {
				continue
			}
			full, ok := repos[strings.ToLower(repo)]
			if !ok {
				continue
			}
			key := filepath.Base(serve.SeedDir(repo))
			x, ok := out[key]
			if !ok {
				x = &declaredRepo{Repo: full, Files: map[string]string{}}
				out[key] = x
			}
			for _, f := range files {
				if serve.SeedNameOK(f[0]) {
					x.add(f[0], f[1])
				}
			}
		}
	}
	return out, nil
}

func opSeedList(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := h.Admin(req); err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	declared, err := seedDeclared(h, c)
	if err != nil {
		return nil, err
	}
	inUse, err := h.ReposInUse(c)
	if err != nil {
		return nil, err
	}
	repos := map[string]string{}
	for _, r := range inUse {
		repos[filepath.Base(serve.SeedDir(r))] = r
	}
	keys := map[string]bool{}
	for k := range declared {
		keys[k] = true
	}
	if ents, err := os.ReadDir(serve.SeedRoot); err == nil {
		for _, e := range ents {
			if e.IsDir() { // a real folder: ReadDir doesn't follow links
				keys[e.Name()] = true
			}
		}
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	out := []any{}
	for _, key := range sorted {
		decl := declared[key]
		folder := filepath.Join(serve.SeedRoot, key)
		var files []*pyjson.Ordered
		if decl != nil {
			for _, n := range decl.Names {
				files = append(files, pyjson.NewOrdered("name", n, "description", decl.Files[n], "declared", true))
			}
		}
		if fi, err := os.Stat(folder); err == nil && fi.IsDir() {
			ents, err := os.ReadDir(folder)
			if err != nil {
				return nil, err
			}
			for _, e := range ents { // ReadDir sorts by name
				if strings.HasPrefix(e.Name(), ".") || (decl != nil && hasKey(decl.Files, e.Name())) {
					continue
				}
				files = append(files, pyjson.NewOrdered("name", e.Name(), "description", "", "declared", false))
			}
		}
		for _, x := range files {
			n, _ := x.Get("name")
			st, err := os.Lstat(filepath.Join(folder, n.(string)))
			isFile := err == nil && st.Mode().IsRegular()
			x.Set("present", isFile)
			if isFile {
				x.Set("size", st.Size())
				x.Set("mtime", st.ModTime().Unix())
			}
		}
		if len(files) > 0 {
			repo := ""
			if decl != nil {
				repo = decl.Repo
			}
			if repo == "" {
				repo = repos[key]
			}
			if repo == "" {
				repo = strings.ReplaceAll(key, "__", "/")
			}
			_, onList := repos[key]
			out = append(out, pyjson.NewOrdered("repo", repo, "dir", folder, "on_list", onList, "files", files))
		}
	}
	where := "/"
	if isDir(serve.SeedRoot) {
		where = serve.SeedRoot
	} else if isDir(filepath.Dir(serve.SeedRoot)) {
		where = filepath.Dir(serve.SeedRoot)
	}
	free, err := diskFree(where)
	if err != nil {
		return nil, err
	}
	return helper.Ok("repos", out, "max", SeedMax, "free", max(0, free-SeedFree)), nil
}

func hasKey(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// seedTarget is _seed_target: (the actor, the repository's seed folder, the file name) of a
// seed_put / seed_remove, or a refusal.
func seedTarget(h *helper.Helper, req helper.Request) (actor, folder, name string, err error) {
	if actor, err = h.Admin(req); err != nil {
		return
	}
	repo, name := req.Str("repo"), req.Str("name")
	c, err := h.Config()
	if err != nil {
		return "", "", "", err
	}
	inUse, err := h.ReposInUse(c)
	if err != nil {
		return "", "", "", err
	}
	match := ""
	for _, r := range inUse {
		if strings.EqualFold(r, repo) {
			match = r
			break
		}
	}
	if match == "" {
		return "", "", "", helper.Refusedf("%s isn't on this server's list", repo)
	}
	if !serve.SeedNameOK(name) {
		return "", "", "", helper.Refusedf("%s isn't a valid seed file name", pystr.Repr(name))
	}
	return actor, serve.SeedDir(match), name, nil
}

// SeedPut is seed_put: one seed file, `size` bytes read from body (the dashboard passes the
// upload through as it arrives) into a temporary file in the repository's folder, then
// renamed over the old one. ready() tells the dashboard to start sending; nothing is read
// before it.
func SeedPut(h *helper.Helper, req helper.Request, body io.Reader, ready func() error) (any, error) {
	actor, folder, name, err := seedTarget(h, req)
	if err != nil {
		return nil, err
	}
	size, ok := req.Int("size")
	if !ok || size <= 0 || size > SeedMax {
		return nil, helper.Refusedf("a seed file is 1 byte to %d GB", SeedMax>>30)
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	declared, err := seedDeclared(h, c)
	if err != nil {
		return nil, err
	}
	if d := declared[filepath.Base(folder)]; d == nil || !hasKey(d.Files, name) {
		return nil, helper.Refusedf("%s isn't in the repository's [seed_files]", name)
	}
	if !seedLock.TryLock() {
		return nil, helper.Refused("another seed file is uploading; try again when it has finished")
	}
	defer seedLock.Unlock()
	if _, err := seedRoot(); err != nil {
		return nil, err
	}
	// mkdir(exist_ok=True): something there that isn't a folder (even through a link) is
	// an error; a link to a folder is refused below.
	if err := os.Mkdir(folder, 0o755); err != nil && !(os.IsExist(err) && isDir(folder)) {
		return nil, err
	}
	if fi, err := os.Lstat(folder); err != nil {
		return nil, err
	} else if !fi.IsDir() {
		return nil, helper.Refusedf("%s isn't a folder", folder)
	}
	if err := os.Chmod(folder, 0o755); err != nil {
		return nil, err
	}
	free, err := diskFree(folder)
	if err != nil {
		return nil, err
	}
	if free-size < SeedFree {
		return nil, helper.Refusedf("not enough free disk space: %d MB free, and an upload must leave %d GB", free>>20, SeedFree>>30)
	}
	tok := make([]byte, 6)
	if _, err := rand.Read(tok); err != nil {
		return nil, err
	}
	tmp := filepath.Join(folder, ".upload-"+hex.EncodeToString(tok))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err := ready(); err != nil {
		return nil, err
	}
	var got int64
	buf := make([]byte, 1024*1024)
	for got < size {
		want := min(int64(len(buf)), size-got)
		n, rerr := body.Read(buf[:want])
		if n > 0 {
			if _, err := f.Write(buf[:n]); err != nil {
				return nil, err
			}
			got += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, rerr
		}
	}
	if err := f.Sync(); err != nil {
		return nil, err
	}
	if got < size {
		return nil, helper.Refusedf("the upload stopped after %d of %d bytes; the file wasn't saved", got, size)
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, filepath.Join(folder, name)); err != nil {
		return nil, err
	}
	keep = true
	audit.Log("seed-put", fmt.Sprintf("repo=%s name=%s size=%d", pystr.Str(req["repo"]), name, size), actor)
	return helper.Ok("name", name, "size", size), nil
}

func opSeedRemove(h *helper.Helper, req helper.Request) (any, error) {
	actor, folder, name, err := seedTarget(h, req)
	if err != nil {
		return nil, err
	}
	f := filepath.Join(folder, name)
	if fi, err := os.Lstat(f); err == nil && (fi.Mode()&os.ModeSymlink != 0 || fi.Mode().IsRegular()) {
		if err := os.Remove(f); err != nil {
			return nil, err
		}
	}
	audit.Log("seed-remove", fmt.Sprintf("repo=%s name=%s", pystr.Str(req["repo"]), name), actor)
	return helper.Ok(), nil
}
