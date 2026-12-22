package copies

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/cleanup"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/users"
)

// cleanupLock: one cleanup run at a time.
var cleanupLock sync.Mutex

func sortStable(n int, less func(i, j int) bool, swap func(i, j int)) {
	sort.Stable(sorter{n, less, swap})
}

type sorter struct {
	n    int
	less func(i, j int) bool
	swap func(i, j int)
}

func (s sorter) Len() int           { return s.n }
func (s sorter) Less(i, j int) bool { return s.less(i, j) }
func (s sorter) Swap(i, j int)      { s.swap(i, j) }

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// opCleanupRun is Run cleanup now (an admin), or the daily run (tinyguy-cleanup.timer,
// connecting as root; only while cleanup is on). One run at a time.
func opCleanupRun(h *helper.Helper, req helper.Request) (any, error) {
	scheduled := req.Bool("scheduled")
	var actor string
	if scheduled {
		if uid, ok := req.PeerUID(); !ok || uid != 0 {
			return nil, helper.Refused("only the daily cleanup timer starts a scheduled run")
		}
		actor = "daily cleanup"
	} else {
		a, err := h.Admin(req)
		if err != nil {
			return nil, err
		}
		actor = a
	}
	if !cleanupLock.TryLock() {
		return nil, helper.Refused("cleanup is running already")
	}
	defer cleanupLock.Unlock()
	report, err := CleanupRun(h, actor, scheduled, 0)
	if err != nil {
		return nil, err
	}
	return helper.Ok("report", report), nil
}

// CleanupRun is marked copies past their grace period, then leftovers, then removed catalog
// entries no copy is left of. The report names accounts, copies and repositories, never
// what the copies held; it is kept in cleanup.LastFile for the Cleanup section. at 0 is
// now.
func CleanupRun(h *helper.Helper, actor string, scheduled bool, at int64) (*cleanup.Report, error) {
	s := cleanup.ReadSettings(h.CleanupSettings)
	if at == 0 {
		at = now()
	}
	report := cleanup.NewReport(now(), actor, scheduled, s)
	if scheduled && !s.On {
		report.Off = true
	} else {
		all, err := lists.EveryList(h.ListsDir, false)
		if err != nil {
			return nil, err
		}
		for _, lst := range all {
			for _, p := range lst.Removed() {
				due := cleanup.DeleteOn(p.RemovedAt, s)
				if due > at {
					report.Waiting = append(report.Waiting, pyjson.NewOrdered("account", lst.Unix, "copy", p.Name,
						"repo", p.Repo, "delete_on", due, "delete_day", cleanup.Day(due)))
					continue
				}
				if err := locked(func() error { return collect(h, lst.Unix, p.Name, report, actor) }); err != nil {
					return nil, err
				}
			}
		}
		if err := leftovers(h, report, actor); err != nil {
			return nil, err
		}
		if err := locked(func() error { return tombstones(h, report, actor) }); err != nil {
			return nil, err
		}
	}
	report.Finished = now()
	if err := cleanup.WriteLast(report, h.CleanupLast); err != nil {
		return nil, err
	}
	audit.Log("cleanup-run", cleanup.Summary(report), actor)
	return report, nil
}

// locked runs fn holding the change lock (cleanup_run is Unlocked: it takes the lock for
// each copy it deletes).
func locked(fn func() error) error {
	helper.ChangeLock.Lock()
	defer helper.ChangeLock.Unlock()
	return fn()
}

// TeardownTimeout is the longest a copy's teardown runs. It runs holding the change lock
// (so Keep can't unmark the copy while it is being deleted), which stops every other
// change on the machine meanwhile. Past it, the teardown's process group is killed and the
// copy is reported as not deleted: it stays marked, and the next cleanup run tries again
// (each step of the teardown can be run again).
const TeardownTimeout = 20 * time.Minute

