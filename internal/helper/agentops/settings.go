package agentops

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/treehousetim/tinyguy/internal/agentjob"
	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dnsjob"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/upgrade"
)

func init() {
	helper.Register("agents_get", helper.ReadOnly, opAgentsGet)
	helper.Register("agents_set", helper.Changes, opAgentsSet)
	helper.Register("agents_check", helper.Changes, opAgentsCheck)
	helper.Register("agents_update", helper.Changes, opAgentsUpdate)
}

// orderedDict is a decoded JSON object as an Ordered (its keys sorted: Go's map has no
// order), for merging into an answer.
func orderedDict(d map[string]any) *pyjson.Ordered {
	o := pyjson.NewOrdered()
	keys := make([]string, 0, len(d))
	for k := range d {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		o.Set(k, d[k])
	}
	return o
}

// guideText is the agents' page about this machine without the comment at its top.
func guideText() string {
	_, text, _ := strings.Cut(agents.Guide, "-->\n")
	return text
}

func opAgentsGet(h *helper.Helper, req helper.Request) (any, error) {
	if _, err := h.Admin(req); err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	out := []any{}
	for _, a := range agents.All() {
		d := agents.Public(a, c.Agents.On(a.ID))
		d.Set("wanted", agents.Wanted(a, c))
		d.Set("chosen", c.Agents.Version(a.ID))
		d.Set("own_update_setting", agents.UpdateSettings[a.ID])
		if a.Install == "machine" {
			v := ""
			if !h.DryRun {
				v = agents.NpmInstalledVersion(a, "")
			}
			d.Set("installed", v)
		}
		out = append(out, d)
	}
	legacy := append([]string{}, c.Agents.Legacy...)
	busy := false
	if !h.DryRun {
		busy = upgrade.Running() || dnsjob.Running(h.DNSState, nil)
	}
	return helper.Ok("agents", out, "auto_update", c.Agents.AutoUpdate, "legacy_keys", legacy,
		"guide", c.Agents.Switch("guide"), "guide_text", guideText(), "guide_foreign", !h.DryRun && agents.GuideForeign(),
		"versions", agents.ReadVersions(agentsVersions(h)),
		"job", agentjob.ReadState(agentsState(h)),
		"busy", busy), nil
}

// shown is the settings as the audit record shows them: key=value for each, "" left out.
func shown(a config.AgentsConfig) string {
	var parts []string
	for _, k := range config.AgentsOrder {
		v := "false"
		if a.Switch(k) {
			v = "true"
		}
		parts = append(parts, k+"="+v)
	}
	for _, id := range config.AgentIDs {
		if v := a.Version(id); v != "" {
			parts = append(parts, id+"_version="+v)
		}
	}
	return strings.Join(parts, " ")
}

// saveAgents is _save_agents: [agents] in the machine's config: change(old) -> the new one.
// The previous file is kept as config.toml.bak, as upgrade_settings does. Audited as
// "agents <what> ...". Under the config lock.
func saveAgents(h *helper.Helper, change func(config.AgentsConfig) config.AgentsConfig, actor, what string) (config.AgentsConfig, bool, error) {
	var want config.AgentsConfig
	var changed bool
	_, err := h.WithConfigLock(func() (any, error) {
		path := h.ConfigPath()
		if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
			return nil, helper.Refusedf("this machine has no %s; run install.sh once first", path)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		oldConf := string(b)
		var old *config.AgentsConfig
		if raw, err := config.LoadsTOML(oldConf); err == nil {
			if a, err := config.ParseAgents(raw["agents"]); err == nil {
				old = &a
			}
		}
		base := config.DefaultAgents()
		if old != nil {
			base = *old
		}
		want = change(base)
		newConf, err := config.ReplaceTable(oldConf, "agents", config.AgentsTOML(want))
		if err == nil {
			var raw map[string]any
			if raw, err = config.LoadsTOML(newConf); err == nil {
				_, err = config.ParseAgents(raw["agents"])
			}
		}
		if err != nil {
			return nil, helper.Refusedf("%s: %s", path, err)
		}
		changed = newConf != oldConf
		if h.DNSWrites && changed {
			if err := helper.WriteRootFile(path+".bak", oldConf, 0o600); err != nil {
				return nil, err
			}
			if err := helper.WriteRootFile(path, newConf, 0o644); err != nil {
				return nil, err
			}
		}
		was := "unreadable"
		if old != nil {
			was = shown(*old)
		}
		audit.Log("agents", fmt.Sprintf("%s %s (was %s)", what, shown(want), was), actor)
		return nil, nil
	})
	return want, changed, err
}

