package person

import (
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/refused"
)

// TestMain lets this test binary be the child: `<test binary> __person <name>`.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "__person" {
		os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

func init() {
	Register("test.echo", func(a []json.RawMessage) (any, error) {
		var s string
		var n int
		if err := Args(a, &s, &n); err != nil {
			return nil, err
		}
		fmt.Println("this goes to stderr, not into the answer")
		return map[string]any{"s": s, "n": n, "umask_dir": os.Getenv("HOME")}, nil
	})
	Register("test.refuse", func(a []json.RawMessage) (any, error) { return nil, refused.New("no, not that") })
	Register("test.fail", func(a []json.RawMessage) (any, error) { return nil, fmt.Errorf("broken") })
}

// fakeAccounts points pwd at files naming the current account, so RunAs can look it up.
func fakeAccounts(t *testing.T) string {
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	d := t.TempDir()
	home := filepath.Join(d, "home")
	os.Mkdir(home, 0o700)
	os.WriteFile(filepath.Join(d, "passwd"), []byte(fmt.Sprintf("%s:x:%s:%s::%s:/bin/bash\n", me.Username, me.Uid, me.Gid, home)), 0o644)
	os.WriteFile(filepath.Join(d, "group"), []byte(fmt.Sprintf("me:x:%s:\nextra:x:4242:%s\n", me.Gid, me.Username)), 0o644)
	oldP, oldG := pwd.PasswdFile, pwd.GroupFile
	pwd.PasswdFile, pwd.GroupFile = filepath.Join(d, "passwd"), filepath.Join(d, "group")
	t.Cleanup(func() { pwd.PasswdFile, pwd.GroupFile = oldP, oldG })
	return me.Username
}

func TestRunAsChildProcess(t *testing.T) {
	me := fakeAccounts(t)
	old := Exe
	Exe = os.Args[0]
	defer func() { Exe = old }()
	got, err := Call[map[string]any](me, "test.echo", 0, "hi", 3)
	if err != nil {
		t.Fatal(err)
	}
	if got["s"] != "hi" || got["n"] != 3.0 || !strings.HasSuffix(got["umask_dir"].(string), "/home") {
		t.Fatal(got)
	}
	if _, err := RunAs(me, "test.refuse", nil, 0); !refused.Is(err) || err.Error() != "no, not that" {
		t.Fatal("a refusal comes back as one:", err)
	}
	if _, err := RunAs(me, "test.fail", nil, 0); err == nil || err.Error() != "test.fail as "+me+": Error: broken" {
		t.Fatal(err)
	}
	if _, err := RunAs(me, "test.nope", nil, 0); err == nil || !strings.Contains(err.Error(), "AttributeError") {
		t.Fatal(err)
	}
}

func TestInlineAndCoreFunctions(t *testing.T) {
	me := fakeAccounts(t)
	old := RunAs
	RunAs = Inline
	defer func() { RunAs = old }()
	d := t.TempDir()
	f := filepath.Join(d, "sub", "x.json")
	if err := Write(me, f, `{"a": 1}`, 0o640, 0o750); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(f); st.Mode().Perm() != 0o640 {
		t.Fatal(st.Mode())
	}
	kinds, err := Kinds(me, []string{f, filepath.Dir(f), filepath.Join(d, "none")}, 0)
	if err != nil || !reflect.DeepEqual(kinds, []string{"file", "dir", ""}) {
		t.Fatal(kinds, err)
	}
	var v map[string]int
	if ok, err := ReadJSON(me, f, &v); !ok || err != nil || v["a"] != 1 {
		t.Fatal(v, ok, err)
	}
	if _, ok, _ := ReadText(me, filepath.Join(d, "none")); ok {
		t.Fatal("missing file read")
	}
	links := filepath.Join(d, "links")
	os.MkdirAll(links, 0o700)
	os.Symlink("/etc/tinyguy/old", filepath.Join(links, "gone"))
	os.Symlink("/elsewhere", filepath.Join(links, "theirs"))
	os.WriteFile(filepath.Join(links, "file"), nil, 0o600)
	if err := Relink(me, links, map[string]string{"new": "/etc/tinyguy/new", "file": "/etc/tinyguy/f", "../x": "/etc/tinyguy/x"},
		[]string{"/etc/tinyguy/"}); err != nil {
		t.Fatal(err)
	}
	var names []string
	es, _ := os.ReadDir(links)
	for _, e := range es {
		names = append(names, e.Name())
	}
	if !reflect.DeepEqual(names, []string{"file", "new", "theirs"}) {
		t.Fatal(names)
	}
	if err := Unlink(me, f); err != nil || Unlink(me, f) != nil {
		t.Fatal("unlink twice", err)
	}
	if len(InlineCalls) == 0 {
		t.Fatal("calls recorded")
	}
}

func TestQuote(t *testing.T) {
	for in, want := range map[string]string{"": "''", "abc-1.2/x@y": "abc-1.2/x@y", "a b": "'a b'", "it's": `'it'"'"'s'`} {
		if Quote(in) != want {
			t.Error(in, Quote(in))
		}
	}
}

func TestAsUserAsMyself(t *testing.T) {
	me := fakeAccounts(t)
	in := "from stdin"
	r, err := AsUser(me, []string{"sh", "-c", `cat; echo " $HOME $USER"; exit 3`}, Opts{Stdin: &in, ExtraEnv: map[string]string{"X": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Code != 3 || !strings.HasPrefix(r.Stdout, "from stdin ") || !strings.Contains(r.Stdout, "/home "+me) {
		t.Fatalf("%+v", r)
	}
}