// teardown is cleanup.Teardown as the person (their systemd running first, for their units
// and Docker), then the helper's own records of the copy (release) once it is gone.
func teardown(h *helper.Helper, unix, name string, others []string, recheck bool) (cleanup.TeardownResult, error) {
	var res cleanup.TeardownResult
	if h.DryRun {
		res = cleanup.TeardownResult{OK: true, Done: []string{"(dry run)"}, Problems: []string{}}
	} else {
		if err := linger(h, &users.User{Unix: unix, Role: "member", Status: "active"}); err != nil {
			slog.Warn(fmt.Sprintf("cleanup: %s's systemd: %s", unix, err))
		}
		hm, err := home(h, unix)
		if err != nil {
			return res, err
		}
		if others == nil {
			others = []string{}
		}
		raw, err := runAs(unix, "cleanup.u_teardown", []any{hm, name, others, recheck}, TeardownTimeout)
		if err == nil {
			err = json.Unmarshal(raw, &res)
		}
		if err != nil { // a refusal is the helper's answer; a run that couldn't complete, a problem
			if refused.Is(err) {
				return res, err
			}
			res = cleanup.TeardownResult{Done: []string{}, Problems: []string{err.Error()}}
		}
	}
	if res.OK {
		done, err := release(h, unix, name)
		if err != nil {
			return res, err
		}
		res.Done = append(res.Done, done...)
	}
	return res, nil
}

// release is the helper's own records of a deleted copy: its route and port slot
// (serve.json), its per-copy option values (options.json), its clone and checks jobs.
func release(h *helper.Helper, unix, name string) ([]string, error) {
	done := []string{}
	d, err := serveDB(h)
	if err != nil {
		return nil, err
	}
	ss, _ := d["sites"].(map[string]any)
	var gone []string
	for _, k := range sortedKeys(ss) {
		if s, _ := ss[k].(map[string]any); s != nil && s["unix"] == unix && s["copy"] == name {
			gone = append(gone, k)
		}
	}
	for _, k := range gone {
		delete(ss, k)
	}
	slots, _ := d["slots"].(map[string]any)
	hadSlot := false
	if mine, ok := slots[unix].(map[string]any); ok {
		if v, ok := mine[name]; ok {
			hadSlot = v != nil
			delete(mine, name)
		}
	}
	if v, ok := slots[unix]; ok && !pystr.Truthy(v) {
		delete(slots, unix)
	}
	if len(gone) > 0 || hadSlot {
		if err := saveServeDB(h, d); err != nil {
			return nil, err
		}
		if len(gone) > 0 {
			done = append(done, "route and port slot released")
			c, err := h.Config()
			if err != nil {
				return nil, err
			}
			if err := writeRoutes(h, c, d); err != nil {
				return nil, err
			}
		} else {
			done = append(done, "port slot released")
		}
	}
	o, err := loadOptions(h)
	if err != nil {
		return nil, err
	}
	oc, _ := o["copy"].(map[string]any)
	if mine, ok := oc[unix].(map[string]any); ok {
		if _, ok := mine[name]; ok {
			delete(mine, name)
			if len(mine) == 0 {
				delete(oc, unix)
			}
			if err := saveOptions(h, o); err != nil {
				return nil, err
			}
			done = append(done, "its option values deleted")
		}
	}
	if !h.DryRun {
		for _, unit := range []string{cloneUnit(unix, name), checksUnit(unix, name)} {
			systemctl(60*time.Second, "stop", unit)
		}
	}
	return done, nil
}

func item(kv ...any) *pyjson.Ordered { return pyjson.NewOrdered(kv...) }

// with is {**base, k: v, ...}.
func with(base *pyjson.Ordered, kv ...any) *pyjson.Ordered {
	o := pyjson.NewOrdered()
	for _, k := range base.Keys() {
		v, _ := base.Get(k)
		o.Set(k, v)
	}
	for i := 0; i+1 < len(kv); i += 2 {
		o.Set(kv[i].(string), kv[i+1])
	}
	return o
}

