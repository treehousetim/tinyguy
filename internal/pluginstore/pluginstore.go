// Package pluginstore ports lib/tinyguy/pluginstore.py: plugin sources and installed
// copies, the git side of plugins (as root).
//
// Each source has a cache: a bare clone in /var/lib/tinyguy/plugin-sources/<hash of its
// address>/ (root's). Fetch updates it (branches and tags). Nothing in it is ever checked
// out: catalog.toml and each plugin.toml are read with `git cat-file` at a commit, and a
// version is installed by streaming `git archive <commit> <path>` through Extract, which
// writes only plain files and folders inside the new version's folder.
//
// Pins (plugins.json): the first time a source's (normalized address) plugin version is
// seen, the commit its tag points to is recorded ("pins", by id@version), and the folder
// the catalog gives for each id ("paths"). A version whose tag later points to another
// commit, or a plugin whose folder changed, is "moved": it is shown, and installing it is
// refused. An install also carries the commit the admin saw, and is refused when the tag
// points elsewhere by then.
//
// git runs as root, with a fixed environment (no terminal prompts, no system or global git
// config, only the https and file transports) and limits: a fetch has 120 seconds, a
// source at most MaxTags tags, and its cache at most MaxCache bytes (a larger one is
// deleted). A file:// source is read only when every folder of its path is root's and no
// one else may write to it. The caches are in a folder only root can open (700).
//
// Owner: the "plugins" unit (PORT.md).

package pluginstore

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// CommitRE is a full commit id (SHA-1 or SHA-256).
var CommitRE = regexp.MustCompile(`^[0-9a-f]{40}(?:[0-9a-f]{24})?$`)

var namePartRE = regexp.MustCompile(`^(?:[A-Za-z0-9_+-][A-Za-z0-9._+-]{0,99}|\.[A-Za-z0-9_][A-Za-z0-9._+-]{0,98})$`)

// The limits (variables: tests lower them).
var (
	MaxFiles       = 5000
	MaxFile  int64 = 10 * 1024 * 1024
	MaxTotal int64 = 50 * 1024 * 1024
	MaxDepth       = 12
	MaxTags        = 2000
	MaxCache int64 = 100 * 1024 * 1024
	// TrustedOwners are who may own the folders of a file:// source (tests add their own uid).
	TrustedOwners = map[int]bool{0: true}
)

const (
	GitTimeout   = 300 * time.Second
	FetchTimeout = 120 * time.Second
)

// GitEnv is git's environment: nothing from the caller's, no prompts, only https and file.
func GitEnv() []string {
	return []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/nonexistent", "LANG=C.UTF-8",
		"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/false", "SSH_ASKPASS=/bin/false",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ALLOW_PROTOCOL=https:file", "GIT_PROTOCOL_FROM_USER=0"}
}

func secs(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'g', -1, 64) }

// Git runs git args (in the bare repository repo, "" for none); its stdout. A PluginError
// when it fails. source: a file:// source's folder, which git may read although root
// doesn't own it.
func Git(args []string, repo string, timeout time.Duration, source string) ([]byte, error) {
	out, _, err := gitWatched(args, repo, timeout, source, "")
	return out, err
}

// gitBin is the git program (tests: a fake).
var gitBin = "git"

// watchEvery is how often a transfer's folder is measured.
var watchEvery = 250 * time.Millisecond

