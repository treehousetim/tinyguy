package agents

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

func init() {
	person.Register("agents.u_signed_in", func(a []json.RawMessage) (any, error) {
		var home string
		var ids []string
		if err := person.Args(a, &home, &ids); err != nil {
			return nil, err
		}
		return USignedIn(home, ids), nil
	})
	person.Register("agents.u_update_settings", func(a []json.RawMessage) (any, error) {
		var home string
		var on []string
		if err := person.Args(a, &home, &on); err != nil {
			return nil, err
		}
		return UUpdateSettings(home, on)
	})
	person.Register("agents.u_sync_marked", func(a []json.RawMessage) (any, error) {
		var home string
		var want map[string]string
		var candidates, ownDirs []string
		var marks any
		if err := person.Args(a, &home, &want, &candidates, &marks, &ownDirs); err != nil {
			return nil, err
		}
		// The Python takes a list of marks; anything else counts as none.
		var ms []string
		if l, ok := marks.([]any); ok {
			for _, m := range l {
				s, ok := m.(string)
				if !ok {
					return nil, valueError("marker lines are needed")
				}
				ms = append(ms, s)
			}
		}
		return USyncMarked(home, want, candidates, ms, ownDirs)
	})
}

// valueError is the Python's ValueError across the run-as boundary.
type valueError string

func (e valueError) Error() string    { return string(e) }
func (e valueError) TypeName() string { return "ValueError" }

// USignedIn runs as the person: for each agent, is it signed in? A credentials file exists,
// or an API key is set in its settings file.
func USignedIn(home string, ids []string) map[string]bool {
	out := map[string]bool{}
	for _, id := range ids {
		a, ok := Agents[id]
		if !ok {
			continue
		}
		yes := false
		for _, f := range a.Creds {
			if st, err := os.Stat(filepath.Join(home, f)); err == nil && st.Mode().IsRegular() {
				yes = true
				break
			}
		}
		for _, kf := range a.KeyFiles {
			if yes {
				break
			}
			b, err := os.ReadFile(filepath.Join(home, kf[0]))
			if err != nil {
				continue
			}
			re := regexp.MustCompile(`(?m)^\s*(export\s+)?` + regexp.QuoteMeta(kf[1]) + `\s*=\s*\S`)
			yes = re.MatchString(strings.ToValidUTF8(string(b), "�"))
		}
		out[id] = yes
	}
	return out
}

// ------------------------------------------------------------------ the agents' own update checks
// Tiny Guy installs these agents' versions, so each one's own update check is turned off
// for each person while the agent is on. What is written, by agent:
//
//	codex:  ~/.codex/config.toml, check_for_update_on_startup = false (a root key: Codex's
//	        configuration reference); recorded by UpdateMark on the line above it.
//	grok:   ~/.grok/config.toml, [cli] auto_update = false (Grok Build's settings
//	        reference); recorded by UpdateMark on the line above it (and above [cli] when
//	        Tiny Guy added that table).
//	agy:    nothing in a file. Antigravity CLI's own updater is turned off by
//	        AGY_CLI_DISABLE_AUTO_UPDATE=true in the environment (its troubleshooting page),
//	        which its windows and its sign-in window get (Agent.Env).
//
// A setting the person wrote themselves (no record) is left as it is.

// UpdateMark is the line above each setting Tiny Guy wrote.
const UpdateMark = "# tinyguy:agent-updates: the next line was written by Tiny Guy; it is removed when this agent is turned off."

// TOMLSetting is where an agent's own update check is turned off: (file under ~, table ("" =
// the root), key).
type TOMLSetting struct{ File, Table, Key string }

// TOMLSettings is the agents whose update check is a TOML setting (codex, then grok).
var TOMLSettings = []struct {
	ID string
	TOMLSetting
}{
	{"codex", TOMLSetting{".codex/config.toml", "", "check_for_update_on_startup"}},
	{"grok", TOMLSetting{".grok/config.toml", "cli", "auto_update"}},
}

