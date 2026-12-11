package agents

// The coding agents a person can run in a copy's agent terminal, and the files Tiny Guy
// installs for them.
//
// Each one is turned on or off in [agents] in /etc/tinyguy/config.toml (the Settings page's
// Agents tab); none is required. Claude Code is on unless `claude = false`, the others are
// off unless turned on. Claude Code is installed per person (the root helper's
// ensure_claude) and updates itself; Codex CLI is installed for the whole machine with npm,
// as root; Antigravity CLI and Grok Build are installed per person, as the person, with
// Google's and xAI's installer scripts. An agent turned off is removed (its programs, not
// the person's settings); Claude Code's Remote Control goes off with it.
//
// Which version of each: the one pinned below, or the one an admin chose with the Agents
// tab's Update (`[agents] codex_version = "0.175.0"`), whichever is newer (Wanted). So a
// later Tiny Guy release with an older pin leaves a machine on the version its admin chose,
// and one with a newer pin moves it up. Antigravity CLI's installer always installs the
// newest published version (it takes no version), so for it the wanted version is the
// lowest one Tiny Guy accepts: a person's older agy is brought up with `agy update`, which
// also installs the newest.
//
// Versions: CheckVersions (the daily timer, through upgrade auto, and the Agents tab's
// Check now) writes /var/lib/tinyguy/agents-versions.json (mode 644, no secrets): each
// agent's installed version (each person's, for Claude Code, Antigravity CLI and Grok
// Build) and the newest published one, from the source each one's own installer reads
// (LatestURLs).
//
// Each agent's own update check is turned off for each person while the agent is on
// (UpdateSettings), because Tiny Guy installs their versions: Codex CLI's
// check_for_update_on_startup in ~/.codex/config.toml, Grok Build's [cli] auto_update in
// ~/.grok/config.toml. They are merged into the person's file, as the person, and recorded
// (a marker comment above each line), so turning the agent off removes exactly those
// settings. Antigravity CLI has no settings key for it: its windows (and its sign-in window)
// get AGY_CLI_DISABLE_AUTO_UPDATE=true in their environment (Agent.Env). Claude Code's own
// updater is left as it is.
//
// A copy's (or group's) agent terminal is its tmux session, claude-<name>, with one window
// per agent, named by the agent's id (bin/agent-window, bin/claude-shell).
//
// Plugins give the agents skills and slash commands (a plugin's agent_files,
// internal/pluginapply). Where each agent keeps them is PluginFiles. Every file written for
// a plugin carries its marker (tinyguy:<plugin id>), so turning the plugin (or an agent)
// off removes exactly those files (USyncMarked). They are written in the person's home
// folder, as the person (run as them), never in a repository.
//
//	tinyguy agents check <agent>     is it known and turned on (bin/claude-term)
//	tinyguy agents command <agent>   its window's command, one word per line
//	tinyguy agents signin <agent>    the shell command for its sign-in window
//	tinyguy agents machine [--check] install / remove the machine-wide ones (root)

import (
	"os"
	"path/filepath"
	"regexp"

	"github.com/treehousetim/tinyguy/internal/config"
)

// Agent is one coding agent Tiny Guy knows.
type Agent struct {
	ID         string
	Label      string
	Command    []string // the window's command (bin/claude-shell runs it)
	Install    string   // "person" (in the person's home) or "machine" (npm, as root)
	Package    string   // npm package (machine) or "" (person)
	Version    string   // the pinned version ("" for Claude Code: its own updater)
	Signin     string   // the sign-in command, typed in the person's home terminal
	SigninNote string   // what the sign-in asks for
	Needs      string   // what a person needs to use it
	Creds      []string // files under ~ whose presence means "signed in"
	// KeyFiles: (file under ~, variable): an API key set there.
	KeyFiles      [][2]string
	Instructions  string // its instructions file under ~
	RemoteControl bool
	Untested      bool        // not yet used with real accounts
	Env           [][2]string // set in its window (and its sign-in window)
	Exact         bool        // its installer installs a version it is given (false: only the newest)
	FullLabel     string      // the label with what it is, where that helps (the Agents tab); "" = Label
}

// Order is the agents' ids, Claude Code first.
var Order = []string{"claude", "codex", "grok", "agy"}

