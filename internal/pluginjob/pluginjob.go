// Package pluginjob ports lib/tinyguy/pluginjob.py: installing, turning on and off,
// updating and removing plugins, in the background (as root).
//
// The Settings page's Plugins tab asks the root helper (plugins_* operations,
// internal/helper/pluginops), which checks the request and starts this job as its own
// transient systemd unit (tinyguy-plugins-job). The daily timer runs `daily` (the
// upgrade's auto step, after the agents' step). Every kind holds the plugins lock
// (plugins.Locked), so two never change plugins at once.
//
//	check     fetch every source (internal/pluginstore), read its catalog and each
//	          version's manifest, record the commit of each tag seen for the first time,
//	          and write plugins-index.json (what the Plugins tab lists)
//	install   one version of a plugin from a source: fetched, its tag's commit checked
//	          against the one recorded, copied to /opt/tinyguy/plugins/<id>/<version>/, and
//	          recorded in plugins.json. When the plugin is on, the new version is applied
//	          (extension points, everyone's files); when that fails, `current` goes back to
//	          the previous version, which is applied again. The previous version's folder is
//	          deleted only after the new one has been applied without a failure.
//	update    install the newest compatible version from the plugin's own source
//	on / off  apply or undo a plugin's extension points (internal/pluginapply), for the
//	          whole machine and each person; then [plugins] on in the config
//	settings  write everyone's files of a plugin again (the root helper saved its settings)
//	remove    turn it off when it is on, then delete its folder and its records
//	daily     check; unlink a command whose name has become a program on root's PATH; for
//	          each requested plugin (plugins.json "pending", written by migration 0001 or
//	          `request`): offer it to admins (installed only when an admin clicks Install);
//	          leave it for an admin (Settings → Plugins offers it). A request expires after
//	          30 days. `requests` is the same step, run by an upgrade right after its
//	          migrations.
//
// Its state is /var/lib/tinyguy/plugins-job.json (root's, mode 644): kind, id, running,
// started, finished, error, and the last lines of its output.
//
//	tinyguy pluginjob run --kind KIND [--id ID] [--source URL] [--version V] [--commit C] [--actor LOGIN]
//	tinyguy pluginjob daily | requests | status | request ID [--source URL]
//
// Owner: the "plugins" unit (PORT.md).

package pluginjob

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pluginapply"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/pluginstore"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/upgrade"
	"github.com/treehousetim/tinyguy/internal/users"
)

// Job is the job's state file.
var Job = func() string {
	if v := os.Getenv("TINYGUY_PLUGINS_JOB"); v != "" {
		return v
	}
	return "/var/lib/tinyguy/plugins-job.json"
}()

const (
	// Unit is the job's transient systemd unit.
	Unit = "tinyguy-plugins-job"
	// OutputTail is how many characters of output the state file keeps.
	OutputTail = 8000
)

// Kinds are the kinds of job.
var Kinds = []string{"check", "install", "update", "on", "off", "settings", "remove"}

// Where is the plugins' files (tests: temporary ones). It is the root helper's
// PluginWhere seam (helper.Helper.PluginWhere holds a *Where).
type Where struct {
	Root, State, Index, Cache, Bin, Job string
}

// DefaultWhere is this machine's files.
func DefaultWhere() *Where {
	return &Where{Root: plugins.Root, State: plugins.State, Index: plugins.Index, Cache: plugins.Cache, Bin: plugins.Bin,
		Job: Job}
}

// WhereOf is the helper's plugin files: its PluginWhere, or this machine's.
func WhereOf(h *helper.Helper) *Where {
	if w, ok := h.PluginWhere.(*Where); ok && w != nil {
		return w
	}
	return DefaultWhere()
}

// Say is where a job's lines go.
type Say func(text string)

// ------------------------------------------------------------------ the job's state file

// ReadJob is plugins-job.json (path "" = Job).
func ReadJob(path string) map[string]any {
	if path == "" {
		path = Job
	}
	return plugins.ReadJSON(path)
}

// WriteJob writes plugins-job.json (path "" = Job).
func WriteJob(d map[string]any, path string) error {
	if path == "" {
		path = Job
	}
	return plugins.WriteJSON(path, d)
}

// UnitActive is whether a unit that runs this job is active: its own, or the daily
// timer's.
var UnitActive = func() bool {
	return exec.Command("systemctl", "is-active", "--quiet", Unit+".service", "tinyguy-upgrade.service").Run() == nil
}

// Running is whether a job is running: its state says so and active() (nil = UnitActive).
func Running(path string, active func() bool) bool {
	if active == nil {
		active = UnitActive
	}
	return pystr.Truthy(ReadJob(path)["running"]) && active()
}

// ------------------------------------------------------------------ helpers

