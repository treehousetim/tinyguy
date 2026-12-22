package cleanup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/pystr"
)

// ---------------------------------------------------------------- git, as the person
// Every read of a copy runs git in it as its person (person.RunAs). Pathspecs are taken
// literally; no pager, external diff, text conversion or file system monitor runs.

// GitEnv is added to the environment of every git command.
var GitEnv = []string{"GIT_LITERAL_PATHSPECS=1", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0",
	"GIT_PAGER=cat", "PAGER=cat", "LC_ALL=C.UTF-8"}

// GitOpts come before every git command's own arguments.
var GitOpts = []string{"-c", "core.fsmonitor=false", "-c", "core.quotepath=off", "-c", "color.ui=false",
	"-c", "diff.noprefix=false", "-c", "diff.mnemonicPrefix=false"}

const (
	WorkingLimit = 500       // files listed for the working folder (the count is of all of them)
	CommitsLimit = 100       // commits listed for a branch
	FilesLimit   = 500       // files listed for a commit or stash entry
	CountLimit   = 2_000_000 // an untracked file larger than this: its lines aren't counted
)

// DiffLimit is the bytes of one file's diff (a variable: tests lower it).
var DiffLimit = 200_000

var (
	HashRE  = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	StashRE = regexp.MustCompile(`^stash@\{[0-9]{1,4}\}$`)
)

// GitError is a git command that failed, or a request git can't answer (no such commit):
// the message goes back to the person.
type GitError struct{ Msg string }

func (e *GitError) Error() string    { return e.Msg }
func (e *GitError) TypeName() string { return "GitError" }

func gitErrorf(format string, a ...any) error { return &GitError{fmt.Sprintf(format, a...)} }

// IsGitError reports whether err is a GitError.
func IsGitError(err error) bool {
	var g *GitError
	return errors.As(err, &g)
}

// GitCmd is the exec.Cmd for git in copy, with GitOpts and GitEnv (env: the base
// environment; nil is this process's).
func GitCmd(ctx context.Context, copy string, env []string, args ...string) *exec.Cmd {
	full := append(append(append([]string{}, GitOpts...), "-C", copy), args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	if env == nil {
		env = os.Environ()
	}
	cmd.Env = append(append([]string{}, env...), GitEnv...)
	// Once git is killed (its timeout), a helper it started (ssh, gh) may still hold its
	// output open: don't wait for it (Python's subprocess.run kills and returns).
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// Git runs git in copy; its stdout. An exit status other than one of ok (nil: 0) is a
// GitError with the end of its stderr. timeout 0 is 60 s.
func Git(copy string, ok []int, timeout time.Duration, args ...string) ([]byte, error) {
	if timeout == 0 {
		timeout = 60 * time.Second
	}
	if ok == nil {
		ok = []int{0}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := GitCmd(ctx, copy, nil, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, gitErrorf("git %s: %s", args[0], TimedOut(cmd.Args, timeout))
	}
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return nil, gitErrorf("git %s: %s", args[0], err)
		}
		code = ee.ExitCode()
	}
	for _, c := range ok {
		if c == code {
			return out.Bytes(), nil
		}
	}
	return nil, gitErrorf("git %s: %s", args[0], pystr.Tail(pystr.Strip(Text(errb.Bytes())), 300))
}

func git(copy string, args ...string) ([]byte, error) { return Git(copy, nil, 0, args...) }

// TimedOut is Python's TimeoutExpired message for a command: "Command '[...]' timed out
// after N seconds".
func TimedOut(args []string, timeout time.Duration) string {
	return fmt.Sprintf("Command %s timed out after %g seconds", pyList(args), timeout.Seconds())
}

func pyList(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = pystr.Repr(x)
	}
	return "'[" + strings.Join(q, ", ") + "]'"
}

// Text is bytes decoded as UTF-8, each byte that isn't part of a character replaced
// (Python's decode(errors="replace")).
func Text(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var s strings.Builder
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		if r == utf8.RuneError && n == 1 {
			s.WriteRune(utf8.RuneError)
		} else {
			s.Write(b[:n])
		}
		b = b[n:]
	}
	return s.String()
}

