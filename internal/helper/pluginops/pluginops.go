// Package pluginops is the account helper's plugins operations (provision.py's
// save_plugins_config ... _call_session): the plugins_* operations (admins; the work runs
// in internal/pluginjob, in tinyguy-plugins-job), plugin_call and plugin_file.
//
//	plugins_list  {actor, role}                  -> plugin sources, the plugins and versions they offer, what is
//	              installed and on, settings, requests, updates, the job
//	plugins_check {actor, role}                  -> fetch every source again (background job)
//	plugins_install {actor, role, source, id, version, commit} -> install that version, refused unless its
//	              tag still points to commit (the one the admin saw) (job)
//	plugins_update {actor, role, id, version, commit} -> install its newest compatible version, when that is
//	              still version at commit (job)
//	plugins_remove {actor, role, id}             -> turn it off, delete it (background job)
//	plugins_on    {actor, role, id, on}          -> apply or undo its extension points for everyone (job)
//	plugins_settings {actor, role, id, values}   -> its settings; everyone's files written again when it is on
//	plugins_sources {actor, role, sources}       -> [plugins] sources in the config, then a check
//	plugin_call   {login, id, name?, request}    -> a turned-on plugin's handler, run as that person
//	plugin_file   {login, id, version, copy, path} -> the files route: the handler's "file" action, run as that
//	              person, for a file of their own copy
//
// Owner: the "plugins" unit (PORT.md).

package pluginops

import (
	"context"
	"encoding/base64"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dnsjob"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/agentops"
	"github.com/treehousetim/tinyguy/internal/pluginapply"
	"github.com/treehousetim/tinyguy/internal/pluginjob"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/pluginstore"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/upgrade"
	"github.com/treehousetim/tinyguy/internal/users"
)

func init() {
	helper.Register("plugins_list", helper.ReadOnly, opPluginsList)
	helper.Register("plugins_check", helper.Changes, opPluginsCheck)
	helper.Register("plugins_install", helper.Changes, opPluginsInstall)
	helper.Register("plugins_update", helper.Changes, opPluginsUpdate)
	helper.Register("plugins_remove", helper.Changes, opPluginsRemove)
	helper.Register("plugins_on", helper.Changes, opPluginsOn)
	helper.Register("plugins_settings", helper.Changes, opPluginsSettings)
	helper.Register("plugins_sources", helper.Changes, opPluginsSources)
	// Read only: runs a plugin's handler as the person, for up to 20 s; it changes nothing
	// of the helper's own (at most CallSlots at once).
	helper.Register("plugin_call", helper.ReadOnly, opPluginCall)
	helper.Register("plugin_file", helper.ReadOnly, opPluginFile)
}

// SavePluginsConfig is the helper's save_plugins_config (internal/pluginjob, where the
// job calls it too).
var SavePluginsConfig = pluginjob.SavePluginsConfig

// notBusy is _plugins_not_busy: refused while an upgrade, a DNS change, the agents' job
// or a plugins job runs (a variable: tests replace it).
var notBusy = agentops.AgentsNotBusy

// busy is plugins_list's "busy": an upgrade or a DNS change is running (variables: tests).
var (
	upgradeRunning = upgrade.Running
	dnsRunning     = func(h *helper.Helper) bool { return dnsjob.Running(h.DNSState, nil) }
)

