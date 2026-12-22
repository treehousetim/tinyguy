package dashboard

// The dashboard's JavaScript run in node, with small stand-ins for the browser: the plugin
// panel host (static/plugins.js: the tg.v1 messages a panel may send, and the host answering
// only its own frame) and the agent buttons on a copy's card (static/app.js agentButtons).
// Ported from tests/test_plugins.py PanelHostTests and tests/test_agents.py AgentButtonsTests.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// runNode runs src in node and decodes what it prints into out; skipped where node isn't
// installed (CI installs it).
func runNode(t *testing.T, src string, out any) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node isn't installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-e", src)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		t.Fatal(err, stderr.String())
	}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatal(err, string(b))
	}
}

// sameJSON: got (decoded JSON) equals want (JSON text).
func sameJSON(t *testing.T, what string, got any, want string) {
	t.Helper()
	var w any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(what, err)
	}
	if !reflect.DeepEqual(got, w) {
		g, _ := json.Marshal(got)
		t.Errorf("%s: %s, want %s", what, g, want)
	}
}

// ------------------------------------------------------------------ the plugin panel host

const panelStub = `
const posted = [], fetched = [], listeners = [];
let frameWin = { postMessage(m, o) { posted.push([m, o]); } };
const frame = { attrs: {}, classList: { add() {} }, style: {}, contentWindow: frameWin, on: {},
  setAttribute(k, v) { this.attrs[k] = v; }, addEventListener(e, f) { this.on[e] = f; }, remove() { this.removed = true; } };
const document = { createElement: () => frame };
const window = { addEventListener(e, f) { listeners.push(f); }, matchMedia: () => ({ matches: true, addEventListener() {} }) };
async function fetch(url, opts) { fetched.push([url, JSON.parse(opts.body)]); return { json: async () => ({ ok: true, answer: { n: 1 } }) }; }
`

// runPanels runs plugins.js after the stand-ins, then script (in an async function).
func runPanels(t *testing.T, script string, out any) {
	t.Helper()
	runNode(t, panelStub+readStatic(t, "plugins.js")+"\n(async () => {\n"+script+"\n})();", out)
}

func TestPanelMessageShapes(t *testing.T) {
	var got map[string]any
	runPanels(t, `
const cases = {
  call: { tg: "tg.v1", id: 1, type: "call", request: { action: "thread", since: 2 } },
  context: { tg: "tg.v1", id: 2, type: "context", extra: "dropped" },
  open: { tg: "tg.v1", id: 3, type: "openAgent", agent: "agy" },
  notify: { tg: "tg.v1", id: 4, type: "notify", text: " hi\u0007 " },
  resize: { tg: "tg.v1", id: 5, type: "resize", height: 99999 },
  wrongProtocol: { tg: "tg.v2", id: 1, type: "context" },
  unknownType: { tg: "tg.v1", id: 1, type: "navigate", url: "https://evil" },
  noId: { tg: "tg.v1", type: "context" },
  floatId: { tg: "tg.v1", id: 1.5, type: "context" },
  badAction: { tg: "tg.v1", id: 1, type: "call", request: { action: "../x" } },
  arrayRequest: { tg: "tg.v1", id: 1, type: "call", request: ["x"] },
  badAgent: { tg: "tg.v1", id: 1, type: "openAgent", agent: "claude; rm" },
  longNotify: { tg: "tg.v1", id: 1, type: "notify", text: "x".repeat(201) },
  hugeCall: { tg: "tg.v1", id: 1, type: "call", request: { action: "x", pad: "y".repeat(20000) } },
  nanResize: { tg: "tg.v1", id: 1, type: "resize", height: NaN },
  string: "tg.v1",
  array: [1, 2],
};
const out = {};
for (const [k, v] of Object.entries(cases)) out[k] = tgPanelMessage(v);
console.log(JSON.stringify(out));
`, &got)
	sameJSON(t, "call", got["call"], `{"type": "call", "id": 1, "request": {"action": "thread", "since": 2}}`)
	sameJSON(t, "context", got["context"], `{"type": "context", "id": 2}`)
	sameJSON(t, "open", got["open"], `{"type": "openAgent", "id": 3, "agent": "agy"}`)
	sameJSON(t, "notify", got["notify"], `{"type": "notify", "id": 4, "text": "hi"}`)
	sameJSON(t, "resize", got["resize"], `{"type": "resize", "id": 5, "height": 2000}`)
	for _, k := range []string{"wrongProtocol", "unknownType", "noId", "floatId", "badAction", "arrayRequest",
		"badAgent", "longNotify", "hugeCall", "nanResize", "string", "array"} {
		if v, ok := got[k]; !ok || v != nil {
			t.Errorf("%s: %v, want null", k, v)
		}
	}
}