// gitWatched is Git; with watch set, it measures that folder while git runs and stops git
// (its whole process group: git starts helpers for the transfer) once the folder holds more
// than MaxCache bytes. tooLarge: it was stopped so.
func gitWatched(args []string, repo string, timeout time.Duration, source, watch string) (out []byte, tooLarge bool, err error) {
	if timeout == 0 {
		timeout = GitTimeout
	}
	cmd := []string{"-c", "core.hooksPath=/dev/null", "-c", "protocol.allow=never", "-c", "protocol.https.allow=always",
		"-c", "protocol.file.allow=always"}
	if strings.HasPrefix(source, "file://") {
		dir := strings.TrimRight(source[len("file://"):], "/")
		if dir == "" {
			dir = "/"
		}
		cmd = append(cmd, "-c", "safe.directory="+dir)
	}
	if repo != "" {
		cmd = append(cmd, "-c", "safe.directory="+repo, "--git-dir", repo)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	c := exec.CommandContext(ctx, gitBin, append(cmd, args...)...)
	c.Env, c.Dir = GitEnv(), "/"
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	c.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	var big atomic.Bool
	err = c.Start() // a failure to start is answered as a failed run ("?": no errors written)
	if err == nil && watch != "" {
		done := make(chan struct{})
		defer close(done)
		go func() {
			t := time.NewTicker(watchEvery)
			defer t.Stop()
			for {
				select {
				case <-done:
					return
				case <-t.C:
					if CacheSize(watch) > MaxCache {
						big.Store(true)
						cancel()
						return
					}
				}
			}
		}()
	}
	if err == nil {
		err = c.Wait()
	}
	if big.Load() {
		return nil, true, nil
	}
	if ctx.Err() == context.DeadlineExceeded {
		return nil, false, plugins.Errorf("git %s took longer than %ss", args[0], secs(timeout))
	}
	if err != nil {
		lines := pystr.SplitLines(pystr.Strip(strings.ToValidUTF8(stderr.String(), "�")), false)
		why := "?"
		if len(lines) > 0 {
			why = lines[len(lines)-1]
		}
		return nil, false, plugins.Errorf("git %s: %s", args[0], pystr.Head(why, 300))
	}
	return stdout.Bytes(), false, nil
}

// gitText is Git's stdout as text (undecodable bytes replaced).
func gitText(args []string, repo string) (string, error) {
	out, err := Git(args, repo, 0, "")
	return strings.ToValidUTF8(string(out), "�"), err
}

func tokenHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ------------------------------------------------------------------ the cache

// CacheDir is a source's bare clone: named by the first 16 hex digits of its address's
// SHA-256 (cache "" = plugins.Cache).
func CacheDir(url, cache string) string {
	if cache == "" {
		cache = plugins.Cache
	}
	sum := sha256.Sum256([]byte(url))
	return filepath.Join(cache, hex.EncodeToString(sum[:])[:16])
}

// CheckFileSource: a file:// source's folder, and every folder above it, must belong to
// root (or TrustedOwners) and be writable by no one else; links on the way must be root's
// too.
func CheckFileSource(url string) error {
	path := url[len("file://"):]
	if path == "" {
		path = "/"
	}
	var parts []string
	for _, x := range strings.Split(filepath.Clean(path), "/") {
		if x != "" {
			parts = append(parts, x)
		}
	}
	p := "/"
	for i := 0; i <= len(parts); i++ {
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			real = p
		}
		for _, q := range []string{p, real} {
			var st syscall.Stat_t
			if err := syscall.Lstat(q, &st); err != nil {
				return plugins.Errorf("%s: %s doesn't exist", url, q)
			}
			isLink := st.Mode&syscall.S_IFMT == syscall.S_IFLNK
			if !TrustedOwners[int(st.Uid)] || (!isLink && st.Mode&0o022 != 0) {
				return plugins.Errorf("%s: %s must belong to root and be writable by no one else", url, q)
			}
		}
		if i < len(parts) {
			p = filepath.Join(p, parts[i])
		}
	}
	return nil
}

