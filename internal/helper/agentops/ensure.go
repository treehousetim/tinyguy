package agentops

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/agentjob"
	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/dnsjob"
	"github.com/treehousetim/tinyguy/internal/foldertrust"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pluginapply"
	"github.com/treehousetim/tinyguy/internal/pluginjob"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/upgrade"
	"github.com/treehousetim/tinyguy/internal/users"
)

func init() {
	agentjob.Hooks.EnsurePersonAgents = EnsurePersonAgents
	agentjob.Hooks.CheckVersions = CheckVersions
	agentjob.Hooks.AutoUpdate = AutoUpdateAgents
}

// Seams the tests replace.
var (
	// Sleep waits between install attempts and while a prompt's screen settles.
	Sleep = time.Sleep
	// Clock is time.monotonic (a prompt's wait).
	Clock = func() float64 { return float64(time.Now().UnixNano()) / 1e9 }
	// Now is the time of day (seconds since 1970).
	Now = func() int64 { return time.Now().Unix() }
	// AccountExists is helper.AccountExists.
	AccountExists = helper.AccountExists
	// RunJob is agentjob.Run (auto_update_agents runs the job here).
	RunJob = agentjob.Run
	// StartUnit is agentjob.StartUnit.
	StartUnit = agentjob.StartUnit
)

// agentsState and agentsVersions are the helper's files, or their defaults.
func agentsState(h *helper.Helper) string {
	if h.AgentsState != "" {
		return h.AgentsState
	}
	return agentjob.State
}

func agentsVersions(h *helper.Helper) string {
	if h.AgentsVersions != "" {
		return h.AgentsVersions
	}
	return agents.VersionsPath
}

// fetcher is the helper's newest-version lookup (tests: a fake one).
func fetcher(h *helper.Helper) agents.Fetcher {
	switch f := h.FetchLatest.(type) {
	case agents.Fetcher:
		return f
	case func(*agents.Agent) (string, error):
		return f
	}
	return agents.FetchLatest
}

func home(h *helper.Helper, unix string) (string, error) { return h.Home(unix) }

// asUser is person.AsUser with these options.
func asUser(unix string, args []string, timeout time.Duration, env map[string]string) (person.Result, error) {
	return person.AsUser(unix, args, person.Opts{Timeout: timeout, ExtraEnv: env})
}

