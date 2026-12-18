package serve

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/errorlog"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

var pyre = errorlog.PyRE

// readText is _read: a file's text (bad UTF-8 replaced), at most limit characters; ""
// when it can't be read.
func readText(p string, limit int) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return pystr.Head(decodeReplace(b), limit)
}

func read(p string) string { return readText(p, 200_000) }

// decodeReplace is bytes.decode(errors="replace").
func decodeReplace(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return strings.ToValidUTF8(string(b), "�")
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func isSymlink(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode()&os.ModeSymlink != 0
}

// relOK is _rel_ok: a relative path with no .. part.
func relOK(path string) bool {
	if path == "" || strings.HasPrefix(path, "/") {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

// posixJoin is (Path(a) / b).as_posix() for relative paths: "." parts dropped.
func posixJoin(parts ...string) string {
	return filepath.ToSlash(filepath.Join(parts...))
}

// pathOnSite is re.fullmatch(r"/[^\s]{0,200}", s): a path on the site.
func pathOnSite(s string) bool {
	return strings.HasPrefix(s, "/") && utf8.RuneCountInString(s) <= 201 && !pystr.HasSpace(s)
}

func strList(v any) ([]string, bool) {
	l, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(l))
	for _, x := range l {
		s, ok := x.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

var dopplerRefRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// parse is a [serve] table -> Recipe, or an error saying what's wrong (strict: unknown
// keys and wrong types are errors, so a typo never silently changes behavior). What isn't
// written is worked out: kind from the keys (command -> a dev server, up/down -> the
// repository's scripts, else Docker Compose), the compose file from the folder, needs
// from the kind, and when prepare runs. copy "" is Python's None (no copy to look in).
func parse(raw *tbl, copy string) (Recipe, error) {
	if unknown := unknownKeys(raw, ServeKeys); len(unknown) > 0 {
		return Recipe{}, bad("unknown key(s): %s", strings.Join(unknown, ", "))
	}
	var implied []string
	kindV, ok := raw.get("kind")
	kind, _ := kindV.(string)
	if !ok {
		switch {
		case raw.has("command") || raw.has("static"):
			kind = "command"
		case raw.has("up") || raw.has("down"):
			kind = "scripts"
		default:
			kind = "compose"
		}
		implied = append(implied, "kind")
	} else if _, isStr := kindV.(string); !isStr {
		kind = "\x00" // not one of Kinds
	}
	if !has(Kinds, kind) {
		return Recipe{}, bad("kind must be one of %s", strings.Join(Kinds, ", "))
	}
	r := newRecipe(kind, RecipeFile)
	strs := map[string]*string{"dir": &r.Dir, "up": &r.Up, "down": &r.Down, "prepare": &r.Prepare,
		"prepare_when": &r.PrepareWhen, "command": &r.Command, "migrate": &r.Migrate, "seed": &r.Seed,
		"reset": &r.Reset, "project_name": &r.ProjectName, "site_service": &r.SiteService, "health": &r.Health,
		"static": &r.Static}
	for _, k := range []string{"dir", "up", "down", "prepare", "prepare_when", "command", "migrate", "seed", "reset",
		"project_name", "site_service", "health", "static"} {
		v, ok := raw.get(k)
		if !ok {
			continue
		}
		s, isStr := v.(string)
		if !isStr {
			return Recipe{}, bad("%s must be a string", k)
		}
		if strings.Contains(s, "\n") {
			return Recipe{}, bad("%s must be one line", k)
		}
		*strs[k] = s
	}
	lists := map[string]*[]string{"compose_files": &r.ComposeFiles, "needs": &r.Needs, "doppler": &r.Doppler, "notes": &r.Notes}
	for _, k := range []string{"compose_files", "needs", "doppler", "notes"} {
		v, ok := raw.get(k)
		if !ok {
			continue
		}
		l, isList := strList(v)
		if !isList {
			return Recipe{}, bad("%s must be a list of strings", k)
		}
		*lists[k] = l
	}
	if v, ok := raw.get("proxy_host"); ok {
		b, isBool := v.(bool)
		if !isBool {
			return Recipe{}, bad("proxy_host must be true or false")
		}
		r.ProxyHost = b
	}
	r.Implied = implied
	if !relOK(r.Dir) {
		return Recipe{}, bad("dir must be a folder inside the repository")
	}
	if r.Health != "" && !pathOnSite(r.Health) {
		return Recipe{}, bad("health must be a path on the site, starting with /")
	}
	if r.Static != "" { // plain files: Python's file server on the copy's port
		if r.Command != "" || r.Kind != "command" {
			return Recipe{}, bad("static can't be combined with command, up or down")
		}
		if !relOK(r.Static) {
			return Recipe{}, bad("static must be a folder inside the repository")
		}
		r.Command = `python3 -m http.server "$PORT" --bind 127.0.0.1 --directory ` + pyjson.Quote(r.Static, true)
		r.Implied = append(r.Implied, "command")
	}
	if r.Kind == "command" && r.Command == "" {
		return Recipe{}, bad("a dev server needs command")
	}
	if r.Kind == "compose" || r.Kind == "scripts" {
		if len(r.ComposeFiles) == 0 && copy != "" { // the compose file in its folder
			if d := filepath.Join(copy, r.Dir); isDir(d) {
				if found := composeIn(d); found != "" {
					r.ComposeFiles = []string{posixJoin(r.Dir, found)}
					r.Implied = append(r.Implied, "compose_files")
				}
			}
		}
		allOK := len(r.ComposeFiles) > 0
		for _, f := range r.ComposeFiles {
			allOK = allOK && relOK(f)
		}
		if !allOK {
			return Recipe{}, bad("no compose file found in its folder: set compose_files (paths inside the repository)")
		}
		if r.Kind == "scripts" && r.Up == "" {
			return Recipe{}, bad("scripts need up")
		}
		if r.Up == "" {
			r.Up = "docker compose up -d"
		}
		if r.Down == "" {
			r.Down = "docker compose down"
		}
		if !has(r.Needs, "docker") {
			r.Needs = append([]string{"docker"}, r.Needs...)
		}
	}
	if r.Kind == "command" && copy != "" && isFile(filepath.Join(copy, r.Dir, "package.json")) && !has(r.Needs, "node") {
		r.Needs = append(r.Needs, "node")
	}
	if r.PrepareWhen != "" && !has(PrepareWhen, r.PrepareWhen) &&
		!(strings.HasPrefix(r.PrepareWhen, "missing:") && relOK(r.PrepareWhen[8:])) {
		return Recipe{}, bad("prepare_when must be always, images, never or missing:<path>")
	}
	if r.Prepare != "" && r.PrepareWhen == "" {
		// Docker: every start (the build cache makes an unchanged rebuild quick, and code
		// changes get in); a Node dev server: when node_modules is missing; else always.
		if r.Kind == "command" && has(r.Needs, "node") {
			r.PrepareWhen = "missing:" + posixJoin(r.Dir, "node_modules")
		} else {
			r.PrepareWhen = "always"
		}
		r.Implied = append(r.Implied, "prepare_when")
	}
	var badNeeds []string
	for _, n := range r.Needs {
		if !has(Needs, n) {
			badNeeds = append(badNeeds, n)
		}
	}
	if len(badNeeds) > 0 {
		return Recipe{}, bad("needs: unknown %s (known: %s)", strings.Join(badNeeds, ", "), strings.Join(Needs, ", "))
	}
	for _, ref := range r.Doppler {
		if !dopplerRefRE.MatchString(ref) {
			return Recipe{}, bad("doppler: %s isn't project/config", pystr.Repr(ref))
		}
	}
	if len(r.Doppler) > 0 && !has(r.Needs, "doppler") {
		r.Needs = append(r.Needs, "doppler")
	}
	return r, nil
}

// ComposeNames are the compose files' names a folder is looked in for, in order.
var ComposeNames = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}

// Rules are the built-in rules, the same list as the spec.
var Rules = []string{
	"1. .tinyguy.toml: as written",
	"2. a compose file and an up / up.sh script in the same folder (top level or docker/): those scripts" +
		" (and install / install.sh there before up, migrate / migrate.sh after; a Composer project gets" +
		" composer install when vendor/ is missing)",
	"3. a compose file (top level or docker/): docker compose up -d / down (and install / migrate there)",
	"4. a package.json with a \"dev\" script (top level or src/): install from its lockfile, then dev on $PORT",
	"5. otherwise: code only (no site)",
}

// composeIn is the name of the first compose file in folder d, or "".
func composeIn(d string) string {
	for _, n := range ComposeNames {
		if isFile(filepath.Join(d, n)) {
			return n
		}
	}
	return ""
}

func script(d string, names ...string) string {
	for _, n := range names {
		if isFile(filepath.Join(d, n)) {
			return n
		}
	}
	return ""
}

var (
	continuedRE  = pyre(`\\\n\s*`)
	dopplerRefIn = pyre(`(?:--project|-p)[ =]+([A-Za-z0-9_.-]+)\s+(?:--?[A-Za-z-]+(?:[ =][^\s-]\S*)?\s+)*?` +
		`(?:--config|-c)[ =]+([A-Za-z0-9_.-]+)`)
)

// DopplerRefs are the project/config pairs on `doppler ...` command lines
// (backslash-continued lines joined).
func DopplerRefs(text string) []string {
	refs := []string{}
	for _, line := range pystr.SplitLines(continuedRE.ReplaceAllString(text, " "), false) {
		if !errorlog.HasWord(line, "doppler") { // Python's \bdoppler\b; Go's \b is ASCII only
			continue
		}
		for _, m := range dopplerRefIn.FindAllStringSubmatch(line, -1) {
			ref := m[1] + "/" + m[2]
			if !has(refs, ref) {
				refs = append(refs, ref)
			}
		}
	}
	return refs
}

// Global `docker compose` options that take a value (the rest are switches): they're
// skipped when looking for --project-name / -p, which only count before the subcommand
// (`docker compose run -p 8080:80` publishes a port).
var composeValueFlags = map[string]bool{"-f": true, "--file": true, "--env-file": true, "--profile": true,
	"--project-directory": true, "--ansi": true, "--progress": true, "--parallel": true, "-p": true, "--project-name": true}

var (
	projectLiteral = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	// The Python pattern ends in \1 (the closing quote, the same as the opening one); Go has
	// no backreferences, so the closing quote is checked in code (scriptProject).
	composeProjectEnv = pyre(`(?:^|[\s;&|(])(?:export\s+)?COMPOSE_PROJECT_NAME=(["']?)([^\s"';&|)]*)`)
)

func lastPart(s string) string {
	if i := strings.LastIndex(s, "/"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// ScriptProject is the compose project name a script sets with a literal: `docker compose
// --project-name X` (or -p X, --project-name=X, -pX), `docker-compose -p X`, or
// COMPOSE_PROJECT_NAME=X. A value that uses a variable (${COMPOSE_PROJECT_NAME:-x}) isn't a
// fixed name. "" when none.
func ScriptProject(text string) string {
	for _, line := range pystr.SplitLines(continuedRE.ReplaceAllString(text, " "), false) {
		if m := composeProjectEnv.FindStringSubmatchIndex(line); m != nil {
			quote, name := line[m[2]:m[3]], line[m[4]:m[5]]
			if quote != "" && !strings.HasPrefix(line[m[5]:], quote) {
				// no closing quote: Python's match takes the quote as part of an empty value
				name = ""
			}
			if projectLiteral.MatchString(name) {
				return name
			}
		}
		if !strings.Contains(line, "compose") {
			continue
		}
		t, err := shlexSplit(line, true)
		if err != nil {
			t = pystr.Split(line)
		}
		for i, tok := range t {
			var j int
			switch {
			case tok == "compose" && i > 0 && lastPart(t[i-1]) == "docker":
				j = i + 1
			case lastPart(tok) == "docker-compose":
				j = i + 1
			default:
				continue
			}
			for j < len(t) && strings.HasPrefix(t[j], "-") {
				f, name := t[j], ""
				switch {
				case f == "-p" || f == "--project-name":
					if j+1 < len(t) {
						name = t[j+1]
					}
				case strings.HasPrefix(f, "--project-name="):
					name = strings.SplitN(f, "=", 2)[1]
				case strings.HasPrefix(f, "-p") && !strings.HasPrefix(f, "--"):
					name = strings.TrimPrefix(f[2:], "=")
				}
				if name != "" {
					if projectLiteral.MatchString(name) {
						return name
					}
					return ""
				}
				if composeValueFlags[f] {
					j += 2
				} else {
					j++
				}
			}
		}
	}
	return ""
}

// FixedProject is (name, where it's set) when every copy of the repository gets the same
// compose project name: a literal name in its up or down command (or the script that
// command runs), else the name rule 2 read from its up script. A .tinyguy.toml's
// project_name isn't used. ("", "") when each copy can have its own.
func FixedProject(copy string, r Recipe) (string, string) {
	base := filepath.Join(copy, r.Dir)
	for _, kc := range [][2]string{{"up", r.Up}, {"down", r.Down}} {
		key, cmd := kc[0], kc[1]
		if name := ScriptProject(cmd); name != "" {
			return name, "the " + key + " command, " + cmd
		}
		words, err := shlexSplit(cmd, false)
		if err != nil {
			words = pystr.Split(cmd)
		}
		for _, w := range words {
			if !relOK(w) || strings.HasPrefix(w, "-") {
				continue
			}
			f := filepath.Join(base, w)
			if st, err := os.Stat(f); err == nil && st.Mode().IsRegular() && !isSymlink(f) && st.Size() < 200_000 {
				if name := ScriptProject(read(f)); name != "" {
					return name, strings.TrimPrefix(posixJoin(r.Dir, w), "./")
				}
			}
		}
	}
	if r.ProjectName != "" && r.Source != RecipeFile {
		return r.ProjectName, r.Source
	}
	return "", ""
}

// folderScripts is the text of the scripts in a folder and one level below (what its up
// script may call). Symbolic links are skipped (a link to / isn't walked), and at most
// limit entries are looked at.
func folderScripts(d string, limit int) string {
	var parts []string
	seen := 0
	var scan func(folder string, depth int) bool
	scan = func(folder string, depth int) bool {
		entries, err := os.ReadDir(folder)
		if err != nil {
			return true
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			seen++
			if seen > limit {
				return false
			}
			p := filepath.Join(folder, e.Name())
			if e.Type()&os.ModeSymlink != 0 {
				continue
			}
			if e.IsDir() {
				if depth < 2 && !scan(p, depth+1) {
					return false
				}
				continue
			}
			if !e.Type().IsRegular() {
				continue
			}
			info, err := e.Info()
			if err != nil || info.Size() >= 100_000 {
				continue
			}
			if syscall.Access(p, 0x1) == nil || strings.HasSuffix(e.Name(), ".sh") {
				parts = append(parts, read(p))
			}
		}
		return true
	}
	scan(d, 1)
	return strings.Join(parts, "\n")
}

// composerPrepare: a Composer project (composer.json at the top level or in src/):
// `composer install` when its vendor/ is missing, through a `composer` script beside up if
// there is one, else Composer's official image (no PHP on the box).
func composerPrepare(copy, d string) (prepare, when string) {
	for _, folder := range []string{".", "src"} {
		if isFile(filepath.Join(copy, folder, "composer.json")) {
			vendor := "vendor"
			if folder != "." {
				vendor = "src/vendor"
			}
			cmd := "./composer install --no-interaction"
			if !isFile(filepath.Join(d, "composer")) {
				rel, err := filepath.Rel(d, filepath.Join(copy, folder))
				if err != nil {
					rel = filepath.Join(copy, folder)
				}
				cmd = fmt.Sprintf(`docker run --rm -v "$PWD/%s":/app -w /app composer:2 install --no-interaction`, rel)
			}
			return cmd, "missing:" + vendor
		}
	}
	return "", ""
}

// Detect is how this copy is served: its .tinyguy.toml, else the first rule that matches
// (Rules).
func Detect(copy string) Recipe {
	f := filepath.Join(copy, RecipeFile)
	if !isFile(f) {
		return byRules(copy)
	}
	var ignored []string
	refused := func(e error) Recipe {
		r := newRecipe("none", RecipeFile+": "+e.Error())
		r.Ignored, r.Error = ignored, e.Error()
		return r
	}
	doc, ign, err := loadFile(read(f))
	if err != nil {
		return refused(err)
	}
	ignored = ign
	v := func(k string) any { x, _ := doc.get(k); return x }
	links, err := parseLinks(v("links"))
	if err != nil {
		return refused(err)
	}
	env, err := parseEnv(v("env"))
	if err != nil {
		return refused(err)
	}
	checks, err := parseChecks(v("checks"))
	if err != nil {
		return refused(err)
	}
	secrets, err := parseSecrets(v("secrets"), env, v("options"))
	if err != nil {
		return refused(err)
	}
	seedFiles, err := parseSeedFiles(v("seed_files"))
	if err != nil {
		return refused(err)
	}
	errs, err := parseErrors(v("errors"))
	if err != nil {
		return refused(err)
	}
	if err := checkPRReview(v("pr_review")); err != nil {
		return refused(err)
	}
	serve, hasServe := v("serve").(*tbl)
	extras := []string{"health", "notes", "seed", "reset"}
	onlyExtras := true
	if hasServe {
		for _, k := range serve.keys {
			if !has(extras, k) {
				onlyExtras = false
			}
		}
	}
	var r Recipe
	if hasServe && !onlyExtras {
		if r, err = parse(serve, copy); err != nil {
			return refused(err)
		}
	} else { // no [serve], or one that only adds health, notes, seed, reset: the rules decide how it runs
		r = byRules(copy)
		if hasServe && len(serve.keys) > 0 {
			t := newTbl()
			t.set("kind", "command")
			t.set("command", "x")
			for _, k := range serve.keys {
				t.set(k, serve.m[k])
			}
			extra, err := parse(t, "")
			if err != nil {
				return refused(err)
			}
			if r.Kind != "none" {
				r.Health, r.Notes, r.Seed, r.Reset = extra.Health, extra.Notes, extra.Seed, extra.Reset
			}
		}
	}
	r.Links, r.Env, r.Checks, r.Secrets, r.SeedFiles, r.Errors, r.Ignored = links, env, checks, secrets, seedFiles, errs, ignored
	return r
}

// parseLinks is [links]: "path" = "description", in order. Paths are on the copy's own site.
func parseLinks(raw any) ([][]string, error) {
	if raw == nil {
		return [][]string{}, nil
	}
	t, ok := raw.(*tbl)
	if !ok {
		return nil, bad(`[links] must be a table of "/path" = "description"`)
	}
	out := [][]string{}
	for _, path := range t.keys {
		if !pathOnSite(path) {
			return nil, bad("links: %s must be a path on the site, starting with /", pystr.Repr(path))
		}
		desc, isStr := t.m[path].(string)
		if !isStr || pystr.Strip(desc) == "" || strings.Contains(desc, "\n") {
			return nil, bad("links: %s needs a one-line description", pystr.Repr(path))
		}
		out = append(out, []string{path, pystr.Head(pystr.Strip(desc), 120)})
	}
	return out, nil
}

// tomlStr is str(v) of a TOML string, integer or float; ok false for other values.
func tomlStr(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case int64:
		return pystr.Str(x), true
	case float64:
		return pystr.Str(x), true
	}
	return "", false
}

// parseEnv is [env]: NAME = "value", fixed settings every command (and the copy's Claude)
// gets. A value may use ${NAME} for Tiny Guy's own (SITE_URL, PORT_1, COPY_<COPY>_URL, ...).
func parseEnv(raw any) (*OMap[string], error) {
	out := NewOMap[string]()
	if raw == nil {
		return out, nil
	}
	t, ok := raw.(*tbl)
	if !ok {
		return nil, bad(`[env] must be a table of NAME = "value"`)
	}
	for _, k := range t.keys {
		if !EnvNameOK(k) {
			return nil, bad("env: %s isn't allowed (UPPER_CASE, and not one Tiny Guy sets itself)", k)
		}
		v := t.m[k]
		if b, isBool := v.(bool); isBool {
			if b {
				v = "true"
			} else {
				v = "false"
			}
		}
		s, ok := tomlStr(v)
		if !ok || strings.Contains(s, "\n") {
			return nil, bad("env: %s must be a one-line value", k)
		}
		out.Set(k, s)
	}
	return out, nil
}

// [checks.NAME]: commands that say whether a copy's code works (docs/REPO-CONFIG.md).
var (
	// CheckNameRE is CHECK_NAME_RE (fullmatch).
	CheckNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	CheckKeys   = []string{"run", "needs", "report", "required", "timeout"}
	CheckNeeds  = []string{"site", "none"}
)

// badValueChar is _BAD_VALUE_CHARS: control characters and the Unicode line and paragraph
// separators (str.splitlines() splits on those, which would add a name).
func badValueChar(r rune) bool {
	return r <= 0x1f || r == 0x7f || r == 0x85 || r == 0x2028 || r == 0x2029
}

func hasBadChar(s string) bool { return strings.IndexFunc(s, badValueChar) >= 0 }

// parseChecks is [checks]: a Check for each, in the file's order, or an error. x- names
// are already gone (loadFile).
func parseChecks(raw any) ([]Check, error) {
	out := []Check{}
	t, _ := raw.(*tbl)
	if t == nil {
		return out, nil
	}
	for _, name := range t.keys {
		if !CheckNameRE.MatchString(name) {
			return nil, bad("checks: %s isn't a valid check name (lowercase letters, digits, - and _, starting with a letter)",
				pyjson.Quote(name, false))
		}
		at := "checks." + name
		c, ok := t.m[name].(*tbl)
		if !ok {
			return nil, bad("%s must be a table ([%s])", at, at)
		}
		if unknown := unknownKeys(c, CheckKeys); len(unknown) > 0 {
			return nil, bad("%s: unknown key(s): %s", at, strings.Join(unknown, ", "))
		}
		runV, ok := c.get("run")
		if !ok {
			return nil, bad("%s: run is required", at)
		}
		run, isStr := runV.(string)
		if !isStr {
			return nil, bad("%s: run must be a string", at)
		}
		if hasBadChar(strings.ReplaceAll(run, "\t", " ")) {
			return nil, bad("%s: run must be one line", at)
		}
		if pystr.Strip(run) == "" {
			return nil, bad("%s: run is required", at)
		}
		needs := "none"
		if v, ok := c.get("needs"); ok {
			s, isStr := v.(string)
			if !isStr || !has(CheckNeeds, s) {
				return nil, bad("%s: needs must be site or none", at)
			}
			needs = s
		}
		report := ""
		if v, ok := c.get("report"); ok {
			s, isStr := v.(string)
			if !(isStr && relOK(s) && !hasBadChar(s)) {
				return nil, bad("%s: report must be a path inside the repository", at)
			}
			report = s
		}
		required := false
		if v, ok := c.get("required"); ok {
			b, isBool := v.(bool)
			if !isBool {
				return nil, bad("%s: required must be true or false", at)
			}
			required = b
		}
		timeout := 0
		if v, ok := c.get("timeout"); ok {
			n, isInt := v.(int64)
			if !isInt || n < 1 {
				return nil, bad("%s: timeout must be a whole number of seconds, 1 or higher", at)
			}
			timeout = int(n)
		}
		out = append(out, Check{Name: name, Run: run, Needs: needs, Report: report, Required: required, Timeout: timeout})
	}
	return out, nil
}

// parseSecrets is [secrets]: NAME = "description", the values a copy needs and the
// repository doesn't hold. Names follow the options' rules, and aren't also in [env] or
// [options].
func parseSecrets(raw any, env *OMap[string], options any) (*OMap[string], error) {
	out := NewOMap[string]()
	if raw == nil {
		return out, nil
	}
	t, ok := raw.(*tbl)
	if !ok {
		return nil, bad(`[secrets] must be a table of NAME = "description"`)
	}
	opts, _ := options.(*tbl)
	for _, k := range t.keys {
		if !OptionAllowed(k) || !EnvNameOK(k) {
			return nil, bad("secrets: %s isn't allowed (UPPER_CASE, and not one the host sets itself)", k)
		}
		v, isStr := t.m[k].(string)
		if !isStr || pystr.Strip(v) == "" || hasBadChar(v) {
			return nil, bad("secrets: %s must have a one-line description", k)
		}
		if env.Has(k) {
			return nil, bad("secrets: %s is also in [env]", k)
		}
		if opts.has(k) {
			return nil, bad("secrets: %s is also in [options]", k)
		}
		out.Set(k, pystr.Head(pystr.Strip(v), 300))
	}
	return out, nil
}

var seedNameRE = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,254}$`) // spec/schema.json: seed_files

// SeedNameOK is seed_name_ok: a seed file's name: letters, digits, . - and _, not starting
// with . (no folders), no "..".
func SeedNameOK(name string) bool {
	return seedNameRE.MatchString(name) && !strings.Contains(name, "..")
}

// parseSeedFiles is [seed_files]: "file name" = "description", in order. Files the host
// supplies in $SEED_DIR, for data that isn't committed (a large or private database dump).
func parseSeedFiles(raw any) ([][]string, error) {
	out := [][]string{}
	t, _ := raw.(*tbl)
	if t == nil {
		return out, nil
	}
	for _, name := range t.keys {
		if !SeedNameOK(name) {
			return nil, bad("seed_files: %s isn't a valid file name", dumps(name))
		}
		desc, isStr := t.m[name].(string)
		if !isStr || pystr.Strip(desc) == "" || strings.Contains(desc, "\n") {
			return nil, bad("seed_files: %s must have a one-line description", dumps(name))
		}
		out = append(out, []string{name, pystr.Head(pystr.Strip(desc), 200)})
	}
	return out, nil
}

// ServiceNameRE is SERVICE_NAME (fullmatch): a compose service's name.
var ServiceNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// parseErrors is [errors]: where a copy's errors appear. `files` (paths inside the
// repository) and `services` (compose services whose output is read), each entry a name or
// a table with its own format ({path = "...", format = "json-lines"}, {service = "nginx",
// format = "nginx"}); `format` is the others' (default plain).
func parseErrors(raw any) ([]ErrorSource, error) {
	t, _ := raw.(*tbl)
	if t == nil {
		return []ErrorSource{}, nil
	}
	if unknown := unknownKeys(t, ErrorsKeys); len(unknown) > 0 {
		return nil, bad("errors: unknown key(s): %s", strings.Join(unknown, ", "))
	}
	known := strings.Join(errorlog.Formats, ", ")
	def := "plain"
	if v, ok := t.get("format"); ok {
		s, isStr := v.(string)
		if !isStr || !errorlog.FormatOK(s) {
			return nil, bad("errors: format must be one of %s", known)
		}
		def = s
	}
	out := []ErrorSource{}
	for _, x := range [][3]string{{"files", "file", "path"}, {"services", "service", "service"}} {
		key, kind, nameKey := x[0], x[1], x[2]
		var items []any
		if v, ok := t.get(key); ok {
			l, isList := v.([]any)
			if !isList {
				return nil, bad("errors: %s must be a list", key)
			}
			items = l
		}
		for _, item := range items {
			nameV, fmtV := item, any(def)
			if it, isT := item.(*tbl); isT {
				if b := unknownKeys(it, []string{nameKey, "format"}); len(b) > 0 {
					return nil, bad("errors: %s: unknown key(s) %s (an entry has %s and format)", key, strings.Join(b, ", "), nameKey)
				}
				nameV, _ = it.get(nameKey)
				if f, ok := it.get("format"); ok {
					fmtV = f
				}
			}
			name, isStr := nameV.(string)
			if !isStr || name == "" {
				return nil, bad(`errors: each of %s is a %s name, or { %s = "…", format = "…" }`, key, kind, nameKey)
			}
			f, fIsStr := fmtV.(string)
			if !fIsStr || !errorlog.FormatOK(f) {
				return nil, bad("errors: %s: format must be one of %s", name, known)
			}
			if kind == "file" && (!relOK(name) || strings.Contains(name, "\n")) {
				return nil, bad("errors: %s must be a path inside the repository", pystr.Repr(name))
			}
			if kind == "service" && !ServiceNameRE.MatchString(name) {
				return nil, bad("errors: %s isn't a compose service name", pystr.Repr(name))
			}
			if kind == "file" {
				out = append(out, ErrorSource{File: name, Format: f})
			} else {
				out = append(out, ErrorSource{Service: name, Format: f})
			}
		}
	}
	if len(out) == 0 {
		return nil, bad("errors: needs files or services")
	}
	return out, nil
}

// PRFixOn are the review results [pr_review] fix_on may name.
var PRFixOn = []string{"nonblocking", "blocking"}

// The most a [pr_review] command's name and its whole line may be.
const prNameMax, prLineMax = 64, 500

var (
	prNameRE        = regexp.MustCompile(`^[A-Za-z0-9_-]+(:[A-Za-z0-9_-]+)*$`) // spec/schema.json: prCommand
	prPlaceholderRE = regexp.MustCompile(`\{([^{}]*)\}`)
)

// checkPRReview is [pr_review]: the repository's agent command that reviews a pull request
// (command), the one that fixes what a review found (fix), and the review results after
// which a host that fixes unattended runs it (fix_on). Tiny Guy doesn't review pull
// requests: it checks the table as the spec says and uses nothing in it.
func checkPRReview(v any) error {
	t, ok := v.(*tbl)
	if !ok {
		return nil
	}
	if unknown := unknownKeys(t, PRReviewKeys); len(unknown) > 0 {
		return bad("pr_review: unknown key(s): %s", strings.Join(unknown, ", "))
	}
	command := func(key string) error {
		x, _ := t.get(key)
		line, isStr := x.(string)
		if !isStr || line == "" {
			return bad("pr_review: %s must be a command (text)", key)
		}
		if len(line) > prLineMax {
			return bad("pr_review: %s is longer than %d characters", key, prLineMax)
		}
		for _, r := range line {
			if r < 0x20 || r == 0x7f {
				return bad("pr_review: %s must be one line, without control characters", key)
			}
		}
		name, _, _ := strings.Cut(line, " ")
		if len(name) > prNameMax || !prNameRE.MatchString(name) {
			return bad("pr_review: %s must start with a command's name (letters, digits, - and _, with : between parts, up to %d characters): %s",
				key, prNameMax, dumps(name))
		}
		for _, m := range prPlaceholderRE.FindAllStringSubmatch(line, -1) {
			if m[1] != "pr" {
				return bad("pr_review: %s: unknown placeholder %s ({pr} is the only one)", key, m[0])
			}
		}
		return nil
	}
	if _, there := t.get("command"); !there {
		return bad("pr_review: needs command")
	}
	if err := command("command"); err != nil {
		return err
	}
	_, hasFix := t.get("fix")
	if hasFix {
		if err := command("fix"); err != nil {
			return err
		}
	}
	if x, there := t.get("fix_on"); there {
		list, isList := x.([]any)
		if !isList {
			return bad("pr_review: fix_on must be a list of %s", strings.Join(PRFixOn, ", "))
		}
		seen := map[string]bool{}
		for _, e := range list {
			name, isStr := e.(string)
			if !isStr || !has(PRFixOn, name) {
				return bad("pr_review: fix_on: each is one of %s", strings.Join(PRFixOn, ", "))
			}
			if seen[name] {
				return bad("pr_review: fix_on names %s twice", name)
			}
			seen[name] = true
		}
		if !hasFix {
			return bad("pr_review: fix_on needs fix")
		}
	}
	return nil
}

// byRules is the built-in rules (docs/REPO-CONFIG.md), when the file doesn't say how it's
// served.
func byRules(copy string) Recipe {
	for _, folder := range []string{".", "docker"} { // rules 2 and 3
		d := filepath.Join(copy, folder)
		comp := ""
		if isDir(d) {
			comp = composeIn(d)
		}
		if comp == "" {
			continue
		}
		rel := posixJoin(folder, comp)
		up := script(d, "up", "up.sh")
		mig := script(d, "migrate", "migrate.sh")
		inst := script(d, "install", "install.sh")
		var prepare, when string
		if inst != "" {
			prepare, when = "./"+inst, "always"
		} else {
			prepare, when = composerPrepare(copy, d)
		}
		migrate := ""
		if mig != "" {
			migrate = "./" + mig
		}
		if up != "" {
			down := script(d, "down", "down.sh")
			var text string
			if folder != "." {
				text = folderScripts(d, 200)
			} else {
				var parts []string
				for _, n := range []string{up, down} {
					if n != "" {
						parts = append(parts, read(filepath.Join(d, n)))
					}
				}
				text = strings.Join(parts, "\n")
			}
			refs := DopplerRefs(text)
			r := newRecipe("scripts", strings.ReplaceAll(fmt.Sprintf("rule 2: %s/%s and %s", folder, up, rel), "./", ""))
			r.Dir, r.Up, r.Down, r.ComposeFiles = folder, "./"+up, "docker compose down", []string{rel}
			if down != "" {
				r.Down = "./" + down
			}
			r.ProjectName = ScriptProject(read(filepath.Join(d, up)))
			r.Needs = []string{"docker"}
			if len(refs) > 0 {
				r.Needs = append(r.Needs, "doppler")
			}
			r.Doppler, r.Migrate, r.Prepare, r.PrepareWhen = refs, migrate, prepare, when
			return r
		}
		r := newRecipe("compose", "rule 3: "+rel)
		r.Dir, r.Up, r.Down, r.ComposeFiles, r.Needs = folder, "docker compose up -d", "docker compose down", []string{rel}, []string{"docker"}
		r.Migrate, r.Prepare, r.PrepareWhen = migrate, prepare, when
		return r
	}

	for _, folder := range []string{".", "src"} { // rule 4
		d := filepath.Join(copy, folder)
		var pkg map[string]any
		if err := json.Unmarshal([]byte(read(filepath.Join(d, "package.json"))), &pkg); err != nil || pkg == nil {
			continue
		}
		scripts, _ := pkg["scripts"].(map[string]any)
		if !truthy(scripts["dev"]) {
			continue
		}
		pm := "npm"
		if isFile(filepath.Join(d, "pnpm-lock.yaml")) {
			pm = "pnpm"
		} else if isFile(filepath.Join(d, "yarn.lock")) {
			pm = "yarn"
		}
		install := map[string]string{"pnpm": "pnpm install --frozen-lockfile", "yarn": "yarn install --frozen-lockfile",
			"npm": "npm install"}[pm]
		if pm == "npm" && isFile(filepath.Join(d, "package-lock.json")) {
			install = "npm ci"
		}
		deps, _ := pkg["dependencies"].(map[string]any)
		devDeps, _ := pkg["devDependencies"].(map[string]any)
		_, next1 := deps["next"]
		_, next2 := devDeps["next"]
		flags := "--port $PORT --host 127.0.0.1"
		if next1 || next2 {
			flags = "-p $PORT -H 127.0.0.1"
		}
		rel := "package.json"
		if folder == "src" {
			rel = "src/package.json"
		}
		dashdash := ""
		if pm == "npm" {
			dashdash = " --"
		}
		r := newRecipe("command", "rule 4: "+rel)
		r.Dir, r.Prepare = folder, install
		r.PrepareWhen = strings.ReplaceAll("missing:"+folder+"/node_modules", "./", "")
		r.Command = pm + " run dev" + dashdash + " " + flags
		r.ProxyHost, r.Needs = true, []string{"node"}
		return r
	}

	return newRecipe("none", "rule 5: no .tinyguy.toml, compose file or dev script, so it isn't served")
}

// truthy is Python's bool() of a decoded JSON value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case map[string]any:
		return len(x) > 0
	case []any:
		return len(x) > 0
	case float64:
		return x != 0
	default:
		return pystr.Truthy(x)
	}
}

// FromFile is from_file: Detect, or nil for a copy with no file and nothing the rules
// recognize... as the Python: nil only when the source starts with "no ".
func FromFile(copy string) *Recipe {
	r := Detect(copy)
	if r.Kind == "none" && strings.HasPrefix(r.Source, "no ") {
		return nil
	}
	return &r
}
