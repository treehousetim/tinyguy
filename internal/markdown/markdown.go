package markdown

// A small Markdown to HTML renderer for this repository's own docs (no packages).
//
// Covers what the docs use: #-headings (with anchors), paragraphs, fenced code blocks,
// tables, bullet and numbered lists (one level, with continuation lines), block quotes,
// and inline `code`, **bold**, *italic* and [links](url). Everything is HTML-escaped
// first, so nothing in a doc becomes markup it didn't ask for.

import (
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/treehousetim/tinyguy/internal/pystr"
)

// pySpace is Python's \s for str (Unicode whitespace), for a regexp character class: Go's
// \s is ASCII only.
const pySpace = `\t\n\x{0b}\f\r \x{1c}-\x{1f}\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`

var (
	tagRE      = regexp.MustCompile(`<[^>]+>`)
	apostRE    = regexp.MustCompile(`['\x{2019}]`)
	nonAlnumRE = regexp.MustCompile(`[^a-z0-9]+`)
	codeRE     = regexp.MustCompile("`([^`]+)`")
	strongRE   = regexp.MustCompile(`\*\*(.+?)\*\*`)
	linkRE     = regexp.MustCompile(`\[([^\]]+)\]\(([^)` + pySpace + `]+)\)`)
	safeURLRE  = regexp.MustCompile(`^(https?://|/|#)`)
	placeRE    = regexp.MustCompile("\x00([0-9]+)\x00")
)

// escape is Python's html.escape(s, quote): & < > and, with quote, " and '.
func escape(s string, quote bool) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	if quote {
		s = strings.ReplaceAll(s, `"`, "&quot;")
		s = strings.ReplaceAll(s, "'", "&#x27;")
	}
	return s
}

// Slug is a heading's id, as GitHub makes it for these pages: apostrophes dropped (doesn't
// -> doesnt), every other run of characters that aren't letters or digits a hyphen.
func Slug(text string) string {
	plain := apostRE.ReplaceAllString(tagRE.ReplaceAllString(text, ""), "")
	return strings.Trim(nonAlnumRE.ReplaceAllString(strings.ToLower(plain), "-"), "-")
}

// isWord is Python's \w for str: a letter, a number or "_".
func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) }

// emphasis is re.sub(r"(?<![\w*])\*(?!\s)(.+?)(?<!\s)\*(?![\w*])", r"<em>\1</em>", p),
// written as code: Go's regexp has no lookbehind or lookahead.
func emphasis(p string) string {
	rs := []rune(p)
	var b strings.Builder
	wordOrStar := func(i int) bool { return i >= 0 && i < len(rs) && (rs[i] == '*' || isWord(rs[i])) }
	i := 0
	for i < len(rs) {
		if rs[i] == '*' && !wordOrStar(i-1) && i+1 < len(rs) && !pystr.IsSpace(rs[i+1]) && rs[i+1] != '\n' {
			end := -1
			// the closing * nearest after at least one character, on the same line (. isn't \n)
			for j := i + 2; j < len(rs); j++ {
				if rs[j-1] == '\n' {
					break
				}
				if rs[j] == '*' && !pystr.IsSpace(rs[j-1]) && !wordOrStar(j+1) {
					end = j
					break
				}
			}
			if end > 0 {
				b.WriteString("<em>")
				b.WriteString(string(rs[i+1 : end]))
				b.WriteString("</em>")
				i = end + 1
				continue
			}
		}
		b.WriteRune(rs[i])
		i++
	}
	return b.String()
}

// Inline is a line's inline markup (the Python's _inline).
func Inline(text string) string {
	// Code spans first, set aside under placeholders (nothing inside them is markup), so
	// bold, italic and links can wrap them: **`.tinyguy.toml`** is bold code.
	var codes []string
	p := codeRE.ReplaceAllStringFunc(strings.ReplaceAll(text, "\x00", ""), func(m string) string {
		codes = append(codes, "<code>"+escape(m[1:len(m)-1], false)+"</code>")
		return "\x00" + strconv.Itoa(len(codes)-1) + "\x00"
	})
	p = escape(p, false)
	p = strongRE.ReplaceAllString(p, "<strong>$1</strong>")
	p = emphasis(p)
	p = linkRE.ReplaceAllStringFunc(p, func(m string) string {
		sub := linkRE.FindStringSubmatch(m)
		url := sub[2]
		if !safeURLRE.MatchString(url) { // no javascript: and the like
			return m
		}
		return `<a href="` + escape(url, true) + `">` + sub[1] + "</a>"
	})
	return placeRE.ReplaceAllStringFunc(p, func(m string) string {
		n, _ := strconv.Atoi(m[1 : len(m)-1])
		return codes[n]
	})
}

func cells(line string) []string {
	line = pystr.Strip(line)
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	// split on | not inside a code span
	var out []string
	var cur strings.Builder
	inCode := false
	for _, ch := range line {
		if ch == '`' {
			inCode = !inCode
		}
		if ch == '|' && !inCode {
			out = append(out, pystr.Strip(cur.String()))
			cur.Reset()
		} else {
			cur.WriteRune(ch)
		}
	}
	return append(out, pystr.Strip(cur.String()))
}

// heading is ^(#{1,6})\s+(.*)$: the level and the text, or 0.
func heading(line string) (int, string) {
	n := 0
	for n < len(line) && line[n] == '#' {
		n++
	}
	if n < 1 || n > 6 {
		return 0, ""
	}
	rest := line[n:]
	if trimmed := pystr.LStrip(rest); trimmed != rest {
		return n, trimmed
	}
	return 0, ""
}

