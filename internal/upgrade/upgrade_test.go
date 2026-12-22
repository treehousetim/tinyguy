package upgrade

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/version"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	StatePath = filepath.Join(testenv.Root, "upgrade.json")
	DonePath = filepath.Join(testenv.Root, "migrations.done")
	code := m.Run()
	done()
	os.Exit(code)
}

// ---------------------------------------------------------------- test_core.py UpgradeTests

func TestVersionsAndPending(t *testing.T) {
	if v, ok := ParseTag("v0.12.3"); !ok || v != [3]int{0, 12, 3} {
		t.Fatalf("ParseTag = %v %v", v, ok)
	}
	if _, ok := ParseTag("latest"); ok {
		t.Fatal("latest is a tag")
	}
	var rel []Release
	for _, tag := range []string{"v0.13.0", "v0.12.1", "v0.12.0", "v0.11.0"} {
		rel = append(rel, Release{Tag: tag})
	}
	var got []string
	for _, r := range Pending(rel, "v0.12.0") {
		got = append(got, r.Tag)
	}
	if !reflect.DeepEqual(got, []string{"v0.13.0", "v0.12.1"}) {
		t.Fatal(got)
	}
	if n := len(Pending(rel, "")); n != 4 { // no release yet: all are newer
		t.Fatal(n)
	}
}

func answer(code int, body string, header http.Header) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: header}
}

func TestFetchReleases(t *testing.T) {
	body := `[{"tag_name": "v0.2.0", "name": "v0.2.0", "body": "two", "html_url": "u2", "published_at": "d2"},
		{"tag_name": "v0.10.0", "body": "ten", "html_url": "u10"},
		{"tag_name": "v0.3.0-rc1", "body": "x"},
		{"tag_name": "v0.4.0", "draft": true},
		{"tag_name": "v0.5.0", "prerelease": true}]`
	var seen []string
	rel, err := FetchReleases("o/r", func(req *http.Request) (*http.Response, error) {
		seen = append(seen, req.URL.String())
		return answer(200, body, nil), nil
	}, filepath.Join(t.TempDir(), "cache.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rel) != 2 || rel[0].Tag != "v0.10.0" || rel[1].Tag != "v0.2.0" { // newest first, by number
		t.Fatal(rel)
	}
	if rel[0].Name != "v0.10.0" || rel[0].Notes != "ten" || rel[0].URL != "u10" || rel[1].Date != "d2" {
		t.Fatal(rel)
	}
	if !strings.Contains(seen[0], "/repos/o/r/releases") {
		t.Fatal(seen)
	}
}

func TestFetchReleasesAsksAgainWithTheETag(t *testing.T) {
	body := `[{"tag_name": "v0.2.0", "body": "two", "html_url": "u2"}]`
	cache := filepath.Join(t.TempDir(), "releases.json")
	if _, err := FetchReleases("o/r", func(req *http.Request) (*http.Response, error) {
		return answer(200, body, http.Header{"Etag": {`"abc"`}}), nil
	}, cache); err != nil {
		t.Fatal(err)
	}
	var sent []string
	unchanged := func(req *http.Request) (*http.Response, error) {
		sent = append(sent, req.Header.Get("If-None-Match"))
		return answer(304, "", nil), nil
	}
	rel, err := FetchReleases("o/r", unchanged, cache)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sent, []string{`"abc"`}) || len(rel) != 1 || rel[0].Tag != "v0.2.0" { // the kept list
		t.Fatal(sent, rel)
	}
	var he *HTTPError
	if _, err := FetchReleases("o/other", unchanged, cache); !errors.As(err, &he) || he.Code != 304 {
		t.Fatal("another repository: nothing kept for it", err)
	}
	if _, err := FetchReleases("o/gone", func(req *http.Request) (*http.Response, error) {
		return answer(404, "", nil), nil
	}, cache); err == nil || err.Error() != "GitHub has no public repository o/gone (a private one needs no release check)" {
		t.Fatal(err)
	}
}

// fakeMigrations runs a migration by its file's words: "raise <msg>" fails with msg, else
// "return <note>".
func fakeMigrations(t *testing.T) {
	old := runMigration
	runMigration = func(f string, log func(string)) (string, error) {
		b, _ := os.ReadFile(f)
		text := strings.TrimSpace(string(b))
		if msg, ok := strings.CutPrefix(text, "raise "); ok {
			return "", errors.New(msg)
		}
		return strings.TrimPrefix(text, "return "), nil
	}
	t.Cleanup(func() { runMigration = old })
}