// withOn is c with pid added to or taken out of [plugins] on (in memory).
func withOn(c *config.Config, pid string, on bool) *config.Config {
	ids := []string{}
	for _, p := range c.Plugins.On {
		if p != pid {
			ids = append(ids, p)
		}
	}
	if on {
		ids = append(ids, pid)
	}
	out := *c
	out.Plugins = config.PluginsConfig{Sources: append([]string{}, c.Plugins.Sources...), On: ids}
	return &out
}

func people(h *helper.Helper) ([]*users.User, error) {
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	var out []*users.User
	for _, u := range reg.Users {
		if u.Status == "active" && helper.AccountExists(u.Unix) {
			out = append(out, u)
		}
	}
	return out, nil
}

// SyncPeople writes (or removes) everyone's files of plugin pid, as each person. It
// returns the number of people for whom it failed.
func SyncPeople(h *helper.Helper, w *Where, c *config.Config, st plugins.StateFile, pid string, say Say) (int, error) {
	ps, err := people(h)
	if err != nil {
		return 0, err
	}
	failed, done := 0, 0
	for _, u := range ps {
		err := func() error {
			if h.DryRun {
				return nil
			}
			home, err := h.Home(u.Unix)
			if err != nil {
				return err
			}
			lines, err := pluginapply.SyncPerson(u.Unix, home, u.Login, c, st, w.Root, pid)
			for _, line := range lines {
				slog.Info(fmt.Sprintf("%s: %s", u.Login, line))
			}
			return err
		}()
		if err != nil { // one person's failure doesn't stop the others
			failed++
			slog.Warn(fmt.Sprintf("%s: %s files failed: %s", u.Login, pid, pystr.Head(err.Error(), 300)))
		} else {
			done++
		}
	}
	// The job's output (plugins-job.json, which the dashboard shows) counts people; who is
	// in the root helper's log (journalctl -u tinyguy-provision, or the job's unit).
	line := fmt.Sprintf("  %s files: written or checked for %d person(s)", pid, done)
	if failed > 0 {
		line += fmt.Sprintf("; NOT OK for %d (the journal says who)", failed)
	}
	say(line)
	return failed, nil
}

// others is {name: plugin} of the other turned-on plugins' recorded commands or agent paths.
func others(c *config.Config, st plugins.StateFile, pid, key string) map[string]string {
	out := map[string]string{}
	for _, o := range plugins.OnPlugins(c, st) {
		if o != pid {
			for _, n := range st.Strings(key, o) {
				out[n] = o
			}
		}
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, e := range xs {
		if e == x {
			return true
		}
	}
	return false
}

func orNone(xs []string) string {
	if len(xs) == 0 {
		return "none"
	}
	return strings.Join(xs, ", ")
}

// SavePluginsConfig is save_plugins_config: [plugins] in the machine's config:
// change(old PluginsConfig) is the new one. The previous file is kept as config.toml.bak,
// as the agents' save does. Audited. It holds the config lock while it reads, changes and
// writes the file. It reports whether the file changed.
func SavePluginsConfig(h *helper.Helper, change func(config.PluginsConfig) config.PluginsConfig, what, detail, actor string) (bool, error) {
	if actor == "" {
		actor = "plugins job"
	}
	out, err := h.WithConfigLock(func() (any, error) {
		path := h.ConfigPath()
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return false, helper.Refusedf("this machine has no %s; run install.sh once first", path)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return false, err
		}
		oldConf := string(b)
		old := config.DefaultPlugins()
		if raw, err := config.LoadsTOML(oldConf); err == nil {
			if p, err := config.ParsePlugins(raw["plugins"]); err == nil {
				old = p
			}
		}
		want := change(old)
		newConf, err := config.ReplaceTable(oldConf, "plugins", config.PluginsTOML(want))
		if err == nil {
			var raw map[string]any
			if raw, err = config.LoadsTOML(newConf); err == nil {
				_, err = config.ParsePlugins(raw["plugins"])
			}
		}
		if err != nil {
			return false, helper.Refusedf("%s: %s", path, err)
		}
		if h.DNSWrites && newConf != oldConf {
			if err := helper.WriteRootFile(path+".bak", oldConf, 0o600); err != nil {
				return false, err
			}
			if err := helper.WriteRootFile(path, newConf, 0o644); err != nil {
				return false, err
			}
		}
		on := strings.Join(want.On, ",")
		if on == "" {
			on = "-"
		}
		audit.Log("plugins", strings.ReplaceAll(fmt.Sprintf("%s %s sources=%d on=%s", what, detail, len(want.Sources), on),
			"  ", " "), actor)
		return newConf != oldConf, nil
	})
	changed, _ := out.(bool)
	return changed, err
}

func setOnList(on []string) func(config.PluginsConfig) config.PluginsConfig {
	return func(p config.PluginsConfig) config.PluginsConfig {
		p.On = append([]string{}, on...)
		return p
	}
}

// ------------------------------------------------------------------ on and off

