package agentops

// Resolve with Claude: a Combine that stopped at conflicts (copygit.UCombine), handed to
// the Claude of the copy's (or its group's) agent terminal.

import (
	"fmt"
	"time"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/remotecontrol"
)

func init() { helper.Register("git_resolve", helper.Unlocked, opGitResolve) }

// ResolveWait is how long a Claude that was started here may take to be ready (seconds).
const ResolveWait = 30.0

// ResolveText is what Claude is asked. Of the copy it holds only the name: a branch's or a
// file's name comes from the repository and could be written as an instruction.
const ResolveText = "In the copy ~/projects/%s, GitHub's version of the checked-out branch and this copy's own commits conflict. " +
	"Fetch, merge the branch's upstream into it, and resolve the conflicts. Keep what both sides were meant to do, " +
	"and ask me when both can't be kept. When it is done, run the project's checks if it has any, commit the merge, " +
	"and tell me in plain words what you decided. Don't push."

// opGitResolve types ResolveText into the copy's Claude, started first when it isn't
// running: {sent, session (the agent terminal's name)}. It is typed only while Claude Code
// records that it is idle: a Claude that asks something at its start (whether the folder is
// trusted, to sign in) has recorded nothing, and Enter would answer it. sent is false then.
func opGitResolve(h *helper.Helper, req helper.Request) (any, error) {
	ask := helper.Request{"login": req["login"], "name": req["name"], "agent": remotecontrol.Agent}
	u, s, _, _, err := agentReq(h, ask)
	if err != nil {
		return nil, err
	}
	l, err := h.List(u.Unix)
	if err != nil {
		return nil, err
	}
	name := req.Str("name")
	if _, err := l.Copy(name); err != nil {
		return nil, helper.Refused("no such copy")
	}
	if h.DryRun {
		return helper.Ok("sent", true, "session", s.Name()), nil
	}
	homeDir, err := home(h, u.Unix)
	if err != nil {
		return nil, err
	}
	state := func() (string, error) {
		return person.Call[string](u.Unix, "remotecontrol.u_claude", 30*time.Second, homeDir, s.Name())
	}
	now, err := state()
	if err != nil {
		return nil, err
	}
	if now == "" {
		if _, err := opAgentStart(h, ask); err != nil {
			return nil, err
		}
		for end := Clock() + ResolveWait; now != "idle" && Clock() < end; {
			Sleep(time.Second)
			if now, err = state(); err != nil {
				return nil, err
			}
		}
		if now != "idle" {
			return helper.Ok("sent", false, "session", s.Name()), nil
		}
	}
	if now != "idle" {
		return nil, helper.Refused("Claude is working in it, or waits for your answer. Try again when it is done")
	}
	ask["text"] = fmt.Sprintf(ResolveText, name)
	if _, err := opAgentPrompt(h, ask); err != nil {
		return nil, err
	}
	audit.Log("git-resolve", fmt.Sprintf("name=%s account=%s", name, u.Unix), u.Login)
	return helper.Ok("sent", true, "session", s.Name()), nil
}
