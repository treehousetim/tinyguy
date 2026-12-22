package cleanup

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// File is one changed file: {path, status, added, removed, binary} (added and removed are
// null for a binary file, or an untracked one whose lines weren't counted).
type File struct {
	Path    string `json:"path"`
	Status  string `json:"status"`
	Added   *int   `json:"added"`
	Removed *int   `json:"removed"`
	Binary  bool   `json:"binary"`
}

// Working is the working folder's changes: {count, files, truncated}.
type Working struct {
	Count     int    `json:"count"`
	Files     []File `json:"files"`
	Truncated bool   `json:"truncated"`
}

func intp(n int) *int { return &n }

func working(copy string) (Working, error) {
	status, err := Status(copy)
	if err != nil {
		return Working{}, err
	}
	b, err := base(copy)
	if err != nil {
		return Working{}, err
	}
	raw, err := git(copy, "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", b)
	if err != nil {
		return Working{}, err
	}
	cs := numstat(raw)
	files := []File{}
	for _, c := range status[:min(len(status), WorkingLimit)] {
		f := File{Path: c.Path, Status: c.Kind}
		if c.Kind == "untracked" {
			lines, binary := fileLines(filepath.Join(copy, c.Path))
			f.Binary = binary
			if !binary && lines != nil {
				f.Added, f.Removed = lines, intp(0)
			}
		} else {
			n, listed := cs[c.Path]
			if !listed {
				n = counts{intp(0), intp(0)}
			}
			f.Added, f.Removed = n.added, n.removed
			f.Binary = listed && n.added == nil
		}
		files = append(files, f)
	}
	return Working{Count: len(status), Files: files, Truncated: len(status) > WorkingLimit}, nil
}

func shortRemote(ref string) string { return strings.TrimPrefix(ref, "refs/remotes/") }

// Commit is one commit not on a remote.
type Commit struct {
	Hash    string `json:"hash"`
	Short   string `json:"short"`
	Date    int64  `json:"date"`
	Subject string `json:"subject"`
}

// BranchDetail is one branch's commits not on a remote.
type BranchDetail struct {
	Name      string   `json:"name"`
	Count     int      `json:"count"`
	Note      string   `json:"note"`
	Upstream  string   `json:"upstream"`
	Commits   []Commit `json:"commits"`
	Truncated bool     `json:"truncated"`
}

func branchDetail(copy, name, up string, count int) (BranchDetail, error) {
	ref := "refs/heads/" + name
	if name == "HEAD (detached)" {
		ref = "HEAD"
	}
	args := []string{"log", ref, "--not", "--remotes"}
	if ref == "HEAD" {
		args = append(args, "--branches")
	}
	args = append(args, "-n"+itoa(CommitsLimit), "--format=%H%x1f%h%x1f%ct%x1f%s")
	raw, err := git(copy, args...)
	if err != nil {
		return BranchDetail{}, err
	}
	commits := []Commit{}
	for _, line := range pystr.SplitLines(Text(raw), false) {
		p := strings.Split(line, "\x1f")
		if len(p) == 4 {
			d, err := atoi(p[2])
			if err != nil {
				return BranchDetail{}, err
			}
			commits = append(commits, Commit{p[0], p[1], int64(d), p[3]})
		}
	}
	if ref != "HEAD" && !(up != "" && HasCommit(copy, up)) {
		up = ""
		if HasCommit(copy, "refs/remotes/origin/"+name) {
			up = "refs/remotes/origin/" + name
		}
	}
	var note string
	switch {
	case ref == "HEAD":
		note = "detached HEAD: commits on no branch"
	case up != "":
		b, err := git(copy, "rev-list", "--count", up+".."+ref)
		if err != nil {
			return BranchDetail{}, err
		}
		ahead, err := atoi(Text(b))
		if err != nil {
			return BranchDetail{}, err
		}
		note = itoa(ahead) + " ahead of " + shortRemote(up)
	default:
		note = "never pushed"
	}
	upstream := ""
	if ref != "HEAD" {
		upstream = shortRemote(up)
	}
	return BranchDetail{Name: name, Count: count, Note: note, Upstream: upstream, Commits: commits,
		Truncated: count > len(commits)}, nil
}

// Details is what removing a copy would lose, for the dialog.
type Details struct {
	Exists   bool           `json:"exists"`
	Git      bool           `json:"git"`
	Working  Working        `json:"working"`
	Branches []BranchDetail `json:"branches"`
	Stash    []StashEntry   `json:"stash"`
	Blocked  bool           `json:"blocked"`
	// Worktrees: the copy's git worktrees that have work in them, with their changed files.
	Worktrees []Worktree `json:"worktrees,omitempty"`
}