func z(b []byte) []string {
	var out []string
	for _, x := range bytes.Split(b, []byte{0}) {
		if len(x) > 0 {
			out = append(out, Text(x))
		}
	}
	return out
}

// HasCommit reports whether rev names a commit in copy.
func HasCommit(copy, rev string) bool {
	_, err := git(copy, "rev-parse", "--verify", "-q", rev+"^{commit}")
	return err == nil
}

func emptyTree(copy string) (string, error) {
	b, err := git(copy, "hash-object", "-t", "tree", "/dev/null")
	return pystr.Strip(Text(b)), err
}

// base is what the working folder is compared with: HEAD, or an empty tree before the
// first commit.
func base(copy string) (string, error) {
	if HasCommit(copy, "HEAD") {
		return "HEAD", nil
	}
	return emptyTree(copy)
}

// IsRepo reports whether copy is a git folder.
func IsRepo(copy string) bool { return exists(filepath.Join(copy, ".git")) }

// exists is Path.exists(): following links; false when it isn't there (or can't be).
func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Change is one changed file of the working folder: untracked, deleted, added or modified.
type Change struct {
	Kind string
	Path string
}

// Status is each changed file in the working folder, the index included.
func Status(copy string) ([]Change, error) {
	b, err := git(copy, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames")
	if err != nil {
		return nil, err
	}
	var out []Change
	for _, e := range z(b) {
		xy, path := e, ""
		if len(e) >= 2 {
			xy = e[:2]
		}
		if len(e) > 3 {
			path = e[3:]
		}
		var kind string
		switch {
		case xy == "??":
			kind = "untracked"
		case strings.Contains(xy, "D"):
			kind = "deleted"
		case strings.Contains(xy, "A"):
			kind = "added"
		default:
			kind = "modified"
		}
		out = append(out, Change{kind, path})
	}
	return out, nil
}

type counts struct{ added, removed *int }

func digits(s string) (*int, bool) {
	if s == "" {
		return nil, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return nil, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return nil, false
	}
	return &n, true
}

// numstat reads git's --numstat -z: path -> (added, removed); a binary file's are nil.
func numstat(raw []byte) map[string]counts {
	out := map[string]counts{}
	for _, e := range z(raw) {
		parts := strings.SplitN(e, "\t", 3)
		if len(parts) == 3 {
			a, _ := digits(parts[0])
			r, _ := digits(parts[1])
			out[parts[2]] = counts{a, r}
		}
	}
	return out
}

// fileLines is (lines, binary) of an untracked file; lines nil when it isn't read (too
// large, not a file).
func fileLines(f string) (*int, bool) {
	st, err := os.Lstat(f)
	if err != nil || st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return nil, false
	}
	if st.Size() > CountLimit {
		return nil, false
	}
	data, err := os.ReadFile(f)
	if err != nil {
		return nil, false
	}
	if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
		return nil, true
	}
	n := bytes.Count(data, []byte("\n"))
	if len(data) > 0 && data[len(data)-1] != '\n' {
		n++
	}
	return &n, false
}

// Branch is a local branch and its upstream's ref ("" for none).
type Branch struct{ Name, Upstream string }

// Branches is each local branch, with its upstream's ref.
func Branches(copy string) ([]Branch, error) {
	b, err := git(copy, "for-each-ref", "--format=%(refname)%09%(upstream)", "refs/heads")
	if err != nil {
		return nil, err
	}
	var out []Branch
	for _, line := range pystr.SplitLines(Text(b), false) {
		ref, up, _ := strings.Cut(line, "\t")
		if strings.HasPrefix(ref, "refs/heads/") {
			out = append(out, Branch{strings.TrimPrefix(ref, "refs/heads/"), up})
		}
	}
	return out, nil
}

func detached(copy string) bool {
	if _, err := git(copy, "symbolic-ref", "-q", "HEAD"); err == nil {
		return false
	}
	return HasCommit(copy, "HEAD")
}

func atoi(s string) (int, error) {
	s = pystr.Strip(s)
	if s == "" {
		return 0, nil
	}
	return strconv.Atoi(s)
}

