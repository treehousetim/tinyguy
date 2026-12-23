package agents

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/memstop"
)

func TestGuide(t *testing.T) {
	saved := GuidePath
	defer func() { GuidePath = saved }()
	GuidePath = filepath.Join(t.TempDir(), "claude-code", "CLAUDE.md")
	c := &config.Config{Agents: config.DefaultAgents()}
	apply := func(check bool, want string) {
		t.Helper()
		said := ""
		if err := applyGuide(c, check, func(s string) { said = s }); err != nil || !strings.HasPrefix(said, want) {
			t.Fatalf("%q (%v), want %q", said, err, want)
		}
	}
	apply(true, "would write")
	apply(false, "wrote")
	apply(false, "ok the agents' page about this machine")
	if b, _ := os.ReadFile(GuidePath); string(b) != Guide || !strings.HasPrefix(Guide, guideMark) || GuideForeign() {
		t.Fatal(string(b))
	}
	// an earlier release's page
	os.WriteFile(GuidePath, []byte(guideMark+" -->\nold"), 0o644)
	apply(false, "wrote")
	c.Agents.NoGuide = true
	apply(true, "would remove")
	apply(false, "removed")
	apply(false, "ok the agents' page about this machine (off)")
	c.Agents.NoGuide = false
	apply(false, "wrote")
	c.Agents.Claude = false
	apply(false, "removed")
	// the machine's own file stays, turned on or off
	os.WriteFile(GuidePath, []byte("ours"), 0o644)
	apply(false, "ok "+GuidePath+" isn't Tiny Guy's")
	c.Agents.Claude = true
	apply(false, "ok "+GuidePath+" isn't Tiny Guy's")
	if b, _ := os.ReadFile(GuidePath); string(b) != "ours" || !GuideForeign() {
		t.Fatal(string(b))
	}
}

func TestNotes(t *testing.T) {
	saved, savedDir := GuidePath, memstop.NoteDir
	defer func() { GuidePath, memstop.NoteDir = saved, savedDir }()
	GuidePath, memstop.NoteDir = filepath.Join(t.TempDir(), "claude-code", "CLAUDE.md"), t.TempDir()
	c := &config.Config{Agents: config.DefaultAgents()}
	said := ""
	apply := func() {
		t.Helper()
		if err := applyNotes(c, false, func(s string) { said = s }); err != nil {
			t.Fatal(err)
		}
	}
	apply()
	b, _ := os.ReadFile(notesPath())
	var got struct {
		Hooks map[string][]struct {
			Hooks []struct{ Type, Command string }
		}
	}
	if err := json.Unmarshal(b, &got); err != nil || len(got.Hooks) != 3 {
		t.Fatal(string(b), err)
	}
	for _, h := range got.Hooks {
		if h[0].Hooks[0].Type != "command" || h[0].Hooks[0].Command != notesCommand() {
			t.Fatal(h)
		}
	}
	// The hook succeeds and prints nothing, without a note and with one the program can't read.
	run := func() {
		t.Helper()
		if out, err := exec.Command("sh", "-c", notesCommand()).CombinedOutput(); err != nil || len(out) != 0 {
			t.Fatal(string(out), err)
		}
	}
	run()
	os.WriteFile(memstop.NotePath(os.Getuid()), []byte("{}"), 0o600)
	run()
	apply()
	if said != "ok Claude Code's notes from Tiny Guy" {
		t.Fatal(said)
	}
	c.Agents.NoGuide = true
	apply()
	if _, err := os.Stat(notesPath()); !os.IsNotExist(err) || !strings.HasPrefix(said, "removed ") {
		t.Fatal(err, said)
	}
}
