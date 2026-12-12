package aptjob

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	State = filepath.Join(testenv.Root, "apt-upgrade.json")
	UnitActive = func() bool { panic("systemctl in a test without its fake") }
	Runner = func([]string, time.Duration) (CmdResult, error) { panic("systemd-run in a test without its fake") }
	Exec = func(context.Context, []string, []string, func(string)) (int, error) {
		panic("apt-get in a test without its fake")
	}
	code := m.Run()
	done()
	os.Exit(code)
}

func fakeClock(t *testing.T, at int64) {
	old := Now
	Now = func() time.Time { return time.Unix(at, 0) }
	t.Cleanup(func() { Now = old })
}

type ran struct {
	args, env []string
	state     map[string]any // the state file while it ran
}

// fakeExec answers each command with its exit status from codes (0 when missing) and two
// lines of output, and records it and the state file as it was meanwhile.
func fakeExec(t *testing.T, state string, codes map[string]int, err error) *[]ran {
	var seen []ran
	old := Exec
	Exec = func(ctx context.Context, args, env []string, line func(string)) (int, error) {
		seen = append(seen, ran{args, env, ReadState(state)})
		last := args[len(args)-1]
		line("\x1b[1m" + last + " line 1\x1b[0m")
		line(last + " line 2")
		if err != nil {
			return -1, err
		}
		return codes[last], nil
	}
	t.Cleanup(func() { Exec = old })
	return &seen
}

func TestRunStates(t *testing.T) {
	state := filepath.Join(t.TempDir(), "apt-upgrade.json")
	fakeClock(t, 1000)
	seen := fakeExec(t, state, nil, nil)
	st := Run("alice@example.com", state, 0)
	if len(*seen) != 3 || !reflect.DeepEqual((*seen)[0].args, []string{"dpkg", "--configure", "-a"}) ||
		!reflect.DeepEqual((*seen)[1].args, []string{"apt-get", "update"}) ||
		!reflect.DeepEqual((*seen)[2].args, []string{"apt-get", "-y", "-o", "Dpkg::Options::=--force-confdef", "-o",
			"Dpkg::Options::=--force-confold", "upgrade"}) {
		t.Fatal(*seen)
	}
	for _, r := range *seen {
		if !reflect.DeepEqual(r.env, []string{"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=a", "LC_ALL=C"}) {
			t.Fatal(r.env)
		}
		// running while the commands run
		if r.state["running"] != true || pystr.Str(r.state["started"]) != "1000" || r.state["actor"] != "alice@example.com" {
			t.Fatal(r.state)
		}
	}
	if !strings.Contains(pystr.Str((*seen)[2].state["output"]), "update line 2") {
		t.Fatal("the output is written as it comes", (*seen)[1].state)
	}
	d := ReadState(state)
	if st.Running || st.Error != "" || d["running"] != false || pystr.Str(d["finished"]) != "1000" || d["error"] != "" {
		t.Fatal(d)
	}
	want := "$ dpkg --configure -a\n-a line 1\n-a line 2\n$ apt-get update\nupdate line 1\nupdate line 2\n$ apt-get -y -o Dpkg::Options::=--force-confdef -o " +
		"Dpkg::Options::=--force-confold upgrade\nupgrade line 1\nupgrade line 2"
	if d["output"] != want {
		t.Fatalf("%q", d["output"])
	}
	if fi, _ := os.Stat(state); fi.Mode().Perm() != 0o644 {
		t.Fatal(fi.Mode())
	}
}

func TestRunStopsAtTheFirstFailure(t *testing.T) {
	state := filepath.Join(t.TempDir(), "apt-upgrade.json")
	seen := fakeExec(t, state, map[string]int{"update": 100}, nil)
	st := Run("alice@example.com", state, 0)
	if len(*seen) != 2 || st.Error != "apt-get update ended with exit status 100; the output says why" ||
		ReadState(state)["error"] != st.Error || ReadState(state)["running"] != false {
		t.Fatal(len(*seen), st.Error)
	}
}

func TestRunTimesOut(t *testing.T) {
	state := filepath.Join(t.TempDir(), "apt-upgrade.json")
	fakeExec(t, state, nil, context.DeadlineExceeded)
	if st := Run("", state, 0); st.Error != "dpkg ran longer than 30 minutes and was stopped" {
		t.Fatal(st.Error)
	}
	// the deadline is the job's, for every command together
	var deadline time.Time
	Exec = func(ctx context.Context, args, env []string, line func(string)) (int, error) {
		deadline, _ = ctx.Deadline()
		return 0, nil
	}
	Run("", state, 0)
	if left := time.Until(deadline); left < 29*time.Minute || left > 30*time.Minute {
		t.Fatal(left)
	}
}

func TestOutputKeepsTheTail(t *testing.T) {
	state := filepath.Join(t.TempDir(), "apt-upgrade.json")
	Exec = func(ctx context.Context, args, env []string, line func(string)) (int, error) {
		for i := 0; i < 500; i++ {
			line(strings.Repeat("x", 40))
		}
		line("the end")
		return 0, nil
	}
	t.Cleanup(func() {
		Exec = func(context.Context, []string, []string, func(string)) (int, error) { panic("apt-get") }
	})
	st := Run("", state, 0)
	if len(st.Output) > OutputTail || !strings.HasSuffix(st.Output, "the end") {
		t.Fatal(len(st.Output))
	}
}

