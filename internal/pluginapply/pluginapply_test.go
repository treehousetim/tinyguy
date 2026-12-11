package pluginapply

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/plugins/plugintest"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

// The agent files' forms and markers. Applying and undoing, and the handler, run through
// the root helper's tests (internal/helper/pluginops: ApplyTests, CallTests).

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	plugins.Root = filepath.Join(testenv.Root, "opt")
	plugins.Bin = filepath.Join(testenv.Root, "bin")
	code := m.Run()
	done()
	os.Exit(code)
}

func TestMarkLines(t *testing.T) {
	want := []string{"<!-- tinyguy:hello: written by Tiny Guy while the hello plugin is on; it is removed when the plugin is turned off. -->",
		"# tinyguy:hello: written by Tiny Guy while the hello plugin is on; it is removed when the plugin is turned off."}
	if got := MarkLines("hello"); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if got := MarkLines("messaging"); len(got) != 4 || !strings.Contains(got[2], "messaging between agents is on") {
		t.Fatal(got)
	}
}

func TestRenderFile(t *testing.T) {
	m, err := plugins.ParseManifest(plugintest.Manifest("", ""), "")
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.AgentFiles[1]
	vals := map[string]string{"agents": "claude", "person": "pat"}
	grok, err := RenderFile("hello", "grok", cmd, "go {{args}}", vals)
	if err != nil {
		t.Fatal(err)
	}
	want := "---\nname: hello\ndescription: \"Say \\\"hello\\\" to an agent\"\nargument-hint: \"<agent>\"\n" +
		"user-invocable: true\ndisable-model-invocation: true\n---\n<!-- " + Note("hello") + " -->\n\ngo $ARGUMENTS"
	if grok != want {
		t.Fatalf("%q", grok)
	}
	codex, _ := RenderFile("hello", "codex", cmd, "x", vals)
	if strings.Contains(codex, "name:") || strings.Contains(codex, "allowed-tools") {
		t.Fatal(codex)
	}
	f := cmd
	f.Description = "é \x7f"
	out, _ := RenderFile("hello", "claude", f, "x", vals)
	if !strings.Contains(out, "description: \"é \\u007f\"\n") {
		t.Fatalf("%q", out)
	}
	if _, err := RenderFile("hello", "claude", f, "{{settings.nope}}", vals); err == nil {
		t.Fatal("an unknown variable")
	}
}

func TestAgentPathsAndOwnDirs(t *testing.T) {
	m, _ := plugins.ParseManifest(plugintest.Manifest("", ""), "")
	want := []string{".agents/skills/tinyguy-hello/SKILL.md", ".claude/commands/hello.md", ".claude/skills/tinyguy-hello/SKILL.md",
		".codex/prompts/hello.md", ".gemini/antigravity-cli/skills/hello/SKILL.md", ".gemini/config/skills/tinyguy-hello/SKILL.md",
		".grok/skills/hello/SKILL.md"}
	if got := AgentPaths(m); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if got := OwnDirs(m); !reflect.DeepEqual(got, []string{"hello", "tinyguy-hello"}) {
		t.Fatal(got)
	}
}
