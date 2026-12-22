package copies

// A copy and GitHub (fetch, update, push, send), and the Changes page's reads and changes.

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/audit"
	_ "github.com/treehousetim/tinyguy/internal/changes" // its person-side functions
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/users"
)

func init() {
	helper.Register("git_fetch", helper.Unlocked, opGitFetch)
	helper.Register("git_update", helper.Unlocked, opGitUpdate)
	helper.Register("git_combine", helper.Unlocked, opGitCombine)
	helper.Register("git_push", helper.Unlocked, opGitPush)
	helper.Register("git_send", helper.Unlocked, opGitSend)
	helper.Register("changes_read", helper.ReadOnly, opChangesRead)
	helper.Register("changes_do", helper.Unlocked, opChangesDo)
}

// FetchMaxAge is how old (seconds) a copy's last fetch may be before git_fetch fetches it
// again.
const FetchMaxAge = 600

// opGitFetch fetches the person's copies (name: one, "": all) not fetched in the last
// FetchMaxAge seconds (now: however recent). "errors" says what went wrong, by copy.
func opGitFetch(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	only := req.Str("name")
	if only != "" {
		if _, _, _, err := gitCopy(h, req); err != nil {
			return nil, err
		}
	}
	if h.DryRun {
		return helper.Ok("errors", map[string]string{}), nil
	}
	lst, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	hm, err := home(h, u.Unix)
	if err != nil {
		return nil, err
	}
	var ps []config.Project
	var paths []string
	for _, p := range lst.Copies {
		if p.RemovedAt == 0 && (only == "" || only == p.Name) {
			ps = append(ps, p)
			paths = append(paths, filepath.Join(hm, "projects", p.Name, ".git"))
		}
	}
	kinds, err := h.Kinds(u.Unix, paths)
	if err != nil {
		return nil, err
	}
	type access struct{ token, refusal string }
	repos, tokens, failed := map[string]access{}, map[string]string{}, map[string]string{}
	for i, p := range ps {
		if i >= len(kinds) || kinds[i] == "" {
			continue
		}
		a, ok := repos[p.Repo]
		if !ok {
			env, err := ghReady(h, u, p.Repo)
			if err != nil && !refused.Is(err) {
				return nil, err
			}
			if err != nil {
				a.refusal = err.Error()
			}
			a.token = env["GH_TOKEN"]
			repos[p.Repo] = a
		}
		if a.refusal != "" {
			failed[p.Name] = a.refusal
			continue
		}
		tokens[p.Name] = a.token
	}
	age := FetchMaxAge
	if req.Bool("now") {
		age = 0
	}
	if len(tokens) > 0 {
		r, err := call(u.Unix, "copygit.u_fetch", 850*time.Second, hm, tokens, age)
		if err != nil {
			return nil, err
		}
		for _, n := range r.keys {
			failed[n] = pystr.Str(r.get(n))
		}
	}
	return helper.Ok("errors", failed), nil
}

// withGitHub runs a person-side git function that needs GitHub access: fn's answer.
func withGitHub(h *helper.Helper, u *users.User, p config.Project, hm, fn string, args ...any) (any, *answer, error) {
	env, err := ghReady(h, u, p.Repo)
	if err != nil {
		return nil, nil, err
	}
	r, err := call(u.Unix, fn, 850*time.Second, append([]any{hm, p.Name, env["GH_TOKEN"]}, args...)...)
	if err != nil {
		return nil, nil, err
	}
	out, err := refuseOrOk(r)
	return out, r, err
}

// agentsIn is what the person-side functions need to tell whether an agent is at work in a
// copy: its session's name (its group's, in one) and the other agents' names by id.
func agentsIn(h *helper.Helper, u *users.User, name string) (string, map[string]string, error) {
	lst, err := h.List(u.Unix)
	if err != nil {
		return "", nil, err
	}
	session := name
	if w := lst.WorkspaceOf(name); w != nil {
		session = w.Name
	}
	others := map[string]string{}
	for _, id := range agents.Optional {
		others[id] = agents.Agents[id].Label
	}
	return session, others, nil
}

