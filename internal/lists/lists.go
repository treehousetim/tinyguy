// Package lists is each person's list: the copies (and groups of copies) they work on
// (lib/tinyguy/lists.py).
//
// A copy is a repository on a person's list under a name (~/projects/<name> in their
// account); a group is several of their copies worked on together by one agent terminal.
// Everything that asks "which copies does this person have, and which group is a copy in"
// goes through a PersonalList: the account helper (helper.List), the dashboard's
// /api/state (the helper's `my_list`), bin/claude-term, `render workspace` / `render
// groups`, the clone job and plugin handlers (LoadMine).
//
// Where a list is kept: /var/lib/tinyguy/lists/<account>.json (Dir), outside the person's
// home, because the account helper trusts it: which repository's option values and
// Doppler and GitHub token links a copy gets. The folder is root's (711); each file is
// root:<the person's own group> 640, written at once (a file beside it, renamed) by the
// account helper only, under lists/.lock. The person's own processes read it; other
// accounts and the dashboard's account can't (the dashboard asks the helper). A person
// without a file has an empty list.
//
// The file (version 1):
//
//	{"version": 1,
//	 "copies": [{"name": "web", "repo": "Org/web", "branch": "", "label": "Web app",
//	             "origin": "catalog", "added": 1765000000, "rc_name": "fix-login"}],
//	 "groups": [{"name": "shop", "label": "Shop", "copies": ["web", "api"],
//	             "catalog": "shop", "formerly": [], "rc_name": "shop"}],
//	 "repo_names": {"Org/web": "web"}}
//
// Names (config.NameRE) are unique among copies and groups together (both are folders in
// ~/projects). A group holds one or more of the list's copies; a copy is in one group at
// most. origin: catalog, github (added from the person's own GitHub), list (New copy of a
// repository already on it), given:<login> (an admin gave it) or migrated (from earlier
// releases' shared list, by migration 0003). removed_at (only on a copy its person removed
// with Remove my copy): when, in Unix time. The copy stays on the list with its site
// stopped until cleanup deletes it, once the grace period has passed (internal/cleanup),
// or until its person selects Keep. Earlier releases read the file and leave the key out
// when they write it, which keeps the copy. rc_name (a copy's or group's) and repo_names
// (per repository, compared without regard to case): the parts of Remote Control session
// names their person set (internal/remotecontrol), each at most config.RCPartMax characters
// (config.RCPartOK); left out when they are the default. Earlier releases read the file and
// leave them out when they write it. note (a copy's, config.NoteOK): its person's own line
// about what the copy is for; left out when there is none.
package lists

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// Dir is where the lists are kept.
var Dir = func() string {
	if v := os.Getenv("TINYGUY_LISTS_DIR"); v != "" {
		return v
	}
	return "/var/lib/tinyguy/lists"
}()

// Version is the list file's version this release reads and writes.
const Version = 1

// Marker records which earlier-release entries ImportLegacy has looked at, per account (a
// person whose home couldn't be read isn't in it, and is looked at again next time).
const Marker = ".legacy-imported.json"

// Origins are a copy's origins besides given:<login>.
var Origins = []string{"catalog", "github", "list", "migrated"}

// Error is ListError: a list file that can't be read or written, or a change that would
// break a list's rules; the message says why.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errorf(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...)} }

