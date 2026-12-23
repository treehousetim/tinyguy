package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// ------------------------------------------------------------------ machine-wide (npm, root)

// NpmInstalledVersion is the installed version of a machine-wide agent ("" when it isn't
// installed). prefix "" = NPMPrefix.
func NpmInstalledVersion(a *Agent, prefix string) string {
	if a.Install != "machine" {
		return ""
	}
	if prefix == "" {
		prefix = NPMPrefix
	}
	b, err := os.ReadFile(filepath.Join(prefix, "lib", "node_modules", a.Package, "package.json"))
	if err != nil {
		return ""
	}
	var d any
	if json.Unmarshal(b, &d) != nil {
		return ""
	}
	m, ok := d.(map[string]any)
	if !ok {
		return ""
	}
	v, ok := m["version"]
	if !ok {
		return ""
	}
	return pystr.Str(v)
}

// PlanStep is what Machine does for one machine-wide agent: "install", "remove" or "".
type PlanStep struct {
	Agent  *Agent
	Action string
}

// MachinePlan is what Machine does for each machine-wide agent.
func MachinePlan(c *config.Config, prefix string) []PlanStep {
	var out []PlanStep
	for _, a := range All() {
		if a.Install != "machine" {
			continue
		}
		have := NpmInstalledVersion(a, prefix)
		action := ""
		if c.Agents.On(a.ID) {
			if have != Wanted(a, c) {
				action = "install"
			}
		} else if have != "" {
			action = "remove"
		}
		out = append(out, PlanStep{a, action})
	}
	return out
}

// NpmArgs is npm's arguments: install a at version ("" = the pinned one), or remove it.
// prefix "" = NPMPrefix. An error for a version that isn't one.
func NpmArgs(a *Agent, action, prefix, version string) ([]string, error) {
	if prefix == "" {
		prefix = NPMPrefix
	}
	if action == "install" {
		v := version
		if v == "" {
			v = a.Version
		}
		if !VersionRE.MatchString(v) {
			return nil, errorf("%s isn't a version", pystr.Repr(v))
		}
		return []string{"npm", "install", "--global", "--prefix", prefix, "--no-fund", "--no-audit", a.Package + "@" + v}, nil
	}
	return []string{"npm", "uninstall", "--global", "--prefix", prefix, a.Package}, nil
}

// CmdResult is a finished command.
type CmdResult struct {
	Code           int
	Stdout, Stderr string
}

// RunCmd runs a command as this process (root, for npm), with a timeout (tests replace it).
var RunCmd = runCmd

func runCmd(args []string, timeout time.Duration) (CmdResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		return CmdResult{}, err
	}
	code := 0
	if ee != nil {
		code = ee.ExitCode()
	}
	return CmdResult{code, out.String(), errb.String()}, nil
}

// lastWords is the last three lines of a failed command's output (stderr, or stdout when
// it wrote nothing), joined with " | ", at most 400 characters.
func lastWords(r CmdResult) string {
	text := r.Stderr
	if text == "" {
		text = r.Stdout
	}
	lines := pystr.SplitLines(pystr.Strip(text), false)
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	return pystr.Head(strings.Join(lines, " | "), 400)
}

