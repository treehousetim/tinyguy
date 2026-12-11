package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// TOMLString is a TOML basic string (JSON's escapes, which TOML reads; characters outside
// the BMP as themselves, since TOML refuses surrogate pairs).
func TOMLString(value string) string { return pyjson.Quote(value, false) }

// CatalogTOML is a catalog.d file's text.
func CatalogTOML(e CatalogEntry) string {
	out := "# Tiny Guy's catalog: one repository anyone here can add to their list (Settings → Catalog).\n" +
		fmt.Sprintf("repo = %s\nlabel = %s\n", TOMLString(e.Repo), TOMLString(e.Label))
	if e.Branch != "" {
		out += fmt.Sprintf("branch = %s\n", TOMLString(e.Branch))
	}
	out += fmt.Sprintf("added_by = %s\nadded = %d\n", TOMLString(e.AddedBy), e.Added)
	if e.RemovedAt != 0 {
		out += fmt.Sprintf("removed_at = %d\nremoved_by = %s\n", e.RemovedAt, TOMLString(e.RemovedBy))
	}
	return out
}

// CatalogGroupTOML is a catalog-groups.d file's text.
func CatalogGroupTOML(g CatalogGroup) string {
	q := make([]string, len(g.Repos))
	for i, r := range g.Repos {
		q[i] = TOMLString(r)
	}
	return "# Tiny Guy's catalog: a group of repositories worked on together.\n" +
		fmt.Sprintf("name = %s\nlabel = %s\n", TOMLString(g.Name), TOMLString(g.Label)) +
		fmt.Sprintf("repos = [%s]\nadded_by = %s\n", strings.Join(q, ", "), TOMLString(g.AddedBy))
}

// ------------------------------------------------------------------ rewriting one table
// The root helper changes [dns], [upgrade], [agents], [plugins], [reboot],
// [remote_control] and [limits] in /etc/tinyguy/config.toml (the Settings page's DNS, Upgrades, Agents, Plugins and Machine
// tabs). Everything else in the file stays as it was written, comments included.

// The Python's patterns end in $, which also matches before a line's final "\n"; the
// lines here keep their ends, so the Go patterns allow one.
var headerRE = regexp.MustCompile(`^\s*\[\s*([A-Za-z0-9_."' -]+?)\s*\]\s*(#.*)?\n?$`)
var arrayHeaderRE = regexp.MustCompile(`^\s*\[\[`)
var arrayNameRE = regexp.MustCompile(`^\s*\[\[\s*([A-Za-z0-9_."' -]+?)\s*\]\]`)

type tomlLine struct {
	text string
	kind string // "header:<name>", "array", "blank", "comment", "key" or "more"
}

func headerName(s string) string {
	return strings.NewReplacer(`"`, "", "'", "", " ", "").Replace(s)
}

// tomlLines is each line with its kind: "header:<name>", "array", "blank", "comment",
// "key", or "more" (a line inside a multi-line string or array that started on an earlier
// line).
func tomlLines(text string) []tomlLine {
	var out []tomlLine
	inML := "" // the open multi-line string's quotes, if any
	depth := 0 // open [ ] / { } of a value continuing across lines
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
				kind = "header:" + headerName(m[1])
			default:
				kind = "key"
			}
		}
		// Follow strings, comments and brackets to the end of the line.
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

// ReplaceTable is text (a TOML file) with table [name]'s keys replaced by body (lines of
// `key = value`). Every other line stays: other tables, root keys, and the comments and
// blank lines inside [name] too. Without the table, it is added at the end. A file that
// sets name some other way (a dotted key, an inline table) is refused, as is a result that
// isn't valid TOML.
func ReplaceTable(text, name, body string) (string, error) {
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	lines := tomlLines(text)
	current := "" // the table the line is in ("" = root)
	start := -1
	rootKey := regexp.MustCompile(`^\s*` + regexp.QuoteMeta(name) + `\s*[.=]`)
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l.kind, "header:"):
			current = l.kind[7:]
			if current == name {
				if start >= 0 {
					return "", Errorf("[%s] appears twice", name)
				}
				start = i
			}
		case l.kind == "array":
			current = "[[]]"
		case l.kind == "key" && current == "" && rootKey.MatchString(l.text):
			return "", Errorf("%s is set outside a [%s] table; change it by hand", name, name)
		}
	}
	var out string
	if start < 0 {
		out = text
		if out != "" && !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		if out != "" && !strings.HasSuffix(out, "\n\n") {
			out += "\n"
		}
		out += "[" + name + "]\n" + body
	} else {
		end := len(lines)
		for j := start + 1; j < len(lines); j++ {
			if strings.HasPrefix(lines[j].kind, "header:") || lines[j].kind == "array" {
				end = j
				break
			}
		}
		kept := []string{lines[start].text}
		placed := false
		for _, l := range lines[start+1 : end] {
			if l.kind == "key" || l.kind == "more" {
				if !placed {
					kept = append(kept, body)
					placed = true
				}
				continue
			}
			kept = append(kept, l.text)
		}
		if !placed {
			// No keys yet: right after the header (before trailing comments, which usually
			// belong to the next table).
			kept = append(kept[:1], append([]string{body}, kept[1:]...)...)
		}
		if !strings.HasSuffix(kept[0], "\n") {
			kept[0] += "\n"
		}
		var b strings.Builder
		for _, l := range lines[:start] {
			b.WriteString(l.text)
		}
		b.WriteString(strings.Join(kept, ""))
		for _, l := range lines[end:] {
			b.WriteString(l.text)
		}
		out = b.String()
	}
	if _, err := LoadsTOML(out); err != nil {
		return "", Errorf("the changed file wouldn't load (%s); change [%s] by hand", err.Error(), name)
	}
	return out, nil
}