// CacheSize is the bytes of the files under d.
func CacheSize(d string) int64 {
	var total int64
	filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			if info, err := os.Lstat(p); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// Fetch clones the source (bare) the first time, then fetches its branches and tags,
// replacing any that changed (the pins catch a moved tag). Refused: a file:// source
// someone other than root could change, more than MaxTags tags, a cache over MaxCache
// bytes (deleted). It returns the clone's path (cache "" = plugins.Cache).
func Fetch(url, cache string) (string, error) {
	if !config.PluginSourceOK(url) {
		return "", plugins.Errorf("%s isn't a plugin source address", pystr.Repr(url))
	}
	if strings.HasPrefix(url, "file://") {
		if err := CheckFileSource(url); err != nil {
			return "", err
		}
	}
	d := CacheDir(url, cache)
	// Only the caches' own folder is 700 (Python's mkdir(mode=0o700, parents=True) makes
	// the folders above it with the usual mode): /var/lib/tinyguy, when it is made here,
	// stays readable, since plugins.json in it is read by the plugin API as each person.
	if err := os.MkdirAll(filepath.Dir(filepath.Dir(d)), 0o755); err != nil {
		return "", err
	}
	if err := os.Mkdir(filepath.Dir(d), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	if err := os.Chmod(filepath.Dir(d), 0o700); err != nil {
		return "", err
	}
	tooLargeErr := func() error {
		return plugins.Errorf("%s is larger than %d MB; its copy was deleted", url, MaxCache/(1024*1024))
	}
	// The size is checked while git runs, too: a source larger than MaxCache stops the
	// transfer there, before it fills the disk.
	if info, err := os.Stat(filepath.Join(d, "HEAD")); err != nil || !info.Mode().IsRegular() {
		tmp := filepath.Join(filepath.Dir(d), "."+filepath.Base(d)+"."+tokenHex(4))
		_, big, err := gitWatched([]string{"clone", "--bare", "--quiet", "--no-tags", "--", url, tmp}, "", FetchTimeout, url, tmp)
		if big {
			err = tooLargeErr()
		}
		if err == nil {
			err = os.Rename(tmp, d)
		}
		os.RemoveAll(tmp)
		if err != nil {
			return "", err
		}
	}
	err := func() error {
		_, big, err := gitWatched([]string{"fetch", "--quiet", "--prune", "--prune-tags", "--force", "--no-recurse-submodules", "--", url,
			"+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*"}, d, FetchTimeout, url, d)
		if big {
			os.RemoveAll(d)
			return tooLargeErr()
		}
		if err != nil {
			return err
		}
		if CacheSize(d) > MaxCache {
			return tooLargeErr()
		}
		_, err = Tags(d)
		return err
	}()
	if err != nil {
		if plugins.IsError(err) && CacheSize(d) > MaxCache {
			os.RemoveAll(d)
		}
		return "", err
	}
	return d, nil
}

// Head is the commit of the source's default branch.
func Head(repo string) (string, error) {
	out, err := gitText([]string{"rev-parse", "--verify", "--quiet", "HEAD^{commit}"}, repo)
	if err != nil {
		return "", err
	}
	c := strings.TrimSpace(out)
	if !CommitRE.MatchString(c) {
		return "", plugins.Errorf("the source has no default branch")
	}
	return c, nil
}

// Tags is {tag: the commit it points to} (annotated tags followed to their commit).
func Tags(repo string) (map[string]string, error) {
	text, err := gitText([]string{"for-each-ref",
		"--format=%(refname:strip=2) %(objecttype) %(objectname) %(*objecttype) %(*objectname)", "refs/tags"}, repo)
	if err != nil {
		return nil, err
	}
	lines := pystr.SplitLines(text, false)
	if len(lines) > MaxTags {
		return nil, plugins.Errorf("the source has more than %d tags", MaxTags)
	}
	out := map[string]string{}
	for _, line := range lines {
		f := pystr.Split(line)
		if len(f) == 3 && f[1] == "commit" {
			out[f[0]] = f[2]
		} else if len(f) == 5 && f[1] == "tag" && f[3] == "commit" {
			out[f[0]] = f[4]
		}
	}
	return out, nil
}

// SortedTags is the tags in for-each-ref's order (by name).
func SortedTags(tags map[string]string) []string {
	out := make([]string, 0, len(tags))
	for t := range tags {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// ReadFile is the text of rel at commit (a blob no larger than limit bytes; 0 = 256 KB).
func ReadFile(repo, commit, rel string, limit int64) (string, error) {
	if limit == 0 {
		limit = 256 * 1024
	}
	if _, ok := plugins.SafeRel(rel); !CommitRE.MatchString(commit) || !ok {
		return "", plugins.Errorf("bad commit or path")
	}
	spec := commit + ":" + rel
	kind, err := gitText([]string{"cat-file", "-t", spec}, repo)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(kind) != "blob" {
		return "", plugins.Errorf("%s isn't a file", rel)
	}
	size, err := gitText([]string{"cat-file", "-s", spec}, repo)
	if err != nil {
		return "", err
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(size), 10, 64)
	if n > limit {
		return "", plugins.Errorf("%s is larger than %d KB", rel, limit/1024)
	}
	return gitText([]string{"cat-file", "blob", spec}, repo)
}

// ------------------------------------------------------------------ looking at a source

// Pin is the commit pinned for url's pid version: the first one seen (recorded now when
// this is the first time).
func Pin(st plugins.StateFile, url, pid, version, commit string) string {
	return setDefault(st["pins"], url, pid+"@"+version, commit)
}

// PinnedPath is the folder pinned for url's pid: the first one its catalog gave.
func PinnedPath(st plugins.StateFile, url, pid, path string) string {
	return setDefault(st["paths"], url, pid, path)
}

// setDefault is part.setdefault(url, {}).setdefault(key, value).
func setDefault(part map[string]any, url, key, value string) string {
	inner, ok := part[url].(map[string]any)
	if !ok {
		inner = map[string]any{}
		part[url] = inner
	}
	if v, ok := inner[key].(string); ok {
		return v
	}
	inner[key] = value
	return value
}

// Scan is a source's plugins and their versions, for the index (JSON objects as they are
// written there). st (plugins.json) gains the pins seen for the first time; a version
// whose tag points elsewhere now, or every version of a plugin whose folder changed, is
// marked moved.
func Scan(url, repo string, st plugins.StateFile, tg plugins.Version) (map[string]any, error) {
	out := map[string]any{"url": url, "error": "", "plugins": []any{}}
	catalog, err := func() ([]plugins.CatalogEntry, error) {
		head, err := Head(repo)
		if err != nil {
			return nil, err
		}
		text, err := ReadFile(repo, head, "catalog.toml", 0)
		if err != nil {
			return nil, err
		}
		return plugins.ParseCatalog(text)
	}()
	if err != nil {
		if !plugins.IsError(err) {
			return nil, err
		}
		out["error"] = "catalog.toml: " + err.Error()
		return out, nil
	}
	allTags, err := Tags(repo)
	if err != nil {
		return nil, err
	}
	list := []any{}
	for _, entry := range catalog {
		firstPath := PinnedPath(st, url, entry.ID, entry.Path)
		type ver struct {
			v    plugins.Version
			info map[string]any
		}
		var versions []ver
		for _, tag := range SortedTags(allTags) {
			commit := allTags[tag]
			v := plugins.VersionOfTag(entry.Path, tag)
			if v == "" {
				continue
			}
			first := Pin(st, url, entry.ID, v, commit)
			info, err := VersionInfo(repo, entry, v, tag, commit, first, tg, firstPath != entry.Path)
			if err != nil {
				return nil, err
			}
			t, _ := plugins.VersionTuple(v)
			versions = append(versions, ver{t, info})
		}
		sort.SliceStable(versions, func(i, j int) bool { return versions[j].v.Less(versions[i].v) })
		vl := []any{}
		for _, v := range versions {
			vl = append(vl, v.info)
		}
		list = append(list, map[string]any{"id": entry.ID, "name": entry.Name, "description": entry.Description,
			"path": entry.Path, "path_moved": firstPath != entry.Path, "pinned_path": firstPath, "versions": vl})
	}
	out["plugins"] = list
	return out, nil
}

// VersionInfo is one version of a plugin: its manifest read at the tag's commit and checked.
func VersionInfo(repo string, entry plugins.CatalogEntry, v, tag, commit, first string, tg plugins.Version,
	pathMoved bool) (map[string]any, error) {
	d := map[string]any{"version": v, "tag": tag, "commit": commit, "moved": commit != first || pathMoved,
		"compatible": false, "error": "", "manifest": nil}
	err := func() error {
		text, err := ReadFile(repo, commit, entry.Path+"/plugin.toml", 0)
		if err != nil {
			return err
		}
		m, err := plugins.ParseManifest(text, entry.ID)
		if err != nil {
			return err
		}
		if m.Version != v {
			return plugins.Errorf("its plugin.toml says version %s, its tag %s", m.Version, v)
		}
		d["manifest"] = Generic(m.Summary())
		d["compatible"] = plugins.Compatible(m, &tg)
		return nil
	}()
	if err != nil {
		if !plugins.IsError(err) {
			return nil, err
		}
		d["error"] = err.Error()
	}
	return d, nil
}

// Newest is a scanned plugin's newest version that can be installed: compatible, not
// moved (nil when there is none).
func Newest(plugin map[string]any) map[string]any {
	vs, _ := plugin["versions"].([]any)
	for _, x := range vs {
		v, _ := x.(map[string]any)
		if v != nil && v["compatible"] == true && v["moved"] != true && !pystr.Truthy(v["error"]) {
			return v
		}
	}
	return nil
}

// ------------------------------------------------------------------ installing a version

// Extract writes the tar stream (git archive of path) into the new folder dest: the
// members under path/, with that prefix taken off. Only folders (755) and plain files (644;
// 755 when git marks them executable) are written; a link, a device or any other kind of
// member, a name with a . or .. part, or too many or too large files refuse the whole
// archive. Files are created new (O_EXCL, O_NOFOLLOW). It returns the files written.
func Extract(stream io.Reader, path, dest string) ([]string, error) {
	if err := os.Mkdir(dest, 0o755); err != nil {
		return nil, err
	}
	written := []string{}
	var total int64
	tr := tar.NewReader(stream)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, plugins.Errorf("the archive doesn't read: %v", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader { // git archive's commit id (Python's tarfile reads it silently)
			continue
		}
		rel, err := memberRel(h.Name, path)
		if err != nil {
			return nil, err
		}
		if rel == "" {
			continue
		}
		if h.Typeflag == tar.TypeDir {
			if err := mkdirs(dest, rel); err != nil {
				return nil, err
			}
			continue
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA && h.Typeflag != tar.TypeCont &&
			h.Typeflag != tar.TypeGNUSparse {
			return nil, plugins.Errorf("%s/%s: only plain files and folders may be in a plugin "+
				"(no links or other special files)", path, rel)
		}
		if len(written) >= MaxFiles || h.Size > MaxFile || total+h.Size > MaxTotal {
			return nil, plugins.Errorf("the plugin has too many or too large files")
		}
		if parent := filepath.Dir(rel); parent != "." {
			if err := mkdirs(dest, parent); err != nil {
				return nil, err
			}
		}
		mode := os.FileMode(0o644)
		if h.Mode&0o111 != 0 {
			mode = 0o755
		}
		n, err := writeNew(filepath.Join(dest, rel), tr, h.Size, mode)
		if err != nil {
			return nil, err
		}
		total += n
		written = append(written, rel)
	}
	return written, nil
}

// memberRel is the member's path under path/ ("" for path itself). It refuses anything
// else.
func memberRel(name, path string) (string, error) {
	name = strings.TrimRight(name, "/")
	if name == path {
		return "", nil
	}
	if !strings.HasPrefix(name, path+"/") {
		return "", plugins.Errorf("the archive holds %s, outside %s/", pystr.Repr(name), path)
	}
	rel, ok := plugins.SafeRel(name[len(path)+1:])
	parts := strings.Split(rel, "/")
	good := ok && len(parts) <= MaxDepth
	for _, x := range parts {
		good = good && namePartRE.MatchString(x)
	}
	if !good {
		return "", plugins.Errorf("%s: a file name in a plugin is letters, digits, . _ + - (no . or .. parts)", pystr.Repr(name))
	}
	return rel, nil
}

// mkdirs makes each folder of rel under dest, mode 755; an existing one must be a real
// folder.
func mkdirs(dest, rel string) error {
	d := dest
	for _, part := range strings.Split(rel, "/") {
		d = filepath.Join(d, part)
		if err := os.Mkdir(d, 0o755); err != nil {
			if !errors.Is(err, fs.ErrExist) {
				return err
			}
			if info, err := os.Lstat(d); err != nil || !info.IsDir() {
				return plugins.Errorf("%s is both a file and a folder", part)
			}
		}
		if err := os.Chmod(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func writeNew(target string, src io.Reader, size int64, mode os.FileMode) (int64, error) {
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, err := io.Copy(f, io.LimitReader(src, size+1))
	if err != nil {
		return n, err
	}
	if n > size {
		return n, plugins.Errorf("%s is larger than the archive said", filepath.Base(target))
	}
	return n, f.Chmod(mode)
}

// Archive is `git archive <commit> -- <path>`, streamed into Extract (never held whole in
// memory).
func Archive(repo, commit, path, dest string) ([]string, error) {
	if !CommitRE.MatchString(commit) || !plugins.PathRE.Match(path) {
		return nil, plugins.Errorf("bad commit or path")
	}
	cmd := exec.Command("git", "-c", "safe.directory="+repo, "--git-dir", repo, "archive", "--format=tar", commit, "--", path)
	cmd.Env, cmd.Dir = GitEnv(), "/"
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	written, xerr := Extract(out, path, dest)
	if xerr == nil {
		io.Copy(io.Discard, out)
	}
	out.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var werr error
	select {
	case werr = <-done:
	case <-time.After(GitTimeout):
		cmd.Process.Kill()
		werr = <-done
	}
	if xerr != nil {
		return nil, xerr
	}
	if werr != nil {
		rc := -1
		if ee, ok := werr.(*exec.ExitError); ok {
			rc = ee.ExitCode()
		}
		return nil, plugins.Errorf("git archive failed (exit %d)", rc)
	}
	return written, nil
}

// CheckTree: the installed folder holds every file the manifest names, executable where
// it must be.
func CheckTree(d string, m *plugins.Manifest) error {
	for _, f := range m.FilesNeeded() {
		info, err := os.Lstat(filepath.Join(d, f.Rel))
		if err != nil {
			return plugins.Errorf("the manifest names %s, which isn't in the plugin", f.Rel)
		}
		if !info.Mode().IsRegular() {
			return plugins.Errorf("%s isn't a plain file", f.Rel)
		}
		if f.Executable && info.Mode().Perm()&0o100 == 0 {
			return plugins.Errorf("%s must be executable (git's mode 755)", f.Rel)
		}
	}
	return nil
}

// InstallVersion puts entry's files at commit in /opt/tinyguy/plugins/<id>/<version>/
// (root:root, folders 755, files 644 or 755) and checks them. An existing folder of that
// version is replaced only once the new one is complete. It returns the manifest and the
// folder (root "" = plugins.Root).
func InstallVersion(repo string, entry plugins.CatalogEntry, version, commit, root string) (*plugins.Manifest, string, error) {
	text, err := ReadFile(repo, commit, entry.Path+"/plugin.toml", 0)
	if err != nil {
		return nil, "", err
	}
	m, err := plugins.ParseManifest(text, entry.ID)
	if err != nil {
		return nil, "", err
	}
	if m.Version != version {
		return nil, "", plugins.Errorf("its plugin.toml says version %s, its tag %s", m.Version, version)
	}
	if root == "" {
		root = plugins.Root
	}
	base := filepath.Join(root, entry.ID)
	if err := os.MkdirAll(base, 0o755); err != nil {
		return nil, "", err
	}
	if err := os.Chmod(filepath.Dir(base), 0o755); err != nil {
		return nil, "", err
	}
	if err := os.Chmod(base, 0o755); err != nil {
		return nil, "", err
	}
	tmp := filepath.Join(base, fmt.Sprintf(".new-%s-%s", version, tokenHex(4)))
	defer os.RemoveAll(tmp)
	if _, err := Archive(repo, commit, entry.Path, tmp); err != nil {
		return nil, "", err
	}
	if err := CheckTree(tmp, m); err != nil {
		return nil, "", err
	}
	b, err := os.ReadFile(filepath.Join(tmp, "plugin.toml"))
	if err != nil {
		return nil, "", err
	}
	again, err := plugins.ParseManifest(strings.ToValidUTF8(string(b), "�"), entry.ID)
	if err != nil {
		return nil, "", err
	}
	if !again.Equal(m) {
		return nil, "", plugins.Errorf("the archive's plugin.toml differs from the tag's")
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return nil, "", err
	}
	final := filepath.Join(base, version)
	if _, err := os.Lstat(final); err == nil {
		old := filepath.Join(base, fmt.Sprintf(".old-%s-%s", version, tokenHex(4)))
		if err := os.Rename(final, old); err != nil {
			return nil, "", err
		}
		if err := os.RemoveAll(old); err != nil {
			return nil, "", err
		}
	}
	if err := os.Rename(tmp, final); err != nil {
		return nil, "", err
	}
	return m, final, nil
}

// SetCurrent points /opt/tinyguy/plugins/<id>/current at version (a relative link,
// replaced at once).
func SetCurrent(pid, version, root string) error {
	d, err := plugins.PluginDir(pid, version, root)
	if err != nil {
		return err
	}
	base := filepath.Dir(d)
	if info, err := os.Stat(filepath.Join(base, version)); err != nil || !info.IsDir() {
		return plugins.Errorf("%s %s isn't installed", pid, version)
	}
	tmp := filepath.Join(base, ".current-"+tokenHex(4))
	if err := os.Symlink(version, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(base, "current"))
}

// CurrentVersion is the version `current` points to ("" when none).
func CurrentVersion(pid, root string) string {
	d, err := plugins.PluginDir(pid, "current", root)
	if err != nil {
		return ""
	}
	v, err := os.Readlink(d)
	if err != nil || !plugins.VersionRE.MatchString(v) {
		return ""
	}
	return v
}

// RemoveVersion deletes one installed version's folder (never the one `current` points to).
func RemoveVersion(pid, version, root string) {
	if version != "" && version != CurrentVersion(pid, root) {
		if d, err := plugins.PluginDir(pid, version, root); err == nil {
			os.RemoveAll(d)
		}
	}
}

// RemoveAll deletes /opt/tinyguy/plugins/<id> (its links are not followed).
func RemoveAll(pid, root string) {
	if d, err := plugins.PluginDir(pid, "current", root); err == nil {
		os.RemoveAll(filepath.Dir(d))
	}
}

// Generic is v as plain JSON values (map[string]any, []any, json numbers): what reading
// it back from a file gives.
func Generic(v any) any {
	b, err := jsonMarshal(v)
	if err != nil {
		return nil
	}
	return jsonUnmarshal(b)
}

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

func jsonUnmarshal(b []byte) any {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return nil
	}
	return v
}