// Apply applies pid's extension points (its installed `current` version) and records it
// as on. Refused (a PluginError) before anything changes when a command name or an agent
// file is taken. It returns the number of people whose files failed.
func Apply(h *helper.Helper, w *Where, pid string, say Say) (int, error) {
	c, err := h.Config()
	if err != nil {
		return 0, err
	}
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return 0, err
	}
	rec := st.Installed(pid)
	if !st.IsInstalled(pid) {
		return 0, plugins.Errorf("%s isn't installed", pid)
	}
	ver := plugins.Str(rec["version"])
	m, err := plugins.InstalledManifest(pid, ver, w.Root)
	if err != nil {
		return 0, err
	}
	if !plugins.Compatible(m, nil) {
		return 0, plugins.Errorf("%s %s needs Tiny Guy %s or newer", m.Name, m.Version, m.RequiresTinyguy)
	}
	pdir, err := plugins.PluginDir(pid, ver, w.Root)
	if err != nil {
		return 0, err
	}
	if err := pluginapply.CheckTemplates(m, pdir); err != nil {
		return 0, err
	}
	theirs := others(c, st, pid, "agent_paths")
	var taken []string
	for _, p := range pluginapply.AgentPaths(m) {
		if _, ok := theirs[p]; ok {
			taken = append(taken, p)
		}
	}
	if len(taken) > 0 {
		sort.Strings(taken)
		return 0, plugins.Errorf("another plugin writes ~/%s", taken[0])
	}
	if err := pluginstore.SetCurrent(pid, ver, w.Root); err != nil {
		return 0, err
	}
	old := st.Strings("commands", pid)
	linked, err := pluginapply.LinkCommands(m, others(c, st, pid, "commands"), w.Bin, w.Root)
	if err != nil {
		return 0, err
	}
	var stale []string
	for _, n := range old {
		if !contains(linked, n) {
			stale = append(stale, n)
		}
	}
	gone := pluginapply.UnlinkCommands(pid, stale, w.Bin, w.Root)
	st.SetStrings("commands", pid, linked)
	paths := map[string]bool{}
	for _, p := range append(st.Strings("agent_paths", pid), pluginapply.AgentPaths(m)...) {
		paths[p] = true
	}
	st.SetStrings("agent_paths", pid, sortedSet(paths))
	if err := plugins.WriteState(st, w.State); err != nil {
		return 0, err
	}
	line := "commands: " + orNone(linked)
	if len(gone) > 0 {
		line += " (removed " + strings.Join(gone, ", ") + ")"
	}
	say(line)
	c = withOn(c, pid, true)
	failed, err := SyncPeople(h, w, c, st, pid, say)
	if err != nil {
		return failed, err
	}
	if _, err := SavePluginsConfig(h, setOnList(c.Plugins.On), "on", pid, ""); err != nil {
		return failed, err
	}
	return failed, nil
}

func sortedSet(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Undo undoes pid's extension points: its links, everyone's files with its marker; then
// takes it out of [plugins] on. It returns the number of people whose files failed (their
// paths stay recorded, so the next run removes them).
func Undo(h *helper.Helper, w *Where, pid string, say Say) (int, error) {
	c0, err := h.Config()
	if err != nil {
		return 0, err
	}
	c := withOn(c0, pid, false)
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return 0, err
	}
	gone := pluginapply.UnlinkCommands(pid, st.Strings("commands", pid), w.Bin, w.Root)
	delete(st["commands"], pid)
	if err := plugins.WriteState(st, w.State); err != nil {
		return 0, err
	}
	say("commands removed: " + orNone(gone))
	if _, err := SavePluginsConfig(h, setOnList(c.Plugins.On), "off", pid, ""); err != nil {
		return 0, err
	}
	failed, err := SyncPeople(h, w, c, st, pid, say)
	if err != nil {
		return failed, err
	}
	if failed == 0 {
		st, err := plugins.ReadState(w.State)
		if err != nil {
			return 0, err
		}
		delete(st["agent_paths"], pid)
		if err := plugins.WriteState(st, w.State); err != nil {
			return 0, err
		}
	}
	return failed, nil
}

// SetOn turns pid on or off. Turning on removes a kept previous version once it applied
// without a failure.
func SetOn(h *helper.Helper, w *Where, pid string, on bool, say Say) (int, error) {
	if !on {
		return Undo(h, w, pid, say)
	}
	failed, err := Apply(h, w, pid, say)
	if err == nil && failed == 0 {
		err = dropPrevious(w, pid, say)
	}
	return failed, err
}

func dropPrevious(w *Where, pid string, say Say) error {
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return err
	}
	rec := st.Installed(pid)
	prev := plugins.AsMap(rec["previous"])
	if rec != nil {
		delete(rec, "previous")
	}
	if pystr.Truthy(prev) {
		pluginstore.RemoveVersion(pid, plugins.Str(prev["version"]), w.Root)
		if err := plugins.WriteState(st, w.State); err != nil {
			return err
		}
		say("removed the previous version, " + pystr.Str(prev["version"]))
	}
	return nil
}

