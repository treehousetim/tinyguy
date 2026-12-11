package lists

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

func dirOr(d string) string {
	if d == "" {
		return Dir
	}
	return d
}

// File is unix's list file in listsDir ("" is Dir).
func File(unix, listsDir string) (string, error) {
	if unix == "" || strings.Contains(unix, "/") || strings.HasPrefix(unix, ".") {
		return "", errorf("%s isn't an account name", pystr.Repr(unix))
	}
	return filepath.Join(dirOr(listsDir), unix+".json"), nil
}

func errText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// Load is unix's list; an empty one when they have no file. An Error when the file can't
// be read (another account's, as anyone but root and them) or isn't a list.
func Load(unix, listsDir string) (PersonalList, error) {
	f, err := File(unix, listsDir)
	if err != nil {
		return PersonalList{}, err
	}
	b, err := os.ReadFile(f)
	if errors.Is(err, fs.ErrNotExist) {
		return PersonalList{Unix: unix}, nil
	}
	if err != nil {
		return PersonalList{}, errorf("%s: %s", f, errText(err))
	}
	l, err := Parse(string(b), unix)
	if err != nil {
		return PersonalList{}, errorf("%s: %s", f, err)
	}
	return l, nil
}

// Me is the account this process runs as.
func Me() string {
	if p, err := pwd.ByUID(os.Getuid()); err == nil {
		return p.Name
	}
	return os.Getenv("USER")
}

// LoadMine is the list of the account this process runs as (claude-term, render, the
// clone job, plugin handlers).
func LoadMine(listsDir string) (PersonalList, error) { return Load(Me(), listsDir) }

// Unlocker releases a lock.
type Unlocker interface{ Unlock() }

// Locked takes lists/.lock, held while a list is read, changed and written (the account
// helper). Release it with Unlock.
func Locked(listsDir string) (Unlocker, error) {
	d := dirOr(listsDir)
	if err := Prepare(d); err != nil {
		return nil, err
	}
	return config.FileLock(filepath.Join(d, ".lock"))
}

// Prepare makes the lists folder when missing; root's, 711, when this is root.
func Prepare(d string) error {
	if err := os.MkdirAll(d, 0o711); err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		st, err := os.Lstat(d)
		if err != nil {
			return err
		}
		if uid, mode := owner(st); uid != 0 || mode != 0o711 {
			if err := os.Chown(d, 0, 0); err != nil {
				return err
			}
			return os.Chmod(d, 0o711)
		}
	}
	return nil
}

// OwnGroup is the gid of unix's own group: their primary group, named after them, with no
// other member and no other account's primary group. ok false when they have none.
func OwnGroup(unix string) (gid int, ok bool) {
	pw, err := pwd.ByName(unix)
	if err != nil {
		return 0, false
	}
	g, err := pwd.GroupByGID(pw.GID)
	if err != nil {
		return 0, false
	}
	if g.Name != unix {
		return 0, false
	}
	for _, m := range g.Mem {
		if m != unix {
			return 0, false
		}
	}
	all, _ := pwd.All()
	for _, x := range all {
		if x.GID == pw.GID && x.Name != unix {
			return 0, false
		}
	}
	return pw.GID, true
}

// Setfacl runs setfacl (a variable: tests replace it).
var Setfacl = func(args ...string) (stderr string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "setfacl", args...)
	var b strings.Builder
	cmd.Stderr = &b
	err = cmd.Run()
	return b.String(), err
}