// lastLines is the last n lines of a command's output (stderr, or stdout when it wrote
// nothing), joined with " | ".
func lastLines(r person.Result, n int) string {
	text := r.Stderr
	if text == "" {
		text = r.Stdout
	}
	lines := pystr.SplitLines(pystr.Strip(text), false)
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

// lastLine is the last line of text, or "?", at most 200 characters.
func lastLine(text string) string {
	lines := pystr.SplitLines(pystr.Strip(text), false)
	if len(lines) == 0 {
		return "?"
	}
	return pystr.Head(lines[len(lines)-1], 200)
}

func installed(h *helper.Helper, unix, path string) (bool, error) {
	kinds, err := h.Kinds(unix, []string{path})
	if err != nil {
		return false, err
	}
	return len(kinds) > 0 && kinds[0] != "", nil
}

// ClaudeRemove is Claude Code turned off, as the person: Remote Control (it runs Claude)
// off for every copy, each agent terminal's Claude window closed, then the programs
// Claude's installer put in ~/.local (the claude link and the versions it points at).
// ~/.claude stays.
const ClaudeRemove = `
set -u
aw=$1
for unit in $(systemctl --user list-units --all --no-legend --plain 'tinyguy-rc@*.service' 2>/dev/null | awk '{print $1}'); do
  systemctl --user disable -q --now "$unit" 2>/dev/null || true
done
rm -rf "$HOME/.config/tinyguy/rc"
for s in $(tmux list-sessions -F '#{session_name}' 2>/dev/null | grep '^claude-'); do
  "$aw" stop "$s" claude 2>/dev/null || true
done
rm -f "$HOME/.local/bin/claude"
rm -rf "$HOME/.local/share/claude"
[ ! -e "$HOME/.local/bin/claude" ]
`

// ensureClaude is Claude Code in the person's own account (their own login later). The
// installer downloads; one retry covers a network hiccup, and a failure is logged with the
// installer's last words. Turned off: Remote Control off for each of their copies, Claude's
// windows closed, and its programs removed (ClaudeRemove); their settings and
// conversations (~/.claude) stay.
func ensureClaude(h *helper.Helper, unix, homeDir string, on bool) (string, error) {
	if h.DryRun {
		if on {
			return "Claude Code ready", nil
		}
		return "Claude Code removed", nil
	}
	if homeDir == "" {
		var err error
		if homeDir, err = home(h, unix); err != nil {
			return "", err
		}
	}
	claude := filepath.Join(homeDir, ".local", "bin", "claude")
	have, err := installed(h, unix, claude)
	if err != nil {
		return "", err
	}
	if !on {
		if !have {
			return "Claude Code not installed", nil
		}
		r, err := asUser(unix, []string{"bash", "-c", ClaudeRemove, "rm", filepath.Join(config.RepoRoot, "bin", "agent-window")},
			120*time.Second, nil)
		if err != nil {
			return "", err
		}
		if r.Code == 0 {
			return "removed Claude Code", nil
		}
		return "NOT OK: Claude Code wasn't removed", nil
	}
	if have {
		return "Claude Code already installed", nil
	}
	for attempt := 1; attempt <= 2; attempt++ {
		r, err := asUser(unix, []string{"bash", "-c", "curl -fsSL https://claude.ai/install.sh | bash"}, 600*time.Second, nil)
		if err != nil {
			return "", err
		}
		if r.Code == 0 {
			ok, err := installed(h, unix, claude)
			if err != nil {
				return "", err
			}
			if ok {
				return "installed Claude Code", nil
			}
		}
		slog.Warn(fmt.Sprintf("Claude Code install for %s failed (attempt %d): %s", unix, attempt, lastLines(r, 3)))
		Sleep(5 * time.Second)
	}
	return "Claude Code didn't install (the status check retries it)", nil
}

// ensureGrok is Grok Build in the person's own account, at version (default: the pinned
// one; xAI's installer, run as them); removed (its programs, not their settings) when it
// is turned off.
func ensureGrok(h *helper.Helper, unix string, on bool, version string) (string, error) {
	if version == "" {
		version = agents.Agents["grok"].Version
	}
	if !config.AgentVersionRE.MatchString(version) {
		return "", helper.Refused(pystr.Repr(version) + " isn't a version")
	}
	if h.DryRun {
		if on {
			return fmt.Sprintf("Grok Build %s ready", version), nil
		}
		return "Grok Build removed", nil
	}
	homeDir, err := home(h, unix)
	if err != nil {
		return "", err
	}
	grok := filepath.Join(homeDir, ".grok", "bin", "grok")
	have, err := installed(h, unix, grok)
	if err != nil {
		return "", err
	}
	if !on {
		if !have {
			return "Grok Build not installed", nil
		}
		r, err := asUser(unix, []string{"bash", "-c", agents.GrokRemove}, 60*time.Second, nil)
		if err != nil {
			return "", err
		}
		if r.Code == 0 {
			return "removed Grok Build", nil
		}
		return "NOT OK: Grok Build wasn't removed", nil
	}
	if have {
		r, err := asUser(unix, []string{grok, "--version"}, 30*time.Second, nil)
		if err != nil {
			return "", err
		}
		if agents.FindVersion(r.Stdout) == version {
			return fmt.Sprintf("Grok Build %s already installed", version), nil
		}
	}
	script, _ := agents.GrokInstallScript(version)
	r, err := asUser(unix, []string{"bash", "-c", script}, 600*time.Second, nil)
	if err != nil {
		return "", err
	}
	if r.Code == 0 {
		ok, err := installed(h, unix, grok)
		if err != nil {
			return "", err
		}
		if ok {
			return fmt.Sprintf("installed Grok Build %s", version), nil
		}
	}
	slog.Warn(fmt.Sprintf("Grok Build install for %s failed: %s", unix, lastLines(r, 3)))
	return "NOT OK: Grok Build didn't install", nil
}

// ensureAgy is Antigravity CLI in the person's own account, at version or newer (default:
// the pinned one). Google's installer, run as them, installs the newest published release
// and takes no version; an installed agy older than version is brought up with `agy
// update` (also the newest). Removed (agy and the PATH lines its installer wrote, not
// their settings or sign-in) when it is turned off.
func ensureAgy(h *helper.Helper, unix string, on bool, version string) (string, error) {
	a := agents.Agents["agy"]
	if version == "" {
		version = a.Version
	}
	if !config.AgentVersionRE.MatchString(version) {
		return "", helper.Refused(pystr.Repr(version) + " isn't a version")
	}
	if h.DryRun {
		if on {
			return fmt.Sprintf("%s %s or newer ready", a.Label, version), nil
		}
		return a.Label + " removed", nil
	}
	homeDir, err := home(h, unix)
	if err != nil {
		return "", err
	}
	agy := filepath.Join(homeDir, ".local", "bin", "agy")
	env := a.EnvMap() // its own updater stays off while Tiny Guy runs it

	current := func() (string, error) {
		ok, err := installed(h, unix, agy)
		if err != nil || !ok {
			return "", err
		}
		r, err := asUser(unix, []string{agy, "--version"}, 60*time.Second, env)
		if person.IsTimeout(err) {
			return "?", nil
		}
		if err != nil {
			return "", err
		}
		if v := agents.FindVersion(r.Stdout); v != "" {
			return v, nil
		}
		return "?", nil
	}

	have, err := current()
	if err != nil {
		return "", err
	}
	if !on {
		if have == "" {
			return a.Label + " not installed", nil
		}
		r, err := asUser(unix, []string{"bash", "-c", agents.AgyRemove}, 60*time.Second, nil)
		if err != nil {
			return "", err
		}
		if r.Code == 0 {
			return "removed " + a.Label, nil
		}
		return "NOT OK: " + a.Label + " wasn't removed", nil
	}
	if have != "" && have != "?" && !agents.Newer(version, have) {
		return fmt.Sprintf("%s %s already installed", a.Label, have), nil
	}
	var r person.Result
	what := "installed"
	if have != "" {
		r, err = asUser(unix, []string{agy, "update"}, 900*time.Second, env)
		what = "updated"
	} else {
		r, err = asUser(unix, []string{"bash", "-c", agents.AgyInstallScript()}, 900*time.Second, env)
	}
	if err != nil {
		return "", err
	}
	now, err := current()
	if err != nil {
		return "", err
	}
	if r.Code == 0 && now != "" && now != "?" && !agents.Newer(version, now) {
		return fmt.Sprintf("%s %s %s", what, a.Label, now), nil
	}
	slog.Warn(fmt.Sprintf("%s %s for %s failed: %s", a.Label, what, unix, lastLines(r, 3)))
	if now != "" && now != "?" {
		return fmt.Sprintf("NOT OK: %s is at %s, older than %s", a.Label, now, version), nil
	}
	return "NOT OK: " + a.Label + " didn't install", nil
}

// SyncPlugins is sync_plugins: their turned-on plugins' files (skills and commands for each
// turned-on agent) written, and those of plugins turned off removed: as them, in their home
// folder (internal/pluginapply).
func SyncPlugins(h *helper.Helper, u *users.User, c *config.Config) ([]string, error) {
	w := pluginjob.WhereOf(h)
	st, err := plugins.ReadState(w.State)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		plan, err := pluginapply.PersonPlan(c, st, u.Login, w.Root, "")
		if err != nil {
			return nil, err
		}
		return []string{fmt.Sprintf("plugin files: %d plugin(s)", len(plan))}, nil
	}
	homeDir, err := home(h, u.Unix)
	if err != nil {
		return nil, err
	}
	return pluginapply.SyncPerson(u.Unix, homeDir, u.Login, c, st, w.Root, "")
}

