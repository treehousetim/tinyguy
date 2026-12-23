package agents

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/memstop"
)

// The notes tell a project's Claude what Tiny Guy did to it (package agentnote). Claude Code
// reads machine-wide settings from a folder of files next to the guide; Tiny Guy's file
// there adds hooks beside each person's own, and changes no other setting.

// notesPath is Tiny Guy's file among the machine's Claude Code settings.
func notesPath() string {
	return filepath.Join(filepath.Dir(GuidePath), "managed-settings.d", "50-tinyguy.json")
}

// notesCommand is the hook. Claude Code runs it after every tool call, so the shell looks
// for a recent note first and starts nothing else when there is none. It never fails: an
// error would show in the person's session.
func notesCommand() string {
	return fmt.Sprintf(`f=%s/$(id -u).json; [ -r "$f" ] && [ -n "$(find "$f" -mmin -%d)" ] && '%s' agentnote 2>/dev/null; true`,
		memstop.NoteDir, int(memstop.TellFor.Minutes()), filepath.Join(config.RepoRoot, "bin", "tinyguy"))
}

func notesSettings() (string, error) {
	hook := []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": notesCommand(), "timeout": 5}}}}
	b, err := json.MarshalIndent(map[string]any{"hooks": map[string]any{
		"PostToolUse": hook, "PostToolUseFailure": hook, "UserPromptSubmit": hook}}, "", "  ")
	return string(b) + "\n", err
}

// applyNotes writes the settings file while Claude Code and the guide are turned on, and
// removes it otherwise.
func applyNotes(c *config.Config, check bool, say func(string)) error {
	path, want := notesPath(), ""
	if c.Agents.On("claude") && c.Agents.Switch("guide") {
		var err error
		if want, err = notesSettings(); err != nil {
			return err
		}
	}
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return applyText(path, string(b), want, "Claude Code's notes from Tiny Guy", check, say)
}
