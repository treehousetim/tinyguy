// Package agentnote is "tinyguy agentnote": Claude Code's hook that tells a session what
// Tiny Guy did to its project. The account helper writes the note (memstop.WriteNote);
// Claude Code runs this command, as the person, after a tool call and with each message
// they send (agents.notesSettings), and gives what it prints to the model. Each session,
// and each of its subagents, is told once.
package agentnote

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/memstop"
)

func init() {
	cli.Register(cli.Command{Name: "agentnote", Hidden: true, Run: func(args []string, stdout, stderr io.Writer) int {
		Run(os.Stdin, stdout, os.Getuid(), time.Now())
		return 0
	}})
}

// input is what is used of the hook's input.
type input struct {
	Event   string `json:"hook_event_name"`
	Session string `json:"session_id"`
	Agent   string `json:"agent_id"` // "" for the session itself
	Cwd     string `json:"cwd"`
}

// Run answers one hook call. It prints nothing when there is nothing to tell, or when
// something fails: a hook's error would be shown in the person's session.
func Run(stdin io.Reader, stdout io.Writer, uid int, now time.Time) {
	var in input
	if json.NewDecoder(stdin).Decode(&in) != nil || in.Session == "" || in.Event == "" {
		return
	}
	rec, ok := memstop.ReadNote(uid, now)
	if !ok || !concerns(rec.Folder, in.Cwd, os.Getenv("CLAUDE_PROJECT_DIR")) || !first(in, uid, rec.At) {
		return
	}
	json.NewEncoder(stdout).Encode(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": in.Event, "additionalContext": Text(rec)}})
}

// concerns is whether one of a session's folders is in the copy's folder of ~/projects. A
// note without a folder is for every session of the account.
func concerns(folder string, dirs ...string) bool {
	if folder == "" {
		return true
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	top := filepath.Join(home, "projects", folder)
	for _, d := range dirs {
		if d == top || strings.HasPrefix(d, top+"/") {
			return true
		}
	}
	return false
}

// first records that this session (or subagent) is told about the note of time at, in the
// person's runtime folder, which the machine clears; false when it was told before.
func first(in input, uid int, at int64) bool {
	run := os.Getenv("XDG_RUNTIME_DIR")
	if run == "" {
		run = fmt.Sprintf("/run/user/%d", uid)
	}
	dir := filepath.Join(run, "tinyguy-notes")
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return false
	}
	name := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s\n%s\n%d", in.Session, in.Agent, at))))
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	return f.Close() == nil
}

// Text is what the model reads.
func Text(rec memstop.Record) string {
	at := time.Unix(rec.At, 0).Format("15:04")
	what := fmt.Sprintf("At %s this account was at its memory limit, and everything in it was waiting for memory. "+
		"Tiny Guy found no single large program to stop.", at)
	if rec.Program != "" {
		where := ""
		if rec.Folder != "" {
			where = " in ~/projects/" + rec.Folder
		}
		what = fmt.Sprintf("At %s Tiny Guy, which runs this machine, stopped the program %q%s. It used %s of memory, and "+
			"everything in this account was waiting for memory. A command that ended at that time may have failed for "+
			"this reason, and not because of the code.", at, rec.Program, where, config.FormatBytes(rec.Size))
	}
	return what + " Don't run the same heavy command again as it was: run fewer tests or jobs at a time, or find what " +
		"uses the memory. Start heavy commands through `tg-run`, which gives each one a memory limit."
}