// systemdRun starts the job's unit (a variable: tests).
var systemdRun = func(args []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemd-run", args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stderr.String(), err
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// startPluginJob is _start_plugin_job: the plugins job (internal/pluginjob) as its own
// transient unit; in tests (JobsInline), here. Every argument was checked against a strict
// pattern first.
func startPluginJob(h *helper.Helper, actor, kind, pid, source, version, commit string) error {
	audit.Log("plugins", kind+" start id="+orDash(pid)+" version="+orDash(version)+" commit="+orDash(pystr.Head(commit, 12))+
		" source="+orDash(source), actor)
	w := pluginjob.WhereOf(h)
	if h.JobsInline {
		pluginjob.Run(h, w, kind, pid, source, version, actor, commit)
		return nil
	}
	if h.DryRun {
		return nil
	}
	pluginjob.WriteJob(map[string]any{"running": true, "kind": kind, "id": pid, "started": time.Now().Unix(), "finished": 0,
		"error": "", "output": ""}, w.Job)
	args := append([]string{"--quiet", "--collect", "--unit=" + pluginjob.Unit, "--property=TimeoutStartSec=3600"},
		pluginjob.Command(kind, pid, source, version, commit, actor)...)
	stderr, err := systemdRun(args)
	if err != nil {
		lines := pystr.SplitLines(pystr.Strip(stderr), false)
		why := "?"
		if len(lines) > 0 {
			why = lines[len(lines)-1]
		}
		why = pystr.Head(why, 200)
		pluginjob.WriteJob(map[string]any{"running": false, "kind": kind, "id": pid, "finished": time.Now().Unix(),
			"error": "couldn't start: " + why, "output": ""}, w.Job)
		return helper.Refused("the plugins job didn't start: " + why)
	}
	return nil
}

// pluginID is _plugin_id: the request's plugin id; with installed, one that is installed.
func pluginID(h *helper.Helper, req helper.Request, installed bool) (string, error) {
	pid, ok := req.String("id")
	if !ok || !plugins.IDRE.MatchString(pid) {
		return "", helper.Refused("that isn't a plugin id")
	}
	if installed {
		st, err := plugins.ReadState(pluginjob.WhereOf(h).State)
		if err != nil {
			return "", err
		}
		if !st.IsInstalled(pid) {
			return "", helper.Refusedf("%s isn't installed", pid)
		}
	}
	return pid, nil
}

func opPluginsList(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := h.Admin(req); err != nil {
		return nil, err
	}
	w := pluginjob.WhereOf(h)
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return nil, err
	}
	index := plugins.ReadJSON(w.Index)
	installed := pyjson.NewOrdered()
	for _, pid := range st.InstalledIDs() {
		rec := st.Installed(pid)
		d := pyjson.NewOrdered()
		for _, k := range []string{"version", "commit", "source", "installed", "by"} {
			d.Set(k, rec[k])
		}
		prev := plugins.AsMap(rec["previous"])
		if v, ok := prev["version"]; ok {
			d.Set("previous", v)
		} else {
			d.Set("previous", "")
		}
		d.Set("on", contains(c.Plugins.On, pid))
		m, err := plugins.InstalledManifest(pid, plugins.Str(rec["version"]), w.Root)
		if err != nil {
			if !plugins.IsError(err) {
				return nil, err
			}
			d.Set("error", err.Error())
		} else {
			d.Set("manifest", m.Summary())
			d.Set("settings", plugins.EffectiveSettings(m, plugins.AsMap(st["settings"][pid])))
			d.Set("compatible", plugins.Compatible(m, nil))
		}
		installed.Set(pid, d)
	}
	busy := !h.DryRun && (upgradeRunning() || dnsRunning(h))
	updates := []pluginjob.UpdateInfo{}
	if len(index) > 0 {
		updates = pluginjob.Updates(index, st)
	}
	return pyjson.NewOrdered("ok", true, "api", plugins.API, "tinyguy", plugins.TinyguyVersion().String(),
		"builtin", config.BuiltinPluginSource, "sources", nonNil(c.Plugins.Sources), "on", nonNil(c.Plugins.On),
		"installed", installed, "pending", st["pending"], "index", index, "updates", updates,
		"requests", pluginjob.Requests(index, st), "request_days", plugins.RequestDays, "blocked", st["blocked"],
		"job", pluginjob.ReadJob(w.Job), "busy", busy), nil
}

func nonNil(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}

func contains(xs []string, x string) bool {
	for _, e := range xs {
		if e == x {
			return true
		}
	}
	return false
}

func opPluginsCheck(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	if err := notBusy(h); err != nil {
		return nil, err
	}
	if err := startPluginJob(h, actor, "check", "", "", "", ""); err != nil {
		return nil, err
	}
	return helper.Ok(), nil
}

// versionAndCommit is the version and the commit an admin chose (and saw): both
// required, both strict.
func versionAndCommit(req helper.Request) (string, string, error) {
	version, ok := req.String("version")
	if !ok || !plugins.VersionRE.MatchString(version) {
		return "", "", helper.Refused("that isn't a version (three numbers, such as 1.0.0)")
	}
	commit, ok := req.String("commit")
	if !ok || !pluginstore.CommitRE.MatchString(commit) {
		return "", "", helper.Refused("an install names the commit shown for it (check again)")
	}
	return version, commit, nil
}

