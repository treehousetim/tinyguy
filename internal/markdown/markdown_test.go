package markdown

// tests/test_markdown_inline.py: bold, italic and links around inline code in the docs
// renderer; plus the block rules.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestMarkupAroundCode(t *testing.T) {
	for in, want := range map[string]string{
		"**`.tinyguy.toml`**: x": "<strong><code>.tinyguy.toml</code></strong>: x",
		"*a `b` c*":              "<em>a <code>b</code> c</em>",
		"[`x`](/docs)":           `<a href="/docs"><code>x</code></a>`,
	} {
		if got := Inline(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestCodeStaysLiteralAndEscaped(t *testing.T) {
	for in, want := range map[string]string{
		"`**not bold** <b>`":  "<code>**not bold** &lt;b&gt;</code>",
		"[bad](javascript:x)": "[bad](javascript:x)",
		"a\x00 0\x00 b":       "a 0 b", // a stray placeholder byte isn't a code span
	} {
		if got := Inline(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestEmphasisRules(t *testing.T) {
	for in, want := range map[string]string{
		"a *b* c":           "a <em>b</em> c",
		"a*b*c":             "a*b*c",   // inside a word: not emphasis
		"* not *":           "* not *", // spaces inside the marks
		"*a* and *b*":       "<em>a</em> and <em>b</em>",
		"2 * 3 * 4":         "2 * 3 * 4",
		"*x *y* z*":         "<em>x *y</em> z*",
		"[a & b](/x?a=1&b)": `<a href="/x?a=1&amp;amp;b">a &amp; b</a>`,
		"[q](/x'y\")":       `<a href="/x&#x27;y&quot;">q</a>`,
	} {
		if got := Inline(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func readDoc(t *testing.T) string {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "REPO-CONFIG.md"))
	if err != nil {
		t.Skip("no docs/REPO-CONFIG.md")
	}
	return string(b)
}

func TestHeadingIDsMatchTheLinks(t *testing.T) {
	// Every #anchor link in docs/REPO-CONFIG.md names a heading the docs page has.
	text := readDoc(t)
	ids := map[string]bool{}
	for _, m := range regexp.MustCompile(`<h\d id="([^"]+)"`).FindAllStringSubmatch(Render(text), -1) {
		ids[m[1]] = true
	}
	if got := Slug(Inline("`[secrets]`: values the repository needs and doesn't hold")); got !=
		"secrets-values-the-repository-needs-and-doesnt-hold" {
		t.Error(got)
	}
	for _, m := range regexp.MustCompile(`\]\(#([^)]+)\)`).FindAllStringSubmatch(text, -1) {
		if !ids[m[1]] {
			t.Errorf("no heading %s", m[1])
		}
	}
}

func TestRepoConfigHasNoStrayBoldMarks(t *testing.T) {
	html := regexp.MustCompile(`<code>.*?</code>`).ReplaceAllString(Render(readDoc(t)), "")
	if m := regexp.MustCompile(`\*\*`).FindAllString(html, -1); len(m) > 0 {
		t.Error(len(m))
	}
}

func TestBlocks(t *testing.T) {
	md := "# Title's here\n\nOne\nline two\n\n```sh\na < b\n```\n| A | `b|c` |\n|---|---|\n| 1 | 2 |\n| 3 |\n\n" +
		"- one\n  more\n- two\n1. first\n> quoted\n> on\n"
	want := `<h1 id="titles-here">Title's here</h1>` + "\n" +
		"<p>One line two</p>\n" +
		`<pre><code class="lang-sh">a &lt; b</code></pre>` + "\n" +
		`<div class="table"><table><thead><tr><th>A</th><th><code>b|c</code></th></tr></thead><tbody>` +
		`<tr><td data-label="A">1</td><td data-label="b|c">2</td></tr><tr><td data-label="A">3</td></tr></tbody></table></div>` + "\n" +
		"<ul><li>one more</li><li>two</li></ul>\n" +
		"<ol><li>first</li></ol>\n" +
		"<blockquote><p>quoted on</p></blockquote>"
	if got := Render(md); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// tests/test_core.py's MarkdownTests.test_render.
func TestRender(t *testing.T) {
	out := Render("# `.tinyguy.toml`: how\n\nText with `<x>` and **bold** and [a](/docs) and [b](javascript:alert(1)).\n\n" +
		"## Options: settings a copy starts with\n\n| Key | |\n|---|---|\n| `a|b` | <i>no</i> |\n\n" +
		"1. one\n   more\n2. two\n\n```toml\n[x]\na = \"<b>\"\n```\n")
	for _, want := range []string{
		`<h1 id="tinyguy-toml-how"><code>.tinyguy.toml</code>: how</h1>`,
		`id="options-settings-a-copy-starts-with"`, // the dashboard links here
		"<code>&lt;x&gt;</code>",
		"<strong>bold</strong>",
		`<a href="/docs">a</a>`,
		`<td data-label="Key"><code>a|b</code></td><td>&lt;i&gt;no&lt;/i&gt;</td>`, // | inside code stays
		"<ol><li>one more</li><li>two</li></ol>",
		"<pre><code class=\"lang-toml\">[x]\na = \"&lt;b&gt;\"</code></pre>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, `href="javascript`) {
		t.Error("a javascript: link was kept")
	}
	cols := Render("| A `<b>` \"q\" | B |\n|---|---|\n| 1 | 2 |\n")
	if want := `<td data-label="A &lt;b&gt; &quot;q&quot;">1</td><td data-label="B">2</td>`; !strings.Contains(cols, want) {
		t.Errorf("the column's name, as text: %s", cols) // the column's name, as text
	}
}