// UpdateSettings is what turns off each agent's own update check (the Agents tab shows it).
var UpdateSettings = map[string]string{
	"codex": "~/.codex/config.toml: check_for_update_on_startup",
	"grok":  "~/.grok/config.toml: [cli] auto_update",
	"agy":   "AGY_CLI_DISABLE_AUTO_UPDATE=true in its windows' environment",
}

// writeAsIs writes text to p (in the person's home, as them) through a temporary file,
// keeping the file's mode when it exists.
func writeAsIs(p, text string, mode os.FileMode) error {
	if st, err := os.Stat(p); err == nil {
		mode = st.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.WriteString(text)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, mode)
	}
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// tomlTable is the value at table ("" = the document) of a loaded TOML document: (value,
// present).
func tomlTable(data map[string]any, table string) (any, bool) {
	if table == "" {
		return data, true
	}
	v, ok := data[table]
	return v, ok
}

// TOMLUpdateOff is text (a TOML file) with `<key> = false` added in [<table>] ("" = the
// root), each added line under an UpdateMark line. Unchanged when it is there already
// (ours or the person's). ok false when the file isn't valid TOML, or the key can't be
// added safely.
func TOMLUpdateOff(text, table, key string) (string, bool) {
	data, err := config.LoadsTOML(text)
	if err != nil {
		return "", false
	}
	holderV, present := tomlTable(data, table)
	holder, isTable := holderV.(map[string]any)
	if present && !isTable {
		return "", false
	}
	if present {
		if _, ok := holder[key]; ok {
			return text, true
		}
	}
	lines := tomlLines(text)
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.text
	}
	if len(out) > 0 && !strings.HasSuffix(out[len(out)-1], "\n") {
		out[len(out)-1] += "\n"
	}
	add := []string{UpdateMark + "\n", key + " = false\n"}
	insert := func(at int, xs []string) {
		out = append(out[:at], append(append([]string{}, xs...), out[at:]...)...)
	}
	if table == "" {
		at := len(lines)
		for i, l := range lines {
			if strings.HasPrefix(l.kind, "header:") || l.kind == "array" {
				at = i
				break
			}
		}
		for at > 0 && lines[at-1].kind == "comment" && pystr.Strip(lines[at-1].text) != UpdateMark {
			at-- // a table's own comment stays with it
		}
		xs := add
		if at < len(lines) {
			xs = append(append([]string{}, add...), "\n")
		}
		insert(at, xs)
	} else {
		at := -1
		for i, l := range lines {
			if l.kind == "header:"+table {
				at = i
				break
			}
		}
		if at < 0 {
			if present {
				return "", false // set some other way (a dotted key, an inline table)
			}
			if len(out) > 0 && pystr.Strip(out[len(out)-1]) != "" {
				out = append(out, "\n")
			}
			out = append(out, UpdateMark+"\n", "["+table+"]\n")
			out = append(out, add...)
		} else {
			insert(at+1, add)
		}
	}
	text2 := strings.Join(out, "")
	d2, err := config.LoadsTOML(text2)
	if err != nil {
		return "", false
	}
	h2, _ := tomlTable(d2, table)
	m2, _ := h2.(map[string]any)
	if v, ok := m2[key].(bool); !ok || v {
		return "", false
	}
	return text2, true
}

func keyFalseRE(key string) *regexp.Regexp {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(key) + `\s*=\s*false$`)
}

