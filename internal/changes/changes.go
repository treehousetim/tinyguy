// Package changes is the Changes page's git, run as the copy's person: the branches and
// commits, what differs in a file, choosing files, blocks or lines for the next commit,
// and committing.
package changes

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/cleanup"
	"github.com/treehousetim/tinyguy/internal/copygit"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

const (
	RefsLimit    = 500              // branches and tags listed
	FilesLimit   = 2000             // files listed for the working folder or a commit
	LogLimit     = 200              // commits in one answer
	DiffLimit    = 300_000          // bytes of a file's diff, unless all of it is asked for
	DiffLimitAll = 6_000_000        // bytes of a file's diff when all of it is asked for
	ContextMax   = 1_000_000        // lines of context (the whole file)
	commitTime   = 10 * time.Minute // a commit runs the project's own hooks
)

func git(copy string, args ...string) ([]byte, error) { return cleanup.Git(copy, nil, 0, args...) }

func text(b []byte) string { return pystr.Strip(cleanup.Text(b)) }

func refused(msg string) error { return &cleanup.GitError{Msg: msg} }

// answer is v, or {"error": ...} for a git error.
func answer(v any, err error) (any, error) {
	if cleanup.IsGitError(err) {
		return pyjson.NewOrdered("error", err.Error()), nil
	}
	return v, err
}

func open(home, name string) (string, error) {
	copy, err := cleanup.CopyPath(home, name)
	if err != nil {
		return "", err
	}
	if !cleanup.IsRepo(copy) {
		return "", refused("you have no cloned ~/projects/" + name)
	}
	return copy, nil
}

