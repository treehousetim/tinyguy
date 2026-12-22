package projects

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/cleanup/cleanuptest"
)

// CopyScript's line for a clone ends with how it compares with GitHub as last fetched.
func TestCopyScriptComparesWithGitHub(t *testing.T) {
	home := t.TempDir()
	cleanuptest.GitEnv(t)
	projects := filepath.Join(home, "projects")
	os.MkdirAll(projects, 0o755)
	web := cleanuptest.PushedClone(t, projects, "web", map[string]string{"a.txt": "one\n"})
	line := func() []string {
		cmd := exec.Command("bash", "-c", CopyScript, "copies", "web")
		cmd.Env = append(os.Environ(), "HOME="+home)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimRight(string(out), "\n"), "\t")
	}
	if x := line(); len(x) != 11 || x[7] != "0" || x[8] != "0" || len(x[9]) != 10 {
		t.Fatalf("%q", x)
	}
	cleanuptest.Write(t, filepath.Join(web, "a.txt"), "two\n")
	cleanuptest.Git(t, web, "commit", "-qam", "Two")
	cleanuptest.Git(t, web, "remote", "set-head", "origin", "main")
	if x := line(); x[7] != "0" || x[8] != "1" || x[10] != "main" {
		t.Fatalf("%q", x)
	}
	cleanuptest.Git(t, web, "switch", "-qc", "try") // a branch GitHub doesn't have
	if x := line(); x[2] != "try" || x[7] != "" || x[8] != "1" {
		t.Fatalf("%q", x)
	}
}
