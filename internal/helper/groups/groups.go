package groups

// A person's groups: several of their copies worked on together by one agent terminal
// (config.Workspace), on their own list.

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/users"
)

func init() {
	helper.Register("group_create", helper.Changes, opGroupCreate)
	helper.Register("group_update", helper.Changes, opGroupUpdate)
	helper.Register("group_remove", helper.Changes, opGroupRemove)
}

// Tinyguy is the tinyguy binary of this checkout (what `python3 -m tinyguy.<X>` was).
func Tinyguy() string { return filepath.Join(config.RepoRoot, "bin", "tinyguy") }

// RenderAs is _render_as: `tinyguy render <args>` as them (nil in DryRun). timeout 0 is
// 300 s.
func RenderAs(h *helper.Helper, u *users.User, timeout time.Duration, args ...string) (*person.Result, error) {
	if h.DryRun {
		return nil, nil
	}
	if timeout == 0 {
		timeout = 300 * time.Second
	}
	r, err := person.AsUser(u.Unix, append([]string{Tinyguy(), "render"}, args...),
		person.Opts{Timeout: timeout, ExtraEnv: map[string]string{"TINYGUY_REPO": config.RepoRoot}})
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// LastLine is (text.strip().splitlines() or ["?"])[-1][:limit]: a command's last line of
// output, for a refusal.
func LastLine(text string, limit int) string {
	lines := pystr.SplitLines(pystr.Strip(text), false)
	if len(lines) == 0 {
		return "?"
	}
	return pystr.Head(lines[len(lines)-1], limit)
}

// syncGroup is _sync_group: their group's folder (render workspace, as them).
func syncGroup(h *helper.Helper, u *users.User, name string) ([]string, error) {
	r, err := RenderAs(h, u, 0, "workspace", name)
	if err != nil {
		return nil, err
	}
	if r == nil || r.Code == 0 || r.Code == 3 { // 3: no copy of any member yet: made on first use
		return []string{}, nil
	}
	return []string{LastLine(r.Stderr, 200)}, nil
}

func group(l lists.PersonalList, name string) (*config.Workspace, error) {
	w := l.Group(name)
	if w == nil {
		return nil, helper.Refusedf("no group called %s", name)
	}
	return w, nil
}

// get is req.get(key, def).
func get(req helper.Request, key string, def any) any {
	if v, ok := req[key]; ok {
		return v
	}
	return def
}

// strOr is str(req.get(key, "") or ""): "" for a missing or false value.
func strOr(req helper.Request, key string) string {
	v := req[key]
	if !pystr.Truthy(v) {
		return ""
	}
	return pystr.Str(v)
}

// iterStrings is [str(x) for x in v or []]: a list's items, a string's characters, an
// object's keys; anything else can't be iterated (a TypeError in the Python).
func iterStrings(v any) ([]string, error) {
	if !pystr.Truthy(v) {
		return []string{}, nil
	}
	out := []string{}
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			out = append(out, pystr.Str(e))
		}
	case []string:
		out = append(out, x...)
	case string:
		for _, r := range x {
			out = append(out, string(r))
		}
	case map[string]any:
		for k := range x {
			out = append(out, k)
		}
		lists.SortFold(out)
	default:
		return nil, typeError(fmt.Sprintf("'%s' object is not iterable", pyType(v)))
	}
	return out, nil
}

type typeError string

func (e typeError) Error() string    { return string(e) }
func (e typeError) TypeName() string { return "TypeError" }

func pyType(v any) string {
	switch v.(type) {
	case bool:
		return "bool"
	case nil:
		return "NoneType"
	}
	if _, ok := helper.AsInt(v); ok {
		return "int"
	}
	return "float"
}