func fields(b []byte) []string {
	var out []string
	for _, x := range strings.Split(cleanup.Text(b), "\x00") {
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

// ---------------------------------------------------------------- the working folder

// File is a changed file: X is what the next commit has of it, Y what the folder has
// beyond that (git's status letters, "" for nothing; Y "?" is a file git doesn't track).
type File struct {
	Path     string `json:"path"`
	X        string `json:"x,omitempty"`
	Y        string `json:"y,omitempty"`
	Conflict bool   `json:"conflict,omitempty"`
}

func files(copy string) ([]File, error) {
	b, err := git(copy, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames")
	if err != nil {
		return nil, err
	}
	out := []File{}
	for _, e := range fields(b) {
		if len(e) < 4 {
			continue
		}
		f := File{X: strings.TrimSpace(e[:1]), Y: strings.TrimSpace(e[1:2]), Path: e[3:]}
		switch e[:2] {
		case "??":
			f.X = ""
		case "DD", "AU", "UD", "UA", "DU", "AA", "UU":
			f.X, f.Y, f.Conflict = "", "U", true
		}
		out = append(out, f)
	}
	return out, nil
}

// Ref is a branch, tag or stash entry and the commit it is at.
type Ref struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"` // branch, remote, tag, stash
	Hash     string `json:"hash"`
	Upstream string `json:"upstream,omitempty"`
	Ahead    int    `json:"ahead,omitempty"`
	Behind   int    `json:"behind,omitempty"`
}

// refsIn is the branches and tags in, the ones with the newest commits first.
func refsIn(copy string, in ...string) ([]Ref, error) {
	b, err := git(copy, append([]string{"for-each-ref", "--sort=-committerdate", "--count=" + strconv.Itoa(RefsLimit),
		"--format=%(refname)%00%(objectname)%00%(*objectname)%00%(upstream:short)%00%(upstream:track,nobracket)%00%(symref)"}, in...)...)
	if err != nil {
		return nil, err
	}
	out := []Ref{}
	for _, line := range strings.Split(cleanup.Text(b), "\n") {
		x := strings.Split(line, "\x00")
		if len(x) != 6 || x[5] != "" {
			continue
		}
		r := Ref{Hash: x[1], Upstream: x[3]}
		if x[2] != "" {
			r.Hash = x[2]
		}
		for _, k := range [][2]string{{"refs/heads/", "branch"}, {"refs/remotes/", "remote"}, {"refs/tags/", "tag"}} {
			if strings.HasPrefix(x[0], k[0]) {
				r.Name, r.Kind = x[0][len(k[0]):], k[1]
			}
		}
		for _, t := range strings.Split(x[4], ", ") {
			if n, ok := strings.CutPrefix(t, "ahead "); ok {
				r.Ahead, _ = strconv.Atoi(n)
			} else if n, ok := strings.CutPrefix(t, "behind "); ok {
				r.Behind, _ = strconv.Atoi(n)
			} else if t == "gone" { // its branch on GitHub is
				r.Upstream = ""
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// refs is the copy's branches, tags and stash entries: always with branch, the current one.
func refs(copy, branch string) ([]Ref, error) {
	out, err := refsIn(copy, "refs/heads", "refs/remotes", "refs/tags")
	if err != nil {
		return nil, err
	}
	here := func(r Ref) bool { return r.Kind == "branch" && r.Name == branch }
	if branch != "" && !slices.ContainsFunc(out, here) {
		more, err := refsIn(copy, "refs/heads/"+branch)
		if err != nil {
			return nil, err
		}
		out = append(more, out...)
	}
	b, err := git(copy, "stash", "list", "--format=%H%x00%gs")
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(cleanup.Text(b), "\n") {
		if h, s, ok := strings.Cut(line, "\x00"); ok {
			out = append(out, Ref{Name: s, Kind: "stash", Hash: h})
		}
	}
	return out, nil
}

// State is where the copy is: its branch, what is changed, and its branches and tags.
func State(copy string) (any, error) {
	fs, err := files(copy)
	if err != nil {
		return nil, err
	}
	b, err := git(copy, "branch", "--show-current")
	if err != nil {
		return nil, err
	}
	branch, head := text(b), ""
	rs, err := refs(copy, branch)
	if err != nil {
		return nil, err
	}
	if cleanup.HasCommit(copy, "HEAD") {
		if b, err = git(copy, "rev-parse", "HEAD"); err != nil {
			return nil, err
		}
		head = text(b)
	}
	upstream, ahead, behind := "", 0, 0
	for _, r := range rs {
		if r.Kind == "branch" && r.Name == branch {
			upstream, ahead, behind = r.Upstream, r.Ahead, r.Behind
		}
	}
	if head != "" && upstream == "" { // commits GitHub has on no branch
		if b, err = git(copy, "rev-list", "--count", "HEAD", "--not", "--remotes"); err != nil {
			return nil, err
		}
		ahead, _ = strconv.Atoi(text(b))
	}
	n := len(fs)
	return pyjson.NewOrdered("branch", branch, "head", head, "upstream", upstream, "ahead", ahead, "behind", behind,
		"files", fs[:min(n, FilesLimit)], "changed", n, "refs", rs, "merging", copygit.Merging(copy)), nil
}

// ---------------------------------------------------------------- commits

// Commit is one commit of Log.
type Commit struct {
	Hash    string   `json:"hash"`
	Parents []string `json:"parents"`
	Author  string   `json:"author"`
	When    int64    `json:"when"`
	Subject string   `json:"subject"`
}

// Log is the commits of ref ("" is every branch and HEAD), the newest first, limit of them
// after skip; find keeps those whose message has it.
func Log(copy, ref, find string, skip, limit int) (any, error) {
	limit = max(1, min(limit, LogLimit))
	args := []string{"log", "-z", "--topo-order", "--format=%H%x00%P%x00%an%x00%ct%x00%s%x00", "--skip=" + strconv.Itoa(max(0, skip)),
		"--max-count=" + strconv.Itoa(limit+1)}
	commits := func(extra ...string) ([]Commit, error) {
		b, err := git(copy, append(append(append([]string{}, args...), extra...), "--")...)
		if err != nil {
			return nil, err
		}
		x := strings.Split(cleanup.Text(b), "\x00")
		out := []Commit{}
		for i := 0; i+5 < len(x); i += 6 {
			when, _ := strconv.ParseInt(x[i+3], 10, 64)
			out = append(out, Commit{x[i], strings.Fields(x[i+1]), x[i+2], when, x[i+4]})
		}
		return out, nil
	}
	var from []string
	switch {
	case ref != "" && !cleanup.HashRE.MatchString(ref):
		return nil, refused("that isn't a commit")
	case ref != "":
		from = []string{ref}
	default:
		from = []string{"--branches", "--remotes", "--tags"}
		if cleanup.HasCommit(copy, "HEAD") {
			from = append(from, "HEAD")
		}
	}
	if find != "" {
		if strings.ContainsRune(find, 0) {
			return nil, refused("that can't be searched for")
		}
		from = append([]string{"--regexp-ignore-case", "--fixed-strings", "--grep=" + find}, from...)
	}
	out, err := commits(from...)
	if err != nil {
		return nil, err
	}
	n := len(out)
	return pyjson.NewOrdered("commits", out[:min(n, limit)], "more", n > limit), nil
}

// Changed is a file a commit changed.
type Changed struct {
	Path    string `json:"path"`
	Old     string `json:"old,omitempty"` // its path before, when the commit renamed it
	Status  string `json:"status"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	Binary  bool   `json:"binary,omitempty"`
}

// parent is what a commit is compared with: its first parent, or an empty tree.
func parent(copy, hash string) (string, error) {
	if !cleanup.HashRE.MatchString(hash) || !cleanup.HasCommit(copy, hash) {
		return "", refused("this copy has no such commit")
	}
	if cleanup.HasCommit(copy, hash+"^1") {
		return hash + "^1", nil
	}
	b, err := git(copy, "hash-object", "-t", "tree", "/dev/null")
	return text(b), err
}

// Show is one commit: who made it, its whole message, and the files it changed.
func Show(copy, hash string) (any, error) {
	base, err := parent(copy, hash)
	if err != nil {
		return nil, err
	}
	b, err := git(copy, "log", "-1", "--format=%H%x00%P%x00%an%x00%ae%x00%at%x00%cn%x00%ct%x00%B", hash, "--")
	if err != nil {
		return nil, err
	}
	x := strings.SplitN(cleanup.Text(b), "\x00", 8)
	if len(x) != 8 {
		return nil, refused("this commit doesn't read")
	}
	at, _ := strconv.ParseInt(x[4], 10, 64)
	ct, _ := strconv.ParseInt(x[6], 10, 64)
	if b, err = git(copy, "diff-tree", "-r", "-z", "-M", "--raw", "--numstat", base, hash, "--"); err != nil {
		return nil, err
	}
	fs := changedFiles(b)
	n := len(fs)
	return pyjson.NewOrdered("hash", x[0], "parents", strings.Fields(x[1]), "author", x[2], "email", x[3], "authored", at,
		"committer", x[5], "when", ct, "message", strings.TrimRight(x[7], "\n"), "files", fs[:min(n, FilesLimit)], "count", n), nil
}

// changedFiles reads git's --raw --numstat -z.
func changedFiles(b []byte) []Changed {
	x := strings.Split(cleanup.Text(b), "\x00")
	out, at := []Changed{}, map[string]int{}
	for i := 0; i < len(x) && x[i] != ""; {
		if strings.HasPrefix(x[i], ":") {
			f := strings.Fields(x[i])
			status := f[len(f)-1][:1]
			c := Changed{Status: status}
			if status == "R" || status == "C" {
				if i+2 >= len(x) {
					break
				}
				c.Old, c.Path = x[i+1], x[i+2]
				i += 3
			} else {
				if i+1 >= len(x) {
					break
				}
				c.Path = x[i+1]
				i += 2
			}
			at[c.Path] = len(out)
			out = append(out, c)
			continue
		}
		n := strings.SplitN(x[i], "\t", 3)
		if len(n) != 3 {
			break
		}
		path := n[2]
		i++
		if path == "" { // a rename: the old and the new path follow
			if i+1 >= len(x) {
				break
			}
			path = x[i+1]
			i += 2
		}
		if j, ok := at[path]; ok {
			var err error
			if out[j].Added, err = strconv.Atoi(n[0]); err != nil {
				out[j].Binary = true
			}
			out[j].Removed, _ = strconv.Atoi(n[1])
		}
	}
	return out
}

// ---------------------------------------------------------------- one file's diff

// Ask is which diff: Kind is "unstaged" (the folder against the next commit), "staged"
// (the next commit against the last) or "commit" (Ref against its first parent).
type Ask struct {
	Kind    string `json:"kind"`
	Ref     string `json:"ref"`
	Path    string `json:"path"`
	Old     string `json:"old"`
	Context int    `json:"context"`
	Space   bool   `json:"space"` // leave out changes in spaces only
	All     bool   `json:"all"`
}

func checkPath(p string) error {
	if p == "" || strings.ContainsRune(p, 0) || filepath.IsAbs(p) || !filepath.IsLocal(p) {
		return refused("that isn't a file of this copy")
	}
	return nil
}

func untracked(copy, path string) (bool, error) {
	b, err := git(copy, "ls-files", "--others", "--exclude-standard", "-z", "--", path)
	if err != nil {
		return false, err
	}
	for _, f := range fields(b) {
		if f == path {
			return true, nil
		}
	}
	return false, nil
}

func diff(copy string, a Ask) ([]byte, error) {
	if err := checkPath(a.Path); err != nil {
		return nil, err
	}
	opts := []string{"--no-ext-diff", "--no-textconv", "--no-color", "--submodule=short", "--unified=" + strconv.Itoa(max(0, min(a.Context, ContextMax)))}
	if a.Space {
		opts = append(opts, "--ignore-all-space")
	}
	switch a.Kind {
	case "commit":
		base, err := parent(copy, a.Ref)
		if err != nil {
			return nil, err
		}
		paths := []string{a.Path}
		if a.Old != "" {
			if err := checkPath(a.Old); err != nil {
				return nil, err
			}
			paths = append(paths, a.Old)
		}
		return git(copy, append(append([]string{"diff", "-M"}, append(opts, base, a.Ref, "--")...), paths...)...)
	case "staged":
		return git(copy, append(append([]string{"diff", "--cached", "--no-renames"}, opts...), "--", a.Path)...)
	case "unstaged":
		new, err := untracked(copy, a.Path)
		if err != nil {
			return nil, err
		}
		if new {
			return cleanup.Git(copy, []int{0, 1}, 0, append(append([]string{"diff", "--no-index"}, opts...), "--", "/dev/null", a.Path)...)
		}
		return git(copy, append(append([]string{"diff", "--no-renames"}, opts...), "--", a.Path)...)
	}
	return nil, refused("that isn't a kind of diff")
}

// digest names the exact diff a person saw: lines are chosen by their place in it.
func digest(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:16])
}

// Diff is a file's diff as git writes it, and its digest.
func Diff(copy string, a Ask) (any, error) {
	b, err := diff(copy, a)
	if err != nil {
		return nil, err
	}
	limit, size := DiffLimit, len(b)
	if a.All {
		limit = DiffLimitAll
	}
	d := digest(b)
	if size > limit {
		b = b[:limit]
		if i := strings.LastIndexByte(string(b), '\n'); i >= 0 {
			b = b[:i+1]
		}
	}
	return pyjson.NewOrdered("diff", cleanup.Text(b), "digest", d, "size", size, "truncated", size > limit), nil
}

// ---------------------------------------------------------------- committing

// Make commits what is chosen for the next commit. amend: into the last commit, which must
// not be on GitHub and, when head isn't "", must still be that one.
func Make(copy, message string, amend bool, head string) (any, error) {
	m, err := copygit.CommitMessage(message)
	if err != nil {
		return nil, err
	}
	fs, err := files(copy)
	if err != nil {
		return nil, err
	}
	staged := 0
	for _, f := range fs {
		if f.Conflict {
			return nil, refused(f.Path + " has a merge conflict: fix it and stage it first")
		}
		if f.X != "" {
			staged++
		}
	}
	if staged == 0 && !amend && !copygit.Merging(copy) {
		return nil, refused("nothing is staged for this commit")
	}
	args := []string{"commit", "--quiet", "--cleanup=whitespace", "-m", m}
	if amend {
		if !cleanup.HasCommit(copy, "HEAD") {
			return nil, refused("this copy has no commits")
		}
		if b, err := git(copy, "rev-parse", "HEAD"); err != nil {
			return nil, err
		} else if head != "" && text(b) != head {
			return nil, refused("there is a newer commit: look at it before adding to it")
		}
		b, err := git(copy, "rev-list", "--count", "HEAD", "--not", "--remotes")
		if err != nil {
			return nil, err
		}
		if text(b) == "0" {
			return nil, refused("the last commit is on GitHub already: make another commit")
		}
		args = append(args, "--amend")
	}
	if _, err := cleanup.Git(copy, nil, commitTime, args...); err != nil {
		return nil, err
	}
	b, err := git(copy, "rev-parse", "HEAD")
	return pyjson.NewOrdered("hash", text(b)), err
}

// Read answers the page's reads: what is state, log, commit or diff.
func Read(home, name, what string, q Query) (any, error) {
	copy, err := open(home, name)
	if err != nil {
		return answer(nil, err)
	}
	switch what {
	case "state":
		return answer(State(copy))
	case "log":
		return answer(Log(copy, q.Ref, q.Find, q.Skip, q.Limit))
	case "commit":
		return answer(Show(copy, q.Ref))
	case "diff":
		return answer(Diff(copy, q.Ask))
	}
	return answer(nil, refused("that can't be read"))
}

// Query is what a read is about.
type Query struct {
	Ask
	Find  string `json:"find"`
	Skip  int    `json:"skip"`
	Limit int    `json:"limit"`
}

// Do makes one of the page's changes: stage, unstage or discard (whole Paths, or the lines
// of Ask's diff; with All and neither, stage or unstage every file), or commit. The copy's state afterwards.
func Do(home, name, action string, o Order) (any, error) {
	copy, err := open(home, name)
	if err != nil {
		return answer(nil, err)
	}
	switch action {
	case "stage", "unstage", "discard":
		for _, r := range o.Ranges {
			if r[0] < 0 || r[1] < r[0] || r[1]-r[0] >= DiffLimitAll-len(o.Lines) {
				return answer(nil, refused("those aren't lines of the change"))
			}
			for n := r[0]; n <= r[1]; n++ {
				o.Lines = append(o.Lines, n)
			}
		}
		switch {
		case len(o.Lines) > 0:
			err = Lines(copy, action, o)
		case o.All && action != "discard":
			err = Files(copy, action, []string{"."})
		default:
			err = Files(copy, action, o.Paths)
		}
	case "commit":
		_, err = Make(copy, o.Message, o.Amend, o.Head)
	default:
		err = refused("that can't be done")
	}
	if err != nil {
		return answer(nil, err)
	}
	return answer(State(copy))
}

// Order is what Do is given.
type Order struct {
	Ask
	Paths   []string `json:"paths"`
	Lines   []int    `json:"lines"`  // places in the diff, from 0 at its first line
	Ranges  [][2]int `json:"ranges"` // Lines as first and last places
	Digest  string   `json:"digest"`
	Message string   `json:"message"`
	Amend   bool     `json:"amend"`
	Head    string   `json:"head"` // the last commit the person saw, for Amend
}

func init() {
	person.Register("changes.u_read", func(a []json.RawMessage) (any, error) {
		var home, name, what string
		var q Query
		if err := person.Args(a, &home, &name, &what, &q); err != nil {
			return nil, err
		}
		return Read(home, name, what, q)
	})
	person.Register("changes.u_do", func(a []json.RawMessage) (any, error) {
		var home, name, action string
		var o Order
		if err := person.Args(a, &home, &name, &action, &o); err != nil {
			return nil, err
		}
		return Do(home, name, action, o)
	})
}