// IsError reports whether err is a list Error.
func IsError(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

// ErrNoCopy is KeyError(name): no copy (or session) of that name.
type ErrNoCopy struct{ Name string }

func (e ErrNoCopy) Error() string { return pystr.Repr(e.Name) }

// PersonalList is one person's list. Its methods never change it: a change returns a new
// list (the Python's frozen dataclass and replace()).
type PersonalList struct {
	Unix   string // the account whose list it is
	Copies []config.Project
	Groups []config.Workspace
	// RepoNames: the repository prefixes of Remote Control session names, in the order
	// they were set.
	RepoNames []RepoName
}

// RepoName is one repository's prefix of Remote Control session names.
type RepoName struct{ Repo, Prefix string }

// Equal compares two lists (the Python's ==).
func (l PersonalList) Equal(o PersonalList) bool {
	if l.Unix != o.Unix || len(l.Copies) != len(o.Copies) || len(l.Groups) != len(o.Groups) ||
		len(l.RepoNames) != len(o.RepoNames) {
		return false
	}
	for i := range l.RepoNames {
		if l.RepoNames[i] != o.RepoNames[i] {
			return false
		}
	}
	for i := range l.Copies {
		if l.Copies[i] != o.Copies[i] {
			return false
		}
	}
	for i := range l.Groups {
		if !l.Groups[i].Equal(o.Groups[i]) {
			return false
		}
	}
	return true
}

// Copy is the copy called name; ErrNoCopy when there is none.
func (l PersonalList) Copy(name string) (config.Project, error) {
	for _, p := range l.Copies {
		if p.Name == name {
			return p, nil
		}
	}
	return config.Project{}, ErrNoCopy{name}
}

// Group is the group called name, or nil.
func (l PersonalList) Group(name string) *config.Workspace {
	for i := range l.Groups {
		if l.Groups[i].Name == name {
			return &l.Groups[i]
		}
	}
	return nil
}

// WorkspaceOf is the group the copy name is in, or nil.
func (l PersonalList) WorkspaceOf(name string) *config.Workspace {
	for i := range l.Groups {
		for _, m := range l.Groups[i].Members {
			if m.Name == name {
				return &l.Groups[i]
			}
		}
	}
	return nil
}

// Session is one agent terminal: a group, or a copy outside one.
type Session struct {
	Project   *config.Project   // set for a copy outside a group
	Workspace *config.Workspace // set for a group
}

// Name is the session's name (the copy's or the group's).
func (s Session) Name() string {
	if s.Workspace != nil {
		return s.Workspace.Name
	}
	return s.Project.Name
}

// Label is the session's label.
func (s Session) Label() string {
	if s.Workspace != nil {
		return s.Workspace.Label
	}
	return s.Project.Label
}

// Members are the copies the session covers (a copy: itself).
func (s Session) Members() []config.Project {
	if s.Workspace != nil {
		return s.Workspace.Members
	}
	return []config.Project{*s.Project}
}

// Sessions is one entry per agent terminal: each group (in place of its members, at the
// first member's position) and every copy outside one.
func (l PersonalList) Sessions() []Session {
	var out []Session
	seen := map[string]bool{}
	for i := range l.Copies {
		w := l.WorkspaceOf(l.Copies[i].Name)
		if w == nil {
			out = append(out, Session{Project: &l.Copies[i]})
		} else if !seen[w.Name] {
			seen[w.Name] = true
			out = append(out, Session{Workspace: w})
		}
	}
	return out
}

// SessionFor is the agent terminal called name; a group member's name gives its group.
// ErrNoCopy when there is none.
func (l PersonalList) SessionFor(name string) (Session, error) {
	for _, s := range l.Sessions() {
		if s.Name() == name {
			return s, nil
		}
	}
	if w := l.WorkspaceOf(name); w != nil {
		return Session{Workspace: w}, nil
	}
	return Session{}, ErrNoCopy{name}
}

// Repos is the distinct repositories of the copies, in list order (compared without
// regard to case; the first spelling is kept).
func (l PersonalList) Repos() []string {
	repos := make([]string, len(l.Copies))
	for i, p := range l.Copies {
		repos[i] = p.Repo
	}
	return Distinct(repos)
}

// Names is every name in use on the list: copies and groups (they share ~/projects).
func (l PersonalList) Names() map[string]bool {
	out := map[string]bool{}
	for _, p := range l.Copies {
		out[p.Name] = true
	}
	for _, w := range l.Groups {
		out[w.Name] = true
	}
	return out
}

// CopiesOf is the copies of repo (compared without regard to case), in list order.
func (l PersonalList) CopiesOf(repo string) []config.Project {
	var out []config.Project
	for _, p := range l.Copies {
		if strings.EqualFold(p.Repo, repo) {
			out = append(out, p)
		}
	}
	return out
}

func (l PersonalList) clone() PersonalList {
	return PersonalList{l.Unix, append([]config.Project(nil), l.Copies...), append([]config.Workspace(nil), l.Groups...),
		append([]RepoName(nil), l.RepoNames...)}
}

// RepoNameFor is the repository prefix set for repo (compared without regard to case); ""
// for none.
func (l PersonalList) RepoNameFor(repo string) string {
	for _, x := range l.RepoNames {
		if strings.EqualFold(x.Repo, repo) {
			return x.Prefix
		}
	}
	return ""
}

// WithRepoName is the list with repo's prefix set to value (whitespace runs made one
// space); "" removes it. An Error when repo isn't a repository or value isn't a name part.
func (l PersonalList) WithRepoName(repo string, value any) (PersonalList, error) {
	if !config.RepoRE.MatchString(repo) {
		return l, errorf("%s isn't a repository (owner/name)", pystr.Repr(repo))
	}
	v, err := rcPart(value)
	if err != nil {
		return l, err
	}
	out := l.clone()
	out.RepoNames = out.RepoNames[:0]
	for _, x := range l.RepoNames {
		if !strings.EqualFold(x.Repo, repo) {
			out.RepoNames = append(out.RepoNames, x)
		}
	}
	if v != "" {
		out.RepoNames = append(out.RepoNames, RepoName{repo, v})
	}
	return out, nil
}

// WithRCName is the list with the copy's or group's name rc_name set to value (whitespace
// runs made one space; "" = the default). ErrNoCopy when there is no copy or group called
// name; an Error when value isn't a name part.
func (l PersonalList) WithRCName(name string, value any) (PersonalList, error) {
	v, err := rcPart(value)
	if err != nil {
		return l, err
	}
	return l.withRC(name, func(p *config.Project, w *config.Workspace) {
		if w != nil {
			w.RCName = v
		} else {
			p.RCName = v
		}
	})
}

// WithRCFull is the list with the copy's or group's whole session name set to value
// (whitespace runs made one space; "" = made from the parts). ErrNoCopy when there is no
// copy or group called name; an Error when value isn't a session name.
func (l PersonalList) WithRCFull(name string, value any) (PersonalList, error) {
	if !config.RCFullOK(value) {
		return l, errorf("a session name is one line of up to %d characters", config.RCFullMax)
	}
	v := strings.Join(strings.Fields(value.(string)), " ")
	return l.withRC(name, func(p *config.Project, w *config.Workspace) {
		if w != nil {
			w.RCFull = v
		} else {
			p.RCFull = v
		}
	})
}

// WithNote is the list with the copy's note set to value (whitespace runs made one space; ""
// = none). ErrNoCopy when there is no copy called name; an Error when value isn't a note.
func (l PersonalList) WithNote(name string, value any) (PersonalList, error) {
	if !config.NoteOK(value) {
		return l, errorf("a note is one line of up to %d characters", config.NoteMax)
	}
	v := strings.Join(strings.Fields(value.(string)), " ")
	if _, err := l.Copy(name); err != nil {
		return l, err
	}
	return l.withRC(name, func(p *config.Project, _ *config.Workspace) {
		if p != nil {
			p.Note = v
		}
	})
}

// withRC is the list with set run on the group called name, or on the copy called name (and
// on its entries as a group's member).
func (l PersonalList) withRC(name string, set func(*config.Project, *config.Workspace)) (PersonalList, error) {
	out := l.clone()
	if l.Group(name) != nil {
		for i := range out.Groups {
			if out.Groups[i].Name == name {
				set(nil, &out.Groups[i])
			}
		}
		return out, nil
	}
	if _, err := l.Copy(name); err != nil {
		return l, err
	}
	for i := range out.Copies {
		if out.Copies[i].Name == name {
			set(&out.Copies[i], nil)
		}
	}
	// A group's members are the copies themselves: keep them the same.
	for i := range out.Groups {
		ms := append([]config.Project(nil), out.Groups[i].Members...)
		for j := range ms {
			if ms[j].Name == name {
				set(&ms[j], nil)
			}
		}
		out.Groups[i].Members = ms
	}
	return out, nil
}

// rcPart is a part of a Remote Control session's name, whitespace runs made one space and
// the ends trimmed. An Error unless config.RCPartOK.
func rcPart(value any) (string, error) {
	if !config.RCPartOK(value) {
		return "", errorf("a Remote Control name part is one line of up to %d characters", config.RCPartMax)
	}
	return strings.Join(strings.Fields(value.(string)), " "), nil
}

// rcName is an entry's rc_name when it is one, else "".
func rcName(x map[string]any) string {
	if v, ok := x["rc_name"].(string); ok && config.RCPartOK(v) {
		return v
	}
	return ""
}

func rcFull(x map[string]any) string {
	if v, ok := x["rc_full"].(string); ok && config.RCFullOK(v) {
		return v
	}
	return ""
}

func note(x map[string]any) string {
	if v, ok := x["note"].(string); ok && config.NoteOK(v) {
		return v
	}
	return ""
}

// WithCopy is the list with p added at the end.
func (l PersonalList) WithCopy(p config.Project) (PersonalList, error) {
	if l.Names()[p.Name] {
		return l, errorf("there is already a copy or group called %s", p.Name)
	}
	out := l.clone()
	out.Copies = append(out.Copies, p)
	return out, nil
}

// WithRemoved is the list with the copy name marked removed at at (Unix time), or
// unmarked (at 0: Keep).
func (l PersonalList) WithRemoved(name string, at int64) (PersonalList, error) {
	if _, err := l.Copy(name); err != nil {
		return l, err
	}
	out := l.clone()
	for i := range out.Copies {
		if out.Copies[i].Name == name {
			out.Copies[i].RemovedAt = at
		}
	}
	// A group's members are copies too (the Python's replace() leaves the group's own
	// member objects as they were): kept as they are.
	return out, nil
}

// WithRenamed is the list with the copy name called to (on the list and in its group). A
// label that was the name follows it.
func (l PersonalList) WithRenamed(name, to string) (PersonalList, error) {
	if _, err := l.Copy(name); err != nil {
		return l, err
	}
	if name == to {
		return l, nil
	}
	if l.Names()[to] {
		return l, errorf("there is already a copy or group called %s", to)
	}
	out := l.clone()
	rename := func(p *config.Project) {
		if p.Name == name {
			if p.Label == name {
				p.Label = to
			}
			p.Name = to
		}
	}
	for i := range out.Copies {
		rename(&out.Copies[i])
	}
	for i := range out.Groups {
		out.Groups[i].Members = append([]config.Project{}, out.Groups[i].Members...)
		for k := range out.Groups[i].Members {
			rename(&out.Groups[i].Members[k])
		}
	}
	if err := Check(out); err != nil {
		return l, err
	}
	return out, nil
}

// Removed is the copies marked removed, waiting for cleanup.
func (l PersonalList) Removed() []config.Project {
	var out []config.Project
	for _, p := range l.Copies {
		if p.RemovedAt != 0 {
			out = append(out, p)
		}
	}
	return out
}

// WithoutCopy is the list without the copy name (refused while it is in a group).
func (l PersonalList) WithoutCopy(name string) (PersonalList, error) {
	if l.WorkspaceOf(name) != nil {
		return l, errorf("%s is in a group; take it out first", name)
	}
	out := l.clone()
	out.Copies = out.Copies[:0]
	for _, p := range l.Copies {
		if p.Name != name {
			out.Copies = append(out.Copies, p)
		}
	}
	return out, nil
}

// WithGroup is the list with w added, or in place of the group called oldName. An Error
// when the list would break the rules.
func (l PersonalList) WithGroup(w config.Workspace, oldName string) (PersonalList, error) {
	out := l.clone()
	if oldName != "" {
		for i := range out.Groups {
			if out.Groups[i].Name == oldName {
				out.Groups[i] = w
			}
		}
	} else {
		out.Groups = append(out.Groups, w)
	}
	if err := Check(out); err != nil {
		return l, err
	}
	return out, nil
}

// WithoutGroup is the list without the group name.
func (l PersonalList) WithoutGroup(name string) PersonalList {
	out := l.clone()
	out.Groups = out.Groups[:0]
	for _, w := range l.Groups {
		if w.Name != name {
			out.Groups = append(out.Groups, w)
		}
	}
	return out
}

// copyJSON and groupJSON are the file's entries, in the file's key order.
type copyJSON struct {
	Name      string `json:"name"`
	Repo      string `json:"repo"`
	Branch    string `json:"branch"`
	Label     string `json:"label"`
	Origin    string `json:"origin"`
	Added     int64  `json:"added"`
	RemovedAt int64  `json:"removed_at,omitempty"`
	RCName    string `json:"rc_name,omitempty"`
	RCFull    string `json:"rc_full,omitempty"`
	Note      string `json:"note,omitempty"`
}

type groupJSON struct {
	Name     string   `json:"name"`
	Label    string   `json:"label"`
	Copies   []string `json:"copies"`
	Catalog  string   `json:"catalog"`
	Formerly []string `json:"formerly"`
	RCName   string   `json:"rc_name,omitempty"`
	RCFull   string   `json:"rc_full,omitempty"`
}

// Dict is the list file's content and the helper's `my_list` answer ("account" too):
// {"version", "account", "copies", "groups", "repo_names"?}.
func (l PersonalList) Dict() *pyjson.Ordered {
	copies := make([]copyJSON, 0, len(l.Copies))
	for _, p := range l.Copies {
		copies = append(copies, copyJSON{p.Name, p.Repo, p.Branch, p.Label, p.Origin, p.Added, p.RemovedAt, p.RCName, p.RCFull, p.Note})
	}
	groups := make([]groupJSON, 0, len(l.Groups))
	for _, w := range l.Groups {
		names := make([]string, 0, len(w.Members))
		for _, m := range w.Members {
			names = append(names, m.Name)
		}
		formerly := append([]string{}, w.Formerly...)
		groups = append(groups, groupJSON{w.Name, w.Label, names, w.Catalog, formerly, w.RCName, w.RCFull})
	}
	out := pyjson.NewOrdered("version", Version, "account", l.Unix, "copies", copies, "groups", groups)
	if len(l.RepoNames) > 0 {
		// A Python dict: a repository spelled twice keeps its first place and last value.
		rn := pyjson.NewOrdered()
		for _, x := range l.RepoNames {
			rn.Set(x.Repo, x.Prefix)
		}
		out.Set("repo_names", rn)
	}
	return out
}

func when(v any) int64 {
	switch x := v.(type) {
	case float64:
		if x >= 0 && x == float64(int64(x)) {
			return int64(x)
		}
	case json.Number:
		if n, err := x.Int64(); err == nil && n >= 0 {
			return n
		}
	}
	return 0
}

func strOr(v any, def string) string {
	if pystr.Truthy(v) {
		return pystr.Str(v)
	}
	return def
}

func copyFrom(x map[string]any) config.Project {
	name := pystr.Str(x["name"])
	return config.Project{Name: name, Repo: pystr.Str(getOr(x, "repo", "")), Label: strOr(x["label"], name),
		Branch: strOr(x["branch"], ""), Origin: pystr.Str(getOr(x, "origin", "")), Added: when(getOr(x, "added", 0.0)),
		RemovedAt: when(getOr(x, "removed_at", 0.0)), RCName: rcName(x), RCFull: rcFull(x), Note: note(x)}
}

func getOr(m map[string]any, k string, def any) any {
	if v, ok := m[k]; ok {
		return v
	}
	return def
}

func groupFrom(x map[string]any, members []config.Project) config.Workspace {
	name := pystr.Str(x["name"])
	formerly := []string{}
	if fs, ok := x["formerly"].([]any); ok {
		for _, f := range fs {
			if s := pystr.Str(f); config.NameRE.MatchString(s) {
				formerly = append(formerly, s)
			}
		}
	}
	return config.Workspace{Name: name, Label: strOr(x["label"], name), Members: members, Formerly: formerly,
		Catalog: strOr(x["catalog"], ""), RCName: rcName(x), RCFull: rcFull(x)}
}

// FromDict reads Dict's answer back (the dashboard reads the helper's `my_list` with it).
// A copy or group whose name isn't one (config.NameRE), and a group member that isn't a
// copy on the list, are left out. Parse is the strict reader of the files. unix "" takes
// the answer's "account".
func FromDict(d map[string]any, unix string) PersonalList {
	var copies []config.Project
	xs, _ := d["copies"].([]any)
	for _, xv := range xs {
		x, ok := xv.(map[string]any)
		if !ok || !config.NameRE.MatchString(pystr.Str(getOr(x, "name", ""))) {
			continue
		}
		copies = append(copies, copyFrom(x))
	}
	byName := map[string]config.Project{}
	for _, p := range copies {
		byName[p.Name] = p
	}
	var groups []config.Workspace
	gs, _ := d["groups"].([]any)
	for _, gv := range gs {
		x, ok := gv.(map[string]any)
		if !ok || !config.NameRE.MatchString(pystr.Str(getOr(x, "name", ""))) {
			continue
		}
		var members []config.Project
		names, _ := x["copies"].([]any)
		for _, n := range names {
			if s, ok := n.(string); ok {
				if p, ok := byName[s]; ok {
					members = append(members, p)
				}
			}
		}
		groups = append(groups, groupFrom(x, members))
	}
	if unix == "" {
		unix = pystr.Str(getOr(d, "account", ""))
	}
	// The answer's repo_names, as decoded here, has lost its order: sorted, for the same
	// list each time.
	var repoNames []RepoName
	if rn, ok := d["repo_names"].(map[string]any); ok {
		for _, r := range sortedKeys(rn) {
			if v, ok := rn[r].(string); ok && v != "" && config.RepoRE.MatchString(r) && config.RCPartOK(v) {
				repoNames = append(repoNames, RepoName{r, v})
			}
		}
	}
	return PersonalList{unix, copies, groups, repoNames}
}

// Distinct is each repository once, compared without regard to case (the first spelling
// kept).
func Distinct(repos []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, r := range repos {
		k := strings.ToLower(r)
		if !seen[k] {
			seen[k] = true
			out = append(out, r)
		}
	}
	return out
}

// Check is an Error unless l keeps the rules (the package comment).
func Check(l PersonalList) error {
	seen := map[string]bool{}
	for _, p := range l.Copies {
		if !config.NameRE.MatchString(p.Name) {
			return errorf("%s isn't a name (letters, digits, '.', '_' and '-')", pystr.Repr(p.Name))
		}
		if !config.RepoRE.MatchString(p.Repo) {
			return errorf("%s: %s isn't a repository (owner/name)", p.Name, pystr.Repr(p.Repo))
		}
		if p.Branch != "" && !config.BranchOK(p.Branch) {
			return errorf("%s: %s isn't a git branch name", p.Name, pystr.Repr(p.Branch))
		}
		if seen[p.Name] {
			return errorf("two copies are called %s", p.Name)
		}
		seen[p.Name] = true
	}
	copies := map[string]bool{}
	for _, p := range l.Copies {
		copies[p.Name] = true
	}
	taken := map[string]string{}
	for _, w := range l.Groups {
		if !config.NameRE.MatchString(w.Name) {
			return errorf("%s isn't a name (letters, digits, '.', '_' and '-')", pystr.Repr(w.Name))
		}
		if seen[w.Name] {
			return errorf("a copy or another group is called %s too", w.Name)
		}
		seen[w.Name] = true
		if len(w.Members) == 0 {
			return errorf("group %s has no copies", w.Name)
		}
		for _, m := range w.Members {
			if !copies[m.Name] {
				return errorf("group %s: %s isn't a copy on the list", w.Name, m.Name)
			}
			if g, ok := taken[m.Name]; ok {
				return errorf("%s is in two groups (%s and %s)", m.Name, g, w.Name)
			}
			taken[m.Name] = w.Name
		}
	}
	return nil
}

// Parse reads a list file's text: an Error when it isn't a list file this release reads
// (a newer version, a copy or group that breaks the rules).
func Parse(text, unix string) (PersonalList, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return PersonalList{}, errorf("not JSON (%s)", err)
	}
	d, isDict := v.(map[string]any)
	version := "?"
	if isDict {
		version = pystr.Str(d["version"])
	}
	if !isDict || pystr.Str(d["version"]) != "1" {
		return PersonalList{}, errorf("not a version %d list (version %s)", Version, version)
	}
	rawCopies, ok1 := getOr(d, "copies", []any{}).([]any)
	rawGroups, ok2 := getOr(d, "groups", []any{}).([]any)
	valid := ok1 && ok2
	for _, x := range append(append([]any{}, rawCopies...), rawGroups...) {
		m, ok := x.(map[string]any)
		_, isStr := m["name"].(string)
		valid = valid && ok && isStr
	}
	if !valid {
		return PersonalList{}, errorf("copies and groups must be lists of {name, ...}")
	}
	for _, xv := range append(append([]any{}, rawCopies...), rawGroups...) {
		x := xv.(map[string]any)
		if v, ok := x["rc_name"]; ok && !config.RCPartOK(v) {
			return PersonalList{}, errorf("%s: rc_name must be one line of up to %d characters", x["name"], config.RCPartMax)
		}
	}
	rawNames, ok := getOr(d, "repo_names", map[string]any{}).(map[string]any)
	if !ok {
		return PersonalList{}, errorf("repo_names must be a table of repository: name part")
	}
	var repoNames []RepoName
	for _, r := range objectKeys(text, "repo_names", rawNames) {
		v := rawNames[r]
		if !config.RepoRE.MatchString(r) {
			return PersonalList{}, errorf("repo_names: %s isn't a repository (owner/name)", pystr.Repr(r))
		}
		if !config.RCPartOK(v) {
			return PersonalList{}, errorf("repo_names: %s: must be one line of up to %d characters", r, config.RCPartMax)
		}
		if v != "" {
			repoNames = append(repoNames, RepoName{r, v.(string)})
		}
	}
	var copies []config.Project
	for _, x := range rawCopies {
		copies = append(copies, copyFrom(x.(map[string]any)))
	}
	byName := map[string]config.Project{}
	for _, p := range copies {
		byName[p.Name] = p
	}
	var groups []config.Workspace
	for _, xv := range rawGroups {
		x := xv.(map[string]any)
		names, ok := x["copies"].([]any)
		var members []config.Project
		var missing []string
		for _, n := range names {
			s, isStr := n.(string)
			ok = ok && isStr
			if p, known := byName[s]; known {
				members = append(members, p)
			} else {
				missing = append(missing, s)
			}
		}
		if !ok {
			return PersonalList{}, errorf("group %s: copies must be a list of names", x["name"])
		}
		if len(missing) > 0 {
			return PersonalList{}, errorf("group %s: %s isn't a copy on the list", x["name"], strings.Join(missing, ", "))
		}
		groups = append(groups, groupFrom(x, members))
	}
	l := PersonalList{unix, copies, groups, repoNames}
	if err := Check(l); err != nil {
		return PersonalList{}, err
	}
	return l, nil
}

// Dumps is a list file's text: Dict without "account", indent 1, characters as themselves.
func Dumps(l PersonalList) string {
	d := l.Dict()
	d.Delete("account")
	b := pyjson.MustDumps(d, pyjson.Options{Indent: 1})
	return string(b) + "\n"
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// objectKeys is the keys of the top-level object's member field in text, in the file's
// order (a Python dict keeps it; a key given twice keeps its first place), from m's keys;
// sorted when the text can't be walked.
func objectKeys(text, field string, m map[string]any) []string {
	if len(m) == 0 {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(text))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return sortedKeys(m)
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return sortedKeys(m)
		}
		if k, _ := t.(string); k != field {
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				return sortedKeys(m)
			}
			continue
		}
		if t, err := dec.Token(); err != nil || t != json.Delim('{') {
			return sortedKeys(m)
		}
		var out []string
		seen := map[string]bool{}
		for dec.More() {
			t, err := dec.Token()
			if err != nil {
				return sortedKeys(m)
			}
			k, _ := t.(string)
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				return sortedKeys(m)
			}
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
		if len(out) == len(m) {
			return out
		}
		return sortedKeys(m)
	}
	return sortedKeys(m)
}
