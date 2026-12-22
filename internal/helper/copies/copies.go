package copies

// Removing a copy, and cleanup. internal/cleanup: what blocks removing a copy and what it
// would lose (read as the person, never kept), the teardown (as the person), the settings.
// Here: the requests, the helper's own files (serve.json, options.json, the lists, the
// catalog, tokens, secrets).

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/cleanup"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/sites"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/serve"
	"github.com/treehousetim/tinyguy/internal/users"
)

func init() {
	helper.Register("copy_check", helper.ReadOnly, opCopyCheck)
	helper.Register("copy_blockers", helper.ReadOnly, opCopyBlockers)
	helper.Register("copy_files", helper.ReadOnly, opCopyFiles)
	helper.Register("copy_diff", helper.ReadOnly, opCopyDiff)
	helper.Register("copy_remove", helper.Changes, opCopyRemove)
	helper.Register("copy_rename", helper.Changes, opCopyRename)
	helper.Register("copy_keep", helper.Changes, opCopyKeep)
	helper.Register("copy_note", helper.Changes, opCopyNote)
	helper.Register("copies_git", helper.ReadOnly, opCopiesGit)
	helper.Register("git_status", helper.ReadOnly, opGitStatus)
	helper.Register("git_branch", helper.Unlocked, opGitBranch)
	helper.Register("git_checkout", helper.Unlocked, opGitCheckout)
	helper.Register("git_pull", helper.Unlocked, opGitPull)
	helper.Register("cleanup_get", helper.ReadOnly, opCleanupGet)
	helper.Register("cleanup_settings", helper.Changes, opCleanupSettings)
	helper.Register("cleanup_run", helper.Unlocked, opCleanupRun)
}

// myCopy is the request's person, their copy "name" and their list.
func myCopy(h *helper.Helper, req helper.Request) (*users.User, config.Project, lists.PersonalList, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, config.Project{}, lists.PersonalList{}, err
	}
	lst, err := h.List(u.Unix)
	if err != nil {
		return nil, config.Project{}, lists.PersonalList{}, err
	}
	name := req.Str("name")
	p, err := lst.Copy(name)
	if err != nil {
		return nil, config.Project{}, lists.PersonalList{}, helper.Refusedf("you have no copy called %s on your list", name)
	}
	return u, p, lst, nil
}

// cleanupPublic is cleanup's settings for a person, and when it deletes a copy removed at
// removedAt (0: one removed now).
func cleanupPublic(h *helper.Helper, removedAt int64) *pyjson.Ordered {
	s := cleanup.ReadSettings(h.CleanupSettings)
	if removedAt == 0 {
		removedAt = now()
	}
	due := cleanup.DeleteOn(removedAt, s)
	return pyjson.NewOrdered("on", s.On, "grace_days", s.GraceDays, "delete_on", due, "delete_day", cleanup.Day(due))
}

func home(h *helper.Helper, unix string) (string, error) { return h.Home(unix) }

// opCopyCheck is Remove my copy's dialog: what removing it would lose, read as them now
// (nothing is kept). Grouped by copy (one), then working folder, each branch, the stash.
func opCopyCheck(h *helper.Helper, req helper.Request) (any, error) {
	u, p, lst, err := myCopy(h, req)
	if err != nil {
		return nil, err
	}
	group := ""
	if w := lst.WorkspaceOf(p.Name); w != nil {
		group = w.Label
	}
	copy := pyjson.NewOrdered("name", p.Name, "repo", p.Repo, "label", p.Label, "group", group, "removed_at", p.RemovedAt)
	blocked := false
	if h.DryRun {
		copy.Set("exists", true).Set("git", true).Set("blocked", false).
			Set("working", pyjson.NewOrdered("count", 0, "files", []any{}, "truncated", false)).
			Set("branches", []any{}).Set("stash", []any{})
	} else {
		hm, err := home(h, u.Unix)
		if err != nil {
			return nil, err
		}
		d, err := call(u.Unix, "cleanup.u_details", 180*time.Second, hm, p.Name)
		if err != nil {
			return nil, err
		}
		d.into(copy)
		blocked = pystr.Truthy(d.get("blocked"))
	}
	return helper.Ok("copies", []any{copy}, "blocked", blocked, "cleanup", cleanupPublic(h, p.RemovedAt)), nil
}