// Agents is every agent by id (Order gives their order).
var Agents = map[string]*Agent{
	"claude": {ID: "claude", Label: "Claude Code", Command: []string{"claude"}, Install: "person",
		Signin: "claude", SigninNote: "In Claude, type /login and follow the link.",
		Needs: "A Claude subscription (Pro or Max) or an Anthropic Console account.",
		Creds: []string{".claude/.credentials.json"}, Instructions: ".claude/CLAUDE.md", RemoteControl: true,
		Exact: true},
	"codex": {ID: "codex", Label: "Codex CLI", Command: []string{"codex"}, Install: "machine",
		Package: "@openai/codex", Version: "0.174.0",
		Signin: "codex login --device-auth", SigninNote: "Open the link it prints and enter the code it shows.",
		Needs: "A ChatGPT plan that includes Codex, or an OpenAI API key.",
		Creds: []string{".codex/auth.json"}, Instructions: ".codex/AGENTS.md", Untested: true, Exact: true},
	// used with real accounts
	"grok": {ID: "grok", Label: "Grok Build", Command: []string{"grok"}, Install: "person", Version: "1.0.104",
		Signin: "grok login --device-auth", SigninNote: "Open the link it prints and enter the code it shows.",
		Needs: "An xAI account with Grok Build access, or an xAI API key.",
		Creds: []string{".grok/auth.json"}, KeyFiles: [][2]string{{".grok/config.toml", "api_key"}},
		Instructions: ".grok/AGENTS.md", Exact: true},
	// Antigravity CLI keeps its sign-in in the system keyring when one answers over D-Bus,
	// and otherwise in ~/.gemini/antigravity-cli/antigravity-oauth-token; its windows set
	// AGY_CLI_FORCE_FILE_TOKEN_STORAGE so it is always that file, which USignedIn reads.
	"agy": {ID: "agy", Label: "agy", Command: []string{"agy"}, Install: "person", Version: "1.5.25",
		Signin: "agy", SigninNote: "Choose Google OAuth; open the link it prints, sign in, and paste the code it shows back here.",
		Needs: "A Google account (Google AI Pro and Ultra included), or a Google Cloud project.",
		Creds: []string{".gemini/antigravity-cli/antigravity-oauth-token"}, Instructions: ".gemini/AGENTS.md",
		Env:   [][2]string{{"AGY_CLI_DISABLE_AUTO_UPDATE", "true"}, {"AGY_CLI_FORCE_FILE_TOKEN_STORAGE", "true"}},
		Exact: false, FullLabel: "agy (Antigravity CLI)"},
}

// PersonPrograms is each agent installed per person: its program, under the person's home
// folder (Codex CLI is the machine's: NpmProgram).
var PersonPrograms = map[string]string{"claude": ".local/bin/claude", "grok": ".grok/bin/grok", "agy": ".local/bin/agy"}

// Optional is the agents besides Claude Code (the ones with a chosen version).
var Optional = []string{"codex", "grok", "agy"}

// IDRE is an agent id's form.
var IDRE = regexp.MustCompile(`^[a-z]{1,20}$`)

const (
	GrokInstaller = "https://x.ai/cli/install.sh"
	AgyInstaller  = "https://antigravity.google/cli/install.sh"
	// AgyManifest is the release manifest Antigravity CLI's installer reads
	// ($DOWNLOAD_BASE_URL/manifests/<platform>.json in antigravity.google/cli/install.sh):
	// {"version", "url", "sha512"}.
	AgyManifest = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json"
)

// RetiredNPM is npm packages of agents earlier releases installed for the whole machine:
// removed by Machine (setup/base.sh) whenever they are there. Gemini CLI doesn't serve
// personal Google accounts since June 18, 2026; agy (Antigravity CLI) is installed in its
// place.
var RetiredNPM = []string{"@google/gemini-cli"}

// NPMPrefix is npm's --prefix for the machine-wide agents.
var NPMPrefix = envOr("TINYGUY_NPM_PREFIX", "/usr/local")

// VersionsPath is the version check's file.
var VersionsPath = envOr("TINYGUY_AGENTS_VERSIONS", "/var/lib/tinyguy/agents-versions.json")

// VersionRE is an agent's version (config.AgentVersionRE).
var VersionRE = config.AgentVersionRE

// LatestURLs is where each agent's newest published version is read: the source its own
// installer uses. npm's registry for Codex CLI; the file Claude Code's installer
// (claude.ai/install.sh) reads; the channel file Grok Build's installer
// (x.ai/cli/install.sh) reads, then its fallback host; the release manifest Antigravity
// CLI's installer reads (JSON).
var LatestURLs = map[string][]string{
	"claude": {"https://downloads.claude.ai/claude-code-releases/latest"},
	"codex":  {"https://registry.npmjs.org/@openai/codex/latest"},
	"grok":   {"https://x.ai/cli/stable", "https://storage.googleapis.com/grok-build-public-artifacts/cli/stable"},
	"agy":    {AgyManifest},
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// Get is the agent called id.
func Get(id string) (*Agent, bool) {
	a, ok := Agents[id]
	return a, ok
}

// All is every agent, in Order.
func All() []*Agent {
	out := make([]*Agent, len(Order))
	for i, id := range Order {
		out[i] = Agents[id]
	}
	return out
}

// NpmProgram is a machine-wide agent's program (npm's bin folder). prefix "" = NPMPrefix.
func NpmProgram(a *Agent, prefix string) string {
	if prefix == "" {
		prefix = NPMPrefix
	}
	return filepath.Join(prefix, "bin", a.Command[0])
}

// TurnedOn is the agents turned on on this machine, Claude Code first.
func TurnedOn(c *config.Config) []*Agent {
	var out []*Agent
	for _, a := range All() {
		if c.Agents.On(a.ID) {
			out = append(out, a)
		}
	}
	return out
}

// DisplayLabel is FullLabel, or Label when there is none.
func (a *Agent) DisplayLabel() string {
	if a.FullLabel != "" {
		return a.FullLabel
	}
	return a.Label
}

// EnvMap is Env as a map (an agent's own environment for a command).
func (a *Agent) EnvMap() map[string]string {
	m := map[string]string{}
	for _, kv := range a.Env {
		m[kv[0]] = kv[1]
	}
	return m
}
