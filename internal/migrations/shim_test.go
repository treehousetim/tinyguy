package migrations

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
)

// The migrations/NNNN-*.py shims, run the way a Python upgrader runs a migration
// (upgrade.py's _run_migration child; tests/test_migration_process.py): each runs the
// checkout's program, `bin/tinyguy migrate run NNNN`, after setup/build-tinyguy.sh when the
// checkout has it.

// pythonChild is the Python upgrader's child, as it runs each migration file.
const pythonChild = "import importlib.util, sys\n" +
	"spec = importlib.util.spec_from_file_location('tinyguy_migration', sys.argv[1])\n" +
	"mod = importlib.util.module_from_spec(spec); spec.loader.exec_module(mod)\n" +
	"try:\n" +
	"    note = mod.run({'repo': sys.argv[2], 'log': lambda line: print(line, file=sys.stderr)})\n" +
	"except Exception as e:\n" +
	"    print(str(e) or type(e).__name__, file=sys.stderr); sys.exit(1)\n" +
	"print(note or '')\n"

// runShim runs migrations/<stem>.py for a checkout at repo; it returns the exit status,
// stdout and stderr.
func runShim(t *testing.T, stem, repo string) (int, string, string) {
	t.Helper()
	cmd := exec.Command("python3", "-c", pythonChild, filepath.Join(config.RepoRoot, "migrations", stem+".py"), repo)
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, out.String(), errb.String()
}

func writeScript(t *testing.T, path, body string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestShimsRunTheProgram(t *testing.T) {
	needPython(t)
	repo := t.TempDir()
	writeScript(t, filepath.Join(repo, "bin", "tinyguy"),
		"echo \"  a log line\" >&2\necho first\necho \"note: $* in $TINYGUY_REPO\"\n")
	for _, stem := range stems() {
		code, out, errb := runShim(t, stem, repo)
		want := "note: migrate run " + stem[:4] + " in " + repo + "\n"
		if code != 0 || out != want || errb != "  a log line\n" {
			t.Errorf("%s: %d %q %q", stem, code, out, errb)
		}
	}
}

func TestShimFailureIsReportedByItsMessage(t *testing.T) {
	needPython(t)
	repo := t.TempDir()
	writeScript(t, filepath.Join(repo, "bin", "tinyguy"), "echo \"  working\" >&2\necho \"disk full\" >&2\nexit 1\n")
	code, _, errb := runShim(t, "0001-messaging-plugin", repo)
	if code != 1 || errb != "  working\ndisk full\ndisk full\n" {
		t.Errorf("%d %q", code, errb)
	}
	// without the program
	os.Remove(filepath.Join(repo, "bin", "tinyguy"))
	code, _, errb = runShim(t, "0001-messaging-plugin", repo)
	if want := filepath.Join(repo, "bin", "tinyguy") + " isn't there: this release's migrations run in its program\n"; code != 1 || errb != want {
		t.Errorf("%d %q", code, errb)
	}
}

func TestShimMakesTheProgramFirst(t *testing.T) {
	needPython(t)
	repo := t.TempDir()
	// setup/build-tinyguy.sh makes bin/tinyguy for the commit (here: writes a script)
	writeScript(t, filepath.Join(repo, "setup", "build-tinyguy.sh"),
		"echo \"made the program\"\nmkdir -p bin\nprintf '#!/bin/sh\\necho ran $3\\n' > bin/tinyguy\nchmod 755 bin/tinyguy\n")
	code, out, errb := runShim(t, "0003-personal-lists", repo)
	if code != 0 || out != "ran 0003\n" || errb != "made the program\n" {
		t.Errorf("%d %q %q", code, out, errb)
	}
	writeScript(t, filepath.Join(repo, "setup", "build-tinyguy.sh"), "echo \"building\"\necho \"NOT OK: no Go toolchain (go)\" >&2\nexit 1\n")
	code, _, errb = runShim(t, "0003-personal-lists", repo)
	if code != 1 || !strings.HasSuffix(errb, "setup/build-tinyguy.sh failed: NOT OK: no Go toolchain (go)\n") {
		t.Errorf("%d %q", code, errb)
	}
}