// DetailsOf is what removing the copy would lose, for the dialog: BlockersOf, and
// {working: {count, files: [{path, status, added, removed, binary}]}, branches: [{name,
// count, note, upstream, commits: [{hash, short, date, subject}]}], stash: [{ref, hash,
// date, subject}]}. Diffs aren't in it: FileDiff reads one when it is opened.
func DetailsOf(copy string) (Details, error) {
	b, err := BlockersOf(copy)
	if err != nil {
		return Details{}, err
	}
	out := Details{Exists: b.Exists, Git: b.Git, Blocked: b.Blocked, Working: Working{Files: []File{}},
		Branches: []BranchDetail{}, Stash: []StashEntry{}}
	if !b.Exists || !b.Git {
		return out, nil
	}
	if b.Working != 0 {
		if out.Working, err = working(copy); err != nil {
			return Details{}, err
		}
	}
	brs, err := Branches(copy)
	if err != nil {
		return Details{}, err
	}
	ups := map[string]string{}
	for _, br := range brs {
		ups[br.Name] = br.Upstream
	}
	for _, c := range b.Branches {
		d, err := branchDetail(copy, c.Name, ups[c.Name], c.N)
		if err != nil {
			return Details{}, err
		}
		out.Branches = append(out.Branches, d)
	}
	if out.Stash, err = Stash(copy); err != nil {
		return Details{}, err
	}
	for _, t := range b.Worktrees {
		if t.Working != 0 {
			w, err := working(t.Path)
			if err != nil {
				return Details{}, err
			}
			t.Files = w.Files
		}
		out.Worktrees = append(out.Worktrees, t)
	}
	return out, nil
}

type pair struct{ from, to, addedAs string }

// resolve is the (from, to, status for added files) pairs a commit or stash entry's files
// come from.
func resolve(copy, kind, ref string) ([]pair, error) {
	switch kind {
	case "commit":
		if !HashRE.MatchString(ref) || !HasCommit(copy, ref) {
			return nil, gitErrorf("no commit %s in this copy", ref)
		}
		b, err := git(copy, "rev-list", "--parents", "-n1", ref)
		if err != nil {
			return nil, err
		}
		parents := pystr.Split(Text(b))
		if len(parents) == 0 {
			return nil, gitErrorf("no commit %s in this copy", ref)
		}
		from := ""
		if len(parents) > 1 {
			from = parents[1]
		} else if from, err = emptyTree(copy); err != nil {
			return nil, err
		}
		return []pair{{from, parents[0], "added"}}, nil
	case "stash":
		if !StashRE.MatchString(ref) || !HasCommit(copy, ref) {
			return nil, gitErrorf("no stash entry %s in this copy", ref)
		}
		b, err := git(copy, "rev-parse", "--verify", "-q", ref+"^{commit}")
		if err != nil {
			return nil, err
		}
		w := pystr.Strip(Text(b))
		pairs := []pair{{w + "^1", w, "added"}}
		if HasCommit(copy, w+"^3") { // its untracked files
			e, err := emptyTree(copy)
			if err != nil {
				return nil, err
			}
			pairs = append(pairs, pair{e, w + "^3", "untracked"})
		}
		return pairs, nil
	}
	return nil, gitErrorf("kind must be commit or stash")
}

var statusNames = map[string]string{"A": "added", "D": "deleted", "M": "modified", "T": "modified"}

// ItemFiles is a commit's or stash entry's files: {files, count, truncated}.
type ItemFiles struct {
	Files     []File `json:"files"`
	Count     int    `json:"count"`
	Truncated bool   `json:"truncated"`
}

// ItemFilesOf is a commit's or stash entry's files.
func ItemFilesOf(copy, kind, ref string) (ItemFiles, error) {
	pairs, err := resolve(copy, kind, ref)
	if err != nil {
		return ItemFiles{}, err
	}
	files := []File{}
	for _, p := range pairs {
		fs, err := ItemFilesBetween(copy, p.from, p.to, p.addedAs)
		if err != nil {
			return ItemFiles{}, err
		}
		files = append(files, fs...)
	}
	return ItemFiles{Files: files[:min(len(files), FilesLimit)], Count: len(files), Truncated: len(files) > FilesLimit}, nil
}

