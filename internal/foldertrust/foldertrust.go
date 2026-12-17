package foldertrust

// The coding agents' folder trust, recorded for the copies whose repository an admin chose.
//
// Claude Code, Codex CLI and Grok Build each ask, the first time they start in a folder,
// whether its files are trusted ("Is this a project you created or one you trust?").
// Until the person answers yes, the agent holds back what the folder itself configures:
// its settings, hooks, MCP servers and instructions. The question has to be answered in a
// terminal, which is hard on a phone (Remote Control). Tiny Guy records the answer as yes,
// in the person's own files and as the person, for these copies on their list:
//
//   - a copy from the catalog (origin "catalog");
//   - a copy an admin gave them (origin "given:<login>");
//   - a copy from earlier releases' shared list, which admins kept (origin "migrated");
//   - a New copy of a repository already on the list (origin "list"), while that repository
//     is a catalog entry that isn't removed.
//
// A copy the person added from their own GitHub (origin "github") keeps the question. A
// group's folder (~/projects/<group>, where the group's agent runs) is trusted when every
// copy in the group is. A copy inside a group's folder gets its own record: Claude Code and
// Grok Build don't let a folder's record cover a separate git repository inside it.
//
// Records are only added, never removed: one the person made stays, and so does one Tiny
// Guy wrote when a copy or group no longer qualifies (its catalog entry removed, a copy from
// GitHub added to the group).
//
// Where each agent keeps the answer (<folder>: the folder's real path, links followed, as
// each agent records it; only folders inside ~/projects, never ~/projects or above it):
//
//	claude  ~/.claude.json: projects["<folder>"].hasTrustDialogAccepted = true. Edited under
//	        ~/.claude.json.lock (a folder: the lock Claude Code takes for its own writes),
//	        every other key kept, written to a file beside it and renamed over it. A file
//	        that doesn't exist is made with only that entry.
//	codex   ~/.codex/config.toml: [projects."<folder>"] trust_level = "trusted".
//	grok    ~/.grok/trusted_folders.toml: [folders."<folder>"] trusted = true and
//	        decided_at (Unix time), under trusted_folders.toml.lock (Grok Build's own lock).
//	agy     keeps its answer in its own binary state, with no setting to write: it asks.
//
// An answer already recorded in the Codex or Grok file (trusted or not) is left as it is.
// Only the turned-on agents' files are written ([agents]): nothing for Claude Code while
// `claude = false`.
//
// When: the clone job, after the clone moves into place (`tinyguy foldertrust mine
// <copy>`, as the person); `render workspace`, `groups` and `ungroup` (a group's folder
// made, its copies moved in or out); the agents job's step for each person (the account
// helper's EnsurePersonAgents: Save on the Agents tab, which turning Claude Code on is);
// and once for every person on upgrade (migration 0004).
//
//	tinyguy foldertrust mine [<copy or group>...]   as the person: their list

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// Agents are the agents with a folder-trust question whose answer is a setting in a file.
var Agents = []string{"claude", "codex", "grok"}

// Labels are their names.
var Labels = map[string]string{"claude": "Claude Code", "codex": "Codex CLI", "grok": "Grok Build"}

const (
	ClaudeFile = ".claude.json"
	CodexFile  = ".codex/config.toml"
	GrokFile   = ".grok/trusted_folders.toml"
	// ClaudeLockStale: Claude Code's lock on ~/.claude.json (proper-lockfile) is a folder,
	// stale when its time is this old (its holder renews it while it holds it).
	ClaudeLockStale = 10 * time.Second
)

// LockWait is how long a lock is waited for (tests shorten it).
var LockWait = 15 * time.Second

func init() {
	person.Register("foldertrust.u_trust", func(a []json.RawMessage) (any, error) {
		var home string
		var wanted, agents []string
		if err := person.Args(a, &home, &wanted, &agents); err != nil {
			return nil, err
		}
		return UTrust(home, wanted, agents), nil
	})
	cli.Register(cli.Command{Name: "foldertrust", Help: "mine [<copy or group>...] | signin (as the person)", Run: Main})
}

