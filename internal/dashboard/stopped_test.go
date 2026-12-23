package dashboard

// The notice about a program stopped for memory: /api/state's usage and app.js's banner.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/memstop"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

func TestUsageStopped(t *testing.T) {
	old := memstop.Dir
	memstop.Dir = t.TempDir()
	defer func() { memstop.Dir = old }()
	f, c := newFakeSlices(t), &clock{time.Unix(1_700_000_000, 0)}
	f.slice(1001, gib, 0)
	f.slice(1002, gib, 0)
	os.WriteFile(filepath.Join(memstop.Dir, "1001.json"),
		[]byte(`{"at":1699999000,"program":"node","folder":"web","size":6442450944}`), 0o644)
	u := fakeUsage(f, c)
	s, _ := usageField(u.Person(usageConf(), "pat"), "stopped").(*pyjson.Ordered)
	if s == nil || usageField(s, "program") != "node" || usageField(s, "folder") != "web" || usageField(s, "size") != "6.0 GB" {
		t.Fatal(s)
	}
	if usageField(u.Person(usageConf(), "alice"), "stopped") != nil {
		t.Fatal("pat's only")
	}
	c.add(25 * time.Hour)
	if usageField(u.Person(usageConf(), "pat"), "stopped") != nil {
		t.Fatal("for a day")
	}
}

func TestStoppedNotice(t *testing.T) {
	dom, err := os.ReadFile("testdata/dom.js")
	if err != nil {
		t.Fatal(err)
	}
	app := readStatic(t, "app.js")
	src := regexp.MustCompile(`(?ms)^function el\(.*?^}\n`).FindString(app) +
		regexp.MustCompile(`(?ms)^let stoppedClosed = .*?^// A person's copy`).FindString(app)
	var got struct{ Shown, Text, Closed, Again, Next, None string }
	runNode(t, string(dom)+`
const kept = {}, store = { get: (k, d) => kept[k] ?? d, set: (k, v) => { kept[k] = v; } };
`+src+`
const box = el("div", {}); box.hidden = true;
const $ = () => box;
const out = {}, node = { at: 100, program: "node", folder: "web", size: "6.0 GB" };
renderStopped(node);
out.Shown = String(!box.hidden); out.Text = box.textContent;
box.querySelector("button").click();
out.Closed = String(box.hidden) + kept.memoryStopped;
renderStopped(node); out.Again = String(box.hidden);
renderStopped({ at: 200, program: "", folder: "", size: "" }); out.Next = box.textContent;
renderStopped(undefined); out.None = String(box.hidden);
console.log(JSON.stringify(out));
`, &got)
	if got.Shown != "true" || !strings.Contains(got.Text, "Tiny Guy stopped node in web (") || !strings.Contains(got.Text, "6.0 GB of memory") ||
		got.Closed != "true100" || got.Again != "true" || !strings.Contains(got.Next, "found no single program to stop") || got.None != "true" {
		t.Fatalf("%+v", got)
	}
}
