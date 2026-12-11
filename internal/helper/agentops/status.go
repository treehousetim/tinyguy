package agentops

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/agentjob"
	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/users"
)

func init() {
	helper.Register("agents_status", helper.ReadOnly, opAgentsStatus)
	helper.Register("agents_session", helper.ReadOnly, opAgentsSession)
	helper.Register("agents_close", helper.Changes, opAgentsClose)
	helper.Register("agents_signin_link", helper.ReadOnly, opAgentsSigninLink)
}

// opAgentsStatus is their turned-on agents, each installed for them or not, and signed in
// or not: checked as them. installing: the agents job (Save on the Agents tab) is running.
func opAgentsStatus(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	on := agents.TurnedOn(c)
	signed := map[string]bool{}
	if !h.DryRun {
		homeDir, err := home(h, u.Unix)
		if err != nil {
			return nil, err
		}
		ids := make([]string, len(on))
		for i, a := range on {
			ids[i] = a.ID
		}
		if signed, err = person.Call[map[string]bool](u.Unix, "agents.u_signed_in", 30*time.Second, homeDir, ids); err != nil {
			return nil, err
		}
	}
	installed, err := AgentsInstalled(h, u, on)
	if err != nil {
		return nil, err
	}
	job := !h.DryRun && agentjob.Running(agentsState(h), nil)
	list := []any{}
	for _, a := range on {
		inst, ok := installed[a.ID]
		if !ok {
			inst = true
		}
		list = append(list, pyjson.NewOrdered("id", a.ID, "label", a.Label, "signed_in", signed[a.ID],
			"installed", inst, "untested", a.Untested, "needs", a.Needs))
	}
	return helper.Ok("installing", job, "agents", list), nil
}

// AgentsInstalled is _agents_installed: {agent id: installed} for these agents: a person's
// own program in their home (checked as them), or the machine's npm install.
func AgentsInstalled(h *helper.Helper, u *users.User, on []*agents.Agent) (map[string]bool, error) {
	out := map[string]bool{}
	if h.DryRun {
		for _, a := range on {
			out[a.ID] = true
		}
		return out, nil
	}
	homeDir, err := home(h, u.Unix)
	if err != nil {
		return nil, err
	}
	var mine, paths []string
	for _, a := range on {
		if rel, ok := agents.PersonPrograms[a.ID]; ok {
			mine = append(mine, a.ID)
			paths = append(paths, filepath.Join(homeDir, rel))
		}
	}
	kinds, err := h.Kinds(u.Unix, paths)
	if err != nil {
		return nil, err
	}
	for i, id := range mine {
		out[id] = i < len(kinds) && kinds[i] == "file"
	}
	for _, a := range on {
		if a.Install == "machine" {
			_, err := os.Stat(agents.NpmProgram(a, ""))
			out[a.ID] = err == nil
		}
	}
	return out, nil
}

// agentSession is the person and the agent terminal (tmux session) a request names.
func agentSession(h *helper.Helper, req helper.Request) (*users.User, lists.Session, string, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, lists.Session{}, "", err
	}
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, lists.Session{}, "", err
	}
	s, err := l.SessionFor(req.Str("name"))
	if err != nil {
		return nil, lists.Session{}, "", helper.Refused("no such project or group")
	}
	return u, s, config.TmuxSession(s.Name()), nil
}

var agentNameRE = regexp.MustCompile(`^[a-z]{1,20}$`)
var signinWindowRE = regexp.MustCompile(`^signin-([a-z]{1,20})$`)

