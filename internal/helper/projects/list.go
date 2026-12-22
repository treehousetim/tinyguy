package projects

// A person's list: the copies on it, what each one is doing, and its errors.

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/groups"
	"github.com/treehousetim/tinyguy/internal/helper/rcclone"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/users"
)

// PortsPerCopy is serve.PORTS_PER_COPY: each served copy's block of ports (PORT, PORT_1, …).
const PortsPerCopy = 10

// opProjectAdd puts a copy on their list (internal/lists), cloned by the page right after:
// from "catalog" (an entry not removed), "github" (owner/name or a GitHub address their own
// GitHub access reads; only they see it) or "list" (New copy of a repository on their
// list: from an entry still in the catalog with no check, else through their own GitHub
// access). The name: given, else made from the repository and branch.
func opProjectAdd(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	source := strOr(req, "from")
	if source == "" {
		source = "catalog"
	}
	if source != "catalog" && source != "github" && source != "list" {
		return nil, helper.Refused("from must be catalog, github or list")
	}
	repo := GitHub.RepoFrom(strOr(req, "repo"))
	if repo == "" {
		return nil, helper.Refused("pick a repository (owner/name, or its GitHub address)")
	}
	branch, err := cleanBranch(req["branch"])
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	entry := c.CatalogEntryFor(repo, false)
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	mine := l.CopiesOf(repo)
	switch source {
	case "catalog":
		if entry == nil {
			if c.CatalogEntryFor(repo, true) != nil {
				return nil, helper.Refusedf("%s was removed from the catalog", repo)
			}
			return nil, helper.Refusedf("%s isn't in the catalog", repo)
		}
		repo = entry.Repo
		if branch == "" {
			branch = entry.Branch
		}
	case "list":
		if len(mine) == 0 {
			return nil, helper.Refusedf("%s isn't on your list", repo)
		}
		if entry != nil {
			repo = entry.Repo
		} else if repo, err = GitHub.Read(h, u, mine[0].Repo); err != nil {
			return nil, err
		}
	default:
		if repo, err = GitHub.Read(h, u, repo); err != nil {
			return nil, err
		}
	}
	label := helper.CleanLabel(strOr(req, "label"), 60)
	if label == "" {
		base, own := short(repo), ""
		if entry != nil {
			base, own = entry.Label, entry.Branch
		}
		label = base
		if branch != "" && branch != own {
			label = fmt.Sprintf("%s (%s)", base, branch)
		}
	}
	if !labelRE.MatchString(label) {
		return nil, helper.Refused("the label is one line, up to 80 characters")
	}
	asked, err := askedName(req)
	if err != nil {
		return nil, err
	}
	return addCopy(h, u, entry, repo, branch, label, asked, source)
}

// askedName is the copy's name they asked for ("" for the one made from the repository).
func askedName(req helper.Request) (string, error) {
	asked := pystr.Strip(strOr(req, "name"))
	if asked != "" && !config.NameRE.MatchString(asked) {
		return "", helper.Refused("the name may use letters, digits, '.', '_' and '-'")
	}
	return asked, nil
}

// nameTaken refuses a name their list or their ~/projects already has.
func nameTaken(h *helper.Helper, u *users.User, l lists.PersonalList, asked string) error {
	if l.Names()[asked] {
		return helper.Refusedf("there is already a copy or group called %s on your list", asked)
	}
	disk, err := groups.OnDisk(h, u, asked, "")
	if err != nil {
		return err
	}
	for _, n := range disk {
		if n == asked {
			return helper.Refusedf("you already have ~/projects/%s: pick another name", asked)
		}
	}
	return nil
}

// addCopy puts the copy on u's list (named asked, else from the repository and branch) and
// has their tokens that can push to the repository cover it.
func addCopy(h *helper.Helper, u *users.User, entry *config.CatalogEntry, repo, branch, label, asked, source string) (any, error) {
	var name string
	err := h.ChangeList(u.Unix, func(l lists.PersonalList) (lists.PersonalList, error) {
		if asked != "" {
			if err := nameTaken(h, u, l, asked); err != nil {
				return l, err
			}
			name = asked
		} else { // the catalog entry's own branch isn't part of the name
			b := branch
			if entry != nil && branch == entry.Branch {
				b = ""
			}
			base := GitHub.DefaultName(repo, b)
			disk, err := groups.OnDisk(h, u, base, "")
			if err != nil {
				return l, err
			}
			name = lists.FreeName(l, base, disk)
		}
		return l.WithCopy(config.Project{Name: name, Repo: repo, Label: label, Branch: branch, Origin: source, Added: Now()})
	})
	if err != nil {
		return nil, err
	}
	audit.Log("project-add", fmt.Sprintf("name=%s repo=%s branch=%s from=%s account=%s", name, repo, orDefault(branch),
		source, u.Unix), u.Login)
	if err := GitHub.CoverNewRepoFor(h, u, repo); err != nil {
		return nil, err
	}
	return helper.Ok("name", name, "repo", repo, "branch", branch, "label", label), nil
}