// Unpushed is the number of commits on ref that aren't on a remote.
func Unpushed(copy, ref string, extra ...string) (int, error) {
	b, err := git(copy, append([]string{"rev-list", "--count", ref, "--not", "--remotes"}, extra...)...)
	if err != nil {
		return 0, err
	}
	return atoi(Text(b))
}

// StashEntry is one stash entry.
type StashEntry struct {
	Ref     string `json:"ref"`
	Hash    string `json:"hash"`
	Date    int64  `json:"date"`
	Subject string `json:"subject"`
}

// Stash is the copy's stash entries.
func Stash(copy string) ([]StashEntry, error) {
	out := []StashEntry{}
	if !HasCommit(copy, "refs/stash") {
		return out, nil
	}
	b, err := git(copy, "stash", "list", "--format=%gd%x1f%H%x1f%ct%x1f%gs")
	if err != nil {
		return nil, err
	}
	for _, line := range pystr.SplitLines(Text(b), false) {
		p := strings.Split(line, "\x1f")
		if len(p) == 4 {
			d, err := atoi(p[2])
			if err != nil {
				return nil, err
			}
			out = append(out, StashEntry{p[0], p[1], int64(d), p[3]})
		}
	}
	return out, nil
}

// Count is one branch's commits not on a remote.
type Count struct {
	Name string
	N    int
}

// Counts is {branch: commits not on a remote}, in the order found (a JSON object).
type Counts []Count

func (c Counts) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, x := range c {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := json.Marshal(x.Name)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.WriteString(strconv.Itoa(x.N))
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func (c *Counts) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if t == nil {
		*c = nil
		return nil
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("counts: not an object")
	}
	out := Counts{}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return err
		}
		var n json.Number
		if err := dec.Decode(&n); err != nil {
			return err
		}
		i, _ := strconv.Atoi(n.String())
		out = append(out, Count{fmt.Sprint(k), i})
	}
	*c = out
	_, err = dec.Token()
	if err == io.EOF {
		err = nil
	}
	return err
}

// Sum is the commits on every branch.
func (c Counts) Sum() int {
	n := 0
	for _, x := range c {
		n += x.N
	}
	return n
}

// Blockers is what blocks removing a copy, counted.
type Blockers struct {
	Exists   bool   `json:"exists"`
	Git      bool   `json:"git"`
	Working  int    `json:"working"`
	Branches Counts `json:"branches"`
	Stash    int    `json:"stash"`
	Blocked  bool   `json:"blocked"`
	// Worktrees: the copy's git worktrees that have work in them.
	Worktrees []Worktree `json:"worktrees,omitempty"`
}

// BlockersOf is what blocks removing the copy at copy, counted: {exists, git, working,
// branches ({branch: commits not on a remote}), stash, blocked, worktrees?}. A folder that isn't a git
// repository is blocked (nothing can tell what would be lost).
func BlockersOf(copy string) (Blockers, error) {
	if !exists(copy) {
		return Blockers{Branches: Counts{}}, nil
	}
	if !IsRepo(copy) {
		return Blockers{Exists: true, Branches: Counts{}, Blocked: true}, nil
	}
	st, err := Status(copy)
	if err != nil {
		return Blockers{}, err
	}
	branches := Counts{}
	brs, err := Branches(copy)
	if err != nil {
		return Blockers{}, err
	}
	for _, br := range brs {
		n, err := Unpushed(copy, "refs/heads/"+br.Name)
		if err != nil {
			return Blockers{}, err
		}
		if n != 0 {
			branches = append(branches, Count{br.Name, n})
		}
	}
	if detached(copy) {
		n, err := Unpushed(copy, "HEAD", "--branches")
		if err != nil {
			return Blockers{}, err
		}
		if n != 0 {
			branches = append(branches, Count{"HEAD (detached)", n})
		}
	}
	stash, err := Stash(copy)
	if err != nil {
		return Blockers{}, err
	}
	trees, err := worktreesWithWork(copy)
	if err != nil {
		return Blockers{}, err
	}
	w := len(st)
	return Blockers{Exists: true, Git: true, Working: w, Branches: branches, Stash: len(stash), Worktrees: trees,
		Blocked: w != 0 || len(branches) != 0 || len(stash) != 0 || len(trees) != 0}, nil
}
