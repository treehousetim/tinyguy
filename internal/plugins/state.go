package plugins

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// ------------------------------------------------------------------ the state file

// Parts are plugins.json's parts, each a JSON object.
var Parts = []string{"installed", "settings", "pending", "pins", "paths", "agent_paths", "commands", "blocked"}

// StateFile is plugins.json: each part a JSON object, kept as read (numbers as
// json.Number), so that what the Python release wrote reads and writes back the same:
//
//	installed    {id: {version, commit, source, path, installed, by, previous?: {version, commit}}}
//	settings     {id: {key: value}}
//	pending      {id: {source, on, since, by}}
//	pins         {source: {"id@version": commit}}
//	paths        {source: {id: path}}
//	agent_paths  {id: [paths under ~]}
//	commands     {id: [names]}
//	blocked      {id: [names]}
type StateFile map[string]map[string]any

// EmptyState is plugins.json with nothing in it.
func EmptyState() StateFile {
	st := StateFile{}
	for _, k := range Parts {
		st[k] = map[string]any{}
	}
	return st
}

// Installed is the record of an installed plugin (nil when it isn't).
func (st StateFile) Installed(pid string) map[string]any { return AsMap(st["installed"][pid]) }

// IsInstalled reports whether pid has a record in "installed".
func (st StateFile) IsInstalled(pid string) bool {
	_, ok := st["installed"][pid]
	return ok
}

// Strings is part[pid] as a list of strings (commands, agent_paths, blocked).
func (st StateFile) Strings(part, pid string) []string { return AsStrings(st[part][pid]) }

// SetStrings sets part[pid] to a list of strings.
func (st StateFile) SetStrings(part, pid string, xs []string) {
	l := make([]any, len(xs))
	for i, x := range xs {
		l[i] = x
	}
	st[part][pid] = l
}

// InstalledIDs is the installed plugins' ids, sorted.
func (st StateFile) InstalledIDs() []string { return SortedKeys(st["installed"]) }

// AsMap is v when it is a JSON object, else nil.
func AsMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// AsStrings is the strings of a JSON list (anything else is left out).
func AsStrings(v any) []string {
	out := []string{}
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
	case []string:
		out = append(out, x...)
	}
	return out
}

// Str is v when it is a string, else "".
func Str(v any) string {
	s, _ := v.(string)
	return s
}

// SortedKeys is m's keys, sorted.
func SortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// strerror is the C library's message for err (Python's OSError.strerror).
func strerror(err error) string {
	var errno syscall.Errno
	msg := err.Error()
	if errors.As(err, &errno) {
		msg = errno.Error()
	}
	if msg != "" {
		msg = strings.ToUpper(msg[:1]) + msg[1:]
	}
	return msg
}

// ReadState is plugins.json (path "" = State), every part present; empty when there is
// no file yet. A file that is there but can't be read, isn't JSON or has a part of the
// wrong shape is a PluginError: the pins in it must never be started again from scratch.
func ReadState(path string) (StateFile, error) {
	if path == "" {
		path = State
	}
	st := EmptyState()
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, Errorf("%s can't be read (%s); plugins can't be changed until it is fixed", path, strerror(err))
	}
	v, _ := Loads(b)
	d, ok := v.(map[string]any)
	if ok {
		for _, k := range Parts {
			if x, has := d[k]; has {
				if _, isMap := x.(map[string]any); !isMap {
					ok = false
				}
			}
		}
	}
	if !ok {
		return nil, Errorf("%s isn't valid; plugins can't be changed until it is fixed (or restored)", path)
	}
	for _, k := range Parts {
		if x, has := d[k]; has {
			st[k] = x.(map[string]any)
		}
	}
	return st, nil
}

// ReadStateOrEmpty is ReadState for what only shows plugins (the dashboard, the plugin
// API): empty when plugins.json isn't valid, so nothing is served or on.
func ReadStateOrEmpty(path string) StateFile {
	st, err := ReadState(path)
	if err != nil {
		return EmptyState()
	}
	return st
}

// WriteState writes plugins.json (path "" = State), whole: a temporary file beside it,
// then renamed (mode 644).
func WriteState(st StateFile, path string) error {
	if path == "" {
		path = State
	}
	return WriteJSON(path, st)
}