// SyncUpdateSettings is sync_update_settings: each turned-on agent's own update check
// turned off in their settings files, and what Tiny Guy wrote for the turned-off ones
// removed: as them (agents.u_update_settings).
func SyncUpdateSettings(h *helper.Helper, u *users.User, c *config.Config) (string, error) {
	on := []string{}
	for _, a := range agents.TurnedOn(c) {
		if _, ok := agents.UpdateSettings[a.ID]; ok {
			on = append(on, a.ID)
		}
	}
	if h.DryRun {
		names := strings.Join(on, ", ")
		if names == "" {
			names = "none"
		}
		return "agents' own update checks: turned off for " + names, nil
	}
	homeDir, err := home(h, u.Unix)
	if err != nil {
		return "", err
	}
	res, err := person.Call[agents.Changes](u.Unix, "agents.u_update_settings", 30*time.Second, homeDir, on)
	if err != nil {
		return "", err
	}
	tilde := func(fs []string) string {
		out := make([]string, len(fs))
		for i, f := range fs {
			out[i] = "~/" + f
		}
		return strings.Join(out, ", ")
	}
	var parts []string
	if len(res.Written) > 0 {
		parts = append(parts, "turned off in "+tilde(res.Written))
	}
	if len(res.Removed) > 0 {
		parts = append(parts, "Tiny Guy's settings removed from "+tilde(res.Removed))
	}
	if len(res.Kept) > 0 {
		parts = append(parts, "left "+tilde(res.Kept)+" as it is")
	}
	if len(parts) == 0 {
		return "agents' own update checks: up to date", nil
	}
	return "agents' own update checks: " + strings.Join(parts, "; "), nil
}