func TestPanelHostAnswersOnlyItsFrame(t *testing.T) {
	var got struct {
		Posted  [][]any           `json:"posted"`
		Fetched any               `json:"fetched"`
		Opened  []string          `json:"opened"`
		Attrs   map[string]string `json:"attrs"`
		Removed bool              `json:"removed"`
	}
	runPanels(t, `
const opened = [];
const host = tgMountPanel({ append() {} }, { plugin: "messaging", name: "Agent messaging", version: "1.0.0", label: "Messages",
  src: "/plugins/messaging/1.0.0/panel/index.html" },
  { session: "web", context: () => ({ login: "pat@example.com", role: "member", session: { name: "web", label: "web" }, agents: [] }),
    openAgent: (id) => { opened.push(id); return id === "agy"; } });
const send = (data, source = frameWin, origin = "null") => listeners[0]({ data, source, origin });
send({ tg: "tg.v1", id: 1, type: "context" }, {}, "null");                         // another window
send({ tg: "tg.v1", id: 2, type: "context" }, frameWin, "https://tinyguy.example.com");   // not sandboxed
send({ tg: "tg.v1", id: 3, type: "context" });
send({ tg: "tg.v1", id: 4, type: "openAgent", agent: "agy" });
send({ tg: "tg.v1", id: 5, type: "openAgent", agent: "codex" });
send({ tg: "tg.v1", id: 6, type: "call", request: { action: "thread" } });
await new Promise((r) => setTimeout(r, 20));
frame.on.load(); frame.on.load();                                                  // it navigated away
send({ tg: "tg.v1", id: 7, type: "context" });
console.log(JSON.stringify({ posted, fetched, opened, attrs: frame.attrs, removed: !!frame.removed }));
`, &got)
	if got.Attrs["sandbox"] != "allow-scripts" || got.Attrs["referrerpolicy"] != "no-referrer" ||
		got.Attrs["allow"] != "clipboard-write" {
		t.Fatal(got.Attrs)
	}
	var ids []float64
	var oks []bool
	for _, p := range got.Posted {
		m := p[0].(map[string]any)
		ids = append(ids, m["id"].(float64))
		oks = append(oks, m["ok"].(bool))
	}
	if !slices.Equal(ids, []float64{3, 4, 5, 6}) || !slices.Equal(oks, []bool{true, true, false, true}) {
		t.Fatal(ids, oks)
	}
	ctx := got.Posted[0][0].(map[string]any)["value"].(map[string]any)
	if ctx["login"] != "pat@example.com" || ctx["theme"] != "dark" {
		t.Error(ctx)
	}
	sameJSON(t, "plugin", ctx["plugin"], `{"id": "messaging", "version": "1.0.0"}`)
	sameJSON(t, "answer", got.Posted[3][0].(map[string]any)["value"], `{"n": 1}`)
	sameJSON(t, "fetched", got.Fetched, `[["/api/plugins/call", {"plugin": "messaging", "name": "web", "request": {"action": "thread"}}]]`)
	if !slices.Equal(got.Opened, []string{"agy", "codex"}) || !got.Removed {
		t.Error(got.Opened, got.Removed)
	}
}

