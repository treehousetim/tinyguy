// Package scripts holds the questions the shell scripts ask of Tiny Guy's config and lists
// that no module's own command answers: what earlier releases asked with
// `python3 -c 'from tinyguy import ...'`. They are hidden commands (not in `tinyguy help`);
// their callers are bin/claude-term, install.sh, setup/base.sh and setup/install-tinyguy.sh.
// Its tests also hold the scripts' and units' own tests.
package scripts

import (
	"errors"
	"fmt"
	"io"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/lists"
)

func init() {
	cli.Register(cli.Command{Name: "__term-session", Hidden: true, Run: termSession})
	cli.Register(cli.Command{Name: "__agent-on", Hidden: true, Run: agentOn})
}

// Seams for the tests.
var (
	loadConfig = config.Load
	loadMine   = func() (lists.PersonalList, error) { return lists.LoadMine("") }
)

// termSession is bin/claude-term's check of the session a terminal URL names, as the
// person: `__term-session <name> <agent>` prints "<name> <tmux session> workspace|project"
// for the copy or group of that name on their list (a group member's name gives its
// group). Exit 3: no such copy or group (or the list doesn't load); 4: the agent isn't
// turned on on this machine; 1: the config doesn't load.
func termSession(args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 {
		fmt.Fprintln(stderr, "usage: tinyguy __term-session <name> <agent>")
		return 2
	}
	c, err := loadConfig()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	l, err := loadMine()
	if err != nil {
		if lists.IsError(err) {
			return 3
		}
		fmt.Fprintln(stderr, err)
		return 1
	}
	s, err := l.SessionFor(args[0])
	if err != nil {
		var nc lists.ErrNoCopy
		if errors.As(err, &nc) || lists.IsError(err) {
			return 3
		}
		fmt.Fprintln(stderr, err)
		return 1
	}
	if !c.Agents.On(args[1]) {
		return 4
	}
	kind, session := "project", ""
	if s.Workspace != nil {
		kind, session = "workspace", s.Workspace.TmuxSession()
	} else {
		session = s.Project.TmuxSession()
	}
	fmt.Fprintln(stdout, s.Name(), session, kind)
	return 0
}

// agentOn answers whether a coding agent is turned on in this machine's config ([agents];
// Claude Code is on unless claude = false): exit 0 when it is, 1 when it isn't, and 2 when
// the config doesn't load (install.sh, setup/base.sh and setup/install-tinyguy.sh treat
// that as they did: base.sh counts it as on).
func agentOn(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: tinyguy __agent-on <agent>")
		return 2
	}
	c, err := loadConfig()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if c.Agents.On(args[0]) {
		return 0
	}
	return 1
}