// ------------------------------------------------------------------ install, update, remove

func catalogEntry(repo, pid string) (plugins.CatalogEntry, error) {
	head, err := pluginstore.Head(repo)
	if err != nil {
		return plugins.CatalogEntry{}, err
	}
	text, err := pluginstore.ReadFile(repo, head, "catalog.toml", 0)
	if err != nil {
		return plugins.CatalogEntry{}, err
	}
	catalog, err := plugins.ParseCatalog(text)
	if err != nil {
		return plugins.CatalogEntry{}, err
	}
	for _, e := range catalog {
		if e.ID == pid {
			return e, nil
		}
	}
	return plugins.CatalogEntry{}, plugins.Errorf("the source's catalog has no plugin %s", pid)
}

// Resolve fetches source; the catalog entry and the commit of pid's version. Refused: a
// folder other than the one first pinned for pid, a commit other than the one first pinned
// for that version, or one other than reviewed (the commit the admin saw).
func Resolve(w *Where, st plugins.StateFile, source, pid, version, reviewed string) (string, plugins.CatalogEntry, string, error) {
	var none plugins.CatalogEntry
	repo, err := pluginstore.Fetch(source, w.Cache)
	if err != nil {
		return "", none, "", err
	}
	entry, err := catalogEntry(repo, pid)
	if err != nil {
		return "", none, "", err
	}
	if first := pluginstore.PinnedPath(st, source, pid, entry.Path); first != entry.Path {
		return "", none, "", plugins.Errorf("the catalog moved %s from %s/ to %s/; a moved plugin is refused", pid, first, entry.Path)
	}
	tag := plugins.TagFor(entry.Path, version)
	tags, err := pluginstore.Tags(repo)
	if err != nil {
		return "", none, "", err
	}
	commit := tags[tag]
	if commit == "" {
		return "", none, "", plugins.Errorf("the source has no tag %s", tag)
	}
	if first := pluginstore.Pin(st, source, pid, version, commit); first != commit {
		return "", none, "", plugins.Errorf("the tag %s points to %s, but it pointed to %s when Tiny Guy "+
			"first saw it; a moved tag is refused (publish a new version instead)", tag, pystr.Head(commit, 12), pystr.Head(first, 12))
	}
	if reviewed != "" && reviewed != commit {
		return "", none, "", plugins.Errorf("%s %s is commit %s now, not %s, the one shown "+
			"when it was chosen; check again and review it", pid, version, pystr.Head(commit, 12), pystr.Head(reviewed, 12))
	}
	return repo, entry, commit, nil
}

// Install installs pid version from source (at reviewed, the commit the admin saw), and
// applies it when it is on (or turnOn). It returns the number of people whose files
// failed. A PluginError when it is refused, or when applying it failed and the previous
// version was put back.
func Install(h *helper.Helper, w *Where, source, pid, version, actor string, say Say, turnOn bool, reviewed string) (int, error) {
	c, err := h.Config()
	if err != nil {
		return 0, err
	}
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return 0, err
	}
	if !contains(c.Plugins.Sources, source) {
		return 0, plugins.Errorf("%s isn't one of this machine's plugin sources", source)
	}
	prev := st.Installed(pid)
	if len(prev) > 0 && plugins.Str(prev["source"]) != source {
		return 0, plugins.Errorf("%s is installed from %s; remove it first", pid, pystr.Str(prev["source"]))
	}
	repo, entry, commit, rerr := Resolve(w, st, source, pid, version, reviewed)
	werr := plugins.WriteState(st, w.State) // pins recorded from their first sight, refused or not
	if rerr != nil {
		return 0, rerr
	}
	if werr != nil {
		return 0, werr
	}
	text, err := pluginstore.ReadFile(repo, commit, entry.Path+"/plugin.toml", 0)
	if err != nil {
		return 0, err
	}
	m, err := plugins.ParseManifest(text, pid)
	if err != nil {
		return 0, err
	}
	if !plugins.Compatible(m, nil) {
		return 0, plugins.Errorf("%s %s needs Tiny Guy %s or newer (plugin API %d)", m.Name, version, m.RequiresTinyguy, m.PluginAPI)
	}
	m, d, err := pluginstore.InstallVersion(repo, entry, version, commit, w.Root)
	if err != nil {
		return 0, err
	}
	if err := pluginapply.CheckTemplates(m, d); err != nil {
		return 0, err
	}
	say(fmt.Sprintf("installed %s %s (commit %s) in %s", m.Name, version, pystr.Head(commit, 12), d))
	var keep map[string]any
	if prev != nil && plugins.Str(prev["version"]) != version {
		keep = prev
	} else if prev != nil {
		keep = plugins.AsMap(prev["previous"])
	}
	rec := map[string]any{"version": version, "commit": commit, "source": source, "path": entry.Path,
		"installed": time.Now().Unix(), "by": actor}
	if pystr.Truthy(keep) {
		rec["previous"] = map[string]any{"version": keep["version"], "commit": keep["commit"]}
	}
	older := plugins.AsMap(prev["previous"]) // one previous version is kept, never two
	if pystr.Truthy(older) {
		ov := plugins.Str(older["version"])
		if ov != version && ov != plugins.Str(keep["version"]) {
			pluginstore.RemoveVersion(pid, ov, w.Root)
		}
	}
	if st, err = plugins.ReadState(w.State); err != nil {
		return 0, err
	}
	st["installed"][pid] = rec
	delete(st["pending"], pid)
	if err := plugins.WriteState(st, w.State); err != nil {
		return 0, err
	}
	if !contains(c.Plugins.On, pid) && !turnOn {
		return 0, pluginstore.SetCurrent(pid, version, w.Root)
	}
	return applyOrRollBack(h, w, pid, rec, prev, say)
}