// ------------------------------------------------------------------ [agents]: earlier names

// MigrateAgentsText is text (the machine's config) with [agents] written in this release's
// names (gemini -> agy, gemini_version dropped; comments and other tables stay). ok false
// when there is nothing to rename. An Error when the table doesn't load.
func MigrateAgentsText(text string) (string, bool, error) {
	raw, err := LoadsTOML(text)
	if err != nil {
		return "", false, Errorf("%s", err.Error())
	}
	agents, isTable := raw["agents"].(map[string]any)
	if !isTable {
		return "", false, nil
	}
	has := false
	for _, k := range LegacyAgentKeys {
		_, ok := agents[k]
		has = has || ok
	}
	if !has {
		return "", false, nil
	}
	a, err := ParseAgents(agents)
	if err != nil {
		return "", false, err
	}
	out, err := ReplaceTable(text, "agents", AgentsTOML(a))
	if err != nil {
		return "", false, err
	}
	return out, true, nil
}

// replaceWithBackup writes body to path and the previous text to backup (mode 600), each
// through a file beside it, renamed.
func replaceWithBackup(path, backup, old, body string) error {
	for _, x := range []struct {
		target, text string
		mode         os.FileMode
	}{{backup, old, 0o600}, {path, body, 0o644}} {
		tmp := filepath.Join(filepath.Dir(x.target), "."+filepath.Base(x.target)+".tinyguy-new")
		if err := os.WriteFile(tmp, []byte(x.text), 0o600); err != nil {
			return err
		}
		if err := os.Chmod(tmp, x.mode); err != nil {
			return err
		}
		if err := os.Rename(tmp, x.target); err != nil {
			return err
		}
	}
	return nil
}

// MigrateAgents is install.sh's last step, once every other step has worked: the machine's
// config's [agents] in this release's names, under the config lock, the previous file kept
// as config.toml.bak (mode 600). Safe to run again: the second time it changes nothing.
// path "" is MachineConfig.
func MigrateAgents(path string, check bool) (string, error) {
	if path == "" {
		path = MachineConfig
	}
	if !isFile(path) {
		return "", nil
	}
	if check { // read only: no lock (it is root's)
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if _, ok, err := MigrateAgentsText(string(b)); err != nil {
			return "", err
		} else if ok {
			return fmt.Sprintf("would rename [agents] gemini to agy in %s", path), nil
		}
		return "", nil
	}
	lock, err := ConfigLock(path)
	if err != nil {
		return "", err
	}
	defer lock.Unlock()
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	text := string(b)
	out, ok, err := MigrateAgentsText(text)
	if err != nil || !ok {
		return "", err
	}
	if err := replaceWithBackup(path, path+".bak", text, out); err != nil {
		return "", err
	}
	return fmt.Sprintf("renamed [agents] gemini to agy in %s (the previous file is %s.bak)", path, filepath.Base(path)), nil
}

// ------------------------------------------------------------------ [[project]] / [[workspace]]: the catalog

// LegacyListKeys are the shared list's tables in config.toml.
var LegacyListKeys = []string{"project", "workspace"}