func TestPanelFullscreenAndContext(t *testing.T) {
	var got struct {
		Shapes map[string]any   `json:"shapes"`
		Full   []string         `json:"full"`
		Src    string           `json:"src"`
		Ctx1   map[string]any   `json:"ctx1"`
		Last   []map[string]any `json:"last"`
		View   string           `json:"view"`
		Hash   string           `json:"hash"`
	}
	runPanels(t, `
const shapes = {
  bare: tgPanelMessage({ tg: "tg.v1", id: 1, type: "fullscreen" }),
  state: tgPanelMessage({ tg: "tg.v1", id: 2, type: "fullscreen", state: "card:Button" }),
  long: tgPanelMessage({ tg: "tg.v1", id: 3, type: "fullscreen", state: "x".repeat(201) }),
  control: tgPanelMessage({ tg: "tg.v1", id: 4, type: "fullscreen", state: "a\nb" }),
  number: tgPanelMessage({ tg: "tg.v1", id: 5, type: "fullscreen", state: 7 }),
};
const full = [];
const panel = { plugin: "design-system", name: "Design system", version: "1.0.0", label: "Design", index: 1,
  src: "/plugins/design-system/1.0.0/panel/index.html" };
const first = tgMountPanel({ append() {} }, panel, { session: "web", copy: "web", view: "card", state: "colors",
  context: () => ({ login: "pat@example.com", location: "card" }), fullscreen: (st) => full.push(st) });
const src = frame.src;
const send = (data) => listeners[0]({ data, source: frameWin, origin: "null" });
send({ tg: "tg.v1", id: 1, type: "context" });
send({ tg: "tg.v1", id: 2, type: "fullscreen", state: "card:Cover" });
const ctx1 = posted[0][0].value;
posted.length = 0;
first.close();                                         // the stub's frames are one object
tgMountPanel({ append() {} }, panel, { session: "", context: () => ({ location: "system-tab" }) });
listeners[0]({ data: { tg: "tg.v1", id: 3, type: "fullscreen" }, source: frameWin, origin: "null" });
console.log(JSON.stringify({ shapes, full, src, ctx1, last: posted.map(([m]) => m),
  view: tgViewUrl(panel, "web", "card:Cover #2"), hash: tgStateHash("") }));
`, &got)
	sameJSON(t, "bare", got.Shapes["bare"], `{"type": "fullscreen", "id": 1, "state": ""}`)
	sameJSON(t, "state", got.Shapes["state"], `{"type": "fullscreen", "id": 2, "state": "card:Button"}`)
	for _, k := range []string{"long", "control", "number"} {
		if v, ok := got.Shapes[k]; !ok || v != nil {
			t.Errorf("%s: %v, want null", k, v)
		}
	}
	if !slices.Equal(got.Full, []string{"card:Cover"}) {
		t.Error(got.Full)
	}
	if got.Src != "/plugins/design-system/1.0.0/panel/index.html#colors" {
		t.Error(got.Src)
	}
	if got.Ctx1["copy"] != "web" || got.Ctx1["view"] != "card" {
		t.Error(got.Ctx1)
	}
	i := slices.IndexFunc(got.Last, func(m map[string]any) bool { return m["id"] == float64(3) })
	if i < 0 || got.Last[i]["ok"] != false || got.Last[i]["error"] != "this panel is already full screen" {
		t.Error(got.Last)
	}
	if got.View != "/plugins/view/design-system?copy=web&panel=1#card:Cover%20%232" || got.Hash != "" {
		t.Error(got.View, got.Hash)
	}
}

func TestPanelRateLimitsAndNotes(t *testing.T) {
	var got struct {
		First   []bool   `json:"first"`
		Later   []bool   `json:"later"`
		Replies [][]any  `json:"replies"`
		Notes   []string `json:"notes"`
	}
	runPanels(t, `
let t = 0;
const b = tgBucket(10, 2, () => t);
const first = Array.from({ length: 12 }, () => b.take());
t += 1000;
const later = Array.from({ length: 3 }, () => b.take());
const notes = [];
tgMountPanel({ append() {} }, { plugin: "x", name: "Example", version: "1.0.0", label: "X", src: "/p" },
  { session: "", now: () => t, context: () => ({}), notify: (text) => notes.push(text) });
const send = (data) => listeners[0]({ data, source: frameWin, origin: "null" });
for (let i = 1; i <= 15; i++) send({ tg: "tg.v1", id: i, type: "call", request: { action: "a" } });
send({ tg: "tg.v1", id: 20, type: "notify", text: "one" });
send({ tg: "tg.v1", id: 21, type: "notify", text: "two" });
t += 5000;
send({ tg: "tg.v1", id: 22, type: "notify", text: "three" });
await new Promise((r) => setTimeout(r, 20));
console.log(JSON.stringify({ first, later, replies: posted.map(([m]) => [m.id, m.ok, m.error || null]), notes }));
`, &got)
	want := append(slices.Repeat([]bool{true}, 10), false, false)
	if !slices.Equal(got.First, want) || !slices.Equal(got.Later, []bool{true, true, false}) {
		t.Fatal(got.First, got.Later)
	}
	whys := map[int]any{}
	for _, r := range got.Replies {
		if r[1] != true {
			whys[int(r[0].(float64))] = r[2]
		}
	}
	for i := 5; i <= 15; i++ {
		if w := whys[i]; w != "too many calls at once" && w != "too many calls; slow down" {
			t.Errorf("call %d: %v", i, w)
		}
	}
	if !slices.Equal(got.Notes, []string{"Example: one", "Example: three"}) {
		t.Error(got.Notes)
	}
	if whys[21] != "one note every 5 seconds" {
		t.Error(whys[21])
	}
}

