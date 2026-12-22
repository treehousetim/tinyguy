package dashboard

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/cleanup"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/sysmon"
)

// StateTTL is how long a person's /api/state is kept (a variable: tests set it).
var StateTTL = 4 * time.Second

// ConfigLoad reads the machine's config for the routes (a variable: tests replace it).
var ConfigLoad = config.Load

// HostInfo is the machine's load, memory, disk and uptime, for /api/state.
func HostInfo() *pyjson.Ordered {
	load := sysmon.LoadAvg()
	mem := sysmon.Meminfo()
	du := sysmon.DiskUsage("/")
	up := 0.0
	if f := strings.Fields(readText("/proc/uptime")); len(f) > 0 {
		up, _ = strconv.ParseFloat(f[0], 64)
	}
	host, _ := os.Hostname()
	return pyjson.NewOrdered(
		"hostname", host,
		"load", []float64{sysmon.RoundN(load[0], 2), sysmon.RoundN(load[1], 2), sysmon.RoundN(load[2], 2)},
		"cpus", runtime.NumCPU(),
		"mem_total", mem["MemTotal"],
		"mem_available", mem["MemAvailable"],
		"disk_total", du.Total,
		"disk_free", du.Free,
		"uptime", int64(up),
	)
}

func readText(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

// ListError is a person's list that couldn't be read; the message is for the page.
type ListError struct{ Msg string }

func (e *ListError) Error() string { return e.Msg }

// ListFromHelper is login's list, from the account helper (`my_list`).
func ListFromHelper(login string) (lists.PersonalList, error) {
	resp, err := HelperRequest(map[string]any{"op": "my_list", "login": login}, "", 30*time.Second)
	if errors.Is(err, helperclient.ErrNoHelper) {
		return lists.PersonalList{}, &ListError{"user management isn't running here (tinyguy-provision)"}
	}
	if err != nil {
		return lists.PersonalList{}, &ListError{"the account helper didn't answer: " + err.Error()}
	}
	if !resp.OK(false) {
		msg := "the account helper didn't give your list"
		if e := resp["error"]; pystr.Truthy(e) {
			msg = pystr.Str(e)
		}
		return lists.PersonalList{}, &ListError{msg}
	}
	return lists.FromDict(resp, ""), nil
}

type stateHit struct {
	at    time.Time
	value *pyjson.Ordered
}

// State is /api/state for each person: built from their list (LoadList: the account
// helper's `my_list`) and their CPU and memory use (Usage), and kept for StateTTL per
// person. It is the foundation's StateCache.
type State struct {
	LoadList func(login string) (lists.PersonalList, error)
	Usage    *Usage // "usage": the person's own slice

	mu    sync.Mutex
	cache map[[2]string]stateHit
}

// NewState is an empty cache; load nil is ListFromHelper.
func NewState(load func(login string) (lists.PersonalList, error)) *State {
	if load == nil {
		load = ListFromHelper
	}
	return &State{LoadList: load, Usage: NewUsage(), cache: map[[2]string]stateHit{}}
}

// Get is the person's /api/state (unix: their account, login: their Tailscale login).
func (s *State) Get(unix, login string) any {
	key := [2]string{unix, strings.ToLower(login)}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if hit, ok := s.cache[key]; ok && now.Sub(hit.at) <= StateTTL {
		return hit.value
	}
	for k, hit := range s.cache {
		if now.Sub(hit.at) > StateTTL {
			delete(s.cache, k)
		}
	}
	value := s.build(unix, login)
	s.cache[key] = stateHit{time.Now(), value}
	return value
}

// Forget is login's list changed (an add, a remove, a group): their next /api/state is
// built again.
func (s *State) Forget(login string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.cache {
		if k[1] == strings.ToLower(login) {
			delete(s.cache, k)
		}
	}
}

func stateError(msg string) *pyjson.Ordered {
	return pyjson.NewOrdered("error", msg, "projects", []any{}, "sessions", []any{}, "host", HostInfo())
}

func (s *State) build(unix, login string) *pyjson.Ordered {
	c, err := ConfigLoad()
	if err != nil {
		return stateError("config: " + err.Error())
	}
	l, err := s.LoadList(login)
	if err != nil {
		var le *ListError
		if errors.As(err, &le) {
			return stateError(le.Msg)
		}
		return stateError(err.Error())
	}
	out := BuildState(c, l)
	if s.Usage != nil {
		if u := s.Usage.Person(c, unix); u != nil {
			out.Set("usage", u)
		}
	}
	return out
}

// BuildState is a person's copies (l: their list), and the agent terminals they're worked
// in: one per copy, or one per group covering several copies. The dashboard draws them
// with the person's own clones (the account helper's `copies`).
func BuildState(c *config.Config, l lists.PersonalList) *pyjson.Ordered {
	projects := map[string]*pyjson.Ordered{}
	var order []*pyjson.Ordered
	sweep := cleanup.ReadSettings("")
	for _, p := range l.Copies {
		session := p.Name
		if w := l.WorkspaceOf(p.Name); w != nil {
			session = w.Name
		}
		d := pyjson.NewOrdered("name", p.Name, "label", p.Label, "repo", p.Repo, "github", p.GitHub(),
			"branch", p.Branch, "origin", p.Origin, "session", session)
		if p.Note != "" {
			d.Set("note", p.Note)
		}
		if p.RemovedAt != 0 { // Remove my copy: deleted by cleanup on delete_on (when cleanup is on)
			due := cleanup.DeleteOn(p.RemovedAt, sweep)
			var on int64
			day := ""
			if sweep.On {
				on, day = due, cleanup.Day(due)
			}
			d.Set("removed_at", p.RemovedAt).Set("delete_on", on).Set("delete_day", day)
		}
		// A dict: a second copy of the same name takes the first one's place.
		if old, dup := projects[p.Name]; dup {
			for i := range order {
				if order[i] == old {
					order[i] = d
				}
			}
		} else {
			order = append(order, d)
		}
		projects[p.Name] = d
	}
	cards := []*pyjson.Ordered{}
	for _, s := range l.Sessions() {
		var members []config.Project
		name, label, catalog, ws := "", "", "", s.Workspace != nil
		if ws {
			members, name, label, catalog = s.Workspace.Members, s.Workspace.Name, s.Workspace.Label, s.Workspace.Catalog
		} else {
			members, name, label = []config.Project{*s.Project}, s.Project.Name, s.Project.Label
		}
		ms := []*pyjson.Ordered{}
		for _, m := range members {
			if d, ok := projects[m.Name]; ok {
				ms = append(ms, d)
			}
		}
		cards = append(cards, pyjson.NewOrdered("name", name, "label", label, "workspace", ws, "catalog", catalog, "members", ms))
	}
	if order == nil {
		order = []*pyjson.Ordered{}
	}
	cfgName := ""
	if p, err := config.Path("", ""); err == nil {
		cfgName = filepath.Base(p)
	}
	return pyjson.NewOrdered("generated", time.Now().Unix(), "domain", c.Domain, "config", cfgName,
		"projects", order, "sessions", cards, "host", HostInfo())
}
