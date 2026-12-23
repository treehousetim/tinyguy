package agents

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/treehousetim/tinyguy/internal/config"
)

// The guide is one page of instructions about this machine that Claude Code reads at the
// start of every session of every person, before their own and the project's. It is in no
// repository and no home folder. The other agents have no such file for a whole machine.

// Guide is the page's text.
//
//go:embed guide.md
var Guide string

// GuidePath is where Claude Code looks for a machine's instructions (a variable: tests).
var GuidePath = "/etc/claude-code/CLAUDE.md"

const guideMark = "<!-- tinyguy:guide"

// readGuide is the file that is there: "" when there is none; ours is false for one
// Tiny Guy didn't write, which it leaves as it is.
func readGuide() (text string, ours bool, err error) {
	st, err := os.Lstat(GuidePath)
	if errors.Is(err, os.ErrNotExist) {
		return "", true, nil
	} else if err != nil {
		return "", false, err
	}
	if !st.Mode().IsRegular() {
		return "", false, nil
	}
	b, err := os.ReadFile(GuidePath)
	return string(b), err == nil && strings.HasPrefix(string(b), guideMark), err
}

// GuideForeign says whether the machine has instructions Tiny Guy didn't write.
func GuideForeign() bool {
	_, ours, err := readGuide()
	return err == nil && !ours
}

// applyGuide writes the page while Claude Code and the page are turned on, and removes it
// otherwise.
func applyGuide(c *config.Config, check bool, say func(string)) error {
	have, ours, err := readGuide()
	if err != nil {
		return err
	}
	want := ""
	if c.Agents.On("claude") && c.Agents.Switch("guide") {
		want = Guide
	}
	if !ours {
		say(fmt.Sprintf("ok %s isn't Tiny Guy's: left as it is", GuidePath))
		return nil
	}
	return applyText(GuidePath, have, want, "the agents' page about this machine", check, say)
}

// applyText makes the file at path, which holds have, hold want ("": no file).
func applyText(path, have, want, what string, check bool, say func(string)) error {
	switch {
	case have == want && want == "":
		say("ok " + what + " (off)")
	case have == want:
		say("ok " + what)
	case check && want == "":
		say("would remove " + path)
	case check:
		say("would write " + path)
	case want == "":
		if err := os.Remove(path); err != nil {
			return err
		}
		say("removed " + path)
	default:
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		tmp := path + ".tinyguy-tmp"
		if err := os.WriteFile(tmp, []byte(want), 0o644); err != nil {
			return err
		}
		if err := errors.Join(os.Chmod(tmp, 0o644), os.Rename(tmp, path)); err != nil {
			os.Remove(tmp)
			return err
		}
		say("wrote " + path)
	}
	return nil
}