// FolderTrust is folder_trust: the turned-on agents' folder trust (Claude Code, Codex CLI,
// Grok Build) recorded for their copies and groups that qualify (internal/foldertrust), as
// them, in their home folder. names (nil = all): only these copies and groups. One line
// for the output.
func FolderTrust(h *helper.Helper, unix string, c *config.Config, names []string) (string, error) {
	ags := foldertrust.AgentsOn(c)
	if len(ags) == 0 {
		return "folder trust: no turned-on agent keeps one", nil
	}
	l, err := h.List(unix)
	if r, ok := refused.As(err); ok {
		return "NOT OK: folder trust: " + r.Msg, nil
	}
	if err != nil {
		return "", err
	}
	want := foldertrust.Folders(c, l, names)
	if h.DryRun {
		labels := make([]string, len(ags))
		for i, a := range ags {
			labels[i] = foldertrust.Labels[a]
		}
		return fmt.Sprintf("folder trust: %d folder(s) for %s", len(want), strings.Join(labels, ", ")), nil
	}
	homeDir, err := home(h, unix)
	if err != nil {
		return "", err
	}
	res, err := person.Call[foldertrust.Result](unix, "foldertrust.u_trust", 60*time.Second, homeDir, want, ags)
	if err != nil {
		var pe *person.Error
		if _, ok := refused.As(err); ok || errors.As(err, &pe) {
			return "NOT OK: folder trust: " + err.Error(), nil
		}
		return "", err
	}
	if len(res.Kept) > 0 {
		return "NOT OK: " + foldertrust.Summary(res), nil
	}
	return foldertrust.Summary(res), nil
}

// AgentsPeopleVersions is agents_people_versions: {login: {agent: version}} for the agents
// installed per person (Claude Code, and Grok Build and Antigravity CLI when they are on):
// each one's --version, run as the person (with the agent's own environment, Agent.Env).
// "" where it isn't installed or didn't answer.
func AgentsPeopleVersions(h *helper.Helper, c *config.Config) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	if h.DryRun {
		return out, nil
	}
	reg, err := h.Registry()
	if err != nil {
		return nil, err
	}
	for _, u := range reg.Users {
		if u.Status != "active" || !AccountExists(u.Unix) {
			continue
		}
		homeDir, err := home(h, u.Unix)
		if err != nil {
			return nil, err
		}
		var ids, progs []string
		for _, x := range []struct{ id, rel string }{{"claude", ".local/bin/claude"}, {"grok", ".grok/bin/grok"},
			{"agy", ".local/bin/agy"}} {
			if c.Agents.On(x.id) {
				ids = append(ids, x.id)
				progs = append(progs, filepath.Join(homeDir, x.rel))
			}
		}
		kinds, err := h.Kinds(u.Unix, progs)
		if err != nil {
			return nil, err
		}
		got := map[string]string{}
		for i, id := range ids {
			if i >= len(kinds) || kinds[i] != "file" {
				got[id] = ""
				continue
			}
			r, err := asUser(u.Unix, []string{progs[i], "--version"}, 30*time.Second, agents.Agents[id].EnvMap())
			if person.IsTimeout(err) {
				got[id] = ""
				continue
			}
			if err != nil {
				return nil, err
			}
			got[id] = agents.FindVersion(r.Stdout)
		}
		out[u.Login] = got
	}
	return out, nil
}

// CheckVersions is agents.CheckVersions with this helper's people, fetcher and file.
func CheckVersions(h *helper.Helper, c *config.Config) (agents.VersionCheck, error) {
	return agents.CheckVersions(func(c *config.Config) (map[string]map[string]string, error) {
		return AgentsPeopleVersions(h, c)
	}, c, fetcher(h), agentsVersions(h), "")
}

// agentsNotBusy refuses while an upgrade, a DNS change, the agents job or the plugins job
// is running.
func agentsNotBusy(h *helper.Helper) error {
	if !h.DryRun && (upgrade.Running() || dnsjob.Running(h.DNSState, nil)) {
		return helper.Refused("an upgrade or a DNS change is running; try again when it has finished")
	}
	var active func() bool
	if h.DryRun {
		active = func() bool { return true }
	}
	if agentjob.Running(agentsState(h), active) {
		return helper.Refused("the agents are being installed; try again when that has finished")
	}
	if pluginjob.Running(pluginjob.WhereOf(h).Job, active) {
		return helper.Refused("plugins are being changed; try again when that has finished")
	}
	return nil
}