// capped is git's output, at most DiffLimit bytes (truncated: whether there was more).
func capped(copy string, args ...string) (string, bool, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := GitCmd(ctx, copy, nil, args...)
	cmd.Stderr = nil
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", false, gitErrorf("git %s: %s", args[0], err)
	}
	if err := cmd.Start(); err != nil {
		return "", false, gitErrorf("git %s: %s", args[0], err)
	}
	data, _ := io.ReadAll(io.LimitReader(out, int64(DiffLimit)+1))
	cancel() // stops it when it is still writing
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
	}
	return Text(data[:min(len(data), DiffLimit)]), len(data) > DiffLimit, nil
}

func size(copy, rev, path string) *int64 {
	b, err := git(copy, "cat-file", "-s", rev+":"+path)
	if err != nil {
		return nil
	}
	n, err := atoi(Text(b))
	if err != nil {
		return nil
	}
	v := int64(n)
	return &v
}

// FileDiff is one file's diff in the working folder (kind "working"), a commit or a stash
// entry: {path, status, diff, truncated} or, for a binary file, {path, status, binary:
// true, size}. The path must be one the working folder, commit or stash entry lists.
func FileDiff(copy, kind, ref, path string) (*pyjson.Ordered, error) {
	if kind == "working" {
		w, err := working(copy)
		if err != nil {
			return nil, err
		}
		var entry *File
		for i := range w.Files {
			if w.Files[i].Path == path {
				entry = &w.Files[i]
				break
			}
		}
		if entry == nil {
			return nil, gitErrorf("%s isn't changed in the working folder", path)
		}
		b, err := base(copy)
		if err != nil {
			return nil, err
		}
		if entry.Binary {
			var sz any
			if st, err := os.Lstat(filepath.Join(copy, path)); err == nil {
				sz = st.Size()
			} else if s := size(copy, b, path); s != nil {
				sz = *s
			}
			return pyjson.NewOrdered("path", path, "status", entry.Status, "binary", true, "size", sz), nil
		}
		var text string
		var cut bool
		if entry.Status == "untracked" {
			text, cut, err = capped(copy, "diff", "--no-index", "--no-ext-diff", "--no-textconv", "--", "/dev/null", path)
		} else {
			text, cut, err = capped(copy, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", b, "--", path)
		}
		if err != nil {
			return nil, err
		}
		return pyjson.NewOrdered("path", path, "status", entry.Status, "diff", text, "truncated", cut), nil
	}
	pairs, err := resolve(copy, kind, ref)
	if err != nil {
		return nil, err
	}
	for _, p := range pairs {
		listed, err := ItemFilesBetween(copy, p.from, p.to, p.addedAs)
		if err != nil {
			return nil, err
		}
		var entry *File
		for i := range listed {
			if listed[i].Path == path {
				entry = &listed[i]
				break
			}
		}
		if entry == nil {
			continue
		}
		if entry.Binary {
			rev := p.to
			if entry.Status == "deleted" {
				rev = p.from
			}
			var sz any
			if s := size(copy, rev, path); s != nil {
				sz = *s
			}
			return pyjson.NewOrdered("path", path, "status", entry.Status, "binary", true, "size", sz), nil
		}
		text, cut, err := capped(copy, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", p.from, p.to, "--", path)
		if err != nil {
			return nil, err
		}
		return pyjson.NewOrdered("path", path, "status", entry.Status, "diff", text, "truncated", cut), nil
	}
	return nil, gitErrorf("%s isn't in %s", path, ref)
}

// ItemFilesBetween is the files that differ between a and b (an added one's status is
// addedAs).
func ItemFilesBetween(copy, a, b, addedAs string) ([]File, error) {
	raw, err := git(copy, "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", a, b)
	if err != nil {
		return nil, err
	}
	cs := numstat(raw)
	nraw, err := git(copy, "diff", "--name-status", "-z", "--no-renames", "--no-ext-diff", a, b)
	if err != nil {
		return nil, err
	}
	names := z(nraw)
	out := []File{}
	for i := 0; i+1 < len(names); i += 2 {
		st, p := names[i], names[i+1]
		n, listed := cs[p]
		if !listed {
			n = counts{intp(0), intp(0)}
		}
		status := addedAs
		if st != "A" {
			status = "modified"
			if s, ok := statusNames[pystr.Head(st, 1)]; ok {
				status = s
			}
		}
		out = append(out, File{Path: p, Status: status, Added: n.added, Removed: n.removed, Binary: listed && n.added == nil})
	}
	return out, nil
}