// ------------------------------------------------------------------ the agent buttons

const agentButtonsStub = `
const made = [];
function el(tag, props = {}, ...kids) {
  const n = { tag, props, kids: kids.filter((k) => k != null), on: {}, append(...k) { this.kids.push(...k); },
              addEventListener(ev, fn) { this.on[ev] = fn; } };
  made.push(n);
  return n;
}
const calls = [];
function openSignin(id) { calls.push(["signin", id]); }
function openAgent(name, label, id) { calls.push(["agent", name, id]); }
let agentsInfo = { agents: [{ id: "claude", label: "Claude Code" }, { id: "agy", label: "agy" },
                            { id: "codex", label: "Codex CLI" }, { id: "grok", label: "Grok Build" }] };
let agentSignedIn = { claude: true, agy: false };
let agentInstalled = { claude: true, agy: true };
let agentsInstalling = false;
function openCardPanel(p, name, label, b) { calls.push(["panel", p.plugin, name]); }
let pluginPanels = [];
`

// agentButtonsSrc is app.js's agentButtons and what it uses (AGENT_ICON through the end of
// the function).
func agentButtonsSrc(t *testing.T) string {
	t.Helper()
	m := regexp.MustCompile(`(?ms)^const AGENT_ICON = .*?^}\n`).FindString(readStatic(t, "app.js"))
	if m == "" {
		t.Fatal("agentButtons in app.js")
	}
	return m
}

func TestOneAgentButtonPerTurnedOnAgent(t *testing.T) {
	type button struct {
		Cls, Title, Aria, Mark, Icon string
	}
	var got struct {
		Label string     `json:"label"`
		Out   []button   `json:"out"`
		Calls [][]string `json:"calls"`
	}
	runNode(t, agentButtonsStub+agentButtonsSrc(t)+`
const box = agentButtons("web", "web");
const out = box.kids.map((b) => ({ cls: b.props.class, title: b.props.title, aria: b.props["aria-label"],
                                   mark: b.kids[0].props.text, icon: b.kids[0].innerHTML || "" }));
box.kids[0].on.click(); box.kids[1].on.click();
console.log(JSON.stringify({ label: box.props["aria-label"], out, calls }));
`, &got)
	if got.Label != "Agents in web" || len(got.Out) != 4 {
		t.Fatal(got)
	}
	icons := map[string]bool{}
	for _, b := range got.Out {
		if b.Mark != "" { // each shows its logo
			t.Error("mark:", b)
		}
		if !strings.HasPrefix(b.Icon, "<svg") || !strings.Contains(b.Icon, `aria-hidden="true"`) {
			t.Error("icon:", b)
		}
		icons[b.Icon] = true
	}
	if len(icons) != 4 { // a different one each
		t.Error("icons aren't all different")
	}
	if got.Out[0].Title != "Claude Code in web" || got.Out[0].Aria != got.Out[0].Title {
		t.Error(got.Out[0])
	}
	if got.Out[1].Title != "agy in web (not signed in: opens its sign-in)" || !strings.Contains(got.Out[1].Cls, "signed-out") {
		t.Error(got.Out[1])
	}
	if strings.Contains(got.Out[2].Cls, "signed-out") { // not known: no mark
		t.Error(got.Out[2])
	}
	if !reflect.DeepEqual(got.Calls, [][]string{{"agent", "web", "claude"}, {"signin", "agy"}}) {
		t.Error(got.Calls)
	}
}

func TestACardPanelGetsAButton(t *testing.T) {
	// A turned-on plugin's card panel: a button after the agents' buttons, opening the panel.
	var got struct {
		N     int        `json:"n"`
		Text  string     `json:"text"`
		Title string     `json:"title"`
		Calls [][]string `json:"calls"`
	}
	panels := `pluginPanels = [{ plugin: "notes", name: "Notes", label: "Notes", location: "card" },` +
		` { plugin: "messaging", name: "Agent messaging", label: "Messages", location: "agent-terminal" }];` + "\n"
	runNode(t, agentButtonsStub+panels+agentButtonsSrc(t)+
		`const box = agentButtons("web", "web"); const b = box.kids[4]; b.on.click();`+
		`console.log(JSON.stringify({ n: box.kids.length, text: b.props.text, title: b.props.title, calls }));`, &got)
	if got.N != 5 || got.Text != "Notes" || !reflect.DeepEqual(got.Calls, [][]string{{"panel", "notes", "web"}}) {
		t.Fatal(got)
	}
	if got.Title != "Notes for web (the Notes plugin)" {
		t.Error(got.Title)
	}
}