// Qualifies reports whether the copy p is one whose folder trust Tiny Guy records.
func Qualifies(p config.Project, c *config.Config) bool {
	o := p.Origin
	if o == "catalog" || o == "migrated" || strings.HasPrefix(o, "given:") {
		return true
	}
	if o == "list" {
		return c.CatalogEntryFor(p.Repo, false) != nil
	}
	return false
}

// AgentsOn is the turned-on agents whose trust Tiny Guy records.
func AgentsOn(c *config.Config) []string {
	out := []string{}
	for _, a := range Agents {
		if c.Agents.On(a) {
			out = append(out, a)
		}
	}
	return out
}

// Folders is the folders (paths under ~) of lst whose trust is recorded: projects/<copy>
// for each copy that qualifies, projects/<group> for each group whose copies all do.
// names (nil = all): only these; a copy's name also picks its group, a group's name also
// picks its copies.
func Folders(c *config.Config, lst lists.PersonalList, names []string) []string {
	picked := func(ns ...string) bool {
		if names == nil {
			return true
		}
		for _, n := range ns {
			for _, x := range names {
				if n == x {
					return true
				}
			}
		}
		return false
	}
	out := []string{}
	for _, p := range lst.Copies {
		ns := []string{p.Name}
		if w := lst.WorkspaceOf(p.Name); w != nil {
			ns = append(ns, w.Name)
		}
		if picked(ns...) && Qualifies(p, c) {
			out = append(out, "projects/"+p.Name)
		}
	}
	for _, w := range lst.Groups {
		var members []config.Project
		for _, m := range w.Members {
			if p, err := lst.Copy(m.Name); err == nil {
				members = append(members, p)
			} else {
				members = append(members, m)
			}
		}
		ns := []string{w.Name}
		all := true
		for _, m := range members {
			ns = append(ns, m.Name)
			all = all && Qualifies(m, c)
		}
		if len(members) > 0 && picked(ns...) && all {
			out = append(out, "projects/"+w.Name)
		}
	}
	return out
}

// ------------------------------------------------------------------ writing, as the person

// rename is os.Rename (tests make it fail).
var rename = os.Rename