func TestMigrationsRunInOrderOnce(t *testing.T) {
	fakeMigrations(t)
	d := t.TempDir()
	m, done := filepath.Join(d, "migrations"), filepath.Join(d, "done")
	os.Mkdir(m, 0o755)
	os.WriteFile(filepath.Join(m, "0002-second.py"), []byte("return two"), 0o644)
	os.WriteFile(filepath.Join(m, "0001-first.py"), []byte("return one"), 0o644)
	os.WriteFile(filepath.Join(m, "README.md"), []byte("not a migration"), 0o644)
	var said []string
	ran, err := RunMigrations(m, done, func(s string) { said = append(said, s) })
	if err != nil || !reflect.DeepEqual(ran, []string{"0001-first", "0002-second"}) {
		t.Fatal(ran, err)
	}
	if !reflect.DeepEqual(said, []string{"migration 0001-first.py: one", "migration 0002-second.py: two"}) {
		t.Fatal(said)
	}
	if ran, _ := RunMigrations(m, done, func(string) {}); len(ran) != 0 { // done: skipped
		t.Fatal(ran)
	}
	os.WriteFile(filepath.Join(m, "0003-broken.py"), []byte("raise disk full"), 0o644)
	os.WriteFile(filepath.Join(m, "0004-after.py"), []byte("return four"), 0o644)
	_, err = RunMigrations(m, done, func(string) {})
	var ue *Error
	if !errors.As(err, &ue) || err.Error() != "migration 0003-broken.py failed: disk full" {
		t.Fatal(err)
	}
	if got := DoneIDs(done); !reflect.DeepEqual(got, map[string]bool{"0001": true, "0002": true}) { // stops at the failure
		t.Fatal(got)
	}
}

// A migration runs in a process of the checkout's own program: its stderr lines are logged,
// its last stdout line is the note, and a failure's last stderr line is the reason.
func TestMigrationProcess(t *testing.T) {
	d := t.TempDir()
	bin := filepath.Join(d, "tinyguy")
	os.WriteFile(bin, []byte("#!/bin/sh\n"+
		"echo \"$1 $2 $3\" >&2\n"+
		"if [ \"$3\" = 0002 ]; then echo 'Traceback' >&2; echo 'disk full' >&2; exit 1; fi\n"+
		"echo first; echo 'moved 2 files'\n"), 0o755)
	oldBin := Binary
	Binary = func() string { return bin }
	t.Cleanup(func() { Binary = oldBin })
	var said []string
	note, err := runMigration(filepath.Join(d, "0001-a.py"), func(s string) { said = append(said, s) })
	if err != nil || note != "moved 2 files" || !reflect.DeepEqual(said, []string{"migrate run 0001"}) {
		t.Fatal(note, err, said)
	}
	if _, err := runMigration(filepath.Join(d, "0002-b.py"), func(string) {}); err == nil || err.Error() != "disk full" {
		t.Fatal(err)
	}
	os.WriteFile(bin, []byte("#!/bin/sh\nexit 3\n"), 0o755)
	if _, err := runMigration(filepath.Join(d, "0003-c.py"), func(string) {}); err == nil || err.Error() != "exit status 3" {
		t.Fatal(err)
	}
}

func TestSettings(t *testing.T) {
	f := filepath.Join(t.TempDir(), "c.toml")
	os.WriteFile(f, []byte("domain = \"example.com\"\n"), 0o644)
	if s := ReadSettings(f); s != (Settings{"release", false}) { // the defaults
		t.Fatal(s)
	}
	os.WriteFile(f, []byte("domain = \"example.com\"\n[upgrade]\nchannel = \"main\"\nauto = true\n"), 0o644)
	if s := ReadSettings(f); s != (Settings{"main", true}) {
		t.Fatal(s)
	}
	os.WriteFile(f, []byte("[upgrade]\nchannel = \"nightly\"\nauto = \"yes\"\n"), 0o644)
	if s := ReadSettings(f); s != (Settings{"release", false}) {
		t.Fatal(s)
	}
}

// ---------------------------------------------------------------- test_migration_process.py UpgradeEstimateTests

func ordered(t *testing.T, js string) *pyjson.Ordered {
	t.Helper()
	v, err := decodeOrdered([]byte(js))
	if err != nil {
		t.Fatal(err)
	}
	return v.(*pyjson.Ordered)
}