func TestAnAgentBeingInstalled(t *testing.T) {
	// An agent not installed for you: its button says so and does nothing; while the agents
	// job runs it is marked busy (its border turns).
	src := agentButtonsSrc(t)
	run := `const box = agentButtons("web", "web"); box.kids[1].on.click(); box.kids[3].on.click();` +
		`console.log(JSON.stringify({ out: box.kids.map((b) => [b.props.class, b.props.title, b.props["aria-disabled"] ?? null]), calls }));`
	for _, c := range []struct {
		busy  bool
		title string
	}{
		{true, "agy: being installed for you"},
		{false, "agy: not installed for you (an admin's Save on Settings → Agents installs it)"},
	} {
		t.Run(map[bool]string{true: "busy", false: "idle"}[c.busy], func(t *testing.T) {
			var got struct {
				Out   [][]any    `json:"out"`
				Calls [][]string `json:"calls"`
			}
			busy := "false"
			if c.busy {
				busy = "true"
			}
			state := "agentInstalled = { agy: false }; agentsInstalling = " + busy + ";\n"
			runNode(t, agentButtonsStub+state+src+run, &got)
			cls, _ := got.Out[1][0].(string)
			if got.Out[1][1] != c.title || got.Out[1][2] != "true" {
				t.Error(got.Out[1])
			}
			classes := strings.Fields(cls)
			if !strings.Contains(cls, "installing") || strings.Contains(cls, "signed-out") || slices.Contains(classes, "busy") != c.busy {
				t.Error(cls)
			}
			if got.Out[0][2] != nil {
				t.Error(got.Out[0])
			}
			if !reflect.DeepEqual(got.Calls, [][]string{{"agent", "web", "grok"}}) { // agy's click: nothing
				t.Error(got.Calls)
			}
		})
	}
}

// ------------------------------------------------------------------ the System panel's stream

// A tick appends the newest sample to each history series, keeping `keep` samples, and
// replaces the details; what it doesn't carry (the host facts) stays.
func TestSysvizTickAppendsToTheHistory(t *testing.T) {
	src := regexp.MustCompile(`(?ms)^  function applyTick\(.*?^  }\n`).FindString(readStatic(t, "sysviz.js"))
	if src == "" {
		t.Fatal("applyTick in sysviz.js")
	}
	var got any
	runNode(t, src+`
let d = { interval: 2, history: { t: [1, 2, 3], cpu: [10, 20, 30], cores: [[1], [2], [3]] },
          procs: [{ pid: 1 }], info: { os: "debian" }, mem: { used: 1 } };
d = applyTick(d, { interval: 2, keep: 3, sample: { t: 4, cpu: 40, cores: [4] }, procs: [{ pid: 2 }], mem: { used: 2 } });
d = applyTick(d, { interval: 2, keep: 3, sample: { t: 5, cpu: 50, cores: [5] }, procs: [], mem: { used: 3 } });
console.log(JSON.stringify(d));
`, &got)
	sameJSON(t, "after two ticks", got, `{"interval": 2, "history": {"t": [3, 4, 5], "cpu": [30, 40, 50], "cores": [[3], [4], [5]]},
		"procs": [], "info": {"os": "debian"}, "mem": {"used": 3}}`)
}

// ------------------------------------------------------------------ the Utilization rings' details

// sysdetailFuncs is sysdetail.js's pure functions, for node.
func sysdetailFuncs(t *testing.T, names ...string) string {
	t.Helper()
	src := readStatic(t, "sysdetail.js")
	var out strings.Builder
	for _, n := range names {
		f := regexp.MustCompile(`(?ms)^  function ` + n + `\(.*?^  }\n`).FindString(src)
		if f == "" {
			t.Fatalf("%s in sysdetail.js", n)
		}
		out.WriteString(f)
	}
	return out.String()
}