// opGitUpdate brings a copy up to GitHub's when nothing in it would change besides:
// {updated, commits, skipped (why it was left alone)}.
func opGitUpdate(h *helper.Helper, req helper.Request) (any, error) {
	u, p, hm, err := gitCopy(h, req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("updated", false, "commits", 0, "skipped", ""), nil
	}
	session, others, err := agentsIn(h, u, p.Name)
	if err != nil {
		return nil, err
	}
	out, r, err := withGitHub(h, u, p, hm, "copygit.u_update", session, others)
	if err != nil {
		return nil, err
	}
	if pystr.Truthy(r.get("updated")) {
		audit.Log("git-update", fmt.Sprintf("name=%s account=%s", p.Name, u.Unix), u.Login)
	}
	return out, nil
}

// opGitCombine merges GitHub's version of the copy's branch into it, its changed files
// committed first with message: {combined, commits, committed, conflicts, skipped}.
func opGitCombine(h *helper.Helper, req helper.Request) (any, error) {
	u, p, hm, err := gitCopy(h, req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("combined", false, "commits", 0, "committed", 0, "conflicts", []string{}, "skipped", ""), nil
	}
	session, others, err := agentsIn(h, u, p.Name)
	if err != nil {
		return nil, err
	}
	out, _, err := withGitHub(h, u, p, hm, "copygit.u_combine", req.Str("message"), session, others)
	if err != nil {
		return nil, err
	}
	audit.Log("git-combine", fmt.Sprintf("name=%s account=%s", p.Name, u.Unix), u.Login)
	return out, nil
}

// opGitPush pushes the copy's branch: {branch}.
func opGitPush(h *helper.Helper, req helper.Request) (any, error) {
	u, p, hm, err := gitCopy(h, req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("branch", "main"), nil
	}
	out, _, err := withGitHub(h, u, p, hm, "copygit.u_push")
	if err != nil {
		return nil, err
	}
	audit.Log("git-push", fmt.Sprintf("name=%s account=%s", p.Name, u.Unix), u.Login)
	return out, nil
}

// opGitSend commits every changed file with message and pushes: {branch, committed (how many files)}.
func opGitSend(h *helper.Helper, req helper.Request) (any, error) {
	u, p, hm, err := gitCopy(h, req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("branch", "main", "committed", 0), nil
	}
	out, _, err := withGitHub(h, u, p, hm, "copygit.u_send", req.Str("message"))
	if err != nil {
		return nil, err
	}
	audit.Log("git-send", fmt.Sprintf("name=%s account=%s", p.Name, u.Unix), u.Login)
	return out, nil
}

// changesCall runs one of internal/changes' functions with the request's "ask" (its
// fields are read by the function, as the person).
func changesCall(h *helper.Helper, req helper.Request, fn, what string, known ...string) (*answer, *users.User, config.Project, error) {
	u, p, hm, err := gitCopy(h, req)
	if err != nil {
		return nil, nil, p, err
	}
	ok := false
	for _, k := range known {
		ok = ok || k == what
	}
	if !ok {
		return nil, nil, p, helper.Refused("it must be one of " + strings.Join(known, ", "))
	}
	ask, isMap := req.Map("ask")
	if !isMap && req.Get("ask") != nil {
		return nil, nil, p, helper.Refused("ask must be an object")
	}
	if ask == nil {
		ask = map[string]any{}
	}
	if h.DryRun {
		return &answer{}, u, p, nil
	}
	r, err := call(u.Unix, fn, 11*time.Minute, hm, p.Name, what, ask)
	return r, u, p, err
}

// opChangesRead is the Changes page's reads: what is state, log, commit or diff.
func opChangesRead(h *helper.Helper, req helper.Request) (any, error) {
	r, _, _, err := changesCall(h, req, "changes.u_read", req.Str("what"), "state", "log", "commit", "diff")
	if err != nil {
		return nil, err
	}
	return refuseOrOk(r)
}

// opChangesDo stages, unstages, discards or commits: the copy's state afterwards.
func opChangesDo(h *helper.Helper, req helper.Request) (any, error) {
	do := req.Str("do")
	r, u, p, err := changesCall(h, req, "changes.u_do", do, "stage", "unstage", "discard", "commit")
	if err != nil {
		return nil, err
	}
	out, err := refuseOrOk(r)
	if err != nil {
		return nil, err
	}
	if !h.DryRun && (do == "discard" || do == "commit") {
		audit.Log("git-"+do, fmt.Sprintf("name=%s account=%s", p.Name, u.Unix), u.Login)
	}
	return out, nil
}