// Machine installs the turned-on machine-wide agents at their wanted versions (Wanted) and
// removes the turned-off ones, and writes the page about this machine (guide.go)
// and the notes' settings (notes.go). It returns the number that failed.
func Machine(c *config.Config, check bool, say func(string)) int {
	failed := 0
	for _, pkg := range RetiredNPM {
		if _, err := os.Stat(filepath.Join(NPMPrefix, "lib", "node_modules", pkg)); err != nil {
			continue
		}
		if check {
			say(fmt.Sprintf("would remove %s (an agent earlier releases installed)", pkg))
			continue
		}
		r, err := RunCmd([]string{"npm", "uninstall", "--global", "--prefix", NPMPrefix, pkg}, 900*time.Second)
		if err != nil {
			r = CmdResult{Code: 1, Stderr: err.Error()}
		}
		if r.Code != 0 {
			failed++
			say(fmt.Sprintf("NOT OK: %s wasn't removed: %s", pkg, lastWords(r)))
		} else {
			say(fmt.Sprintf("removed %s (an agent earlier releases installed)", pkg))
		}
	}
	if err := applyGuide(c, check, say); err != nil {
		failed++
		say(fmt.Sprintf("NOT OK: the agents' page about this machine: %s", err))
	}
	if err := applyNotes(c, check, say); err != nil {
		failed++
		say(fmt.Sprintf("NOT OK: Claude Code's notes from Tiny Guy: %s", err))
	}
	for _, step := range MachinePlan(c, "") {
		a, action := step.Agent, step.Action
		if action == "" {
			if have := NpmInstalledVersion(a, ""); have != "" {
				say(fmt.Sprintf("ok %s %s", a.Label, have))
			} else {
				say(fmt.Sprintf("ok %s (off)", a.Label))
			}
			continue
		}
		v := Wanted(a, c)
		withV := ""
		if action == "install" {
			withV = " " + v
		}
		if check {
			say(fmt.Sprintf("would %s %s%s", action, a.Label, withV))
			continue
		}
		args, err := NpmArgs(a, action, "", v)
		var r CmdResult
		if err == nil {
			r, err = RunCmd(args, 900*time.Second)
		}
		if err != nil {
			r = CmdResult{Code: 1, Stderr: err.Error()}
		}
		if r.Code != 0 {
			failed++
			say(fmt.Sprintf("NOT OK: %s didn't %s: %s", a.Label, action, lastWords(r)))
		} else {
			done := "removed"
			if action == "install" {
				done = "installed"
			}
			say(fmt.Sprintf("%s %s%s", done, a.Label, withV))
		}
	}
	return failed
}

// ------------------------------------------------------------------ per person (as the person)

// GrokInstallScript is Grok Build's installer, run as the person. It downloads that release
// into ~/.grok, links grok into ~/.grok/bin and ~/.local/bin, and adds ~/.grok/bin to PATH
// in ~/.bashrc.
func GrokInstallScript(version string) (string, error) {
	if !VersionRE.MatchString(version) {
		return "", errorf("%s isn't a version", pystr.Repr(version))
	}
	return fmt.Sprintf("curl -fsSL %s | bash -s %s", GrokInstaller, version), nil
}

// AgyInstallScript is Antigravity CLI's installer, run as the person. It reads Google's
// release manifest, downloads the newest release, checks it against the manifest's
// SHA-512, puts agy in ~/.local/bin, and adds ~/.local/bin to PATH in ~/.bashrc and
// ~/.profile (lines under "# Added by Antigravity CLI installer"). It takes no version.
func AgyInstallScript() string {
	return fmt.Sprintf("curl -fsSL %s | bash", AgyInstaller)
}

// AgyRemove removes Antigravity CLI: what its installer added (the program, its download
// folder, the PATH lines it wrote, with the blank lines it wrote above them; perl is in
// Debian's essential perl-base), not the person's settings, sign-in and conversations in
// ~/.gemini/antigravity-cli and ~/.gemini/config, which stay for when it is turned on again.
const AgyRemove = `
set -u
rm -f "$HOME/.local/bin/agy"
rm -rf "$HOME/.cache/antigravity"
for rc in "$HOME/.bashrc" "$HOME/.profile" "$HOME/.zshrc"; do
  if [ -f "$rc" ] && [ ! -L "$rc" ] && grep -qxF '# Added by Antigravity CLI installer' "$rc"; then
    perl -0pi -e 's/(^|\n)\n*# Added by Antigravity CLI installer\nexport PATH="[^"\n]*\/\.local\/bin:\$PATH"\n/$1/g' "$rc"
  fi
done
exit 0
`

// GrokRemove removes Grok Build: what its installer added, except the person's settings and
// sign-in (~/.grok/config.toml, its credentials), which stay for when it is turned on again.
const GrokRemove = `
set -u
rm -rf "$HOME/.grok/bin" "$HOME/.grok/downloads" "$HOME/.grok/completions"
rm -f "$HOME/.config/fish/completions/grok.fish"
for n in grok agent; do
  l="$HOME/.local/bin/$n"
  if [ -L "$l" ]; then case $(readlink "$l") in *"/.grok/"*) rm -f "$l" ;; esac; fi
done
rc="$HOME/.bashrc"
if [ -f "$rc" ] && grep -qF '# >>> grok installer >>>' "$rc"; then
  sed -i '/^# >>> grok installer >>>$/,/^# <<< grok installer <<<$/d' "$rc"
fi
exit 0
`
