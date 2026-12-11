package serve

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	SeedRoot = filepath.Join(testenv.Root, "seed")
	DopplerDir = filepath.Join(testenv.Root, "doppler")
	SubuidFile = filepath.Join(testenv.Root, "subuid")
	code := m.Run()
	done()
	os.Exit(code)
}

// write writes a file (and its folders).
func write(t *testing.T, p, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

// detectText writes the copy's .tinyguy.toml and detects it.
func detectText(t *testing.T, copy, text string) Recipe {
	t.Helper()
	write(t, filepath.Join(copy, RecipeFile), text)
	return Detect(copy)
}

// fakeRun replaces Run for the test; fn answers each command.
func fakeRun(t *testing.T, fn func(c Cmd) (Result, error)) {
	t.Helper()
	old := Run
	Run = fn
	t.Cleanup(func() { Run = old })
}

// atHome makes Home() the given folder for the test.
func atHome(t *testing.T, home string) {
	t.Helper()
	old := Home
	Home = func() string { return home }
	t.Cleanup(func() { Home = old })
}

// quiet sends the runner's own output to a buffer for the test.
func quiet(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	oo, oe := Stdout, Stderr
	Stdout, Stderr = &b, &b
	t.Cleanup(func() { Stdout, Stderr = oo, oe })
	return &b
}

// mainOut runs the command and returns its exit status and output.
func mainOut(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	rc := Main(args, &out, &errb)
	return rc, out.String(), errb.String()
}

func contains(t *testing.T, s, sub string) {
	t.Helper()
	if !strings.Contains(s, sub) {
		t.Errorf("%q\ndoesn't contain %q", s, sub)
	}
}