// Save writes l to its file, at once. As root (the account helper, migrations): the file
// is root:<the person's own group> 640; a person without a group of their own gets
// root:root 640 and an ACL entry that lets them read it (setfacl). Run by anyone else
// (tests), it is that account's, 640. The caller holds Locked.
func Save(l PersonalList, listsDir string) (string, error) {
	if err := Check(l); err != nil {
		return "", err
	}
	d := dirOr(listsDir)
	if err := Prepare(d); err != nil {
		return "", err
	}
	f, err := File(l.Unix, d)
	if err != nil {
		return "", err
	}
	root := os.Geteuid() == 0
	gid, haveGroup := 0, false
	if root {
		gid, haveGroup = OwnGroup(l.Unix)
	}
	tmpF, err := os.CreateTemp(d, "."+filepath.Base(f)+".")
	if err != nil {
		return "", err
	}
	tmp := tmpF.Name()
	fail := func(err error) (string, error) {
		os.Remove(tmp)
		return "", err
	}
	_, err = tmpF.WriteString(Dumps(l))
	if cerr := tmpF.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fail(err)
	}
	if root {
		if !haveGroup {
			gid = 0
		}
		if err := os.Chown(tmp, 0, gid); err != nil {
			return fail(err)
		}
	}
	if err := os.Chmod(tmp, 0o640); err != nil {
		return fail(err)
	}
	if root && !haveGroup {
		if stderr, err := Setfacl("-m", "u:"+l.Unix+":r", tmp); err != nil {
			why := pystr.Strip(stderr)
			if why == "" {
				why = "failed"
			}
			return fail(errorf("%s has no group of their own, and setfacl didn't let them read their list: %s",
				l.Unix, pystr.Head(why, 200)))
		}
	}
	if err := os.Rename(tmp, f); err != nil {
		return fail(err)
	}
	return f, nil
}

// FreeName is base, else base-2, -3 ...: the first name not on l (a copy's or a group's)
// and not in onDisk (folders already in their ~/projects).
func FreeName(l PersonalList, base string, onDisk []string) string {
	used := l.Names()
	for _, n := range onDisk {
		used[n] = true
	}
	if base == "" {
		base = "copy"
	}
	base = strings.TrimRight(pystr.Head(base, 60), "-.")
	if base == "" {
		base = "copy"
	}
	name := base
	for n := 2; used[name]; n++ {
		name = base + "-" + itoa(n)
	}
	return name
}

func itoa(n int) string { return strconv.Itoa(n) }

// owner is a file's uid and its mode's low 12 bits (st_mode & 0o7777).
func owner(st fs.FileInfo) (uid int, mode uint32) {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return int(s.Uid), uint32(s.Mode) & 0o7777
	}
	return -1, 0
}

// EveryList is every list file's list (root: the account helper). A file that isn't a
// list is left out (the helper reports it to its person when they ask for theirs);
// strict: an Error instead (cleanup decides from every list that no copy of a repository
// is left).
func EveryList(listsDir string, strict bool) ([]PersonalList, error) {
	d := dirOr(listsDir)
	var out []PersonalList
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		return out, nil
	}
	files, _ := filepath.Glob(filepath.Join(d, "*.json"))
	sort.Strings(files)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			if strict {
				return nil, errorf("%s: %s", f, errText(err))
			}
			continue
		}
		l, err := Parse(string(b), strings.TrimSuffix(filepath.Base(f), ".json"))
		if err != nil {
			if strict {
				return nil, errorf("%s: %s", f, err)
			}
			continue
		}
		out = append(out, l)
	}
	return out, nil
}

// ReposInUse is every repository something on this machine is for: the catalog's (not
// removed) and every person's list's; sorted, each once (compared without regard to
// case). strict: a list file that can't be read is an Error (EveryList). c nil loads the
// config.
func ReposInUse(c *config.Config, listsDir string, strict bool) ([]string, error) {
	if c == nil {
		var err error
		if c, err = config.Load(); err != nil {
			return nil, err
		}
	}
	repos := c.CatalogRepos()
	all, err := EveryList(listsDir, strict)
	if err != nil {
		return nil, err
	}
	for _, l := range all {
		repos = append(repos, l.Repos()...)
	}
	out := Distinct(repos)
	SortFold(out)
	return out, nil
}

// SortFold sorts names as Python's sorted(key=str.lower) does (stable).
func SortFold(xs []string) {
	sort.SliceStable(xs, func(i, j int) bool { return strings.ToLower(xs[i]) < strings.ToLower(xs[j]) })
}