// opCopyBlockers is what blocks removing my copy, as counts only (cleanup.BlockersOf): the
// API's answer to a refused removal, which an admin acting as them may see.
func opCopyBlockers(h *helper.Helper, req helper.Request) (any, error) {
	u, p, _, err := myCopy(h, req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("exists", true, "git", true, "working", 0, "branches", map[string]any{}, "stash", 0, "blocked", false), nil
	}
	hm, err := home(h, u.Unix)
	if err != nil {
		return nil, err
	}
	b, err := call(u.Unix, "cleanup.u_blockers", 180*time.Second, hm, p.Name)
	if err != nil {
		return nil, err
	}
	return b.into(helper.Ok()), nil
}

func gitItem(h *helper.Helper, req helper.Request, kinds ...string) (*users.User, config.Project, string, string, error) {
	u, p, _, err := myCopy(h, req)
	if err != nil {
		return nil, p, "", "", err
	}
	kind, ref := req.Str("kind"), req.Str("ref")
	known := false
	for _, k := range kinds {
		known = known || k == kind
	}
	if !known {
		return nil, p, "", "", helper.Refused("kind must be " + strings.Join(kinds, " or "))
	}
	if kind == "commit" && !cleanup.HashRE.MatchString(ref) || kind == "stash" && !cleanup.StashRE.MatchString(ref) {
		return nil, p, "", "", helper.Refusedf("%s isn't a %s", pystr.Repr(ref), kind)
	}
	return u, p, kind, ref, nil
}

// refuseOrOk is {"ok": true, **r}, or a refusal with r's error.
func refuseOrOk(r *answer) (any, error) {
	if e := r.get("error"); pystr.Truthy(e) {
		return nil, helper.Refused(pystr.Str(e))
	}
	return r.into(helper.Ok()), nil
}

// opCopyFiles is a commit's (not on a remote) or a stash entry's files, read as them.
func opCopyFiles(h *helper.Helper, req helper.Request) (any, error) {
	u, p, kind, ref, err := gitItem(h, req, "commit", "stash")
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("files", []any{}, "count", 0, "truncated", false), nil
	}
	hm, err := home(h, u.Unix)
	if err != nil {
		return nil, err
	}
	r, err := call(u.Unix, "cleanup.u_item_files", 120*time.Second, hm, p.Name, kind, ref)
	if err != nil {
		return nil, err
	}
	return refuseOrOk(r)
}

// opCopyDiff is one file's diff, read as them (at most cleanup.DiffLimit bytes; a binary
// file: its size).
func opCopyDiff(h *helper.Helper, req helper.Request) (any, error) {
	u, p, kind, ref, err := gitItem(h, req, "working", "commit", "stash")
	if err != nil {
		return nil, err
	}
	path := req.Str("path")
	if h.DryRun {
		return helper.Ok("path", path, "diff", "", "truncated", false), nil
	}
	hm, err := home(h, u.Unix)
	if err != nil {
		return nil, err
	}
	r, err := call(u.Unix, "cleanup.u_file_diff", 120*time.Second, hm, p.Name, kind, ref, path)
	if err != nil {
		return nil, err
	}
	return refuseOrOk(r)
}

func asUser(unix string, timeout time.Duration, args ...string) (person.Result, error) {
	return person.AsUser(unix, args, person.Opts{Timeout: timeout})
}

// stopCopySite turns the copy's site off: its route, its service (whose stop takes its
// containers down), and its compose project's containers when the service wasn't running.
// Its port slot stays until cleanup deletes the copy.
func stopCopySite(h *helper.Helper, u *users.User, name string) error {
	c, err := h.Config()
	if err != nil {
		return err
	}
	d, err := serveDB(h)
	if err != nil {
		return err
	}
	ss, _ := d["sites"].(map[string]any)
	var gone []string
	for _, k := range sortedKeys(ss) {
		s, _ := ss[k].(map[string]any)
		if s != nil && s["unix"] == u.Unix && s["copy"] == name {
			gone = append(gone, k)
		}
	}
	for _, k := range gone {
		delete(ss, k)
	}
	if len(gone) > 0 {
		if err := saveServeDB(h, d); err != nil {
			return err
		}
		if err := writeRoutes(h, c, d); err != nil {
			return err
		}
	}
	if h.DryRun {
		return nil
	}
	unit := "tinyguy-serve@" + name + ".service"
	r, err := asUser(u.Unix, 30*time.Second, "systemctl", "--user", "is-active", "-q", unit)
	if err != nil {
		return err
	}
	running := r.Code == 0
	if _, err := asUser(u.Unix, 240*time.Second, "bash", "-c", sites.ServeSwitch, "serve", name, "off"); err != nil {
		return err
	}
	if !running {
		if _, err := asUser(u.Unix, 300*time.Second, tinyguyBin(), "serve", "stop", name); err != nil {
			return err
		}
	}
	return nil
}

