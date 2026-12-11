package person

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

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

func TestCappedKeepsTheFirstBytes(t *testing.T) {
	c := &capped{max: 5}
	for _, s := range []string{"abc", "defg", "hij"} {
		if n, err := c.Write([]byte(s)); n != len(s) || err != nil {
			t.Fatal(n, err)
		}
	}
	if c.String() != "abcde" || !c.cut {
		t.Fatal(c.String(), c.cut)
	}
}

func TestReadsLargerThanMaxRead(t *testing.T) {
	d := t.TempDir()
	big := filepath.Join(d, "big.json")
	b := make([]byte, MaxRead+1)
	for i := range b {
		b[i] = ' '
	}
	b[0] = '1'
	os.WriteFile(big, b, 0o600)
	want := big + " is larger than 8 MB"
	if _, ok, err := UReadText(big); ok || err == nil || err.Error() != want {
		t.Fatal(ok, err)
	}
	if v, err := UReadJSON(big); v != nil || err == nil || err.Error() != want {
		t.Fatal(v, err)
	}
	// exactly MaxRead bytes still read
	os.WriteFile(big, b[:MaxRead], 0o600)
	if v, err := UReadJSON(big); err != nil || v != 1.0 {
		t.Fatal(v, err)
	}
	if s, ok, err := UReadText(big); err != nil || !ok || len(s) != MaxRead {
		t.Fatal(len(s), ok, err)
	}
	// through RunAs, the refusal-free error names the file and the limit
	me := fakeAccounts(t)
	old := RunAs
	RunAs = Inline
	defer func() { RunAs = old }()
	os.WriteFile(big, b, 0o600)
	if _, _, err := ReadText(me, big); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatal(err)
	}
	if _, err := ReadJSON(me, big, new(any)); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatal(err)
	}
	if ok, err := ReadJSON(me, filepath.Join(d, "none"), new(any)); ok || err != nil {
		t.Fatal("a missing file is still not an error", ok, err)
	}
}

func TestAsUserKeepsTheFirstMaxOutputBytes(t *testing.T) {
	me := fakeAccounts(t)
	r, err := AsUser(me, []string{"sh", "-c", fmt.Sprintf("head -c %d /dev/zero; echo oops >&2", MaxOutput+1000)}, Opts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Stdout) != MaxOutput || !r.Truncated || r.Code != 0 {
		t.Fatal(len(r.Stdout), r.Truncated, r.Code)
	}
	if r.Stderr != "oops\n(its output was larger than 16 MB; only the first 16 MB were kept)\n" {
		t.Fatalf("%q", r.Stderr)
	}
}

func init() {
	Register("test.flood", func(a []json.RawMessage) (any, error) {
		os.Stdout.Write(make([]byte, MaxOutput+10)) // the child's stdout is its stderr
		return strings.Repeat("x", MaxOutput+10), nil
	})
}

func TestRunAsAnswerLargerThanMaxOutput(t *testing.T) {
	me := fakeAccounts(t)
	old := Exe
	Exe = os.Args[0]
	defer func() { Exe = old }()
	_, err := RunAs(me, "test.flood", nil, 0)
	if err == nil || err.Error() != "test.flood as "+me+" failed: its answer is larger than 16 MB" {
		t.Fatal(err)
	}
}

func TestTimeoutKillsTheWholeProcessGroup(t *testing.T) {
	me := fakeAccounts(t)
	mark := filepath.Join(t.TempDir(), "left")
	// the shell starts a child that would write the mark after the timeout
	_, err := AsUser(me, []string{"sh", "-c", fmt.Sprintf("(sleep 2; touch %s) & sleep 30", Quote(mark))}, Opts{Timeout: 300 * time.Millisecond})
	if !IsTimeout(err) {
		t.Fatal(err)
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the child the command started ran on after the timeout")
	}
}

func init() {
	Register("test.spawn", func(a []json.RawMessage) (any, error) {
		var mark string
		if err := Args(a, &mark); err != nil {
			return nil, err
		}
		// a program the function starts, still running when the timeout comes
		return nil, exec.Command("sh", "-c", "sleep 2; touch "+Quote(mark)).Run()
	})
}

func TestRunAsTimeoutKillsTheWholeProcessGroup(t *testing.T) {
	me := fakeAccounts(t)
	old := Exe
	Exe = os.Args[0]
	defer func() { Exe = old }()
	mark := filepath.Join(t.TempDir(), "left")
	_, err := RunAs(me, "test.spawn", []any{mark}, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "took longer than 0.3s") {
		t.Fatal(err)
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the program the function started ran on after the timeout")
	}
}
