package agents

import (
	"regexp"
	"strings"

	"github.com/treehousetim/tinyguy/internal/pystr"
)

// The Python reads a TOML file's lines with config._toml_lines, which internal/config has
// as the unexported tomlLines; this is the same reading, kept here until config exports it
// (reported to the foundation).

var headerRE = regexp.MustCompile(`^\s*\[\s*([A-Za-z0-9_."' -]+?)\s*\]\s*(#.*)?\n?$`)
var arrayHeaderRE = regexp.MustCompile(`^\s*\[\[`)

type tomlLine struct {
	text string
	kind string // "header:<name>", "array", "blank", "comment", "key" or "more"
}

// tomlLines is each line with its kind: "header:<name>", "array", "blank", "comment",
// "key", or "more" (a line inside a multi-line string or array that started on an earlier
// line).
func tomlLines(text string) []tomlLine {
	var out []tomlLine
	inML := ""
	depth := 0
	for _, line := range pystr.SplitLines(text, true) {
		var kind string
		if inML != "" || depth > 0 {
			kind = "more"
		} else {
			bare := pystr.Strip(line)
			m := headerRE.FindStringSubmatch(line)
			switch {
			case bare == "":
				kind = "blank"
			case strings.HasPrefix(bare, "#"):
				kind = "comment"
			case arrayHeaderRE.MatchString(line):
				kind = "array"
			case m != nil:
				kind = "header:" + strings.NewReplacer(`"`, "", "'", "", " ", "").Replace(m[1])
			default:
				kind = "key"
			}
		}
		i, n := 0, len(line)
		if kind == "array" || strings.HasPrefix(kind, "header:") {
			i = n
		}
		for i < n {
			if inML != "" {
				j := strings.Index(line[i:], inML)
				if j < 0 {
					break
				}
				i, inML = i+j+3, ""
				continue
			}
			ch := line[i]
			if ch == '#' {
				break
			}
			if strings.HasPrefix(line[i:], `"""`) || strings.HasPrefix(line[i:], "'''") {
				inML, i = line[i:i+3], i+3
				continue
			}
			if ch == '"' || ch == '\'' {
				j := i + 1
				for j < n && line[j] != ch {
					if ch == '"' && line[j] == '\\' {
						j += 2
					} else {
						j++
					}
				}
				i = j + 1
				continue
			}
			switch ch {
			case '[', '{':
				depth++
			case ']', '}':
				if depth > 0 {
					depth--
				}
			}
			i++
		}
		out = append(out, tomlLine{line, kind})
	}
	return out
}
