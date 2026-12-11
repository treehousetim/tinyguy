// Package version is this checkout's version, from git (lib/tinyguy/version.py): release
// tags on main, one step per release from zero (v0.1.0, v0.2.0, ... v0.99.0, then v1.0.0;
// fixes move the last number). Exactly on a tag: "v0.3.0". Commits after it: "v0.3.0+3"
// (three commits past v0.3.0), plus "-modified" when files are changed locally. The commit
// is reported separately. `tinyguy version` prints it (`dev version`).
package version

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
)

// Info is what current() returns; JSON names as the Python's dict.
type Info struct {
	Version  string `json:"version"`
	Tag      string `json:"tag"`
	Ahead    int    `json:"ahead"`
	Commit   string `json:"commit"`
	Modified bool   `json:"modified"`
	Date     string `json:"date"`
}

// Git runs git in the checkout (a variable: tests replace it). It returns the trimmed
// output, or "" when git fails.
var Git = func(args ...string) string {
	root := config.RepoRoot
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	full := append([]string{"-c", "safe.directory=" + root, "-C", root}, args...)
	out, err := exec.CommandContext(ctx, "git", full...).Output()
	if err != nil && len(out) == 0 {
		return ""
	}
	return strings.TrimSpace(string(out))
}

var describeRE = regexp.MustCompile(`^(v\d+\.\d+\.\d+)-(\d+)-g([0-9a-f]+)(-dirty)?$`)

// ParseDescribe reads `git describe --tags --long --dirty --match v*`; ok false when it
// isn't one.
func ParseDescribe(out string) (Info, bool) {
	m := describeRE.FindStringSubmatch(out)
	if m == nil {
		return Info{}, false
	}
	ahead, _ := strconv.Atoi(m[2])
	v := m[1]
	if ahead != 0 {
		v += fmt.Sprintf("+%d", ahead)
	}
	if m[4] != "" {
		v += "-modified"
	}
	return Info{Version: v, Tag: m[1], Ahead: ahead, Commit: m[3], Modified: m[4] != ""}, true
}

// Current is this checkout's version.
func Current() Info {
	info, ok := ParseDescribe(Git("describe", "--tags", "--long", "--dirty", "--match", "v[0-9]*"))
	if !ok { // no release tag reachable (a fresh clone without tags)
		info = Info{Version: "unreleased", Commit: Git("rev-parse", "--short", "HEAD")}
	}
	info.Date = Git("log", "-1", "--format=%cs")
	return info
}

func init() {
	cli.Register(cli.Command{Name: "version", Help: "this checkout's version (dev version)", Run: func(args []string, stdout, stderr io.Writer) int {
		v := Current()
		commit, date := v.Commit, v.Date
		if commit == "" {
			commit = "no git"
		}
		if date == "" {
			date = "?"
		}
		fmt.Fprintf(stdout, "tinyguy %s (%s, %s)\n", v.Version, commit, date)
		return 0
	}})
}
