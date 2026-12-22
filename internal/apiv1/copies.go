package apiv1

// API v1: your copies and their git.
//
// Each handler calls the account helper op the dashboard's own buttons call (my_list,
// copies, project_add, clone, branches, copy_blockers, copy_remove) or one of the git ops
// made for this (copies_git, git_status, git_branch, git_checkout, git_pull;
// internal/copygit), as the person the call runs as. Removing a copy answers with the
// counts of what blocks it and never the files, commits or stash entries themselves: those
// stay with the person (the Remove dialog's drill-down).

import (
	"errors"
	"fmt"

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// Sources are where a new copy's repository comes from.
var Sources = []string{"catalog", "list", "github"}

// mine is (the list's copies by name, their names in the list's order, each one's group's
// name) from the helper's my_list.
func mine(c *Ctx) (map[string]map[string]any, []string, map[string]string, error) {
	r, err := c.Helper(map[string]any{"op": "my_list"})
	if err != nil {
		return nil, nil, nil, err
	}
	copies := map[string]map[string]any{}
	var order []string
	for _, x := range asList(r["copies"]) {
		cp := asMap(x)
		n := str(key(cp, "name"))
		if _, seen := copies[n]; !seen {
			order = append(order, n)
		}
		copies[n] = cp
	}
	group := map[string]string{}
	for _, x := range asList(r["groups"]) {
		g := asMap(x)
		for _, m := range asList(g["copies"]) {
			group[str(m)] = str(key(g, "name"))
		}
	}
	return copies, order, group, nil
}

// entry is one copy, from its list entry, the helper's `copies` entry and `copies_git` entry.
func entry(name string, item, live, git map[string]any, group string) *pyjson.Ordered {
	var lastCommit any = map[string]any{}
	if v := git["last_commit"]; pystr.Truthy(v) {
		lastCommit = v
	}
	var dirty, ahead int64
	if v := live["changed"]; pystr.Truthy(v) {
		dirty = pyInt(v)
	}
	if v := git["ahead"]; pystr.Truthy(v) {
		ahead = pyInt(v)
	}
	out := pyjson.NewOrdered("name", name, "repo", getOr(item, "repo", ""), "label", getOr(item, "label", ""),
		"branch", or(git["branch"], getOr(live, "ref", ""), getOr(item, "branch", "")),
		"cloned", pystr.Truthy(live["exists"]),
		"dirty", dirty, "ahead", ahead,
		"last_commit", lastCommit,
		"site", pyjson.NewOrdered("state", getOr(live, "serve", "inactive"), "url", getOr(live, "site", "")))
	if v := live["clone"]; pystr.Truthy(v) {
		out.Set("clone", v)
	}
	if group != "" {
		out.Set("group", group)
	}
	if v, ok := live["behind"]; ok {
		out.Set("behind", v)
	}
	if v := item["note"]; pystr.Truthy(v) {
		out.Set("note", v)
	}
	if v := item["removed_at"]; pystr.Truthy(v) {
		out.Set("removed_at", v)
	}
	return out
}

// remoteControl is each copy's Remote Control (the helper's rc_status), without the name,
// kind and group the copy's entry has already; empty when it can't be read, so the copies
// are listed without it. Each entry keeps the helper's key order.
func remoteControl(c *Ctx) map[string]*pyjson.Ordered {
	r, err := c.Helper(map[string]any{"op": "rc_status"})
	if err != nil {
		var ae *ApiError
		if errors.As(err, &ae) {
			return map[string]*pyjson.Ordered{}
		}
		panic(err)
	}
	out := map[string]*pyjson.Ordered{}
	for n, e := range asMap(r["sessions"]) {
		out[n] = withoutKeys(e, "name", "kind", "group")
	}
	return out
}

// all is every copy's entry, by name, and the names in the list's order.
func all(c *Ctx) (map[string]*pyjson.Ordered, []string, error) {
	items, order, groups, err := mine(c)
	if err != nil {
		return nil, nil, err
	}
	l, err := c.Helper(map[string]any{"op": "copies"})
	if err != nil {
		return nil, nil, err
	}
	g, err := c.Helper(map[string]any{"op": "copies_git"})
	if err != nil {
		return nil, nil, err
	}
	live, git := asMap(l["copies"]), asMap(g["copies"])
	rc := remoteControl(c)
	out := map[string]*pyjson.Ordered{}
	for _, n := range order {
		e := entry(n, items[n], asMap(live[n]), asMap(git[n]), groups[n])
		if x, ok := rc[n]; ok {
			e.Set("remote_control", x)
		}
		out[n] = e
	}
	return out, order, nil
}

func one(c *Ctx, name string) (*pyjson.Ordered, error) {
	out, _, err := all(c)
	if err != nil {
		return nil, err
	}
	e, ok := out[name]
	if !ok {
		return nil, Err(404, "not_found", "you have no copy called "+name)
	}
	return e, nil
}

func copiesList(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	out, order, err := all(c)
	if err != nil {
		return 0, nil, err
	}
	list := make([]any, 0, len(order))
	for _, n := range order {
		list = append(list, out[n])
	}
	return 200, pyjson.NewOrdered("copies", list), nil
}

func copyGet(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	out, err := one(c, params["name"])
	if err != nil {
		return 0, nil, err
	}
	cloned, _ := out.Get("cloned")
	removed, _ := out.Get("removed_at")
	if pystr.Truthy(cloned) && !pystr.Truthy(removed) {
		s, err := c.Helper(map[string]any{"op": "git_status", "name": params["name"]})
		if err != nil {
			return 0, nil, err
		}
		st := pyjson.NewOrdered()
		for _, k := range []string{"branch", "detached", "upstream", "ahead", "behind", "changed", "unpushed", "stash"} {
			st.Set(k, s[k])
		}
		out.Set("status", st)
	}
	return 200, out, nil
}

// cloneFollow is asked every 2 seconds after the clone started: the clone's state from `copies`.
func cloneFollow(name string) Follow {
	return func(c *Ctx, answer map[string]any) (string, string, any, error) {
		r, err := c.Helper(map[string]any{"op": "copies"})
		if err != nil {
			return "", "", nil, err
		}
		cp := asMap(asMap(r["copies"])[name])
		st := asMap(cp["clone"])
		if f := st["failed"]; pystr.Truthy(f) {
			return "failed", str(f), map[string]any{"failed": f}, nil
		}
		if pystr.Truthy(st["cloning"]) {
			pct := ""
			if v, ok := st["pct"]; ok && v != nil {
				pct = str(v)
			}
			return "running", pystr.Strip(fmt.Sprintf("%s %s", str(getOr(st, "phase", "")), pct)), st, nil
		}
		if pystr.Truthy(st["done"]) || pystr.Truthy(cp["exists"]) {
			tail := ""
			if v := getOr(st, "note", ""); pystr.Truthy(v) {
				tail = str(v)
			}
			return "done", tail, pyjson.NewOrdered("name", name, "branch", getOr(cp, "ref", "")), nil
		}
		return "failed", "the clone stopped before it finished", map[string]any{}, nil
	}
}

func copyCreate(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	source := str(getOr(body, "from", ""))
	ok := false
	for _, s := range Sources {
		if s == source {
			ok = true
		}
	}
	if !ok {
		return 0, nil, Err(400, "bad_request", "from must be catalog, list or github")
	}
	if !pystr.Truthy(body["repo"]) {
		return 0, nil, Err(400, "bad_request", "repo is required")
	}
	added, err := c.Helper(map[string]any{"op": "project_add", "from": source, "repo": str(body["repo"]),
		"branch": str(or(getOr(body, "branch", ""), "")), "name": str(or(getOr(body, "name", ""), ""))})
	if err != nil {
		return 0, nil, err
	}
	name := key(added, "name")
	status, out, err := c.Job("clone", map[string]any{"op": "clone", "name": name}, cloneFollow(str(name)))
	if err != nil {
		return 0, nil, err
	}
	out.Set("name", name)
	out.Set("repo", getOr(added, "repo", ""))
	out.Set("branch", getOr(added, "branch", ""))
	return status, out, nil
}

// blockers are the counts of what blocks removing a copy, from the helper's
// copy_blockers: nothing of what is in it. The branches keep the helper's order.
func blockers(b map[string]any) *pyjson.Ordered {
	unpushed := pyjson.NewOrdered()
	branches := asMap(b["branches"])
	for _, k := range keysOf(b["branches"]) {
		unpushed.Set(k, pyInt(branches[k]))
	}
	var working, stash int64
	if v := b["working"]; pystr.Truthy(v) {
		working = pyInt(v)
	}
	if v := b["stash"]; pystr.Truthy(v) {
		stash = pyInt(v)
	}
	out := pyjson.NewOrdered("git", pystr.Truthy(getOr(b, "git", true)), "working", working,
		"unpushed", unpushed, "stash", stash)
	if trees := asList(b["worktrees"]); len(trees) > 0 { // its git worktrees' own work, together
		var files, commits int64
		for _, t := range trees {
			files += pyInt(getOr(asMap(t), "working", 0))
			commits += pyInt(getOr(asMap(t), "commits", 0))
		}
		out.Set("worktrees", pyjson.NewOrdered("working", files, "commits", commits))
	}
	return out
}

func blocked(b *pyjson.Ordered) *ApiError {
	return &ApiError{Status: 409, Code: "blocked", Message: "this copy has work that isn't on GitHub: commit and push it, " +
		"or throw it away in the dashboard, then remove the copy", Extra: pyjson.NewOrdered("blockers", b)}
}

func copyDelete(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	name := params["name"]
	chk, err := c.Helper(map[string]any{"op": "copy_blockers", "name": name})
	if err != nil {
		return 0, nil, err
	}
	if pystr.Truthy(chk["blocked"]) {
		return 0, nil, blocked(blockers(chk))
	}
	r, err := c.Helper(map[string]any{"op": "copy_remove", "name": name})
	if err != nil {
		var ae *ApiError
		if !errors.As(err, &ae) {
			return 0, nil, err
		}
		again, err2 := c.Helper(map[string]any{"op": "copy_blockers", "name": name}) // work appeared since the check
		if err2 != nil {
			return 0, nil, err2
		}
		if pystr.Truthy(again["blocked"]) {
			return 0, nil, blocked(blockers(again))
		}
		return 0, nil, err
	}
	return 200, pyjson.NewOrdered("removed", true, "removed_at", r["removed_at"],
		"delete_on", asMap(r["cleanup"])["delete_on"]), nil
}

func gitStatus(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	r, err := c.Helper(map[string]any{"op": "git_status", "name": params["name"]})
	if err != nil {
		return 0, nil, err
	}
	return 200, c.Answer(r, "ok"), nil
}

func branchesList(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	name := params["name"]
	items, _, _, err := mine(c)
	if err != nil {
		return 0, nil, err
	}
	item, ok := items[name]
	if !ok {
		return 0, nil, Err(404, "not_found", "you have no copy called "+name)
	}
	repo := key(item, "repo")
	r, err := c.Helper(map[string]any{"op": "branches", "repo": repo})
	if err != nil {
		return 0, nil, err
	}
	l, err := c.Helper(map[string]any{"op": "copies"})
	if err != nil {
		return 0, nil, err
	}
	live := asMap(asMap(l["copies"])[name])
	return 200, pyjson.NewOrdered("repo", getOr(r, "repo", repo), "default", getOr(r, "default", ""),
		"current", getOr(live, "ref", ""), "branches", getOr(r, "branches", []any{})), nil
}

func branchCreate(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	if !pystr.Truthy(body["branch"]) {
		return 0, nil, Err(400, "bad_request", "branch is required")
	}
	r, err := c.Helper(map[string]any{"op": "git_branch", "name": params["name"], "branch": str(body["branch"]),
		"from": str(or(getOr(body, "from", ""), ""))})
	if err != nil {
		return 0, nil, err
	}
	return 201, pyjson.NewOrdered("branch", getOr(r, "branch", body["branch"])), nil
}

func checkout(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	if !pystr.Truthy(body["branch"]) {
		return 0, nil, Err(400, "bad_request", "branch is required")
	}
	r, err := c.Helper(map[string]any{"op": "git_checkout", "name": params["name"], "branch": str(body["branch"])})
	if err != nil {
		return 0, nil, err
	}
	return 200, pyjson.NewOrdered("branch", getOr(r, "branch", body["branch"])), nil
}

func pull(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	r, err := c.Helper(map[string]any{"op": "git_pull", "name": params["name"]})
	if err != nil {
		return 0, nil, err
	}
	return 200, pyjson.NewOrdered("branch", getOr(r, "branch", ""), "changed", pystr.Truthy(r["changed"]),
		"output", getOr(r, "output", "")), nil
}

func update(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	r, err := c.Helper(map[string]any{"op": "git_update", "name": params["name"]})
	if err != nil {
		return 0, nil, err
	}
	return 200, pyjson.NewOrdered("updated", pystr.Truthy(r["updated"]), "commits", getOr(r, "commits", 0),
		"skipped", getOr(r, "skipped", "")), nil
}

func send(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	r, err := c.Helper(map[string]any{"op": "git_send", "name": params["name"], "message": str(body["message"])})
	if err != nil {
		return 0, nil, err
	}
	return 200, pyjson.NewOrdered("branch", getOr(r, "branch", ""), "committed", getOr(r, "committed", 0)), nil
}

func setNote(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	r, err := c.Helper(map[string]any{"op": "copy_note", "name": params["name"], "note": str(body["note"])})
	if err != nil {
		return 0, nil, err
	}
	return 200, pyjson.NewOrdered("name", params["name"], "note", getOr(r, "note", "")), nil
}

func registerCopies() {
	MustAdd(Route{Method: "GET", Path: "/copies", Scope: "read", MCP: "list_copies",
		Summary: "Your copies: repository, branch, changes, commits ahead, last commit, site and Remote Control",
		Fn:      copiesList})
	MustAdd(Route{Method: "GET", Path: "/copies/{name}", Scope: "read", MCP: "get_copy",
		Summary: "One copy, with its git status", Fn: copyGet})
	MustAdd(Route{Method: "POST", Path: "/copies", Scope: "control", MCP: "create_copy",
		Summary: "Make a new copy: put a repository on your list and clone it (a job)",
		Body: []Field{
			{"from", "string", true, "catalog, list or github"},
			{"repo", "string", true, "owner/name, or its GitHub address"},
			{"branch", "string", false, "the branch the copy starts on (default: the repository's)"},
			{"name", "string", false, "the copy's name (default: made from the repository)"},
		}, Fn: copyCreate})
	MustAdd(Route{Method: "DELETE", Path: "/copies/{name}", Scope: "control", MCP: "remove_copy",
		Summary: "Remove a copy (it is kept until cleanup deletes it). Refused with 409 while it has work that isn't on GitHub",
		Fn:      copyDelete})
	MustAdd(Route{Method: "GET", Path: "/copies/{name}/status", Scope: "read", MCP: "get_status",
		Summary: "A copy's changed files with their status, unpushed commits per branch and stash count", Fn: gitStatus})
	MustAdd(Route{Method: "GET", Path: "/copies/{name}/branches", Scope: "read", MCP: "list_branches",
		Summary: "The repository's branches on GitHub, with the copy's current one", Fn: branchesList})
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/branches", Scope: "control", MCP: "create_branch",
		Summary: "Make a branch in a copy and switch to it. Refused with uncommitted changes",
		Body: []Field{
			{"branch", "string", true, "the new branch's name"},
			{"from", "string", false, "the branch to start from (default: where the copy is)"},
		}, Fn: branchCreate})
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/checkout", Scope: "control", MCP: "checkout",
		Summary: "Switch a copy to a branch (a remote branch is made local). git refuses when changes would be lost",
		Body:    []Field{{"branch", "string", true, "the branch"}}, Fn: checkout})
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/pull", Scope: "control", MCP: "pull",
		Summary: "git pull --ff-only in a copy, with your GitHub access", Fn: pull})
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/update", Scope: "control", MCP: "update_copy",
		Summary: "Fetch a copy's branch from GitHub and bring the copy up to it by fast-forward. Left alone, saying why, " +
			"with changed files, commits of its own or an agent at work in it", Fn: update})
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/send", Scope: "control", MCP: "send_to_github",
		Summary: "Commit every changed file in a copy and push its branch to GitHub, with your GitHub access",
		Body:    []Field{{"message", "string", false, "what changed, for the commit; required when files have changed"}}, Fn: send})
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/note", Scope: "control", MCP: "set_note",
		Summary: "Set a copy's note: a short line saying what the copy is for, shown as its title on the dashboard",
		Body:    []Field{{"note", "string", true, "up to 80 characters; an empty text removes the note"}}, Fn: setNote})
}