// applyOrRollBack applies the version just installed; on any failure it puts the previous
// one back.
func applyOrRollBack(h *helper.Helper, w *Where, pid string, rec, prev map[string]any, say Say) (int, error) {
	failed, err := Apply(h, w, pid, say)
	if err == nil && failed > 0 {
		err = plugins.Errorf("%d person(s)' files failed", failed)
	}
	if err != nil {
		if len(prev) == 0 {
			return 0, err
		}
		why := pystr.Head(err.Error(), 300)
		say(fmt.Sprintf("NOT OK: %s didn't apply (%s); going back to %s", pystr.Str(rec["version"]), why, pystr.Str(prev["version"])))
		st, rerr := plugins.ReadState(w.State)
		if rerr != nil {
			return 0, rerr
		}
		st["installed"][pid] = prev
		if werr := plugins.WriteState(st, w.State); werr != nil {
			return 0, werr
		}
		if _, aerr := Apply(h, w, pid, say); aerr != nil {
			return 0, aerr
		}
		pluginstore.RemoveVersion(pid, plugins.Str(rec["version"]), w.Root)
		return 0, plugins.Errorf("%s didn't apply; %s is back in use: %s", pystr.Str(rec["version"]), pystr.Str(prev["version"]), why)
	}
	return 0, dropPrevious(w, pid, say)
}

// Update installs the newest compatible version of pid from its own source; with
// reviewed, only when that is still version at that commit (what the admin saw).
func Update(h *helper.Helper, w *Where, pid, actor string, say Say, version, reviewed string) (int, error) {
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return 0, err
	}
	if !st.IsInstalled(pid) {
		return 0, plugins.Errorf("%s isn't installed", pid)
	}
	rec := st.Installed(pid)
	index, err := Check(h, w, say)
	if err != nil {
		return 0, err
	}
	best := NewestIn(index, plugins.Str(rec["source"]), pid)
	have, _ := plugins.VersionTuple(plugins.Str(rec["version"]))
	if best != nil {
		bv, _ := plugins.VersionTuple(plugins.Str(best["version"]))
		if have.Less(bv) {
			if reviewed != "" && (plugins.Str(best["commit"]) != reviewed || plugins.Str(best["version"]) != version) {
				return 0, plugins.Errorf("the newest version of %s is %s (commit %s), not the "+
					"one shown when Update was chosen; review it again", pid, plugins.Str(best["version"]),
					pystr.Head(plugins.Str(best["commit"]), 12))
			}
			return Install(h, w, plugins.Str(rec["source"]), pid, plugins.Str(best["version"]), actor, say, false,
				plugins.Str(best["commit"]))
		}
	}
	say(fmt.Sprintf("%s: %s is the newest compatible version", pid, plugins.Str(rec["version"])))
	return 0, nil
}

// Remove turns pid off when it is on, then deletes its folder and records.
func Remove(h *helper.Helper, w *Where, pid string, say Say) (int, error) {
	c, err := h.Config()
	if err != nil {
		return 0, err
	}
	failed := 0
	if contains(c.Plugins.On, pid) {
		if failed, err = Undo(h, w, pid, say); err != nil {
			return failed, err
		}
	}
	pluginstore.RemoveAll(pid, w.Root)
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return failed, err
	}
	for _, k := range []string{"installed", "settings", "pending", "commands"} {
		delete(st[k], pid)
	}
	if err := plugins.WriteState(st, w.State); err != nil {
		return failed, err
	}
	say("removed " + pid)
	return failed, nil
}