// tableRule is ^\s*\|?\s*:?-{3,} (the line under a table's head).
func tableRule(line string) bool {
	s := pystr.LStrip(line)
	s = strings.TrimPrefix(s, "|")
	s = pystr.LStrip(s)
	s = strings.TrimPrefix(s, ":")
	return strings.HasPrefix(s, "---")
}

// listItem is ^(\s*)([-*]|\d+\.)\s+(.*)$: whether the line is an item, whether it is
// numbered, and its text.
func listItem(line string) (bool, bool, string) {
	s := pystr.LStrip(line)
	ordered := false
	switch {
	case strings.HasPrefix(s, "-"), strings.HasPrefix(s, "*"):
		s = s[1:]
	default:
		i := 0
		for _, r := range s {
			if !unicode.IsDigit(r) {
				break
			}
			i += len(string(r))
		}
		if i == 0 || !strings.HasPrefix(s[i:], ".") {
			return false, false, ""
		}
		s, ordered = s[i+1:], true
	}
	rest := pystr.LStrip(s)
	if rest == s {
		return false, false, ""
	}
	return true, ordered, rest
}

// Render is a Markdown document as HTML.
func Render(md string) string {
	lines := pystr.SplitLines(md, false)
	var out, para []string
	i := 0
	flush := func() {
		if len(para) > 0 {
			parts := make([]string, len(para))
			for k, x := range para {
				parts[k] = pystr.Strip(x)
			}
			out = append(out, "<p>"+Inline(strings.Join(parts, " "))+"</p>")
			para = nil
		}
	}
	for i < len(lines) {
		line := lines[i]
		if strings.HasPrefix(line, "```") {
			flush()
			lang := pystr.Strip(line[3:])
			var body []string
			i++
			for i < len(lines) && !strings.HasPrefix(lines[i], "```") {
				body = append(body, lines[i])
				i++
			}
			i++
			cls := ""
			if lang != "" {
				cls = ` class="lang-` + escape(lang, true) + `"`
			}
			out = append(out, "<pre><code"+cls+">"+escape(strings.Join(body, "\n"), false)+"</code></pre>")
			continue
		}
		if n, text := heading(line); n > 0 {
			flush()
			text = Inline(pystr.Strip(text))
			out = append(out, "<h"+strconv.Itoa(n)+` id="`+Slug(text)+`">`+text+"</h"+strconv.Itoa(n)+">")
			i++
			continue
		}
		if strings.HasPrefix(pystr.LStrip(line), "|") && i+1 < len(lines) && tableRule(lines[i+1]) {
			flush()
			head := cells(line)
			i += 2
			var rows [][]string
			for i < len(lines) && strings.HasPrefix(pystr.LStrip(lines[i]), "|") {
				rows = append(rows, cells(lines[i]))
				i++
			}
			var b strings.Builder
			b.WriteString(`<div class="table"><table><thead><tr>`)
			labels := make([]string, len(head))
			for k, c := range head {
				b.WriteString("<th>" + Inline(c) + "</th>")
				// each cell names its column (data-label), for a narrow screen that shows a row as lines
				labels[k] = escape(pystr.Strip(html.UnescapeString(tagRE.ReplaceAllString(Inline(c), ""))), true)
			}
			b.WriteString("</tr></thead><tbody>")
			for _, r := range rows {
				b.WriteString("<tr>")
				for k, c := range r {
					if k < len(labels) && labels[k] != "" {
						b.WriteString(`<td data-label="` + labels[k] + `">`)
					} else {
						b.WriteString("<td>")
					}
					b.WriteString(Inline(c) + "</td>")
				}
				b.WriteString("</tr>")
			}
			b.WriteString("</tbody></table></div>")
			out = append(out, b.String())
			continue
		}
		if ok, ordered, _ := listItem(line); ok {
			flush()
			var items [][]string
			for i < len(lines) {
				if isItem, o, text := listItem(lines[i]); isItem && o == ordered {
					items = append(items, []string{text})
					i++
				} else if len(items) > 0 && (strings.HasPrefix(lines[i], " ") || strings.HasPrefix(lines[i], "\t")) &&
					pystr.Strip(lines[i]) != "" {
					items[len(items)-1] = append(items[len(items)-1], pystr.Strip(lines[i])) // a continuation of the item
					i++
				} else {
					break
				}
			}
			tag := "ul"
			if ordered {
				tag = "ol"
			}
			var b strings.Builder
			b.WriteString("<" + tag + ">")
			for _, it := range items {
				b.WriteString("<li>" + Inline(strings.Join(it, " ")) + "</li>")
			}
			b.WriteString("</" + tag + ">")
			out = append(out, b.String())
			continue
		}
		if strings.HasPrefix(line, ">") {
			flush()
			var quote []string
			for i < len(lines) && strings.HasPrefix(lines[i], ">") {
				quote = append(quote, pystr.Strip(lines[i][1:]))
				i++
			}
			out = append(out, "<blockquote><p>"+Inline(strings.Join(quote, " "))+"</p></blockquote>")
			continue
		}
		if pystr.Strip(line) == "" {
			flush()
		} else {
			para = append(para, line)
		}
		i++
	}
	flush()
	return strings.Join(out, "\n")
}
