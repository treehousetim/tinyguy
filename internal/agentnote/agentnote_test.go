package agentnote

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/memstop"
)

func TestRun(t *testing.T) {
	old := memstop.NoteDir
	memstop.NoteDir = filepath.Join(t.TempDir(), "notes")
	defer func() { memstop.NoteDir = old }()
	t.Setenv("HOME", "/home/pat")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("CLAUDE_PROJECT_DIR", "")
	uid, now := os.Getuid(), time.Unix(1_700_000_000, 0)
	told := func(event, session, agent, cwd string) string {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"hook_event_name": event, "session_id": session, "agent_id": agent, "cwd": cwd, "tool_name": "Bash"})
		var out bytes.Buffer
		Run(bytes.NewReader(b), &out, uid, now)
		if out.Len() == 0 {
			return ""
		}
		var r struct {
			H struct{ HookEventName, AdditionalContext string } `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.H.HookEventName != event {
			t.Fatal(out.String(), err)
		}
		return r.H.AdditionalContext
	}
	const web = "/home/pat/projects/web"
	if told("PostToolUse", "a", "", web) != "" {
		t.Fatal("no note")
	}
	note := func(rec memstop.Record) {
		t.Helper()
		if err := memstop.WriteNote(uid, rec); err != nil {
			t.Fatal(err)
		}
	}
	note(memstop.Record{At: now.Unix(), Program: "node", Folder: "web", Size: 6 << 30})
	if told("PostToolUse", "a", "", "/home/pat/projects/web2") != "" || told("PostToolUse", "a", "", "/home/pat") != "" {
		t.Fatal("another project's session")
	}
	got := told("PostToolUseFailure", "a", "", web+"/api")
	if !strings.Contains(got, `stopped the program "node" in ~/projects/web. It used 6G of memory`) || !strings.Contains(got, "`tg-run`") {
		t.Fatal(got)
	}
	if told("UserPromptSubmit", "a", "", web) != "" {
		t.Fatal("told once")
	}
	if told("PostToolUse", "a", "sub", web) == "" || told("PostToolUse", "b", "", web) == "" {
		t.Fatal("a subagent and another session are told too")
	}
	t.Setenv("CLAUDE_PROJECT_DIR", web)
	if told("PostToolUse", "c", "", "/tmp") == "" {
		t.Fatal("a session of the project that works in another folder")
	}
	t.Setenv("CLAUDE_PROJECT_DIR", "")
	note(memstop.Record{At: now.Unix() + 1})
	if got := told("PostToolUse", "a", "", "/tmp"); !strings.Contains(got, "found no single large program") {
		t.Fatal(got)
	}
	now = now.Add(2 * time.Hour)
	if told("PostToolUse", "d", "", web) != "" {
		t.Fatal("for an hour")
	}
	var out bytes.Buffer
	Run(strings.NewReader("not JSON"), &out, uid, now)
	if out.Len() != 0 {
		t.Fatal(out.String())
	}
}