// TOMLUpdateRemove is text without what TOMLUpdateOff added: each UpdateMark line and the
// line under it, when that line is still `<key> = false` (or the [<table>] header, which is
// removed only when nothing else is left in that table).
func TOMLUpdateRemove(text, table, key string) string {
	lines := pystr.SplitLines(text, true)
	keyRE := keyFalseRE(key)
	var out []string
	for i := 0; i < len(lines); {
		line := lines[i]
		nxt := ""
		if i+1 < len(lines) {
			nxt = pystr.Strip(lines[i+1])
		}
		if pystr.Strip(line) == UpdateMark && keyRE.MatchString(nxt) {
			i += 2
			// the blank line added after it, when there is one before it too (or nothing)
			if i < len(lines) && pystr.Strip(lines[i]) == "" && (len(out) == 0 || pystr.Strip(out[len(out)-1]) == "") {
				i++
			}
			continue
		}
		if pystr.Strip(line) == UpdateMark && table != "" && nxt == "["+table+"]" {
			oursOnly := true
			for _, later := range lines[min(i+2, len(lines)):] {
				s := pystr.Strip(later)
				if strings.HasPrefix(s, "[") {
					break
				}
				if !(s == "" || strings.HasPrefix(s, "#") || keyRE.MatchString(s)) {
					oursOnly = false
				}
			}
			if oursOnly {
				i += 2
				continue
			}
			i++ // their keys are in it: the header stays, the mark goes
			continue
		}
		out = append(out, line)
		i++
	}
	for len(out) > 1 && pystr.Strip(out[len(out)-1]) == "" && pystr.Strip(out[len(out)-2]) == "" {
		out = out[:len(out)-1]
	}
	text2 := strings.Join(out, "")
	if _, err := config.LoadsTOML(text2); err != nil {
		return text
	}
	return text2
}

// Changes is a person-side sync's answer: {"written": [...], "removed": [...], "kept": [...]}.
type Changes struct {
	Written []string `json:"written"`
	Removed []string `json:"removed"`
	Kept    []string `json:"kept"`
}

func newChanges() Changes { return Changes{Written: []string{}, Removed: []string{}, Kept: []string{}} }

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func isLink(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode()&fs.ModeSymlink != 0
}

// UUpdateSettings runs as the person: turn off the own update check of each agent in onIDs
// (of codex and grok), and remove what Tiny Guy wrote for the others. kept: a file left as
// it is, because it is a link, isn't valid, or the person set the value themselves.
func UUpdateSettings(home string, onIDs []string) (Changes, error) {
	res := newChanges()
	for _, s := range TOMLSettings {
		rel := s.File
		p := filepath.Join(home, rel)
		if isLink(p) {
			res.Kept = append(res.Kept, rel)
			continue
		}
		var text string
		exists := true
		b, err := os.ReadFile(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			exists = false
		case err != nil:
			res.Kept = append(res.Kept, rel)
			continue
		default:
			text = string(b)
		}
		if contains(onIDs, s.ID) {
			text2, ok := TOMLUpdateOff(text, s.Table, s.Key)
			switch {
			case !ok:
				res.Kept = append(res.Kept, rel)
			case text2 != text:
				if err := writeAsIs(p, text2, 0o600); err != nil {
					return res, err
				}
				res.Written = append(res.Written, rel)
			case !strings.Contains(text, UpdateMark):
				res.Kept = append(res.Kept, rel) // their own setting
			}
		} else if exists && strings.Contains(text, UpdateMark) {
			text2 := TOMLUpdateRemove(text, s.Table, s.Key)
			if text2 != text {
				if err := writeAsIs(p, text2, 0o600); err != nil {
					return res, err
				}
				res.Removed = append(res.Removed, rel)
			}
		}
	}
	return res, nil
}

// ------------------------------------------------------------------ plugins' files for the agents
// Where each agent reads a skill and a slash command (paths under ~, {name}: the skill's or
// command's name). The shared skill folder ~/.agents/skills is read by Codex and Grok Build.
// Antigravity CLI reads global skills from ~/.gemini/config/skills (shared with the
// Antigravity app) and, for the CLI alone, ~/.gemini/antigravity-cli/skills; it has no
// separate command files: each skill is also its slash command (/<name>), so a plugin's
// command is written as a skill in the CLI's own folder. Every file is Markdown with a YAML
// front matter (internal/pluginapply writes each form).

