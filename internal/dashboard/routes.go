package dashboard

import (
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/agentjob"
	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dnsjob"
	"github.com/treehousetim/tinyguy/internal/pluginjob"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/printers"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/reboot"
	"github.com/treehousetim/tinyguy/internal/sysmon"
	"github.com/treehousetim/tinyguy/internal/upgrade"
	"github.com/treehousetim/tinyguy/internal/version"
	"golang.org/x/sys/unix"
)

// StateGetter is /api/state's source (State; tests: a fake).
type StateGetter interface {
	Get(unix, login string) any
}

// Snapshotter is /api/system's source (sysmon's Sampler).
type Snapshotter interface {
	Snapshot() any
}

// Routes is the dashboard's own routes and what they answer from.
type Routes struct {
	S       *Server
	Hub     *LiveHub    // nil: no live help
	State   StateGetter // /api/state
	Sampler Snapshotter // nil: /api/system answers "sampler not running"

	versionOnce sync.Once
	version     version.Info

	updatesMu       sync.Mutex
	updatesFinished string // the last finished package-update run seen (its "finished")

	disk diskScans // /api/system/disk's answers and running scans
}

// Test seams: what the routes read, as variables tests replace.
var (
	// UpgradeReadState is upgrade.json.
	UpgradeReadState = upgrade.ReadState
	// KernelRelease is os.uname().release.
	KernelRelease = func() string {
		var u unix.Utsname
		if unix.Uname(&u) != nil {
			return ""
		}
		return cstring(u.Release[:])
	}
	// Now is the time now.
	Now = time.Now
)

