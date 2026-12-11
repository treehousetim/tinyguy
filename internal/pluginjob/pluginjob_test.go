package pluginjob

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/plugins"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

// The job's own parts; the jobs themselves run through the root helper's tests
// (internal/helper/pluginops: StoreTests, ApplyTests).

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	plugins.State = filepath.Join(testenv.Root, "plugins.json")
	plugins.Index = filepath.Join(testenv.Root, "plugins-index.json")
	plugins.Root = filepath.Join(testenv.Root, "opt")
	plugins.Cache = filepath.Join(testenv.Root, "cache")
	plugins.Bin = filepath.Join(testenv.Root, "bin")
	Job = filepath.Join(testenv.Root, "plugins-job.json")
	code := m.Run()
	done()
	os.Exit(code)
}

func TestExpired(t *testing.T) {
	now := float64(time.Now().Unix())
	if Expired(map[string]any{"since": json.Number("0")}, now) != true {
		t.Fatal("since 0")
	}
	if Expired(map[string]any{"since": json.Number(strconv.FormatInt(int64(now)-86400, 10))}, now) {
		t.Fatal("a day old")
	}
	if !Expired(map[string]any{"since": "yesterday"}, now) || !Expired(map[string]any{}, now) {
		t.Fatal("no time")
	}
	if Expired(map[string]any{"since": int64(now) - 29*86400}, now) || !Expired(map[string]any{"since": int64(now) - 31*86400}, now) {
		t.Fatal("30 days")
	}
}

func TestRequestAndRequests(t *testing.T) {
	w := &Where{State: filepath.Join(t.TempDir(), "plugins.json")}
	if err := Request(w, "../x", config.BuiltinPluginSource, true, "me"); err == nil {
		t.Fatal("a bad id")
	}
	if err := Request(w, "messaging", config.BuiltinPluginSource+".git", true, "installer"); err != nil {
		t.Fatal(err)
	}
	st, _ := plugins.ReadState(w.State)
	want := plugins.AsMap(st["pending"]["messaging"])
	if want["source"] != config.BuiltinPluginSource || want["on"] != true || want["by"] != "installer" {
		t.Fatal(want)
	}
	rs := Requests(map[string]any{}, st)
	if len(rs) != 1 || rs[0].ID != "messaging" || rs[0].Version != "" || rs[0].Name != "messaging" || rs[0].Expired {
		t.Fatal(rs)
	}
	// an installed plugin isn't requested again
	st["installed"]["hello"] = map[string]any{"version": "1.0.0"}
	plugins.WriteState(st, w.State)
	Request(w, "hello", config.BuiltinPluginSource, true, "installer")
	st, _ = plugins.ReadState(w.State)
	if _, ok := st["pending"]["hello"]; ok {
		t.Fatal("requested")
	}
}

func TestUpdatesAndNewestIn(t *testing.T) {
	index := map[string]any{"sources": []any{map[string]any{"url": "file:///s", "plugins": []any{map[string]any{"id": "hello",
		"versions": []any{
			map[string]any{"version": "2.0.0", "commit": "c2", "compatible": false, "moved": false, "error": ""},
			map[string]any{"version": "1.1.0", "commit": "c1", "compatible": true, "moved": false, "error": "",
				"manifest": map[string]any{"name": "Hello"}},
		}}}}}}
	if NewestIn(index, "file:///s", "hello")["version"] != "1.1.0" || NewestIn(index, "file:///t", "hello") != nil {
		t.Fatal("newest")
	}
	st := plugins.EmptyState()
	st["installed"]["hello"] = map[string]any{"version": "1.0.0", "source": "file:///s"}
	if got := Updates(index, st); !reflect.DeepEqual(got, []UpdateInfo{{"hello", "Hello", "1.0.0", "1.1.0", "c1"}}) {
		t.Fatal(got)
	}
	st["installed"]["hello"] = map[string]any{"version": "1.1.0", "source": "file:///s"}
	if got := Updates(index, st); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestMainCommand(t *testing.T) {
	var out, errb bytes.Buffer
	WriteJob(map[string]any{"running": false, "kind": "check", "error": ""}, "")
	if Main([]string{"status"}, &out, &errb) != 0 || !strings.Contains(out.String(), "\"kind\": \"check\"") {
		t.Fatal(out.String(), errb.String())
	}
	old := Geteuid
	Geteuid = func() int { return 1000 }
	defer func() { Geteuid = old }()
	errb.Reset()
	if Main([]string{"daily"}, &out, &errb) != 2 || !strings.Contains(errb.String(), "pluginjob daily is for root") {
		t.Fatal(errb.String())
	}
	errb.Reset()
	if Main([]string{"nope"}, &out, &errb) != 2 || !strings.Contains(errb.String(), "invalid choice: 'nope'") {
		t.Fatal(errb.String())
	}
	errb.Reset()
	if Main([]string{"run", "--kind", "explode"}, &out, &errb) != 2 || !strings.Contains(errb.String(), "invalid choice") {
		t.Fatal(errb.String())
	}
}

func TestRunsAnUnknownKindAsAFailure(t *testing.T) {
	w := &Where{State: filepath.Join(t.TempDir(), "plugins.json"), Job: filepath.Join(t.TempDir(), "job.json")}
	st := Run(nil, w, "explode", "", "", "", "", "")
	if st["error"] != "unknown kind explode" || st["running"] != false || !strings.Contains(st["output"].(string), "NOT OK: unknown kind explode") {
		t.Fatal(st)
	}
	if ReadJob(w.Job)["error"] != "unknown kind explode" {
		t.Fatal(ReadJob(w.Job))
	}
	if Running(w.Job, func() bool { return true }) {
		t.Fatal("running")
	}
}