// startAgentJob is the background job (internal/agentjob) as its own transient unit.
func startAgentJob(h *helper.Helper, actor, kind string) error {
	if h.DryRun {
		return nil
	}
	if why := StartUnit(kind, agentsState(h)); why != "" {
		return helper.Refused("saved, but installing didn't start: " + why)
	}
	audit.Log("agents", kind+" start", actor)
	return nil
}

// opAgentsSet is [agents] in the machine's config, then the background job that applies
// it. The chosen versions stay; auto_update, claude and guide stay when the request doesn't name
// them.
func opAgentsSet(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	vals := map[string]any{}
	for _, k := range config.AgentsOrder {
		if (k != "auto_update" && k != "claude" && k != "guide") || req[k] != nil {
			vals[k] = req[k]
		}
	}
	if _, err := config.ParseAgents(vals); err != nil {
		return nil, helper.Refused(err.Error())
	}
	if err := agentsNotBusy(h); err != nil {
		return nil, err
	}
	want, changed, err := saveAgents(h, func(old config.AgentsConfig) config.AgentsConfig {
		for k, v := range vals {
			old.SetSwitch(k, v.(bool))
		}
		return old
	}, actor, "set")
	if err != nil {
		return nil, err
	}
	if err := startAgentJob(h, actor, "apply"); err != nil {
		return nil, err
	}
	out := helper.Ok()
	for _, k := range config.AgentsOrder {
		out.Set(k, want.Switch(k))
	}
	out.Set("changed", changed)
	return out, nil
}

// opAgentsCheck is each agent's installed and newest published version, now.
func opAgentsCheck(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		out := helper.Ok()
		d := orderedDict(agents.ReadVersions(agentsVersions(h)))
		for _, k := range d.Keys() {
			v, _ := d.Get(k)
			out.Set(k, v)
		}
		return out, nil
	}
	st, err := CheckVersions(h, c)
	if err != nil {
		return nil, err
	}
	var parts []string
	for _, id := range agents.Order {
		if d := st.Agents[id]; d != nil && d.On {
			latest := d.Latest
			if latest == "" {
				latest = "?"
			}
			parts = append(parts, id+"="+latest)
		}
	}
	audit.Log("agents", "check "+strings.Join(parts, " "), actor)
	return helper.Ok("checked", st.Checked, "auto_update", st.AutoUpdate, "agents", agentsOrdered(st)), nil
}

func agentsOrdered(st agents.VersionCheck) *pyjson.Ordered {
	o := pyjson.NewOrdered()
	for _, id := range agents.Order {
		if d, ok := st.Agents[id]; ok {
			o.Set(id, d)
		}
	}
	return o
}

// textOrEmpty is the Python's `req.get(k) or ""` with the isinstance(str) check after it.
func textOrEmpty(v any) (string, bool) {
	if !pystr.Truthy(v) {
		return "", true
	}
	s, ok := v.(string)
	return s, ok
}