// opProjectNew makes a repository in their own GitHub account (private unless "private" is
// false, with a first commit) and puts a copy of it on their list, cloned by the page right
// after. Only they see it. A name asked for the copy is checked before GitHub is asked, so
// a refusal leaves no repository behind.
func opProjectNew(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	repoName := pystr.Strip(strOr(req, "repo_name"))
	if repoName == "" {
		return nil, helper.Refused("give the repository a name")
	}
	description := helper.CleanLabel(strOr(req, "description"), 350)
	private := true
	if v, ok := req["private"].(bool); ok {
		private = v
	}
	asked, err := askedName(req)
	if err != nil {
		return nil, err
	}
	if asked != "" {
		l, err := h.List(u.Unix)
		if err != nil {
			return nil, err
		}
		if err := nameTaken(h, u, l, asked); err != nil {
			return nil, err
		}
	}
	repo, err := GitHub.Create(h, u, repoName, description, private)
	if err != nil {
		return nil, err
	}
	return addCopy(h, u, nil, repo, "", short(repo), asked, "github")
}

// opProjectRemove takes a copy off their list: only a copy they haven't cloned (no
// ~/projects/<name>), that isn't cloning and isn't in a group.
func opProjectRemove(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	name := req.Str("name")
	err = h.ChangeList(u.Unix, func(l lists.PersonalList) (lists.PersonalList, error) {
		if _, err := l.Copy(name); err != nil {
			return l, helper.Refusedf("you have no copy called %s on your list", name)
		}
		if l.WorkspaceOf(name) != nil {
			return l, helper.Refusedf("%s is in a group; take it out there first", name)
		}
		if !h.DryRun {
			home, err := h.Home(u.Unix)
			if err != nil {
				return l, err
			}
			kinds, err := h.Kinds(u.Unix, []string{filepath.Join(home, "projects", name)})
			if err != nil {
				return l, err
			}
			if len(kinds) > 0 && kinds[0] != "" {
				return l, helper.Refusedf("you have ~/projects/%s: a cloned copy stays on your list", name)
			}
			if on, err := rcclone.IsActive(rcclone.CloneUnit(u.Unix, name)); err != nil {
				return l, err
			} else if on {
				return l, helper.Refusedf("%s is being cloned", name)
			}
		}
		return l.WithoutCopy(name)
	})
	if err != nil {
		return nil, err
	}
	audit.Log("project-remove", fmt.Sprintf("name=%s account=%s", name, u.Unix), u.Login)
	return helper.Ok(), nil
}

// CopyScript prints, as the person, a line per copy or group: what is in their
// ~/projects (a clone: its branch, changed files and last commit; a group's folder), its
// Remote Control and its site's unit. A clone's line ends with how it compares with GitHub
// as last fetched: commits GitHub's branch has and it doesn't ("" when its branch has none
// there), commits on no branch of GitHub's, its last commit's time and the repository's
// main branch.
const CopyScript = `
for n in "$@"; do
  d="$HOME/projects/$n"
  if [ ! -d "$d/.git" ] && [ -f "$d/.claude/settings.json" ]; then   # a workspace folder
    s="claude-$(printf %s "$n" | tr '.:' '__')"
    if [ ! -f "$HOME/.config/tinyguy/rc/$n" ]; then r=off
    elif tmux has-session -t "=$s" 2>/dev/null; then r=active
    else r=inactive; fi
    printf '%s\tw\t\t\t\t%s\tinactive\n' "$n" "$r"
  elif [ -d "$d/.git" ]; then
    b=$(git -C "$d" branch --show-current 2>/dev/null)
    [ -n "$b" ] || b=$(git -C "$d" rev-parse --short HEAD 2>/dev/null)
    c=$(git -C "$d" status --porcelain 2>/dev/null | wc -l)
    l=$(git -C "$d" log -1 --format='%h %s · %cr' 2>/dev/null | tr '\t' ' ')
    s="claude-$(printf %s "$n" | tr '.:' '__')"
    if [ ! -f "$HOME/.config/tinyguy/rc/$n" ]; then r=off
    elif tmux has-session -t "=$s" 2>/dev/null; then r=active
    else r=inactive; fi
    v=$(systemctl --user is-active "tinyguy-serve@$n.service" 2>/dev/null); v=${v:-inactive}
    g=$(git -C "$d" rev-list --count 'HEAD..@{upstream}' 2>/dev/null)
    a=$(git -C "$d" rev-list --count HEAD --not --remotes 2>/dev/null)
    t=$(git -C "$d" log -1 --format=%ct 2>/dev/null)
    m=$(git -C "$d" symbolic-ref --short refs/remotes/origin/HEAD 2>/dev/null)
    printf '%s\t1\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$n" "$b" "$c" "$l" "$r" "$v" "$g" "$a" "$t" "${m#origin/}"
  else
    printf '%s\t0\t\t\t\t\n' "$n"
  fi
done
`