// opCopyRemove is Remove my copy: refused while anything in it would be lost
// (cleanup.BlockersOf, read as them); else its site stops and the copy is marked on their
// list (removed_at). Cleanup deletes it once the grace period has passed; Keep unmarks it.
func opCopyRemove(h *helper.Helper, req helper.Request) (any, error) {
	u, p, lst, err := myCopy(h, req)
	if err != nil {
		return nil, err
	}
	if p.RemovedAt != 0 {
		return helper.Ok("removed_at", p.RemovedAt, "cleanup", cleanupPublic(h, p.RemovedAt)), nil
	}
	if w := lst.WorkspaceOf(p.Name); w != nil {
		return nil, helper.Refusedf("%s is in the group %s: take it out of the group first", p.Name, w.Label)
	}
	if !h.DryRun {
		hm, err := home(h, u.Unix)
		if err != nil {
			return nil, err
		}
		kinds, err := h.Kinds(u.Unix, []string{filepath.Join(hm, "projects", p.Name)})
		if err != nil {
			return nil, err
		}
		if len(kinds) == 0 || kinds[0] == "" {
			return nil, helper.Refusedf("you have no ~/projects/%s: Remove from my list takes it off your list", p.Name)
		}
		b, err := call(u.Unix, "cleanup.u_blockers", 180*time.Second, hm, p.Name)
		if err != nil {
			return nil, err
		}
		if pystr.Truthy(b.get("blocked")) {
			return pyjson.NewOrdered("ok", false, "blocked", true,
				"error", p.Name+" has work that isn't on GitHub: check again to see it"), nil
		}
	}
	if err := stopCopySite(h, u, p.Name); err != nil {
		return nil, err
	}
	at := now()
	if err := h.ChangeList(u.Unix, func(l lists.PersonalList) (lists.PersonalList, error) {
		return l.WithRemoved(p.Name, at)
	}); err != nil {
		return nil, err
	}
	audit.Log("copy-remove", fmt.Sprintf("name=%s repo=%s account=%s", p.Name, p.Repo, u.Unix), u.Login)
	return helper.Ok("removed_at", at, "cleanup", cleanupPublic(h, at)), nil
}

// opCopyNote sets the copy's note, its person's own line about what it is for ("" = none).
func opCopyNote(h *helper.Helper, req helper.Request) (any, error) {
	u, p, _, err := myCopy(h, req)
	if err != nil {
		return nil, err
	}
	var value any = ""
	if v := req.Get("note"); v != nil {
		value = v
	}
	note := ""
	err = h.ChangeList(u.Unix, func(l lists.PersonalList) (lists.PersonalList, error) {
		l, err := l.WithNote(p.Name, value)
		if err != nil {
			return l, helper.Refused(err.Error())
		}
		q, err := l.Copy(p.Name)
		if err != nil {
			return l, helper.Refused(err.Error())
		}
		note = q.Note
		return l, nil
	})
	if err != nil {
		return nil, err
	}
	audit.Log("copy-note", fmt.Sprintf("name=%s account=%s", p.Name, u.Unix), u.Login)
	return helper.Ok("name", p.Name, "note", note), nil
}

