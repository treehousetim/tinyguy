// Package plugintest is the plugins' tests' fixtures (tests/test_plugins.py's): a manifest,
// a plugin source made with git in a temporary folder, and a handler program.
package plugintest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ManifestText is the hello plugin's plugin.toml; {version} and {commands} are filled in.
const ManifestText = `id = "hello"
name = "Hello"
version = "{version}"
description = "A plugin for the tests."
license = "MIT"
homepage = "https://example.com/hello"

[requires]
tinyguy = ">=0.18.0"
plugin_api = 1

[commands]
names = [{commands}]

[[agent_files]]
kind = "skill"
name = "tinyguy-hello"
description = "Say hello to the other agents."
body = "agent/skill.md"

[[agent_files]]
kind = "command"
name = "hello"
description = "Say \"hello\" to an agent"
argument_hint = "<agent>"
allowed_commands = ["tg-hello"]
body = "agent/hello.md"

[[panels]]
location = "agent-terminal"
label = "Hello"
page = "panel/index.html"
badge_action = "badge"

[handle]
admin_actions = ["reset"]

[settings.greeting]
type = "text"
default = "hi"
label = "Greeting"

[settings.loud]
type = "bool"
default = false
label = "Shout"
`

// Manifest is the hello plugin's plugin.toml at version (with its commands, as TOML
// strings: "tg-hello", "tg-hi").
func Manifest(version, commands string) string {
	if version == "" {
		version = "1.0.0"
	}
	if commands == "" {
		commands = `"tg-hello", "tg-hi"`
	}
	return strings.NewReplacer("{version}", version, "{commands}", commands).Replace(ManifestText)
}

// Git runs git in repo; its trimmed output.
func Git(t testing.TB, repo string, args ...string) string {
	t.Helper()
	full := append([]string{"-C", repo, "-c", "user.name=T", "-c", "user.email=t@example.com",
		"-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.Output()
	if err != nil {
		msg := ""
		if ee, ok := err.(*exec.ExitError); ok {
			msg = string(ee.Stderr)
		}
		t.Fatalf("git %v: %v %s", args, err, msg)
	}
	return strings.TrimSpace(string(out))
}

// Source is a plugin source made in a temporary folder: catalog.toml and hello/, tagged.
type Source struct {
	T      testing.TB
	Dir    string
	URL    string
	Handle string // the handler program's text
}

// NewSource makes the source in d/src.
func NewSource(t testing.TB, d, handle string) *Source {
	s := &Source{T: t, Dir: filepath.Join(d, "src"), Handle: handle}
	if err := os.Mkdir(s.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	Git(t, s.Dir, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(s.Dir, "catalog.toml"), []byte("[[plugin]]\nid = \"hello\"\nname = \"Hello\"\n"+
		"description = \"A plugin for the tests.\"\npath = \"hello\"\n"), 0o644)
	s.URL = "file://" + s.Dir
	return s
}

// Write writes hello/<rel>.
func (s *Source) Write(rel, text string, mode os.FileMode) {
	p := filepath.Join(s.Dir, "hello", rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(text), mode); err != nil {
		s.T.Fatal(err)
	}
	os.Chmod(p, mode)
}

// Release commits hello/ at version (with text as its plugin.toml; "" = Manifest(version))
// and tags it hello/v<version>; it returns the commit.
func (s *Source) Release(version, text string, extra map[string]string) string {
	if text == "" {
		text = Manifest(version, "")
	}
	s.Write("plugin.toml", text, 0o644)
	s.Write("bin/tg-hello", "#!/bin/sh\necho hello\n", 0o755)
	s.Write("bin/tg-hi", "#!/bin/sh\necho hi\n", 0o755)
	s.Write("agent/skill.md", "Agents here: {{agents}}. Person: {{person}}. Greeting: {{settings.greeting}}.\n", 0o644)
	s.Write("agent/hello.md", "Run `hello {{args}}` and say what it printed.\n", 0o644)
	s.Write("panel/index.html", "<!doctype html><title>Hello</title><script src=panel.js></script>\n", 0o644)
	s.Write("panel/panel.js", "console.log('hello');\n", 0o644)
	s.Write("handle", s.Handle, 0o755)
	for rel, text := range extra {
		s.Write(rel, text, 0o644)
	}
	Git(s.T, s.Dir, "add", "-A")
	Git(s.T, s.Dir, "commit", "-q", "-m", fmt.Sprintf("hello %s", version))
	Git(s.T, s.Dir, "tag", "-f", "hello/v"+version)
	return Git(s.T, s.Dir, "rev-parse", "HEAD")
}