// StripLegacyListText is text (the machine's config) without its [[project]] and
// [[workspace]] tables (their header lines and their keys, sub-tables such as
// [project.env] included). Comments, blank lines and everything else stay as they are,
// byte for byte. ok false when it has none. An Error when the result wouldn't load as the
// same file without those two keys.
func StripLegacyListText(text string) (string, bool, error) {
	before, err := LoadsTOML(text)
	if err != nil {
		return "", false, Errorf("%s", err.Error())
	}
	has := false
	for _, k := range LegacyListKeys {
		_, ok := before[k]
		has = has || ok
	}
	if !has {
		return "", false, nil
	}
	var b strings.Builder
	inside := false
	for _, l := range tomlLines(text) {
		if l.kind == "array" || strings.HasPrefix(l.kind, "header:") {
			var name string
			if l.kind == "array" {
				if m := arrayNameRE.FindStringSubmatch(l.text); m != nil {
					name = headerName(m[1])
				}
			} else {
				name = l.kind[7:]
			}
			inside = contains(LegacyListKeys, strings.SplitN(name, ".", 2)[0])
			if inside {
				continue
			}
		} else if inside && (l.kind == "key" || l.kind == "more") {
			continue
		}
		b.WriteString(l.text)
	}
	out := b.String()
	after, err := LoadsTOML(out)
	if err != nil {
		return "", false, Errorf("without [[project]] and [[workspace]] the file wouldn't load (%s); remove them by hand", err.Error())
	}
	want := map[string]any{}
	for k, v := range before {
		if !contains(LegacyListKeys, k) {
			want[k] = v
		}
	}
	if !reflect.DeepEqual(after, want) {
		return "", false, Errorf("without [[project]] and [[workspace]] the file would read differently; remove them by hand")
	}
	return out, true, nil
}

// LegacyListMissing is config.toml's [[project]] repositories without a catalog.d file,
// and its [[workspace]] names without a catalog-groups.d file (what removing them would
// lose).
func LegacyListMissing(text, catalogD, catalogGroupsD string) ([]string, error) {
	raw, err := LoadsTOML(text)
	if err != nil {
		return nil, Errorf("%s", err.Error())
	}
	var missing []string
	add := func(s string) {
		if !contains(missing, s) {
			missing = append(missing, s)
		}
	}
	projects, _ := tables(raw["project"])
	for _, x := range projects {
		p, _ := x.(map[string]any)
		repo, isStr := get(p, "repo", "").(string)
		valid := isStr && RepoRE.MatchString(repo)
		if valid && !isFile(CatalogFile(repo, catalogD)) {
			add(repo)
		} else if !valid {
			name := "?"
			if p != nil {
				name = pystr.Str(get(p, "name", "?"))
			}
			add("project " + name)
		}
	}
	workspaces, _ := tables(raw["workspace"])
	for _, x := range workspaces {
		w, _ := x.(map[string]any)
		nameV := get(w, "name", "")
		name, isStr := nameV.(string)
		if !(isStr && NameRE.MatchString(name) && isFile(CatalogGroupFile(name, catalogGroupsD))) {
			shown := "?"
			if pystr.Truthy(nameV) {
				shown = pystr.Str(nameV)
			}
			add("group " + shown)
		}
	}
	return missing, nil
}

// MigrateCatalog is install.sh's last step, once every other step has worked:
// config.toml's [[project]] and [[workspace]] tables removed (the catalog has them:
// catalog.d, catalog-groups.d), under the config lock, the previous file kept as
// config.toml.lists.bak (mode 600). Refused while one of them isn't in the catalog yet.
// Safe to run again. path "" is MachineConfig; the folders "" are the defaults.
func MigrateCatalog(path string, check bool, catalogD, catalogGroupsD string) (string, error) {
	if path == "" {
		path = MachineConfig
	}
	if !isFile(path) {
		return "", nil
	}
	if check { // read only: no lock (it is root's)
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		text := string(b)
		if _, ok, err := StripLegacyListText(text); err != nil || !ok {
			return "", err
		}
		missing, err := LegacyListMissing(text, catalogD, catalogGroupsD)
		if err != nil {
			return "", err
		}
		if len(missing) == 0 {
			return fmt.Sprintf("would remove [[project]] and [[workspace]] from %s (the catalog has them)", path), nil
		}
		return fmt.Sprintf("[[project]] / [[workspace]] in %s stay: not in the catalog yet: %s", path, strings.Join(missing, ", ")), nil
	}
	lock, err := ConfigLock(path)
	if err != nil {
		return "", err
	}
	defer lock.Unlock()
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	text := string(b)
	out, ok, err := StripLegacyListText(text)
	if err != nil || !ok {
		return "", err
	}
	missing, err := LegacyListMissing(text, catalogD, catalogGroupsD)
	if err != nil {
		return "", err
	}
	if len(missing) > 0 {
		return "", Errorf("[[project]] / [[workspace]] stay in %s: not in the catalog yet: %s "+
			"(tinyguy lists import-legacy copies them)", path, strings.Join(missing, ", "))
	}
	if err := replaceWithBackup(path, path+".lists.bak", text, out); err != nil {
		return "", err
	}
	return fmt.Sprintf("removed [[project]] and [[workspace]] from %s: they are in the catalog (Settings → Catalog); "+
		"the previous file is %s.lists.bak", path, filepath.Base(path)), nil
}