func TestEstimate(t *testing.T) {
	if e := Progress(ordered(t, `{}`)).Estimate; e != 0 {
		t.Fatal(e)
	}
	if e := Progress(ordered(t, `{"durations": [100, 200, 300]}`)).Estimate; e != 200 {
		t.Fatal(e)
	}
	// before lengths were kept: the last upgrade, when it worked
	if e := Progress(ordered(t, `{"started": 10, "finished": 130}`)).Estimate; e != 120 {
		t.Fatal(e)
	}
	if e := Progress(ordered(t, `{"started": 10, "finished": 130, "error": "x"}`)).Estimate; e != 0 {
		t.Fatal(e)
	}
	got := Progress(ordered(t, `{"running": true, "started": 500, "finished": 130, "durations": [90], "target": "v1"}`))
	want := ProgressInfo{Running: true, Started: 500, Finished: 130, Failed: false, Target: "v1", Estimate: 90}
	if got != want {
		t.Fatal(got)
	}
	if s := pyjson.String(got); s != `{"running": true, "started": 500, "finished": 130, "failed": false, "target": "v1", "estimate": 90}` {
		t.Fatal(s)
	}
	if e := Progress(ordered(t, `{"durations": [1, 2]}`)).Estimate; e != 2 { // round(1.5): Python rounds half to even
		t.Fatal(e)
	}
}

// ---------------------------------------------------------------- test_system.py StripAnsiTests

const coloured = "\x1b[1mInstalling\x1b[0m\n  \x1b[32m✓\x1b[0m edge up\n  \x1b[31mNOT OK\x1b(B\x1b[m certificate\x1b]0;title\x07"

func TestStripANSI(t *testing.T) {
	if got := StripANSI(coloured); got != "Installing\n  ✓ edge up\n  NOT OK certificate" {
		t.Fatalf("%q", got)
	}
	if got := StripANSI("[32m stays: no escape character"); got != "[32m stays: no escape character" {
		t.Fatal(got)
	}
}

