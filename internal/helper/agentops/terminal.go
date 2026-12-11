package agentops

// Agents through the API (internal/apiv1's agents routes). A copy's (or group's) agent
// terminal is the person's tmux session claude-<name>, one window per agent
// (bin/agent-window). Everything here runs tmux as the person.

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/rcclone"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/users"
)

func init() {
	helper.Register("agent_list", helper.ReadOnly, opAgentList)
	helper.Register("agent_screen", helper.ReadOnly, opAgentScreen)
	helper.Register("agent_start", helper.Unlocked, opAgentStart)
	helper.Register("agent_prompt", helper.Unlocked, opAgentPrompt)
}

const (
	AgentQuiet       = 3.0   // seconds a window's screen stays the same: the agent is done
	AgentPoll        = 0.5   // seconds between two looks at the screen while waiting
	AgentWaitMax     = 600   // the longest a prompt waits
	AgentTextMax     = 16000 // characters in one prompt
	AgentLinesMax    = 2000
	AgentPasteDelay  = 300 * time.Millisecond // between the paste and Enter (pluginapi.PASTE_DELAY)
	AgentWaitsPerLog = 4                      // prompts waiting at once, for one person
)

var (
	agentWaitsMu sync.Mutex
	agentWaits   = map[string]int{}
)

// Linger is rcclone.Linger (tests replace it).
var Linger = rcclone.Linger

func tmux(u *users.User, args []string, stdin *string) (person.Result, error) {
	return person.AsUser(u.Unix, append([]string{"tmux"}, args...), person.Opts{Stdin: stdin, Timeout: 10 * time.Second})
}

// agentWindows is the windows of an agent terminal: {window name: when its screen last
// changed (Unix time, tmux's window_activity)}; {} when the session isn't running.
func agentWindows(u *users.User, session string) (map[string]int64, error) {
	r, err := tmux(u, []string{"list-windows", "-t", "=" + session, "-F", "#{window_name}\t#{window_activity}"}, nil)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	if r.Code != 0 {
		return out, nil
	}
	for _, line := range pystr.SplitLines(r.Stdout, false) {
		n, t, _ := strings.Cut(line, "\t")
		v, err := strconv.ParseInt(t, 10, 64)
		if err != nil || !digits(t) {
			v = 0
		}
		out[n] = v
	}
	return out, nil
}

func digits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// agentReq is (person, session, tmux session, agent) for a request that names a copy or
// group of theirs and a turned-on agent.
func agentReq(h *helper.Helper, req helper.Request) (*users.User, lists.Session, string, string, error) {
	u, s, session, err := agentSession(h, req)
	if err != nil {
		return nil, s, "", "", err
	}
	agent := req.Str("agent")
	a, ok := agents.Agents[agent]
	if !ok {
		return nil, s, "", "", helper.Refused(fmt.Sprintf("%s isn't an agent. The agents: %s", pystr.Repr(agent),
			strings.Join(agents.Order, ", ")))
	}
	c, err := h.Config()
	if err != nil {
		return nil, s, "", "", err
	}
	if !c.Agents.On(agent) {
		return nil, s, "", "", helper.Refused(a.Label + " isn't turned on on this machine " +
			"(an admin turns it on in Settings → Agents)")
	}
	return u, s, session, agent, nil
}

// agentRunning is the agent's window's last change (Unix time); refused when it isn't
// running.
func agentRunning(u *users.User, session, agent, name string) (int64, error) {
	windows, err := agentWindows(u, session)
	if err != nil {
		return 0, err
	}
	t, ok := windows[agent]
	if !ok {
		return 0, helper.Refused(fmt.Sprintf("%s isn't running in %s's agent terminal: start it first",
			agents.Agents[agent].Label, name))
	}
	return t, nil
}

func agentLines(req helper.Request) (int, error) {
	v, has := req["lines"]
	if !has || v == nil {
		return 80, nil
	}
	n, ok := helper.AsInt(v)
	if _, isBool := v.(bool); isBool || !ok || n <= 0 || n > AgentLinesMax {
		return 0, helper.Refusedf("lines must be a number from 1 to %d", AgentLinesMax)
	}
	return int(n), nil
}