// ReprList is a Python list of strings as repr() writes it: ['a', 'b'].
func ReprList(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = pystr.Repr(x)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func members(l lists.PersonalList, names []string) ([]config.Project, error) {
	out := make([]config.Project, 0, len(names))
	for _, n := range names {
		p, err := l.Copy(n)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func opGroupCreate(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	label := helper.CleanLabel(get(req, "label", ""), 60)
	if label == "" {
		label = "Group"
	}
	projects, err := iterStrings(req["projects"])
	if err != nil {
		return nil, err
	}
	var name string
	err = h.ChangeList(u.Unix, func(l lists.PersonalList) (lists.PersonalList, error) {
		names := map[string]bool{}
		for _, p := range l.Copies {
			names[p.Name] = true
		}
		seen := map[string]bool{}
		subset := true
		for _, p := range projects {
			seen[p] = true
			if !names[p] {
				subset = false
			}
		}
		if len(projects) < 2 || len(seen) != len(projects) || !subset {
			return l, helper.Refused("a group needs two or more of your copies")
		}
		busy := map[string]string{}
		for _, w := range l.Groups {
			for _, m := range w.Members {
				busy[m.Name] = w.Label
			}
		}
		var taken []string
		for _, p := range projects {
			if lbl, ok := busy[p]; ok {
				taken = append(taken, fmt.Sprintf("%s (in %s)", p, lbl))
			}
		}
		if len(taken) > 0 {
			return l, helper.Refused("already in a group: " + strings.Join(taken, ", "))
		}
		var removed []string
		for _, p := range projects {
			if c, _ := l.Copy(p); c.RemovedAt != 0 {
				removed = append(removed, p)
			}
		}
		if len(removed) > 0 {
			return l, helper.Refused("removed (Keep brings it back first): " + strings.Join(removed, ", "))
		}
		slug := GroupSlug(label)
		disk, err := OnDisk(h, u, slug, "")
		if err != nil {
			return l, err
		}
		name = lists.FreeName(l, slug, disk)
		ms, err := members(l, projects)
		if err != nil {
			return l, err
		}
		return l.WithGroup(config.Workspace{Name: name, Label: label, Members: ms}, "")
	})
	if err != nil {
		return nil, err
	}
	audit.Log("group", fmt.Sprintf("create %s %s account=%s", name, ReprList(projects), u.Unix), u.Login)
	notes, err := syncGroup(h, u, name)
	if err != nil {
		return nil, err
	}
	return helper.Ok("name", name, "label", label, "notes", notes), nil
}

// ungroupOne moves their copy of a member back out of the group's folder (as them).
const ungroupOne = `g="$HOME/projects/$1" l="$HOME/projects/$2"; ` +
	`[ -d "$g/$2" ] && [ -L "$l" ] || exit 0; rm "$l" && mv "$g/$2" "$l"`

func opGroupUpdate(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	add, remove := strOr(req, "add"), strOr(req, "remove")
	var oldName, name, label string
	err = h.ChangeList(u.Unix, func(l lists.PersonalList) (lists.PersonalList, error) {
		w, err := group(l, req.Str("name"))
		if err != nil {
			return l, err
		}
		var projects []string
		for _, m := range w.Members {
			projects = append(projects, m.Name)
		}
		oldName = w.Name
		label, name = w.Label, w.Name
		formerly := append([]string(nil), w.Formerly...)
		if pystr.Truthy(req["label"]) {
			label = helper.CleanLabel(req["label"], 60)
			if label == "" {
				label = w.Label
			}
			slug := GroupSlug(label)
			disk, err := OnDisk(h, u, slug, w.Name)
			if err != nil {
				return l, err
			}
			others := lists.PersonalList{Unix: u.Unix, Copies: l.Copies, Groups: l.WithoutGroup(w.Name).Groups}
			if n := lists.FreeName(others, slug, disk); n != w.Name {
				var f []string
				for _, x := range append([]string{w.Name}, formerly...) {
					if x != n {
						f = append(f, x)
					}
				}
				if len(f) > 5 {
					f = f[:5]
				}
				formerly, name = f, n
			}
		}
		if add != "" {
			if _, err := l.Copy(add); err != nil {
				return l, helper.Refusedf("you have no copy called %s", add)
			}
			if other := l.WorkspaceOf(add); other != nil && other.Name != w.Name {
				return l, helper.Refusedf("%s is in %s; take it out there first", add, other.Label)
			}
			if c, _ := l.Copy(add); c.RemovedAt != 0 {
				return l, helper.Refusedf("%s is removed: Keep brings it back first", add)
			}
			if !contains(projects, add) {
				projects = append(projects, add)
			}
		}
		if remove != "" {
			if !contains(projects, remove) {
				return l, helper.Refusedf("%s isn't in %s", remove, w.Label)
			}
			if len(projects) <= 1 {
				return l, helper.Refused("a group keeps at least one copy: use Ungroup instead")
			}
			for i, p := range projects {
				if p == remove {
					projects = append(projects[:i], projects[i+1:]...)
					break
				}
			}
		}
		ms, err := members(l, projects)
		if err != nil {
			return l, err
		}
		return l.WithGroup(config.Workspace{Name: name, Label: label, Members: ms, Formerly: formerly, Catalog: w.Catalog}, w.Name)
	})
	if err != nil {
		return nil, err
	}
	if remove != "" && !h.DryRun { // their copy of it moves back out of the group's folder
		if _, err := person.AsUser(u.Unix, []string{"bash", "-c", ungroupOne, "out", oldName, remove},
			person.Opts{Timeout: 60 * time.Second}); err != nil {
			return nil, err
		}
	}
	audit.Log("group", fmt.Sprintf("update %s -> %s label=%s add=%s remove=%s account=%s",
		oldName, name, pystr.Repr(label), add, remove, u.Unix), u.Login)
	notes, err := syncGroup(h, u, name)
	if err != nil {
		return nil, err
	}
	return helper.Ok("name", name, "label", label, "notes", notes), nil
}

func opGroupRemove(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	w, err := group(l, req.Str("name"))
	if err != nil {
		return nil, err
	}
	args := []string{"ungroup", w.Name}
	for _, m := range w.Members {
		args = append(args, m.Name)
	}
	notes := []string{}
	r, err := RenderAs(h, u, 0, args...)
	if err != nil {
		return nil, err
	}
	if r != nil {
		for _, line := range pystr.SplitLines(r.Stdout, false) {
			if strings.HasPrefix(line, "left ") {
				notes = append(notes, line)
			}
		}
	}
	gone := w.Name
	if err := h.ChangeList(u.Unix, func(l lists.PersonalList) (lists.PersonalList, error) {
		return l.WithoutGroup(gone), nil
	}); err != nil {
		return nil, err
	}
	audit.Log("group", fmt.Sprintf("remove %s account=%s", gone, u.Unix), u.Login)
	return helper.Ok("notes", notes), nil
}
