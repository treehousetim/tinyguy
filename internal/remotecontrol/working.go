package remotecontrol

// Which coding agent is busy in a copy: Update leaves a copy an agent is working in alone.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// AgentPanes is {tmux session: {agent id: its window's pane pid}} (tests replace it).
var AgentPanes = func() map[string]map[string]int {
	out := map[string]map[string]int{}
	code, stdout, err := Tmux("list-windows", "-a", "-F", "#{session_name}\t#{window_name}\t#{pane_pid}")
	if err != nil || code != 0 {
		return out
	}
	for _, line := range strings.Split(strings.TrimRight(stdout, "\n"), "\n") {
		x := strings.Split(line, "\t")
		if len(x) != 3 || !digits(x[2]) {
			continue
		}
		if pid, err := strconv.Atoi(x[2]); err == nil {
			if out[x[0]] == nil {
				out[x[0]] = map[string]int{}
			}
			out[x[0]][x[1]] = pid
		}
	}
	return out
}

// sessionStatus is what Claude Code recorded the running Claude pid is doing ("idle",
// "busy", ...); "" when it recorded nothing.
func sessionStatus(home string, pid int) string {
	b, err := os.ReadFile(filepath.Join(home, ".claude", "sessions", strconv.Itoa(pid)+".json"))
	if err != nil {
		return ""
	}
	var d struct {
		PID    int    `json:"pid"`
		Status string `json:"status"`
	}
	if json.Unmarshal(b, &d) != nil || d.PID != pid {
		return ""
	}
	return d.Status
}

// Working is the ids of the agents at work in the session of the copy or group called name:
// a Claude whose recorded status isn't "idle", and any other agent that runs in its window
// (those record no status).
func Working(home, name string, others []string) []string {
	panes := AgentPanes()[TmuxSession(name)]
	if len(panes) == 0 {
		return nil
	}
	procs, boot, tick := Procs(), BootTime(), ClockTick
	var out []string
	if pane, ok := panes[Agent]; ok {
		if proc := claudeIn(pane, procs, boot, tick); proc != nil && sessionStatus(home, proc.PID) != "idle" {
			out = append(out, Agent)
		}
	}
	for _, id := range others {
		if pane, ok := panes[id]; ok && runs(pane, id, procs) {
			out = append(out, id)
		}
	}
	return out
}

// claudeIn is the Claude under a pane, with Remote Control or without (nil: none).
func claudeIn(pane int, procs map[int]ProcInfo, boot, tick int64) *Process {
	if proc := RCProcess(pane, procs, boot, tick); proc != nil {
		return proc
	}
	return ClaudeProcess(pane, procs, boot, tick)
}

// UClaude is what the Claude in the session of the copy or group called name recorded it is
// doing (sessionStatus); "" when none runs, or it has recorded nothing yet.
func UClaude(home, name string) string {
	pane, ok := AgentPanes()[TmuxSession(name)][Agent]
	if !ok {
		return ""
	}
	proc := claudeIn(pane, Procs(), BootTime(), ClockTick)
	if proc == nil {
		return ""
	}
	return sessionStatus(home, proc.PID)
}

// runs reports whether a program called id (or an interpreter running one) is among pane's
// descendants.
func runs(pane int, id string, procs map[int]ProcInfo) bool {
	for pid := range procs {
		argv := Argv(pid)
		named := false
		for _, a := range argv[:min(len(argv), 2)] {
			named = named || filepath.Base(a) == id
		}
		if !named || pid == pane {
			continue
		}
		for p, n := pid, 0; p > 1 && n < 64; n++ {
			if p == pane {
				return true
			}
			p = int(procs[p].PPID)
		}
	}
	return false
}