// agentCapture is the window's text (no colors): the visible screen, or with lines, the
// last lines of its history and screen, blank lines at the end left out. ok false when
// tmux can't read it (the window ended).
func agentCapture(u *users.User, target string, lines int) (string, bool, error) {
	args := []string{"capture-pane", "-p", "-J", "-t", target}
	if lines > 0 {
		args = append(args, "-S", "-"+strconv.Itoa(lines))
	}
	r, err := tmux(u, args, nil)
	if err != nil {
		return "", false, err
	}
	if r.Code != 0 {
		return "", false, nil
	}
	if lines == 0 {
		return r.Stdout, true, nil
	}
	rows := strings.Split(r.Stdout, "\n")
	for i := range rows {
		rows[i] = pystr.RStrip(rows[i])
	}
	for len(rows) > 0 && rows[len(rows)-1] == "" {
		rows = rows[:len(rows)-1]
	}
	if len(rows) > lines {
		rows = rows[len(rows)-lines:]
	}
	return strings.Join(rows, "\n"), true, nil
}

// opAgentList is each turned-on agent in a copy's or group's agent terminal: installed for
// them, its window running, and the seconds since that window's screen last changed (null
// when it isn't running).
func opAgentList(h *helper.Helper, req helper.Request) (any, error) {
	u, _, session, err := agentSession(h, req)
	if err != nil {
		return nil, err
	}
	c, err := h.Config()
	if err != nil {
		return nil, err
	}
	on := agents.TurnedOn(c)
	installed, err := AgentsInstalled(h, u, on)
	if err != nil {
		return nil, err
	}
	windows := map[string]int64{}
	if !h.DryRun {
		if windows, err = agentWindows(u, session); err != nil {
			return nil, err
		}
	}
	now := Now()
	list := []any{}
	for _, a := range on {
		inst, ok := installed[a.ID]
		if !ok {
			inst = true
		}
		t, running := windows[a.ID]
		var quiet any
		if running && t != 0 {
			quiet = max(0, now-t)
		}
		list = append(list, pyjson.NewOrdered("agent", a.ID, "installed", inst, "running", running, "quiet_for_seconds", quiet))
	}
	return helper.Ok("agents", list), nil
}

// AgentTmuxServer is the person's tmux server, when an agent window is started through the
// helper and they have none running: started in a unit of their own systemd (as
// tinyguy-rc@.service does), so it isn't one of this helper's processes and outlives a
// restart of it. Its arguments are the agent-window command.
const AgentTmuxServer = `
u=tinyguy-tmux.service
systemctl --user stop "$u" 2>/dev/null; systemctl --user reset-failed "$u" 2>/dev/null
systemd-run --user --quiet --unit="$u" --description="Tiny Guy agent terminals (tmux)" \
  -p Type=oneshot -p RemainAfterExit=yes --setenv=LANG=C.UTF-8 --setenv=TERM=xterm-256color \
  --setenv=PATH="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin:/opt/tinyguy/bin" "$@" \
  || exec "$@"
`

