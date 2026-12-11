package copygit

// A copy's git, for the API (internal/apiv1) and the account helper's git_* operations:
// what changed, what isn't pushed, a new branch, a switch of branch. Every function runs as
// the copy's person (person.RunAs), in their home; the copy's work never leaves it except
// as counts, paths and statuses.
//
// Branch names are checked here (git check-ref-format) before any git command sees them,
// and git is always given the name after `--` or as a ref it was verified to be.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/cleanup"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

const FilesLimit = 500

var BranchRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/+@-]{0,199}$`)

func gitErr(format string, a ...any) error { return &cleanup.GitError{Msg: fmt.Sprintf(format, a...)} }

func git(copy string, args ...string) ([]byte, error) { return cleanup.Git(copy, nil, 0, args...) }

// branchName is name, when git accepts it as a branch name (and it doesn't start with '-').
func branchName(copy string, name any) (string, error) {
	s, ok := name.(string)
	if !ok || !BranchRE.MatchString(s) {
		return "", gitErr("%s isn't a branch name", pystr.ReprAny(name))
	}
	if _, err := git(copy, "check-ref-format", "--branch", s); err != nil {
		return "", err
	}
	return s, nil
}

func current(copy string) (string, error) {
	b, err := cleanup.Git(copy, []int{0, 1}, 0, "branch", "--show-current")
	return pystr.Strip(cleanup.Text(b)), err
}

func open(home, name string) (string, error) {
	c, err := cleanup.CopyPath(home, name)
	if err != nil {
		return "", err
	}
	if !cleanup.IsRepo(c) {
		return "", gitErr("~/projects/%s isn't a git copy", name)
	}
	return c, nil
}

// FileStatus is one changed file: {path, status}.
type FileStatus struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

// Status is a copy's git state: {branch ("" when detached), detached, upstream, ahead,
// behind, files: [{path, status}], changed (all of them), truncated, unpushed: {branch:
// commits not on a remote}, stash}.
type Status struct {
	Branch    string         `json:"branch"`
	Detached  bool           `json:"detached"`
	Upstream  string         `json:"upstream"`
	Ahead     int            `json:"ahead"`
	Behind    int            `json:"behind"`
	Files     []FileStatus   `json:"files"`
	Changed   int            `json:"changed"`
	Truncated bool           `json:"truncated"`
	Unpushed  cleanup.Counts `json:"unpushed"`
	Stash     int            `json:"stash"`
}

func atoi(s string) int {
	var n int
	fmt.Sscan(pystr.Strip(s), &n)
	return n
}

// StatusOf is the copy's git state.
func StatusOf(copy string) (Status, error) {
	st, err := cleanup.Status(copy)
	if err != nil {
		return Status{}, err
	}
	unpushed := cleanup.Counts{}
	brs, err := cleanup.Branches(copy)
	if err != nil {
		return Status{}, err
	}
	for _, br := range brs {
		n, err := cleanup.Unpushed(copy, "refs/heads/"+br.Name)
		if err != nil {
			return Status{}, err
		}
		if n != 0 {
			unpushed = append(unpushed, cleanup.Count{Name: br.Name, N: n})
		}
	}
	branch, err := current(copy)
	if err != nil {
		return Status{}, err
	}
	up := ""
	ahead, behind := 0, 0
	if branch != "" {
		b, err := git(copy, "for-each-ref", "--format=%(upstream:short)", "refs/heads/"+branch)
		if err != nil {
			return Status{}, err
		}
		up = pystr.Strip(cleanup.Text(b))
		if up != "" {
			b, err := cleanup.Git(copy, []int{0, 128}, 0, "rev-list", "--left-right", "--count", branch+"..."+up)
			if err != nil {
				return Status{}, err
			}
			a, bh, _ := strings.Cut(cleanup.Text(b), "\t")
			ahead, behind = atoi(a), atoi(bh)
		}
	}
	files := []FileStatus{}
	for _, c := range st[:min(len(st), FilesLimit)] {
		files = append(files, FileStatus{c.Path, c.Kind})
	}
	stash, err := cleanup.Stash(copy)
	if err != nil {
		return Status{}, err
	}
	return Status{Branch: branch, Detached: branch == "", Upstream: up, Ahead: ahead, Behind: behind, Files: files,
		Changed: len(st), Truncated: len(st) > FilesLimit, Unpushed: unpushed, Stash: len(stash)}, nil
}

// LastCommit is the copy's last commit: {hash, subject, when}; {} before the first.
func LastCommit(copy string) (*pyjson.Ordered, error) {
	if !cleanup.HasCommit(copy, "HEAD") {
		return pyjson.NewOrdered(), nil
	}
	b, err := git(copy, "log", "-1", "--format=%h%x1f%s%x1f%ct")
	if err != nil {
		return nil, err
	}
	p := strings.Split(pystr.Strip(cleanup.Text(b)), "\x1f")
	if len(p) != 3 {
		return nil, fmt.Errorf("not enough values to unpack (expected 3, got %d)", len(p))
	}
	return pyjson.NewOrdered("hash", p[0], "subject", p[1], "when", atoi(p[2])), nil
}

// UOverview is, for each copy that is a git folder: {branch, ahead (commits on its branch
// not on its upstream; 0 with none), unpushed, last_commit}.
func UOverview(home string, names []string) (*pyjson.Ordered, error) {
	out := pyjson.NewOrdered()
	for _, n := range names {
		copy, err := open(home, n)
		if err == nil {
			var s Status
			if s, err = StatusOf(copy); err == nil {
				var lc *pyjson.Ordered
				if lc, err = LastCommit(copy); err == nil {
					out.Set(n, pyjson.NewOrdered("branch", s.Branch, "ahead", s.Ahead, "unpushed", s.Unpushed.Sum(),
						"last_commit", lc))
				}
			}
		}
		if err != nil && !cleanup.IsGitError(err) {
			return nil, err
		}
	}
	return out, nil
}

func errorAnswer(err error) (any, error) {
	if cleanup.IsGitError(err) {
		return pyjson.NewOrdered("error", err.Error()), nil
	}
	return nil, err
}

// StatusAnswer is u_status's answer: Status and last_commit.
type StatusAnswer struct {
	Status
	LastCommit *pyjson.Ordered `json:"last_commit"`
}

// UStatus is the copy's Status and last commit, or {"error": ...}.
func UStatus(home, name string) (any, error) {
	copy, err := open(home, name)
	if err != nil {
		return errorAnswer(err)
	}
	s, err := StatusOf(copy)
	if err != nil {
		return errorAnswer(err)
	}
	lc, err := LastCommit(copy)
	if err != nil {
		return errorAnswer(err)
	}
	return StatusAnswer{s, lc}, nil
}

func branchAnswer(copy string) (any, error) {
	b, err := current(copy)
	if err != nil {
		return errorAnswer(err)
	}
	return pyjson.NewOrdered("branch", b), nil
}

func fail(msg string) (any, error) { return pyjson.NewOrdered("error", msg), nil }

// UBranchCreate makes a branch (from start, a branch or "" for where the copy is) and
// switches to it. Refused with uncommitted changes, or when the branch exists.
func UBranchCreate(home, name string, branch, start any) (any, error) {
	copy, err := open(home, name)
	if err != nil {
		return errorAnswer(err)
	}
	br, err := branchName(copy, branch)
	if err != nil {
		return errorAnswer(err)
	}
	st, err := cleanup.Status(copy)
	if err != nil {
		return errorAnswer(err)
	}
	if len(st) > 0 {
		return fail("this copy has uncommitted changes: commit or stash them first")
	}
	if cleanup.HasCommit(copy, "refs/heads/"+br) {
		return fail("the branch " + br + " exists")
	}
	args := []string{"switch", "-q", "-c", br}
	if pystr.Truthy(start) {
		from, err := branchName(copy, start)
		if err != nil {
			return errorAnswer(err)
		}
		switch {
		case cleanup.HasCommit(copy, "refs/heads/"+from):
			args = append(args, "refs/heads/"+from)
		case cleanup.HasCommit(copy, "refs/remotes/origin/"+from):
			args = append(args, "--no-track", "refs/remotes/origin/"+from)
		default:
			return fail("there is no branch " + from + " in this copy")
		}
	}
	if _, err := cleanup.Git(copy, nil, 120*time.Second, args...); err != nil {
		return errorAnswer(err)
	}
	return branchAnswer(copy)
}

// UCheckout switches to a branch the copy has, or makes one tracking origin's. git refuses
// when uncommitted changes would be lost.
func UCheckout(home, name string, branch any) (any, error) {
	copy, err := open(home, name)
	if err != nil {
		return errorAnswer(err)
	}
	br, err := branchName(copy, branch)
	if err != nil {
		return errorAnswer(err)
	}
	switch {
	case cleanup.HasCommit(copy, "refs/heads/"+br):
		_, err = cleanup.Git(copy, nil, 120*time.Second, "switch", "-q", br)
	case cleanup.HasCommit(copy, "refs/remotes/origin/"+br):
		_, err = cleanup.Git(copy, nil, 120*time.Second, "switch", "-q", "-c", br, "--track", "refs/remotes/origin/"+br)
	default:
		return fail("there is no branch " + br + " in this copy (pull to fetch the remote's)")
	}
	if err != nil {
		return errorAnswer(err)
	}
	return branchAnswer(copy)
}

// PullTimeout is how long git pull may take.
var PullTimeout = 600 * time.Second

// UPull is git pull --ff-only, with GitHub access through gh's credential helper (with
// token as GH_TOKEN when one was given): {branch, output (the last lines), changed}.
func UPull(home, name, token string) (any, error) {
	copy, err := open(home, name)
	if err != nil {
		return errorAnswer(err)
	}
	br, err := current(copy)
	if err != nil {
		return errorAnswer(err)
	}
	if br == "" {
		return fail("this copy isn't on a branch: switch to one first")
	}
	head := func() (string, error) {
		b, err := cleanup.Git(copy, []int{0, 128}, 0, "rev-parse", "HEAD")
		return pystr.Strip(cleanup.Text(b)), err
	}
	before, err := head()
	if err != nil {
		return errorAnswer(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), PullTimeout)
	defer cancel()
	cmd := cleanup.GitCmd(ctx, copy, nil, "-c", "credential.helper=",
		"-c", "credential.helper=!gh auth git-credential", "pull", "--ff-only", "--no-rebase")
	if token != "" {
		cmd.Env = append(cmd.Env, "GH_TOKEN="+token)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	runErr := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return fail(cleanup.TimedOut(cmd.Args, PullTimeout))
	}
	code := 0
	if runErr != nil {
		var ee *exec.ExitError
		if !errors.As(runErr, &ee) {
			return fail(runErr.Error())
		}
		code = ee.ExitCode()
	}
	lines := pystr.SplitLines(pystr.Strip(cleanup.Text(out.Bytes())+cleanup.Text(errb.Bytes())), false)
	if len(lines) == 0 {
		lines = []string{""}
	}
	tail := strings.Join(lines[max(0, len(lines)-8):], "\n")
	if code != 0 {
		t := tail
		if t == "" {
			t = "failed"
		}
		return fail("git pull: " + pystr.Tail(t, 300))
	}
	after, err := head()
	if err != nil {
		return errorAnswer(err)
	}
	cur, err := current(copy)
	if err != nil {
		return errorAnswer(err)
	}
	return pyjson.NewOrdered("branch", cur, "output", tail, "changed", before != after), nil
}

func init() {
	person.Register("copygit.u_overview", func(a []json.RawMessage) (any, error) {
		var home string
		var names []string
		if err := person.Args(a, &home, &names); err != nil {
			return nil, err
		}
		return UOverview(home, names)
	})
	person.Register("copygit.u_status", func(a []json.RawMessage) (any, error) {
		var home, name string
		if err := person.Args(a, &home, &name); err != nil {
			return nil, err
		}
		return UStatus(home, name)
	})
	person.Register("copygit.u_branch_create", func(a []json.RawMessage) (any, error) {
		var home, name string
		var branch, start any
		if err := person.Args(a, &home, &name, &branch, &start); err != nil {
			return nil, err
		}
		return UBranchCreate(home, name, branch, start)
	})
	person.Register("copygit.u_checkout", func(a []json.RawMessage) (any, error) {
		var home, name string
		var branch any
		if err := person.Args(a, &home, &name, &branch); err != nil {
			return nil, err
		}
		return UCheckout(home, name, branch)
	})
	person.Register("copygit.u_pull", func(a []json.RawMessage) (any, error) {
		var home, name, token string
		if err := person.Args(a, &home, &name, &token); err != nil {
			return nil, err
		}
		return UPull(home, name, token)
	})
}
