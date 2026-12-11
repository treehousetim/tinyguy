package agentjob

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	State = filepath.Join(testenv.Root, "agents-apply.json")
	Pending = filepath.Join(testenv.Root, "agents-apply.pending")
	UnitActive = func() bool { return false }
	code := m.Run()
	done()
	os.Exit(code)
}

func fakeRunner(t *testing.T, r CmdResult) *[][]string {
	ran := &[][]string{}
	saved := Runner
	t.Cleanup(func() { Runner = saved })
	Runner = func(args []string, timeout time.Duration) (CmdResult, error) {
		*ran = append(*ran, args)
		return r, nil
	}
	return ran
}

func TestStartUnit(t *testing.T) {
	state := filepath.Join(t.TempDir(), "s.json")
	ran := fakeRunner(t, CmdResult{})
	if why := StartUnit("update", state); why != "" {
		t.Fatal(why)
	}
	cmd := (*ran)[0]
	if !reflect.DeepEqual(cmd[:5], []string{"systemd-run", "--quiet", "--collect", "--unit=tinyguy-agents-apply", "--property=TimeoutStartSec=3600"}) ||
		!strings.HasSuffix(cmd[5], "/bin/tinyguy") || !reflect.DeepEqual(cmd[6:], []string{"agentjob", "run", "--kind", "update"}) {
		t.Fatal(cmd)
	}
	st := ReadState(state)
	if st["running"] != true || st["kind"] != "update" {
		t.Fatal(st)
	}
	b, _ := os.ReadFile(state)
	if !strings.HasPrefix(string(b), "{\n \"running\": true,\n \"kind\": \"update\",\n \"started\": ") {
		t.Fatal(string(b))
	}
	fakeRunner(t, CmdResult{Code: 1, Stderr: "first\nUnit tinyguy-agents-apply.service already exists.\n"})
	if why := StartUnit("apply", state); why != "Unit tinyguy-agents-apply.service already exists." {
		t.Fatal(why)
	}
	if st := ReadState(state); st["running"] != false || st["error"] != "couldn't start: Unit tinyguy-agents-apply.service already exists." {
		t.Fatal(st)
	}
}

func TestStartPending(t *testing.T) {
	d := t.TempDir()
	path, state := filepath.Join(d, "p"), filepath.Join(d, "s.json")
	var said []string
	say := func(s string) { said = append(said, s) }
	if StartPending(false, path, state, nil, say) != 0 || len(said) != 0 {
		t.Fatal(said) // nothing asked for
	}
	if err := Request("  migration 0002: agy  \n", path); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "migration 0002: agy\n" {
		t.Fatal(string(b))
	}
	StartPending(true, path, state, nil, say)
	if said[0] != "would install the turned-on agents for each person (migration 0002: agy)" {
		t.Fatal(said)
	}
	ran := fakeRunner(t, CmdResult{})
	if StartPending(false, path, state, nil, say) != 0 || len(*ran) != 1 {
		t.Fatal(said)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("the request stays")
	}
	if !strings.HasPrefix(said[len(said)-1], "started installing the turned-on agents for each person (migration 0002: agy;") {
		t.Fatal(said)
	}
	// running already: not started again
	Request("again", path)
	if StartPending(false, path, state, func() bool { return true }, say) != 0 || len(*ran) != 1 {
		t.Fatal(said)
	}
	if said[len(said)-1] != "the agents job is running already (again); it installs the turned-on agents" {
		t.Fatal(said)
	}
	// didn't start
	Request("third", path)
	fakeRunner(t, CmdResult{Code: 1, Stderr: "no systemd"})
	if StartPending(false, path, state, func() bool { return false }, say) != 1 {
		t.Fatal(said)
	}
	if said[len(said)-1] != "NOT OK: the agents job didn't start: no systemd" {
		t.Fatal(said)
	}
}

func TestRunning(t *testing.T) {
	state := filepath.Join(t.TempDir(), "s.json")
	if Running(state, func() bool { return true }) {
		t.Fatal("no state")
	}
	WriteState(map[string]any{"running": true}, state)
	if !Running(state, func() bool { return true }) || Running(state, func() bool { return false }) {
		t.Fatal("running")
	}
}

func TestMainCommands(t *testing.T) {
	var out, errb bytes.Buffer
	Geteuid = func() int { return 1000 }
	defer func() { Geteuid = os.Geteuid }()
	if Main([]string{"run"}, &out, &errb) != 2 || !strings.Contains(errb.String(), "agentjob run is for root") {
		t.Fatal(errb.String())
	}
	if Main([]string{"nope"}, &out, &errb) != 2 || Main([]string{"run", "--kind", "auto"}, &out, &errb) != 2 {
		t.Fatal(errb.String())
	}
	out.Reset()
	if Main([]string{"status"}, &out, &errb) != 0 || !strings.HasPrefix(out.String(), "{") {
		t.Fatal(out.String())
	}
}