// SharedSkill is the skill folder Codex and Grok Build share.
const SharedSkill = ".agents/skills/{name}/SKILL.md"

// PluginFiles is where each agent keeps a plugin's "skill" and "command".
var PluginFiles = map[string]map[string]string{
	"claude": {"skill": ".claude/skills/{name}/SKILL.md", "command": ".claude/commands/{name}.md"},
	"codex":  {"skill": SharedSkill, "command": ".codex/prompts/{name}.md"},
	"grok":   {"skill": SharedSkill, "command": ".grok/skills/{name}/SKILL.md"},
	"agy": {"skill": ".gemini/config/skills/{name}/SKILL.md",
		"command": ".gemini/antigravity-cli/skills/{name}/SKILL.md"},
}

// PluginFilePath is where agent keeps the skill or command name (a path under ~).
func PluginFilePath(agent, kind, name string) string {
	return strings.ReplaceAll(PluginFiles[agent][kind], "{name}", name)
}

// inside reports whether rel is a relative path under the home folder (no "..").
func inside(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") {
		return false
	}
	n := 0
	for _, part := range strings.Split(rel, "/") {
		switch part {
		case "", ".":
			continue
		case "..":
			return false
		}
		n++
	}
	return n > 0
}

// USyncMarked runs as the person: make the marked files in their home match want ({path
// under ~: text}). A file is ours when one of its lines is exactly one of marks (whole
// lines, so a file that only quotes a marker isn't). A file is written only where there is
// none, or where the one there is ours (a person's own file of the same name stays); of
// candidates, a file that is ours and isn't wanted is removed, with its folder when that
// is left empty and its name is in ownDirs. Links are never followed or replaced. kept = a
// file of theirs in the way.
func USyncMarked(home string, want map[string]string, candidates, marks, ownDirs []string) (Changes, error) {
	res := newChanges()
	markSet := map[string]bool{}
	for _, m := range marks {
		markSet[m] = true
	}
	if len(markSet) == 0 {
		return res, valueError("marker lines are needed")
	}
	for m := range markSet {
		if pystr.Len(m) < 10 || strings.Contains(m, "\n") {
			return res, valueError("marker lines are needed")
		}
	}
	ours := func(p string) bool {
		st, err := os.Lstat(p)
		if err != nil || !st.Mode().IsRegular() {
			return false
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return false
		}
		for _, line := range pystr.SplitLines(strings.ToValidUTF8(string(b), "�"), false) {
			if markSet[pystr.RStrip(line)] {
				return true
			}
		}
		return false
	}
	gone := map[string]bool{}
	for _, c := range candidates {
		if _, ok := want[c]; !ok {
			gone[c] = true
		}
	}
	for _, rel := range sortedKeys(gone) {
		p := filepath.Join(home, rel)
		if !inside(rel) || !ours(p) {
			continue
		}
		if err := os.Remove(p); err != nil {
			return res, err
		}
		res.Removed = append(res.Removed, rel)
		if contains(ownDirs, filepath.Base(filepath.Dir(p))) {
			_ = os.Remove(filepath.Dir(p)) // only when it is empty
		}
	}
	rels := make([]string, 0, len(want))
	for rel := range want {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		text := want[rel]
		p := filepath.Join(home, rel)
		if !inside(rel) {
			continue
		}
		if _, err := os.Stat(p); isLink(p) || (err == nil && !ours(p)) {
			res.Kept = append(res.Kept, rel)
			continue
		}
		if b, err := os.ReadFile(p); err == nil && string(b) == text {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return res, err
		}
		f, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".")
		if err != nil {
			return res, err
		}
		tmp := f.Name()
		_, err = f.WriteString(text)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Chmod(tmp, 0o644)
		}
		if err == nil {
			err = os.Rename(tmp, p)
		}
		if err != nil {
			os.Remove(tmp)
			return res, err
		}
		res.Written = append(res.Written, rel)
	}
	return res, nil
}