// opAgentsSigninLink is the link an agent's sign-in window shows (the newest https link on
// its screen, joined again where it was wrapped), so the dashboard can offer it whole, with
// Open and Copy. Read as the person, from their own tmux session (home, window
// signin-<agent>). With no agent: the sign-in window My terminal shows (home's current
// window, when it is a signin-<agent> window), so My terminal offers the link too. Answers
// the agent read.
func opAgentsSigninLink(h *helper.Helper, req helper.Request) (any, error) {
	u, err := h.Active(req)
	if err != nil {
		return nil, err
	}
	agent := req.Str("agent")
	if agent != "" && !agentNameRE.MatchString(agent) {
		return nil, helper.Refused("no such agent")
	}
	if h.DryRun {
		return helper.Ok("agent", agent, "link", ""), nil
	}
	if agent == "" {
		w, err := asUser(u.Unix, []string{"tmux", "list-windows", "-t", "=home", "-F", "#{window_active} #{window_name}"},
			10*time.Second, nil)
		if err != nil {
			return nil, err
		}
		var current []string
		if w.Code == 0 {
			for _, ln := range pystr.SplitLines(w.Stdout, false) {
				if strings.HasPrefix(ln, "1 ") {
					current = append(current, ln[2:])
				}
			}
		}
		var m []string
		if len(current) > 0 {
			m = signinWindowRE.FindStringSubmatch(current[0])
		}
		if m == nil {
			return helper.Ok("agent", "", "link", ""), nil
		}
		agent = m[1]
	}
	r, err := asUser(u.Unix, []string{"tmux", "capture-pane", "-p", "-S", "-300", "-t", "=home:=signin-" + agent},
		10*time.Second, nil)
	if err != nil {
		return nil, err
	}
	if r.Code != 0 {
		return helper.Ok("agent", agent, "link", ""), nil
	}
	link := ""
	for _, x := range agents.SigninLinks(r.Stdout) {
		if pystr.Len(x) <= 4000 {
			link = x
		}
	}
	return helper.Ok("agent", agent, "link", link), nil
}

// opAgentsSession is the agent terminal's state: which agents' windows run.
func opAgentsSession(h *helper.Helper, req helper.Request) (any, error) {
	u, _, session, err := agentSession(h, req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("session", session, "running", []string{}), nil
	}
	w, err := asUser(u.Unix, []string{"tmux", "list-windows", "-t", "=" + session, "-F", "#{window_name}"}, 10*time.Second, nil)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for _, a := range agents.TurnedOn(c) {
		ids[a.ID] = true
	}
	running := []string{}
	if w.Code == 0 {
		for _, n := range pystr.Split(w.Stdout) {
			if ids[n] {
				running = append(running, n)
			}
		}
	}
	return helper.Ok("session", session, "running", running), nil
}

// opAgentsClose ends one agent's window in a copy's (or group's) agent terminal. Claude's
// conversation stays saved; with Remote Control on, Claude's window is left running.
func opAgentsClose(h *helper.Helper, req helper.Request) (any, error) {
	u, _, session, err := agentSession(h, req)
	if err != nil {
		return nil, err
	}
	agent := req.Str("agent")
	if _, ok := agents.Agents[agent]; !ok {
		return nil, helper.Refused("no such agent")
	}
	name := req.Str("name")
	if !h.DryRun {
		if agent == "claude" {
			rc, err := asUser(u.Unix, []string{"systemctl", "--user", "is-active", "-q", "tinyguy-rc@" + name + ".service"},
				10*time.Second, nil)
			if err != nil {
				return nil, err
			}
			if rc.Code == 0 {
				return nil, helper.Refused("Remote Control runs in this Claude window: turn Remote Control off first")
			}
		}
		r, err := asUser(u.Unix, []string{filepath.Join(config.RepoRoot, "bin", "agent-window"), "stop", session, agent},
			20*time.Second, nil)
		if err != nil {
			return nil, err
		}
		if r.Code != 0 {
			text := r.Stderr
			if text == "" {
				text = r.Stdout
			}
			return nil, helper.Refused("couldn't close it: " + lastLine(text))
		}
	}
	audit.Log("agents", "close "+agent+" session="+session, u.Login)
	return helper.Ok(), nil
}