// opAgentStart starts an agent's window in a copy's (or group's) agent terminal, as the
// dashboard's agent tab does (bin/agent-window start); nothing changes when it runs
// already. A group's folder is made first when it isn't there. With no tmux server of
// theirs running, the server starts in AgentTmuxServer's unit.
func opAgentStart(h *helper.Helper, req helper.Request) (any, error) {
	u, s, session, agent, err := agentReq(h, req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("agent", agent, "started", true), nil
	}
	windows, err := agentWindows(u, session)
	if err != nil {
		return nil, err
	}
	if _, ok := windows[agent]; ok {
		return helper.Ok("agent", agent, "started", false), nil
	}
	homeDir, err := home(h, u.Unix)
	if err != nil {
		return nil, err
	}
	d := filepath.Join(homeDir, "projects", s.Name())
	if s.Workspace != nil {
		var names []string
		for _, m := range s.Workspace.Members {
			names = append(names, m.Name)
		}
		present, err := h.CopiesPresent(u.Unix, names)
		if err != nil {
			return nil, err
		}
		var missing []string
		for _, n := range names {
			found := false
			for _, p := range present {
				found = found || p == n
			}
			if !found {
				missing = append(missing, n)
			}
		}
		if len(missing) > 0 {
			return nil, helper.Refused("get a copy of " + strings.Join(missing, ", ") + " first")
		}
		kinds, err := h.Kinds(u.Unix, []string{d})
		if err != nil {
			return nil, err
		}
		if len(kinds) == 0 || kinds[0] != "dir" {
			r, err := asUser(u.Unix, []string{filepath.Join(config.RepoRoot, "bin", "tinyguy"), "render", "workspace", s.Name()},
				60*time.Second, nil)
			if err != nil {
				return nil, err
			}
			if r.Code != 0 {
				return nil, helper.Refused("couldn't make the group's folder: " + lastLine(r.Stderr))
			}
		}
	} else {
		present, err := h.CopiesPresent(u.Unix, []string{s.Name()})
		if err != nil {
			return nil, err
		}
		if len(present) == 0 {
			return nil, helper.Refused("you have no copy of " + s.Name() + " yet: Get my copy on the dashboard")
		}
	}
	aw := []string{filepath.Join(config.RepoRoot, "bin", "agent-window"), "start", session, d, s.Name(), agent}
	sessions, err := tmux(u, []string{"list-sessions", "-F", "#{session_name}"}, nil)
	if err != nil {
		return nil, err
	}
	var r person.Result
	if sessions.Code == 0 {
		// the server makes the window
		r, err = asUser(u.Unix, aw, 30*time.Second, map[string]string{"TERM": "xterm-256color"})
	} else {
		if err := Linger(h, u); err != nil {
			return nil, err
		}
		r, err = asUser(u.Unix, append([]string{"bash", "-c", AgentTmuxServer, "start"}, aw...), 60*time.Second, nil)
	}
	if err != nil {
		return nil, err
	}
	if r.Code != 0 {
		text := r.Stderr
		if text == "" {
			text = r.Stdout
		}
		return nil, helper.Refused("the agent terminal didn't start: " + lastLine(text))
	}
	audit.Log("agents", "start "+agent+" session="+session, u.Login)
	return helper.Ok("agent", agent, "started", true), nil
}

// opAgentScreen is the last lines (default 80) of an agent's window, as text, and the
// seconds since its screen last changed. Nothing is typed.
func opAgentScreen(h *helper.Helper, req helper.Request) (any, error) {
	u, _, session, agent, err := agentReq(h, req)
	if err != nil {
		return nil, err
	}
	lines, err := agentLines(req)
	if err != nil {
		return nil, err
	}
	if h.DryRun {
		return helper.Ok("agent", agent, "screen", "", "quiet_for_seconds", 0), nil
	}
	changed, err := agentRunning(u, session, agent, req.Str("name"))
	if err != nil {
		return nil, err
	}
	screen, ok, err := agentCapture(u, "="+session+":="+agent, lines)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, helper.Refused(agents.Agents[agent].Label + "'s window ended")
	}
	var quiet any
	if changed != 0 {
		quiet = max(0, Now()-changed)
	}
	return helper.Ok("agent", agent, "screen", screen, "quiet_for_seconds", quiet), nil
}

// waitSlot holds one of a person's waiting prompts; refused when they have the most.
func waitSlot(login string) (func(), error) {
	agentWaitsMu.Lock()
	defer agentWaitsMu.Unlock()
	n := agentWaits[login]
	if n >= AgentWaitsPerLog {
		return nil, helper.Refusedf("%d of your prompts are waiting already: send this one without wait, "+
			"or when one of them answers", n)
	}
	agentWaits[login] = n + 1
	return func() {
		agentWaitsMu.Lock()
		defer agentWaitsMu.Unlock()
		agentWaits[login]--
		if agentWaits[login] == 0 {
			delete(agentWaits, login)
		}
	}, nil
}

