package agentops

// tests/test_agent_close.py's TerminalSettingsTests: the agent terminal's tmux settings in
// bin/claude-term and the terminal units (files the integration unit keeps; read here).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
)

func repoFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(config.RepoRoot, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestEveryAttachSetsMouseAndHistory(t *testing.T) {
	src := repoFile(t, "bin/claude-term")
	if !strings.Contains(src, "set-option -g mouse on") || !strings.Contains(src, "history-limit 50000") {
		t.Fatal("bin/claude-term: mouse and history settings")
	}
	lines := strings.Split(src, "\n")
	attaches := 0
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "exec tmux attach-session") && !strings.Contains(l, "read-only") {
			attaches++
			if i == 0 || !strings.Contains(lines[i-1], "tg_tmux_settings") {
				t.Errorf("settings before: %s", l)
			}
		}
	}
	if attaches < 4 {
		t.Fatalf("%d attaches", attaches)
	}
	if strings.Contains(src, "new-session -A") {
		t.Fatal("new-session -A")
	}
}

func TestOptionDragSelects(t *testing.T) {
	for _, f := range []string{"tinyguy-term.service", "tinyguy-term@.service"} {
		if !strings.Contains(repoFile(t, "systemd/"+f), "macOptionClickForcesSelection=true") {
			t.Fatal(f)
		}
	}
}