// uCopies runs u_copies as the person ("provision.u_copies", registered by internal/serve):
// for each name, its serve recipe (a clone) and its clone log's end (one being cloned).
func uCopies(h *helper.Helper, u *users.User, names []string) (map[string]map[string]any, error) {
	home, err := h.Home(u.Unix)
	if err != nil {
		return nil, err
	}
	raw, err := person.RunAs(u.Unix, "provision.u_copies", []any{home, names}, 60*time.Second)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]any{}
	for k, v := range helper.DecodeDict(raw) {
		if m, ok := v.(map[string]any); ok {
			out[k] = m
		}
	}
	return out, nil
}

func dict(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}

// pyInt is int(text) for the copies script's count (Python's int() takes the spaces
// around it).
func pyInt(text string) (int, error) {
	if text == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(pystr.Strip(text))
	if err != nil {
		return 0, &helper.BadRequest{Msg: fmt.Sprintf("invalid literal for int() with base 10: %s", pystr.Repr(text))}
	}
	return n, nil
}

func opCopies(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	out := pyjson.NewOrdered()
	var names, order []string
	for _, p := range l.Copies {
		names = append(names, p.Name)
		order = append(order, p.Name)
		out.Set(p.Name, pyjson.NewOrdered("exists", false))
	}
	wss := map[string]bool{}
	var wsNames []string
	for _, w := range l.Groups { // a workspace: its folder (made on first use), and its Claude
		if !wss[w.Name] {
			wsNames = append(wsNames, w.Name)
		}
		wss[w.Name] = true
		ms := []string{}
		for _, m := range w.Members {
			ms = append(ms, m.Name)
		}
		if _, ok := out.Get(w.Name); !ok {
			order = append(order, w.Name)
		}
		out.Set(w.Name, pyjson.NewOrdered("exists", false, "workspace", true, "members", ms, "rc", "off"))
	}
	cp := func(n string) *pyjson.Ordered { v, _ := out.Get(n); return v.(*pyjson.Ordered) }
	if len(names) > 0 && !h.DryRun {
		r, err := person.AsUser(u.Unix, append([]string{"bash", "-c", CopyScript, "copies"}, append(names, wsNames...)...),
			person.Opts{Timeout: 30 * time.Second})
		if err != nil {
			return nil, err
		}
		for _, line := range pystr.SplitLines(r.Stdout, false) {
			x := strings.Split(line, "\t")
			if len(x) >= 6 && wss[x[0]] && x[1] == "w" {
				cp(x[0]).Set("exists", true).Set("rc", x[5])
				continue
			}
			if _, ok := out.Get(x[0]); len(x) >= 5 && ok && x[1] == "1" {
				changed, err := pyInt(x[3])
				if err != nil {
					return nil, err
				}
				rc, serve := "off", "inactive"
				if len(x) > 5 {
					rc = x[5]
				}
				if len(x) > 6 {
					serve = x[6]
				}
				e := pyjson.NewOrdered("exists", true, "ref", x[2], "changed", changed, "commit", x[4],
					"rc", rc, "serve", serve)
				for i, k := range []string{"behind", "ahead", "commit_at"} { // left out when git has no answer
					if len(x) > 7+i {
						if n, err := pyInt(x[7+i]); err == nil {
							e.Set(k, n)
						}
					}
				}
				if len(x) > 10 && x[10] != "" {
					e.Set("main_branch", x[10])
				}
				out.Set(x[0], e)
			}
		}
		db, err := ServeDB(h)
		if err != nil {
			return nil, err
		}
		sitesDB := dict(db["sites"])
		pw, err := pwd.ByName(u.Unix)
		if err != nil {
			return nil, fmt.Errorf("getpwnam(): name not found: %s", pystr.Repr(u.Unix))
		}
		repoOf := map[string]string{}
		for _, p := range l.Copies {
			repoOf[p.Name] = p.Repo
		}
		have := map[string]map[string]bool{}
		// what's in their home (serve recipes, clone logs), read as them
		facts, err := CopiesFacts(h, u, order)
		if err != nil {
			return nil, err
		}
		labels := make([]string, 0, len(sitesDB))
		for k := range sitesDB {
			labels = append(labels, k)
		}
		sort.Strings(labels)
		for _, n := range order {
			x := cp(n)
			exists, _ := x.Get("exists")
			serve, _ := x.Get("serve")
			label := ""
			for _, k := range labels {
				s := dict(sitesDB[k])
				if strVal(s["unix"]) == u.Unix && strVal(s["copy"]) == n {
					label = k
					break
				}
			}
			port := 0
			if label != "" {
				p, _ := helper.AsInt(dict(sitesDB[label])["port"])
				port = int(p)
				x.Set("site", fmt.Sprintf("https://%s.%s", label, c.Domain))
				ports := make([]int, PortsPerCopy) // PORT, PORT_1, …
				for i := range ports {
					ports[i] = port + i
				}
				x.Set("ports", ports)
			}
			if exists == true && (serve == "failed" || serve == "activating") {
				note, err := ServeNote(h, u, n)
				if err != nil {
					return nil, err
				}
				x.Set("serve_note", note)
			}
			f := facts[n]
			rcp := dict(f["recipe"])
			if exists == true && rcp != nil && pystr.Truthy(rcp["secrets"]) && repoOf[n] != "" {
				repo := repoOf[n]
				if have[repo] == nil {
					vals, err := SecretValues(h, u.Unix, repo)
					if err != nil {
						return nil, err
					}
					have[repo] = map[string]bool{}
					for k := range vals {
						have[repo][k] = true
					}
				}
				supplied := map[string]bool{}
				for k := range have[repo] {
					supplied[k] = true
				}
				ds, _ := rcp["doppler_secrets"].([]any)
				for _, k := range ds {
					supplied[pystr.Str(k)] = true
				}
				missing := []string{}
				ss, _ := rcp["secrets"].([]any)
				for _, k := range ss {
					if !supplied[pystr.Str(k)] {
						missing = append(missing, pystr.Str(k))
					}
				}
				if len(missing) > 0 {
					x.Set("missing_secrets", missing)
				}
			}
			if exists == true && pystr.Truthy(rcp) {
				reset, ok := rcp["reset"]
				if !ok {
					reset = ""
				}
				x.Set("serve_kind", rcp["kind"]).Set("migrate", rcp["migrate"]).Set("reset", reset)
				x.Set("links", rcp["links"]).Set("health_path", rcp["health"])
				if pystr.Truthy(f["checks"]) {
					x.Set("checks", f["checks"])
				}
				if label != "" && serve == "active" {
					var others []int
					seen := map[int]bool{pw.UID: true}
					for _, uid := range helper.PortListeners(port, nil) {
						if !seen[uid] {
							seen[uid] = true
							others = append(others, uid)
						}
					}
					sort.Ints(others)
					if len(others) > 0 { // someone else's program answers on this copy's port
						ids := make([]string, len(others))
						for i, o := range others {
							ids[i] = strconv.Itoa(o)
						}
						x.Set("health", "taken")
						x.Set("serve_note", fmt.Sprintf("another account (uid %s) is listening on this copy's port %d, "+
							"and the site's address shows what it serves. Tell an admin; stop and start the site once "+
							"that program is gone", strings.Join(ids, ", "), port))
					} else {
						x.Set("health", helper.SiteHealth(port, strVal(rcp["health"]), 0))
					}
				}
			}
			if tail, ok := f["clone_log"].(string); ok { // a clone in progress (or one that just finished / failed)
				st, err := rcclone.CloneState(h, u, n, tail)
				if err != nil {
					return nil, err
				}
				if len(st) > 0 {
					x.Set("clone", st)
				}
			}
		}
		if err := errorCounts(h, u, out, order, facts); err != nil {
			return nil, err
		}
		for _, n := range out.Keys() {
			v, _ := out.Get(n)
			if cp, ok := v.(*pyjson.Ordered); ok {
				if rc, has := cp.Get("rc"); has && rc != "off" {
					rcclone.RCNamesInto(h, u, l, c, out)
					break
				}
			}
		}
	}
	repos, known, err := rcclone.GhAccess(h, u)
	if err != nil {
		return nil, err
	}
	var access any
	if known {
		access = repos
	}
	return helper.Ok("account", u.Unix, "copies", out, "claude", rcclone.ClaudeReady(h, u), "access", access), nil
}

