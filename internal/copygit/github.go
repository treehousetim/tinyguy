package copygit

// A copy and GitHub: fetching what is there, bringing the copy up to date, sending its work.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/cleanup"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/remotecontrol"
)

// MessageMax is the longest commit message taken.
const MessageMax = 10_000

func or(s, other string) string {
	if s == "" {
		return other
	}
	return s
}

// plural is "1 commit", "3 commits".
func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// CallTime is how long one of the U functions here may take in all: a little less than the
// account helper waits for its answer (850 s), so that a slow one still says what happened.
var CallTime = 840 * time.Second

// left is how long the next git command may take in a call begun at start.
func left(start time.Time) time.Duration { return min(PullTimeout, CallTime-time.Since(start)) }

// remote runs a git command that talks to GitHub, for at most limit, with access through gh's credential
// helper (token as GH_TOKEN when one was given): the last lines it printed and its exit
// status.
func remote(copy, token string, limit time.Duration, args ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := cleanup.GitCmd(ctx, copy, nil, append([]string{"-c", "credential.helper=",
		"-c", "credential.helper=!gh auth git-credential"}, args...)...)
	if token != "" {
		cmd.Env = append(cmd.Env, "GH_TOKEN="+token)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return "", 0, gitErr("%s", cleanup.TimedOut(cmd.Args, limit))
	}
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return "", 0, gitErr("%s", err)
		}
		code = ee.ExitCode()
	}
	lines := pystr.SplitLines(pystr.Strip(cleanup.Text(out.Bytes())+cleanup.Text(errb.Bytes())), false)
	return strings.Join(lines[max(0, len(lines)-8):], "\n"), code, nil
}

// fetchedFile is the mark of the copy's last fetch by Tiny Guy, in its git folder.
const fetchedFile = "tinyguy-fetched" // what went wrong, empty when nothing did

// fetching is what the mark says while a fetch runs (and after one that was stopped midway).
const fetching = "fetching"

// FailedMaxAge is how long a failed fetch stands before another is tried.
const FailedMaxAge = time.Minute

// remotes is where the copy's branches on GitHub are: origin, and the remote its current
// branch follows when that is another one.
func remotes(copy string) ([]string, error) {
	out := []string{"origin"}
	br, err := current(copy)
	if err != nil || br == "" {
		return out, err
	}
	b, err := cleanup.Git(copy, []int{0, 1}, 0, "config", "--get", "branch."+br+".remote")
	if err != nil {
		return nil, err
	}
	to := pystr.Strip(cleanup.Text(b))
	if to == "" || to == "origin" {
		return out, nil
	}
	if b, err = git(copy, "remote"); err != nil {
		return nil, err
	}
	if slices.Contains(strings.Split(cleanup.Text(b), "\n"), to) {
		out = append(out, to)
	}
	return out, nil
}