// opPluginsInstall installs one version from one of this machine's sources, at the commit
// the admin saw (the job checks the pins, the manifest and the files).
func opPluginsInstall(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	pid, err := pluginID(h, req, false)
	if err != nil {
		return nil, err
	}
	source := ""
	if s, ok := req.String("source"); ok {
		if n, err := config.NormalizeSource(s); err == nil {
			source = n
		}
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	if !contains(c.Plugins.Sources, source) {
		return nil, helper.Refused("that isn't one of this machine's plugin sources")
	}
	version, commit, err := versionAndCommit(req)
	if err != nil {
		return nil, err
	}
	if err := notBusy(h); err != nil {
		return nil, err
	}
	if err := startPluginJob(h, actor, "install", pid, source, version, commit); err != nil {
		return nil, err
	}
	return helper.Ok(), nil
}

func opPluginsUpdate(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	pid, err := pluginID(h, req, true)
	if err != nil {
		return nil, err
	}
	version, commit, err := versionAndCommit(req)
	if err != nil {
		return nil, err
	}
	if err := notBusy(h); err != nil {
		return nil, err
	}
	if err := startPluginJob(h, actor, "update", pid, "", version, commit); err != nil {
		return nil, err
	}
	return helper.Ok(), nil
}

func opPluginsRemove(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	pid, err := pluginID(h, req, true)
	if err != nil {
		return nil, err
	}
	if err := notBusy(h); err != nil {
		return nil, err
	}
	if err := startPluginJob(h, actor, "remove", pid, "", "", ""); err != nil {
		return nil, err
	}
	return helper.Ok(), nil
}

func opPluginsOn(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	pid, err := pluginID(h, req, true)
	if err != nil {
		return nil, err
	}
	on, ok := req.IsBool("on")
	if !ok {
		return nil, helper.Refused("on must be true or false")
	}
	if err := notBusy(h); err != nil {
		return nil, err
	}
	kind := "off"
	if on {
		kind = "on"
	}
	if err := startPluginJob(h, actor, kind, pid, "", "", ""); err != nil {
		return nil, err
	}
	return helper.Ok("on", on), nil
}

// opPluginsSettings saves a plugin's settings now (checked against its manifest); when it
// is on, a job writes everyone's files again. The audit log names the keys, not the values.
func opPluginsSettings(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	pid, err := pluginID(h, req, true)
	if err != nil {
		return nil, err
	}
	values := req.Get("values")
	if err := notBusy(h); err != nil {
		return nil, err
	}
	w := pluginjob.WhereOf(h)
	saved, err := func() (map[string]any, error) {
		unlock, err := plugins.Locked(w.State, false)
		if err != nil {
			return nil, err
		}
		defer unlock()
		return pluginjob.SaveSettings(w, pid, values)
	}()
	if err != nil {
		if plugins.IsError(err) {
			return nil, helper.Refused(err.Error())
		}
		return nil, err
	}
	keys := plugins.SortedKeys(plugins.AsMap(values))
	audit.Log("plugins", "settings id="+pid+" keys="+strings.Join(keys, ","), actor)
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return nil, err
	}
	if contains(plugins.OnPlugins(c, st), pid) {
		if err := startPluginJob(h, actor, "settings", pid, "", "", ""); err != nil {
			return nil, err
		}
	}
	return helper.Ok("settings", saved), nil
}