func TestUpgradeSetupOutput(t *testing.T) {
	answers := []struct {
		rc  int
		out string
	}{{0, "\x1b[32m✓\x1b[0m base\n"}, {1, "\x1b[1mInstalling\x1b[0m\n\x1b[31mNOT OK\x1b[0m edge\n"}}
	old := runCombined
	runCombined = func(cmd []string, dir string) (int, string, error) {
		a := answers[0]
		answers = answers[1:]
		return a.rc, a.out, nil
	}
	t.Cleanup(func() { runCombined = old })
	var logged []string
	err := runSetup("tinyguy", func(s string) { logged = append(logged, s) })
	var ue *Error
	if !errors.As(err, &ue) {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(logged, []string{"✓ base", "Installing\nNOT OK edge"}) {
		t.Fatalf("%q", logged)
	}
	if strings.Contains(err.Error(), "\x1b") || !strings.Contains(err.Error(), "NOT OK edge") {
		t.Fatalf("%q", err)
	}
	if !strings.HasPrefix(err.Error(), "sudo -u tinyguy failed:\n") {
		t.Fatalf("%q", err)
	}
}

// seams replaces Run's machine-facing steps for one test.
func seams(t *testing.T) {
	saved := []any{geteuid, ownerOf, settingsFn, gitFn, runMigrationsFn, runSetup, checkFn, prepareBinary}
	geteuid = func() int { return 0 }
	ownerOf = func(string) (string, error) { return "tinyguy", nil }
	settingsFn = func() Settings { return Settings{"main", false} }
	gitFn = func(string, ...string) (string, error) { return "abc1234", nil }
	runMigrationsFn = func(func(string)) ([]string, error) { return []string{}, nil }
	checkFn = func() (*pyjson.Ordered, error) { return pyjson.NewOrdered(), nil }
	prepareBinary = func(string, func(string)) error { return nil }
	t.Cleanup(func() {
		geteuid = saved[0].(func() int)
		ownerOf = saved[1].(func(string) (string, error))
		settingsFn = saved[2].(func() Settings)
		gitFn = saved[3].(func(string, ...string) (string, error))
		runMigrationsFn = saved[4].(func(func(string)) ([]string, error))
		runSetup = saved[5].(func(string, func(string)) error)
		checkFn = saved[6].(func() (*pyjson.Ordered, error))
		prepareBinary = saved[7].(func(string, func(string)) error)
		os.Remove(StatePath)
	})
}

func TestUpgradeRunStoresPlainOutput(t *testing.T) {
	seams(t)
	runSetup = func(owner string, log func(string)) error {
		log("\x1b[32m✓\x1b[0m installed")
		return nil
	}
	if _, err := Run("", func(string) {}); err != nil {
		t.Fatal(err)
	}
	if out, _ := ReadState().Get("output"); out != "switched to main\n✓ installed" {
		t.Fatalf("%q", out)
	}
	st := ReadState()
	if Running() || get(st, "error") != "" || get(st, "target") != "main" {
		t.Fatal(pyjson.String(st))
	}
}

func TestUpgradeRunFailureGoesBack(t *testing.T) {
	seams(t)
	var gits [][]string
	gitFn = func(as string, args ...string) (string, error) {
		gits = append(gits, args)
		return "abc1234def", nil
	}
	setups := 0
	runSetup = func(string, func(string)) error { setups++; return nil }
	runMigrationsFn = func(func(string)) ([]string, error) {
		return nil, &Error{"migration 0003-x.py failed: disk full"}
	}
	_, err := Run("", func(string) {})
	if err == nil || err.Error() != "migration 0003-x.py failed: disk full" {
		t.Fatal(err)
	}
	if last := gits[len(gits)-1]; !reflect.DeepEqual(last, []string{"checkout", "--quiet", "abc1234def"}) || setups != 1 {
		t.Fatal(gits, setups)
	}
	st := ReadState()
	if Running() || get(st, "error") != "migration 0003-x.py failed: disk full" {
		t.Fatal(pyjson.String(st))
	}
	if out := get(st, "output").(string); !strings.HasSuffix(out, "failed: migration 0003-x.py failed: disk full\nwent back to abc1234") {
		t.Fatalf("%q", out)
	}
	if p := Progress(nil); !p.Failed || p.Running {
		t.Fatal(p)
	}
}

func TestUpgradeRunRefusesWithoutRoot(t *testing.T) {
	seams(t)
	geteuid = func() int { return 1000 }
	if _, err := Run("", func(string) {}); err == nil || err.Error() != "upgrades run as root (dev upgrade uses sudo)" {
		t.Fatal(err)
	}
}

func TestCheck(t *testing.T) {
	seams(t)
	oldCur, oldRepo := currentFn, githubRepoFn
	currentFn = func() version.Info { return version.Info{Version: "v0.12.0", Tag: "v0.12.0"} }
	githubRepoFn = func() (string, error) { return "o/r", nil }
	settingsFn = func() Settings { return Settings{"release", true} }
	t.Cleanup(func() { currentFn, githubRepoFn = oldCur, oldRepo })
	st, err := Check(func(repo string) ([]Release, error) {
		return []Release{{Tag: "v0.13.0", Name: "v0.13.0", Notes: "n"}, {Tag: "v0.12.0"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if get(st, "latest") != "v0.13.0" || get(st, "current") != "v0.12.0" || get(st, "check_error") != "" || get(st, "auto") != true {
		t.Fatal(pyjson.String(st))
	}
	b, _ := pyjson.Dumps(get(ReadState(), "available"), pyjson.Default)
	if string(b) != `[{"tag": "v0.13.0", "name": "v0.13.0", "notes": "n", "url": "", "date": ""}]` {
		t.Fatal(string(b))
	}
	// A failed check keeps what was there and says why.
	st, _ = Check(func(string) ([]Release, error) { return nil, &HTTPError{403} })
	if get(st, "check_error") != "HTTP Error 403: Forbidden" || get(st, "latest") != "v0.13.0" {
		t.Fatal(pyjson.String(st))
	}
	// The file keeps its keys' order.
	keys := ReadState().Keys()
	if strings.Join(keys[:3], ",") != "checked,check_error,repo" {
		t.Fatal(keys)
	}
}

// Check keeps the last three versions installed here with their notes: from the checkout's
// record at first (without the ones that failed and went back), then one at a time.
func TestCheckKeepsInstalledVersions(t *testing.T) {
	seams(t)
	oldCur, oldRepo, oldMoves := currentFn, githubRepoFn, headMovesFn
	t.Cleanup(func() { currentFn, githubRepoFn, headMovesFn = oldCur, oldRepo, oldMoves })
	_ = os.Remove(StatePath)
	tag := "v0.5.0"
	currentFn = func() version.Info { return version.Info{Version: tag, Tag: tag} }
	githubRepoFn = func() (string, error) { return "o/r", nil }
	settingsFn = func() Settings { return Settings{"release", false} }
	sha := strings.Repeat("a", 40)
	to := func(at, where string) string {
		return "HEAD@{" + at + "}|checkout: moving from " + sha + " to " + where
	}
	moves := []string{to("50", "refs/tags/v0.5.0"), to("41", sha), to("40", "refs/tags/v0.4.0"), "HEAD@{35}|commit: x",
		to("30", "refs/tags/v0.3.0"), to("20", "refs/tags/v0.2.0"), to("10", "refs/tags/v0.1.0")}
	headMovesFn = func() string { return strings.Join(moves, "\n") }
	check := func(want string, rel ...Release) {
		t.Helper()
		if _, err := Check(func(string) ([]Release, error) { return rel, nil }); err != nil {
			t.Fatal(err)
		}
		var got []string
		list, _ := get(ReadState(), "installed").([]any)
		for _, x := range list {
			o := x.(*pyjson.Ordered)
			got = append(got, fmt.Sprintf("%v@%d:%v", get(o, "tag"), intOf(get(o, "installed")), get(o, "notes")))
		}
		if strings.Join(got, " ") != want {
			t.Fatalf("got %v, want %s", got, want)
		}
	}
	check("v0.5.0@50:five v0.3.0@30:three v0.2.0@20:", Release{Tag: "v0.5.0", Notes: "five"}, Release{Tag: "v0.4.0"}, Release{Tag: "v0.3.0", Notes: "three"})
	// notes stay when GitHub's list hasn't the release, and follow it when it has
	check("v0.5.0@50:FIVE v0.3.0@30:three v0.2.0@20:", Release{Tag: "v0.5.0", Notes: "FIVE"})
	tag = "v0.6.0"
	moves = append([]string{to("60", "refs/tags/v0.6.0")}, moves...)
	st := ReadState()
	st.Set("running", true)
	if err := WriteState(st); err != nil {
		t.Fatal(err)
	}
	check("v0.5.0@50:FIVE v0.3.0@30:three v0.2.0@20:") // still running: it may go back
	st.Set("running", false)
	if err := WriteState(st); err != nil {
		t.Fatal(err)
	}
	check("v0.6.0@60:six v0.5.0@50:FIVE v0.3.0@30:three", Release{Tag: "v0.6.0", Notes: "six"})
	tag = "v0.5.0" // back to an earlier one
	moves = append([]string{to("70", "refs/tags/v0.5.0")}, moves...)
	check("v0.5.0@70:FIVE v0.6.0@60:six v0.3.0@30:three")
}

// ---------------------------------------------------------------- test_agents.py

// `upgrade auto` (the daily timer) checks, installs the newer release (auto on), then runs
// the agents' daily step and the plugins' daily step, each in a new process, even when the
// upgrade failed; the failure is still the exit status. Main calls Check and Run directly,
// so the check is seen at GitHub (DefaultOpener) and the run at its first step (geteuid,
// which fails it as a non-root run would).
func TestUpgradeAutoRunsTheAgentsStepAfterTheUpgrade(t *testing.T) {
	seams(t)
	oldCur, oldRepo, oldOpener, oldRun := currentFn, githubRepoFn, DefaultOpener, runCombined
	t.Cleanup(func() {
		currentFn, githubRepoFn, DefaultOpener, runCombined = oldCur, oldRepo, oldOpener, oldRun
		os.Remove(filepath.Join(filepath.Dir(StatePath), "upgrade-releases.json"))
	})
	var order []string
	currentFn = func() version.Info { return version.Info{Version: "v0.12.0", Tag: "v0.12.0"} }
	githubRepoFn = func() (string, error) { return "o/r", nil }
	settingsFn = func() Settings { return Settings{"release", true} }
	DefaultOpener = func(req *http.Request) (*http.Response, error) {
		order = append(order, "check")
		return answer(200, `[{"tag_name": "v0.13.0"}, {"tag_name": "v0.12.0"}]`, nil), nil
	}
	geteuid = func() int {
		order = append(order, "run")
		return 1000 // not root: Run fails before it changes anything
	}
	runCombined = func(cmd []string, dir string) (int, string, error) {
		order = append(order, strings.Join(cmd[1:], " "))
		return 0, "agents: up to date\n", nil
	}
	var out, errb bytes.Buffer
	if code := Main([]string{"auto"}, &out, &errb); code != 1 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if want := []string{"check", "run", "agentjob daily", "pluginjob daily"}; !reflect.DeepEqual(order, want) {
		t.Fatal(order)
	}
	if !strings.Contains(errb.String(), "upgrade: upgrades run as root") {
		t.Fatal(errb.String())
	}
}

// ---------------------------------------------------------------- test_plugins.py UpgradeStepTests

func TestPluginsRequestsRunOnlyWithARequest(t *testing.T) {
	old, oldPending := runCombined, pluginsPending
	t.Cleanup(func() { runCombined, pluginsPending = old, oldPending })
	var ran [][]string
	out := "https://github.com/treehousetim/tinyguy-plugins: 1 plugin(s)\n" +
		"messaging is a plugin: install it in Settings → Plugins (1.0.0, commit 0123456789ab)\n" +
		"plugins: up to date\n"
	runCombined = func(cmd []string, dir string) (int, string, error) {
		ran = append(ran, cmd)
		return 0, out, nil
	}
	pluginsPending = func() bool { return false }
	if got := PluginsRequests(func(string) {}); len(got) != 0 || len(ran) != 0 {
		t.Fatal(got, ran)
	}
	pluginsPending = func() bool { return true }
	var said []string
	lines := PluginsRequests(func(s string) { said = append(said, s) })
	if !reflect.DeepEqual(ran[0][1:], []string{"pluginjob", "requests"}) {
		t.Fatal(ran)
	}
	if !reflect.DeepEqual(lines, []string{"messaging is a plugin: install it in Settings → Plugins (1.0.0, commit 0123456789ab)"}) {
		t.Fatal(lines)
	}
	if !strings.Contains(said[0], "plugins: up to date") {
		t.Fatal(said)
	}
}

func TestMainUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Main([]string{"nope"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "invalid choice: 'nope'") {
		t.Fatal(code, errb.String())
	}
	errb.Reset()
	if code := Main(nil, &out, &errb); code != 2 || !strings.Contains(errb.String(), "required: what") {
		t.Fatal(code, errb.String())
	}
	os.WriteFile(StatePath, []byte(`{"running": false, "b": 1, "a": "é"}`), 0o644)
	t.Cleanup(func() { os.Remove(StatePath) })
	out.Reset()
	if code := Main([]string{"status"}, &out, &errb); code != 0 || out.String() != "{\n \"running\": false,\n \"b\": 1,\n \"a\": \"\\u00e9\"\n}\n" {
		t.Fatalf("%d %q", code, out.String())
	}
}

// The build step after the switch: setup/build-tinyguy.sh, run as root in the checkout
// (the script builds as the owner itself); a checkout without it (a release from before
// the Go program) needs nothing; a failure is an *Error with the output's last lines.
func TestPrepareBinary(t *testing.T) {
	oldRoot, oldRun := config.RepoRoot, runCombined
	config.RepoRoot = t.TempDir()
	t.Cleanup(func() { config.RepoRoot, runCombined = oldRoot, oldRun })
	var ran [][]string
	var dirs []string
	answer := struct {
		rc  int
		out string
	}{0, "built bin/tinyguy (abc123; Go 1.27.0)\n"}
	runCombined = func(cmd []string, dir string) (int, string, error) {
		ran, dirs = append(ran, cmd), append(dirs, dir)
		return answer.rc, answer.out, nil
	}
	var logged []string
	log := func(s string) { logged = append(logged, s) }
	if err := prepareBinary("tinyguy", log); err != nil || len(ran) != 0 {
		t.Fatal(err, ran) // no script: nothing runs
	}
	script := filepath.Join(config.RepoRoot, "setup", "build-tinyguy.sh")
	os.MkdirAll(filepath.Dir(script), 0o755)
	os.WriteFile(script, []byte("#!/bin/bash\n"), 0o755)
	if err := prepareBinary("tinyguy", log); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ran, [][]string{{"bash", script}}) || dirs[0] != config.RepoRoot {
		t.Fatal(ran, dirs)
	}
	if !reflect.DeepEqual(logged, []string{"built bin/tinyguy (abc123; Go 1.27.0)"}) {
		t.Fatalf("%q", logged)
	}
	answer.rc, answer.out = 1, "NOT OK: bin/tinyguy didn't build (above)\n"
	err := prepareBinary("tinyguy", log)
	var ue *Error
	if !errors.As(err, &ue) || err.Error() != "setup/build-tinyguy.sh failed:\nNOT OK: bin/tinyguy didn't build (above)" {
		t.Fatalf("%q", err)
	}
}
