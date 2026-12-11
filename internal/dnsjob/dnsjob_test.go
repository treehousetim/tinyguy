package dnsjob

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/dnsprovider"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	State = filepath.Join(testenv.Root, "dns-apply.json")
	dnsprovider.DNSEnv = filepath.Join(testenv.Root, "dns.env")
	dnsprovider.LegacyDOEnv = filepath.Join(testenv.Root, "do.env")
	code := m.Run()
	done()
	os.Exit(code)
}

func get(o *pyjson.Ordered, k string) any {
	v, _ := o.Get(k)
	return v
}

func TestOutputScrubbedAndState(t *testing.T) {
	state := filepath.Join(t.TempDir(), "dns-apply.json")
	st := Run(state, []string{"sh", "-c", "echo building; echo 'token tok-abcdef123 rejected'; exit 0"}, []string{"tok-abcdef123"})
	if get(st, "running") != false || get(st, "error") != "" {
		t.Fatal(pyjson.String(st))
	}
	if !strings.Contains(get(st, "output").(string), "token [hidden] rejected") {
		t.Error(get(st, "output"))
	}
	saved := ReadState(state)
	if strings.Contains(pyjson.String(saved), "tok-abcdef123") {
		t.Error("the secret is in the state file")
	}
	if fi, _ := os.Stat(state); fi.Mode().Perm() != 0o644 {
		t.Error(fi.Mode())
	}
	if got := saved.Keys(); !reflect.DeepEqual(got, []string{"running", "started", "finished", "error", "output"}) {
		t.Error(got)
	}
	st = Run(state, []string{"sh", "-c", "echo NOT OK; exit 1"}, []string{})
	if !strings.Contains(get(st, "error").(string), "exit 1") {
		t.Error(get(st, "error"))
	}
	if Running(state, func() bool { return true }) {
		t.Error("finished, not running")
	}
}

func TestOutputLinesColorsAndCarriageReturns(t *testing.T) {
	state := filepath.Join(t.TempDir(), "dns-apply.json")
	st := Run(state, []string{"sh", "-c", `printf '\033[32mok\033[0m\r\nstep 1\rstep 2\n'`}, []string{})
	if got := get(st, "output"); got != "ok\nstep 1\nstep 2" {
		t.Errorf("%q", got)
	}
	st = Run(state, []string{filepath.Join(t.TempDir(), "no-such-program")}, []string{})
	if !strings.HasPrefix(get(st, "output").(string), "couldn't run install.sh: ") ||
		get(st, "error") != "install.sh reported a problem (exit -1); the output's NOT OK lines say what" {
		t.Error(pyjson.String(st))
	}
}

func TestSecretsFromFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "dns.env")
	os.WriteFile(f, []byte("A=short\nB=longer-value\nC=x\n"), 0o600)
	if got := Secrets(f); !reflect.DeepEqual(got, []string{"longer-value", "short"}) {
		t.Error(got)
	}
}

func TestRunningAndReadState(t *testing.T) {
	state := filepath.Join(t.TempDir(), "s.json")
	if ReadState(state).Len() != 0 {
		t.Error("missing: {}")
	}
	WriteState(pyjson.NewOrdered("running", true), state)
	if !Running(state, func() bool { return true }) || Running(state, func() bool { return false }) {
		t.Error("running needs the state and the unit")
	}
	os.WriteFile(state, []byte("[1]"), 0o644)
	if ReadState(state).Len() != 0 {
		t.Error("not an object: {}")
	}
}

func TestMainStatus(t *testing.T) {
	WriteState(pyjson.NewOrdered("running", false, "started", 5, "error", ""), "")
	var out, errb bytes.Buffer
	if Main([]string{"status"}, &out, &errb) != 0 || out.String() != "{\n \"running\": false,\n \"started\": 5,\n \"error\": \"\"\n}\n" {
		t.Errorf("%q %q", out.String(), errb.String())
	}
	if Main([]string{"go"}, &out, &errb) != 2 {
		t.Error("invalid choice")
	}
}