func TestSysdetailWords(t *testing.T) {
	var got any
	runNode(t, sysdetailFuncs(t, "bytes", "duration", "ownerText", "diskNote", "when")+`
const now = 1_000_000_000 * 1000;
console.log(JSON.stringify({
  durations: [0, 45, 61, 3600 + 5 * 60, 86400 * 2 + 3600 * 4 + 7].map(duration),
  owners: [{ kind: "person", name: "pat" }, { kind: "container", name: "web-1" }, { kind: "service", name: "caddy" },
           { kind: "system", name: "system" }, null].map(ownerText),
  sizes: [512, 1536, 150 * 1024 * 1024].map(bytes),
  whole: diskNote({ read_at: 1_000_000_000 - 30, entries: 123456, seconds: 4.2, partial: false, unreadable: 0 }, now).replace(/at [^·]*·/, "at T ·"),
  partial: diskNote({ read_at: 1_000_000_000 - 180, entries: 2000000, seconds: 31, partial: true, stopped: "entries", unreadable: 1 }, now).replace(/at .* \(/, "at T ("),
  late: diskNote({ read_at: 1_000_000_000, entries: 5, seconds: 60, partial: true, stopped: "time", unreadable: 3 }, now).replace(/at [^·]*·/, "at T ·"),
}));
`, &got)
	sameJSON(t, "words", got, `{
	"durations": ["0s", "45s", "1m", "1h 5m", "2d 4h"],
	"owners": ["pat", "web-1 (container)", "caddy (service)", "system", ""],
	"sizes": ["512 B", "1.5 KB", "150 MB"],
	"whole": "Read at T · 123,456 entries in 4.2s",
	"partial": "Read at T (3 min ago) · 2,000,000 entries in 31s · stopped at the entry limit, so the lists are partial · 1 folder not readable",
	"late": "Read at T · 5 entries in 60s · stopped at the time limit, so the lists are partial · 3 folders not readable"}`)
}

// Percentages keep one decimal at most; sizes are human.
func TestSysdetailNumbers(t *testing.T) {
	var got any
	runNode(t, sysdetailFuncs(t, "bytes", "pct")+`
console.log(JSON.stringify({
  pct: [0, 0.01, 0.44, 5, 21.66, 99.96, 100, 250.4, NaN].map(pct),
  sizes: [0, 1023, 1024 * 1024 * 5.25, 1024 ** 3 * 120, 1024 ** 4 * 2].map(bytes),
}));
`, &got)
	sameJSON(t, "numbers", got, `{"pct": ["0%", "<0.1%", "0.4%", "5%", "21.7%", "100%", "100%", "250%", "–"],
		"sizes": ["0 B", "1023 B", "5.3 MB", "120 GB", "2.0 TB"]}`)
}

// CPU and memory are added up by owner; the machine's whole is split into the largest
// owners, the rest and what is idle or free, never more than the whole.
func TestSysdetailOwnerParts(t *testing.T) {
	var got any
	runNode(t, sysdetailFuncs(t, "byOwner", "cpuParts", "memParts")+`
const procs = [
  { cpu: 50, rss: 10, owner: { kind: "service", name: "docker" } },
  { cpu: 30, rss: 20, owner: { kind: "person", name: "pat" } },
  { cpu: 25, rss: 30, owner: { kind: "service", name: "docker" } },
  { cpu: 0, rss: 40, owner: { kind: "container", name: "web" } },
  { cpu: 5, rss: 5 },
];
const round = (ps) => ps.map((p) => [p.key, p.kind, Math.round(p.value * 100) / 100]);
const apps = [{ kind: "container", name: "db", mem: 600 }, { kind: "person", name: "pat", mem: 300 }, { kind: "service", name: "x", mem: 0 }];
console.log(JSON.stringify({
  owners: byOwner(procs, "cpu").map((o) => [o.kind, o.name, o.value, o.procs]),
  cpu: round(cpuParts(procs, 4, 40)),          // listed 110% of one core = 27.5% of 4 cores; the machine used 40%
  cpuUnknown: round(cpuParts(procs, 4, null)),
  cpuOver: round(cpuParts(procs, 1, 50)),      // the list says more than the machine: capped at what it used
  mem: round(memParts(apps, 1000, 950, 30)),
  memUnknown: round(memParts(apps, 1000, null, 0)),
  memOver: round(memParts([{ kind: "service", name: "big", mem: 2000 }], 1000, 900, 100)),
}));
`, &got)
	sameJSON(t, "parts", got, `{
	"owners": [["service", "docker", 75, 2], ["person", "pat", 30, 1], ["system", "system", 5, 1], ["container", "web", 0, 1]],
	"cpu": [["service:docker", "service", 18.75], ["person:pat", "person", 7.5], ["system:system", "system", 1.25], ["other", "other", 12.5], ["free", "free", 60]],
	"cpuUnknown": [["service:docker", "service", 18.75], ["person:pat", "person", 7.5], ["system:system", "system", 1.25], ["free", "free", 72.5]],
	"cpuOver": [["service:docker", "service", 50], ["free", "free", 50]],
	"mem": [["container:db", "container", 600], ["person:pat", "person", 300], ["other", "other", 50], ["cache", "cache", 30], ["free", "free", 20]],
	"memUnknown": [["container:db", "container", 600], ["person:pat", "person", 300], ["other", "other", 100]],
	"memOver": [["service:big", "service", 1000]]}`)
}