// Fetch gets the branches of remotes into the copy's refs/remotes. FETCH_HEAD is left alone:
// an agent in the copy may be about to use its own. maxAge: not when one was tried within it (a
// failed one, within FailedMaxAge): what that one came to. limit: how long it may take.
func Fetch(copy, token string, maxAge, limit time.Duration) error {
	b, err := git(copy, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	mark := filepath.Join(pystr.Strip(cleanup.Text(b)), fetchedFile)
	if st, err := os.Stat(mark); err == nil && maxAge > 0 && time.Since(st.ModTime()) < maxAge {
		b, _ := os.ReadFile(mark)
		if len(b) == 0 {
			return nil
		}
		if time.Since(st.ModTime()) < FailedMaxAge {
			if string(b) == fetching {
				return nil
			}
			return gitErr("%s", string(b))
		}
	}
	from, err := remotes(copy)
	if err != nil {
		return err
	}
	if err := os.WriteFile(mark, []byte(fetching), 0o644); err != nil {
		return gitErr("%s", err)
	}
	came, until := "", time.Now().Add(limit)
	for _, r := range from {
		var tail string
		var code int
		tail, code, err = remote(copy, token, time.Until(until), "-c", "gc.auto=0", "-c", "maintenance.auto=false", "fetch", "--quiet", "--no-write-fetch-head", r)
		if err == nil && code != 0 {
			err = gitErr("git fetch: %s", pystr.Tail(or(tail, "failed"), 300))
		}
		if err != nil {
			came = err.Error()
			break
		}
	}
	os.WriteFile(mark, []byte(came), 0o644)
	return err
}

// FetchAtOnce is how many copies are fetched at the same time.
const FetchAtOnce = 4

// UFetch fetches each copy in tokens ({name: its GitHub token or ""}) not fetched in the
// last maxAge seconds: {name: what went wrong} for those that couldn't be. When the others
// took nearly all of the time a call has, a copy is left for the next call.
func UFetch(home string, tokens map[string]string, maxAge int) (map[string]string, error) {
	start, out := time.Now(), map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, FetchAtOnce)
	for name, token := range tokens {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			limit := left(start)
			if limit < CallTime/10 {
				return
			}
			copy, err := open(home, name)
			if err == nil {
				err = Fetch(copy, token, time.Duration(maxAge)*time.Second, limit)
			}
			if err != nil {
				mu.Lock()
				out[name] = err.Error()
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return out, nil
}

func skipped(why string) (any, error) {
	return pyjson.NewOrdered("updated", false, "commits", 0, "skipped", why), nil
}

// inTheWay is a file GitHub's version adds that is in the copy's folder already ("" for
// none): in a copy without changed files, one git ignores.
func inTheWay(copy string) (string, error) {
	b, err := git(copy, "diff", "--name-only", "--no-renames", "--diff-filter=A", "-z", "HEAD", "@{upstream}")
	if err != nil {
		return "", err
	}
	for _, p := range strings.Split(cleanup.Text(b), "\x00") {
		if p == "" {
			continue
		}
		if st, err := os.Lstat(filepath.Join(copy, p)); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", nil
}

// atWork is the agent at work in session (the copy's or its group's name), "" for none.
// agents: the other agents' ids and names.
func atWork(home, session string, agents map[string]string) string {
	ids := make([]string, 0, len(agents))
	for id := range agents {
		ids = append(ids, id)
	}
	at := remotecontrol.Working(home, session, ids)
	if len(at) == 0 {
		return ""
	}
	if at[0] == remotecontrol.Agent {
		return "Claude"
	}
	return agents[at[0]]
}

// mergeTree merges commits a and b without touching the copy's files or branches: the
// result's tree and the files that conflict.
func mergeTree(copy, a, b string) (tree string, conflicts []string, err error) {
	out, err := cleanup.Git(copy, []int{0, 1}, 0, "merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", a, b)
	if err != nil {
		return "", nil, err
	}
	parts := strings.Split(strings.TrimRight(cleanup.Text(out), "\x00"), "\x00")
	return parts[0], parts[1:], nil
}

// onlyMerges reports whether every commit that GitHub's version of the branch doesn't have
// is a merge as git makes it, without anything edited by hand: what they merged is on
// GitHub, so nothing is lost without them.
func onlyMerges(copy string) (bool, error) {
	b, err := git(copy, "log", "--format=%T %P", "@{upstream}..HEAD")
	if err != nil {
		return false, err
	}
	for _, line := range pystr.SplitLines(pystr.Strip(cleanup.Text(b)), false) {
		f := strings.Fields(line)
		if len(f) != 3 {
			return false, nil
		}
		tree, conflicts, err := mergeTree(copy, f[1], f[2])
		if err != nil {
			return false, err
		}
		if len(conflicts) > 0 || tree != f[0] {
			return false, nil
		}
	}
	return true, nil
}

// UUpdate brings the copy's branch up to GitHub's when that loses nothing of the copy's:
// {updated, commits, skipped (why it was left alone, "" when it wasn't)}. Left alone: a
// copy with changed files, with commits of its own (other than onlyMerges'), or with an
// agent at work in it (atWork).
func UUpdate(home, name, token, session string, agents map[string]string) (any, error) {
	start := time.Now()
	copy, err := open(home, name)
	if err != nil {
		return errorAnswer(err)
	}
	st, err := StatusOf(copy)
	if err != nil {
		return errorAnswer(err)
	}
	switch {
	case st.Detached:
		return skipped("it isn't on a branch")
	case st.Upstream == "":
		return skipped("its branch " + st.Branch + " isn't on GitHub")
	case st.Changed > 0:
		return skipped("it has " + plural(st.Changed, "changed file"))
	}
	if who := atWork(home, session, agents); who != "" {
		return skipped(who + " is working in it")
	}
	if err := Fetch(copy, token, 0, left(start)); err != nil {
		return errorAnswer(err)
	}
	if st, err = StatusOf(copy); err != nil {
		return errorAnswer(err)
	}
	if st.Upstream == "" {
		return skipped("its branch " + st.Branch + " isn't on GitHub")
	}
	bring := []string{"merge", "--ff-only", "--no-overwrite-ignore", "--quiet", "@{upstream}"}
	if st.Behind > 0 && st.Ahead > 0 {
		covered, err := onlyMerges(copy)
		if err != nil {
			return errorAnswer(err)
		}
		if !covered {
			return skipped("it has " + plural(st.Ahead, "commit") + " that GitHub doesn't have")
		}
		bring = []string{"reset", "--keep", "--quiet", "@{upstream}"}
	}
	if st.Behind > 0 {
		own, err := inTheWay(copy)
		if err != nil {
			return errorAnswer(err)
		}
		if own != "" {
			return skipped("GitHub's version adds " + own + ", and a file git ignores has that name here. Move or rename it first")
		}
		if _, err := cleanup.Git(copy, nil, left(start), bring...); err != nil {
			return errorAnswer(err)
		}
	}
	return pyjson.NewOrdered("updated", st.Behind > 0, "commits", st.Behind, "skipped", ""), nil
}

// UCombine merges GitHub's version of the copy's branch into the copy, and sends nothing:
// {combined, commits (GitHub's), committed (files), conflicts (files), skipped (why it was
// left alone)}. Changed files are committed first, with message. With conflicts nothing is
// merged. Commits that are onlyMerges' are dropped instead of merged. session, agents: as
// in UUpdate.
func UCombine(home, name, token, message, session string, agents map[string]string) (any, error) {
	start := time.Now()
	copy, err := open(home, name)
	if err != nil {
		return errorAnswer(err)
	}
	committed := 0
	answer := func(combined bool, commits int, conflicts []string, why string) (any, error) {
		if conflicts == nil {
			conflicts = []string{}
		}
		return pyjson.NewOrdered("combined", combined, "commits", commits, "committed", committed, "conflicts", conflicts, "skipped", why), nil
	}
	failed := func(err error) (any, error) {
		if committed > 0 && cleanup.IsGitError(err) {
			return fail(plural(committed, "file") + " committed in this copy, but not combined with GitHub's version. " + err.Error())
		}
		return errorAnswer(err)
	}
	br, err := current(copy)
	if err != nil {
		return errorAnswer(err)
	}
	if br == "" {
		return answer(false, 0, nil, "it isn't on a branch")
	}
	if who := atWork(home, session, agents); who != "" {
		return answer(false, 0, nil, who+" is working in it")
	}
	if err := Fetch(copy, token, 0, left(start)); err != nil {
		return errorAnswer(err)
	}
	st, err := StatusOf(copy)
	if err != nil {
		return errorAnswer(err)
	}
	if st.Upstream == "" {
		return answer(false, 0, nil, "its branch "+br+" isn't on GitHub")
	}
	if st.Behind == 0 {
		return answer(false, 0, nil, "")
	}
	if committed, _, err = commitAll(copy, message, start); err != nil {
		return errorAnswer(err)
	}
	if Merging(copy) {
		return fail("this copy is in the middle of a merge: ask an agent in it to finish the merge")
	}
	own, err := inTheWay(copy)
	if err != nil {
		return failed(err)
	}
	if own != "" {
		return answer(false, 0, nil, "GitHub's version adds "+own+", and a file git ignores has that name here. Move or rename it first")
	}
	covered, err := onlyMerges(copy)
	if err != nil {
		return failed(err)
	}
	if covered {
		if _, err := cleanup.Git(copy, nil, left(start), "reset", "--keep", "--quiet", "@{upstream}"); err != nil {
			return failed(err)
		}
		return answer(true, st.Behind, nil, "")
	}
	_, conflicts, err := mergeTree(copy, "HEAD", "@{upstream}")
	if err != nil {
		return failed(err)
	}
	if len(conflicts) > 0 {
		return answer(false, 0, conflicts, "")
	}
	if _, err := cleanup.Git(copy, nil, left(start), "merge", "--ff", "--no-edit", "--quiet", "@{upstream}"); err != nil {
		if Merging(copy) { // begun, and stopped by a hook or for want of a name to commit as
			git(copy, "merge", "--abort")
		}
		return failed(err)
	}
	return answer(true, st.Behind, nil, "")
}

// Push sends the copy's branch to the branch of the same name on its remote, which becomes
// its upstream. limit: how long that may take.
func Push(copy, token string, limit time.Duration) (string, error) {
	br, err := current(copy)
	if err != nil {
		return "", err
	}
	if br == "" {
		return "", gitErr("this copy isn't on a branch: switch to one first")
	}
	if !cleanup.HasCommit(copy, "HEAD") {
		return "", gitErr("this copy has no commits")
	}
	b, err := cleanup.Git(copy, []int{0, 1}, 0, "config", "--get", "branch."+br+".remote")
	if err != nil {
		return "", err
	}
	to := pystr.Strip(cleanup.Text(b))
	if to == "" || to == "." || strings.HasPrefix(to, "-") {
		to = "origin"
	}
	tail, code, err := remote(copy, token, limit, "push", "--set-upstream", to, "refs/heads/"+br+":refs/heads/"+br)
	if err != nil {
		return "", err
	}
	if code != 0 {
		if strings.Contains(tail, "fetch first") || strings.Contains(tail, "non-fast-forward") {
			Fetch(copy, token, 0, limit) // so that the copy's row counts them
			return "", gitErr("GitHub has commits on %s that this copy doesn't have. Combine them with this copy's first, then send again", br)
		}
		return "", gitErr("git push: %s", pystr.Tail(or(tail, "failed"), 600))
	}
	return br, nil
}

// UPush is Push: {branch}.
func UPush(home, name, token string) (any, error) {
	copy, err := open(home, name)
	if err != nil {
		return errorAnswer(err)
	}
	br, err := Push(copy, token, PullTimeout)
	if err != nil {
		return errorAnswer(err)
	}
	return pyjson.NewOrdered("branch", br), nil
}

// CommitMessage is message trimmed, when it is one a commit can have.
func CommitMessage(message string) (string, error) {
	m := pystr.Strip(strings.ReplaceAll(message, "\r\n", "\n"))
	if m == "" {
		return "", gitErr("write a short message saying what changed")
	}
	if utf8.RuneCountInString(m) > MessageMax || strings.ContainsRune(m, 0) {
		return "", gitErr("a commit message is text of up to %d characters", MessageMax)
	}
	return m, nil
}

// Merging reports whether a merge is under way (its commit is made from MERGE_MSG).
func Merging(copy string) bool {
	b, err := git(copy, "rev-parse", "--path-format=absolute", "--git-path", "MERGE_HEAD")
	if err != nil {
		return false
	}
	_, err = os.Stat(pystr.Strip(cleanup.Text(b)))
	return err == nil
}

// StageAll stages every changed file. Repositories of their own inside the copy, which it
// doesn't track, are left out (git would record only a commit's name): their paths.
func StageAll(copy string) (repos []string, err error) {
	b, err := git(copy, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, e := range strings.Split(cleanup.Text(b), "\x00") {
		if len(e) < 4 || e[1] == ' ' {
			continue
		}
		if strings.HasSuffix(e, "/") {
			repos = append(repos, e[3:])
		} else {
			paths = append(paths, e[3:])
		}
	}
	// a tracked file that such a repository, or a folder with one, took the place of
	paths = slices.DeleteFunc(paths, func(p string) bool {
		return slices.ContainsFunc(repos, func(r string) bool { return strings.HasPrefix(r, p+"/") })
	})
	for part := range slices.Chunk(paths, 200) { // a command line has a longest length
		if _, err := git(copy, append([]string{"add", "--all", "--"}, part...)...); err != nil {
			return nil, err
		}
	}
	return repos, nil
}

// commitAll commits every changed file with message (none changed: no commit): how many
// files, and the changes there were.
func commitAll(copy, message string, start time.Time) (int, []cleanup.Change, error) {
	st, err := cleanup.Status(copy)
	if err != nil || len(st) == 0 {
		return 0, st, err
	}
	m, err := CommitMessage(message)
	if err != nil {
		return 0, st, err
	}
	b, err := git(copy, "ls-files", "--unmerged", "-z")
	if err != nil {
		return 0, st, err
	}
	if len(b) > 0 {
		return 0, st, gitErr("this copy is in the middle of a merge with conflicts: ask an agent in it to finish the merge")
	}
	if _, err := StageAll(copy); err != nil {
		return 0, st, err
	}
	if b, err = git(copy, "diff", "--cached", "--name-only", "--no-renames", "-z"); err != nil {
		return 0, st, err
	}
	n := strings.Count(string(b), "\x00")
	if n > 0 || Merging(copy) {
		if _, err := cleanup.Git(copy, nil, left(start), "commit", "--quiet", "--cleanup=whitespace", "-m", m); err != nil {
			return 0, st, err
		}
	}
	return n, st, nil
}

// USend commits every changed file with message (none changed: no commit) and pushes the
// branch: {branch, committed}. Changes that can't be in a commit of this copy (StageAll's
// repositories, files edited in a submodule) stay; with nothing else to send, that is said.
// The files stay committed when the push fails.
func USend(home, name, token, message string) (any, error) {
	start := time.Now()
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
	merging := Merging(copy)
	committed, st, err := commitAll(copy, message, start)
	if err != nil {
		return errorAnswer(err)
	}
	if len(st) > 0 && committed == 0 && !merging && cleanup.HasCommit(copy, "HEAD") {
		b, err := git(copy, "rev-list", "--count", "HEAD", "--not", "--remotes")
		if err != nil {
			return errorAnswer(err)
		}
		if pystr.Strip(cleanup.Text(b)) == "0" {
			return fail("the changes are in a repository of its own inside this copy (" + strings.TrimSuffix(st[0].Path, "/") + "): commit and send them there")
		}
	}
	if br, err = Push(copy, token, left(start)); err != nil {
		if committed > 0 && cleanup.IsGitError(err) {
			return fail(plural(committed, "file") + " committed in this copy, but not sent. " + err.Error())
		}
		return errorAnswer(err)
	}
	return pyjson.NewOrdered("branch", br, "committed", committed), nil
}

func init() {
	person.Register("copygit.u_fetch", func(a []json.RawMessage) (any, error) {
		var home string
		var tokens map[string]string
		var maxAge int
		if err := person.Args(a, &home, &tokens, &maxAge); err != nil {
			return nil, err
		}
		return UFetch(home, tokens, maxAge)
	})
	person.Register("copygit.u_update", func(a []json.RawMessage) (any, error) {
		var home, name, token, session string
		var agents map[string]string
		if err := person.Args(a, &home, &name, &token, &session, &agents); err != nil {
			return nil, err
		}
		return UUpdate(home, name, token, session, agents)
	})
	person.Register("copygit.u_combine", func(a []json.RawMessage) (any, error) {
		var home, name, token, message, session string
		var agents map[string]string
		if err := person.Args(a, &home, &name, &token, &message, &session, &agents); err != nil {
			return nil, err
		}
		return UCombine(home, name, token, message, session, agents)
	})
	person.Register("copygit.u_push", func(a []json.RawMessage) (any, error) {
		var home, name, token string
		if err := person.Args(a, &home, &name, &token); err != nil {
			return nil, err
		}
		return UPush(home, name, token)
	})
	person.Register("copygit.u_send", func(a []json.RawMessage) (any, error) {
		var home, name, token, message string
		if err := person.Args(a, &home, &name, &token, &message); err != nil {
			return nil, err
		}
		return USend(home, name, token, message)
	})
}
