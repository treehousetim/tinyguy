package agents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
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