// bufferName is a tmux paste buffer of the helper's own (secrets.token_hex(6)).
var bufferName = func() string {
	b := make([]byte, 6)
	rand.Read(b)
	return "tg-api-" + hex.EncodeToString(b)
}

// opAgentPrompt types text into an agent's window and presses Enter, as the messaging
// plugin does (pluginapi.Terminal.type_into): the text reaches tmux on stdin, through a
// buffer, pasted as a paste; each newline or other non-printable character becomes a
// space. With wait (seconds, 1 to AgentWaitMax): look at the screen every AgentPoll
// seconds until it stays the same for AgentQuiet seconds (quiet: true) or the wait is over
// (quiet: false), then answer the last lines (default 80). The text is never logged; its
// length is.
func opAgentPrompt(h *helper.Helper, req helper.Request) (any, error) {
	u, _, session, agent, err := agentReq(h, req)
	if err != nil {
		return nil, err
	}
	text, isText := req["text"].(string)
	if !isText || pystr.Strip(text) == "" || pystr.Len(text) > AgentTextMax {
		return nil, helper.Refusedf("text must be 1 to %d characters", AgentTextMax)
	}
	var wait int64
	if w := req["wait"]; pystr.Truthy(w) {
		n, ok := helper.AsInt(w)
		if _, isBool := w.(bool); isBool || !ok || n < 0 || n > AgentWaitMax {
			return nil, helper.Refusedf("wait must be a number of seconds from 0 to %d", AgentWaitMax)
		}
		wait = n
	}
	lines, err := agentLines(req)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	for _, r := range text {
		if pystr.IsPrintable(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	line := b.String()
	if h.DryRun {
		out := helper.Ok("sent", true, "quiet", false)
		if wait > 0 {
			out.Set("screen", "")
		}
		return out, nil
	}
	if _, err := agentRunning(u, session, agent, req.Str("name")); err != nil {
		return nil, err
	}
	target := "=" + session + ":=" + agent
	buf := bufferName()
	r, err := tmux(u, []string{"load-buffer", "-b", buf, "-"}, &line)
	if err == nil && r.Code == 0 {
		r, err = tmux(u, []string{"paste-buffer", "-d", "-p", "-b", buf, "-t", target}, nil)
	}
	if err == nil && r.Code == 0 {
		Sleep(AgentPasteDelay)
		r, err = tmux(u, []string{"send-keys", "-t", target, "Enter"}, nil)
	}
	if err != nil {
		return nil, err
	}
	if r.Code != 0 {
		_, _ = tmux(u, []string{"delete-buffer", "-b", buf}, nil)
		return nil, helper.Refused("tmux didn't deliver it: " + lastLine(r.Stderr))
	}
	audit.Log("agents", fmt.Sprintf("prompt %s session=%s chars=%d wait=%d", agent, session, pystr.Len(text), wait), u.Login)
	if wait == 0 {
		return helper.Ok("sent", true, "quiet", false), nil
	}
	release, err := waitSlot(u.Login)
	if err != nil {
		return nil, err
	}
	defer release()
	quiet := false
	prev, ok, err := agentCapture(u, target, 0)
	if err != nil {
		return nil, err
	}
	end := Clock() + float64(wait)
	sameSince := Clock()
	for ok {
		now := Clock()
		if now-sameSince >= AgentQuiet {
			quiet = true
			break
		}
		if now >= end {
			break
		}
		Sleep(time.Duration(min(AgentPoll, end-now) * float64(time.Second)))
		cur, curOK, err := agentCapture(u, target, 0)
		if err != nil {
			return nil, err
		}
		if !curOK {
			break
		}
		if cur != prev {
			prev, sameSince = cur, Clock()
		}
	}
	screen, _, err := agentCapture(u, target, lines)
	if err != nil {
		return nil, err
	}
	return helper.Ok("sent", true, "quiet", quiet, "screen", screen), nil
}