// SaveSettings saves pid's settings, checked against its installed manifest (a
// PluginError when one isn't valid). It returns them all. The caller holds the plugins
// lock.
func SaveSettings(w *Where, pid string, values any) (map[string]any, error) {
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return nil, err
	}
	if !st.IsInstalled(pid) {
		return nil, plugins.Errorf("%s isn't installed", pid)
	}
	m, err := plugins.InstalledManifest(pid, plugins.Str(st.Installed(pid)["version"]), w.Root)
	if err != nil {
		return nil, err
	}
	checked, err := plugins.CheckSettings(m, values)
	if err != nil {
		return nil, err
	}
	saved := plugins.EffectiveSettings(m, plugins.AsMap(st["settings"][pid]))
	for k, v := range checked {
		saved[k] = v
	}
	st["settings"][pid] = saved
	if err := plugins.WriteState(st, w.State); err != nil {
		return nil, err
	}
	return saved, nil
}

// Resync writes everyone's files of pid again (after its settings changed), when it is on.
func Resync(h *helper.Helper, w *Where, pid string, say Say) (int, error) {
	c, err := h.Config()
	if err != nil {
		return 0, err
	}
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return 0, err
	}
	if !contains(plugins.OnPlugins(c, st), pid) {
		say(pid + " is off: no files to write")
		return 0, nil
	}
	return SyncPeople(h, w, c, st, pid, say)
}

// ------------------------------------------------------------------ check, daily

// NewestIn is the newest installable version of pid in source, from the index (nil when
// none).
func NewestIn(index map[string]any, source, pid string) map[string]any {
	sources, _ := index["sources"].([]any)
	for _, x := range sources {
		s := plugins.AsMap(x)
		if s != nil && s["url"] == source {
			ps, _ := s["plugins"].([]any)
			for _, y := range ps {
				p := plugins.AsMap(y)
				if p != nil && p["id"] == pid {
					return pluginstore.Newest(p)
				}
			}
		}
	}
	return nil
}

// Check fetches each source and writes the index; it records the pins seen for the first
// time. One source's failure, whatever it is, is reported in the index and doesn't stop
// the others.
func Check(h *helper.Helper, w *Where, say Say) (map[string]any, error) {
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return nil, err
	}
	tg := plugins.TinyguyVersion()
	sources := []any{}
	for _, url := range c.Plugins.Sources {
		info, err := func() (info map[string]any, err error) {
			defer func() {
				if r := recover(); r != nil { // a source's failure is shown, never a crash
					err = fmt.Errorf("%v", r)
				}
			}()
			repo, err := pluginstore.Fetch(url, w.Cache)
			if err != nil {
				return nil, err
			}
			return pluginstore.Scan(url, repo, st, tg)
		}()
		if err != nil {
			msg := pystr.Head(err.Error(), 300)
			if msg == "" {
				msg = fmt.Sprintf("%T", err)
			}
			info = map[string]any{"url": url, "error": msg, "plugins": []any{}}
		}
		if e := plugins.Str(info["error"]); e != "" {
			say(url + ": " + e)
		} else {
			n, _ := info["plugins"].([]any)
			say(fmt.Sprintf("%s: %d plugin(s)", url, len(n)))
		}
		sources = append(sources, info)
	}
	if err := plugins.WriteState(st, w.State); err != nil {
		return nil, err
	}
	index := map[string]any{"checked": time.Now().Unix(), "tinyguy": tg.String(), "sources": sources}
	index["updates"] = pluginstore.Generic(Updates(index, st))
	index["requests"] = pluginstore.Generic(Requests(index, st))
	if err := plugins.WriteJSON(w.Index, index); err != nil {
		return nil, err
	}
	return index, nil
}

// UpdateInfo is an installed plugin with a newer compatible version in its source.
type UpdateInfo struct {
	ID        string `json:"id"`
	Name      any    `json:"name"`
	Installed string `json:"installed"`
	Newest    string `json:"newest"`
	Commit    string `json:"commit"`
}

// Updates is the installed plugins with a newer compatible version in their source.
func Updates(index map[string]any, st plugins.StateFile) []UpdateInfo {
	out := []UpdateInfo{}
	for _, pid := range st.InstalledIDs() {
		rec := st.Installed(pid)
		best := NewestIn(index, plugins.Str(rec["source"]), pid)
		if best == nil {
			continue
		}
		bv, _ := plugins.VersionTuple(plugins.Str(best["version"]))
		have, _ := plugins.VersionTuple(plugins.Str(rec["version"]))
		if have.Less(bv) {
			out = append(out, UpdateInfo{pid, manifestName(best, pid), plugins.Str(rec["version"]),
				plugins.Str(best["version"]), plugins.Str(best["commit"])})
		}
	}
	return out
}

// manifestName is (best.get("manifest") or {}).get("name", pid).
func manifestName(best map[string]any, pid string) any {
	if n, ok := plugins.AsMap(best["manifest"])["name"]; ok {
		return n
	}
	return pid
}