// The treemap's folders: the top folders, each with its deepest listed folders, nothing
// counted twice; and the squarified layout fills its rectangle with areas in proportion.
func TestSysdetailFolderTreemap(t *testing.T) {
	var got struct {
		Tree     any         `json:"tree"`
		Home     any         `json:"home"`
		Rects    [][]float64 `json:"rects"`
		Area     float64     `json:"area"`
		Overlaps int         `json:"overlaps"`
		Worst    float64     `json:"worst"`
		Empty    int         `json:"empty"`
	}
	runNode(t, sysdetailFuncs(t, "folderTree", "squarify")+`
const dirs = [
  { path: "/usr", size: 2000 }, { path: "/home", size: 1200 }, { path: "/home/pat", size: 900 },
  { path: "/usr/lib", size: 600 }, { path: "/usr/lib/x86", size: 300 }, { path: "/usr/bin", size: 500 },
  { path: "/home/pat/go", size: 350 }, { path: "/home/pat/.cache", size: 300 }, { path: "/var", size: 0 },
  { path: "/usrlocal", size: 100 },
];
const tree = folderTree(dirs, "/", 4000);
const home = folderTree([{ path: "/home/pat/go", size: 350 }, { path: "/home/pat", size: 900 }, { path: "/home/patty", size: 5 }], "/home/pat", 900);
const items = [6, 6, 4, 3, 2, 2, 1].map((value) => ({ value }));
const rs = squarify(items, 0, 0, 600, 400);
let overlaps = 0;
for (let i = 0; i < rs.length; i++) for (let j = i + 1; j < rs.length; j++) {
  const a = rs[i], b = rs[j];
  const ox = Math.min(a.x + a.w, b.x + b.w) - Math.max(a.x, b.x), oy = Math.min(a.y + a.h, b.y + b.h) - Math.max(a.y, b.y);
  if (ox > 1e-6 && oy > 1e-6) overlaps++;
}
console.log(JSON.stringify({
  tree, home,
  rects: rs.map((r) => [r.item.value, Math.round(r.w * r.h), +(r.x >= 0 && r.y >= 0 && r.x + r.w <= 600.0001 && r.y + r.h <= 400.0001)]),
  area: Math.round(rs.reduce((s, r) => s + r.w * r.h, 0)),
  overlaps,
  worst: Math.max(...rs.map((r) => Math.max(r.w / r.h, r.h / r.w))),
  empty: squarify([{ value: 0 }], 0, 0, 10, 10).length + squarify(items, 0, 0, 0, 10).length,
}));
`, &got)
	sameJSON(t, "tree", got.Tree, `{"path": "/", "size": 4000, "rest": 700, "kids": [
		{"path": "/usr", "size": 2000, "rest": 1200, "leaves": [{"path": "/usr/bin", "size": 500}, {"path": "/usr/lib/x86", "size": 300}]},
		{"path": "/home", "size": 1200, "rest": 550, "leaves": [{"path": "/home/pat/go", "size": 350}, {"path": "/home/pat/.cache", "size": 300}]},
		{"path": "/usrlocal", "size": 100, "rest": 100, "leaves": []}]}`)
	sameJSON(t, "home", got.Home, `{"path": "/home/pat", "size": 900, "rest": 550, "kids": [
		{"path": "/home/pat/go", "size": 350, "rest": 350, "leaves": []}]}`)
	for _, r := range got.Rects {
		if want := r[0] * 600 * 400 / 24; r[1] < want-1 || r[1] > want+1 || r[2] != 1 {
			t.Errorf("rect %v: area want %v, inside the rectangle", r, want)
		}
	}
	if len(got.Rects) != 7 || got.Area != 240000 || got.Overlaps != 0 || got.Empty != 0 {
		t.Errorf("rects %d, area %v, overlaps %d, empty %d", len(got.Rects), got.Area, got.Overlaps, got.Empty)
	}
	if got.Worst > 3 {
		t.Errorf("worst aspect ratio %v", got.Worst)
	}
}

// ------------------------------------------------------------------ Settings → MCP

