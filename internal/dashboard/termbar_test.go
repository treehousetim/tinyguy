package dashboard

// The dashboard on a phone: the terminal key bar's keys (static/keybar.js, run in node), and
// the dashboard page loading it (tests/test_termbar.py).

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"context"

	"github.com/treehousetim/tinyguy/internal/config"
)

func staticDir() string { return filepath.Join(config.RepoRoot, "dashboard", "static") }

func readStatic(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(staticDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// runKeys runs keybar.js's key functions (everything before the page part), then script, in
// node, and decodes what it prints into out.
func runKeys(t *testing.T, script string, out any) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node isn't installed")
	}
	src := readStatic(t, "keybar.js")
	head := strings.Split(src, "\n// ------------------------------------------------------------------ the page\n")[0]
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-e", head+"\n"+script)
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

func TestEachKey(t *testing.T) {
	var got map[string]any
	runKeys(t, `
const keys = ["esc", "tab", "enter", "ctrlc", "pipe", "tilde", "slash", "dash", "up", "down", "right", "left"];
const out = {};
for (const k of keys) out[k] = [termKeyData(k), termKeyData(k, { ctrl: true }), termKeyData(k, { appCursor: true })];
out.unknown = termKeyData("nope");
console.log(JSON.stringify(out));
`, &got)
	three := func(k string) []string {
		var out []string
		for _, x := range got[k].([]any) {
			out = append(out, x.(string))
		}
		return out
	}
	want := map[string][]string{
		"esc": {"\x1b", "\x1b", "\x1b"}, "tab": {"\t", "\t", "\t"}, "enter": {"\r", "\r", "\r"},
		"tilde": {"~", "\x1e", "~"}, // Ctrl-~ is Ctrl-^
		"slash": {"/", "\x1f", "/"}, // Ctrl-/ is Ctrl-_ (undo in many programs)
		"dash":  {"-", "\x1f", "-"},
		// arrows: normal mode, with Ctrl (xterm's modifier 5), application cursor mode (DECCKM)
		"up": {"\x1b[A", "\x1b[1;5A", "\x1bOA"}, "down": {"\x1b[B", "\x1b[1;5B", "\x1bOB"},
		"right": {"\x1b[C", "\x1b[1;5C", "\x1bOC"}, "left": {"\x1b[D", "\x1b[1;5D", "\x1bOD"},
	}
	for k, w := range want {
		if !slices.Equal(three(k), w) {
			t.Errorf("%s: %q, want %q", k, three(k), w)
		}
	}
	if three("ctrlc")[0] != "\x03" || three("pipe")[0] != "|" || got["unknown"] != "" {
		t.Fatal(got)
	}
}

func TestCtrlWithATypedCharacter(t *testing.T) {
	var got []string
	runKeys(t, `
console.log(JSON.stringify(["a", "c", "C", "z", "[", "\\", "]", "@", " ", "?", "1", "é", "ab", "\t"].map(ctrlChar)));
`, &got)
	want := []string{"\x01", "\x03", "\x03", "\x1a", "\x1b", "\x1c", "\x1d", "\x00", "\x00", "\x7f", "1", "é", "ab", "\t"}
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
}

func TestEveryKeyOnTheBarTypesSomething(t *testing.T) {
	page := readStatic(t, "index.html")
	bar := regexp.MustCompile(`(?s)<div class="keys" id="keys".*?</div>`).FindString(page)
	var keys []string
	for _, m := range regexp.MustCompile(`data-key="([a-z]+)"`).FindAllStringSubmatch(bar, -1) {
		keys = append(keys, m[1])
	}
	if len(keys) < 3 || !slices.Equal(keys[:3], []string{"esc", "tab", "ctrl"}) {
		t.Fatal(keys)
	}
	for _, k := range []string{"left", "up", "down", "right", "pipe", "tilde", "slash", "dash"} {
		if !slices.Contains(keys, k) {
			t.Fatal("missing", k)
		}
	}
	var fonts []string
	for _, m := range regexp.MustCompile(`data-font="(-?1)"`).FindAllStringSubmatch(bar, -1) {
		fonts = append(fonts, m[1])
	}
	if !slices.Equal(fonts, []string{"-1", "1"}) { // A− and A+
		t.Fatal(fonts)
	}
	// every button has a name a screen reader can say
	for _, b := range regexp.MustCompile(`(?s)<button[^>]*>.*?</button>`).FindAllString(bar, -1) {
		if !regexp.MustCompile(`aria-label="[^"]+"`).MatchString(b) && !regexp.MustCompile(`>\s*[A-Za-z^]+\s*<`).MatchString(b) {
			t.Fatal("no name:", b)
		}
	}
	ks, _ := json.Marshal(keys)
	var typed []string
	runKeys(t, "console.log(JSON.stringify("+string(ks)+".map((k) => termKeyData(k))));", &typed)
	for i, k := range keys {
		if typed[i] == "" && k != "ctrl" && k != "hide" { // Ctrl and Hide act on the bar itself
			t.Error("types nothing:", k)
		}
	}
}

func TestTheDashboardLoadsItsScriptsAndStyles(t *testing.T) {
	page := readStatic(t, "index.html")
	var refs []string
	for _, m := range regexp.MustCompile(`(?:src|href)="([^"#:]+\.(?:js|css|svg|png|webmanifest))"`).FindAllStringSubmatch(page, -1) {
		refs = append(refs, m[1])
	}
	app, bar := slices.Index(refs, "app.js"), slices.Index(refs, "keybar.js")
	if bar < 0 || app < 0 || app > bar { // it uses app.js's functions
		t.Fatal(refs)
	}
	for _, ref := range refs {
		if st, err := os.Stat(filepath.Join(staticDir(), strings.TrimLeft(ref, "/"))); err != nil || !st.Mode().IsRegular() {
			t.Error("missing", ref)
		}
	}
}

func TestNoInlineStylesOrScripts(t *testing.T) {
	// The pages' Content-Security-Policy allows neither (SecurityHeaders).
	files, _ := filepath.Glob(filepath.Join(staticDir(), "*.html"))
	if len(files) == 0 {
		t.Fatal("no pages")
	}
	scriptTag := regexp.MustCompile(`<script[^>]*`)
	src := regexp.MustCompile(`\bsrc=`)
	style := regexp.MustCompile(`\sstyle=`)
	for _, f := range files {
		b, _ := os.ReadFile(f)
		text := string(b)
		// <script(?![^>]*\bsrc=): Go's regexp has no lookahead.
		for _, tag := range scriptTag.FindAllString(text, -1) {
			if !src.MatchString(tag) {
				t.Error(filepath.Base(f), "inline script:", tag)
			}
		}
		if style.MatchString(text) || strings.Contains(text, "<style") {
			t.Error(filepath.Base(f), "inline style")
		}
	}
}

// The front proxy (edge/Caddyfile) sends every path that starts with /term to the web
// terminals, whatever follows: a page file under such a name is never served by the
// dashboard. The key bar's script was termbar.js, and no browser behind the proxy got it.
func TestNoPageFileHasANameTheProxySendsToTheTerminals(t *testing.T) {
	caddy, err := os.ReadFile(filepath.Join(config.RepoRoot, "edge", "Caddyfile"))
	if err != nil {
		t.Fatal(err)
	}
	var prefixes []string
	for _, m := range regexp.MustCompile(`(?m)^\s*handle(?:_path)?\s+/([A-Za-z0-9._-]+)\*`).FindAllStringSubmatch(string(caddy), -1) {
		prefixes = append(prefixes, m[1])
	}
	if !slices.Contains(prefixes, "term") {
		t.Fatalf("the proxy's /term* route wasn't found: %v", prefixes)
	}
	files, err := os.ReadDir(staticDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		for _, p := range prefixes {
			if strings.HasPrefix(f.Name(), p) {
				t.Errorf("dashboard/static/%s: the proxy sends /%s* elsewhere, so the dashboard never serves it", f.Name(), p)
			}
		}
	}
}