// opCopyRename gives their copy another name: {name, to}. Its folder, its settings, its
// site's address, its ports and its conversations with Claude follow the name; its
// containers and volumes stay its own. Its site and Remote Control stop for the rename and
// start again under the new name when they were on.
func opCopyRename(h *helper.Helper, req helper.Request) (any, error) {
	u, p, lst, err := myCopy(h, req)
	if err != nil {
		return nil, err
	}
	to := strings.TrimSpace(req.Str("to"))
	if !config.NameRE.MatchString(to) {
		return nil, helper.Refused("a name is letters, digits, '.', '_' and '-', starts with a letter or a digit, and is up to 63 long")
	}
	if to == p.Name {
		return helper.Ok("name", to, "notes", []string{}), nil
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	switch {
	case p.RemovedAt != 0:
		return nil, helper.Refusedf("%s is removed: select Keep to use it again", p.Name)
	case lst.WorkspaceOf(p.Name) != nil:
		return nil, helper.Refusedf("%s is in the group %s: take it out of the group first", p.Name, lst.WorkspaceOf(p.Name).Label)
	case lst.Names()[to]:
		return nil, helper.Refusedf("you already have a copy or group called %s", to)
	}
	oldLabel, newLabel := serve.HostLabel(p.Name, u.Unix), serve.HostLabel(to, u.Unix)
	for _, q := range lst.Copies { // two names can give one address (Web.App and web-app)
		if q.Name != p.Name && serve.HostLabel(q.Name, u.Unix) == newLabel {
			return nil, helper.Refusedf("%s would have the same address as your copy %s", to, q.Name)
		}
	}
	d, err := serveDB(h)
	if err != nil {
		return nil, err
	}
	ss, _ := d["sites"].(map[string]any)
	served := false
	for label, x := range ss {
		s, _ := x.(map[string]any)
		mine := s != nil && s["unix"] == u.Unix && s["copy"] == p.Name
		served = served || mine
		if label == newLabel && s != nil && !mine {
			return nil, helper.Refusedf("the site name %s.%s is already used by %s's copy %s", newLabel, c.Domain, pystr.Str(s["unix"]), pystr.Str(s["copy"]))
		}
	}
	notes := []string{}
	rc := false
	if !h.DryRun {
		hm, err := home(h, u.Unix)
		if err != nil {
			return nil, err
		}
		kinds, err := h.Kinds(u.Unix, []string{filepath.Join(hm, "projects", p.Name), filepath.Join(hm, "projects", to),
			filepath.Join(hm, "projects", ".cloning-"+p.Name)})
		if err != nil {
			return nil, err
		}
		switch {
		case len(kinds) < 3 || kinds[0] == "":
			return nil, helper.Refusedf("you have no ~/projects/%s yet", p.Name)
		case kinds[1] != "":
			return nil, helper.Refusedf("there is a ~/projects/%s already", to)
		case kinds[2] != "":
			return nil, helper.Refusedf("%s is being cloned: rename it after", p.Name)
		}
		if err := stopCopySite(h, u, p.Name); err != nil {
			return nil, err
		}
		a, err := call(u.Unix, "cleanup.u_rename", 600*time.Second, hm, p.Name, to, oldLabel+"."+c.Domain, newLabel+"."+c.Domain)
		if err != nil {
			return nil, err
		}
		for _, n := range iterAny(a.get("notes")) {
			notes = append(notes, pystr.Str(n))
		}
		rc = pystr.Truthy(a.get("rc"))
		if !pystr.Truthy(a.get("ok")) { // nothing was renamed: its site comes back as it was
			if served {
				if _, err := serveOp(h, reqWith(req, "op", "serve", "name", p.Name, "on", "on")); err != nil {
					notes = append(notes, "its site didn't start again: "+err.Error())
				}
			}
			if rc {
				if _, err := rcOp(h, reqWith(req, "op", "rc", "name", p.Name, "on", "on")); err != nil {
					notes = append(notes, "its Remote Control didn't start again: "+err.Error())
				}
			}
			return nil, helper.Refused(strings.Join(append([]string{pystr.Str(a.get("error"))}, notes...), "; "))
		}
	}
	if err := h.ChangeList(u.Unix, func(l lists.PersonalList) (lists.PersonalList, error) {
		return l.WithRenamed(p.Name, to)
	}); err != nil {
		return nil, err
	}
	// its ports stay its own
	if d, err = serveDB(h); err != nil {
		return nil, err
	}
	if slots, _ := d["slots"].(map[string]any); slots != nil {
		if mine, _ := slots[u.Unix].(map[string]any); mine != nil {
			if v, ok := mine[p.Name]; ok {
				mine[to] = v
				delete(mine, p.Name)
				if err := saveServeDB(h, d); err != nil {
					return nil, err
				}
			}
		}
	}
	// and its own values of the repository's options
	o, err := loadOptions(h)
	if err != nil {
		return nil, err
	}
	if byCopy, _ := o["copy"].(map[string]any); byCopy != nil {
		if mine, _ := byCopy[u.Unix].(map[string]any); mine != nil {
			if v, ok := mine[p.Name]; ok {
				mine[to] = v
				delete(mine, p.Name)
				if err := saveOptions(h, o); err != nil {
					return nil, err
				}
			}
		}
	}
	if !h.DryRun { // the agents trust the folder under its new name, as they did before
		if _, err := folderTrust(h, u.Unix, c, []string{to}); err != nil {
			notes = append(notes, "the agents may ask whether to trust the folder: "+err.Error())
		}
	}
	audit.Log("copy-rename", fmt.Sprintf("name=%s to=%s repo=%s account=%s", p.Name, to, p.Repo, u.Unix), u.Login)
	site := ""
	if served {
		if _, err := serveOp(h, reqWith(req, "op", "serve", "name", to, "on", "on")); err != nil {
			notes = append(notes, "its site didn't start again (Start it from its card): "+err.Error())
		} else {
			site = "https://" + newLabel + "." + c.Domain
		}
	}
	if rc {
		if _, err := rcOp(h, reqWith(req, "op", "rc", "name", to, "on", "on")); err != nil {
			notes = append(notes, "its Remote Control didn't start again (turn it on from its card): "+err.Error())
		}
	}
	return helper.Ok("name", to, "site", site, "notes", notes), nil
}

// reqWith is req with the keys kv set (another operation's request for the same person).
func reqWith(req helper.Request, kv ...any) helper.Request {
	out := helper.Request{}
	for k, v := range req {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

// iterAny is v's items when it is a list.
func iterAny(v any) []any {
	xs, _ := v.([]any)
	return xs
}

// opCopyKeep is Keep: the removed mark comes off; the copy is theirs as before (its site
// starts again when they start it).
func opCopyKeep(h *helper.Helper, req helper.Request) (any, error) {
	u, p, _, err := myCopy(h, req)
	if err != nil {
		return nil, err
	}
	if p.RemovedAt != 0 {
		if err := h.ChangeList(u.Unix, func(l lists.PersonalList) (lists.PersonalList, error) {
			return l.WithRemoved(p.Name, 0)
		}); err != nil {
			return nil, err
		}
		audit.Log("copy-keep", fmt.Sprintf("name=%s account=%s", p.Name, u.Unix), u.Login)
	}
	return helper.Ok(), nil
}

// ---------------------------------------------------------------- a copy's git (internal/copygit), as the person

func gitCopy(h *helper.Helper, req helper.Request) (*users.User, config.Project, string, error) {
	u, p, _, err := myCopy(h, req)
	if err != nil {
		return nil, p, "", err
	}
	if p.RemovedAt != 0 {
		return nil, p, "", helper.Refusedf("%s is removed: Keep it first", p.Name)
	}
	if h.DryRun {
		return u, p, "", nil
	}
	hm, err := home(h, u.Unix)
	if err != nil {
		return nil, p, "", err
	}
	kinds, err := h.Kinds(u.Unix, []string{filepath.Join(hm, "projects", p.Name, ".git")})
	if err != nil {
		return nil, p, "", err
	}
	if len(kinds) == 0 || kinds[0] == "" {
		return nil, p, "", helper.Refusedf("you have no cloned ~/projects/%s", p.Name)
	}
	return u, p, hm, nil
}

func opCopiesGit(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("copies", map[string]any{}), nil
	}
	lst, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, p := range lst.Copies {
		names = append(names, p.Name)
	}
	hm, err := home(h, u.Unix)
	if err != nil {
		return nil, err
	}
	raw, err := person.RunAs(u.Unix, "copygit.u_overview", []any{hm, names}, 120*time.Second)
	if err != nil {
		return nil, err
	}
	return helper.Ok("copies", raw), nil
}

func opGitStatus(h *helper.Helper, req helper.Request) (any, error) {
	u, p, hm, err := gitCopy(h, req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("branch", "main", "detached", false, "upstream", "", "ahead", 0, "behind", 0, "files", []any{},
			"changed", 0, "truncated", false, "unpushed", map[string]any{}, "stash", 0, "last_commit", map[string]any{}), nil
	}
	r, err := call(u.Unix, "copygit.u_status", 60*time.Second, hm, p.Name)
	if err != nil {
		return nil, err
	}
	return refuseOrOk(r)
}

func opGitBranch(h *helper.Helper, req helper.Request) (any, error) {
	u, p, hm, err := gitCopy(h, req)
	if err != nil {
		return nil, err
	}
	branch, start := req.Str("branch"), ""
	if pystr.Truthy(req.Get("from")) {
		start = req.Str("from")
	}
	if h.DryRun {
		return helper.Ok("branch", branch), nil
	}
	r, err := call(u.Unix, "copygit.u_branch_create", 130*time.Second, hm, p.Name, branch, start)
	if err != nil {
		return nil, err
	}
	out, err := refuseOrOk(r)
	if err != nil {
		return nil, err
	}
	from := start
	if from == "" {
		from = "(here)"
	}
	audit.Log("git-branch", fmt.Sprintf("name=%s branch=%s from=%s account=%s", p.Name, branch, from, u.Unix), u.Login)
	return out, nil
}

func opGitCheckout(h *helper.Helper, req helper.Request) (any, error) {
	u, p, hm, err := gitCopy(h, req)
	if err != nil {
		return nil, err
	}
	branch := req.Str("branch")
	if h.DryRun {
		return helper.Ok("branch", branch), nil
	}
	r, err := call(u.Unix, "copygit.u_checkout", 130*time.Second, hm, p.Name, branch)
	if err != nil {
		return nil, err
	}
	out, err := refuseOrOk(r)
	if err != nil {
		return nil, err
	}
	audit.Log("git-checkout", fmt.Sprintf("name=%s branch=%s account=%s", p.Name, branch, u.Unix), u.Login)
	return out, nil
}

func opGitPull(h *helper.Helper, req helper.Request) (any, error) {
	u, p, hm, err := gitCopy(h, req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("branch", "main", "output", "", "changed", false), nil
	}
	env, err := ghReady(h, u, p.Repo)
	if err != nil {
		return nil, err
	}
	r, err := call(u.Unix, "copygit.u_pull", 620*time.Second, hm, p.Name, env["GH_TOKEN"])
	if err != nil {
		return nil, err
	}
	out, err := refuseOrOk(r)
	if err != nil {
		return nil, err
	}
	audit.Log("git-pull", fmt.Sprintf("name=%s account=%s", p.Name, u.Unix), u.Login)
	return out, nil
}

// ---------------------------------------------------------------- cleanup's settings

// opCleanupGet is Settings → Machine → Cleanup: on or off, the grace period, the last run,
// and the copies waiting (account, copy, repository and when each is deleted; nothing of
// what the copies hold).
func opCleanupGet(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := h.Admin(req); err != nil {
		return nil, err
	}
	s := cleanup.ReadSettings(h.CleanupSettings)
	all, err := lists.EveryList(h.ListsDir, false)
	if err != nil {
		return nil, err
	}
	type w struct {
		due           int64
		account, copy string
		item          *pyjson.Ordered
	}
	var ws []w
	for _, lst := range all {
		for _, p := range lst.Removed() {
			due := cleanup.DeleteOn(p.RemovedAt, s)
			ws = append(ws, w{due, lst.Unix, p.Name, pyjson.NewOrdered("account", lst.Unix, "copy", p.Name, "repo", p.Repo,
				"removed_at", p.RemovedAt, "delete_on", due, "delete_day", cleanup.Day(due))})
		}
	}
	sortStable(len(ws), func(i, j int) bool {
		a, b := ws[i], ws[j]
		if a.due != b.due {
			return a.due < b.due
		}
		if a.account != b.account {
			return a.account < b.account
		}
		return a.copy < b.copy
	}, func(i, j int) { ws[i], ws[j] = ws[j], ws[i] })
	waiting := []*pyjson.Ordered{}
	for _, x := range ws {
		waiting = append(waiting, x.item)
	}
	return helper.Ok("on", s.On, "grace_days", s.GraceDays, "default_grace_days", cleanup.GraceDays,
		"max_grace_days", cleanup.MaxGraceDays, "changed_by", s.ChangedBy, "changed_at", s.ChangedAt,
		"waiting", waiting, "last", cleanup.ReadLast(h.CleanupLast)), nil
}

func opCleanupSettings(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	s := cleanup.ReadSettings(h.CleanupSettings)
	on := s.On
	if req.Get("on") != nil {
		b, ok := req.IsBool("on")
		if !ok {
			return nil, helper.Refused("on must be true or false")
		}
		on = b
	}
	days := int64(s.GraceDays)
	if req.Get("grace_days") != nil {
		n, ok := req.Int("grace_days")
		if !ok || n < 1 || n > cleanup.MaxGraceDays {
			return nil, helper.Refusedf("the grace period is 1 to %d days", cleanup.MaxGraceDays)
		}
		days = n
	}
	n := cleanup.Settings{On: on, GraceDays: int(days), ChangedBy: actor, ChangedAt: now()}
	if err := cleanup.WriteSettings(n, h.CleanupSettings); err != nil {
		return nil, err
	}
	audit.Log("cleanup-settings", fmt.Sprintf("on=%s grace_days=%d", pystr.Str(on), days), actor)
	return helper.Ok("on", on, "grace_days", days), nil
}

func runAs(unix, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
	return person.RunAs(unix, fn, args, timeout)
}
