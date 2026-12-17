package agents

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

func init() {
	cli.Register(cli.Command{Name: "agents", Help: "check|command|env|signin <agent> | machine [--check]", Run: Main})
}

// ------------------------------------------------------------------ terminal commands

// WindowCommand is the agent's window's command.
func WindowCommand(a *Agent) []string { return append([]string{}, a.Command...) }

// SigninShell is the sign-in window's shell command (bash -lc). Built from the registry's
// fixed strings only. When the agent's program isn't there yet (turned on a moment ago, and
// the agents job is still installing it), it waits up to 15 minutes for it, saying so.
func SigninShell(a *Agent) string {
	var env strings.Builder
	for _, kv := range a.Env {
		fmt.Fprintf(&env, "export %s=%s; ", kv[0], kv[1])
	}
	prog := strings.Fields(a.Signin)[0]
	return fmt.Sprintf(`export PATH="$HOME/.grok/bin:$HOME/.local/bin:$PATH"; %s`, env.String()) +
		fmt.Sprintf(`printf '\n  Signing in to %s. %s\n\n'; `, a.Label, a.SigninNote) +
		fmt.Sprintf("if ! command -v %s >/dev/null; then ", prog) +
		fmt.Sprintf(`printf '  %s is being installed for you. Sign-in starts when it is ready.\n'; `, a.Label) +
		fmt.Sprintf("for i in $(seq 180); do sleep 5; command -v %s >/dev/null && break; done; fi; ", prog) +
		a.Signin + "; " +
		`printf '\n  When you are signed in, close this tab (or type exit).\n\n'; cd; exec bash -l`
}

// LoadConfig loads the machine's config for the command (tests replace it).
var LoadConfig = config.Load

// Geteuid is os.Geteuid (tests replace it).
var Geteuid = os.Geteuid

// Main is `tinyguy agents check|command|env|signin|machine [agent] [--check]`.
func Main(args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlags("agents", stderr)
	check := fs.Bool("check", false, "only say what would be done")
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) < 1 || len(pos) > 2 {
		fmt.Fprintln(stderr, "usage: tinyguy-agents [-h] [--check] {check,command,env,signin,machine} [agent]")
		return 2
	}
	if !cli.Choice(stderr, "tinyguy-agents", "what", pos[0], "check", "command", "env", "signin", "machine") {
		return 2
	}
	what, agent := pos[0], ""
	if len(pos) == 2 {
		agent = pos[1]
	}
	c, err := LoadConfig()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if what == "machine" {
		if Geteuid() != 0 && !*check {
			fmt.Fprintln(stderr, "agents machine is for root (setup/base.sh runs it)")
			return 2
		}
		if Machine(c, *check, func(s string) { fmt.Fprintln(stdout, s) }) != 0 {
			return 1
		}
		return 0
	}
	a, ok := Agents[agent]
	if !ok {
		fmt.Fprintf(stdout, "%s isn't a coding agent Tiny Guy knows.\n", pystr.Repr(agent))
		return 3
	}
	if !c.Agents.On(a.ID) {
		fmt.Fprintf(stdout, "%s isn't turned on on this machine (an admin turns it on in Settings → Agents).\n", a.Label)
		return 4
	}
	switch what {
	case "command":
		fmt.Fprintln(stdout, strings.Join(WindowCommand(a), "\n"))
	case "env":
		var lines []string
		for _, kv := range a.Env {
			lines = append(lines, kv[0]+"="+kv[1])
		}
		fmt.Fprintln(stdout, strings.Join(lines, "\n"))
	case "signin":
		fmt.Fprintln(stdout, SigninShell(a))
	}
	return 0
}

// ------------------------------------------------------------------ sign-in links

const urlChars = `A-Za-z0-9\-._~:/?#\[\]@!$&'()*+,;=%`

var urlStart = regexp.MustCompile(`https://[` + urlChars + `]+`)
var urlRest = regexp.MustCompile(`^[` + urlChars + `]+`)

// SigninLinks is the https links on a terminal screen (tmux capture-pane text), with links
// wrapped onto several lines (by the terminal, or by the program printing them, as agy
// does) joined again: a link that runs to the end of its line continues on the next when
// that line is link characters only (after an indent of up to 4 spaces, which agy uses).
// Oldest first. Only a line's first link is read.
func SigninLinks(screen string) []string {
	lines := pystr.SplitLines(screen, false)
	links := []string{}
	for i := 0; i < len(lines); i++ {
		line := pystr.RStrip(lines[i])
		m := urlStart.FindStringIndex(line)
		if m == nil {
			continue
		}
		url, j := line[m[0]:m[1]], i
		end := m[1]
		// continued: the link reaches the end of a full-width line
		for end == len(line) && j+1 < len(lines) {
			raw := pystr.RStrip(lines[j+1])
			nxt := strings.TrimLeft(raw, " ")
			if len(raw)-len(nxt) > 4 { // an indent of a few spaces at most
				break
			}
			cont := urlRest.FindStringIndex(nxt)
			if cont == nil || cont[1] != len(nxt) { // only link characters, the whole line
				break
			}
			url += nxt[:cont[1]]
			j++
			line, end = nxt, cont[1]
		}
		links = append(links, url)
		i = j
	}
	return links
}