func TestStart(t *testing.T) {
	state := filepath.Join(t.TempDir(), "apt-upgrade.json")
	fakeClock(t, 2000)
	var cmd []string
	Runner = func(args []string, _ time.Duration) (CmdResult, error) {
		cmd = args
		if d := ReadState(state); d["running"] != true || pystr.Str(d["started"]) != "2000" {
			t.Error("running before the unit starts", d)
		}
		return CmdResult{}, nil
	}
	if why := Start("alice@example.com", state); why != "" {
		t.Fatal(why)
	}
	if strings.Join(cmd[:5], " ") != "systemd-run --quiet --collect --unit=tinyguy-apt-upgrade --property=RuntimeMaxSec=2100" ||
		!strings.HasSuffix(cmd[5], "/bin/tinyguy") || strings.Join(cmd[6:], " ") != "aptjob run --actor alice@example.com" {
		t.Fatal(cmd)
	}
	// systemd-run refuses: the state says why
	Runner = func([]string, time.Duration) (CmdResult, error) {
		return CmdResult{1, "Failed to start transient service unit: Unit tinyguy-apt-upgrade.service already exists.\n"}, nil
	}
	why := Start("alice@example.com", state)
	if why != "Failed to start transient service unit: Unit tinyguy-apt-upgrade.service already exists." {
		t.Fatal(why)
	}
	if d := ReadState(state); d["running"] != false || d["error"] != "couldn't start: "+why {
		t.Fatal(d)
	}
}

func TestRunning(t *testing.T) {
	state := filepath.Join(t.TempDir(), "apt-upgrade.json")
	yes, no := func() bool { return true }, func() bool { return false }
	if Running(state, yes) {
		t.Fatal("no state")
	}
	WriteState(map[string]any{"running": true}, state)
	if !Running(state, yes) || Running(state, no) {
		t.Fatal("running needs the unit active")
	}
	WriteState(map[string]any{"running": false}, state)
	if Running(state, yes) {
		t.Fatal("finished")
	}
}

func TestRebootRequired(t *testing.T) {
	d := t.TempDir()
	req, pkgs := filepath.Join(d, "reboot-required"), filepath.Join(d, "reboot-required.pkgs")
	if ok, p := RebootRequired(req, pkgs); ok || len(p) != 0 || p == nil {
		t.Fatal(ok, p)
	}
	os.WriteFile(pkgs, []byte("linux-image-6.12.121+deb13-amd64\n"), 0o644)
	if ok, _ := RebootRequired(req, pkgs); ok {
		t.Fatal("the .pkgs file alone isn't a request")
	}
	os.WriteFile(req, []byte("*** System restart required ***\n"), 0o644)
	os.WriteFile(pkgs, []byte("linux-image-6.12.121+deb13-amd64\nlibc6\n\nlinux-image-6.12.121+deb13-amd64\n  dbus \n"), 0o644)
	if ok, p := RebootRequired(req, pkgs); !ok || !reflect.DeepEqual(p, []string{"linux-image-6.12.121+deb13-amd64", "libc6", "dbus"}) {
		t.Fatal(ok, p)
	}
	os.Remove(pkgs)
	if ok, p := RebootRequired(req, pkgs); !ok || len(p) != 0 {
		t.Fatal(ok, p)
	}
}

func TestNotes(t *testing.T) {
	if n := Notes([]string{"curl", "libc6", "openssl"}); len(n) != 0 {
		t.Fatal(n)
	}
	n := Notes([]string{"linux-image-amd64", "tailscale", "docker-ce-cli", "curl", "containerd.io", "docker-ce",
		"linux-image-6.12.121+deb13-amd64", "docker-compose-plugin", "tailscale-archive-keyring"})
	want := []Note{
		{NoteDocker, "The system Docker restarts, so sites are unavailable for a few seconds (people's own Docker keeps running).",
			[]string{"containerd.io", "docker-ce", "docker-ce-cli", "docker-compose-plugin"}},
		{NoteTailscale, "The tailnet reconnects for a few seconds; this page reconnects by itself.", []string{"tailscale"}},
		{NoteKernel, "The kernel takes effect after a restart.", []string{"linux-image-6.12.121+deb13-amd64", "linux-image-amd64"}},
	}
	if !reflect.DeepEqual(n, want) {
		t.Fatal(n)
	}
	if n := Notes([]string{"linux-headers-amd64", "linux-libc-dev"}); len(n) != 0 {
		t.Fatal("headers aren't a kernel", n)
	}
}

func TestLineWriter(t *testing.T) {
	var got []string
	w := &lineWriter{line: func(s string) { got = append(got, s) }}
	w.Write([]byte("Get:1 a\nGet:2 "))
	w.Write([]byte("b\r\n\nReading 50%\rReading 100%\nlast"))
	w.flush()
	if !reflect.DeepEqual(got, []string{"Get:1 a", "Get:2 b", "Reading 50%", "Reading 100%", "last"}) {
		t.Fatal(got)
	}
}

func TestMainRefusesWithoutRoot(t *testing.T) {
	old := Geteuid
	Geteuid = func() int { return 1000 }
	defer func() { Geteuid = old }()
	var out, errb strings.Builder
	if code := Main([]string{"run"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "for root") {
		t.Fatal(code, errb.String())
	}
	if code := Main([]string{"nope"}, &out, &errb); code != 2 {
		t.Fatal(code)
	}
}
