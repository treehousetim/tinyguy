// Package cleanuptest is what the tests of internal/cleanup and internal/helper/copies
// share: git repositories with a pushed origin, and a fake docker, systemctl and tmux on
// PATH (tests/test_cleanup.py's pushed_clone and Fakes).
package cleanuptest

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/cleanup"
	"github.com/treehousetim/tinyguy/internal/serve"
)

// GitEnv makes commits in tests work without the machine's git settings.
func GitEnv(t *testing.T) {
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com", "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL": "/dev/null"} {
		t.Setenv(k, v)
	}
}

// Git runs git in cwd; its output.
func Git(t *testing.T, cwd string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = cwd
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, errb.String())
	}
	return out.String()
}

// Write writes a file, its folders made.
func Write(t *testing.T, p, text string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// PushedClone is a bare origin and a clone of it at root/<name>, with one commit pushed
// (main). files nil is a README.
func PushedClone(t *testing.T, root, name string, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	GitEnv(t)
	origin := filepath.Join(root, ".origins", name+".git")
	os.MkdirAll(filepath.Dir(origin), 0o755)
	Git(t, root, "init", "-q", "--bare", "-b", "main", origin)
	c := filepath.Join(root, name)
	Git(t, root, "clone", "-q", origin, c)
	Git(t, c, "checkout", "-q", "-B", "main")
	if files == nil {
		files = map[string]string{"README.md": "one\ntwo\n"}
	}
	for rel, text := range files {
		Write(t, filepath.Join(c, rel), text)
	}
	Write(t, filepath.Join(c, ".gitignore"), "ignored/\n")
	Git(t, c, "add", "-A")
	Git(t, c, "commit", "-qm", "first")
	Git(t, c, "push", "-q", "-u", "origin", "main")
	return c
}

// docker is the fake docker: state in $FAKE_DOCKER/{containers,volumes}/<project> (one id
// a line), every call logged in $FAKE_DOCKER/log.
const docker = `#!/bin/bash
d=$FAKE_DOCKER
echo "$*" >> "$d/log"
mkdir -p "$d/containers" "$d/volumes"
a=("$@")
filter="" proj="" format=""
for ((i=0; i<${#a[@]}; i++)); do
  case "${a[$i]}" in
    --filter) filter=${a[$((i+1))]#label=com.docker.compose.project=} ;;
    --project-name) proj=${a[$((i+1))]} ;;
    --format) format=1 ;;
  esac
done
drop() { # remove these ids from every file in a folder
  local dir=$1; shift
  for f in "$dir"/*; do
    [ -f "$f" ] || continue
    for id in "$@"; do grep -vxF -- "$id" "$f" > "$f.new"; mv "$f.new" "$f"; done
  done
}
case "$1" in
  info) echo 27.0 ;;
  compose) case " $* " in *" down "*) rm -f "$d/containers/$proj" ;; esac ;;
  volume) case "$2" in
    ls) cat "$d/volumes/$filter" 2>/dev/null ;;
    rm) shift 2; [ "$1" = -f ] && shift; drop "$d/volumes" "$@" ;;
  esac ;;
  ps) [ -z "$format" ] && cat "$d/containers/$filter" 2>/dev/null ;;
  rm) shift; [ "$1" = -f ] && shift; drop "$d/containers" "$@" ;;
esac
exit 0
`

// Fakes is a fake docker, systemctl and tmux on PATH, and the runtime folder.
type Fakes struct {
	Root, Bin, Fake string
}

// NewFakes puts the fakes on PATH for this test.
func NewFakes(t *testing.T) *Fakes {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	root := t.TempDir()
	f := &Fakes{Root: root, Bin: filepath.Join(root, "bin"), Fake: filepath.Join(root, "fake")}
	os.MkdirAll(f.Bin, 0o755)
	os.MkdirAll(f.Fake, 0o755)
	os.MkdirAll(filepath.Join(root, "run"), 0o755)
	os.WriteFile(filepath.Join(f.Bin, "docker"), []byte(docker), 0o755)
	os.WriteFile(filepath.Join(f.Bin, "systemctl"), []byte("#!/bin/sh\necho \"$@\" >> \"$FAKE_DOCKER/systemctl\"\n"+
		"case \" $* \" in *\" is-active \"*) exit 3 ;; esac\nexit 0\n"), 0o755)
	os.WriteFile(filepath.Join(f.Bin, "tmux"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	t.Setenv("PATH", f.Bin+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_DOCKER", f.Fake)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "run"))
	return f
}

// Volumes sets the fake docker's volumes by compose project (and no containers).
func (f *Fakes) Volumes(byProject map[string][]string) {
	os.RemoveAll(filepath.Join(f.Fake, "volumes"))
	os.RemoveAll(filepath.Join(f.Fake, "containers"))
	os.MkdirAll(filepath.Join(f.Fake, "volumes"), 0o755)
	for p, vs := range byProject {
		text := strings.Join(vs, "\n")
		if text != "" {
			text += "\n"
		}
		os.WriteFile(filepath.Join(f.Fake, "volumes", p), []byte(text), 0o644)
	}
}

// VolumesLeft is the fake docker's volumes by compose project.
func (f *Fakes) VolumesLeft() map[string][]string {
	out := map[string][]string{}
	entries, _ := os.ReadDir(filepath.Join(f.Fake, "volumes"))
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(f.Fake, "volumes", e.Name()))
		vs := strings.Fields(string(b))
		sort.Strings(vs)
		if vs == nil {
			vs = []string{}
		}
		out[e.Name()] = vs
	}
	return out
}

// Log is every docker call.
func (f *Fakes) Log() string {
	b, _ := os.ReadFile(filepath.Join(f.Fake, "log"))
	return string(b)
}

// Systemctl is every systemctl call.
func (f *Fakes) Systemctl() string {
	b, _ := os.ReadFile(filepath.Join(f.Fake, "systemctl"))
	return string(b)
}

// ServeFakes stands in for what internal/serve doesn't have yet (its pending stubs panic):
// a copy with compose.yml is served with compose, under its own project name. Nothing
// changes where serve has it.
func ServeFakes(t *testing.T) {
	old := cleanup.Serve
	t.Cleanup(func() { cleanup.Serve = old })
	ported := func(f func()) (ok bool) {
		defer func() {
			if recover() != nil {
				ok = false
			}
		}()
		f()
		return true
	}
	dir := t.TempDir()
	if !ported(func() { serve.Detect(dir) }) {
		cleanup.Serve.Detect = func(copy string) serve.Recipe {
			r := serve.Recipe{Dir: "."}
			if _, err := os.Stat(filepath.Join(copy, "compose.yml")); err == nil {
				r.ComposeFiles = []string{"compose.yml"}
			}
			return r
		}
	}
	if !ported(func() { serve.ProjectName(dir, "x", dir, serve.Recipe{}, nil) }) {
		cleanup.Serve.ProjectName = func(home, name, copy string, r serve.Recipe, env map[string]string) (string, string) {
			return cleanup.Serve.CopyProject(name), ""
		}
	}
	if !ported(func() { serve.FixedProject(dir, serve.Recipe{}) }) {
		cleanup.Serve.FixedProject = func(string, serve.Recipe) (string, string) { return "", "" }
	}
	if !ported(func() { serve.StartedHere(dir, "x", map[string]string{}) }) {
		cleanup.Serve.StartedHere = func(string, string, map[string]string) map[string]bool { return map[string]bool{} }
	}
}