// opPluginsSources is [plugins] sources, then a check. A source an installed or requested
// plugin comes from can't be taken out.
func opPluginsSources(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	p, err := config.ParsePlugins(map[string]any{"sources": req.Get("sources")})
	if err != nil {
		return nil, helper.Refused(err.Error())
	}
	sources := p.Sources
	for _, url := range sources {
		if strings.HasPrefix(url, "file://") {
			if err := pluginstore.CheckFileSource(url); err != nil {
				return nil, err
			}
		}
	}
	w := pluginjob.WhereOf(h)
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	for _, part := range []string{"installed", "pending"} {
		for _, r := range st[part] {
			if s := plugins.Str(plugins.AsMap(r)["source"]); s != "" {
				used[s] = true
			}
		}
	}
	var missing []string
	for u := range used {
		if !contains(sources, u) {
			missing = append(missing, u)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, helper.Refusedf("%s has an installed or requested plugin; remove that plugin first", missing[0])
	}
	if err := notBusy(h); err != nil {
		return nil, err
	}
	changed, err := SavePluginsConfig(h, func(p config.PluginsConfig) config.PluginsConfig {
		p.Sources = append([]string{}, sources...)
		return p
	}, "sources", "", actor)
	if err != nil {
		return nil, err
	}
	if err := startPluginJob(h, actor, "check", "", "", "", ""); err != nil {
		return nil, err
	}
	return helper.Ok("sources", sources, "changed", changed), nil
}

// opPluginCall is a panel's call: the plugin's handler, run as the person asking (their
// account, uid, groups and home; a clean environment; 20 s; a 256 KB answer). The role
// checked against the plugin's admin_actions is the person's role on the user list.
func opPluginCall(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	pid, err := pluginID(h, req, false)
	if err != nil {
		return nil, err
	}
	w := pluginjob.WhereOf(h)
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return nil, err
	}
	if !contains(plugins.OnPlugins(c, st), pid) {
		return nil, helper.Refusedf("the plugin %s isn't on", pid)
	}
	version := plugins.Str(st.Installed(pid)["version"])
	m, err := plugins.InstalledManifest(pid, version, w.Root)
	if err != nil {
		if plugins.IsError(err) {
			return nil, helper.Refused(err.Error())
		}
		return nil, err
	}
	request, isMap := req.Map("request")
	if !m.Handle || !isMap || len(pyjson.String(request)) > pluginapply.MaxRequest {
		return nil, helper.Refused("that plugin takes no such call")
	}
	action, isStr := request["action"].(string)
	if !isStr || !plugins.ActionRE.Match(action) {
		return nil, helper.Refused("a call names its action (lower-case letters, digits, _ and -)")
	}
	if contains(m.AdminActions, action) && u.Role != "admin" {
		return nil, helper.Refused("admins only")
	}
	ctx, err := callContext(h, u, c, m, st, req, request["copy"])
	if err != nil {
		return nil, err
	}
	payload := pyjson.NewOrdered("api", plugins.API, "plugin", pyjson.NewOrdered("id", pid, "version", version),
		"request", request, "context", ctx)
	pdir, err := plugins.PluginDir(pid, version, w.Root)
	if err != nil {
		return nil, err
	}
	release, err := callSlot(u.Login)
	if err != nil {
		return nil, err
	}
	answer, err := pluginapply.CallHandler(u.Unix, pid, pdir, payload, pluginapply.CallOpts{})
	release()
	if err != nil {
		if plugins.IsError(err) {
			audit.Log("plugins", "call id="+pid+" action="+action+" failed", u.Login)
			return nil, helper.Refused(err.Error())
		}
		return nil, err
	}
	badge := false
	for _, p := range m.Panels {
		badge = badge || p.BadgeAction == action
	}
	if !badge { // the dashboard asks for a badge every few seconds
		audit.Log("plugins", "call id="+pid+" action="+action, u.Login)
	}
	if e, ok := answer["error"].(string); ok {
		return helper.Fail(helper.CleanLabel(e, 500)), nil
	}
	return helper.Ok("answer", answer), nil
}

// callContext is what a handler is told about the call: the person, their role, the
// session, the copy, the plugin's settings and the turned-on agents. The copy ({name,
// label, path}): copy when it is a string (it must name a copy on the person's list), else
// the session's name when that is a copy (not a group), else null.
func callContext(h *helper.Helper, u *users.User, c *config.Config, m *plugins.Manifest, st plugins.StateFile,
	req map[string]any, copyV any) (*pyjson.Ordered, error) {
	session, err := callSession(h, u, req)
	if err != nil {
		return nil, err
	}
	name, isStr := copyV.(string)
	if !isStr {
		name = ""
		if pystr.Truthy(req["name"]) {
			name = pystr.Str(req["name"])
		}
	}
	cp, err := callCopy(h, u, name)
	if err != nil {
		return nil, err
	}
	ags := []any{}
	for _, a := range agents.TurnedOn(c) {
		ags = append(ags, pyjson.NewOrdered("id", a.ID, "label", a.Label))
	}
	return pyjson.NewOrdered("login", u.Login, "unix", u.Unix, "role", u.Role, "session", session, "copy", cp,
		"settings", plugins.EffectiveSettings(m, plugins.AsMap(st["settings"][m.ID])), "agents", ags), nil
}

// callCopy is the person's copy name as a handler sees it ({name, label, path}); null for
// "" or a group's name; refused for a name that is neither on their list.
func callCopy(h *helper.Helper, u *users.User, name string) (any, error) {
	if name == "" {
		return nil, nil
	}
	lst, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	p, err := lst.Copy(name)
	if err != nil {
		if lst.Group(name) != nil {
			return nil, nil
		}
		return nil, helper.Refusedf("you have no copy called %s on your list", name)
	}
	home, err := h.Home(u.Unix)
	if err != nil {
		return nil, err
	}
	return pyjson.NewOrdered("name", p.Name, "label", p.Label, "path", filepath.Join(home, "projects", p.Name)), nil
}