func otherNames(lst lists.PersonalList, name string) []string {
	out := []string{}
	for _, x := range lst.Copies {
		if x.Name != name {
			out = append(out, x.Name)
		}
	}
	return out
}

// collect is one marked copy past its grace period (the change lock held): checked again
// as its person, then deleted and taken off their list, or unmarked when work appeared.
func collect(h *helper.Helper, unix, name string, report *cleanup.Report, actor string) error {
	lst, err := h.List(unix)
	if err != nil {
		if refused.Is(err) {
			return nil
		}
		return err
	}
	p, err := lst.Copy(name)
	if err != nil {
		return nil
	}
	if p.RemovedAt == 0 { // Keep, meanwhile
		return nil
	}
	it := item("account", unix, "copy", name, "repo", p.Repo)
	if w := lst.WorkspaceOf(name); w != nil {
		report.Errors = append(report.Errors, with(it, "error", "it is in the group "+w.Label))
		return nil
	}
	working, err := workingAccounts(h)
	if err != nil {
		return err
	}
	if !contains(working, unix) {
		report.Errors = append(report.Errors, with(it, "error", unix+" isn't an active account here"))
		return nil
	}
	res, err := teardown(h, unix, name, otherNames(lst, name), true)
	if err != nil {
		return err
	}
	if res.Blocked != nil {
		lock, err := lists.Locked(h.ListsDir)
		if err != nil {
			return err
		}
		err = func() error {
			defer lock.Unlock()
			cur, err := h.List(unix)
			if err != nil {
				return err
			}
			for _, x := range cur.Copies {
				if x.Name == name && x.RemovedAt != 0 {
					l, err := cur.WithRemoved(name, 0)
					if err != nil {
						return err
					}
					_, err = lists.Save(l, h.ListsDir)
					return err
				}
			}
			return nil
		}()
		if err != nil {
			return err
		}
		why := BlockedText(*res.Blocked)
		report.Kept = append(report.Kept, with(it, "reason", why))
		audit.Log("cleanup-keep", fmt.Sprintf("account=%s copy=%s: unmarked, %s", unix, name, why), actor)
		return nil
	}
	if !res.OK {
		probs := res.Problems
		if len(probs) == 0 {
			probs = []string{"it couldn't be deleted"}
		}
		report.Errors = append(report.Errors, with(it, "error", strings.Join(probs, "; ")))
		return nil
	}
	if err := offList(h, unix, name); err != nil {
		return err
	}
	report.Removed = append(report.Removed, with(it, "done", res.Done))
	audit.Log("cleanup", fmt.Sprintf("account=%s copy=%s repo=%s: %s", unix, name, p.Repo, strings.Join(res.Done, "; ")), actor)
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

// workingAccounts is the accounts cleanup works in: everyone active on the user list, and
// the machine account, whose Linux account exists. (A revoked person's account is locked
// and nothing of theirs runs; cleanup leaves it as it is.)
func workingAccounts(h *helper.Helper) ([]string, error) {
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, u := range reg.Users {
		if u.Status == "active" {
			names = append(names, u.Unix)
		}
	}
	names = append(names, c.AdminAccount)
	out := []string{}
	for _, n := range names {
		if !contains(out, n) && (h.DryRun || accountExists(n)) {
			out = append(out, n)
		}
	}
	return out, nil
}

func offList(h *helper.Helper, unix, name string) error {
	lock, err := lists.Locked(h.ListsDir)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	lst, err := h.List(unix)
	if err != nil {
		return err
	}
	for _, x := range lst.Copies {
		if x.Name == name {
			l, err := lst.WithoutCopy(name)
			if err != nil {
				return err
			}
			_, err = lists.Save(l, h.ListsDir)
			return err
		}
	}
	return nil
}

// BlockedText is what blocks deleting a copy, counted (no file names or commit subjects).
func BlockedText(b cleanup.Blockers) string {
	var parts []string
	if !b.Git {
		parts = append(parts, "its folder isn't a git repository")
	}
	if b.Working != 0 {
		parts = append(parts, fmt.Sprintf("%d changed files", b.Working))
	}
	for _, c := range b.Branches {
		parts = append(parts, fmt.Sprintf("%d commits on %s not on GitHub", c.N, c.Name))
	}
	if b.Stash != 0 {
		parts = append(parts, fmt.Sprintf("%d stash entries", b.Stash))
	}
	files, commits := 0, 0
	for _, t := range b.Worktrees {
		files, commits = files+t.Working, commits+t.Commits
	}
	if files != 0 {
		parts = append(parts, fmt.Sprintf("%d changed files in its git worktrees", files))
	}
	if commits != 0 {
		parts = append(parts, fmt.Sprintf("%d commits in its git worktrees not on GitHub", commits))
	}
	if len(parts) == 0 {
		return "work appeared"
	}
	return "work appeared: " + strings.Join(parts, ", ")
}

// leftovers is copies whose ~/projects/<name> is gone but which still have a route, a port
// slot, a site or Remote Control unit, a state folder (and through it containers and
// volumes): cleaned with no grace period. A copy on its person's list stays there unless it
// is marked removed. Names of their groups are left alone.
func leftovers(h *helper.Helper, report *cleanup.Report, actor string) error {
	db, err := serveDB(h)
	if err != nil {
		return err
	}
	found := map[string]map[string][]string{}
	add := func(unix, n string, what ...string) {
		if found[unix] == nil {
			found[unix] = map[string][]string{}
		}
		found[unix][n] = append(found[unix][n], what...)
	}
	slots, _ := db["slots"].(map[string]any)
	for _, unix := range sortedKeys(slots) {
		if mine, ok := slots[unix].(map[string]any); ok {
			for _, n := range sortedKeys(mine) {
				add(unix, n, "port slot")
			}
		}
	}
	ss, _ := db["sites"].(map[string]any)
	for _, k := range sortedKeys(ss) {
		s, _ := ss[k].(map[string]any)
		add(pystr.Str(getOr(s, "unix", "")), pystr.Str(getOr(s, "copy", "")), "route")
	}
	working, err := workingAccounts(h)
	if err != nil {
		return err
	}
	for _, unix := range working {
		if h.DryRun {
			continue
		}
		hm, err := home(h, unix)
		if err != nil {
			return err
		}
		raw, err := runAs(unix, "cleanup.u_leftover_names", []any{hm}, 60*time.Second)
		var r struct {
			Names map[string][]string `json:"names"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		if err != nil {
			if refused.Is(err) {
				return err
			}
			report.Errors = append(report.Errors, item("account", unix, "copy", "", "error", "leftovers: "+err.Error()))
			continue
		}
		for _, n := range sortedKeys(r.Names) {
			add(unix, n, r.Names[n]...)
		}
	}
	for _, unix := range sortedKeys(found) {
		names := map[string][]string{}
		for n, w := range found[unix] {
			if config.NameRE.MatchString(n) {
				names[n] = w
			}
		}
		if len(names) == 0 || !users.UnixRE.MatchString(unix) {
			continue
		}
		if !h.DryRun && !accountExists(unix) { // no account: only the helper's records
			err := locked(func() error {
				for _, n := range sortedKeys(names) {
					done, err := release(h, unix, n)
					if err != nil {
						return err
					}
					if len(done) > 0 {
						report.Leftovers = append(report.Leftovers, item("account", unix, "copy", n, "had", names[n],
							"done", append(done, "there is no account "+unix)))
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
			continue
		}
		if !contains(working, unix) { // a revoked person's: left as it is
			continue
		}
		lst, err := h.List(unix)
		if err != nil {
			if r, ok := refused.As(err); ok {
				report.Errors = append(report.Errors, item("account", unix, "copy", "", "error", r.Msg))
				continue
			}
			return err
		}
		groups := map[string]bool{}
		for _, w := range lst.Groups {
			groups[w.Name] = true
		}
		var todo []string
		for _, n := range sortedKeys(names) {
			if !groups[n] {
				todo = append(todo, n)
			}
		}
		if len(todo) == 0 {
			continue
		}
		present := map[string]bool{}
		if h.DryRun {
			for _, n := range todo {
				present[n] = true
			}
		} else {
			hm, err := home(h, unix)
			if err != nil {
				return err
			}
			raw, err := runAs(unix, "cleanup.u_present", []any{hm, todo}, 60*time.Second)
			if err != nil {
				return err
			}
			var there []string
			if err := json.Unmarshal(raw, &there); err != nil {
				return err
			}
			for _, n := range there {
				present[n] = true
			}
		}
		for _, n := range todo {
			if present[n] {
				continue
			}
			if !h.DryRun && systemctl(10*time.Second, "is-active", "-q", cloneUnit(unix, n)) == 0 {
				continue
			}
			had := dedupeSorted(names[n])
			it := item("account", unix, "copy", n, "had", had)
			var res cleanup.TeardownResult
			skip := false
			err := locked(func() error {
				var err error
				res, err = teardown(h, unix, n, otherNames(lst, n), false)
				if err != nil {
					return err
				}
				if !res.OK {
					probs := res.Problems
					if len(probs) == 0 {
						probs = []string{"not cleaned"}
					}
					report.Errors = append(report.Errors, with(it, "error", strings.Join(probs, "; ")))
					skip = true
					return nil
				}
				cur, err := h.List(unix)
				if err != nil {
					return err
				}
				for _, x := range cur.Copies {
					if x.Name == n {
						if x.RemovedAt != 0 {
							if err := offList(h, unix, n); err != nil {
								return err
							}
							res.Done = append(res.Done, "taken off the list (it was removed)")
						}
						break
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
			if skip {
				continue
			}
			report.Leftovers = append(report.Leftovers, with(it, "done", res.Done))
			audit.Log("cleanup-leftover", fmt.Sprintf("account=%s copy=%s had=%s: %s", unix, n, strings.Join(had, ","),
				strings.Join(res.Done, "; ")), actor)
		}
	}
	return nil
}

func getOr(m map[string]any, k string, def any) any {
	if v, ok := m[k]; ok {
		return v
	}
	return def
}

func dedupeSorted(xs []string) []string {
	set := map[string]bool{}
	for _, x := range xs {
		set[x] = true
	}
	return sortedKeys(set)
}

// tombstones is each removed catalog entry no copy is left of (not in lists.ReposInUse,
// read from every list; a list that can't be read stops this step): its machine-level
// settings, then its catalog.d file. Doppler and GitHub tokens stay; the repository comes
// off their repositories.
func tombstones(h *helper.Helper, report *cleanup.Report, actor string) error {
	c, err := h.Config()
	if err != nil {
		return err
	}
	repos, err := lists.ReposInUse(c, h.ListsDir, true)
	if err != nil {
		if lists.IsError(err) {
			report.Errors = append(report.Errors, item("account", "", "copy", "", "error",
				"removed catalog entries not cleaned: "+err.Error()))
			return nil
		}
		return err
	}
	inUse := map[string]bool{}
	for _, r := range repos {
		inUse[strings.ToLower(r)] = true
	}
	for _, e := range c.Catalog {
		if !e.Removed() || e.ReadOnly() || inUse[strings.ToLower(e.Repo)] {
			continue
		}
		done, err := ForgetRepo(h, e.Repo)
		if err != nil {
			return err
		}
		if err := os.Remove(config.CatalogFile(e.Repo, h.CatalogDir())); err != nil && !os.IsNotExist(err) {
			return err
		}
		done = append(done, "its catalog entry deleted")
		report.Catalog = append(report.Catalog, item("repo", e.Repo, "done", done))
		audit.Log("catalog-forget", fmt.Sprintf("repo=%s: %s", e.Repo, strings.Join(done, "; ")), actor)
	}
	return nil
}

// ForgetRepo is for a repository nothing on the machine is for any more: its repository
// and branch option values, its shared secret values and everyone's own values for it, and
// the repository off every Doppler and GitHub token's repositories (the tokens stay).
func ForgetRepo(h *helper.Helper, repo string) ([]string, error) {
	low := strings.ToLower(repo)
	done := []string{}
	o, err := loadOptions(h)
	if err != nil {
		return nil, err
	}
	dropped := false
	for _, lvl := range []string{"repo", "branch"} {
		m, _ := o[lvl].(map[string]any)
		for k := range m {
			if strings.ToLower(k) == low {
				delete(m, k)
				dropped = true
			}
		}
	}
	if dropped {
		if err := saveOptions(h, o); err != nil {
			return nil, err
		}
		done = append(done, "repository and branch option values deleted")
	}
	off := func(entries helper.Dict) bool {
		changed := false
		for _, k := range sortedKeys(entries) {
			t, ok := entries[k].(map[string]any)
			if !ok {
				continue
			}
			rs, ok := t["repos"].([]any)
			if !ok {
				continue
			}
			keep := []any{}
			for _, r := range rs {
				if strings.ToLower(pystr.Str(r)) != low {
					keep = append(keep, r)
				}
			}
			if len(keep) != len(rs) {
				t["repos"] = keep
				changed = true
			}
		}
		return changed
	}
	if h.DryRun {
		return done, nil
	}
	ts, err := tokens(h)
	if err != nil {
		return nil, err
	}
	if off(ts) {
		if err := saveTokens(h, ts); err != nil {
			return nil, err
		}
		done = append(done, "taken off Doppler tokens' repositories")
	}
	gs, err := ghShared(h)
	if err != nil {
		return nil, err
	}
	if off(gs) {
		if err := ghSaveShared(h, gs); err != nil {
			return nil, err
		}
		done = append(done, "taken off shared GitHub tokens' repositories")
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	mine := 0
	for _, u := range reg.Users {
		if u.Status != "active" || !accountExists(u.Unix) {
			continue
		}
		err := func() error {
			meta, err := ghMeta(h, u)
			if err != nil {
				return err
			}
			if off(meta) {
				text, err := pyjson.Dumps(meta, pyjson.Options{Indent: 1, ASCII: true})
				if err != nil {
					return err
				}
				if err := ghWrite(h, u, "tokens.json", string(text), 0o600); err != nil {
					return err
				}
				mine++
			}
			return nil
		}()
		if err != nil {
			if refused.Is(err) {
				return nil, err
			}
			slog.Warn(fmt.Sprintf("cleanup: GitHub tokens of %s: %s", u.Unix, err))
		}
	}
	if mine > 0 {
		done = append(done, fmt.Sprintf("taken off %d people's own GitHub tokens' repositories", mine))
	}
	shared := secSharedFile(repo)
	if _, err := os.Stat(shared); err == nil {
		if err := os.Remove(shared); err != nil {
			return nil, err
		}
		done = append(done, "shared secret values deleted")
	}
	people := 0
	pd := secPeopleDir()
	if st, err := os.Stat(pd); err == nil && st.IsDir() {
		files, _ := filepath.Glob(filepath.Join(pd, "*.json"))
		sort.Strings(files)
		for _, f := range files {
			d := secRead(f)
			var keys []string
			for k := range d {
				if strings.ToLower(k) == low {
					keys = append(keys, k)
				}
			}
			if len(keys) > 0 {
				for _, k := range keys {
					delete(d, k)
				}
				if err := secWrite(h, f, d, false); err != nil {
					return nil, err
				}
				people++
			}
		}
	}
	if people > 0 {
		done = append(done, fmt.Sprintf("%d people's own secret values for it deleted", people))
	}
	return done, nil
}