func cstring(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

// Install adds the dashboard's routes to s: the state, the admin pages and their API, live
// help, plugins' panels and files, docs, printers. hub, state and sampler may be nil.
func Install(s *Server, hub *LiveHub, state StateGetter, sampler Snapshotter) *Routes {
	r := &Routes{S: s, Hub: hub, State: state, Sampler: sampler}
	if hub != nil {
		s.Hub = hub
	}
	if sc, ok := state.(StateCache); ok {
		s.State = sc
	}
	r.getRoutes()
	r.postRoutes()
	r.localPosts()
	r.scanRoutes()
	r.detailRoutes()
	s.POST("/api/admin/seed/upload", r.seedUpload)
	return r
}

// ------------------------------------------------ small helpers

// orderedOK is {"ok": true, k: v, ...}.
func orderedOK(kv ...any) *pyjson.Ordered {
	return pyjson.NewOrdered(append([]any{"ok", true}, kv...)...)
}

// okWith is {"ok": true, **d}.
func okWith(d any) *pyjson.Ordered {
	out := pyjson.NewOrdered("ok", true)
	switch x := d.(type) {
	case *pyjson.Ordered:
		for _, k := range x.Keys() {
			v, _ := x.Get(k)
			out.Set(k, v)
		}
	case map[string]any:
		for _, k := range plugins.SortedKeys(x) {
			out.Set(k, x[k])
		}
	}
	return out
}

// with is m and the pairs kv (a payload: {**self._actor(), "op": ...}).
func with(m map[string]any, kv ...any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

// query is parse_qs of the request's query: blank values left out.
func query(c *Ctx) url.Values {
	q, _ := url.ParseQuery(c.R.URL.RawQuery)
	out := url.Values{}
	for k, vs := range q {
		for _, v := range vs {
			if v != "" {
				out[k] = append(out[k], v)
			}
		}
	}
	return out
}

// q1 is (parse_qs(query).get(k) or [""])[0].
func q1(c *Ctx, k string) string {
	if vs := query(c)[k]; len(vs) > 0 {
		return vs[0]
	}
	return ""
}

// pyInt is Python's int() of query text.
func pyInt(s string) (int64, error) {
	return strconv.ParseInt(strings.ReplaceAll(pystr.Strip(s), "_", ""), 10, 64)
}

func (c *Ctx) role() string   { return c.Header("X-Tinyguy-Role") }
func (c *Ctx) admin() bool    { return c.role() == "admin" }
func (c *Ctx) person() string { return c.Header("X-Tinyguy-User") }

func adminsOnly(c *Ctx) bool {
	if !c.admin() {
		c.JSON(map[string]any{"ok": false, "error": "admins only"}, 403)
		return false
	}
	return true
}

// helperGet is a GET route answered by the helper with the payload make builds.
func (r *Routes) helperGet(path string, make func(c *Ctx) map[string]any) {
	r.S.GET(path, func(c *Ctx) { c.Helper(make(c)) })
}

func (r *Routes) mine(path, op string) {
	r.helperGet(path, func(c *Ctx) map[string]any { return map[string]any{"op": op, "login": c.Login()} })
}

func (r *Routes) adminOp(path, op string) {
	r.helperGet(path, func(c *Ctx) map[string]any { return with(c.Actor(), "op", op) })
}

// RemoveReads are Remove my copy's dialog's reads: what the copy holds, read as its person.
var RemoveReads = map[string]string{"/api/projects/remove-check": "copy_check", "/api/projects/remove-files": "copy_files",
	"/api/projects/remove-diff": "copy_diff"}

// ------------------------------------------------ GET

func (r *Routes) getRoutes() {
	s := r.S
	s.GET("/api/state", func(c *Ctx) {
		if r.State == nil {
			c.JSON(map[string]any{"error": "no state here", "projects": []any{}, "sessions": []any{}}, 503)
			return
		}
		c.JSON(r.State.Get(c.person(), c.Login()), 200)
	})
	s.GET("/api/reboot", func(c *Ctx) { // everyone: a coming restart, for the notice on every page
		rc := config.DefaultReboot()
		if conf, err := ConfigLoad(); err == nil {
			rc = conf.Reboot
		}
		c.JSON(okWith(reboot.Notice(reboot.DefaultWhere(), rc, KernelRelease(), float64(Now().UnixNano())/1e9)), 200)
	})
	s.GET("/api/admin/reboot", func(c *Ctx) { // the Machine tab and Reboot now's dialog (the helper's reboot_get)
		if !adminsOnly(c) {
			return
		}
		resp, err := HelperRequest(with(c.Actor(), "op", "reboot_get"), s.HelperSocket, 60*time.Second)
		if err != nil {
			c.JSON(map[string]any{"ok": false, "error": "the account helper didn't answer: " + err.Error()}, 502)
			return
		}
		if resp.OK(false) {
			recent := []Seen{}
			if r.Hub != nil {
				recent = r.Hub.Recent(300)
			}
			resp["dashboard"] = recent
		}
		code := 200
		if !resp.OK(true) {
			code = 400
		}
		c.JSON(resp, code)
	})
	s.GET("/api/admin/updates/status", r.updatesStatus)
	s.GET("/api/system", func(c *Ctx) {
		if r.Sampler == nil {
			c.JSON(map[string]any{"error": "sampler not running"}, 503)
			return
		}
		c.JSON(r.Sampler.Snapshot(), 200)
	})
	s.GET("/api/system/stream", r.systemStream)
	s.GET("/api/projects/checks/stream", r.checksStream)
	r.mine("/api/welcome/status", "status")
	s.GET("/api/admin/seed", func(c *Ctx) { // Settings → Machine → Seed files (the helper's seed_list)
		if adminsOnly(c) {
			c.Helper(with(c.Actor(), "op", "seed_list"))
		}
	})
	r.adminOp("/api/admin/users", "list")
	r.adminOp("/api/admin/dns", "dns_get")
	r.adminOp("/api/admin/system", "system_get")
	r.adminOp("/api/admin/setup", "setup_get")
	r.adminOp("/api/admin/usb", "usb_list")
	r.adminOp("/api/admin/mail", "mail_status")
	s.GET("/api/admin/dns/job", func(c *Ctx) { // the DNS change being applied (read here: the helper restarts meanwhile)
		if adminsOnly(c) {
			c.JSON(okWith(dnsjob.ReadState("")), 200)
		}
	})
	r.adminOp("/api/admin/agents", "agents_get")
	s.GET("/api/admin/agents/job", func(c *Ctx) { // the agents being installed (read here, as the DNS job)
		if adminsOnly(c) {
			c.JSON(okWith(map[string]any(agentjob.ReadState(""))), 200)
		}
	})
	s.GET("/api/agents", func(c *Ctx) { // the turned-on agents (the agent tabs, the profile menu)
		conf, err := ConfigLoad()
		if err != nil {
			c.JSON(map[string]any{"ok": false, "error": err.Error()}, 500)
			return
		}
		type agent struct {
			ID            string `json:"id"`
			Label         string `json:"label"`
			RemoteControl bool   `json:"remote_control"`
			Untested      bool   `json:"untested"`
		}
		out := []agent{}
		for _, a := range agents.TurnedOn(conf) {
			out = append(out, agent{a.ID, a.Label, a.RemoteControl, a.Untested})
		}
		c.JSON(orderedOK("agents", out), 200)
	})
	s.GET("/api/plugins/panels", func(c *Ctx) { c.JSON(panels(c), 200) }) // agent tabs, cards, System
	r.adminOp("/api/admin/plugins", "plugins_list")
	s.GET("/api/admin/plugins/job", func(c *Ctx) { // the plugins job (read here, as the agents job)
		if adminsOnly(c) {
			c.JSON(okWith(pluginjob.ReadJob("")), 200)
		}
	})
	s.GETPrefix("/plugins/", func(c *Ctx) {
		switch {
		case viewPathRE.MatchString(c.Path): // one panel, the whole window (plugin-view.js)
			c.ServeStatic("/plugin-view.html")
		case filesMatch(c.Path) != nil:
			copyFile(c)
		default:
			pluginFile(c)
		}
	})
	r.mine("/api/agents/status", "agents_status")
	r.helperGet("/api/agents/signin-link", func(c *Ctx) map[string]any {
		return map[string]any{"op": "agents_signin_link", "login": c.Login(), "agent": q1(c, "agent")}
	})
	r.helperGet("/api/agents/session", func(c *Ctx) map[string]any {
		return map[string]any{"op": "agents_session", "login": c.Login(), "name": q1(c, "name")}
	})
	r.mine("/api/projects/repos", "repos")
	r.mine("/api/catalog", "catalog")                                    // the catalog, for Add project (anyone signed in)
	r.adminOp("/api/admin/catalog", "catalog_admin")                     // Settings → Catalog: every entry, removed ones too
	r.helperGet("/api/admin/catalog/give", func(c *Ctx) map[string]any { // Give…'s dialog: the people, and what of it each has
		return with(c.Actor(), "op", "give_people", "repo", q1(c, "repo"), "group", q1(c, "group"))
	})
	r.mine("/api/projects/copies", "copies")
	s.GET("/api/watch/poll", r.watchPoll)
	s.GET("/api/admin/watch/page", r.watchPage)
	r.helperGet("/api/admin/watch/sessions", func(c *Ctx) map[string]any {
		return with(c.Actor(), "op", "watch_sessions", "unix", q1(c, "unix"))
	})
	for path, op := range map[string]string{"/api/github/list": "github_list", "/api/doppler/list": "doppler_list",
		// the secrets repositories declare, and which have a value (never values)
		"/api/secrets/list": "secrets_list"} {
		op := op
		r.helperGet(path, func(c *Ctx) map[string]any {
			return map[string]any{"op": op, "login": c.Login(), "role": c.role()}
		})
	}
	s.GET("/api/upgrade/progress", func(c *Ctx) { // everyone: an upgrade running, and its estimate (nav.js covers the page)
		p := upgrade.Progress(UpgradeReadState())
		c.JSON(orderedOK("running", p.Running, "started", p.Started, "finished", p.Finished, "failed", p.Failed,
			"target", p.Target, "estimate", p.Estimate), 200)
	})
	s.GET("/api/upgrade/notes", r.upgradeNotes)
	s.GET("/api/upgrade", r.upgrade)
	s.GET("/api/printers", func(c *Ctx) { // queues and jobs (anyone signed in)
		qs, err := printers.Queues()
		if err != nil {
			c.JSON(map[string]any{"ok": false, "error": err.Error()}, 500)
			return
		}
		jobs, err := printers.Jobs(8)
		if err != nil {
			c.JSON(map[string]any{"ok": false, "error": err.Error()}, 500)
			return
		}
		airprint, err := printers.AirPrintOn()
		if err != nil {
			c.JSON(map[string]any{"ok": false, "error": err.Error()}, 500)
			return
		}
		names, err := printers.AirPrintNames(qs)
		if err != nil {
			c.JSON(map[string]any{"ok": false, "error": err.Error()}, 500)
			return
		}
		c.JSON(orderedOK("queues", qs, "jobs", jobs, "airprint", airprint, "airprint_names", names, "manage", c.admin(), "me", c.person()), 200)
	})
	s.GET("/api/printers/discover", func(c *Ctx) {
		found, err := printers.Discover(5)
		if err != nil {
			c.JSON(map[string]any{"ok": false, "error": err.Error()}, 500)
			return
		}
		c.JSON(orderedOK("printers", found), 200)
	})
	s.GET("/api/scanners", func(c *Ctx) {
		sc, err := printers.Scanners(false)
		if err != nil {
			c.JSON(map[string]any{"ok": false, "error": err.Error()}, 500)
			return
		}
		c.JSON(orderedOK("scanners", sc), 200)
	})
	for path, op := range map[string]string{"/api/projects/options": "options_get", "/api/projects/checks": "checks",
		"/api/projects/errors": "errors"} {
		op := op
		r.helperGet(path, func(c *Ctx) map[string]any {
			return map[string]any{"op": op, "login": c.Login(), "name": q1(c, "name")}
		})
	}
	for path, op := range RemoveReads { // Remove my copy's dialog: what the copy holds, read as its person
		op := op
		s.GET(path, func(c *Ctx) {
			if c.Header("X-Tinyguy-Actor") != "" { // an admin viewing as them: only the person sees it
				c.JSON(map[string]any{"ok": false, "error": "Only the copy's own person sees what it holds."}, 403)
				return
			}
			c.Helper(map[string]any{"op": op, "login": c.Login(), "name": q1(c, "name"), "kind": q1(c, "kind"),
				"ref": q1(c, "ref"), "path": q1(c, "path")})
		})
	}
	r.adminOp("/api/admin/cleanup", "cleanup_get") // Settings → Machine → Cleanup
	s.GET("/api/tokens", func(c *Ctx) {            // Settings → Personal → API tokens
		if c.Header("X-Tinyguy-Actor") != "" {
			c.JSON(map[string]any{"ok": false, "error": "Only the person themselves sees their API tokens."}, 403)
			return
		}
		c.Helper(map[string]any{"op": "api_tokens", "login": c.Login()})
	})
	r.mine("/api/ssh/keys", "ssh_keys")    // Settings → Personal → SSH keys
	r.adminOp("/api/admin/ssh", "ssh_get") // Settings → Machine → SSH for people
	for path, op := range map[string]string{"/api/projects/recipe": "recipe", "/api/projects/branches": "branches"} {
		op := op
		r.helperGet(path, func(c *Ctx) map[string]any {
			return map[string]any{"op": op, "login": c.Login(), "repo": q1(c, "repo")}
		})
	}
	static := func(file string) Handler { return func(c *Ctx) { c.ServeStatic(file) } }
	s.GET("/welcome", static("/welcome.html"))
	s.GET("/welcome/", static("/welcome.html"))
	s.GET("/docs", docsIndex)
	s.GET("/docs/", docsIndex)
	s.GETPrefix("/docs/", docPage)
	for _, p := range []string{"/admin", "/admin/", "/admin/users"} {
		s.GET(p, static("/admin.html"))
	}
	for _, p := range []string{"/admin/system", "/admin/system/"} {
		// Its tabs are Settings' tabs. The browser keeps the address's #tab across the
		// redirect; without one, Settings opens on Machine (?tab=), as this page did.
		s.GET(p, func(c *Ctx) {
			c.Send(302, []byte{}, "text/plain; charset=utf-8", map[string]string{"Location": "/settings?tab=machine"})
		})
	}
	s.GET("/settings", settingsPage)
	s.GET("/settings/", settingsPage)
	s.GET("/printers", static("/printers.html"))
	s.GET("/printers/", static("/printers.html"))
	s.GET("/changes", static("/changes.html"))
	s.GET("/changes/", static("/changes.html"))
	s.GET("/api/version", func(c *Ctx) {
		// This checkout's version, worked out once: an upgrade restarts the dashboard, so it
		// stays right.
		r.versionOnce.Do(func() { r.version = version.Current() })
		c.JSON(r.version, 200)
	})
	s.GET("/api/whoami", func(c *Ctx) {
		// Set by Caddy from /auth's answer (copy_headers), never from the browser.
		login := c.Header("X-Tailnet-User")
		c.JSON(pyjson.NewOrdered(
			"login", login,
			"name", r.displayName(c, login),
			"device", c.Header("X-Tailnet-Device"),
			"user", c.person(),
			"role", c.role(),
			"admin_account", s.Access.AdminAccount(),
			// Set while an admin acts as this person (View as): the admin's own login.
			"actor", c.Header("X-Tinyguy-Actor"),
		), 200)
	})
}

// displayName is the person's name for the profile menu: Tailscale's display name for the
// device that is asking (when that device belongs to login; not while an admin acts as
// someone), or the name on the user list.
func (r *Routes) displayName(c *Ctx, login string) string {
	if login == "" {
		return ""
	}
	if who := r.S.Identity.Lookup(c.ClientIP()); who != nil && strings.EqualFold(who.Login, login) && who.Name != "" {
		return who.Name
	}
	_, reg := r.S.Access.Settings()
	if reg == nil {
		return ""
	}
	if u := reg.ByLogin(login); u != nil {
		return u.Name
	}
	return ""
}

func (r *Routes) watchPoll(c *Ctx) {
	if r.Hub == nil {
		c.JSON(map[string]any{"ok": false, "error": "live help isn't running here"}, 503)
		return
	}
	since, err := pyInt(q1Or(c, "since", "0"))
	if err != nil {
		since = 0
	}
	unix := c.person()
	if since <= 0 { // first call: where things stand now, at once
		c.JSON(orderedOK("seq", r.Hub.Seq(), "events", []any{r.Hub.Presence(unix)}), 200)
		return
	}
	seq, events := r.Hub.Poll(unix, since, 25)
	c.JSON(orderedOK("seq", seq, "events", events), 200)
}

func q1Or(c *Ctx, k, def string) string {
	if vs := query(c)[k]; len(vs) > 0 {
		return vs[0]
	}
	return def
}

func (r *Routes) watchPage(c *Ctx) { // Watch → Their screen: the latest snapshot
	var x Watch
	ok := false
	if r.Hub != nil {
		x, ok = r.Hub.GetWatch(q1(c, "id"), c.Header("X-Tailnet-User"))
	}
	if !ok || x.Session != PageSession {
		c.JSON(map[string]any{"ok": false, "error": "that watch has ended"}, 410)
		return
	}
	since, err1 := pyInt(q1Or(c, "since", "0"))
	hs, err2 := pyInt(q1Or(c, "html", "0"))
	if err1 != nil || err2 != nil {
		since, hs = 0, 0
	}
	c.JSON(okWith(r.Hub.PageRead(x.Unix, since, hs, 8)), 200)
}

// ForgetFacts drops the machine monitor's kept host facts (tests replace it).
var ForgetFacts = sysmon.ForgetFacts

// updatesStatus is admins: the package updates run in progress or the last one, from the
// helper's updates_status. When a run has finished since the last answer, the machine
// monitor's facts are read again, so its count of updates is the one after the run.
func (r *Routes) updatesStatus(c *Ctx) {
	if !adminsOnly(c) {
		return
	}
	resp, err := HelperRequest(with(c.Actor(), "op", "updates_status"), r.S.HelperSocket, 60*time.Second)
	if err != nil {
		c.JSON(map[string]any{"ok": false, "error": "the account helper didn't answer: " + err.Error()}, 502)
		return
	}
	if resp.OK(false) && !pystr.Truthy(resp["running"]) && pystr.Truthy(resp["finished"]) {
		fin := pystr.Str(resp["finished"])
		r.updatesMu.Lock()
		if r.updatesFinished != fin {
			r.updatesFinished = fin
			ForgetFacts()
		}
		r.updatesMu.Unlock()
	}
	code := 200
	if !resp.OK(true) {
		code = 400
	}
	c.JSON(resp, code)
}

// releasesIn is one of upgrade.json's lists of releases ("available", "installed"), its
// objects only.
func releasesIn(st *pyjson.Ordered, key string) []any {
	v, _ := st.Get(key)
	list, _ := v.([]any)
	out := []any{}
	for _, x := range list {
		if isDict(x) {
			out = append(out, x)
		}
	}
	return out
}

func getOr(d any, k string, def any) any {
	if v, ok := dictGet(d, k); ok {
		return v
	}
	return def
}

// upgradeNotes is admins: the notes of releases start..start+count of /api/upgrade's
// "available", or with list=installed, of its "installed".
func (r *Routes) upgradeNotes(c *Ctx) {
	if !c.admin() {
		c.JSON(orderedOK("releases", []any{}), 200)
		return
	}
	start, err1 := pyInt(q1Or(c, "start", "0"))
	count, err2 := pyInt(q1Or(c, "count", "5"))
	if err1 != nil || err2 != nil {
		c.JSON(map[string]any{"ok": false, "error": "start and count are numbers"}, 400)
		return
	}
	start, count = max(0, start), min(50, max(1, count))
	key := "available"
	if q1Or(c, "list", "") == "installed" {
		key = "installed"
	}
	avail := releasesIn(UpgradeReadState(), key)
	out := []*pyjson.Ordered{}
	for i := start; i < start+count && i < int64(len(avail)); i++ {
		out = append(out, pyjson.NewOrdered("tag", getOr(avail[i], "tag", ""), "notes", getOr(avail[i], "notes", "")))
	}
	c.JSON(orderedOK("total", len(avail), "releases", out), 200)
}

// withoutNotes is releases without their notes.
func withoutNotes(list []any) []any {
	stripped := []any{}
	for _, x := range list {
		o := pyjson.NewOrdered()
		switch d := x.(type) {
		case *pyjson.Ordered:
			for _, k := range d.Keys() {
				if k != "notes" {
					v, _ := d.Get(k)
					o.Set(k, v)
				}
			}
		case map[string]any:
			for _, k := range plugins.SortedKeys(d) {
				if k != "notes" {
					o.Set(k, d[k])
				}
			}
		}
		stripped = append(stripped, o)
	}
	return stripped
}

// upgrade is releases and the last upgrade (admins see it all), and the coding agents and
// plugins with a newer version (the daily check's files).
func (r *Routes) upgrade(c *Ctx) {
	if !c.admin() {
		c.JSON(map[string]any{"ok": true}, 200)
		return
	}
	index := plugins.ReadJSON(plugins.Index)
	st := okWith(UpgradeReadState())
	// without each release's notes: the page asks /api/upgrade/notes when they're opened
	st.Set("available", withoutNotes(releasesIn(st, "available")))
	st.Set("installed", withoutNotes(releasesIn(st, "installed")))
	set := upgrade.ReadSettings("")
	st.Set("channel", set.Channel).Set("auto", set.Auto)
	st.Set("agent_updates", agentUpdates(agents.ReadVersions("")))
	updates := []string{}
	ups, _ := index["updates"].([]any)
	for _, u := range ups {
		if d, ok := u.(map[string]any); ok {
			updates = append(updates, pystr.Str(getOr(d, "name", "")))
		}
	}
	st.Set("plugin_updates", updates)
	st.Set("plugin_requested", RequestedPlugins(index, plugins.ReadStateOrEmpty("")))
	c.JSON(st, 200)
}

// agentUpdates is the labels of the turned-on agents (besides Claude Code) with a newer
// published version, from the version check's file.
func agentUpdates(st map[string]any) []string {
	out := []string{}
	all, _ := st["agents"].(map[string]any)
	for _, id := range agents.Optional {
		if d, ok := all[id].(map[string]any); ok && pystr.Truthy(d["update"]) {
			out = append(out, agents.Agents[id].Label)
		}
	}
	return out
}