func TestMCPSettingsCommands(t *testing.T) {
	var got map[string][]string
	runNode(t, `
global.location = { protocol: "https:", host: "tinyguy.tail1234.ts.net", hostname: "tinyguy.tail1234.ts.net" };
const input = { value: "", addEventListener(ev, f) { this.fire = f; } };
const url = {};
global.$ = (s) => ({ "#mcp-name": input, "#mcp-url": url, "#mcp-guides": { replaceChildren() {} } })[s];
global.el = (tag, props = {}, ...kids) => ({ tag, props, kids });
let out = [];
global.sshCode = (t) => { out.push(t); return {}; };
`+readStatic(t, "mcp.js")+`
const first = { name: input.value, url: url.textContent, claude: out[0], codex: out[2], cursor: out[4] };
out = []; input.value = "Home Box!"; input.fire();
const renamed = { claude: out[0] };
out = []; input.value = ""; input.fire();
console.log(JSON.stringify({ first: [first.name, first.url, first.claude, first.codex, first.cursor], renamed: [renamed.claude], empty: [out[0]] }));
`, &got)
	if n := got["first"][0]; n != "tinyguy-tail1234-ts-net" {
		t.Errorf("name %q: the host, without its leading tinyguy label, after tinyguy-", n)
	}
	if !strings.Contains(got["first"][2], "claude mcp add --scope user --transport http tinyguy-tail1234-ts-net https://tinyguy.tail1234.ts.net/mcp") ||
		!strings.Contains(got["first"][2], `Bearer tg_…`) {
		t.Errorf("claude: %s", got["first"][2])
	}
	if !strings.Contains(got["first"][3], "[mcp_servers.tinyguy-tail1234-ts-net]") || !strings.Contains(got["first"][4], `"tinyguy-tail1234-ts-net"`) {
		t.Errorf("codex %s cursor %s", got["first"][3], got["first"][4])
	}
	if !strings.Contains(got["renamed"][0], " http Home-Box https://") {
		t.Errorf("a typed name is cleaned to letters, digits and dashes: %s", got["renamed"][0])
	}
	if !strings.Contains(got["empty"][0], " http tinyguy-tail1234-ts-net https://") {
		t.Errorf("an empty name goes back to the default: %s", got["empty"][0])
	}
}

// ------------------------------------------------------------------ Settings → Upgrades

// The installed versions show with their notes and when each was installed, are read once
// for a list, and are asked for again when they couldn't be read.
func TestInstalledVersionsShowTheirNotes(t *testing.T) {
	src := readStatic(t, "system.js")
	from, to := strings.Index(src, "  function releaseNotes("), strings.Index(src, "  function showUpgrade(")
	if from < 0 || to < from {
		t.Fatal("system.js: releaseNotes to showUpgrade")
	}
	dom, err := os.ReadFile("testdata/dom.js")
	if err != nil {
		t.Fatal(err)
	}
	var got []any
	runNode(t, string(dom)+`
const $ = (s) => document.querySelector(s);
function el(tag, attrs = {}, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) if (k === "text") n.textContent = v; else n.setAttribute(k, v);
  n.append(...kids.filter((k) => k != null));
  return n;
}
const fmtTime = (t) => "at " + t;
const asked = [];
let answer = { ok: false, error: "busy" };
const api = async (path) => { asked.push(path); return answer; };
document.body.append(el("div", { id: "upgrade-installed", hidden: "" }, el("div", { id: "upgrade-installed-notes" })));
`+src[from:to]+`
(async () => {
  const out = [], box = $("#upgrade-installed"), text = () => $("#upgrade-installed-notes").children.map((k) => k.textContent);
  await showInstalled({});
  out.push(box.hidden, asked.length);
  const s = { installed: [{ tag: "v2", name: "v2", url: "https://example.com/v2", installed: 20 }, { tag: "v1", name: "v1", url: "", installed: 0 }] };
  await showInstalled(s);
  out.push(box.hidden, text());
  answer = { ok: true, releases: [{ tag: "v2", notes: "two" }, { tag: "v1", notes: "" }] };
  await showInstalled(s);
  await showInstalled(s);
  out.push(text(), asked);
  console.log(JSON.stringify(out));
})();
`, &got)
	ask := `"/api/upgrade/notes?list=installed&count=2"`
	sameJSON(t, "installed versions", any(got), `[true, 0, false,
		["v2 installed at 20(couldn't read the notes: busy)", "v1(couldn't read the notes: busy)"],
		["v2 installed at 20two", "v1(no notes)"], [`+ask+`, `+ask+`]]`)
}
