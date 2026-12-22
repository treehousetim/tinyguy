package agentops

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/person"
)

// claudeSays answers remotecontrol.u_claude with each of states in turn, then the last.
func claudeSays(t *testing.T, states ...string) {
	saved := person.RunAs
	t.Cleanup(func() { person.RunAs = saved })
	person.RunAs = func(unix, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
		if fn != "remotecontrol.u_claude" {
			return saved(unix, fn, args, timeout)
		}
		if unix != "pat" || args[1] != "claude-web" && args[1] != "web" {
			t.Fatal(unix, args)
		}
		s := states[0]
		if len(states) > 1 {
			states = states[1:]
		}
		return json.Marshal(s)
	}
}

// typed is what was pasted into the agent terminals.
func (f *termFix) typed() string {
	var out string
	for i, c := range f.tmux.calls {
		if c[0] == "load-buffer" {
			out += f.tmux.stdin[i]
		}
	}
	return out
}

var resolveWeb = helper.Request{"op": "git_resolve", "login": "pat@example.com", "name": "web"}

func TestResolveAsksAnIdleClaude(t *testing.T) {
	f := newTermFix(t)
	f.tmux.window("claude-web", "claude", "", 1_000_000, 0, false)
	claudeSays(t, "idle")
	if r := f.ok(resolveWeb); r["sent"] != true || r["session"] != "web" {
		t.Fatal(r)
	}
	if got := f.typed(); got != fmt.Sprintf(ResolveText, "web") {
		t.Fatal(got)
	}
	if last := f.audits[len(f.audits)-1]; last != "git-resolve name=web account=pat by=pat@example.com" {
		t.Fatal(last)
	}
}

func TestResolveStartsClaudeAndWaitsForIt(t *testing.T) {
	f := newTermFix(t)
	claudeSays(t, "", "", "busy", "idle")
	if r := f.ok(resolveWeb); r["sent"] != true || f.typed() == "" || f.tmux.sessions["claude-web"]["claude"] == nil {
		t.Fatal(r, f.typed())
	}
}

func TestResolveTypesNothingUnlessClaudeIsIdle(t *testing.T) {
	f := newTermFix(t)
	claudeSays(t, "") // it asks whether to trust the folder
	if r := f.ok(resolveWeb); r["sent"] != false || r["session"] != "web" || f.typed() != "" {
		t.Fatal(r, f.typed())
	}
	claudeSays(t, "busy")
	if msg := f.refusedBy(resolveWeb); !strings.Contains(msg, "Claude is working in it") || f.typed() != "" {
		t.Fatal(msg, f.typed())
	}
	f.refusedBy(req(resolveWeb, helper.Request{"name": "nope"}))
}