// Expired is whether this request is older than RequestDays (now 0 = the time now).
func Expired(want map[string]any, now float64) bool {
	since := 0.0
	switch x := want["since"].(type) {
	case interface{ Float64() (float64, error) }:
		since, _ = x.Float64()
	case int64:
		since = float64(x)
	case int:
		since = float64(x)
	case float64:
		since = x
	case bool:
		if x {
			since = 1
		}
	}
	if now == 0 {
		now = float64(time.Now().UnixNano()) / 1e9
	}
	return now-since > plugins.RequestDays*86400
}

// RequestInfo is a requested plugin: the version and commit an admin would install (the
// newest compatible one), or "" while its source has none.
type RequestInfo struct {
	ID      string `json:"id"`
	Source  any    `json:"source"`
	On      bool   `json:"on"`
	By      any    `json:"by"`
	Since   any    `json:"since"`
	Expired bool   `json:"expired"`
	Version any    `json:"version"`
	Commit  any    `json:"commit"`
	Name    any    `json:"name"`
}

func get(m map[string]any, k string, def any) any {
	if v, ok := m[k]; ok {
		return v
	}
	return def
}

// Requests is each requested plugin.
func Requests(index map[string]any, st plugins.StateFile) []RequestInfo {
	out := []RequestInfo{}
	for _, pid := range plugins.SortedKeys(st["pending"]) {
		want := plugins.AsMap(st["pending"][pid])
		if want == nil {
			want = map[string]any{}
		}
		best := NewestIn(index, plugins.Str(want["source"]), pid)
		if best == nil {
			best = map[string]any{}
		}
		out = append(out, RequestInfo{ID: pid, Source: get(want, "source", ""), On: pystr.Truthy(want["on"]),
			By: get(want, "by", ""), Since: get(want, "since", 0), Expired: Expired(want, 0),
			Version: get(best, "version", ""), Commit: get(best, "commit", ""), Name: manifestName(best, pid)})
	}
	return out
}

// Request records that pid should be installed from source (and turned on): shown to
// admins in Settings → Plugins, with the version and commit they would install; installed
// only when an admin clicks Install. It expires after RequestDays days.
func Request(w *Where, pid, source string, on bool, by string) error {
	if !plugins.IDRE.MatchString(pid) {
		return plugins.Errorf("bad plugin id")
	}
	source, err := config.NormalizeSource(source)
	if err != nil {
		return err
	}
	unlock, err := plugins.Locked(w.State, true)
	if err != nil {
		return err
	}
	defer unlock()
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return err
	}
	if !st.IsInstalled(pid) {
		st["pending"][pid] = map[string]any{"source": source, "on": on, "since": time.Now().Unix(), "by": by}
		return plugins.WriteState(st, w.State)
	}
	return nil
}

// RecheckCommands unlinks each plugin command whose name has become a program on root's
// PATH since it was linked (recorded as blocked, and audited). It returns the names
// unlinked.
func RecheckCommands(w *Where, say Say) ([]string, error) {
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return nil, err
	}
	gone := []string{}
	for _, pid := range plugins.SortedKeys(st["commands"]) {
		names := st.Strings("commands", pid)
		blocked := pluginapply.Blocked(append([]string{}, names...))
		for _, name := range append([]string{}, names...) {
			where, ok := blocked[name]
			if !ok {
				continue
			}
			pluginapply.UnlinkCommands(pid, []string{name}, w.Bin, w.Root)
			names = removeOne(names, name)
			st.SetStrings("blocked", pid, append(st.Strings("blocked", pid), name))
			gone = append(gone, name)
			say(fmt.Sprintf("NOT OK: %s's command %s was unlinked: %s is a program on root's PATH", pid, name, where))
			audit.Log("plugins", fmt.Sprintf("unlinked id=%s command=%s (on root's PATH: %s)", pid, name, where), "daily check")
		}
		st.SetStrings("commands", pid, names)
	}
	if len(gone) > 0 {
		if err := plugins.WriteState(st, w.State); err != nil {
			return gone, err
		}
	}
	return gone, nil
}

func removeOne(xs []string, x string) []string {
	for i, e := range xs {
		if e == x {
			return append(append([]string{}, xs[:i]...), xs[i+1:]...)
		}
	}
	return xs
}

// HandleRequests says each requested plugin, for the upgrade's output and banner: the
// version and commit an admin would install in Settings → Plugins. A plugin is installed
// only when an admin clicks Install, whatever [upgrade] auto says. It returns a line per
// request.
func HandleRequests(h *helper.Helper, w *Where, index map[string]any, say Say) ([]string, error) {
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return nil, err
	}
	lines := []string{}
	for _, r := range Requests(index, st) {
		switch {
		case r.Expired:
			lines = append(lines, fmt.Sprintf("%s: the request has expired (%d days); install it in Settings → Plugins",
				r.ID, plugins.RequestDays))
		case !pystr.Truthy(r.Version):
			lines = append(lines, fmt.Sprintf("%s is a plugin: %s has no release of it that this Tiny Guy can run yet; "+
				"Settings → Plugins shows it when one exists", r.ID, pystr.Str(r.Source)))
		default:
			lines = append(lines, fmt.Sprintf("%s is a plugin: install it in Settings → Plugins (%s, commit %s)",
				r.ID, pystr.Str(r.Version), pystr.Head(pystr.Str(r.Commit), 12)))
		}
	}
	for _, line := range lines {
		say(line)
	}
	return lines, nil
}