// opAgentsUpdate installs a version (or the newest published one) of one turned-on agent,
// or of each turned-on one: [agents] <agent>_version in the config, then the background
// job. A version older than the one this release of Tiny Guy pins is refused (the newer of
// the two is what gets installed).
func opAgentsUpdate(h *helper.Helper, req helper.Request) (any, error) {
	actor, err := h.Admin(req)
	if err != nil {
		return nil, err
	}
	agent, ok1 := textOrEmpty(req["agent"])
	version, ok2 := textOrEmpty(req["version"])
	if !ok1 || !ok2 {
		return nil, helper.Refused("agent and version are text")
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	var ids []string
	if agent != "" {
		if agent == "claude" {
			return nil, helper.Refused("Claude Code updates itself, for each person")
		}
		known := false
		for _, i := range agents.Optional {
			known = known || i == agent
		}
		if !known {
			return nil, helper.Refused("that isn't a coding agent Tiny Guy knows")
		}
		if !c.Agents.On(agent) {
			return nil, helper.Refused(agents.Agents[agent].Label + " isn't turned on")
		}
		ids = []string{agent}
	} else {
		if version != "" {
			return nil, helper.Refused("a version goes with one agent")
		}
		for _, i := range agents.Optional {
			if c.Agents.On(i) {
				ids = append(ids, i)
			}
		}
		if len(ids) == 0 {
			return nil, helper.Refused("no agent besides Claude Code is turned on")
		}
	}
	if version != "" && !config.AgentVersionRE.MatchString(version) {
		return nil, helper.Refused("that isn't a version (for example 1.2.3)")
	}
	if version != "" && !agents.Agents[agent].Exact {
		return nil, helper.Refused(agents.Agents[agent].Label + "'s installer installs only the newest version: " +
			"Update installs it")
	}
	if err := agentsNotBusy(h); err != nil {
		return nil, err
	}
	targets := pyjson.NewOrdered()
	notes := []string{}
	fetch := fetcher(h)
	for _, i := range ids {
		a := agents.Agents[i]
		v := version
		if v == "" {
			var err error
			if v, err = fetch(a); err != nil {
				return nil, helper.Refused(fmt.Sprintf("couldn't read %s's newest version: %s", a.Label, pystr.Head(err.Error(), 200)))
			}
		}
		if agents.Newer(a.Version, v) {
			if version != "" {
				return nil, helper.Refused(fmt.Sprintf("%s is older than %s, the version this release of Tiny Guy installs "+
					"(the newer of the two is installed)", v, a.Version))
			}
			notes = append(notes, fmt.Sprintf("%s: the newest published version, %s, is older than %s; %s stays",
				a.Label, v, a.Version, a.Version))
			continue
		}
		targets.Set(i, v)
	}
	if targets.Len() == 0 {
		return helper.Ok("versions", pyjson.NewOrdered(), "notes", notes, "changed", false), nil
	}
	_, changed, err := saveAgents(h, withVersions(targets), actor, "update")
	if err != nil {
		return nil, err
	}
	if err := startAgentJob(h, actor, "update"); err != nil {
		return nil, err
	}
	return helper.Ok("versions", targets, "notes", notes, "changed", changed), nil
}

func withVersions(targets *pyjson.Ordered) func(config.AgentsConfig) config.AgentsConfig {
	return func(old config.AgentsConfig) config.AgentsConfig {
		for _, i := range targets.Keys() {
			v, _ := targets.Get(i)
			old.SetVersion(i, v.(string))
		}
		return old
	}
}

// AutoUpdateAgents is auto_update_agents, the daily check's step with [agents] auto_update
// = true: record the newest published version of each agent that has a newer one (from
// st, a CheckVersions result), then run the job here (the timer's own process). nil when
// there is nothing to install, or something else is running.
func AutoUpdateAgents(h *helper.Helper, st agents.VersionCheck, say func(string)) (*agentjob.Job, error) {
	targets := pyjson.NewOrdered()
	for _, i := range agents.UpdatesAvailable(st) {
		if v := st.Agents[i].Latest; config.AgentVersionRE.MatchString(v) {
			targets.Set(i, v)
		}
	}
	if targets.Len() == 0 {
		say("agents: no newer versions")
		return nil, nil
	}
	if err := agentsNotBusy(h); err != nil {
		say("agents: not updated: " + err.Error())
		return nil, nil
	}
	actor := "daily check (auto_update)"
	if _, _, err := saveAgents(h, withVersions(targets), actor, "update"); err != nil {
		return nil, err
	}
	var parts []string
	for _, i := range targets.Keys() {
		v, _ := targets.Get(i)
		parts = append(parts, fmt.Sprintf("%s=%s", i, v))
	}
	audit.Log("agents", "update start "+strings.Join(parts, " "), actor)
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	return RunJob(h, c, agentsState(h), "auto", true)
}
