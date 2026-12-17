package cleanup

// Renaming a copy, as the person: what is kept under the copy's name in their home folder
// moves to the new name.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/foldertrust"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/serve"
)

// RenameResult is {ok, error (why nothing was renamed), rc (its Remote Control was on),
// notes (what didn't follow the name)}.
type RenameResult struct {
	OK    bool     `json:"ok"`
	Error string   `json:"error"`
	RC    bool     `json:"rc"`
	Notes []string `json:"notes"`
}

var notClaudeChar = regexp.MustCompile(`[^A-Za-z0-9]`)

// claudeFolder is the name Claude Code keeps a folder's conversations under, in
// ~/.claude/projects: the folder's path with every other character than a letter or a digit
// as "-".
func claudeFolder(path string) string { return notClaudeChar.ReplaceAllString(path, "-") }

// URename renames the copy name in home to to. Its site, Remote Control and agent terminal
// are stopped first (the helper starts the site and Remote Control again under the new
// name). Then, in this order: its folder ~/projects/<name>; its state folder (ports,
// options, secrets); its compose project's name, kept as it was, so its containers and
// volumes stay its own; its address in ports.env (oldHost to newHost); its git worktrees'
// paths; Claude Code's conversations for the folder, and its answer that the folder is
// trusted. Nothing is renamed when the folder can't be.
func URename(home, name, to, oldHost, newHost string) (RenameResult, error) {
	res := RenameResult{Notes: []string{}}
	for _, n := range []string{name, to} {
		if !config.NameRE.MatchString(n) {
			res.Error = pystr.Repr(n) + " isn't a name"
			return res, nil
		}
	}
	projectsDir := filepath.Join(home, "projects")
	src, dst := filepath.Join(projectsDir, name), filepath.Join(projectsDir, to)
	oldState, newState := Serve.StateDir(home, name), Serve.StateDir(home, to)
	switch {
	case isLink(src):
		res.Error = name + " is in a group's folder: take it out of the group first"
	case !exists(src):
		res.Error = "you have no ~/projects/" + name
	case isLink(dst) || exists(dst):
		res.Error = "there is a ~/projects/" + to + " already"
	case isLink(newState) || exists(newState):
		res.Error = "Tiny Guy keeps settings for a copy called " + to + " already"
	}
	if res.Error != "" {
		return res, nil
	}
	env := personEnv()
	// the compose project its containers and volumes are under, before anything moves
	project, shared := "", ""
	if dockerState(env) == "yes" || exists(filepath.Join(oldState, serve.ProjectFile)) {
		names, how := projects(home, name, src, env)
		project, shared = names[0], how.shared
	}
	trusted := claudeTrusted(home, src)
	_, markErr := os.Stat(filepath.Join(home, ".config", "tinyguy", "rc", name))
	res.RC = markErr == nil
	if err := stopUnits(home, name, env); err != nil {
		return res, err
	}
	if err := os.Rename(src, dst); err != nil {
		res.Error = "its folder couldn't be renamed: " + err.Error()
		return res, nil
	}
	if exists(oldState) {
		if err := os.Rename(oldState, newState); err != nil {
			res.Notes = append(res.Notes, "its settings folder couldn't be renamed (its ports and options start anew): "+err.Error())
		}
	}
	if project != "" && shared == "" && project != Serve.CopyProject(to) {
		if err := os.MkdirAll(newState, 0o777); err == nil {
			err = os.WriteFile(filepath.Join(newState, serve.ProjectFile), []byte(project+"\n"), 0o666)
		} else {
			res.Notes = append(res.Notes, "its compose project's name couldn't be kept: "+err.Error())
		}
	}
	if pe := filepath.Join(newState, "ports.env"); oldHost != "" && oldHost != newHost && exists(pe) {
		text := readText(pe, 200_000)
		_ = os.WriteFile(pe, []byte(strings.ReplaceAll(text, oldHost, newHost)), 0o666)
	}
	if note := repairWorktrees(src, dst, env); note != "" {
		res.Notes = append(res.Notes, note)
	}
	if note := moveClaude(home, src, dst); note != "" {
		res.Notes = append(res.Notes, note)
	}
	if trusted { // or Claude, started again by Remote Control with nobody there, waits at its question
		for _, why := range foldertrust.UTrust(home, []string{filepath.Join("projects", to)}, []string{"claude"}).Kept {
			res.Notes = append(res.Notes, "Claude asks whether to trust the folder again: "+why)
		}
	}
	res.OK = true
	return res, nil
}

// claudeTrusted says whether Claude Code has the folder as trusted (~/.claude.json).
func claudeTrusted(home, folder string) bool {
	b, err := os.ReadFile(filepath.Join(home, foldertrust.ClaudeFile))
	if err != nil {
		return false
	}
	var d struct {
		Projects map[string]struct {
			Trusted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	return json.Unmarshal(b, &d) == nil && d.Projects[folder].Trusted
}

// repairWorktrees puts the copy's git worktrees right after its folder moved from src to
// dst: a worktree and the repository name each other by full path. "" when there was
// nothing to do or it worked.
func repairWorktrees(src, dst string, env map[string]string) string {
	entries, err := os.ReadDir(filepath.Join(dst, ".git", "worktrees"))
	if err != nil || len(entries) == 0 {
		return ""
	}
	args := []string{"git", "-C", dst, "worktree", "repair"}
	for _, e := range entries {
		// gitdir: the worktree's .git file, by the path it had
		at := pystr.Strip(readText(filepath.Join(dst, ".git", "worktrees", e.Name(), "gitdir"), 10_000))
		wt := filepath.Dir(at)
		if rel, err := filepath.Rel(src, wt); err == nil && !strings.HasPrefix(rel, "..") {
			wt = filepath.Join(dst, rel)
		}
		if exists(wt) {
			args = append(args, wt)
		}
	}
	if r := run(args, env, "", 120*time.Second); r.code != 0 {
		return "its git worktrees may need `git worktree repair`: " + pystr.Head(pystr.Strip(r.stderr), 200)
	}
	return ""
}

// moveClaude moves Claude Code's conversations for the folder src (and for folders in it
// that start with a dot, where worktrees are) to dst's name, so Claude carries on with the
// same conversation there. "" when there were none or it worked.
func moveClaude(home, src, dst string) string {
	root := filepath.Join(home, ".claude", "projects")
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	from, to := claudeFolder(src), claudeFolder(dst)
	var failed []string
	for _, e := range entries {
		n := e.Name()
		// src itself, or src/.something: another copy's name can start with this one's
		// (web, web-2), and a folder in it that starts with a dot gives "--", which a
		// copy's name doesn't
		if n != from && !strings.HasPrefix(n, from+"--") {
			continue
		}
		target := filepath.Join(root, to+n[len(from):])
		if exists(target) {
			failed = append(failed, n)
			continue
		}
		if err := os.Rename(filepath.Join(root, n), target); err != nil {
			failed = append(failed, n)
		}
	}
	if len(failed) > 0 {
		return fmt.Sprintf("Claude's earlier conversations for it stay under the old name (%d folders in ~/.claude/projects)", len(failed))
	}
	return ""
}

func init() {
	person.Register("cleanup.u_rename", func(a []json.RawMessage) (any, error) {
		var home, name, to, oldHost, newHost string
		if err := person.Args(a, &home, &name, &to, &oldHost, &newHost); err != nil {
			return nil, err
		}
		return URename(home, name, to, oldHost, newHost)
	})
}