// Daily is the daily timer's plugins step: check every source, unlink commands that have
// become programs on root's PATH, and list requested plugins and updates for admins
// (nothing is installed or updated without an admin). It returns the index.
func Daily(h *helper.Helper, w *Where, say Say) (map[string]any, error) {
	index, ups, err := func() (map[string]any, []UpdateInfo, error) {
		unlock, err := plugins.Locked(w.State, true)
		if err != nil {
			return nil, nil, err
		}
		defer unlock()
		index, err := Check(h, w, say)
		if err != nil {
			return nil, nil, err
		}
		if _, err := RecheckCommands(w, say); err != nil {
			return nil, nil, err
		}
		if _, err := HandleRequests(h, w, index, say); err != nil {
			return nil, nil, err
		}
		st, err := plugins.ReadState(w.State)
		if err != nil {
			return nil, nil, err
		}
		ups := Updates(index, st)
		index["updates"], index["requests"] = pluginstore.Generic(ups), pluginstore.Generic(Requests(index, st))
		return index, ups, plugins.WriteJSON(w.Index, index)
	}()
	if err != nil {
		return nil, err
	}
	var avail []string
	for _, u := range ups {
		avail = append(avail, fmt.Sprintf("%s %s available", pystr.Str(u.Name), u.Newest))
	}
	if len(avail) == 0 {
		say("plugins: up to date")
	} else {
		say("plugins: " + strings.Join(avail, ", "))
	}
	return index, nil
}

// ------------------------------------------------------------------ the job

// Run runs one job (as root): its state file is written as it goes; it returns the final
// state. h nil is this machine's helper, w nil its files.
func Run(h *helper.Helper, w *Where, kind, pid, source, version, actor, commit string) map[string]any {
	if h == nil {
		h = helper.New()
	}
	if w == nil {
		w = DefaultWhere()
	}
	st := map[string]any{"running": true, "kind": kind, "id": pid, "started": time.Now().Unix(), "finished": 0,
		"error": "", "output": ""}
	WriteJob(st, w.Job)
	var lines []string
	tail := func() string { return pystr.Tail(strings.Join(lines, "\n"), OutputTail) }
	say := func(text string) {
		lines = append(lines, upgrade.StripANSI(text))
		st["output"] = tail()
		WriteJob(st, w.Job)
	}
	failed, err := func() (failed int, err error) {
		defer func() {
			if r := recover(); r != nil { // every failure ends the job with its reason
				err = fmt.Errorf("%v", r)
			}
		}()
		unlock, err := plugins.Locked(w.State, true)
		if err != nil {
			return 0, err
		}
		defer unlock()
		switch kind {
		case "check":
			_, err = Check(h, w, say)
		case "install":
			pst, rerr := plugins.ReadState(w.State)
			if rerr != nil {
				return 0, rerr
			}
			want := plugins.AsMap(pst["pending"][pid])
			failed, err = Install(h, w, source, pid, version, actor, say, pystr.Truthy(want["on"]), commit)
		case "update":
			failed, err = Update(h, w, pid, actor, say, version, commit)
		case "on", "off":
			failed, err = SetOn(h, w, pid, kind == "on", say)
		case "settings":
			failed, err = Resync(h, w, pid, say)
		case "remove":
			failed, err = Remove(h, w, pid, say)
		default:
			err = plugins.Errorf("unknown kind %s", kind)
		}
		return failed, err
	}()
	if err != nil {
		msg := pystr.Head(err.Error(), 1000)
		if msg == "" {
			msg = fmt.Sprintf("%T", err)
		}
		say("NOT OK: " + msg)
		st["error"] = msg
	} else if failed > 0 {
		st["error"] = fmt.Sprintf("%d step(s) didn't work; the NOT OK lines say which", failed)
	} else {
		st["error"] = ""
	}
	st["running"], st["finished"], st["output"] = false, time.Now().Unix(), tail()
	WriteJob(st, w.Job)
	return st
}

// Command is the job's command line for systemd-run: `<checkout>/bin/tinyguy pluginjob
// run ...` (every argument was checked against a strict pattern first).
func Command(kind, pid, source, version, commit, actor string) []string {
	return []string{filepath.Join(config.RepoRoot, "bin", "tinyguy"), "pluginjob", "run",
		"--kind", kind, "--id", pid, "--source", source, "--version", version, "--commit", commit, "--actor", actor}
}