// WriteJSON writes d as json.dumps(d, indent=1, sort_keys=True), through a temporary file
// beside path (.<name>.tmp), mode 644.
func WriteJSON(path string, d any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := pyjson.Dumps(d, pyjson.Options{Indent: 1, SortKeys: true, ASCII: true})
	if err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadJSON is a JSON object file (numbers as json.Number); empty when it can't be read or
// isn't one.
func ReadJSON(path string) map[string]any {
	b, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}
	}
	v, _ := Loads(b)
	if d, ok := v.(map[string]any); ok {
		return d
	}
	return map[string]any{}
}

// Loads is json.loads(b): one JSON value (numbers as json.Number) with nothing but white
// space after it; ok false otherwise. (A Decoder alone stops after the first value, and
// its More() misses a stray "}" or "]" after it.)
func Loads(b []byte) (v any, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return nil, false
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return nil, false
	}
	return v, true
}

// Locked holds the plugins lock (.plugins.lock beside plugins.json; path "" = State): one
// change to plugins at a time, from the helper's job and the daily check alike. Without
// wait, a PluginError when someone else holds it. The returned function releases it.
func Locked(path string, wait bool) (unlock func(), err error) {
	if path == "" {
		path = State
	}
	lock := filepath.Join(filepath.Dir(path), ".plugins.lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
		return nil, err
	}
	fd, err := syscall.Open(lock, syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: lock, Err: err}
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	for {
		err = syscall.Flock(fd, how)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		syscall.Close(fd)
		if err == syscall.EWOULDBLOCK {
			return nil, Errorf("plugins are being changed (a job or the daily check); try again when it has finished")
		}
		return nil, err
	}
	return func() { syscall.Close(fd) }, nil
}

// ------------------------------------------------------------------ installed plugins

// PluginDir is an installed version's directory (or the `current` link; version ""
// is "current"); root "" is Root.
func PluginDir(pid, version, root string) (string, error) {
	if version == "" {
		version = "current"
	}
	if !IDRE.MatchString(pid) || (version != "current" && !VersionRE.MatchString(version)) {
		return "", Errorf("no such plugin version")
	}
	if root == "" {
		root = Root
	}
	return filepath.Join(root, pid, version), nil
}

// InstalledManifest is the manifest of an installed version, read from its directory and
// validated again.
func InstalledManifest(pid, version, root string) (*Manifest, error) {
	d, err := PluginDir(pid, version, root)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(d, "plugin.toml"))
	if err != nil {
		return nil, Errorf("%s isn't installed", pid)
	}
	return ParseManifest(strings.ToValidUTF8(string(b), "�"), pid)
}

// OnPlugins is the plugins turned on in the config that are installed (in the config's
// order).
func OnPlugins(c *config.Config, st StateFile) []string {
	out := []string{}
	for _, p := range c.Plugins.On {
		if st.IsInstalled(p) {
			out = append(out, p)
		}
	}
	return out
}

// SafeRel is a relative path inside a plugin's folder, ok false when it isn't one: no
// absolute path, no empty, . or .. part (checked on the text as written, before any
// normalizing).
func SafeRel(rel string) (string, bool) {
	parts := strings.Split(rel, "/")
	for _, x := range parts {
		if x == "" || x == "." || x == ".." || strings.Contains(x, "\x00") {
			return "", false
		}
	}
	return strings.Join(parts, "/"), true
}

// FileRel is a file path in a copy, as the files route takes it (already %-decoded), ok
// false when it isn't one: relative (no leading /), no backslash, no empty, . or .. part,
// no part starting with a dot, no control characters; at most MaxFilePath characters and
// 32 parts.
func FileRel(path any) (string, bool) {
	s, isStr := path.(string)
	if !isStr || len([]rune(s)) == 0 || len([]rune(s)) > MaxFilePath || strings.Contains(s, "\\") {
		return "", false
	}
	for _, r := range s {
		if r < 32 || r == 127 || (r >= 0xD800 && r <= 0xDFFF) {
			return "", false
		}
	}
	parts := strings.Split(s, "/")
	if len(parts) > 32 {
		return "", false
	}
	for _, x := range parts {
		if x == "" || strings.HasPrefix(x, ".") || len([]rune(x)) > 255 {
			return "", false
		}
	}
	return s, true
}

// FileType is the type the files route serves for a handler's media type (FileTypes);
// ok false when it isn't one.
func FileType(ctype any) (string, bool) {
	s, isStr := ctype.(string)
	if !isStr || len([]rune(s)) > 100 {
		return "", false
	}
	base, _, _ := strings.Cut(s, ";")
	t, ok := FileTypes[strings.ToLower(pystr.Strip(base))]
	return t, ok
}