// errorCounts is _error_counts: each running (or failed) copy whose repository declares
// [errors]: how many errors since it last started (cp["errors"]), read as the person
// (`tinyguy serve error-counts`).
func errorCounts(h *helper.Helper, u *users.User, out *pyjson.Ordered, order []string, facts map[string]map[string]any) error {
	var declared []string
	for _, n := range order {
		v, _ := out.Get(n)
		x := v.(*pyjson.Ordered)
		exists, _ := x.Get("exists")
		if exists == true && pystr.Truthy(dict(facts[n]["recipe"])["errors"]) {
			declared = append(declared, n)
			x.Set("errors_declared", true)
		}
	}
	var names []string
	for _, n := range declared {
		v, _ := out.Get(n)
		serve, _ := v.(*pyjson.Ordered).Get("serve")
		if serve == "active" || serve == "activating" || serve == "failed" {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return nil
	}
	// the copies are shown without counts rather than not at all
	counts := map[string]any{}
	r, err := person.AsUser(u.Unix, append([]string{groups.Tinyguy(), "serve", "error-counts"}, names...),
		person.Opts{Timeout: 60 * time.Second, ExtraEnv: map[string]string{"TINYGUY_REPO": config.RepoRoot}})
	if err != nil {
		slog.Warn(fmt.Sprintf("error counts for %s: %s", u.Unix, err))
	} else if r.Code == 0 {
		dec := json.NewDecoder(strings.NewReader(r.Stdout))
		dec.UseNumber()
		var v any
		err := dec.Decode(&v)
		if err == nil {
			if _, extra := dec.Token(); extra == nil { // json.loads takes one value and nothing after it
				err = fmt.Errorf("Extra data")
			}
		}
		if err != nil {
			slog.Warn(fmt.Sprintf("error counts for %s: %s", u.Unix, err))
		} else if m, ok := v.(map[string]any); ok {
			counts = m
		}
	}
	for n, k := range counts {
		if v, ok := out.Get(n); ok && contains(names, n) {
			if k, ok := helper.AsInt(k); ok && k > 0 {
				v.(*pyjson.Ordered).Set("errors", k)
			}
		}
	}
	return nil
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// opErrors is a copy's Errors view: its errors from the sources its .tinyguy.toml's
// [errors] names, grouped, newest first, read now as the person (`tinyguy serve errors`).
func opErrors(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	name := req.Str("name")
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	if _, err := l.Copy(name); err != nil {
		return nil, helper.Refusedf("you have no copy called %s on your list", name)
	}
	if h.DryRun {
		return helper.Ok("copy", name, "declared", false, "count", 0, "groups", []any{}, "notes", []any{},
			"sources", []any{}), nil
	}
	args := []string{groups.Tinyguy(), "serve", "errors", name, "--json"}
	if b, ok := req.IsBool("since_start"); ok && b {
		args = append(args, "--since-start")
	}
	r, err := person.AsUser(u.Unix, args,
		person.Opts{Timeout: 120 * time.Second, ExtraEnv: map[string]string{"TINYGUY_REPO": config.RepoRoot}})
	if err != nil {
		return nil, err
	}
	res, err := decodeOrdered(r.Stdout)
	if err != nil {
		return nil, helper.Refused("couldn't read its errors: " + groups.LastLine(r.Stderr, 300))
	}
	out := helper.Ok()
	for _, k := range res.Keys() {
		v, _ := res.Get(k)
		out.Set(k, v)
	}
	return out, nil
}

// decodeOrdered reads a JSON object keeping its keys' order (its values as they are).
func decodeOrdered(text string) (*pyjson.Ordered, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("not an object")
	}
	out := pyjson.NewOrdered()
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out.Set(k.(string), v)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err == nil {
		return nil, fmt.Errorf("extra data")
	}
	return out, nil
}