// write puts text into p through a file beside it, renamed over it (the file is never
// truncated), keeping the file's mode (0600 for a new one).
func write(p, text string) error {
	mode := os.FileMode(0o600)
	if st, err := os.Stat(p); err == nil {
		mode = st.Mode().Perm()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".tinyguy-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.WriteString(text)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, mode)
	}
	if err == nil {
		err = rename(tmp, p)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// heldError is the Python's TimeoutError: a lock that stayed held.
type heldError struct{ path string }

func (e heldError) Error() string { return e.path + " is held" }

// LockDir holds the lock folder path (proper-lockfile's form, which Claude Code uses): made
// with mkdir, taken over when its time is older than stale, removed by the returned
// function. An error after wait (0 = LockWait).
func LockDir(path string, stale, wait time.Duration) (func(), error) {
	if wait == 0 {
		wait = LockWait
	}
	end := time.Now().Add(wait)
	for {
		err := os.Mkdir(path, 0o700)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		st, serr := os.Stat(path)
		switch {
		case serr == nil && time.Since(st.ModTime()) > stale:
			os.Remove(path)
			continue
		case errors.Is(serr, fs.ErrNotExist):
			continue
		}
		if time.Now().After(end) {
			return nil, heldError{path}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return func() { os.Remove(path) }, nil
}

// LockFile holds an exclusive flock on path: a file (made when missing) or a folder. An
// error after wait (0 = LockWait). The returned function lets it go.
func LockFile(path string, wait time.Duration) (func(), error) {
	if wait == 0 {
		wait = LockWait
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	var fd int
	var err error
	if st, lerr := os.Lstat(path); lerr == nil && st.IsDir() {
		fd, err = syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
	} else {
		fd, err = syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW, 0o600)
	}
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	end := time.Now().Add(wait)
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if err != syscall.EWOULDBLOCK {
			syscall.Close(fd)
			return nil, err
		}
		if time.Now().After(end) {
			syscall.Close(fd)
			return nil, heldError{path}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return func() { syscall.Close(fd) }, nil
}

// ClaudeTrust is ~/.claude.json's text (nil: no file) with
// projects[<path>].hasTrustDialogAccepted = true for each path, every other key kept (in
// its order). It returns the new text and the entries changed; ok false when the file
// can't be changed safely (not JSON, not an object).
func ClaudeTrust(text *string, paths []string) (out string, n int, ok bool) {
	data := pyjson.NewOrdered()
	if text != nil {
		v, err := decodeOrdered(*text)
		if err != nil {
			return "", 0, false
		}
		d, isObj := v.(*pyjson.Ordered)
		if !isObj {
			return "", 0, false
		}
		data = d
	}
	pv, has := data.Get("projects")
	var projects *pyjson.Ordered
	switch {
	case !has || pv == nil:
		projects = pyjson.NewOrdered()
	default:
		p, isObj := pv.(*pyjson.Ordered)
		if !isObj {
			return "", 0, false
		}
		projects = p
	}
	for _, p := range paths {
		ev, has := projects.Get(p)
		e, isObj := ev.(*pyjson.Ordered)
		if isObj {
			if acc, _ := e.Get("hasTrustDialogAccepted"); acc == true {
				continue
			}
		}
		if has && ev != nil && !isObj {
			continue
		}
		ne := pyjson.NewOrdered()
		if isObj {
			for _, k := range e.Keys() {
				v, _ := e.Get(k)
				ne.Set(k, v)
			}
		}
		ne.Set("hasTrustDialogAccepted", true)
		projects.Set(p, ne)
		n++
	}
	if n == 0 {
		if text == nil {
			return "", 0, true
		}
		return *text, 0, true
	}
	data.Set("projects", projects)
	b, err := pyjson.Dumps(data, pyjson.Options{Indent: 2})
	if err != nil {
		return "", 0, false
	}
	return string(b), n, true
}

// decodeOrdered reads a JSON document with objects as *pyjson.Ordered (their keys in the
// file's order) and numbers as json.Number, as Python's json.loads keeps them.
func decodeOrdered(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("extra data")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			o := pyjson.NewOrdered()
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				o.Set(kt.(string), v)
			}
			_, err := dec.Token()
			return o, err
		case '[':
			l := []any{}
			for dec.More() {
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				l = append(l, v)
			}
			_, err := dec.Token()
			return l, err
		}
		return nil, errors.New("bad JSON")
	}
	return tok, nil
}

// Item is one key and value of a TOML table TOMLTrust adds.
type Item struct {
	Key   string
	Value any // bool, int64 or string
}

func tomlValue(v any) string {
	switch x := v.(type) {
	case bool:
		if x {
			return "true"
		}
		return "false"
	case int64:
		return fmt.Sprint(x)
	case int:
		return fmt.Sprint(x)
	}
	return pyjson.Quote(fmt.Sprint(v), false)
}

func sameValue(a, b any) bool {
	switch x := b.(type) {
	case int:
		b = int64(x)
	}
	return a == b
}

// TOMLTrust is text (a TOML file) with a [<table>."<key>"] table holding items added at
// its end. Unchanged when that table has the first item's key already (an answer
// recorded, yes or no). ok false when the text isn't valid TOML, or the table is there in
// another form.
func TOMLTrust(text, table, key string, items []Item) (string, bool) {
	data, err := config.LoadsTOML(text)
	if err != nil {
		return "", false
	}
	hv, has := data[table]
	holder, isTable := hv.(map[string]any)
	if has && !isTable {
		return "", false
	}
	if ev, ok := holder[key]; ok {
		if e, isTable := ev.(map[string]any); isTable {
			if _, ok := e[items[0].Key]; ok {
				return text, true
			}
		}
		return "", false
	}
	var block strings.Builder
	fmt.Fprintf(&block, "[%s.%s]\n", table, tomlValue(key))
	for _, it := range items {
		fmt.Fprintf(&block, "%s = %s\n", it.Key, tomlValue(it.Value))
	}
	head := text
	if text != "" && !strings.HasSuffix(text, "\n") {
		head += "\n"
	}
	sep := ""
	if strings.TrimSpace(head) != "" {
		sep = "\n"
	}
	out := head + sep + block.String()
	d2, err := config.LoadsTOML(out)
	if err != nil {
		return "", false
	}
	t2, _ := d2[table].(map[string]any)
	got, _ := t2[key].(map[string]any)
	for _, it := range items {
		if !sameValue(got[it.Key], it.Value) {
			return "", false
		}
	}
	return out, true
}

func isLink(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode()&fs.ModeSymlink != 0
}

func claude(root string, paths []string) (int, string, error) {
	f := filepath.Join(root, ClaudeFile)
	if isLink(f) {
		return 0, "~/" + ClaudeFile + " is a link: left as it is", nil
	}
	unlock, err := LockDir(f+".lock", ClaudeLockStale, 0)
	if err != nil {
		return 0, "", err
	}
	defer unlock()
	var text *string
	b, err := os.ReadFile(f)
	switch {
	case err == nil:
		s := string(b)
		text = &s
	case !errors.Is(err, fs.ErrNotExist):
		return 0, "", err
	}
	out, n, ok := ClaudeTrust(text, paths)
	if !ok {
		return 0, "~/" + ClaudeFile + " isn't a JSON object: left as it is", nil
	}
	if n > 0 {
		if err := write(f, out); err != nil {
			return 0, "", err
		}
	}
	return n, "", nil
}

func tomlAgent(root, rel, lock, table string, paths []string, items func() []Item) (int, string, error) {
	f := filepath.Join(root, rel)
	if isLink(f) {
		return 0, "~/" + rel + " is a link: left as it is", nil
	}
	unlock, err := LockFile(lock, 0)
	if err != nil {
		return 0, "", err
	}
	defer unlock()
	text := ""
	b, err := os.ReadFile(f)
	switch {
	case err == nil:
		text = string(b)
	case !errors.Is(err, fs.ErrNotExist):
		return 0, "", err
	}
	n := 0
	for _, p := range paths {
		out, ok := TOMLTrust(text, table, p, items())
		if !ok {
			return 0, fmt.Sprintf("~/%s can't take [%s.\"%s\"]: left as it is", rel, table, p), nil
		}
		if out != text {
			text, n = out, n+1
		}
	}
	if n > 0 {
		if err := write(f, text); err != nil {
			return 0, "", err
		}
	}
	return n, "", nil
}

// Now is the clock (Grok Build's decided_at).
var Now = time.Now

func codex(root string, paths []string) (int, string, error) {
	// Codex CLI takes no lock on the file; a lock on its folder keeps Tiny Guy's own writers apart.
	if err := os.Mkdir(filepath.Join(root, ".codex"), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return 0, "", err
	}
	return tomlAgent(root, CodexFile, filepath.Join(root, ".codex"), "projects", paths,
		func() []Item { return []Item{{"trust_level", "trusted"}} })
}

func grok(root string, paths []string) (int, string, error) {
	return tomlAgent(root, GrokFile, filepath.Join(root, GrokFile+".lock"), "folders", paths,
		func() []Item { return []Item{{"trusted", true}, {"decided_at", Now().Unix()}} })
}

var writers = map[string]func(root string, paths []string) (int, string, error){
	"claude": claude, "codex": codex, "grok": grok}

// Result is UTrust's answer: the folders' real paths, the entries added for each agent, and
// why a file was left as it is.
type Result struct {
	Folders []string       `json:"folders"`
	Written map[string]int `json:"written"`
	Kept    []string       `json:"kept"`
}

// realpath is os.path.realpath: links followed, a missing part kept as it is.
func realpath(p string) string {
	if !filepath.IsAbs(p) {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	dir, base := filepath.Dir(p), filepath.Base(p)
	if dir == p {
		return p
	}
	switch base {
	case ".":
		return realpath(dir)
	case "..":
		return filepath.Dir(realpath(dir))
	}
	return filepath.Join(realpath(dir), base)
}

// UTrust runs as the person: record folder trust for each folder of wanted (paths under
// home) for each agent of agents. A folder that is missing, or whose real path isn't
// inside ~/projects, is skipped.
func UTrust(home string, wanted, agents []string) Result {
	top := realpath(filepath.Join(home, "projects"))
	real := []string{}
	for _, rel := range wanted {
		// joined as text, not cleaned: ".." comes after the links before it are followed
		p := realpath(strings.TrimRight(home, "/") + "/" + rel)
		st, err := os.Stat(p)
		if strings.HasPrefix(p, top+string(filepath.Separator)) && err == nil && st.IsDir() && !contains(real, p) {
			real = append(real, p)
		}
	}
	res := Result{Folders: real, Written: map[string]int{}, Kept: []string{}}
	if len(real) == 0 {
		return res
	}
	for _, a := range agents {
		fn, ok := writers[a]
		if !ok {
			continue
		}
		n, why, err := fn(home, real)
		if err != nil {
			n, why = 0, Labels[a]+": "+errText(err)
		}
		res.Written[a] = n
		if why != "" {
			res.Kept = append(res.Kept, why)
		}
	}
	return res
}

// errText is an error's message without Go's "<op> <path>: " in front, as Python's
// OSError shows its reason.
func errText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err.Error()
	}
	return err.Error()
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// Summary is one line for a step's output.
func Summary(res Result) string {
	var done []string
	for _, a := range Agents {
		if n := res.Written[a]; n > 0 {
			done = append(done, fmt.Sprintf("%s %d", Labels[a], n))
		}
	}
	var out string
	if len(done) > 0 {
		out = "folder trust recorded (" + strings.Join(done, ", ") + ")"
	} else {
		out = fmt.Sprintf("folder trust: up to date (%d folder(s))", len(res.Folders))
	}
	for _, k := range res.Kept {
		out += "; " + k
	}
	return out
}

// HomeDir is the person's own home folder (Path.home(): $HOME) (tests replace it).
var HomeDir = os.UserHomeDir

// Mine is as the person (their own process): record it for their own list's copies and
// groups.
func Mine(c *config.Config, lst lists.PersonalList, names []string) (Result, error) {
	agents := AgentsOn(c)
	if len(agents) == 0 {
		return Result{Folders: []string{}, Written: map[string]int{}, Kept: []string{}}, nil
	}
	home, err := HomeDir()
	if err != nil {
		return Result{}, err
	}
	return UTrust(home, Folders(c, lst, names), agents), nil
}

// SigninRel is the folder (under ~) a sign-in window starts in.
const SigninRel = ".config/tinyguy/signin"

// Signin makes the folder a coding agent's sign-in window starts in, records it as trusted
// for agents, and returns its path. In the home folder itself an agent asks "Do you trust
// the files in this folder?" before every sign-in (its answer there lasts one session), and
// answering takes an arrow key, which a phone's keyboard doesn't have. The folder is empty:
// there is nothing in it to trust or not.
func Signin(home string, agents []string) (string, error) {
	dir := filepath.Join(home, SigninRel)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dir = realpath(dir)
	for _, a := range agents {
		if fn, ok := writers[a]; ok {
			_, _, _ = fn(home, []string{dir}) // a file left as it is: the agent asks, as it did
		}
	}
	return dir, nil
}

// Main is `tinyguy foldertrust mine [<copy or group>...] | signin` (signin: the sign-in
// window's folder, made and trusted; its path on standard output).
func Main(args []string, stdout, stderr io.Writer) int {
	fs := cli.NewFlags("foldertrust", stderr)
	pos, err := cli.Parse(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		fmt.Fprintln(stderr, "usage: tinyguy-foldertrust [-h] {mine,signin} [names ...]")
		fmt.Fprintln(stderr, "tinyguy-foldertrust: error: the following arguments are required: what")
		return 2
	}
	if !cli.Choice(stderr, "tinyguy-foldertrust", "what", pos[0], "mine", "signin") {
		return 2
	}
	if pos[0] == "signin" {
		c, err := config.Load()
		var home, dir string
		if err == nil {
			home, err = HomeDir()
		}
		if err == nil {
			dir, err = Signin(home, AgentsOn(c))
		}
		if err != nil {
			fmt.Fprintf(stderr, "folder trust: %s\n", err)
			return 2
		}
		fmt.Fprintln(stdout, dir)
		return 0
	}
	var names []string
	if len(pos) > 1 {
		names = pos[1:]
	}
	c, err := config.Load()
	var lst lists.PersonalList
	if err == nil {
		lst, err = lists.LoadMine("")
	}
	if err != nil {
		fmt.Fprintf(stderr, "folder trust: %s\n", err)
		return 2
	}
	res, err := Mine(c, lst, names)
	if err != nil {
		fmt.Fprintf(stderr, "folder trust: %s\n", err)
		return 2
	}
	fmt.Fprintln(stdout, Summary(res))
	if len(res.Kept) > 0 {
		return 1
	}
	return 0
}