// callSession is the copy's or group's agent terminal a call is about ({name, label,
// tmux}), or null.
func callSession(h *helper.Helper, u *users.User, req map[string]any) (any, error) {
	if !pystr.Truthy(req["name"]) {
		return nil, nil
	}
	lst, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	s, err := lst.SessionFor(pystr.Str(req["name"]))
	if err != nil {
		return nil, helper.Refused("no such project or group")
	}
	return pyjson.NewOrdered("name", s.Name(), "label", s.Label(), "tmux", config.TmuxSession(s.Name())), nil
}

// opPluginFile is the files route (GET /plugins/<id>/<version>/files/<copy>/<path>): a
// file of the person's own copy, read by the plugin's handler run as them (plugin_call's
// rules, the request {action: "file", copy, path}), only for a turned-on plugin at its
// installed version that declares [files] serve = true. The answer is checked: a media
// type of plugins.FileTypes and at most plugins.MaxFile bytes, in base64. A handler's
// refusal ({"error"}) is {"ok": false} (the route answers 404).
func opPluginFile(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	pid, err := pluginID(h, req, false)
	if err != nil {
		return nil, err
	}
	w := pluginjob.WhereOf(h)
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return nil, err
	}
	if !contains(plugins.OnPlugins(c, st), pid) {
		return nil, helper.Refusedf("the plugin %s isn't on", pid)
	}
	version := plugins.Str(st.Installed(pid)["version"])
	if v, ok := req.String("version"); !ok || v != version {
		return nil, helper.Refusedf("%s %s isn't the installed version", pid, pystr.Head(pystr.Str(req.Get("version")), 20))
	}
	m, err := plugins.InstalledManifest(pid, version, w.Root)
	if err != nil {
		if plugins.IsError(err) {
			return nil, helper.Refused(err.Error())
		}
		return nil, err
	}
	if !(m.Handle && m.FilesServe) || contains(m.AdminActions, plugins.FileAction) {
		return nil, helper.Refusedf("%s serves no files", pid)
	}
	cp, isStr := req.String("copy")
	if !isStr || !config.NameRE.MatchString(cp) {
		return nil, helper.Refused("that isn't a copy's name")
	}
	path, ok := plugins.FileRel(req.Get("path"))
	if !ok {
		return nil, helper.Refused("that isn't a file's path in a copy")
	}
	lst, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	if _, err := lst.Copy(cp); err != nil { // their own copy (a group's name is none)
		return nil, helper.Refusedf("you have no copy called %s on your list", cp)
	}
	request := pyjson.NewOrdered("action", plugins.FileAction, "copy", cp, "path", path)
	ctx, err := callContext(h, u, c, m, st, map[string]any{"name": cp}, cp)
	if err != nil {
		return nil, err
	}
	payload := pyjson.NewOrdered("api", plugins.API, "plugin", pyjson.NewOrdered("id", pid, "version", version),
		"request", request, "context", ctx)
	pdir, err := plugins.PluginDir(pid, version, w.Root)
	if err != nil {
		return nil, err
	}
	release, err := fileSlot(u.Login)
	if err != nil {
		return nil, err
	}
	answer, err := pluginapply.CallHandler(u.Unix, pid, pdir, payload, pluginapply.CallOpts{Cap: plugins.MaxFileAnswer})
	release()
	if err != nil {
		if plugins.IsError(err) {
			audit.Log("plugins", "file id="+pid+" failed", u.Login)
			return nil, helper.Refused(err.Error())
		}
		return nil, err
	}
	if e, ok := answer["error"].(string); ok {
		return helper.Fail(helper.CleanLabel(e, 500)), nil
	}
	ctype, typeOK := plugins.FileType(answer["type"])
	data, dataOK := answer["data"].(string)
	if answer["ok"] != true || !typeOK || !dataOK {
		return nil, helper.Refusedf("the %s plugin's handler answered with no file of an allowed type", pid)
	}
	if len(data) > (plugins.MaxFile+2)/3*4 {
		return nil, helper.Refusedf("the %s plugin's handler answered with a file larger than 15 MB", pid)
	}
	// Python's b64decode(validate=True): only the base64 alphabet (no line breaks), padded.
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil || strings.ContainsAny(data, "\r\n") {
		return nil, helper.Refusedf("the %s plugin's handler answered with data that isn't base64", pid)
	}
	if len(raw) > plugins.MaxFile {
		return nil, helper.Refusedf("the %s plugin's handler answered with a file larger than 15 MB", pid)
	}
	return helper.Ok("type", ctype, "data", data), nil
}
